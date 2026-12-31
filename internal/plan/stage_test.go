// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/parallel"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// Count unique host copies and (event,operand) uploads for every assignment.
// All nodes in this family are demanded and all movable nodes are pending.
func minimum(g program.Graph) (int, int) {
	best, intersection := 3*len(g.Nodes)+1, 0
masks:
	for mask := range 1 << len(g.Nodes) {
		gpu := func(i int) bool { return mask&(1<<i) != 0 }
		reads := map[int]bool{}
		writes := map[[2]int]bool{}
		for i, n := range g.Nodes {
			if n.Place != program.Auto && gpu(i) != (n.Place == program.GPU) {
				continue masks
			}
			for _, j := range []int{n.From, n.Other} {
				if j < 0 {
					continue
				}
				capture := n.Event != g.Nodes[j].Event
				if gpu(j) && (capture || !gpu(i)) {
					reads[j] = true
				}
				if gpu(i) && (capture || !gpu(j)) {
					writes[[2]int{n.Event, j}] = true
				}
			}
		}
		for _, u := range g.Uses {
			if gpu(u.Node) {
				reads[u.Node] = true
			}
		}
		if cost := len(reads) + len(writes); cost < best {
			best, intersection = cost, mask
		} else if cost == best {
			intersection &= mask
		}
	}
	return best, intersection
}

func TestReturns(t *testing.T) {
	limits := plan.Limits{StorageBuffers: 2, TransferBytes: 64}
	for shape := range 3 * 4 * 5 {
		for pins := range 81 {
			for _, child := range []bool{false, true} {
				g, err := program.Link(func(v lane.Event) {
					x := lane.GPUInput[uint32](v, "x")
					if child {
						v = v.Child("next")
					}
					y := lane.GPUInput[uint32](v, "y")
					vals := []lane.Value[uint32]{x, y}
					k, q := shape, pins
					for i := range 4 {
						switch q % 3 {
						case 0:
							x = lane.Map2(add, x, y)
						case 1:
							x = lane.OnCPU2(add, x, y)
						case 2:
							x = lane.OnGPU2(add, x, y)
						}
						if i == 1 && shape%2 == 0 {
							lane.Later(v, "middle", x)
						}
						vals = append(vals, x)
						y = vals[k%len(vals)]
						k /= len(vals)
						q /= 3
					}
					lane.Later(v, "out", x)
				})
				if err != nil {
					t.Fatal(err)
				}
				p, err := plan.Direct(g, limits)
				if err != nil {
					t.Fatalf("shape %d, pins %d, child %t: %v", shape, pins, child, err)
				}
				cost, mask := minimum(g)
				for i, on := range p.Device {
					if p.Words != cost || on != (mask&(1<<i) != 0) {
						t.Fatalf("shape %d, pins %d, child %t: got %d %v, want %d %b", shape, pins, child, p.Words, p.Device, cost, mask)
					}
				}
			}
		}
	}
}

func TestIndependentStores(t *testing.T) {
	for _, tc := range []struct{ count, limit, passes int }{
		{2, 2, 2}, {4, 8, 0}, {5, 8, 2}, {8, 8, 2}, {9, 8, 3},
	} {
		g, err := program.Link(func(v lane.Event) {
			xs := make([]lane.Value[uint32], tc.count)
			for i := range xs {
				xs[i] = lane.GPUInput[uint32](v, "x"+strconv.Itoa(i))
			}
			for i, x := range slices.Backward(xs) {
				lane.Store(v, "out"+strconv.Itoa(i), lane.OnGPU2(add, x, x))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: tc.limit})
		if err != nil {
			t.Fatal(tc, err)
		}
		b := p.Events[0]
		if len(b.Stages) != tc.passes || len(b.Memory) != 0 || p.Words != 0 {
			t.Fatal(tc, b)
		}
		for k, s := range b.Stages {
			if s.UsesMemory() || len(s.Prior)+len(s.Wait) != 0 || len(s.Inputs) != len(s.Stores) {
				t.Fatal(tc, s)
			}
			for j, id := range s.Stores {
				idx := k*(tc.limit/2) + j
				if id != b.Stores[idx] || p.Phase[tc.count-1-idx] != k+1 || p.Slot[id] != j {
					t.Fatal(tc, s, p.Phase, p.Slot)
				}
			}
		}
	}
}

func TestIndependentFieldUpload(t *testing.T) {
	for _, tc := range []struct {
		name                string
		read                bool
		count, limit, words int
	}{
		{"stores", false, 8, 8, 1},
		{"readback", true, 3, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.GPUInput[[]uint32](v, "data")
				d := lane.CPUInput[uint32](v, "delta")
				lane.Store(v, "adjust", lane.EachWith(add, x, d))
				for i := range tc.count {
					key := strconv.Itoa(i)
					word := lane.GPUInput[uint32](v, "x"+key)
					if tc.read {
						lane.Later(v, "out"+key, word)
					} else {
						lane.Store(v, "out"+key, word)
					}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: tc.limit, TransferBytes: 4 * tc.words})
			if err != nil {
				t.Fatal(err)
			}
			b := p.Events[0]
			if b.Parameters != 1 || len(b.ScalarUploads()) != 0 || len(b.Stages) != 2 ||
				len(b.Memory) != len(b.Outputs) || p.Words != 1+len(b.Outputs) {
				t.Fatal(p.Explain(""))
			}
			if tc.read {
				if _, ok := b.Memory[b.Uploads[0]]; ok || b.Stages[0].Base != 0 {
					t.Fatal(b)
				}
				delete(b.Memory, b.Outputs[0])
				b.Memory[b.Uploads[0]] = 0
				if p.VerifyStages() == nil {
					t.Error("accepted a field parameter in place of a scalar output")
				}
			}
		})
	}
}

