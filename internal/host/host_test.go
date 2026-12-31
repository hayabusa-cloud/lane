// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package host_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"code.hybscloud.com/iox"
	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/cmd/lane/testdata/requirements"
	"code.hybscloud.com/lane/examples/dashboard"
	"code.hybscloud.com/lane/examples/picking"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/program"
)

func view(t *testing.T, peak uint32) *host.Occurrence {
	t.Helper()
	g, err := program.Link(dashboard.Build)
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"left": peak, "right": uint32(0)})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func press(t *testing.T, v *host.Occurrence) *host.Occurrence {
	t.Helper()
	p, err := v.Child("press", nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func expect(t *testing.T, v *host.Occurrence, name string, want any, err error) {
	t.Helper()
	got, failure := v.Result(name)
	if got != want || failure != err {
		t.Fatalf("%s got %v, %v, want %v, %v", name, got, failure, want, err)
	}
}

func TestProjectedZipShape(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		z := lane.Zip(func(a, b uint32) uint32 { return a + b }, x, y)
		i := lane.CPUInput[uint32](v, "i")
		lane.Later(v, "sample", lane.At(z, i))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(&g, map[string]any{"x": []uint32{1, 2}, "y": []uint32{9}, "i": uint32(0)}); err == nil || err.Error() != "Zip requires equal lengths" {
		t.Fatalf("projected Zip accepted different extents: %v", err)
	}
}

func TestReference(t *testing.T) {
	for input, expected := range map[uint32]bool{0: false, 20: false, 21: true, 0xffffffff: true} {
		v := view(t, input)
		a := press(t, v)
		expect(t, v, "alert", nil, iox.ErrWouldBlock)
		v.Publish(nil)
		expect(t, v, "alert", expected, nil)
		expect(t, a, "inspect", expected, nil)
		expect(t, press(t, v), "inspect", expected, nil)
		if v.Cancel("alert") {
			t.Fatal("canceled completed request")
		}
	}
}

func TestRequests(t *testing.T) {
	old, newer := view(t, 20), view(t, 21)
	newer.Publish(nil)
	a, b := press(t, old), press(t, old)
	if !old.Cancel("alert") || old.Cancel("alert") || !b.Cancel("inspect") {
		t.Fatal("cancellation")
	}
	old.Close()
	if _, err := old.Child("press", nil); err == nil {
		t.Fatal("admitted after close")
	}
	expect(t, a, "inspect", nil, iox.ErrWouldBlock)
	old.Publish(nil)
	old.Publish(errors.New("stale"))
	expect(t, a, "inspect", false, nil)
	expect(t, b, "inspect", nil, host.ErrCanceled)
	expect(t, old, "alert", nil, host.ErrCanceled)
	expect(t, newer, "alert", true, nil)
	if _, err := old.Result("missing"); err == nil {
		t.Fatal("missing port")
	}
}

func TestDeliveryTurn(t *testing.T) {
	for _, failure := range []error{nil, errors.New("map failed")} {
		v := view(t, 21)
		early := press(t, v)
		expect(t, v, "alert", nil, iox.ErrWouldBlock)
		expect(t, early, "inspect", nil, iox.ErrWouldBlock)
		v.Publish(failure)
		late, live := press(t, v), press(t, v)
		v.Close()
		v.Publish(errors.New("stale"))
		if !early.Cancel("inspect") || !late.Cancel("inspect") {
			t.Fatal("publication consumed a request before its delivery turn")
		}
		expect(t, early, "inspect", nil, host.ErrCanceled)
		expect(t, late, "inspect", nil, host.ErrCanceled)
		var want any = true
		if failure != nil {
			want = nil
		}
		expect(t, live, "inspect", want, failure)
		if live.Cancel("inspect") {
			t.Fatal("canceled after delivery")
		}
		expect(t, live, "inspect", want, failure)
		expect(t, v, "alert", want, failure)
	}
}

func TestPicking(t *testing.T) {
	g, err := program.Link(picking.Build)
	if err != nil {
		t.Fatal(err)
	}
	words := make([]uint32, 514)
	words[513] = 713
	v, err := host.Start(&g, map[string]any{"ids": words})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []any{uint32(2), int(1)} {
		if _, err := v.Child("probe", map[string]any{"x": x, "y": uint32(1)}); err == nil {
			t.Errorf("invalid x %T(%v) accepted", x, x)
		}
	}
	p, err := v.Child("probe", map[string]any{"x": uint32(1), "y": uint32(1)})
	if err != nil {
		t.Fatal(err)
	}
	v.Close()
	words[513] = 813 // the last selection has taken its snapshot
	p.Cancel("preview")
	p.Publish(nil)
	expect(t, p, "preview", nil, host.ErrCanceled)
	child, err := p.Child("confirm", nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, child, "id", uint32(713), nil)
}

func TestPointPublication(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		field := lane.GPUInput[[]uint32](v, "data")
		index := lane.CPUInput[uint32](v, "index")
		lane.Later(v, "raw", lane.At(field, index))
		press := v.Child("press")
		local := lane.CPUInput[[]uint32](press, "delta")
		sum := lane.Zip(func(x, y uint32) uint32 { return x + y }, field, local)
		lane.Later(press, "sample", lane.At(sum, index))
		child, ready := lane.After(press, "check", lane.At(sum, index))
		lane.Now(child, "answer", ready)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"data": []uint32{3, 11}, "index": uint32(1)})
	if err != nil {
		t.Fatal(err)
	}
	open := func(delta uint32) *host.Occurrence {
		p, err := v.Child("press", map[string]any{"delta": []uint32{0, delta}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := open(2), open(7)
	v.Close()
	first.Cancel("sample")
	second.Publish(nil)
	expect(t, second, "sample", uint32(18), nil)
	if _, err := first.Child("check", nil); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	first.Publish(nil)
	expect(t, first, "sample", nil, host.ErrCanceled)
	child, err := first.Child("check", nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, child, "answer", uint32(13), nil)
	expect(t, v, "raw", nil, iox.ErrWouldBlock)
	v.Publish(nil)
	expect(t, v, "raw", uint32(11), nil)
}

func TestIndependentPublications(t *testing.T) {
	add := func(x, y uint32) uint32 { return x + y }
	g, err := program.Link(func(v lane.Event) {
		a := lane.GPUInput[uint32](v, "a")
		p := v.Child("probe")
		b := lane.GPUInput[uint32](p, "b")
		c := lane.CPUInput[uint32](p, "c")
		first := lane.Map2(add, c, a)
		second := lane.Map2(add, first, b)
		// Cover a shared, overlapping pair and independent completions.
		third := lane.OnCPU2(add, second, second)
		lane.Later(p, "sum", third)
	})
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("lost probe")
	for _, failure := range []error{nil, failed} {
		v, err := host.Start(&g, map[string]any{"a": uint32(1)})
		if err != nil {
			t.Fatal(err)
		}
		p, err := v.Child("probe", map[string]any{"b": uint32(2), "c": uint32(3)})
		if err != nil {
			t.Fatal(err)
		}
		p.Publish(failure)
		if failure != nil {
			expect(t, p, "sum", nil, failure)
			continue
		}
		expect(t, p, "sum", nil, iox.ErrWouldBlock)
		v.Publish(nil)
		expect(t, p, "sum", uint32(12), nil)
	}
}

// Compare one deferred sum with three separate gates for all combinations
// of pending, published and failed producers. Publish in reverse order.
func TestPublicationOrder(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("probe")
		q := p.Child("pick")
		a := lane.GPUInput[uint32](v, "a")
		b := lane.GPUInput[uint32](p, "b")
		c := lane.GPUInput[uint32](q, "c")
		add := func(x, y uint32) uint32 { return x + y }
		sum := lane.OnCPU2(add, a, lane.OnCPU2(add, b, c))
		lane.Later(q, "sum", sum)
		lane.Later(q, "preview", sum)
		lane.Require(q.Child("combined"), sum)
		child := q.Child("accept")
		lane.Require(child, a)
		lane.Require(child, b)
		lane.Require(child, c)
	})
	if err != nil {
		t.Fatal(err)
	}
	for code := range 27 {
		v, err := host.Start(&g, map[string]any{"a": uint32(1)})
		if err != nil {
			t.Fatal(err)
		}
		p, err := v.Child("probe", map[string]any{"b": uint32(2)})
		if err != nil {
			t.Fatal(err)
		}
		q, err := p.Child("pick", map[string]any{"c": uint32(4)})
		if err != nil {
			t.Fatal(err)
		}
		v.Close()
		p.Close()
		if !q.Cancel("preview") {
			t.Fatal("lost preview")
		}
		var want error
		for i, owner := range []*host.Occurrence{q, p, v} {
			switch code / [3]int{1, 3, 9}[i] % 3 {
			case 0:
				if want == nil {
					want = iox.ErrWouldBlock
				}
			case 1:
				owner.Publish(nil)
			case 2:
				want = errors.New("failed producer")
				owner.Publish(want)
				owner.Publish(nil)
			}
		}
		// Grouping the same producers into a single sample must preserve
		// the first failure, including when a delivery retries that sample.
		for _, name := range []string{"accept", "combined"} {
			if _, err := q.Child(name, nil); err != want {
				t.Fatalf("case %d: %s got %v, want %v", code, name, err, want)
			}
		}
		expect(t, q, "preview", nil, host.ErrCanceled)
		if want == nil {
			expect(t, q, "sum", uint32(7), nil)
			continue
		}
		expect(t, q, "sum", nil, want)
		if code == 0 {
			if n := testing.AllocsPerRun(1000, func() {
				if _, err := q.Result("sum"); err != iox.ErrWouldBlock {
					t.Fatal(err)
				}
			}); n != 0 {
				t.Fatalf("%v allocations per blocked delivery", n)
			}
		}
		v.Publish(nil)
		p.Publish(nil)
		q.Publish(nil)
		if want == iox.ErrWouldBlock {
			expect(t, q, "sum", uint32(7), nil)
		} else {
			expect(t, q, "sum", nil, want)
			if _, err := q.Child("combined", nil); err != want {
				t.Fatalf("case %d: retry got %v, want %v", code, err, want)
			}
		}
	}
}

// Each attempt observes the remaining producers in dependency order.
// Only the port taking a delivery turn can retain the failure it sees.
func TestPublicationRetry(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("probe")
		q := p.Child("pick")
		a := lane.GPUInput[uint32](v, "a")
		b := lane.GPUInput[uint32](p, "b")
		c := lane.GPUInput[uint32](q, "c")
		add := func(x, y uint32) uint32 { return x + y }
		sum := lane.OnCPU2(add, lane.OnCPU2(add, a, b), c)
		lane.Later(q, "first", sum)
		lane.Later(q, "second", sum)
		lane.Require(q.Child("accept"), sum)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"a": uint32(1)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.Child("probe", map[string]any{"b": uint32(2)})
	if err != nil {
		t.Fatal(err)
	}
	q, err := p.Child("pick", map[string]any{"c": uint32(4)})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want error) {
		t.Helper()
		if _, err := q.Child("accept", nil); err != want {
			t.Fatalf("admission got %v, want %v", err, want)
		}
	}
	v.Publish(nil)
	check(iox.ErrWouldBlock)
	expect(t, q, "first", nil, iox.ErrWouldBlock)
	pick := errors.New("pick failed")
	q.Publish(pick)
	check(pick)
	expect(t, q, "first", nil, pick)
	probe := errors.New("probe failed")
	p.Publish(probe)
	check(probe)
	expect(t, q, "second", nil, probe)
	expect(t, q, "first", nil, pick)
}

