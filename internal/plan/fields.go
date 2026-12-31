// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

// FieldResult identifies the buffer a field consumer needs. An endpoint
// of a private collective is read by the copy or the scalar shader itself.
// A sole store still has its own field pass targeting the caller's buffer.
func (b Batch) FieldResult(g program.Graph, i int) int {
	n := &g.Nodes[i]
	if n.Op == program.Index || b.RootStore == 0 && n.Endpoint() != "" && g.Nodes[n.From].Bulk != "" {
		return n.From
	}
	return i
}

// FieldPass evaluates Root at each index. Output is a Store, a Reduce
// or a private field bound to this event, including a split expression.
type FieldPass struct {
	Output, Root int
	Inputs, Ops  []int
}

// UsesParameters reserves one binding for all scalar operands of this pass.
func (pass FieldPass) UsesParameters(g program.Graph) bool {
	return slices.ContainsFunc(pass.Ops, func(i int) bool { return g.Nodes[i].Parameter })
}

// Bindings counts storage inputs, parameters, output and any block totals.
func (pass FieldPass) Bindings(g program.Graph) int {
	return pass.bindingsFor(g, pass.Collective(g))
}

func (pass FieldPass) bindingsFor(g program.Graph, op string) int {
	n := fieldBindings(op, len(pass.Inputs))
	if pass.UsesParameters(g) {
		n++
	}
	return n
}

// Collective identifies the operation executed by this pass. A separate
// consumer may read the same root without executing it again.
func (pass FieldPass) Collective(g program.Graph) string {
	if len(pass.Ops) > 0 && pass.Ops[len(pass.Ops)-1] == pass.Root {
		return g.Nodes[pass.Root].Bulk
	}
	return ""
}

// Label identifies a use of the field in one event. Prefix passes can
// share a pipeline across uses with different destinations.
func (pass FieldPass) Label(g program.Graph, event int, tree bool) string {
	path := g.Path(event)
	if n := g.Nodes[pass.Output]; n.Op == program.Store {
		return path + "/" + n.Input
	}
	label := fmt.Sprintf("v%d of %s", pass.Output, path)
	if tree {
		return "reduction tree for " + label
	}
	return label
}

// PrefixPipeline names the first dispatch of a Scan or Rank, or returns
// the empty string for other passes. A fused operand can be materialized
// in one event and recomputed in another, changing the input bindings.
func (pass FieldPass) PrefixPipeline(g program.Graph, event int) string {
	op := pass.Collective(g)
	if op != "Scan" && op != "Rank" {
		return ""
	}
	if len(pass.Ops) == 1 {
		if op == "Rank" {
			return "rank"
		}
		return "scan"
	}
	var name strings.Builder
	fmt.Fprintf(&name, "prefix%d", pass.Root)
	if pass.UsesParameters(g) {
		// A pulled expression can have different parameter slots in a child.
		fmt.Fprintf(&name, "_event%d", event)
	}
	for _, i := range pass.Inputs {
		fmt.Fprintf(&name, "_%d", i)
	}
	return name.String()
}

// Later levels use the same two pipelines for every prefix.
const (
	ScanBlocksLabel  = "scan block totals"
	ScanOffsetsLabel = "scan offsets"
)

// Follow each device demand through pending expressions to the first
// ready fields. Shared subexpressions need only one visit per batch.
func uploadRoots(g program.Graph, b *Batch) []int {
	var ready []int
	seen := make(map[int]bool)
	var visit func(int)
	visit = func(i int) {
		n := &g.Nodes[i]
		if n.Shape != program.Words || n.GPUInput() || seen[i] {
			return
		}
		seen[i] = true
		if !n.Pending {
			ready = append(ready, i)
			return
		}
		for j := range n.Dependencies {
			visit(j)
		}
	}
	for _, i := range b.FieldReads {
		visit(i)
	}
	for _, i := range b.Fields {
		visit(g.Nodes[i].From)
	}
	return ready
}

// fieldBase finds the earliest single field from which i can be computed.
// A Zip can share an input only when both operands have the same base.
// Otherwise the join itself is the first possible single input.
func fieldBase(nodes []program.Node, i int, bases map[int]int) int {
	if base, ok := bases[i]; ok {
		return base
	}
	base := i
	if n := &nodes[i]; n.Op == program.Field && n.Bulk == "" {
		base = fieldBase(nodes, n.From, bases)
		if n.Parameter || n.Other >= 0 && fieldBase(nodes, n.Other, bases) != base {
			base = i
		}
	}
	bases[i] = base
	return base
}

