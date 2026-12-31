// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/fields"
	"code.hybscloud.com/lane/examples/parallel"
	"code.hybscloud.com/lane/examples/picking"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// Use the same placement for full and focused explanations.
func explanations(t *testing.T, build func(lane.Event)) func(string) string {
	t.Helper()
	g, err := program.Link(build)
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	return func(name string) string {
		t.Helper()
		s, err := p.Explain(name)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

func TestCollectiveReuse(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		r := lane.Rank(x)
		lane.Scan(r) // A dead reader leaves r available for reuse.
		lane.Now(v, "length", lane.Len(r))
		lane.Now(v, "chain", lane.Gather(x, lane.Compact(lane.Scan(r), y)))
		lane.Now(v, "mask", lane.Compact(x, lane.Scan(y)))
		lane.Now(v, "rank", lane.Rank(lane.Scan(x)))

		offsets := lane.Scan(y)
		lane.Now(v, "sum", lane.Reduce(add, offsets))
		lane.Now(v, "word", lane.At(offsets, lane.CPUInput[uint32](v, "index")))
		lane.Now(v, "early", lane.Gather(x, offsets))
		lane.Now(v, "last", lane.Scan(offsets))
		reversed := lane.Scan(y)
		lane.Now(v, "beforeLookup", lane.Scan(reversed))
		lane.Now(v, "lookup", lane.Gather(reversed, x))
		mapped := lane.Scan(x)
		lane.Now(v, "mapped", lane.Zip(add, mapped, y))
		lane.Now(v, "stillNeeded", lane.Scan(mapped))
		upload := lane.Scan(y)
		lane.Store(v, "sendOffsets", upload)
		lane.Now(v, "beforeUpload", lane.Scan(upload))

		shared := lane.Scan(x)
		lane.Now(v, "first", lane.Scan(shared))
		lane.Store(v.Child("send"), "out", shared)
		published := lane.Scan(x)
		lane.Later(v, "saved", published)
		lane.Now(v, "second", lane.Scan(published))
		guarded := lane.Scan(y)
		lane.Require(v.Child("wait"), guarded)
		lane.Now(v, "third", lane.Scan(guarded))
		both := lane.Scan(y)
		lane.Now(v, "both", lane.Compact(both, both))
		lane.Now(v, "retained", lane.Compact(published, published))
		addresses := lane.Scan(y)
		lane.Now(v, "selfLookup", lane.Gather(addresses, addresses))
		lane.Now(v, "data", lane.Gather(lane.Scan(x), y))
		lane.Now(v, "scatter", lane.ScatterMax(lane.Scan(x), lane.Scan(y)))
		child := v.Child("repeat")
		lane.Now(child, "cross", lane.Compact(lane.Scan(x), lane.CPUInput[[]uint32](child, "mask")))
	})
	for name, want := range map[string]int{
		"": 7, "chain": 3, "mask": 1, "rank": 1, "both": 1,
		"early": 0, "last": 1, "beforeLookup": 0, "stillNeeded": 0, "beforeUpload": 0,
		"first": 0, "second": 0, "third": 0, "retained": 0, "selfLookup": 0,
		"data": 0, "scatter": 0, "cross": 0,
	} {
		if trace := explain(name); strings.Count(trace, "reuse the array of v") != want {
			t.Errorf("%q: want %d reused arrays\n%s", name, want, trace)
		}
	}
}

func TestMappedReuse(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		i := lane.CPUInput[uint32](v, "i")
		r := lane.Rank(x)
		lane.Now(v, "early", lane.At(r, i))
		mapped := lane.EachWith(add, lane.EachIndex(add, r), i)
		lane.Now(v, "packed", lane.Compact(mapped, y))
		lane.Now(v, "rank", lane.Rank(lane.EachIndex(add, lane.Scan(x))))
		lane.Now(v, "picked", lane.Gather(x, lane.EachIndex(add, lane.Scan(y))))
		a := lane.Scan(x)
		lane.Now(v, "double", lane.Scan(lane.Zip(add, a, a)))

		b := lane.Scan(y)
		lane.Now(v, "alias", lane.Gather(b, lane.EachIndex(add, b)))
		c := lane.Scan(x)
		m := lane.EachIndex(add, c)
		lane.Now(v, "shared", lane.Scan(m))
		lane.Now(v, "second", lane.Rank(m))
		d := lane.Scan(x)
		lane.Now(v, "late", lane.Scan(lane.EachIndex(add, d)))
		lane.Now(v, "word", lane.At(d, i))
		e := lane.Scan(x)
		lane.Now(v, "borrowed", lane.Scan(lane.Zip(add, e, y)))
		lane.Now(v, "join", lane.Scan(lane.Zip(add, lane.Scan(x), lane.Rank(y))))
		f := lane.EachIndex(add, lane.Scan(y))
		lane.Now(v, "beforeUpload", lane.Scan(f))
		lane.Store(v, "send", f)
		h := lane.EachIndex(add, lane.Scan(x))
		lane.Now(v, "beforeChild", lane.Scan(h))
		lane.Now(v.Child("read"), "old", h)
	})
	for name, want := range map[string]int{
		"": 7, "packed": 1, "rank": 1, "picked": 1, "double": 1, "borrowed": 1, "join": 1,
		"alias": 0, "shared": 0, "second": 1, "late": 0,
		"beforeUpload": 0, "beforeChild": 0,
	} {
		if trace := explain(name); strings.Count(trace, "reuse the array of v") != want {
			t.Errorf("%q: want %d reused arrays\n%s", name, want, trace)
		}
	}
}