func TestPublicationPrefix(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		c := v.Child("combine")
		a := lane.GPUInput[uint32](v, "a")
		b := lane.GPUInput[uint32](c, "b")
		add := func(x, y uint32) uint32 { return x + y }
		sum := lane.OnCPU2(add, a, b)
		lane.Later(c, "parent", lane.OnCPU2(add, a, sum))
		lane.Later(c, "child", lane.OnCPU2(add, b, sum))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"a": uint32(1)})
	if err != nil {
		t.Fatal(err)
	}
	parent, child := errors.New("parent failed"), errors.New("child failed")
	v.Publish(parent)
	inputs := map[string]any{"b": uint32(2)}
	allocs := testing.AllocsPerRun(100, func() {
		c, err := v.Child("combine", inputs)
		if err != nil {
			t.Fatal(err)
		}
		c.Publish(child)
		expect(t, c, "parent", nil, parent)
		expect(t, c, "child", nil, child)
	})
	// The occurrence, values, ports and two reads need five allocations.
	// Only [b, a] needs a new list. [a, b] already belongs to the edge.
	if allocs > 6 {
		t.Fatalf("combining shared producers allocated %.0f times", allocs)
	}
}

func TestInheritedPublications(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		add := func(x, y uint32) uint32 { return x + y }
		a := lane.GPUInput[uint32](v, "x")
		p := v.Child("next")
		b := lane.GPUInput[uint32](p, "x")
		q := p.Child("next")
		c := lane.GPUInput[uint32](q, "x")
		sum := lane.OnCPU2(add, lane.OnCPU2(add, a, b), c)
		lane.Later(q, "sum", sum)
		r := q.Child("next")
		d := lane.GPUInput[uint32](r, "x")
		total := lane.OnCPU2(add, sum, lane.OnCPU2(add, b, d))
		lane.Later(r, "total", total)
		lane.Require(r.Child("accept"), total)
	})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"x": uint32(1)}
	v, err := host.Start(&g, args)
	if err != nil {
		t.Fatal(err)
	}
	next := func(o *host.Occurrence) *host.Occurrence {
		child, err := o.Child("next", args)
		if err != nil {
			t.Fatal(err)
		}
		return child
	}
	p := next(v)
	q := next(p)
	v.Publish(nil)
	q.Publish(nil)
	// Only b remains in [a, b, c]. The child needs one list for [b, d]
	// in addition to the occurrence, values, ports and deferred read.
	allocs := testing.AllocsPerRun(100, func() {
		r := next(q)
		r.Publish(nil)
		expect(t, r, "total", nil, iox.ErrWouldBlock)
	})
	if allocs > 5 {
		t.Fatalf("joining inherited producers allocated %.0f times", allocs)
	}
	r := next(q)
	first, last := errors.New("b failed"), errors.New("d failed")
	r.Publish(last)
	expect(t, r, "total", nil, last)
	expect(t, q, "sum", nil, iox.ErrWouldBlock)
	p.Publish(first)
	expect(t, q, "sum", nil, first)
	if _, err := r.Child("accept", nil); err != first {
		t.Fatalf("admission got %v, want %v", err, first)
	}
	expect(t, r, "total", nil, last)
}

