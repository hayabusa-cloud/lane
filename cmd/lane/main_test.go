// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cli "code.hybscloud.com/lane/cmd/lane"
	"code.hybscloud.com/lane/examples/dashboard"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/program"
)

func TestCommand(t *testing.T) {
	var out bytes.Buffer
	if err := cli.Run([]string{"explain", "../../examples/dashboard", "inspect"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"view/press/inspect", "bound to view", "4 bytes", "share the same word with view/alert", "Above(left, right)"} {
		if !strings.Contains(out.String(), part) {
			t.Fatalf("missing %q in %s", part, &out)
		}
	}
}

func TestExportPlan(t *testing.T) {
	application(t)
	// Each Build must run exactly once, even when both outputs are requested.
	marker := filepath.Join(t.TempDir(), "build")
	put(t, "app.go", fmt.Sprintf(`package app
import (
	"os"
	"code.hybscloud.com/lane"
)
func Build(v lane.Event) {
	f, err := os.OpenFile(%q, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil { panic(err) }
	f.Close()
	x := lane.CPUInput[uint32](v, "x")
	lane.Now(v, "value \"λ\" <&> \\ \u2028", x)
	c := v.Child("panel\u2029A")
	ids := lane.CPUInput[[]uint32](c, "row\tid")
	lane.Now(c, "mark\\t", lane.At(ids, x))
}`, marker))
	var module, trace bytes.Buffer
	if err := cli.Run([]string{"build", "-export-plan", "-o", "-"}, &module); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := cli.Run([]string{"explain"}, &trace); err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for module replay")
	}
	module.WriteString(`
import assert from "node:assert/strict";
const open = await create();
assert.equal(open({x: 42}).results['value "λ" <&> \\ \u2028'], 42);
assert.ok(plan.includes('\\u2028') && !plan.includes('\u2028'));
const read = (x, inputs) => open({x}).child('panel\u2029A', inputs);
const words = {'row\tid': Uint32Array.of(73)};
const label = 'view/panel\\u2029A/row\\tid';
assert.equal(read(0, words).results['mark\\t'], 73);
assert.ok(plan.includes(label));
assert.throws(() => read(0, {}), {name:'TypeError', message:'missing or invalid input ' + label + ' (expected Uint32Array)'});
assert.throws(() => read(1, words), {name:'RangeError', message:'word index 1 out of range for ' + label + ' (length 1)'});
process.stdout.write(plan);
`)
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module")
	cmd.Stdin = &module
	got, err := cmd.CombinedOutput()
	if err != nil || !bytes.Equal(got, trace.Bytes()) {
		t.Fatalf("plan export: %v\ngot %q\nwant %q", err, got, trace.Bytes())
	}
}

func TestCheckSummary(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func inc(x uint32) uint32 { return x + 1 }
func Build(v lane.Event) {
	y := lane.OnCPU(inc, lane.GPUInput[uint32](v, "x"))
	lane.Cost(y, 1, 0)
	lane.Later(v, "value", y)
}`)
	var out strings.Builder
	if err := cli.Run([]string{"check"}, &out); err != nil {
		t.Fatal(err)
	}
	const want = "checked 1 event, 1 result, 4 transfer bytes for one occurrence of each event, placement cost 2 (1 scalar word transferred + 1 execution unit)\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestDottedResult(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"tile.id",x)
	lane.Now(v,"other",x)
}`)
	for _, args := range [][]string{{"explain", ".", "tile.id"}, {"explain", "view/tile.id"}} {
		var out strings.Builder
		if err := cli.Run(args, &out); err != nil || !strings.HasPrefix(out.String(), "view/tile.id: Now ") {
			t.Fatalf("lane %v returned %v\n%s", args, err, out.String())
		}
	}
}

func TestReplay(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for schedule replay")
	}
	path := filepath.Join(t.TempDir(), "view.mjs")
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", path, "../../examples/dashboard"}, &out); err != nil {
		t.Fatal(err)
	}
	// Derive the version-sensitive answer independently of target slots.
	g, err := program.Link(dashboard.Build)
	if err != nil {
		t.Fatal(err)
	}
	old, newer := replayView(t, &g, 20), replayView(t, &g, 21)
	newer.Publish(nil)
	first := replayPress(t, old)
	old.Publish(nil)
	second := replayPress(t, old)
	answer := func(o *host.Occurrence, name string) any {
		value, err := o.Result(name)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	expected, err := json.Marshal(map[string]any{
		"views": []any{answer(old, "alert"), answer(newer, "alert"), answer(first, "inspect"), answer(second, "inspect")},
		"turns": deliveryTurns(t, &g),
	})
	if err != nil {
		t.Fatal(err)
	}
	ports := filepath.Join(t.TempDir(), "ports.mjs")
	if err := cli.Run([]string{"build", "-o", ports, "./testdata/ports"}, &out); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "--unhandled-rejections=strict", "testdata/replay.mjs", path, string(expected), ports)
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	t.Log(string(log))
}

