// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package lane_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/program"
)

func TestLink(t *testing.T) {
	g, err := program.Link(func(root lane.Event) {
		x := lane.GPUInput[uint32](root, "x")
		convert := func() lane.Value[bool] { return lane.OnGPU(func(k uint32) bool { return k > 2 }, x) }
		a, b := convert(), convert()
		lane.Later(root, "a", a)
		press := root.Child("region").Child("press")
		lane.Later(press, "same", a)
		lane.Now(press, "other", b)
	})
	if err != nil {
		t.Fatal(err)
	}
	if g.Path(2) != "view/region/press" || g.Uses[0].Node != g.Uses[1].Node || g.Uses[1].Node == g.Uses[2].Node || g.Uses[1].Hops != 2 || !g.Uses[2].Now {
		t.Fatal(g.Uses)
	}
}

func TestDependencyIdentity(t *testing.T) {
	add := func(x, y uint32) uint32 { return x + y }
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		y := lane.Map2(add, x, x)
		lane.Now(v, "twice", y)
		lane.Now(v, "three", lane.Map2(add, y, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]int{{0}, {1, 0}} {
		n := &g.Nodes[g.Uses[i].Node]
		if got := slices.Collect(n.Dependencies); !slices.Equal(got, want) {
			t.Fatalf("%s depends on %v, want %v", g.Uses[i].Name, got, want)
		}
	}
}

func TestInvalidNames(t *testing.T) {
	for _, name := range []string{"", " \t ", "x/y", "x\r", "x\n", "x\x00", "x\xff"} {
		_, err := program.Link(func(e lane.Event) { e.Child(name) })
		if err == nil || !strings.Contains(err.Error(), "invalid name") {
			t.Errorf("Child(%q) returned %v", name, err)
		}
	}
}

func TestRejectedLinks(t *testing.T) {
	type event = lane.Event
	var foreign lane.Value[bool]
	_, _ = program.Link(func(e event) { foreign = lane.GPUInput[bool](e, "foreign") })
	tests := []struct {
		want  string
		build func(event)
	}{
		{"duplicate", func(e event) { e.Child("x"); lane.GPUInput[bool](e, "x") }},
		{"duplicate", func(e event) { x := lane.GPUInput[uint32](e, "x"); lane.Now(e, "y", x); lane.Later(e, "y", x) }},
		{"unbound event", func(e event) { event{}.Child("bad") }},
		{"EachWith in view: parameter must be ready on the CPU", func(e event) {
			lane.EachWith(func(w uint32, _ bool) uint32 { return w },
				lane.CPUInput[[]uint32](e, "data"), lane.GPUInput[bool](e, "pending"))
		}},
		{"expected one ancestor chain", func(e event) {
			lane.EachWith(func(w uint32, _ bool) uint32 { return w },
				lane.CPUInput[[]uint32](e.Child("a"), "data"), lane.CPUInput[bool](e.Child("b"), "active"))
		}},
		{"closed build", func(e event) { lane.OnGPU(func(x bool) bool { return x }, foreign) }},
		{"unbound value", func(e event) { lane.Later(e, "bad", lane.Value[uint32]{}) }},
		{"another build", func(e event) { lane.Now(e, "bad", foreign) }},
		{"another build", func(e event) { lane.Require(e.Child("press"), foreign) }},
		{"unbound event", func(e event) { lane.Require(event{}, lane.CPUInput[bool](e, "flag")) }},
		{"unbound value", func(e event) { lane.Require(e.Child("press"), lane.Value[bool]{}) }},
		{"strict ancestor", func(e event) { lane.Require(e, lane.CPUInput[bool](e, "flag")) }},
		{"strict ancestor", func(e event) {
			p := e.Child("press")
			lane.Require(p, lane.GPUInput[uint32](p, "x"))
		}},
		{"view/b cannot bind producer at view/a", func(e event) {
			lane.Require(e.Child("b"), lane.CPUInput[bool](e.Child("a"), "flag"))
		}},
		{"view/b cannot bind producer at view/a", func(e event) {
			lane.After(e, "b", lane.CPUInput[bool](e.Child("a"), "flag"))
		}},
		{`drop\trow at view/drop\trow cannot bind producer at view/panel\u2029A`, func(e event) {
			lane.After(e, "drop\trow", lane.CPUInput[bool](e.Child("panel\u2029A"), "flag"))
		}},
		{`call Require on view/pick\\t`, func(e event) {
			x := lane.CPUInput[[]uint32](e.Child("pick\\t"), "ids")
			lane.At(x, lane.GPUInput[uint32](e, "index"))
		}},
		{`At in view/pick\tA: texture "view/id\tmap"`, func(e event) {
			x := lane.Scan(lane.Texture(e, "id\tmap"))
			lane.At(x, lane.GPUInput[uint32](e.Child("pick\tA"), "index"))
		}},
		{"cannot bind producer", func(e event) {
			p := e.Child("press")
			lane.Require(p, lane.CPUInput[bool](p.Child("detail"), "flag"))
		}},
		{"view/b cannot bind producer at view/a", func(e event) { x := lane.GPUInput[bool](e.Child("a"), "x"); lane.Later(e.Child("b"), "y", x) }},
		{"ancestor", func(e event) { lane.Now(e, "bad", lane.GPUInput[bool](e.Child("a"), "x")) }},
		{"no CPU results", func(event) {}},
		{"ancestor chain", func(e event) {
			lane.Zip(func(a, b uint32) uint32 { return a + b }, lane.GPUInput[[]uint32](e.Child("x"), "x"), lane.CPUInput[[]uint32](e.Child("y"), "y"))
		}},
		{"call Require on view/lookup", func(v event) {
			index := lane.GPUInput[uint32](v, "index")
			lane.After(v, "sibling", index)
			lookup := v.Child("lookup")
			lane.Require(lookup, lane.GPUInput[uint32](v, "other"))
			lane.At(lane.CPUInput[[]uint32](lookup, "data"), index)
		}},
		{"ready handle returned by Require or After for view/press/detail.", func(v event) {
			index := lane.GPUInput[uint32](v, "index")
			press, _ := lane.After(v, "press", index)
			detail, _ := lane.After(press, "detail", index)
			lane.At(lane.CPUInput[[]uint32](detail.Child("lookup"), "data"), index)
		}},
		{"ancestor chain", func(e event) {
			lane.At(lane.GPUInput[[]uint32](e.Child("x"), "w"), lane.CPUInput[uint32](e.Child("y"), "i"))
		}},
	}
	for _, tt := range tests {
		if _, err := program.Link(tt.build); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("want %q, got %v", tt.want, err)
		}
	}
}

