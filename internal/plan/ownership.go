// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import "code.hybscloud.com/lane/internal/program"

// Reads are ordered by instruction, then by access within that instruction.
// A Gather can revisit its data after reading any address, so its data
// read wins a tie. A later loop can still overwrite the same array.
type fieldRead int

// Zero leaves a field untracked. Every reader follows at least one input.
const (
	retained fieldRead = -1 // no single ordered read bounds all uses
	readOnly fieldRead = 1  // low bit, this path cannot supply storage
)

func orderedRead(i int) fieldRead { return fieldRead(i) << 1 }

func (r fieldRead) instruction() int { return int(r >> 1) }

// A pointwise operation reads its inputs no later than its last consumer.
// A published expression can be evaluated outside the ordered prefix.
func readInstruction(n *program.Node, i int, last fieldRead, published bool) fieldRead {
	switch {
	case n.Pending:
		return retained
	case n.Bulk != "" || n.Op == program.Index || n.Op == program.ReduceTree:
		return orderedRead(i)
	case n.Op == program.Field && !published && last > 0:
		return last
	default:
		return retained
	}
}

func (p *Plan) findLastReaders(live, published []bool) {
	nodes := p.Graph.Nodes
	last := make([]fieldRead, len(nodes))
	p.lastReader = last
	for i := len(nodes) - 1; i >= 0; i-- {
		n := &nodes[i]
		if !live[i] || n.Op == program.Length {
			continue
		}
		read := readInstruction(n, i, last[i], published[i])
		for _, j := range [2]int{n.From, n.Other} {
			if j < 0 {
				continue
			}
			src := &nodes[j]
			prev := last[j]
			if src.Op != program.Field || published[j] || prev == retained {
				continue
			}
			switch {
			case read == retained || n.Event != src.Event:
				last[j] = retained
			case n.Bulk == "Gather" && j == n.From:
				last[j] = max(prev, read|readOnly)
			default:
				last[j] = max(prev, read)
			}
		}
	}

	// A map can forward storage only if an operand can. Resolve both
	// sides of every join once, even when many paths share a subexpression.
	for i, read := range last {
		if read <= 0 || read&readOnly != 0 || nodes[i].Bulk != "" {
			continue
		}
		if p.reusableInput(&nodes[i], read) < 0 {
			last[i] |= readOnly
		}
	}
}

func (p *Plan) reusableInput(n *program.Node, read fieldRead) int {
	if p.lastReader[n.From] == read {
		return n.From
	}
	if n.Other >= 0 && p.lastReader[n.Other] == read {
		return n.Other
	}
	return -1
}

// Reuse identifies the private CPU array that collective i can overwrite.
// Each write must follow the last read of the overwritten position.
func (p Plan) Reuse(i int) (int, bool) {
	if p.lastReader == nil {
		return -1, false
	}
	n := &p.Graph.Nodes[i]
	switch n.Bulk {
	case "Scan", "Rank", "Compact", "Gather":
	default:
		return -1, false
	}
	// Follow one path without changing the kernel's argument order.
	for {
		j := p.reusableInput(n, orderedRead(i))
		if j < 0 {
			return -1, false
		}
		n = &p.Graph.Nodes[j]
		if n.Bulk != "" {
			return j, true
		}
	}
}

// GateUse orders the bindings a child needs after admission. A private
// array supplies its own count, so the strongest use suffices.
type GateUse uint8

const (
	GateOnly GateUse = iota
	GateCount
	GateValue
)

// Follow consumers back through forwarded requirements.
// Ordinary producers run even when required only for admission.
func gateUses(g program.Graph) []GateUse {
	used := make([]GateUse, len(g.Nodes))
	for _, u := range g.Uses {
		used[u.Node] = GateValue
	}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		n := &g.Nodes[i]
		need := used[i]
		if n.Op == program.Guard && g.Nodes[n.From].Op != program.Guard {
			need = GateValue
		}
		if need == GateOnly {
			continue
		}
		if n.Op == program.Length {
			need = GateCount
		}
		for j := range n.Dependencies {
			used[j] = max(used[j], need)
		}
	}
	return used
}

// Recipient records the last local reader of a field. The low bit says
// whether that reader must also empty the pending publication's slot.
type Recipient int

const (
	privateField Recipient = -1
	releaseSlot  Recipient = 1
)

