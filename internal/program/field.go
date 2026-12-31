// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package program

// Fields are pure pull expressions. A mixed expression can still be
// projected to one CPU point without uploading any field.
func Each(site int, f func(uint32) uint32, x Value[[]uint32]) Value[[]uint32] {
	x.event.check(location(2))
	return appendNode[[]uint32](x.event, Node{Op: Field, Site: site, From: x.id, Other: -1,
		Word: func(a, _ uint32) uint32 { return f(a) }})
}

func EachWith[T uint32 | bool | float32](site int, f func(uint32, T) uint32, x Value[[]uint32], param Value[T]) Value[[]uint32] {
	at := location(2)
	e := join(x.event, param.event, at)
	if e.b.Nodes[param.id].Pending {
		e.pendingOperand(at, "EachWith", "parameter", param.id, -1)
	}
	return appendNode[[]uint32](e, Node{Op: Field, Site: site, From: x.id, Other: param.id, Parameter: true,
		Eval: func(a, b any) any { return f(a.(uint32), b.(T)) },
		Apply: func(dst, src []uint32, param any) {
			p := param.(T)
			for i, word := range src {
				dst[i] = f(word, p)
			}
		}})
}

func EachIndex(site int, f func(uint32, uint32) uint32, x Value[[]uint32]) Value[[]uint32] {
	x.event.check(location(2))
	return appendNode[[]uint32](x.event, Node{Op: Field, Site: site, Indexed: true, From: x.id, Other: -1, Word: f})
}

func Zip(site int, f func(uint32, uint32) uint32, x, y Value[[]uint32]) Value[[]uint32] {
	at := location(2)
	e := join(x.event, y.event, at)
	return appendNode[[]uint32](e, Node{Op: Field, Site: site, From: x.id, Other: y.id, Word: f})
}

func Reduce(site int, f func(uint32, uint32) uint32, x Value[[]uint32]) Value[uint32] {
	x.event.check(location(2))
	return appendNode[uint32](x.event, Node{Op: ReduceTree, Site: site, From: x.id, Other: -1, Word: f})
}

// Endpoint recognizes a projection by its checked body. Every ordered,
// nonempty reduction tree then returns the same endpoint, even on odd tails.
func (n *Node) Endpoint() string {
	if n.Op == ReduceTree && n.Kernel != nil {
		f := n.Kernel.Entry
		if f != nil && len(f.Locals) == 0 {
			switch f.Body.Op {
			case "arg":
				return "first"
			case "arg2":
				return "last"
			}
		}
	}
	return ""
}

// FieldLists shares ordered input identities across queries on one graph.
// Its zero value is ready to use.
type FieldLists struct {
	complete map[int][]int
	overlap  []uint64
}

// A partial list would omit earlier inputs. Remember only that the
// operand overlapped another one, using one bit per declaration.
func (lists *FieldLists) repeated(i, nodes int) bool {
	if lists.overlap == nil {
		lists.overlap = make([]uint64, (nodes+63)/64)
	}
	bit := uint64(1) << (i % 64)
	word := &lists.overlap[i/64]
	seen := *word&bit != 0
	*word |= bit
	return seen
}

// FieldInputs returns each distinct input or guard once, in expression
// order. The returned list is immutable and may be shared across queries.
func (g Graph) FieldInputs(root int, lists *FieldLists) []int {
	if root < 0 {
		return nil
	}
	root = g.LengthBase(root)
	if g.Nodes[root].Op != Field {
		return []int{root}
	}
	if lists.complete == nil {
		lists.complete = make(map[int][]int)
	}
	saved := lists.complete
	if inputs := saved[root]; inputs != nil {
		return inputs
	}
	inputs := lengthBuffer()
	// Each visit returns the earliest input position it depends on.
	// An earlier operand can already have contributed some of the leaves.
	first := make(map[int]int)
	budget := 0
	repeat, largest := -1, 0
	record := true
	var visit func(int) int
	visit = func(i int) int {
		if pos, ok := first[i]; ok {
			return pos
		}
		// Each new node pays for one cached entry. Following edges can
		// restore the budget even before we reach another distinct input.
		budget++
		start := len(inputs)
		pos := start
		n := &g.Nodes[i]
		if n.Op != Field {
			inputs = append(inputs, i)
		} else if leaves := saved[i]; leaves != nil && budget >= 0 {
			// The left operand's complete list is an exact prefix. If
			// already visited, retain its earliest position and skip it.
			if len(leaves) > 2 && start >= 2 {
				from := g.LengthBase(n.From)
				if prev, ok := first[from]; ok {
					pos = prev
					leaves = leaves[len(saved[from]):]
				}
			}
			// Only the last expansion can exceed the total node count,
			// by at most one list of distinct inputs.
			budget -= len(leaves)
			for _, j := range leaves {
				pos = min(pos, visit(j))
			}
		} else {
			// Every nontrivial length base joins two distinct bases.
			before := len(first)
			left := visit(g.LengthBase(n.From))
			pos = min(left, visit(g.LengthBase(n.Other)))
			if record && leaves == nil {
				if pos == start {
					saved[i] = inputs[start:len(inputs):len(inputs)]
				} else if lists.repeated(i, len(g.Nodes)) {
					// Prefer the operand that visited the most new nodes.
					// A small, later overlap need not displace a long chain.
					if size := len(first) - before; size >= largest {
						repeat, largest = i, size
					}
				}
			}
		}
		first[i] = pos
		return pos
	}
	visit(root)
	result := inputs
	if repeat >= 0 {
		// Recover one recurring operand in isolation. A single extra
		// walk bounds the work even when many prefixes overlap.
		clear(first)
		inputs, budget = lengthBuffer(), 0
		record = false // Read saved lists, but retain only the recovered root.
		visit(repeat)
		saved[repeat] = inputs
	}
	return result
}

