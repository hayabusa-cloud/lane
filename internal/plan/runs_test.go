// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"strconv"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// Hold the surrounding graph fixed only in the reference enumeration.
// A later local use can make one otherwise identical map nonterminal.
func TestTerminalRuns(t *testing.T) {
	for shape := range 16 {
		g, err := program.Link(func(e lane.Event) {
			x := lane.Reduce(add, lane.GPUInput[[]uint32](e, "x"))
			y := lane.Reduce(add, lane.GPUInput[[]uint32](e, "y"))
			if shape&1 != 0 {
				y = lane.OnCPU2(add, y, lane.CPUInput[uint32](e, "offset"))
			}
			var outputs [5]lane.Value[uint32]
			for i := range outputs {
				left, right := x, y
				if shape&2 != 0 && i >= 3 {
					left, right = y, x
				}
				v := lane.Map2(add, left, right)
				lane.Cost(v, uint16((shape+i)%5), uint16(i%3))
				lane.Later(e, "value"+strconv.Itoa(i), v)
				outputs[i] = v
			}
			if shape&4 != 0 {
				v := lane.Map2(add, outputs[1], x)
				lane.Cost(v, 4, 0)
				lane.Later(e, "local", v)
			}
			if shape&8 != 0 {
				child := e.Child("inspect")
				q := lane.CPUInput[uint32](child, "q")
				lane.Later(child, "result", lane.OnGPU2(add, outputs[2], q))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, bindings := range []int{2, 4} {
			for words := 1; words <= 6; words++ {
				checkAssignments(t, g, plan.Limits{StorageBuffers: bindings, TransferBytes: 4 * words}, shape)
			}
		}
	}
}

// A mixed run publishes x, the fixed map and k results. Packing adds
// the selected words. Staging adds two uploads instead, even if packing
// would be smaller but is forbidden by a pending upload or binding limit.
func TestMixedCapacity(t *testing.T) {
	for shape, tc := range []struct {
		reads, bindings int
		pending         bool
		device          int
	}{
		{1, 3, false, 3}, // A smaller run returns to a packed map.
		{3, 3, false, 2}, // Separating the reads saves one slot.
		{1, 2, false, 2}, // The external input needs a binding.
		{1, 3, true, 2},  // The upload waits for x.
	} {
		g, err := program.Link(func(e lane.Event) {
			x := lane.GPUInput[uint32](e, "x")
			y := lane.CPUInput[uint32](e, "y")
			if tc.pending {
				y = lane.OnCPU2(add, x, y)
			}
			z := lane.CPUInput[uint32](e, "z")
			lane.Later(e, "fixed", lane.OnGPU2(add, x, z))
			field := lane.GPUInput[[]uint32](e, "field")
			for i := range tc.reads {
				index := lane.CPUInput[uint32](e, "i"+strconv.Itoa(i))
				lane.Later(e, "r"+strconv.Itoa(i), lane.At(field, index))
			}
			for i, price := range [...]uint16{2, 1, 7, 0, 5, 6, 3} {
				v := lane.Map2(add, x, y)
				lane.Cost(v, price, 0)
				lane.Later(e, "v"+strconv.Itoa(i), v)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for words := 1; words <= 10; words++ {
			limit := plan.Limits{StorageBuffers: tc.bindings, TransferBytes: 4*words + 3}
			checkAssignments(t, g, limit, shape)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: tc.bindings, TransferBytes: 24})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(p.Events[0].Outputs) - 2; got != tc.device {
			t.Errorf("shape %d: got %d device maps, want %d", shape, got, tc.device)
		}
	}
}

// A saving of one pays for the extra publication exactly. Keep the
// smaller count on ties, then declaration order within a count.
func TestMixedPriceTies(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		x := lane.GPUInput[uint32](e, "x")
		for i, price := range [...]uint16{1, 65535, 1, 65535, 1} {
			v := lane.Map2(add, x, x)
			lane.Cost(v, price, 0)
			lane.Later(e, "v"+strconv.Itoa(i), v)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for words := 1; words <= 5; words++ {
		limit := plan.Limits{StorageBuffers: 2, TransferBytes: 4 * words}
		checkAssignments(t, g, limit, words)
		p, err := plan.Direct(g, limit)
		if err != nil {
			t.Fatal(err)
		}
		for i, u := range g.Uses {
			want := words == 5 || i == 1 && words >= 2 || i == 3 && words >= 3
			if p.Device[u.Node] != want {
				t.Fatalf("%d words, result %d: got %v", words, i, p.Device)
			}
		}
	}
}

func terminalRun(t testing.TB, count int) program.Graph {
	t.Helper()
	g, err := program.Link(func(e lane.Event) {
		declareRun(e, count)
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func declareRun(e lane.Event, count int) {
	x := lane.GPUInput[uint32](e, "x")
	for i := range count {
		v := lane.Map2(add, x, x)
		lane.Cost(v, uint16(i+2), 0)
		lane.Later(e, "v"+strconv.Itoa(i), v)
	}
}

// The second repair must preserve the first count and its cheapest maps.
func TestTerminalRunCapacity(t *testing.T) {
	const size = 64
	g, err := program.Link(func(e lane.Event) {
		declareRun(e, size)
		declareRun(e.Child("next"), size)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 4 * size / 2})
	if err != nil {
		t.Fatal(err)
	}
	const cpu = size/2 + 1
	if p.Words != size || p.Cost != size+cpu*(cpu+3) {
		t.Fatal(p.Words, p.Cost)
	}
	for i, u := range g.Uses {
		if p.Device[u.Node] != (i%size >= cpu) {
			t.Fatal(i, u.Name, p.Device[u.Node])
		}
	}
}

func BenchmarkTerminalRun(b *testing.B) {
	g := terminalRun(b, 10)
	for b.Loop() {
		// The shared source takes one word. The six cheapest CPU
		// placements cost 2+3+4+5+6+7 in addition to the five transfers.
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 20})
		if err != nil || p.Words != 5 || p.Cost != 32 {
			b.Fatal(p.Words, p.Cost, err)
		}
	}
}
