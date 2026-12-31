// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Scheduling happens at build time. Browser handlers receive only the
// prerequisite promises and storage addresses of each dispatch.
package plan

import (
	"fmt"
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

type Usage uint8

const (
	Copy Usage = 1 << iota
	Storage
)

// Flags names the capabilities of the original buffer. Even a trace of
// one result must keep the requirements of all other consumers.
func (u Usage) Flags() []string {
	switch u {
	case Copy:
		return []string{"COPY_SRC"}
	case Storage:
		return []string{"STORAGE"}
	case Copy | Storage:
		return []string{"COPY_SRC", "STORAGE"}
	}
	return nil
}

// Stage groups device nodes whose pending host prerequisites coincide.
// All storage uses the same private word array for this occurrence.
type Stage struct {
	Inputs, Nodes, Stores []int
	Loads, Outputs        []int
	Persist               []int // readback and live device values, no local temporaries
	Wait                  []int
	Prior                 []int // one-based stages with resident operands
	Base                  int   // first contiguous word to read back
}

func (s Stage) UsesMemory() bool { return len(s.Loads)+len(s.Persist) > 0 }

func (s Stage) Bindings() int {
	n := len(s.Inputs) + len(s.Stores)
	if s.UsesMemory() {
		n++
	}
	return n
}

// Reserve a binding for resident words until the general schedule is complete.
func (s *Stage) canBind(limit int) bool {
	return len(s.Inputs)+len(s.Stores)+1 < limit
}

// ResidentParameters reports whether staged scalar work owns the buffer
// that the field passes read on entry.
func (b *Batch) ResidentParameters() bool {
	return b.SharedParameters && len(b.Memory) > 0
}

// These constraints require staging even when the packed readback fits.
func (p *Plan) requiresStages(b *Batch) bool {
	if b.directBindings() > p.Limits.StorageBuffers {
		return true
	}
	for _, i := range b.ScalarUploads() {
		if p.Graph.Nodes[i].Pending {
			return true
		}
	}
	return false
}

func (p *Plan) schedule() error {
	g, limits := p.Graph, p.Limits
	for event := range p.Events {
		b := &p.Events[event]
		// If a scalar submission only forwards one reduction, let the
		// final level write that destination. Shared maps and receipts
		// retain their existing submission and failure dependencies.
		if len(b.Nodes) == 1 && len(b.Stores) == 1 && len(b.ScalarUploads()) == 0 && b.Bytes() == 0 &&
			g.Nodes[b.Nodes[0]].Op == program.ReduceTree && g.Nodes[b.Stores[0]].From == b.Nodes[0] {
			b.RootStore = b.Stores[0]
			b.Nodes, b.Inputs, b.Stores = nil, nil, nil
		}
		if err := p.scheduleFields(b, limits.StorageBuffers); err != nil {
			return fmt.Errorf("%s: %w", g.EventLabel(event), err)
		}
		// Staging separates selections and independent roots from scalar outputs.
		split := len(b.Reads) > 0 && len(b.Outputs) > 0 && b.Bytes() > limits.TransferBytes
		if !split && !p.requiresStages(b) {
			continue
		}
		// The general schedule reserves one binding per pass. Every
		// external source and destination needs one of the remaining slots.
		minimum := 1
		if n := len(b.Inputs) + len(b.Stores); n > 0 {
			if limits.StorageBuffers < 2 {
				return fmt.Errorf("%s needs at least two storage bindings", g.EventLabel(event))
			}
			minimum += (n - 1) / (limits.StorageBuffers - 1)
		}
		if p.Phase == nil {
			p.Phase = make([]int, len(g.Nodes))
		}
		var extra int
		if len(b.ScalarUploads()) == 0 && len(b.Outputs) == 0 && len(b.Stores) > 1 {
			if count := p.packStores(b, minimum); count > minimum {
				extra = count
			} else if count > 0 {
				continue
			}
		}
		p.assignStages(b, minimum)
		// Only pay for extra dispatches if the shorter layout cannot fit.
		if extra > 0 && len(b.Memory) > limits.TransferBytes/4 {
			b.Memory, b.Stages = nil, nil
			for _, i := range b.Nodes {
				p.Phase[i] = 0
			}
			for _, i := range b.Stores {
				p.Phase[i], p.Slot[i] = 0, 0
			}
			p.packStores(b, extra)
			continue
		}
		// Each non-upload resident word has exactly one producing pass.
		writes := make([]int, 0, len(b.Memory)-len(b.ScalarUploads()))
		for k := range b.Stages {
			s := &b.Stages[k]
			start := len(writes)
			for _, i := range s.Nodes {
				if _, ok := b.Memory[i]; ok {
					writes = append(writes, i)
				}
			}
			if len(writes) > start {
				s.Persist = slices.Clip(writes[start:])
			}
		}
	}
	return nil
}

// Assign passes and resident addresses before deciding which layout fits.
func (p Plan) assignStages(b *Batch, minimum int) {
	b.Stages = make([]Stage, 0, minimum)
	uploads := b.ScalarUploads()
	index := make(map[int]int, len(uploads)+len(b.Outputs))
	// Bindings only accumulate. A full prefix stays full even when
	// later operations revisit it to reuse an existing binding.
	search := stageSearch{firstWait: index}
	for _, ids := range [][]int{b.Nodes, b.Stores} {
		for _, id := range ids {
			for search.full < len(b.Stages) && !b.Stages[search.full].canBind(p.Limits.StorageBuffers) {
				search.full++
			}
			p.assign(b, id, &search)
		}
	}
	// Placement can revisit an earlier pass. Collect its operands only
	// once all users are grouped, then reuse the table for addresses.
	clear(index)
	for k := range b.Stages {
		p.collectLoads(b.Stages, k+1, index)
	}
	clear(index)
	b.Memory = index
	for slot, id := range uploads {
		b.Memory[id] = slot
	}
	// Outputs can alternate between passes. Keep declaration order
	// within each pass, then lay out the mapped ranges in pass order.
	for _, i := range b.Outputs {
		s := &b.Stages[p.Phase[i]-1]
		p.Slot[i] = len(s.Outputs)
		s.Outputs = append(s.Outputs, i)
	}
	for k := range b.Stages {
		s := &b.Stages[k]
		s.Base = len(b.Memory)
		for _, i := range s.Outputs {
			b.Memory[i] = len(b.Memory)
		}
		for j, i := range s.Stores {
			p.Slot[i] = len(s.Outputs) + j
		}
	}
	// Leave single-pass temporaries in shader locals. A resident word
	// with host observers already has a slot in its pass's readback.
	for _, s := range b.Stages {
		for _, i := range s.Loads {
			if _, ok := b.Memory[i]; !ok {
				b.Memory[i] = len(b.Memory)
			}
		}
	}
}

// With no scalar transfers, a pass can use every binding for an input or
// destination if all its operands are local. Keep stores in declaration
// order and disallow cuts between consumers of the same value. Return
// the required pass count, or zero if a group cannot fit.
func (p Plan) packStores(b *Batch, budget int) int {
	// Label each producer with one consuming store. Store IDs are positive
	// since a store follows its operand. At a store, Phase temporarily holds
	// the last store it must stay with and Slot counts its input bindings.
	use := func(i, store int) {
		if other := p.Phase[i]; other == 0 {
			p.Phase[i] = store
		} else if other != store {
			first := min(other, store)
			p.Phase[first] = max(p.Phase[first], other, store)
		}
	}
	for _, i := range b.Stores {
		use(p.Graph.Nodes[i].From, i)
	}
	for _, i := range slices.Backward(b.Nodes) {
		n := &p.Graph.Nodes[i]
		if n.Op == program.Scalar {
			for j := range n.Dependencies {
				use(j, p.Phase[i])
			}
		} else if root := b.FieldResult(p.Graph, i); root != i {
			use(root, p.Phase[i])
		}
	}
	for _, i := range b.Inputs {
		p.Slot[p.Phase[i]]++
	}
	count := p.storePhases(b, p.Limits.StorageBuffers)
	if count > 0 && count <= budget {
		b.Stages = make([]Stage, count)
	}
	for _, i := range b.Inputs {
		if len(b.Stages) > 0 {
			s := &b.Stages[p.Phase[p.Phase[i]]-1]
			s.Inputs = append(s.Inputs, i)
		}
		// The general scheduler replaces all scalar labels on fallback.
		// Private fields belong to a separate schedule on either path.
		if p.Graph.Nodes[i].Shape == program.Words {
			p.Phase[i] = 0
		}
	}
	if len(b.Stages) == 0 {
		return count
	}
	for _, i := range b.Nodes {
		p.Phase[i] = p.Phase[p.Phase[i]]
		s := &b.Stages[p.Phase[i]-1]
		s.Nodes = append(s.Nodes, i)
	}
	for _, i := range b.Stores {
		s := &b.Stages[p.Phase[i]-1]
		p.Slot[i] = len(s.Stores)
		s.Stores = append(s.Stores, i)
	}
	return count
}

// Pack maximal prefixes of complete intervals.
func (p Plan) storePhases(b *Batch, limit int) int {
	var start, end, size, used, phase int
	for k, i := range b.Stores {
		end = max(end, p.Phase[i])
		size += 1 + p.Slot[i]
		if i < end {
			continue
		}
		if size > limit {
			return 0
		}
		if used == 0 || used+size > limit {
			phase++
			used = 0
		}
		for _, store := range b.Stores[start : k+1] {
			p.Phase[store] = phase
		}
		used += size
		start, size = k+1, 0
	}
	return phase
}

type stageSearch struct {
	full      int
	firstWait map[int]int
	scratch   []int
}

// Most operations inherit the exact list of a producing pass.
func sameWait(a, b []int) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0] || slices.Equal(a, b))
}

