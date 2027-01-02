// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// A failed advance must retire every submitted job before admitting a
// retry. Even a single job can outlive a canceled successor delivery.
func needsDone(p plan.Plan, id int) bool {
	b := p.Events[id]
	if len(b.Stages) != 0 {
		return true
	}
	if id != 0 || len(p.Graph.Carry) == 0 {
		return false
	}
	return hasFieldJobs(b) || b.Bytes() != 0 || len(b.Stores) != 0
}

func hasFieldJobs(b plan.Batch) bool {
	return len(b.FieldUploads)+len(b.Passes)+len(b.FieldReads) != 0
}

// Only live sources and store destinations read the caller's inputs.
// A child can run both CPU and GPU work on inherited values alone.
func needsInputs(g program.Graph, b plan.Batch) bool {
	if b.RootStore != 0 || len(b.Stores) != 0 {
		return true
	}
	for _, ids := range [][]int{b.Prefix, b.Inputs, b.Fields} {
		for _, i := range ids {
			if g.Nodes[i].Input != "" {
				return true
			}
		}
	}
	return false
}

// A single direct call evaluates all its arguments before it issues work.
// Otherwise a later getter could throw after an earlier job has started,
// leaving the caller without an occurrence to track its completion.
func inlineBuffers(b plan.Batch) bool {
	return len(b.Stages) == 0 && !hasFieldJobs(b)
}

func buffer(g program.Graph, b plan.Batch, i int) string {
	n := &g.Nodes[i]
	if n.Bulk != "" {
		return "part" + strconv.Itoa(i) + ".buffer"
	}
	if n.Op == program.ReduceTree {
		return "fieldResult" + strconv.Itoa(i) + ".buffer"
	}
	if inlineBuffers(b) {
		return input(g, i)
	}
	if n.Op == program.Store {
		return "target" + strconv.Itoa(i)
	}
	return "v" + strconv.Itoa(i)
}

// The prefix already bound field sources. Reduction roots are private
// results of field passes, so only external bindings remain here.
func bindBuffers(s *strings.Builder, g program.Graph, b plan.Batch, indent string) {
	if inlineBuffers(b) {
		return
	}
	bind := func(i int) {
		fmt.Fprintf(s, "%sconst %s = %s;\n", indent, buffer(g, b, i), input(g, i))
	}
	for _, ids := range [][]int{b.Inputs, b.Stores, b.Fields} {
		for _, i := range ids {
			switch g.Nodes[i].Op {
			case program.Source, program.Store:
				bind(i)
			}
		}
	}
	if b.RootStore != 0 {
		bind(b.RootStore)
	}
}

type memoBlocks map[int]*plan.MemoBlock

// All handlers share the compiled plan and the same device runtime.
// Domain checks and available snapshots follow one event path.
type handlers struct {
	plan      plan.Plan
	owners    fieldOwners
	features  features
	blocks    memoBlocks
	projected []plan.GateUse
	observed  []bool
	decoders  map[readbackLayout]string
	helpers   *strings.Builder
	scope     *captures
	lifted    fragments
}

// A private publication needs a fallback only when its first observer
// can arrive in a later event. Return nil when nothing can escape.
func (h *handlers) localObservers(id int) []bool {
	g, b := h.plan.Graph, h.plan.Events[id]
	e := &g.Events[id]
	if len(e.Children) == 0 || b.DirectBytes() == 0 && len(b.FieldReads)+len(b.Suffix) == 0 {
		return nil
	}
	// Each declaration has one owner. Mark only subscriptions installed
	// by that owner, so the table can serve the entire module.
	if h.observed == nil {
		h.observed = make([]bool, len(g.Nodes))
	}
	observe := func(i int) {
		if g.Nodes[i].Event == id {
			h.observed[i] = true
		}
	}
	for _, j := range e.Ports {
		observe(g.Uses[j].Node)
	}
	// A gate subscribes in the parent, even if the child never opens.
	for _, child := range e.Children {
		for _, gate := range g.Events[child].Gates {
			observe(g.Nodes[gate].From)
		}
	}
	for _, i := range b.Suffix {
		for j := range g.Nodes[i].Dependencies {
			observe(j)
		}
	}
	for _, i := range b.Uploads {
		observe(i)
	}
	return h.observed
}

