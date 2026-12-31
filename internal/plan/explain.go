// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

// Explain prints one definition per live value. A named result keeps the
// original placement, slots, pass dependencies and input lifetimes even
// when other results are hidden.
func (p Plan) Explain(filter string) (string, error) {
	g := p.Graph
	only, err := lookup(g, filter)
	if err != nil {
		return "", err
	}
	live := g.Demand(only)
	sources := roundingSources(g, live)
	var s strings.Builder
	if only == nil {
		p.writeTraffic(&s)
		s.WriteByte('\n')
	} else {
		p.result(&s, g.EventLabel(only.Event), only, describe(g, only.Node), sources[only.Node])
	}
	for _, link := range g.Carry {
		u := &g.Uses[link.Port]
		if only == nil || only == u {
			fmt.Fprintf(&s, "carry view/%s into view/%s on the next revision\n", program.Label(u.Name), program.Label(g.Nodes[link.Input].Input))
		}
	}
	blocks := p.MemoBlocks()
	var readers map[int][]int
	var descendantReads bool
	uploads := make(map[[2]int]bool)
	read := publications(g, live, only)
	p.transfers(live, read, func(event, node int) {
		uploads[[2]int{event, node}] = true
	})
	for id, b := range p.Events {
		e := g.Events[id]
		if only != nil && !slices.ContainsFunc(e.Nodes, func(i int) bool { return live[i] }) {
			continue
		}
		path := g.EventLabel(id)
		var phases []bool
		if only == nil {
			b.summary(&s, path)
		} else {
			phases = p.traceStages(&s, path, id, live)
		}
		for _, i := range e.Nodes {
			if live[i] {
				if n := &g.Nodes[i]; readers == nil && n.Op == program.Source && n.Shape == program.Words {
					readers = p.fieldReaders()
				}
				events := readers[i]
				if len(events) > 0 && events[len(events)-1] != id {
					descendantReads = true
				}
				p.definition(&s, path, i, read[i], events)
				if m := blocks[i]; m != nil && m.Root == i && len(m.Steps) > 0 {
					s.WriteString("  skip private scalar kernels")
					for _, j := range m.Steps {
						fmt.Fprintf(&s, " v%d", j)
					}
					s.WriteString(" on equal inputs")
					for _, key := range m.Keys {
						fmt.Fprintf(&s, " v%d", key)
					}
					s.WriteByte('\n')
				}
			}
		}
		p.fieldTraffic(&s, path, id, live, read, phases, uploads)
		traceUploads := func(words []int, buffer string) {
			for slot, j := range words {
				if uploads[[2]int{id, j}] {
					fmt.Fprintf(&s, "  upload v%d once per %s in word %d%s\n", j, path, slot, buffer)
				}
			}
		}
		if !b.SharedParameters && b.Parameters > 0 && len(b.ScalarUploads()) > 0 {
			traceUploads(b.Uploads[:b.Parameters], " of the field parameter buffer")
			traceUploads(b.ScalarUploads(), " of the scalar buffer")
		} else {
			traceUploads(b.Uploads, "")
		}
		if only == nil {
			for _, j := range e.Ports {
				u := &g.Uses[j]
				s.WriteString("  ")
				p.result(&s, path, u, "", sources[u.Node])
			}
		}
	}
	if only != nil && len(g.Uses) > 1 {
		// Demand is no longer needed. Reuse its storage for source identity.
		p.sharedResults(&s, only, live)
	}
	if descendantReads {
		s.WriteString("Input lifetimes apply to every occurrence. Before reuse, rule out further reads, including those by children of closed events.\n")
	}
	return s.String(), nil
}

