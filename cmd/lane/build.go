// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

type moduleSource struct {
	Path, Version, Dir string
	Main               bool
	Replace            *moduleSource
}

// A generated file can hide a whole directory of embedded data. Reserve
// the path before mounting modules, while caller paths still match disk.
func (b *project) freshPath(p *source, stem, ext string) (string, error) {
next:
	for ; ; stem += "_" {
		base := stem + ext
		if ext == ".go" && p.hasInput(base) {
			continue
		}
		path := filepath.Join(p.Dir, base)
		for name := range b.overlay {
			if tail, ok := strings.CutPrefix(name, path); ok && (tail == "" || os.IsPathSeparator(tail[0])) {
				continue next
			}
		}
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return path, nil
		} else if err != nil {
			return "", err
		}
	}
}

// The driver writes either the linked graph or a declaration diagnostic.
// Neither depends on what package initialization or Build prints.
func (b *project) construct(main []byte, files map[string][]byte) (program.Graph, error) {
	var g program.Graph
	// A child can import an internal application. Keep the immediate
	// parent of main.go visible to go run when hiding the subtree.
	dir, err := b.freshPath(b.app, "_lanebuild", "")
	if err != nil {
		return g, err
	}
	driver := filepath.Join(dir, "cmd", "main.go")
	files[driver] = main
	// Go resolves overlay targets to absolute paths. The tool hook can
	// run in a different directory even when TMPDIR is relative.
	root, err := filepath.Abs(os.TempDir())
	if err != nil {
		return g, err
	}
	tmp, err := os.MkdirTemp(root, "lane-")
	if err != nil {
		return g, err
	}
	defer os.RemoveAll(tmp)
	// The explicit -overlay below replaces the one in GOFLAGS. Extend the
	// source selection so uninstrumented files keep their original mappings.
	mounted, err := b.mount(tmp, files)
	if err != nil {
		return g, err
	}
	embedded := b.embeddedInputs(files, driver)
	var restore map[string]string
	if len(embedded) != 0 {
		restore = make(map[string]string, len(embedded))
	}
	i := 0
	for path, data := range files {
		target := filepath.Join(tmp, fmt.Sprintf("%d.go", i))
		i++
		if original, ok := embedded[path]; ok {
			data, err = embedStamp(data, original, b.contents[path])
			if err != nil {
				return g, err
			}
			restore[target] = original
		}
		if dest, moved := mounted[path]; moved {
			if path == driver {
				driver = dest
			}
			path = dest
		}
		b.overlay[path] = target
		if err := os.WriteFile(target, data, 0600); err != nil {
			return g, err
		}
	}
	// Deleting a directory from the overlay hides it from listings.
	// Explicit descendants still resolve for go run and mounted modules.
	b.overlay[tmp] = ""
	b.overlay[filepath.Dir(filepath.Dir(driver))] = ""
	path := filepath.Join(tmp, "graph.json")
	data, _ := json.Marshal(map[string]any{"Replace": b.overlay})
	configPath := filepath.Join(tmp, "overlay.json")
	if err = os.WriteFile(configPath, data, 0600); err != nil {
		return g, err
	}
	args := []string{"run", "-overlay=" + configPath}
	if len(restore) != 0 {
		hook, err := b.embedHook(tmp, restore)
		if err != nil {
			return g, err
		}
		args = append(args, hook)
	}
	if _, err = goTool(append(args, driver, path)...); err != nil {
		return g, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return g, fmt.Errorf("builder exited without a linked program: %w", err)
	}
	var result struct {
		program.Graph
		Diagnostic string
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return g, err
	}
	if result.Diagnostic != "" {
		return g, errors.New(result.Diagnostic)
	}
	return result.Graph, nil
}

// The Go tool rejects overlays under GOMODCACHE. Give each instrumented
// installed module a temporary local replacement. Unchanged files still
// read from the selected version. Only the driver sees the replacement.
func (b *project) mount(tmp string, files map[string][]byte) (map[string]string, error) {
	// Keep logical names intact for source positions and embedded assets.
	var mounted map[string]string
	var replacements []string
	for _, p := range b.declarations {
		m := p.Module
		// Workspace modules, local replacements and vendored packages
		// can use ordinary source overlays at their original paths.
		if m == nil || m.Dir == "" || m.Main || m.Replace != nil && m.Replace.Version == "" {
			continue
		}
		if mounted == nil {
			mounted = make(map[string]string)
		}
		dir := filepath.Join(tmp, fmt.Sprintf("module%d", len(replacements)))
		moved := false
		for path := range files {
			if _, ok := mounted[path]; ok {
				continue
			}
			rel, err := filepath.Rel(m.Dir, path)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			mounted[path] = filepath.Join(dir, rel)
			moved = true
		}
		// Other packages of the same module were moved together.
		if !moved {
			continue
		}
		if err := fs.WalkDir(os.DirFS(m.Dir), ".", func(rel string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b.overlay[filepath.Join(dir, rel)] = filepath.Join(m.Dir, rel)
			}
			return err
		}); err != nil {
			return nil, err
		}
		replacements = append(replacements, "-replace="+m.Path+"@"+m.Version+"="+dir)
	}
	if len(replacements) == 0 {
		return nil, nil
	}
	// The edit commands read their file directly. Edit the selected contents
	// and install the result at the logical manifest path for the driver.
	kind, manifest := "mod", b.modFile
	if b.workFile != "" && b.workFile != "off" {
		kind, manifest = "work", b.workFile
	}
	args := append([]string{kind, "edit", "-print"}, replacements...)
	data, err := goTool(append(args, b.backing(manifest))...)
	if err != nil {
		return nil, err
	}
	files[manifest] = data
	return mounted, nil
}