func replayView(t *testing.T, g *program.Graph, peak uint32) *host.Occurrence {
	t.Helper()
	v, err := host.Start(g, map[string]any{"left": peak, "right": uint32(0)})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func replayPress(t *testing.T, v *host.Occurrence) *host.Occurrence {
	t.Helper()
	p, err := v.Child("press", nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Two presses share one publication. Cancel one before its delivery turn
// and try to cancel the other after it has received the value or failure.
func deliveryTurns(t *testing.T, g *program.Graph) []map[string]any {
	t.Helper()
	var turns []map[string]any
	for _, failure := range []error{nil, errors.New("map failed")} {
		for _, late := range []bool{false, true} {
			v := replayView(t, g, 21)
			if late {
				v.Publish(failure)
			}
			a, b := replayPress(t, v), replayPress(t, v)
			v.Close()
			if !late {
				v.Publish(failure)
			}
			before := a.Cancel("inspect")
			if _, err := a.Result("inspect"); err != host.ErrCanceled {
				t.Fatalf("expected cancellation, got %v", err)
			}
			value, err := b.Result("inspect")
			if alert, alertErr := v.Result("alert"); alert != value || alertErr != failure || err != failure {
				t.Fatalf("alert (%v, %v), inspect (%v, %v), want shared outcome with error %v", alert, alertErr, value, err, failure)
			}
			if err != nil {
				value = err.Error()
			}
			turns = append(turns, map[string]any{
				"late": late, "failed": failure != nil, "value": value,
				"before": before, "after": b.Cancel("inspect"),
			})
		}
	}
	return turns
}

// Build from a separate module. The overlay must not touch application files.
func application(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	put(t, "go.mod", fmt.Sprintf("module example.org/app\n\ngo 1.27\n\nrequire code.hybscloud.com/lane v0.0.0\nreplace code.hybscloud.com/lane => %q\n", filepath.ToSlash(root)))
}

func put(t *testing.T, path, src string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInternalApplication(t *testing.T) {
	application(t)
	const dir = "game/internal/scene"
	if err := os.MkdirAll(dir+"/_lanebuild", 0700); err != nil {
		t.Fatal(err)
	}
	// The virtual driver must neither compile nor overwrite existing files.
	put(t, dir+"/_lanebuild/other.go", "package other")
	put(t, dir+"/_lanebuild/main.go", "package other")
	const app = `package scene
import . "code.hybscloud.com/lane"

const LaneLink = "peak"
func high(x uint32) bool { return x > 20 }

func Build(v Event) {
	LaneApply := v.Child("press")
	x := GPUInput[uint32](v, LaneLink)
	GPUInput[uint32](v, "unused")
	Later(LaneApply, "flag", OnGPU(high, x))
}`
	put(t, dir+"/scene.go", app)
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-", "./" + dir}, &out); err != nil {
		t.Fatal(err)
	}
	js := out.String()
	if !strings.Contains(js, "return lessWord(20u, x);") || !strings.Contains(js, `inputs["peak"]`) || strings.Contains(js, `inputs["unused"]`) {
		t.Fatal("wrong kernel or inputs in internal application")
	}
	if got, err := os.ReadFile(dir + "/_lanebuild/main.go"); err != nil || string(got) != "package other" {
		t.Fatalf("driver changed existing file: %q, %v", got, err)
	}
}

func TestTypedSites(t *testing.T) {
	application(t)
	const app = `package app
import api "code.hybscloud.com/lane"
func apply(x api.Value[uint32]) api.Value[bool] {return api.OnGPU[uint32,bool](test,api.OnGPU(add,x))}
func Build(e api.Event) {
	x:=api.GPUInput[uint32](e,"peak")
	api.Later(e,"result",apply(x))
	p:=e.Child("pick").Child("press")
	api.Later(p,"again",apply(x))
	api.Later(p,"exact",x)
	func(event api.Event, name string) {
		q:=api.GPUInput[bool](event,name)
		api.Later(event,"negated",api.OnGPU(invert,q))
	}(p,"enabled")
}`
	put(t, "app.go", app)
	put(t, "kernel.go", `package app
const mask = 0xff
func test(x uint32) bool { if x==0 {return false}; return ((x & mask)>20) && (x!=43) }
func add(x uint32) uint32 { return (-x * 3 + ^x) ^ +x }
func invert(x bool)bool{return !x || false}`)
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"0u - x", " * 3u", "(~x)", "255u", "select(", "(!x)", "in5 != 0u", "12, unpack0", "batch0, 1", "batch0, 2", "batch2, 0"} {
		if !strings.Contains(out.String(), part) {
			t.Errorf("missing %q in %s", part, out.String()[max(0, out.Len()-1600):])
		}
	}
	if strings.Count(out.String(), "fn op") != 3 {
		t.Fatal("expected one definition per typed site")
	}
	if strings.Contains(out.String(), "isMaxWord") {
		t.Fatal("ordinary word comparisons should not need a maximum-word helper")
	}
	if got, _ := os.ReadFile("app.go"); string(got) != app {
		t.Fatal("source changed")
	}
	out.Reset()
	if err := cli.Run([]string{"explain", "again"}, &out); err != nil || !strings.Contains(out.String(), "2 parent hops") {
		t.Fatal(err, &out)
	}
	out.Reset()
	if err := cli.Run([]string{"check"}, &out); err != nil || !strings.Contains(out.String(), "3 events, 4 results") {
		t.Fatal(err, &out)
	}
}

// Comparing the two emitted targets alone misses a shared folding error.
func TestBuildWordSize(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import (
	"strconv"
	"code.hybscloud.com/lane"
)
const width uint32 = 32 << (^uint(0) >> 63)
func next(x uint32) uint32 { return x + width }
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu"+strconv.Itoa(int(width)),lane.OnCPU(next,x))
	lane.Later(v,"gpu",lane.OnGPU(next,x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// The native builder names the port, even when its GOARCH differs
	// from the architecture of this test binary.
	_, tail, ok := strings.Cut(out.String(), `results["cpu`)
	width, _, _ := strings.Cut(tail, `"]`)
	if !ok || (width != "32" && width != "64") ||
		!strings.Contains(out.String(), "x + "+width+")") || !strings.Contains(out.String(), "x + "+width+"u)") {
		t.Fatalf("kernel constants disagree with the %s-bit Go build", width)
	}
}

func TestFixedShifts(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func rotate(x uint32) uint32 { return (x<<0)<<1 | x>>31 }
func wrap(x uint32) uint32 { return (x >> uint64(1<<32)) - 1 }
func shifted(x uint32) uint32 {
	one := uint32(1)
	zero := uint32(0)
	return (0x80000000 << one) ^ ((1 >> zero) - 2) ^ (x >> one) ^ (0x80000000 >> one)
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.Map(rotate,x))
	lane.Later(v,"gpu",lane.OnGPU(rotate,x))
	lane.Later(v,"wrapped",lane.OnGPU(wrap,x))
	lane.Later(v,"shifted",lane.OnGPU(shifted,x))
}`)
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	code := out.String()
	for _, bad := range []string{"shiftL(", "shiftR(", "<< 0", ">> 32", "2147483648u <<"} {
		if strings.Contains(code, bad) {
			t.Errorf("unexpected %q in fixed shifts", bad)
		}
	}
	for _, want := range []string{"x << 1", "x >>> 31", "x << 1u", "x >> 31u",
		"let t0 = 0u; return (t0 - 1u)", "= 1073741824u;", "x >> 1u"} {
		if !strings.Contains(code, want) {
			t.Errorf("missing %q in fixed shifts", want)
		}
	}
}

func TestKnownConditions(t *testing.T) {
	application(t)
	if err := os.Mkdir("flags", 0700); err != nil {
		t.Fatal(err)
	}
	put(t, "flags/flags.go", `package flags
func Enabled(on bool) bool { return on == true }
func Disabled(_ uint32, on bool) bool {
	if on { return false }
	return true
}`)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
import "example.org/app/flags"
import "math"
const approximate = false
func near(x uint32) bool { return float32(x) >= 3400182528 }
func disabled(x uint32) bool { return near(x) && flags.Enabled(approximate) }
func decide(x uint32) bool {
	if enabled := disabled(x); enabled == true || (approximate && near(x)) { return near(x) }
	return x >= 3400182528
}
func first(x,y uint32) uint32 {
	const mask uint32 = 0
	if y & mask != 0 { return math.Float32bits(float32(y)) }
	if inv := ^y; inv & y != 0 { return math.Float32bits(float32(x)) }
	if p := near(y); p && !p { return y }
	if enabled := flags.Enabled(approximate); enabled != false {
		t := x+y
		return t
	}
	return x
}
func last(x,y uint32) uint32 {
	if p := near(x); p != p { return x }
	if flag := flags.Disabled(x,approximate); flag || near(x) { return y }
	return x
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"answer",lane.Map(decide,x))
	lane.Later(v,"device",lane.OnGPU(decide,x))
	field := lane.GPUInput[[]uint32](v,"field")
	lane.Later(v,"start",lane.Reduce(first,field))
	lane.Later(v,"end",lane.Reduce(last,field))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"explain"}, &out); err != nil {
		t.Fatal(err)
	}
	trace := out.String()
	if strings.Contains(trace, "check rounding") || !strings.Contains(trace, "reads the first word") ||
		!strings.Contains(trace, "reads the last word") {
		t.Error(trace)
	}
	out.Reset()
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	code := out.String()
	if strings.Contains(code, "Math.fround(") || strings.Contains(code, "f32(") ||
		!strings.Contains(code, "return (x >= 3400182528);") || !strings.Contains(code, "return (!lessWord(x, 3400182528u));") {
		t.Fatal("expected only integer comparisons on both targets")
	}
}

func TestBooleanHelpers(t *testing.T) {
	const app = `package app
import "code.hybscloud.com/lane"
func flip(on bool) bool { off := false == on; return off }
func keep(on bool) bool { if on { return true }; return false }
func choose(x,y bool) bool { return %s }
func Build(v lane.Event) {
	x := lane.CPUInput[bool](v,"x")
	y := lane.CPUInput[bool](v,"y")
	lane.Now(v,"flipped",lane.OnCPU(flip,x))
	lane.Later(v,"kept",lane.OnGPU(keep,y))
	lane.Now(v,"cpu",lane.OnCPU2(choose,x,y))
	lane.Later(v,"gpu",lane.OnGPU2(choose,x,y))
}`
	// The same helpers run on live predicates. Keep both operands in order.
	sameModule(t, fmt.Sprintf(app, "x && !y"),
		fmt.Sprintf(app, "(flip(!x) && x) && (true != (keep(y) || y))"))
}

func TestWideExtrema(t *testing.T) {
	// Build the reference one level at a time. At these widths the
	// unpaired last operand, if any, belongs to the shorter right half.
	calls := func(op string, n int) (string, string) {
		args := make([]string, n)
		for i := range args {
			args[i] = fmt.Sprintf("x + %d", i)
		}
		wide := op + "(" + strings.Join(args, ", ") + ")"
		for len(args) > 1 {
			next := args[:0]
			for i := 0; i < len(args); i += 2 {
				if i+1 == len(args) {
					next = append(next, args[i])
				} else {
					next = append(next, op+"("+args[i]+", "+args[i+1]+")")
				}
			}
			args = next
		}
		return wide, args[0]
	}
	const app = `package app
import "code.hybscloud.com/lane"
func low(x uint32) uint32 { return %s }
func high(x float32) float32 { return %s }
func Build(v lane.Event) {
	a := lane.CPUInput[uint32](v,"a")
	b := lane.CPUInput[float32](v,"b")
	lane.Now(v,"lo",lane.OnCPU(low,a))
	lane.Now(v,"hi",lane.OnCPU(high,b))
	lane.Later(v,"lower",lane.OnGPU(low,a))
	lane.Later(v,"upper",lane.OnGPU(high,b))
}`
	low, lowPairs := calls("min", 255)
	high, highPairs := calls("max", 256)
	sameModule(t, fmt.Sprintf(app, lowPairs, highPairs), fmt.Sprintf(app, low, high))
}

func TestDeepExpressions(t *testing.T) {
	// Naming intermediate results must keep subtraction left-associative
	// in both the initializer and the result that reuses it.
	const app = `package app
import "code.hybscloud.com/lane"
func step(x uint32) uint32 {
	%s
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.OnCPU(step,x))
	lane.Later(v,"gpu",lane.OnGPU(step,x))
}`
	// Start with x - 1 so cancellation leaves all 32 operations in each chunk.
	chunk := strings.Repeat(" - 1 - x", 16)
	chain := strings.Repeat(chunk, 4)
	inline := "a := x" + chain + "\nreturn a" + chain
	explicit := fmt.Sprintf(`p := x%[1]s
	q := p%[1]s
	r := q%[1]s
	a := r%[1]s
	s := a%[1]s
	t := s%[1]s
	u := t%[1]s
	return u%[1]s`, chunk)
	sameModule(t, fmt.Sprintf(app, explicit), fmt.Sprintf(app, inline))
}

func TestDeepGuards(t *testing.T) {
	application(t)
	put(t, "app.go", fmt.Sprintf(`package app
import "code.hybscloud.com/lane"
func pass(b bool) bool { return b }
func test(x uint32) bool {
	return x != 0 && (x == 1 || pass(x%s > 10))
}
func both(x uint32) bool {
	if x != 0 && (x == 1 && x%[1]s > 10) { return true }
	return false
}
func wrapped(x uint32) bool {
	return x != 0 && x%[2]s + 1 == 0
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.OnCPU(test,x))
	lane.Later(v,"gpu",lane.OnGPU(test,x))
	lane.Later(v,"both",lane.OnGPU(both,x))
	lane.Later(v,"wrapped",lane.OnGPU(wrapped,x))
}`, strings.Repeat(" * 3", 40), strings.Repeat(" * 3", 31)))
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// Both guards must hold before evaluating the first 32 products.
	for _, want := range []string{
		"const t1 = t0 && (!(x === 1));", "const t2 = t1 && ",
		"if (t0) { t1 = (!equalWord(x, 1u)); }", "if (t1) { t2 = ",
		// Go reports an untyped Boolean for a comparison in an if condition.
		"var t1: bool; if (t0) { t1 = equalWord(x, 1u); }",
		// The final addition belongs to the guarded temporary. Keep
		// that boundary when looking for a test of the largest word.
		" + 1u); } return (t0 && equalWord(t1, 0u));",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing guarded initializer %q", want)
		}
	}
}

func TestNamedBoolGuards(t *testing.T) {
	// The constant gives the disjunction its Boolean type. Keep a live
	// guard so splitting the disjunction needs a typed WGSL temporary.
	const app = `package app
import "code.hybscloud.com/lane"
type flag bool
const enabled flag = true
func test(x uint32) bool {
	if (enabled && x != 0) && (x == 0%s) { return true }
	return false
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.OnCPU(test,x))
	lane.Later(v,"gpu",lane.OnGPU(test,x))
}`
	var terms strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&terms, " || x == %d", i)
	}
	src := fmt.Sprintf(app, terms.String())
	sameModule(t, strings.Replace(src, "type flag bool", "type flag = bool", 1), src)
}

func TestComposedEndpoints(t *testing.T) {
	const app = `package app
import "code.hybscloud.com/lane"
%s
func Build(v lane.Event) {
	cpu := lane.CPUInput[[]uint32](v,"cpu")
	gpu := lane.GPUInput[[]uint32](v,"gpu")
	lane.Now(v,"head",lane.Reduce(head,cpu))
	lane.Now(v,"tail",lane.Reduce(tail,cpu))
	lane.Later(v,"first",lane.Reduce(head,gpu))
	lane.Later(v,"last",lane.Reduce(tail,gpu))
}`
	const direct = `func head(x,y uint32) uint32 { return x }
func tail(x,y uint32) uint32 { return y }`
	const composed = `func head(x,y uint32) uint32 { a := x; b := a; return b }
func second(x,y uint32) uint32 { return head(y,x) }
func tail(x,y uint32) uint32 {
	if float32(x) > 1 { return second(x*x, min(y)) }
	return head(max(y),x)
}`
	const converted = `import "math"
func decode(_ uint32, w uint32) float32 { f := math.Float32frombits(w); return f }
func encode(f float32, _ uint32) uint32 { return math.Float32bits(f) }
func head(x,y uint32) uint32 { return encode(decode(y,x), y+1) }
func tail(x,y uint32) uint32 {
	f := decode(x,y)
	return math.Float32bits(f)
}`
	const words = `import "math"
func head(x,y uint32) uint32 {
	a := (x & math.MaxUint32) + 0
	b := 0 ^ (a &^ 0)
	return min(math.MaxUint32, b, b&b, b)
}
func tail(x,y uint32) uint32 {
	a := (1*y)/1 - 0
	b := max(0, a|a, 0, a)
	return 0 + ((b*1 ^ 0) | 0)
}`
	const masked = `import "math"
func head(x,y uint32) uint32 {
	disabled := y & 0
	return x | disabled | min(x,0,y)
}
func tail(x,y uint32) uint32 {
	all := math.MaxUint32 | x
	return min(y,all,max(x,math.MaxUint32,y)) + 0*x + x*0
}`
	const bitClear = `func head(x,y uint32) uint32 {
	mask := ^uint32(0)
	return x&mask | y&^mask
}
func tail(x,y uint32) uint32 {
	return (0 &^ x) | (y &^ (x &^ x))
}`
	const cancel = `func head(x,y uint32) uint32 {
	z := x*y
	alias := z
	return x | (z - alias)
}
func tail(x,y uint32) uint32 {
	return (x ^ x) | y | (x % 1)
}`
	const masks = `func head(x,y uint32) uint32 {
	mask := x ^ y
	keep := mask & x
	clear := x &^ mask
	return keep | clear
}
func tail(x,y uint32) uint32 {
	inv := ^x
	z := (inv & y) ^ (y & x)
	return (z &^ x) + (x & z)
}`
	const complements = `func head(x,y uint32) uint32 {
	inv := ^y
	return x & (y | inv) & (^y ^ y) & (y + inv)
}
func tail(x,y uint32) uint32 {
	return (y &^ ^y) | (x & ^x)
}`
	const halves = `func head(x,y uint32) uint32 {
	const mask uint32 = 0xff00ff00
	return (x & mask) | (x & ^mask)
}
func tail(x,y uint32) uint32 {
	lo := uint32(0xffff)
	hi := uint32(0xffff0000)
	return (y &^ lo) ^ (y &^ hi)
}`
	const predicates = `func head(x,y uint32) uint32 {
	p := x > y
	q := !p
	if q && p || p == q { return y }
	return x
}
func tail(x,y uint32) uint32 {
	p := x < y
	if (p || !p) && (!p != p) && (p == p) { return y }
	return x
}`
	const comparisons = `func limit(_ uint32) uint32 { return 10 }
func head(x,y uint32) uint32 {
	lo := uint32(9)
	hi := limit(y)
	if lo < hi && hi > lo && y & 0 == 0 && lo != hi { return x }
	return y
}
func tail(x,y uint32) uint32 {
	all := ^uint32(0)
	z := x*y
	if z < 0 || z > all || z != z { return x }
	if 0 <= z && all >= z && z <= z { return y }
	return x
}`
	const shifts = `func width(_ uint32) uint32 { return 32 }
func head(x,y uint32) uint32 {
	count := uint32(32)
	return x | (y << count) | (y >> 32) | (y << width(x))
}
func tail(x,y uint32) uint32 {
	zero := uint32(0)
	return (y << zero) | (0 >> x) | (zero << y)
}`
	t.Run("bindings", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, composed))
	})
	t.Run("bitcasts", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, converted))
	})
	t.Run("words", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, words))
	})
	t.Run("masked", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, masked))
	})
	t.Run("bit clear", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, bitClear))
	})
	t.Run("cancellation", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, cancel))
	})
	t.Run("masks", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, masks))
	})
	t.Run("complements", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, complements))
	})
	t.Run("halves", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, halves))
	})
	t.Run("predicates", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, predicates))
	})
	t.Run("comparisons", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, comparisons))
	})
	t.Run("shifts", func(t *testing.T) {
		sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, shifts))
	})
}

func TestLiveMasks(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func blend(x, y uint32) uint32 {
	mask := x ^ 0x55
	return (x & mask) | (y &^ mask)
}
func overlap(x, y uint32) uint32 {
	a := x+1
	b := x+2
	return (y & a) + (y &^ b)
}
func wrap(x uint32) uint32 { return (x | ^x) + 1 }
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	y := lane.CPUInput[uint32](v,"y")
	lane.Now(v,"blend",lane.Map2(blend,x,y))
	lane.Now(v,"overlap",lane.Map2(overlap,x,y))
	lane.Later(v,"wrap",lane.OnGPU(wrap,x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// Binary xor is not a complement. The two masks in overlap have
	// distinct local IDs. The all-ones word must wrap at run time in WGSL.
	for _, want := range []string{"x & t0", "y & ~t0", "y & t0", "y & ~t1", "let t0 = 4294967295u; return (t0 + 1u)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in translated kernels", want)
		}
	}
}

func TestWordOperands(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func mix(x uint32) uint32 {
	a := 0-x
	b := x+x
	return max(a,0,a,b,b)
}
func plus(f float32) float32 { return f+0 }
func live(x uint32, f float32) bool {
	p := x != 0
	q := x != 1
	if p := !p; p && q { return f == f }
	return q != p
}
func edge(x uint32, f float32) bool {
	a := x+1
	b := x+x
	return x <= 0 || x >= 0xffffffff || f < 0 || a == b
}
func wrap(x uint32) uint32 { return (x & 0) - 1 }
func delta(x uint32) uint32 {
	a := x+1
	b := x*3
	return (a - b) ^ ((a ^ b) % 2) ^ ((x - x) - 3)
}
func offset(x uint32) uint32 {
	f := float32(0)
	a := x - x
	b := x ^ x
	if float32(x) == f { return a - 5 }
	return b - 6
}
func clearBits(x uint32) uint32 {
	a := x+1
	b := x-1
	return (a &^ b) ^ ((x &^ 0xffffffff) - 2)
}
func remainders(x uint32) uint32 {
	const last = ^uint32(0)
	return (x+1)%last ^ x%last ^ x%(last-1)
}
func quotients(x uint32) uint32 {
	return (x+1)/0xffffffff + x/0xfffffffe
}
func last(x uint32) uint32 {
	if x == 0xffffffff { return 1 }
	return 0
}
func increment(x uint32) uint32 {
	if x+1 == 0 { return x+1 }
	return x
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	f := lane.CPUInput[float32](v,"f")
	lane.Now(v,"cpu",lane.OnCPU(mix,x))
	lane.Now(v,"sum",lane.OnCPU(plus,f))
	lane.Now(v,"test",lane.OnCPU2(live,x,f))
	lane.Now(v,"edge",lane.OnCPU2(edge,x,f))
	lane.Now(v,"wrapped",lane.OnCPU(wrap,x))
	lane.Now(v,"delta",lane.OnCPU(delta,x))
	lane.Now(v,"offset",lane.OnCPU(offset,x))
	lane.Now(v,"cleared",lane.OnCPU(clearBits,x))
	lane.Now(v,"remainders",lane.OnCPU(remainders,x))
	lane.Now(v,"quotients",lane.OnCPU(quotients,x))
	lane.Now(v,"last",lane.OnCPU(last,x))
	lane.Later(v,"gpu",lane.OnGPU(mix,x))
	lane.Later(v,"add",lane.OnGPU(plus,f))
	lane.Later(v,"testGPU",lane.OnGPU2(live,x,f))
	lane.Later(v,"edgeGPU",lane.OnGPU2(edge,x,f))
	lane.Later(v,"wrappedGPU",lane.OnGPU(wrap,x))
	lane.Later(v,"deltaGPU",lane.OnGPU(delta,x))
	lane.Later(v,"offsetGPU",lane.OnGPU(offset,x))
	lane.Later(v,"clearedGPU",lane.OnGPU(clearBits,x))
	lane.Later(v,"remaindersGPU",lane.OnGPU(remainders,x))
	lane.Later(v,"quotientsGPU",lane.OnGPU(quotients,x))
	lane.Later(v,"lastGPU",lane.OnGPU(last,x))
	lane.Later(v,"incrementGPU",lane.OnGPU(increment,x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// The inner p negates the outer p. The comparison with q stays live.
	// Distinct locals survive compaction. Adding zero to -0 changes its sign.
	// The masked word is zero at run time. WGSL must allow the subtraction to wrap.
	for _, want := range []string{
		"0 - x", "0u - x", "x + x", "Math.max(t0, t1)", "return max(t0, t1)",
		"Math.fround(x + 0)", "bitcast<f32>(x) + f32(0)",
		"t2 && t1", "y === y", "bitcast<f32>(y) == bitcast<f32>(y)", "t1 !== t0", "t1 != t0",
		"x <= 0)", "x >= 4294967295)", "y < 0)", "t0 === t1",
		"(!lessWord(0u, x))", "isMaxWord(x)", "bitcast<f32>(y) < f32(0)", "equalWord(t0, t1)",
		"const t0 = 0; return ((t0 - 1) >>> 0)", "let t0 = 0u; return (t0 - 1u)",
		"t0 - t1", "t0 ^ t1", "% 2)", "% 2u)", "t2 - 3)", "t2 - 3u)",
		// Both cancellations share one word binding after the float.
		"t1 - 5)", "t1 - 6)", "t1 - 5u)", "t1 - 6u)",
		"const t2 = 0;", "t0 & ~t1) >>> 0", "t2 - 2)",
		"let t2 = 0u;", "t0 & ~t1) ^", "t2 - 2u)",
		// Keep adjacent divisors and JavaScript arithmetic intact.
		"x % 4294967295)", "x % 4294967294u)", "remMax((x + 1u))", "remMax(x)",
		"select(x, 0u, isMaxWord(x))",
		"/ 4294967295)", "x === 4294967295)", "x / 4294967294u)",
		// Both a flag and a conditional increment can test the largest word.
		"return (x & (x >> 16u)) == 0xffffu;",
		"u32(-select(0i, -1i, isMaxWord(x)))", "divMax((x + 1u))",
		"f + (t - f) * u32(-select(0i, -1i, p))",
		"selectWord(0u, 1u, isMaxWord(x))",
		"selectWord(x, (x + 1u), isMaxWord(x))",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in translated kernels", want)
		}
	}
	if strings.Count(out.String(), "fn remMax(") != 1 {
		t.Error("expected one shared remainder helper in the shader")
	}
	if strings.Count(out.String(), "fn isMaxWord(") != 1 {
		t.Error("expected one shared maximum-word test in the shader")
	}
	if strings.Count(out.String(), "fn selectWord(") != 1 {
		t.Error("expected one shared word selection helper in the shader")
	}
}

func TestMaximumWord(t *testing.T) {
	application(t)
	// Check the shader for each form in one build. Ordinary bounds and
	// divisions with a different product must retain their own answers.
	const yes, no = "isMaxWord(x)", "(!isMaxWord(x))"
	cases := []struct{ expr, want string }{
		{"0xffffffff == x", yes}, {"x != 0xffffffff", no},
		{"0xfffffffe < x", yes}, {"x <= 0xfffffffe", no},
		{"x < 0xffffffff", no}, {"0xffffffff <= x", yes},
		{"^x < 1", yes}, {"0 < ^x", no}, {"1 == -x", yes},
		{"x+123 == 122", yes}, {"0 != 1+x", no},
		{"x-1 == 0xfffffffe", yes}, {"7-x == 8", yes},
		{"x^15 == 0xfffffff0", yes}, {"15^x == 0xfffffff0", yes},
		{"x*0xffffffff == 1", yes}, {"0xffffffff*x != 1", no},
		{"min(1,^x) == 0", yes}, {"min(^x,7) != 0", no},
		{"1-min(1,^x) != 0", yes},
		{"x/65535 == 65537", yes}, {"65537 != x/65535", no},
		{"x/65535 >= 65537", yes}, {"65537 > x/65535", no},
		{"x/65535 <= 65536", no}, {"65536 < x/65535", yes},
		{"eq(x,0xffffffff)", yes}, {"swapped(0xffffffff,x)", yes},
		{"forwardLess(x,0xffffffff)", no}, {"forwardLess(0xfffffffe,x)", yes},
		{"reverseLess(0xffffffff,x)", no}, {"nextLess(x,1)", yes},
		{"belowOne(x+1)", yes}, {"aboveZero(x+1)", no},
		{"belowMax(x)", no}, {"abovePenultimate(x)", yes},
		{"belowCut(part(x))", no}, {"atCut(x/65535)", yes},
		{"atCutViaCall(part(x))", yes}, {"belowCutViaCall(x/65535)", no},
		{"localCut(part(x))", yes}, {"localMask(x+4)", yes},
		{"localDifference(x+4)", no}, {"localPair(x)", yes},
		// The same mask compares against different bounds at these calls.
		{"computedPair(x)", yes}, {"computedMask(x+1,7)", yes},
		{"computedCut(part(x))", yes},
		// Each fixed call has its own result, including zero. The helper
		// and both argument positions matter even in the same shader.
		{"x == xor(0xfffffff8)", yes}, {"x+1 == xor(7)", yes},
		{"x+5 == flip(7)", yes}, {"x+2 == clearBits(3,2)", yes},
		{"x+1 == clearBits(2,3)", yes}, {"x+3 == clearBits(3,1)", yes},
		// The argument is fixed by cancellation even though it reads x.
		{"xor(fixedThree(x))^x == 0xfffffffb", yes},
		// A live argument may be forwarded without ever being read.
		{"forward(fixedThree(x),x)^x == 0xfffffffb", yes},
		{"reversed(x,fixedThree(x))^x == 0xfffffffb", yes},
		{"x+4 == clearBits(3,0)", yes},
		{"afterAdd(0,x+3)", yes}, {"afterAdd(0,x^0xfffffffd)", yes},
		{"afterXor(1-x)", no}, {"afterSubtract(x)", no},
		{"afterLocal(x+3)", yes}, {"afterComplement(x-2)", yes},
		{"afterNegation(x-2)", yes},
		{"afterMax(x+1)", "isMaxWord((x + 1u))"},
		// A caller can fix an operand or expose a quotient through a call.
		{"scaled(x,0xffffffff)", yes}, {"scaled(0xffffffff,x)", yes},
		{"maskedZero(x,0xffffffff)", yes}, {"viaPart(x)", yes},
		// The first argument of step is the second argument of stepSecond.
		{"stepSecond(0,x)", yes},
		// Pull the comparison through the helper at each argument position.
		{"fromThree(0,x)", yes}, {"minusOne(x+3)", yes},
		{"afterMix(x+2)", yes}, {"afterTwo(x)", yes},
		{"difference(x,0xfffffffe)", yes},
		{"afterLocalMix(x+1)", no}, {"throughDifference(x,0)", yes},
		// A computed argument can be fixed for all x or only by this caller.
		{"afterOffset(x)", yes}, {"afterFlip(x,2)", yes},
		{"afterFlip(x-6,4)", yes}, {"afterFixedFlip(x-6)", yes},
		// The same local in addFlipped holds one and seven on these calls.
		{"byTwo(x)", yes}, {"byFour(x-6)", yes},
		{"afterRelay(x,1)", yes}, {"afterRelay(x-6,3)", yes},
		// After a repeated site, the caller still supplies the last offset.
		{"afterRepeat(x+61440)", yes},
		{"eq(plus(x),0)", yes}, {"part(x) == 65537", yes},
		{"eq(x+1,0)", yes},
		{"successor(x,0)", yes}, {"reached(x,65537)", yes},
		{"nextIs(x,0)", yes}, {"nested(x,0)", yes},
		{"threshold(x,65537)", yes},
		{"match(x,0)", yes}, {"shifted(x,1)", yes},
		{"before(x,0)", no}, {"viaShift(x,0)", yes},
		{"twiceBound(x,0x80000000)", yes},
		{"product(x,0x55555555)", yes}, {"masked(x,0xfffffff8)", yes},
		{"twoMasks(x,0xfffffff8)", yes}, {"nestedMasks(x,0xffffffff)", yes},
		{"relayed(x,0xfffffff8)", yes}, {"relay(relay(0xffffffff)) == x", yes},
		{"unused(x,0xfffffff8)", yes},
		{"separate(x,0xfffffffd)", yes}, {"x != flip12(0xffffffff)", no},
		{"shiftBound(x,0)", yes}, {"bitBound(x,32)", yes},
		{"extrema(x,0)", yes}, {"remainder(x,7)", yes},
		{"add2(x) == 3", yes}, {"add12(x) != 4095", no},
		{"lower(x,lower(x,x)) == 0xfffffffb", yes},
		{"advance(advance(x,2),3) == 9", yes},
		{"advance(advance(advance(x,3),2),1) != 11", no},
		{"nextPair(nextPair(x)) == 3", yes},
		{"back(back(x)) == 0xfffffffd", yes},
		{"x == 0xfffffffe", "equalWord(x, 4294967294u)"},
		{"0xfffffffe != x", "(!equalWord(4294967294u, x))"},
		{"x/65536 == 65537", "equalWord((x / 65536u), 65537u)"},
		{"x/65535 >= 65536", "(!lessWord((x / 65535u), 65536u))"},
		{"min(2,^x) == 1", "equalWord(min(2u, (~x)), 1u)"},
		{"min(1,^x,x) == 0", "equalWord(min(min(1u, (~x)), x), 0u)"},
		{"x+x == 0", "equalWord((x + x), 0u)"},
		{"x+1 < 2", "lessWord((x + 1u), 2u)"},
		{"x > x+1", "lessWord((x + 1u), x)"},
		{"x <= x+1", "(!lessWord((x + 1u), x))"},
		{"x-1 == 0", "equalWord((x - 1u), 0u)"},
	}
	var src strings.Builder
	src.WriteString(`package app
import "code.hybscloud.com/lane"
func eq(x,y uint32) bool { return x == y }
func swapped(x,y uint32) bool { return eq(y,x) }
func less(x,y uint32) bool { return x < y }
func forwardLess(x,y uint32) bool { v:=less(x,y); return v }
func reverseLess(x,y uint32) bool { return forwardLess(y,x) }
func nextLess(x,y uint32) bool { return forwardLess(x+1,y) }
func belowOne(x uint32) bool { return x < 1 }
func aboveZero(x uint32) bool { return 0 < x }
func belowMax(x uint32) bool { return less(x,0xffffffff) }
func abovePenultimate(x uint32) bool { return 0xfffffffe < x }
func belowCut(x uint32) bool { return x <= 65536 }
func atCut(x uint32) bool { return x >= 65537 }
func greater(x,y uint32) bool { return y < x }
func atCutViaCall(x uint32) bool { return greater(x,65536) }
func belowCutViaCall(x uint32) bool { return less(x,65537) }
func localCut(x uint32) bool { c:=uint32(65536); return greater(x,c) }
func localZero(x uint32) bool { c:=uint32(1); return c>x }
func localMask(x uint32) bool { m:=uint32(3); return localZero(m^x) }
func localNotOne(x uint32) bool { c:=uint32(1); return c!=x }
func localDifference(x uint32) bool { k:=uint32(4); return localNotOne(k-x) }
// The mask and the bound occupy the first local in different functions.
func matchesMask(x,y uint32) bool { m:=uint32(7); return x^m==y }
func localPair(x uint32) bool { c:=uint32(0xfffffff8); return matchesMask(x,c) }
func computedMask(x,y uint32) bool { c:=uint32(5); m:=c^2; return m^x==y }
func computedPair(x uint32) bool { c:=uint32(0xfffffffa); b:=c-2; return computedMask(x,b) }
func computedCut(x uint32) bool { c:=uint32(65538); b:=c-2; return greater(x,b) }
func ordinaryCut(x uint32) bool { c:=uint32(65536); return x<c }
func afterAdd(_,y uint32) bool { return three(1+y) }
func afterMax(x uint32) bool { return afterAdd(0,x+3) }
func exceptThree(x uint32) bool { return 3 != x }
func afterXor(x uint32) bool { return exceptThree(1^x) }
func afterSubtract(x uint32) bool { return afterXor(1-x) }
func afterLocal(x uint32) bool { y:=1^x; return three(y) }
func afterComplement(x uint32) bool { return afterAdd(0,^x) }
func afterNegation(x uint32) bool { return three(-x) }
func plus(x uint32) uint32 { return x + 1 }
func part(x uint32) uint32 { return x / 65535 }
func finish(x uint32) uint32 { return x / 65537 }
func limit(uint32) uint32 { return 0xffffffff }
func successor(x,y uint32) bool { next:=x+1; return next == y }
func reached(x,y uint32) bool { return x/65535 >= y }
func nextIs(x,y uint32) bool { return eq(x+1,y) }
func step(x uint32) uint32 { return x+2 }
func nested(x,y uint32) bool { return eq(y,step(x-1)) }
func ge(x,y uint32) bool { return x >= y }
func threshold(x,y uint32) bool { return ge(x/65535,y) }
func match(x,y uint32) bool { return x == y-1 }
func shifted(x,y uint32) bool { return x+1 == y-1 }
func before(x,y uint32) bool { limit:=y-1; return limit != x }
func viaShift(x,y uint32) bool { return shifted(x,plus(y)) }
func twiceBound(x,y uint32) bool { return match(x,y+y) }
func product(x,y uint32) bool { return x == y*3 }
func xor(y uint32) uint32 { return y^7 }
func fixedThree(x uint32) uint32 { c:=uint32(3); return c+x-x }
func clearBits(x,y uint32) uint32 { return x &^ y }
func liveBits(x uint32) bool { m:=clearBits(3,x); return x+4 == m }
func maskLimit(uint32) uint32 { return xor(0xfffffff8) }
func masked(x,y uint32) bool { a:=xor(y); return x == (a & (a | 3)) }
func twoMasks(x,y uint32) bool { return x == xor(y)+xor(7) }
func nestedMasks(x,y uint32) bool { return x == xor(xor(y)) }
func relay(y uint32) uint32 { return xor(y) }
func relayed(x,y uint32) bool { return x == relay(7)+relay(y) }
func ignore(y,_ uint32) uint32 { return y^7 }
func forward(y,z uint32) uint32 { return ignore(y,z) }
func reversed(x,y uint32) uint32 { mask:=forward(y,x); return mask }
func unused(x,y uint32) bool { return x == forward(y,x)+forward(7,x) }
func mix(x,y uint32) uint32 { return x^y }
func pass(x,y uint32) uint32 { return mix(x,y) }
func separate(x,y uint32) bool { return x == pass(y,0)+pass(1,1)+pass(1,3)+pass(3,3) }
func live(x,y uint32) bool { return x == pass(7,7)+pass(0,0)+pass(0,y)-1 }
func shiftBound(x,y uint32) bool { return x == (y>>3)-1 }
func bitBound(x,y uint32) bool { return x == ^((3<<y) &^ 1) }
func extrema(x,y uint32) bool { return x == max(y,7,min(y-1,^y,-y-1)) }
func remainder(x,y uint32) bool { return x == y%7 - y/7 }
func one(uint32) uint32 { return 1 }
func first(x,y uint32) uint32 { return x }
func second(x,y uint32) uint32 { return y }
func sub(x,y uint32) uint32 { return x-y }
func down(x,y uint32) uint32 { z:=sub(y,1); return z }
func lower(x,y uint32) uint32 { return down(x,down(x,y)) }
func sum(x,y uint32) uint32 { return x+y }
func advance(x,n uint32) uint32 { return sum(sum(x,n),n) }
func variable(x uint32) bool { return advance(advance(x,x),2) == 124 }
func next(x uint32) uint32 { return -^x }
func nextPair(x uint32) uint32 { return next(next(x)) }
func reflect(x uint32) uint32 { return 2-x }
func back(x uint32) uint32 { return reflect(reflect(x)+1) }
func flip(x uint32) uint32 { return x^3 }
func flipPair(x uint32) uint32 { return flip(flip(x)) }
func ordinary(x uint32) bool { return flipPair(flipPair(x)) == 123 }
func different(x uint32) bool { return x != 0xfffffff9 }
func three(x uint32) bool { return x == 3 }
func mixStep(x uint32) uint32 { return (x+1)^3 }
func lowBits(x uint32) uint32 { return (x&7)^4 }
func seven(x uint32) bool { return x == 7 }
func reflectWord(x uint32) uint32 { return 0xffffffff*x }
func reflectMask(x uint32) uint32 { return (x^3)*0xffffffff }
func four(x uint32) bool { return x == 4 }
func capOne(x uint32) uint32 { return min(x,1) }
func capSeven(x uint32) uint32 { return min(7,x) }
func isZero(x uint32) bool { return x == 0 }
func isOne(x uint32) bool { return x == 1 }
func scaled(x,y uint32) bool { return isOne(x*y) }
func maskedZero(x,y uint32) bool { return isZero(x^y) }
func viaPart(x uint32) bool { return atCut(part(x)) }
func stepSecond(_,y uint32) bool { return isOne(step(y)) }
func fromThree(_,y uint32) bool { return four(sub(3,y)) }
func minusOne(x uint32) bool { return isOne(sub(x,1)) }
func afterMix(x uint32) bool { return isZero(mix(x,1)) }
func afterTwo(x uint32) bool { return isOne(plus(x+1)) }
func difference(x,y uint32) bool { return isOne(sub(x,y)) }
func localMix(x,y uint32) uint32 { z:=x+y; return z^1 }
func afterLocalMix(x uint32) bool { return localMix(x,1) != 0 }
func throughDifference(x,y uint32) bool { return isOne(sub(y,x)) }
func afterOffset(x uint32) bool { return isZero(sum(x,(x+1)-x)) }
func afterFlip(x,y uint32) bool { return isZero(sum(x,flip(y))) }
func afterFixedFlip(x uint32) bool { k:=flip(4); return isZero(sum(x,k)) }
func addFlipped(k,x uint32) uint32 { n:=flip(k); return x+n }
func byTwo(x uint32) bool { return isZero(addFlipped(2,x)) }
func byFour(x uint32) bool { return isZero(addFlipped(4,x)) }
func relayOffset(x,k uint32) uint32 { n:=k+1; return addFlipped(n,x) }
func afterRelay(x,k uint32) bool { return isZero(relayOffset(x,k)) }
func atBound(x uint32) bool { return x == 65536 }
func afterRepeat(x uint32) bool { return atBound(add12(x+1)) }
func twiceWord(x uint32) uint32 { return x+x }
func evenMask(x uint32) bool { return (x+x+3)^x == 0xfffffffe }
func local(x,y uint32) bool { v:=x*3; return v == y }
func keepLocal(x uint32) bool { return local(x,0xffffffff) }
`)
	for i, c := range cases {
		fmt.Fprintf(&src, "func p%d(x uint32) bool { return %s }\n", i, c.expr)
	}
	// Each graph denotes 4096 operations. Repeated flips have just
	// two inputs here. Repeated multiplications keep producing new ones.
	src.WriteString("func add0(x uint32) uint32 { return x+1 }\n")
	src.WriteString("func flip0(x uint32) uint32 { return x^7 }\n")
	src.WriteString("func mul0(x uint32) uint32 { return x*3 }\n")
	for _, name := range []string{"add", "flip", "mul"} {
		for i := range 12 {
			fmt.Fprintf(&src, "func %s%d(x uint32) uint32 { return %s%d(%s%d(x)) }\n", name, i+1, name, i, name, i)
		}
	}
	src.WriteString("func growing(x uint32) bool { return x+1 == mul12(1) }\n")
	src.WriteString("func neighbor(x uint32) bool { return add12(x) == 4094 }\n")
	// For y = 2^31*x - 1 the mask y+y+3 is always 1, but y is live.
	src.WriteString("func parity(x uint32) bool { y:=" + strings.Repeat("twiceWord(", 31) + "x" + strings.Repeat(")", 31) + "-1; return evenMask(y) }\n")
	src.WriteString(`func split(x uint32) uint32 { q := x/65535; return q/65537 }
func other(x uint32) uint32 { return x/65536/65537 }
func shared(x uint32) uint32 { a := x*3+1; if a == 0 { return 7 }; return a }
func chain(x uint32) uint32 { return x` + strings.Repeat("/0xffffffff", 32) + ` }
func Build(e lane.Event) {
	x := lane.CPUInput[uint32](e, "x")
`)
	for i := range cases {
		fmt.Fprintf(&src, "lane.Later(e, \"p%d\", lane.OnGPU(p%d, x))\n", i, i)
	}
	src.WriteString(`lane.Later(e, "split", lane.OnGPU(split, x))
	lane.Later(e, "parity", lane.OnGPU(parity, x))
	lane.Later(e, "other", lane.OnGPU(other, x))
	lane.Later(e, "shared", lane.OnGPU(shared, x))
	lane.Later(e, "chain", lane.OnGPU(chain, x))
	q := lane.OnGPU(part, x)
	lane.Later(e, "partial", q)
	lane.Later(e, "complete", lane.OnGPU(finish, q))
	lane.Later(e, "bound", lane.OnGPU2(eq, x, lane.OnGPU(limit, x)))
	lane.Later(e, "live", lane.OnGPU2(eq, x, q))
	lane.Later(e, "computed", lane.OnGPU2(shifted, x, lane.OnGPU(one, x)))
	lane.Later(e, "dynamic", lane.OnGPU2(shifted, x, q))
	lane.Later(e, "otherBound", lane.OnGPU2(match, x, lane.OnGPU(one, x)))
	lane.Later(e, "otherMask", lane.OnGPU2(masked, x, lane.OnGPU(one, x)))
	lane.Later(e, "liveMask", lane.OnGPU2(masked, x, q))
	lane.Later(e, "liveRelay", lane.OnGPU2(relayed, x, q))
	lane.Later(e, "liveArgument", lane.OnGPU2(live, x, q))
	lane.Later(e, "liveBits", lane.OnGPU(liveBits, x))
	lane.Later(e, "growing", lane.OnGPU(growing, x))
	lane.Later(e, "maskLimit", lane.OnGPU2(eq, x, lane.OnGPU(maskLimit, x)))
	lane.Later(e, "local", lane.OnGPU(keepLocal, x))
	lane.Later(e, "cut", lane.OnGPU(ordinaryCut, x))
	lane.Later(e, "neighbor", lane.OnGPU(neighbor, x))
	lane.Later(e, "variable", lane.OnGPU(variable, x))
	lane.Later(e, "ordinary", lane.OnGPU(ordinary, x))
	twice := lane.OnGPU(add1, x)
	lane.Later(e, "repeated", lane.OnGPU(three, lane.OnGPU(add1, twice)))
	projected := lane.OnGPU2(second, x, lane.OnGPU2(first, q, x))
	lane.Later(e, "projected", lane.OnGPU(finish, projected))
	// At the maximum, ((x XOR 3) + 1) XOR 7 XOR 3 is 0xfffffff9.
	// The projection preserves this value. A live second operand can change it.
	y := lane.OnGPU(plus, lane.OnGPU(flip, x))
	z := lane.OnGPU2(first, lane.OnGPU(relay, y), x)
	maskedValue := lane.OnGPU(flip, z)
	lane.Later(e, "mixedMask", lane.OnGPU(different, maskedValue))
	lane.Later(e, "dynamicMask", lane.OnGPU(different, lane.OnGPU2(mix, maskedValue, q)))
	// Two steps map the maximum to 7. The intermediate image 3 must
	// not be reused for the second step.
	double := lane.OnGPU(mixStep, lane.OnGPU(mixStep, x))
	lane.Later(e, "mixedHit", lane.OnGPU(seven, double))
	lane.Later(e, "mixedMiss", lane.OnGPU(three, double))
	// Both 7 and the maximum map to 3 after discarding the high bits.
	lane.Later(e, "lowBits", lane.OnGPU(three, lane.OnGPU(lowBits, x)))
	// At the maximum, modular negation gives 1, or 4 after XOR with 3.
	lane.Later(e, "reflected", lane.OnGPU(isOne, lane.OnGPU(reflectWord, x)))
	lane.Later(e, "reflectedMask", lane.OnGPU(four, lane.OnGPU(reflectMask, x)))
	// A positive cap preserves zero. Only a unit cap makes 1 its complement.
	wide := lane.OnGPU(capSeven, lane.OnGPU(plus, x))
	narrow := lane.OnGPU(capOne, wide)
	lane.Later(e, "zero", lane.OnGPU(isZero, wide))
	lane.Later(e, "ordinaryOne", lane.OnGPU(isOne, wide))
	lane.Later(e, "nonzero", lane.OnGPU(isOne, lane.OnGPU(capSeven, narrow)))
	lane.Later(e, "afterCap", lane.OnGPU(isZero, lane.OnGPU(plus, narrow)))
}`)
	put(t, "app.go", src.String())
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// A helper can own a symbol before its caller. Follow the kernel ID
	// in each occurrence instead of assuming consecutive symbol numbers.
	for i, c := range cases {
		_, call, found := strings.Cut(out.String(), fmt.Sprintf("let v%d = op", i+1))
		if !found {
			t.Fatalf("missing kernel for %s", c.expr)
		}
		id, _, _ := strings.Cut(call, "(")
		want := fmt.Sprintf("fn op%s(x: u32) -> bool { return %s; }", id, c.want)
		if !strings.Contains(out.String(), want) {
			t.Errorf("%s: missing %s", c.expr, want)
		}
	}
	for _, want := range []string{
		"return divMax(x);", "return ((x / 65536u) / 65537u);",
		// The intermediate quotient and ordinary two-argument comparison
		// are still needed by other results in this dispatch.
		"return (x / 65535u);", "return equalWord(x, y);",
		"let t0 = (x * 3u); return equalWord(t0, y);",
		"let t0 = 65536u; return lessWord(x, t0);",
		"- 1u); return isMaxWord(t0);",
		// The unknown second argument of clearBits(3,x) differs from zero.
		"return equalWord((x + 4u), t0);",
		", 4094u);", ", 123u);", ", 124u);",
		"return equalWord((x + 1u), op",
		"let t0 = ((x * 3u) + 1u); return selectWord(t0, 7u, equalWord(t0, 0u));",
		"return " + strings.Repeat("divMax(", 32) + "x" + strings.Repeat(")", 32) + ";",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Count(out.String(), "fn equalWord(x: u32, y: u32) -> bool { return countLeadingZeros(x ^ y) == 32u; }") != 1 {
		t.Error("expected one shared fallback for unresolved word equality")
	}
	if strings.Count(out.String(), "fn lessWord(x: u32, y: u32) -> bool { return countLeadingZeros(x & ~y) > countLeadingZeros(y & ~x); }") != 1 {
		t.Error("expected one shared fallback for unsigned order")
	}
	if strings.Count(out.String(), " = divMax(v0);") != 2 {
		t.Error("expected the direct and projected quotient to use the original input")
	}
	if strings.Count(out.String(), " = isMaxWord(v0);") != 8 {
		t.Error("expected only the eight proved endpoints to test the original input")
	}
	if strings.Count(out.String(), " = (!isMaxWord(v0));") != 2 {
		t.Error("expected the masked inequality and the unit cap to reject only the maximum")
	}
}

func TestIntermediateMaximum(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func increment(x uint32) uint32 { return x+1 }
func pair(x uint32) uint32 { return increment(increment(x)) }
func update(x uint32) uint32 { return pair(pair(x))^3 }
func mix(k,x uint32) uint32 { return (x+k)^3 }
func sub(k,x uint32) uint32 { return k-x }
func twelve(uint32) uint32 { return 12 }
func mask(x uint32) uint32 { return x&7 }
func second(_,x uint32) uint32 { return x }
func zero(x uint32) bool { return x==0 }
func seven(x uint32) bool { return x==7 }
func notFive(x uint32) bool { return x!=5 }
func Build(e lane.Event) {
	x := lane.CPUInput[uint32](e,"x")
	y := lane.CPUInput[uint32](e,"y")
	a := lane.OnGPU(update,x)
	b := lane.OnGPU(update,a)
	k := lane.OnGPU(mask,lane.OnGPU(twelve,x))
	c := lane.OnGPU2(mix,k,a)
	d := lane.OnGPU2(sub,k,a)
	p := lane.OnGPU2(second,y,c)
	q := lane.OnGPU2(mix,lane.OnGPU(mask,y),a)
	lane.Later(e,"intermediate",lane.OnGPU(zero,b))
	lane.Later(e,"original",lane.OnGPU(seven,b))
	lane.Later(e,"second",lane.OnGPU(zero,c))
	lane.Later(e,"reflected",lane.OnGPU(notFive,d))
	lane.Later(e,"projected",lane.OnGPU(zero,p))
	lane.Later(e,"dynamic",lane.OnGPU(zero,q))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// update maps the maximum to zero and zero to seven. The two
	// comparisons therefore test different inputs. The first mask folds
	// to four, while mask(y) stays live. A projection cannot reuse its
	// producer's argument number.
	const atA = "isMaxWord(v2);"
	for i, want := range []string{atA, "isMaxWord(v0);", atA, "(!isMaxWord(v2));", "op", "op"} {
		if !strings.Contains(out.String(), fmt.Sprintf("let v%d = %s", i+11, want)) {
			t.Errorf("comparison %d should start with %s", i, want)
		}
	}
}

func TestCappedPredicates(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func inc(x uint32) uint32 { return x+1 }
func flag(x uint32) uint32 { return 1-min(x,1) }
func wide(x uint32) uint32 { return 1-min(x,7) }
func masked(x uint32) uint32 { return min(x,1)^7 }
func keep(x uint32) uint32 { return min(x,7) }
func merge(x uint32) uint32 { return min(x,6) }
func sub(a,b uint32) uint32 { return a-b }
func shift(x,n uint32) uint32 { return sub(n,x^3) }
func nested(x,n uint32) uint32 { return shift(shift(min(x+1,1),n),7) }
func fixed(x uint32) uint32 { return nested(x,9) }
func two(x uint32) bool { return x==2 }
func three(x uint32) bool { return x==3 }
func six(x uint32) bool { return x==6 }
func zero(x uint32) bool { return x==0 }
func one(x uint32) bool { return x==1 }
func Build(e lane.Event) {
	x := lane.CPUInput[uint32](e, "x")
	z := lane.OnGPU(inc, x)
	a := lane.OnGPU(flag, z)
	b := lane.OnGPU(flag, a)
	c := lane.OnGPU(wide, z)
	m := lane.OnGPU(masked, z)
	kept := lane.OnGPU(keep, m)
	merged := lane.OnGPU(merge, m)
	lane.Later(e, "firstZero", lane.OnGPU(zero, a))
	lane.Later(e, "firstOne", lane.OnGPU(one, a))
	lane.Later(e, "secondZero", lane.OnGPU(zero, b))
	lane.Later(e, "secondOne", lane.OnGPU(one, b))
	lane.Later(e, "wideZero", lane.OnGPU(zero, c))
	lane.Later(e, "wideOne", lane.OnGPU(one, c))
	lane.Later(e, "kept", lane.OnGPU(six, kept))
	lane.Later(e, "merged", lane.OnGPU(six, merged))
	pair := lane.OnGPU(fixed, x)
	lane.Later(e, "hit", lane.OnGPU(two, pair))
	lane.Later(e, "other", lane.OnGPU(three, pair))
	live := lane.OnGPU2(nested, x, z)
	lane.Later(e, "live", lane.OnGPU(two, live))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	// Only the maximum wraps to zero. Each flag reverses the test.
	// The wider expression is zero only for x == 0, so keep its call.
	// The mask gives 7 at the maximum and 6 elsewhere. Capping at 6
	// merges those outcomes and invalidates the test on the input.
	const yes, no = "isMaxWord(v0);", "(!isMaxWord(v0));"
	for i, want := range []string{no, yes, yes, no, "op", yes, no, "op"} {
		if !strings.Contains(out.String(), fmt.Sprintf("let v%d = %s", i+8, want)) {
			t.Errorf("comparison %d should start with %s", i, want)
		}
	}
	// With n = 9 the first shift maps 0 and 1 to 6 and 7.
	// The second shift maps those values to 2 and 3.
	// A live shift amount invalidates both fixed targets.
	for _, want := range []string{"let v17 = " + yes, "let v18 = " + no, "let v20 = op"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestForwardedArguments(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func keep(x uint32, y float32) uint32 { return x }
func pass(x bool) bool { return x }
func choose(x uint32) uint32 {
	a := keep(0,float32(x)) - 1
	b := keep(0x80000000,float32(x)) << 1
	if x != 0 && pass(x*x < 8) { return a }
	return b
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.OnCPU(choose,x))
	lane.Later(v,"gpu",lane.OnGPU(choose,x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	code := out.String()
	if strings.Contains(code, "Math.fround(") || strings.Contains(code, "f32(") {
		t.Error("emitted a discarded conversion")
	}
	if !strings.Contains(code, "&& (((Math.imul(x, x)") || !strings.Contains(code, "&& lessWord((x * x), 8u)") {
		t.Error("expected the product inside the short-circuit guard on both targets")
	}
	// The forwarded zero must still wrap on subtraction. The other
	// branch loses its high bit and returns a distinct zero.
	for _, want := range []string{"let t0 = 0u;", "(t0 - 1u)", "let t3 = 0u;", "selectWord(t3, t1,"} {
		if !strings.Contains(code, want) {
			t.Errorf("missing %q in shader", want)
		}
	}
}

// A helper can use one argument through several calls and local bindings.
// Its other argument is checked even when no target needs the computation.
func TestHelperArguments(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import ("math"; "code.hybscloud.com/lane")
func score(x uint32) uint32 { return x*733 + 11 }
func selectWord(_ uint32, x uint32) uint32 { return x ^ 31 }
func adjust(x uint32, _ bool) uint32 { return x + 9 }
func selectFloat(_ float32, x uint32) uint32 { return adjust(x, x == 533) }
func shade(x, y uint32) uint32 {
	a := score(x)
	b := selectWord(a, x)
	return selectFloat(math.Float32frombits(y), b)
}
func run(x uint32) uint32 { return shade(x, score(x + 381)) }
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v, "x")
	lane.Now(v, "cpu", lane.OnCPU(run, x))
	lane.Later(v, "gpu", lane.OnGPU(run, x))
	// The same Go symbol is also used directly as a two-input operator.
	lane.Now(v, "direct", lane.OnCPU2(selectWord, x, x))
	lane.Later(v, "device", lane.OnGPU2(selectWord, x, x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	code := out.String()
	for _, dead := range []string{"733", "381", "533", "Float32frombits(", "bitcast<f32>"} {
		if strings.Contains(code, dead) {
			t.Errorf("retained a computation for an unread argument: %s", dead)
		}
	}
	for _, live := range []string{"y ^ 31)", "y ^ 31u)", "x + 9)", "x + 9u)"} {
		if strings.Count(code, live) != 1 {
			t.Errorf("expected one shared definition containing %q", live)
		}
	}
}

func TestFoldedCalls(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func left(x uint32) uint32 { return x << x }
func right(x uint32) uint32 { return x >> x }
func discard(x uint32) uint32 { return x >> 32 }
func live(x uint32) uint32 { return x + 7 }
func pick(x uint32) uint32 {
	a := left(x)
	b := live(x)
	return discard(a) | (right(b) << 33) | b
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.OnCPU(pick,x))
	lane.Later(v,"gpu",lane.OnGPU(pick,x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	js, shader, ok := strings.Cut(out.String(), "@group(")
	if !ok || strings.Count(js, "function cpu") != 2 || !strings.Contains(js, "x + 7") {
		t.Fatalf("expected only pick and live in JavaScript:\n%s", js)
	}
	if strings.Count(shader, "fn op") != 2 || !strings.Contains(shader, "x + 7u") {
		t.Fatalf("expected only pick and live in WGSL:\n%s", shader)
	}
	if strings.Contains(out.String(), "shiftL(") || strings.Contains(out.String(), "shiftR(") {
		t.Error("retained a variable shift used only by a discarded operand")
	}
}

// Compare both targets, including the number and order of local bindings.
func sameModule(t *testing.T, reference, source string) {
	t.Helper()
	application(t)
	build := func(src string) string {
		t.Helper()
		put(t, "app.go", src)
		var out strings.Builder
		if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	want := build(reference)
	if got := build(source); got != want {
		t.Fatal("equivalent kernels produced different modules")
	}
}

func TestBitcastKernels(t *testing.T) {
	const app = `package app
import (
	"code.hybscloud.com/lane"
	m "math"
)
func bits(x float32) uint32 { return m.Float32bits(x) }
func from(x uint32) float32 { return m.Float32frombits(x) }
func Build(v lane.Event) {
	x := lane.CPUInput[float32](v,"x")
	w := lane.Map(%[1]s,x)
	lane.Now(v,"copy",lane.Map(%[1]s,x))
	lane.Now(v,"value",lane.Map(%[2]s,w))
	lane.Later(v,"bits",lane.OnGPU(%[1]s,lane.OnGPU(%[2]s,w)))
}`
	sameModule(t, fmt.Sprintf(app, "bits", "from"), fmt.Sprintf(app, "m.Float32bits", "m.Float32frombits"))
}

func TestInverseBitcasts(t *testing.T) {
	const app = `package app
import "code.hybscloud.com/lane"
%s
func Build(v lane.Event) {
	a := lane.CPUInput[[]uint32](v,"a")
	b := lane.GPUInput[[]uint32](v,"b")
	x := lane.CPUInput[float32](v,"x")
	lane.Now(v,"first",lane.Reduce(first,a))
	lane.Later(v,"last",lane.Reduce(last,b))
	lane.Now(v,"cpu",lane.Map(keep,x))
	lane.Later(v,"gpu",lane.OnGPU(keep,x))
}`
	const direct = `func first(x,y uint32) uint32 { return x }
func last(x,y uint32) uint32 { return y }
func keep(x float32) float32 { return -x }`
	const converted = `import m "math"
func first(x,y uint32) uint32 { return m.Float32bits(m.Float32frombits(x)) }
func last(x,y uint32) uint32 {
	f := m.Float32frombits(y)
	return m.Float32bits(f)
}
func keep(x float32) float32 { return m.Float32frombits(m.Float32bits(-x)) }`
	sameModule(t, fmt.Sprintf(app, direct), fmt.Sprintf(app, converted))
}

func TestLiveBitcasts(t *testing.T) {
	application(t)
	const app = `package app
import ("code.hybscloud.com/lane"; "math")
func Build(v lane.Event) {
	lane.Now(v,"out",lane.OnCPU(math.%s,lane.CPUInput[%s](v,"x")))
}`
	for _, tc := range []struct{ op, input, unused string }{
		{"Float32bits", "float32", "Float32frombits"},
		{"Float32frombits", "uint32", "Float32bits"},
	} {
		put(t, "app.go", fmt.Sprintf(app, tc.op, tc.input))
		var out strings.Builder
		if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "function "+tc.op+"(") || strings.Contains(out.String(), tc.unused+"(") {
			t.Errorf("expected only the %s helper", tc.op)
		}
	}
}

func TestFloatUploads(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import ("code.hybscloud.com/lane"; "math")
func keep(x float32) float32 { return x }
func Build(v lane.Event) {
	x := lane.CPUInput[float32](v,"x")
	lane.Later(v,"direct",lane.OnGPU(math.Float32bits,x))
	c := v.Child("again")
	y := lane.OnCPU(keep,lane.GPUInput[float32](c,"y"))
	lane.Later(c,"delayed",lane.OnGPU(math.Float32bits,y))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	js := out.String()
	if strings.Contains(js, "bits32") || strings.Count(js, ".setFloat32(") != 2 {
		t.Fatal("expected one direct and one staged float write without a scratch conversion")
	}
	if !strings.Contains(js, "function submit(pipeline, entries, size, decode, uploads, pack)") ||
		!strings.Contains(js, ", [v0], pack0)") {
		t.Error("the float writer should follow uploads when no selections or stores are present")
	}
}

func TestConstantBitcasts(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import ("code.hybscloud.com/lane"; "math")
func bits(f float32) uint32 { return math.Float32bits(f) }
func from(x uint32) float32 { return math.Float32frombits(x) }
func tag(x uint32) uint32 { return x ^ math.Float32bits(-1) ^ bits(1.25) }
func limit(x float32) float32 { return min(x, from(0x80000000)) }
func floor(x float32) float32 { return max(x, math.Float32frombits(0x3dcccccd)) }
func flip(x float32) float32 {
	w := uint32(0xbf800000)
	return x - -from(w)
}
func Build(v lane.Event) {
	a := lane.CPUInput[[]uint32](v,"a")
	x := lane.CPUInput[float32](v,"x")
	lane.Now(v,"tag",lane.Each(tag,a))
	lane.Now(v,"limit",lane.Map(limit,x))
	lane.Now(v,"floor",lane.Map(floor,x))
	lane.Now(v,"flip",lane.Map(flip,x))
}`)
	var js bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &js); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(js.Bytes(), []byte("DataView")) {
		t.Error("constant bit conversions still need scratch storage")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for replay")
	}
	js.WriteString(`
import assert from "node:assert/strict";
const open = await create();
const a = Uint32Array.of(0, 1, 0xffffffff);
const {tag, limit, floor, flip} = open({a, x: 0}).results;
assert.deepEqual(tag, a.map(x => x ^ 0xbf800000 ^ 0x3fa00000));
assert.equal(limit, -0);
assert.equal(floor, Math.fround(0.1));
assert.equal(flip, -1);
`)
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module")
	cmd.Stdin = &js
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, log)
	}
}

