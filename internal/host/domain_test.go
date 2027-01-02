// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package host_test

import (
	"errors"
	"runtime"
	"slices"
	"testing"

	"code.hybscloud.com/iox"
	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/program"
)

func TestFieldLength(t *testing.T) {
	// The size does not depend on either kernel or the GPU payload.
	g, err := program.Link(func(v lane.Event) {
		unreachable := func(a, b uint32) uint32 { panic("evaluated field data for its length") }
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.Zip(unreachable, x, lane.EachIndex(unreachable, y))
		// The device uses Rank for the mask. Compact and Gather still
		// inherit the pair's length. Only the inner Zip can fail.
		pair := lane.Zip(unreachable, z, z)
		packed := lane.Compact(pair, pair)
		lane.Now(v, "count", lane.Len(lane.Gather(packed, pair)))
		lane.Len(lane.GPUInput[[]uint32](v, "unused"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 1, 65539} {
		words := make([]uint32, n)
		v, err := host.Start(&g, map[string]any{"x": words, "y": words})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, v, "count", uint32(n), nil)
	}
	if _, err := host.Start(&g, map[string]any{"x": []uint32{}, "y": []uint32{1}}); err == nil || err.Error() != "Zip requires equal lengths" {
		t.Fatal(err)
	}
}

func TestBoundLength(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		a := lane.GPUInput[[]uint32](v, "a")
		b := lane.CPUInput[[]uint32](v, "b")
		c, ready := lane.After(v, "child", a)
		local := lane.CPUInput[[]uint32](c, "local")
		unreachable := func(x, y uint32) uint32 { panic("evaluated data for shape") }
		pair := lane.Zip(unreachable, ready, b)
		count := lane.Len(lane.Zip(unreachable, pair, local))
		lane.Now(c, "count", count)
		lane.Now(c, "word", lane.At(ready, lane.Map(func(n uint32) uint32 { return n - 1 }, count)))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"a": []uint32{2, 8}, "b": []uint32{1, 3}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Child("child", nil); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	v.Publish(nil)
	if _, err := v.Child("child", map[string]any{"local": []uint32{1}}); err == nil {
		t.Fatal("missed third length")
	}
	child, err := v.Child("child", map[string]any{"local": []uint32{5, 7}})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, child, "count", uint32(2), nil)
	expect(t, child, "word", uint32(8), nil)
}

func TestChildFieldDemand(t *testing.T) {
	add := func(x, y uint32) uint32 { return x + y }
	calls := 0
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		pair := lane.EachIndex(func(i, x uint32) uint32 {
			calls++
			return i + x
		}, lane.Zip(add, x, y))
		lane.Now(v, "size", lane.Len(x))
		lane.Later(v, "input", x)
		lane.Now(v.Child("other"), "size", lane.Len(y))
		c := v.Child("choose")
		z := lane.CPUInput[[]uint32](c, "z")
		// The preview has a valid domain even when the sum rejects z.
		lane.Now(c, "preview", lane.EachWith(add, pair, lane.Len(z)))
		lane.Now(c, "sum", lane.Zip(add, z, pair))
	})
	if err != nil {
		t.Fatal(err)
	}
	open := func(y ...uint32) *host.Occurrence {
		t.Helper()
		v, err := host.Start(&g, map[string]any{"x": []uint32{1, 2}, "y": y})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, v, "size", uint32(2), nil)
		// A child can still pull the pair after the caller edits this result.
		overwriteField(t, v, "input", 1, 2)
		return v
	}
	bad := open(3)
	// Retrying must see the same invalid pair in the parent.
	for range 2 {
		if c, err := bad.Child("choose", map[string]any{"z": []uint32{4, 5}}); c != nil || err == nil || err.Error() != "Zip requires equal lengths" {
			t.Fatal("expected the child to reject the parent pair", c, err)
		}
	}
	other, err := bad.Child("other", nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, other, "size", uint32(1), nil)

	// Only the first child with a valid domain needs the parent's words.
	v := open(3, 4)
	if calls != 0 {
		t.Fatal("evaluated an unconsumed field")
	}
	if _, err := v.Child("choose", map[string]any{"z": []uint32{5}}); err == nil {
		t.Fatal("accepted a mismatched child field")
	}
	if calls != 0 {
		t.Fatal("evaluated the parent for a rejected child", calls)
	}
	for _, z := range []uint32{5, 8} {
		c, err := v.Child("choose", map[string]any{"z": []uint32{z, z}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Result("sum")
		if err != nil || !slices.Equal(got.([]uint32), []uint32{4 + z, 7 + z}) {
			t.Fatal(got, err)
		}
		got.([]uint32)[0] = 0
		preview, err := c.Result("preview")
		if err != nil || !slices.Equal(preview.([]uint32), []uint32{6, 9}) {
			t.Fatal(preview, err)
		}
	}
	if calls != 2 {
		t.Fatal("evaluations of the parent field", calls)
	}
}

func TestDeferredFieldDepth(t *testing.T) {
	const steps = 128
	var calls, frames int
	g, err := program.Link(func(v lane.Event) {
		add := func(x, y uint32) uint32 { return x + y }
		x := lane.CPUInput[[]uint32](v, "x")
		field := lane.Each(func(x uint32) uint32 {
			calls++
			var pcs [steps]uintptr
			frames = runtime.Callers(0, pcs[:])
			return x
		}, x)
		for range steps {
			field = lane.Zip(add, x, field)
		}
		c := v.Child("read")
		field = lane.Zip(add, field, lane.CPUInput[[]uint32](c, "y"))
		for range steps {
			field = lane.Scan(field)
		}
		lane.Now(c, "out", field)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	// A rejected child can check the parent's domain without pulling words.
	if _, err := v.Child("read", map[string]any{"y": []uint32{1}}); err == nil || err.Error() != "Zip requires equal lengths" || calls != 0 {
		t.Fatal(err, calls)
	}
	for _, y := range []uint32{3, 5} {
		c, err := v.Child("read", map[string]any{"y": []uint32{y, 0}})
		if err != nil {
			t.Fatal(err)
		}
		first := steps + 1 + y
		overwriteField(t, c, "out", first, 2*(steps+1)+steps*first)
	}
	if calls != 2 || frames == steps {
		t.Fatalf("parent kernel ran %d times with %d frames", calls, frames)
	}
}

func TestDeferredFieldLastUse(t *testing.T) {
	for _, scan := range []bool{false, true} {
		g, err := program.Link(func(root lane.Event) {
			v := root.Child("view")
			x := lane.CPUInput[[]uint32](v, "x")
			if scan {
				x = lane.Scan(x)
			}
			add := func(x, y uint32) uint32 { return x + y }
			mapped := lane.Each(func(x uint32) uint32 { return x + 1 }, x)
			// Zip reads both arguments before overwriting the mapped word.
			words := lane.Zip(add, mapped, mapped)
			sum := lane.Reduce(add, words)
			lane.Now(v, "pick", lane.At(lane.CPUInput[[]uint32](v, "table"), sum))
			c := v.Child("read")
			lane.Now(c, "size", lane.Len(lane.Require(c, x)))
			lane.Store(c, "out", words)
		})
		if err != nil {
			t.Fatal(err)
		}
		root, err := host.Start(&g, nil)
		if err != nil {
			t.Fatal(err)
		}
		table := []uint32{6: 7, 8: 8}
		args := map[string]any{"x": []uint32{1, 0}, "table": table}
		var v *host.Occurrence
		allocs := testing.AllocsPerRun(10, func() {
			v, err = root.Child("view", args)
			if err != nil {
				t.Fatal(err)
			}
		})
		// Occurrence, slots, ports and one boxed array. The index pulled
		// the words, so the length gate needs no additional snapshot.
		if allocs > 5 {
			t.Errorf("scan=%t allocated %.0f times, want at most 5", scan, allocs)
		}
		second := uint32(2)
		if scan {
			second = 4
		}
		expect(t, v, "pick", table[4+second], nil)
		for range 2 {
			c, err := v.Child("read", nil)
			if err != nil {
				t.Fatal(err)
			}
			expect(t, c, "size", uint32(2), nil)
			c.Publish(nil)
			overwriteField(t, c, "out", 4, second)
		}
	}
}

func TestDeferredFieldOwners(t *testing.T) {
	calls := 0
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		step := v.Child("step")
		delta := lane.CPUInput[uint32](step, "delta")
		words := lane.EachWith(func(x, d uint32) uint32 {
			calls++
			return x + d
		}, x, delta)
		lane.Store(step.Child("sums"), "out", lane.Scan(words))
		lane.Store(step.Child("words"), "out", words)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{3, 7}})
	if err != nil {
		t.Fatal(err)
	}
	// The scan cannot release the sibling's words. Each step needs x again.
	for _, d := range []uint32{1, 4} {
		step, err := v.Child("step", map[string]any{"delta": d})
		if err != nil {
			t.Fatal(err)
		}
		read := func(name string) *host.Occurrence {
			t.Helper()
			child, err := step.Child(name, nil)
			if err != nil {
				t.Fatal(err)
			}
			child.Publish(nil)
			return child
		}
		overwriteField(t, read("sums"), "out", 3+d, 10+2*d)
		overwriteField(t, read("words"), "out", 3+d, 7+d)
	}
	if calls != 4 {
		t.Fatalf("computed %d words, want 4", calls)
	}
}

func TestRetainedScan(t *testing.T) {
	calls := 0
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("parent")
		x := lane.CPUInput[[]uint32](p, "x")
		lane.Now(p, "raw", x)
		f := lane.Each(func(x uint32) uint32 {
			calls++
			return x + 1
		}, lane.Scan(x))
		add := func(a, b uint32) uint32 { return a + b }
		c := p.Child("read")
		z := lane.CPUInput[[]uint32](c, "z")
		lane.Now(c, "sum", lane.Zip(add, lane.Zip(add, f, f), z))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"x": []uint32{1, 2}}
	var p *host.Occurrence
	allocs := testing.AllocsPerRun(10, func() {
		p, err = v.Child("parent", args)
		if err != nil {
			t.Fatal(err)
		}
		overwriteField(t, p, "raw", 1, 2)
	})
	// Occurrence, values, ports and two boxed arrays (input and scan).
	if allocs > 7 {
		t.Errorf("parent allocated %.0f times", allocs)
	}
	// The shared expression can cache its length before computing any words.
	if _, err := p.Child("read", map[string]any{"z": []uint32{5}}); err == nil || err.Error() != "Zip requires equal lengths" || calls != 0 {
		t.Fatal(err, calls)
	}
	for range 2 {
		c, err := p.Child("read", map[string]any{"z": []uint32{5, 7}})
		if err != nil {
			t.Fatal(err)
		}
		overwriteField(t, c, "sum", 9, 15)
	}
	if calls != 2 {
		t.Fatal("evaluations of the shared field", calls)
	}
}

