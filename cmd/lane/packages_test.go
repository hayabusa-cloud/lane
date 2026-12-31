// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cli "code.hybscloud.com/lane/cmd/lane"
)

func TestPackageComposition(t *testing.T) {
	application(t)
	for _, dir := range []string{"red", "blue"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Both packages and both functions have the same spelling. Only red
	// declares lane operations. A helper can contribute the same site twice.
	put(t, "red/red.go", `package rule
import . "code.hybscloud.com/lane"
func Adjust(x uint32) uint32 {return x+2}
func Apply(x Value[uint32]) Value[uint32] {
    LaneApply:=x
    return Map(Adjust,LaneApply)
}
func Unused(x Value[uint32]) Value[uint32] {return Map(func(v uint32)uint32{return v},x)}
`)
	put(t, "blue/blue.go", `package rule
import left "example.org/app/red"
func Adjust(x uint32) uint32 {return left.Adjust(x)*3}
`)
	put(t, "app.go", `package app
import (
    "code.hybscloud.com/lane"
    red "example.org/app/red"
    blue "example.org/app/blue"
)
func Build(v lane.Event) {
    LaneApply_:=lane.CPUInput[uint32](v,"x")
    y:=red.Apply(LaneApply_)
    lane.Now(v,"first",y)
    lane.Now(v,"second",lane.Map(red.Adjust,y))
    lane.Now(v,"third",lane.Map(blue.Adjust,red.Apply(y)))
}`)
	var trace, js bytes.Buffer
	if err := cli.Run([]string{"explain"}, &trace); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"example.org/app/blue.Adjust(", "example.org/app/red.Adjust(", "at ./red/red.go:", "at app.go:"} {
		if !strings.Contains(trace.String(), want) {
			t.Fatalf("missing %q in %s", want, &trace)
		}
	}
	if err := cli.Run([]string{"build", "-o", "-"}, &js); err != nil {
		t.Fatal(err)
	}
	code := js.String()
	if strings.Count(code, "function cpu") != 2 || strings.Count(code, "x + 2") != 1 || strings.Contains(code, "GPUBuffer") {
		t.Fatal(&js)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for replay")
	}
	js.WriteString(`
const open = await create();
for (const x of [0, 5, 0xfffffffe, 0xffffffff]) {
  const {first, second, third} = open({x}).results;
  if (first !== (x + 2) >>> 0 || second !== (x + 4) >>> 0 || third !== (3 * (x + 6)) >>> 0)
    throw Error(JSON.stringify({x,first,second,third}));
}
`)
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module")
	cmd.Stdin = &js
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, log)
	}
}

// An uncalled helper may pass a whole argument list as one Go expression.
// Only an executed declaration needs an explicit kernel.
func TestMultiValuedArguments(t *testing.T) {
	application(t)
	put(t, "helpers.go", `package app
import "code.hybscloud.com/lane"
func inc(x uint32) uint32 { return x+1 }
func pair(x lane.Value[uint32]) (func(uint32) uint32, lane.Value[uint32]) { return inc, x }
func scalar(x lane.Value[uint32]) lane.Value[uint32] { return lane.Map(pair(x)) }
func fields(x lane.Value[[]uint32]) (func(uint32) uint32, lane.Value[[]uint32]) { return inc, x }
func field(x lane.Value[[]uint32]) lane.Value[[]uint32] { return lane.Each(fields(x)) }
`)
	const app = `package app
import "code.hybscloud.com/lane"
func Build(v lane.Event) {
    x := lane.CPUInput[uint32](v,"x")
    lane.Now(v,"result",lane.Map(inc,x))
}`
	put(t, "app.go", app)
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil || !strings.Contains(out.String(), "x + 1") {
		t.Fatalf("unused helpers changed the live kernel: %v\n%s", err, &out)
	}
	put(t, "app.go", strings.Replace(app, "lane.Map(inc,x)", "scalar(x)", 1))
	out.Reset()
	err := cli.Run([]string{"build", "-o", "-"}, &out)
	if err == nil || !strings.Contains(err.Error(), "named function") || out.Len() != 0 {
		t.Fatalf("expected a kernel diagnostic, got %v and %d bytes", err, out.Len())
	}
}

