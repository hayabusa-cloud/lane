// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"math"
	"strconv"

	"code.hybscloud.com/lane/internal/program"
)

// A wordForm represents a*x + b*y + d modulo 2^32 in a function's
// formal parameters. Fixed inputs contribute to d.
type wordForm struct {
	a, b, d uint32
	ok      bool

	// A definition can have known parameter reads even without a form.
	reads      [2]bool
	readsKnown bool
}

func (p wordForm) fixed() (uint32, bool) {
	return p.d, p.ok && p.a == 0 && p.b == 0
}

func (p wordForm) add(k uint32, q wordForm) wordForm {
	return wordForm{a: p.a + k*q.a, b: p.b + k*q.b, d: p.d + k*q.d, ok: p.ok && q.ok}
}

// Substitute only the arguments that contribute to the result.
func (p wordForm) apply(arg func(int) wordForm) wordForm {
	sum := wordForm{d: p.d, ok: p.ok}
	if p.a != 0 {
		sum = sum.add(p.a, arg(0))
	}
	if p.b != 0 {
		sum = sum.add(p.b, arg(1))
	}
	return sum
}

// A local can have different forms at different calls. Function results
// and parameter reads use the general form with both inputs left open.
type wordBindingSite struct {
	call wordApplication
	ref  int
}

type wordForms struct {
	sites map[wordBindingSite]wordForm
	calls map[wordApplication]wordFact
}

// Local indices are nonnegative, so -1 identifies the function result.
func wordDefinition(f *program.Function, ref int) program.Expr {
	if ref >= 0 {
		return f.Locals[ref]
	}
	return f.Body
}

func (m *wordForms) definition(call wordApplication, ref int) wordForm {
	key := wordBindingSite{call, ref}
	if p, found := m.sites[key]; found {
		return p
	}
	p := m.expr(call, wordDefinition(call.fn, ref))
	m.sites[key] = p
	return p
}

// A partial call can be constant only if the probe never needs the
// missing input. Cache reads by definition so a chain of live calls
// does not start a failing probe at every level.
func (m *wordForms) parameters(f *program.Function, ref int) [2]bool {
	call := wordApplication{fn: f}
	p := m.definition(call, ref)
	if !p.readsKnown {
		p.reads = m.reads(f, wordDefinition(f, ref))
		p.readsKnown = true
		m.sites[wordBindingSite{call, ref}] = p
	}
	return p.reads
}

func (m *wordForms) reads(f *program.Function, e program.Expr) [2]bool {
	var reads [2]bool
	var visit func(program.Expr)
	visit = func(e program.Expr) {
		switch e.Op {
		case "arg":
			reads[0] = true
		case "arg2":
			reads[1] = true
		case "guard":
			reads = [2]bool{true, true} // Never probe through a guard.
		case "local":
			for i, used := range m.parameters(f, e.Ref) {
				reads[i] = reads[i] || used
			}
		case "call":
			used := m.parameters(f.Calls[e.Ref], -1)
			for i, arg := range e.Args {
				if used[i] {
					visit(arg)
				}
			}
		default:
			for _, arg := range e.Args {
				visit(arg)
			}
		}
	}
	visit(e)
	return reads
}

// In a unary function, an odd coefficient preserves variation modulo
// 2^32. Without a form, the constant probe must obtain every input
// the expression reads. Either case can require a fixed argument.
func (m *wordForms) needsInput(f *program.Function, e program.Expr) bool {
	if p := m.expr(wordApplication{fn: f}, e); p.ok {
		return p.a&1 != 0
	}
	return m.reads(f, e)[0]
}

// Pass only proven constants to the callee. An unknown argument keeps
// its formal parameter so the caller can still supply it later.
func (m *wordForms) arguments(call wordApplication, args [2]*program.Expr) (facts wordInputs) {
	for i, a := range args {
		if a == nil {
			break
		}
		if v, ok := m.expr(call, *a).fixed(); ok {
			facts.values[i], facts.known[i] = v, true
		}
	}
	return facts
}

func (m *wordForms) expr(call wordApplication, e program.Expr) wordForm {
	if e.Shape != program.Word {
		return wordForm{}
	}
	arg := func(i int) wordForm { return m.expr(call, e.Args[i]) }
	switch e.Op {
	case "arg":
		if v, ok := call.args.at(0); ok {
			return wordForm{d: v, ok: true}
		}
		return wordForm{a: 1, ok: true}
	case "arg2":
		if v, ok := call.args.at(1); ok {
			return wordForm{d: v, ok: true}
		}
		return wordForm{b: 1, ok: true}
	case "local":
		return m.definition(call, e.Ref)
	case "call":
		callee := call.fn.Calls[e.Ref]
		key := wordApplication{fn: callee}
		if p := m.definition(key, -1); p.ok {
			return p.apply(arg)
		}
		key.args = m.arguments(call, wordOperands(e.Args))
		if !key.args.known[0] && !key.args.known[1] {
			return wordForm{}
		}
		for i := range e.Args {
			if !key.args.known[i] && m.parameters(callee, -1)[i] {
				return wordForm{}
			}
		}
		return m.application(key)
	case "+":
		return arg(0).add(1, arg(1))
	case "-":
		if len(e.Args) == 1 {
			return wordForm{ok: true}.add(math.MaxUint32, arg(0))
		}
		return arg(0).add(math.MaxUint32, arg(1))
	case "*":
		// Multiplication by the largest word is modular negation.
		for i := range 2 {
			if e.Args[i].Op == "4294967295" {
				return wordForm{ok: true}.add(math.MaxUint32, arg(1-i))
			}
		}
	case "^":
		if len(e.Args) == 1 {
			return wordForm{d: math.MaxUint32, ok: true}.add(math.MaxUint32, arg(0))
		}
	default:
		if wordLiteral(e) {
			v, err := strconv.ParseUint(e.Op, 10, 32)
			return wordForm{d: uint32(v), ok: err == nil}
		}
	}
	// Even a non-affine operation has a fixed result when every
	// operand is independent of the parameters. Never enter a guard.
	if len(e.Args) == 0 || e.Op == "guard" {
		return wordForm{}
	}
	d, known := foldWord(e, func(i int) (uint32, bool) { return arg(i).fixed() })
	return wordForm{d: d, ok: known}
}