func TestChildLengthAfterDelivery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("parent")
		x := lane.CPUInput[[]uint32](p, "x")
		lane.Now(p, "raw", x)
		c := p.Child("read")
		y := lane.CPUInput[[]uint32](c, "y")
		pair := lane.Zip(func(a, b uint32) uint32 { return a + b }, x, y)
		lane.Now(c, "size", lane.Len(pair))
		lane.Now(c, "required", lane.Len(lane.Require(c, x)))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	x := make([]uint32, 513)
	x[0] = 7
	args := map[string]any{"x": x}
	var p *host.Occurrence
	allocs := testing.AllocsPerRun(10, func() {
		p, err = v.Child("parent", args)
		if err != nil {
			t.Fatal(err)
		}
	})
	// One occurrence, values, ports and one boxed snapshot.
	if allocs > 5 {
		t.Errorf("parent allocated %.0f times", allocs)
	}
	overwriteField(t, p, "raw", x...)
	if x[0] != 7 {
		t.Fatal("result aliases the input")
	}
	for range 2 {
		if _, err := p.Child("read", map[string]any{"y": x[:1]}); err == nil || err.Error() != "Zip requires equal lengths" {
			t.Fatal(err)
		}
		c, err := p.Child("read", map[string]any{"y": x})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, c, "size", uint32(len(x)), nil)
		expect(t, c, "required", uint32(len(x)), nil)
	}
}

func TestLocalFieldBeforeChild(t *testing.T) {
	inc := func(x uint32) uint32 { return x + 1 }
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("parent")
		x := lane.CPUInput[[]uint32](p, "x")
		lane.Now(p, "word", lane.At(x, lane.CPUInput[uint32](p, "i")))

		// Declare one gate before its field's local consumer and one after.
		a := lane.Each(inc, x)
		c, first := lane.After(p, "read", a)
		b := lane.Each(inc, a)
		lane.Now(p, "out", lane.Each(inc, b))
		second := lane.Require(c, b)
		lane.Require(c, x)
		lane.Now(c, "first", lane.Len(first))
		lane.Now(c, "second", lane.Len(second))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	words := []uint32{3, 7}
	args := map[string]any{"x": words, "i": uint32(1)}
	var p *host.Occurrence
	allocs := testing.AllocsPerRun(10, func() {
		p, err = v.Child("parent", args)
		if err != nil {
			t.Fatal(err)
		}
	})
	// One occurrence, slots, ports and one boxed array for all three maps.
	if allocs > 5 {
		t.Errorf("parent allocated %.0f times", allocs)
	}
	expect(t, p, "word", uint32(7), nil)
	overwriteField(t, p, "out", 6, 10)
	if words[0] != 3 || words[1] != 7 {
		t.Fatal("modified borrowed words", words)
	}
	c, err := p.Child("read", nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, c, "first", uint32(2), nil)
	expect(t, c, "second", uint32(2), nil)
}

