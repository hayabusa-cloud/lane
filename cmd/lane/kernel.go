// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"math"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

// Operators and helper calls resolve to the same defining Go object.
// An entry marked errRecursive is on the current call stack.
type definition struct {
	code *program.Function
	err  error
}

// Share a failure just like a function body. Each caller keeps only
// its own edge, even for sites that Build never invokes.
type callError struct {
	cause error
	via   string
	at    token.Position
}

func (e *callError) Unwrap() error { return e.cause }

func (e *callError) Error() string {
	var s strings.Builder
	e.appendTo(&s)
	return s.String()
}

func (e *callError) appendTo(s *strings.Builder) {
	if inner, ok := e.cause.(*callError); ok {
		inner.appendTo(s)
	} else {
		s.WriteString(e.cause.Error())
	}
	fmt.Fprintf(s, "\n  %s at %s", e.via, e.at)
}

var errRecursive = errors.New("recursive scalar expression")

// A nil function leaves the operator or caller to diagnose the kind
// of function it needs. Only the body and its own failures are cached.
func (b *project) compile(e ast.Expr) (*types.Func, *program.Function, error) {
	f, err := b.resolve(e)
	if err != nil || f == nil {
		return nil, nil, err
	}
	if d, ok := b.compiled[f]; ok {
		return f, d.code, d.err
	}

	b.compiled[f] = definition{err: errRecursive}
	fn, err := b.function(f)
	if err != nil {
		b.compiled[f] = definition{err: err}
		return f, nil, err
	}
	b.symbols++
	fn.Symbol = b.symbols
	b.compiled[f] = definition{code: &fn}
	return f, &fn, nil
}

func shape(t types.Type) program.Shape {
	if types.Identical(t, types.Typ[types.Float32]) {
		return program.Float
	}
	// A comparison can remain untyped or take a named Boolean type
	// from its context. In both cases a guarded temporary needs bool.
	if b, ok := t.Underlying().(*types.Basic); ok && b.Info()&types.IsBoolean != 0 {
		return program.Boolean
	}
	return program.Word
}

// Signatures and locals require the exact scalar types or their aliases.
func scalarType(t types.Type) bool {
	return types.Identical(t, types.Typ[types.Uint32]) ||
		types.Identical(t, types.Typ[types.Float32]) ||
		types.Identical(t, types.Typ[types.Bool])
}

func bitcast(f *types.Func) bool {
	return f != nil && f.Pkg().Path() == "math" && bitcastOp(f.Name())
}

// Index immutable locals by Go object, so a shadowed name has its own entry.
// Pass the table separately from the output to keep small tables on the stack.
type bindings map[types.Object]program.Expr

// A kernel owns the expression references of one Go function.
// Only checked definitions are shared across function boundaries.
type kernel struct {
	project *project
	obj     *types.Func
	fn      program.Function
}

func (k *kernel) position(n ast.Node) token.Position {
	return k.project.position(k.obj.Pkg().Path(), n.Pos())
}

func (k *kernel) fail(n ast.Node, why string) error {
	return fmt.Errorf("%s: kernel %s: %s", k.position(n), k.obj.Name(), why)
}

func (b *project) function(obj *types.Func) (program.Function, error) {
	sig := obj.Signature()
	if bitcast(obj) {
		// At an operator site the intrinsic itself is the named kernel.
		param := shape(sig.Params().At(0).Type())
		result := shape(sig.Results().At(0).Type())
		return program.Function{
			Params: []program.Shape{param},
			Result: result,
			Body:   program.Expr{Op: obj.Name(), Shape: result, Args: []program.Expr{{Op: "arg", Shape: param}}},
		}, nil
	}
	f := b.bodies[obj]
	k := kernel{project: b, obj: obj}
	if f.Type.TypeParams != nil || f.Body == nil {
		return k.fn, k.fail(f, "expected a non-generic function body")
	}
	params := sig.Params()
	if params.Len() < 1 || params.Len() > 2 || sig.Results().Len() != 1 || !scalarType(sig.Results().At(0).Type()) {
		return k.fn, k.fail(f, "expected one or two scalar parameters and one scalar result")
	}
	k.fn.Result = shape(sig.Results().At(0).Type())
	k.fn.Params = make([]program.Shape, params.Len())
	for i := range params.Len() {
		t := params.At(i).Type()
		if !scalarType(t) {
			return k.fn, k.fail(f, "parameters must be uint32, bool or float32")
		}
		k.fn.Params[i] = shape(t)
	}
	body, err := k.body(make(bindings), f.Body.List)
	if err != nil {
		return k.fn, err
	}
	// A discarded branch must not hide an endpoint from Reduce.
	if len(body.Args) == 0 && body.Op != "local" {
		k.fn.Locals, k.fn.Calls = nil, nil
	} else {
		splitDeep(&body, k.bindLocal)
	}
	k.fn.Body = body
	return k.fn, nil
}