func TestPublicationBranches(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		var x [5]lane.Value[uint32]
		for i := range x {
			if i > 0 {
				v = v.Child("next")
			}
			x[i] = lane.GPUInput[uint32](v, "x")
		}
		add := func(a, b uint32) uint32 { return a + b }
		// Joining [a, b] with [a, c, b] leaves spare capacity in the
		// shared list. Neither branch may append into that storage.
		ab := lane.OnCPU2(add, x[0], x[1])
		acb := lane.OnCPU2(add, x[0], lane.OnCPU2(add, x[2], x[1]))
		sum := lane.OnCPU2(add, ab, acb)
		lane.Later(v, "left", lane.OnCPU2(add, sum, x[3]))
		lane.Later(v, "right", lane.OnCPU2(add, sum, x[4]))
	})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"x": uint32(1)}
	v, err := host.Start(&g, args)
	if err != nil {
		t.Fatal(err)
	}
	var ancestors [4]*host.Occurrence
	for i := range ancestors {
		ancestors[i] = v
		v, err = v.Child("next", args)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range ancestors {
		o.Publish(nil)
	}
	expect(t, v, "left", uint32(6), nil)
	expect(t, v, "right", nil, iox.ErrWouldBlock)
	lost := errors.New("last producer failed")
	v.Publish(lost)
	expect(t, v, "right", nil, lost)
}

