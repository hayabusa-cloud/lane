// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// Only a scalar resource rejection can be repaired by moving a kernel.
type overflow struct {
	event int
	error
}

// A different layout must accommodate at least the minimum traffic
// under the decisions already fixed for this branch.
func (c compiler) possible(event int, b *Batch, fixed map[int]bool) bool {
	limit := c.limits.TransferBytes / 4
	// Field parameters cost the same for every placement. A candidate
	// with disjoint uploads can keep them outside both scalar buffers.
	extra := len(b.Uploads) - b.Parameters + len(b.Outputs) + len(b.Reads) - limit
	// A priced optimum need not minimize physical traffic.
	for _, i := range c.g.Events[event].Nodes {
		if c.g.Nodes[i].Cost != nil {
			extra = 0
			break
		}
	}
	if extra > limit {
		return false
	}
	var points, roots, ready int
	for _, i := range c.g.Events[event].Nodes {
		n := &c.g.Nodes[i]
		if !c.live[i] || !n.Pending || n.Shape == program.Words {
			continue
		}
		switch n.Op {
		case program.Index:
			points++
			continue
		case program.ReduceTree:
			roots++
			continue
		}
		if n.Place == program.CPU {
			continue
		}
		if n.Place == program.Auto && !c.pinned[i] {
			if on, set := fixed[i]; set && !on {
				continue
			}
		}
		// Count uses, an upper bound even when several share an upload.
		for _, j := range []int{n.From, n.Other} {
			if j >= 0 && !c.g.Nodes[j].Pending {
				ready++
			}
		}
	}
	// A direct batch can separate only ready uploads from the packed map.
	// A staged batch separates point copies and independent reduction roots
	// from resident words. Only the roots can move into a scalar pass.
	return points <= limit && extra <= max(ready, points+roots)
}

// Each disjoint path from a forced GPU scalar to a host use needs
// its own word in the direct readback or resident buffer. Selections
// and independent reduction roots can use a separate map.
func (c compiler) exceedsOutputLimit(event, limit int) bool {
	g := c.g
	candidate := func(i int) bool {
		n := &g.Nodes[i]
		return n.Event == event && n.Pending && n.Place != program.CPU &&
			n.Shape != program.Words && (n.Op == program.Source || n.Op == program.Scalar)
	}
	// A mark represents one path ending at a host use. Repeated uses
	// of the same declaration can share a word.
	need := make([]bool, len(g.Nodes))
	for _, u := range g.Uses {
		need[u.Node] = candidate(u.Node)
	}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		if !c.live[i] {
			continue
		}
		if need[i] && c.pinned[i] {
			limit--
			if limit < 0 {
				return true
			}
			continue
		}
		// A capture or CPU consumer needs every local device operand.
		// A movable join can publish a single word for both operands,
		// so extend its path through at most one unmarked predecessor.
		n := &g.Nodes[i]
		boundary := n.Event != event || n.Place == program.CPU
		if !boundary && !need[i] {
			continue
		}
		for j := range n.Dependencies {
			if need[j] || !candidate(j) {
				continue
			}
			need[j] = true
			if !boundary {
				break
			}
		}
	}
	return false
}

// Consecutive terminal maps of the same operands have identical waits
// and binding requirements. Each device result publishes one word. Only
// their device count affects capacity, even for captures by a child.
func (c compiler) runs(event int) [][]int {
	g := c.g
	local := make([]bool, len(g.Nodes))
	var free []int
	for _, i := range g.Events[event].Nodes {
		if !c.live[i] {
			continue
		}
		n := &g.Nodes[i]
		for j := range n.Dependencies {
			local[j] = true
		}
		if n.Op == program.Scalar && n.Pending && n.Place == program.Auto && !c.pinned[i] {
			free = append(free, i)
		}
	}
	var runs [][]int
	for len(free) != 0 {
		i, size := free[0], 1
		n := &g.Nodes[i]
		for !local[i] && size < len(free) {
			j := free[size]
			m := &g.Nodes[j]
			if j != i+size || local[j] || n.From != m.From || n.Other != m.Other {
				break
			}
			size++
		}
		run := free[:size]
		slices.SortStableFunc(run, func(i, j int) int { return delta(g, i) - delta(g, j) })
		runs = append(runs, run)
		free = free[size:]
	}
	return runs
}

// Each capture has a host endpoint. Its publication is charged at the
// producer and each upload at its own consumer. Both capacity and price
// therefore separate by event. Keep a cheapest feasible repair before
// considering the next overflow, even if several local optima tie.
func (c compiler) fit(initial Plan, problem overflow) (Plan, error) {
	fixed := make(map[int]bool)
	for {
		event := problem.event
		best, next, err := c.repair(initial, event, fixed)
		if err != nil {
			return Plan{}, err
		}
		if best.Events == nil {
			return Plan{}, problem.error
		}
		if next.error == nil {
			return best, nil
		}
		initial, problem = best, next
	}
}