func TestInputLifetime(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.GPUInput[[]uint32](v, "z")
		lane.Now(v, "size", lane.Len(lane.Zip(add, x, z)))
		lane.Now(v, "local", y)
		lane.Later(v, "whole", x)
		pick := v.Child("pick")
		i := lane.CPUInput[uint32](pick, "i")
		lane.Later(pick, "point", lane.At(lane.Zip(add, x, y), i))
		lane.Later(pick, "raw", lane.At(x, i))
		save := v.Child("save")
		lane.Store(save, "sink", lane.Scan(x))
		lane.Store(save, "extra", x)
		lane.Store(save.Child("again"), "copy", y)
		lane.Scan(lane.CPUInput[[]uint32](save, "dead"))
	})
	for _, name := range []string{"", "size", "point", "sink"} {
		s := explain(name)
		// Even a length query must show siblings that use the payload.
		if !strings.Contains(s, "view/x (COPY_SRC | STORAGE)\n    keep words through GPU submission at view, view/pick, view/save\n") ||
			!strings.Contains(s, "every occurrence") || strings.Contains(s, "dead") {
			t.Fatalf("%s\n%s", name, s)
		}
		if name == "size" && (!strings.Contains(s, "view/z (size only), no word reads") ||
			strings.Contains(s, "view/y") || strings.Contains(s, "view/save/sink")) {
			t.Fatal(s)
		}
	}
	for _, name := range []string{"local", "point", "copy"} {
		if s := explain(name); !strings.Contains(s, "view/y (Uint32Array)\n    keep words through CPU reads at view, view/pick, view/save/again\n") {
			t.Fatal(s)
		}
	}
}

func TestTextureUsage(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		a := lane.Texture(v, "a")
		b := lane.Texture(v, "b")
		lane.Now(v, "size", lane.Len(lane.Zip(add, a, b)))
		pick := v.Child("pick")
		i := lane.CPUInput[uint32](pick, "i")
		lane.At(a, i) // Unused. Only b needs a copy.
		lane.Later(pick, "id", lane.At(b, i))
	})
	for _, name := range []string{"", "size"} {
		s := explain(name)
		if !strings.Contains(s, "view/a (r32uint 2D GPUTexture, size only), no word reads") ||
			!strings.Contains(s, "view/b (r32uint 2D GPUTexture with COPY_SRC)\n    keep words through GPU submission at view/pick") {
			t.Fatal(s)
		}
	}
}

func TestFieldCountLifetime(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		read, a := lane.After(v, "read", x)
		lane.Now(read, "count", lane.Len(lane.Zip(add, a, lane.Require(read, y))))
		// Only the sibling needs a private array.
		other := v.Child("other")
		lane.Now(other, "word", lane.At(y, lane.CPUInput[uint32](other, "i")))
	})
	for _, name := range []string{"", "count"} {
		trace := explain(name)
		if !strings.Contains(trace, "view/x (Uint32Array), no word reads") ||
			!strings.Contains(trace, "view/y (Uint32Array)\n    keep words through CPU reads at view\n") {
			t.Fatal(trace)
		}
	}
}

func TestPrivateInputLifetime(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.CPUInput[[]uint32](v, "z")
		lane.Require(v.Child("hold"), x)
		prefix := lane.Scan(y)
		derived := lane.Zip(add, z, z)
		lane.Require(v.Child("keep"), derived)
		read := v.Child("read")
		i := lane.CPUInput[uint32](read, "i")
		lane.Now(read, "x", lane.At(x, i))
		lane.Now(read, "y", lane.At(prefix, i))
		lane.Store(read, "copy", derived)
		probe := v.Child("probe")
		lane.Now(probe, "z", lane.At(derived, lane.CPUInput[uint32](probe, "j")))
	})
	for _, name := range []string{"x", "y"} {
		if s := explain(name); !strings.Contains(s, "keep words through CPU reads at view\n") {
			t.Fatal(s)
		}
	}
	// The upload consumes the retained expression. At was projected
	// onto z before planning and still reads the original field.
	if s := explain("copy"); !strings.Contains(s, "keep words through CPU reads at view, view/probe\n") {
		t.Fatal(s)
	}
}