func TestRequiredFieldLength(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("parent")
		x := lane.GPUInput[[]uint32](p, "x")
		c, ready := lane.After(p, "read", x)
		d, again := lane.After(c, "detail", ready)
		lane.Now(d, "size", lane.Len(again))
		lane.Require(p.Child("unused"), x)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Child("parent", map[string]any{"x": []uint32(nil)}); err == nil || err.Error() != "field result requires a nonempty field" {
		t.Fatal(err)
	}
	args := map[string]any{"x": make([]uint32, 513)}
	var p *host.Occurrence
	allocs := testing.AllocsPerRun(10, func() {
		p, err = v.Child("parent", args)
		if err != nil {
			t.Fatal(err)
		}
	})
	// The occurrence and its slots suffice. No child reads the words.
	if allocs > 2 {
		t.Errorf("required field allocated %.0f times", allocs)
	}
	check := func(want error) {
		t.Helper()
		for _, name := range []string{"read", "unused"} {
			if _, err := p.Child(name, nil); err != want {
				t.Fatalf("%s: got %v, want %v", name, err, want)
			}
		}
	}
	check(iox.ErrWouldBlock)
	failed := errors.New("publication failed")
	p.Publish(failed)
	check(failed)
	p, err = v.Child("parent", args)
	if err != nil {
		t.Fatal(err)
	}
	p.Publish(nil)
	check(nil)
	for range 2 {
		c, err := p.Child("read", nil)
		if err != nil {
			t.Fatal(err)
		}
		d, err := c.Child("detail", nil)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, d, "size", uint32(513), nil)
	}
}

func TestChildLengthsAcrossRevisions(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		old := lane.CPUInput[[]uint32](v, "old")
		next := lane.CPUInput[[]uint32](v, "next")
		lane.Carry("commit", old, next)
		lane.Later(v, "copy", next)
		c := v.Child("read")
		z := lane.CPUInput[uint32](c, "z")
		add := func(a, b uint32) uint32 { return a + b }
		lane.Now(c, "before", lane.Len(lane.EachWith(add, old, z)))
		lane.Now(c, "after", lane.Len(lane.EachWith(add, next, z)))
	})
	if err != nil {
		t.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"old": []uint32(nil)})
	if err != nil {
		t.Fatal(err)
	}
	first, err := world.Advance(0, map[string]any{"next": []uint32{7}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	overwriteField(t, first, "copy", 7)
	second, err := world.Advance(1, map[string]any{"next": []uint32{8, 9}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Cancel("copy") {
		t.Fatal("expected cancellation after commit")
	}
	for i, v := range []*host.Occurrence{first, second} {
		c, err := v.Child("read", map[string]any{"z": uint32(1)})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, c, "before", uint32(i), nil)
		expect(t, c, "after", uint32(i+1), nil)
	}
}

func TestProjectedScanDomain(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.Scan(lane.CPUInput[[]uint32](v, "x"))
		c := v.Child("read")
		y := lane.CPUInput[[]uint32](c, "y")
		i := lane.CPUInput[uint32](c, "i")
		sum := lane.Zip(func(a, b uint32) uint32 { return a + b }, x, y)
		lane.Now(c, "word", lane.At(sum, i))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	// Both words exist, but the projected Zip still checks the full domain.
	args := map[string]any{"y": []uint32{5}, "i": uint32(0)}
	if _, err := v.Child("read", args); err == nil || err.Error() != "Zip requires equal lengths" {
		t.Fatal(err)
	}
	args["y"], args["i"] = []uint32{5, 7}, uint32(1)
	c, err := v.Child("read", args)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, c, "word", uint32(10), nil)
}

func TestAdmissionIndex(t *testing.T) {
	calls := 0
	add := func(a, b uint32) uint32 { return a + b }
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		parent := lane.Each(func(x uint32) uint32 {
			calls++
			return x + 1
		}, x)
		c := v.Child("read")
		bias := lane.CPUInput[uint32](c, "bias")
		words := lane.EachWith(add, parent, bias)
		lane.Now(c, "total", lane.Reduce(add, lane.Scan(words)))
		lane.Now(c, "first", lane.At(words, bias))
		y := lane.CPUInput[[]uint32](c, "y")
		lane.Now(c, "size", lane.Len(lane.Zip(add, x, y)))

		// A ready index can itself depend on a selection and a field parameter.
		p := v.Child("pick")
		scale := lane.OnCPU(func(x uint32) uint32 { return x + 1 }, lane.CPUInput[uint32](p, "offset"))
		idx := lane.Reduce(add, lane.EachWith(add, parent, scale))
		i := lane.At(lane.CPUInput[[]uint32](p, "indices"), idx)
		lane.Later(p, "word", lane.At(lane.GPUInput[[]uint32](p, "data"), i))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{0, 1}})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"bias": uint32(0), "y": []uint32{1}}
	if _, err := v.Child("read", args); err == nil || err.Error() != "Zip requires equal lengths" || calls != 0 {
		t.Fatal(err, calls)
	}
	args["y"] = []uint32{1, 2}
	c, err := v.Child("read", args)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, c, "total", uint32(4), nil)
	expect(t, c, "first", uint32(1), nil)
	pick := map[string]any{"offset": uint32(0), "indices": []uint32{0, 0, 0, 0, 0, 1}, "data": []uint32{7}}
	if _, err := v.Child("pick", pick); err == nil || err.Error() != "word index 1 out of range for view/pick/data (length 1)" {
		t.Fatal(err)
	}
	pick["data"] = []uint32{7, 9}
	p, err := v.Child("pick", pick)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, p, "word", nil, iox.ErrWouldBlock)
	p.Publish(nil)
	expect(t, p, "word", uint32(9), nil)
}