func TestDisjointUploads(t *testing.T) {
	for _, name := range []string{"direct", "staged"} {
		t.Run(name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				data := lane.GPUInput[[]uint32](v, "data")
				d := lane.CPUInput[uint32](v, "delta")
				lane.Store(v, "adjust", lane.EachWith(add, data, d))
				x := lane.GPUInput[uint32](v, "x")
				var y lane.Value[uint32]
				if name == "direct" {
					y = lane.CPUInput[uint32](v, "factor")
				} else {
					y = lane.OnCPU2(add, x, x)
				}
				lane.Store(v, "result", lane.OnGPU2(add, x, y))
			})
			if err != nil {
				t.Fatal(err)
			}
			// The field packet always needs one word. Only the staged
			// scalar computation also saves x across a CPU round trip.
			words := 1
			if name == "staged" {
				words++
			}
			limit := plan.Limits{StorageBuffers: 3, TransferBytes: 4 * words}
			p, err := plan.Direct(g, limit)
			if err != nil {
				t.Fatal(err)
			}
			b := p.Events[0]
			if p.Words != 1+words || b.Parameters != 1 || len(b.Uploads) != 2 || b.ResidentParameters() {
				t.Fatal(p.Explain(""))
			}
			for result, buffer := range map[string]string{"adjust": "field parameter", "result": "scalar"} {
				trace, err := p.Explain(result)
				if err != nil || strings.Count(trace, "upload v") != 1 || !strings.Contains(trace, "in word 0 of the "+buffer+" buffer") {
					t.Fatal(trace, err)
				}
			}
			if name == "staged" {
				if slot, ok := b.Memory[b.Uploads[1]]; !ok || slot != 0 || len(b.Memory) != 2 || b.Stages[0].Base != 1 {
					t.Fatal(b)
				}
				b.Memory[b.Uploads[1]] = 1
				if p.VerifyStages() == nil {
					t.Error("accepted a scalar upload at its old combined offset")
				}
			}
			limit.TransferBytes--
			if _, err := plan.Direct(g, limit); err == nil {
				t.Error("accepted an undersized buffer")
			}
		})
	}
}

func TestFieldParameterCapacity(t *testing.T) {
	// Three one-word buffers fit. Keep a field parameter separate from
	// the independent root copy and the staged scalar result. The first
	// map can also use the parameter if it runs on the CPU.
	for _, use := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			d := lane.CPUInput[uint32](v, "delta")
			x := lane.GPUInput[[]uint32](v, "x")
			y := lane.GPUInput[[]uint32](v, "y")
			lane.Store(v, "shift", lane.EachWith(add, x, d))
			a, b := lane.Reduce(add, x), lane.Reduce(add, y)
			right := a
			if use {
				right = d
			}
			lane.Later(v, "first", lane.Map2(add, a, right))
			lane.Later(v, "second", lane.Map2(add, b, b))
		})
		if err != nil {
			t.Fatal(err)
		}
		limit := plan.Limits{StorageBuffers: 3, TransferBytes: 4}
		p, err := plan.Direct(g, limit)
		if err != nil {
			t.Fatal(use, err)
		}
		b := p.Events[0]
		if p.Words != 3 || len(b.Memory) != 1 || len(b.Reads) != 1 || len(b.ScalarUploads()) != 0 {
			t.Fatal(p.Explain(""))
		}
	}
}

func TestSharedStores(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		twice := lane.OnGPU2(add, x, x)
		lane.Store(v, "first", lane.OnGPU2(add, twice, x))
		lane.Store(v, "middle", y)
		lane.Store(v, "last", twice)
		lane.Store(v, "tail", lane.GPUInput[uint32](v, "z"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{4, 5} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit, TransferBytes: 32})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		// The first three stores need five bindings as a group. At four,
		// use resident words to carry their operands across the split.
		if limit == 4 {
			if len(b.Memory) == 0 {
				t.Fatal(b)
			}
			continue
		}
		if len(b.Stages) != 2 || len(b.Memory) != 0 || !slices.Equal(b.Stages[0].Stores, b.Stores[:3]) {
			t.Fatal(b)
		}
		p.Slot[b.Stores[3]]++
		if p.VerifyStages() == nil {
			t.Fatal("accepted a receipt outside the pass")
		}
	}
}

func TestStoreCapacity(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		for i := range 4 {
			x := lane.GPUInput[uint32](v, "x"+strconv.Itoa(i))
			y := lane.GPUInput[uint32](v, "y"+strconv.Itoa(i))
			lane.Store(v, "sum"+strconv.Itoa(i), lane.OnGPU2(add, x, y))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	// Eight input bindings fill two passes when one slot per pass is
	// reserved. A third pass then needs all four sums in resident storage.
	for _, tc := range []struct{ bytes, passes, words int }{{16, 3, 4}, {12, 4, 0}} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 5, TransferBytes: tc.bytes})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if len(b.Stages) != tc.passes || len(b.Memory) != tc.words || p.Words != 0 {
			t.Fatal(tc, b)
		}
	}
}

