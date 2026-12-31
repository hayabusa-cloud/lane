// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu_test

import (
	"strconv"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
	"code.hybscloud.com/lane/internal/webgpu"
)

func TestFieldDomainReuse(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		lane.Later(v, "sample", x)
		c := v.Child("check")
		y := lane.GPUInput[[]uint32](c, "y")
		pair := lane.Zip(func(a, b uint32) uint32 { return a + b }, y, x)
		lane.Now(c, "count", lane.Len(pair))
		lane.Later(c, "values", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Contains(js, "arrayLength") {
		t.Fatal("GPU fields acquired a CPU view accessor", js)
	}
	if strings.Count(js, "nonempty field") != 1 || strings.Count(js, "Zip requires equal lengths") != 1 {
		t.Fatal("child lost the inherited nonempty check", js)
	}
}

func TestInheritedFieldCounts(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		ids := lane.Texture(v, "ids")
		check := v.Child("check")
		y := lane.CPUInput[[]uint32](check, "y")
		add := func(a, b uint32) uint32 { return a + b }
		lane.Now(check, "count", lane.Len(lane.Zip(add, x, y)))
		lane.Now(check, "pixels", lane.Len(lane.Zip(add, y, ids)))
		// The parent installs the join, but only the owner needs x.
		read := check.Child("read")
		field := lane.Require(read, x)
		next, again := lane.After(read, "next", field)
		lane.Now(next, "size", lane.Len(again))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	owner, child, ok := strings.Cut(moduleText(p), `case "check":`)
	if !ok || strings.Contains(child, "v0.") || strings.Contains(child, "v1.") {
		t.Fatal("a length query kept a device input in the child", child)
	}
	if strings.Count(owner, "v0.size") != 2 || strings.Count(owner, "v1.width * v1.height") != 1 ||
		strings.Count(child, "Zip requires equal lengths") != 2 || !strings.Contains(child, "snapshot0.then(") {
		t.Fatal("expected size reads for alignment and nonempty checks, and both joins before admission", owner, child)
	}
}

func TestFieldExpressionDomains(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		sub := func(a, b uint32) uint32 { return a - b }
		inc := func(x uint32) uint32 { return x + 1 }
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.CPUInput[[]uint32](v, "z")
		lane.Now(v, "count", lane.Len(lane.Zip(sub, x, y)))
		a, b := lane.Each(inc, x), lane.Each(inc, y)
		lane.Now(v, "first", a)
		lane.Now(v, "second", b)
		pair := lane.Zip(sub, b, a)
		both := lane.Zip(sub, pair, pair)
		lane.Now(v, "both", both)
		lane.Now(v, "third", z)
		lane.Now(v, "combined", lane.Zip(sub, both, z))

		child := v.Child("read")
		delta := lane.Zip(sub, both, lane.CPUInput[[]uint32](child, "w"))
		lane.Now(child, "delta", delta)
		lane.Now(child, "total", lane.Reduce(sub, delta))
		next := lane.Zip(sub, delta, lane.CPUInput[[]uint32](child, "more"))
		lane.Now(child, "next", lane.Reduce(sub, next))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// Len admits two empty fields. Publishing x's map still checks x.
	// The child's second tree reads a saved operand but its diagnostic
	// still starts with y, even though x represents their class.
	if strings.Count(js, "nonempty field") != 5 ||
		!strings.Contains(js, "expected nonempty field view/x") ||
		!strings.Contains(js, "expected nonempty field view/z") ||
		!strings.Contains(js, "expected equal nonempty fields view/y, view/x, view/z") ||
		!strings.Contains(js, "expected equal nonempty fields view/y, view/x, view/read/w, view/read/more") {
		t.Fatal(js)
	}
}

func TestSharedGatherDomain(t *testing.T) {
	const count = 256
	add := func(a, b uint32) uint32 { return a + b }
	cost := func(depth int, inputs string) float64 {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			y := lane.CPUInput[[]uint32](v, "y")
			shared := x
			for range depth {
				shared = lane.Zip(add, shared, y)
			}
			for i := range count {
				id := strconv.Itoa(i)
				base := x
				if inputs != "common" {
					base = lane.CPUInput[[]uint32](v, "base"+id)
				}
				if inputs == "overlap" {
					// The data already contributed x before the shared
					// indices contribute their inputs x and y.
					lane.Now(v, "out"+id, lane.Gather(lane.Zip(add, x, base), shared))
					continue
				}
				indices := lane.EachWith(add, base, lane.CPUInput[uint32](v, "k"+id))
				lane.Now(v, "out"+id, lane.Gather(shared, indices))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		js := moduleText(p)
		if inputs == "common" {
			if strings.Count(js, "nonempty field") != 1 {
				t.Fatal("all selections share one length check")
			}
		} else {
			for i := range count {
				base := "view/base" + strconv.Itoa(i)
				tail := "view/y, " + base
				if inputs == "overlap" {
					tail = base + ", view/y"
				}
				var found bool
				_, js, found = strings.Cut(js, "expected equal nonempty fields view/x, "+tail+`"`)
				if !found {
					t.Fatalf("missing ordered inputs for %s", base)
				}
			}
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	// Extending the shared expression adds one chain of kernels.
	// Rebuilding its length facts for every result exceeds this margin.
	for _, inputs := range []string{"common", "fresh", "overlap"} {
		if short, deep := cost(1, inputs), cost(count, inputs); deep > 1.2*short {
			t.Errorf("%s: extending the shared field grew allocations from %.0f to %.0f", inputs, short, deep)
		}
	}
}

func TestFieldLengthClasses(t *testing.T) {
	for _, count := range []int{64, 128} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			add := func(a, b uint32) uint32 { return a + b }
			g, err := program.Link(func(v lane.Event) {
				base := lane.CPUInput[[]uint32](v, "base")
				checked := lane.CPUInput[[]uint32](v, "checked")
				lane.Now(v, "saved", checked)
				// Putting each new field first used to lengthen the path
				// from base by one link on every comparison.
				var last lane.Value[[]uint32]
				for i := range count {
					suffix := strconv.Itoa(i)
					last = lane.CPUInput[[]uint32](v, "x"+suffix)
					lane.Now(v, "n"+suffix, lane.Len(lane.Zip(add, last, base)))
				}
				for _, name := range []string{"joined", "independent"} {
					c := v.Child(name)
					x := lane.CPUInput[[]uint32](c, "x")
					lane.Now(c, "first", lane.Len(lane.Zip(add, x, base)))
					lane.Now(c, "last", lane.Len(lane.Zip(add, x, last)))
					if name == "joined" {
						lane.Now(c, "check", lane.Len(lane.Zip(add, x, checked)))
					}
					lane.Now(c, "words", x)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			js := moduleText(p)
			// Both children inherit base == last. Only the first child
			// learns that their common length is nonzero.
			if got := strings.Count(js, "Zip requires equal lengths"); got != count+3 {
				t.Fatalf("got %d length comparisons, want %d", got, count+3)
			}
			if strings.Count(js, "expected nonempty field") != 2 ||
				!strings.Contains(js, "expected nonempty field view/independent/x") {
				t.Fatal("the nonempty check must stay local to its branch")
			}
		})
	}
}

func TestFieldDomainBranches(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		add := func(a, b uint32) uint32 { return a + b }
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.CPUInput[[]uint32](v, "z")
		lane.Now(v, "xs", x)
		lane.Now(v, "ys", y)
		pair := lane.Zip(add, x, y)
		triple := lane.Zip(add, pair, z)
		for _, name := range []string{"left", "right"} {
			child := v.Child(name)
			lane.Store(child, "values", y)
			lane.Store(child, "sum", pair)
			for _, name := range []string{"a", "b"} {
				next := child.Child(name)
				lane.Store(next, "sum", pair)
				lane.Store(next, "values", z)
				lane.Store(next, "total", triple)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// The view checks x and y separately. Each child must join them
	// once. Each grandchild first checks z and then joins it to the
	// pair. Restoring just the last write would leave z checked.
	if strings.Count(js, "expected nonempty field view/x") != 1 ||
		strings.Count(js, "expected nonempty field view/y") != 1 ||
		strings.Count(js, "expected nonempty field view/z") != 4 ||
		strings.Count(js, `expected equal nonempty fields view/x, view/y"`) != 2 ||
		strings.Count(js, "expected equal nonempty fields view/x, view/y, view/z") != 4 {
		t.Fatal(js)
	}
}

func TestFieldGateDomains(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		add := func(a, b uint32) uint32 { return a + b }
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		other := lane.CPUInput[[]uint32](v, "other")
		sum := lane.Zip(add, x, y)
		for _, name := range []string{"left", "right"} {
			probe, field := lane.After(v, name, sum)
			lane.Now(probe, "adjusted", lane.Zip(add, x, field))
			confirm, ready := lane.After(probe, "confirm", field)
			lane.Now(confirm, "total", lane.Reduce(add, ready))
			lane.Now(confirm, "count", lane.Len(lane.Zip(add, ready, other)))
		}
		// The mapped field inherits x's length. Its admitted snapshot
		// must reuse the owner's check even without a separate join.
		mapped := lane.Each(func(a uint32) uint32 { return a + 1 }, x)
		read, ready := lane.After(v, "read", mapped)
		lane.Now(read, "adjusted", lane.Zip(add, x, ready))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// Only the owner must check x and y. Each branch still needs to
	// compare its inherited field with the independent input.
	if strings.Count(js, "nonempty field") != 1 || !strings.Contains(js, "equal nonempty fields view/x, view/y") ||
		strings.Count(js, "Zip requires equal lengths") != 2 {
		t.Fatal(js)
	}
}

func TestFieldErrorLabels(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "left")
		y := lane.CPUInput[[]uint32](v, "right")
		check, a := lane.After(v, "check", x)
		b := lane.Require(check, y)
		pair := lane.Zip(func(x, y uint32) uint32 { return x + y }, a, b)
		lane.Now(check, "count", lane.Len(pair))
		lane.Now(check, "sample", lane.At(lane.Scan(a), lane.CPUInput[uint32](check, "index")))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// Both requirements belong to check. The scan has the same length
	// as left, but the index selects a word of the scan.
	if !strings.Contains(js, "Zip requires equal lengths for view/left as v2 in view/check, view/right as v3 in view/check") ||
		!strings.Contains(js, "out of range for Scan v6 in view/check") {
		t.Fatal(js)
	}
}

func TestCollectiveOrigins(t *testing.T) {
	for _, depth := range []int{64, 128} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				indices := lane.CPUInput[[]uint32](v, "indices")
				data := lane.CPUInput[[]uint32](v, "data")
				pick, ready := lane.After(v, "pick", data)
				field := lane.Gather(ready, indices)
				for range depth {
					field = lane.Scan(field)
				}
				for i := range depth {
					key := strconv.Itoa(i)
					index := lane.CPUInput[uint32](pick, "i"+key)
					lane.Now(pick, "word"+key, lane.At(field, index))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			// The guard supplies the bounds. The last scan supplies the
			// selected words. Gather still needs equal input lengths.
			js := moduleText(p)
			if strings.Count(js, " >= v2.length)") != depth ||
				strings.Count(js, "out of range for Scan ") != depth ||
				strings.Count(js, "v2.length !== n0") != 1 {
				t.Fatal("incorrect bounds or length checks for the selected scan")
			}
		})
	}
}

func TestPointDomains(t *testing.T) {
	for _, parent := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			a := lane.GPUInput[[]uint32](v, "a")
			b := lane.CPUInput[[]uint32](v, "b")
			sum := lane.Zip(func(a, b uint32) uint32 { return a + b }, a, b)
			if parent {
				lane.Now(v, "count", lane.Len(sum))
			}
			for _, name := range []string{"left", "right"} {
				c := v.Child(name)
				for _, key := range []string{"1", "2"} {
					i := lane.CPUInput[uint32](c, "i"+key)
					lane.Later(c, "point"+key, lane.At(sum, i))
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		// A parent check dominates both children. A sibling cannot
		// supply the other child's check, and each needs just one.
		want := 2
		if parent {
			want = 1
		}
		js := moduleText(p)
		if strings.Count(js, "arrayLength.call(") != 1 {
			t.Fatal("sibling probes should reuse the parent view length", js)
		}
		if strings.Count(js, "Zip requires equal lengths") != want || p.Words != 4 {
			t.Fatal(want, p.Words, js)
		}
	}
}

func TestCPUCompact(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		mask := lane.CPUInput[[]uint32](v, "mask")
		packed := lane.Compact(x, mask)
		lane.Now(v, "packed", packed)
		// The child only observes the extent. An unused point selection
		// must not keep the parent's array alive.
		info := v.Child("info")
		lane.Now(info, "count", lane.Len(packed))
		lane.At(packed, lane.CPUInput[uint32](info, "unused"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	trace, err := p.Explain("packed")
	if err != nil || !strings.Contains(trace, "Now Compact(x, mask)") ||
		!strings.Contains(trace, "CPU Compact(v0, v1)") || strings.Contains(trace, "Rank") {
		t.Error(trace, err)
	}
	js := moduleText(p)
	if strings.Count(js, "new Uint32Array(") != 1 || strings.Contains(js, ".slice()") {
		t.Errorf("expected one array for a local compaction\n%s", js)
	}
}

func TestCPUCollectiveOperands(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		data := lane.EachIndex(func(i, x uint32) uint32 { return x + i }, x)
		mask := lane.Each(func(x uint32) uint32 { return x & 1 }, data)
		lane.Now(v, "visible", lane.Compact(data, mask))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// The mask and data share a word within the loop. Neither needs
	// a separate array or a second evaluation of the indexed kernel.
	if strings.Count(js, "new Uint32Array(") != 1 || strings.Count(js, "for (let i =") != 1 ||
		strings.Count(js, "cpu0(") != 2 {
		t.Errorf("expected one loop with one evaluation per operand\n%s", js)
	}
}

func TestCPUCollectiveSnapshots(t *testing.T) {
	// A scan of the mask needs only the mask. A separate use of the
	// data can precede or follow the loop that packs it.
	for _, tc := range []struct {
		name                 string
		arrays, loops, calls int
	}{
		{"mask", 3, 2, 2},
		{"reversed", 3, 2, 2},
		{"later", 5, 3, 2},
		{"earlier", 5, 3, 3},
		{"earlier reduction", 5, 3, 3},
		{"published", 2, 1, 3},
		{"inline", 3, 2, 5},
		{"gather", 4, 3, 2},
		{"reduce", 3, 2, 2},
		{"upload", 2, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.CPUInput[[]uint32](v, "x")
				data := lane.EachIndex(func(i, x uint32) uint32 { return i + 3*x }, x)
				selectWord := func(x uint32) uint32 { return x & 3 }
				mask := lane.Each(selectWord, data)
				switch tc.name {
				case "earlier":
					lane.Now(v, "previous", lane.Scan(lane.Each(selectWord, data)))
				case "earlier reduction":
					// A reduction can fill the snapshot before the first collective.
					add := func(x, y uint32) uint32 { return x + y }
					lane.Now(v, "total", program.Reduce(1, add, lane.Each(selectWord, data)))
				}
				switch tc.name {
				case "published", "inline":
					lane.Now(v, "packed", lane.Compact(data, lane.Each(selectWord, mask)))
				case "reversed":
					lane.Now(v, "packed", lane.Compact(mask, data))
				case "gather":
					lane.Now(v, "picked", lane.Gather(mask, data))
				default:
					lane.Now(v, "packed", lane.Compact(data, mask))
				}
				switch tc.name {
				case "published":
					lane.Now(v, "mask", mask)
				case "inline":
					lane.Now(v, "sum", lane.Scan(lane.Each(selectWord, mask)))
				case "reduce":
					add := func(x, y uint32) uint32 { return x + y }
					lane.Now(v, "sum", program.Reduce(1, add, mask))
				case "upload":
					lane.Store(v, "out", mask)
				default:
					lane.Now(v, "sum", lane.Scan(mask))
				}
				if tc.name == "later" {
					lane.Now(v, "rank", lane.Rank(data))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			js := moduleText(p)
			if strings.Count(js, "new Uint32Array(") != tc.arrays || strings.Count(js, "for (let i =") != tc.loops ||
				strings.Count(js, "cpu0(") != tc.calls {
				t.Errorf("want %d arrays, %d loops and %d kernel calls\n%s", tc.arrays, tc.loops, tc.calls, js)
			}
		})
	}
}

// BenchmarkCPUOperand measures emission with one reader, an explicit
// publication and a second loop that needs a private snapshot.
func BenchmarkCPUOperand(b *testing.B) {
	for _, use := range []string{"single", "published", "shared"} {
		b.Run(use, func(b *testing.B) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.CPUInput[[]uint32](v, "x")
				for range 1024 {
					x = lane.Zip(func(a, b uint32) uint32 { return a + b }, x, x)
				}
				lane.Now(v, "sums", lane.Scan(x))
				switch use {
				case "published":
					lane.Now(v, "values", x)
				case "shared":
					lane.Now(v, "ranks", lane.Rank(x))
				}
			})
			if err != nil {
				b.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				webgpu.Options{}.Module(p)
			}
		})
	}
}

func TestCPUCollectiveChain(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		mask := lane.CPUInput[[]uint32](v, "mask")
		offsets := lane.Scan(lane.Rank(mask))
		packed := lane.Compact(offsets, mask)
		lane.Now(v, "out", lane.Gather(x, lane.Compact(packed, packed)))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Count(js, "new Uint32Array(") != 1 || strings.Contains(js, ".slice()") {
		t.Fatalf("expected one array for the entire chain\n%s", js)
	}
}

func TestMappedCollectiveChain(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		data := lane.CPUInput[[]uint32](v, "x")
		mask := lane.CPUInput[[]uint32](v, "mask")
		next := func(x uint32) uint32 { return x + 1 }
		ranks := lane.Rank(lane.Each(next, lane.Scan(mask)))
		adjusted := lane.Each(next, ranks)
		lane.Now(v, "word", lane.At(ranks, lane.CPUInput[uint32](v, "i")))
		lane.Now(v, "seen", lane.Compact(lane.Each(next, ranks), mask))
		offsets := lane.Scan(adjusted)
		packed := lane.Compact(data, lane.Each(next, offsets))
		lane.Now(v, "out", lane.Gather(data, lane.Each(next, packed)))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	if js := moduleText(p); strings.Count(js, "new Uint32Array(") != 2 || strings.Contains(js, ".slice()") {
		t.Fatalf("expected one array per field result across the mapped inputs\n%s", js)
	}
}

func TestZipCollectiveChain(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		step, y := lane.After(v, "step", x)
		data := lane.CPUInput[[]uint32](step, "data")
		sums := lane.Scan(data)
		sub := func(a, b uint32) uint32 { return a - b }
		// The left expression has no storage of its own. Follow the
		// right expression to the private sums without swapping inputs.
		left := lane.Zip(sub, y, data)
		right := lane.Zip(sub, data, sums)
		lane.Now(step, "out", lane.Scan(lane.Zip(sub, left, right)))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	// Keep the gate's private copy for repeated calls. Only the first
	// scan needs to allocate inside the child.
	js := moduleText(p)
	_, child, found := strings.Cut(js, `case "step":`)
	if !found || strings.Count(child, "new Uint32Array(") != 1 || strings.Contains(child, ".slice()") {
		t.Fatalf("expected one private array for both scans\n%s", js)
	}
}

func TestCPUCollectiveReaders(t *testing.T) {
	// Both operands of the first loop read sums. Only the final scan
	// can take that array, regardless of when its map was declared.
	for _, order := range []string{"before", "after", "reverse", "shared", "repeated", "scatter"} {
		g, err := program.Link(func(v lane.Event) {
			sums := lane.Scan(lane.CPUInput[[]uint32](v, "x"))
			next := func(x uint32) uint32 { return x + 1 }
			adjusted := sums
			if order != "after" {
				adjusted = lane.Each(next, sums)
			}
			data, indices := sums, lane.Each(next, sums)
			switch order {
			case "reverse":
				data, indices = indices, data
			case "shared":
				data, indices = indices, lane.Each(next, indices)
			case "repeated":
				data = adjusted // The scan reads the same map after the lookup.
			}
			if order == "scatter" {
				lane.Now(v, "picked", lane.ScatterMax(data, indices))
			} else {
				lane.Now(v, "picked", lane.Gather(data, indices))
			}
			if order == "after" {
				adjusted = lane.Each(next, sums)
			}
			lane.Now(v, "out", lane.Scan(adjusted))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := p.Reuse(g.Uses[0].Node); ok {
			t.Errorf("%s: first loop overwrites the sums", order)
		}
		if src, ok := p.Reuse(g.Uses[1].Node); !ok || src != 1 {
			t.Errorf("%s: final scan did not take the sums", order)
		}
		want := 2
		if order == "shared" || order == "repeated" {
			want++ // The lookup also needs a snapshot of the mapped data.
		}
		if got := strings.Count(moduleText(p), "new Uint32Array("); got != want {
			t.Errorf("%s: got %d arrays, want %d", order, got, want)
		}
	}
}

func TestCPUCollectiveFilter(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		a := lane.Scan(lane.CPUInput[[]uint32](v, "x"))
		mask := lane.Each(func(x uint32) uint32 { return x & 1 }, a)
		lane.Now(v, "odd", lane.Compact(a, mask))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Count(js, "new Uint32Array(") != 1 || strings.Count(js, "snapshot1[i]") != 1 || !strings.Contains(js, ".fill(0, used") {
		t.Fatalf("expected one array, a shared read and a cleared tail\n%s", js)
	}
}

func TestCPUCollectiveBranches(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		ranks := lane.Rank(x)
		lane.Now(v, "picked", lane.Gather(x, ranks))
		lane.Now(v, "offsets", lane.Scan(ranks))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Count(js, "new Uint32Array(") != 2 || strings.Contains(js, ".slice()") {
		t.Fatalf("expected one array per result\n%s", js)
	}
}

func TestSiblingSnapshots(t *testing.T) {
	const fields = 256
	cost := func(split bool) float64 {
		g, err := program.Link(func(v lane.Event) {
			child := v.Child("first")
			for i := range fields {
				id := strconv.Itoa(i)
				if split && i > 0 {
					child = v.Child("read" + id)
				}
				lane.Now(child, "field"+id, lane.CPUInput[[]uint32](v, "x"+id))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(moduleText(p), ".slice()"); got != fields {
			t.Fatalf("got %d independent deliveries, want %d", got, fields)
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	// Splitting the same results adds handlers. Copying all the parent
	// bindings into each one would cost more than the handlers themselves.
	if group, split := cost(false), cost(true); split > 1.35*group {
		t.Fatalf("one child took %.0f allocations, separate children took %.0f", group, split)
	}
}

func TestGatherSelection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		arrays, loops int
	}{
		{"indexed", 1, 1},
		{"reused", 1, 2},
		{"published", 2, 2},
		{"loan", 2, 1},
		{"pair", 3, 2},
		{"mixed", 2, 2},
		{"diamond", 3, 2},
		{"dependent", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.CPUInput[[]uint32](v, "x")
				y := lane.CPUInput[[]uint32](v, "y")
				field := lane.EachIndex(func(i, x uint32) uint32 { return i + x }, x)
				add := func(x, y uint32) uint32 { return x + y }
				data := lane.Zip(add, field, field)
				switch tc.name {
				case "reused":
					y = lane.Scan(y)
				case "published":
					lane.Now(v, "all", field)
				case "loan":
					lane.Now(v, "all", x)
				case "pair":
					other := lane.EachIndex(add, y)
					lane.Now(v, "left", field)
					lane.Now(v, "right", other)
					data = lane.Zip(add, field, other)
				case "mixed":
					lane.Now(v, "all", field)
					data = lane.Zip(add, field, y)
				case "diamond":
					// Computing field at both positions would repeat its kernel.
					saved := lane.EachIndex(add, field)
					lane.Now(v, "all", saved)
					data = lane.Zip(add, saved, field)
				case "dependent":
					y = lane.Each(func(x uint32) uint32 { return x + 1 }, data)
				}
				lane.Now(v, "picked", lane.Gather(data, y))
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			js := moduleText(p)
			if strings.Count(js, "new Uint32Array(") != tc.arrays || strings.Count(js, "for (let i =") != tc.loops {
				t.Fatalf("want %d arrays and %d loops\n%s", tc.arrays, tc.loops, js)
			}
		})
	}
}

func TestGatherSnapshotScope(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		data := lane.EachIndex(func(i, x uint32) uint32 { return i + x }, x)
		lane.Now(v, "local", data)
		left := v.Child("left")
		for _, c := range []lane.Event{left, left.Child("detail"), v.Child("right")} {
			indices := lane.CPUInput[[]uint32](c, "indices")
			lane.Now(c, "out", lane.Gather(data, indices))
			lane.Now(c, "kept", lane.Compact(data, indices))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	// A caller can overwrite the local result. Each Gather and Compact pair
	// shares one private array, including the pair after the left subtree.
	if got := strings.Count(moduleText(p), "const snapshot1 = new Uint32Array("); got != 4 {
		t.Fatalf("got %d local data arrays, want 4", got)
	}
}

func TestRetainedFieldOperand(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		prefix := lane.Scan(lane.CPUInput[[]uint32](v, "x"))
		data := lane.Each(func(x uint32) uint32 { return x + 1 }, prefix)
		lane.Now(v, "prefix", prefix)
		pick := v.Child("panel").Child("pick")
		lane.Require(pick, data)
		mask := lane.CPUInput[[]uint32](pick, "mask")
		lane.Now(pick, "packed", lane.Compact(data, mask))
		lane.Now(pick, "sum", lane.Zip(func(x, y uint32) uint32 { return x + y }, data, mask))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	// The gate keeps data private. Its two consumers need neither a
	// second evaluation nor a copy of the scan that produced its input.
	js := moduleText(p)
	if strings.Count(js, "new Uint32Array(") != 4 || strings.Contains(js, ".slice()") {
		t.Fatalf("expected only the scan, saved data and two outputs\n%s", js)
	}
}

func TestCollectiveExtent(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		mask := lane.CPUInput[[]uint32](v, "mask")
		packed := lane.Compact(x, mask)
		// Both joins inherit the length of packed through different paths.
		mapped := lane.Each(func(x uint32) uint32 { return x + 1 }, packed)
		merged := lane.Zip(func(x, y uint32) uint32 { return x + y }, mapped, packed)
		lane.Now(v, "count", lane.Len(lane.Gather(merged, packed)))
		lane.Later(v, "word", lane.At(packed, lane.CPUInput[uint32](v, "i")))
		// A common first input alone does not make two operands identical.
		indices := lane.Gather(x, lane.CPUInput[[]uint32](v, "address"))
		lane.Now(v, "size", lane.Len(lane.ScatterMax(packed, indices)))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if !strings.Contains(js, "Compact requires equal lengths for view/x, view/mask") ||
		!strings.Contains(js, "ScatterMax requires equal lengths for view/x, view/mask, view/address") ||
		strings.Contains(js, "Zip requires") {
		t.Fatal("incorrect length diagnostic")
	}
	trace, err := p.Explain("word")
	if err != nil || !strings.Contains(trace, "At(Compact(x, mask), i)") ||
		!strings.Contains(trace, "v2 = CPU Rank(v1)") || !strings.Contains(trace, "GPU Compact(v0, v2)") ||
		!strings.Contains(trace, "Compact requires len(") || strings.Contains(trace, "Zip requires") {
		t.Fatal(trace, err)
	}
}