// In a mixed run both devices already use the operands. Each extra GPU
// map adds one published word to either layout. On a local overflow,
// subtract the excess of the smaller available layout from the count.
func (p *Plan) mixedLimit(event, count int) int {
	b := &p.Events[event]
	limit := p.Limits.TransferBytes / 4
	if len(b.Reads) > limit || b.peakUploadWords() > limit {
		return 0
	}
	words := len(b.Reads) + len(b.Outputs)
	if len(b.Stages) != 0 {
		if p.requiresStages(b) {
			words = len(b.Memory)
		} else {
			// Reducing the output count can restore a packed readback.
			words = min(words, len(b.Memory))
		}
	}
	return count - (words - limit)
}

// Both endpoints can change operand demand. Between them, each extra
// publication costs a word. Stop at the first nonnegative increment.
func (p *Plan) preferredMixed(event int, run []int, count int) int {
	take := 1
	for take < len(run)-1 && delta(p.Graph, run[take]) < -1 {
		take++
	}
	if count > 0 && count < len(run) {
		// The rejected minimum already measured the mixed layout.
		take = min(take, p.mixedLimit(event, count))
	}
	return take
}

// Only the final run has a fixed context. If its preferred split fails,
// try the largest feasible prefix and restore the pins for the next trial.
func (c compiler) solveMixed(event int, prefix []int, fixed map[int]bool) (Plan, error) {
	p, err := c.solve(fixed)
	if failure, ok := err.(overflow); !ok || failure.event != event {
		return p, err
	}
	take := p.mixedLimit(event, len(prefix))
	if take <= 0 {
		return p, err
	}
	for _, i := range prefix[take:] {
		fixed[i] = false
	}
	p, err = c.solve(fixed)
	for _, i := range prefix[take:] {
		fixed[i] = true
	}
	return p, err
}

func (c compiler) repair(initial Plan, event int, fixed map[int]bool) (Plan, overflow, error) {
	limit := c.limits.TransferBytes / 4
	if initial.Events[event].Parameters > limit {
		return Plan{}, overflow{}, nil
	}
	if maps := c.terminalMaps(event); maps != nil {
		if !maps.fit(c.g, limit, fixed) {
			return Plan{}, overflow{}, nil
		}
		p, err := c.solve(fixed)
		if next, ok := err.(overflow); ok && next.event > event {
			return p, next, nil
		}
		return p, overflow{}, err
	}
	if len(initial.Events[event].Outputs) > limit && c.exceedsOutputLimit(event, limit) {
		return Plan{}, overflow{}, nil
	}
	// Partition by the first count that differs from the rejected minimum.
	// Each constrained cut bounds the cost of its entire branch.
	runs := c.runs(event)
	var best Plan
	var next overflow
	var search func(Plan, [][]int) error
	search = func(p Plan, rest [][]int) error {
		if len(rest) == 0 || !c.possible(event, &p.Events[event], fixed) {
			return nil
		}
	branches:
		for k, run := range rest {
			count := 0
			for _, i := range run {
				if p.Device[i] {
					count++
				}
				fixed[i] = false
			}
			last := k+1 == len(rest) && len(run) > 2
			preferred := 0
			if last {
				preferred = p.preferredMixed(event, run, count)
			}
			for take := 0; take <= len(run); take++ {
				if take != 0 {
					fixed[run[take-1]] = true
				}
				if take == count {
					continue
				}
				var q Plan
				var err error
				if last && take > 0 && take < len(run) {
					if take != preferred {
						continue
					}
					q, err = c.solveMixed(event, run[:take], fixed)
				} else {
					q, err = c.solve(fixed)
				}
				failure, rejected := err.(overflow)
				if err != nil && !rejected {
					return err
				}
				if best.Events != nil && q.Cost >= best.Cost {
					continue
				}
				if rejected && failure.event == event {
					if err := search(q, rest[k+1:]); err != nil {
						return err
					}
				} else {
					best, next = q, failure
				}
				if best.Events != nil && best.Cost == p.Cost {
					break branches
				}
			}
			for _, i := range run {
				fixed[i] = p.Device[i]
			}
		}
		for _, run := range rest {
			for _, i := range run {
				delete(fixed, i)
			}
		}
		return nil
	}
	err := search(initial, runs)
	if next.error != nil {
		for _, run := range runs {
			for _, i := range run {
				fixed[i] = best.Device[i]
			}
		}
	}
	return best, next, err
}
