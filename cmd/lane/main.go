// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Command lane compiles a Go application package to a browser ES module.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/webgpu"
)

func main() {
	if err := Run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "lane:", err)
		os.Exit(1)
	}
}

const usage = `usage: lane check [package]                validate the Go program and WebGPU plan
       lane explain [package] [result]     trace bindings, input lifetimes, transfers and waits
       lane build [-export-plan] [-serial-pipelines] [-o lane.mjs] [package]
                                           emit an ES module (-o - for stdout)

Use -export-plan to export the full explanation as a string named plan.
Use -serial-pipelines to create and validate one WebGPU pipeline at a time.

The package defaults to the current directory. All three commands run
package initialization and Build. Use trusted packages only.

       lane explain                        show each shared transfer once
       lane explain inspect                trace a unique result name
       lane explain view/press/inspect     select a result by full path
       lane explain . tile.id              trace a dotted name in this package

With one argument, a dot or slash selects a package unless the argument
starts with view/. Traces keep the full plan's pass and word numbers.`

func help(out io.Writer) error {
	_, err := fmt.Fprintln(out, usage)
	return err
}

// Run compiles one trusted application from the current Go build context.
func Run(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		return help(out)
	}
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var path string
	var options webgpu.Options
	switch command {
	case "check", "explain":
	case "build":
		flags.BoolVar(&options.ExportPlan, "export-plan", false, "export the full explanation as plan")
		flags.BoolVar(&options.SerialPipelines, "serial-pipelines", false, "create and validate one pipeline at a time")
		flags.StringVar(&path, "o", "lane.mjs", "output module or - for stdout")
	default:
		return fmt.Errorf("unknown command %q\n%s", command, usage)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return help(out)
		}
		return fmt.Errorf("%w\n%s", err, usage)
	}
	pattern, filter := ".", ""
	if flags.NArg() > 0 {
		pattern = flags.Arg(0)
	}
	if command == "explain" {
		if flags.NArg() > 2 {
			return fmt.Errorf("%s", usage)
		}
		filter = flags.Arg(1)
		if flags.NArg() == 1 && (!strings.ContainsAny(pattern, "./") || strings.HasPrefix(pattern, "view/")) {
			filter, pattern = pattern, "."
		}
	} else if flags.NArg() > 1 {
		return fmt.Errorf("%s", usage)
	}
	g, err := load(pattern)
	if err != nil {
		return err
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		return err
	}
	switch command {
	case "explain":
		explanation, err := p.Explain(filter)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, explanation)
		return err
	case "build":
		module := options.Module(p)
		if path == "-" {
			_, err = out.Write(module)
			return err
		}
		return os.WriteFile(path, module, 0644)
	default:
		_, err = fmt.Fprintln(out, p.CheckSummary())
		return err
	}
}
