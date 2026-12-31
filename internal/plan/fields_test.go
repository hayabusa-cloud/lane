// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan_test

import (
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/fields"
	"code.hybscloud.com/lane/examples/parallel/transform"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func TestFieldReadbackRecipients(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		z := lane.GPUInput[[]uint32](v, "z")
		barrier := lane.GPUInput[[]uint32](v, "barrier")
		lane.Later(v, "local", z)
		read, count := lane.After(v, "read", x)
		lane.Now(read, "size", lane.Len(count))
		next, words := lane.After(read, "next", lane.Require(read, y))
		lane.Now(next, "words", words)
		lane.Require(read, z)
		lane.Require(read, barrier)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	// All four fields map. Only the forwarded field and the local
	// result have readers, and only the local result can take its array.
	last, _ := p.Recipients()
	if !slices.Equal(p.Events[0].FieldReads, []int{0, 1, 2, 3}) {
		t.Fatal(p.Events[0].FieldReads)
	}
	for _, i := range []int{0, 3} {
		if _, ok := last[i]; ok {
			t.Errorf("field %d has no word reader", i)
		}
	}
	if last[1].Port() != -1 {
		t.Error("forwarded words need a private array")
	}
	if r, ok := last[2]; !ok || r.Port() != 0 || !r.Releases() {
		t.Error("the local result can take its array")
	}
}

func TestFieldReleaseOrder(t *testing.T) {
	for _, readFirst := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.GPUInput[[]uint32](v, "x")
			y := lane.GPUInput[[]uint32](v, "y")
			z := lane.GPUInput[[]uint32](v, "z")
			lane.Later(v, "shared", x)
			lane.Later(v, "first", y)
			lane.Later(v, "last", y)
			lane.Later(v, "direct", z)
			inspect := v.Child("inspect")
			read, count := inspect.Child("a"), inspect.Child("b")
			if !readFirst {
				read, count = count, read
			}
			lane.Now(read, "words", lane.Require(read, x))
			lane.Now(count, "length", lane.Len(lane.Require(count, x)))
			lane.Require(count, y)
			// Only one pending operand. The ready scalar adds no wait.
			c, b := lane.After(v, "check", z)
			lane.Require(c, lane.CPUInput[uint32](v, "key"))
			lane.Now(c, "size", lane.Len(b))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		last, _ := p.Recipients()
		for i, port := range []int{-1, 2, 3} {
			if r, ok := last[i]; !ok || r.Port() != port || r.Releases() != (i == 1) {
				t.Errorf("read first %t, field %d: got port %d, release %t", readFirst, i, r.Port(), r.Releases())
			}
		}
	}
}

func TestLastCollectiveReader(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		ranks := lane.Rank(x)
		lane.Scan(ranks) // Dead readers on either side must never claim the array.
		lane.Now(v, "offsets", lane.Scan(ranks))
		lane.Scan(ranks)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	last := g.Uses[0].Node
	for i := range g.Nodes {
		src, take := p.Reuse(i)
		if take != (i == last) || take && src != g.Nodes[last].From {
			t.Errorf("Reuse(%d) = (%d, %t), only v%d can take the ranks", i, src, take, last)
		}
	}
}