func TestMixedOwners(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		p := v.Child("press")
		lane.Later(p, "ancestor", lane.GPUInput[uint32](v, "peak"))
		lane.Later(p, "local", lane.GPUInput[bool](p, "flag"))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"peak": uint32(21)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.Child("press", map[string]any{"flag": false})
	if err != nil {
		t.Fatal(err)
	}
	p.Publish(nil)
	expect(t, p, "local", false, nil)
	expect(t, p, "ancestor", nil, iox.ErrWouldBlock)
	failure := errors.New("lost view")
	v.Publish(failure)
	expect(t, p, "ancestor", nil, failure)
	expect(t, p, "local", false, nil)
}

func TestFailure(t *testing.T) {
	v := view(t, 21)
	failure := errors.New("lost")
	v.Publish(failure)
	expect(t, v, "alert", nil, failure)
	expect(t, press(t, v), "inspect", nil, failure)
}

func TestPublicationSignals(t *testing.T) {
	v := view(t, 21)
	for _, signal := range []error{iox.ErrWouldBlock, iox.ErrMore} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("accepted nonterminal signal %v", signal)
				}
			}()
			v.Publish(fmt.Errorf("device: %w", signal))
		}()
		expect(t, v, "alert", nil, iox.ErrWouldBlock)
	}
	v.Publish(nil)
	expect(t, v, "alert", true, nil)
}

