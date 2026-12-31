// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main

import (
	"math/bits"
	"strconv"

	"code.hybscloud.com/lane/internal/program"
)

// Reuse references and known Booleans. Numeric literals need a runtime
// binding so enclosing WGSL arithmetic stays nonconstant.
func (k *kernel) bindLocal(init program.Expr) program.Expr {
	switch init.Op {
	case "arg", "arg2", "local", "true", "false":
		return init
	}
	k.fn.Locals = append(k.fn.Locals, init)
	return program.Expr{Op: "local", Ref: len(k.fn.Locals) - 1, Shape: init.Shape}
}

// Forwarding alone must not hoist a computation out of its guard.
func (k *kernel) forward(arg program.Expr) program.Expr {
	if len(arg.Args) != 0 {
		return arg
	}
	return k.bindLocal(arg)
}

func bitcastOp(op string) bool {
	return op == "Float32bits" || op == "Float32frombits"
}

// bindLocal forwards aliases, so one lookup reaches the initializer.
func initializer(f *program.Function, x program.Expr) program.Expr {
	if x.Op == "local" {
		return f.Locals[x.Ref]
	}
	return x
}

// In a checked word expression only a decimal literal starts with a digit.
func wordLiteral(op string) bool {
	return op[0] >= '0' && op[0] <= '9'
}

// Keep folded literals at run time for WGSL. Adjacent cancellations
// can share the same zero. Local references survive a move by index.
func (k *kernel) bindWordLiteral(word program.Expr, discarded []program.Expr) program.Expr {
	locals := k.fn.Locals
	n := len(locals)
	if n > 0 && locals[n-1].Shape == program.Word && locals[n-1].Op == word.Op {
		return program.Expr{Op: "local", Ref: n - 1, Shape: program.Word}
	}
	// Reuse the discarded operands when they can double a full table.
	if n == cap(locals) && len(discarded) >= 2*n {
		copy(discarded, locals)
		clear(discarded[n:])
		k.fn.Locals = discarded[:n]
	}
	return k.bindLocal(word)
}

func parseWord(op string) uint32 {
	n, _ := strconv.ParseUint(op, 10, 32)
	return uint32(n)
}

// A helper can negate or bitcast a parameter, including through a local.
// Only substitute the formal, never an expression in the helper's scope.
func unaryParam(result program.Expr) (string, int) {
	if result.Op == "!" || bitcastOp(result.Op) {
		switch result.Args[0].Op {
		case "arg":
			return result.Op, 0
		case "arg2":
			return result.Op, 1
		}
	}
	return "", 0
}

// Consecutive bitcasts have opposite signatures. Bypass a local only
// when doing so cannot duplicate the computation of its operand.
func (k *kernel) convert(op string, result program.Shape, arg program.Expr, literal bool) program.Expr {
	inner := initializer(&k.fn, arg)
	if bitcastOp(inner.Op) {
		if value := inner.Args[0]; arg.Op != "local" || len(value.Args) == 0 {
			return k.forward(value)
		}
	}
	cast := program.Expr{Op: op, Shape: result, Args: []program.Expr{arg}}
	// A Go call is nonconstant. WGSL can fold a literal bitcast
	// and reject an enclosing left shift that discards set bits.
	if literal {
		return k.bindLocal(cast)
	}
	return cast
}

func boolLiteral(e program.Expr) bool {
	return e.Op == "true" || e.Op == "false"
}

func boolean(value bool) program.Expr {
	return program.Expr{Op: strconv.FormatBool(value), Shape: program.Boolean}
}

func negate(p program.Expr) program.Expr {
	return negateInto(nil, p)
}

// A discarded comparison or call can lend its fresh operand slice.
func negateInto(args []program.Expr, p program.Expr) program.Expr {
	switch p.Op {
	case "true", "false":
		return boolean(p.Op == "false")
	case "!":
		return p.Args[0]
	}
	if len(args) > 1 {
		clear(args[1:])
	}
	return program.Expr{Op: "!", Shape: program.Boolean, Args: append(args[:0], p)}
}

// Compare leaves in the same typed scope. Distinct locals have distinct refs.
func sameLeaf(x, y program.Expr) bool {
	return len(x.Args) == 0 && len(y.Args) == 0 && x.Op == y.Op && x.Ref == y.Ref
}

