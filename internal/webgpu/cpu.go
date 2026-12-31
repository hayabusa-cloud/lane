// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// CPU scratch and memo tables belong to one create call. Each field
// loop runs synchronously over typed arrays and pure kernels. The prefix
// length determines which roots are live, so no loop needs to clear them.
func cpuStorage(s *strings.Builder, p plan.Plan) memoBlocks {
	blocks := p.MemoBlocks()
	var roots bool
	for _, b := range p.Events {
		for _, i := range b.Prefix {
			if n := &p.Graph.Nodes[i]; n.Op == program.ReduceTree {
				if n.Endpoint() != "" {
					continue
				}
				if n.Memo {
					fmt.Fprintf(s, "  let tree%d;\n", i)
				} else if !roots {
					// One slot per bit of a JavaScript safe integer.
					s.WriteString("  const roots = new Uint32Array(53);\n")
					roots = true
				}
				continue
			}
			m := blocks[i]
			if m == nil || i != m.Root {
				continue
			}
			// All scalar keys are primitives, so undefined marks an empty slot.
			fmt.Fprintf(s, "  let memo%d", i)
			for _, k := range m.Keys {
				fmt.Fprintf(s, ", key%d_%d", i, k)
			}
			for _, j := range m.Args {
				if blocks[j] == m {
					fmt.Fprintf(s, ", key%d_%d", i, j)
				}
			}
			s.WriteString(";\n")
		}
	}
	return blocks
}

// A true entry stops FieldOps at an earlier local result or a private
// ancestor array. A false entry asks the next loop to save the words.
type cpuSnapshots map[int]bool

// Collectives and private publications are bound at their owner. Only
// descendants can name them, so all handlers can share one table.
func (snapshots cpuSnapshots) endEvent(g program.Graph, b plan.Batch, owners fieldOwners) {
	if len(snapshots) == 0 {
		return
	}
	forget := func(i int) {
		if i >= 0 && g.Nodes[i].Bulk == "" && owners.last[i].Port() >= 0 {
			delete(snapshots, i)
		}
	}
	// A local recipient can overwrite a moved array.
	for _, i := range b.Snapshots {
		forget(i)
	}
	// A collective can also save an ancestor expression for Gather or
	// another loop. That temporary belongs only to this handler.
	for _, i := range b.Prefix {
		if n := &g.Nodes[i]; n.Bulk != "" {
			forget(n.From)
			forget(n.Other)
		}
	}
}

// Read a property exactly once. Initial CPU state and ordinary input
// admission use identical conversions, including float32 rounding.
// A nonempty count names the field length to bind at entry.
func bindSource(s *strings.Builder, p plan.Plan, i int, v, count, source, indent string) {
	g := p.Graph
	n := g.Nodes[i]
	raw := v
	if n.Shape == program.Word || n.Shape == program.Float {
		raw = "raw" + strconv.Itoa(i)
	}
	writeText(s, indent, "const ", raw, " = ", source, ";\n")
	label := g.OperandLabel(i)
	want := p.InputType(i)
	var bad string
	switch {
	case n.Texture:
		const shape = "!%[1]s || %[1]s.format !== 'r32uint' || %[1]s.dimension !== '2d' || %[1]s.sampleCount !== 1 || %[1]s.depthOrArrayLayers !== 1"
		check := shape
		if p.Usage[i]&plan.Copy != 0 {
			check = shape + " || !(%[1]s.usage & GPUTextureUsage.COPY_SRC)"
		}
		bad = fmt.Sprintf(check, v)
	case n.Shape == program.Words && n.Place == program.GPU:
		bad = "!" + v
		for _, flag := range p.Usage[i].Flags() {
			bad += " || !(" + v + ".usage & GPUBufferUsage." + flag + ")"
		}
		bad += " || " + v + ".mapState !== 'unmapped'"
		if count == "" {
			bad += " || " + v + ".size % 4 !== 0"
		} else {
			// Read size only after the other checks pass. A whole number
			// of words also establishes the required byte alignment.
			writeText(s, indent, "const ", count, " = ", bad, " ? NaN : ", v, ".size / 4;\n")
			bad = "!Number.isInteger(" + count + ")"
		}
		want = "unmapped word-aligned GPUBuffer with " + want
	case n.Shape == program.Words:
		bad = "arrayType.call(" + v + ") !== 'Uint32Array'"
	case n.Shape == program.Float:
		msg := quoted("expected finite float32 for " + label)
		writeText(s, indent, "if (!Number.isFinite(", raw, ")) throw new TypeError(", msg, ");\n")
		writeText(s, indent, "const ", v, " = Math.fround(", raw, ");\n")
		bad = "!Number.isFinite(" + v + ")"
	case n.Shape == program.Boolean:
		bad = "typeof " + v + " !== 'boolean'"
	default:
		// Shift only numbers. NaN fails strict equality without coercing
		// the input. Keep the unsigned word so -0 is always delivered as 0.
		writeText(s, indent, "const ", v, " = typeof ", raw, " === 'number' ? ", raw, " >>> 0 : NaN;\n")
		bad = v + " !== " + raw
	}
	msg := quoted("missing or invalid input " + label + " (expected " + want + ")")
	writeText(s, indent, "if (", bad, ") throw new TypeError(", msg, ");\n")
	if count != "" {
		switch {
		case n.Texture:
			writeText(s, indent, "const ", count, " = ", fieldLength(g, i), ";\n")
		case n.Place == program.CPU:
			writeText(s, indent, "const ", count, " = arrayLength.call(", v, ");\n")
		}
	}
}

