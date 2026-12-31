// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"slices"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func TestMemoBlocks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		keys, steps []int
	}{
		{"private", []int{0}, []int{1, 2, 3}},
		{"dead", []int{0}, []int{1, 2, 3}},
		{"nested", []int{1}, []int{2, 3}},
		{"observed", []int{1, 2}, []int{3}},
		{"child", []int{1, 2}, []int{3}},
		{"gate", []int{1, 2}, []int{3}},
		{"store", []int{1, 2}, []int{3}},
		{"second", []int{1, 2}, []int{3}},
		{"carry", []int{2, 3}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(e lane.Event) {
				x := lane.CPUInput[uint32](e, "x")
				a := lane.Map2(add, x, x)
				b := lane.Map2(add, a, a)
				c := lane.Map2(add, a, b)
				out := lane.Map2(add, b, c)
				lane.Memo(out)
				lane.Now(e, "out", out)
				switch tc.name {
				case "dead":
					lane.Map2(add, b, b)
				case "nested":
					lane.Memo(a)
				case "observed":
					lane.Now(e, "b", b)
				case "child":
					lane.Now(e.Child("use"), "b", b)
				case "gate":
					lane.Require(e.Child("use"), b)
				case "store":
					lane.Store(e, "b", b)
				case "second":
					d := lane.Map2(add, b, b)
					lane.Memo(d)
					lane.Now(e, "other", d)
				case "carry":
					lane.Carry("next", x, c)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 16})
			if err != nil {
				t.Fatal(err)
			}
			blocks := p.MemoBlocks()
			m := blocks[4]
			if m == nil || m.Root != 4 || !slices.Equal(m.Args, []int{2, 3}) ||
				!slices.Equal(m.Keys, tc.keys) || !slices.Equal(m.Steps, tc.steps) {
				t.Fatal(m)
			}
			trace, err := p.Explain("out")
			if err != nil || strings.Contains(trace, "private scalar") != (len(tc.steps) != 0) {
				t.Fatal(trace, err)
			}
		})
	}
}

func TestEndpointConsumers(t *testing.T) {
	for _, resident := range []bool{false, true} {
		g, err := program.Link(func(e lane.Event) {
			x := lane.GPUInput[[]uint32](e, "x")
			y := lane.Reduce(func(_, b uint32) uint32 { return b }, lane.Scan(x))
			lane.Later(e, "last", y)
			if resident {
				lane.Store(e, "dst", y)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		// Link is independent of the translator. Supply its checked body.
		g.Nodes[2].Kernel = &program.Kernel{Name: "last", Entry: &program.Function{Body: program.Expr{Op: "arg2"}}}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if slices.Contains(b.Inputs, 1) != resident || slices.Contains(b.Reads, 2) == resident ||
			len(b.Passes) != 1 || b.Passes[0].Output != 1 || p.Words != 1 || p.Usage[0] != plan.Storage {
			t.Fatal(b)
		}
		trace, err := p.Explain("last")
		if err != nil || strings.Contains(trace, "read the last word of v1 at binding 0") != resident {
			t.Fatal(trace, err)
		}
		// Independently infer which value the final pass must supply.
		g.Nodes[2].Kernel.Entry.Body.Op = "+"
		if p.VerifyStages() == nil {
			t.Fatal("accepted a missing root")
		}
	}
}

func TestCollectiveInput(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		r := lane.Rank(x)
		lane.Store(v, "prefix", r)
		first := lane.Reduce(func(a, _ uint32) uint32 { return a }, r)
		last := lane.Reduce(func(_, b uint32) uint32 { return b }, r)
		lane.Later(v, "sum", lane.OnGPU2(add, first, last))
		lane.Store(v, "dst", last)
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, op := range []string{"arg", "arg2"} {
		g.Nodes[3+i].Kernel = &program.Kernel{Entry: &program.Function{Body: program.Expr{Op: op}}}
	}
	// One input binding, one readback and one destination fit directly.
	// Spilling the tail as well as the sum would exceed the byte limit.
	for _, limit := range []int{3, 4} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit, TransferBytes: 4})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if len(b.Passes) != 2 || b.Passes[0].Output != 1 || b.Passes[1].Output != 2 ||
			len(b.Stages) != 0 || b.Bindings() != 3 || !slices.Equal(b.Inputs, []int{1}) || p.Words != 1 {
			t.Fatal(b)
		}
		sum, err := p.Explain("sum")
		if err != nil || !strings.Contains(sum, "first word of v1 at binding 0") ||
			!strings.Contains(sum, "last word of v1 at binding 0") {
			t.Fatal(sum, err)
		}
		if limit == 4 {
			p.Events[0].Inputs = []int{1, 1}
			if p.VerifyStages() == nil {
				t.Fatal("accepted duplicate bindings for one source")
			}
			p.Events[0] = b
		}
		// A writable destination cannot supply either private reader.
		b.Passes[0].Output = 2
		p.Events[0].Passes = b.Passes[:1]
		if p.VerifyStages() == nil {
			t.Fatal("accepted destination in place of the private rank")
		}
	}
}