func TestDemand(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "peak")
		lane.GPUInput[bool](v, "unused")
		lane.OnGPU(func(x uint32) uint32 { panic("unused kernel") }, x)
		y := lane.OnGPU(func(x uint32) uint32 { return x + 1 }, x)
		high := lane.OnGPU(func(y uint32) bool { return y > 20 }, y)
		press := v.Child("region").Child("press")
		lane.Later(press, "high", high)
		lane.Later(press, "exact", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(&g, nil); err == nil {
		t.Fatal("accepted missing ancestor input")
	}
	inputs := map[string]any{"peak": uint32(20)}
	v, err := host.Start(&g, inputs)
	if err != nil {
		t.Fatal(err)
	}
	inputs["peak"] = uint32(0)
	region, err := v.Child("region", nil)
	if err != nil {
		t.Fatal(err)
	}
	p := press(t, region)
	expect(t, p, "high", nil, iox.ErrWouldBlock)
	v.Publish(nil)
	expect(t, p, "high", true, nil)
	expect(t, press(t, region), "exact", uint32(21), nil)
}

func TestJointAdmission(t *testing.T) {
	g, err := program.Link(requirements.Build)
	if err != nil {
		t.Fatal(err)
	}
	open := func() (*host.Occurrence, *host.Occurrence) {
		t.Helper()
		v, err := host.Start(&g, map[string]any{
			"ids": []uint32{7, 11}, "start": uint32(0), "labels": []uint32{1, 2},
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := v.Child("probe", map[string]any{"end": uint32(1)})
		if err != nil {
			t.Fatal(err)
		}
		v.Close()
		return v, p
	}
	for _, reverse := range []bool{false, true} {
		v, p := open()
		first, last := v, p
		if reverse {
			first, last = p, v
		}
		first.Publish(nil)
		if !last.Cancel("preview") {
			t.Fatal("lost pending preview")
		}
		// The missing child input must be unobservable before admission.
		allocs := testing.AllocsPerRun(100, func() {
			if c, err := p.Child("confirm", nil); c != nil || err != iox.ErrWouldBlock {
				t.Fatal(c, err)
			}
		})
		if allocs != 0 {
			t.Fatalf("blocked admission allocated %v objects", allocs)
		}
		last.Publish(nil)
		if _, err := p.Child("confirm", nil); err == nil || err == iox.ErrWouldBlock {
			t.Fatal("admission did not validate the input")
		}
		for range 2 {
			c, err := p.Child("confirm", map[string]any{"repeatKey": false})
			if err != nil {
				t.Fatal(err)
			}
			expect(t, c, "start", uint32(7), nil)
			expect(t, c, "end", uint32(11), nil)
			expect(t, c, "repeat", false, nil)
			labels, err := c.Result("labels")
			if err != nil || !slices.Equal(labels.([]uint32), []uint32{1, 2}) {
				t.Fatal(labels, err)
			}
			clear(labels.([]uint32))
		}
	}
	v, p := open()
	failure := errors.New("failed endpoint")
	p.Publish(failure)
	for range 2 {
		if _, err := p.Child("confirm", nil); err != failure {
			t.Fatalf("pending source hid failure: %v", err)
		}
		v.Publish(nil)
	}
}

func TestPendingNow(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		x := lane.GPUInput[bool](e, "flag")
		lane.Now(e.Child("pick\u2029A"), "value\tid", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.Start(&g, map[string]any{"flag": true})
	if err == nil || !strings.Contains(err.Error(), `view/pick\u2029A/value\tid requires a ready value`) {
		t.Fatal("expected a diagnostic for the pending child result", err)
	}
}

func TestInput(t *testing.T) {
	g, err := program.Link(func(e lane.Event) {
		flag := lane.CPUInput[bool](e, "flag")
		lane.Now(e, "value", flag)
		lane.Now(e.Child("inspect"), "flag", flag)
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = "missing or invalid input view/flag (expected bool)"
	for _, invalid := range []any{nil, 2, uint32(1)} {
		if _, err := host.Start(&g, map[string]any{"flag": invalid}); err == nil || err.Error() != want {
			t.Errorf("flag = %v: got %v, want %s", invalid, err, want)
		}
	}
	o, err := host.Start(&g, map[string]any{"flag": true})
	if err != nil {
		t.Fatal(err)
	}
	if o.Cancel("value") {
		t.Fatal("immediate result was still pending")
	}
	for _, name := range []string{"flag", "inspect", "missing"} {
		if _, err := o.Result(name); err == nil {
			t.Fatalf("%q resolved to a result", name)
		}
	}
	for _, name := range []string{"flag", "value", "missing"} {
		if _, err := o.Child(name, nil); err == nil {
			t.Fatalf("%q resolved to a child", name)
		}
	}
	expect(t, o, "value", true, nil)
	child, err := o.Child("inspect", nil)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, child, "flag", true, nil)
}

func TestTextureInput(t *testing.T) {
	for children := range 3 {
		g, err := program.Link(func(v lane.Event) {
			count := lane.Len(lane.Texture(v, "ids"))
			lane.Now(v, "count", count)
			for i := range children {
				lane.Now(v.Child(strconv.Itoa(i)), "count", count)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		v, err := host.Start(&g, map[string]any{"ids": []uint32{3, 7}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.Child("ids", nil); err == nil || err.Error() != `cannot admit child "ids"` {
			t.Fatalf("%d children: texture lookup returned %v", children, err)
		}
		expect(t, v, "count", uint32(2), nil)
		for i := range children {
			child, err := v.Child(strconv.Itoa(i), nil)
			if err != nil {
				t.Fatal(err)
			}
			expect(t, child, "count", uint32(2), nil)
		}
	}
}

func TestChildInput(t *testing.T) {
	const key = "x\tcoord"
	g, err := program.Link(func(v lane.Event) {
		lane.Now(v, "enabled", lane.CPUInput[bool](v, "active"))
		word := v.Child("move\u2029a")
		scale := v.Child(`move\u2029a`)
		lane.Now(word, "value", lane.CPUInput[uint32](word, key))
		lane.Now(scale, "value", lane.CPUInput[float32](scale, key))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"active": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"active", "enabled", "move"} {
		if _, err := v.Child(name, nil); err == nil || err.Error() != fmt.Sprintf("cannot admit child %q", name) {
			t.Fatalf("child %q: %v", name, err)
		}
	}
	for _, tc := range []struct {
		child, want string
		bad, good   any
	}{
		{"move\u2029a", `missing or invalid input view/move\u2029a/x\tcoord (expected uint32)`, nil, uint32(7)},
		{`move\u2029a`, `missing or invalid input view/move\\u2029a/x\tcoord (expected finite float32)`, float32(math.Inf(1)), float32(0.5)},
	} {
		if _, err := v.Child(tc.child, map[string]any{key: tc.bad}); err == nil || err.Error() != tc.want {
			t.Errorf("child %q: got %v, want %s", tc.child, err, tc.want)
		}
		c, err := v.Child(tc.child, map[string]any{key: tc.good})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, c, "value", tc.good, nil)
	}
}

// BenchmarkField includes reference materialization and one scalar result.
// Large words expose accidental conversion to interfaces in the inner loop.
func BenchmarkField(b *testing.B) {
	square := func(x uint32) uint32 { return x*x + 1 }
	add := func(x, y uint32) uint32 { return x + y }
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "words")
		lane.Now(v, "sum", lane.Reduce(add, lane.Zip(add, lane.Each(square, x), x)))
	})
	if err != nil {
		b.Fatal(err)
	}
	for _, size := range []int{65, 65539} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			xs := make([]uint32, size)
			var want uint32
			for i := range xs {
				xs[i] = uint32(i+19) * 0x9e3779b1
				want += square(xs[i]) + xs[i]
			}
			inputs := map[string]any{"words": xs}
			b.ReportAllocs()
			for b.Loop() {
				v, err := host.Start(&g, inputs)
				if err != nil {
					b.Fatal(err)
				}
				if got, err := v.Result("sum"); err != nil || got.(uint32) != want {
					b.Fatal(got, err)
				}
			}
		})
	}
}

// BenchmarkReplay includes admission and delivery for a view and a press
// that share one published value. Link the dashboard outside the loop.
func BenchmarkReplay(b *testing.B) {
	g, err := program.Link(dashboard.Build)
	if err != nil {
		b.Fatal(err)
	}
	inputs := map[string]any{"left": uint32(20), "right": uint32(21)}
	for b.Loop() {
		v, err := host.Start(&g, inputs)
		if err != nil {
			b.Fatal(err)
		}
		p, err := v.Child("press", nil)
		if err != nil {
			b.Fatal(err)
		}
		v.Publish(nil)
		v.Close()
		if got, err := v.Result("alert"); err != nil || got != true {
			b.Fatal(got, err)
		}
		if got, err := p.Result("inspect"); err != nil || got != true {
			b.Fatal(got, err)
		}
	}
}

func overwriteField(t *testing.T, o *host.Occurrence, name string, want ...uint32) {
	t.Helper()
	got, err := o.Result(name)
	if err != nil || !slices.Equal(got.([]uint32), want) {
		t.Fatal(name, got, err)
	}
	clear(got.([]uint32))
}

func TestStoreOwnership(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		lane.Store(v, "raw", x)
		shared := lane.Scan(x)
		lane.Store(v, "first", shared)
		lane.Store(v, "second", shared)
		// One declared use can run repeatedly in different children.
		lane.Store(v.Child("read"), "words", lane.Rank(x))
	})
	if err != nil {
		t.Fatal(err)
	}
	input := []uint32{3, 5}
	v, err := host.Start(&g, map[string]any{"x": input})
	if err != nil {
		t.Fatal(err)
	}
	v.Publish(nil)
	overwriteField(t, v, "raw", 3, 5)
	overwriteField(t, v, "first", 3, 8)
	overwriteField(t, v, "second", 3, 8)
	for range 2 {
		child, err := v.Child("read", nil)
		if err != nil {
			t.Fatal(err)
		}
		child.Publish(nil)
		overwriteField(t, child, "words", 1, 2)
	}
	if !slices.Equal(input, []uint32{3, 5}) {
		t.Fatal("overwrote input", input)
	}
}

func TestLocalFieldDelivery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		c := v.Child("read")
		lane.Now(c, "ready", lane.CPUInput[[]uint32](c, "x"))
		lane.Later(c, "pending", lane.GPUInput[[]uint32](c, "y"))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	words := []uint32{7}
	args := map[string]any{"x": words, "y": words}
	allocs := testing.AllocsPerRun(10, func() {
		c, err := v.Child("read", args)
		if err != nil {
			t.Fatal(err)
		}
		c.Publish(nil)
		overwriteField(t, c, "ready", 7)
		overwriteField(t, c, "pending", 7)
		if words[0] != 7 {
			t.Fatal("overwrote input")
		}
	})
	// Occurrence, values, ports, two boxed snapshots and one continuation.
	if allocs > 8 {
		t.Fatalf("two exclusive deliveries allocated %.0f times", allocs)
	}
}