func (k *kernel) body(env bindings, stmts []ast.Stmt) (program.Expr, error) {
	for i, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.DeclStmt:
			if s.Decl.(*ast.GenDecl).Tok == token.CONST {
				continue
			}
		case *ast.AssignStmt:
			if err := k.bind(env, s); err != nil {
				return program.Expr{}, err
			}
			continue
		case *ast.IfStmt:
			return k.conditional(env, s, stmts[i+1:])
		case *ast.ReturnStmt:
			if i == len(stmts)-1 && len(s.Results) == 1 {
				return k.expr(env, s.Results[0])
			}
		}
		return program.Expr{}, k.fail(stmt, "expected return, immutable binding or if with returning branches")
	}
	return program.Expr{}, k.fail(k.project.bodies[k.obj], "empty branch")
}

// Translate the initializer before recording the new binding.
func (k *kernel) bind(env bindings, s ast.Stmt) error {
	stmt, ok := s.(*ast.AssignStmt)
	if !ok || stmt.Tok != token.DEFINE || len(stmt.Lhs) != 1 {
		return k.fail(s, "expected one immutable binding with :=")
	}
	name := stmt.Lhs[0].(*ast.Ident)
	local := k.project.info.Defs[name]
	if !scalarType(local.Type()) {
		return k.fail(name, "local must be uint32, bool or float32")
	}
	init, err := k.expr(env, stmt.Rhs[0])
	if err != nil {
		return err
	}
	splitDeep(&init, k.bindLocal)
	env[local] = k.bindLocal(init)
	return nil
}

// Check both arms before simplifying, even when the condition is known.
func (k *kernel) conditional(env bindings, branch *ast.IfStmt, tail []ast.Stmt) (program.Expr, error) {
	if branch.Init != nil {
		if err := k.bind(env, branch.Init); err != nil {
			return program.Expr{}, err
		}
	}
	cond, err := k.expr(env, branch.Cond)
	if err != nil {
		return cond, err
	}
	yes, err := k.body(env, branch.Body.List)
	if err != nil {
		return yes, err
	}
	var no program.Expr
	switch alt := branch.Else.(type) {
	case *ast.IfStmt:
		// Only the last condition needs the fallback after the chain.
		no, err = k.conditional(env, alt, tail)
	case *ast.BlockStmt:
		if len(tail) != 0 {
			return program.Expr{}, k.fail(branch, "expected a returning branch and one continuation")
		}
		no, err = k.body(env, alt.List)
	default:
		no, err = k.body(env, tail)
	}
	if err != nil {
		return no, err
	}
	return foldBranch(cond, yes, no, k.fn.Result), nil
}

// Go supplies the contextual type even for untyped constants.
func (k *kernel) constant(e ast.Expr, t types.TypeAndValue) (program.Expr, error) {
	out := program.Expr{Shape: shape(t.Type)}
	switch {
	case out.Shape == program.Float:
		v, _ := constant.Float32Val(t.Value)
		out.Op = strconv.FormatFloat(float64(v), 'g', -1, 64)
		return out, nil
	case t.Value.Kind() == constant.Bool:
		out.Op = t.Value.String()
		return out, nil
	case types.Identical(t.Type, types.Typ[types.Uint32]):
		// In return 1.0 << n, go/types assigns uint32 to 1.0
		// but preserves the original constant representation.
		if v, ok := constant.Uint64Val(constant.ToInt(t.Value)); ok && v <= math.MaxUint32 {
			out.Op = strconv.FormatUint(v, 10)
			return out, nil
		}
	}
	return out, k.fail(e, "constant must fit uint32 or bool or float32")
}