// A join of distinct bases has at least two inputs. If both operands
// had just the same single input, they would inherit its base.
func lengthBuffer() []int {
	return make([]int, 0, 2)
}

// FieldOps returns the inputs and a topological order of the operations
// needed to compute root. Already bound expressions count as inputs.
func (g Graph) FieldOps(root int, bound map[int]bool) ([]int, []int) {
	return g.AppendFieldOps(nil, nil, root, bound)
}

// AppendFieldOps lets the planner reuse both lists when a cut changes.
func (g Graph) AppendFieldOps(inputs, ops []int, root int, bound map[int]bool) ([]int, []int) {
	seen := make(map[int]bool)
	var visit func(int)
	visit = func(i int) {
		if i < 0 || seen[i] {
			return
		}
		seen[i] = true
		n := &g.Nodes[i]
		if n.Op != Field || bound[i] {
			inputs = append(inputs, i)
			return
		}
		visit(n.From)
		if !n.Parameter {
			visit(n.Other)
		}
		ops = append(ops, i)
	}
	visit(root)
	return inputs, ops
}

func Len(x Value[[]uint32]) Value[uint32] {
	e := x.event
	e.check(location(2))
	n := Node{Op: Length, Place: CPU, From: x.id, Other: -1}
	base := e.b.LengthBase(x.id)
	src := &e.b.Nodes[base]
	switch {
	case src.Op == Field:
		n.origin = e.b.lastLen
		e.b.lastLen = len(e.b.Nodes)
	case src.origin == 0:
		// The first count of an input or guard owns its singleton list.
		// Its index is positive because it follows the input.
		src.origin = len(e.b.Nodes)
		n.Domain = []int{base}
	default:
		n.Domain = e.b.Nodes[src.origin].Domain
	}
	return appendNode[uint32](e, n)
}

// Distinct operands may still inherit the same length.
func (n *Node) joinsFields() bool {
	return n.Other >= 0 && !n.Parameter && n.From != n.Other
}

func (n *Node) inheritsLength() bool {
	return n.origin < 0
}

// LengthBase returns the input, guard or binary join that determines
// the field's ordered set of length inputs.
func (g Graph) LengthBase(i int) int {
	if origin := g.Nodes[i].origin; origin < 0 {
		return ^origin
	}
	return i
}

// A field records a representative Len request. Its count starts at one
// and grows when a different request arrives. A negative count reserves
// the list. A Len records the one extra list it covers and counts how
// many fields have forwarded its request to their operands.
type lengthUse struct {
	request int
	count   int
}

const requiredList = -1

func (g Graph) lengthUses() []lengthUse {
	// Every field and Len follows an input, so slot zero is free.
	uses := make([]lengthUse, len(g.Nodes))
	reach := func(j, r int) {
		v := &uses[j]
		if g.Nodes[j].Op != Field || v.count == requiredList || v.request == r {
			return
		}
		if v.request == 0 {
			v.request, v.count = r, 1
			return
		}
		// Prefer the more local request. Otherwise a single Len over
		// all layers can hide their separate uses of a common operand.
		// Both requests remain eligible to cover this field's list.
		if uses[r].count < uses[v.request].count {
			v.request, r = r, v.request
		}
		if v.count < 0 {
			v.count--
			return
		}
		v.count++

		// Both requests need all of j's inputs. Prefer a free slot,
		// then displace a less shared field so that local reservations
		// cannot crowd out a common operand.
		a, b := &uses[v.request], &uses[r]
		if uses[a.request].count < uses[b.request].count {
			a = b
		}
		prev := &uses[a.request]
		if prev.count <= -v.count {
			return
		}
		// A later direct Len may already require the previous list.
		if prev.count < requiredList {
			prev.count = -prev.count
		}
		a.request = j
		v.count = -v.count
	}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		n := &g.Nodes[i]
		if n.Op == Length && n.Domain == nil {
			uses[n.From] = lengthUse{request: i, count: requiredList}
			continue
		}
		v := &uses[i]
		if n.Op != Field || v.request == 0 {
			continue
		}
		inherited := n.inheritsLength()
		if v.count == requiredList && inherited {
			if g.Nodes[n.From].Op == Field {
				uses[n.From] = *v
			}
			continue
		}
		uses[v.request].count++
		reach(n.From, v.request)
		if !inherited {
			reach(n.Other, v.request)
		}
	}
	return uses
}