func (h *handlers) event(s *strings.Builder, sizes domains, snapshots cpuSnapshots, id, depth int, indent string) {
	p, owners := h.plan, h.owners
	g, b := p.Graph, p.Events[id]
	e := g.Events[id]
	if h.scope != nil {
		h.capture(id, sizes, snapshots)
	}
	if id != 0 && needsInputs(g, b) {
		fmt.Fprintf(s, "%sinputs ??= {};\n", indent)
	}
	for _, i := range b.Snapshots {
		if _, needed := owners.last[i]; needed && !g.Nodes[i].Pending {
			snapshots[i] = false
		}
	}
	snapshots.shareOperands(g, b)
	h.prefix(s, sizes, snapshots, id, indent)
	done := needsDone(p, id)
	local := h.localObservers(id)
	jobs, retained := h.fieldCalls(s, snapshots, id, indent, done, local)
	if len(b.Stages) > 0 && len(b.Reads) > 0 {
		jobs = append(jobs, h.submit(s, id, 0, indent, local))
	}
	if len(b.Memory) > 0 {
		h.stages(s, id, indent, jobs)
	} else {
		// Independent passes need only the direct submission runtime.
		for k := range b.Stages {
			jobs = append(jobs, h.submit(s, id, k+1, indent, local))
		}
		if len(b.Stages) == 0 && (b.Bytes() != 0 || len(b.Stores) > 0) {
			job := h.submit(s, id, 0, indent, local)
			if done {
				jobs = append(jobs, job)
			}
		}
		if len(jobs) == 1 {
			fmt.Fprintf(s, "%sconst done%d = %s.then(ignore, ignore);\n", indent, id, jobs[0])
		} else if len(jobs) > 1 {
			h.joinJobs(s, id, indent, jobs, "ignore")
		}
	}
	// Every input stage submits on entry, even if later stages must wait.
	if b.Parameters > 0 && !b.ResidentParameters() {
		fmt.Fprintf(s, "%sparams%d.buffer?.destroy();\n", indent, id)
	}
	for _, i := range retained {
		fmt.Fprintf(s, "%spart%d.buffer?.destroy();\n", indent, i)
	}
	for _, pass := range b.Passes {
		i := pass.Output
		if g.Nodes[i].Op == program.ReduceTree && b.RootStore == 0 {
			fmt.Fprintf(s, "%sfieldResult%d.buffer?.destroy();\n", indent, i)
		}
	}
	if len(b.Memory) == 0 {
		for _, i := range b.Suffix {
			deferred(s, p, i, indent)
		}
	}
	if local != nil {
		for _, i := range b.Suffix {
			if !local[i] {
				fmt.Fprintf(s, "%sdeferred%d.catch(ignore);\n", indent, i)
			}
		}
	}
	gated := false
	for _, child := range e.Children {
		c := g.Events[child]
		if len(c.Gates) == 0 {
			continue
		}
		if !gated {
			fmt.Fprintf(s, "%sconst ready%d = Object.create(null);\n", indent, id)
			gated = true
		}
		h.admission(s, c, indent)
	}
	if gated {
		fmt.Fprintf(s, "%sObject.freeze(ready%d);\n", indent, id)
	}
	h.results(s, id, indent)
	if h.features.Children {
		snapshots.endEvent(g, b, owners)
		if len(e.Children) > 0 {
			h.children(s, sizes, snapshots, e.Children, depth+1, indent)
		} else if done {
			s.WriteString(", undefined")
		}
	}
	if gated {
		fmt.Fprintf(s, ", ready%d", id)
	} else if done && h.features.Gates {
		s.WriteString(", undefined")
	}
	if done {
		fmt.Fprintf(s, ", done%d", id)
	}
	s.WriteString(");\n")
}

// Local cleanup waits for every physical job, even if publication failed.
func (h *handlers) joinJobs(s *strings.Builder, id int, indent string, jobs []string, release string) {
	h.features.settle = true
	s.WriteString(indent)
	writeNumber(s, "const done", id)
	s.WriteString(" = settle([")
	for i, job := range jobs {
		if i > 0 {
			s.WriteString(", ")
		}
		s.WriteString(job)
	}
	writeText(s, "]).then(", release, ");\n")
}