// Only finite literals can use the decimal shortcut. Check emission
// separately from the numerical contract for live kernel results.
func TestBitcastFallback(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import ("code.hybscloud.com/lane"; "math")
func decode(x uint32) float32 {
	if x == 0 { return math.Float32frombits(0x7f800000) }
	return math.Float32frombits(x)
}
func Build(v lane.Event) {
	lane.Now(v,"out",lane.Map(decode,lane.CPUInput[uint32](v,"word")))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Float32frombits(2139095040)") || !strings.Contains(out.String(), "return bits32.getFloat32(0)") {
		t.Fatal("lost the runtime bit conversion", out.String())
	}
}

func TestBitcastShifts(t *testing.T) {
	const app = `package app
import ("code.hybscloud.com/lane"; "math")
func shift(x uint32) uint32 { %s }
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.Map(shift,x))
	lane.Later(v,"gpu",lane.OnGPU(shift,x))
	lane.Later(v,"field",lane.Each(shift,lane.GPUInput[[]uint32](v,"data")))
}`
	sameModule(t,
		fmt.Sprintf(app, "z := math.Float32bits(-1); return x + ((z | 1) << 1)"),
		fmt.Sprintf(app, "return x + ((math.Float32bits(-1) | 1) << 1)"))
}

func TestSharedBitcastOperand(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import ("code.hybscloud.com/lane"; "math")
func choose(x uint32) uint32 {
	f := math.Float32frombits(x ^ 0x80000000)
	if f > 0 { return math.Float32bits(f) }
	return 0
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.Map(choose,x))
	lane.Later(v,"gpu",lane.OnGPU(choose,x))
}`)
	var out strings.Builder
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "x ^ 2147483648") != 2 {
		t.Fatal("expected one sign change per target")
	}
}

func TestScalarConversions(t *testing.T) {
	const app = `package app