func TestIndexOnDemand(t *testing.T) {
	var params, reductions int
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		p := v.Child("pick")
		bias := lane.OnCPU(func(x uint32) uint32 {
			params++
			return x - 1
		}, lane.CPUInput[uint32](p, "offset"))
		weights := lane.EachWith(func(x, b uint32) uint32 { return x + b }, x, bias)
		index := lane.Reduce(func(x, y uint32) uint32 {
			reductions++
			return x + y
		}, lane.Scan(weights))
		data := lane.CPUInput[[]uint32](p, "data")
		lane.Now(p, "first", lane.At(data, lane.CPUInput[uint32](p, "i")))
		lane.Now(p, "second", lane.At(data, index))
		lane.Now(p, "index", index)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{0, 1}})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"offset": uint32(1), "data": []uint32{7, 9}, "i": uint32(2)}
	if _, err := v.Child("pick", args); err == nil || err.Error() != "word index 2 out of range for view/pick/data (length 2)" {
		t.Fatal(err)
	}
	if params != 0 || reductions != 0 {
		t.Fatal("computed a later index on rejection", params, reductions)
	}
	args["i"] = uint32(0)
	p, err := v.Child("pick", args)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, p, "first", uint32(7), nil)
	expect(t, p, "second", uint32(9), nil)
	expect(t, p, "index", uint32(1), nil)
	if params != 1 || reductions != 1 {
		t.Fatal("expected one computation shared by the selection and result", params, reductions)
	}
}

func TestIndexDepth(t *testing.T) {
	const steps = 128
	var frames int
	g, err := program.Link(func(v lane.Event) {
		one := lane.CPUInput[uint32](v, "one")
		zero := lane.CPUInput[[]uint32](v, "zero")
		index := lane.OnCPU(func(x uint32) uint32 {
			// The first kernel must run without a call frame per consumer.
			var pcs [steps]uintptr
			frames = runtime.Callers(0, pcs[:])
			return x - 1
		}, one)
		lane.Now(v, "start", index)
		add := func(x, y uint32) uint32 { return x + y }
		var field lane.Value[[]uint32]
		for range steps {
			index = lane.OnCPU2(add, one, index)
			field = lane.EachWith(add, zero, index)
			index = lane.Reduce(add, field)
		}
		data := lane.CPUInput[[]uint32](v, "data")
		lane.Now(v, "word", lane.At(data, index))
		lane.Now(v, "first", field)
		lane.Later(v, "second", field)
	})
	if err != nil {
		t.Fatal(err)
	}
	data := make([]uint32, steps+1)
	data[steps] = 9
	v, err := host.Start(&g, map[string]any{"one": uint32(1), "zero": []uint32{0}, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, v, "start", uint32(0), nil)
	expect(t, v, "word", uint32(9), nil)
	// The final field also has two independent readers after the check.
	overwriteField(t, v, "first", steps)
	overwriteField(t, v, "second", steps)
	if frames == steps {
		t.Fatal("index evaluation grew the call stack with the dependency chain")
	}
}

func TestRejectedSnapshot(t *testing.T) {
	inputs := map[string]any{"x": []uint32{1, 2}, "y": []uint32{3}}
	for _, gpu := range []bool{false, true} {
		allocs := func(publish bool) float64 {
			t.Helper()
			g, err := program.Link(func(v lane.Event) {
				var x lane.Value[[]uint32]
				if gpu {
					x = lane.GPUInput[[]uint32](v, "x")
				} else {
					x = lane.CPUInput[[]uint32](v, "x")
				}
				if publish {
					lane.Later(v, "copy", x)
				}
				y := lane.CPUInput[[]uint32](v, "y")
				lane.Later(v, "sum", lane.Zip(func(a, b uint32) uint32 { return a + b }, x, y))
			})
			if err != nil {
				t.Fatal(err)
			}
			return testing.AllocsPerRun(10, func() {
				if v, err := host.Start(&g, inputs); v != nil || err == nil || err.Error() != "Zip requires equal lengths" {
					t.Fatal(v, err)
				}
			})
		}
		if with, without := allocs(true), allocs(false); with > without {
			t.Errorf("gpu=%t: rejected copy allocated %.0f extra objects", gpu, with-without)
		}
	}
}

func TestPendingFieldAdmission(t *testing.T) {
	calls := 0
	add := func(a, b uint32) uint32 { return a + b }
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		parent := lane.Each(func(x uint32) uint32 {
			calls++
			return x + 1
		}, x)
		c := v.Child("read")
		i := lane.CPUInput[uint32](c, "i")
		field := lane.EachWith(add, parent, i)
		lane.Store(c, "copy", parent)
		lane.Later(c, "field", field)
		lane.Later(c, "sum", lane.Reduce(add, field))
		lane.Later(c, "word", lane.At(parent, i))
		y := lane.CPUInput[[]uint32](c, "y")
		lane.Store(c, "out", lane.Zip(add, parent, y))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{3, 7}})
	if err != nil {
		t.Fatal(err)
	}
	read := func(y ...uint32) (*host.Occurrence, error) {
		return v.Child("read", map[string]any{"i": uint32(1), "y": y})
	}
	if c, err := read(5); c != nil || err == nil || err.Error() != "Zip requires equal lengths" || calls != 0 {
		t.Fatalf("rejected child: %v, %d kernel calls", err, calls)
	}
	for i := range 2 {
		c, err := read(5, 6)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, c, "sum", nil, iox.ErrWouldBlock)
		c.Publish(nil)
		expect(t, c, "sum", uint32(14), nil)
		expect(t, c, "word", uint32(8), nil)
		for name, want := range map[string][]uint32{"copy": {4, 8}, "field": {5, 9}, "out": {9, 14}} {
			got, err := c.Result(name)
			if err != nil || !slices.Equal(got.([]uint32), want) {
				t.Fatal(name, got, err)
			}
			got.([]uint32)[0] = 0
		}
		// One whole parent field and one projected word per child.
		if calls != 2+(i+1) {
			t.Fatal("kernel calls", calls)
		}
	}
}

func TestFieldDomainOrder(t *testing.T) {
	calls := 0
	g, err := program.Link(func(v lane.Event) {
		x := lane.Each(func(x uint32) uint32 {
			calls++
			return x + 1
		}, lane.GPUInput[[]uint32](v, "x"))
		data := lane.Zip(func(a, b uint32) uint32 { return a + b }, x, x)
		c := v.Child("pick")
		address := lane.Scan(lane.GPUInput[[]uint32](c, "steps"))
		lane.Later(c, "picked", lane.Gather(data, address))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{3, 7}})
	if err != nil {
		t.Fatal(err)
	}
	pick := func(steps ...uint32) (*host.Occurrence, error) {
		return v.Child("pick", map[string]any{"steps": steps})
	}
	// Check the inner Scan before comparing the two Gather operands.
	if _, err := pick(); err == nil || err.Error() != "collective requires a nonempty field" || calls != 0 {
		t.Fatal(err, calls)
	}
	if _, err := pick(1); err == nil || err.Error() != "Gather requires equal lengths" || calls != 0 {
		t.Fatal(err, calls)
	}
	c, err := pick(1, ^uint32(0))
	if err != nil {
		t.Fatal(err)
	}
	c.Publish(nil)
	got, err := c.Result("picked")
	if err != nil || !slices.Equal(got.([]uint32), []uint32{16, 8}) || calls != 2 {
		t.Fatal(got, err, calls)
	}
}