func (k *kernel) expr(env bindings, e ast.Expr) (program.Expr, error) {
	info := &k.project.info
	t := info.Types[e]
	if t.Value != nil {
		return k.constant(e, t)
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return k.expr(env, x.X)
	case *ast.Ident:
		obj := info.Uses[x]
		params := k.obj.Signature().Params()
		if obj == params.At(0) {
			return program.Expr{Op: "arg", Shape: k.fn.Params[0]}, nil
		}
		if params.Len() == 2 && obj == params.At(1) {
			return program.Expr{Op: "arg2", Shape: k.fn.Params[1]}, nil
		}
		if ref, ok := env[obj]; ok {
			return ref, nil
		}
		return program.Expr{}, k.fail(e, "live capture "+x.Name)
	case *ast.CallExpr:
		return k.call(env, x, t.Type)
	case *ast.BinaryExpr:
		switch x.Op {
		case token.SHL, token.SHR:
			return k.shift(env, x, t.Type)
		case token.QUO, token.REM:
			if info.Types[x.Y].Value == nil {
				return program.Expr{}, k.fail(e, "unsupported operator "+x.Op.String()+" with a live divisor")
			}
		case token.ADD, token.SUB, token.MUL, token.AND, token.OR, token.XOR, token.LAND, token.LOR, token.AND_NOT,
			token.EQL, token.NEQ, token.LSS, token.GTR, token.LEQ, token.GEQ:
		default:
			return program.Expr{}, k.fail(e, "unsupported operator "+x.Op.String())
		}
		return k.operation(env, x.Op.String(), shape(t.Type), x.X, x.Y)
	case *ast.UnaryExpr:
		switch x.Op {
		case token.XOR, token.SUB:
			return k.operation(env, x.Op.String(), shape(t.Type), x.X)
		case token.ADD, token.NOT:
			arg, err := k.expr(env, x.X)
			if err == nil && x.Op == token.NOT {
				arg = negate(arg)
			}
			return arg, err
		default:
			return program.Expr{}, k.fail(e, "unsupported operator "+x.Op.String())
		}
	default:
		return program.Expr{}, k.fail(e, "expected a scalar expression over the parameters and constants")
	}
}

// Visit each operand once in source order, including operands a later
// simplification can discard. The syntax already gives the exact arity.
func (k *kernel) operation(env bindings, op string, result program.Shape, args ...ast.Expr) (program.Expr, error) {
	out := program.Expr{Op: op, Shape: result, Args: make([]program.Expr, len(args))}
	for i, arg := range args {
		child, err := k.expr(env, arg)
		if err != nil {
			return program.Expr{}, err
		}
		out.Args[i] = child
	}
	switch result {
	case program.Word:
		if len(args) >= 2 {
			word := k.foldWord(out)
			if wordLiteral(word.Op) {
				word = k.bindWordLiteral(word, out.Args)
			}
			return word, nil
		}
	case program.Boolean:
		return k.foldLogic(out), nil
	}
	return out, nil
}