// A full first pass still admits an arithmetic operation and another
// endpoint of a field it already binds. Output order alternates by pass.
func TestInterleavedPasses(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		prefix := lane.Scan(lane.GPUInput[[]uint32](v, "data"))
		head := lane.Reduce(func(x, _ uint32) uint32 { return x }, prefix)
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		tail := lane.Reduce(func(_, y uint32) uint32 { return y }, prefix)
		both := lane.OnGPU2(add, head, tail)
		total := lane.OnGPU2(add, both, lane.CPUInput[uint32](v, "bias"))
		lane.Later(v, "a", x)
		lane.Later(v, "b", y)
		lane.Later(v, "sum", total)
		lane.Store(v, "copy", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	g.Nodes[2].Kernel = &program.Kernel{Entry: &program.Function{Body: program.Expr{Op: "arg"}}}
	g.Nodes[5].Kernel = &program.Kernel{Entry: &program.Function{Body: program.Expr{Op: "arg2"}}}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if len(b.Stages) != 2 || !slices.Equal(b.Outputs, []int{3, 4, 8}) {
		t.Fatal(b)
	}
	first, second := b.Stages[0], b.Stages[1]
	if !slices.Equal(first.Inputs, []int{1, 3}) || !slices.Equal(first.Nodes, []int{2, 3, 5, 6, 8}) ||
		!slices.Equal(first.Outputs, []int{3, 8}) || first.Base != 1 ||
		!slices.Equal(second.Inputs, []int{4}) || !slices.Equal(second.Outputs, []int{4}) || second.Base != 3 ||
		!slices.Equal(second.Stores, []int{9}) || !slices.Equal(second.Prior, []int{1}) {
		t.Fatal(b.Stages)
	}
	if p.Slot[8] != 1 || p.Slot[4] != 0 || p.Slot[9] != 1 || b.Memory[8] != 2 || b.Memory[4] != 3 {
		t.Fatal(p.Slot, b.Memory)
	}
	rejectReversed(t, p, "input bindings", first.Inputs)
}

// A later join must not move the earliest pass for either input.
// The first upload is consumed by a store, scheduled after the kernels.
func TestInterleavedWaits(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		z := lane.GPUInput[uint32](v, "z")
		e := v.Child("draw")
		offset := lane.CPUInput[uint32](e, "offset")
		lane.Store(e, "save", z)
		lane.Later(e, "left", lane.OnGPU2(add, x, offset))
		right := lane.OnGPU2(add, y, offset)
		lane.Later(e, "right", right)
		lane.Later(e, "both", lane.OnGPU2(add, x, right))
		lane.Later(e, "repeat", lane.OnGPU2(add, offset, x))
		lane.Store(e, "reuse", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 32})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[1]
	if len(b.Stages) != 4 || !slices.Equal(p.Phase[4:], []int{4, 1, 2, 3, 1, 2}) {
		t.Fatal(p.Phase, b.Stages)
	}
	for k, want := range [][]int{{0}, {1}, {0, 1}, {2}} {
		if got := b.Stages[k].Wait; !slices.Equal(got, want) {
			t.Fatalf("pass %d waits for %v, want %v", k+1, got, want)
		}
	}
	// Returning to pass 1 must reuse both loads, even though passes 2
	// and 3 have read the same words in the meantime.
	for k, want := range [][]int{{0, 3}, {1, 3}, {0, 6}, {2}} {
		if got := b.Stages[k].Loads; !slices.Equal(got, want) {
			t.Fatalf("pass %d loads %v, want %v", k+1, got, want)
		}
	}
	for slot, id := range []int{2, 0, 3, 1} {
		if got, ok := b.Memory[id]; !ok || got != slot {
			t.Fatalf("v%d needs upload slot %d, got %v", id, slot, b.Memory)
		}
	}
}

func TestStageWaitUnion(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		data := lane.GPUInput[[]uint32](e, "data")
		pick := func(name string) lane.Value[uint32] {
			return lane.At(data, lane.CPUInput[uint32](e, name))
		}
		a, b, c := pick("a"), pick("b"), pick("c")
		ab := lane.OnGPU2(add, b, a)
		bc := lane.OnGPU2(add, b, c)
		abc := lane.OnGPU2(add, ab, bc)
		again := lane.OnGPU2(add, a, b)
		lane.Later(e, "pair", lane.OnGPU2(add, again, ab))
		total := lane.OnGPU2(add, abc, a)
		lane.Store(e, "left", total)
		lane.Store(e, "right", total)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	// The two pairs overlap at b. Reversing the first pair must return
	// to pass 1. Each store needs a binding, so the last opens pass 4.
	stages := p.Events[0].Stages
	if len(stages) != 4 || !slices.Equal(p.Phase[7:], []int{1, 2, 3, 1, 1, 3, 3, 4}) {
		t.Fatal(p.Phase, stages)
	}
	for k, want := range [][]int{{2, 4}, {4, 6}, {2, 4, 6}, {2, 4, 6}} {
		if got := stages[k].Wait; !slices.Equal(got, want) {
			t.Fatalf("pass %d waits for %v, want %v", k+1, got, want)
		}
	}
	rejectReversed(t, p, "host prerequisites", stages[2].Wait)
	// A later pass must own its list even when it inherits every wait.
	stages[3].Wait[0] = 6
	if stages[2].Wait[0] != 2 || p.VerifyStages() == nil {
		t.Fatal("the invalid wait list was shared or accepted")
	}
}

func TestStageOperandOrder(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		x := lane.GPUInput[uint32](e, "x")
		y := lane.GPUInput[uint32](e, "y")
		z := lane.GPUInput[uint32](e, "z")
		twice := lane.OnGPU2(add, y, y)
		sum := lane.OnGPU2(add, z, twice)
		sum = lane.OnGPU2(add, sum, x)
		sum = lane.OnGPU2(add, y, sum)
		lane.Later(e, "total", lane.OnGPU2(add, sum, twice))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	// Pass 3 reads two words from pass 2. Each word needs its own
	// load, but only the first needs to record the dependency.
	stages := p.Events[0].Stages
	if len(stages) != 3 || !slices.Equal(stages[2].Loads, []int{3, 0, 1}) ||
		!slices.Equal(stages[2].Prior, []int{2, 1}) {
		t.Fatal(stages)
	}
	rejectReversed(t, p, "loads", stages[2].Loads)
	rejectReversed(t, p, "predecessors", stages[2].Prior)
}

// Keep every member and change only the order in the certificate.
func rejectReversed(t *testing.T, p plan.Plan, name string, ids []int) {
	t.Helper()
	slices.Reverse(ids)
	if p.VerifyStages() == nil {
		t.Errorf("accepted reversed %s %v", name, ids)
	}
	slices.Reverse(ids)
}