func TestWholeFieldConsumers(t *testing.T) {
	add := func(x, y uint32) uint32 { return x + y }
	for _, use := range []string{"result", "gate", "reduction", "store"} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.GPUInput[[]uint32](v, "x")
			y := lane.CPUInput[[]uint32](v, "y")
			pair := lane.Zip(add, x, y)
			c := v.Child("child")
			switch use {
			case "result":
				lane.Later(c, "pair", pair)
			case "gate":
				lane.Require(c, pair)
				lane.Now(c, "size", lane.Len(x))
			case "reduction":
				lane.Later(v, "sum", lane.Reduce(add, pair))
			case "store":
				lane.Store(c, "out", pair)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		// A future port or gate needs a snapshot at the owner. Only
		// the store consumes the expression at the child itself.
		v, err := host.Start(&g, map[string]any{"x": []uint32{1}, "y": []uint32(nil)})
		if use == "store" {
			if err != nil {
				t.Fatal("premature rejection", err)
			}
			_, err = v.Child("child", nil)
		}
		if err == nil || err.Error() != "Zip requires equal lengths" {
			t.Fatalf("%s accepted mismatched fields or gave the wrong error: %v", use, err)
		}
		if use == "result" || use == "gate" {
			_, err := host.Start(&g, map[string]any{"x": []uint32{}, "y": []uint32{}})
			if err == nil || err.Error() != "field result requires a nonempty field" {
				t.Fatalf("%s accepted an empty snapshot or gave the wrong error: %v", use, err)
			}
		}
	}
}

func TestEachIndex(t *testing.T) {
	sub := func(i, x uint32) uint32 { return i - x }
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.EachIndex(sub, x)
		lane.Later(v, "all", y)
		lane.Later(v, "sum", lane.Reduce(func(a, b uint32) uint32 { return a + b }, y))
		i := lane.CPUInput[uint32](v, "i")
		lane.Later(v, "one", lane.At(y, i))
		child, ready := lane.After(v, "ready", y)
		lane.Now(child, "count", lane.Len(ready))
		lane.Now(child, "one", lane.At(lane.EachIndex(sub, ready), i))
	})
	if err != nil {
		t.Fatal(err)
	}
	in := make([]uint32, 129)
	want := make([]uint32, len(in))
	var sum uint32
	for i := range in {
		in[i] = uint32(7*i + 2)
		want[i] = uint32(i) - in[i]
		sum += want[i]
	}
	v, err := host.Start(&g, map[string]any{"x": in, "i": uint32(128)})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, v, "one", nil, iox.ErrWouldBlock)
	if _, err := v.Child("ready", nil); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	v.Publish(nil)
	expect(t, v, "one", want[128], nil)
	expect(t, v, "sum", sum, nil)
	if all, err := v.Result("all"); err != nil || !slices.Equal(all.([]uint32), want) {
		t.Fatal(all, err)
	}
	c, err := v.Child("ready", nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, c, "count", uint32(len(in)), nil)
	expect(t, c, "one", uint32(898), nil)
}

func TestSharedScatter(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		values := lane.GPUInput[[]uint32](v, "values")
		bins := lane.CPUInput[[]uint32](v, "bins")
		maxima := lane.ScatterMax(values, bins)
		lane.Later(v, "preview", maxima)
		lane.Later(v, "result", maxima)
		child, ready := lane.After(v, "inspect", maxima)
		lane.Now(child, "saved", ready)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{
		"values": []uint32{7, 3, 9, 5}, "bins": []uint32{1, 1, 4, 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, v, "preview", nil, iox.ErrWouldBlock)
	v.Publish(nil)
	if !v.Cancel("preview") {
		t.Fatal("publication consumed the preview")
	}
	overwriteField(t, v, "result", 5, 7, 0, 0)
	child, err := v.Child("inspect", nil)
	if err != nil {
		t.Fatal(err)
	}
	overwriteField(t, child, "saved", 5, 7, 0, 0)
	expect(t, v, "preview", nil, host.ErrCanceled)
}

func TestCompactMask(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "ids")
		mask := lane.CPUInput[[]uint32](v, "mask")
		lane.Now(v, "local", lane.Compact(x, mask))
		lane.Later(v, "device", lane.Compact(x, lane.GPUInput[[]uint32](v, "visible")))
	})
	if err != nil {
		t.Fatal(err)
	}
	// Adjacent equal words select separate entries. A selected zero
	// occupies a position even though the unused suffix is also zero.
	mask := []uint32{2, 2, 0, 1, ^uint32(0)}
	v, err := host.Start(&g, map[string]any{
		"ids": []uint32{7, 0, 9, 12, 8}, "mask": mask, "visible": mask,
	})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, v, "device", nil, iox.ErrWouldBlock)
	v.Publish(nil)
	for _, name := range []string{"local", "device"} {
		got, err := v.Result(name)
		if err != nil || !slices.Equal(got.([]uint32), []uint32{7, 0, 12, 8, 0}) {
			t.Fatal(name, got, err)
		}
	}
}

func TestSelectedCollective(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "ids")
		y := lane.CPUInput[[]uint32](v, "mask")
		packed := lane.Compact(x, y)
		lane.Now(v, "n", lane.Len(x))
		pick := v.Child("pick")
		j := lane.CPUInput[uint32](pick, "j")
		lane.Later(pick, "selected", lane.At(packed, j))
		lane.Later(pick, "indexed", lane.At(lane.EachIndex(func(i, x uint32) uint32 { return i + x }, packed), j))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, mask := range [][]uint32{{1}, {1, 0, 7}} {
		v, err := host.Start(&g, map[string]any{"ids": []uint32{7, 8, 9}, "mask": mask})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, v, "n", uint32(3), nil)
		if len(mask) == 3 {
			// A failed selection names the computed field in its owner.
			// The same parent must still accept an in-range probe.
			_, err := v.Child("pick", map[string]any{"j": uint32(3)})
			if err == nil || err.Error() != "word index 3 out of range for Compact v3 in view (length 3)" {
				t.Errorf("unexpected index error: %v", err)
			}
		}
		pick, err := v.Child("pick", map[string]any{"j": uint32(1)})
		if len(mask) != 3 {
			if err == nil || err.Error() != "Compact requires equal lengths" {
				t.Fatal("wrong operand diagnosis", err)
			}
			expect(t, v, "n", uint32(3), nil)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		v.Close()
		expect(t, pick, "selected", nil, iox.ErrWouldBlock)
		pick.Publish(nil)
		expect(t, pick, "selected", uint32(9), nil)
		expect(t, pick, "indexed", uint32(10), nil)
	}
	empty, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		lane.Now(v, "prefix", lane.Scan(x))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(&empty, map[string]any{"x": []uint32{}}); err == nil {
		t.Fatal("accepted empty scan")
	}
}

