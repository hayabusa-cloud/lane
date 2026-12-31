// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package plan partitions the demanded graph into CPU and GPU work.
package plan

import (
	"fmt"
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// Limits are facts about the target profile, independent of this plan.
type Limits struct {
	StorageBuffers int
	TransferBytes  int // per scalar buffer, including resident storage
}

// Batch contains a CPU prefix, linked compute passes, selected words
// and a CPU suffix. Inputs lists distinct buffers in order of first use.
// Nodes lists the scalar computations, including projections that read
// different words through the same binding.
type Batch struct {
	Inputs, Uploads, Nodes, Outputs, Reads, Stores []int
	Parameters                                     int   // prefix of Uploads bound by field passes
	SharedParameters                               bool  // a scalar dispatch reads at least one field parameter
	Fields                                         []int // GPU field consumers: stores, reductions and collective selections
	Snapshots, FieldUploads, FieldReads            []int // whole results and dynamic transfer groups
	Passes                                         []FieldPass
	FieldBindings                                  int
	RootStore                                      int         // sole destination of a reduction, zero if absent
	Stages                                         []Stage     // empty on the direct path
	Memory                                         map[int]int // resident declaration to word in this occurrence
	Prefix, Suffix                                 []int
}

// Bytes counts scalar readback traffic across all submissions.
func (b Batch) Bytes() int { return 4 * (len(b.Outputs) + len(b.Reads)) }

// DirectBytes is the size of the map outside staged passes. Each pass
// maps its own outputs from a range bounded by the resident buffer.
func (b Batch) DirectBytes() int {
	if len(b.Stages) > 0 {
		return 4 * len(b.Reads)
	}
	return b.Bytes()
}

func (b Batch) Bindings() int {
	if len(b.Stages) == 0 {
		return b.directBindings()
	}
	n := 0
	for _, s := range b.Stages {
		n = max(n, s.Bindings())
	}
	return n
}

func (b *Batch) directBindings() int {
	n := len(b.Inputs) + len(b.Stores)
	if len(b.Outputs) > 0 {
		n++
	}
	if len(b.ScalarUploads()) > 0 {
		n++
	}
	return n
}

// ScalarUploads lists the words in scalar binding order. Keep the field
// prefix only when a scalar operand shares it. Otherwise each buffer
// starts at word zero and can be prepared independently.
func (b Batch) ScalarUploads() []int {
	if b.SharedParameters {
		return b.Uploads
	}
	return b.Uploads[b.Parameters:]
}

// The target limits each buffer separately. Traffic counts every word.
func (b Batch) peakUploadWords() int {
	return max(b.Parameters, len(b.ScalarUploads()))
}

type Plan struct {
	Graph  program.Graph
	Limits Limits
	Events []Batch
	Slot   []int
	Phase  []int   // one-based staged pass, or zero on the direct path
	Usage  []Usage // field requirements
	Device []bool
	Words  int
	Cost   int // transfers plus execution prices

	lastReader []fieldRead // final CPU reads of private fields
}

// Direct selects a minimum-cost placement that fits the target under
// this scheduler. Multiple uses of one declaration share a boundary slot.
func Direct(g program.Graph, limits Limits) (Plan, error) {
	if err := checkReadiness(g); err != nil {
		return Plan{}, err
	}
	live := g.Demand(nil)
	// Reserve space for every possible legal cut, including on 32-bit hosts.
	bound := uint64(len(g.Nodes))*3 + 1
	for i, n := range g.Nodes {
		if live[i] && n.Cost != nil {
			bound += uint64(max(n.Cost.CPU, n.Cost.GPU))
		}
	}
	if bound > uint64(^uint(0)>>1) {
		return Plan{}, fmt.Errorf("placement cost exceeds host capacity")
	}
	pinned, movable := scalarPins(g, live)
	// A point copy needs no shader. With no storage bindings, every
	// movable scalar must stay on the host, regardless of its price.
	c := compiler{g, limits, live, pinned, movable && limits.StorageBuffers > 0, int(bound)}
	p, err := c.solve(nil)
	if problem, ok := err.(overflow); ok {
		if c.movable {
			return c.fit(p, problem)
		}
		err = problem.error
	}
	if err != nil {
		return Plan{}, err
	}
	return p, nil
}

type compiler struct {
	g            program.Graph
	limits       Limits
	live, pinned []bool
	movable      bool
	hard         int
}

func (c compiler) solve(fixed map[int]bool) (Plan, error) {
	g, limits, live := c.g, c.limits, c.live
	p := Plan{Graph: g, Limits: limits, Events: make([]Batch, len(g.Events)), Slot: make([]int, len(g.Nodes)), Device: c.pinned}
	p.Usage = make([]Usage, len(g.Nodes))
	for i, e := range g.Events {
		// Admission precedes every input, regardless of declaration order.
		p.Events[i].Prefix = append(p.Events[i].Prefix, e.Gates...)
	}
	wanted := publications(g, live, nil)
	if err := p.prepareFields(live, wanted); err != nil {
		return Plan{}, err
	}
	// With no movable scalar, the pins already give the only placement.
	// Otherwise each candidate needs its own assignment.
	var minimum int
	if c.movable {
		p.Device = make([]bool, len(g.Nodes))
		cost, err := p.place(live, c.pinned, fixed, c.hard)
		if err != nil {
			return Plan{}, err
		}
		minimum = cost
	}
	// Roots needed only on the host go straight to the copy encoder.
	resident := make([]bool, len(g.Nodes))
	for i := range g.Nodes {
		if live[i] && p.Device[i] {
			n := &g.Nodes[i]
			for _, j := range []int{n.From, n.Other} {
				if j >= 0 && g.Nodes[j].Event == n.Event {
					resident[j] = true
				}
			}
		}
	}
	uploaded := make(map[[2]int]bool)
	for event, b := range p.Events {
		for _, i := range b.Uploads {
			uploaded[[2]int{event, i}] = true
		}
	}
	p.transfers(live, wanted, func(event, node int) {
		key := [2]int{event, node}
		b := &p.Events[event]
		if parameter, exists := uploaded[key]; !exists {
			uploaded[key] = false
			b.Uploads = append(b.Uploads, node)
		} else if parameter {
			b.SharedParameters = true
		}
	})
	if !c.movable {
		// Count each required upload and each published GPU scalar once.
		minimum = len(uploaded)
		for i, publish := range wanted {
			if publish && p.Device[i] {
				minimum++
			}
		}
	}
	for i := range g.Nodes {
		if !live[i] {
			continue
		}
		n := &g.Nodes[i]
		b := &p.Events[n.Event]
		if n.Op == program.Guard {
			continue
		}
		switch {
		case n.Op == program.Store:
			if n.Shape != program.Words {
				b.Stores = append(b.Stores, i)
			}
		case p.Device[i]:
			if n.Op == program.ReduceTree && !resident[i] {
				b.Reads = append(b.Reads, i)
				continue
			}
			if n.Op == program.Source || n.Op == program.ReduceTree {
				root := b.FieldResult(g, i)
				if root == i || !slices.Contains(b.Inputs, root) {
					b.Inputs = append(b.Inputs, root)
				}
			}
			b.Nodes = append(b.Nodes, i)
		case n.Op == program.Index && n.Pending:
			b.Reads = append(b.Reads, i)
			minimum++
			if g.Nodes[n.From].GPUInput() {
				p.Usage[n.From] |= Copy
			}
		case n.Op == program.Field && (n.Pending || n.Bulk == ""):
			// Pointwise expressions are fused into the consuming operation.
		case n.Shape == program.Words || !n.Pending:
			b.Prefix = append(b.Prefix, i)
			if n.Bulk != "" && !wanted[i] && p.lastReader == nil {
				p.findLastReaders(live, wanted)
			}
		default:
			b.Suffix = append(b.Suffix, i)
		}
	}
	for i, n := range g.Nodes {
		if p.Device[i] && wanted[i] && (n.Op != program.ReduceTree || resident[i]) {
			b := &p.Events[n.Event]
			p.Slot[i] = len(b.Outputs)
			b.Outputs = append(b.Outputs, i)
		}
	}
	for _, b := range p.Events {
		p.Words += len(b.Outputs) + len(b.Uploads) + len(b.Reads)
	}
	p.Cost = p.Words
	for i, n := range g.Nodes {
		if !live[i] {
			continue
		}
		if price := n.Cost; price != nil {
			charge := int(price.CPU)
			if p.Device[i] {
				charge = int(price.GPU)
			}
			p.Cost += charge
			if !c.movable {
				minimum += charge
			}
		}
	}
	if p.Cost != minimum {
		return Plan{}, fmt.Errorf("materialized cost %d for a cut of %d", p.Cost, minimum)
	}
	if err := p.schedule(); err != nil {
		return p, err
	}
	for _, b := range p.Events {
		for j, id := range b.Reads {
			p.Slot[id] = j
			if len(b.Stages) == 0 {
				p.Slot[id] += len(b.Outputs)
			}
		}
		if len(b.Stages) == 0 {
			for j, id := range b.Stores {
				p.Slot[id] = b.Bytes()/4 + j
			}
		}
	}
	return p, p.verifySchedule()
}

// An outgoing group pays once if a device result has any host observer.
// The reverse group pays once per consuming event if a host result has
// any device user. A cross-event edge always passes through the host.
func (p Plan) place(live, pinned []bool, fixed map[int]bool, hard int) (int, error) {
	g := p.Graph
	net := make(network, 2+2*len(g.Nodes))
	v := func(i int) int { return 2 + 2*i }
	out := func(i int) int { return 3 + 2*i }
	uploads := make(map[[2]int]int)
	// Field passes already require these ready words. A scalar consumer
	// in the same event has zero marginal transfer cost.
	constant := 0
	for event, b := range p.Events {
		constant += len(b.Uploads)
		for _, j := range b.Uploads {
			uploads[[2]int{event, j}] = device
		}
	}
	for i, n := range g.Nodes {
		if !live[i] || n.Shape == program.Words {
			continue
		}
		if price := n.Cost; price != nil {
			if price.CPU > 0 {
				net.connect(device, v(i), int(price.CPU))
			}
			if price.GPU > 0 {
				net.connect(v(i), host, int(price.GPU))
			}
		}
		gpu := pinned[i]
		can := gpu || n.Pending && n.Place == program.Auto
		if on, ok := fixed[i]; ok {
			gpu, can = on, on
		}
		if gpu {
			net.connect(device, v(i), hard)
		}
		if !can {
			net.connect(v(i), host, hard)
		}
		if can && n.Op != program.Store {
			net.connect(v(i), out(i), 1)
		}
		for _, j := range []int{n.From, n.Other} {
			if j < 0 || g.Nodes[j].Shape == program.Words {
				continue
			}
			target, origin := v(i), v(j)
			if g.Nodes[j].Event != n.Event {
				target, origin = host, host
			}
			if g.Nodes[j].Pending {
				net.connect(out(j), target, hard)
			}
			if can {
				key := [2]int{n.Event, j}
				u, ok := uploads[key]
				if ok && u == device {
					continue
				}
				if !ok {
					u = net.vertex()
					uploads[key] = u
					net.connect(u, origin, 1)
				}
				net.connect(v(i), u, hard)
			}
		}
	}
	for _, u := range g.Uses {
		if n := g.Nodes[u.Node]; n.Shape != program.Words && n.Op != program.Store {
			net.connect(out(u.Node), host, hard)
		}
	}
	side, cost := net.solve()
	if side == nil || cost >= hard {
		return 0, fmt.Errorf("cannot certify a legal placement")
	}
	for i := range g.Nodes {
		p.Device[i] = side[v(i)] != 0
	}
	return cost + constant, nil
}

// scalarPins marks forced GPU scalars and reports whether any live scalar
// still has a placement choice. First find stores that can submit on entry.
func scalarPins(g program.Graph, live []bool) ([]bool, bool) {
	gpu := make([]bool, len(g.Nodes))
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if !live[i] || !n.Pending || n.Shape == program.Words {
			continue
		}
		can := n.Place != program.CPU
		for _, j := range []int{n.From, n.Other} {
			if j >= 0 && g.Nodes[j].Shape != program.Words && g.Nodes[j].Pending && (!gpu[j] || n.Event != g.Nodes[j].Event) {
				can = false
			}
		}
		gpu[i] = can
	}
	for i := range g.Nodes {
		gpu[i] = gpu[i] && g.Nodes[i].Op == program.Store
	}
	// Only immediate stores force pending operands onto the device.
	// A GPU pin outside those dependencies can wait for a host upload.
	movable := false
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		n := &g.Nodes[i]
		if !gpu[i] {
			if live[i] && n.Shape != program.Words {
				gpu[i] = n.Place == program.GPU
				movable = movable || n.Place == program.Auto && n.Pending
			}
			continue
		}
		for _, j := range []int{n.From, n.Other} {
			if j >= 0 && g.Nodes[j].Pending && g.Nodes[j].Shape != program.Words {
				gpu[j] = true
			}
		}
	}
	return gpu, movable
}
