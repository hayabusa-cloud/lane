// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"math"
	"strconv"

	"code.hybscloud.com/lane/internal/program"
)

// A word belongs to a function or a scalar shader. Follow an operand
// across a call with its lexical scope, without copying the callee's tree.
type word struct {
	program.Expr
	scope *wordScope
}

type wordScope struct {
	fn     *program.Function
	caller *wordScope
	args   [2]*program.Expr

	// Sibling calls share the caller's facts, even if both are unknown.
	facts wordInputs
	bound bool
}

// A checked helper takes one or two arguments. Keep their original
// identities so a probe and a lexical lookup see the same initializer.
func wordOperands(args []program.Expr) (refs [2]*program.Expr) {
	for i := range args {
		refs[i] = &args[i]
	}
	return refs
}

func (s *wordScope) bind(e program.Expr) word {
	for s.caller != nil {
		switch e.Op {
		case "arg":
			e = *s.args[0]
		case "arg2":
			e = *s.args[1]
		default:
			return word{e, s}
		}
		s = s.caller
	}
	return word{e, s}
}

func (w word) arg(i int) word { return w.scope.bind(w.Args[i]) }

func (s *wordScope) call(f *program.Function, args []program.Expr) word {
	child := wordScope{fn: f, caller: s, args: wordOperands(args)}
	return child.bind(f.Body)
}

func canTestMaximum(e program.Expr) bool {
	switch e.Op {
	case "/", "==", "!=", "<", ">", "<=", ">=":
		return e.Args[0].Shape == program.Word
	}
	return false
}

// A returned test either needs a lexical scope (fn) or compares a formal
// parameter (arg, numbered from one) with a fixed word. The zero value
// keeps the ordinary call without searching its body again.
type wordTarget struct {
	fn *program.Function
	wordTest
}

// A positional call preserves the parameter numbers in a word test.
func passesParameters(call program.Expr) bool {
	return call.Args[0].Op == "arg" && (len(call.Args) == 1 || call.Args[1].Op == "arg2")
}

// Pull the test back to a parameter of f. Never retain an expression
// from the caller or move a callee's local into its caller.
func (t wordTest) bind(m *wordForms, f *program.Function, x program.Expr) wordTarget {
	path := wordPath{seen: make(map[wordSite]bool), wordPass: wordPass{wordForms: m}}
	return path.bind(t, wordApplication{fn: f}, x)
}

// Pass only fixed words into a helper. A test on a live parameter
// resumes at the corresponding argument in the caller's scope.
func (path *wordPath) bind(t wordTest, call wordApplication, x program.Expr) wordTarget {
	fallback := wordTarget{fn: call.fn}
	for {
		switch x.Op {
		case "arg":
			t.arg = 1
			return wordTarget{wordTest: t}
		case "arg2":
			t.arg = 2
			return wordTarget{wordTest: t}
		}
		// The ordinary walk stops at this bound. A test on a computed
		// operand must stay in the function that owns the operand.
		if t.bound == math.MaxUint32 {
			return wordTarget{}
		}
		f := call.fn
		switch x.Op {
		case "local":
			x = f.Locals[x.Ref]
			continue
		case "call":
			g := f.Calls[x.Ref]
			if passesParameters(x) {
				call.fn, x = g, g.Body
				continue
			}
			if !path.visit(f, x) {
				return fallback
			}
			next := wordApplication{fn: g, args: path.arguments(call, wordOperands(x.Args))}
			target := path.bind(t, next, g.Body)
			if target.fn != nil {
				return fallback
			}
			if target.arg == 0 {
				return target
			}
			t = target.wordTest
			x = x.Args[t.arg-1]
			continue
		case "/":
			if !maxFactor(t.bound) {
				return wordTarget{}
			}
			return fallback
		}
		if t.threshold || !canInvert(x) {
			return wordTarget{}
		}
		if len(x.Args) == 1 {
			t.unary(x.Op)
			x = x.Args[0]
			continue
		}
		base, k, left, ok := path.fixedOperand(call, x)
		if !ok {
			// Inversion needs one fixed side and one live side. If both
			// require the same sole input, fixing it leaves no live side.
			if len(f.Params) == 1 && path.needsInput(f, x.Args[0]) && path.needsInput(f, x.Args[1]) {
				return wordTarget{}
			}
			return fallback
		}
		if !t.invert(x.Op, k, left) {
			return wordTarget{}
		}
		x = base
	}
}