func (k *kernel) shift(env bindings, x *ast.BinaryExpr, t types.Type) (program.Expr, error) {
	if !types.Identical(t, types.Typ[types.Uint32]) {
		return program.Expr{}, k.fail(x, "live shift result must be uint32")
	}
	count := k.project.info.Types[x.Y]
	// Go can infer int for a nested count such as 1 << x.
	if count.Value == nil && !types.Identical(count.Type, types.Typ[types.Uint32]) {
		return program.Expr{}, k.fail(x.Y, "live shift count must be uint32")
	}
	left, err := k.expr(env, x.X)
	if err != nil {
		return program.Expr{}, err
	}
	// Go constants can be wider than a word. Keep the full count until
	// the range check. A live count can still name an immutable word.
	var n uint64
	if count.Value != nil {
		n, _ = constant.Uint64Val(constant.ToInt(count.Value))
	} else {
		right, err := k.expr(env, x.Y)
		if err != nil {
			return program.Expr{}, err
		}
		if k.wordOp(left) == "0" {
			return k.forward(left), nil
		}
		width := k.wordOp(right)
		if !wordLiteral(width) {
			return program.Expr{Op: x.Op.String(), Args: []program.Expr{left, right}}, nil
		}
		n = uint64(parseWord(width))
	}
	if n == 0 {
		return k.forward(left), nil
	}
	if n >= 32 {
		return k.bindLocal(program.Expr{Op: "0", Shape: program.Word}), nil
	}
	// WGSL rejects constant left shifts that lose set bits. Compute the
	// Go word here and keep enclosing arithmetic at run time.
	if word := k.wordOp(left); wordLiteral(word) {
		v := parseWord(word)
		if x.Op == token.SHL {
			v <<= n
		} else {
			v >>= n
		}
		return k.bindLocal(program.Expr{Op: strconv.FormatUint(uint64(v), 10), Shape: program.Word}), nil
	}
	return program.Expr{Op: x.Op.String(), Ref: int(n), Args: []program.Expr{left}}, nil
}

func (k *kernel) call(env bindings, x *ast.CallExpr, t types.Type) (program.Expr, error) {
	info := &k.project.info
	result := shape(t)
	if info.Types[x.Fun].IsType() {
		// In uint32(1 << n), Go has already typed the shift as uint32.
		// Translate the operand with that type and all the usual checks.
		from := info.Types[x.Args[0]].Type
		if result == program.Float && types.Identical(from, types.Typ[types.Uint32]) {
			return k.operation(env, "toFloat", result, x.Args...)
		}
		if !scalarType(t) || !types.Identical(from, t) {
			return program.Expr{}, k.fail(x, fmt.Sprintf("unsupported live conversion from %s to %s", from, t))
		}
		return k.expr(env, x.Args[0])
	}
	// A kernel or local may shadow either builtin.
	if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
		if f, ok := info.Uses[id].(*types.Builtin); ok && (f.Name() == "min" || f.Name() == "max") && scalarType(t) {
			if len(x.Args) == 1 {
				return k.expr(env, x.Args[0])
			}
			return k.operation(env, f.Name(), result, x.Args...)
		}
	}
	if cast := k.project.callee(x.Fun); bitcast(cast) {
		arg, err := k.expr(env, x.Args[0])
		if err != nil {
			return program.Expr{}, err
		}
		return k.convert(cast.Name(), result, arg, info.Types[x.Args[0]].Value != nil), nil
	}
	callee, target, err := k.project.compile(x.Fun)
	if err == errRecursive {
		return program.Expr{}, k.fail(x.Fun, err.Error()+" through "+callee.Name())
	}
	if err != nil {
		return program.Expr{}, &callError{err, "called by " + k.obj.Name(), k.position(x.Fun)}
	}
	if callee == nil {
		return program.Expr{}, k.fail(x.Fun, "expected a local named scalar function or an imported Go kernel")
	}
	out, err := k.operation(env, "call", result, x.Args...)
	if err != nil {
		return program.Expr{}, err
	}
	// Forward only checked values in the caller's scope.
	switch target.Body.Op {
	case "arg":
		return k.forward(out.Args[0]), nil
	case "arg2":
		return k.forward(out.Args[1]), nil
	case "true", "false":
		return target.Body, nil
	}
	body := initializer(target, target.Body)
	if body.Shape == program.Word && wordLiteral(body.Op) {
		return k.bindLocal(body), nil
	}
	if op, i := unaryParam(body); op != "" {
		if op == "!" {
			return negateInto(out.Args, out.Args[i]), nil
		}
		return k.convert(op, result, out.Args[i], info.Types[x.Args[i]].Value != nil), nil
	}
	out.Ref = len(k.fn.Calls)
	k.fn.Calls = append(k.fn.Calls, target)
	return out, nil
}