// Keep a copy, two endpoints of one field and a distinct field separate.
// A second destination forces staging at three available bindings.
func TestEndpointBindings(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		a, b := lane.Scan(x), lane.Scan(x)
		first := func(x, _ uint32) uint32 { return x }
		last := func(_, y uint32) uint32 { return y }
		head := lane.Reduce(first, a)
		other := lane.Reduce(first, b)
		tail := lane.Reduce(last, a)
		lane.Later(v, "copy", lane.Reduce(last, a))
		lane.Store(v, "ends", lane.OnGPU2(add, head, tail))
		lane.Store(v, "other", other)
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, op := range []string{"arg", "arg", "arg2", "arg2"} {
		g.Nodes[3+i].Kernel = &program.Kernel{Entry: &program.Function{Body: program.Expr{Op: op}}}
	}
	for _, limit := range []int{3, 4} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit, TransferBytes: 4})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if !slices.Equal(b.Inputs, []int{1, 2}) || !slices.Equal(b.Reads, []int{6}) ||
			len(b.Passes) != 2 || len(b.Memory) != 0 || p.Words != 1 {
			t.Fatal(b)
		}
		trace, err := p.Explain("copy")
		if err != nil || !strings.Contains(trace, "copy the last word of v1 directly") {
			t.Fatal(trace, err)
		}
		if limit == 3 {
			if len(b.Stages) != 2 || b.Bindings() != 2 || !slices.Equal(b.Stages[0].Inputs, []int{1}) ||
				p.Phase[3] != p.Phase[5] || !slices.Equal(b.Stages[1].Inputs, []int{2}) {
				t.Fatal(b.Stages)
			}
			trace, err = p.Explain("other")
			if err != nil || !strings.Contains(trace, "pass 2 of view") || strings.Contains(trace, "pass 1 of view") {
				t.Fatal(trace, err)
			}
			b.Stages[1].Inputs[0] = 1
		} else {
			if len(b.Stages) != 0 || b.Bindings() != 4 {
				t.Fatal(b.Stages)
			}
			b.Inputs[1] = 1
		}
		if p.VerifyStages() == nil {
			t.Fatal("accepted one field in place of another")
		}
	}
}