// A wrapper can supply the bound in a comparison of two parameters.
// Substitute only those parameters, keeping other expressions in scope.
func (m *wordForms) comparisonTarget(f *program.Function, e program.Expr, args []program.Expr) wordTarget {
	fallback := wordTarget{fn: f}
	if e.Op == "/" || !canTestMaximum(e) {
		return fallback
	}
	swapped := false
	if args != nil {
		a, b := e.Args[0].Op, e.Args[1].Op
		swapped = a == "arg2" && b == "arg"
		if !swapped && (a != "arg" || b != "arg2") {
			return fallback
		}
		e.Args = args
	}
	x, k, left, ok := m.fixedOperand(wordApplication{fn: f}, e)
	if !ok {
		return fallback
	}
	test := comparison(e.Op, k, left != swapped)
	// No chain of integer divisions can reach this threshold at
	// the maximum alone unless the bound divides it exactly.
	if test.threshold && !maxFactor(test.bound) {
		return wordTarget{}
	}
	return test.bind(m, f, x)
}

func (d *definitions) wordTarget(f *program.Function) wordTarget {
	e := f.Body
	for e.Op == "local" {
		e = f.Locals[e.Ref]
	}
	if e.Op != "call" {
		if e.Op == "arg" || e.Op == "arg2" || canTestMaximum(e) {
			return d.forms.comparisonTarget(f, e, nil)
		}
		return wordTarget{}
	}
	if target, ok := d.targets[f]; ok {
		return target
	}
	target := d.wordTarget(f.Calls[e.Ref])
	if target.arg != 0 {
		target = target.bind(&d.forms, f, e.Args[target.arg-1])
	} else if target.fn != nil && !passesParameters(e) {
		target = d.forms.comparisonTarget(f, target.fn.Body, e.Args)
	}
	if d.targets == nil {
		d.targets = make(map[*program.Function]wordTarget)
	}
	d.targets[f] = target
	return target
}

func (d *definitions) maximumOperand(f *program.Function, e program.Expr) (program.Expr, bool) {
	var callee *program.Function
	if e.Op == "call" {
		target := d.wordTarget(f.Calls[e.Ref])
		if target.arg != 0 {
			return target.apply(&d.forms, f, e.Args[target.arg-1])
		}
		if target.fn == nil {
			return program.Expr{}, false
		}
		callee = target.fn
	}
	scope := wordScope{fn: f}
	w := word{e, &scope}
	if callee != nil {
		w = scope.call(callee, e.Args)
	}
	return scope.maximum(w, wordPass{wordForms: &d.forms})
}

// A maximum bound already names the caller's operand. A bare parameter
// cannot change any other bound. Only a computation needs a lexical walk.
func (t wordTest) apply(m *wordForms, f *program.Function, x program.Expr) (program.Expr, bool) {
	if t.bound == math.MaxUint32 {
		return x, t.negate
	}
	if x.Op == "arg" || x.Op == "arg2" {
		return program.Expr{}, false
	}
	scope := wordScope{fn: f}
	path := wordPath{seen: make(map[wordSite]bool), wordPass: wordPass{wordForms: m}}
	return scope.operand(path.match(word{x, &scope}, t))
}

func (s *wordScope) operator(n *program.Node) word {
	args := []program.Expr{{Op: "value", Ref: n.From}, {Op: "value", Ref: n.Other}}
	f := n.Kernel.Entry
	return s.call(f, args[:len(f.Params)])
}

func (s *wordScope) scalar(id int, pass wordPass) (program.Expr, bool) {
	n := &pass.nodes[id]
	if n.Shape == program.Word {
		// A projection preserves even an opaque producer such as a quotient.
		f := n.Kernel.Entry
		if f.Body.Op == "arg" || f.Body.Op == "arg2" {
			src := n.From
			if f.Body.Op == "arg2" {
				src = n.Other
			}
			if v, ok := pass.values[src]; ok {
				v.arg = 0 // Operand positions belong to the producer.
				pass.values[id] = v
			}
			return program.Expr{}, false
		}
		p := pass.definition(wordApplication{fn: f}, -1)
		v, ok := p.reduce(func(i int) wordProducer {
			if i == 0 {
				return pass.values.producer(n.From)
			}
			return pass.values.producer(n.Other)
		})
		if ok {
			pass.values[id] = v
			return program.Expr{}, false
		}
	}
	_, left := pass.values[n.From]
	_, right := pass.values[n.Other]
	if !left && !right && n.Shape != program.Word {
		return program.Expr{}, false
	}
	w := s.operator(n)
	if n.Shape == program.Word {
		if v, known := w.constant(pass.values); known {
			pass.values[id] = wordProducer{offset: v}
			return program.Expr{}, false
		}
		path := wordPath{seen: make(map[wordSite]bool), wordPass: pass, second: n.Other}
		if v, ok := path.image(w); ok {
			pass.values[id] = v
			return program.Expr{}, false
		}
		pass.values[id] = wordProducer{kind: wordOpaque, base: id}
		if !left && !right {
			return program.Expr{}, false
		}
	}
	return s.maximum(w, pass)
}

