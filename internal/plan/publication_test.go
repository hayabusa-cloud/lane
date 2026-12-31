// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func TestTargetProfile(t *testing.T) {
	for _, use := range []string{"input", "upload", "download", "store"} {
		build := func(texture bool) program.Graph {
			g, err := program.Link(func(v lane.Event) {
				switch use {
				case "input":
					lane.Later(v, "out", lane.GPUInput[uint32](v, "in"))
				case "upload":
					lane.Store(v, "out", lane.CPUInput[uint32](v, "in"))
				default:
					var x lane.Value[[]uint32]
					if texture {
						x = lane.Texture(v, "in")
					} else {
						x = lane.GPUInput[[]uint32](v, "in")
					}
					if use == "download" {
						lane.Later(v, "out", x)
					} else {
						lane.Store(v, "out", x)
					}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			return g
		}
		limits := plan.Limits{StorageBuffers: 2, TransferBytes: 4}
		p, err := plan.Direct(build(false), limits)
		if err != nil || p.Limits != limits || p.VerifyStages() != nil {
			t.Fatal(use, err, p.Limits)
		}
		if use != "download" {
			q := p
			q.Limits.StorageBuffers--
			if q.VerifyStages() == nil {
				t.Errorf("%s: accepted excess bindings", use)
			}
		}
		switch use {
		case "input", "upload":
			p.Limits.TransferBytes = 0
			if p.VerifyStages() == nil {
				t.Errorf("%s: accepted oversized scalar buffer", use)
			}
		default:
			p.Graph = build(true)
			_, want := plan.Direct(p.Graph, limits)
			if got := p.VerifyStages(); got == nil || want == nil || got.Error() != want.Error() {
				t.Errorf("%s: verification returned %v, fresh planning returned %v", use, got, want)
			}
		}
	}
}

func TestStageInputCapture(t *testing.T) {
	for _, input := range []string{"scalar", "reduction"} {
		t.Run(input, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				data := lane.GPUInput[[]uint32](v, "data")
				i := lane.CPUInput[uint32](v, "i")
				var x lane.Value[uint32]
				if input == "scalar" {
					x = lane.GPUInput[uint32](v, "x")
				} else {
					// A device consumer binds the root directly in a scalar pass.
					root := lane.Reduce(add, data)
					x = lane.OnGPU2(add, root, root)
				}
				lane.Later(v, "early", x)
				lane.Store(v, "dst", lane.At(data, i))
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 4, TransferBytes: 16})
			if err != nil {
				t.Fatal(err)
			}
			b := &p.Events[0]
			if len(b.Stages) != 2 || len(b.Stages[0].Inputs) != 1 || len(b.Stages[1].Wait) != 1 {
				t.Fatalf("expected an immediate read and a delayed store, got %+v", b.Stages)
			}

			// Fold the store into the read, keeping every slot consistent.
			// Its wait would postpone the input read past handler return.
			read, store := b.Stages[0], b.Stages[1]
			read.Stores, read.Loads, read.Wait = store.Stores, store.Loads, store.Wait
			dst := store.Stores[0]
			p.Phase[dst], p.Slot[dst] = 1, len(read.Outputs)
			b.Stages = []plan.Stage{read}
			if p.VerifyStages() == nil {
				t.Fatal("accepted a direct input after a host wait")
			}
		})
	}
}

func TestResultTiming(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		field := lane.GPUInput[[]uint32](v, "field")
		probe := v.Child("probe")
		word := lane.At(field, lane.CPUInput[uint32](probe, "i"))
		lane.Later(probe, "hit", word)
		confirm, ready := lane.After(probe, "confirm", word)
		lane.Now(confirm, "selected", ready)
		lane.Later(confirm, "original", word)
	})
	if err != nil {
		t.Fatal(err)
	}
	limits := plan.Limits{StorageBuffers: 2, TransferBytes: 4}
	p, err := plan.Direct(g, limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.VerifyStages(); err != nil {
		t.Fatal(err)
	}
	// Only the timing changes. The gate binds a separate ready handle,
	// so the original word is still pending even inside confirm.
	for i, u := range p.Graph.Uses {
		if u.Now {
			continue
		}
		p.Graph.Uses[i].Now = true
		_, want := plan.Direct(p.Graph, limits)
		got := p.VerifyStages()
		p.Graph.Uses[i].Now = false
		if want == nil || got == nil || got.Error() != want.Error() {
			t.Errorf("%s: verification returned %v, fresh planning returned %v", u.Name, got, want)
		}
	}
}