func TestStageWaitIsolation(t *testing.T) {
	for _, move := range []string{"store", "kernel"} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.GPUInput[uint32](v, "x")
			pick := v.Child("pick")
			y := lane.GPUInput[uint32](pick, "y")
			draw := pick.Child("draw")
			a := lane.OnGPU2(add, x, lane.CPUInput[uint32](draw, "offset"))
			lane.Store(draw, "both", lane.OnGPU2(add, a, y))
			if move == "kernel" {
				a = lane.OnGPU2(add, a, a)
			}
			lane.Store(draw, "onlyX", a)
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 4, TransferBytes: 32})
		if err != nil {
			t.Fatal(err)
		}
		b := &p.Events[2]
		if len(b.Stages) != 2 || len(b.Stages[0].Stores) != 1 || len(b.Stages[1].Stores) != 1 {
			t.Fatal(b.Stages)
		}
		// The second pass already loads a. Moving onlyX there preserves
		// every load and the union of waits, but makes onlyX fail with y.
		first, second := &b.Stages[0], &b.Stages[1]
		if move == "kernel" {
			i := first.Nodes[1]
			first.Nodes = first.Nodes[:1]
			second.Nodes = append(second.Nodes, i)
			p.Phase[i] = 2
		}
		dst := first.Stores[0]
		first.Stores = nil
		p.Phase[dst], p.Slot[dst] = 2, len(second.Stores)
		second.Stores = append(second.Stores, dst)
		if p.VerifyStages() == nil {
			t.Errorf("accepted a %s waiting on an unrelated publication", move)
		}
	}
}

func TestStageWaitOrder(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		lane.Store(v, "dst", lane.OnCPU2(add, x, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if len(b.Stages) != 2 || len(b.Stages[1].Prior) != 0 {
		t.Fatal(b.Stages)
	}
	// The CPU kernel breaks the device edge. The store has the right
	// wait set even after reversal, but its upload needs a later map.
	b.Stages[0], b.Stages[1] = b.Stages[1], b.Stages[0]
	p.Phase[b.Outputs[0]], p.Phase[b.Stores[0]] = 2, 1
	if p.VerifyStages() == nil {
		t.Fatal("accepted an upload before its CPU operand was available")
	}
}

func TestPersistedConsumer(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		local := lane.OnGPU2(add, x, x)
		shared := lane.OnGPU2(add, local, local)
		lane.Later(v, "first", shared)
		y := lane.GPUInput[uint32](v, "y")
		lane.Later(v, "second", lane.OnGPU2(add, shared, y))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 12})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if len(b.Stages) != 2 || len(b.Memory) != 2 || !slices.Equal(b.Stages[0].Persist, []int{2}) ||
		!slices.Equal(b.Stages[1].Loads, []int{2}) {
		t.Fatal(b)
	}
	// v2 serves both a readback and a later pass. v1 has a valid writer
	// and room for a distinct slot, but only v2 reads it in the same pass.
	b.Memory[1] = len(b.Memory)
	b.Stages[0].Persist = []int{1, 2}
	if p.VerifyStages() == nil {
		t.Fatal("accepted a resident write of a pass-local temporary")
	}
}

func TestPersistedProducer(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		lane.Later(v, "copy", lane.GPUInput[uint32](v, "y"))
		lane.Store(v, "dest", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 12})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if len(b.Stages) != 3 || !slices.Equal(b.Stages[0].Persist, []int{0}) {
		t.Fatal(b)
	}
	// The last pass still reads x at its original address. An unrelated
	// pass cannot provide that word, even after x has been computed.
	b.Stages[0].Persist, b.Stages[1].Persist = nil, []int{1, 0}
	if p.VerifyStages() == nil {
		t.Fatal("accepted a write outside the producing pass")
	}
	b.Stages[0].Persist, b.Stages[1].Persist = []int{0}, []int{1}
	store := b.Stores[0]
	b.Memory[store] = len(b.Memory)
	b.Stages[2].Persist = []int{store}
	if p.VerifyStages() == nil {
		t.Fatal("accepted a receipt as a resident word")
	}
}

// BenchmarkStagedPlan separates many passes from many words in one pass.
func BenchmarkStagedPlan(b *testing.B) {
	const n = 1024
	for _, name := range []string{"Inputs", "Loads", "Prior", "Results", "Waits", "SharedWait", "Stores"} {
		b.Run(name, func(b *testing.B) {
			var passes, words int
			limits := plan.Limits{StorageBuffers: 2, TransferBytes: 4 * (n + 1)}
			g, err := program.Link(func(v lane.Event) {
				switch name {
				case "Inputs":
					passes, words = n, n
					for i := range n {
						x := lane.GPUInput[uint32](v, "x"+strconv.Itoa(i))
						lane.Later(v, "out"+strconv.Itoa(i), x)
					}
				case "Loads":
					passes, words = 1, n+1
					sum := lane.GPUInput[uint32](v, "x")
					for i := range n {
						x := lane.CPUInput[uint32](v, "k"+strconv.Itoa(i))
						sum = lane.OnGPU2(add, sum, x)
					}
					lane.Later(v, "sum", sum)
				case "Prior":
					passes, words = n, n+1
					var inputs [n]lane.Value[uint32]
					for i := range inputs {
						inputs[i] = lane.GPUInput[uint32](v, "x"+strconv.Itoa(i))
						lane.Later(v, "out"+strconv.Itoa(i), inputs[i])
					}
					sum := inputs[n-1]
					for _, x := range inputs[:n-1] {
						sum = lane.OnGPU2(add, sum, x)
					}
					lane.Later(v, "sum", sum)
				case "Results":
					passes, words = 2, n+1
					x := lane.GPUInput[uint32](v, "x")
					lane.Later(v, "other", lane.GPUInput[uint32](v, "y"))
					for i := range n {
						lane.Later(v, "out"+strconv.Itoa(i), lane.OnGPU2(add, x, x))
					}
				case "Waits":
					passes, words = n, 3*n
					limits.TransferBytes = 8 * n
					data := lane.GPUInput[[]uint32](v, "data")
					for i := range n {
						x := lane.At(data, lane.CPUInput[uint32](v, "index"+strconv.Itoa(i)))
						lane.Later(v, "out"+strconv.Itoa(i), lane.OnGPU2(add, x, x))
					}
				case "SharedWait":
					passes, words = 1, 3
					data := lane.GPUInput[[]uint32](v, "data")
					x := lane.At(data, lane.CPUInput[uint32](v, "index"))
					sum := x
					for range n {
						sum = lane.OnGPU2(add, sum, x)
					}
					lane.Later(v, "sum", sum)
				case "Stores":
					passes, words = n+1, 0
					x := lane.GPUInput[uint32](v, "x")
					for i := range n {
						lane.Store(v, "out"+strconv.Itoa(i), x)
					}
				}
			})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				p, err := plan.Direct(g, limits)
				if err != nil || len(p.Events[0].Stages) != passes || p.Words != words {
					b.Fatal(name, err, p.Words)
				}
			}
		})
	}
}