func TestLocalFieldReaders(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		c := v.Child("read")
		x := lane.CPUInput[[]uint32](c, "x")
		lane.Later(c, "late", x)
		lane.Now(c, "early", x)
		y := lane.GPUInput[[]uint32](c, "y")
		lane.Later(c, "first", y)
		lane.Later(c, "second", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"x": []uint32{7}, "y": []uint32{9}}
	for _, cancel := range []bool{false, true} {
		allocs := testing.AllocsPerRun(10, func() {
			c, err := v.Child("read", args)
			if err != nil {
				t.Fatal(err)
			}
			overwriteField(t, c, "early", 7)
			overwriteField(t, c, "late", 7)
			expect(t, c, "first", nil, iox.ErrWouldBlock)
			if cancel && (!c.Cancel("first") || c.Cancel("first")) {
				t.Fatal("expected one cancellation")
			}
			c.Publish(nil)
			overwriteField(t, c, "second", 9)
			overwriteField(t, c, "second", 0)
			if cancel {
				expect(t, c, "first", nil, host.ErrCanceled)
			} else {
				overwriteField(t, c, "first", 9)
			}
		})
		// Occurrence, values, ports, three continuations and one boxed
		// array per successful delivery, including both input snapshots.
		limit := 14
		if cancel {
			limit -= 2
		}
		if allocs > float64(limit) {
			t.Errorf("cancel=%t allocated %.0f times, want at most %d", cancel, allocs, limit)
		}
	}
}

