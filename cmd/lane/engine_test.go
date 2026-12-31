// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cli "code.hybscloud.com/lane/cmd/lane"
	"code.hybscloud.com/lane/cmd/lane/testdata/revisions"
	"code.hybscloud.com/lane/cmd/lane/testdata/selection"
	"code.hybscloud.com/lane/examples/inspection"
	"code.hybscloud.com/lane/examples/simulation"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func TestStereoInspection(t *testing.T) {
	g, err := program.Link(inspection.Build)
	if err != nil {
		t.Fatal(err)
	}
	// A single map of three words suffices, including the canceled preview.
	p, err := plan.Direct(g, plan.Limits{TransferBytes: 12})
	if err != nil || p.Words != 3 || p.Events[1].DirectBytes() != 12 {
		t.Fatal(p.Words, err)
	}
	for _, revision := range []uint32{7, 8} {
		id := revision*100 + 23
		volume := make([]uint32, 45)
		volume[22], volume[37] = id, id+15
		view, err := host.Start(&g, map[string]any{
			"revision": revision, "pixels": uint32(3),
			"width": uint32(5), "height": uint32(3), "voxels": volume,
			"left": []uint32{0, 0, 0, id, 0, 0}, "right": []uint32{0, 0, 0, 0, id, id + 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ right, z, want uint32 }{{1, 1, id}, {2, 1, 0}, {1, 2, 0}} {
			probe, err := view.Child("probe", map[string]any{
				"row": uint32(1), "leftX": uint32(0), "rightX": tc.right,
				"x": uint32(2), "y": uint32(1), "z": tc.z,
			})
			if err != nil || !probe.Cancel("preview") {
				t.Fatal("preview", err)
			}
			if _, err := probe.Child("confirm", nil); err == nil {
				t.Fatal("early confirmation")
			}
			probe.Publish(nil)
			confirmed, err := probe.Child("confirm", nil)
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]uint32{"object": tc.want, "revision": revision} {
				if got, err := confirmed.Result(key); err != nil || got != want {
					t.Fatal(tc, key, got, err)
				}
			}
			confirmed.Close()
			probe.Close()
		}
		view.Close()
	}
}

func TestIncrementalReduction(t *testing.T) {
	file := filepath.Join(t.TempDir(), "incremental.mjs")
	var out bytes.Buffer
	for _, args := range [][]string{
		{"build", "-o", file, "./testdata/incremental"},
		{"explain", "./testdata/incremental"},
	} {
		if err := cli.Run(args, &out); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), "reuse unchanged subtrees") || strings.Contains(out.String(), "shared scratch array") {
		t.Fatal(out.String())
	}
	js, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(js, []byte("const roots =")) {
		t.Fatal("unexpected ordinary tree in a memoized program")
	}
	// Three uses of merge, one of diff and a direct last-word projection.
	if got := bytes.Count(js, []byte("function update")); got != 2 {
		t.Fatalf("got %d tree updaters, want one per distinct reducer", got)
	}
	cmd := exec.CommandContext(t.Context(), "node", "--unhandled-rejections=strict", "testdata/incremental.mjs", file)
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(string(log), err)
	}
}

func TestEngineModules(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	for _, tc := range []struct {
		pkg, name string
		want      []string
	}{
		{"./testdata/revisions", "revisions", []string{"function timeline", "Math.fround", "Object.is", "Float32frombits"}},
		{"../../examples/simulation", "simulation", []string{"bitcast<f32>", "atomicMax", "workgroupBarrier", "getFloat32", "data.setFloat32(", "params[0]"}},
		{"./testdata/selection", "selection", []string{"function timeline", "gpu.submit"}},
		{"./testdata/graphics", "graphics", []string{"copyTextureToBuffer", "copyBufferToBuffer(reads[", "bitcast<f32>", "return bitcast<u32>(f32(x))"}},
	} {
		file := filepath.Join(dir, tc.name+".mjs")
		if err := cli.Run([]string{"build", "-o", file, tc.pkg}, &out); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range tc.want {
			if !bytes.Contains(b, []byte(part)) {
				t.Errorf("%s missing %s", file, part)
			}
		}
		// Only graphics has more than one deferred successor. Its ready
		// index must not occupy a slot between the receipt and the sample.
		_, advance, ok := strings.Cut(string(b), "async function advance(")
		if !ok || strings.Contains(advance, "Promise.all(") != (tc.name == "graphics") {
			t.Errorf("%s: unexpected timeline join", file)
		}
		if tc.name == "graphics" && !strings.Contains(advance, `[view.results["next"], view.results["sample"], view.results["paint"]]`) {
			t.Error("expected just the three deferred successors")
		}
		if err := cli.Run([]string{"explain", tc.pkg}, &out); err != nil {
			t.Fatal(err)
		}
	}
	for _, part := range []string{"carry view/time", "float32", "price CPU 6 GPU 1", "reuse last", "skip private scalar kernels", "placement cost", "Gather", "texel"} {
		if !strings.Contains(out.String(), part) {
			t.Error("no explanation for", part)
		}
	}
	g, err := program.Link(revisions.Build)
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := host.NewTimeline(&g, map[string]any{"input": []uint32{0xffffffff, 1, 8, 5, 3}, "__proto__": uint32(1), "origin": float32(1), "paused": false})
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{"scale": float32(.5), "idx": []uint32{1, 0, 9, 3, 3}}
	var samples []map[string]any
	for round := range 3 {
		source, err := timeline.Snapshot(uint64(round))
		if err != nil {
			t.Fatal(err)
		}
		if round == 2 {
			inputs["scale"] = float32(-0.5)
		}
		view, err := timeline.Advance(uint64(round), inputs, nil)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]any{}
		for _, u := range g.Uses {
			if u.Event != 0 {
				continue
			}
			v, err := view.Result(u.Name)
			if err != nil {
				t.Fatal(err)
			}
			values[u.Name] = v
		}
		if round == 0 {
			for k, want := range map[string][]uint32{"a": {0xffffffff, 0, 8, 13, 16}, "b": {1, 0xffffffff, 0, 5, 5}, "c": {1, 0xffffffff, 0, 5, 0}, "d": {0xffffffff, 1, 5, 3, 0}} {
				if !slices.Equal(values[k].([]uint32), want) {
					t.Errorf("%s=%v", k, values[k])
				}
			}
		}
		samples = append(samples, map[string]any{"source": source, "results": values})
	}
	data, err := json.Marshal(samples)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "node", "--unhandled-rejections=strict", "testdata/engine.mjs", dir, string(data))
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(string(log), err)
	}
}