// The defining function and the caller's file, line and column all
// coincide. Only the package containing the operator identifies each use.
func TestCallerLocations(t *testing.T) {
	application(t)
	for _, dir := range []string{"left", "right", "step"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, "step/step.go", "package step\nfunc Next(x uint32)uint32{return x+1}")
	const caller = `package feature
import "code.hybscloud.com/lane"
import "example.org/app/step"
func Apply(x lane.Value[uint32])lane.Value[uint32]{
    return lane.Map(step.Next,x)
}`
	put(t, "left/operator.go", caller)
	put(t, "right/operator.go", caller)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
import first "example.org/app/left"
import second "example.org/app/right"
func Build(v lane.Event) {
    x := lane.CPUInput[uint32](v,"x")
    lane.Now(v,"answer",second.Apply(first.Apply(x)))
}`)
	for _, args := range [][]string{{"explain"}, {"explain", ".", "answer"}} {
		var out bytes.Buffer
		if err := cli.Run(args, &out); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"example.org/app/step.Next(v0) at ./left/operator.go:5:12",
			"example.org/app/step.Next(v1) at ./right/operator.go:5:12",
		} {
			if strings.Count(out.String(), want) != 1 {
				t.Fatalf("expected one %q in %s", want, &out)
			}
		}
	}
}

// The same call graph feeds the CPU and two separate shaders. Leaf is
// both an operator argument and a helper. Only the first shader needs pair.
func TestFunctionScopes(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"

func leaf(x uint32) uint32 {return x+41}
func twice(x uint32) uint32 {return leaf(x)*2}
func pair(x uint32) uint32 {a:=twice(x);return leaf(x)+a}
func unused(x uint32) uint32 {return x+73}
func never(v lane.Value[uint32]) { lane.Map(unused,v) }

func Build(v lane.Event) {
    x:=lane.CPUInput[uint32](v,"x")
    lane.Now(v,"p",lane.Map(pair,x))
    lane.Now(v,"l",lane.Map(leaf,x))
    lane.Later(v,"a",lane.OnGPU(leaf,x))
    lane.Later(v,"b",lane.OnGPU(twice,x))
    lane.Later(v,"c",lane.OnGPU(pair,x))
    child:=v.Child("next")
    lane.Later(child,"d",lane.OnGPU(twice,lane.GPUInput[uint32](child,"y")))
}`)
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	scopes := strings.Split(out.String(), "@group(0) @binding(0)")
	if len(scopes) != 3 {
		t.Fatalf("expected a module with two shaders, got %d scopes", len(scopes))
	}
	for i, code := range scopes {
		prefix, multiply := "fn op", " * 2u"
		if i == 0 {
			prefix, multiply = "function cpu", "Math.imul("
		}
		want := 3
		if i == 2 {
			want = 2
		}
		leaf := strings.Index(code, "x + 41")
		twice := strings.Index(code, multiply)
		pair := strings.Index(code, " + t0")
		if strings.Count(code, prefix) != want || strings.Contains(code, "x + 73") ||
			strings.Count(code, "x + 41") != 1 || twice < leaf ||
			(want == 3 && pair < twice) || (want == 2 && pair >= 0) {
			t.Errorf("wrong functions or dependency order in scope %d:\n%s", i, code)
		}
	}
}