// A bound such as limit-1 may be constant only in the caller. Move
// the form through each enclosing scope once, outside the inverse walk.
func (path *wordPath) literal(w word) (uint32, bool) {
	s := w.scope
	p := path.operand(s, w.Expr)
	for p.ok && (p.a != 0 || p.b != 0) {
		if s.caller == nil {
			return 0, false
		}
		p = p.apply(func(i int) wordForm { return path.operand(s.caller, *s.args[i]) })
		s = s.caller
	}
	if p.ok {
		return p.d, true
	}
	return w.constant(path.values)
}

// Following an actual argument can return to any enclosing caller.
// Bind each scope on first use and stop at the nearest bound ancestor.
func (pass *wordPass) binding(s *wordScope) wordApplication {
	if !s.bound && s.caller != nil {
		if s.caller.fn == nil {
			// The shader calls an operator with references to earlier
			// scalars. Only this pass knows which of them are fixed.
			for i := range s.fn.Params {
				if v, ok := pass.values.constant(s.args[i].Ref); ok {
					s.facts.values[i], s.facts.known[i] = v, true
				}
			}
		} else {
			s.facts = pass.arguments(pass.binding(s.caller), s.args)
		}
		s.bound = true
	}
	return wordApplication{fn: s.fn, args: s.facts}
}

func (path *wordPath) operand(s *wordScope, e program.Expr) wordForm {
	if e.Op == "value" {
		v, known := path.values.constant(e.Ref)
		return wordForm{d: v, ok: known}
	}
	p := path.expr(wordApplication{fn: s.fn}, e)
	if p.ok || s.caller == nil {
		return p
	}
	return path.expr(path.binding(s), e)
}

type wordTransform uint8

const (
	wordTranslation wordTransform = iota // scale*base+offset, constant when scale is zero
	wordImage                            // the result is offset iff base is the maximum
	wordMinimum                          // tests inherited from a positive minimum
	wordOpaque                           // base names the original scalar node
)

// A scalar is either an opaque node or a transform of an earlier word.
// A bijection also records the result when its direct operand is the
// maximum. A minimum uses both slots for the image of zero and, when
// distinct, its complement. A negative base marks a failed minimum test.
type wordProducer struct {
	base   int
	offset uint32
	other  uint32
	scale  int8 // 0, 1 or -1
	kind   wordTransform
	negate bool  // whether the image of zero excludes the maximum
	arg    uint8 // 1 or 2 selects the direct operand for other, 0 if absent
}

func (v wordProducer) forward(x uint32) uint32 {
	return uint32(v.scale)*x + v.offset
}

func (v wordProducer) inverse(c uint32) uint32 {
	return uint32(v.scale) * (c - v.offset)
}

// Reduce the form to one signed operand and a constant. Its inverse
// then has the same sign. A second live operand needs the ordinary walk.
func (p wordForm) reduce(arg func(int) wordProducer) (wordProducer, bool) {
	if !p.ok {
		return wordProducer{}, false
	}
	v := wordProducer{offset: p.d, other: p.d}
	for i, k := range [2]uint32{p.a, p.b} {
		if k == 0 {
			continue
		}
		a := arg(i)
		v.offset += k * a.offset
		if a.scale == 0 {
			v.other += k * a.offset
			continue
		}
		if v.scale != 0 || k != 1 && k != math.MaxUint32 {
			return wordProducer{}, false
		}
		v.base, v.scale = a.base, int8(k)*a.scale
		v.kind = a.kind
		v.arg = uint8(i + 1)
		v.other -= k // k * MaxUint32 is -k modulo 2^32.
	}
	return v, true
}

type wordValues map[int]wordProducer

func (values wordValues) producer(id int) wordProducer {
	// A minimum loses information. Start a new transform at its result.
	if v, ok := values[id]; ok && (v.kind == wordTranslation || v.kind == wordImage) {
		return v
	}
	return wordProducer{base: id, scale: 1}
}

// At a repeated call site, use the cached form in both directions.
// The base selects the live argument in this caller's scope.
func (path *wordPath) translation(w word) (wordProducer, bool) {
	p := path.definition(wordApplication{fn: w.scope.fn.Calls[w.Ref]}, -1)
	args := [2]wordProducer{{scale: 1}, {base: 1, scale: 1}}
	if p.ok && p.a != 0 && p.b != 0 {
		// One fixed argument suffices. Probing the live one can
		// retrace the entire expression at every repeated call.
		_, c, left, ok := path.parts(w)
		if !ok {
			return wordProducer{}, false
		}
		i := 1
		if left {
			i = 0
		}
		args[i] = wordProducer{offset: c}
	}
	v, ok := p.reduce(func(i int) wordProducer { return args[i] })
	return v, ok && v.scale != 0
}