func TestExplainSuccessor(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		y := lane.CPUInput[uint32](v, "y")
		lane.Now(v, "preview", x)
		lane.Carry("nextY", y, x)
		lane.Carry("nextX", x, y)
	})
	for _, name := range []string{"", "nextY", "view/nextY", "preview"} {
		trace := explain(name)
		if strings.Contains(trace, "carry view/nextY into view/y") != (name != "preview") ||
			strings.Contains(trace, "carry view/nextX into view/x") != (name == "") {
			t.Errorf("filter %q changed the successor binding\n%s", name, trace)
		}
	}
}

func TestQualifiedResult(t *testing.T) {
	const depth = 128
	g, err := program.Link(func(e lane.Event) {
		lane.Now(e.Child(`tile "A"`), "tile.id", lane.CPUInput[uint32](e, "id"))
		for range depth {
			lane.Now(e, "value", lane.CPUInput[uint32](e, "x"))
			e.Child("group")
			e = e.Child("group α")
		}
		lane.Now(e, "value", lane.CPUInput[uint32](e, "last"))
	})
	if err != nil {
		t.Fatal(err)
	}
	// The CLI receives the graph without the native builder's name tables.
	data, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var linked program.Graph
	if err := json.Unmarshal(data, &linked); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(linked, plan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	name := "view" + strings.Repeat("/group α", depth) + "/value"
	var trace string
	allocs := testing.AllocsPerRun(5, func() { trace, err = p.Explain(name) })
	if err != nil || !strings.HasPrefix(trace, name+": Now last\n") {
		t.Fatal(trace, err)
	}
	// Only the selected result needs a path, even when every ancestor
	// uses the same local name.
	if allocs >= depth {
		t.Fatalf("qualified explanation allocated %.0f times at depth %d", allocs, depth)
	}
	// A hint must identify the result's event, even for a parent input.
	const multiple = `, multiple events declare "value"`
	for _, tc := range []struct{ filter, hint string }{
		{"view/tile.id", `, use "view/tile \"A\"/tile.id"`},
		{"other/value", multiple},
		{"view//value", multiple},
		{"view/group/value", multiple},
		{"view/group α/", ""},
		{"view/id", ""},
	} {
		want := fmt.Sprintf("unknown result %q", tc.filter) + tc.hint
		if trace, err := p.Explain(tc.filter); trace != "" || err == nil || err.Error() != want {
			t.Errorf("filter %q: got %q, %v, want only %q", tc.filter, trace, err, want)
		}
	}
}

func TestSharedExplanations(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		lane.Store(v, "target", x)
		for i := range 40 {
			lane.Later(v, fmt.Sprint(i), x)
		}
	})
	all := explain("")
	if strings.Count(all, "copy 4 bytes") != 1 || strings.Count(all, "GPU input view/x") != 1 ||
		strings.Count(all, "Later v0") != 40 || strings.Count(all, "share the same") != 0 {
		t.Fatal("expected one definition, one transfer and 40 references", all)
	}
	if s := explain("target"); strings.Contains(s, "copy 4 bytes") || !strings.Contains(s, "no readback for the receipt") || !strings.Contains(s, "outcome of the 4-byte map") {
		t.Fatal("store incorrectly charged its sibling's readback", s)
	}
	if s := explain("0"); strings.Count(s, "share the same word") != 39 || strings.Count(s, "copy 4 bytes") != 1 {
		t.Fatal("missing shared results", s)
	}
}

func TestResultPaths(t *testing.T) {
	const count = 128
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		panel := v.Child("panel α")
		y := lane.CPUInput[uint32](panel, "y")
		press := panel.Child("press")
		z := lane.CPUInput[uint32](press, "z")
		lane.Now(press, "root", x)
		lane.Now(press, "local", z)
		for i := range count {
			lane.Later(press, fmt.Sprint(i), y)
		}
	})
	var trace string
	allocs := testing.AllocsPerRun(5, func() { trace = explain("") })
	const prefix = "  view/panel α/press/"
	var want strings.Builder
	want.WriteString(prefix + "root: Now v0, bound to view (2 parent hops)\n")
	want.WriteString(prefix + "local: Now v2\n")
	for i := range count {
		fmt.Fprintf(&want, "%s%d: Later v1, bound to view/panel α (1 parent hop)\n", prefix, i)
	}
	if !strings.HasSuffix(trace, want.String()) {
		t.Fatal(trace)
	}
	// Additional ports at the same event should only grow the output.
	if allocs >= count {
		t.Fatalf("printing %d results allocated %.0f times", count+2, allocs)
	}
}

