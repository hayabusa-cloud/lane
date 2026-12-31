// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// go list selects the files and the unique package for each import path.
// Only declaration packages and referenced kernel bodies need syntax.
type source struct {
	Dir, Name, ImportPath, Export string
	GoFiles, IgnoredGoFiles       []string
	EmbedPatterns, EmbedFiles     []string
	CgoFiles, Imports             []string
	DepOnly, Standard             bool
	Module                        *moduleSource

	files []*ast.File
	pkg   *types.Package
}

type project struct {
	app          *source
	packages     map[string]*source
	declarations []*source
	fs           *token.FileSet
	modFile      string
	workFile     string
	toolExec     string
	overlay      map[string]string
	info         types.Info
	config       types.Config
	bodies       map[types.Object]*ast.FuncDecl
	contents     map[string][]byte
	sites        []callSite
	compiled     map[*types.Func]definition
	symbols      int
}

// Positions use logical package paths, independent of checkout and
// module cache directories. A call belongs to its caller's package.
func (b *project) position(pkg string, pos token.Pos) token.Position {
	at := b.fs.Position(pos)
	at.Filename = filepath.Base(at.Filename)
	if pkg == b.app.ImportPath {
		return at
	}
	if sub, ok := strings.CutPrefix(pkg, b.app.ImportPath+"/"); ok {
		pkg = "./" + sub
	}
	at.Filename = pkg + "/" + at.Filename
	return at
}

func sources(pattern string) (*project, error) {
	out, err := goTool("list", "-deps", "-export", "-json=Dir,Name,ImportPath,Export,GoFiles,IgnoredGoFiles,EmbedPatterns,EmbedFiles,CgoFiles,DepOnly,Standard,Imports,Module", "--", pattern)
	if err != nil {
		return nil, err
	}
	b := &project{
		packages: make(map[string]*source),
		fs:       token.NewFileSet(),
		info:     types.Info{Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object), Types: make(map[ast.Expr]types.TypeAndValue)},
		bodies:   make(map[types.Object]*ast.FuncDecl),
		contents: make(map[string][]byte),
		compiled: make(map[*types.Func]definition),
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p source
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		b.packages[p.ImportPath] = &p
		if !p.DepOnly {
			if b.app != nil {
				return nil, fmt.Errorf("select exactly one application package")
			}
			b.app = &p
		}
		// The package receiving the generated helpers also owns names
		// that must survive instrumentation.
		if !p.DepOnly || p.ImportPath == module || slices.Contains(p.Imports, module) {
			b.declarations = append(b.declarations, &p)
		}
	}
	app := b.app
	if app == nil || app.Name == "main" || app.ImportPath == "command-line-arguments" || b.packages[module] == nil {
		return nil, fmt.Errorf("expected an importable Go package using %s", module)
	}
	// Fold constants with the builder's word size. The default in
	// go/types is amd64, even when the Go command targets another port.
	raw, err := goTool("env", "-json", "GOARCH", "GOFLAGS", "GOMOD", "GOWORK")
	if err != nil {
		return nil, err
	}
	var env struct{ GOARCH, GOFLAGS, GOMOD, GOWORK string }
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	// GOMOD locates the module root even when Go reads another file.
	// Keep the selected logical path as the key for the driver's edits.
	overlay, modfile, toolExec := buildFlags(env.GOFLAGS)
	b.toolExec = toolExec
	b.modFile, b.workFile = env.GOMOD, env.GOWORK
	if modfile != "" {
		b.modFile, err = filepath.Abs(modfile)
		if err != nil {
			return nil, err
		}
	}
	if err := b.readOverlay(overlay); err != nil {
		return nil, err
	}
	b.config.Sizes = types.SizesFor("gc", env.GOARCH)
	if b.config.Sizes == nil {
		return nil, fmt.Errorf("unknown Go architecture %q", env.GOARCH)
	}
	b.config.Importer = importer.ForCompiler(b.fs, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(b.packages[path].Export)
	})
	for _, p := range b.declarations {
		if err := b.check(p); err != nil {
			return nil, err
		}
	}
	return b, nil
}