func TestCarryLocation(t *testing.T) {
	for _, input := range []func(lane.Event, string) lane.Value[uint32]{lane.CPUInput[uint32], lane.GPUInput[uint32]} {
		name := "next"
		build := func(v lane.Event) {
			x := input(v, "tick")
			lane.Carry(name, x, x)
		}
		g, err := program.Link(build)
		if err != nil {
			t.Fatal(err)
		}
		at := g.Uses[g.Carry[0].Port].At
		if !strings.HasPrefix(at, "lane_test.go:") {
			t.Errorf("Carry recorded %s instead of its caller", at)
		}
		name = "tick"
		if _, err := program.Link(build); err == nil || err.Error() != at+`: duplicate name "tick" in view` {
			t.Errorf("expected the same Carry location on rejection, got %v", err)
		}
	}
}

func rejectDeclaration(t *testing.T, want string, declare func()) {
	t.Helper()
	defer func() {
		err, ok := recover().(error)
		if !ok || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected a declaration error containing %q, got %v", want, err)
		}
	}()
	declare()
}

func TestCarryRecovery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		lane.Now(v, "current", x)
		rejectDeclaration(t, "duplicate name", func() { lane.Carry("x", x, x) })
		lane.Carry("next", x, x)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Carry) != 1 || len(g.Uses) != 2 || g.Carry[0].Port != 1 || g.Uses[1].Name != "next" {
		t.Fatal(g)
	}
}

func TestDeclarationRecovery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		var missing lane.Value[uint32]
		rejectDeclaration(t, "unbound value", func() { lane.Now(v, "now", missing) })
		rejectDeclaration(t, "unbound value", func() { lane.Later(v, "later", missing) })
		rejectDeclaration(t, "unbound value", func() { lane.Store(v, "store", missing) })
		rejectDeclaration(t, "unbound value", func() { lane.After(v, "child", missing) })

		lane.Now(v, "now", x)
		lane.Later(v, "later", x)
		lane.Store(v, "store", x)
		lane.After(v, "child", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Events) != 2 || len(g.Nodes) != 3 || len(g.Uses) != 3 {
		t.Fatal(g)
	}
}

func TestPendingIndex(t *testing.T) {
	_, err := program.Link(func(v lane.Event) {
		data := lane.CPUInput[[]uint32](v, "data")
		press := v.Child("press")
		index := lane.GPUInput[uint32](press, "index")
		lane.Later(press, "sample", lane.At(data, index))
	})
	if err == nil || !strings.Contains(err.Error(), "At in view/press: word index must be ready") ||
		!strings.Contains(err.Error(), "After") || strings.Contains(err.Error(), "Require") || strings.Contains(err.Error(), "Later") {
		t.Fatal("the index needs a new child before selection", err)
	}
}

func TestPendingFieldTexture(t *testing.T) {
	add := func(a, b uint32) uint32 { return a + b }
	for _, op := range []string{"At", "EachWith"} {
		_, err := program.Link(func(v lane.Event) {
			ids := lane.Texture(v, "ids")
			n := lane.Reduce(add, ids)
			probe := v.Child("probe")
			data := lane.CPUInput[[]uint32](probe, "data")
			if op == "At" {
				lane.At(data, n)
			} else {
				lane.EachWith(add, data, n)
			}
		})
		if err == nil || !strings.HasPrefix(err.Error(), "lane_test.go:") ||
			!strings.Contains(err.Error(), op+` in view/probe: texture "view/ids"`) ||
			strings.Contains(err.Error(), "After") || strings.Contains(err.Error(), "Require") {
			t.Errorf("%s cannot read a whole texture by waiting: %v", op, err)
		}
	}
}