func TestSharedProjectionOrder(t *testing.T) {
	const count = 128
	explain := explanations(t, func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		step := v.Child("step")
		last := step.Child("last")
		a := lane.Require(step, x)
		b := lane.Require(last, a)
		lane.Now(last, "first", b)
		lane.Later(v, "selected", x)
		lane.Now(last, "other", lane.Require(last, y))
		lane.Now(step, "middle", a)
		for i := range count {
			lane.Now(last, fmt.Sprint(i), b)
		}
	})
	var trace string
	allocs := testing.AllocsPerRun(5, func() { trace = explain("selected") })
	const prefix = "  share the same word with view/step/"
	var want strings.Builder
	want.WriteString(prefix + "last/first\n" + prefix + "middle\n")
	for i := range count {
		fmt.Fprintf(&want, "%slast/%d\n", prefix, i)
	}
	if !strings.HasSuffix(trace, want.String()) || strings.Count(trace, prefix) != count+2 {
		t.Fatal(trace)
	}
	// Repeated matches grow the output without formatting a path per port.
	if allocs >= count {
		t.Fatalf("listing %d peers allocated %.0f times", count+2, allocs)
	}
}

func TestExplainSummary(t *testing.T) {
	trace := explanations(t, func(view lane.Event) {
		x := lane.GPUInput[uint32](view, "x")
		press := view.Child("press")
		y := lane.CPUInput[uint32](press, "y")
		sum := lane.OnGPU2(add, x, y)
		lane.Cost(sum, 0, 2)
		lane.Later(press, "sum", sum)
	})("")
	// One resident buffer holds both uploaded words and the output.
	for _, want := range []string{
		"placement cost 6 (4 scalar words transferred + 2 execution units)",
		"view: upload 0 bytes, read back 4 bytes, 2 storage bindings\n",
		"view/press: upload 8 bytes, read back 4 bytes, 1 storage binding\n",
	} {
		if !strings.Contains(trace, want) {
			t.Errorf("missing %q in\n%s", want, trace)
		}
	}
}

func TestScheduleCounts(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		data := lane.GPUInput[[]uint32](view, "data")
		index := lane.CPUInput[uint32](view, "index")
		lane.Later(view, "value", lane.At(data, index))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 1, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	wrong := p
	wrong.Words++
	if err := wrong.VerifyStages(); err == nil || err.Error() != "schedule transfers 1 word, plan reports 2" {
		t.Errorf("word count: %v", err)
	}
	p.Limits.TransferBytes = 1
	if err := p.VerifyStages(); err == nil || !strings.Contains(err.Error(), "target permits 1 binding and 1 byte per buffer") {
		t.Errorf("limits: %v", err)
	}
}

func TestExplainTransfers(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		a := lane.CPUInput[uint32](v, "a")
		b := lane.CPUInput[uint32](v, "b")
		x := lane.GPUInput[uint32](v, "x")
		lane.Later(v, "first", lane.OnGPU2(add, x, a))
		y := lane.OnGPU2(add, x, b)
		z := lane.OnGPU2(add, y, b)
		lane.Later(v, "second", z)
		lane.Store(v.Child("copy"), "target", z)
	})
	all := explain("")
	if strings.Count(all, "upload v1 once per view in word 1") != 1 || strings.Count(all, "copy 4 bytes") != 2 {
		t.Fatal(all)
	}
	s := explain("second")
	if !strings.Contains(s, "upload v1 once per view in word 1") || !strings.Contains(s, "decode word 1 (8 bytes in one map)") ||
		strings.Contains(s, "upload v0") || strings.Count(s, "upload v1") != 1 || strings.Count(s, "copy 4 bytes") != 1 {
		t.Fatal(s)
	}
	s = explain("target")
	if strings.Count(s, "copy 4 bytes") != 1 || !strings.Contains(s, "upload v5 once per view/copy") ||
		!strings.Contains(s, "pass 1 of view/copy: waits for v5 on the CPU") || !strings.Contains(s, "done") {
		t.Fatal(s)
	}
}