// A failed native build must leave a previously usable browser module alone.
func TestUnavailableBuildDirectory(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func Build(v lane.Event){lane.Now(v,"out",lane.CPUInput[uint32](v,"x"))}`)
	const previous = "export const first = true;"
	put(t, "app.mjs", previous)
	root := t.TempDir()
	t.Setenv("GOTMPDIR", root)
	missing := filepath.Join(root, "missing")
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, missing)
	}
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "app.mjs"}, &out); !os.IsNotExist(err) || out.Len() != 0 {
		t.Fatal("expected a missing temporary directory", err, &out)
	}
	if data, err := os.ReadFile("app.mjs"); err != nil || string(data) != previous {
		t.Fatal("replaced existing module", err)
	}
}

func TestSourceOverlay(t *testing.T) {
	application(t)
	for _, dir := range []string{"rules", "edits"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const app = `package app
import (
    "code.hybscloud.com/lane"
    "example.org/app/rules"
)
func Build(v lane.Event) {
    x := lane.CPUInput[uint32](v,"x")
    lane.Now(v,"disk-"+label,lane.Map(rules.Next,x))
    lane.Later(v,"gpu",lane.OnGPU(rules.Next,x))
}`
	put(t, "app.go", app)
	put(t, "rules/next.go", "package rules\nfunc Next(x uint32) uint32 { return x+1 }")
	put(t, "name.go", `package app; const label = "old"`)
	put(t, "edits/app", strings.Replace(app, "disk-", "selected-", 1))
	put(t, "edits/next", "package rules\nfunc Next(x uint32) uint32 { return x+42 }")
	put(t, "edits/name", `package app; const label = "new"`)
	// The instrumented caller, imported kernel and untouched construction
	// helper must all come from the same selection.
	put(t, "edits/first.json", `{"Replace":{
        "./app.go":"edits/app", "rules/next.go":"edits/next", "name.go":"edits/name"
    }}`)
	t.Setenv("GOFLAGS", "-overlay=edits/first.json")
	var out bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`results["selected-new"]`, "x + 42)", "x + 42u)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in emitted module", want)
		}
	}

	// Move the caller and label to virtual files. Explanations should name
	// the logical caller, even when its backing file lives elsewhere.
	put(t, "edits/second set.json", `{"Replace":{
        "app.go":"", "scene.go":"edits/app", "name.go":"", "label.go":"edits/name"
    }}`)
	t.Setenv("GOFLAGS", "-overlay=edits/first.json '--overlay=edits/second set.json'")
	out.Reset()
	if err := cli.Run([]string{"explain", ".", "selected-new"}, &out); err != nil || !strings.Contains(out.String(), "at scene.go:") {
		t.Fatal(err, &out)
	}
	if data, err := os.ReadFile("app.go"); err != nil || string(data) != app {
		t.Fatal("changed app.go", err)
	}
}

// The same path can be compiler input and application data. Build observes
// both the directory entries and the bytes selected by the caller.
func TestEmbeddedInputs(t *testing.T) {
	application(t)
	const app = `package app

import (
    "embed"
    "strings"
    "code.hybscloud.com/lane"
)

//go:embed *
var files embed.FS

//go:embed app.go
var source string

func inc(x uint32) uint32 { return x+1 }
func Build(e lane.Event) {
    x := lane.CPUInput[uint32](e,"x")
    key := "rewritten"
    if strings.Contains(source, "lane."+"OnCPU(") {
        key = "original"
    }
    lane.Now(e,key,lane.OnCPU(inc,x))
    entries,err := files.ReadDir(".")
    if err != nil { panic(err) }
    for _,entry := range entries {
        if entry.IsDir() {
            data,err := files.ReadFile(entry.Name()+"/main.go")
            if err != nil { panic(err) }
            label,_,_ := strings.Cut(string(data),"\n")
            lane.Now(e,entry.Name()+"-"+label,x)
        }
    }
}`
	if err := os.Mkdir("scene", 0700); err != nil {
		t.Fatal(err)
	}
	put(t, "scene/main.go", "first")
	put(t, "app.go", app)
	check := func(want, asset, driver string) {
		t.Helper()
		var js bytes.Buffer
		if err := cli.Run([]string{"build", "-o", "-"}, &js); err != nil {
			t.Fatal(err)
		}
		output := js.String()
		for _, name := range []string{want, "scene-" + asset} {
			if !strings.Contains(output, `results["`+name+`"]`) {
				t.Errorf("missing result %q", name)
			}
		}
		if driver == "" {
			if strings.Contains(output, "_lanebuild") {
				t.Error("embedded the compiler's virtual driver")
			}
		} else if !strings.Contains(output, `results["_lanebuild-`+driver+`"]`) {
			t.Errorf("lost selected driver data %q", driver)
		}
	}
	check("original", "first", "")

	// A virtual descendant reserves the whole directory for the caller.
	// Only the embedded data changes on the next build.
	put(t, "edited", strings.Replace(app, `"original"`, `"selected"`, 1))
	put(t, "asset", "second")
	data := filepath.Join(t.TempDir(), "data")
	put(t, "edits.json", fmt.Sprintf(`{"Replace":{"app.go":"edited","scene/main.go":"asset","_lanebuild/main.go":%q}}`, data))
	t.Setenv("GOFLAGS", "-overlay=edits.json")
	for _, name := range []string{"one", "two"} {
		put(t, data, name)
		check("selected", "second", name)
	}
}

func TestEmbedToolArguments(t *testing.T) {
	application(t)
	put(t, "app.go", `package app
import (
    _ "embed"
    "strings"
    "code.hybscloud.com/lane"
)
//go:embed app.go
var source string
func inc(x uint32) uint32 { return x+1 }
func Build(e lane.Event) {
    if !strings.Contains(source,"lane."+"OnCPU(") { panic("embedded instrumented source") }
    lane.Now(e,"next",lane.OnCPU(inc,lane.CPUInput[uint32](e,"x")))
}`)
	check := func(t *testing.T) {
		t.Helper()
		var trace bytes.Buffer
		if err := cli.Run([]string{"explain"}, &trace); err != nil || !strings.Contains(trace.String(), "view/next: Now") {
			t.Fatal(err, &trace)
		}
	}
	t.Run("temporary path", func(t *testing.T) {
		tmp := filepath.Join(t.TempDir(), `a 'single' and "double" quote`)
		if err := os.Mkdir(tmp, 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", tmp)
		check(t)
	})
	t.Run("caller arguments", func(t *testing.T) {
		// The wrapper owns its -embedcfg option even during version probes.
		wrapper := filepath.Join(t.TempDir(), "wrapper.sh")
		put(t, wrapper, `test "$1" = -embedcfg && test "$2" = "wrapper settings" || exit 2
shift 2
exec "$@"
`)
		t.Setenv("GOFLAGS", fmt.Sprintf(`'-toolexec=sh %q -embedcfg "wrapper settings"'`, wrapper))
		check(t)
	})
}

// Both candidate driver directories are files, one on disk and one in
// the overlay. The relative temporary directory is itself embedded.
func TestPrivateBuildPaths(t *testing.T) {
	application(t)
	t.Setenv("GOTMPDIR", t.TempDir())
	if err := os.Mkdir("assets", 0700); err != nil {
		t.Fatal(err)
	}
	put(t, "assets/label", "scene")
	put(t, "_lanebuild", "first")
	put(t, "inputs.json", `{"Replace":{"_lanebuild_":"assets/label"}}`)
	put(t, "app.go", `package app
import (
    "embed"
    "strings"
    "code.hybscloud.com/lane"
)
//go:embed *
var files embed.FS
//go:embed assets
var assets embed.FS
//go:embed app.go
var source string
func inc(x uint32) uint32 { return x+1 }
func Build(e lane.Event) {
    entries,err := assets.ReadDir("assets")
    if err!=nil || len(entries)!=1 || entries[0].Name()!="label" { panic("unexpected scratch data") }
    first,err:=files.ReadFile("_lanebuild")
    if err!=nil || string(first)!="first" { panic("lost application file") }
    second,err:=files.ReadFile("_lanebuild_")
    if err!=nil || string(second)!="scene" { panic("lost virtual file") }
    entries,err = files.ReadDir(".")
    if err!=nil { panic(err) }
    for _, entry := range entries {
        if entry.IsDir() && entry.Name()!="assets" { panic("unexpected driver data") }
    }
    if !strings.Contains(source,"lane."+"OnCPU(") { panic("changed source") }
    lane.Now(e,"ready",lane.OnCPU(inc,lane.CPUInput[uint32](e,"x")))
}`)
	t.Setenv("GOFLAGS", "-overlay=inputs.json")
	t.Setenv("TMPDIR", "assets")
	var js bytes.Buffer
	if err := cli.Run([]string{"build", "-o", "-"}, &js); err != nil || !strings.Contains(js.String(), `results["ready"]`) {
		t.Fatal(err, &js)
	}
}

// The caller's overlay adds a directory and a case variant of the next
// helper name. Neither shows up in GoFiles or IgnoredGoFiles.
func TestSiteOverlay(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	application(t)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
func Build(e lane.Event) {
    lane.Now(e,lane.Prefix+lane.Suffix,lane.CPUInput[uint32](e,"x"))
}`)
	put(t, "labels", `package lane
import _ "embed"
//go:embed lane_site.go/label
var Prefix string
//go:embed Lane_site_.GO
var Suffix string
`)
	put(t, "first", "selected")
	put(t, "second", "Label")
	put(t, "edits.json", fmt.Sprintf(`{"Replace":{%q:"labels",%q:"first",%q:"second"}}`,
		filepath.Join(root, "labels.go"), filepath.Join(root, "lane_site.go", "label"), filepath.Join(root, "Lane_site_.GO")))
	t.Setenv("GOFLAGS", "-overlay=edits.json")
	var trace bytes.Buffer
	if err := cli.Run([]string{"explain"}, &trace); err != nil || !strings.Contains(trace.String(), "view/selectedLabel: Now") {
		t.Fatal(err, &trace)
	}
}