func TestMappedReaderOrder(t *testing.T) {
	build := func(late bool) plan.Plan {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			i := lane.CPUInput[uint32](v, "i")
			ranks := lane.Rank(x)
			mapped := lane.EachIndex(add, ranks)
			before, after := ranks, x
			if late {
				before, after = after, before
			}
			lane.Now(v, "first", lane.At(before, i))
			lane.Now(v, "total", lane.Reduce(add, ranks))
			lane.Now(v, "picked", lane.Gather(x, ranks))
			lane.Now(v, "out", lane.Scan(mapped))
			lane.Now(v, "last", lane.At(after, i))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	early, late := build(false), build(true)
	for order, p := range []plan.Plan{early, late} {
		for _, name := range []string{"picked", "out"} {
			trace, err := p.Explain(name)
			if err != nil {
				t.Fatal(err)
			}
			want := name == "out" && order == 0
			if strings.Contains(trace, "reuse the array of v2") != want {
				t.Errorf("%s: want reuse %t\n%s", name, want, trace)
			}
		}
	}
	// The same schedule becomes invalid when the final point needs the ranks.
	early.Graph = late.Graph
	if err := early.VerifyStages(); err == nil || !strings.Contains(err.Error(), "cannot overwrite") {
		t.Fatalf("expected rejection of a late reader, got %v", err)
	}
}

func TestSeparateMappedReaders(t *testing.T) {
	build := func(reverse, late bool) plan.Plan {
		t.Helper()
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			ranks := lane.Rank(x)
			a := lane.EachIndex(add, ranks)
			b := lane.EachIndex(add, ranks)
			if reverse {
				a, b = b, a
			}
			before, after := lane.EachIndex(add, a), x
			if late {
				before, after = after, before
			}
			lane.Now(v, "first", lane.Reduce(add, before))
			lane.Now(v, "out", lane.Scan(b))
			lane.Now(v, "last", lane.Reduce(add, after))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, reverse := range []bool{false, true} {
		early, late := build(reverse, false), build(reverse, true)
		scan := early.Graph.Uses[1].Node
		if src, ok := early.Reuse(scan); !ok || src != 1 {
			t.Errorf("reverse %t: scan did not take the ranks after the reduction", reverse)
		}
		if _, ok := late.Reuse(scan); ok {
			t.Errorf("reverse %t: scan overwrites a later reduction's input", reverse)
		}
		// Only the reductions' operands changed. The cached reader of
		// the nested map no longer matches its consuming instruction.
		early.Graph = late.Graph
		if err := early.VerifyStages(); err == nil {
			t.Errorf("reverse %t: accepted a stale reader through a map", reverse)
		}
	}
}

func TestSharedMapReaders(t *testing.T) {
	build := func(late, lookup bool) plan.Plan {
		t.Helper()
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			mapped := lane.EachIndex(add, lane.Rank(x))
			before, after := mapped, x
			if late {
				before, after = after, before
			}
			data := x
			if lookup {
				data = mapped
			}
			lane.Now(v, "first", lane.Reduce(add, before))
			lane.Now(v, "picked", lane.Gather(data, mapped))
			lane.Now(v, "last", lane.Reduce(add, after))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := build(false, false)
	gather := p.Graph.Uses[1].Node
	if src, ok := p.Reuse(gather); !ok || src != 1 {
		t.Fatalf("expected the gather to take the ranks after the reduction, got v%d", src)
	}
	for name, other := range map[string]plan.Plan{"later reduction": build(true, false), "lookup": build(false, true)} {
		if _, ok := other.Reuse(gather); ok {
			t.Errorf("gather would overwrite the input to a %s", name)
		}
		// The prefix and result ports still match. Only the reads differ.
		p.Graph = other.Graph
		if err := p.VerifyStages(); err == nil || !strings.Contains(err.Error(), "cannot overwrite") {
			t.Errorf("%s: expected rejection of stale reuse through a shared map, got %v", name, err)
		}
	}
}

func TestVerifyCollectiveReuse(t *testing.T) {
	// The graphs have the same prefix and publications. Only the private
	// case allows the scan to overwrite the ranks.
	build := func(reader string) plan.Plan {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			ranks := lane.Rank(x)
			early, late, point := x, x, x
			switch reader {
			case "pointwise":
				early = ranks
			case "later":
				late = ranks
			case "child":
				point = ranks
			}
			lane.Now(v, "field", lane.EachIndex(add, early))
			// The child reads after the scan even when declared first.
			pick := v.Child("pick")
			word := lane.At(point, lane.CPUInput[uint32](pick, "i"))
			lane.Now(v, "first", lane.Scan(ranks))
			lane.Now(v, "second", lane.Scan(late))
			lane.Now(pick, "word", word)
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	original := build("private")
	first := original.Graph.Uses[1].Node
	if _, ok := original.Reuse(first); !ok {
		t.Fatal("expected a transfer to the first scan")
	}
	for _, reader := range []string{"later", "pointwise", "child"} {
		fresh := build(reader)
		stale := original
		stale.Graph = fresh.Graph
		if err := stale.VerifyStages(); err == nil {
			t.Errorf("accepted overwrite despite %s reader", reader)
		}
	}
}

func TestVerifyMappedReuse(t *testing.T) {
	build := func(kind string) plan.Plan {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			sums := lane.Scan(x)
			ranks := lane.Rank(x)
			data, other := x, sums
			switch kind {
			case "alias":
				data = sums
			case "join":
				other = ranks
			}
			lane.Now(v, "picked", lane.Gather(data, lane.Zip(add, sums, other)))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := build("private")
	if j, ok := p.Reuse(p.Graph.Uses[0].Node); !ok || j != 1 {
		t.Fatal("expected the gather to take the scan array")
	}
	// The join needs a rank loop missing from the original prefix.
	for kind, want := range map[string]string{"alias": "cannot overwrite", "join": "missing or misplaced"} {
		p.Graph = build(kind).Graph
		if err := p.VerifyStages(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", kind, want, err)
		}
	}
}

func TestZipJoins(t *testing.T) {
	build := func(reverse, both bool) plan.Plan {
		t.Helper()
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			sums, ranks := lane.Scan(x), lane.Rank(x)
			left, right := sums, ranks
			if reverse {
				left, right = right, left
			}
			addresses := lane.Zip(add, left, right)
			side := x
			if both {
				side = ranks
			}
			data := lane.Zip(add, sums, side)
			lane.Now(v, "out", lane.Gather(data, addresses))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, reverse := range []bool{false, true} {
		one, both := build(reverse, false), build(reverse, true)
		gather := one.Graph.Uses[0].Node
		if src, ok := one.Reuse(gather); !ok || one.Graph.Nodes[src].Bulk != "Rank" {
			t.Errorf("reverse %t: only the ranks can be overwritten, got v%d", reverse, src)
		}
		if src, ok := both.Reuse(gather); ok {
			t.Errorf("reverse %t: lookup may revisit v%d", reverse, src)
		}
		one.Graph = both.Graph
		if err := one.VerifyStages(); err == nil || !strings.Contains(err.Error(), "cannot overwrite") {
			t.Errorf("reverse %t: expected a conflicting data read, got %v", reverse, err)
		}
	}
}

func TestZipLaterUse(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		sums, ranks := lane.Scan(x), lane.Rank(x)
		// Every path on the left ends at the same array. A later
		// reduction needs that array, so only the right side can give one.
		left := sums
		for range 32 {
			left = lane.Zip(add, left, lane.EachIndex(add, left))
		}
		right := lane.EachIndex(add, ranks)
		lane.Now(v, "out", lane.Scan(lane.Zip(add, left, right)))
		lane.Now(v, "total", lane.Reduce(add, sums))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if src, ok := p.Reuse(g.Uses[0].Node); !ok || g.Nodes[src].Bulk != "Rank" {
		t.Fatalf("expected the scan to take the ranks, got v%d", src)
	}
}

func TestZipReaders(t *testing.T) {
	build := func(reverse bool, kind string) plan.Plan {
		t.Helper()
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			sums := lane.Scan(x)
			left, right := sums, x
			if reverse {
				left, right = right, left
			}
			z := lane.Zip(add, left, right)
			data := x
			switch kind {
			case "alias":
				data = sums
			case "mapped alias":
				data = lane.Zip(add, right, left)
			case "publish":
				lane.Later(v, "copy", sums)
			case "child":
				lane.Now(v.Child("read"), "copy", z)
			case "upload":
				lane.Store(v, "copy", z)
			}
			lane.Now(v, "out", lane.Gather(data, z))
			if kind == "later" {
				lane.Now(v, "total", lane.Reduce(add, sums))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 128})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, reverse := range []bool{false, true} {
		for _, kind := range []string{"private", "alias", "mapped alias", "publish", "child", "upload", "later"} {
			p := build(reverse, kind)
			trace, err := p.Explain("out")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(trace, "reuse the array of v1") != (kind == "private") {
				t.Errorf("reverse %t, %s\n%s", reverse, kind, trace)
			}
		}
		stale := build(reverse, "private")
		for _, kind := range []string{"alias", "publish"} {
			stale.Graph = build(reverse, kind).Graph
			if err := stale.VerifyStages(); err == nil || !strings.Contains(err.Error(), "cannot overwrite") {
				t.Fatalf("reverse %t, %s: expected rejection of stale address reuse, got %v", reverse, kind, err)
			}
		}
	}
}

func TestCompactReaders(t *testing.T) {
	build := func(kind string) plan.Plan {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			a := lane.Scan(x)
			shared := lane.EachIndex(add, a)
			mask := lane.EachIndex(add, shared)
			data := shared
			switch kind {
			case "direct":
				data = a
			case "reverse":
				data, mask = mask, a
			case "fork":
				data = lane.Zip(add, shared, shared)
			case "gather":
				lane.Now(v, "out", lane.Gather(data, mask))
				return
			case "earlier":
				lane.Now(v, "sum", lane.Scan(shared))
			case "child":
				lane.Now(v.Child("read"), "copy", mask)
			case "upload":
				lane.Store(v, "send", mask)
			}
			lane.Now(v, "out", lane.Compact(data, mask))
			if kind == "later" {
				lane.Now(v, "sum", lane.Scan(a))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 8, TransferBytes: 128})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, kind := range []string{"direct", "reverse", "shared", "fork", "gather", "earlier", "child", "upload", "later"} {
		p := build(kind)
		want := kind == "direct" || kind == "reverse" || kind == "shared" || kind == "fork" || kind == "earlier"
		trace, err := p.Explain("out")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(trace, "reuse the array of v1") != want {
			t.Errorf("%s: want reuse %t\n%s", kind, want, trace)
		}
	}
	// Both graphs use the same declarations. Changing the loop makes
	// the data read random access while the addresses still read in order.
	stale := build("shared")
	stale.Graph = build("gather").Graph
	if err := stale.VerifyStages(); err == nil || !strings.Contains(err.Error(), "cannot overwrite") {
		t.Fatalf("expected rejection of an overwrite through the gather data, got %v", err)
	}
}

// Each helper call adds declarations. Only the two original fields are
// needed for the count, even when one appears in both calls.
func TestFieldDependencies(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		a := lane.CPUInput[[]uint32](v, "a")
		b := lane.GPUInput[[]uint32](v, "b")
		lane.Now(v, "n", lane.Len(transform.Apply(b, transform.Apply(a, b))))
	})
	if err != nil {
		t.Fatal(err)
	}
	deps := g.Nodes[g.Uses[0].Node].Dependencies
	for first := range deps {
		if g.Nodes[first].Input != "b" {
			t.Fatal("wrong representative", first)
		}
		break
	}
	if leaves := slices.Collect(deps); !slices.Equal(leaves, []int{1, 0}) {
		t.Fatal(leaves)
	}
	// The input-only walk agrees with the full walk on both operands,
	// including the absent second operand of Each.
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Op != program.Field {
			continue
		}
		for _, id := range [...]int{n.From, n.Other} {
			want, _ := g.FieldOps(id, nil)
			if got := g.FieldInputs(id, new(program.FieldLists)); !slices.Equal(got, want) {
				t.Fatalf("field v%d operand %d inputs = %v, want %v", i, id, got, want)
			}
		}
	}
}

func TestLengthOperation(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		lane.Now(v, "count", lane.Len(lane.Scan(lane.Gather(x, y))))
	})
	if err != nil {
		t.Fatal(err)
	}
	count := g.Uses[0].Node
	for _, id := range [...]int{count, g.Nodes[count].From} {
		if op := g.DomainOp(id); op != "Gather" {
			t.Errorf("v%d requires equal lengths at %s, want Gather", id, op)
		}
	}
}

func TestSingleFieldLength(t *testing.T) {
	// Direct counts need no resolution. The only computed count inherits
	// the pair's input order through a scalar parameter and a repeated field.
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		k := lane.CPUInput[uint32](v, "k")
		lane.Now(v, "first", lane.Len(x))
		pair := lane.Zip(add, y, x)
		mapped := lane.EachWith(add, pair, k)
		lane.Now(v, "count", lane.Len(lane.Zip(add, mapped, mapped)))
		lane.Now(v, "last", lane.Len(y))
	})
	if err != nil {
		t.Fatal(err)
	}
	checkLengthInputs(t, g, [][]string{{"x"}, {"y", "x"}, {"y"}})
	for i := range g.Nodes {
		if n := &g.Nodes[i]; n.Op != program.Length && n.Domain != nil {
			t.Fatalf("v%d retained a traversal mark", i)
		}
	}
}