func TestStageCertificate(t *testing.T) {
	g, err := program.Link(parallel.Build)
	if err != nil {
		t.Fatal(err)
	}
	limits := plan.Limits{StorageBuffers: 3, TransferBytes: 20}
	for _, breakPlan := range []func(plan.Plan, *plan.Batch){
		func(p plan.Plan, b *plan.Batch) { b.Outputs = b.Outputs[1:] },
		func(p plan.Plan, b *plan.Batch) { b.Suffix = nil },
		func(p plan.Plan, b *plan.Batch) { b.Memory[b.Uploads[1]] = 0 },
		func(p plan.Plan, b *plan.Batch) { b.Memory[b.Uploads[0]], b.Memory[b.Uploads[1]] = 1, 0 },
		func(p plan.Plan, b *plan.Batch) { b.Stages = append(b.Stages, plan.Stage{}) },
		func(p plan.Plan, b *plan.Batch) { b.Stages[0].Nodes[0] = b.Stores[0] },
		func(p plan.Plan, b *plan.Batch) { b.Stages[0].Inputs = nil },
		func(p plan.Plan, b *plan.Batch) { b.Stages[0].Prior = []int{1} },
		func(p plan.Plan, b *plan.Batch) { b.Stages[1].Loads = nil },
		func(p plan.Plan, b *plan.Batch) { b.Stages[1].Prior[0] = 2 },
		func(p plan.Plan, b *plan.Batch) { b.Stages[1].Wait = nil },
		func(p plan.Plan, b *plan.Batch) { b.Stages[0].Loads = []int{b.Uploads[1]} },
		func(p plan.Plan, b *plan.Batch) { b.Stages[0].Persist = nil },
		func(p plan.Plan, b *plan.Batch) { b.Stages[0].Persist = append(b.Stages[0].Persist, b.Uploads[1]) },
		func(p plan.Plan, b *plan.Batch) { p.Phase[b.Nodes[0]] = 2 },
		func(p plan.Plan, b *plan.Batch) { b.Stages[1].Base++ },
		func(p plan.Plan, b *plan.Batch) { p.Slot[b.Stores[0]] = 0 },
		func(p plan.Plan, b *plan.Batch) { b.Stages[1].Outputs = nil },
	} {
		p, err := plan.Direct(g, limits)
		if err != nil || p.Words != 7 {
			t.Fatal(p.Words, err)
		}
		breakPlan(p, &p.Events[0])
		if p.VerifyStages() == nil {
			t.Fatal("bad certificate accepted")
		}
	}
	for _, lim := range []plan.Limits{{StorageBuffers: 2, TransferBytes: 64}, {StorageBuffers: 8, TransferBytes: 16}} {
		if _, err := plan.Direct(g, lim); err == nil {
			t.Fatal(lim)
		}
	}
}

func TestFieldCopies(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		index := lane.CPUInput[uint32](v, "i")
		z := lane.Zip(add, x, x)
		lane.Later(v, "point", lane.At(z, index))
		lane.Later(v, "total", lane.Reduce(add, z))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if len(b.Reads) != 2 || len(b.Inputs)+len(b.Nodes) != 0 || p.Words != 2 || p.Usage[0] != plan.Copy|plan.Storage {
		t.Fatal(b)
	}
	s, err := p.Explain("total")
	if err != nil || !strings.Contains(s, "Reduce(Zip(x, x))") || !strings.Contains(s, "8 bytes in one map") {
		t.Fatal(s, err)
	}
}

func TestReadbackLimits(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		ids := lane.GPUInput[[]uint32](v, "ids")
		for _, name := range []string{"x", "y"} {
			lane.Later(v, name, lane.GPUInput[uint32](v, "in-"+name))
			lane.Later(v, "id-"+name, lane.At(ids, lane.CPUInput[uint32](v, "index-"+name)))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		bindings, bytes, passes, lastSlot int
	}{
		{3, 16, 0, 3}, // One packed map.
		{3, 8, 1, 1},  // Only the packed map exceeds the limit.
		{2, 16, 2, 1}, // Only the binding count exceeds the limit.
		{2, 8, 2, 1},  // Both limits require staging.
	} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: tc.bindings, TransferBytes: tc.bytes})
		if err != nil {
			t.Errorf("%v: %v", tc, err)
			continue
		}
		b := p.Events[0]
		if p.Words != 4 || b.Bytes() != 16 || len(b.Stages) != tc.passes {
			t.Fatalf("%v: %d words, %+v", tc, p.Words, b)
		}
		if got := p.Slot[b.Reads[1]]; got != tc.lastSlot {
			t.Errorf("%v: last selection in slot %d", tc, got)
		}
		if tc.passes == 0 {
			continue
		}
		s, err := p.Explain("")
		if err != nil || !strings.Contains(s, "read back 16 bytes") || !strings.Contains(s, "decode word 1 (8 bytes in one map)") {
			t.Fatal(s, err)
		}
		id := b.Reads[1]
		p.Slot[id] = 0
		if p.VerifyStages() == nil {
			t.Error("accepted overlapping slots in the independent map")
		}
		p.Slot[id], p.Phase[id] = tc.lastSlot, 1
		if p.VerifyStages() == nil {
			t.Error("accepted an independent read assigned to a scalar pass")
		}
	}
	// Drop the first scalar. The one-word workspace fits, but the two
	// selections still need a single eight-byte map.
	g.Uses = g.Uses[1:]
	if _, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4}); err == nil || !strings.Contains(err.Error(), "8 readback bytes") {
		t.Fatal("expected the independent map to exceed the limit", err)
	}
}