// Cut all paths from device consumers to CPU leaves. Several ready
// roots may share an upload of a common operand.
func fieldCut(g program.Graph, b *Batch, bindings int) ([]int, error) {
	roots := uploadRoots(g, b)
	if len(roots) <= 1 {
		// Uploading the sole root also gives the smallest device side.
		return roots, nil
	}
	hard := len(g.Nodes) + 1
	net := make(network, 2)
	entry := make(map[int]int, len(roots))
	var bases map[int]int
	if bindings == 2 {
		bases = make(map[int]int)
	}
	var visit func(int) int
	visit = func(i int) int {
		if id, ok := entry[i]; ok {
			return id
		}
		in, out := net.vertex(), net.vertex()
		entry[i] = in
		net.connect(in, out, 1)
		n := &g.Nodes[i]
		// With one input binding, a join of independent fields must
		// happen on the CPU. The cut may still upload a later result.
		if n.Op != program.Field || n.Bulk != "" || bases != nil && fieldBase(g.Nodes, i, bases) == i {
			net.connect(out, host, hard)
		} else {
			for j := range n.Dependencies {
				if g.Nodes[j].Shape == program.Words {
					child := visit(j)
					net.connect(out, child, hard)
				}
			}
		}
		return in
	}
	for _, root := range roots {
		in := visit(root)
		net.connect(device, in, hard)
	}
	side, cost := net.solve()
	if side == nil || cost >= hard {
		return nil, fmt.Errorf("cannot certify field transfers")
	}
	var uploads []int
	for i, in := range entry {
		if side[in] != 0 && side[in+1] == 0 {
			uploads = append(uploads, i)
		}
	}
	slices.Sort(uploads)
	return uploads, nil
}

// Whole-field demand is fixed before scalar placement. Only a parameter
// pulled into a device pass needs a word in that event's upload buffer.
func (p Plan) prepareFields(live, published []bool) error {
	g := p.Graph
	params := false
	for i := range g.Nodes {
		if !live[i] {
			continue
		}
		n := &g.Nodes[i]
		b := &p.Events[n.Event]
		params = params || n.Parameter
		if published[i] && n.Shape == program.Words && n.Op != program.Guard {
			b.Snapshots = append(b.Snapshots, i)
			if n.Pending {
				b.FieldReads = append(b.FieldReads, i)
			}
		}
		if n.Op == program.Store && n.Shape == program.Words ||
			n.Pending && (n.Op == program.ReduceTree || n.Op == program.Index && !g.Nodes[n.From].GPUInput()) {
			b.Fields = append(b.Fields, i)
		}
	}
	for event := range p.Events {
		b := &p.Events[event]
		if len(b.Fields)+len(b.FieldReads) == 0 {
			continue
		}
		uploads, err := fieldCut(g, b, p.Limits.StorageBuffers)
		if err != nil {
			return fmt.Errorf("%s: %w", g.EventLabel(event), err)
		}
		b.FieldUploads = uploads
		if !params {
			continue
		}
		seen := make(map[int]bool)
		for _, i := range uploads {
			seen[i] = true
		}
		var visit func(int)
		visit = func(i int) {
			if seen[i] {
				return
			}
			seen[i] = true
			n := &g.Nodes[i]
			if n.Shape != program.Words {
				b.Uploads = append(b.Uploads, i)
			} else if n.Op == program.Field {
				for j := range n.Dependencies {
					visit(j)
				}
			}
		}
		for _, i := range b.Fields {
			visit(g.Nodes[i].From)
		}
		for _, i := range b.FieldReads {
			visit(i)
		}
		b.Parameters = len(b.Uploads)
	}
	return nil
}

