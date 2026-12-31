// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import "code.hybscloud.com/lane/internal/program"

// visitFields starts at the expressions whose words the CPU can read
// in this batch. Length checks use only metadata.
func (b *Batch) visitFields(nodes []program.Node, last map[int]Recipient, visit func(int)) {
	for _, i := range b.Prefix {
		n := &nodes[i]
		switch {
		case n.Op == program.Index || n.Op == program.ReduceTree:
			visit(n.From)
		case n.Bulk != "":
			visit(i)
		}
	}
	for _, i := range b.Snapshots {
		if _, needed := last[i]; last == nil || needed {
			visit(i)
		}
	}
	for _, i := range b.FieldUploads {
		visit(i)
	}
}

// fieldReaders lists the events that can read each original field's words.
// Siblings can run in either order, and any child can open more than once.
// A result filter must never shorten this list.
func (p Plan) fieldReaders() map[int][]int {
	nodes := p.Graph.Nodes
	last, _ := p.Recipients()
	readers := make(map[int][]int)
	seen := make([]int, len(nodes))
	for event, b := range p.Events {
		// CPU expressions are pulled into the consuming event. Stop at
		// an admission binding or an array already saved by an ancestor.
		var cpu func(int)
		cpu = func(i int) {
			n := &nodes[i]
			if n.Shape != program.Words || n.Pending || n.Op == program.Guard || seen[i] == event+1 {
				return
			}
			seen[i] = event + 1
			if n.Event != event && (n.Bulk != "" || last[i] == privateField) {
				return
			}
			if n.Op == program.Source {
				readers[i] = append(readers[i], event)
				return
			}
			for j := range n.Dependencies {
				cpu(j)
			}
		}
		b.visitFields(nodes, last, cpu)

		// Device passes already name their physical operands. A direct
		// snapshot or point copy can bypass the passes entirely.
		gpu := func(i int) {
			if nodes[i].GPUInput() && seen[i] != event+1 {
				seen[i] = event + 1
				readers[i] = append(readers[i], event)
			}
		}
		for _, pass := range b.Passes {
			for _, i := range pass.Inputs {
				gpu(i)
			}
		}
		for _, i := range b.FieldReads {
			gpu(i)
		}
		for _, i := range b.Reads {
			if n := &nodes[i]; n.Op == program.Index {
				gpu(n.From)
			}
		}
	}
	return readers
}