// Check each input and field extent in declaration order. A computed
// index can require some CPU work before the remaining checks.
func (h *handlers) prefix(s *strings.Builder, sizes domains, snapshots cpuSnapshots, id int, indent string) {
	g, b := h.plan.Graph, h.plan.Events[id]
	order := cpuOrder{
		nodes: g.Nodes, blocks: h.blocks, event: id,
		// Guards come first. The remaining declarations have increasing IDs.
		pending: b.Prefix[len(g.Events[id].Gates):],
		early:   make(map[int]uint64),
		emit:    func(i int) { h.compute(s, snapshots, i, indent) },
	}
	checkIndex := func(n *program.Node) {
		order.need(n.Other)
		indexCheck(s, g, n, indent)
	}
	// A fused field can have a snapshot but no prefix instruction. Check
	// earlier snapshots before reading another input or selecting a word.
	// Intervening Len checks can already prove a field nonempty.
	whole := b.Snapshots
	checkSnapshots := func(before int) {
		for len(whole) > 0 && whole[0] < before {
			sizes.shape(s, g, whole[0], indent)
			whole = whole[1:]
		}
	}
	for _, i := range b.Prefix {
		n := &g.Nodes[i]
		switch n.Op {
		case program.Source:
			checkSnapshots(i)
			var count string
			if _, saved := sizes.counts[i]; n.Shape == program.Words && (n.Place == program.CPU || saved) {
				count = "n" + strconv.Itoa(i)
			}
			bindSource(s, h.plan, i, "v"+strconv.Itoa(i), count, input(g, i), indent)
		case program.Guard:
			// A later count can use the length of this private array.
			if owner, ok := sizes.counts[i]; ok && owner == i {
				fmt.Fprintf(s, "%sconst n%d = %s;\n", indent, i, fieldLength(g, i))
			}
			if n.Shape == program.Words && h.projected[i] != plan.GateOnly {
				sizes.join(g.LengthBase(n.From), i)
			}
		case program.Length, program.Scalar:
			// A projected Zip can supply the index of a later selection.
			h.scalar(s, sizes, i, indent)
		case program.Field:
			sizes.shape(s, g, i, indent)
		case program.ReduceTree:
			sizes.shape(s, g, n.From, indent)
		case program.Index:
			checkSnapshots(i)
			checkIndex(n)
		}
	}
	checkSnapshots(len(g.Nodes))
	bindBuffers(s, g, b, indent)
	h.fieldChecks(s, sizes, id, indent)
	for _, i := range b.Reads {
		if n := &g.Nodes[i]; n.Op == program.Index {
			checkIndex(n)
		}
	}
	order.advance(len(g.Nodes))
}

// cpuOrder schedules one event's ready computations. Field reads stay in plan
// order so each array can be reused after its last read. Only scalar calls
// needed for a bounds check can run ahead of that order.
type cpuOrder struct {
	nodes   []program.Node
	blocks  memoBlocks
	event   int
	pending []int
	early   map[int]uint64 // one bit per scalar, grouped by declaration ID
	emit    func(int)
}

func (o *cpuOrder) emittedEarly(i int) bool {
	return o.early[i/64]&(1<<(i%64)) != 0
}

func (o *cpuOrder) advance(through int) {
	for len(o.pending) > 0 && o.pending[0] <= through {
		i := o.pending[0]
		o.pending = o.pending[1:]
		if !o.emittedEarly(i) {
			o.emit(i)
		}
	}
}