func TestExplainStageDependencies(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		z := lane.GPUInput[uint32](v, "z")
		sum := lane.OnGPU2(add, x, y)
		lane.Later(v, "first", x)
		lane.Later(v, "only", z)
		lane.Later(v, "total", lane.OnGPU2(add, sum, z))
		lane.Later(v, "last", lane.GPUInput[uint32](v, "w"))
	})
	if err != nil {
		t.Fatal(err)
	}
	// Each pass has room for just one input alongside resident storage.
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	// z shares pass 3 with the sum. Its delivery depends on both earlier
	// passes even though its value depends on neither x nor y.
	s, err := p.Explain("only")
	if err != nil || !strings.Contains(s, "pass 1 of view: submits on entry, 4-byte map") ||
		!strings.Contains(s, "pass 2 of view: submits on entry, depends on pass 1") ||
		!strings.Contains(s, "pass 3 of view: submits on entry, depends on pass 2, 8-byte map") ||
		strings.Contains(s, "pass 4") || strings.Contains(s, "view/x") || strings.Contains(s, "view/y") ||
		strings.Count(s, "copy 4 bytes") != 1 {
		t.Fatal(s, err)
	}
	if s, err := p.Explain("last"); err != nil || !strings.Contains(s, "pass 4 of view: submits on entry") ||
		strings.Contains(s, "pass 1") || strings.Contains(s, "depends on") {
		t.Fatal(s, err)
	}
}

func TestExplainSharedReduction(t *testing.T) {
	for _, store := range []bool{false, true} {
		explain := explanations(t, func(v lane.Event) {
			lane.Later(v, "picked", lane.GPUInput[uint32](v, "x"))
			a := lane.GPUInput[[]uint32](v, "a")
			b := lane.CPUInput[[]uint32](v, "b")
			mixed := lane.Zip(add, a, b)
			lane.Later(v, "words", mixed)
			sum := lane.Reduce(add, mixed)
			if store {
				lane.Store(v, "sum", sum)
			} else {
				lane.Later(v, "sum", sum)
			}
			lane.Store(v, "independent", a)
			lane.Now(v, "count", lane.Len(a))
		})
		// The root can share the map or feed a store in the dispatch.
		// Its first pass reads the intermediate produced for words.
		size := 8
		if store {
			size = 4
		}
		s := explain("picked")
		if !strings.Contains(s, fmt.Sprintf("decode word 0 (%d bytes in one map)", size)) ||
			!strings.Contains(s, "field pass 1: v3 of view") || !strings.Contains(s, "field pass 2: v4 of view") ||
			strings.Count(s, "field pass") != 2 || strings.Count(s, "copy 4 bytes") != 1 ||
			strings.Contains(s, "4*len") || strings.Contains(s, "view/a") || strings.Contains(s, "storage bindings [") {
			t.Errorf("store=%t\n%s", store, s)
		}
		if s := explain("count"); strings.Contains(s, "field pass") {
			t.Fatal(s)
		}
		s = explain("sum")
		if !strings.Contains(s, "upload 4*len(v2)") || strings.Contains(s, "read back 4*len") ||
			!strings.Contains(s, "field pass 1: v3 of view") || !strings.Contains(s, "3 storage bindings [0=v1, 1=v2, 2=output]") ||
			!strings.Contains(s, "reduction tree for v4 of view [0=previous level, 1=next level]") {
			t.Errorf("store=%t\n%s", store, s)
		}
		// Input x keeps binding 0 even when filtered out of the trace.
		if store {
			if !strings.Contains(s, "scalar binding 1") {
				t.Fatal(s)
			}
		} else if strings.Contains(s, "scalar binding") {
			t.Fatal("direct copy has no scalar binding", s)
		}
	}
}