func TestPlacementCapacity(t *testing.T) {
	// Six independent words need one six-word buffer. Changing a consumer
	// cannot split the point copies or create an upload of a ready scalar.
	for _, indexed := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			field := lane.GPUInput[[]uint32](v, "field")
			probe := v.Child("probe")
			for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
				var x lane.Value[uint32]
				if indexed {
					x = lane.At(field, lane.CPUInput[uint32](probe, name))
				} else {
					x = lane.GPUInput[uint32](probe, name)
				}
				lane.Later(probe, "out-"+name, lane.Map2(add, x, x))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		// Compare with one successful cut on the same graph. Allow room
		// for the diagnostic without depending on exact allocation counts.
		cost := func(bytes int) float64 {
			return testing.AllocsPerRun(3, func() {
				p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: bytes})
				if bytes == 24 {
					if err != nil || p.Words != 6 {
						t.Fatal(p.Words, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "24 readback bytes") {
					t.Fatal("expected the original readback diagnostic", err)
				}
			})
		}
		if fit, rejected := cost(24), cost(20); rejected > 2*fit {
			t.Errorf("indexed=%t: %.0f allocations for rejection, %.0f for one cut", indexed, rejected, fit)
		}
	}
}

// Each answer needs a distinct readback even though the kernels share an
// upload. Prices can change which word crosses, but cannot remove a path.
func TestOutputCapacity(t *testing.T) {
	for _, priced := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			offset := lane.CPUInput[uint32](v, "offset")
			read := v.Child("read")
			for i := range 8 {
				name := strconv.Itoa(i)
				x := lane.GPUInput[uint32](v, "x"+name)
				y := lane.Map2(add, offset, x)
				if priced {
					lane.Cost(y, 3, 0)
				}
				switch i % 3 {
				case 0:
					lane.Later(v, "sum"+name, y)
				case 1:
					lane.Later(v, "sum"+name, lane.OnCPU2(add, y, y))
				case 2:
					lane.Now(read, "sum"+name, lane.Require(read, y))
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		allocs := func(words int) float64 {
			return testing.AllocsPerRun(3, func() {
				_, err := plan.Direct(g, plan.Limits{StorageBuffers: 12, TransferBytes: 4 * words})
				if (err == nil) != (words == 8) || err != nil && !strings.Contains(err.Error(), "32 readback bytes") {
					t.Fatal(words, err)
				}
			})
		}
		if fit, rejected := allocs(8), allocs(7); rejected > 2*fit {
			t.Errorf("priced=%t: %.0f allocations for rejection, %.0f for one cut", priced, rejected, fit)
		}
	}
}

// Three preferred GPU results overflow one word. They can instead read
// their shared sum once and use it for all three CPU computations.
func TestSharedOutputPath(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		lane.OnCPU2(add, x, y) // A dead consumer needs neither input.
		sum := lane.Map2(add, x, y)
		for i := range 3 {
			name := strconv.Itoa(i)
			z := lane.Map2(add, sum, lane.CPUInput[uint32](v, "offset"+name))
			lane.Cost(z, 4, 0)
			lane.Later(v, "result"+name, z)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	limits := plan.Limits{StorageBuffers: 8, TransferBytes: 4}
	p, err := plan.Direct(g, limits)
	if err != nil || p.Words != 1 || p.Cost != 13 {
		t.Fatal(p.Words, p.Cost, err)
	}
	checkAssignments(t, g, limits, 0)
}

func TestMovableReductionConsumer(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		root := func(name string) lane.Value[uint32] {
			return lane.Reduce(add, lane.GPUInput[[]uint32](v, name))
		}
		x, y, z := root("x"), root("y"), root("z")
		host := lane.OnCPU2(add, x, x)
		lane.Later(v, "first", lane.Map2(add, host, host))
		lane.Later(v, "second", lane.Map2(add, y, y))
		lane.Later(v, "third", lane.Map2(add, z, z))
		lane.Later(v, "fourth", root("w"))
	})
	if err != nil {
		t.Fatal(err)
	}
	// All four roots fit in one large map. With two words per buffer,
	// moving first would add a pending upload. Keep it on the CPU and
	// move both other additions to free two slots in the map.
	for _, bytes := range []int{16, 8} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: bytes})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if p.Words != 4 || b.DirectBytes() != bytes || p.Device[g.Uses[0].Node] ||
			p.Device[g.Uses[1].Node] != (bytes == 8) || p.Device[g.Uses[2].Node] != (bytes == 8) {
			t.Fatal(bytes, p.Device, b)
		}
	}
}