func TestExecutionPrices(t *testing.T) {
	for _, cpu := range []uint16{0, 1, 2, 65535} {
		for _, gpu := range []uint16{0, 1, 2, 65535} {
			g, err := program.Link(func(e lane.Event) {
				x := lane.GPUInput[uint32](e, "x")
				y := lane.CPUInput[uint32](e, "y")
				v := lane.Map2(add, x, y)
				lane.Cost(v, cpu, gpu)
				lane.Later(e, "first", v)
				lane.Later(e, "second", v)
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, bindings := range []int{2, 3} {
				p, err := plan.Direct(g, plan.Limits{StorageBuffers: bindings, TransferBytes: 4})
				if err != nil {
					t.Fatal(err)
				}
				// CPU reads x once. GPU must upload y and read the shared answer.
				device := p.Device[2]
				bad := p
				bad.Cost++
				if bad.VerifyStages() == nil {
					t.Fatal("accepted wrong cost")
				}
				want := 1 + int(cpu)
				if bindings == 3 && 2+int(gpu) < want {
					want = 2 + int(gpu)
				}
				if p.Cost != want || device != (want < 1+int(cpu)) || p.Words != map[bool]int{false: 1, true: 2}[device] {
					t.Fatalf("cpu=%d gpu=%d bindings=%d device=%v words=%d cost=%d want=%d", cpu, gpu, bindings, device, p.Words, p.Cost, want)
				}
			}
		}
	}
	g, err := program.Link(func(e lane.Event) {
		x := lane.CPUInput[uint32](e, "x")
		y := lane.Map2(add, x, x)
		lane.Cost(y, 7, 0)
		lane.Now(e, "ready", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{})
	if err != nil || p.Words != 0 || p.Cost != 7 || p.Device[1] {
		t.Fatal(err, p)
	}
}

func TestPointPlacement(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		ids := lane.GPUInput[[]uint32](e, "ids")
		x := lane.At(ids, lane.CPUInput[uint32](e, "i"))
		sum := lane.Map2(add, x, x)
		lane.Cost(sum, 9, 0)
		lane.Later(e, "sum", sum)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Both placements copy one point. The host pays 9 for the add.
	// The device uploads x once and publishes the sum in the same array.
	for bindings := range 3 {
		for _, size := range []int{4, 8} {
			limits := plan.Limits{StorageBuffers: bindings, TransferBytes: size}
			p, err := plan.Direct(g, limits)
			if err != nil {
				t.Fatal(limits, err)
			}
			b := p.Events[0]
			if b.DirectBytes() != 4 || p.Usage[0] != plan.Copy {
				t.Fatal("expected one indexed copy", b)
			}
			if bindings == 0 || size < 8 {
				if p.Cost != 10 || p.Words != 1 || b.Bindings() != 0 || p.Device[3] {
					t.Fatal("expected host add", limits, p.Cost, b)
				}
				continue
			}
			if p.Cost != 3 || p.Words != 3 || b.Bindings() != 1 || len(b.Memory) != 2 || !p.Device[3] {
				t.Fatal("expected one resident array", limits, p.Cost, b)
			}
			p.Limits.TransferBytes = 4
			if p.VerifyStages() == nil {
				t.Fatal("accepted oversized resident array")
			}
		}
	}
}

func TestBoundaryErrors(t *testing.T) {
	for _, tc := range []struct {
		message string
		build   func(lane.Event)
	}{
		{"duplicate Carry", func(e lane.Event) {
			a := lane.CPUInput[uint32](e, "a")
			lane.Carry("one", a, a)
			lane.Carry("two", a, a)
		}},
		{"root input", func(e lane.Event) { a := lane.Texture(e, "a"); lane.Carry("next", a, a) }},
		{"root input", func(e lane.Event) {
			a := lane.CPUInput[uint32](e, "a")
			lane.Carry("next", a, lane.CPUInput[uint32](e.Child("b"), "v"))
		}},
		{"price", func(e lane.Event) { lane.Cost(lane.CPUInput[bool](e, "a"), 0, 0) }},
		{"ready scalar", func(e lane.Event) { lane.Memo(lane.GPUInput[uint32](e, "a")) }},
		{"ready scalar", func(e lane.Event) { lane.Memo(lane.Reduce(add, lane.GPUInput[[]uint32](e, "x"))) }},
		{"ready scalar", func(e lane.Event) { lane.Memo(lane.EachIndex(add, lane.CPUInput[[]uint32](e, "x"))) }},
		{"texture", func(e lane.Event) { lane.Later(e, "a", lane.Texture(e, "input")) }},
		{"texture", func(e lane.Event) { lane.Store(e, "a", lane.Texture(e, "input")) }},
		{"storage bindings", func(e lane.Event) { lane.Later(e, "a", lane.Scan(lane.GPUInput[[]uint32](e, "input"))) }},
	} {
		g, err := program.Link(tc.build)
		if err == nil {
			_, err = plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 64})
		}
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Fatal(tc.message, err)
		}
	}
}

// A CPU Compact consumes a mask. The GPU kernel consumes inclusive ranks.
// Even Rank([1, 0, 0]) used as a mask selects all three words.
func TestCompactPlacement(t *testing.T) {
	for _, ranked := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			mask := lane.CPUInput[[]uint32](v, "mask")
			if ranked {
				mask = lane.Rank(mask)
			}
			lane.Store(v, "out", lane.Compact(x, mask))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3})
		if err != nil {
			t.Fatal(err)
		}
		b := &p.Events[0]
		store := g.Uses[0].Node
		root := g.Nodes[store].From
		if !slices.Equal(b.FieldUploads, []int{root}) || len(b.Passes) != 1 || len(b.Passes[0].Ops) != 0 {
			t.Fatalf("expected an upload of the packed field: %+v", b)
		}

		// Keep all names and binding counts consistent but replace the
		// completed field with its operands. Neither destination is legal.
		write := b.Passes[0]
		b.FieldUploads = []int{g.Nodes[root].From, g.Nodes[root].Other}
		b.FieldBindings = 3
		pack := plan.FieldPass{Output: root, Root: root, Inputs: b.FieldUploads, Ops: []int{root}}
		b.Passes = []plan.FieldPass{pack, write}
		if p.VerifyStages() == nil {
			t.Errorf("accepted private compaction of a CPU mask (ranked=%t)", ranked)
		}
		pack.Output = store
		b.Passes = []plan.FieldPass{pack}
		if p.VerifyStages() == nil {
			t.Errorf("accepted direct compaction of a CPU mask (ranked=%t)", ranked)
		}
	}
}