// Sources, lengths, guards and ancestor values are already bound.
func (o *cpuOrder) need(i int) {
	n := &o.nodes[i]
	if n.Event != o.event || len(o.pending) == 0 || i < o.pending[0] || o.emittedEarly(i) {
		return
	}
	switch n.Op {
	case program.Index, program.ReduceTree:
		o.advance(i)
	case program.Scalar:
		if m := o.blocks[i]; m != nil {
			// Private steps stay inside the cache miss branch.
			for _, j := range m.Keys {
				o.need(j)
			}
		} else {
			for j := range n.Dependencies {
				o.need(j)
			}
		}
		o.emit(i)
		o.early[i/64] |= 1 << (i % 64)
	}
}

func (h *handlers) compute(s *strings.Builder, snapshots cpuSnapshots, i int, indent string) {
	g := h.plan.Graph
	n := &g.Nodes[i]
	switch n.Op {
	case program.Source:
		// Bind before a reduction or collective tries to save the same
		// words. A wrapper can retain the input, so it still needs a copy.
		if len(h.owners.next) > 0 && snapshots.needsSave(i) && h.owners.canBorrow(g, i) {
			h.owners.direct = true
			fmt.Fprintf(s, "%sconst snapshot%d = owner?.open === view ? v%d : new Uint32Array(v%d);\n", indent, i, i, i)
			snapshots[i] = true
		}
	case program.Field:
		cpuBulk(s, h.plan, snapshots, i, indent)
	case program.ReduceTree:
		cpuTree(s, g, snapshots, i, indent)
	case program.Index:
		s.WriteString(indent)
		writeNumber(s, "const v", i)
		writeText(s, " = ", snapshots.array(n.From))
		writeNumber(s, "[v", n.Other)
		s.WriteString("];\n")
	case program.Scalar:
		if m := h.blocks[i]; m != nil {
			if i == m.Root {
				memoScalar(s, g, m, indent)
			}
			return
		}
		cpuCall(s, indent, "const v", i, n)
	}
}

func cpuCall(s *strings.Builder, indent, target string, i int, n *program.Node) {
	s.WriteString(indent)
	writeNumber(s, target, i)
	writeNumber(s, " = cpu", n.Site)
	writeNumber(s, "(v", n.From)
	if n.Other >= 0 {
		writeNumber(s, ", v", n.Other)
	}
	s.WriteString(");\n")
}

// Check the leaves first. On a miss, distinct leaves can still produce
// equal arguments. Publish the new keys only after the work succeeds.
func memoScalar(s *strings.Builder, g program.Graph, m *plan.MemoBlock, indent string) {
	miss := func(keys []int, indent string) {
		fmt.Fprintf(s, "%sif (", indent)
		for j, k := range keys {
			if j > 0 {
				s.WriteString(" || ")
			}
			fmt.Fprintf(s, "!Object.is(v%d, key%d_%d)", k, m.Root, k)
		}
		s.WriteString(") {\n")
	}
	inner := indent
	if len(m.Steps) > 0 {
		miss(m.Keys, indent)
		inner += "  "
		for _, j := range m.Steps {
			cpuCall(s, inner, "const v", j, &g.Nodes[j])
		}
	}
	miss(m.Args, inner)
	cpuCall(s, inner, "  memo", m.Root, &g.Nodes[m.Root])
	for _, k := range m.Args {
		fmt.Fprintf(s, "%s  key%d_%d = v%d;\n", inner, m.Root, k, k)
	}
	fmt.Fprintf(s, "%s}\n", inner)
	if len(m.Steps) > 0 {
		for _, k := range m.Keys {
			if !slices.Contains(m.Args, k) {
				fmt.Fprintf(s, "%s  key%d_%d = v%d;\n", indent, m.Root, k, k)
			}
		}
		fmt.Fprintf(s, "%s}\n", indent)
	}
	fmt.Fprintf(s, "%sconst v%d = memo%d;\n", indent, m.Root, m.Root)
}

// A field bound by a gate already refers to the owner's private snapshot.
func readyPrefix(n program.Node) string {
	if n.Shape == program.Words && n.Op != program.Guard {
		return "snapshot"
	}
	return "v"
}

// Collect the distinct publications at compile time. The emitted reaction
// names each batch once, even if several of its slots are required.
type publications struct {
	sources  []string
	bySource map[string]int
}