func TestVersionFailure(t *testing.T) {
	g, err := program.Link(simulation.Build)
	if err != nil {
		t.Fatal(err)
	}
	state, err := host.NewTimeline(&g, map[string]any{"positions": []uint32{0}, "tick": uint32(42)})
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"width": uint32(1), "velocity": float32(4), "ids": []uint32{7}, "address": []uint32{0}, "dt": float32(.5)}
	input["speeds"] = []uint32{math.Float32bits(.5)}
	if _, err := state.Advance(1, input, nil); err == nil {
		t.Fatal("accepted stale revision")
	}
	if _, err := state.Advance(0, nil, nil); err == nil {
		t.Fatal("accepted missing inputs")
	}
	failed := errors.New("device failed")
	if _, err := state.Advance(0, input, failed); err != failed || state.Revision() != 0 {
		t.Fatal(err, state.Revision())
	}
	old, err := state.Snapshot(0)
	if err != nil {
		t.Fatal(err)
	}
	old["positions"].([]uint32)[0] = math.Float32bits(9)
	initial, err := state.Snapshot(0)
	if err != nil || initial["positions"].([]uint32)[0] != 0 {
		t.Fatal(initial, err)
	}
	for i := range 2 {
		input["address"] = []uint32{uint32(i)}
		dt := float32(i+1) * .5
		input["dt"] = dt
		view, err := state.Advance(uint64(i), input, nil)
		if err != nil {
			t.Fatal(err)
		}
		sample, err := view.Child("pick", map[string]any{"x": uint32(0), "y": uint32(0)})
		if err != nil {
			t.Fatal(err)
		}
		sample.Publish(nil)
		if got, err := sample.Result("id"); err != nil || got != uint32(7) {
			t.Fatal(got, err)
		}
		probe, err := view.Child("probe", map[string]any{"index": uint32(0)})
		if err != nil {
			t.Fatal(err)
		}
		if !probe.Cancel("preview") {
			t.Fatal("preview was not pending")
		}
		probe.Publish(nil)
		confirm, err := probe.Child("confirm", nil)
		if err != nil {
			t.Fatal(err)
		}
		if x, err := confirm.Result("x"); err != nil || x != float32(i)*.25 {
			t.Fatal(x, err)
		}
		if tick, err := confirm.Result("tick"); err != nil || tick != uint32(42+i) {
			t.Fatal(tick, err)
		}
		for key, want := range map[string]any{
			"distance": 4 * dt, "corrected": dt, "component": 2.5 * dt * dt,
			"time": uint32(43 + i), "visibleCount": uint32(1), "maxAddress": uint32(i),
		} {
			if got, err := view.Result(key); err != nil || got != want {
				t.Fatal(key, got, err)
			}
		}
		v, err := view.Result("moved")
		if err != nil || math.Float32frombits(v.([]uint32)[0]) != float32(i)*.25+.5*dt {
			t.Fatal(v, err)
		}
		v.([]uint32)[0] = 0
	}
	if _, err := state.Snapshot(0); err == nil {
		t.Fatal("acquired a stale revision")
	}
	if initial["tick"] != uint32(42) || initial["positions"].([]uint32)[0] != 0 {
		t.Fatal("initial version changed", initial)
	}
}

func TestObservation(t *testing.T) {
	g, err := program.Link(selection.Build)
	if err != nil {
		t.Fatal(err)
	}
	state, err := host.NewTimeline(&g, map[string]any{"revision": uint32(7), "selected": uint32(0)})
	if err != nil {
		t.Fatal(err)
	}
	view, err := state.Advance(0, map[string]any{"id": uint32(713)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	snapshot, err := state.Snapshot(1)
	if err != nil || snapshot["revision"] != uint32(8) || snapshot["selected"] != uint32(713) {
		t.Fatal(snapshot, err)
	}
	// The timeline has advanced, but a probe still reads view 7.
	for _, tc := range []struct{ id, want uint32 }{{713, 713}, {813, 0}, {0, 0}} {
		probe, err := view.Child("probe", map[string]any{"id": tc.id})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := probe.Result("cpu"); err != nil || got != tc.want {
			t.Fatalf("CPU probe %d = %v, %v, want %d", tc.id, got, err, tc.want)
		}
		probe.Publish(nil)
		if got, err := probe.Result("gpu"); err != nil || got != tc.want {
			t.Fatalf("GPU probe %d = %v, %v, want %d", tc.id, got, err, tc.want)
		}
		probe.Close()
	}
}