func TestKernelSnapshot(t *testing.T) {
	application(t)
	if err := os.Mkdir("rules", 0700); err != nil {
		t.Fatal(err)
	}
	put(t, "rules/next.go", "package rules\nfunc Next(x uint32)uint32{return x+1}")
	// A source generator in trusted construction prepares the next build.
	// Both the native declaration and this module must see the old function.
	put(t, "app.go", `package app
import (
    "os"
    "code.hybscloud.com/lane"
    "example.org/app/rules"
)
func Build(v lane.Event){
    lane.Now(v,"next",lane.Map(rules.Next,lane.CPUInput[uint32](v,"x")))
    if err:=os.WriteFile("rules/next.go",[]byte("package rules\nfunc Next(x uint32)uint32{return x+9}"),0600);err!=nil{panic(err)}
}`)
	for _, want := range []string{"x + 1", "x + 9"} {
		var out bytes.Buffer
		if err := cli.Run([]string{"build", "-o", "-"}, &out); err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q, got %v and %s", want, err, &out)
		}
	}
}

// The first use of the failing kernel is never constructed. Its operator
// and location must not be attached to the shared diagnostic.
func TestKernelTrace(t *testing.T) {
	application(t)
	for _, dir := range []string{"steps", "engine"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, "steps/math.go", `package steps
var bias uint32
func Add(x uint32) uint32 {return x+bias}
`)
	put(t, "engine/engine.go", `package engine
import "example.org/app/steps"
import "code.hybscloud.com/lane"
func unused(x lane.Value[uint32]) {lane.OnGPU(steps.Add,x)}
func Next(x uint32) uint32 {return steps.Add(x)}
func Tick(x lane.Value[uint32]) lane.Value[uint32] {
 return lane.Map(Next,x)
}`)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
import "example.org/app/engine"
func Build(v lane.Event) {
 x:=lane.CPUInput[uint32](v,"x")
 lane.Now(v,"result",engine.Tick(x))
}`)
	const want = `./steps/math.go:3:37: kernel Add: live capture bias
  called by Next at ./engine/engine.go:5:36
  used by Map at ./engine/engine.go:7:9`
	var out bytes.Buffer
	err := cli.Run([]string{"build", "-o", "-"}, &out)
	if err == nil || err.Error() != want || out.Len() != 0 {
		t.Fatalf("want %q, got %v and %d bytes", want, err, out.Len())
	}
	for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(err) {
		err = cause
	}
	if first, _, _ := strings.Cut(want, "\n"); err.Error() != first {
		t.Fatalf("lost the original kernel error: %v", err)
	}
}

func TestImportedDiagnostics(t *testing.T) {
	application(t)
	if err := os.Mkdir("feature", 0700); err != nil {
		t.Fatal(err)
	}
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
import "example.org/app/feature"
func Build(v lane.Event){lane.Now(v,"x",lane.Map(feature.Kernel,lane.CPUInput[uint32](v,"in")))}`)
	for _, tc := range []struct{ src, want string }{
		{"var state uint32; func Kernel(x uint32)uint32{return x+state}", "live capture state"},
		{"func Kernel(x uint32)uint32{return Kernel(x)}", "recursive"},
		{"type S struct{};func (S) Add(x uint32)uint32{return x+1};func Add(x uint32)uint32{return x};func Kernel(x uint32)uint32{return S{}.Add(x)}", "local named"},
		{`import "math/bits";func Kernel(x uint32)uint32{return bits.Reverse32(x)}`, "unsupported standard library function math/bits.Reverse32"},
	} {
		put(t, "feature/kernel.go", "package feature\n"+tc.src)
		var out bytes.Buffer
		if err := cli.Run([]string{"build", "-o", "-"}, &out); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "kernel.go:2:") || out.Len() != 0 {
			t.Fatalf("expected %q in kernel.go, got %v and %d bytes", tc.want, err, out.Len())
		}
	}
}