// A scalar call needs at most two sources. Allocate an index only
// when a child actually waits for many distinct publications.
func (ps *publications) index(name string) int {
	if ps.bySource != nil {
		if i, ok := ps.bySource[name]; ok {
			return i
		}
	} else if k := slices.Index(ps.sources, name); k >= 0 {
		return k
	} else if len(ps.sources) == 8 {
		ps.bySource = make(map[string]int, len(ps.sources)+1)
		for i, src := range ps.sources {
			ps.bySource[src] = i
		}
	}
	i := len(ps.sources)
	if ps.bySource != nil {
		ps.bySource[name] = i
	}
	ps.sources = append(ps.sources, name)
	return i
}

func (ps publications) join() string {
	if len(ps.sources) == 1 {
		return ps.sources[0]
	}
	return "Promise.all([" + strings.Join(ps.sources, ", ") + "])"
}

// One reaction installs all pending values. No supported value equals
// undefined. A child that reads none of them needs just a success bit.
func (h *handlers) checkAdmission(s *strings.Builder, id int, indent string) {
	g := h.plan.Graph
	gates := g.Events[id].Gates
	var check string
	for _, gate := range gates {
		if !g.Nodes[g.Nodes[gate].From].Pending {
			continue
		}
		if h.projected[gate] == plan.GateValue {
			check = "v" + strconv.Itoa(gate) + " === undefined"
			break
		}
		if check == "" {
			check = "!admitted" + strconv.Itoa(gates[0])
		}
	}
	if check != "" {
		fmt.Fprintf(s, "%sif (%s) throw new Error(%s);\n", indent, check, quoted(g.EventLabel(id)+" is not ready"))
	}
}

// Subscribe to producer outcomes, never cancelable deliveries. A failed
// join leaves every pending slot unbound, including on a later attempt.
func (h *handlers) admission(s *strings.Builder, e program.Trigger, indent string) {
	type binding struct{ gate, group, slot int }
	var bindings []binding
	var ps publications
	p := h.plan
	for _, gate := range e.Gates {
		i := p.Graph.Nodes[gate].From
		n := &p.Graph.Nodes[i]
		use := h.projected[gate]
		if !n.Pending {
			if use == plan.GateValue {
				fmt.Fprintf(s, "%sconst v%d = %s%d;\n", indent, gate, readyPrefix(*n), i)
			}
			continue
		}
		name, slot := source(p, i)
		group := ps.index(name)
		if use == plan.GateValue {
			fmt.Fprintf(s, "%slet v%d;\n", indent, gate)
			bindings = append(bindings, binding{gate, group, slot})
		}
	}
	key := fmt.Sprintf("ready%d[%s]", e.Parent, quoted(e.Name))
	if len(ps.sources) == 0 {
		fmt.Fprintf(s, "%s%s = Promise.resolve();\n", indent, key)
		return
	}
	if len(bindings) == 0 {
		fmt.Fprintf(s, "%slet admitted%d;\n", indent, e.Gates[0])
		fmt.Fprintf(s, "%s%s = %s.then(() => { admitted%d = true; });\n", indent, key, ps.join(), e.Gates[0])
	} else {
		writeText(s, indent, key, " = ", ps.join(), ".then(a => {")
		for _, b := range bindings {
			writeNumber(s, " v", b.gate)
			s.WriteString(" = a")
			if len(ps.sources) > 1 {
				writeNumber(s, "[", b.group)
				s.WriteByte(']')
			}
			writeNumber(s, "[", b.slot)
			s.WriteString("];")
		}
		s.WriteString(" });\n")
	}
	fmt.Fprintf(s, "%s%s.catch(ignore);\n", indent, key)
}

func deferred(s *strings.Builder, p plan.Plan, i int, indent string) {
	n := p.Graph.Nodes[i]
	var ps publications
	operand := func(j int) string {
		if x := p.Graph.Nodes[j]; !x.Pending {
			return readyPrefix(x) + strconv.Itoa(j)
		}
		name, slot := source(p, j)
		param := "a"
		if ps.index(name) != 0 {
			param = "a1"
		}
		return fmt.Sprintf("%s[%d]", param, slot)
	}
	args := operand(n.From)
	if n.Other >= 0 {
		args += ", " + operand(n.Other)
	}
	params := "a"
	if len(ps.sources) == 2 {
		params = "([a, a1])"
	}
	fmt.Fprintf(s, "%sconst deferred%d = %s.then(%s => [cpu%d(%s)]);\n", indent, i, ps.join(), params, n.Site, args)
}