func (h *handlers) children(s *strings.Builder, sizes domains, snapshots cpuSnapshots, children []int, depth int, indent string) {
	g := h.plan.Graph
	s.WriteString(", (name, inputs) => {\n")
	fmt.Fprintf(s, "%s  switch (name) {\n", indent)
	// Restore the parent's checks before each sibling. The last child
	// continues in the enclosing scope, including any pending restore.
	branch := sizes.fork()
	// Large switches can exhaust the JavaScript stack on entry. Once
	// the inline cases reach 1 MiB, give each subsequent handler its
	// own synchronous function without changing child admission.
	const inlineBytes = 1 << 20
	// A chain of first children never spends the sibling budget. Bound
	// lexical nesting separately, including when loading the module.
	const inlineDepth = 32
	start := s.Len()
	for k, child := range children {
		separate := s.Len()-start >= inlineBytes
		fmt.Fprintf(s, "%s    case %s: ", indent, quoted(g.Events[child].Name))
		if separate {
			s.WriteString("return (inputs => ")
		}
		s.WriteString("{\n")
		path := sizes
		if k+1 < len(children) {
			path = branch
		}
		inner := indent + "      "
		h.checkAdmission(s, child, inner)
		if depth == inlineDepth {
			h.lift(s, path, snapshots, child, inner)
		} else {
			h.event(s, path, snapshots, child, depth, inner)
		}
		if k+1 < len(children) {
			branch.restore()
		}
		s.WriteString(indent)
		s.WriteString("    }")
		if separate {
			s.WriteString(")(inputs);")
		}
		s.WriteByte('\n')
	}
	fmt.Fprintf(s, "%s    default: throw new RangeError('unknown child ' + name);\n%s  }\n%s}", indent, indent, indent)
}

// The compiler knows the batch and word of every pending value.
func source(p plan.Plan, i int) (string, int) {
	n := p.Graph.Nodes[i]
	if n.Op == program.Store && (n.Shape == program.Words || p.Events[n.Event].RootStore == i) {
		return fmt.Sprintf("fieldResult%d", i), 0
	}
	if n.Shape == program.Words {
		return fmt.Sprintf("snapshot%d", i), 0
	}
	if p.Phase != nil && p.Phase[i] > 0 {
		return stageName(n.Event, p.Phase[i]), p.Slot[i]
	}
	if p.Device[i] || n.Op == program.Index {
		return "batch" + strconv.Itoa(n.Event), p.Slot[i]
	}
	return "deferred" + strconv.Itoa(i), 0
}

// A snapshot can move to its last local recipient. Now assignments finish
// before Later callbacks, which run in registration order for one publication.
// A repeatable child that reads the snapshot keeps it private.
type fieldOwners struct {
	last   map[int]plan.Recipient
	next   map[int]int // field to one port that supplies the next revision
	direct bool        // a snapshot can reuse a private input on direct advance
}

func nextFields(g program.Graph) map[int]int {
	var next map[int]int
	// Several bindings can use the same producer. Stage it once through
	// one of their ports. Each port still participates in the join.
	for _, c := range g.Carry {
		n := g.Nodes[c.Input]
		if n.Shape == program.Words && !n.GPUInput() {
			if next == nil {
				next = make(map[int]int)
			}
			next[g.Uses[c.Port].Node] = c.Port
		}
	}
	return next
}

// A carried input can serve as its own snapshot only if every writable
// delivery copies it. A final local recipient can otherwise take the array.
func (owners fieldOwners) canBorrow(g program.Graph, i int) bool {
	_, successor := owners.next[i]
	return (successor || owners.last[i].Port() < 0) && carried(g, i)
}

// A standalone open can move a snapshot to its last local recipient.
// During advance that port needs a copy too, even when a different port
// supplies the successor.
type fieldDelivery struct {
	alwaysCopy, onAdvance, successor, take bool
}

func (owners fieldOwners) delivery(port int, u program.Port) fieldDelivery {
	last, field := owners.last[u.Node]
	if !field {
		return fieldDelivery{}
	}
	next, held := owners.next[u.Node]
	final := last.Port() == port
	return fieldDelivery{
		alwaysCopy: !final,
		onAdvance:  held,
		successor:  held && next == port,
		take:       final && last.Releases(),
	}
}

// A null slot transfers the only element of a field publication.
func (h *handlers) requestSource(s *strings.Builder, i int, take bool) {
	b, slot := source(h.plan, i)
	s.WriteString(b)
	if take {
		h.features.pending.take = true
		s.WriteString(", null")
	} else {
		writeNumber(s, ", ", slot)
	}
}

