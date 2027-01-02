// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"code.hybscloud.com/iox"
	cli "code.hybscloud.com/lane/cmd/lane"
	"code.hybscloud.com/lane/cmd/lane/testdata/cpu"
	"code.hybscloud.com/lane/cmd/lane/testdata/mixed"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/program"
)

func TestExplainRounding(t *testing.T) {
	application(t)
	const app = `package decision
import "code.hybscloud.com/lane"
func decide(x, y uint32) bool { return float32(x+y) >= 3400182528 }
func Build(v lane.Event) {
	x := lane.GPUInput[uint32](v, "x")
	y := lane.GPUInput[uint32](v, "y")
	lane.Later(v, "answer", lane.Map2(decide, x, y))
`
	for _, test := range []struct {
		reader, device string
	}{
		{"", "GPU"},
		{`lane.Later(v, "raw", x)`, "CPU"},
	} {
		for _, sum := range []string{"float32(x+y)", "x+y"} {
			put(t, "app.go", strings.Replace(app, "float32(x+y)", sum, 1)+test.reader+"\n}")
			var out strings.Builder
			if err := cli.Run([]string{"explain", "answer"}, &out); err != nil {
				t.Fatal(err)
			}
			line, _, _ := strings.Cut(out.String(), "\n")
			want := "view/answer: Later decide(x, y)"
			if sum != "x+y" {
				want += ", check rounding at v2 (uint32 to float32)"
			}
			if line != want || !strings.Contains(out.String(), "v2 = "+test.device+" (automatic) decide(") {
				t.Errorf("want %s on %s\n%s", want, test.device, &out)
			}
		}
	}
}