func localPort(i int) Recipient { return Recipient(i) << 1 }

// Port returns the final local port, or -1 for a private array.
func (r Recipient) Port() int { return int(r >> 1) }

// Releases reports whether the final port must empty the publication
// even if its delivery was canceled.
func (r Recipient) Releases() bool { return r != privateField && r&releaseSlot != 0 }

// A single wait installed by the owner settles before local delivery.
// A later parent or a join can keep the publication alive. Ready values
// do not participate in the wait.
func soleDirectWait(g *program.Graph, e *program.Trigger) int {
	only := -1
	for _, gate := range e.Gates {
		i := g.Nodes[gate].From
		if !g.Nodes[i].Pending {
			continue
		}
		if only >= 0 || g.Nodes[i].Event != e.Parent {
			return -1
		}
		only = i
	}
	return only
}

// Recipients returns the last local reader of each array and the
// bindings each gate needs.
// A pending field absent from the map needs no decoded host array.
// Now assignments precede Later callbacks in registration order.
func (p Plan) Recipients() (map[int]Recipient, []GateUse) {
	last := make(map[int]Recipient)
	g := p.Graph
	var used []GateUse
	var nested bool
	for i, u := range g.Uses {
		n := g.Nodes[u.Node]
		if n.Shape != program.Words || n.Op == program.Store {
			continue
		}
		prev, ok := last[u.Node]
		// A local port of a gate also borrows the parent's publication.
		if u.Hops > 0 || n.Op == program.Guard {
			last[u.Node] = privateField
		} else if !ok || prev != privateField && (g.Uses[prev.Port()].Now || !u.Now) {
			last[u.Node] = localPort(i)
			if n.Bulk != "" && !n.Pending && len(g.Events[n.Event].Children) > 0 {
				nested = true
			}
		}
	}
	for id := range g.Events {
		e := &g.Events[id]
		if len(e.Gates) == 0 {
			continue
		}
		if used == nil {
			used = gateUses(g)
		}
		direct := soleDirectWait(&g, e)
		for _, gate := range e.Gates {
			n := &g.Nodes[gate]
			if n.Shape != program.Words {
				continue
			}
			i := n.From
			source := &g.Nodes[i]
			recipient, local := last[i]
			switch {
			case used[gate] == GateValue:
				last[i] = privateField
			case source.Pending:
				// Only the outcome or count escapes. A word reader in
				// any other child overrides the final local port.
				if i != direct && local && recipient != privateField {
					last[i] = recipient | releaseSlot
				}
			case !local && source.Op != program.Source:
				last[i] = privateField
			case !local || recipient != privateField:
				// Even without a local port, a sibling can need a private
				// CPU input after the owner's borrow ends.
				nested = true
			}
		}
	}
	if nested {
		p.retainFields(last)
	}
	return last, used
}

// A child can pull a pointwise expression declared by an ancestor.
// Stop at a private snapshot or a materialized collective.
// Start at actual CPU reads. Every child has a larger event index than
// its owner, so the largest reader suffices to detect an escaping array.
func (p Plan) retainFields(last map[int]Recipient) {
	nodes := p.Graph.Nodes
	type use struct {
		event int
		gated bool
	}
	var reader []use
	for event := 1; event < len(p.Events); event++ {
		p.Events[event].visitFields(nodes, nil, func(i int) {
			if nodes[i].Pending || nodes[i].Op == program.Guard {
				return
			}
			if reader == nil {
				reader = make([]use, len(nodes))
			}
			reader[i].event = event
		})
	}
	if reader == nil {
		return
	}
	for _, e := range p.Graph.Events {
		for _, gate := range e.Gates {
			reader[nodes[gate].From].gated = true
		}
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		n := &nodes[i]
		event := reader[i].event
		if event == 0 || n.Pending || n.Op == program.Guard {
			continue
		}
		if event > n.Event {
			if n.Bulk != "" || reader[i].gated {
				last[i] = privateField
			}
			// A retained field reads its operands at its owner. Later
			// whole-field consumers read only the private array.
			if last[i] == privateField {
				event = n.Event
			}
		}
		for j := range n.Dependencies {
			if nodes[j].Shape == program.Words {
				reader[j].event = max(reader[j].event, event)
			}
		}
	}
}
