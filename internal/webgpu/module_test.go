// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu_test

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
	"code.hybscloud.com/lane/internal/webgpu"
)

// A press consumes two inherited words. Its own batch has no observer
// until a detail request arrives, even though the press has results.
func mixed(t testing.TB) plan.Plan {
	t.Helper()
	g, err := program.Link(func(view lane.Event) {
		x := lane.GPUInput[uint32](view, "x")
		y := lane.GPUInput[bool](view, "y")
		lane.Later(view, "first", x)
		press := view.Child("press")
		lane.Later(press, "first", x)
		lane.Later(press, "second", y)
		z := lane.GPUInput[uint32](press, "z")
		lane.Later(press.Child("detail"), "third", z)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func moduleText(p plan.Plan) string {
	return string(webgpu.Options{}.Module(p))
}

func TestStaticDelivery(t *testing.T) {
	js := moduleText(mixed(t))
	for _, fragment := range []string{
		`[{binding: 0, resource: {buffer: inputs["x"], size: 4}}, {binding: 1, resource: {buffer: inputs["y"], size: 4}}]`,
		`single("first", batch0, 0`,
		`request(results, "second", batch0, 1)`,
		`batch1.catch(`,
		`single("third", batch1, 0`,
	} {
		if !strings.Contains(js, fragment) {
			t.Errorf("missing %q", fragment)
		}
	}
	for _, fragment := range []string{"new Map(", "occurrence([", "batch0.catch(", "turn.then(", "inputs.map(", "noResult"} {
		if strings.Contains(js, fragment) {
			t.Errorf("unexpected %q", fragment)
		}
	}
}

func TestReadyDelivery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		count := lane.CPUInput[uint32](v, "count")
		lane.Later(v, "total", count)
		lane.Later(v, "again", count)
		lane.Later(v.Child("press"), "answer", count)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Count(js, "Promise.resolve(") != 1 || strings.Contains(js, "Promise.resolve([") ||
		strings.Contains(js, "batch.then(") || strings.Contains(js, ".slice()") {
		t.Fatal("ready deliveries need one scheduling promise and no batch", js)
	}
	for _, want := range []string{
		`requestReady(results, "total", v0)`,
		`requestReady(results, "again", v0)`,
		`singleReady("answer", v0`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestCancellationByPort(t *testing.T) {
	for _, tc := range []struct {
		group string
		named int
	}{
		{"none", 2},
		{"ready", 1},
		{"pending", 1},
		{"both", 0},
	} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[uint32](v, "x")
			y := lane.GPUInput[uint32](v, "y")
			lane.Now(v, "current", x)
			lane.Later(v, "ready", x)
			lane.Later(v.Child("press"), "answer", y)
			if tc.group != "none" {
				// The last sibling can change how earlier callers cancel.
				c := v.Child("pair")
				lane.Now(c, "key", x)
				a, b := x, y
				if tc.group == "ready" {
					b = x
				} else if tc.group == "pending" {
					a = y
				}
				lane.Later(c, "first", a)
				lane.Later(c, "second", b)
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
		helpers, handlers, found := strings.Cut(js, "export async function create(")
		// A retained cancel function must not capture the environment
		// that also owns admission and the parent's private snapshots.
		if !found || strings.Contains(handlers, "occurrence(results, name =>") {
			t.Errorf("%s: expected cancellation outside the event", tc.group)
		}
		if got := strings.Count(js, "if (port !== name || !pending) return false;"); got != tc.named {
			t.Errorf("%s: %d helpers check the name, want %d", tc.group, got, tc.named)
		}
		for part, want := range map[string]bool{
			`name => name === "ready" && cancel1()`: tc.group == "ready" || tc.group == "both",
			"port => port === name && cancel()":     tc.group == "pending" || tc.group == "both",
			`case "first": return cancel1();`:       tc.group != "none",
			`case "second": return cancel2();`:      tc.group != "none",
		} {
			if strings.Contains(helpers, part) != want {
				t.Errorf("%s: expected %q present=%t", tc.group, part, want)
			}
		}
	}
}

func TestWideCancellation(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		lane.Now(v, "now", x)
		for i := range 4096 {
			lane.Later(v, strconv.Itoa(i), x)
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
	for _, part := range []string{`cancelPorts0([cancel1, cancel2,`, `case "4095": return ports[4095]();`} {
		if !strings.Contains(js, part) {
			t.Errorf("missing %q", part)
		}
	}
}

func TestChildInputs(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		x := lane.GPUInput[uint32](view, "x")
		data := lane.GPUInput[[]uint32](view, "data")
		confirm, ready := lane.After(view, "confirm", x)
		lane.CPUInput[bool](confirm, "unused")
		lane.Now(confirm, "id", ready)
		lane.Store(view.Child("export"), "out", data)
		pick, _ := lane.After(view, "pick", x)
		lane.Later(pick, "id", lane.At(data, lane.CPUInput[uint32](pick, "index")))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	for _, options := range []webgpu.Options{{}, {SerialPipelines: true}} {
		js := string(options.Module(p))
		// Only export and pick read caller bindings. The latter must
		// pass admission before preparing its input object.
		const fallback = "inputs ??= {};"
		confirm, rest, ok := strings.Cut(js, `case "export":`)
		if !ok || strings.Contains(confirm, "child(name, inputs = {})") || strings.Contains(confirm, fallback) {
			t.Fatal("inherited values should need no input object")
		}
		export, pick, ok := strings.Cut(rest, "view/pick is not ready")
		if !ok || strings.Count(export, fallback) != 1 || strings.Count(pick, fallback) != 1 {
			t.Fatal("expected defaults for the destination and the admitted index")
		}
	}
}

func TestLargeChildDispatcher(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		for i := range 128 {
			child := view.Child("panel" + strconv.Itoa(i))
			x := lane.CPUInput[[]uint32](child, "x")
			for range 64 {
				x = lane.Scan(x)
			}
			lane.Now(child, "result", x)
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
	if !strings.Contains(js, `case "panel0": {`) || !strings.Contains(js, `case "panel127": return (inputs => {`) {
		t.Fatalf("expected a bounded inline dispatcher for %d bytes of source", len(js))
	}
}

func TestDeepChildDispatcher(t *testing.T) {
	// Declare inputs after their consumers' events. Only one root word
	// crosses the long path. A later stretch needs many distinct words.
	g, err := program.Link(func(view lane.Event) {
		deep := view
		for range 512 {
			deep = deep.Child("next")
		}
		x := lane.CPUInput[uint32](view, "x")
		lane.Now(deep, "answer", x)
		lane.Now(deep, "again", x)
		lane.Now(deep, "local", lane.CPUInput[uint32](deep, "input"))
		wide := deep
		for range 64 {
			wide = wide.Child("wide")
		}
		for i := range 257 {
			name := strconv.Itoa(i)
			lane.Now(wide, name, lane.CPUInput[uint32](deep, name))
		}
		lane.Now(view.Child("other"), "answer", lane.CPUInput[uint32](view, "otherValue"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if !strings.Contains(js, "(inputs, v0) {") || strings.Contains(js, "(inputs, v0, v0") {
		t.Fatal("expected a single inherited word across the long path")
	}
	if !strings.Contains(js, "(inputs, {v2, v3, ") {
		t.Fatal("expected bounded call arity for the wide capture")
	}
}

func TestDeepChildFields(t *testing.T) {
	g, err := program.Link(func(view lane.Event) {
		data := lane.GPUInput[[]uint32](view, "data")
		labels := lane.CPUInput[[]uint32](view, "labels")
		seed := lane.CPUInput[uint32](view, "seed")
		scaled := lane.EachWith(projectParam, labels, seed)
		child := view
		for range 64 {
			child = child.Child("next")
		}
		local := lane.CPUInput[[]uint32](child, "local")
		lane.Now(child, "size", lane.Len(lane.Zip(projectParam, data, local)))
		lane.Now(child, "values", lane.Zip(projectParam, scaled, local))
		lane.Store(child, "out", seed)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	// The device input supplies only a count. The fused CPU loop also
	// needs the words and its parameter, shared with the store.
	found := false
	for line := range strings.Lines(moduleText(p)) {
		if !strings.HasPrefix(line, "  function child") {
			continue
		}
		found = true
		if strings.Contains(line, "v0") || !strings.Contains(line, "n0") ||
			!strings.Contains(line, "v1") || !strings.Contains(line, "n1") || strings.Count(line, "v2") != 1 {
			t.Errorf("unexpected captures: %s", line)
		}
	}
	if !found {
		t.Fatal("expected an out-of-line child handler")
	}
}

func TestAdmissionReactions(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[bool](v, "y")
		c, a := lane.After(v, "pair", x)
		b := lane.Require(c, y)
		lane.Now(c, "a", a)
		lane.Now(c, "b", b)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if p.Words != 2 || strings.Count(js, "batch0.then(") != 1 || strings.Contains(js, "batch0.catch(") ||
		!strings.Contains(js, "v2 = a[0]; v3 = a[1];") ||
		strings.Count(js, "is not ready") != 1 || strings.Contains(js, "Promise.all([batch0") {
		t.Fatal("expected one shared publication and one admission check", js)
	}
}

func TestAdmissionOrder(t *testing.T) {
	// Both scalars share one batch. Independent downloads between them
	// must keep their first-use order even with unused projections.
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		c, _ := lane.After(v, "inspect", x)
		for i := range 16 {
			lane.Require(c, lane.GPUInput[[]uint32](v, strconv.Itoa(i)))
		}
		lane.Now(c, "second", lane.Require(c, y))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	names := []string{"batch0"}
	for i := range 16 {
		names = append(names, "snapshot"+strconv.Itoa(3+2*i))
	}
	for _, name := range names {
		if strings.Contains(js, name+".catch(") {
			t.Errorf("admission already observes %s", name)
		}
	}
	if !strings.Contains(js, "Promise.all(["+strings.Join(names, ", ")+"]).then(a => { v35 = a[0][1]; })") ||
		!strings.Contains(js, "if (v35 === undefined)") || strings.Contains(js, "let v2;") {
		t.Fatal("wrong publication order or slot", js)
	}
}

func TestAdmissionBindings(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "data")
		y := lane.CPUInput[uint32](v, "seed")
		c, field := lane.After(v, "count", x)
		nested := c.Child("nested")
		// The required count still runs after the download succeeds,
		// even when the nested child never reads it.
		lane.Require(nested, lane.Len(field))
		lane.Now(nested, "key", lane.Require(c, y))
		// Both publications still gate entry. Neither value escapes the join.
		wait, pending := lane.After(v, "wait", x)
		lane.Require(wait, lane.GPUInput[[]uint32](v, "other"))
		ready := lane.Require(wait, y)
		lane.Now(wait, "answer", lane.CPUInput[uint32](wait, "input"))
		// Forwarding a requirement alone must not retain the field.
		next, forwarded := lane.After(wait, "next", pending)
		lane.Require(next, ready)
		lane.Require(next.Child("leaf"), forwarded)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// The two fields below gate entry, but no result needs their
	// words. Mapping and its failures still belong to the publication.
	if !strings.Contains(js, "staging.getMappedRange()") || strings.Contains(js, "new Uint32Array(") ||
		strings.Contains(js, "new DataView(") {
		t.Error("admission should check the mapped range without decoding the fields")
	}
	for _, want := range []string{
		"const v3 = n0;", "const v5 = v1;", "snapshot0.then(() => { admitted2 = true; })",
		"Promise.all([snapshot0, snapshot7]).then(() => { admitted6 = true; })",
		"if (!admitted6)", "if (!admitted2)",
		`ready3["next"] = Promise.resolve();`, `ready4["leaf"] = Promise.resolve();`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, unused := range []string{"let v2;", "const v4 =", "let v6;", "let v8;", "const v9 =", "const v11 ="} {
		if strings.Contains(js, unused) {
			t.Errorf("unexpected binding %q", unused)
		}
	}
}

func TestWordReads(t *testing.T) {
	for _, tc := range []struct {
		name            string
		words, bindings int
		mapBytes        string
		direct, store   bool
	}{
		{"selection", 0, 8, "4", true, false},
		{"packed with dispatch", 1, 8, "8", false, false},
		{"packed with store", 0, 8, "4", false, true},
		{"separate from stages", 2, 2, "4", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				ids := lane.GPUInput[[]uint32](v, "ids")
				index := lane.CPUInput[uint32](v, "index")
				lane.Later(v, "id", lane.At(ids, index))
				for _, name := range []string{"x", "y"}[:tc.words] {
					lane.Later(v, name, lane.GPUInput[uint32](v, "in-"+name))
				}
				if tc.store {
					lane.Store(v, "dest", lane.GPUInput[uint32](v, "src"))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: tc.bindings, TransferBytes: 16})
			if err != nil {
				t.Fatal(err)
			}
			js := moduleText(p)
			if !strings.Contains(js, "device.limits.maxBufferSize < "+tc.mapBytes+")") {
				t.Errorf("expected a %s-byte readback limit check", tc.mapBytes)
			}
			if !tc.direct && (strings.Contains(js, "if (pipeline)") || strings.Contains(js, "if (size)") || strings.Contains(js, "if (!size)")) {
				t.Error("every packed call dispatches and maps, even when the shader only stores")
			}
			if tc.direct {
				if strings.Count(js, "gpu.readWord(v0, v1)") != 1 || strings.Contains(js, "gpu.submit(") ||
					strings.Contains(js, "reads.length") || !strings.Contains(js, "return [data.getUint32(0, true)]") {
					t.Error("expected a single word copy with a fixed decoder")
				}
			} else if tc.store {
				if strings.Contains(js, "output = device.createBuffer") ||
					!strings.Contains(js, "encoder.copyBufferToBuffer(reads[i], 4 * reads[i + 1], staging, offset, 4)") ||
					!strings.Contains(js, "return [data.getUint32(0, true), stores[0]]") {
					t.Error("the selection starts at byte zero and the store adds only a receipt")
				}
			} else if strings.Contains(js, "readWord") || !strings.Contains(js, "gpu.submit(pipeline0,") ||
				!strings.Contains(js, "encoder.copyBufferToBuffer(output, 0, staging, 0, prefix)") ||
				!strings.Contains(js, "data.getUint32(4, true)") || !strings.Contains(js, `request(results, "id", batch0, 1)`) {
				t.Error("expected the selected word in slot 1 after the scalar output")
			}
		})
	}
}

// The word reader and the packed reader can each have just one source
// kind even when the module as a whole uses both.
func TestSelectionSources(t *testing.T) {
	type source func(lane.Event, string) lane.Value[[]uint32]
	buffer := lane.GPUInput[[]uint32]
	for _, tc := range []struct {
		name         string
		word, packed source
		textures     int
	}{
		{"texture word", lane.Texture, buffer, 1},
		{"packed textures", buffer, lane.Texture, 1},
		{"both textures", lane.Texture, lane.Texture, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				word := tc.word(v, "field")
				lane.Later(v, "first", lane.At(word, lane.CPUInput[uint32](v, "i")))
				c := v.Child("pair")
				pair := tc.packed(c, "field")
				lane.Later(c, "first", lane.At(pair, lane.CPUInput[uint32](c, "i")))
				lane.Later(c, "second", lane.At(pair, lane.CPUInput[uint32](c, "j")))
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			js := moduleText(p)
			if strings.Contains(js, "if (texture)") || strings.Contains(js, "reads[i + 2]") ||
				!strings.Contains(js, "gpu.readWord(v0, v1)") || !strings.Contains(js, "[v3, v4, v3, v6]") ||
				!strings.Contains(js, "i += 2, offset += 4") {
				t.Error("a fixed source kind should require no tag or runtime choice")
			}
			if strings.Count(js, "copyTextureToBuffer(") != tc.textures || strings.Count(js, "copyBufferToBuffer(") != 2-tc.textures {
				t.Error("unexpected set of copy operations")
			}
		})
	}
}

func TestReadbackLayouts(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		// A selected word follows the float in the same map. The staged
		// pass below has the same layout with a scalar in its place.
		for _, e := range []lane.Event{v, v.Child("pair")} {
			x := lane.GPUInput[float32](e, "x")
			ids := lane.GPUInput[[]uint32](e, "ids")
			lane.Later(e, "value", x)
			lane.Later(e, "id", lane.At(ids, lane.CPUInput[uint32](e, "index")))
			lane.Store(e, "left", x)
			if e != v {
				lane.Store(e, "right", x)
			}
		}
		for _, name := range []string{"staged", "plain"} {
			e := v.Child(name)
			x := lane.GPUInput[float32](e, "x")
			y := lane.GPUInput[uint32](e, "y")
			lane.Later(e, "value", x)
			lane.Later(e, "id", y)
			if name == "staged" {
				lane.Store(e, "left", x)
				lane.Store(e, "right", y)
			}
		}
		e := v.Child("flag")
		x := lane.GPUInput[bool](e, "x")
		lane.Later(e, "value", x)
		lane.Later(e, "id", lane.GPUInput[uint32](e, "y"))
		lane.Store(e, "left", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 4, TransferBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Events[2].Stages) != 2 || len(p.Events[2].Stages[0].Stores) != 1 {
		t.Fatal("expected one receipt in each pass", p.Events[2])
	}
	for _, options := range []webgpu.Options{{}, {SerialPipelines: true}} {
		js := string(options.Module(p))
		if strings.Count(js, "\nfunction unpack") != 4 || strings.Contains(js, "data => [") || strings.Contains(js, ".concat(stores)") {
			t.Fatal("expected one static decoder per layout and one result array per map")
		}
		const words = "data.getFloat32(0, true), data.getUint32(4, true)"
		for _, part := range []string{
			"return [" + words + ", stores[0]]",
			"return [" + words + ", stores[0], stores[1]]",
			"return [" + words + "]",
			"return [data.getUint32(0, true) !== 0, data.getUint32(4, true), stores[0]]",
			"], 8, unpack0, 4, [v",
			"offset = prefix; offset < size; i += 2, offset += 4",
			"], 0, 8, unpack0)",
		} {
			if !strings.Contains(js, part) {
				t.Errorf("missing %q", part)
			}
		}
	}
}

func TestReadbackLimit(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		ids := lane.GPUInput[[]uint32](v, "ids")
		pair := v.Child("pair")
		for _, event := range []lane.Event{v, pair, v.Child("single")} {
			lane.Later(event, "id", lane.At(ids, lane.CPUInput[uint32](event, "i")))
		}
		lane.Later(pair, "other", lane.At(ids, lane.CPUInput[uint32](pair, "j")))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	const check = "device.limits.maxBufferSize < "
	if strings.Count(js, check) != 1 || !strings.Contains(js, check+"8)") {
		t.Fatal("expected one limit check for the largest map")
	}
	if !strings.Contains(js, "function submit(size, decode, reads)") ||
		!strings.Contains(js, "gpu.submit(8, unpack0, [v") || strings.Contains(js, "reads?.length") {
		t.Error("a group of selections needs only the map and its reads")
	}
}

// The parent skips uploads, the float store skips reads, and the GPU
// store skips both. Single words use a separate signature.
func TestMixedSubmission(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		i := lane.CPUInput[uint32](v, "index")
		lane.Later(v, "id", lane.At(lane.GPUInput[[]uint32](v, "ids"), i))
		lane.Later(v, "pixel", lane.At(lane.Texture(v, "image"), i))
		c := v.Child("copy")
		lane.Store(c, "dest", lane.CPUInput[float32](c, "src"))
		d := v.Child("device")
		lane.Store(d, "out", lane.GPUInput[uint32](d, "src"))
		a, b := v.Child("word"), v.Child("texel")
		lane.Later(a, "id", lane.At(lane.GPUInput[[]uint32](a, "ids"), i))
		lane.Later(b, "id", lane.At(lane.Texture(b, "image"), i))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Contains(js, "output = device.createBuffer") || strings.Contains(js, "reads?.length") {
		t.Error("no event reads back a scalar shader output")
	}
	if strings.Count(js, "gpu.readWord(") != 2 || strings.Count(js, ", v0, true)") != 1 {
		t.Error("only the texture word needs the trailing tag")
	}
	if strings.Contains(js, "if (pack)") || strings.Contains(js, "data.setUint32(i * 4") {
		t.Error("the only upload has a float writer")
	}
	for _, part := range []string{
		"function submit(pipeline, entries, size, decode, uploads, reads, stores, pack)",
		"if (pipeline) {\n          for (const {binding, resource: {buffer}} of entries)",
		"if (uploads) {\n            upload = device.createBuffer",
		"if (size) staging", "if (size) return staging", "if (!size) return stores",
		"gpu.submit(null, null, 8, unpack0, null, [v1, v0, v3, v0])",
		"offset = 0; offset < size; i += 2, offset += 4",
		"if (i >= 2)",
		"readWord(source, index, texture)",
		"if (texture)",
		`], null, [inputs["dest"]], pack1)`,
		`], 0, null, null, null, [inputs["out"]])`,
	} {
		if !strings.Contains(js, part) {
			t.Errorf("missing %q", part)
		}
	}
}

func TestDispatchGuards(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			lane.Later(v, "answer", lane.GPUInput[uint32](v, "x"))
			lane.Store(v, "copy", lane.CPUInput[float32](v, "a"))
			if mixed {
				put := v.Child("put")
				lane.Store(put, "dest", lane.CPUInput[uint32](put, "b"))
				get := v.Child("get")
				lane.Later(get, "value", lane.GPUInput[uint32](get, "y"))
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
		for _, guard := range []string{"if (size)", "if (!size)", "if (output)", "if (stores)", "if (uploads)", "if (pack)"} {
			if strings.Contains(js, guard) != mixed {
				t.Errorf("mixed=%t: unexpected selection of %q", mixed, guard)
			}
		}
	}
}

func TestSelectionOrder(t *testing.T) {
	for _, tc := range []struct {
		parent, child string
		condition     string
		args          string
	}{
		{"ttb", "tt", "i < 4", "[v2, v0, v4, v0, v6, v0]"},
		{"bt", "btt", "i >= 2", "[v2, v0, v4, v0]"},
		{"bt", "bbt", "reads[i + 2]", "[v2, v0, 0, v4, v0, 1]"},
		{"tb", "bt", "reads[i + 2]", "[v2, v0, 1, v4, v0, 0]"},
		{"btb", "bb", "reads[i + 2]", "[v2, v0, 0, v4, v0, 1, v6, v0, 0]"},
	} {
		t.Run(tc.parent+"/"+tc.child, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				i := lane.CPUInput[uint32](v, "index")
				// Only the parent's selections follow a scalar output.
				lane.Later(v, "value", lane.GPUInput[uint32](v, "scalar"))
				selectWords := func(e lane.Event, order string) {
					for j, kind := range order {
						input := lane.GPUInput[[]uint32]
						if kind == 't' {
							input = lane.Texture
						}
						name := strconv.Itoa(j)
						lane.Later(e, "pick"+name, lane.At(input(e, "field"+name), i))
					}
				}
				selectWords(v, tc.parent)
				selectWords(v.Child("next"), tc.child)
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			js := moduleText(p)
			stride := "2"
			if tc.condition == "reads[i + 2]" {
				stride = "3"
			}
			for _, part := range []string{"if (" + tc.condition + ")", "i += " + stride + ", offset += 4", ", 4, " + tc.args} {
				if !strings.Contains(js, part) {
					t.Errorf("missing %q", part)
				}
			}
		})
	}
}

func TestEncodedNames(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[bool](v, "ready\t\"\\")
		lane.Now(v, "id <α>\u2028", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// The property keeps the original name. Only the diagnostic shows
	// the escapes after JavaScript evaluates its string literal.
	message := strconv.Quote(`missing or invalid input view/ready\t\"\\ (expected boolean)`)
	if !strings.Contains(js, `inputs["ready\t\"\\"]`) ||
		!strings.Contains(js, message) ||
		!strings.Contains(js, `results["id \u003cα\u003e\u2028"]`) {
		t.Fatal(js)
	}
}

func TestStagedStores(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		child := v.Child("save")
		lane.Store(child, "left", x)
		lane.Store(child, "right", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if strings.Count(js, ".put(") != 1 || !strings.Contains(js, "[target1, target2]") || !strings.Contains(js, "done1") {
		t.Fatal(js)
	}
	if !strings.Contains(js, ".mapAsync(") || strings.Contains(js, "async function read(") {
		t.Error("only the parent reads back a word")
	}
	// Both stores wait for the parent's word. A rejected upload already
	// prevents the dispatch through that promise chain.
	if strings.Contains(js, "const refused") || strings.Contains(js, "let submitted") || strings.Contains(js, "let written") {
		t.Error("delayed stores retained synchronous submission tracking")
	}
}

func TestResidentTransfers(t *testing.T) {
	for _, tc := range []struct {
		name         string
		upload, read bool
	}{
		{"device", false, false},
		{"upload", true, false},
		{"readback", false, true},
		{"both", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.GPUInput[uint32](v, "x")
				if tc.upload {
					x = lane.CPUInput[uint32](v, "a")
				}
				if tc.read {
					lane.Later(v, "result", lane.GPUInput[uint32](v, "y"))
				} else {
					lane.Store(v, "left", x)
				}
				if tc.read && !tc.upload {
					lane.Later(v, "other", x)
				} else {
					lane.Store(v, "right", x)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 8})
			if err != nil {
				t.Fatal(err)
			}
			b := p.Events[0]
			if len(b.Memory) == 0 || (len(b.Uploads) > 0) != tc.upload || (len(b.Outputs) > 0) != tc.read {
				t.Fatalf("unexpected layout %+v", b)
			}
			usage := "GPUBufferUsage.STORAGE"
			if tc.upload {
				usage += " | GPUBufferUsage.COPY_DST"
			}
			if tc.read {
				usage += " | GPUBufferUsage.COPY_SRC"
			}
			for _, options := range []webgpu.Options{{}, {SerialPipelines: true}} {
				js := string(options.Module(p))
				if !strings.Contains(js, "gpu.space("+strconv.Itoa(len(b.Memory)*4)+", "+usage+")") {
					t.Errorf("expected resident usage %s", usage)
				}
				if strings.Contains(js, ".mapAsync(") != tc.read || strings.Contains(js, ".writeBuffer(") != tc.upload {
					t.Error("emitted transfers differ from the plan")
				}
				// Only the device-only stores read a preceding pass. Two
				// independent readbacks still need staging cleanup.
				prior := !tc.upload && !tc.read
				if strings.Contains(js, "function issued(") != (tc.upload || prior) ||
					strings.Contains(js, "if (!written)") != tc.upload ||
					strings.Contains(js, "if (!submitted) job[refused]") != prior ||
					strings.Contains(js, "if (!submitted) staging?.destroy()") != tc.read {
					t.Error("submission tracking differs from the immediate consumers")
				}
				if strings.Contains(js, "for (const b of stores)") != (len(b.Stores) > 0) || strings.Contains(js, "], [],") {
					t.Error("unexpected store loop or empty receipt array")
				}
			}
		})
	}
}

func TestFrameCleanup(t *testing.T) {
	for _, device := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[uint32](v, "x")
			next := x
			if device {
				next = lane.GPUInput[uint32](v, "next")
			}
			lane.Carry("update", x, next)
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		js := moduleText(p)
		if strings.Contains(js, "const done0 = batch0.then(ignore, ignore);") != device ||
			strings.Contains(js, "function settle(") || strings.Contains(js, "batch0.catch(") {
			t.Fatal(js)
		}
	}
}

func TestFieldCleanup(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		lane.Later(v, "words", x)
		lane.Carry("next", lane.CPUInput[uint32](v, "state"), lane.GPUInput[uint32](v, "y"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// After cancellation the occurrence can outlive both jobs. While
	// the scalar is pending, cleanup must also let go of the field.
	for _, want := range []string{
		"batch = undefined;",
		"const done0 = settle([snapshot0, batch0]).then(ignore);",
		"Promise.resolve(job).then(finish, finish);",
		"jobs = undefined;",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestOccurrenceArguments(t *testing.T) {
	for _, tc := range []struct{ child, args, call string }{
		{"none", ", done", `single("update", batch0, 0, done0)`},
		{"plain", ", admit, done", "}, done0)"},
		{"gated", ", admit, ready, done", "}, ready0, done0)"},
		{"nested", ", admit, ready, done", "}, undefined, done0)"},
	} {
		g, err := program.Link(func(v lane.Event) {
			state := lane.CPUInput[uint32](v, "state")
			next := lane.GPUInput[uint32](v, "next")
			lane.Carry("update", state, next)
			switch tc.child {
			case "plain":
				lane.Now(v.Child("read"), "value", state)
			case "gated":
				lane.After(v, "read", next)
			case "nested":
				lane.After(v.Child("read"), "confirm", next)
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
		for _, want := range []string{
			"function occurrence(results, cancel" + tc.args + ")",
			"function single(name, batch, slot" + tc.args + ")",
			"return occurrence(results, cancel" + tc.args + ")",
			tc.call,
		} {
			if !strings.Contains(js, want) {
				t.Errorf("%s: missing %q", tc.child, want)
			}
		}
		if tc.child == "none" && strings.Contains(js, "admit") {
			t.Error("a view without children still dispatches child calls")
		}
	}
}

func TestFrameFieldAccessors(t *testing.T) {
	for _, read := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			state := lane.CPUInput[[]uint32](v, "state")
			lane.Carry("next", state, lane.GPUInput[[]uint32](v, "data"))
			if read {
				lane.Now(v.Child("inspect"), "size", lane.Len(state))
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
		if !strings.Contains(js, "const arrayType =") || strings.Contains(js, "const arrayLength =") != read {
			t.Errorf("read=%t: unexpected typed array accessors", read)
		}
		if strings.Contains(js, "function noResult(") != read {
			t.Errorf("read=%t: only the immediate child needs the default cancel function", read)
		}
		if strings.Contains(js, "function reserve(") {
			t.Error("a timeline with only CPU state needs no GPU slot reservations")
		}
	}
}

func TestCarriedSnapshots(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		z := lane.CPUInput[[]uint32](v, "z")
		lane.Carry("same", x, x)
		lane.Carry("next", y, z)
		lane.Now(v, "previous", y)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	// Only x is private on entry and protected on delivery. The caller
	// can edit the last local result for y and the ordinary input z.
	js := moduleText(p)
	for _, want := range []string{
		"const snapshot0 = owner?.open === view ? v0 : new Uint32Array(v0);",
		`results["same"] = fields ? snapshot0.slice() : snapshot0;`,
		"const snapshot1 = new Uint32Array(v1);",
		"const snapshot2 = new Uint32Array(v2);",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestFrameBindings(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[uint32](v, "y")
		lane.Carry("left", x, y)
		lane.Carry("right", y, x)
		lane.Store(v, "copy", x)
		lane.Now(v, "id", lane.CPUInput[uint32](v, "index"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, bindings := range []int{5, 2} {
		p, err := plan.Direct(g, plan.Limits{StorageBuffers: bindings, TransferBytes: 16})
		if err != nil {
			t.Fatal(err)
		}
		if (len(p.Events[0].Stages) == 0) != (bindings == 5) {
			t.Fatal("expected direct and staged plans", bindings)
		}
		js := moduleText(p)
		// A saved release callback must be able to forget the entire
		// timeline and both endpoints after returning its slots.
		before, timeline, ok := strings.Cut(js, "export function timeline(")
		if !ok || !strings.Contains(before, "\nfunction reserve(") ||
			!strings.Contains(before, "retire = source = target = close = undefined;") {
			t.Errorf("%d bindings: expected a module helper that clears its captures", bindings)
		}
		for _, call := range []string{"reserve(retire, current)", "reserve(retire, current, target, view.close)"} {
			if !strings.Contains(timeline, call) {
				t.Errorf("%d bindings: missing %s", bindings, call)
			}
		}
		// A default parameter can retain the original argument even when
		// the opener's finally block clears the local binding.
		if !strings.Contains(timeline, "async function advance(expected, inputs) {") ||
			!strings.Contains(timeline, "writer.frame = undefined;\n        inputs = undefined;") {
			t.Errorf("%d bindings: advance must release its inputs before suspension", bindings)
		}
		for _, read := range []string{`frame["x"]`, `frame["y"]`, `frame["left"]`, `frame["right"]`, `inputs["copy"]`, `inputs["index"]`} {
			if strings.Count(js, read) != 1 {
				t.Errorf("%d bindings: expected one read of %s", bindings, read)
			}
		}
	}
}

func TestIndependentPasses(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		lane.Store(v, "left", lane.GPUInput[uint32](v, "x"))
		lane.Store(v, "right", lane.GPUInput[uint32](v, "y"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, options := range []webgpu.Options{{}, {SerialPipelines: true}} {
		js := string(options.Module(p))
		if strings.Count(js, "gpu.submit(pipe0_") != 2 || strings.Contains(js, "function space(") ||
			strings.Contains(js, "createBuffer(") || !strings.Contains(js, "settle([stage0_1, stage0_2])") {
			t.Fatal(js)
		}
	}
}

func TestDirectBindings(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[uint32](v, "x")
		y := lane.GPUInput[bool](v, "y")
		a := lane.CPUInput[uint32](v, "a")
		b := lane.CPUInput[bool](v, "b")
		lane.Later(v, "word", x)
		lane.Later(v, "flag", y)
		lane.Store(v, "copy", a)
		lane.Store(v, "other", b)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	b := &p.Events[0]
	if len(b.Stages) != 0 || b.Bindings() != 6 {
		t.Fatal("expected two inputs, upload, readback and two stores", b)
	}
	direct := moduleText(p)
	// An empty address map must preserve both sets of direct word slots.
	b.Memory = map[int]int{}
	if err := p.VerifyStages(); err != nil {
		t.Fatal(err)
	}
	if direct != moduleText(p) {
		t.Fatal("an empty resident map changed the direct module")
	}
}

func TestStoreOnly(t *testing.T) {
	for _, upload := range []bool{false, true} {
		g, err := program.Link(func(v lane.Event) {
			x := lane.GPUInput[bool](v, "x")
			if upload {
				x = lane.CPUInput[bool](v, "cpu")
			}
			lane.Store(v, "dest", x)
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		js := moduleText(p)
		if !strings.Contains(js, "const pipeline0 = await gpu.pipeline(") {
			t.Fatal("a single pipeline should be awaited directly", js)
		}
		args := "pipeline, entries, stores"
		if upload {
			args = "pipeline, entries, uploads, stores"
		}
		if !strings.Contains(js, "function submit("+args+")") || strings.Contains(js, ", null,") {
			t.Error("unexpected argument in a store-only submission", upload)
		}
		if wantInput := !upload; strings.Contains(js, "GPU storage input at binding") != wantInput {
			t.Errorf("upload=%t: expected input validation=%t", upload, wantInput)
		}
		if !strings.Contains(js, "GPU storage destination at binding") {
			t.Error("always validate the store destination")
		}
		if !upload && !strings.Contains(js, "entries, stores) {\n    await checked(() => {\n      for (") {
			t.Error("a store without private buffers has no enclosing try block")
		}
		if p.Events[0].Bytes() != 0 || p.Events[0].Bindings() != 2 || p.Words != len(p.Events[0].Uploads) ||
			(p.Words == 1) != upload || !strings.Contains(js, " = u32(-select(0i, -1i, v") ||
			!strings.Contains(js, `[inputs["dest"]]`) || strings.Contains(js, "mapAsync") ||
			strings.Contains(js, "staging") || strings.Contains(js, "copyBufferToBuffer") {
			t.Fatal("expected dispatch without readback", p.Events, js)
		}
	}
}

func TestSharedParameterBinding(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		data := lane.GPUInput[[]uint32](v, "data")
		n := lane.CPUInput[uint32](v, "n")
		lane.Store(v, "values", lane.EachWith(projectParam, data, n))
		lane.Store(v, "number", n)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	if b := p.Events[0]; !b.SharedParameters || len(b.Inputs) != 0 {
		t.Fatal("expected the parameter buffer as the only scalar input", b)
	}
	js := moduleText(p)
	if !strings.Contains(js, "gpu.submit(pipeline0, [{binding: 0, resource: {buffer: params0.buffer}}]") ||
		!strings.Contains(js, "GPU storage input at binding") {
		t.Error("a shared parameter buffer still needs input validation")
	}
}

// BenchmarkRequirements separates projection lookup during construction
// from grouping the corresponding publications during emission.
func BenchmarkRequirements(b *testing.B) {
	const count = 4096
	var names [count]string
	for i := range names {
		names[i] = strconv.Itoa(i)
	}
	build := func(v lane.Event) {
		var fields [count]lane.Value[[]uint32]
		for i, name := range names {
			fields[i] = lane.GPUInput[[]uint32](v, name)
		}
		c, first := lane.After(v, "inspect", fields[0])
		for _, field := range fields[1:] {
			lane.Require(c, field)
		}
		for i := len(fields) - 1; i >= 0; i-- {
			lane.Require(c, fields[i])
		}
		lane.Now(c, "first", first)
	}
	b.Run("Link", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			g, err := program.Link(build)
			if err != nil || len(g.Events[1].Gates) != count {
				b.Fatal("expected one requirement per field", err)
			}
		}
	})
	b.Run("Emit", func(b *testing.B) {
		g, err := program.Link(build)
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

// BenchmarkModule measures emission from a linked plan, including the
// returned module bytes. It excludes Go loading and browser execution.
func BenchmarkModule(b *testing.B) {
	p := mixed(b)
	b.ReportAllocs()
	for b.Loop() {
		webgpu.Options{}.Module(p)
	}
}

func projectWord(x uint32) uint32     { return x }
func projectParam(_, y uint32) uint32 { return y }

func projectionCost(t *testing.T, count int, call string, build func(lane.Event)) float64 {
	t.Helper()
	g, err := program.Link(build)
	if err != nil {
		t.Fatal(err)
	}
	// Supply the two projection kernels directly to isolate emission.
	identity := &program.Kernel{Entry: &program.Function{
		Symbol: 1, Params: []program.Shape{program.Word}, Result: program.Word,
		Body: program.Expr{Op: "arg", Shape: program.Word},
	}}
	param := &program.Kernel{Entry: &program.Function{
		Symbol: 2, Params: []program.Shape{program.Word, program.Word}, Result: program.Word,
		Body: program.Expr{Op: "arg2", Shape: program.Word},
	}}
	for i := range g.Nodes {
		if n := &g.Nodes[i]; n.Parameter {
			n.Kernel, n.Site = param, param.Entry.Symbol
		} else if n.HasKernel() {
			n.Kernel, n.Site = identity, identity.Entry.Symbol
		}
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(moduleText(p), " = "+call+"("); got != count {
		t.Fatalf("emitted %d calls to %s, want %d", got, call, count)
	}
	return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
}

func TestScalarProjections(t *testing.T) {
	cost := func(count int) float64 {
		return projectionCost(t, count, "op1", func(v lane.Event) {
			x := lane.CPUInput[uint32](v, "x")
			for range count {
				x = lane.OnGPU(projectWord, x)
			}
			lane.Later(v, "last", x)
		})
	}
	// Rebuilding each prefix quadruples allocations when the chain doubles.
	if short, long := cost(64), cost(128); long > 3*short {
		t.Fatalf("doubling the projection chain grew allocations from %.0f to %.0f", short, long)
	}
}

func TestFieldEmission(t *testing.T) {
	type field = lane.Value[[]uint32]
	check := func(call string, input func(lane.Event, string) field, output func(lane.Event, string, field)) {
		t.Helper()
		cost := func(count int) float64 {
			return projectionCost(t, count, call, func(v lane.Event) {
				x := input(v, "x")
				for range count {
					x = lane.Each(projectWord, x)
				}
				output(v, "out", x)
			})
		}
		// Allow builder and graph storage to grow, but avoid boxing each word ID.
		if short, long := cost(64), cost(1024); long > 3*short {
			t.Errorf("%s field chain took %.0f allocations for 64 calls and %.0f for 1024", call, short, long)
		}
	}
	check("cpu1", lane.CPUInput, lane.Now)
	check("op1", lane.GPUInput, lane.Store)
}

func TestFieldParameterSlots(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		sign := lane.CPUInput[float32](v, "sign")
		flip := lane.CPUInput[bool](v, "flip")
		x := lane.GPUInput[[]uint32](v, "x")
		a := lane.EachWith(func(w uint32, f float32) uint32 { return w ^ math.Float32bits(f) }, x, sign)
		b := lane.EachWith(func(w uint32, on bool) uint32 {
			if on {
				return ^w
			}
			return w
		}, x, flip)
		lane.Store(v, "a", a)
		lane.Store(v, "b", b)
		// The same two expressions have opposite first-use orders.
		child := v.Child("draw")
		lane.Store(child, "b", b)
		lane.Store(child, "a", a)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// The parent and child shaders precede their upload writers. Each
	// boolean test must read the slot written with setUint32 in its event.
	for _, part := range []string{
		", params[0]);", ", params[1] != 0u);",
		", params[0] != 0u);", ", params[1]);",
		"data.setFloat32(0, v0, true)", "data.setUint32(4, v1, true)",
		"data.setUint32(0, v1, true)", "data.setFloat32(4, v0, true)",
	} {
		var ok bool
		if _, js, ok = strings.Cut(js, part); !ok {
			t.Fatalf("missing or out-of-order parameter binding %q", part)
		}
	}
}

func TestFieldParameterEmission(t *testing.T) {
	cost := func(count int) float64 {
		return projectionCost(t, count, "op2", func(v lane.Event) {
			x := lane.GPUInput[[]uint32](v, "x")
			a := lane.CPUInput[uint32](v, "a")
			for range count {
				a = lane.OnCPU(projectWord, a)
				x = lane.EachWith(projectParam, x, a)
			}
			lane.Store(v, "out", x)
		})
	}
	// Packing the parameters should not allocate per upload.
	if short, long := cost(64), cost(1024); long > 3*short {
		t.Errorf("parameter uploads took %.0f allocations for 64 words and %.0f for 1024", short, long)
	}
}

func TestCPUIndexEmission(t *testing.T) {
	for _, memo := range []bool{false, true} {
		cost := func(count int) float64 {
			return projectionCost(t, count, "cpu1", func(v lane.Event) {
				x := lane.CPUInput[[]uint32](v, "x")
				i := lane.CPUInput[uint32](v, "i")
				for range count {
					i = lane.OnCPU(projectWord, i)
				}
				if memo {
					lane.Memo(i)
				}
				lane.Now(v, "word", lane.At(x, i))
			})
		}
		// Allow the output buffer to grow without allocating per declaration.
		if short, long := cost(64), cost(1024); long > 3*short {
			t.Errorf("memo=%t: index chain took %.0f allocations for 64 calls and %.0f for 1024", memo, short, long)
		}
	}
}

func incrementWord(x uint32) uint32 { return x + 1 }
func incrementPair(x uint32) uint32 { return incrementWord(incrementWord(x)) }
func mixPairs(x uint32) uint32      { return incrementPair(incrementPair(x)) ^ 3 }
func toggleWord(x uint32) uint32    { return x ^ 1 }
func mixWord(x uint32) uint32       { return (x + 1) ^ 3 }
func multiplyWord(x uint32) uint32  { return x * 0xffffffff }
func capWord(x uint32) uint32       { return min(x, 7) }
func zeroFlag(x uint32) uint32      { return 1 - min(x, 1) }
func capNegated(x uint32) uint32    { return min(-x, 7) }
func atLimit(x uint32) bool         { return x == 65536 }
func atZero(x uint32) bool          { return x == 0 }

// Supply the checked function directly to isolate module emission.
func wordPlan(t *testing.T, f *program.Function) plan.Plan {
	t.Helper()
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		if f.Result == program.Boolean {
			lane.Later(v, "flag", lane.OnGPU(atLimit, x))
		} else {
			lane.Later(v, "word", lane.OnGPU(incrementWord, x))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	g.Nodes[1].Kernel, g.Nodes[1].Site = &program.Kernel{Entry: f}, f.Symbol
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The helper has no affine form, but calling it with 3 always gives 1.
func xorTwo() *program.Function {
	return &program.Function{
		Symbol: 1, Params: []program.Shape{program.Word}, Result: program.Word,
		Body: program.Expr{Op: "^", Args: []program.Expr{{Op: "arg"}, {Op: "2"}}},
	}
}

func TestReturnedCalls(t *testing.T) {
	// Each definition returns the previous call. Inspecting the entire
	// chain again for each emitted helper visits n(n+1)/2 calls.
	x := program.Expr{Op: "arg", Shape: program.Word}
	one := program.Expr{Op: "1", Shape: program.Word}
	add := program.Expr{Op: "+", Args: []program.Expr{x, one}}
	shift := program.Expr{Op: ">>", Ref: 1, Args: []program.Expr{x}}
	xor := program.Expr{Op: "^", Args: []program.Expr{one, x}}
	local := program.Expr{Op: "local"}
	params := []program.Shape{program.Word}
	inc := &program.Function{Symbol: 1, Params: params, Result: program.Word, Body: add}
	half := &program.Function{Symbol: 1, Params: params, Result: program.Word, Body: shift}
	call := program.Expr{Op: "call", Ref: 1, Args: []program.Expr{x}}
	type chain struct {
		name                      string
		body, arg                 program.Expr
		baseLocals, wrapperLocals []program.Expr
		baseCalls, wrapperCalls   []*program.Function
	}
	cost := func(depth int, c chain) float64 {
		result := c.body.Shape
		f := &program.Function{Symbol: 2, Params: params, Result: result, Body: c.body, Locals: c.baseLocals, Calls: c.baseCalls}
		want := depth + 1 + len(c.baseCalls) + len(c.wrapperCalls)
		for _, helper := range c.wrapperCalls {
			// These helpers form chains with at most one child per link.
			for len(helper.Calls) == 1 {
				want++
				helper = helper.Calls[0]
			}
		}
		for i := range depth {
			call := program.Expr{Op: "call", Shape: result, Args: []program.Expr{c.arg}}
			f = &program.Function{
				Symbol: i + 4, Params: params, Result: result, Body: call,
				Locals: c.wrapperLocals, Calls: append([]*program.Function{f}, c.wrapperCalls...),
			}
		}
		p := wordPlan(t, f)
		if got := strings.Count(moduleText(p), "fn op"); got != want {
			t.Fatalf("emitted %d functions, want %d", got, want)
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	compare := func(op, bound string) program.Expr {
		return program.Expr{Op: op, Shape: program.Boolean, Args: []program.Expr{x, {Op: bound}}}
	}
	helper := func(name string, fn *program.Function, args ...program.Expr) chain {
		return chain{
			name: name, body: compare("==", "65536"),
			arg:          program.Expr{Op: "call", Ref: 1, Args: args},
			wrapperCalls: []*program.Function{fn},
		}
	}
	computed := program.Expr{Op: "local", Ref: 1}
	mask := []program.Expr{{Op: "call", Ref: 1, Args: []program.Expr{{Op: "3"}}}}
	helpers := []*program.Function{xorTwo()}
	// The first input changes at every step, but only the second is read.
	second := xorTwo()
	second.Params = append(second.Params, program.Word)
	second.Body.Args[0].Op = "arg2"
	y := program.Expr{Op: "arg2"}
	sum := &program.Function{
		Symbol: 1, Params: second.Params, Result: program.Word,
		Body: program.Expr{Op: "+", Args: []program.Expr{x, y}},
	}
	localMix := &program.Function{
		Symbol: 1, Params: second.Params, Result: program.Word, Locals: []program.Expr{sum.Body},
		Body: program.Expr{Op: "^", Args: []program.Expr{local, one}},
	}
	forward := &program.Function{
		Symbol: 3, Params: second.Params, Result: program.Word, Calls: []*program.Function{sum},
		Body: program.Expr{Op: "call", Args: []program.Expr{x, y}},
	}
	// Both masks read the live argument. Only the second cancels it.
	live, canceled := xorTwo(), xorTwo()
	live.Params, canceled.Params = second.Params, second.Params
	live.Body.Args[1] = y
	canceled.Body.Args[0] = program.Expr{Op: "-", Args: []program.Expr{{Op: "+", Args: []program.Expr{x, y}}, y}}
	mixed := []program.Expr{{Op: "call", Ref: 1, Args: []program.Expr{{Op: "3"}, x}}}
	// Both (x+1)-x and mask(3) are one, even when passed to another helper.
	offset := program.Expr{Op: "-", Args: []program.Expr{add, x}}
	k := mask[0]
	k.Ref = 2
	callerMask := xorTwo()
	callerMask.Symbol = 3
	nested := helper("add(x,mask(3))", sum, x, k)
	nested.wrapperCalls = append(nested.wrapperCalls, callerMask)
	viaLocal := helper("add(x,local mask(3))", sum, x, local)
	viaLocal.wrapperCalls = nested.wrapperCalls
	viaLocal.wrapperLocals = []program.Expr{k}
	// The caller can also fix y before the helper computes the offset.
	maskY := program.Expr{Op: "call", Args: []program.Expr{y}}
	withOffset := func(k program.Expr, locals []program.Expr, calls ...*program.Function) *program.Function {
		return &program.Function{
			Symbol: 1, Params: second.Params, Result: program.Word, Locals: locals, Calls: calls,
			Body: program.Expr{Op: "+", Args: []program.Expr{x, k}},
		}
	}
	masked := withOffset(maskY, nil, callerMask)
	localMasked := withOffset(local, []program.Expr{maskY}, callerMask)
	shifted := withOffset(program.Expr{Op: "+", Args: []program.Expr{y, one}}, nil)
	// Grow the shared mask and the number of uses together. Even a bounded
	// evaluation per use would repeatedly walk the same mask.
	shared := func(depth int, relay bool) float64 {
		f := callerMask
		for i := range depth {
			f = &program.Function{
				Symbol: depth + 4 + i, Params: params, Result: program.Word, Calls: []*program.Function{f},
				Body: program.Expr{Op: "call", Args: []program.Expr{x}},
			}
		}
		sum := withOffset(maskY, nil, f)
		if !relay {
			return cost(depth, helper("shared mask", sum, x, program.Expr{Op: "3"}))
		}
		// Relay (2,x) as (x,3). The shared mask still has just one input.
		fn := &program.Function{
			Symbol: 2*depth + 4, Params: second.Params, Result: program.Word,
			Calls: []*program.Function{sum}, Locals: []program.Expr{add},
			Body: program.Expr{Op: "call", Args: []program.Expr{y, local}},
		}
		return cost(depth, helper("relayed mask", fn, program.Expr{Op: "2"}, x))
	}
	for _, relay := range []bool{false, true} {
		if short, long := shared(64, relay), shared(128, relay); long > 3*short {
			t.Errorf("doubling the shared mask chain (relay=%t) grew allocations from %.0f to %.0f", relay, short, long)
		}
	}
	for _, tc := range []chain{
		{name: "word", body: add, arg: program.Expr{Op: "-", Args: []program.Expr{x}}},
		{name: "comparison", body: compare("==", "65536"), arg: x},
		{name: "addition", body: compare("==", "65536"), arg: add},
		{name: "xor", body: compare("==", "65536"), arg: xor},
		{name: "shift", body: compare("==", "65536"), arg: shift},
		helper("helper shift", half, x),
		helper("helper addition", inc, x),
		helper("add(x,1)", sum, x, one),
		helper("add(1,x)", sum, one, x),
		helper("xor(x,1)", live, x, one),
		helper("inc(x+1)", inc, add),
		helper("half(x+1)", half, add),
		helper("local sum then XOR", localMix, x, one),
		helper("forwarded sum", forward, x, one),
		nested, viaLocal,
		helper("add(x,offset)", sum, x, offset),
		helper("xor(offset,x)", live, offset, x),
		helper("x+mask(y)", masked, x, program.Expr{Op: "3"}),
		helper("x+local mask(y)", localMasked, x, program.Expr{Op: "3"}),
		helper("x+(y+1)", shifted, x, program.Expr{Op: "0"}),
		{name: "division", body: compare("==", "65536"), arg: program.Expr{Op: "/", Args: []program.Expr{x, {Op: "3"}}}},
		{name: "multiply", body: compare("==", "65536"), arg: program.Expr{Op: "*", Args: []program.Expr{x, {Op: "3"}}}},
		{name: "square", body: compare("==", "65536"), arg: program.Expr{Op: "*", Args: []program.Expr{x, x}}},
		{name: "mask", body: compare("==", "65536"), arg: program.Expr{Op: "&", Args: []program.Expr{x, {Op: "65535"}}}},
		{name: "order", body: compare("<", "65536"), arg: add},
		{name: "order with call", body: compare("<", "65536"), arg: call, wrapperCalls: []*program.Function{inc}},
		{name: "zero", body: compare("<", "1"), arg: xor},
		{name: "quotient bound", body: compare(">=", "65537"), arg: add},
		{
			name: "local bound", body: compare("<", "local"), arg: xor,
			baseLocals: []program.Expr{{Op: "65536"}},
		},
		{
			name: "local mask", body: compare("==", "65536"),
			arg: program.Expr{Op: "^", Args: []program.Expr{x, local}}, wrapperLocals: []program.Expr{one},
		},
		{
			name: "computed bound", arg: xor,
			body:       program.Expr{Op: "<", Shape: program.Boolean, Args: []program.Expr{x, computed}},
			baseLocals: []program.Expr{{Op: "65538"}, {Op: "-", Args: []program.Expr{local, {Op: "2"}}}},
		},
		{
			name: "computed mask", body: compare("==", "65536"),
			arg:           program.Expr{Op: "^", Args: []program.Expr{computed, x}},
			wrapperLocals: []program.Expr{{Op: "3"}, {Op: "^", Args: []program.Expr{local, {Op: "2"}}}},
		},
		{
			name: "helper bound", body: compare("<", "local"), arg: xor,
			baseLocals: []program.Expr{{Op: "call", Args: []program.Expr{{Op: "65538"}}}}, baseCalls: helpers,
		},
		{
			name: "left helper mask", body: compare("==", "65536"), arg: program.Expr{Op: "^", Args: []program.Expr{local, x}},
			wrapperLocals: mask, wrapperCalls: helpers,
		},
		{
			name: "right helper mask", body: compare("==", "65536"), arg: program.Expr{Op: "^", Args: []program.Expr{x, local}},
			wrapperLocals: mask, wrapperCalls: helpers,
		},
		{
			name: "unused live input", body: compare("==", "65536"), arg: program.Expr{Op: "^", Args: []program.Expr{local, x}},
			wrapperLocals: []program.Expr{{Op: "call", Ref: 1, Args: []program.Expr{x, {Op: "3"}}}},
			wrapperCalls:  []*program.Function{second},
		},
		{
			name: "live mask", body: compare("==", "65536"), arg: program.Expr{Op: "^", Args: []program.Expr{local, x}},
			wrapperLocals: mixed, wrapperCalls: []*program.Function{live},
		},
		{
			name: "canceled input", body: compare("==", "65536"), arg: program.Expr{Op: "^", Args: []program.Expr{local, x}},
			wrapperLocals: mixed, wrapperCalls: []*program.Function{canceled},
		},
	} {
		if short, long := cost(64, tc), cost(128, tc); long > 3*short {
			t.Errorf("doubling the chain for %s grew allocations from %.0f to %.0f", tc.name, short, long)
		}
	}
}

func TestNestedMasks(t *testing.T) {
	x := program.Expr{Op: "arg"}
	mask := program.Expr{Op: "^", Args: []program.Expr{{Op: "arg2"}, {Op: "2"}}}
	pair := []program.Shape{program.Word, program.Word}
	call := func(k string) program.Expr {
		return program.Expr{Op: "call", Args: []program.Expr{x, {Op: k}}}
	}
	cost := func(t *testing.T, depth int, forward, left bool) float64 {
		t.Helper()
		add := func(base program.Expr) program.Expr {
			a, b := base, mask
			if left {
				a, b = b, a
			}
			return program.Expr{Op: "+", Args: []program.Expr{a, b}}
		}
		// The outer mask is 5^2 = 7. Inner calls either add 3^2 = 1
		// or forward the outer argument and add 7 at every level.
		k, sum := "3", 7+depth-1
		if forward {
			k, sum = "arg2", 7*depth
		}
		f := &program.Function{Symbol: 1, Params: pair, Body: add(x)}
		for i := 2; i <= depth; i++ {
			f = &program.Function{Symbol: i, Params: pair, Body: add(call(k)), Calls: []*program.Function{f}}
		}
		bound := program.Expr{Op: strconv.Itoa(sum - 1)}
		p := wordPlan(t, &program.Function{
			Symbol: depth + 1, Params: pair[:1], Calls: []*program.Function{f}, Result: program.Boolean,
			Body: program.Expr{Op: "==", Shape: program.Boolean, Args: []program.Expr{call("5"), bound}},
		})
		if !strings.Contains(moduleText(p), "return isMaxWord(x);") {
			t.Fatalf("missed maximum test with forward=%t, left=%t", forward, left)
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	for _, depth := range []int{64, 128} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			for _, forward := range []bool{false, true} {
				// Probing the live side first would revisit every suffix.
				right, left := cost(t, depth, forward, false), cost(t, depth, forward, true)
				if left > 2*right || right > 2*left {
					t.Errorf("mask allocations with forward=%t: left %.0f, right %.0f", forward, left, right)
				}
			}
		})
	}
}

func fixedThree(uint32) uint32    { return 3 }
func addThree(x uint32) uint32    { return x + 3 }
func equalWords(x, y uint32) bool { return x == y }

func TestScalarMasks(t *testing.T) {
	// Both producers have offset 3. Only the first supplies a fixed k.
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[uint32](v, "x")
		fixed := lane.OnGPU(fixedThree, x)
		live := lane.OnGPU(addThree, x)
		lane.Later(v, "fixed", lane.OnGPU2(equalWords, x, fixed))
		lane.Later(v, "live", lane.OnGPU2(equalWords, x, live))
	})
	if err != nil {
		t.Fatal(err)
	}
	op := func(name string, args ...program.Expr) program.Expr {
		return program.Expr{Op: name, Args: args}
	}
	x, k := op("arg"), op("arg2")
	pair := []program.Shape{program.Word, program.Word}
	bind := func(id int, f *program.Function) {
		g.Nodes[id].Kernel, g.Nodes[id].Site = &program.Kernel{Entry: f}, f.Symbol
	}
	bind(1, &program.Function{Symbol: 1, Params: pair[:1], Body: op("3")})
	bind(2, &program.Function{Symbol: 2, Params: pair[:1], Body: op("+", x, op("3"))})
	cost := func(t *testing.T, depth int, mask program.Expr, value int, left bool) float64 {
		t.Helper()
		var prev *program.Function
		for i := range depth {
			f := &program.Function{Symbol: i + 3, Params: pair}
			a, b := x, mask
			if prev != nil {
				f.Calls = []*program.Function{prev}
				a = op("call", op("+", x, op("1")), k)
			}
			if left {
				a, b = b, a
			}
			f.Body = op("+", a, b)
			prev = f
		}
		// The fixed chain adds depth masks and depth-1 increments.
		// One less than that sum selects exactly the maximum input.
		test := op("==", op("call", x, k), op(strconv.Itoa(depth*(value+1)-2)))
		test.Shape = program.Boolean
		check := &program.Function{
			Symbol: depth + 3, Params: pair, Calls: []*program.Function{prev}, Result: program.Boolean, Body: test,
		}
		bind(3, check)
		bind(4, check)
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		code := moduleText(p)
		if !strings.Contains(code, "let v3 = isMaxWord(v0);") {
			t.Fatalf("missed the fixed mask with left=%t", left)
		}
		if !strings.Contains(code, "let v4 = op") {
			t.Fatalf("folded the live mask with left=%t", left)
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	for _, depth := range []int{64, 128} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				mask  program.Expr
				value int
			}{
				{"direct", k, 3},
				{"computed", op("^", k, op("2")), 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					right := cost(t, depth, tc.mask, tc.value, false)
					left := cost(t, depth, tc.mask, tc.value, true)
					if left > 2*right || right > 2*left {
						t.Errorf("scalar mask allocations: left %.0f, right %.0f", left, right)
					}
				})
			}
		})
	}
}

func TestNestedArguments(t *testing.T) {
	// Each level calls step(previous(x, 3), k). Following the first
	// argument returns to the caller, even through another helper.
	x, k := program.Expr{Op: "arg"}, program.Expr{Op: "arg2"}
	pair := []program.Shape{program.Word, program.Word}
	binary := func(op string, a, b program.Expr) program.Expr {
		return program.Expr{Op: op, Args: []program.Expr{a, b}}
	}
	step := &program.Function{Symbol: 1, Params: pair, Body: binary("+", x, binary("-", k, program.Expr{Op: "2"}))}
	wrap := func(a, b program.Expr) *program.Function {
		return &program.Function{Symbol: 2, Params: pair, Calls: []*program.Function{step}, Body: binary("call", a, b)}
	}
	swapped := wrap(k, x)
	computed := wrap(x, binary("+", k, program.Expr{Op: "0"}))
	for _, depth := range []int{64, 128} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			for _, helper := range []*program.Function{step, swapped, computed} {
				var prev *program.Function
				for i := 1; i <= depth; i++ {
					a, b := x, k
					calls := []*program.Function{helper}
					if prev != nil {
						a = binary("call", x, program.Expr{Op: "3"})
						a.Ref = 1
						calls = append(calls, prev)
					}
					if helper == swapped {
						a, b = b, a
					}
					prev = &program.Function{Symbol: helper.Symbol + i, Params: pair, Body: binary("call", a, b), Calls: calls}
				}
				// The outer call adds 5-2 and each inner call adds 3-2.
				test := binary("==", binary("call", x, program.Expr{Op: "5"}), program.Expr{Op: strconv.Itoa(depth + 1)})
				test.Shape = program.Boolean
				p := wordPlan(t, &program.Function{
					Symbol: prev.Symbol + 1, Params: pair[:1], Result: program.Boolean, Body: test, Calls: []*program.Function{prev},
				})
				if !strings.Contains(moduleText(p), "return isMaxWord(x);") {
					t.Errorf("missed maximum test with swapped=%t, computed=%t", helper == swapped, helper == computed)
				}
			}
		})
	}
}

func TestLiveHelperInput(t *testing.T) {
	// Each call fixes the second input, but the result still reads x.
	// A failed constant probe at each step would retrace the whole chain.
	cost := func(depth int) float64 {
		params := []program.Shape{program.Word, program.Word}
		x := program.Expr{Op: "arg"}
		f := &program.Function{
			Symbol: 1, Params: params, Result: program.Word,
			Body: program.Expr{Op: "^", Args: []program.Expr{x, {Op: "arg2"}}},
		}
		for i := range depth {
			f = &program.Function{
				Symbol: i + 2, Params: params, Result: program.Word, Calls: []*program.Function{f},
				Body: program.Expr{Op: "call", Args: []program.Expr{x, {Op: "3"}}},
			}
		}
		f.Params = params[:1]
		p := wordPlan(t, f)
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	if short, long := cost(64), cost(128); long > 3*short {
		t.Errorf("doubling the chain with a live input grew allocations from %.0f to %.0f", short, long)
	}
}

func TestLiteralOrder(t *testing.T) {
	// The same 256 XORs restore the input in either order. Probing each
	// preceding local for a constant would revisit the whole prefix.
	const steps = 256
	cost := func(left bool, locals []program.Expr) float64 {
		f := &program.Function{Symbol: 2, Params: []program.Shape{program.Word}, Result: program.Boolean, Locals: locals}
		x, one := program.Expr{Op: "arg"}, program.Expr{Op: "1"}
		if len(locals) != 0 {
			one = program.Expr{Op: "local", Ref: len(locals) - 1}
			if locals[0].Op == "call" {
				f.Calls = []*program.Function{xorTwo()}
			}
		}
		for range steps {
			a, b := x, one
			if left {
				a, b = b, a
			}
			f.Locals = append(f.Locals, program.Expr{Op: "^", Args: []program.Expr{a, b}})
			x = program.Expr{Op: "local", Ref: len(f.Locals) - 1}
		}
		f.Body = program.Expr{Op: "==", Shape: program.Boolean, Args: []program.Expr{x, {Op: "65536"}}}
		p := wordPlan(t, f)
		_, kernel, _ := strings.Cut(moduleText(p), "fn op2(")
		if got := strings.Count(kernel, " ^ "); got != steps {
			t.Fatalf("emitted %d XORs, want %d", got, steps)
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	for _, locals := range [][]program.Expr{
		nil,
		{{Op: "1"}},
		{{Op: "3"}, {Op: "-", Args: []program.Expr{{Op: "local"}, {Op: "2"}}}},
		{{Op: "call", Args: []program.Expr{{Op: "3"}}}},
	} {
		if right, left := cost(false, locals), cost(true, locals); left > 2*right || right > 2*left {
			t.Errorf("XOR allocations with mask %v: left %.0f, right %.0f", locals, left, right)
		}
	}
}

func TestScalarPrefixes(t *testing.T) {
	// No comparison reduces to a maximum test on the original input.
	// Retrying the inverse search to the input visits n(n+1)/2 producers.
	word := func(op string, args ...program.Expr) program.Expr {
		return program.Expr{Op: op, Shape: program.Word, Args: args}
	}
	x := word("arg")
	kernel := func(id int, body program.Expr, calls ...*program.Function) *program.Kernel {
		return &program.Kernel{Entry: &program.Function{
			Symbol: id, Params: []program.Shape{program.Word}, Result: body.Shape, Body: body, Calls: calls,
		}}
	}
	type chain struct {
		name    string
		update  *program.Kernel
		step    func(uint32) uint32
		compare func(uint32) bool
		bound   string
	}
	cost := func(count int, c chain) float64 {
		test := kernel(c.update.Entry.Symbol+1, program.Expr{Op: "==", Shape: program.Boolean, Args: []program.Expr{x, word(c.bound)}})
		g, err := program.Link(func(v lane.Event) {
			x := lane.CPUInput[uint32](v, "x")
			for i := range count {
				x = lane.OnGPU(c.step, x)
				lane.Later(v, "p"+strconv.Itoa(i), lane.OnGPU(c.compare, x))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for i := range g.Nodes {
			if n := &g.Nodes[i]; n.Op == program.Scalar {
				n.Kernel = c.update
				if n.Shape == program.Boolean {
					n.Kernel = test
				}
				n.Site = n.Kernel.Entry.Symbol
			}
		}
		p, err := plan.Direct(g, webgpu.Profile())
		if err != nil {
			t.Fatal(err)
		}
		code := moduleText(p)
		calls := func(k *program.Kernel) int {
			return strings.Count(code, " = op"+strconv.Itoa(k.Entry.Symbol)+"(")
		}
		if calls(c.update) != count || calls(test) != count {
			t.Fatal("expected one update and comparison per step")
		}
		return testing.AllocsPerRun(3, func() { webgpu.Options{}.Module(p) })
	}
	one, three, seven := word("1"), word("3"), word("7")
	add := kernel(1, word("+", x, one))
	// Both calls to incrementPair reach the same computed call site.
	twice := word("call", word("call", x))
	twice.Ref = 1
	pair := kernel(2, twice, add.Entry, add.Entry)
	nested := kernel(3, word("^", twice, three), pair.Entry, pair.Entry)
	for _, tc := range []chain{
		{"add", add, incrementWord, atLimit, "65536"},
		{"xor", kernel(1, word("^", x, one)), toggleWord, atLimit, "65536"},
		{"mixed", kernel(1, word("^", add.Entry.Body, three)), mixWord, atLimit, "65536"},
		{"nested", nested, mixPairs, atLimit, "65536"},
		{"multiply", kernel(1, word("*", x, word("4294967295"))), multiplyWord, atLimit, "65536"},
		{"min", kernel(1, word("min", x, seven)), capWord, atZero, "0"},
		{"zero flag", kernel(1, word("-", one, word("min", x, one))), zeroFlag, atZero, "0"},
		{"minimum after negation", kernel(1, word("min", word("-", x), seven)), capNegated, atZero, "0"},
	} {
		short, long := cost(64, tc), cost(128, tc)
		if long > 3*short {
			t.Errorf("doubling the %s prefix chain grew allocations from %.0f to %.0f", tc.name, short, long)
		}
	}
}

func TestFieldReceipts(t *testing.T) {
	for _, tc := range []struct{ field, scan string }{
		{"private", "private"}, {"store", "store"}, {"both", "both"},
		{"private", "store"}, {"store", "private"},
	} {
		t.Run(tc.field+"/"+tc.scan, func(t *testing.T) {
			g, err := program.Link(func(v lane.Event) {
				x := lane.GPUInput[[]uint32](v, "x")
				out := v.Child("out")
				if tc.field != "store" {
					lane.Later(v, "words", lane.Gather(x, x))
				}
				if tc.field != "private" {
					lane.Store(out, "words", lane.Gather(x, x))
				}
				if tc.scan != "store" {
					lane.Later(v, "prefix", lane.Scan(x))
				}
				if tc.scan != "private" {
					lane.Store(out, "prefix", lane.Scan(x))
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
			check := func(name, use string) {
				t.Helper()
				_, rest, ok := strings.Cut(js, "  function "+name+"(")
				body, _, end := strings.Cut(rest, "\n  }\n")
				if !ok || !end {
					t.Fatalf("missing %s helper", name)
				}
				if strings.Contains(body, "arguments.length") != (use == "both") {
					t.Errorf("%s should distinguish callers only when shared", name)
				}
				if strings.Contains(body, "checkDestination(") != (use != "private") ||
					strings.Contains(body, "return [") != (use != "private") {
					t.Errorf("%s should validate and return a destination only for stores", name)
				}
			}
			check("field", tc.field)
			check("scan", tc.scan)
			if strings.Contains(js, "function checkDestination(") && tc.field == "private" && tc.scan == "private" {
				t.Error("unused destination validator")
			}
		})
	}
}

func TestLocalFieldOwnership(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		lane.Now(v, "first", x)
		lane.Later(v, "later", x)
		lane.Now(v, "last", x)
		y := lane.GPUInput[[]uint32](v, "y")
		lane.Later(v, "left", y)
		lane.Later(v, "right", y)
		z := lane.CPUInput[[]uint32](v, "z")
		lane.Now(v, "a", z)
		lane.Now(v, "b", z)
		// Entry requires all three publications but reads none of them.
		wait, forwarded := lane.After(v, "wait", x)
		lane.Require(wait, y)
		lane.Require(wait, z)
		lane.Require(wait.Child("next"), forwarded)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	for _, want := range []string{
		`results["first"] = snapshot0.slice();`,
		`requestReady(results, "later", snapshot0)`,
		`results["last"] = snapshot0.slice();`,
		`request(results, "left", snapshot1, 0, true)`,
		`request(results, "right", snapshot1, 0)`,
		`results["a"] = snapshot2.slice();`,
		`results["b"] = snapshot2;`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestFieldCountAdmission(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.CPUInput[[]uint32](v, "y")
		lane.Now(v, "words", x)
		read, a := lane.After(v, "read", x)
		b := lane.Require(read, y)
		next, first := lane.After(read, "next", a)
		second := lane.Require(next, b)
		add := func(x, y uint32) uint32 { return x + y }
		lane.Now(next, "count", lane.Len(lane.Zip(add, first, second)))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// A writable result can be detached before either child opens.
	// Both extents must survive, including the Zip equality check.
	if !strings.Contains(js, `results["words"] = snapshot0;`) ||
		strings.Contains(js, "snapshot1") || strings.Contains(js, ".length") ||
		strings.Count(js, "expected nonempty field") != 2 ||
		!strings.Contains(js, "Zip requires equal lengths") {
		t.Fatal(js)
	}
}

func TestFieldReleaseAfterDelivery(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		lane.Later(v, "copy", x)
		lane.Later(v, "last", x)
		lane.Later(v, "shared", y)
		inspect := v.Child("inspect")
		leaf, count := lane.After(inspect, "leaf", x)
		lane.Now(leaf, "count", lane.Len(count))
		lane.Now(leaf, "words", lane.Require(leaf, y))

		z := lane.GPUInput[[]uint32](inspect, "z")
		lane.Later(inspect, "only", z)
		// The direct gate for z can wait on the two older publications.
		lane.Require(leaf, z)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// A late subscription keeps the promise. Take its sole field before
	// the cancellation check, but keep the repeatable reader's slot.
	for _, want := range []string{
		`request(results, "copy", snapshot0, 0, true)`,
		`request(results, "last", snapshot0, null)`,
		`request(results, "shared", snapshot1, 0, true)`,
		`single("only", snapshot5, null,`,
		"const answer = slot === null ? values.pop() : values[slot];\n      if (!pending) return;",
		"resolve(copy ? answer.slice() : answer)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestRetainedGateFields(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		x := lane.CPUInput[[]uint32](v, "x")
		y := lane.GPUInput[[]uint32](v, "y")
		lane.Now(v, "local", x)
		lane.Later(v, "download", y)
		wait := v.Child("wait")
		lane.Now(wait, "count", lane.Len(lane.Require(wait, x)))
		lane.Require(wait, y)
		// A sibling can still read the original CPU publication and a
		// second projection can expose the download more than once.
		read, words := lane.After(v, "read", y)
		i := lane.CPUInput[uint32](read, "i")
		lane.Now(read, "point", lane.At(x, i))
		lane.Now(read, "pixel", lane.At(words, i))
		lane.Now(read, "words", words)
		lane.Now(read, "count", lane.Len(words))
		next, forwarded := lane.After(read, "next", words)
		lane.Now(next, "count", lane.Len(forwarded))
		lane.Require(wait, lane.GPUInput[[]uint32](v, "barrier"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	// The read child and the count-only grandchild share the private
	// array's length. Neither needs the device buffer's size.
	if strings.Contains(js, "const n1 =") || strings.Contains(js, "const n10 =") {
		t.Error("captured an extra length alongside the private download")
	}
	for _, want := range []string{
		`results["local"] = snapshot0.slice();`,
		`gpu.download(v1);`,
		`gpu.download(v12, true);`,
		`request(results, "download", snapshot1, 0, true)`,
		`snapshot0[v6]`,
		`v5[v6]`,
		`const n5 = v5.length;`,
		`const v9 = n5;`,
		`const v11 = n5;`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestFieldPublicationInStagedEvent(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		field := lane.GPUInput[[]uint32](v, "data")
		child, words := lane.After(v, "ready", field)
		lane.Now(child, "words", words)
		lane.Later(v, "x", lane.GPUInput[uint32](v, "a"))
		lane.Later(v, "y", lane.GPUInput[uint32](v, "b"))
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, plan.Limits{StorageBuffers: 2, TransferBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	js := moduleText(p)
	if len(p.Events[0].Snapshots) != 1 || len(p.Events[1].Snapshots) != 0 {
		t.Error("After must reuse the owner's field snapshot")
	}
	if strings.Contains(js, "uploadWord") || strings.Contains(js, "function put(") {
		t.Error("a staged readback needs no upload scratch or writer")
	}
	if !strings.Contains(js, "settle([work0.ready, snapshot0,") || !strings.Contains(js, "snapshot0.then(") ||
		strings.Count(js, "gpu.download(v0)") != 1 || strings.Contains(js, "gpu.field(") {
		t.Fatal("a gate-only observer needs one direct field read in the settlement set")
	}
}