// Resolve counts after Build, when all point projections are complete.
func (b *builder) linkLengths() {
	// Every unresolved count follows its field, so zero ends the list.
	last := b.lastLen
	base := b.LengthBase(b.Nodes[last].From)
	for i := b.Nodes[last].origin; i != 0; i = b.Nodes[i].origin {
		if b.LengthBase(b.Nodes[i].From) != base {
			// Later declarations cannot contribute to any of these counts.
			g := b.Graph
			g.Nodes = g.Nodes[:last+1]
			g.linkLengthGroups()
			return
		}
	}
	// Counts in different events can share the same list of inputs.
	inputs := b.lengthList(base)
	for i := last; i != 0; {
		n := &b.Nodes[i]
		n.Domain = inputs
		i, n.origin = n.origin, 0
	}
}

// Only the builder can visit these nodes now. Inputs, guards and fields
// have no Domain, so an empty list marks a visit without a separate map.
// Retrace the same edges to clear just those marks.
func (b *builder) lengthList(base int) []int {
	inputs := lengthBuffer()
	var walk func(int, bool)
	walk = func(i int, mark bool) {
		n := &b.Nodes[i]
		if (n.Domain != nil) == mark {
			return
		}
		if mark {
			n.Domain = []int{}
		} else {
			n.Domain = nil
		}
		if n.Op == Field {
			// An inherited field has already been replaced by its base.
			walk(b.LengthBase(n.From), mark)
			walk(b.LengthBase(n.Other), mark)
		} else if mark {
			inputs = append(inputs, i)
		}
	}
	walk(base, true)
	walk(base, false)
	return inputs
}

func (g Graph) linkLengthGroups() {
	uses := g.lengthUses()
	for i := range g.Nodes {
		n := &g.Nodes[i]
		switch {
		case n.Op == Length && n.Domain == nil:
			// Each requested field precedes its counts.
			n.Domain = g.Nodes[n.From].Domain
			n.origin = 0
		case n.Op == Field && uses[i].count < 0:
			g.lengthInputs(i, uses)
		}
	}
	// Only the counts keep their lists after linking.
	for i := range g.Nodes {
		if g.Nodes[i].Op == Field {
			g.Nodes[i].Domain = nil
		}
	}
}

func (g Graph) lengthInputs(i int, uses []lengthUse) []int {
	n := &g.Nodes[i]
	if n.Op != Field {
		return []int{i}
	}
	if n.Domain == nil {
		if n.inheritsLength() {
			n.Domain = g.lengthInputs(n.From, uses)
		} else {
			n.Domain = g.lengthLeaves(i, uses)
		}
	}
	return n.Domain
}

// All operands have consumed their reservations. Reuse their request
// slots for negative walk IDs, which cannot match a field request.
func (g Graph) lengthLeaves(root int, uses []lengthUse) []int {
	inputs := lengthBuffer()
	var visit func(int)
	visit = func(i int) {
		if uses[i].request == -root {
			return
		}
		uses[i].request = -root
		n := &g.Nodes[i]
		switch {
		case n.Op != Field:
			inputs = append(inputs, i)
		case n.Domain != nil:
			for _, leaf := range n.Domain {
				visit(leaf)
			}
		default:
			visit(n.From)
			if !n.inheritsLength() {
				visit(n.Other)
			}
		}
	}
	visit(root)
	return inputs
}

// The table belongs to one build. Its entries are declarations, never
// sampled words or buffers from a particular occurrence.
type point struct{ event, field, index int }

func At(words Value[[]uint32], index Value[uint32]) Value[uint32] {
	at := location(2)
	e := join(words.event, index.event, at)
	if e.b.Nodes[index.id].Pending {
		e.pendingOperand(at, "At", "word index", index.id, words.id)
	}
	if e.b.points == nil {
		e.b.points = make(map[point]int)
	}
	return Value[uint32]{event: e, id: e.project(words.id, index.id)}
}