// Track a computed argument by the call site in its declaring function.
// In f(g(x)), following the result of f can lead back into g. Expanding
// shared definitions such as h(x) = f(f(x)) can double the work per level.
type wordSite struct {
	fn  *program.Function
	ref int
}

// Earlier scalar producers belong to the fused pass. Each lexical
// search has its own visited sites and bindings.
type wordPass struct {
	*wordForms
	nodes  []program.Node
	values wordValues
}

type wordPath struct {
	seen map[wordSite]bool
	wordPass
	second int // second input of the scalar whose image is being computed
}

// Bound expansion of computed arguments in both definition and lexical
// searches. Forwarding a parameter or literal adds no computation.
func (path *wordPath) visit(f *program.Function, call program.Expr) bool {
	for _, a := range call.Args {
		if a.Op == "arg" || a.Op == "arg2" || wordLiteral(a) {
			continue
		}
		site := wordSite{f, call.Ref}
		if path.seen[site] {
			return false
		}
		path.seen[site] = true
		break
	}
	return true
}

func (path *wordPath) resolve(w word) word {
	for {
		w = path.expand(w)
		if w.Op != "value" {
			return w
		}
		v := path.values[w.Ref]
		if v.kind != wordOpaque {
			return w
		}
		w = w.scope.operator(&path.nodes[v.base])
	}
}

// Follow one local or helper without crossing into an earlier scalar.
func (path *wordPath) enter(w word) (word, bool) {
	s := w.scope
	if w.Op == "local" {
		init := s.fn.Locals[w.Ref]
		// Never cross a guard. In the caller, keep a nested
		// computation bound so another use cannot duplicate it.
		if init.Op == "guard" {
			return word{}, false
		}
		if s.caller == nil {
			for _, arg := range init.Args {
				if len(arg.Args) != 0 {
					return word{}, false
				}
			}
		}
		return s.bind(init), true
	}
	f := s.fn.Calls[w.Ref]
	if s.caller != nil {
		// Passing the same parameters in order preserves both their
		// original scope and any fixed values already found there.
		if len(w.Args) == len(s.fn.Params) && passesParameters(w.Expr) {
			child := *s
			child.fn = f
			return child.bind(f.Body), true
		}
		if !path.visit(s.fn, w.Expr) {
			return word{}, false
		}
	}
	return s.call(f, w.Args), true
}

func (path *wordPath) expand(w word) word {
	for w.Op == "local" || w.Op == "call" {
		next, ok := path.enter(w)
		if !ok {
			break
		}
		w = next
	}
	return w
}

// For a positive cap, min(x,k) == 0 tests x == 0. A unit cap
// also gives the complementary test at one. Remember failed searches
// so later consumers cannot retry the whole prefix.
func (path *wordPath) minimum(x word, k uint32) wordProducer {
	x = path.expand(x)
	if x.Op == "value" {
		// A wider cap leaves both outcomes of a unit minimum intact.
		v := path.values[x.Ref]
		if v.kind == wordMinimum && v.offset != v.other && max(v.offset, v.other) <= k {
			return v
		}
	}
	base, negate := path.match(x, wordTest{})
	if base.Op != "value" {
		return wordProducer{kind: wordMinimum, base: -1}
	}
	v := wordProducer{kind: wordMinimum, base: base.Ref, negate: negate}
	if k == 1 {
		v.other = 1
	}
	return v
}