func TestSharedCompactRank(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		x := lane.GPUInput[[]uint32](e, "x")
		y := lane.GPUInput[[]uint32](e, "y")
		mask := lane.CPUInput[[]uint32](e, "mask")
		lane.Store(e, "positions", lane.Compact(x, mask))
		lane.Store(e, "colors", lane.Compact(y, mask))

		visible := func(x uint32) uint32 { return x & 1 }
		add := func(x, y uint32) uint32 { return x + y }
		flags := lane.GPUInput[[]uint32](e, "flags")
		bits := lane.Each(visible, flags)
		lane.Later(e, "sum", lane.Zip(add, lane.Compact(x, bits), lane.Compact(y, bits)))
		// A new mask handle and a new declaring event each need their own rank.
		lane.Store(e, "other", lane.Compact(x, lane.Each(visible, flags)))
		child := e.Child("update")
		lane.Store(child, "updated", lane.Compact(lane.GPUInput[[]uint32](child, "z"), mask))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3})
	if err != nil {
		t.Fatal(err)
	}
	root, child := p.Events[0], p.Events[1]
	if len(root.FieldUploads) != 1 || len(child.FieldUploads) != 1 ||
		root.FieldUploads[0] == child.FieldUploads[0] {
		t.Errorf("rank uploads per event: %v, %v", root.FieldUploads, child.FieldUploads)
	}
	ranks := 0
	for _, pass := range root.Passes {
		if pass.Collective(g) == "Rank" {
			ranks++
		}
	}
	if ranks != 2 {
		t.Errorf("got %d rank passes for two mask handles", ranks)
	}
	trace, err := p.Explain("sum")
	if err != nil || strings.Count(trace, "GPU Rank(") != 1 ||
		!strings.Contains(trace, "Zip(Compact(x, Each(flags) as v") || !strings.Contains(trace, "Compact(y, v") {
		t.Fatal(trace, err)
	}
}