func TestFieldAfterReduction(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		c := v.Child("read")
		inc := func(x uint32) uint32 { return x + 1 }
		x := lane.CPUInput[[]uint32](c, "x")
		field := lane.Each(inc, lane.Each(inc, x))
		lane.Now(c, "words", field)
		lane.Now(c, "sum", lane.Reduce(func(a, b uint32) uint32 { return a + b }, field))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"x": []uint32{1, 2}}
	allocs := testing.AllocsPerRun(10, func() {
		c, err := v.Child("read", args)
		if err != nil {
			t.Fatal(err)
		}
		overwriteField(t, c, "words", 3, 4)
		expect(t, c, "sum", uint32(7), nil)
	})
	// The reduction has finished before delivery. One boxed array
	// suffices in addition to the occurrence, values and ports.
	if allocs > 5 {
		t.Fatalf("field with a completed reduction allocated %.0f times", allocs)
	}
}

func TestSharedFieldDelivery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		lane.Later(v, "first", x)
		lane.Later(v, "second", x)
		y := lane.CPUInput[[]uint32](v, "y")
		lane.Now(v, "local", y)
		c, ready := lane.After(v, "read", y)
		lane.Now(c, "projected", ready)
		lane.Now(c, "inherited", lane.CPUInput[[]uint32](v, "z"))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"x": []uint32{1}, "y": []uint32{2}, "z": []uint32{3}})
	if err != nil {
		t.Fatal(err)
	}
	v.Publish(nil)
	overwriteField(t, v, "second", 1)
	overwriteField(t, v, "first", 1)
	overwriteField(t, v, "local", 2)
	for range 2 {
		c, err := v.Child("read", nil)
		if err != nil {
			t.Fatal(err)
		}
		overwriteField(t, c, "projected", 2)
		overwriteField(t, c, "inherited", 3)
	}
}