func TestExplainStagedReduction(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		lane.Later(v, "picked", lane.GPUInput[uint32](v, "x"))
		a := lane.GPUInput[[]uint32](v, "a")
		lane.Store(v, "out", lane.Reduce(add, a))
		lane.Later(v, "separate", lane.Reduce(add, a))
		lane.Later(v, "point", lane.At(a, lane.CPUInput[uint32](v, "i")))
		lane.Later(v, "other", lane.GPUInput[uint32](v, "y"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	// The first reduction feeds pass 1. Its store shares pass 2 with
	// other. Only the second reduction shares the separate point map.
	if s, err := p.Explain("out"); err != nil || !strings.Contains(s, "scalar binding 1, pass 1 of view") {
		t.Error(err, s)
	}
	if s, err := p.Explain("separate"); err != nil || strings.Contains(s, "scalar binding") || !strings.Contains(s, "copy 4 bytes for v4") {
		t.Error(err, s)
	}
	for _, tc := range []struct{ name, pass string }{
		{"picked", "field pass 1: v2 of view"},
		{"other", "field pass 1: v2 of view"},
		{"point", "field pass 2: v4 of view"},
	} {
		s, err := p.Explain(tc.name)
		if err != nil || !strings.Contains(s, tc.pass) || strings.Count(s, "field pass") != 1 ||
			strings.Count(s, "copy 4 bytes") != 1 {
			t.Errorf("%s: %v\n%s", tc.name, err, s)
		}
	}
}

func TestExplainReadiness(t *testing.T) {
	explain := explanations(t, picking.Build)
	for _, tc := range []struct{ name, peer string }{
		{"", ""},
		{"id", "view/probe/preview"},
		{"preview", "view/probe/confirm/id"},
	} {
		s := explain(tc.name)
		if strings.Count(s, "copy 4 bytes") != 1 || strings.Contains(s, "ready before admission") != (tc.name != "preview") {
			t.Fatal(s)
		}
		if tc.peer != "" && !strings.Contains(s, "share the same word with "+tc.peer) {
			t.Fatal(s)
		}
	}
	explain = explanations(t, parallel.Build)
	if s := explain("target"); strings.Count(s, "copy 4 bytes") != 2 || !strings.Contains(s, "done") ||
		!strings.Contains(s, "pass 2 of view: waits for v10 on the CPU, depends on pass 1") || strings.Contains(s, "inputs []") {
		t.Fatal(s)
	}
	if s := explain(""); strings.Count(s, "copy 4 bytes") != 5 || strings.Count(s, "upload v") != 2 ||
		strings.Contains(s, "passes []") || !strings.Contains(s, "view/commit/answer") {
		t.Fatal(s)
	}
}

func TestExplainNestedRequirements(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		data := lane.GPUInput[[]uint32](v, "data")
		lane.Later(v, "preview", data)
		probe, snapshot := lane.After(v, "probe", data)
		confirm := probe.Child("confirm")
		lane.Now(confirm, "selected", lane.Require(confirm, snapshot))

		other, field := lane.After(v, "other", data)
		lane.Now(other, "sibling", field)
		lane.Now(other, "count", lane.Len(field))
	})
	s := explain("selected")
	if strings.Count(s, "share the same") != 2 || !strings.Contains(s, "share the same snapshot with view/preview") ||
		!strings.Contains(s, "share the same snapshot with view/other/sibling") ||
		strings.Count(s, "ready before admission") != 2 || strings.Count(s, "read back 4*len") != 1 {
		t.Fatal(s)
	}
	if s := explain("count"); strings.Contains(s, "share the same") {
		t.Fatal("a derived result does not return the required field", s)
	}
}

func TestExplainStagedGate(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		z := lane.GPUInput[uint32](v, "z")
		probe := v.Child("probe")
		sum := lane.OnGPU2(add, lane.CPUInput[uint32](probe, "offset"), x)
		sum = lane.OnGPU2(add, sum, y)
		confirm, _ := lane.After(probe, "confirm", lane.OnGPU2(add, sum, z))
		lane.Now(confirm, "ok", lane.CPUInput[bool](confirm, "key"))
	})
	// The result only reads key, but admission needs all three captures.
	s := explain("ok")
	if !strings.Contains(s, "pass 3 of view/probe: waits for v0, v1 and v2 on the CPU, depends on pass 2") ||
		strings.Count(s, "ready before admission") != 1 || strings.Count(s, "upload v0 once") != 1 {
		t.Fatal(s)
	}
}

func TestBindingRequirements(t *testing.T) {
	mixed := explanations(t, fields.Build)
	for _, name := range []string{"", "view/probe/sample", "target"} {
		s := mixed(name)
		if !strings.Contains(s, "view/base (COPY_SRC | STORAGE)") || strings.Contains(s, "0 + 4*len") {
			t.Fatalf("missing compiled flags or redundant term in %q\n%s", name, s)
		}
	}
	if s := mixed("target"); !strings.Contains(s, "view/target (STORAGE, 4*len(v5) bytes)") || strings.Contains(s, "read back 4*len") ||
		!strings.Contains(s, "field pass 3: view/target") || !strings.Contains(s, "2 storage bindings [0=v5, 1=output]") {
		t.Fatal(s)
	}
	if s := mixed("view/probe/sample"); !strings.Contains(s, "view/probe/index (uint32)") || strings.Contains(s, "upload ") {
		t.Fatal(s)
	}
	if s := mixed("layers"); !strings.Contains(s, "view/stack/layer0 (STORAGE)") {
		t.Fatal(s)
	}
	if s := explanations(t, picking.Build)("id"); !strings.Contains(s, "view/ids (r32uint 2D GPUTexture with COPY_SRC)\n    keep words through GPU submission at view/probe\n") {
		t.Fatal(s)
	}

	// The destination binding follows the first input, the upload and
	// the readback. A filtered trace must keep that original binding.
	direct := explanations(t, func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.CPUInput[uint32](v, "y")
		lane.Later(v, "raw", x)
		lane.Store(v, "out", lane.OnGPU2(add, x, y))
	})
	if s := direct("out"); !strings.Contains(s, "view/x (STORAGE, binding 0), keep through GPU submission at view") || !strings.Contains(s, "view/out (STORAGE, binding 3)") {
		t.Fatal(s)
	}
	trace := explanations(t, parallel.Build)
	if s := trace("target"); !strings.Contains(s, "view/target (STORAGE, binding 1)") ||
		!strings.Contains(s, "scalar binding 0, pass 1 of view") || !strings.Contains(s, "field pass 2: v5 of view") {
		t.Fatal(s)
	}
	if s := trace("reference"); strings.Contains(s, "binding") || strings.Contains(s, "field pass") {
		t.Fatal(s)
	}
}

