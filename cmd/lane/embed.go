// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// An edited Go file can also be data, even for a package higher in the
// tree. Check the original names even for relocated modules.
// An empty backing path means the driver introduced a new match.
func (b *project) embeddedInputs(files map[string][]byte, driver string) map[string]string {
	var inputs map[string]string
	for _, p := range b.packages {
		if p.Standard || len(p.EmbedFiles) == 0 {
			continue
		}
		for name := range files {
			if name == driver {
				continue
			}
			rel, err := filepath.Rel(p.Dir, name)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			rel = filepath.ToSlash(rel)
			// Go returns the selected names in sorted order. Only new
			// files can introduce a match absent from that list.
			_, selected := slices.BinarySearch(p.EmbedFiles, rel)
			if !selected && (b.contents[name] != nil || !p.mayEmbed(rel)) {
				continue
			}
			if inputs == nil {
				inputs = make(map[string]string)
			}
			if selected {
				inputs[name] = b.backing(name)
			} else if _, exists := inputs[name]; !exists {
				inputs[name] = ""
			}
		}
	}
	return inputs
}

// A glob can select a file directly or a directory containing it.
// Go itself decides the exact matches, including hidden file exclusions.
func (p *source) mayEmbed(name string) bool {
	for ; name != "."; name = path.Dir(name) {
		for _, pattern := range p.EmbedPatterns {
			if match, _ := path.Match(strings.TrimPrefix(pattern, "all:"), name); match {
				return true
			}
		}
	}
	return false
}

// Go hashes the overlay bytes for both uses. Include the hidden input and
// separate this action from old builds that used relative backing paths.
func embedStamp(data []byte, original string, content []byte) ([]byte, error) {
	if original == "" {
		return append(data, "\n// lane: generated v2\n"...), nil
	}
	if content == nil {
		var err error
		content, err = os.ReadFile(original)
		if err != nil {
			return nil, err
		}
	}
	return fmt.Appendf(data, "\n// lane: embedded v2 %x\n", sha256.Sum256(content)), nil
}

// Only builds with overlapping inputs need a tool hook. Use physical
// backing paths so edits for different packages cannot alias by basename.
func (b *project) embedHook(tmp string, paths map[string]string) (string, error) {
	data, _ := json.Marshal(paths)
	config := filepath.Join(tmp, "embed.json")
	if err := os.WriteFile(config, data, 0600); err != nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// Only the executable must be a literal path. On Linux the parent
	// stays alive throughout go run, even when its path cannot be quoted.
	switch {
	case !strings.ContainsAny(exe, flagSpace):
	case !strings.Contains(exe, "'"):
		exe = "'" + exe + "'"
	case !strings.Contains(exe, `"`):
		exe = `"` + exe + `"`
	case runtime.GOOS == "linux":
		exe = fmt.Sprintf("/proc/%d/exe", os.Getpid())
	default:
		return "", fmt.Errorf("cannot quote tool path %q", exe)
	}
	// Keep the caller's command intact and mark where Go's tool starts.
	// Hex keeps the configuration path in one field for every TMPDIR.
	prefix := 0
	for range flagWords(b.toolExec) {
		prefix++
	}
	return fmt.Sprintf("-toolexec=%s -lane-embed %d %x %s", exe, prefix, config, b.toolExec), nil
}

// Go reenters the current executable for each tool, including version
// probes. Change only the compiler's private embed configuration.
func init() {
	if len(os.Args) < 5 || os.Args[1] != "-lane-embed" {
		return
	}
	args := os.Args[4:]
	prefix, err := strconv.Atoi(os.Args[2])
	if err != nil || prefix < 0 || prefix >= len(args) {
		fmt.Fprintln(os.Stderr, "lane: invalid tool prefix")
		os.Exit(1)
	}
	if err := restoreCompilerInputs(args[prefix:], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, "lane: restore embedded files:", err)
		os.Exit(1)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func restoreCompilerInputs(tool []string, config string) error {
	if name := filepath.Base(tool[0]); name != "compile" && name != "compile.exe" {
		return nil
	}
	// cmd/go appends its configuration after any user-supplied flags.
	for i := len(tool) - 2; i > 0; i-- {
		if tool[i] == "-embedcfg" {
			path, err := hex.DecodeString(config)
			if err != nil {
				return err
			}
			return restoreEmbeds(string(path), tool[i+1])
		}
	}
	return nil
}

func restoreEmbeds(config, file string) error {
	var paths map[string]string
	var cfg struct {
		Patterns map[string][]string
		Files    map[string]string
	}
	if err := readJSON(config, &paths); err != nil {
		return err
	}
	if err := readJSON(file, &cfg); err != nil {
		return err
	}
	changed := false
	for name, backing := range cfg.Files {
		original, ok := paths[backing]
		if !ok {
			continue
		}
		changed = true
		if original == "" {
			delete(cfg.Files, name)
		} else {
			cfg.Files[name] = original
		}
	}
	if !changed {
		return nil
	}
	for pattern, names := range cfg.Patterns {
		cfg.Patterns[pattern] = slices.DeleteFunc(names, func(name string) bool {
			_, keep := cfg.Files[name]
			return !keep
		})
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0600)
}