// A call that needs C declarations cannot be reconstructed from Go syntax.
func TestGoSourceBoundary(t *testing.T) {
	if raw, err := exec.CommandContext(t.Context(), "go", "env", "CGO_ENABLED").Output(); err != nil || strings.TrimSpace(string(raw)) != "1" {
		t.Skip("requires cgo")
	}
	application(t)
	if err := os.Mkdir("feature", 0700); err != nil {
		t.Fatal(err)
	}
	const c = `import "C"
func Inc(x uint32)uint32{return x+1}
`
	put(t, "feature/feature.go", "package feature\n"+c)
	for _, call := range []string{"feature.Inc", "inc", "Inc"} {
		src := `package app
import "code.hybscloud.com/lane"
import "example.org/app/feature"
`
		if call == "Inc" {
			src += c
		}
		put(t, "app.go", src+`func inc(x uint32)uint32{return feature.Inc(x)}
func Build(v lane.Event){lane.Now(v,"result",lane.Map(`+call+`,lane.CPUInput[uint32](v,"x")))}`)
		var js bytes.Buffer
		if err := cli.Run([]string{"build", "-o", "-"}, &js); err == nil || !strings.Contains(err.Error(), "pure Go package") || js.Len() != 0 {
			t.Fatalf("expected cgo diagnostic for %s: %v", call, err)
		}
	}
}

