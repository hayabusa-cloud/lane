// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"fmt"
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// An obligation names what must be available, independently of where the
// optimizer charged a transfer. The same declaration can have both kinds
// of consumer. Whole fields cross to the host only at explicit observations.
type obligation struct {
	live, host, local bool
	wait              bool // a pending CPU pin or cross-event scalar forces a host turn
	usage             Usage
}

func (p Plan) obligations() ([]obligation, map[[2]int]bool, error) {
	nodes := p.Graph.Nodes
	need := make([]obligation, len(nodes))
	uploads := make(map[[2]int]bool)
	for _, u := range p.Graph.Uses {
		need[u.Node].host = nodes[u.Node].Op != program.Store
		need[u.Node].live = true
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		n := &nodes[i]
		if n.Op == program.Guard {
			need[i].live = true
		}
		if !need[i].live {
			continue
		}
		if p.lastReader != nil && p.lastReader[i] > 0 && (n.Op != program.Field || n.Pending || need[i].host) {
			return nil, nil, fmt.Errorf("cannot overwrite retained v%d", i)
		}
		for j := range n.Dependencies {
			want := &need[j]
			want.live = true
			if nodes[j].Shape == program.Words {
				if p.lastReader != nil && p.lastReader[j] > 0 && !p.validFieldRead(i, j) {
					return nil, nil, fmt.Errorf("cannot overwrite v%d before its read through v%d", j, i)
				}
				switch n.Op {
				case program.Guard:
					want.host = true
				case program.Index:
					if nodes[j].GPUInput() {
						want.usage |= Copy
					}
				}
				continue
			}
			if p.Device[i] && n.Event == nodes[j].Event {
				want.local = true
			} else {
				want.host = true
			}
			if p.Device[i] && (!p.Device[j] || n.Event != nodes[j].Event) {
				uploads[[2]int{n.Event, j}] = true
			}
		}
	}
	return need, uploads, nil
}

// Check every use of j, including paths that did not supply the array.
// In reverse order a shared map can rely on its consumers' checked bounds.
func (p *Plan) validFieldRead(i, j int) bool {
	n, src := &p.Graph.Nodes[i], &p.Graph.Nodes[j]
	if n.Pending || n.Event != src.Event {
		return false
	}
	at := i
	canWrite := n.Bulk != "Gather" || j != n.From
	if n.Bulk == "" && n.Op != program.Index && n.Op != program.ReduceTree {
		read := p.lastReader[i]
		if n.Op != program.Field || read <= 0 {
			return false
		}
		at, canWrite = read.instruction(), read&readOnly == 0
	}
	last := p.lastReader[j]
	if at != last.instruction() {
		// Earlier loops finish before the overwrite, even for a shared map.
		return at < last.instruction()
	}
	return canWrite || last&readOnly != 0
}

// Consume each list in its declared order. Gates precede all ordinary
// declarations, even when a helper added a gate after declaring inputs.
func take(ids *[]int, i int) bool {
	if len(*ids) == 0 || (*ids)[0] != i {
		return false
	}
	*ids = (*ids)[1:]
	return true
}

func (p Plan) supplies(i int, want obligation, b *Batch) bool {
	n := &p.Graph.Nodes[i]
	if n.Op == program.Guard {
		return !p.Device[i]
	}
	if n.Shape == program.Words {
		if p.Device[i] || want.host && (!take(&b.Snapshots, i) || n.Pending && !take(&b.FieldReads, i)) {
			return false
		}
		switch n.Op {
		case program.Store:
			return take(&b.Fields, i)
		case program.Field:
			return n.Bulk == "" || n.Pending || take(&b.Prefix, i)
		case program.Source:
			return take(&b.Prefix, i)
		default:
			return true // fused by the consuming field operation
		}
	}
	if (n.Place != program.Auto || !n.Pending) && p.Device[i] != (n.Place == program.GPU) {
		return false
	}
	switch {
	case n.Op == program.Store:
		return b.RootStore == i || take(&b.Stores, i)
	case !p.Device[i]:
		if !n.Pending {
			return take(&b.Prefix, i)
		}
		if n.Op == program.Index {
			return take(&b.Reads, i) && (p.Graph.Nodes[n.From].GPUInput() || take(&b.Fields, i))
		}
		return take(&b.Suffix, i)
	case n.Op == program.ReduceTree:
		if !take(&b.Fields, i) {
			return false
		}
		if b.RootStore != 0 {
			return p.Graph.Nodes[b.RootStore].From == i && want.local && !want.host
		}
		if !want.local {
			return take(&b.Reads, i)
		}
		if n.Endpoint() != "" && p.Graph.Nodes[n.From].Bulk != "" {
			// Only an earlier scalar input can supply this binding.
			// The consumed prefix is the set of such inputs in order.
			all := p.Events[n.Event].Inputs
			bound := all[:len(all)-len(b.Inputs)]
			if !slices.Contains(bound, n.From) && !take(&b.Inputs, n.From) {
				return false
			}
			break
		}
		fallthrough
	case n.Op == program.Source:
		if !take(&b.Inputs, i) {
			return false
		}
	}
	return take(&b.Nodes, i) && (!want.host || take(&b.Outputs, i))
}

