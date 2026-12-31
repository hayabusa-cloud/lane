// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/types"
	"os/exec"
	"slices"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

const module = "code.hybscloud.com/lane"

func goTool(args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if stderr.Len() > 0 {
			return nil, fmt.Errorf("%s", strings.TrimSpace(stderr.String()))
		}
		return nil, err
	}
	return out, nil
}

func load(pattern string) (program.Graph, error) {
	var g program.Graph
	b, err := sources(pattern)
	if err != nil {
		return g, err
	}
	app := b.app
	entry, ok := app.pkg.Scope().Lookup("Build").(*types.Func)
	if !ok {
		return g, fmt.Errorf("%s: missing func Build(lane.Event)", app.ImportPath)
	}
	sig := entry.Signature()
	if sig.TypeParams().Len() != 0 || sig.Params().Len() != 1 || sig.Results().Len() != 0 || !isEvent(sig.Params().At(0).Type()) {
		return g, fmt.Errorf("%s: expected func Build(lane.Event)", b.position(app.ImportPath, entry.Pos()))
	}

	apply, binary, link := b.fresh("LaneApply"), b.fresh("LaneApply2"), b.fresh("LaneLink")
	fields := map[string]string{}
	for _, name := range []string{"Each", "EachWith", "EachIndex", "Zip", "Reduce"} {
		fields[name] = b.fresh("Lane" + name)
	}
	overlay := make(map[string][]byte)
	for _, p := range b.declarations {
		b.instrument(p, overlay, apply, binary, fields)
	}
	sitePath, err := b.freshPath(b.packages[module], "lane_site", ".go")
	if err != nil {
		return g, err
	}
	overlay[sitePath] = fmt.Appendf(nil, siteSource, apply, binary, fields["Each"], fields["EachWith"], fields["EachIndex"], fields["Zip"], fields["Reduce"], link)
	driver := fmt.Appendf(nil, driverSource, app.ImportPath, link)
	g, err = b.construct(driver, overlay)
	if err != nil {
		return g, err
	}

	for i := range g.Nodes {
		g.BindFieldOrigin(i)
		n := &g.Nodes[i]
		if !n.HasKernel() {
			continue
		}
		if n.Site == 0 {
			return g, fmt.Errorf("%s: kernel operators must be called directly with a named function as the first argument", app.ImportPath)
		}
		site := b.sites[n.Site-1]
		if site.err != nil {
			return g, site.err
		}
		n.Site, n.Kernel = site.code.Entry.Symbol, site.code
	}
	return g, nil
}

func isEvent(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == module+"/internal/program" && n.Obj().Name() == "Event"
}

// Go checks the helper name against excluded Go files and embedded data
// as well as selected sources, even on case-sensitive filesystems.
func (p *source) hasInput(name string) bool {
	match := func(file string) bool { return strings.EqualFold(file, name) }
	return slices.ContainsFunc(p.GoFiles, match) ||
		slices.ContainsFunc(p.IgnoredGoFiles, match) ||
		slices.ContainsFunc(p.EmbedFiles, match)
}

// A dot import can expose these generated names in any declaration package.
func (b *project) fresh(name string) string {
	for slices.ContainsFunc(b.declarations, func(p *source) bool { return declares(p.pkg.Scope(), name) }) {
		name += "_"
	}
	return name
}

func declares(scope *types.Scope, name string) bool {
	if scope.Lookup(name) != nil {
		return true
	}
	for child := range scope.Children() {
		if declares(child, name) {
			return true
		}
	}
	return false
}

// Resolve bodies before package initialization or Build can change the
// selected files. Only a site used by construction can reject the program.
type callSite struct {
	code *program.Kernel
	err  error
}

func (b *project) site(caller *source, op string, call *ast.CallExpr) callSite {
	at := b.position(caller.ImportPath, call.Pos())
	f, entry, err := b.compile(call.Args[0])
	if err != nil {
		return callSite{err: &callError{err, "used by " + op, at}}
	}
	if f == nil {
		return callSite{err: fmt.Errorf("%s: %s requires a named function in a Go package", at, op)}
	}
	name := f.Name()
	if path := f.Pkg().Path(); path != b.app.ImportPath {
		name = path + "." + name
	}
	return callSite{code: &program.Kernel{Name: name, At: at.String(), Entry: entry}}
}