func TestSelectionDemand(t *testing.T) {
	calls := 0
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		address := lane.CPUInput[[]uint32](v, "address")
		values := lane.Each(func(x uint32) uint32 {
			calls++
			return x + 1
		}, x)
		pick := v.Child("pick")
		index := lane.CPUInput[uint32](pick, "index")
		lane.Later(pick, "word", lane.At(lane.Gather(values, address), index))
	})
	if err != nil {
		t.Fatal(err)
	}
	open := func(address ...uint32) *host.Occurrence {
		t.Helper()
		v, err := host.Start(&g, map[string]any{"x": []uint32{3, 7}, "address": address})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// A bad index must not hide a malformed collective.
	bad := map[string]any{"index": ^uint32(0)}
	if _, err := open(1).Child("pick", bad); err == nil || err.Error() != "Gather requires equal lengths" || calls != 0 {
		t.Fatal(err, calls)
	}
	v := open(1, 0)
	if _, err := v.Child("pick", bad); err == nil || calls != 0 {
		t.Fatalf("invalid selection: %v, %d kernel calls", err, calls)
	}
	for i, want := range []uint32{8, 4} {
		pick, err := v.Child("pick", map[string]any{"index": uint32(i)})
		if err != nil {
			t.Fatal(err)
		}
		pick.Publish(nil)
		expect(t, pick, "word", want, nil)
		if calls != 2 {
			t.Fatal("kernel calls", calls)
		}
	}
}

func TestProjectedSelectionDemand(t *testing.T) {
	calls := 0
	add := func(a, b uint32) uint32 { return a + b }
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		bias := lane.GPUInput[uint32](v, "bias")
		prefix := lane.Scan(lane.Each(func(x uint32) uint32 {
			calls++
			return x + 1
		}, x))
		c := v.Child("pick")
		i := lane.CPUInput[uint32](c, "i")
		// The shared read precedes the other operand of the projected Zip.
		lane.Later(c, "prefix", lane.At(prefix, i))
		y := lane.CPUInput[[]uint32](c, "y")
		word := lane.At(lane.Zip(add, prefix, y), i)
		lane.Later(c, "word", word)
		lane.Store(c, "out", lane.OnCPU2(add, word, bias))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{3, 7}, "bias": uint32(10)})
	if err != nil {
		t.Fatal(err)
	}
	pick := func(i uint32, y ...uint32) (*host.Occurrence, error) {
		return v.Child("pick", map[string]any{"i": i, "y": y})
	}
	for i, want := range []string{"Zip requires equal lengths", "word index 1 out of range for view/pick/y (length 1)"} {
		if _, err := pick(uint32(i), 5); err == nil || err.Error() != want || calls != 0 {
			t.Fatal(err, calls)
		}
	}
	for i, sum := range []uint32{4, 12} {
		c, err := pick(uint32(i), 5, 5)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, c, "word", nil, iox.ErrWouldBlock)
		c.Publish(nil)
		expect(t, c, "prefix", sum, nil)
		expect(t, c, "word", sum+5, nil)
		if i == 0 {
			expect(t, c, "out", nil, iox.ErrWouldBlock)
			v.Publish(nil)
		}
		expect(t, c, "out", sum+15, nil)
		if calls != 2 {
			t.Fatal("kernel calls", calls)
		}
	}
}

func TestTimelineSeed(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		cpu := lane.CPUInput[[]uint32](v, "cpu")
		gpu := lane.GPUInput[[]uint32](v, "gpu")
		next := lane.CPUInput[[]uint32](v, "next")
		lane.Now(v, "count", lane.Len(cpu))
		lane.Carry("history", cpu, next)
		lane.Carry("positions", gpu, next)
	})
	if err != nil {
		t.Fatal(err)
	}
	// The first step overwrites both fields. Only the GPU seed fixes
	// a nonempty extent, even when the step never reads its old words.
	seed := map[string]any{"cpu": []uint32{}}
	for _, empty := range [][]uint32{nil, {}} {
		seed["gpu"] = empty
		world, err := host.NewTimeline(&g, seed)
		if err == nil || err.Error() != "empty GPU state for view/gpu" || world != nil {
			t.Fatalf("empty seed: world = %v, error = %v", world, err)
		}
	}
	seed["gpu"] = []uint32{1}
	world, err := host.NewTimeline(&g, seed)
	if err != nil {
		t.Fatal(err)
	}
	for revision := range uint64(2) {
		v, err := world.Advance(revision, map[string]any{"next": []uint32{7}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, v, "count", uint32(revision), nil)
	}
}

func TestTimelineReadiness(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		lane.Now(v, "early", x)
		lane.Carry("next", x, x)
	})
	if err != nil {
		t.Fatal(err)
	}
	if world, err := host.NewTimeline(&g, map[string]any{"x": uint32(1)}); err == nil || world != nil {
		t.Fatal("accepted an unavailable result at entry")
	}
}

func TestTimelineBindings(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		y := lane.CPUInput[uint32](v, "y")
		positions := lane.GPUInput[[]uint32](v, "positions")
		// Child and root result indices differ in the linked graph.
		c := v.Child("inspect")
		lane.Now(c, "old", x)
		lane.Now(c, "local", lane.CPUInput[uint32](c, "x"))
		lane.Later(v, "before", positions)
		lane.Carry("nextX", x, y)
		lane.Carry("nextY", y, x)
		next := lane.CPUInput[[]uint32](v, "next")
		lane.Carry("moved", positions, next)
		lane.Later(v, "source", next)
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := []uint32{7}
	world, err := host.NewTimeline(&g, map[string]any{"x": uint32(1), "y": uint32(2), "positions": seed})
	if err != nil {
		t.Fatal(err)
	}
	seed[0] = 0
	// The last port fails after both scalars have succeeded.
	args := map[string]any{"x": "shadowed", "next": []uint32{9, 10}}
	const want = "wrong GPU state extent for view/moved (length 2, expected 1)"
	if v, err := world.Advance(0, args, nil); err == nil || err.Error() != want || v != nil || world.Revision() != 0 {
		t.Fatalf("last port: view = %v, error = %v, revision = %d", v, err, world.Revision())
	}
	args["next"] = []uint32{9}
	first, err := world.Advance(0, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, first, "nextX", uint32(2), nil)
	// Neither the receipt nor the last reader of its source owns the state.
	overwriteField(t, first, "moved", 9)
	overwriteField(t, first, "source", 9)
	second, err := world.Advance(1, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, second, "nextX", uint32(1), nil)
	for i, v := range []*host.Occurrence{first, second} {
		before, err := v.Result("before")
		want := []uint32{7, 9}
		if err != nil || !slices.Equal(before.([]uint32), want[i:i+1]) {
			t.Fatal(i, before, err)
		}
		child, err := v.Child("inspect", map[string]any{"x": uint32(33)})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, child, "old", uint32(i+1), nil)
		expect(t, child, "local", uint32(33), nil)
		v.Close()
	}
}