func TestSharedLengthBase(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		lane.Now(v, "count", lane.Len(lane.Scan(x)))
		child := v.Child("inspect")
		k := lane.CPUInput[uint32](child, "k")
		lane.Now(child, "direct", lane.Len(x))
		lane.Now(child, "mapped", lane.Len(lane.EachWith(add, x, k)))
		// The gate binds the same input but has its own declaration.
		ready := lane.Require(child, x)
		lane.Now(child, "bound", lane.Len(ready))
		lane.Now(child, "rank", lane.Len(lane.Rank(ready)))
		lane.Now(child, "both", lane.Len(lane.Zip(add, ready, x)))
		lane.Now(child, "reverse", lane.Len(lane.Zip(add, x, ready)))
	})
	if err != nil {
		t.Fatal(err)
	}
	count := func(i int) *program.Node { return &g.Nodes[g.Uses[i].Node] }
	if count(0).Event == count(2).Event || count(0).From == count(2).From {
		t.Fatal("counts must keep their own expressions and events")
	}
	x, guard := count(1).From, count(3).From
	for i, want := range [][]int{{x}, {x}, {x}, {guard}, {guard}, {guard, x}, {x, guard}} {
		if got := count(i).Domain; !slices.Equal(got, want) {
			t.Fatalf("%s inputs = %v, want %v", g.Uses[i].Name, got, want)
		}
	}
	if &count(0).Domain[0] != &count(1).Domain[0] || &count(1).Domain[0] != &count(2).Domain[0] ||
		&count(3).Domain[0] != &count(4).Domain[0] {
		t.Fatal("counts with the same input must share its list")
	}
}

func TestLengthInputs(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		z := lane.CPUInput[[]uint32](v, "z")
		k := lane.CPUInput[uint32](v, "k")
		pair := lane.Zip(add, y, x)
		lane.Now(v, "pair", lane.Len(pair))
		mapped := lane.EachWith(add, pair, k)
		lane.Now(v, "same", lane.Len(lane.Zip(add, mapped, mapped)))
		lane.Now(v, "overlap", lane.Len(lane.Zip(add, lane.Zip(add, x, z), mapped)))
		lane.Now(v, "again", lane.Len(pair))
		// The shared field starts with a counted pair. Its inputs still
		// follow any earlier operands of the enclosing expression.
		shared := lane.Zip(add, pair, z)
		lane.Now(v, "zFirst", lane.Len(lane.Zip(add, z, shared)))
		lane.Now(v, "xFirst", lane.Len(lane.Zip(add, x, shared)))
		// The cached prefix of shared was already visited through mapped.
		// Its earlier position must keep after from being saved as just z.
		after := lane.Zip(add, z, shared)
		lane.Now(v, "pairFirst", lane.Len(lane.Zip(add, mapped, after)))
		lane.Now(v, "zAgain", lane.Len(after))
		// Both operands are shared. Each query can retain one list,
		// and each must keep the first occurrence of x in its own order.
		yx := lane.Zip(add, y, x)
		zx := lane.Zip(add, z, x)
		lane.Now(v, "yxFirst", lane.Len(lane.Zip(add, yx, zx)))
		lane.Now(v, "zxFirst", lane.Len(lane.Zip(add, zx, yx)))
		// Each pair shares a different operand. Reusing any two of
		// their lists must preserve the first occurrence of each input.
		tail := lane.Zip(add, y, x)
		a := lane.Zip(add, x, tail)
		b := lane.Zip(add, y, tail)
		c := lane.Zip(add, z, tail)
		lane.Now(v, "ab", lane.Len(lane.Zip(add, a, b)))
		lane.Now(v, "ac", lane.Len(lane.Zip(add, a, c)))
		lane.Now(v, "bc", lane.Len(lane.Zip(add, b, c)))
	})
	if err != nil {
		t.Fatal(err)
	}
	var saved program.FieldLists
	for i, want := range [][]int{
		{1, 0}, {1, 0}, {0, 2, 1}, {1, 0},
		{2, 1, 0}, {0, 1, 2}, {1, 0, 2}, {2, 1, 0},
		{1, 0, 2}, {2, 0, 1},
		{0, 1}, {0, 1, 2}, {1, 0, 2},
	} {
		n := &g.Nodes[g.Uses[i].Node]
		if got := slices.Collect(n.Dependencies); !slices.Equal(got, want) {
			t.Fatalf("%s inputs = %v, want %v", g.Uses[i].Name, got, want)
		}
		if got := g.FieldInputs(n.From, &saved); !slices.Equal(got, want) {
			t.Fatalf("%s expanded inputs = %v, want %v", g.Uses[i].Name, got, want)
		}
	}
	// An enclosing expression can visit part of a field first. No
	// partial list can supply the operand when requested on its own.
	for i, n := range slices.Backward(g.Nodes) {
		if n.Op == program.Field {
			want, _ := g.FieldOps(i, nil)
			if got := g.FieldInputs(i, &saved); !slices.Equal(got, want) {
				t.Fatalf("field v%d inputs = %v, want %v", i, got, want)
			}
		}
	}
	// Walking the field itself must still find the operations that read words.
	root := g.Nodes[g.Uses[1].Node].From
	if inputs, ops := g.FieldOps(root, nil); !slices.Equal(inputs, []int{1, 0}) || len(ops) != 3 {
		t.Fatalf("field inputs = %v, operations = %v", inputs, ops)
	}
}

func TestGatherInputLists(t *testing.T) {
	const count = 256
	cost := func(build func(lane.Event, int), depth int) float64 {
		g, err := program.Link(func(v lane.Event) { build(v, depth) })
		if err != nil {
			t.Fatal(err)
		}
		want := make([][]int, len(g.Uses))
		for i, u := range g.Uses {
			want[i], _ = g.FieldOps(u.Node, nil)
		}
		return testing.AllocsPerRun(3, func() {
			var lists program.FieldLists
			for i, u := range g.Uses {
				if got := g.FieldInputs(u.Node, &lists); !slices.Equal(got, want[i]) {
					t.Fatalf("%s inputs = %v, want %v", u.Name, got, want[i])
				}
			}
		})
	}
	check := func(name string, build func(lane.Event, int)) {
		t.Helper()
		// A longer shared chain should grow the traversal table only a
		// bounded number of times across the batch.
		if short, deep := cost(build, 1), cost(build, count); deep > 1.5*short {
			t.Errorf("%s: extending the shared field grew allocations from %.0f to %.0f", name, short, deep)
		}
	}
	for _, width := range []int{2, 8} {
		check(fmt.Sprintf("width %d", width), func(v lane.Event, depth int) {
			x := lane.CPUInput[[]uint32](v, "x")
			y := lane.CPUInput[[]uint32](v, "y")
			// The data reuses two expressions with the same inputs in
			// different orders before each visit to the shared indices.
			left, right := lane.Zip(add, x, y), lane.Zip(add, y, x)
			indices := lane.CPUInput[[]uint32](v, "u")
			step := lane.CPUInput[[]uint32](v, "w")
			for i := 2; i < width; i++ {
				a := lane.CPUInput[[]uint32](v, fmt.Sprintf("a%d", i))
				left, right = lane.Zip(add, left, a), lane.Zip(add, right, a)
				indices = lane.Zip(add, indices, a)
			}
			for range depth {
				indices = lane.Zip(add, indices, step)
			}
			for i := range count {
				z := lane.CPUInput[[]uint32](v, fmt.Sprintf("z%d", i))
				data := lane.Zip(add, lane.Zip(add, left, z), right)
				lane.Now(v, fmt.Sprintf("out%d", i), lane.Gather(data, indices))
			}
		})
	}
	check("adjacent gathers", func(v lane.Event, depth int) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		shared := x
		for range depth {
			shared = lane.Zip(add, shared, y)
		}
		// Each pair of neighbors shares one small expression. Its last
		// use competes with the chain that every gather reads.
		part := func(i int) lane.Value[[]uint32] {
			return lane.Zip(add, x, lane.CPUInput[[]uint32](v, fmt.Sprintf("z%d", i)))
		}
		prev := part(0)
		lane.Now(v, "seed", lane.Gather(lane.Zip(add, x, prev), shared))
		for i := 1; i <= count; i++ {
			next := part(i)
			data := lane.Zip(add, x, lane.Zip(add, shared, next))
			lane.Now(v, fmt.Sprintf("out%d", i), lane.Gather(data, prev))
			prev = next
		}
	})
}