func (h *handlers) results(s *strings.Builder, id int, indent string) {
	p, owners := h.plan, h.owners
	g := p.Graph
	ports := g.Events[id].Ports
	// A timeline root records the occurrence before returning it. Children
	// and independent programs return their occurrences directly.
	begin := func() {
		s.WriteString(indent)
		if id == 0 && len(g.Carry) > 0 {
			s.WriteString("const root = ")
		} else {
			s.WriteString("return ")
		}
	}
	if len(ports) == 0 {
		h.features.noResult = true
		begin()
		s.WriteString("occurrence(Object.create(null), noResult")
		return
	}
	u := g.Uses[ports[0]]
	if len(ports) == 1 && !u.Now {
		if d := owners.delivery(ports[0], u); !d.alwaysCopy && !d.onAdvance {
			begin()
			n := g.Nodes[u.Node]
			h.features.request(n.Pending).single = true
			if n.Pending {
				writeText(s, "single(", quoted(u.Name), ", ")
				h.requestSource(s, u.Node, d.take)
			} else {
				writeText(s, "singleReady(", quoted(u.Name), ", ")
				writeNumber(s, readyPrefix(n), u.Node)
			}
			return
		}
	}
	writeText(s, indent, "const results = Object.create(null);\n")
	var delayed, slot int
	var checkName string
	for i, j := range ports {
		u := g.Uses[j]
		d := owners.delivery(j, u)
		name := quoted(u.Name)
		if u.Now {
			v := readyPrefix(g.Nodes[u.Node]) + strconv.Itoa(u.Node)
			if d.successor {
				writeText(s, indent, "if (fields) fields[", name, "] = ", v, ";\n")
			}
			switch {
			case d.alwaysCopy:
				v += ".slice()"
			case d.onAdvance:
				v = "fields ? " + v + ".slice() : " + v
			}
			writeText(s, indent, "results[", name, "] = ", v, ";\n")
			continue
		}
		n := g.Nodes[u.Node]
		request := h.features.request(n.Pending)
		delayed++
		slot = i
		if request.grouped {
			checkName = name
		}
		copyArg := ""
		switch {
		case d.successor:
			request.successors = true
			copyArg = ", " + strconv.FormatBool(d.alwaysCopy) + ", fields"
		case d.alwaysCopy:
			copyArg = ", true"
		case d.onAdvance:
			copyArg = ", !!fields"
		}
		if copyArg != "" {
			request.copies = true
		}
		s.WriteString(indent)
		writeNumber(s, "const cancel", i)
		if !n.Pending {
			writeText(s, " = requestReady(results, ", name, ", ")
			writeNumber(s, readyPrefix(n), u.Node)
		} else {
			writeText(s, " = request(results, ", name, ", ")
			h.requestSource(s, u.Node, d.take)
		}
		writeText(s, copyArg, ");\n")
	}
	begin()
	switch {
	case delayed == 0:
		h.features.noResult = true
		s.WriteString("occurrence(results, noResult")
	case delayed == 1 && checkName == "":
		writeNumber(s, "occurrence(results, cancel", slot)
	default:
		h.cancellation(s, id, delayed, checkName)
	}
}

// Build the dispatcher outside the handler. Otherwise a retained cancel
// function can keep the child opener's snapshots alive after close.
func (h *handlers) cancellation(s *strings.Builder, id, count int, name string) {
	g, f := h.plan.Graph, h.helpers
	ports := g.Events[id].Ports
	writeNumber(s, "occurrence(results, cancelPorts", id)
	writeNumber(f, "function cancelPorts", id)
	// Bound call arity for large groups. Ordinary groups pass their
	// cancellation functions directly without an array.
	const maxArgs = 256
	wide := count > maxArgs
	s.WriteByte('(')
	if wide {
		s.WriteByte('[')
	}
	start := s.Len()
	for i, j := range ports {
		if !g.Uses[j].Now {
			if s.Len() != start {
				s.WriteString(", ")
			}
			writeNumber(s, "cancel", i)
		}
	}
	args := s.String()[start:]
	if wide {
		s.WriteByte(']')
		args = "ports"
	}
	s.WriteByte(')')
	writeText(f, "(", args, ")")
	if count == 1 {
		// The shared request helper delegates the name check.
		writeText(f, " { return name => name === ", name, " && ", args, "(); }\n")
		return
	}
	f.WriteString(" {\n  return name => {\n    switch (name) {\n")
	slot := 0
	for i, j := range ports {
		if g.Uses[j].Now {
			continue
		}
		writeText(f, "      case ", quoted(g.Uses[j].Name))
		if wide {
			writeNumber(f, ": return ports[", slot)
			f.WriteByte(']')
		} else {
			writeNumber(f, ": return cancel", i)
		}
		f.WriteString("();\n")
		slot++
	}
	f.WriteString("      default: return false;\n    }\n  };\n}\n")
}
