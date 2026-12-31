// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"strconv"

	"code.hybscloud.com/lane/internal/program"
)

type wordBinding struct {
	scope *wordScope
	init  *program.Expr
}

type wordFact struct {
	value uint32
	known bool
}

// Keep the two values together to avoid padding each input in every
// lexical scope. Only proven inputs carry a value in a call key.
type wordInputs struct {
	values [2]uint32
	known  [2]bool
}

func (a wordInputs) at(i int) (uint32, bool) { return a.values[i], a.known[i] }

type wordApplication struct {
	fn   *program.Function
	args wordInputs
}

// Start a bounded probe at the callee. Nested calls share its budget.
// A failed probe leaves the ordinary caller-specific search available.
func (m *wordForms) application(key wordApplication) wordForm {
	v, found := m.calls[key]
	if !found {
		w := word{key.fn.Body, &wordScope{fn: key.fn}}
		v.value, v.known = w.probe(key.args, nil)
		if m.calls == nil {
			m.calls = make(map[wordApplication]wordFact)
		}
		m.calls[key] = v
	}
	return wordForm{d: v.value, ok: v.known}
}

// A non-affine bound can still be closed at one call. A probe has its
// own traversal and caches each initializer in its lexical scope.
type wordProbe struct {
	inputs    wordInputs
	producers wordValues
	seen      map[wordSite]bool
	values    map[wordBinding]wordFact
	repeated  map[wordApplication]uint32
	remaining int
}

func (w word) constant(values wordValues) (uint32, bool) {
	return w.probe(wordInputs{}, values)
}

func (w word) probe(inputs wordInputs, values wordValues) (uint32, bool) {
	p := wordProbe{
		inputs:    inputs,
		producers: values,
		seen:      make(map[wordSite]bool),
		values:    make(map[wordBinding]wordFact),
		repeated:  make(map[wordApplication]uint32),
	}
	return p.eval(w.scope, w.Expr)
}

func (values wordValues) constant(id int) (uint32, bool) {
	v, known := values[id]
	return v.offset, known && v.kind == wordTranslation && v.scale == 0
}

func (p *wordProbe) read(s *wordScope, e *program.Expr) (uint32, bool) {
	key := wordBinding{s, e}
	if v, found := p.values[key]; found {
		return v.value, v.known
	}
	x, ok := p.eval(s, *e)
	p.values[key] = wordFact{x, ok}
	return x, ok
}

// Different invocations of an enclosing helper can reach the same
// call with different bindings. An unknown input is distinct from
// zero and rules out a constant only if the body actually reads it.
func (p *wordProbe) repeat(s *wordScope, e program.Expr) (uint32, bool) {
	key := wordApplication{fn: s.fn.Calls[e.Ref]}
	for i := range e.Args {
		if v, ok := p.read(s, &e.Args[i]); ok {
			key.args.values[i], key.args.known[i] = v, true
		}
	}
	if v, ok := p.repeated[key]; ok {
		return v, true
	}
	if p.remaining == 0 {
		return 0, false
	}
	p.remaining--
	child := wordScope{fn: key.fn, caller: s, args: wordOperands(e.Args)}
	v, ok := p.eval(&child, key.fn.Body)
	if ok {
		p.repeated[key] = v
	}
	return v, ok
}

func (p *wordProbe) eval(s *wordScope, e program.Expr) (uint32, bool) {
	if e.Shape != program.Word {
		return 0, false
	}
	switch e.Op {
	case "value":
		return p.producers.constant(e.Ref)
	case "arg", "arg2":
		i := 0
		if e.Op == "arg2" {
			i = 1
		}
		if s.caller == nil {
			return p.inputs.at(i)
		}
		return p.read(s.caller, s.args[i])
	case "local":
		return p.read(s, &s.fn.Locals[e.Ref])
	case "call":
		// Each distinct site permits one extra evaluation anywhere
		// in this probe. Even f(f(x)) chains expand at most twice
		// the number of sites, including applications in progress.
		site := wordSite{s.fn, e.Ref}
		if p.seen[site] {
			return p.repeat(s, e)
		}
		p.seen[site] = true
		p.remaining++
		f := s.fn.Calls[e.Ref]
		return p.eval(&wordScope{fn: f, caller: s, args: wordOperands(e.Args)}, f.Body)
	case "guard":
		return 0, false
	}
	if len(e.Args) == 0 {
		v, err := strconv.ParseUint(e.Op, 10, 32)
		return uint32(v), err == nil
	}
	return foldWord(e, func(i int) (uint32, bool) { return p.eval(s, e.Args[i]) })
}

// Definition analysis and call-site probes use the same uint32 operations.
// Only the source of each operand differs.
func foldWord(e program.Expr, arg func(int) (uint32, bool)) (uint32, bool) {
	x, ok := arg(0)
	if !ok {
		return 0, false
	}
	if len(e.Args) == 1 {
		switch e.Op {
		case "-":
			return -x, true
		case "^":
			return ^x, true
		case "<<":
			return x << e.Ref, true
		case ">>":
			return x >> e.Ref, true
		}
		return 0, false
	}
	for i := 1; i < len(e.Args); i++ {
		y, ok := arg(i)
		if !ok {
			return 0, false
		}
		switch e.Op {
		case "+":
			x += y
		case "-":
			x -= y
		case "*":
			x *= y
		case "/":
			x /= y
		case "%":
			x %= y
		case "&":
			x &= y
		case "|":
			x |= y
		case "^":
			x ^= y
		case "&^":
			x &^= y
		case "<<":
			x <<= y
		case ">>":
			x >>= y
		case "min":
			x = min(x, y)
		case "max":
			x = max(x, y)
		default:
			return 0, false
		}
	}
	return x, true
}