func TestLengthGroups(t *testing.T) {
	// Each group uses its last allowance on its own shared field.
	// The common tail must still contribute its inputs to both groups.
	var want [][]string
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		tail := lane.Zip(add, y, x)
		for _, name := range []string{"a", "b"} {
			shared := lane.Zip(add, lane.CPUInput[[]uint32](v, name), tail)
			var fields [4]lane.Value[[]uint32]
			for i := range fields {
				fields[i] = lane.Zip(add, shared, shared)
			}
			for i := 1; i < len(fields); i++ {
				lane.Now(v, fmt.Sprintf("%s%d", name, i), lane.Len(lane.Zip(add, fields[i-1], fields[i])))
				want = append(want, []string{name, "y", "x"})
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	checkLengthInputs(t, g, want)
}

func TestLengthGroupMerge(t *testing.T) {
	// Each pair of queries shares a local field. Both pairs also meet
	// at two common fields, in opposite input orders.
	var want [][]string
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		xy, yx := lane.Zip(add, x, y), lane.Zip(add, y, x)
		for _, name := range []string{"a", "b"} {
			local := lane.EachIndex(add, lane.CPUInput[[]uint32](v, name))
			left := lane.Zip(add, xy, yx)
			right := lane.Zip(add, yx, xy)
			lane.Now(v, name+"1", lane.Len(lane.Zip(add, local, left)))
			lane.Now(v, name+"2", lane.Len(lane.Zip(add, local, right)))
			want = append(want, []string{name, "x", "y"}, []string{name, "y", "x"})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	checkLengthInputs(t, g, want)
}

func lengthAllocs(t *testing.T, build func(lane.Event)) float64 {
	t.Helper()
	return testing.AllocsPerRun(3, func() {
		if _, err := program.Link(build); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLengthChain(t *testing.T) {
	// Both builds declare the same maps and counts. Only the input to
	// each map changes. A longer prefix needs no new list of sources.
	var names [512]string
	for i := range names {
		names[i] = fmt.Sprintf("n%d", i)
	}
	allocs := func(chain bool) float64 {
		return lengthAllocs(t, func(v lane.Event) {
			base := lane.CPUInput[[]uint32](v, "base")
			x := base
			for _, name := range names {
				if !chain {
					x = base
				}
				x = lane.EachIndex(add, x)
				lane.Now(v, name, lane.Len(x))
			}
		})
	}
	if direct, chain := allocs(false), allocs(true); chain > direct*1.5 {
		t.Fatalf("lengths of independent maps took %.0f allocations, chained maps took %.0f", direct, chain)
	}
}

func TestLengthOrder(t *testing.T) {
	// Declare the fields first. Each count needs only the same two inputs,
	// even when the outermost expression is observed first.
	var names [512]string
	for i := range names {
		names[i] = fmt.Sprintf("n%d", i)
	}
	allocs := func(order string) float64 {
		return lengthAllocs(t, func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			y := lane.CPUInput[[]uint32](v, "y")
			var fields [len(names)]lane.Value[[]uint32]
			for i := range fields {
				x = lane.Zip(add, x, y)
				fields[i] = x
			}
			for i, name := range names {
				field := fields[i]
				switch order {
				case "reverse":
					field = fields[len(fields)-1-i]
				case "branches":
					// No count names the common prefix directly.
					field = lane.Zip(add, x, y)
				}
				lane.Now(v, name, lane.Len(field))
			}
		})
	}
	forward := allocs("forward")
	for _, order := range []string{"reverse", "branches"} {
		if got := allocs(order); got > forward*1.5 {
			t.Errorf("%s took %.0f allocations, forward took %.0f", order, got, forward)
		}
	}
}

func TestNestedLengths(t *testing.T) {
	// Every branch needs x, y and its own layer. Reusing the first
	// join in one branch must not make the others walk the chain again.
	var layers, counts [512]string
	for i := range layers {
		layers[i] = fmt.Sprintf("layer%d", i)
		counts[i] = fmt.Sprintf("count%d", i)
	}
	allocs := func(t *testing.T, n int, use string) float64 {
		return lengthAllocs(t, func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			y := lane.GPUInput[[]uint32](v, "y")
			var prefix [len(layers)]lane.Value[[]uint32]
			shared := x
			for i := range n {
				shared = lane.Zip(add, shared, y)
				prefix[i] = shared
			}
			for i, name := range layers[:n] {
				layer := lane.CPUInput[[]uint32](v, name)
				field := shared
				if use == "prefixes" {
					field = prefix[i]
				}
				field = lane.Zip(add, field, layer)
				if i == 0 && use == "branch" {
					field = lane.Zip(add, field, prefix[0])
				}
				lane.Now(v, counts[i], lane.Len(field))
			}
			if use == "count" {
				lane.Now(v, "first", lane.Len(prefix[0]))
			}
		})
	}
	for _, n := range []int{256, 512} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			base := allocs(t, n, "none")
			for _, use := range []string{"branch", "count", "prefixes"} {
				if got := allocs(t, n, use); got > base*1.25 {
					t.Errorf("%s took %.0f allocations, base took %.0f", use, got, base)
				}
			}
		})
	}
}

func TestLayerLengths(t *testing.T) {
	// Every layer uses the same chain, but no Len asks for it directly.
	for _, n := range []int{256, 512} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			for _, shape := range []string{
				"one", "both", "chainFirst", "chainLast", "indirect",
				"triangle", "adjacent", "ring", "sharedMap", "sharedZip", "equalUses",
				"chainInside", "chainOutside", "sparseChain", "twoChains", "threeChains",
				"interleaved", "interleavedRing", "interleavedChains", "allLayers", "allOperands",
			} {
				t.Run(shape, func(t *testing.T) { checkLayerLengths(t, n, shape) })
			}
		})
	}
}