import "code.hybscloud.com/lane"
type Word = uint32
type Flag = bool
func bit(n uint32) uint32 { return %s }
func empty(n Word) Flag { return %s }
func Build(v lane.Event) {
	n := lane.CPUInput[uint32](v,"n")
	lane.Now(v,"cpu",lane.OnCPU(empty,n))
	lane.Later(v,"gpu",lane.OnGPU(empty,n))
}`
	sameModule(t,
		fmt.Sprintf(app, "uint32(1) << n", "bit(n) == 0"),
		fmt.Sprintf(app, "uint32(1 << n)", "(Flag)(Word(bit(n)) == 0)"))
}

func TestIfInitializers(t *testing.T) {
	const app = `package app
import "code.hybscloud.com/lane"
func pick(x uint32) uint32 {
	%s
}
func Build(v lane.Event) {
	x := lane.CPUInput[uint32](v,"x")
	lane.Now(v,"cpu",lane.OnCPU(pick,x))
	lane.Later(v,"gpu",lane.OnGPU(pick,x))
}`
	// The inner bool shadows the word only until the end of its if.
	// After the entire chain, x denotes the original parameter again.
	const explicit = `a := x & 255
	if a < 4 {
		ok := a == 1
		if ok { return 99 }
		return a
	} else {
		b := a >> 4
		if b == 0 { return b }
		c := b + 2
		if c > 7 { return c }
		return x + 4
	}`
	const scoped = `if x := x & 255; x < 4 {
		if x := x == 1; x { return 99 }
		return x
	} else if x := x >> 4; x == 0 {
		return x
	} else if x := x + 2; x > 7 {
		return x
	}
	return x + 4`
	sameModule(t, fmt.Sprintf(app, explicit), fmt.Sprintf(app, scoped))
}

func TestDiagnostics(t *testing.T) {
	application(t)
	const prefix = `package app