// Keep the field unchanged across revisions. Only the writable result
// needs fresh storage, and editing it must leave the next step intact.
func unchangedField(t testing.TB, words int) func() {
	t.Helper()
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		lane.Carry("next", x, x)
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := make([]uint32, words)
	seed[0] = 7
	world, err := host.NewTimeline(&g, map[string]any{"x": seed})
	if err != nil {
		t.Fatal(err)
	}
	seed[0] = 0
	return func() {
		v, err := world.Advance(world.Revision(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		next, err := v.Result("next")
		if err != nil || next.([]uint32)[0] != 7 {
			t.Fatal(next, err)
		}
		next.([]uint32)[0] = 0
		v.Close()
	}
}

func TestTimelineFieldCopies(t *testing.T) {
	allocs := testing.AllocsPerRun(10, unchangedField(t, 1))
	// The occurrence, values, ports and one writable result (array and slice).
	if allocs > 5 {
		t.Fatalf("carrying one unchanged field allocated %.0f times", allocs)
	}
}

func BenchmarkTimelineField(b *testing.B) {
	advance := unchangedField(b, 65536)
	b.ReportAllocs()
	for b.Loop() {
		advance()
	}
}

func TestTimelineStoreCopies(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		next := lane.CPUInput[[]uint32](v, "next")
		lane.Carry("left", x, next)
		lane.Carry("right", y, next)
		// Admission alone does not provide private words for the stores.
		lane.Require(v.Child("inspect"), next)
	})
	if err != nil {
		t.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"x": []uint32{1}, "y": []uint32{2}})
	if err != nil {
		t.Fatal(err)
	}
	words := []uint32{3}
	args := map[string]any{"next": words}
	allocs := testing.AllocsPerRun(10, func() {
		v, err := world.Advance(world.Revision(), args, nil)
		if err != nil {
			t.Fatal(err)
		}
		overwriteField(t, v, "left", 3)
		overwriteField(t, v, "right", 3)
	})
	// Carried stores need no continuations. The frame owns one shared
	// snapshot and returns two independent copies.
	if allocs > 9 {
		t.Errorf("two stores of the same input allocated %.0f times", allocs)
	}
	words[0] = 0
	state, err := world.Snapshot(world.Revision())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"x", "y"} {
		got := state[name].([]uint32)
		if !slices.Equal(got, []uint32{3}) {
			t.Fatal(name, got)
		}
		clear(got)
	}
}

func TestTimelineSharedField(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		next := lane.GPUInput[[]uint32](v, "next")
		lane.Now(v.Child("inspect"), "previous", x)
		lane.Now(v, "other", y)
		lane.Carry("left", x, next)
		lane.Carry("right", y, next)
		lane.Later(v, "late", next)
		// Even a successor with a single port belongs to the next revision.
		lane.Carry("sum", lane.CPUInput[[]uint32](v, "z"), lane.Scan(next))
	})
	if err != nil {
		t.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"x": []uint32{1}, "y": []uint32{2}, "z": []uint32{0}})
	if err != nil {
		t.Fatal(err)
	}
	words := []uint32{3}
	args := map[string]any{"next": words}
	first, err := world.Advance(0, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	words[0] = 4
	// The last delayed reader runs after both commits have taken their words.
	for _, name := range []string{"left", "right", "sum", "late"} {
		overwriteField(t, first, name, 3)
	}
	state, err := world.Snapshot(1)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"x", "y", "z"} {
		if !slices.Equal(state[key].([]uint32), []uint32{3}) {
			t.Fatal(key, state[key])
		}
	}
	state["x"].([]uint32)[0] = 0
	second, err := world.Advance(1, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Inputs x and y now share one previous successor. A local write to y
	// must leave the child's later read of x intact.
	overwriteField(t, second, "other", 3)
	check := func(v *host.Occurrence, want uint32) {
		t.Helper()
		child, err := v.Child("inspect", nil)
		if err != nil {
			t.Fatal(err)
		}
		overwriteField(t, child, "previous", want)
	}
	for range 2 {
		check(first, 1)
		check(second, 3)
	}
}

func BenchmarkTimeline(b *testing.B) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		y := lane.CPUInput[uint32](v, "y")
		lane.Carry("nextX", x, y)
		lane.Carry("nextY", y, x)
		lane.Now(v, "tick", lane.CPUInput[uint32](v, "time"))
	})
	if err != nil {
		b.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"x": uint32(1), "y": uint32(2)})
	if err != nil {
		b.Fatal(err)
	}
	args := map[string]any{"time": uint32(3)}
	var revision uint64
	b.ReportAllocs()
	for b.Loop() {
		v, err := world.Advance(revision, args, nil)
		if err != nil {
			b.Fatal(err)
		}
		if got, err := v.Result("nextX"); err != nil || got != uint32(2-revision%2) {
			b.Fatal(got, err)
		}
		v.Close()
		revision++
	}
}

func TestFailedFrameAdmission(t *testing.T) {
	var indices, calls int
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		lane.Carry("next", x, lane.Each(func(a uint32) uint32 {
			calls++
			return a + 1
		}, x))
		i := lane.Map(func(position uint32) uint32 {
			indices++
			return position - 1
		}, lane.CPUInput[uint32](v, "position"))
		word := lane.At(lane.GPUInput[[]uint32](v, "words"), i)
		lane.Later(v, "delayed", word)
		lane.Carry("picked", lane.CPUInput[uint32](v, "old"), word)
	})
	if err != nil {
		t.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"x": []uint32{1, 2}, "old": uint32(3)})
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("device failed")
	args := map[string]any{"words": []uint32{9}, "position": uint32(2)}
	const want = "word index 1 out of range for view/words (length 1)"
	if v, err := world.Advance(0, args, failed); v != nil || err == nil || err.Error() != want {
		t.Fatal(v, err)
	}
	// The selector is needed for admission. Neither attempt can publish x.
	args["position"] = uint32(1)
	if v, err := world.Advance(0, args, failed); v != nil || err != failed || indices != 2 || calls != 0 {
		t.Fatalf("frame = %v, error = %v, indices = %d, field calls = %d", v, err, indices, calls)
	}
	state, err := world.Snapshot(0)
	if err != nil || state["old"] != uint32(3) || !slices.Equal(state["x"].([]uint32), []uint32{1, 2}) {
		t.Fatal(state, err)
	}
	v, err := world.Advance(0, args, nil)
	if err != nil || indices != 3 || calls != 2 {
		t.Fatal(err, indices, calls)
	}
	if v.Cancel("picked") || !v.Cancel("delayed") {
		t.Fatal("only the independent delivery should remain cancelable")
	}
	expect(t, v, "picked", uint32(9), nil)
	overwriteField(t, v, "next", 2, 3)
}