func TestCollectiveSelection(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		x := lane.GPUInput[[]uint32](e, "words")
		addr := lane.CPUInput[[]uint32](e, "address")
		i := lane.CPUInput[uint32](e, "i")
		sum := lane.Scan(x)
		y := lane.Gather(sum, addr)
		selected := lane.At(y, i)
		lane.Later(e, "preview", selected)
		lane.Later(e, "shared", lane.At(y, i))
		lane.Later(e, "other", lane.At(y, lane.CPUInput[uint32](e, "j")))
		child, ready := lane.After(e, "confirm", selected)
		lane.Now(child, "id", ready)
		lane.Later(child, "last", lane.At(sum, lane.CPUInput[uint32](child, "k")))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	b, c := p.Events[0], p.Events[1]
	if p.Words != 3 || p.Usage[0] != plan.Storage || len(b.Passes) != 2 || len(c.Passes) != 1 ||
		len(b.FieldReads)+len(c.FieldReads) != 0 || len(b.FieldUploads) != 1 || len(c.FieldUploads) != 0 ||
		b.Bytes() != 8 || c.Bytes() != 4 || b.FieldBindings != 3 {
		t.Fatalf("unexpected plan %+v", p)
	}
	trace, err := p.Explain("preview")
	if err != nil || !strings.Contains(trace, "At(Gather(Scan(") || !strings.Contains(trace, "upload 4*len") ||
		strings.Count(trace, "field pass ") != 2 || !strings.Contains(trace, "copy 4 bytes") || strings.Contains(trace, "read back 4*len") {
		t.Fatal(trace, err)
	}
	b.Passes[0].Ops = nil
	if err := p.VerifyStages(); err == nil {
		t.Fatal("accepted a scan without its operator")
	}
	b.Passes[0].Ops = []int{b.Passes[0].Output}
	p.Events[0].Passes = b.Passes[:1]
	if err := p.VerifyStages(); err == nil {
		t.Fatal("missing collective source")
	}
}

// The input serves as both data and address. One binding is sufficient.
// The other member of the direct map inherits the producer's failure.
func TestSharedCollectivePass(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		a := lane.GPUInput[[]uint32](v, "a")
		i := lane.CPUInput[uint32](v, "i")
		b := lane.Gather(a, a)
		lane.Later(v, "selected", lane.At(b, i))
		lane.Later(v, "original", lane.At(a, i))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if len(b.Passes) != 1 || len(b.Passes[0].Inputs) != 1 || b.FieldBindings != 2 || p.Usage[0] != plan.Copy|plan.Storage {
		t.Fatal(b, p.Usage)
	}
	trace, err := p.Explain("original")
	if err != nil || !strings.Contains(trace, "must succeed for this result") || strings.Count(trace, "copy 4 bytes") != 1 {
		t.Fatal(trace, err)
	}
	g.Uses[0].Now = true
	if _, err = plan.Direct(g, plan.Limits{}); err == nil || !strings.Contains(err.Error(), "selected from Gather") {
		t.Fatal(err)
	}
}