func checkLayerLengths(t *testing.T, n int, shape string) {
	var want [][]string
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		a := lane.CPUInput[[]uint32](v, "a")
		b := lane.CPUInput[[]uint32](v, "b")
		// Declare the independent Zip before the chain and the map after it.
		var outer lane.Value[[]uint32]
		if shape == "sharedZip" {
			outer = lane.Zip(add, x, y)
		}
		shared := x
		for range n {
			shared = lane.Zip(add, shared, y)
		}
		count := func(label string, field lane.Value[[]uint32], inputs ...string) {
			lane.Now(v, fmt.Sprintf("%s%d", label, len(want)), lane.Len(field))
			want = append(want, inputs)
		}
		switch shape {
		case "adjacent", "ring", "sharedMap", "sharedZip", "equalUses",
			"chainInside", "chainOutside", "sparseChain", "twoChains", "threeChains",
			"interleaved", "interleavedRing", "interleavedChains", "allLayers", "allOperands":
			// Declare every layer before any pair so the linker sees
			// all requests before it reaches the common operands.
			inputs := []string{"x", "y"}
			inner := shared
			short := x
			start := n
			if shape == "sharedMap" || shape == "equalUses" {
				outer = lane.EachIndex(add, x)
			}
			switch shape {
			case "sharedMap", "sharedZip":
				// The last two layers share the same final query.
				// Four layers give the short field three distinct requests.
				start = n - 4
			case "equalUses":
				start = 0
			case "chainInside", "chainOutside":
				// Each layer reaches the chain directly and through a Zip.
				// Saving just the Zip leaves the direct path uncached.
				outer = lane.Zip(add, shared, x)
				if shape == "chainOutside" {
					inner, outer = outer, inner
				}
				start = 0
			case "sparseChain":
				// Only four layers use the chain directly. Its wrapper
				// still saves more work than a separate short field.
				inner, outer = lane.Zip(add, shared, x), shared
				for range 4 {
					short = lane.EachIndex(add, short)
				}
				start = n - 4
			case "twoChains", "threeChains", "interleavedChains":
				// Every layer needs all the chains. Missing even one
				// leaves a full traversal of that chain per layer.
				outer, inner = shared, a
				for range n {
					inner = lane.Zip(add, inner, b)
				}
				inputs = append(inputs, "a", "b")
				start = 0
			}
			layers := make([]lane.Value[[]uint32], n)
			name := func(i int) string { return fmt.Sprintf("layer%d", i) }
			var third lane.Value[[]uint32]
			if shape == "threeChains" {
				third = lane.CPUInput[[]uint32](v, "c")
				d := lane.CPUInput[[]uint32](v, "d")
				for range n {
					third = lane.Zip(add, third, d)
				}
				inputs = append(inputs, "c", "d")
			}
			inputs = slices.Clip(inputs)
			for i := range layers {
				z := lane.CPUInput[[]uint32](v, name(i))
				if shape == "threeChains" {
					z = lane.Zip(add, third, z)
				}
				layers[i] = lane.Zip(add, inner, z)
				if shape == "sparseChain" {
					layers[i] = lane.Zip(add, short, layers[i])
				}
				if i >= start {
					layers[i] = lane.Zip(add, outer, layers[i])
				}
			}
			if shape == "allLayers" || shape == "allOperands" {
				// Declare the combined query last so it reaches every
				// layer first in the linker's reverse walk.
				all := layers
				for i := n - 1; i >= 0; i-- {
					other := x
					if shape == "allOperands" {
						other = lane.EachIndex(add, x)
						all = append(all, other)
					}
					count("single", lane.Zip(add, other, layers[i]), "x", "y", name(i))
				}
				combined := all[0]
				for _, f := range all[1:] {
					combined = lane.Zip(add, combined, f)
				}
				for i := range n {
					inputs = append(inputs, name(i))
				}
				count("all", combined, inputs...)
				return
			}
			pair := func(i, j int) {
				count("pair", lane.Zip(add, layers[i], layers[j]), append(inputs, name(i), name(j))...)
			}
			single := func(i int) {
				count("single", lane.Zip(add, layers[i], x), append(inputs, name(i))...)
			}
			for i := 1; i < n; i++ {
				pair(i-1, i)
				// Put a single-layer request between the two pairs that
				// use that layer, including both ends of a closed ring.
				if shape == "interleavedRing" {
					if i == 1 {
						single(0)
					}
					single(i)
				} else if (shape == "interleaved" || shape == "interleavedChains") && i < n-1 {
					single(i)
				}
			}
			if shape == "ring" || shape == "interleavedRing" {
				pair(n-1, 0)
			}
			return
		}
		for i := range n {
			name := fmt.Sprintf("layer%d", i)
			z := lane.CPUInput[[]uint32](v, name)
			switch shape {
			case "one":
				layer := lane.Zip(add, shared, z)
				count("left", lane.Zip(add, a, layer), "a", "x", "y", name)
				count("right", lane.Zip(add, layer, b), "x", "y", name, "b")
			case "both":
				layer := lane.Zip(add, shared, z)
				other := lane.Zip(add, shared, a)
				count("left", lane.Zip(add, other, layer), "x", "y", "a", name)
				count("right", lane.Zip(add, layer, other), "x", "y", name, "a")
			case "triangle":
				// Each pair of queries shares a different operand.
				left := lane.Zip(add, shared, a)
				right := lane.Zip(add, shared, b)
				layer := lane.Zip(add, shared, z)
				count("ab", lane.Zip(add, left, right), "x", "y", "a", "b")
				count("az", lane.Zip(add, left, layer), "x", "y", "a", name)
				count("bz", lane.Zip(add, right, layer), "x", "y", "b", name)
			case "chainFirst", "chainLast", "indirect":
				// Only right uses the chain. Vary declaration order
				// while keeping the queries and their inputs fixed.
				layer := lane.Zip(add, x, z)
				chain := shared
				if shape == "indirect" {
					chain = lane.EachIndex(add, shared)
				}
				var left, right lane.Value[[]uint32]
				if shape == "chainFirst" {
					right = lane.Zip(add, layer, chain)
					left = lane.Zip(add, layer, b)
				} else {
					left = lane.Zip(add, layer, b)
					right = lane.Zip(add, layer, chain)
				}
				count("left", left, "x", name, "b")
				count("right", right, "x", name, "y")
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	checkLengthInputs(t, g, want)
}

func checkLengthInputs(t *testing.T, g program.Graph, want [][]string) {
	t.Helper()
	if len(g.Uses) != len(want) {
		t.Fatalf("got %d lengths, want %d", len(g.Uses), len(want))
	}
	for i, use := range g.Uses {
		var got []string
		for j := range g.Nodes[use.Node].Dependencies {
			got = append(got, g.Nodes[j].Input)
		}
		if !slices.Equal(got, want[i]) {
			t.Fatalf("%s inputs = %v, want %v", use.Name, got, want[i])
		}
	}
}

func TestLengthPrefixes(t *testing.T) {
	// The two results share every prefix. Each prefix adds a fresh
	// input, so retaining all their lists would take quadratic space.
	var names [512]string
	for i := range names {
		names[i] = fmt.Sprintf("x%d", i)
	}
	allocs := func(both bool) float64 {
		return lengthAllocs(t, func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			y := lane.CPUInput[[]uint32](v, "y")
			z := lane.CPUInput[[]uint32](v, "z")
			for _, name := range names {
				x = lane.Zip(add, x, lane.CPUInput[[]uint32](v, name))
				y = lane.Zip(add, y, x)
				z = lane.Zip(add, z, x)
			}
			lane.Now(v, "left", lane.Len(y))
			if both {
				lane.Now(v, "right", lane.Len(z))
			}
		})
	}
	if one, two := allocs(false), allocs(true); two > one*1.5 {
		t.Fatalf("one count took %.0f allocations, two counts took %.0f", one, two)
	}
}

func TestFieldDomain(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		lane.Now(v, "n", lane.Len(lane.Zip(add, x, lane.EachIndex(add, y))))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if p.Words != 0 || b.Bindings() != 0 || len(b.Passes)+len(b.FieldReads)+len(b.FieldUploads) != 0 || p.Usage[0]|p.Usage[1] != 0 {
		t.Fatal(b)
	}
	s, err := p.Explain("n")
	if err != nil || !strings.Contains(s, "Now Len(Zip(x, EachIndex(y)))") || strings.Count(s, "CPU Len") != 1 ||
		!strings.Contains(s, "size only") || !strings.Contains(s, "check against v1") || strings.Contains(s, "pointwise") {
		t.Fatal(s, err)
	}
	explain := explanations(t, fields.Build)
	if s := explain("count"); !strings.Contains(s, "Now Len(Zip(") || strings.Count(s, "CPU Len") != 1 || strings.Contains(s, "field pass") {
		t.Error(s)
	}
	if s := explain("checksum"); !strings.Contains(s, "EachIndex") || !strings.Contains(s, "indexed pointwise") {
		t.Fatal(s)
	}
}

func TestLengthUse(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		pair := lane.Zip(add, x, y)
		n := lane.Len(lane.Zip(add, pair, pair))
		lane.Now(v, "count", n)
		lane.Store(v, "size", n)
		lane.Store(v, "also", n)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	// Both leaves are needed, but only the count is computed and
	// one upload serves both destinations.
	if len(b.Prefix) != 3 || len(b.Uploads) != 1 || p.Words != 1 || len(b.Passes) != 0 {
		t.Fatal(b)
	}
	s, err := p.Explain("count")
	if err != nil || !strings.Contains(s, "Now Len(Zip(Zip(x, y) as v2, v2))") || strings.Contains(s, "pointwise") {
		t.Fatal(s, err)
	}
}

func TestMixedFields(t *testing.T) {
	g, err := program.Link(fields.Build)
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[0]
	if !slices.Equal(b.FieldUploads, []int{3}) || !slices.Equal(b.FieldReads, []int{5}) ||
		!slices.Equal(b.Snapshots, []int{3, 5}) || b.FieldBindings != 3 || len(b.Passes) != 4 ||
		p.Words != 3 || p.Usage[0] != plan.Storage|plan.Copy ||
		len(p.Events[1].FieldUploads)+len(p.Events[2].FieldReads) != 0 {
		t.Fatal(b)
	}
}

func TestSharedPoint(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		x := lane.GPUInput[[]uint32](view, "x")
		pair := lane.Zip(add, x, x)
		probe := view.Child("probe")
		i := lane.CPUInput[uint32](probe, "i")
		lane.Later(probe, "raw", lane.At(x, i))
		lane.Later(probe, "a", lane.At(pair, i))
		lane.Later(probe, "b", lane.At(pair, i))
		lane.Store(probe, "left", lane.At(x, i))
		lane.Store(probe, "right", lane.At(x, i))
	})
	if err != nil {
		t.Fatal(err)
	}
	// A single source selection, one host kernel, one shared return upload.
	// Both destinations and all three delivery capabilities remain distinct.
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Events[1]
	if p.Words != 2 || len(b.Reads) != 1 || !slices.Equal(b.Reads, b.Uploads) ||
		len(b.Suffix) != 1 || len(g.Events[1].Ports) != 5 || len(b.Stores) != 2 {
		t.Fatal(p.Words, b)
	}
	trace, err := p.Explain("a")
	if err != nil || strings.Count(trace, "copy 4 bytes") != 1 ||
		!strings.Contains(trace, "share the same value with view/probe/b") {
		t.Fatal(trace, err)
	}
}