func (b *project) instrument(p *source, overlay map[string][]byte, apply, binary string, fields map[string]string) {
	for _, file := range p.files {
		type edit struct {
			start, end int
			code       string
		}
		var edits []edit
		src := b.fs.File(file.Pos())
		for n := range ast.Preorder(file) {
			c, ok := n.(*ast.CallExpr)
			// Every kernel operator takes a function and at least one value.
			// A single multi-valued argument must remain the only argument.
			// Leave it at site zero so only an actual invocation fails.
			if !ok || len(c.Args) < 2 {
				continue
			}
			fn := ast.Unparen(c.Fun)
			switch f := fn.(type) {
			case *ast.IndexListExpr:
				fn = ast.Unparen(f.X)
			case *ast.IndexExpr:
				fn = ast.Unparen(f.X)
			}
			if sel, ok := fn.(*ast.SelectorExpr); ok {
				fn = sel.Sel
			}
			id, ok := fn.(*ast.Ident)
			if !ok {
				continue
			}
			obj, ok := b.info.Uses[id].(*types.Func)
			if !ok || obj.Pkg() == nil || obj.Pkg().Path() != module {
				continue
			}
			replacement, field := fields[obj.Name()]
			var place program.Place
			if !field {
				switch obj.Name() {
				case "Map", "Map2":
					place = program.Auto
				case "OnCPU", "OnCPU2":
					place = program.CPU
				case "OnGPU", "OnGPU2":
					place = program.GPU
				default:
					continue
				}
				replacement = apply
				if strings.HasSuffix(obj.Name(), "2") {
					replacement = binary
				}
			}
			site := b.site(p, obj.Name(), c)
			b.sites = append(b.sites, site)
			pos := src.Offset(c.Lparen) + 1
			args := fmt.Sprintf("%d,", len(b.sites))
			if !field {
				args += fmt.Sprintf("%d,", place)
			}
			edits = append(edits, edit{src.Offset(id.Pos()), src.Offset(id.End()), replacement},
				edit{pos, pos, args})
		}
		if len(edits) == 0 {
			continue
		}
		data := b.contents[src.Name()]
		slices.SortFunc(edits, func(a, b edit) int { return a.start - b.start })
		var buf bytes.Buffer
		previous := 0
		for _, change := range edits {
			buf.Write(data[previous:change.start])
			buf.WriteString(change.code)
			previous = change.end
		}
		buf.Write(data[previous:])
		overlay[src.Name()] = buf.Bytes()
	}
}

const siteSource = `package lane
import "code.hybscloud.com/lane/internal/program"
func %s[A,B uint32 | bool | float32](site int, place program.Place, f func(A)B, x Value[A]) Value[B] {
	return program.Apply(site,place,f,x)
}
func %s[A,B,C uint32 | bool | float32](site int, place program.Place, f func(A,B)C, x Value[A], y Value[B]) Value[C] {
	return program.Apply2(site,place,f,x,y)
}
func %s(site int,f func(uint32)uint32,x Value[[]uint32]) Value[[]uint32] {
	return program.Each(site,f,x)
}
func %s[T uint32 | bool | float32](site int,f func(uint32,T)uint32,x Value[[]uint32],param Value[T]) Value[[]uint32] {
	return program.EachWith(site,f,x,param)
}
func %s(site int,f func(uint32,uint32)uint32,x Value[[]uint32]) Value[[]uint32] {
	return program.EachIndex(site,f,x)
}
func %s(site int,f func(uint32,uint32)uint32,x,y Value[[]uint32]) Value[[]uint32] {
	return program.Zip(site,f,x,y)
}
func %s(site int,f func(uint32,uint32)uint32,x Value[[]uint32]) Value[uint32] {
	return program.Reduce(site,f,x)
}
func %s(build func(Event)) (program.Graph, error) {
	return program.Link(build)
}
`

const driverSource = `package main
import (
	"encoding/json"
	"fmt"
	"os"
	app %q
	"code.hybscloud.com/lane"
)
func main() {
	g, err := lane.%s(app.Build)
	var result any = g
	if err != nil { result = struct{ Diagnostic string }{err.Error()} }
	data, err := json.Marshal(result)
	if err == nil { err = os.WriteFile(os.Args[1], data, 0600) }
	if err != nil { fmt.Fprintln(os.Stderr,err); os.Exit(1) }
}
`