func TestFeasibleCut(t *testing.T) {
	// A four-byte upload allowance cannot be used for a second download.
	disjoint, err := program.Link(func(v lane.Event) {
		inc := func(x uint32) uint32 { return x + 1 }
		for _, name := range []string{"x", "y"} {
			lane.Later(v, "out"+name, lane.Map(inc, lane.GPUInput[uint32](v, name)))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Direct(disjoint, plan.Limits{StorageBuffers: 8, TransferBytes: 4}); err == nil || !strings.Contains(err.Error(), "8 readback bytes") {
		t.Fatal("two disjoint results cannot fit", err)
	}
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		c := lane.CPUInput[uint32](v, "c")
		a, b := lane.Map2(add, x, c), lane.Map2(add, y, c)
		lane.Later(v, "sum", lane.Map2(add, a, b))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, bytes := range []int{8, 4, 0} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: bytes})
		if bytes == 0 {
			if err == nil {
				t.Fatal("no layout can publish a scalar")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if p.Words != 2 || p.Events[0].Bytes() != bytes || p.Device[5] != (bytes == 4) {
			t.Fatal(bytes, p.Events[0])
		}
	}
}

// Pinned versions go through the same scheduler without the placement
// search. Compare every assignment, including those with no legal layout.
func checkAssignments(t *testing.T, g program.Graph, lim plan.Limits, shape int) {
	t.Helper()
	var free []int
	for i, n := range g.Nodes {
		if n.Place == program.Auto && n.Op == program.Scalar {
			free = append(free, i)
		}
	}
	pinned := g
	pinned.Nodes = slices.Clone(g.Nodes)
	best := -1
	for mask := range 1 << len(free) {
		for bit, i := range free {
			pinned.Nodes[i].Place = program.CPU
			if mask&(1<<bit) != 0 {
				pinned.Nodes[i].Place = program.GPU
			}
		}
		if q, err := plan.Direct(pinned, lim); err == nil && (best < 0 || q.Cost < best) {
			best = q.Cost
		}
	}
	p, err := plan.Direct(g, lim)
	if (best < 0) != (err != nil) || err == nil && p.Cost != best {
		t.Fatalf("shape %d limits %v got cost %d, %v, best %d", shape, lim, p.Cost, err, best)
	}
}

func TestConstrainedPlacements(t *testing.T) {
	cases := 0
	for shape := range 24 {
		for _, capture := range []bool{false, true} {
			g, err := program.Link(func(v lane.Event) {
				x := lane.GPUInput[uint32](v, "x")
				c := lane.CPUInput[uint32](v, "c")
				a := lane.Map2(add, x, c)
				if capture {
					v = v.Child("child")
				}
				y := lane.GPUInput[uint32](v, "y")
				b := lane.Map2(add, y, c)
				values := []lane.Value[uint32]{x, y, a, b}
				d := lane.Map2(add, values[shape%4], b)
				values = append(values, d, c)
				lane.Later(v, "result", lane.Map2(add, a, values[shape/4]))
				lane.Later(v, "also", d)
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, bindings := range []int{2, 3, 8} {
				for _, bytes := range []int{4, 8, 12} {
					checkAssignments(t, g, plan.Limits{StorageBuffers: bindings, TransferBytes: bytes}, shape)
					cases++
				}
			}
		}
	}
	t.Log(cases, "profiles checked against all 16 assignments")
}

func TestPricedPlacements(t *testing.T) {
	for shape := range 24 {
		g, err := program.Link(func(e lane.Event) {
			var prev lane.Value[uint32]
			for i := range 3 {
				if i != 0 {
					e = e.Child("child")
				}
				x := lane.Reduce(add, lane.GPUInput[[]uint32](e, "x"))
				y := lane.Reduce(add, lane.GPUInput[[]uint32](e, "y"))
				v, w := x, y
				if i > 0 && shape&1 != 0 {
					v = prev
				}
				if i > 0 && shape&2 != 0 {
					w = prev
				}
				a, b := lane.Map2(add, x, v), lane.Map2(add, y, w)
				lane.Cost(a, uint16((shape+i)%3), uint16((shape+3-i)%4))
				lane.Cost(b, uint16((shape+2*i)%4), uint16(1+i))
				lane.Later(e, "one", a)
				lane.Later(e, "two", b)
				prev = a
				if shape&4 != 0 {
					prev = b
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, bindings := range []int{2, 3, 8} {
			for _, size := range []int{4, 8, 12, 16} {
				checkAssignments(t, g, plan.Limits{StorageBuffers: bindings, TransferBytes: size}, shape)
			}
		}
	}
}

func TestRootObservers(t *testing.T) {
	for shape := range 8 {
		g, err := program.Link(func(e lane.Event) {
			for i := range 5 {
				name := "x" + strconv.Itoa(i)
				x := lane.GPUInput[[]uint32](e, name)
				r := lane.Reduce(add, x)
				y := lane.Map2(add, r, r)
				if shape != 7 {
					lane.Cost(y, uint16(i), uint16(4-i))
				}
				lane.Later(e, "out"+name, y)
				if i != 0 {
					continue
				}
				switch shape {
				case 1:
					lane.Later(e, "root", r)
				case 2:
					lane.Later(e, "also", lane.Map2(add, r, r))
				case 3:
					child := e.Child("child")
					lane.Later(child, "root", lane.OnCPU2(add, r, lane.CPUInput[uint32](child, "q")))
				case 4:
					lane.Later(e, "point", lane.At(x, lane.CPUInput[uint32](e, "i")))
				case 5:
					lane.Later(e, "fixed", lane.OnGPU2(add, lane.Reduce(add, x), lane.Reduce(add, x)))
				case 6:
					z := lane.Reduce(add, x)
					lane.Later(e, "fixed", lane.OnGPU2(add, z, z))
				case 7:
					lane.Later(e, "free", lane.Reduce(add, x))
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, words := range []int{2, 3, 4, 5} {
			checkAssignments(t, g, plan.Limits{StorageBuffers: 2, TransferBytes: 4 * words}, shape)
		}
	}
}

// Check every assignment independently of the price ordering. A fixed
// device map occupies a word even when all movable maps stay on the CPU.
func TestSharedRootPrices(t *testing.T) {
	for shape := range 16 {
		g, err := program.Link(func(e lane.Event) {
			for i := range 4 {
				name := strconv.Itoa(i)
				x := lane.GPUInput[[]uint32](e, "x"+name)
				r := lane.Reduce(add, x)
				a := lane.Map2(add, r, r)
				lane.Cost(a, uint16((shape+i)%5), uint16(3-i))
				lane.Later(e, "a"+name, a)
				if i < 2 {
					b := lane.Map2(add, r, r)
					lane.Cost(b, uint16(i+1), uint16(shape%3))
					lane.Later(e, "b"+name, b)
				}
				if i == 0 {
					c := lane.Map(func(x uint32) uint32 { return x + 1 }, r)
					lane.Cost(c, 3, 0)
					lane.Later(e, "c", c)
				}
				if i == 0 && shape&1 != 0 {
					lane.Later(e, "gpu", lane.OnGPU2(add, r, r))
				}
				if i == 1 && shape&2 != 0 {
					lane.Later(e, "cpu", lane.OnCPU2(add, r, r))
				}
				if i == 2 && shape&4 != 0 {
					// A gate is observable even with no use of its handle.
					lane.Require(e.Child("confirm"), r)
				}
				if i == 3 && shape&8 != 0 {
					lane.Later(e, "point", lane.At(x, lane.CPUInput[uint32](e, "i")))
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, bindings := range []int{2, 8} {
			for words := 2; words <= 6; words++ {
				checkAssignments(t, g, plan.Limits{StorageBuffers: bindings, TransferBytes: 4 * words}, shape)
			}
		}
	}
}

func sharedMaps(t testing.TB, roots int) program.Graph {
	t.Helper()
	g, err := program.Link(func(e lane.Event) {
		for i := range roots {
			name := strconv.Itoa(i)
			root := lane.Reduce(add, lane.GPUInput[[]uint32](e, "x"+name))
			for _, label := range []string{"first", "second"} {
				y := lane.Map2(add, root, root)
				lane.Cost(y, 0, uint16(i+1))
				lane.Later(e, label+name, y)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func BenchmarkSharedMaps(b *testing.B) {
	g := sharedMaps(b, 6)
	for b.Loop() {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 16})
		if err != nil || p.Cost != 11 || p.Words != 8 {
			b.Fatal(p.Cost, p.Words, err)
		}
	}
}

func TestSharedMapCapacity(t *testing.T) {
	// For each moved root, one result plus its root costs the same
	// space as two GPU results. Positive prices favor a single GPU map.
	const groups = 32
	g := sharedMaps(t, 3*groups)
	lim := plan.Limits{StorageBuffers: 2, TransferBytes: 8 * groups}
	var first []bool
	for range 3 {
		p, err := plan.Direct(g, lim)
		if err != nil || p.Words != 4*groups || p.Cost != p.Words+groups*(groups+1)/2 {
			t.Fatalf("words=%d cost=%d error=%v", p.Words, p.Cost, err)
		}
		if err := p.VerifyStages(); err != nil {
			t.Fatal(err)
		}
		for i, u := range g.Uses {
			if p.Device[u.Node] != (i/2 < groups && i%2 == 0) {
				t.Fatalf("unexpected placement of %s", u.Name)
			}
		}
		if first != nil && !slices.Equal(p.Device, first) {
			t.Fatal("unstable tie breaking")
		}
		first = p.Device
	}
	lim.TransferBytes-- // 255 bytes hold only 63 complete words
	if _, err := plan.Direct(g, lim); err == nil {
		t.Fatal("accepted an undersized resident buffer")
	}
}

func pricedMaps(t testing.TB, n int, cheapGPU bool) program.Graph {
	t.Helper()
	g, err := program.Link(func(e lane.Event) {
		for i := range n {
			name := "x" + strconv.Itoa(i)
			root := lane.Reduce(add, lane.GPUInput[[]uint32](e, name))
			y := lane.Map2(add, root, root)
			if cheapGPU {
				lane.Cost(y, uint16(i+1), 0)
			} else {
				lane.Cost(y, 0, uint16(i+1))
			}
			lane.Later(e, "out"+name, y)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func BenchmarkBalancedMaps(b *testing.B) {
	g := pricedMaps(b, 10, false)
	for b.Loop() {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 20})
		if err != nil || p.Cost != 25 || p.Words != 10 {
			b.Fatal(p.Cost, p.Words, err)
		}
	}
}

func TestBalancedMaps(t *testing.T) {
	// A single event needs exactly half of its maps on each side.
	// Exercise both directions of repair with prices in reverse order.
	const n = 64
	for _, cheapGPU := range []bool{false, true} {
		g := pricedMaps(t, n, cheapGPU)
		limits := plan.Limits{StorageBuffers: 2, TransferBytes: 2 * n}
		p, err := plan.Direct(g, limits)
		if err != nil || p.Words != n || p.Cost != n+(n/2)*(n/2+1)/2 || p.VerifyStages() != nil {
			t.Fatalf("cheap GPU %t: words %d cost %d error %v", cheapGPU, p.Words, p.Cost, err)
		}
		limits.TransferBytes -= 4
		if _, err := plan.Direct(g, limits); err == nil {
			t.Fatal("placed 64 transfers in 62 words")
		}
	}
}

// Each event has two equally cheap repairs. A one-word map can carry
// one independent root. The other must feed an on-device addition.
func TestIndependentCapacityRepairs(t *testing.T) {
	measure := func(events int) float64 {
		g, err := program.Link(func(v lane.Event) {
			for i := range events {
				e := v.Child(string(rune('a' + i)))
				for _, name := range []string{"x", "y"} {
					root := lane.Reduce(add, lane.GPUInput[[]uint32](e, name))
					out := lane.Map2(add, root, root)
					lane.Cost(out, 0, 1)
					lane.Later(e, "out"+name, out)
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		lim := plan.Limits{StorageBuffers: 2, TransferBytes: 4}
		var p plan.Plan
		n := testing.AllocsPerRun(2, func() { p, err = plan.Direct(g, lim) })
		if err != nil || p.Words != 2*events || p.Cost != 3*events || p.VerifyStages() != nil {
			t.Fatalf("%d events: words %d, cost %d, error %v", events, p.Words, p.Cost, err)
		}
		return n
	}
	// A cut still visits the whole program. Allow quadratic growth and
	// slack for larger maps but exclude the product of local repairs.
	small, large := measure(3), measure(6)
	t.Logf("3 and 6 events: %.0f and %.0f allocations", small, large)
	if large > 6*small {
		t.Fatal("searched combinations of independent events")
	}
}