func TestPointScope(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		x := lane.GPUInput[[]uint32](view, "x")
		y := lane.GPUInput[[]uint32](view, "y")
		i := lane.CPUInput[uint32](view, "i")
		j := lane.CPUInput[uint32](view, "j")
		lane.Later(view, "xi", lane.At(x, i))
		lane.Later(view, "xj", lane.At(x, j))
		lane.Later(view, "yi", lane.At(y, i))
		for _, name := range []string{"first", "second"} {
			probe := view.Child(name)
			local := lane.CPUInput[[]uint32](probe, "local")
			// Both x and i are owned by view, but the expression is
			// selected at this probe. Never reuse another event's copy.
			lane.Later(probe, "a", lane.At(lane.Zip(add, x, local), i))
			lane.Later(probe, "b", lane.At(lane.Zip(add, local, x), i))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 12})
	if err != nil {
		t.Fatal(err)
	}
	if p.Words != 5 || len(p.Events[0].Reads) != 3 {
		t.Fatal(p.Words, p.Events[0])
	}
	for _, event := range []int{1, 2} {
		b := p.Events[event]
		if len(b.Reads) != 1 || g.Nodes[b.Reads[0]].Event != event || len(b.Suffix) != 2 {
			t.Fatal(b)
		}
	}
}

// Enumerate every subset of CPU declarations and independently close
// the available device values under Each and Zip.
func TestUploadMinimum(t *testing.T) {
	n := 0
	for devices := range 8 {
		for a := range 4 {
			for b := range 5 {
				for uses := 1; uses < 8; uses++ {
					g, err := program.Link(func(v lane.Event) {
						var nodes []lane.Value[[]uint32]
						for j := range 3 {
							input := lane.CPUInput[[]uint32]
							if devices&(1<<j) != 0 {
								input = lane.GPUInput[[]uint32]
							}
							nodes = append(nodes, input(v, fmt.Sprint(j)))
						}
						nodes = append(nodes, lane.Zip(add, nodes[0], nodes[1]))
						nodes = append(nodes, lane.Each(func(x uint32) uint32 { return x + 1 }, nodes[a]))
						nodes = append(nodes, lane.Zip(add, nodes[2], nodes[b]))
						for j, x := range nodes[3:] {
							if uses&(1<<j) != 0 {
								lane.Store(v, fmt.Sprint(j+3), x)
							}
						}
					})
					if err != nil {
						t.Fatal(err)
					}
					for _, bindings := range []int{2, 3} {
						checkUploads(t, g, devices, a, b, uses, bindings)
						n++
					}
				}
			}
		}
	}
	t.Log(n, "field placements")
}

func checkUploads(t *testing.T, g program.Graph, devices, a, b, uses, bindings int) {
	t.Helper()
	closure := func(have int) int {
		for i, d := range g.Nodes[:6] {
			if d.From >= 0 && have&(1<<d.From) != 0 && (d.Other < 0 || have&(1<<d.Other) != 0) {
				have |= 1 << i
			}
		}
		return have
	}
	ready := closure(7 &^ devices)
	feasible := func(mask int) bool {
		if mask&^ready != 0 {
			return false
		}
		have := 0
		if bindings == 2 {
			// Every pass can read one buffer. Close each input separately.
			for sources := mask | devices; sources != 0; sources &= sources - 1 {
				have |= closure(sources & -sources)
			}
		} else {
			have = closure(mask | devices)
		}
		return have>>3&uses == uses
	}
	best := 7
	for mask := range 1 << 6 {
		if feasible(mask) {
			best = min(best, bits.OnesCount(uint(mask)))
		}
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: bindings, TransferBytes: 4})
	if err != nil {
		if best == 7 && strings.Contains(err.Error(), "storage bindings") {
			return
		}
		t.Fatalf("%d bindings, devices %b operands %d %d outputs %b: want %d uploads, got %v", bindings, devices, a, b, uses, best, err)
	}
	batch := p.Events[0]
	got := 0
	for _, i := range batch.FieldUploads {
		got |= 1 << i
	}
	if !feasible(got) || len(batch.FieldUploads) != best || batch.FieldBindings > bindings {
		t.Fatalf("%d bindings, devices %b operands %d %d outputs %b: got %b want %d uploads", bindings, devices, a, b, uses, got, best)
	}
}