func TestIndependentFrameFailure(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		lane.Later(v, "other", lane.GPUInput[uint32](v, "gpu"))
		lane.Carry("next", x, lane.Map(func(a uint32) uint32 { return a + 1 }, x))
	})
	if err != nil {
		t.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"x": uint32(1)})
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("device failed")
	v, err := world.Advance(0, map[string]any{"gpu": uint32(3)}, failed)
	if err != nil || world.Revision() != 1 {
		t.Fatal(err, world.Revision())
	}
	expect(t, v, "next", uint32(2), nil)
	expect(t, v, "other", nil, failed)
}

func TestCarriedExtent(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		y := lane.GPUInput[[]uint32](v, "y")
		lane.Carry("keep", y, y)
		x := lane.GPUInput[[]uint32](v, "x")
		lane.Carry("next", x, lane.CPUInput[[]uint32](v, "replacement"))
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := map[string]any{"y": []uint32{7}}
	if _, err := host.NewTimeline(&g, seed); err == nil || err.Error() != "missing or invalid input view/x (expected []uint32)" {
		t.Fatal("missing initial state", err)
	}
	seed["x"] = []uint32{1, 2}
	world, err := host.NewTimeline(&g, seed)
	if err != nil {
		t.Fatal(err)
	}
	// Both destinations must fit before even the first store can fail.
	// The old x is never read, but its length still constrains next.
	failed := errors.New("device failed")
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "Store view/next requires a nonempty field"},
		{1, "wrong GPU state extent for view/next (length 1, expected 2)"},
		{3, "wrong GPU state extent for view/next (length 3, expected 2)"},
	} {
		v, err := world.Advance(0, map[string]any{"replacement": make([]uint32, tc.n)}, failed)
		if v != nil || err == nil || err.Error() != tc.want || world.Revision() != 0 {
			t.Errorf("length %d: error = %v, revision = %d", tc.n, err, world.Revision())
		}
	}
	inputs := map[string]any{"replacement": []uint32{3, 4}}
	if v, err := world.Advance(0, inputs, failed); v != nil || err != failed || world.Revision() != 0 {
		t.Fatal(err, world.Revision())
	}
	if _, err = world.Advance(0, inputs, nil); err != nil || world.Revision() != 1 {
		t.Fatal(err, world.Revision())
	}
}

func TestCarriedStoreDomain(t *testing.T) {
	calls := 0
	g, err := program.Link(func(v lane.Event) {
		old := lane.GPUInput[[]uint32](v, "old")
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		left := lane.Each(func(a uint32) uint32 {
			calls++
			return a
		}, x)
		lane.Store(v, "copy", left)
		sum := lane.Zip(func(a, b uint32) uint32 { return a + b }, left, y)
		lane.Carry("next", old, lane.Scan(sum))
	})
	if err != nil {
		t.Fatal(err)
	}
	world, err := host.NewTimeline(&g, map[string]any{"old": []uint32{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{"x": []uint32{3}, "y": []uint32{4}}
	if _, err := world.Advance(0, inputs, nil); err == nil || calls != 0 {
		t.Fatalf("wrong extent: %v, %d kernel calls", err, calls)
	}
	// Unequal operands have no common length to compare with the store.
	for _, x := range [][]uint32{{3, 5, 7}, {3, 5}} {
		inputs["x"] = x
		if _, err := world.Advance(0, inputs, nil); err == nil || err.Error() != "Zip requires equal lengths" || calls != 0 {
			t.Fatalf("unequal inputs: %v, %d kernel calls", err, calls)
		}
	}
	inputs["y"] = []uint32{4, 6}
	failed := errors.New("device failed")
	if v, err := world.Advance(0, inputs, failed); v != nil || err != failed || calls != 0 {
		t.Fatalf("failed store: %v, %d kernel calls", err, calls)
	}
	v, err := world.Advance(0, inputs, nil)
	if err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	out, err := v.Result("next")
	if err != nil || !slices.Equal(out.([]uint32), []uint32{7, 18}) {
		t.Fatal(out, err)
	}
	out.([]uint32)[0] = 0
	state, err := world.Snapshot(1)
	if err != nil || !slices.Equal(state["old"].([]uint32), []uint32{7, 18}) {
		t.Fatal(state, err)
	}
}

func TestFieldParameterBinding(t *testing.T) {
	add := func(x, d uint32) uint32 { return x + d }
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		unused := lane.CPUInput[uint32](v, "unused")
		lane.Now(v, "size", lane.Len(lane.EachWith(add, x, unused)))
		step, delta := lane.After(v, "step", lane.GPUInput[uint32](v, "delta"))
		next := lane.EachWith(add, x, delta)
		lane.Later(step, "all", next)
		probe := step.Child("probe")
		i := lane.CPUInput[uint32](probe, "index")
		lane.Later(probe, "one", lane.At(next, i))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []uint32{0, 5, 0xffffffff} {
		v, err := host.Start(&g, map[string]any{"x": []uint32{4, 5, 6}, "delta": delta})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, v, "size", uint32(3), nil)
		if _, err := v.Child("step", nil); err != iox.ErrWouldBlock {
			t.Fatal(err)
		}
		v.Publish(nil)
		child, err := v.Child("step", nil)
		if err != nil {
			t.Fatal(err)
		}
		probe, err := child.Child("probe", map[string]any{"index": uint32(1)})
		if err != nil {
			t.Fatal(err)
		}
		v.Close()
		child.Close()
		probe.Publish(nil)
		expect(t, probe, "one", 5+delta, nil)
		child.Publish(nil)
		if got, err := child.Result("all"); err != nil || !slices.Equal(got.([]uint32), []uint32{4 + delta, 5 + delta, 6 + delta}) {
			t.Fatal(got, err)
		}
	}
}