func TestRoundingDependencies(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import ("math"; "code.hybscloud.com/lane")
func second(_, y uint32) uint32 { return y }
func index(i, _ uint32) uint32 { return i }
func advance(x uint32) uint32 {
	f := math.Float32frombits(x)
	return math.Float32bits(f + 0.25)
}
func choose(x, y uint32) uint32 { return second(advance(y), x) }
func convert(x uint32) float32 { return float32(x) }
func large(x uint32) bool {
	if f := convert(x); f >= 3400182528 { return true }
	return false
}
func erase(x uint32) uint32 { return advance(x) >> 32 }
func local(x uint32) uint32 { width := uint32(32); return advance(x) << width }
func high(x uint32) uint32 { width := uint32(31); return x >> width }
func first(x, y uint32) uint32 {
	z := math.Float32bits(float32(y))
	return x | (z - z)
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v, "x")
	data := lane.GPUInput[[]uint32](v, "data")
	moved := lane.Each(advance, data)
	word := lane.Map(advance, x)
	lane.Now(v, "large", lane.Map(large, x))
	lane.Now(v, "ignored", lane.Map2(choose, x, word))
	lane.Now(v, "used", lane.Map2(choose, word, x))
	lane.Now(v, "right", lane.Map2(second, x, word))
	lane.Now(v, "zero", lane.Map(erase, word))
	lane.Now(v, "local", lane.Map(local, word))
	lane.Now(v, "high", lane.Map(high, word))
	lane.Now(v, "bits", lane.Map(math.Float32bits, lane.Map(math.Float32frombits, x)))
	lane.Later(v, "indices", lane.EachIndex(index, moved))
	lane.Later(v, "elements", lane.EachIndex(second, moved))
	lane.Later(v, "last", lane.Reduce(second, moved))
	lane.Later(v, "first", lane.Reduce(first, data))
	lane.Later(v, "picked", lane.At(lane.Scan(moved), x))
	lane.Store(v, "out", moved)
	child, ready := lane.After(v, "child", moved)
	lane.Now(child, "count", lane.Len(ready))
	lane.Now(child, "copy", ready)
}`)
	var out strings.Builder
	if err := cli.Run([]string{"explain"}, &out); err != nil {
		t.Fatal(err)
	}
	trace := out.String()
	want := map[string]string{
		"large":   "v4 (uint32 to float32)",
		"used":    "v3 (float32 arithmetic)",
		"right":   "v3 (float32 arithmetic)",
		"local":   "",
		"first":   "",
		"high":    "v3 (float32 arithmetic)",
		"ignored": "", "zero": "", "bits": "", "indices": "", "child/count": "",
	}
	for _, port := range []string{"elements", "last", "picked", "out", "child/copy"} {
		want[port] = "v2 (float32 arithmetic)"
	}
	for name, source := range want {
		_, rest, ok := strings.Cut(trace, "  view/"+name+": ")
		line, _, _ := strings.Cut(rest, "\n")
		_, got, _ := strings.Cut(line, ", check rounding at ")
		if !ok || got != source {
			t.Errorf("%s: source %q, want %q\n%s", name, got, source, trace)
		}
	}
	out.Reset()
	if err := cli.Run([]string{"explain", "count"}, &out); err != nil ||
		!strings.Contains(out.String(), "advance(") || strings.Contains(out.String(), "check rounding") {
		t.Fatal(err, out.String())
	}
}

func TestComposition(t *testing.T) {
	dir := t.TempDir()
	for _, app := range []struct{ name, pkg string }{
		{"cpu", "./testdata/cpu"},
		{"mixed", "./testdata/mixed"},
		{"picking", "../../examples/picking"},
		{"requirements", "./testdata/requirements"},
		{"deep", "./testdata/deep"},
	} {
		var out bytes.Buffer
		if err := cli.Run([]string{"build", "-o", filepath.Join(dir, app.name+".mjs"), app.pkg}, &out); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "cpu.mjs"))
	if err != nil || bytes.Contains(data, []byte("GPUBufferUsage")) {
		t.Fatal("CPU module contains GPU support", err)
	}
	for _, tc := range []struct{ pkg, name, want string }{
		{"./testdata/mixed", "again", "CPU (automatic) clear"},
		{"./testdata/mixed", "x", "GPU (automatic) combine"},
		{"./testdata/mixed", "view/alone/low", "GPU (automatic) lowBits"},
		{"./testdata/mixed", "view/shared/low", "CPU (automatic) lowBits"},
		{"./testdata/mixed", "dest", "no readback for the receipt"},
		{"./testdata/mixed", "joined", "copy 4 bytes from offset"},
		{"../../examples/picking", "id", "ready before admission"},
		{"./testdata/cpu", "immediate", "Now"},
	} {
		var out bytes.Buffer
		if err := cli.Run([]string{"explain", tc.pkg, tc.name}, &out); err != nil || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%s: %v %s", tc.name, err, &out)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for browser replay")
	}
	g, err := program.Link(cpu.Build)
	if err != nil {
		t.Fatal(err)
	}
	var cases []map[string]any
	for _, x := range []uint32{0, 1, 20, 0x80000000, 0xffffffff, 305419896} {
		for _, n := range []uint32{0, 1, 7, 31, 32, 33, 0xffffffff} {
			o, err := host.Start(&g, map[string]any{"data": []uint32{123, x}, "index": uint32(1), "count": n})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"x": x, "n": n}
			for _, u := range g.Uses {
				if u.Event != 0 {
					continue
				}
				want[u.Name], err = o.Result(u.Name)
				if err != nil {
					t.Fatal(err)
				}
			}
			cases = append(cases, want)
		}
	}
	input, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "--unhandled-rejections=strict", "testdata/composition.mjs", dir, string(input))
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	t.Log(string(log))
}

func TestMixedReference(t *testing.T) {
	g, err := program.Link(mixed.Build)
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		start, err := host.Start(&g, map[string]any{"a": uint32(1), "b": uint32(2), "host": uint32(3), "ok": !fail, "table": []uint32{0, 8}, "index": uint32(0)})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := start.Result("off"); got != fail || err != nil {
			t.Fatal(got, err)
		}
		r, err := start.Child("region", map[string]any{"tile": uint32(1), "other": uint32(0)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Child("press", nil); err != iox.ErrWouldBlock {
			t.Fatal("early admission", err)
		}
		if !r.Cancel("bit") {
			t.Fatal("cancellation lost")
		}
		start.Close()
		if fail {
			lost := errors.New("lost region")
			r.Publish(lost)
			if _, err := r.Child("press", nil); err != lost {
				t.Fatal(err)
			}
			if _, err := r.Result("joined"); err != lost {
				t.Fatal(err)
			}
			continue
		}
		r.Publish(nil)
		if got, err := r.Result("pair"); err != nil || got != uint32(0xffffff88) {
			t.Fatal(got, err)
		}
		if _, err := r.Result("joined"); err != iox.ErrWouldBlock {
			t.Fatal("did not wait for parent", err)
		}
		for _, cell := range []uint32{3, 4, 31, 32} {
			p, err := r.Child("press", map[string]any{"cell": cell})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := p.Result("hit"); err != nil || got != (cell == 3) {
				t.Fatal(cell, got, err)
			}
		}
		start.Publish(nil)
		// combine(1,2) = -13, y = 198, combine(8,198) = 78 mod 2^32.
		if got, err := start.Result("surface"); got != uint32(0xfffffff3) || err != nil {
			t.Fatal(got, err)
		}
		if got, err := r.Result("joined"); got != uint32(78) || err != nil {
			t.Fatal(got, err)
		}
	}
}

// Replay the browser's endpoint and prefix corpus through the Go evaluator.
// Include unsigned wraparound, a one-element domain and partial final tiles.
func TestMixedEndpoints(t *testing.T) {
	g, err := program.Link(mixed.Build)
	if err != nil {
		t.Fatal(err)
	}
	view, err := host.Start(&g, map[string]any{
		"a": uint32(1), "b": uint32(2), "host": uint32(3), "ok": true,
		"table": []uint32{0, 8}, "index": uint32(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	for _, n := range []int{1, 2, 63, 64, 65, 4097, 65539} {
		xs := make([]uint32, n)
		for i := range xs {
			xs[i] = 2654435761 * uint32(i)
		}
		xs[n-1], xs[0] = 0, 0xffffffff
		x := [...]float32{0.25, -1, 2}[n%3]
		e, err := view.Child("ends", map[string]any{"value": x, "local": xs, "device": xs})
		if err != nil {
			t.Fatal(err)
		}
		e.Publish(nil)
		result := func(name string) any {
			t.Helper()
			v, err := e.Result(name)
			if err != nil {
				t.Fatal(n, name, err)
			}
			return v
		}
		sums, bounded := result("sums").([]uint32), result("boundedSums").([]uint32)
		if len(sums) != n || len(bounded) != n {
			t.Fatal(n, len(sums), len(bounded))
		}
		var a, b, last uint32
		for i, v := range xs {
			last = min(max(v, uint32(i), 7), 0xfffffffe)
			a += v
			b += last
			if sums[i] != a || bounded[i] != b {
				t.Fatalf("wrong prefix at %d of %d", i, n)
			}
		}
		f := [...]float32{0.25, -0.5, 1.5}[n%3]
		if result("cpu") != f || result("gpu") != f {
			t.Fatal("float bounds", n)
		}
		for _, name := range []string{"local", "device"} {
			if result(name+"First") != uint32(0xfffffffe) || result(name+"Last") != last {
				t.Fatal("endpoint", n, name)
			}
		}
		e.Close()
	}
}

func TestUnsupportedComposition(t *testing.T) {
	application(t)
	for _, tc := range []struct{ body, why string }{
		{`lane.Now(v,"bad",lane.Map2(f,x,a))`, "pending"},
		{`lane.Later(v,"bad",lane.At(w,x))`, "index must be ready"},
		{`lane.Now(v,"bad",w)`, "pending"},
		{`lane.Now(v,"bad",lane.Zip(f,w,lane.CPUInput[[]uint32](v,"cpu")))`, "pending"},
		{`lane.Later(v,"bad",lane.OnCPU2(func(a,b uint32)uint32{return a+b},x,a))`, "named function"},
		{`p:=v.Child("p");q:=v.Child("q");lane.Map2(f,lane.CPUInput[uint32](p,"a"),lane.CPUInput[uint32](q,"a"))`, "ancestor chain"},
	} {
		put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func f(a,b uint32)uint32{return a+b}
func Build(v lane.Event){
  x:=lane.GPUInput[uint32](v,"x")
  a:=lane.CPUInput[uint32](v,"a")
  w:=lane.GPUInput[[]uint32](v,"w")
  _,_,_=x,a,w
  `+tc.body+"\n}")
		var out bytes.Buffer
		if err := cli.Run([]string{"build", "-o", "-"}, &out); err == nil || !strings.Contains(err.Error(), tc.why) || out.Len() != 0 {
			t.Errorf("%s: %v", tc.body, err)
		}
	}
}