import "code.hybscloud.com/lane"
`
	const suffix = `
func Build(v lane.Event){
	x:=lane.GPUInput[uint32](v,"peak")
	y:=lane.OnGPU(f,x)
	lane.Later(v,"alert",y)
	lane.Later(v.Child("press"),"inspect",y)
}`
	const kernel = "func f(x uint32) bool {return x>20}"
	for _, tt := range []struct{ src, want string }{
		{"var _ lane.Event", "missing func Build"},
		{"func Build(v lane.Value[bool]) {}", "expected func Build"},
		{"func Build(x int) { var _ lane.Event }", "expected func Build"},
		{"func f[T uint32](x T)bool{return x>20}" + suffix, "non-generic function"},
		{"func f(x uint32)bool{ if f(x) {return true}; return false }" + suffix, "scalar expression"},
		{kernel + strings.Replace(suffix, "Later(v.Child", "Now(v.Child", 1), "app.go:8: view/press/inspect"},
		{kernel + strings.Replace(suffix, "OnGPU(f,", "OnGPU(func(a uint32) bool{return a>20},", 1), "named function"},
		{`import b "math/bits"` + strings.Replace(suffix, "OnGPU(f,", "OnGPU(b.Reverse32,", 1), "unsupported standard library function math/bits.Reverse32"},
		{kernel + strings.Replace(suffix, "uint32", "int32", 1), "int32"},
		{kernel + strings.Replace(suffix, "lane.Later(v,", "if y {}\n lane.Later(v,", 1), "non-boolean condition"},
		{"var threshold uint32; func f(x uint32)bool{return x>threshold}" + suffix, "live capture threshold"},
		{"var limit uint32; func f(x uint32)bool{if true {return x>0};return x>limit}" + suffix, "live capture limit"},
		{"func f(x uint32)uint32{if true {return x} else {return x/x}}" + suffix, "live divisor"},
		{"func f(x uint32)uint32{if x & ^x != 0 {return x/x}; return x}" + suffix, "live divisor"},
		{"func f(x uint32)bool{p:=x>1;return (p || !p) || x/x==1}" + suffix, "live divisor"},
		// Report the first invalid operand in source order.
		{"var limit uint32; func f(x uint32)uint32{return max(x,limit,x/x)}" + suffix, "live capture limit"},
		{"func f(x uint32)bool{return false && x%x == 0}" + suffix, "unsupported operator %"},
		{"func off(x uint32)bool{return false};func f(x uint32)bool{return off(x%x)}" + suffix, "unsupported operator %"},
		{"func off(_ uint32,b bool)bool{return !b};func f(x uint32)bool{return off(x%x,false)}" + suffix, "unsupported operator %"},
		{"func pick(x,y uint32)uint32{return x};func f(x uint32)uint32{return pick(x,x%x)}" + suffix, "unsupported operator %"},
		{"func inc(x,_ uint32)uint32{return x+1};func f(x uint32)uint32{return inc(x,x%x)}" + suffix, "unsupported operator %"},
		{`import "math"; var bias float32; func f(x uint32)uint32{return x + math.Float32bits(bias)}` + suffix, "live capture bias"},
		{`import "math"; func decode(w,_ uint32)float32{return math.Float32frombits(w)};func f(x uint32)uint32{return math.Float32bits(decode(x,x%x))}` + suffix, "live divisor"},
		{"func f(x uint32)uint32{return x%x}" + suffix, "unsupported operator %"},
		{"func f(x uint32)uint32{return x << (1 << x)}" + suffix, "live shift count must be uint32"},
		{"func f(x uint32)uint32{return uint32(int32(x) >> 1)}" + suffix, "unsupported live conversion from int32 to uint32"},
		{"func f(x uint32)uint32{return uint32(x/x)}" + suffix, "live divisor"},
		{"var y uint32; func f(x uint32)uint32{return y >> uint64(1<<32)}" + suffix, "live capture y"},
		{"var y uint32; func f(x uint32)uint32{return 0 << y}" + suffix, "live capture y"},
		{"var y uint32; func f(x uint32)uint32{return min(x,0,y)}" + suffix, "live capture y"},
		{"var y uint32; func f(x uint32)uint32{return 0 &^ y}" + suffix, "live capture y"},
		{"var y uint32; func f(x uint32)uint32{return y % 1}" + suffix, "live capture y"},
		{"var y uint32; func f(x uint32)uint32{if x&0 != 0 {return y};return x}" + suffix, "live capture y"},
		{"func g(x uint32)uint32{return x%x}; func f(x uint32)uint32{return g(x)>>32}" + suffix, "live divisor"},
		{"func f(x uint32)bool{return (1 << x) == 0}" + suffix, "live shift result must be uint32"},
		{"func f(x uint32)uint32{return x/x}" + suffix, "unsupported operator /"},
		{"func f(x uint32)uint32{return f(x)}" + suffix, "scalar expression"},
		{"func g(x uint32)uint32{return f(x)}; func f(x uint32)uint32{return g(x)}" + suffix, "recursive"},
		{"var other func(uint32)uint32; func f(x uint32)uint32{return other(x)}" + suffix, "local named"},
		{"func g()uint32{return 1}; func f(x uint32)uint32{return g()}" + suffix, "one or two"},
		{"func g(x int)uint32{return 1}; func f(x uint32)uint32{return g(2)}" + suffix, "parameters must"},
		{"type flag bool; func g(x flag)bool{return x == true}; func f(x uint32)bool{return g(x!=0)}" + suffix, "parameters must"},
		{"func f(x uint32)uint32{ a:=1;return x+uint32(a)}" + suffix, "local must"},
		{"func f(x uint32)uint32{ a:=x/x;return x+a}" + suffix, "live divisor"},
		{"func f(x uint32)uint32{ a:=x; a++; return a}" + suffix, "immutable"},
		{"func f(x uint32)uint32{ if x=x+1; x>0 {return x}; return 0}" + suffix, "immutable binding"},
		{"func f(x uint32)uint32{ if a,b:=x,x; a>b {return a}; return x}" + suffix, "one immutable binding"},
		{"func f(x uint32)uint32{ if y:=x/x; y>0 {return y}; return x}" + suffix, "live divisor"},
		{"func f(x uint32)uint32{ if x==0{return x}else{return x+1};return x}" + suffix, "one continuation"},
		{`func f(x uint32)bool{return "a"==string(rune(x))}` + suffix, "constant must fit uint32 or bool"},
		{"var ptr *uint32; func f(x uint32)uint32{return *ptr}" + suffix, "scalar expression"},
		{"var ch chan uint32; func f(x uint32)uint32{return <-ch}" + suffix, "unsupported operator <-"},
		{"func f(x uint32)uint32{ if x==0 {}; return x}" + suffix, "empty branch"},
		{"func f(x uint32)uint32{ for{} }" + suffix, "expected return"},
		{kernel + "; var op=lane.OnGPU[uint32,bool]" + strings.Replace(suffix, "lane.OnGPU", "op", 1), "called directly"},
		{kernel + strings.Replace(suffix, "\"alert\"", "\"peak\"", 1), "duplicate name"},
	} {
		put(t, "app.go", prefix+tt.src)
		var out bytes.Buffer
		err := cli.Run([]string{"build", "-o", "bad.mjs"}, &out)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("want %q, got %v", tt.want, err)
		}
		if _, err := os.Stat("bad.mjs"); !os.IsNotExist(err) {
			t.Fatal("emitted rejected candidate")
		}
	}
}

func TestBuilderExit(t *testing.T) {
	application(t)
	var out bytes.Buffer
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func Build(v lane.Event) {
	println("application log")
	v.Child("sample")
	v.Child("sample")
}`)
	const want = `app.go:6: duplicate name "sample" in view`
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err == nil || err.Error() != want || out.Len() != 0 {
		t.Fatalf("expected only the declaration error, got %v and %d output bytes", err, out.Len())
	}
	put(t, "app.go", `package app
import "os"
import "code.hybscloud.com/lane"
func Build(lane.Event) { os.Exit(0) }`)
	if err := cli.Run([]string{"check"}, &out); err == nil || !strings.Contains(err.Error(), "without a linked program") {
		t.Fatalf("builder exit was mistaken for success: %v", err)
	}
	put(t, "app.go", `package app
import "os"
import "code.hybscloud.com/lane"
func Build(lane.Event) {
	println("construction aborted")
	os.Exit(2)
}`)
	if err := cli.Run([]string{"check"}, &out); err == nil || !strings.Contains(err.Error(), "construction aborted") {
		t.Fatalf("lost the failing process's diagnostic: %v", err)
	}
}