// Empty and identical sets need no merge. Otherwise the sorted union
// is valid until the next search in this event.
func (q *stageSearch) union(a, b []int) []int {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 || sameWait(a, b) {
		return a
	}
	q.scratch = slices.Grow(q.scratch[:0], len(a)+len(b))
	q.scratch = append(q.scratch, a...)
	q.scratch = append(q.scratch, b...)
	slices.Sort(q.scratch)
	return slices.Compact(q.scratch)
}

func (p *Plan) assign(b *Batch, id int, search *stageSearch) {
	n := &p.Graph.Nodes[id]
	var waits [2][]int
	first := 1
	args := [2]int{n.From, n.Other}
	for k, i := range args {
		if i < 0 || p.Graph.Nodes[i].Shape == program.Words {
			continue
		}
		src := &p.Graph.Nodes[i]
		if p.Device[i] && src.Event == n.Event {
			phase := p.Phase[i]
			first = max(first, phase)
			waits[k] = b.Stages[phase-1].Wait
		} else if src.Pending {
			// No existing pass can wait for a new upload. Later users
			// can revisit its first pass.
			start := search.firstWait[i]
			if start == 0 {
				start = len(b.Stages) + 1
				search.firstWait[i] = start
			}
			first = max(first, start)
			waits[k] = args[k : k+1]
		}
	}
	wait := search.union(waits[0], waits[1])
	input := n.Op == program.Source || n.Op == program.ReduceTree
	store := n.Op == program.Store
	root := b.FieldResult(p.Graph, id)
	if store || input && root == id {
		first = max(first, search.full+1)
	}
	phase := first
	for ; phase <= len(b.Stages); phase++ {
		s := &b.Stages[phase-1]
		if !sameWait(s.Wait, wait) {
			continue
		}
		// A second endpoint can use the existing binding even at capacity.
		if root != id && slices.Contains(s.Inputs, root) {
			input = false
			break
		}
		if !(input || store) || s.canBind(p.Limits.StorageBuffers) {
			break
		}
	}
	if phase > len(b.Stages) {
		// Only the new pass retains the prerequisites beyond this search.
		b.Stages = append(b.Stages, Stage{Wait: slices.Clone(wait)})
	}
	s := &b.Stages[phase-1]
	p.Phase[id] = phase
	if input {
		s.Inputs = append(s.Inputs, root)
	}
	if store {
		s.Stores = append(s.Stores, id)
	} else {
		s.Nodes = append(s.Nodes, id)
	}
}

// Keep the first use of each word and each producing pass in shader order.
// Until output layout assigns addresses, Base records the last pass to
// load from that producer. Only word IDs need space in the table.
func (p *Plan) collectLoads(stages []Stage, phase int, last map[int]int) {
	s := &stages[phase-1]
	nodes := p.Graph.Nodes
	for _, ids := range [][]int{s.Nodes, s.Stores} {
		for _, id := range ids {
			for i := range nodes[id].Dependencies {
				if nodes[i].Shape == program.Words {
					continue
				}
				var prior int
				if p.Device[i] && nodes[i].Event == nodes[id].Event {
					prior = p.Phase[i]
				}
				if prior == phase || last[i] == phase {
					continue
				}
				last[i] = phase
				s.Loads = append(s.Loads, i)
				if prior != 0 && stages[prior-1].Base != phase {
					stages[prior-1].Base = phase
					s.Prior = append(s.Prior, prior)
				}
			}
		}
	}
}
