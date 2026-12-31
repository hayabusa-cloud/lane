// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"fmt"
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// VerifyStages checks the schedule against the linked program and target
// limits without consulting the optimizer's cut or marks.
func (p Plan) VerifyStages() error {
	if err := checkReadiness(p.Graph); err != nil {
		return err
	}
	return p.verifySchedule()
}

// Direct checks readiness once for all candidates of the same graph.
func (p Plan) verifySchedule() error {
	g, limits := p.Graph, p.Limits
	n := len(g.Nodes)
	if len(p.Events) != len(g.Events) || len(p.Device) != n || len(p.Usage) != n || len(p.Slot) != n ||
		p.Phase != nil && len(p.Phase) != n || p.lastReader != nil && len(p.lastReader) != n {
		return fmt.Errorf("inconsistent plan dimensions")
	}
	need, uploads, err := p.obligations()
	if err != nil {
		return err
	}
	words := 0
	for event, b := range p.Events {
		if uint(b.Parameters) > uint(len(b.Uploads)) {
			return fmt.Errorf("%s: inconsistent field parameter count", g.EventLabel(event))
		}
		if size := 4 * len(b.Memory); size > limits.TransferBytes {
			return overflow{event, fmt.Errorf("%s needs %d bytes of resident storage, target permits %d", g.EventLabel(event), size, limits.TransferBytes)}
		}
		bindings, upload, readback := b.Bindings(), 4*b.peakUploadWords(), b.DirectBytes()
		if readback > limits.TransferBytes || upload > limits.TransferBytes || bindings > limits.StorageBuffers {
			return overflow{event, fmt.Errorf("%s needs %d storage binding%s, %d bytes in the largest upload buffer and %d readback bytes, "+
				"target permits %d binding%s and %d byte%s per buffer",
				g.EventLabel(event), bindings, plural(bindings), upload, readback,
				limits.StorageBuffers, plural(limits.StorageBuffers), limits.TransferBytes, plural(limits.TransferBytes))}
		}
		if err := p.publications(event, b, need, uploads); err != nil {
			return err
		}
		words += len(b.Uploads) + b.Bytes()/4
		if b.FieldBindings > limits.StorageBuffers || !p.validFields(b, need) {
			return fmt.Errorf("%s: inconsistent field schedule", g.EventLabel(event))
		}
		if len(b.Stages) == 0 && len(b.Memory) != 0 || len(b.Stages) != 0 && (p.Phase == nil || !p.valid(event, b, need)) {
			return fmt.Errorf("%s: inconsistent device schedule", g.EventLabel(event))
		}
	}
	for key := range uploads {
		return fmt.Errorf("%s: missing upload of v%d", g.EventLabel(key[0]), key[1])
	}
	cost := words
	for i, w := range need {
		if g.Nodes[i].Texture && (w.host || w.usage&Storage != 0) {
			return g.TextureError(i)
		}
		if price := g.Nodes[i].Cost; w.live && price != nil {
			if p.Device[i] {
				cost += int(price.GPU)
			} else {
				cost += int(price.CPU)
			}
		}
		if p.Usage[i] != w.usage || p.Phase != nil && p.Phase[i] != 0 && (!p.Device[i] || len(p.Events[g.Nodes[i].Event].Stages) == 0) {
			return fmt.Errorf("%s: inconsistent access or phase for v%d", g.EventLabel(g.Nodes[i].Event), i)
		}
	}
	if p.Words != words {
		return fmt.Errorf("schedule transfers %d word%s, plan reports %d", words, plural(words), p.Words)
	}
	if cost != p.Cost {
		return fmt.Errorf("schedule costs %d, plan reports %d", cost, p.Cost)
	}
	return nil
}