func (p Plan) scheduleFields(b *Batch, bindings int) error {
	if len(b.Fields)+len(b.FieldReads) == 0 {
		return nil
	}
	g := p.Graph
	uploads := b.FieldUploads
	resident := make(map[int]bool)
	for _, i := range uploads {
		resident[i] = true
	}
	// With one input binding, a pass may need to recompute saved maps.
	// Uploads and materialized collectives must remain inputs.
	var leaves map[int]bool
	if bindings == 2 {
		leaves = make(map[int]bool, len(uploads))
		maps.Copy(leaves, resident)
	}

	// Expand the frontier in reverse declaration order. Keeping one
	// binding for the output, cut a subtree only when it cannot expand.
	// Such a subtree is strictly smaller and its result can be reused.
	var emit func(int, int) error
	emit = func(out, root int) error {
		// Collective operations address other lanes. Give each one a
		// private pass and materialize its operands before crossing it.
		inputs, ops := g.FieldOps(root, resident)
		split := false
		for _, id := range ops {
			n := g.Nodes[id]
			if n.Bulk == "" || resident[id] {
				continue
			}
			pass := FieldPass{Output: id, Root: id}
			if id == root {
				// The root is last in the walk. Its pass can reuse both
				// lists, including their capacity for a later fusion.
				pass.Inputs, pass.Ops = inputs[:0], ops[:0]
				inputs, ops = nil, nil
			} else {
				// A nested operation needs its own disjoint lists.
				ids := make([]int, 3)
				pass.Inputs, pass.Ops = ids[1:1], ids[:0:1]
			}
			pass.Ops = append(pass.Ops, id)
			pass.Inputs = append(pass.Inputs, n.From)
			if n.Other >= 0 && n.Other != n.From {
				pass.Inputs = append(pass.Inputs, n.Other)
			}
			for _, j := range pass.Inputs {
				if g.Nodes[j].GPUInput() {
					p.Usage[j] |= Storage
				} else if !resident[j] {
					if err := emit(j, j); err != nil {
						return err
					}
				}
			}
			b.Passes = append(b.Passes, pass)
			resident[id] = true
			if leaves != nil {
				leaves[id] = true
			}
			split = true
		}
		if resident[out] {
			return nil
		}
		// A wide set of subexpressions can share just a few leaves.
		// Check the fully fused group before introducing scratch.
		if split {
			inputs, ops = g.AppendFieldOps(inputs[:0], ops[:0], root, resident)
		}
		parameter := (FieldPass{Ops: ops}).UsesParameters(g)
		if leaves != nil && (len(inputs) > 1 || parameter) {
			inputs, ops = g.AppendFieldOps(inputs[:0], ops[:0], root, leaves)
			parameter = (FieldPass{Ops: ops}).UsesParameters(g)
		}
		if len(inputs) >= bindings || parameter && len(inputs)+1 >= bindings {
			front := []int{root}
			var next []int
			for k := root; k >= 0; {
				i := -1
				for _, j := range front {
					if j >= 0 && j <= k && !resident[j] && g.Nodes[j].Op == program.Field {
						i = max(i, j)
					}
				}
				if i < 0 {
					break
				}
				k = i - 1
				n := g.Nodes[i]
				next = append(next[:0], front...)
				pos := slices.Index(next, i)
				next = slices.Delete(next, pos, pos+1)
				for _, j := range []int{n.From, n.Other} {
					if n.Parameter && j == n.Other {
						// All parameters occupy a single binding.
						if !slices.Contains(next, -1) {
							next = append(next, -1)
						}
						continue
					}
					if j >= 0 && !slices.Contains(next, j) {
						next = append(next, j)
					}
				}
				if len(next) < bindings {
					front, next = next, front
					continue
				}
				if i == root {
					return fmt.Errorf("field operation needs %d storage bindings, target permits %d", len(next)+1, bindings)
				}
				if err := emit(i, i); err != nil {
					return err
				}
			}
			inputs, ops = g.AppendFieldOps(inputs[:0], ops[:0], root, resident)
		}
		pass := FieldPass{out, root, inputs, ops}
		if count := pass.Bindings(g); count > bindings {
			return fmt.Errorf("field operation needs %d storage bindings, target permits %d", count, bindings)
		}
		for _, i := range inputs {
			if !resident[i] {
				p.Usage[i] |= Storage
			}
		}
		b.Passes = append(b.Passes, pass)
		resident[out] = true
		return nil
	}
	for _, i := range b.FieldReads {
		if g.Nodes[i].GPUInput() {
			p.Usage[i] |= Copy
		} else if !resident[i] {
			if err := emit(i, i); err != nil {
				return err
			}
		}
	}
	for _, i := range b.Fields {
		if err := emit(b.FieldResult(g, i), g.Nodes[i].From); err != nil {
			return err
		}
	}
	p.foldPasses(b)
	// Folding may expose a common input, reducing the number of slots.
	for _, pass := range b.Passes {
		op := pass.Collective(g)
		count := pass.Bindings(g)
		if count > bindings {
			return fmt.Errorf("%s needs %d storage bindings, target permits %d", op, count, bindings)
		}
		b.FieldBindings = max(b.FieldBindings, count)
	}
	return nil
}