func TestSingleFieldInput(t *testing.T) {
	t.Run("upload shared join", func(t *testing.T) {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[[]uint32](v, "x")
			y := lane.CPUInput[[]uint32](v, "y")
			sum := lane.Zip(add, x, y)
			lane.Store(v, "first", x)
			lane.Store(v, "second", y)
			lane.Store(v, "indexed", lane.EachIndex(add, sum))
			lane.Store(v, "doubled", lane.Zip(add, sum, sum))
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{2, 3} {
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit})
			if err != nil {
				t.Fatal(err)
			}
			want := []int{0, 1}
			if limit == 2 {
				want = append(want, 2)
			}
			if b := p.Events[0]; b.FieldBindings != limit || !slices.Equal(b.FieldUploads, want) {
				t.Fatal(limit, b)
			}
		}
	})
	t.Run("recompute published operand", func(t *testing.T) {
		g, err := program.Link(func(v lane.Event) {
			x := lane.GPUInput[[]uint32](v, "x")
			y := lane.EachIndex(add, x)
			lane.Later(v, "mapped", y)
			lane.Store(v, "sum", lane.Zip(add, y, x))
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if len(b.Passes) != 2 || !slices.Equal(b.FieldReads, []int{1}) ||
			!slices.Equal(b.Passes[1].Inputs, []int{0}) || !slices.Equal(b.Passes[1].Ops, []int{1, 2}) {
			t.Fatal(b)
		}
	})
}

// With one input binding, both maps must read the collective at the
// current index, even if another consumer has already saved either map.
func TestSingleCollectiveInput(t *testing.T) {
	for _, kind := range []string{"Gather", "ScatterMax"} {
		for _, right := range []string{"direct", "mapped", "published"} {
			t.Run(kind+"/"+right, func(t *testing.T) {
				g, err := program.Link(func(v lane.Event) {
					x := lane.GPUInput[[]uint32](v, "x")
					op := lane.Gather
					if kind == "ScatterMax" {
						op = lane.ScatterMax
					}
					c := op(x, x)
					a := lane.EachIndex(add, c)
					lane.Later(v, "left", a)
					b := c
					if right != "direct" {
						b = lane.EachIndex(add, c)
					}
					if right == "published" {
						lane.Later(v, "right", b)
					}
					lane.Store(v, "sum", lane.Zip(add, a, b))
				})
				if err != nil {
					t.Fatal(err)
				}
				p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2})
				if err != nil {
					t.Fatal(err)
				}
				b := p.Events[0]
				reads, ops := []int{2}, []int{2, 3}
				if right != "direct" {
					ops = append(ops, 4)
				}
				if right == "published" {
					reads = append(reads, 3)
				}
				if !slices.Equal(b.FieldReads, reads) || len(b.Passes) != len(reads)+2 || b.Passes[0].Collective(g) != kind {
					t.Fatalf("unexpected publications or passes: %+v", b)
				}
				last := b.Passes[len(b.Passes)-1]
				if !slices.Equal(last.Inputs, []int{1}) || !slices.Equal(last.Ops, ops) {
					t.Fatalf("expected recomputation from the collective: %+v", last)
				}
			})
		}
	}
}

func TestFieldUploadTie(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		x := lane.GPUInput[[]uint32](view, "x")
		step, ready := lane.After(view, "step", x)
		indexed := lane.EachIndex(add, ready)
		y := lane.Zip(add, x, indexed)
		lane.Store(step, "first", y)
		for range 16 {
			y = lane.Zip(add, y, y)
		}
		lane.Store(step, "last", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	// Both ready and indexed cost one upload. The smallest device side
	// uploads indexed once for both stores and keeps x on the device.
	if got := p.Events[1].FieldUploads; !slices.Equal(got, []int{2}) {
		t.Fatalf("uploads %v, want only indexed (v2)", got)
	}
}

// BenchmarkFieldPlan measures planning and verification with one ready
// operand shared by every operation in a device expression.
func BenchmarkFieldPlan(b *testing.B) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.EachIndex(add, lane.CPUInput[[]uint32](v, "y"))
		for range 256 {
			x = lane.Zip(add, x, y)
		}
		lane.Store(v, "output", x)
	})
	if err != nil {
		b.Fatal(err)
	}
	limits := plan.Limits{StorageBuffers: 8, TransferBytes: 4096}
	b.ReportAllocs()
	for b.Loop() {
		p, err := plan.Direct(g, limits)
		if err != nil {
			b.Fatal(err)
		}
		if batch := p.Events[0]; len(batch.FieldUploads) != 1 || len(batch.Passes) != 1 {
			b.Fatal(batch)
		}
	}
}

func TestFieldPasses(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "input")
		for i := range 16 {
			x = lane.Zip(add, x, lane.GPUInput[[]uint32](v, fmt.Sprint(i)))
		}
		lane.Later(v, "out", x)
		lane.Store(v, "saved", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	for k := 1; k <= 18; k++ {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: k})
		if k < 3 {
			if err == nil || !strings.Contains(err.Error(), "3 storage bindings") {
				t.Fatal(k, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if b.FieldBindings != k || len(b.Passes) != 1+(16+k-3)/(k-2) {
			t.Fatal(k, b)
		}
	}
}

func TestFieldEvidence(t *testing.T) {
	g, err := program.Link(fields.Build)
	if err != nil {
		t.Fatal(err)
	}
	limits := plan.Limits{StorageBuffers: 3, TransferBytes: 8}
	p, err := plan.Direct(g, limits)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, yes, no string }{
		{"", "4*len(v34) transfer bytes", "pass 0"},
		{"view/inspect/sample", "read back 4*len(v5) bytes once per view", "v34"},
		{"words", "share the same snapshot", "v34"},
		{"changes", "Now", "upload"},
		{"target", "upload 4*len(v3) bytes", "read back 4*len(v5)"},
		{"view/probe/sample", "copy 4 bytes", "field pass"},
	} {
		explanation, err := p.Explain(tc.name)
		if err != nil || !strings.Contains(explanation, tc.yes) || strings.Contains(explanation, tc.no) {
			t.Fatal(tc.name, err, explanation)
		}
	}
	for i, mutate := range []func(*plan.Batch){
		func(b *plan.Batch) { b.Fields = b.Fields[:len(b.Fields)-1] },
		func(b *plan.Batch) { b.Passes = append(b.Passes, b.Passes[0]) },
		func(b *plan.Batch) { b.Passes[0].Ops = append(b.Passes[0].Ops, b.Passes[0].Root) },
		func(b *plan.Batch) { b.Passes[0].Ops[0] = -1 },
		func(b *plan.Batch) { b.Passes[0].Ops[0] = len(g.Nodes) },
		func(b *plan.Batch) { b.Passes[0].Inputs = b.Passes[0].Inputs[1:] },
		func(b *plan.Batch) { b.Passes[0].Inputs[0] = b.Passes[0].Root },
		func(b *plan.Batch) { b.FieldUploads = []int{5} },
		func(b *plan.Batch) { b.FieldUploads = nil },
		func(b *plan.Batch) { b.Passes[0].Ops = b.Passes[0].Ops[1:] },
		func(b *plan.Batch) { b.Passes[0].Root = 4 },
		func(b *plan.Batch) { b.Passes = b.Passes[:len(b.Passes)-1] },
		func(b *plan.Batch) { b.FieldReads = []int{4} },
		func(b *plan.Batch) { b.FieldBindings = 4 },
	} {
		bad, err := plan.Direct(g, limits)
		if err != nil {
			t.Fatal(err)
		}
		mutate(&bad.Events[0])
		if bad.VerifyStages() == nil {
			t.Fatalf("accepted invalid schedule %d", i)
		}
	}
}

func TestFieldPassOutput(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		data := lane.CPUInput[[]uint32](v, "data")
		lane.Store(v, "dst", data)
		child, ready := lane.After(v, "save", data)
		lane.Store(child, "dst", ready)
	})
	if err != nil {
		t.Fatal(err)
	}
	for event := range g.Events {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2})
		if err != nil {
			t.Fatal(err)
		}
		b := &p.Events[event]
		// Replace the upload with a pass that claims to define the input.
		// A source has no operand. A guard would bypass its saved snapshot.
		id := b.FieldUploads[0]
		root := g.Nodes[id].From
		b.FieldUploads = nil
		if root >= 0 {
			b.FieldUploads = []int{root}
		}
		pass := plan.FieldPass{Output: id, Root: root, Inputs: b.FieldUploads}
		b.Passes = slices.Insert(b.Passes, 0, pass)
		if p.VerifyStages() == nil {
			t.Errorf("%s accepted a field pass defining input v%d", g.Path(event), id)
		}
	}
}