// Discharge field demands backwards. Each pass must supply a later use,
// and each local must contribute to the root. Only the remaining ready
// expressions can be uploads. Original GPU buffers need no producer pass.
func (p Plan) validFields(b Batch, need []obligation) bool {
	nodes := p.Graph.Nodes
	required := make(map[int]bool)
	for _, i := range b.Fields {
		n := &nodes[i]
		if n.Op == program.Index || n.Endpoint() != "" && nodes[n.From].Bulk != "" && b.RootStore == 0 {
			i = nodes[i].From
		}
		required[i] = true
	}
	for _, i := range b.FieldReads {
		if nodes[i].GPUInput() {
			need[i].usage |= Copy
		} else {
			required[i] = true
		}
	}
	peak := 0
	made := make(map[int]bool)
	params := make(map[int]bool)
	for _, pass := range slices.Backward(b.Passes) {
		i := pass.Output
		if !required[i] || made[i] {
			return false
		}
		var root int
		switch nodes[i].Op {
		case program.Field:
			root = i
		case program.Store, program.ReduceTree:
			root = nodes[i].From
		default:
			return false // Sources and admission bindings can only be inputs.
		}
		if root != pass.Root {
			return false
		}
		made[i] = true
		delete(required, i)
		// A local word cannot supply a read at another index. Only
		// complete writers can bypass the zero-initialized allocation.
		collective := nodes[root].Bulk != "" && (i == root || len(pass.Ops) != 0)
		if collective {
			// Ready collectives cross as completed fields. In particular,
			// only a pending Compact takes inclusive ranks as its mask input.
			op := pass.Collective(p.Graph)
			if !nodes[root].Pending || op == "" {
				return false
			}
			if op == "Gather" && !slices.Contains(pass.Inputs, nodes[root].From) ||
				op == "Compact" && !slices.Contains(pass.Inputs, nodes[root].Other) {
				return false
			}
			if i != root && (nodes[i].Op != program.Store || nodes[root].Bulk == "ScatterMax") {
				return false
			}
		}
		// A word may be needed by several consumers. Once bound (false),
		// it cannot be requested again earlier in the same shader.
		local := make(map[int]bool, len(pass.Ops)+len(pass.Inputs))
		local[root] = true
		for _, j := range slices.Backward(pass.Ops) {
			if !local[j] || nodes[j].Op != program.Field || nodes[j].Bulk != "" && (!collective || j != root) {
				return false
			}
			local[j] = false
			for operand := range nodes[j].Dependencies {
				if nodes[j].Parameter && operand == nodes[j].Other {
					if nodes[operand].Shape == program.Words || nodes[operand].Pending || p.Device[operand] {
						return false
					}
					params[operand] = true
					continue
				}
				if needed, seen := local[operand]; seen && !needed {
					return false
				}
				local[operand] = true
			}
		}
		// Each local consumed one name. Inputs must cover the rest exactly.
		if len(local) != len(pass.Ops)+len(pass.Inputs) {
			return false
		}
		for _, j := range pass.Inputs {
			if !local[j] {
				return false
			}
			local[j] = false
			if nodes[j].GPUInput() {
				need[j].usage |= Storage
			} else {
				required[j] = true
			}
		}
		// Bindings looks up parameter use by operation ID. The reverse
		// walk above has checked every ID against the linked operands.
		peak = max(peak, pass.Bindings(p.Graph))
	}
	for i := range required {
		if nodes[i].Pending || made[i] {
			return false
		}
	}
	return peak == b.FieldBindings && same(required, b.FieldUploads) && same(params, b.Uploads[:b.Parameters])
}

// The emitter binds inputs, uploads words and joins earlier passes in
// first-use order. Only the first reference consumes a list entry.
func takeFirst(ids *[]int, seen map[int]bool, i int) bool {
	if seen[i] {
		return true
	}
	seen[i] = true
	return take(ids, i)
}