type fieldUse struct {
	producer *FieldPass
	readers  int
}

// Substitute private pointwise expressions only at the current index.
// Gather data and the ranks used by Compact need random access.
func (p Plan) foldOperands(pass *FieldPass, uses map[int]fieldUse) {
	op := pass.Collective(p.Graph)
	if op == "" {
		return
	}
	n := &p.Graph.Nodes[pass.Root]
	source := func(id int) *FieldPass {
		if u := uses[id]; u.readers == 1 {
			return u.producer
		}
		return nil
	}
	x := source(n.From)
	if n.Other < 0 || n.From == n.Other {
		if op == "Gather" {
			return // the same field also supplies the indirect read
		}
		if x != nil && x.bindingsFor(p.Graph, op) <= p.Limits.StorageBuffers {
			pass.Inputs = x.Inputs
			pass.Ops = append(x.Ops, pass.Root)
			*x = FieldPass{}
		}
		return
	}
	y := source(n.Other)
	if op == "Gather" {
		x = nil
	} else if op == "Compact" {
		y = nil
	}
	if x == nil && y == nil {
		return
	}
	// Two scatter operands may fit together even if neither fits alone.
	if p.foldPair(pass, x, y) || x == nil || y == nil {
		return
	}
	if !p.foldPair(pass, x, nil) {
		p.foldPair(pass, nil, y)
	}
}

// The two operands may share leaves or operations. Rebuild the local
// order once from the union of the surviving bindings.
func (p Plan) foldPair(pass, x, y *FieldPass) bool {
	bound := make(map[int]bool)
	bind := func(id int, src *FieldPass) {
		if src == nil {
			bound[id] = true
			return
		}
		for _, i := range src.Inputs {
			bound[i] = true
		}
	}
	n := &p.Graph.Nodes[pass.Root]
	bind(n.From, x)
	bind(n.Other, y)
	count := len(bound) + 1
	if x != nil && x.UsesParameters(p.Graph) || y != nil && y.UsesParameters(p.Graph) {
		count++
	}
	if count > p.Limits.StorageBuffers {
		return false
	}
	pass.Inputs, pass.Ops = p.Graph.AppendFieldOps(pass.Inputs[:0], pass.Ops[:0], pass.Root, bound)
	if x != nil {
		*x = FieldPass{}
	}
	if y != nil {
		*y = FieldPass{}
	}
	return true
}

// Count physical readers in this occurrence, including copies without a
// field pass. Only eliminate private intermediates with a single reader.
func (p Plan) foldPasses(b *Batch) {
	if len(b.Passes) < 2 {
		return
	}
	nodes := p.Graph.Nodes
	if !slices.ContainsFunc(b.Passes, func(pass FieldPass) bool {
		return nodes[pass.Root].Bulk != ""
	}) {
		return
	}
	uses := make(map[int]fieldUse)
	read := func(i int) {
		if u, ok := uses[i]; ok {
			u.readers++
			uses[i] = u
		}
	}
	for k := range b.Passes {
		pass := &b.Passes[k]
		if n := &nodes[pass.Output]; n.Op == program.Field {
			var u fieldUse
			if n.Bulk == "" {
				u.producer = pass
			}
			uses[pass.Output] = u
		}
		for _, i := range pass.Inputs {
			read(i)
		}
	}
	for _, i := range b.FieldReads {
		read(i)
	}
	for _, i := range b.Fields {
		if j := b.FieldResult(p.Graph, i); j != i {
			read(j)
		}
	}
	for k := range b.Passes {
		p.foldOperands(&b.Passes[k], uses)
	}
	out := b.Passes[:0]
	for _, pass := range b.Passes {
		if len(pass.Inputs) == 0 {
			continue // inlined in its only reader
		}
		// An unshared collective is emitted just before its store. A
		// scatter must still start in zero-initialized private storage.
		if nodes[pass.Output].Op == program.Store && len(pass.Ops) == 0 &&
			len(out) != 0 && out[len(out)-1].Output == pass.Root && uses[pass.Root].readers == 1 {
			switch nodes[pass.Root].Bulk {
			case "Scan", "Rank", "Gather", "Compact":
				out[len(out)-1].Output = pass.Output
				continue
			}
		}
		out = append(out, pass)
	}
	b.Passes = out
}

func fieldBindings(op string, inputs int) int {
	if op == "Scan" || op == "Rank" {
		return inputs + 2
	}
	return inputs + 1
}