func TestFieldPassBindings(t *testing.T) {
	for _, mode := range []string{"fused", "materialized"} {
		t.Run(mode, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.GPUInput[[]uint32](v, "x")
				a := lane.Zip(add, x, x)
				b := lane.Zip(add, a, x)
				if mode == "materialized" {
					lane.Later(v, "saved", a)
				}
				lane.Later(v, "out", lane.Zip(add, b, a))
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3})
			if err != nil {
				t.Fatal(err)
			}
			passes := p.Events[0].Passes
			last := &passes[len(passes)-1]
			a := g.Nodes[last.Root].Other
			if slices.Contains(last.Inputs, a) != (mode == "materialized") {
				t.Fatalf("unexpected binding for v%d in %+v", a, last)
			}
			// Both b and the root use a. Defining it again between the two
			// uses conflicts with either a local or a load from the first pass.
			last.Ops = slices.Insert(last.Ops, len(last.Ops)-1, a)
			if p.VerifyStages() == nil {
				t.Fatal("accepted two definitions of the same field word")
			}
		})
	}
}

func TestFieldLimits(t *testing.T) {
	t.Run("distinct collectives of one source", func(t *testing.T) {
		g, err := program.Link(func(root lane.Event) {
			v := root.Child("stage\tA")
			x := lane.GPUInput[[]uint32](v, "x")
			a := lane.EachIndex(add, lane.Gather(x, x))
			b := lane.EachIndex(add, lane.ScatterMax(x, x))
			lane.Later(v, "left", a)
			lane.Later(v, "right", b)
			lane.Store(v, "sum", lane.Zip(add, a, b))
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := plan.Direct(g, plan.Limits{StorageBuffers: 2}); err == nil ||
			!strings.Contains(err.Error(), `view/stage\tA`) || !strings.Contains(err.Error(), "3 storage bindings") {
			t.Fatal("two collective results need distinct inputs", err)
		}
		if _, err := plan.Direct(g, plan.Limits{StorageBuffers: 3}); err != nil {
			t.Fatal(err)
		}
	})
	g, err := program.Link(func(v lane.Event) {
		a := lane.GPUInput[[]uint32](v, "a")
		b := lane.GPUInput[[]uint32](v, "b")
		x, y := lane.Zip(add, a, b), lane.Zip(add, b, a)
		lane.Store(v, "out", lane.Zip(add, x, y))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3})
	if err != nil || len(p.Events[0].Passes) != 1 {
		t.Fatal("expected one fused group", err)
	}
	nested, err := program.Link(func(v lane.Event) {
		a := lane.GPUInput[[]uint32](v, "a")
		b := lane.GPUInput[[]uint32](v, "b")
		pair := lane.Zip(add, a, b)
		lane.Store(v, "out", lane.Each(func(x uint32) uint32 { return x + 1 }, pair))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Direct(nested, plan.Limits{StorageBuffers: 2}); err == nil || !strings.Contains(err.Error(), "3 storage bindings") {
		t.Fatal("inner binary group cannot fit", err)
	}
	for _, cpu := range []bool{true, false} {
		g, err := program.Link(func(v lane.Event) {
			a := lane.GPUInput[[]uint32](v, "a")
			b := lane.GPUInput[[]uint32](v, "b")
			x := lane.Zip(add, a, b)
			if cpu {
				x = lane.CPUInput[[]uint32](v, "c")
			} else {
				x = lane.Zip(add, x, a)
			}
			lane.Store(v, "out", x)
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := plan.Direct(g, plan.Limits{StorageBuffers: 1}); err == nil {
			t.Fatal("a pass requires at least two bindings")
		}
	}
}

func TestFieldParameters(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		a := lane.CPUInput[uint32](v, "a")
		y := lane.EachWith(add, x, a)
		lane.Store(v, "next", lane.EachWith(add, y, a))
		lane.Store(v, "scalar", lane.Map2(add, lane.GPUInput[uint32](v, "s"), a))
		child := v.Child("draw")
		lane.Store(child, "vertices", lane.Scan(y))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 4, TransferBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	if p.Words != 2 || p.Cost != 2 || p.Events[0].FieldBindings != 3 || p.Events[1].FieldBindings != 4 {
		t.Fatal(p.Explain(""))
	}
	for _, b := range p.Events {
		if !slices.Equal(b.Uploads, []int{1}) || len(b.Passes) != 1 {
			t.Fatal(b)
		}
	}
}

func TestFieldParameterConsumers(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		d := lane.CPUInput[uint32](v, "delta")
		y := lane.EachWith(add, x, d)
		lane.Now(v, "count", lane.Len(y))
		i := lane.CPUInput[uint32](v, "index")
		lane.Later(v, "raw", lane.At(x, i))
		lane.Later(v, "adjusted", lane.At(y, i))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{TransferBytes: 4})
	if err != nil || p.Words != 1 || p.Usage[0] != plan.Copy || len(p.Events[0].Uploads) != 0 {
		t.Fatal(p.Words, err)
	}
	for _, key := range []string{"count", "adjusted"} {
		s, err := p.Explain(key)
		if err != nil || strings.Contains(s, "upload") || strings.Contains(s, "view/delta") != (key == "adjusted") {
			t.Fatal(s, err)
		}
	}
}

func TestFieldParameterCut(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		d := lane.CPUInput[uint32](v, "delta")
		lane.Store(v, "values", lane.EachWith(add, x, d))
		s := lane.GPUInput[uint32](v, "s")
		y := lane.Map2(add, s, d)
		// Returning y or s costs one word. A single unit for CPU
		// execution breaks this tie only if the field upload is shared.
		lane.Cost(y, 1, 0)
		lane.Later(v, "sum", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 3, TransferBytes: 4})
	if err != nil || p.Words != 2 || p.Cost != 2 || !p.Device[g.Uses[1].Node] {
		t.Fatal(p.Cost, err)
	}
	for _, key := range []string{"values", "sum", ""} {
		s, err := p.Explain(key)
		if err != nil || strings.Count(s, "upload v1 once per view in word 0") != 1 {
			t.Fatal(s, err)
		}
	}
	for _, limit := range []plan.Limits{{StorageBuffers: 2, TransferBytes: 4}, {StorageBuffers: 3, TransferBytes: 3}} {
		if _, err := plan.Direct(g, limit); err == nil {
			t.Error("accepted undersized target", limit)
		}
	}
	for _, n := range []int{-1, 0, 2} {
		p.Events[0].Parameters = n
		if err := p.VerifyStages(); err == nil {
			t.Errorf("accepted %d parameters", n)
		}
	}
}

func TestFieldParameterSplits(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		d := lane.CPUInput[uint32](v, "delta")
		lane.Store(v, "values", lane.Zip(add, x, lane.EachWith(add, y, d)))
		lane.Store(v, "scan", lane.Scan(lane.EachWith(add, x, d)))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{3, 4} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit, TransferBytes: 4})
		if err != nil {
			t.Fatal(err)
		}
		if b := p.Events[0]; p.Words != 1 || len(b.Passes) != 2*(5-limit) || b.FieldBindings != limit || b.Bindings() != 0 {
			t.Fatal(b)
		}
	}
}

func TestFieldParameterUpload(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		d := lane.CPUInput[uint32](v, "delta")
		lane.Store(v, "left", lane.EachWith(add, x, d))
		lane.Store(v, "right", lane.EachWith(add, x, d))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{2, 3} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: limit, TransferBytes: 4})
		if err != nil {
			t.Fatal(err)
		}
		b := p.Events[0]
		if len(b.FieldUploads) != 4-limit || p.Words != limit-2 || b.FieldBindings != limit {
			t.Fatal(b)
		}
	}
}
