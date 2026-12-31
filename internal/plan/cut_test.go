// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// Enumerate placements directly from declaration edges. Do not use the
// planner's network, residual capacities, slot numbers or cost accounting.
func exhaustive(g program.Graph) (int, int) {
	best, intersection := len(g.Nodes)*3+1, 0
	for mask := 0; mask < 1<<len(g.Nodes); mask++ {
		gpu := func(i int) bool { return mask&(1<<i) != 0 }
		valid := true
		moved := make(map[int]bool)
		for i, n := range g.Nodes {
			if n.Place == program.GPU && !gpu(i) || n.Place == program.CPU && gpu(i) {
				valid = false
				break
			}
			for _, j := range []int{n.From, n.Other} {
				if j < 0 || gpu(i) == gpu(j) {
					continue
				}
				if gpu(i) && g.Nodes[j].Pending {
					valid = false
				}
				moved[j] = true
			}
		}
		if !valid {
			continue
		}
		for _, u := range g.Uses {
			if gpu(u.Node) && g.Nodes[u.Node].Op != program.Store {
				moved[u.Node] = true
			}
		}
		if len(moved) < best {
			best, intersection = len(moved), mask
		} else if len(moved) == best {
			intersection &= mask
		}
	}
	return best, intersection
}

func add(x, y uint32) uint32 { return x + y }

func TestMinimumSharedCut(t *testing.T) {
	// Two GPU sources and a CPU source. Each of four movable joins
	// may reuse any earlier value. All nodes are live in every program.
	for shape := range 3 * 4 * 5 * 6 {
		// Four optional host consumers and one optional GPU destination.
		for ports := range 32 {
			g, err := program.Link(func(v lane.Event) {
				a := lane.GPUInput[uint32](v, "a")
				b := lane.GPUInput[uint32](v, "b")
				c := lane.CPUInput[uint32](v, "c")
				vals := []lane.Value[uint32]{a, b, c}
				x := lane.Map2(add, a, b)
				k := shape
				for i := range 4 {
					if ports&(1<<i) != 0 {
						lane.Later(v, fmt.Sprint(i), x)
					}
					y := vals[k%len(vals)]
					k /= len(vals)
					vals = append(vals, x)
					x = lane.Map2(add, x, y)
				}
				lane.Later(v, "final", lane.OnCPU2(add, x, c))
				if ports&16 != 0 {
					lane.Store(v, "surface", x)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 64})
			if err != nil {
				t.Fatal(err)
			}
			cost, mask := exhaustive(g)
			if p.Words != cost {
				t.Fatalf("shape %d, ports %d: %d words, want %d", shape, ports, p.Words, cost)
			}
			for i, on := range p.Device {
				if on != (mask&(1<<i) != 0) {
					t.Fatalf("shape %d ports %d: %v want %b", shape, ports, p.Device, mask)
				}
			}
		}
	}
}

func storeGraph(t testing.TB, delayed bool) program.Graph {
	t.Helper()
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.CPUInput[uint32](v, "y")
		sum := lane.Map2(add, x, y)
		lane.Later(v, "input", x)
		lane.Later(v, "first", sum)
		lane.Later(v, "second", sum)
		if delayed {
			y = lane.OnCPU2(add, x, y)
		}
		lane.Store(v, "out", lane.OnGPU2(add, sum, y))
		lane.Map2(add, x, x) // unused
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestStorePlacement(t *testing.T) {
	for _, delayed := range []bool{false, true} {
		g := storeGraph(t, delayed)
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 12})
		if err != nil {
			t.Fatal(err)
		}
		// Immediate submission forces sum onto the GPU. Once the store
		// must wait, the two host results can use the CPU sum instead.
		outputs, uploads := []int{0, 2}, []int{1}
		if delayed {
			outputs, uploads = []int{0}, []int{2, 3}
		}
		b := p.Events[0]
		if p.Device[2] == delayed || p.Device[len(g.Nodes)-1] || p.Words != 3 ||
			!slices.Equal(b.Outputs, outputs) || !slices.Equal(b.Uploads, uploads) {
			t.Fatalf("delayed=%t: placement %v, %d words, %+v", delayed, p.Device, p.Words, b)
		}
	}
}

func BenchmarkScalarPlan(b *testing.B) {
	for _, name := range []string{"Immediate", "Delayed"} {
		b.Run(name, func(b *testing.B) {
			delayed := name == "Delayed"
			g := storeGraph(b, delayed)
			limits := plan.Limits{StorageBuffers: 8, TransferBytes: 12}
			b.ReportAllocs()
			for b.Loop() {
				p, err := plan.Direct(g, limits)
				if err != nil {
					b.Fatal(err)
				}
				if p.Words != 3 || p.Device[2] == delayed {
					b.Fatal(p.Words, p.Device)
				}
			}
		})
	}
}

func TestUploadScope(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		lane.Store(v, "a", x)
		lane.Store(v, "b", x)
		lane.Store(v.Child("tap"), "c", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	if p.Words != 2 || p.Events[0].Bindings() != 3 || p.Events[1].Bindings() != 2 {
		t.Fatal("each event needs one shared upload", p.Events)
	}
	split, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 4})
	if err != nil || len(split.Events[0].Stages) != 2 || split.Words != p.Words {
		t.Fatal("did not split the destinations sharing one upload", err)
	}
	if _, err := plan.Direct(g, plan.Limits{StorageBuffers: 1, TransferBytes: 4}); err == nil {
		t.Fatal("impossible profile accepted")
	}
}

func TestStageBoundary(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.OnCPU2(add, x, x)
		lane.Later(v, "result", lane.OnGPU2(add, x, y))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if p.Words != 3 || len(b.Stages) != 2 || len(b.Stages[1].Wait) != 1 || len(b.Stages[1].Loads) != 2 || len(b.Stages[1].Prior) != 1 {
		t.Fatal(p.Words, b)
	}
	trace, err := p.Explain("result")
	if err != nil || !strings.Contains(trace, "pass 2 of view") || strings.Count(trace, "4 bytes in one map") != 2 || !strings.Contains(trace, "upload v1 once") {
		t.Fatal(trace, err)
	}
}