func TestExplainInputNames(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "ids")
		probe := v.Child("probe")
		y := lane.CPUInput[[]uint32](probe, "ids")
		lane.Now(probe, "count", lane.Len(lane.Zip(add, y, x)))
		lane.Now(probe, "same", lane.Zip(add, y, y))
	})
	// Len skips the Zip at execution. Its source still names both inputs.
	if s := explain("count"); !strings.Contains(s, "Now Len(Zip(view/probe/ids, view/ids))") {
		t.Fatal(s)
	}
	if s := explain("same"); !strings.Contains(s, "Now Zip(ids, ids)") {
		t.Fatal(s)
	}

	// An input can also have the name of a shared expression.
	s := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "data")
		pair := lane.Zip(add, x, x)
		y := lane.CPUInput[[]uint32](v, "v1")
		lane.Now(v, "count", lane.Len(lane.Zip(add, pair, lane.Zip(add, y, pair))))
	})("count")
	if !strings.Contains(s, "Zip(data, data) as v1, Zip(view/v1, v1)") {
		t.Fatal(s)
	}
}

func TestExplainValueLabels(t *testing.T) {
	// The source names reverse the plan's labels for the field and index.
	build := func(v lane.Event, now bool) {
		data := lane.GPUInput[[]uint32](v, "v1")
		pick := v.Child("pick")
		index := lane.CPUInput[uint32](pick, "v0")
		word := lane.At(data, index)
		if now {
			lane.Now(pick, "word", word)
		} else {
			lane.Later(pick, "word", word)
		}
	}
	const expr = "At(view/v1, view/pick/v0)"
	s := explanations(t, func(v lane.Event) { build(v, false) })("word")
	if !strings.Contains(s, "Later "+expr) || !strings.Contains(s, "v2 = v0[v1] at view/pick") {
		t.Error(s)
	}
	g, err := program.Link(func(v lane.Event) { build(v, true) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Direct(g, plan.Limits{}); err == nil || !strings.Contains(err.Error(), "requires "+expr+" on the CPU") {
		t.Errorf("expected the same operands in the readiness error, got %v", err)
	}

	explain := explanations(t, func(v lane.Event) {
		for _, name := range []string{"v", "v01", "v2x", "v12"} {
			lane.Now(v, "read-"+name, lane.CPUInput[uint32](v, name))
		}
	})
	for _, name := range []string{"v", "v01", "v2x"} {
		if s := explain("read-" + name); !strings.Contains(s, "Now "+name+"\n") {
			t.Error(s)
		}
	}
	if s := explain("read-v12"); !strings.Contains(s, "Now view/v12\n") {
		t.Error(s)
	}
}

func TestExplainEscapedNames(t *testing.T) {
	const child = "panel\u2029α"
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "row\tid")
		lane.Carry("mark\u2028value", x, x)
		lane.Now(v, "mark\\u2028value", x)
		press := v.Child(child)
		lane.Later(press, "shown\tlabel", x)
		lane.Store(press, "copy\tout", lane.GPUInput[[]uint32](v, "col\tids"))
	})
	full := explain("")
	focused := explain("view/" + child + "/shown\tlabel")
	for _, text := range []string{full, focused} {
		if strings.ContainsAny(text, "\t\u2028\u2029") {
			t.Errorf("unescaped name in %q", text)
		}
		for _, want := range []string{`view/row\tid`, `view/mark\u2028value`, `view/mark\\u2028value`, `view/panel\u2029α/shown\tlabel`} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q in %q", want, text)
			}
		}
	}
	if !strings.Contains(full, `field pass 1: view/panel\u2029α/copy\tout`) ||
		!strings.Contains(focused, `Later "row\tid", bound to view (1 parent hop)`) {
		t.Errorf("full %q, focused %q", full, focused)
	}
}

