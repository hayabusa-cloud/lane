// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

// The GPU is the source, the CPU the sink. Each finite arc represents
// a shared word or the execution price of one kernel.
const (
	device = iota
	host
)

type arc struct {
	to, reverse, residual, capacity int
}

type network [][]arc

func (n *network) vertex() int {
	id := len(*n)
	*n = append(*n, nil)
	return id
}

func (n network) connect(a, b, capacity int) {
	if a == b {
		return
	}
	i, j := len(n[a]), len(n[b])
	n[a] = append(n[a], arc{b, j, capacity, capacity})
	n[b] = append(n[b], arc{a, i, 0, 0})
}

// Certify optimality without relying on the search order. Each original
// arc carries its reverse residual as flow. A feasible flow gives a lower
// bound on every cut. Equality with this partition makes the bound tight.
func (n network) certified(side, balance []int, total int) bool {
	clear(balance)
	cost := 0
	for i, edges := range n {
		for _, e := range edges {
			if e.capacity == 0 {
				continue
			}
			f := n[e.to][e.reverse].residual
			if f < 0 || f > e.capacity || e.residual != e.capacity-f {
				return false
			}
			balance[i] += f
			balance[e.to] -= f
			if side[i] != 0 && side[e.to] == 0 {
				cost += e.capacity
			}
		}
	}
	for _, b := range balance[2:] {
		if b != 0 {
			return false
		}
	}
	return side[device] != 0 && side[host] == 0 && balance[device] == total && balance[host] == -total && cost == total
}

// Blocking flows in the level graph. After the last search, reachability
// selects the smallest device side among minimum cuts, including ties.
func (n network) solve() ([]int, int) {
	level := make([]int, len(n))
	next := make([]int, len(n))
	queue := make([]int, 0, len(n))
	var push func(int, int) int
	push = func(v, limit int) int {
		if v == host {
			return limit
		}
		for next[v] < len(n[v]) {
			e := &n[v][next[v]]
			if e.residual > 0 && level[e.to] == level[v]+1 {
				if d := push(e.to, min(limit, e.residual)); d > 0 {
					e.residual -= d
					n[e.to][e.reverse].residual += d
					return d
				}
			}
			next[v]++
		}
		return 0
	}
	total := 0
	for {
		clear(level)
		level[device] = 1
		queue = append(queue[:0], device)
		for i := 0; i < len(queue); i++ {
			v := queue[i]
			for _, e := range n[v] {
				if e.residual > 0 && level[e.to] == 0 {
					level[e.to] = level[v] + 1
					queue = append(queue, e.to)
				}
			}
		}
		if level[host] == 0 {
			if !n.certified(level, next, total) {
				return nil, 0
			}
			return level, total
		}
		clear(next)
		for {
			d := push(device, int(^uint(0)>>1))
			if d == 0 {
				break
			}
			total += d
		}
	}
}
