// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func TestDemandForAdmission(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		ready, _ := lane.After(v, "ready", lane.Map2(add, x, x))
		lane.Now(ready.Child("click"), "out", lane.CPUInput[bool](ready, "flag"))
		lane.After(v, "other", lane.GPUInput[bool](v, "extra"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"", "out"} {
		s, err := p.Explain(filter)
		if err != nil || !strings.Contains(s, "ready before admission to view/ready") ||
			strings.Contains(s, "view/other") != (filter == "") || !strings.Contains(s, "8 bytes in one map") {
			t.Fatal(s, err)
		}
	}
}

func TestAdmissionPath(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[bool](v, "y")
		group, _ := lane.After(v, "group", x)
		p := group.Child("press")
		lane.Now(p.Child("detail"), "result", lane.CPUInput[uint32](p, "local"))
		lane.Require(p, x)
		lane.Require(p, y)
		lane.Require(p, y)
		lane.Require(v.Child("other"), lane.GPUInput[uint32](v, "z"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 4, TransferBytes: 12})
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Explain("result")
	if err != nil || p.Words != 3 || strings.Count(s, "ready before admission") != 3 ||
		strings.Count(s, "12 bytes in one map") != 2 || strings.Contains(s, "view/other") || strings.Contains(s, "view/z") {
		t.Fatal(s, p.Words, err)
	}
}