// A sole full writer can target caller storage. Other users still own a
// private result. A scatter relies on initially zeroed words.
func TestCollectiveDestination(t *testing.T) {
	for _, tc := range []struct {
		name   string
		passes int
	}{
		{"Scan", 1}, {"Rank", 1}, {"Gather", 1}, {"Compact", 2}, {"ScatterMax", 2},
		{"point", 2}, {"snapshot", 2}, {"second", 3}, {"join", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(e lane.Event) {
				x := lane.GPUInput[[]uint32](e, "values")
				y := lane.GPUInput[[]uint32](e, "mask")
				var z lane.Value[[]uint32]
				switch tc.name {
				case "Scan":
					z = lane.Scan(x)
				case "Rank":
					z = lane.Rank(x)
				case "Compact":
					z = lane.Compact(x, y)
				case "ScatterMax":
					z = lane.ScatterMax(x, y)
				default:
					z = lane.Gather(x, y)
				}
				lane.Store(e, "dest", z)
				switch tc.name {
				case "point":
					lane.Later(e, "first", lane.At(z, lane.CPUInput[uint32](e, "i")))
				case "snapshot":
					lane.Later(e, "all", z)
				case "second":
					lane.Store(e, "more", z)
				case "join":
					lane.Store(e, "sum", lane.Zip(add, z, x))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
			if err != nil {
				t.Fatal(err)
			}
			b := p.Events[0]
			if len(b.Passes) != tc.passes {
				t.Fatalf("got %d field passes, want %d: %+v", len(b.Passes), tc.passes, b.Passes)
			}
			direct := tc.name == "Scan" || tc.name == "Rank" || tc.name == "Compact" || tc.name == "Gather"
			trace, err := p.Explain("dest")
			if err != nil || strings.Contains(trace, "direct to destination") != direct {
				t.Fatal(trace, err)
			}
			if !direct {
				return
			}
			if p.Words != 0 || len(b.FieldReads)+len(b.FieldUploads) != 0 {
				t.Fatal(b)
			}
			last := b.Passes[len(b.Passes)-1]
			if last.Output != g.Uses[0].Node || last.Root != g.Nodes[last.Output].From {
				t.Fatal(last)
			}
			g.Nodes[last.Root].Bulk = "ScatterMax"
			if p.VerifyStages() == nil {
				t.Fatal("accepted uninitialized scatter destination")
			}
		})
	}
}

func TestReductionDestination(t *testing.T) {
	for _, observe := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			a := lane.GPUInput[[]uint32](v, "a")
			root := lane.Reduce(add, a)
			lane.Store(v, "args", root)
			if observe {
				lane.Later(v, "observer", root)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if (b.Bindings() != 0) != observe || len(b.Passes) != 1 {
			t.Fatal(b)
		}
		trace, err := p.Explain("args")
		if err != nil || strings.Contains(trace, "final reduction level") == observe {
			t.Fatal(trace, err)
		}
		if !observe {
			p.Events[0].RootStore = 1
			if p.VerifyStages() == nil {
				t.Fatal("accepted wrong reduction destination")
			}
		}
	}
}

// Only an operand read at the current index can become a shader local.
// The other operand may alias one of its inputs.
func TestCollectiveOperands(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		limit, passes, bindings int
		inputs, ops             []int
	}{
		{"gather", 2, 1, 2, []int{0}, []int{2, 3}},
		{"indirect", 3, 2, 3, []int{2, 0}, []int{3}},
		{"indirect alias", 2, 2, 2, []int{2}, []int{3}},
		{"shared", 3, 2, 3, []int{0, 2}, []int{3}},
		{"scatter", 2, 1, 2, []int{0}, []int{2, 3, 4}},
		{"scatter alias", 2, 1, 2, []int{0}, []int{2, 3}},
		{"both", 3, 1, 3, []int{0, 1}, []int{3, 4, 5}},
		{"data only", 3, 2, 3, []int{3, 5}, []int{4, 6}},
		{"address only", 3, 2, 3, []int{5, 3}, []int{4, 6}},
		{"compact", 3, 2, 3, []int{0, 3}, []int{2, 4}},
		{"split", 3, 2, 3, []int{0, 4}, []int{5}},
		{"wide", 4, 1, 4, []int{0, 1, 3}, []int{4, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.GPUInput[[]uint32](v, "data")
				y := lane.GPUInput[[]uint32](v, "offset")
				m := lane.EachIndex(add, x)
				var z lane.Value[[]uint32]
				switch tc.name {
				case "indirect":
					z = lane.Gather(m, x)
				case "indirect alias":
					z = lane.Gather(m, m)
				case "scatter":
					z = lane.ScatterMax(m, lane.EachIndex(add, x))
				case "scatter alias":
					z = lane.ScatterMax(m, m)
				case "both":
					z = lane.ScatterMax(lane.Zip(add, x, y), lane.Zip(add, y, x))
				case "data only", "address only":
					a := lane.EachIndex(add, lane.GPUInput[[]uint32](v, "base"))
					b := lane.Zip(add, x, y)
					if tc.name == "address only" {
						a, b = b, a
					}
					z = lane.ScatterMax(a, b)
				case "compact":
					z = lane.Compact(m, y)
				case "split", "wide":
					a := lane.GPUInput[[]uint32](v, "base")
					z = lane.Gather(x, lane.Zip(add, y, a))
				default:
					if tc.name == "shared" {
						lane.Later(v, "mapped", m)
					}
					z = lane.Gather(x, m)
				}
				lane.Later(v, "result", z)
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			b := p.Events[0]
			last := b.Passes[len(b.Passes)-1]
			if len(b.Passes) != tc.passes || b.FieldBindings != tc.bindings ||
				!slices.Equal(last.Inputs, tc.inputs) || !slices.Equal(last.Ops, tc.ops) {
				t.Fatalf("got %d bindings and passes %+v", b.FieldBindings, b.Passes)
			}
			if tc.name == "gather" {
				// Same graph and scope, but the map is now an indirect read.
				n := &g.Nodes[last.Root]
				n.From, n.Other = n.Other, n.From
				if p.VerifyStages() == nil {
					t.Fatal("accepted a local word as an indirect buffer")
				}
			}
		})
	}
}

func TestPrefixSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		passes int
	}{{"rank", 1}, {"scan", 1}, {"read", 2}, {"two", 2}, {"nested", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(e lane.Event) {
				x := lane.GPUInput[[]uint32](e, "values")
				points := lane.EachIndex(add, x)
				switch tc.name {
				case "read":
					lane.Later(e, "observer", points)
				case "two":
					points = lane.Zip(add, points, lane.GPUInput[[]uint32](e, "other"))
				case "nested":
					points = lane.Scan(x)
				}
				if tc.name == "scan" {
					lane.Store(e, "out", lane.Scan(points))
				} else {
					lane.Store(e, "out", lane.Rank(points))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3})
			if err != nil {
				t.Fatal(err)
			}
			b := &p.Events[0]
			if len(b.Passes) != tc.passes || b.FieldBindings != 3 {
				t.Fatal(b.Passes)
			}
			last := &b.Passes[len(b.Passes)-1]
			if len(last.Ops) != 3-tc.passes || last.Collective(g) == "" || len(last.Inputs) != 1 {
				t.Fatal(last)
			}
			if tc.name == "two" || tc.name == "nested" {
				// Two inputs, output and totals exceed this profile.
				// A second collective needs an earlier dispatch.
				prev := b.Passes[0]
				last.Inputs = prev.Inputs
				last.Ops = append(prev.Ops, last.Root)
				b.Passes = b.Passes[1:]
				if p.VerifyStages() == nil {
					t.Fatal("accepted invalid prefix source")
				}
			}
		})
	}
}

func TestPrefixInputs(t *testing.T) {
	for _, op := range []string{"Scan", "Rank"} {
		t.Run(op, func(t *testing.T) {
			g, err := program.Link(func(e lane.Event) {
				x := lane.GPUInput[[]uint32](e, "x")
				y := lane.GPUInput[[]uint32](e, "y")
				points := lane.Zip(add, lane.EachIndex(add, x), y)
				prefix := lane.Scan
				if op == "Rank" {
					prefix = lane.Rank
				}
				lane.Store(e, "out", prefix(points))
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, limit := range []int{3, 4, 8} {
				p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit})
				if err != nil {
					t.Fatal(limit, err)
				}
				b := &p.Events[0]
				trace, err := p.Explain("out")
				if err != nil || !strings.Contains(trace, "scan block totals [0=current totals, 1=next totals]") ||
					!strings.Contains(trace, "scan offsets [0=output, 1=block prefixes]") {
					t.Fatal(trace, err)
				}
				if limit == 3 {
					if len(b.Passes) != 2 || b.FieldBindings != 3 ||
						!strings.Contains(trace, "view/out (pipeline "+strings.ToLower(op)+")") {
						t.Fatal("expected a separate pointwise pass", trace)
					}
					continue
				}
				if len(b.Passes) != 1 || b.FieldBindings != 4 {
					t.Fatal("expected one four-binding pass", b)
				}
				pass := b.Passes[0]
				if pass.Collective(g) != op || !slices.Equal(pass.Inputs, []int{0, 1}) ||
					!slices.Equal(pass.Ops, []int{2, 3, 4}) || pass.Output != 5 {
					t.Fatal(pass)
				}
				if !strings.Contains(trace, "view/out (pipeline prefix4_0_1)") ||
					!strings.Contains(trace, "4 storage bindings [0=v0, 1=v1, 2=output, 3=block totals]") {
					t.Fatal(trace)
				}
				b.FieldBindings--
				if p.VerifyStages() == nil {
					t.Fatal("accepted a missing block totals binding")
				}
			}
		})
	}
}