func TestStoreAdmission(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		lane.Store(v, "out", lane.OnCPU2(add, x, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 4, TransferBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	// A CPU pin justifies the delay. Removing the pin permits an immediate
	// store. Reusing the old plan would silently change queue order.
	g.Nodes[1].Place = program.Auto
	if err := p.VerifyStages(); err == nil {
		t.Fatal("accepted an avoidable delay before a store")
	}
}

func TestPublicationLayout(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		data := lane.GPUInput[[]uint32](v, "data")
		i := lane.CPUInput[uint32](v, "index")
		lane.Later(v, "word", x)
		lane.Later(v, "sample", lane.At(data, i))
		lane.Later(v, "sum", lane.OnCPU2(add, x, i))
		lane.Store(v, "out", i)
		c := v.Child("confirm")
		z := lane.CPUInput[bool](c, "z")
		lane.Require(c, x)
		lane.Require(c, data)
		lane.Now(c, "flag", z)
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func(*plan.Plan, *plan.Batch){
		"truncated slots": func(p *plan.Plan, b *plan.Batch) { p.Slot = nil },
		"aliased word":    func(p *plan.Plan, b *plan.Batch) { p.Slot[b.Reads[0]] = 0 },
		"output":          func(p *plan.Plan, b *plan.Batch) { p.Slot[b.Outputs[0]] = 1 },
		"receipt":         func(p *plan.Plan, b *plan.Batch) { p.Slot[b.Stores[0]] = 1 },
		"gate":            func(p *plan.Plan, b *plan.Batch) { p.Events[1].Prefix = p.Events[1].Prefix[1:] },
		"late gate":       func(p *plan.Plan, b *plan.Batch) { q := p.Events[1].Prefix; q[0], q[2] = q[2], q[0] },
		"pin":             func(p *plan.Plan, b *plan.Batch) { p.Device[b.Inputs[0]] = false },
		"input":           func(p *plan.Plan, b *plan.Batch) { b.Inputs = nil },
		"duplicate":       func(p *plan.Plan, b *plan.Batch) { b.Nodes = append(b.Nodes, b.Nodes[0]) },
		"foreign":         func(p *plan.Plan, b *plan.Batch) { b.Nodes[0] = p.Events[1].Prefix[0] },
		"prefix":          func(p *plan.Plan, b *plan.Batch) { b.Prefix = b.Prefix[:1] },
		"suffix":          func(p *plan.Plan, b *plan.Batch) { b.Suffix = nil },
		"upload":          func(p *plan.Plan, b *plan.Batch) { b.Uploads = nil; p.Words-- },
		"wrong upload":    func(p *plan.Plan, b *plan.Batch) { b.Uploads[0] = b.Inputs[0] },
		"extra upload":    func(p *plan.Plan, b *plan.Batch) { b.Uploads = append(b.Uploads, b.Uploads[0]); p.Words++ },
		"word count":      func(p *plan.Plan, b *plan.Batch) { p.Words++ },
		"snapshot":        func(p *plan.Plan, b *plan.Batch) { b.Snapshots = nil },
		"field read":      func(p *plan.Plan, b *plan.Batch) { b.FieldReads = nil },
		"usage":           func(p *plan.Plan, b *plan.Batch) { p.Usage[b.Snapshots[0]] |= plan.Storage },
		"direct memory":   func(p *plan.Plan, b *plan.Batch) { b.Memory = map[int]int{0: 0} },
		"phase":           func(p *plan.Plan, b *plan.Batch) { p.Phase = make([]int, len(g.Nodes)); p.Phase[b.Inputs[0]] = 1 },
	} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 64})
		if err != nil || p.Words != 3 || len(p.Events[0].Stages) != 0 {
			t.Fatal(err, p.Words)
		}
		damage(&p, &p.Events[0])
		if err := p.VerifyStages(); err == nil {
			t.Errorf("accepted invalid %s", name)
		}
	}
}