// A gate preserves its ancestor's answer. Follow the selected result back
// once, then propagate its identity through gates in parent-first order.
func (p Plan) sharedResults(s *strings.Builder, only *program.Port, same []bool) {
	g := p.Graph
	source := only.Node
	for g.Nodes[source].Op == program.Guard {
		source = g.Nodes[source].From
	}
	src := &g.Nodes[source]
	clear(same)
	same[source] = true
	for i := src.Event + 1; i < len(g.Events); i++ {
		for _, gate := range g.Events[i].Gates {
			same[gate] = same[g.Nodes[gate].From]
		}
	}

	what := "value"
	if src.Shape == program.Words {
		what = "snapshot"
	} else if p.Device[source] || src.Op == program.Index && src.Pending {
		what = "word"
	}
	// Port order can interleave events. Share the prefix within each run.
	last := -1
	var prefix string
	for i := range g.Uses {
		u := &g.Uses[i]
		if u == only || !same[u.Node] {
			continue
		}
		if u.Event != last {
			last = u.Event
			prefix = "  share the same " + what + " with " + g.EventLabel(last) + "/"
		}
		s.WriteString(prefix)
		s.WriteString(program.Label(u.Name))
		s.WriteByte('\n')
	}
}

// Full plans refer to the definition by label. A focused trace supplies
// the expression instead. Write both directly into the trace.
func (p *Plan) result(s *strings.Builder, path string, u *program.Port, expr string, r rounding) {
	s.WriteString(path)
	s.WriteByte('/')
	s.WriteString(program.Label(u.Name))
	switch {
	case u.Now:
		s.WriteString(": Now ")
	case p.Graph.Nodes[u.Node].Op == program.Store:
		s.WriteString(": GPU storage ")
	default:
		s.WriteString(": Later ")
	}
	if expr == "" {
		s.WriteByte('v')
		writeDecimal(s, u.Node)
	} else {
		s.WriteString(expr)
	}
	if u.Hops > 0 {
		// The linker counts parent edges. Each edge adds one slash.
		for range u.Hops {
			path = path[:strings.LastIndexByte(path, '/')]
		}
		s.WriteString(", bound to ")
		s.WriteString(path)
		s.WriteString(" (")
		writeDecimal(s, u.Hops)
		s.WriteString(" parent hop")
		s.WriteString(plural(u.Hops))
		s.WriteByte(')')
	}
	if r.op != "" {
		s.WriteString(", check rounding at v")
		writeDecimal(s, r.node)
		s.WriteString(" (")
		s.WriteString(r.op)
		s.WriteByte(')')
	}
	s.WriteByte('\n')
}

func writeDecimal(s *strings.Builder, n int) {
	var digits [20]byte
	s.Write(strconv.AppendInt(digits[:0], int64(n), 10))
}

// Phase zero is the direct submission. In a staged event it contains
// only the independent word copies.
func (p Plan) phase(i int) int {
	if p.Phase == nil {
		return 0
	}
	return p.Phase[i]
}

// A sibling in the same submission can make its predecessors part of the
// result's outcome. Keep those passes without charging the sibling's copies.
func (p Plan) traceStages(s *strings.Builder, path string, event int, live []bool) []bool {
	b := &p.Events[event]
	if len(b.Stages)+len(b.Fields) == 0 {
		return nil
	}
	needed := make([]bool, len(b.Stages)+1)
	for _, ids := range [][]int{b.Nodes, b.Stores, b.Reads} {
		for _, i := range ids {
			if live[i] {
				needed[p.phase(i)] = true
			}
		}
	}
	for k, stage := range slices.Backward(b.Stages) {
		if !needed[k+1] {
			continue
		}
		for _, prior := range stage.Prior {
			needed[prior] = true
		}
	}
	for k, stage := range b.Stages {
		if !needed[k+1] {
			continue
		}
		fmt.Fprintf(s, "  pass %d of %s: ", k+1, path)
		stage.prerequisites(s)
		if len(stage.Outputs) != 0 {
			fmt.Fprintf(s, ", %d-byte map", 4*len(stage.Outputs))
		}
		s.WriteByte('\n')
	}
	return needed
}

func (stage Stage) prerequisites(s *strings.Builder) {
	if len(stage.Wait) == 0 {
		s.WriteString("submits on entry")
	} else {
		s.WriteString("waits for")
		for k, i := range stage.Wait {
			if k > 0 {
				if k == len(stage.Wait)-1 {
					s.WriteString(" and")
				} else {
					s.WriteByte(',')
				}
			}
			fmt.Fprintf(s, " v%d", i)
		}
		s.WriteString(" on the CPU")
	}
	for _, prior := range stage.Prior {
		fmt.Fprintf(s, ", depends on pass %d", prior)
	}
}