func TestExplainEscapedReadiness(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "row\tid")
		lane.Now(v.Child("panel\u2029α"), "out\tid", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = plan.Direct(g, plan.Limits{})
	if err == nil || strings.ContainsAny(err.Error(), "\t\u2029") ||
		!strings.Contains(err.Error(), `view/panel\u2029α/out\tid requires "row\tid"`) ||
		!strings.Contains(err.Error(), `GPU input view/row\tid`) {
		t.Fatalf("unexpected diagnostic %q", err)
	}
}

func TestExplainQuotedInputs(t *testing.T) {
	pair := func(v lane.Event) lane.Value[[]uint32] {
		ids := lane.GPUInput[[]uint32](v, "ids")
		field := lane.GPUInput[[]uint32](v, "Scan(ids)")
		return lane.Zip(add, field, lane.Scan(ids))
	}
	explain := explanations(t, func(v lane.Event) {
		lane.Later(v, "pair", pair(v))
		x := lane.CPUInput[[]uint32](v, "α")
		y := lane.CPUInput[[]uint32](v, "a, b")
		lane.Now(v, "fields", lane.Zip(add, x, y))
		c := v.Child("pick 1")
		z := lane.CPUInput[[]uint32](c, "α")
		lane.Now(c, "count", lane.Len(lane.Zip(add, x, z)))
		lane.Now(c, "word", lane.At(z, lane.CPUInput[uint32](c, "\"i\"\\\t")))
	})
	const expr = `Zip("Scan(ids)", Scan(ids))`
	for name, want := range map[string]string{
		"pair":   "Later " + expr,
		"fields": `Now Zip(α, "a, b")`,
		"count":  `Now Len(Zip(view/α, "view/pick 1/α"))`,
		"word":   `Now At(α, "\"i\"\\\t")`,
	} {
		if s := explain(name); !strings.Contains(s, want) {
			t.Errorf("want %s in\n%s", want, s)
		}
	}

	g, err := program.Link(func(v lane.Event) { lane.Now(v, "pair", pair(v)) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Direct(g, plan.Limits{}); err == nil || !strings.Contains(err.Error(), "requires "+expr+" on the CPU") {
		t.Fatalf("expected the same operands in the readiness error, got %v", err)
	}
}

func TestExplainCollectiveOperands(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		lane.Now(v, "prefix", lane.Scan(y))
		lane.Now(v, "read", lane.Gather(y, x))
		lane.Now(v, "write", lane.ScatterMax(x, y))
	})
	s := explain("")
	for _, want := range []string{"CPU Scan(v1)", "CPU Gather(v1, v0)", "CPU ScatterMax(v0, v1)"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in\n%s", want, s)
		}
	}
}

func TestExplainZipLengths(t *testing.T) {
	explain := explanations(t, func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.GPUInput[[]uint32](v, "z")
		pair := lane.Zip(add, x, y)
		total := lane.Zip(add, pair, z)
		lane.Store(v.Child("write"), "out", lane.Zip(add, total, total))

		probe := v.Child("probe")
		i := lane.CPUInput[uint32](probe, "i")
		lane.Now(probe, "pair", lane.At(pair, i))
		lane.Later(probe, "total", lane.At(total, i))

		plain := v.Child("plain")
		j := lane.CPUInput[uint32](plain, "j")
		lane.Now(plain, "sum", lane.OnCPU2(add, lane.At(x, j), lane.At(y, j)))
	})

	// The whole field uses pair (v3). Its projection retains x (v0)
	// as the length representative, even when pair is shared.
	// Combining total with itself adds no length requirement.
	const inner = "Zip requires len(v0) = len(v1)"
	const whole = "Zip requires len(v3) = len(v2)"
	const point = "Zip requires len(v0) = len(v2)"
	if s := explain(""); strings.Count(s, "Zip requires") != 4 || strings.Count(s, inner) != 2 ||
		!strings.Contains(s, whole) || !strings.Contains(s, point) {
		t.Fatal(s)
	}
	if s := explain("total"); !strings.Contains(s, inner) || !strings.Contains(s, point) || strings.Contains(s, whole) {
		t.Fatal(s)
	}
	if s := explain("sum"); strings.Contains(s, "Zip requires") {
		t.Fatal(s)
	}
}

func TestFieldOnlyTraffic(t *testing.T) {
	s := explanations(t, func(v lane.Event) {
		lane.Later(v, "raw", lane.GPUInput[[]uint32](v, "data"))
	})("")
	if !strings.HasPrefix(s, "4*len(v0) transfer bytes") || !strings.Contains(s, "upload 0 bytes, read back 4*len(v0) bytes") {
		t.Fatal(s)
	}
}
