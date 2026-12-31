// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// Each terminal GPU map publishes one result. With no GPU map
// the root alone goes in the direct copy batch. Otherwise the root and
// all its GPU maps fit in one phase, with one binding for their outputs.
type consumers struct {
	free, gpu int
	host      bool // a separate observation, capture or CPU pin needs the root
}

func (r consumers) words(take int) (copies, resident int) {
	resident = r.gpu + take
	if resident == 0 {
		return 1, 0
	}
	if r.host || take < r.free {
		resident++
	}
	return 0, resident
}

type rootMaps struct {
	consumers
	ids []int
}

type terminals struct {
	copies, resident int   // fixed occupancy
	single           []int // independent one-word choices
	shared           []rootMaps
}

// Recognize only local maps of one pending root. A second argument may
// repeat that root. Other dependencies require the general cut search.
func (c compiler) terminalMaps(event int) *terminals {
	g := c.g
	nodes := g.Events[event].Nodes
	roots := make(map[int]consumers)
	var t terminals
	for _, i := range nodes {
		n := &g.Nodes[i]
		if !c.live[i] || !n.Pending || n.Shape == program.Words {
			continue
		}
		switch n.Op {
		case program.Index:
			t.copies++
		case program.ReduceTree:
			roots[i] = consumers{}
		case program.Scalar:
			r, ok := roots[n.From]
			if !ok || n.Other >= 0 && n.Other != n.From {
				return nil
			}
			switch {
			case c.pinned[i]:
				r.gpu++
			case n.Place == program.Auto:
				r.free++
			default:
				r.host = true
			}
			roots[n.From] = r
		default:
			return nil
		}
	}
	observe := func(i int) {
		if r, ok := roots[i]; ok {
			r.host = true
			roots[i] = r
		}
	}
	for _, u := range g.Uses {
		observe(u.Node)
	}
	for i := range g.Nodes {
		if n := &g.Nodes[i]; n.Event != event && c.live[i] {
			observe(n.From)
			observe(n.Other)
		}
	}
	// Only shared roots need their own lists. Allocate exactly one slot
	// per movable map and fill them in declaration order for stable ties.
	groups := make(map[int]int)
	singles := 0
	for _, i := range nodes {
		r, ok := roots[i]
		switch {
		case !ok:
			continue
		case r.free == 0:
			d, w := r.words(0)
			t.copies += d
			t.resident += w
		case r.free == 1 && !r.host && r.gpu == 0:
			singles++
		default:
			groups[i] = len(t.shared)
			t.shared = append(t.shared, rootMaps{r, make([]int, 0, r.free)})
		}
	}
	t.single = make([]int, 0, singles)
	for _, i := range nodes {
		n := &g.Nodes[i]
		if !c.live[i] || !n.Pending || n.Op != program.Scalar || n.Place != program.Auto || c.pinned[i] {
			continue
		}
		if j, ok := groups[n.From]; ok {
			r := &t.shared[j]
			r.ids = append(r.ids, i)
		} else {
			t.single = append(t.single, i)
		}
	}
	return &t
}

// A layout witnesses one choice of GPU counts through a prefix of roots.
type layout struct {
	copies, resident int
	cost, take       int
	prev             *layout
}

// Equal occupancies admit the same remaining choices. Retain a cheapest
// witness for each pair, keeping the first on ties.
func (r rootMaps) extend(row []layout, limit int, delta func(int) int) []layout {
	next := make([]layout, 0, len(row))
	index := make(map[[2]int]int, len(row))
	for i := range row {
		p := &row[i]
		price := p.cost
		for take := 0; take <= len(r.ids); take++ {
			if take > 0 {
				price += delta(r.ids[take-1])
			}
			d, w := r.words(take)
			copies, resident := p.copies+d, p.resident+w
			if resident > limit {
				break // another GPU map cannot reduce resident occupancy
			}
			if copies > limit {
				continue
			}
			candidate := layout{copies, resident, price + d + w, take, p}
			key := [2]int{copies, resident}
			if j, ok := index[key]; !ok {
				index[key] = len(next)
				next = append(next, candidate)
			} else if candidate.cost < next[j].cost {
				next[j] = candidate
			}
		}
	}
	return next
}

func delta(g program.Graph, i int) int {
	if cost := g.Nodes[i].Cost; cost != nil {
		return int(cost.GPU) - int(cost.CPU)
	}
	return 0
}

func (t *terminals) fit(g program.Graph, limit int, fixed map[int]bool) bool {
	// Even a shared root must publish at least one word.
	if t.copies > limit || t.resident > limit ||
		t.copies+t.resident+len(t.single)+len(t.shared) > 2*limit {
		return false
	}
	price := func(i int) int { return delta(g, i) }
	// At a fixed count every subset of a root's maps has identical
	// occupancy. The cheapest subset is a prefix in price order.
	compare := func(i, j int) int { return price(i) - price(j) }
	row := []layout{{copies: t.copies, resident: t.resident}}
	for _, r := range t.shared {
		slices.SortStableFunc(r.ids, compare)
		row = r.extend(row, limit, price)
		if len(row) == 0 {
			return false
		}
	}

	// Independent maps each transfer one word. Finish every prefix in
	// constant time by clamping the cheapest count to the space left.
	slices.SortStableFunc(t.single, compare)
	prices := make([]int, len(t.single)+1)
	cheaper := 0
	for k, i := range t.single {
		d := price(i)
		prices[k+1] = prices[k] + d
		if d < 0 {
			cheaper++
		}
	}
	var best *layout
	var cost, count int
	for i := range row {
		p := &row[i]
		lo := max(0, len(t.single)+p.copies-limit)
		hi := min(len(t.single), limit-p.resident)
		if lo > hi {
			continue
		}
		k := min(hi, max(lo, cheaper))
		if total := p.cost + prices[k]; best == nil || total < cost {
			best, cost, count = p, total, k
		}
	}
	if best == nil {
		return false
	}
	pin := func(ids []int, take int) {
		for k, i := range ids {
			fixed[i] = k < take
		}
	}
	pin(t.single, count)
	for _, r := range slices.Backward(t.shared) {
		pin(r.ids, best.take)
		best = best.prev
	}
	return true
}