func TestWorkspace(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", filepath.Join(dir, "go.work"))
	t.Setenv("GOPROXY", "off")
	put(t, "go.mod", "module example.org/second\n\ngo 1.27\n")
	put(t, "go.work", fmt.Sprintf("go 1.27\nuse (\n .\n %q\n)\n", filepath.ToSlash(root)))
	put(t, "build.go", `package second
import "code.hybscloud.com/lane"
func above(x uint32)bool{return x>1}
func Build(v lane.Event) {
  x:=lane.GPUInput[uint32](v,"input")
  lane.Later(v,"out",lane.OnGPU[uint32](above,x))
}`)
	var out bytes.Buffer
	if err := cli.Run([]string{"explain", "view/out"}, &out); err != nil || !strings.Contains(out.String(), "above(input)") {
		t.Fatal(err, &out)
	}
}

func TestHelp(t *testing.T) {
	// Help must work without loading or executing an application.
	t.Setenv("PATH", t.TempDir())
	for _, args := range [][]string{
		nil, {"help"}, {"-h"}, {"--help"},
		{"check", "-h"}, {"explain", "--help"}, {"build", "-o", "-", "-h"},
	} {
		var out strings.Builder
		if err := cli.Run(args, &out); err != nil || !strings.Contains(out.String(), "trusted") || !strings.Contains(out.String(), "lane explain . tile.id") {
			t.Errorf("lane %v returned %v with output %q", args, err, out.String())
		}
	}
}

func TestUsage(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{
		{"invalid"}, {"check", "a", "b"}, {"explain", "a", "b", "c"}, {"build", "-unsupported"},
		{"check", "."}, {"check", "../../..."}, {"explain", "../../examples/dashboard", "missing"},
	} {
		if err := cli.Run(args, &out); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if err := cli.Run([]string{"check"}, &out); err == nil {
		t.Fatal("compiled without a Go toolchain")
	}
}