// Look through an immutable binding for a literal, keeping its reference
// when the operand survives.
func (k *kernel) wordOp(x program.Expr) string {
	if x.Op == "local" {
		return k.fn.Locals[x.Ref].Op
	}
	return x.Op
}

const maxWord = "4294967295" // math.MaxUint32 in decimal

// Unary word complement and binary xor share an opcode.
func inverts(e, x program.Expr) bool {
	return len(e.Args) == 1 && (e.Op == "!" || e.Op == "^") && sameLeaf(e.Args[0], x)
}

// Look through an immutable binding for the operator, then compare
// its operand with the original leaf in the same typed scope.
func (k *kernel) complements(x, y program.Expr) bool {
	a, b := initializer(&k.fn, x), initializer(&k.fn, y)
	return inverts(a, y) || inverts(b, x) ||
		wordLiteral(a.Op) && wordLiteral(b.Op) && parseWord(a.Op) == ^parseWord(b.Op)
}

// Either operand of & can supply the word. In x &^ mask only x can.
func maskedWords(e program.Expr) []program.Expr {
	switch e.Op {
	case "&":
		return e.Args
	case "&^":
		return e.Args[:1]
	}
	return nil
}

// The masks in (v & m) and (v &^ m) partition v. Their union, xor
// and sum agree because no position contributes twice.
func (k *kernel) partition(x, y program.Expr) (program.Expr, bool) {
	x, y = initializer(&k.fn, x), initializer(&k.fn, y)
	for i, v := range maskedWords(x) {
		for j, w := range maskedWords(y) {
			if !sameLeaf(v, w) {
				continue
			}
			// A single bit clear already inverts one of the masks.
			a, b := x.Args[1-i], y.Args[1-j]
			if x.Op != y.Op && sameLeaf(a, b) || x.Op == y.Op && k.complements(a, b) {
				return v, true
			}
		}
	}
	return program.Expr{}, false
}

// Keep the original operand so a reducer can still expose a projection.
// These identities apply to unsigned words. For floats, even x + 0 can
// change the sign of zero.
func (k *kernel) foldWord(e program.Expr) program.Expr {
	zero := program.Expr{Op: "0", Shape: program.Word}
	x, y := e.Args[0], e.Args[1]
	switch e.Op {
	case "&", "&^":
		if k.complements(x, y) {
			if e.Op == "&^" {
				return x
			}
			return zero
		}
	case "|", "^", "+":
		if k.complements(x, y) {
			return program.Expr{Op: maxWord, Shape: program.Word}
		}
		if word, ok := k.partition(x, y); ok {
			return word
		}
	}
	switch e.Op {
	case "&", "min":
		return k.compactWords(e, maxWord, "0")
	case "|", "max":
		return k.compactWords(e, "0", maxWord)
	case "&^":
		mask := k.wordOp(y)
		if mask == "0" || k.wordOp(x) == "0" {
			return x
		}
		if mask == maxWord || sameLeaf(x, y) {
			return zero
		}
	case "+", "^", "-":
		if k.wordOp(y) == "0" {
			return x
		}
		if k.wordOp(x) == "0" && (e.Op == "+" || e.Op == "^") {
			return y
		}
		if e.Op != "+" && sameLeaf(x, y) {
			return zero
		}
	case "*":
		a, b := k.wordOp(x), k.wordOp(y)
		if a == "0" || b == "1" {
			return x
		}
		if b == "0" || a == "1" {
			return y
		}
	case "/":
		if y.Op == "1" {
			return x
		}
	case "%":
		if y.Op == "1" {
			return zero
		}
	}
	return e
}

// An absorbing operand determines the whole result. Otherwise remove
// neutral operands and adjacent repetitions from the checked arguments.
func (k *kernel) compactWords(e program.Expr, unit, absorber string) program.Expr {
	args := e.Args[:0]
	for _, x := range e.Args {
		switch k.wordOp(x) {
		case absorber:
			return x
		case unit:
			continue
		}
		if len(args) > 0 && sameLeaf(args[len(args)-1], x) {
			continue
		}
		args = append(args, x)
	}
	if len(args) <= 1 {
		return e.Args[0]
	}
	e.Args = args
	return e
}