func TestFieldOwnership(t *testing.T) {
	inc := func(x uint32) uint32 { return x + 1 }
	sub := func(x, y uint32) uint32 { return x - y }
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		m := lane.Each(inc, x)
		lane.Now(v, "left", lane.Zip(sub, m, x))
		lane.Now(v, "right", lane.Zip(sub, x, m))
		lane.Now(v, "repeated", lane.Zip(sub, m, m))
		fresh := lane.Each(inc, x)
		lane.Now(v, "reuse", lane.Zip(sub, x, fresh))
		public := lane.Each(inc, x)
		lane.Now(v, "keep", public)
		lane.Now(v, "next", lane.Each(inc, public))
		parent := lane.Each(inc, x)
		child := v.Child("query")
		lane.Now(child, "diff", lane.Zip(sub, parent, lane.CPUInput[[]uint32](child, "y")))
	})
	if err != nil {
		t.Fatal(err)
	}
	x := []uint32{5, 9}
	o, err := host.Start(&g, map[string]any{"x": x})
	if err != nil {
		t.Fatal(err)
	}
	check := func(o *host.Occurrence, name string, want ...uint32) {
		t.Helper()
		result, err := o.Result(name)
		if err != nil || !slices.Equal(result.([]uint32), want) {
			t.Fatal(name, result, err)
		}
	}
	check(o, "left", 1, 1)
	check(o, "right", ^uint32(0), ^uint32(0))
	check(o, "repeated", 0, 0)
	check(o, "reuse", ^uint32(0), ^uint32(0))
	check(o, "keep", 6, 10)
	check(o, "next", 7, 11)
	for range 2 {
		query, err := o.Child("query", map[string]any{"y": []uint32{3, 2}})
		if err != nil {
			t.Fatal(err)
		}
		check(query, "diff", 3, 8)
	}
	if x[0] != 5 || x[1] != 9 {
		t.Fatal("borrow modified", x)
	}
}