const flagSpace = " \t\r\n"

// go list has already validated GOFLAGS and the nested -toolexec value.
// Go quotes whole fields without interpreting backslash escapes.
func flagWords(flags string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for s := strings.TrimLeft(flags, flagSpace); s != ""; s = strings.TrimLeft(s, flagSpace) {
			var arg string
			if s[0] == '\'' || s[0] == '"' {
				arg, s, _ = strings.Cut(s[1:], s[:1])
			} else if i := strings.IndexAny(s, flagSpace); i >= 0 {
				arg, s = s[:i], s[i:]
			} else {
				arg, s = s, ""
			}
			if !yield(arg) {
				return
			}
		}
	}
}

// Use the last value of each flag, including an empty reset.
func buildFlags(flags string) (overlay, modfile, toolExec string) {
	for arg := range flagWords(flags) {
		key, value, _ := strings.Cut(arg, "=")
		switch key {
		case "-overlay", "--overlay":
			overlay = value
		case "-modfile", "--modfile":
			modfile = value
		case "-toolexec", "--toolexec":
			toolExec = value
		}
	}
	return overlay, modfile, toolExec
}

func readJSON(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func (b *project) readOverlay(path string) error {
	b.overlay = make(map[string]string)
	if path == "" {
		return nil
	}
	var config struct{ Replace map[string]string }
	if err := readJSON(path, &config); err != nil {
		return err
	}
	for name, target := range config.Replace {
		// Go resolves both paths from the working directory. Keep deletions
		// empty when the driver extends this map with its own edits.
		path, err := filepath.Abs(name)
		if err != nil {
			return err
		}
		if target != "" {
			target, err = filepath.Abs(target)
			if err != nil {
				return err
			}
		}
		b.overlay[path] = target
	}
	return nil
}

func (b *project) backing(path string) string {
	if target, ok := b.overlay[path]; ok {
		return target
	}
	return path
}

func (b *project) check(p *source) error {
	if p.pkg != nil {
		return nil
	}
	if len(p.CgoFiles) > 0 {
		return fmt.Errorf("%s: declarations and kernels require a pure Go package", p.ImportPath)
	}
	for _, name := range p.GoFiles {
		path := filepath.Join(p.Dir, name)
		// Parse and instrument under the logical name reported by go list.
		data, err := os.ReadFile(b.backing(path))
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(b.fs, path, data, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		p.files = append(p.files, f)
		b.contents[path] = data
	}
	pkg, err := b.config.Check(p.ImportPath, b.fs, p.files, &b.info)
	if err != nil {
		return err
	}
	p.pkg = pkg
	for _, file := range p.files {
		for _, decl := range file.Decls {
			if f, ok := decl.(*ast.FuncDecl); ok && f.Recv == nil {
				b.bodies[b.info.Defs[f.Name]] = f
			}
		}
	}
	return nil
}

// Imported objects come from export data. Rebind a package function to
// the corresponding source object by declaring path and package-scope name.
// Methods, function variables and builtins have no such binding.
func (b *project) callee(e ast.Expr) *types.Func {
	var id *ast.Ident
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	fn, _ := b.info.Uses[id].(*types.Func)
	return fn
}

func (b *project) resolve(e ast.Expr) (*types.Func, error) {
	fn := b.callee(e)
	if fn == nil || fn.Signature().Recv() != nil {
		return nil, nil
	}
	if bitcast(fn) {
		return fn, nil
	}
	p := b.packages[fn.Pkg().Path()]
	if p.Standard {
		return nil, fmt.Errorf("unsupported standard library function %s.%s", p.ImportPath, fn.Name())
	}
	if err := b.check(p); err != nil {
		return nil, err
	}
	return p.pkg.Scope().Lookup(fn.Name()).(*types.Func), nil
}