// Addition and XOR do not commute. Follow the one live operand back
// to a scalar or a minimum, then apply each bijection in source order.
func (path *wordPath) image(w word) (wordProducer, bool) {
	for w.Op == "local" || w.Op == "call" {
		if w.Op == "call" {
			if t, ok := path.translation(w); ok {
				return path.mapImage(w.arg(t.base), t.forward)
			}
		}
		next, ok := path.enter(w)
		if !ok {
			return wordProducer{}, false
		}
		w = next
	}
	switch w.Op {
	case "value":
		v := path.values.producer(w.Ref)
		if v.kind == wordTranslation && v.scale != 0 {
			v.offset -= uint32(v.scale) // MaxUint32 is -1 modulo 2^32.
			v.kind = wordImage
		}
		if v.kind == wordImage {
			v.other, v.arg = math.MaxUint32, 1
			if w.Ref == path.second {
				v.arg = 2
			}
		}
		return v, true
	case "min":
		if len(w.Args) != 2 {
			return wordProducer{}, false
		}
		x, k, _, ok := path.parts(w)
		if !ok || k == 0 {
			return wordProducer{}, false
		}
		return path.minimum(x, k), true
	case "+", "-", "^", "*":
	default:
		return wordProducer{}, false
	}
	x := w.arg(0)
	var k uint32
	first := true
	if len(w.Args) == 2 {
		var ok bool
		x, k, first, ok = path.parts(w)
		if !ok || w.Op == "*" && k != math.MaxUint32 {
			return wordProducer{}, false
		}
	} else if w.Op == "^" {
		k = math.MaxUint32
	}
	return path.mapImage(x, func(t uint32) uint32 {
		switch w.Op {
		case "^":
			return t ^ k
		case "+":
			return t + k
		case "*":
			return -t
		}
		if first {
			return k - t
		}
		return t - k
	})
}

// A bijection preserves each tracked equality, including both outcomes
// of a unit minimum.
func (path *wordPath) mapImage(x word, apply func(uint32) uint32) (wordProducer, bool) {
	v, ok := path.image(x)
	if !ok {
		return wordProducer{}, false
	}
	v.offset = apply(v.offset)
	v.other = apply(v.other)
	return v, true
}

func wordLiteral(e program.Expr) bool {
	return e.Shape == program.Word && e.Op[0] >= '0' && e.Op[0] <= '9'
}

// Read a literal or a parameter fixed by this call. A local can name
// either one. Leave guards and runtime bindings intact.
func (call wordApplication) literal(e program.Expr) (uint32, bool) {
	if e.Op == "local" {
		e = call.fn.Locals[e.Ref]
	}
	switch e.Op {
	case "arg":
		return call.args.at(0)
	case "arg2":
		return call.args.at(1)
	}
	if !wordLiteral(e) {
		return 0, false
	}
	v, err := strconv.ParseUint(e.Op, 10, 32)
	return uint32(v), err == nil
}

// Check both literals before inspecting a potentially long expression.
func (m *wordForms) fixedOperand(call wordApplication, e program.Expr) (x program.Expr, c uint32, left, ok bool) {
	if len(e.Args) != 2 {
		return program.Expr{}, 0, false, false
	}
	a, b := e.Args[0], e.Args[1]
	if v, known := call.literal(b); known {
		return a, v, false, true
	}
	if v, known := call.literal(a); known {
		return b, v, true, true
	}
	if v, known := m.expr(call, b).fixed(); known {
		return a, v, false, true
	}
	v, known := m.expr(call, a).fixed()
	return b, v, true, known
}

func (path *wordPath) parts(w word) (x word, c uint32, left, ok bool) {
	// Find the fixed side before following either argument. A helper
	// can forward the same constant through every enclosing call.
	base, c, left, ok := path.fixedOperand(wordApplication{fn: w.scope.fn}, w.Expr)
	if !ok && w.scope.caller != nil {
		base, c, left, ok = path.fixedOperand(path.binding(w.scope), w.Expr)
	}
	if ok {
		return w.scope.bind(base), c, left, true
	}
	a, b := w.arg(0), w.arg(1)
	if v, known := path.literal(b); known {
		return a, v, false, true
	}
	v, known := path.literal(a)
	return b, v, true, known
}

func (s *wordScope) maximum(e word, pass wordPass) (program.Expr, bool) {
	path := wordPath{seen: make(map[wordSite]bool), wordPass: pass}
	e = path.resolve(e)
	var x word
	var negate bool
	switch e.Op {
	case "/":
		if e.Shape == program.Word {
			x = path.dividend(e, 1)
		}
	case "==", "!=", "<", ">", "<=", ">=":
		if e.Args[0].Shape == program.Word {
			if base, c, left, ok := path.parts(e); ok {
				x, negate = path.match(base, comparison(e.Op, c, left))
			}
		}
	}
	return s.operand(x, negate)
}

// Only rewrite a call if its result tests an operand in the caller's
// own scope. A local or expression from a callee cannot escape.
func (s *wordScope) operand(x word, negate bool) (program.Expr, bool) {
	if x.scope != s {
		return program.Expr{}, false
	}
	return x.Expr, negate
}