// InputType describes the JavaScript value or GPU usage required at admission.
func (p Plan) InputType(i int) string {
	n := p.Graph.Nodes[i]
	switch {
	case n.Texture:
		if p.Usage[i]&Copy == 0 {
			return "r32uint 2D GPUTexture, size only"
		}
		return "r32uint 2D GPUTexture with COPY_SRC"
	case n.Shape == program.Words && n.Place == program.GPU:
		if p.Usage[i] == 0 {
			return "size only"
		}
		return strings.Join(p.Usage[i].Flags(), " | ")
	case n.Place == program.GPU:
		return "STORAGE"
	case n.Shape == program.Words:
		return "Uint32Array"
	case n.Shape == program.Boolean:
		return "boolean"
	case n.Shape == program.Float:
		return "float32"
	default:
		return "uint32"
	}
}

// Scalar inputs come first, then private storage, then destinations.
// Derive these positions from the unfiltered pass, just as for readback slots.
func (p Plan) binding(i int) int {
	n := p.Graph.Nodes[i]
	b := p.Events[n.Event]
	inputs, stores := b.Inputs, b.Stores
	var count int
	if len(b.Stages) > 0 {
		if p.Phase[i] == 0 {
			return -1 // A direct copy has no scalar binding.
		}
		stage := b.Stages[p.Phase[i]-1]
		inputs, stores, count = stage.Inputs, stage.Stores, stage.Bindings()
	} else {
		count = b.Bindings()
	}
	if n.Op == program.Store {
		return count - len(stores) + slices.Index(stores, i)
	}
	// A host-only projection may share its field with a shader input.
	if n.Op == program.ReduceTree && slices.Contains(b.Reads, i) {
		return -1
	}
	return slices.Index(inputs, b.FieldResult(p.Graph, i))
}