func (p Plan) publications(event int, b Batch, need []obligation, uploads map[[2]int]bool) error {
	g := p.Graph
	e := g.Events[event]
	if id := b.RootStore; id != 0 {
		if uint(id) >= uint(len(g.Nodes)) || !need[id].live || g.Nodes[id].Op != program.Store || g.Nodes[id].Event != event {
			return fmt.Errorf("%s: inconsistent reduction destination", g.EventLabel(event))
		}
		root := g.Nodes[id].From
		if g.Nodes[root].Op != program.ReduceTree || g.Nodes[root].Event != event || !p.Device[root] ||
			len(b.Nodes)+len(b.Stores)+len(b.Inputs)+len(b.Stages)+len(b.ScalarUploads()) != 0 || b.Bytes() != 0 {
			return fmt.Errorf("%s: inconsistent reduction destination", g.EventLabel(event))
		}
	}
	if len(b.Prefix) < len(e.Gates) || !slices.Equal(b.Prefix[:len(e.Gates)], e.Gates) {
		return fmt.Errorf("%s: inconsistent admission order", g.EventLabel(event))
	}
	b.Prefix = b.Prefix[len(e.Gates):]
	shared := false
	for slot, i := range b.Uploads {
		key := [2]int{event, i}
		if slot < b.Parameters {
			shared = shared || uploads[key]
		} else if !uploads[key] || len(b.Stages) == 0 && g.Nodes[i].Pending {
			return fmt.Errorf("%s: invalid upload of v%d", g.EventLabel(event), i)
		}
		delete(uploads, key)
	}
	if shared != b.SharedParameters {
		return fmt.Errorf("%s: inconsistent sharing of field parameters", g.EventLabel(event))
	}
	// A direct map is one publication. Store receipts follow the mapped
	// words. Staged maps have distinct address spaces checked per pass.
	if len(b.Stages) == 0 {
		slot := 0
		for _, ids := range [][]int{b.Outputs, b.Reads, b.Stores} {
			for _, i := range ids {
				if uint(i) >= uint(len(p.Slot)) || p.Slot[i] != slot {
					return fmt.Errorf("%s: expected v%d in slot %d", g.EventLabel(event), i, slot)
				}
				slot++
			}
		}
	}
	for _, i := range e.Nodes {
		if !need[i].live {
			continue
		}
		// Infer mandatory host turns from the source, independent of the
		// selected device. A ready projection stops propagation.
		n := &g.Nodes[i]
		if len(b.Stages) > 0 && n.Pending && n.Shape != program.Words {
			need[i].wait = n.Place == program.CPU
			for _, j := range []int{n.From, n.Other} {
				if j >= 0 && g.Nodes[j].Pending && g.Nodes[j].Shape != program.Words && (g.Nodes[j].Event != event || need[j].wait) {
					need[i].wait = true
				}
			}
		}
		if !p.supplies(i, need[i], &b) {
			return fmt.Errorf("%s: missing or misplaced v%d", g.EventLabel(event), i)
		}
	}
	if len(b.Prefix)+len(b.Suffix)+len(b.Inputs)+len(b.Nodes)+len(b.Outputs)+len(b.Reads)+
		len(b.Stores)+len(b.Fields)+len(b.Snapshots)+len(b.FieldReads) != 0 {
		return fmt.Errorf("%s: undeclared work in schedule", g.EventLabel(event))
	}
	return nil
}
