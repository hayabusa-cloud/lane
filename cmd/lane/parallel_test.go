// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main_test

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"code.hybscloud.com/iox"
	"code.hybscloud.com/lane"
	cli "code.hybscloud.com/lane/cmd/lane"
	"code.hybscloud.com/lane/cmd/lane/testdata/rounds"
	"code.hybscloud.com/lane/examples/parallel"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/program"
)

func TestPublication(t *testing.T) {
	dir := t.TempDir()
	for name, pkg := range map[string]string{
		"parallel":  "../../examples/parallel",
		"pipelines": "./testdata/pipelines",
		"rounds":    "./testdata/rounds",
		"guarded":   "./testdata/guarded",
		"frame":     "./testdata/frame",
		"single":    "./testdata/frame/single",
		"joined":    "./testdata/frame/joined",
		"ring":      "./testdata/frame/ring",
	} {
		if err := cli.Run([]string{"build", "-o", filepath.Join(dir, name+".mjs"), pkg}, io.Discard); err != nil {
			t.Fatal(err)
		}
		if err := cli.Run([]string{"explain", pkg}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if err := cli.Run([]string{"build", "-serial-pipelines", "-o", filepath.Join(dir, "serial.mjs"), "../../examples/parallel"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for browser replay")
	}
	cmd := exec.CommandContext(t.Context(), node, "--unhandled-rejections=strict", "testdata/publication.mjs", dir)
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	t.Log(string(log))
}

func TestParallelReference(t *testing.T) {
	g, err := program.Link(parallel.Build)
	if err != nil {
		t.Fatal(err)
	}
	// A level-by-level oracle independent of host recursion and shader tiles.
	sub := func(xs []uint32) uint32 {
		a := slices.Clone(xs)
		for len(a) > 1 {
			next := a[:0]
			for i := 0; i < len(a); i += 2 {
				x := a[i]
				if i+1 < len(a) {
					x -= a[i+1]
				}
				next = append(next, x)
			}
			a = next
		}
		return a[0]
	}
	for _, n := range []int{1, 2, 3, 7, 8, 15, 63, 64, 65, 127, 128, 129, 4095, 4096, 4097, 65539, 262145} {
		x, y, z := make([]uint32, n), make([]uint32, n), make([]uint32, n)
		for i := range x {
			x[i] = uint32(i+19) * 0x9e3779b1
			y[i] = x[i] ^ 12345
			z[i] = x[i]*x[i] + 1 + y[i]
		}
		v, err := host.Start(&g, map[string]any{"a": x, "b": y, "c": x})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.Child("commit", nil); err != iox.ErrWouldBlock {
			t.Fatal(err)
		}
		probe, err := v.Child("probe", map[string]any{"index": uint32(n - 1)})
		if err != nil {
			t.Fatal(err)
		}
		probe.Publish(nil)
		if got, err := probe.Result("sample"); err != nil || got != z[n-1] {
			t.Fatal(n, got, err)
		}
		v.Publish(nil)
		answer, err := v.Child("commit", nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := v.Result("mapped")
		if err != nil || !slices.Equal(got.([]uint32), z) {
			t.Fatal(n, "mapped", err)
		}
		root := sub(z)
		for i := range z {
			z[i] = x[i]*x[i] + 1 + x[i]
		}
		for name, want := range map[string]uint32{"reference": sub(z), "root": root, "final": 4*root + 3, "target": 4*root + 3} {
			if got, err := v.Result(name); err != nil || got != want {
				t.Fatal(n, name, got, want, err)
			}
		}
		if got, err := answer.Result("answer"); err != nil || got != 4*root+3 {
			t.Fatal(n, got, err)
		}
	}
	for _, inputs := range []map[string]any{
		{"a": []uint32{1, 2}, "b": []uint32{3}},
		{"a": []uint32{}, "b": []uint32{}},
		{"a": []uint32{1}, "b": []uint32{1}, "c": []uint32{}},
	} {
		if _, err := host.Start(&g, inputs); err == nil {
			t.Fatal(inputs)
		}
	}
}

func TestCollectiveResults(t *testing.T) {
	g, err := program.Link(rounds.Build)
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"field": []uint32{1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		child  string
		inputs map[string]any
		want   map[string]uint32
	}{
		{"draw", map[string]any{"mask": []uint32{7, 0, 0, 7}}, map[string]uint32{"count": 2, "args": 2}},
		{"staged", map[string]any{"values": []uint32{7, 0, 0, 7}}, map[string]uint32{"sum": 21, "dst": 56}},
		{"join", map[string]any{"values": []uint32{6, 17, 23, 11}, "addr": []uint32{3, 0, 3, 1}, "index": uint32(0)},
			map[string]uint32{"sum": 29, "sample": 11, "ends": 28, "end": 17}},
	} {
		child, err := v.Child(tc.child, tc.inputs)
		if err != nil {
			t.Fatal(err)
		}
		child.Publish(nil)
		for key, want := range tc.want {
			if got, err := child.Result(key); err != nil || got != want {
				t.Fatalf("%s/%s = %v, %v, want %d", tc.child, key, got, err, want)
			}
		}
	}
}

func TestIndexedCollectives(t *testing.T) {
	g, err := program.Link(rounds.Build)
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"field": []uint32{1}})
	if err != nil {
		t.Fatal(err)
	}
	v.Publish(nil)
	child, err := v.Child("shift", map[string]any{
		"data":   []uint32{8, 12, 5, 7},
		"offset": []uint32{1, 0, 4, ^uint32(2)},
	})
	if err != nil {
		t.Fatal(err)
	}
	child.Publish(nil)
	// Destinations 1, 1, 6 and 0 include a collision, a miss and wraparound.
	for name, want := range map[string][]uint32{
		"lookup": {12, 12, 0, 8},
		"maxima": {10, 13, 0, 0},
		"packed": {8, 7, 10, 0},
	} {
		if got, err := child.Result(name); err != nil || !slices.Equal(got.([]uint32), want) {
			t.Fatalf("%s = %v, %v, want %v", name, got, err, want)
		}
	}
}

func TestRoundFailure(t *testing.T) {
	g, err := program.Link(rounds.Build)
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"field": []uint32{1, 2, 4}})
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{"x": uint32(1), "index": uint32(0)}
	for i := range 9 {
		inputs[fmt.Sprint(i)] = uint32(i)
	}
	p, err := v.Child("press", inputs)
	if err != nil {
		t.Fatal(err)
	}
	p.Publish(nil)
	if got, err := p.Result("before"); err != nil || got != uint32(37) {
		t.Fatal(got, err)
	}
	if _, err := p.Result("target"); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	lost := errors.New("lost root")
	v.Publish(lost)
	if _, err := p.Result("target"); err != lost {
		t.Fatal(err)
	}
}

func TestFieldOnly(t *testing.T) {
	g, err := program.Link(func(v lane.Event) {
		lane.Store(v, "dest", lane.GPUInput[[]uint32](v, "field"))
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := host.Start(&g, map[string]any{"field": []uint32{1, 3}})
	if err != nil {
		t.Fatal(err)
	}
	v.Publish(nil)
	if got, err := v.Result("dest"); err != nil || !slices.Equal(got.([]uint32), []uint32{1, 3}) {
		t.Fatal(got, err)
	}
}
