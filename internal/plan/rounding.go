// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import "code.hybscloud.com/lane/internal/program"

// A function result can depend on either argument and on rounding inside
// the function. Keep these separate so a shared helper can ignore an input.
type influence uint8

const (
	firstArg influence = 1 << iota
	secondArg
	conversion
	arithmetic
)

type kernelSummaries map[*program.Function]influence

// The checked call graph is acyclic. Summarize each body once and
// substitute only the arguments that reach its return expression.
func (m kernelSummaries) function(f *program.Function) influence {
	if result, ok := m[f]; ok {
		return result
	}
	locals := make([]influence, len(f.Locals))
	var expr func(program.Expr) influence
	expr = func(e program.Expr) influence {
		var result influence
		switch e.Op {
		case "arg":
			return firstArg
		case "arg2":
			return secondArg
		case "local":
			return locals[e.Ref]
		case "call":
			callee := m.function(f.Calls[e.Ref])
			result = callee & (conversion | arithmetic)
			if callee&firstArg != 0 {
				result |= expr(e.Args[0])
			}
			if callee&secondArg != 0 {
				result |= expr(e.Args[1])
			}
			return result
		case "toFloat":
			result = conversion
		case "+", "-", "*", "/":
			if e.Shape == program.Float && len(e.Args) == 2 {
				result = arithmetic
			}
		}
		for _, a := range e.Args {
			result |= expr(a)
		}
		return result
	}
	for i, init := range f.Locals {
		locals[i] = expr(init)
	}
	result := expr(f.Body)
	m[f] = result
	return result
}

type rounding struct {
	node int
	op   string
}

// Report one possible source per payload. A gate can delay a result
// without supplying its value. Len never observes the element kernels.
func roundingSources(g program.Graph, live []bool) map[int]rounding {
	functions := make(kernelSummaries)
	sources := make(map[int]rounding)
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if !live[i] || n.Op == program.Source || n.Op == program.Length {
			continue
		}
		deps := firstArg | secondArg
		if n.Kernel != nil && n.Kernel.Entry != nil {
			deps = functions.function(n.Kernel.Entry)
		}
		switch {
		case deps&conversion != 0:
			sources[i] = rounding{i, "uint32 to float32"}
			continue
		case deps&arithmetic != 0:
			sources[i] = rounding{i, "float32 arithmetic"}
			continue
		case n.Indexed:
			// EachIndex supplies the index itself. Its field is argument two.
			if deps&secondArg == 0 {
				continue
			}
			deps = firstArg
		case n.Op == program.ReduceTree:
			// A singleton returns its word without invoking the reducer.
			deps = firstArg
		}
		if r, ok := sources[n.From]; ok && deps&firstArg != 0 {
			sources[i] = r
		} else if r, ok := sources[n.Other]; ok && deps&secondArg != 0 {
			sources[i] = r
		}
	}
	return sources
}