func (p Plan) valid(event int, b Batch, need []obligation) bool {
	nodes := p.Graph.Nodes
	// Once addresses are unique, each slot tracks one word. A device
	// write needs a readback or a load in a later pass to justify it.
	const (
		empty uint8 = iota
		reserved
		written
		used
	)
	slots := make([]uint8, len(b.Memory))
	for _, slot := range b.Memory {
		if slot < 0 || slot >= len(slots) || slots[slot] != empty {
			return false
		}
		slots[slot] = reserved
	}
	// Independently propagate the last required publication through CPU
	// expressions. Captures, entry values and plain copies have rank zero.
	rank := make(map[int]int, len(b.Outputs)+len(b.Reads)+len(b.Suffix))
	for _, i := range b.Outputs {
		rank[i] = p.Phase[i]
	}
	for slot, i := range b.Reads {
		if p.Phase[i] != 0 || p.Slot[i] != slot {
			return false
		}
		rank[i] = 0
	}
	hasPublication := func(i int) bool {
		if i < 0 || nodes[i].Event != event || !nodes[i].Pending {
			return true
		}
		_, ok := rank[i]
		return ok
	}
	for _, i := range b.Suffix {
		n := nodes[i]
		if !hasPublication(n.From) || !hasPublication(n.Other) {
			return false
		}
		rank[i] = max(rank[n.From], rank[n.Other])
	}
	// Upload demand was checked separately, including shared parameters
	// that only a field pass reads.
	for slot, i := range b.ScalarUploads() {
		if pos, ok := b.Memory[i]; !ok || pos != slot || !hasPublication(i) {
			return false
		}
		slots[slot] = used
	}
	seen := make(map[int]bool, len(b.Nodes)+len(b.Stores))
	copied := make(map[int]bool, len(b.Outputs))
	for k, stage := range b.Stages {
		if len(stage.Nodes)+len(stage.Stores) == 0 {
			return false
		}
		phase := k + 1
		// Every instruction must need the entire wait set. Mark each
		// prerequisite with the last instruction that counted it, so
		// overlapping operands need no per-instruction scratch space.
		wait := make(map[int]int, len(stage.Wait))
		for k, j := range stage.Wait {
			if k > 0 && j <= stage.Wait[k-1] {
				return false
			}
			wait[j] = -1
		}
		prior := make(map[int]bool, len(stage.Prior))
		inputs := make(map[int]bool, len(stage.Inputs))
		loads := make(map[int]bool, len(stage.Loads))
		checkOperands := func(i int) bool {
			matched, local := 0, false
			for j := range nodes[i].Dependencies {
				if nodes[j].Shape == program.Words {
					continue
				}
				if seen[j] && p.Phase[j] == phase {
					local = true // Already checked against this pass's full set.
					continue
				}
				slot, ok := b.Memory[j]
				if !ok || slots[slot] < written || rank[j] >= phase || !takeFirst(&stage.Loads, loads, j) {
					return false
				}
				slots[slot] = used
				deps := []int{j}
				if seen[j] {
					prev := p.Phase[j]
					if !takeFirst(&stage.Prior, prior, prev) {
						return false
					}
					deps = b.Stages[prev-1].Wait
				} else if !nodes[j].Pending {
					continue
				}
				for _, id := range deps {
					last, ok := wait[id]
					if !ok {
						return false
					}
					if last != i {
						wait[id] = i
						matched++
					}
				}
			}
			return local || matched == len(stage.Wait)
		}
		for group, ids := range [][]int{stage.Nodes, stage.Stores} {
			for _, i := range ids {
				if uint(i) >= uint(len(nodes)) || (nodes[i].Op == program.Store) != (group == 1) {
					return false
				}
				n := nodes[i]
				if seen[i] || n.Event != event || p.Phase[i] != phase || !p.Device[i] || !checkOperands(i) {
					return false
				}
				if n.Op == program.Source || n.Op == program.ReduceTree {
					input := i
					if n.Endpoint() != "" && nodes[n.From].Bulk != "" {
						input = n.From
					}
					if !takeFirst(&stage.Inputs, inputs, input) {
						return false
					}
				}
				seen[i] = true
			}
		}
		if len(stage.Inputs)+len(stage.Loads)+len(stage.Prior) != 0 {
			return false
		}
		// Each visited declaration has a unique, checked phase. Only
		// values produced here can be persisted, never store receipts.
		for _, i := range stage.Persist {
			slot, ok := b.Memory[i]
			if !ok || slots[slot] != reserved || !seen[i] || p.Phase[i] != phase || nodes[i].Op == program.Store {
				return false
			}
			slots[slot] = written
		}
		for slot, i := range stage.Outputs {
			pos, ok := b.Memory[i]
			if !ok || slots[pos] != written || p.Phase[i] != phase || p.Slot[i] != slot || pos != stage.Base+slot {
				return false
			}
			slots[pos] = used
			copied[i] = true
		}
		for j, i := range stage.Stores {
			if p.Slot[i] != len(stage.Outputs)+j || len(stage.Wait) > 0 && !need[i].wait {
				return false
			}
		}
	}
	for _, state := range slots {
		if state != used {
			return false
		}
	}
	return same(copied, b.Outputs) && same(seen, b.Nodes, b.Stores)
}

func same(want map[int]bool, groups ...[]int) bool {
	for _, ids := range groups {
		for _, i := range ids {
			if !want[i] {
				return false
			}
			delete(want, i)
		}
	}
	return len(want) == 0
}