func TestPendingIndexProjection(t *testing.T) {
	add := func(a, b uint32) uint32 { return a + b }
	g, err := program.Link(func(v lane.Event) {
		ids := lane.Texture(v, "ids")
		mask := lane.Texture(v, "mask")
		press := v.Child("press")
		index := lane.GPUInput[uint32](press, "index")
		scan := lane.Scan(mask)
		point := lane.EachWith(add, lane.Zip(add, ids, mask), lane.Len(scan))
		mixed := lane.Zip(add, point, lane.EachIndex(add, scan))
		packed := lane.Compact(lane.CPUInput[[]uint32](v, "data"), mask)

		// Only the collective needs the entire mask. The same texture
		// can still supply a single word and a count to the point.
		rejectDeclaration(t, "Use After", func() { lane.At(point, index) })
		for _, field := range []lane.Value[[]uint32]{scan, mixed, packed} {
			rejectDeclaration(t, `At in view/press: texture "view/mask"`, func() { lane.At(field, index) })
		}
		lane.Now(press, "count", lane.Len(point))
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Events[1].Nodes) != 1 {
		t.Fatal("rejected selections added nodes to the child", g.Events[1].Nodes)
	}
}

func TestPendingParameter(t *testing.T) {
	add := func(a, b uint32) uint32 { return a + b }
	for _, tc := range []struct{ kind, want string }{
		{"local", "Use After"},
		{"ancestor", "call Require on view/probe"},
		{"bound", "ready handle returned by Require or After for view/press"},
	} {
		_, err := program.Link(func(v lane.Event) {
			ids := lane.Texture(v, "ids")
			// This count has no linked extent list until Build returns.
			size := lane.Len(lane.Zip(add, ids, lane.Texture(v, "depth")))
			i := lane.CPUInput[uint32](v, "i")
			n := lane.Map2(add, lane.At(ids, i), size)
			switch tc.kind {
			case "ancestor":
				lane.Require(v.Child("other"), ids)
				v = v.Child("probe")
			case "bound":
				press, _ := lane.After(v, "press", n)
				v = press.Child("probe")
			}
			lane.EachWith(add, lane.CPUInput[[]uint32](v, "data"), n)
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.kind, tc.want, err)
		}
	}
}

func TestRequirementIdentity(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[bool](v, "flag")
		a, ready := lane.After(v, "a", x)
		lane.Now(a, "one", ready)
		lane.Now(a, "two", lane.Require(a, x))
		b := v.Child("b")
		lane.Now(b, "three", lane.Require(b, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 3 || len(g.Events[1].Gates) != 1 || len(g.Events[2].Gates) != 1 ||
		g.Uses[0].Node != g.Uses[1].Node || g.Uses[0].Node == g.Uses[2].Node ||
		!g.Nodes[0].Pending || g.Nodes[1].Pending || g.Nodes[2].Pending {
		t.Fatal(g.Events, g.Uses)
	}
}

func TestRequirementOrder(t *testing.T) {
	const count = 32
	g, err := program.Link(func(v lane.Event) {
		var words [count]lane.Value[uint32]
		for i := range words {
			words[i] = lane.GPUInput[uint32](v, strconv.Itoa(i))
		}
		a, _ := lane.After(v, "first", words[0])
		b := v.Child("second")
		for i := range words {
			lane.Require(a, words[i])
			lane.Require(b, words[count-1-i])
		}
		for i := range words {
			name := strconv.Itoa(i)
			lane.Now(a, name, lane.Require(a, words[count-1-i]))
			lane.Now(b, name, lane.Require(b, words[i]))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, child := range g.Events[1:] {
		if len(child.Gates) != count {
			t.Fatalf("%s has %d requirements, want %d", child.Name, len(child.Gates), count)
		}
		for i, gate := range child.Gates {
			source := i
			if id == 1 {
				source = count - 1 - i
			}
			n := g.Nodes[gate]
			if n.From != source || n.Event != id+1 || g.Uses[child.Ports[count-1-i]].Node != gate {
				t.Fatalf("%s lost the binding for source %d at position %d", child.Name, source, i)
			}
		}
	}
}

func TestIndependentBuilds(t *testing.T) {
	_, err := program.Link(func(a lane.Event) {
		x := lane.CPUInput[bool](a, "x")
		lane.Now(a, "out", x)
		_, other := program.Link(func(b lane.Event) {
			lane.Map2(func(x, y bool) bool { return x && y }, x, lane.CPUInput[bool](b, "y"))
		})
		if other == nil || !strings.Contains(other.Error(), "different builds") {
			t.Fatal(other)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBuilderPanic(t *testing.T) {
	defer func() {
		if recover() != "builder" {
			t.Error("lost builder panic")
		}
	}()
	_, _ = program.Link(func(lane.Event) { panic("builder") })
}