// Build a file proxy from the checkout. No external server or user cache
// participates, even on a machine that already has lane installed.
func publish(t *testing.T, dir, path string, src map[string]string) {
	t.Helper()
	dst := filepath.Join(dir, path, "@v")
	if err := os.MkdirAll(dst, 0700); err != nil {
		t.Fatal(err)
	}
	const v = "v0.0.1"
	put(t, filepath.Join(dst, v+".info"), `{"Version":"v0.0.1","Time":"2026-01-01T00:00:00Z"}`)
	put(t, filepath.Join(dst, v+".mod"), src["go.mod"])
	var data bytes.Buffer
	w := zip.NewWriter(&data)
	for file, text := range src {
		entry, err := w.Create(path + "@" + v + "/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dst, v+".zip"), data.String())
}

func TestCachedModules(t *testing.T) {
	proxy := t.TempDir()
	files := make(map[string]string)
	// Package the actual declaration sources, including new graph operators.
	src, err := filepath.Glob("../../internal/program/*.go")
	if err != nil {
		t.Fatal(err)
	}
	filesToCopy := []string{"go.mod", "lane.go"}
	for _, path := range src {
		if !strings.HasSuffix(path, "_test.go") {
			filesToCopy = append(filesToCopy, "internal/program/"+filepath.Base(path))
		}
	}
	for _, file := range filesToCopy {
		b, err := os.ReadFile(filepath.Join("../..", file))
		if err != nil {
			t.Fatal(err)
		}
		files[file] = string(b)
	}
	// Successive helper names collide with a selected source, an excluded
	// source under case folding and an embedded directory in the module.
	files["lane_site.go"] = `package lane
import "embed"
const LaneApply uint32 = 5
//go:embed *.go
var assets embed.FS
func init() {
    if data,err:=assets.ReadFile("lane_site__.go/label"); err!=nil || string(data)!="cached" {
        panic("lost embedded directory")
    }
}`
	files["Lane_site_.go"] = "//go:build ignore\n\npackage lane\n"
	files["lane_site__.go/label"] = "cached"
	publish(t, proxy, "code.hybscloud.com/lane", files)
	const feature = `package feature
import "code.hybscloud.com/lane"
func Scale(x uint32)uint32{return x*lane.LaneApply}
func Apply(x lane.Value[uint32])lane.Value[uint32]{return lane.OnGPU(Scale,x)}`
	publish(t, proxy, "example.org/feature", map[string]string{
		"go.mod":     "module example.org/feature\n\ngo 1.27\n\nrequire code.hybscloud.com/lane v0.0.1\n",
		"feature.go": feature,
		"scene/scene.go": `package scene
import (
  "embed"
  "code.hybscloud.com/lane"
  "example.org/feature"
)
//go:embed *
var assets embed.FS
func Build(e lane.Event) {
  if _, err := assets.ReadDir("_lanebuild"); err == nil { panic("embedded a mounted driver") }
  lane.Later(e,"answer",feature.Apply(lane.GPUInput[uint32](e,"input")))
}`,
	})
	cache := t.TempDir()
	work := t.TempDir()
	t.Chdir(work)
	t.Setenv("GOWORK", "off")
	t.Setenv("GOMODCACHE", cache)
	// Let testing remove its private cache, including extracted directories.
	t.Setenv("GOFLAGS", "-modcacherw")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String())
	const mod = "module example.org/app\n\ngo 1.27\n\nrequire code.hybscloud.com/lane v0.0.1\nrequire example.org/feature v0.0.1\n"
	const workspace = "go 1.27\nuse .\n"
	put(t, "go.mod", mod)
	put(t, "app.go", `package app
import "code.hybscloud.com/lane"
import "example.org/feature"
import "embed"
import "strings"
//go:embed *.mod
var manifests embed.FS
func Build(e lane.Event){
    for _, name := range []string{"go.mod", "editor session.mod"} {
        data,err:=manifests.ReadFile(name)
        if err!=nil || strings.Contains(string(data),"replace") { panic("embedded a private module replacement") }
    }
    x:=lane.GPUInput[uint32](e,"x")
    lane.Later(e,"a",feature.Apply(x))
    lane.Later(e,"b",lane.OnGPU(feature.Scale,x))
}`)
	cmd := exec.CommandContext(t.Context(), "go", "mod", "download", "code.hybscloud.com/lane", "example.org/feature")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	t.Setenv("GOPROXY", "off")
	put(t, "go.work", workspace)
	// Mounting a cached module must preserve the selected manifest. The
	// application path and workspace membership both depend on the overlay.
	edited := strings.Replace(mod, "example.org/app", "example.org/edited", 1)
	put(t, "selected.mod", edited)
	put(t, "empty.work", "go 1.27\n")
	put(t, "overlay.json", `{"Replace":{"go.mod":"selected.mod","empty.work":"go.work"}}`)
	// The alternate manifest has its own sum file. Both its contents
	// and the location for temporary replacements matter to the driver.
	put(t, "editor session.mod", mod)
	put(t, "editor.json", `{"Replace":{"editor session.mod":"selected.mod","editor session.sum":"go.sum"}}`)
	for _, tc := range []struct{ workspace, flags string }{
		{"off", "-overlay=overlay.json"},
		{filepath.Join(work, "empty.work"), "-overlay=overlay.json"},
		{"off", "-modfile=go.mod '--modfile=editor session.mod' -overlay=editor.json"},
	} {
		t.Setenv("GOWORK", tc.workspace)
		t.Setenv("GOFLAGS", "-modcacherw "+tc.flags)
		var js bytes.Buffer
		if err := cli.Run([]string{"build", "-o", "-"}, &js); err != nil {
			t.Fatalf("%s: %v", tc.flags, err)
		}
		if strings.Count(js.String(), "fn op") != 1 || !strings.Contains(js.String(), "x * 5u") || strings.Count(js.String(), " = op") != 2 {
			t.Fatal(&js)
		}
	}
	t.Setenv("GOFLAGS", "-modcacherw")
	t.Setenv("GOWORK", filepath.Join(work, "go.work"))
	var trace bytes.Buffer
	if err := cli.Run([]string{"explain", "example.org/feature/scene", "answer"}, &trace); err != nil || !strings.Contains(trace.String(), "example.org/feature.Scale(input)") ||
		!strings.Contains(trace.String(), "at example.org/feature/feature.go:") {
		t.Fatal(err, &trace)
	}
	for name, want := range map[string]string{
		"go.mod": mod, "go.work": workspace, "selected.mod": edited, "editor session.mod": mod,
		filepath.Join(cache, "example.org/feature@v0.0.1/feature.go"):       feature,
		filepath.Join(cache, "code.hybscloud.com/lane@v0.0.1/lane.go"):      files["lane.go"],
		filepath.Join(cache, "code.hybscloud.com/lane@v0.0.1/lane_site.go"): files["lane_site.go"],
	} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Fatalf("changed %s: %v", name, err)
		}
	}
}