type wordTest struct {
	bound     uint32
	negate    bool
	threshold bool  // Test x >= bound instead of x == bound.
	arg       uint8 // One-based formal parameter when cached in a wordTarget.
}

// Normalize order to x < c or its complement. Only the two endpoint
// cuts reduce to equality. A wrapped bound of zero matches neither.
func comparison(op string, c uint32, left bool) wordTest {
	if op == "==" || op == "!=" {
		return wordTest{bound: c, negate: op == "!="}
	}
	negate := op == ">=" || op == "<="
	if left == (op == "<" || op == ">=") {
		c++
		negate = !negate
	}
	switch c {
	case 1:
		return wordTest{negate: negate}
	case math.MaxUint32:
		return wordTest{bound: c, negate: !negate}
	default:
		return wordTest{bound: c, negate: !negate, threshold: true}
	}
}

// Only a quotient can turn an interior threshold into a maximum test.
// Move equality back through operations with a known preimage.
func (path *wordPath) match(x word, test wordTest) (word, bool) {
	if test.threshold {
		return path.dividend(path.resolve(x), test.bound), test.negate
	}
	for test.bound != math.MaxUint32 {
		op := path.resolve(x)
		switch op.Op {
		case "value":
			v := path.values[op.Ref]
			if v.arg != 0 && test.bound == v.other {
				n := &path.nodes[op.Ref]
				id := n.From
				if v.arg == 2 {
					id = n.Other
				}
				return word{program.Expr{Op: "value", Ref: id}, op.scope}, test.negate
			}
			switch v.kind {
			case wordMinimum:
				if v.base < 0 || test.bound != v.offset && test.bound != v.other {
					return word{}, false
				}
				test.negate = test.negate != v.negate
				if test.bound != v.offset {
					test.negate = !test.negate
				}
				test.bound = math.MaxUint32
			case wordImage:
				if test.bound != v.offset {
					return word{}, false
				}
				test.bound = math.MaxUint32
			default:
				if v.scale == 0 {
					return word{}, false
				}
				test.bound = v.inverse(test.bound)
			}
			x = word{program.Expr{Op: "value", Ref: v.base}, op.scope}
			continue
		case "call":
			t, ok := path.translation(op)
			if !ok {
				return word{}, false
			}
			x, test.bound = op.arg(t.base), t.inverse(test.bound)
			continue
		case "/":
			return path.dividend(op, test.bound), test.negate
		}
		if !canInvert(op.Expr) {
			return word{}, false
		}
		if len(op.Args) == 1 {
			test.unary(op.Op)
			x = op.arg(0)
			continue
		}
		base, a, first, known := path.parts(op)
		if !known || !test.invert(op.Op, a, first) {
			return word{}, false
		}
		x = base
	}
	return x, test.negate
}

// Only these operations have a unary or binary inverse rule.
func canInvert(e program.Expr) bool {
	switch e.Op {
	case "-", "^":
		return len(e.Args) == 1 || len(e.Args) == 2
	case "+", "*", "min":
		return len(e.Args) == 2
	}
	return false
}

func (t *wordTest) unary(op string) {
	if op == "-" {
		t.bound = -t.bound
	} else {
		t.bound = ^t.bound
	}
}

// Invert the same singleton tests in a definition and at each use.
func (t *wordTest) invert(op string, a uint32, first bool) bool {
	switch {
	case op == "+":
		t.bound -= a
	case op == "^":
		t.bound ^= a
	case op == "*" && a == math.MaxUint32:
		t.bound = -t.bound
	case op == "min" && a == 1 && t.bound == 1:
		t.bound, t.negate = 0, !t.negate
	case op == "min" && a > 0 && t.bound == 0:
		// A positive cap leaves the zero test unchanged.
	case op != "-":
		return false
	case first:
		t.bound = a - t.bound
	default:
		t.bound += a
	}
	return true
}

func maxFactor(c uint32) bool {
	return c != 0 && math.MaxUint32%c == 0
}

// If the divisors times c equal MaxUint32, the quotient reaches c
// exactly at that word. Remove exact factors to avoid overflowing.
func (path *wordPath) dividend(e word, c uint32) word {
	if !maxFactor(c) {
		return word{}
	}
	remaining := math.MaxUint32 / c
	for e.Op == "/" {
		divisor, ok := path.literal(e.arg(1))
		if !ok || remaining%divisor != 0 {
			break
		}
		remaining /= divisor
		if remaining == 1 {
			return e.arg(0)
		}
		e = path.resolve(e.arg(0))
	}
	return word{}
}