func (p Plan) definition(s *strings.Builder, path string, i int, read bool, readers []int) {
	n := p.Graph.Nodes[i]
	b := p.Events[n.Event]
	where := "CPU"
	if p.Device[i] || n.Shape == program.Words && n.Pending {
		where = "GPU"
	}
	fmt.Fprintf(s, "  v%d = ", i)
	input := program.Label(n.Input)
	switch {
	case n.Shape == program.Words && n.Op == program.Source:
		fmt.Fprintf(s, "borrow %s field %s/%s (%s)", where, path, input, p.InputType(i))
		switch {
		case len(readers) == 0:
			s.WriteString(", no word reads")
		case n.GPUInput():
			s.WriteString("\n    keep words through GPU submission at ")
		default:
			s.WriteString("\n    keep words through CPU reads at ")
		}
		for j, event := range readers {
			if j > 0 {
				s.WriteString(", ")
			}
			s.WriteString(p.Graph.EventLabel(event))
		}
	case n.Op == program.Source && p.Device[i]:
		fmt.Fprintf(s, "GPU input %s/%s (%s, binding %d), keep through GPU submission at %s", path, input, p.InputType(i), p.binding(i), path)
	case n.Op == program.Source:
		fmt.Fprintf(s, "CPU input %s/%s (%s)", path, input, p.InputType(i))
	case n.Op == program.Store:
		fmt.Fprintf(s, "store v%d at %s/%s (STORAGE, ", n.From, path, input)
		if n.Shape == program.Words {
			fmt.Fprintf(s, "4*len(v%d) bytes", n.From)
		} else if b.RootStore == i {
			if end := p.Graph.Nodes[n.From].Endpoint(); end != "" {
				fmt.Fprintf(s, "first word written from the %s element", end)
			} else {
				s.WriteString("first word written by the final reduction level")
			}
		} else {
			fmt.Fprintf(s, "binding %d", p.binding(i))
		}
		s.WriteString("), no readback for the receipt")
	case n.Op == program.Guard:
		fmt.Fprintf(s, "v%d ready before admission to %s", n.From, path)
	case n.Op == program.Length:
		fmt.Fprintf(s, "CPU Len(v%d) at %s", n.Domain[0], path)
		if len(n.Domain) > 1 {
			s.WriteString(", check against")
			for _, j := range n.Domain[1:] {
				fmt.Fprintf(s, " v%d", j)
			}
		}
	case n.Op == program.Index:
		fmt.Fprintf(s, "v%d[v%d] at %s", n.From, n.Other, path)
	default:
		name := "kernel"
		switch {
		case n.Place == program.Auto:
			where += " (automatic)"
		case n.Bulk != "":
			name = n.Bulk
		case n.Indexed:
			where = "indexed pointwise"
		case n.Parameter:
			where = "parameterized pointwise"
		case n.Op == program.Field:
			where = "pointwise"
		case n.Op == program.ReduceTree:
			where += " ordered reduction"
		}
		if n.Kernel != nil {
			name = n.Kernel.Name
		}
		fmt.Fprintf(s, "%s %s(", where, name)
		if n.Indexed {
			s.WriteString("index, ")
		}
		fmt.Fprintf(s, "v%d", n.From)
		if n.Other >= 0 {
			fmt.Fprintf(s, ", v%d", n.Other)
		}
		s.WriteByte(')')
		if n.Kernel == nil {
			fmt.Fprintf(s, " in %s", path)
		} else if n.Kernel.At != "" {
			fmt.Fprintf(s, " at %s", n.Kernel.At)
		}
		if n.Cost != nil {
			fmt.Fprintf(s, ", price CPU %d GPU %d", n.Cost.CPU, n.Cost.GPU)
		}
		switch {
		case n.Op == program.ReduceTree && !p.Device[i]:
			if end := n.Endpoint(); end != "" {
				fmt.Fprintf(s, ", use the %s word of v%d", end, n.From)
			} else if n.Memo {
				s.WriteString(", compare field words and reuse unchanged subtrees")
			} else {
				s.WriteString(", reuse the shared scratch array")
			}
		case n.Memo:
			s.WriteString(", reuse last equal arguments")
		}
		if j, ok := p.Reuse(i); ok {
			fmt.Fprintf(s, ", reuse the array of v%d", j)
		}
		// After At projects a Zip, the operands are words. Domain
		// retains one field from each side of the length requirement.
		fields := n.Domain
		if n.Op == program.Field && !n.Parameter && n.Other >= 0 && n.From != n.Other {
			fields = []int{n.From, n.Other}
		}
		if len(fields) == 2 {
			fmt.Fprintf(s, ", %s requires len(v%d) = len(v%d)", p.Graph.DomainOp(i), fields[0], fields[1])
		}
	}

	if n.Op == program.ReduceTree && p.Device[i] {
		slot := p.binding(i)
		direct := b.FieldResult(p.Graph, i) != i
		switch {
		case direct && slot >= 0:
			fmt.Fprintf(s, ", read the %s word of v%d at binding %d", n.Endpoint(), n.From, slot)
		case direct:
			fmt.Fprintf(s, ", copy the %s word of v%d directly", n.Endpoint(), n.From)
		case slot >= 0:
			fmt.Fprintf(s, ", scalar binding %d", slot)
		}
	}
	bytes := b.DirectBytes()
	if phase := p.phase(i); phase > 0 {
		stage := b.Stages[phase-1]
		bytes = 4 * len(stage.Outputs)
		fmt.Fprintf(s, ", pass %d of %s", phase, path)
		if n.Op == program.Store && len(stage.Wait) > 0 {
			s.WriteString("\n  If you cancel this delayed store receipt, await done before reusing the buffer.")
		}
	}
	s.WriteByte('\n')
	if n.Op == program.Store && n.Shape != program.Words && bytes > 0 {
		fmt.Fprintf(s, "  The receipt shares the outcome of the %d-byte map.\n", bytes)
	}
	if read && n.Shape != program.Words {
		fmt.Fprintf(s, "  copy 4 bytes for v%d once per %s, decode word %d (%d bytes in one map)\n", i, path, p.Slot[i], bytes)
	}
	if n.Op == program.Index && n.Pending {
		if p.Graph.Nodes[n.From].Texture {
			fmt.Fprintf(s, "  copy 4 bytes from texel v%d of v%d once per %s, decode word %d (%d bytes in one map)\n", n.Other, n.From, path, p.Slot[i], bytes)
			return
		}
		fmt.Fprintf(s, "  copy 4 bytes from offset 4*v%d of v%d once per %s, decode word %d (%d bytes in one map)\n", n.Other, n.From, path, p.Slot[i], bytes)
	}
}