func TestAdmissionHandle(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[bool](v, "flag")
		c := v.Child("press")
		lane.Require(c, x)
		lane.Now(c.Child("confirm"), "original", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Direct(g, plan.Limits{}); err == nil ||
		!strings.Contains(err.Error(), "view/press/confirm/original") ||
		!strings.Contains(err.Error(), "ready handle returned by Require or After for view/press.") {
		t.Fatal("expected the existing projection on press", err)
	}
}

func TestPendingLocalResult(t *testing.T) {
	// The second operand determines readiness. The result belongs to the
	// press, even though the GPU input belongs to its parent.
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		c := v.Child("press")
		n := lane.Len(lane.GPUInput[[]uint32](c, "x"))
		lane.Now(c, "sum", lane.OnCPU2(add, n, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = plan.Direct(g, plan.Limits{})
	if err == nil || !strings.Contains(err.Error(), "(Len(view/press/x), view/x)") ||
		!strings.Contains(err.Error(), "value from view/press") || !strings.Contains(err.Error(), "GPU input view/x") ||
		!strings.Contains(err.Error(), "After") || strings.Contains(err.Error(), "Require") {
		t.Fatal("suggested gating a value on its own event", err)
	}
}

func TestPendingKernel(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		y := lane.OnGPU2(add, x, x)
		lane.Now(v, "sum", lane.OnCPU2(add, y, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	// Native construction has no kernel sites. The compiler adds them
	// before planning, so it can identify the exact GPU call.
	for _, k := range []*program.Kernel{nil, {Name: "add", At: "./math/add.go:7:9"}} {
		g.Nodes[1].Kernel = k
		_, err := plan.Direct(g, plan.Limits{})
		if err == nil || !strings.Contains(err.Error(), "GPU kernel") ||
			k != nil && !strings.Contains(err.Error(), "add at "+k.At) {
			t.Fatal("expected the pinned kernel to explain the wait", err)
		}
	}
}

func TestPendingTexture(t *testing.T) {
	for _, kind := range []string{"whole", "second operand", "collective", "gate"} {
		t.Run(kind, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				ids := lane.Texture(v, "ids")
				probe := v.Child("probe")
				switch kind {
				case "whole":
					lane.Now(probe, "out", ids)
				case "second operand":
					// A sibling's invalid gate cannot explain this result.
					lane.Require(v.Child("other"), lane.Texture(v, "extra"))
					data := lane.GPUInput[[]uint32](probe, "ids")
					lane.Now(probe, "out", lane.Zip(add, data, ids))
				case "collective":
					i := lane.CPUInput[uint32](probe, "i")
					lane.Now(probe, "out", lane.At(lane.Scan(ids), i))
				case "gate":
					lane.Require(probe, ids)
					lane.Now(probe, "out", lane.GPUInput[uint32](probe, "word"))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = plan.Direct(g, plan.Limits{})
			want := g.Uses[0].At + `: view/probe/out: texture "view/ids"`
			if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "At") ||
				!strings.Contains(err.Error(), "Len") || strings.Contains(err.Error(), "Later") {
				t.Fatal("waiting cannot supply a whole texture", err)
			}
		})
	}
}

func TestPendingTexel(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		ids := lane.Texture(v, "ids")
		i := lane.CPUInput[uint32](v, "i")
		size := lane.Len(lane.Scan(ids))
		point := lane.At(lane.Zip(add, ids, ids), i)
		lane.Now(v, "out", lane.Map2(add, point, size))
	})
	if err != nil {
		t.Fatal(err)
	}
	limits := plan.Limits{TransferBytes: 4}
	if _, err := plan.Direct(g, limits); err == nil || !strings.Contains(err.Error(), "Use Later") {
		t.Fatal("only the selected texel is pending", err)
	}
	g.Uses[0].Now = false
	p, err := plan.Direct(g, limits)
	if err != nil || p.Words != 1 {
		t.Fatal("expected one copy", p.Words, err)
	}
	g.Uses[0].Now = true
	if err := p.VerifyStages(); err == nil || !strings.Contains(err.Error(), "Use Later") {
		t.Fatal("the existing copy still needs a wait", err)
	}
}

func TestPendingSelection(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		ids := lane.GPUInput[[]uint32](v, "ids")
		probe := v.Child("probe")
		id := lane.At(ids, lane.CPUInput[uint32](probe, "index"))
		lane.After(probe, "preview", id)
		confirm := probe.Child("confirm")
		lane.Require(confirm, ids) // The field and its selected word are distinct declarations.
		lane.Now(confirm, "id", id)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = plan.Direct(g, plan.Limits{})
	if err == nil || !strings.Contains(err.Error(), "word selected from view/ids in view/probe") ||
		!strings.Contains(err.Error(), "Require on view/probe/confirm") || strings.Contains(err.Error(), "preview") {
		t.Fatal("expected a requirement for the selected word on confirm", err)
	}
}

func TestPendingCollectiveSelection(t *testing.T) {
	// Both expressions print At(Scan(ids), index). The selection belongs
	// to the probe even when the scan belongs to its parent.
	for i, want := range []string{
		"selected in view/probe from Scan v1 in view",
		"selected from Scan v3 in view/probe",
	} {
		g, err := program.Link(func(v lane.Event) {
			parent := lane.Scan(lane.GPUInput[[]uint32](v, "ids"))
			probe := v.Child("probe")
			local := lane.Scan(lane.GPUInput[[]uint32](probe, "ids"))
			fields := [...]lane.Value[[]uint32]{parent, local}
			lane.Now(probe, "choice", lane.At(fields[i], lane.CPUInput[uint32](probe, "index")))
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = plan.Direct(g, plan.Limits{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("expected %q, got %v", want, err)
		}
	}
}

func TestRequirements(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		x := lane.GPUInput[uint32](e, "peak")
		lane.GPUInput[bool](e, "unused")
		high := lane.OnGPU(func(x uint32) bool { return x > 20 }, x)
		lane.Later(e, "value", high)
		lane.Later(e.Child("press"), "value", high)
	})
	if err != nil {
		t.Fatal(err)
	}
	g.Nodes[2].Kernel = &program.Kernel{Name: "above"}
	limits := plan.Limits{StorageBuffers: 2, TransferBytes: 4}
	p, err := plan.Direct(g, limits)
	if err != nil {
		t.Fatal(err)
	}
	if p.Events[0].Bytes() != 4 || len(p.Events[0].Inputs) != 1 || p.Events[1].Bytes() != 0 {
		t.Fatal(p.Events)
	}
	for _, name := range []string{"missing", "view/other/value"} {
		if _, err := p.Explain(name); err == nil || !strings.Contains(err.Error(), "unknown result") {
			t.Fatalf("expected unknown result for %q, got %v", name, err)
		}
	}
	const choices = `"view/value" or "view/press/value"`
	if s, err := p.Explain("value"); s != "" || err == nil || !strings.Contains(err.Error(), choices) {
		t.Fatalf("expected both paths, got %q, %v", s, err)
	}
	for _, label := range []string{"view/value", "view/press/value", ""} {
		if s, err := p.Explain(label); err != nil || !strings.Contains(s, "4 bytes") {
			t.Fatal(s, err)
		}
	}
	// A flag cannot answer an exact peak query.
	g.Uses[1].Node = 0
	if _, err := plan.Direct(g, limits); err == nil {
		t.Fatal("expected transfer limit")
	}
	limits.TransferBytes = 8
	if p, err := plan.Direct(g, limits); err != nil || p.Events[0].Bytes() != 8 || p.Slot[0] == p.Slot[2] {
		t.Fatal(p, err)
	}
	g.Uses[1].Now = true
	if _, err := plan.Direct(g, limits); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatal(err)
	}
}