// A deferred result still needs its index or shared parameter at entry.
func (e Event) pendingOperand(at, op, operand string, id, point int) {
	path := e.b.EventLabel(e.id)
	if err := e.b.checkTextureAccess(e.id, id, point); err != nil {
		fail(at, "%s in %s: %v", op, path, err)
	}
	var advice string
	if owner := e.b.Nodes[id].Event; owner == e.id {
		advice = "Use After to wait for the " + operand + " in a new child. Pass the returned handle to " + op + " and consume the result there."
	} else if gate, ok := e.b.RequiringEvent(e.id, id); ok {
		advice = "Use the ready handle returned by Require or After for " + e.b.EventLabel(gate) + "."
	} else {
		advice = "For the " + operand + " from " + e.b.EventLabel(owner) + ", call Require on " + path + " and pass the returned handle to " + op + "."
	}
	fail(at, "%s in %s: %s must be ready on the CPU.\n  %s", op, path, operand, advice)
}

// Keep the event of the entire selection while descending through a
// field. Two operands can belong to ancestors of the actual probe.
func (e Event) project(id, index int) int {
	key := point{e.id, id, index}
	if v, ok := e.b.points[key]; ok {
		return v
	}
	n := e.b.Nodes[id]
	if n.Op == Field && n.Bulk == "" {
		n.From = e.project(n.From, index)
		if n.Parameter {
			// Keep the scalar operand and its typed evaluator unchanged.
			n.Parameter, n.Apply = false, nil
		} else if n.Indexed {
			n.From, n.Other, n.Indexed = index, n.From, false
		} else if n.Other >= 0 {
			if right := e.b.FieldOrigin(n.Other); !n.inheritsLength() && n.origin != right {
				n.Domain = []int{n.origin, right}
			}
			n.Other = e.project(n.Other, index)
		}
		n.Op, n.Place, n.origin = Scalar, CPU, 0
		// Only the selected scalar crosses into the general evaluator.
		if word := n.Word; word != nil {
			n.Word = nil
			n.Eval = func(a, b any) any {
				y, _ := b.(uint32)
				return word(a.(uint32), y)
			}
		}
	} else {
		// A collective supplies the selected word from its own result.
		n = Node{Op: Index, From: id, Other: index, Place: CPU}
	}
	v := appendNode[uint32](e, n).id
	e.b.points[key] = v
	return v
}

// DomainOp names the operation that requires equal lengths. A count
// follows its length base. A field step names the actual join it runs.
func (g Graph) DomainOp(id int) string {
	if n := &g.Nodes[id]; n.Op == Length || n.Op == Field && !n.joinsFields() {
		id = g.LengthBase(n.From)
	}
	if kind := g.Nodes[id].Bulk; kind != "" {
		return kind
	}
	return "Zip"
}

// BindFieldOrigin runs in declaration order during construction and
// again when the compiler loads the graph.
func (g *Graph) BindFieldOrigin(i int) {
	if n := &g.Nodes[i]; n.Op == Field {
		n.origin = g.fieldRef(n)
	}
}

// Equal bases share the entire ordered input list. Equal first leaves
// alone do not suffice. Complement the base to distinguish it from a leaf.
func (g *Graph) fieldRef(n *Node) int {
	left := g.LengthBase(n.From)
	if !n.joinsFields() || left == g.LengthBase(n.Other) {
		return ^left
	}
	return g.firstLeaf(left)
}

// FieldOrigin gives the first original loan or guard of an expression.
// Its extent supplies the bounds for every selection. Other operands
// still need their own equality checks.
func (g Graph) FieldOrigin(id int) int {
	return g.firstLeaf(g.LengthBase(id))
}

func (g Graph) firstLeaf(id int) int {
	if n := &g.Nodes[id]; n.Op == Field {
		return n.origin
	}
	return id
}

// A collective is a materialization boundary in the pointwise DAG.
// Parallel compaction needs a destination per element. On the CPU
// one running offset suffices, so keep the mask as the second operand.
func Bulk(kind string, x, y Value[[]uint32]) Value[[]uint32] {
	e := join(x.event, y.event, location(2))
	n := Node{Op: Field, From: x.id, Other: y.id, Bulk: kind}
	switch kind {
	case "Rank":
		return Value[[]uint32]{event: e, id: e.rank(x.id)}
	case "Scan":
		n.Other = -1
	case "Compact":
		if e.b.Nodes[x.id].Pending || e.b.Nodes[y.id].Pending {
			n.Other = e.rank(y.id)
		}
	}
	return appendNode[[]uint32](e, n)
}

// Compactions of different fields can share the same positions. Keep
// the rank local to the event that combines the mask and the data.
func (e Event) rank(mask int) int {
	key := [2]int{e.id, mask}
	if id, ok := e.b.ranks[key]; ok {
		return id
	}
	if e.b.ranks == nil {
		e.b.ranks = make(map[[2]int]int)
	}
	id := appendNode[[]uint32](e, Node{Op: Field, From: mask, Other: -1, Bulk: "Rank"}).id
	e.b.ranks[key] = id
	return id
}