// A folded word can have a runtime binding for WGSL while its value is
// still known here. Distinct locals may have the same initializer opcode.
func (k *kernel) compareWords(e program.Expr) program.Expr {
	x, y := e.Args[0], e.Args[1]
	if sameLeaf(x, y) {
		return boolean(e.Op == "==" || e.Op == "<=" || e.Op == ">=")
	}
	a, b := k.wordOp(x), k.wordOp(y)
	known := wordLiteral(a) && wordLiteral(b)
	if e.Op == "==" || e.Op == "!=" {
		if known {
			// Word literals have a unique decimal spelling.
			return boolean((a == b) == (e.Op == "=="))
		}
		return e
	}
	// Express order as a < b or its complement. Keep the original
	// operands in the emitted comparison when the answer is unknown.
	if e.Op == ">" || e.Op == "<=" {
		a, b = b, a
	}
	strict := e.Op == "<" || e.Op == ">"
	if a == maxWord || b == "0" {
		return boolean(!strict)
	}
	if known {
		return boolean((parseWord(a) < parseWord(b)) == strict)
	}
	return e
}

// Simplify only after checking every operand. Kernels are pure and total,
// so a decisive literal on either side can remove the other computation.
func (k *kernel) foldLogic(e program.Expr) program.Expr {
	switch e.Op {
	case "==", "!=", "<", ">", "<=", ">=":
		if e.Args[0].Shape == program.Word {
			return k.compareWords(e)
		}
	}
	switch e.Op {
	case "==", "!=", "&&", "||":
		for i, x := range e.Args {
			if !boolLiteral(x) {
				continue
			}
			if e.Op == "&&" && x.Op == "false" || e.Op == "||" && x.Op == "true" {
				return x
			}
			y := e.Args[1-i]
			if e.Op == "==" && x.Op == "false" || e.Op == "!=" && x.Op == "true" {
				return negateInto(e.Args, y)
			}
			return y
		}
		// Only a Boolean can use these identities. In particular, leave
		// floating-point equality to the target.
		x, y := e.Args[0], e.Args[1]
		if x.Shape != program.Boolean {
			return e
		}
		if sameLeaf(x, y) {
			if e.Op == "&&" || e.Op == "||" {
				return x
			}
			return boolean(e.Op == "==")
		}
		if k.complements(x, y) {
			return boolean(e.Op == "!=" || e.Op == "||")
		}
	}
	return e
}

func foldBranch(cond, yes, no program.Expr, result program.Shape) program.Expr {
	switch cond.Op {
	case "true":
		return yes
	case "false":
		return no
	}
	if sameLeaf(yes, no) {
		return yes
	}
	if boolLiteral(yes) && boolLiteral(no) {
		if yes.Op == "true" {
			return cond
		}
		return negate(cond)
	}
	return program.Expr{Op: "if", Shape: result, Args: []program.Expr{cond, yes, no}}
}

// splitDeep names operands to limit shader nesting without regrouping
// arithmetic. Visit children first so each binding follows its dependencies.
func splitDeep(root *program.Expr, bind func(program.Expr) program.Expr) {
	const budget = 32 // Leave room for target-specific operators and conversions.
	type binder func(program.Expr) program.Expr
	var visit func(*program.Expr, binder) int
	visit = func(e *program.Expr, save binder) int {
		if len(e.Args) == 0 {
			return 0
		}
		levels := 1
		if e.Op == "min" || e.Op == "max" {
			levels = bits.Len(uint(len(e.Args) - 1)) // Balanced binary calls.
		}
		child := func(i int, name binder) int {
			arg := &e.Args[i]
			n := visit(arg, name)
			if n+levels > budget {
				*arg = name(*arg)
				return 0
			}
			return n
		}
		if e.Op == "&&" || e.Op == "||" {
			left := child(0, save)
			var active program.Expr
			right := child(1, func(value program.Expr) program.Expr {
				// Save the test only if the right side needs a binding.
				// A skipped outer test also disables this one.
				if active.Op == "" {
					test := e.Args[0]
					if e.Op == "||" {
						test = negate(test)
					}
					active = save(test)
					e.Args[0], left = active, 0
					if e.Op == "||" {
						e.Args[0], left = negate(active), 1
					}
				}
				return bind(program.Expr{Op: "guard", Shape: value.Shape, Args: []program.Expr{active, value}})
			})
			return 1 + max(left, right)
		}
		depth := 0
		for i := range e.Args {
			depth = max(depth, child(i, save))
		}
		return levels + depth
	}
	visit(root, bind)
}
