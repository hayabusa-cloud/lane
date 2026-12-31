// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package webgpu emits one ES module with WGSL and event handlers.
package webgpu

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// Profile bounds the direct plan. The module also checks the supplied device.
func Profile() plan.Limits {
	return plan.Limits{StorageBuffers: 8, TransferBytes: 128 << 20}
}

// Keep float32 values as their storage words through calls, bindings and
// selection. WGSL floating-point evaluation can ignore the sign of zero.
func scalar(t program.Shape) string {
	if t == program.Boolean {
		return "bool"
	}
	return "u32"
}

// A JavaScript module and each individual shader have separate scopes.
type definitions struct {
	js, shiftL, shiftR  bool
	selectWord, isMax   bool
	equalWord, lessWord bool
	divMax, remMax      bool
	toBits, fromBits    bool
	minFloat, maxFloat  bool
	targets             map[*program.Function]wordTarget
	forms               wordForms
	functions           map[int][2]bool // Parameters read by each emitted symbol.
	fields              map[int]bool    // pointwise declaration
}

func newDefinitions(js bool) definitions {
	d := definitions{js: js, functions: make(map[int][2]bool)}
	if js {
		d.fields = make(map[int]bool)
	} else {
		d.forms.sites = make(map[wordBindingSite]wordForm)
	}
	return d
}

// Shaders receive the operations of one pass. JavaScript follows the
// operands of each ready field once. Two fields can use the same kernel
// with different operands, so visit declarations before sharing functions.
func (d *definitions) operator(s *strings.Builder, g program.Graph, i int) {
	n := &g.Nodes[i]
	if d.js && n.Op == program.Field {
		if n.Pending || d.fields[i] {
			return
		}
		d.fields[i] = true
		for j := range n.Dependencies {
			d.operator(s, g, j)
		}
	}
	if n.Kernel != nil && n.Endpoint() == "" {
		d.emit(s, n.Kernel.Entry)
	}
}

type binding struct {
	when, value string
}

// Track reads while lowering the live expressions for each target.
type functionBody struct {
	locals []binding
	reads  [2]bool
}

// A tree of WGSL arithmetic stays in f32. Only reinterpret words at the
// leaves and the final result, preserving the original grouping.
func (d *definitions) floatBinary(s *strings.Builder, f *program.Function, body *functionBody, e program.Expr) string {
	operand := func(x program.Expr) string {
		switch x.Op {
		case "toFloat":
			return "f32(" + d.expression(s, f, body, x.Args[0]) + ")"
		case "+", "-", "*", "/":
			if len(x.Args) == 2 {
				return "(" + d.floatBinary(s, f, body, x) + ")"
			}
		case "arg", "arg2", "local", "call":
		default:
			if len(x.Args) == 0 {
				return "f32(" + x.Op + ")"
			}
		}
		return "bitcast<f32>(" + d.expression(s, f, body, x) + ")"
	}
	return operand(e.Args[0]) + " " + e.Op + " " + operand(e.Args[1])
}

// A checked numeric literal can supply the bits directly in JavaScript.
// Keep the WGSL binding so a surrounding shift stays a runtime operation.
func jsBitcastLiteral(f *program.Function, x program.Expr) string {
	if x.Op == "local" {
		x = f.Locals[x.Ref]
	}
	if len(x.Args) != 0 || x.Op == "arg" || x.Op == "arg2" {
		return ""
	}
	if x.Shape == program.Float {
		v, _ := strconv.ParseFloat(x.Op, 32)
		return strconv.FormatUint(uint64(math.Float32bits(float32(v))), 10)
	}
	word, _ := strconv.ParseUint(x.Op, 10, 32)
	v := float64(math.Float32frombits(uint32(word)))
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return ""
	}
	// JavaScript reads a binary64 literal. Preserve the exact widened
	// value and keep a leading minus separate from enclosing negation.
	literal := strconv.FormatFloat(v, 'g', -1, 64)
	if math.Signbit(v) {
		return "(" + literal + ")"
	}
	return literal
}

// In fused shaders on Intel, selecting 0u or 1u can produce 1 for
// smaller words when testing for MaxUint32. Negate a signed mask instead.
func boolWord(test string) string {
	return "u32(-select(0i, -1i, " + test + "))"
}

func (d *definitions) maximum(result program.Shape, x string, negate bool) string {
	if result == program.Word {
		// Keep division chains within the shader parser's depth limit.
		d.divMax = true
		return "divMax(" + x + ")"
	}
	d.isMax = true
	test := "isMaxWord(" + x + ")"
	if negate {
		return "(!" + test + ")"
	}
	return test
}

func (d *definitions) compareWord(op, x, y string) string {
	var test string
	switch op {
	case "==", "!=":
		d.equalWord = true
		test = "equalWord(" + x + ", " + y + ")"
	default:
		d.lessWord = true
		if op == ">" || op == "<=" {
			x, y = y, x
		}
		test = "lessWord(" + x + ", " + y + ")"
	}
	if op == "!=" || op == "<=" || op == ">=" {
		return "(!" + test + ")"
	}
	return test
}

// Both targets operate on unsigned Go words. JavaScript bitwise operators
// produce signed numbers, so normalize before comparing or returning them.
func (d *definitions) expression(s *strings.Builder, f *program.Function, body *functionBody, e program.Expr) string {
	js := d.js
	arg := func(i int) string { return d.expression(s, f, body, e.Args[i]) }
	if !js && (e.Op == "call" || canTestMaximum(e)) {
		if x, negate := d.maximumOperand(f, e); x.Op != "" {
			return d.maximum(e.Shape, d.expression(s, f, body, x), negate)
		}
	}
	switch e.Op {
	case "%":
		if !js && e.Args[1].Op == "4294967295" {
			d.remMax = true
			return "remMax(" + arg(0) + ")"
		}
	case "min", "max":
		// WGSL extrema are binary. A left fold can exhaust the shader
		// parser on a single wide call. Split the operands in half on
		// both targets, visiting each once in source order.
		name := e.Op
		if js {
			name = "Math." + name
		} else if e.Shape == program.Float {
			if name == "min" {
				d.minFloat = true
			} else {
				d.maxFloat = true
			}
			name += "Float"
		}
		var call strings.Builder
		var write func(lo, hi int)
		write = func(lo, hi int) {
			if hi-lo == 1 {
				call.WriteString(arg(lo))
				return
			}
			mid := lo + (hi-lo+1)/2
			call.WriteString(name)
			call.WriteByte('(')
			write(lo, mid)
			call.WriteString(", ")
			write(mid, hi)
			call.WriteByte(')')
		}
		write(0, len(e.Args))
		return call.String()
	case "Float32bits", "Float32frombits":
		if js {
			if literal := jsBitcastLiteral(f, e.Args[0]); literal != "" {
				return literal
			}
			if e.Op == "Float32bits" {
				d.toBits = true
			} else {
				d.fromBits = true
			}
			return e.Op + "(" + arg(0) + ")"
		}
		return arg(0)
	case "toFloat":
		if js {
			return "Math.fround(" + arg(0) + ")"
		}
		return "bitcast<u32>(f32(" + arg(0) + "))"
	case "local":
		local := &body.locals[e.Ref]
		if local.value == "" {
			init := f.Locals[e.Ref]
			if init.Op == "guard" {
				local.when = d.expression(s, f, body, init.Args[0])
				init = init.Args[1]
			}
			local.value = d.expression(s, f, body, init)
		}
		return fmt.Sprintf("t%d", e.Ref)
	case "call":
		callee := f.Calls[e.Ref]
		reads := d.emit(s, callee)
		// A helper may also be an operator. Keep its signature and
		// supply a literal for each unused argument on this call edge.
		actual := func(i int) string {
			if reads[i] {
				return arg(i)
			}
			if callee.Params[i] == program.Boolean {
				return "false"
			}
			return "0"
		}
		params := actual(0)
		if len(e.Args) == 2 {
			params += ", " + actual(1)
		}
		return fmt.Sprintf("%s(%s)", symbol(callee, js), params)
	}
	word := func(expr string) string {
		if js && e.Shape == program.Float {
			return "Math.fround(" + expr + ")"
		}
		if js {
			return "((" + expr + ") >>> 0)"
		}
		return "(" + expr + ")"
	}
	switch len(e.Args) {
	case 0:
		switch e.Op {
		case "arg":
			body.reads[0] = true
			return "x"
		case "arg2":
			body.reads[1] = true
			return "y"
		case "true", "false":
			return e.Op
		}
		if js {
			return e.Op
		}
		if e.Shape == program.Float {
			if e.Op == "0" {
				return "0u"
			}
			return "bitcast<u32>(f32(" + e.Op + "))"
		}
		return e.Op + "u"
	case 1:
		switch e.Op {
		case "<<", ">>":
			count := strconv.Itoa(e.Ref)
			if !js {
				return word(arg(0) + " " + e.Op + " " + count + "u")
			}
			if e.Op == ">>" {
				return "(" + arg(0) + " >>> " + count + ")"
			}
			return word(arg(0) + " << " + count)
		case "^":
			return word("~" + arg(0))
		case "-":
			if js {
				return word("-" + arg(0))
			}
			if e.Shape == program.Float {
				return word(arg(0) + " ^ 0x80000000u")
			}
			return word("0u - " + arg(0))
		default:
			return "(!" + arg(0) + ")"
		}
	case 2:
		if !js && e.Args[0].Shape == program.Float {
			// Numeric comparisons still equate the two zeros.
			expr := d.floatBinary(s, f, body, e)
			if e.Shape == program.Float {
				return "bitcast<u32>(" + expr + ")"
			}
			return "(" + expr + ")"
		}
		x, y := arg(0), arg(1)
		op := e.Op
		switch op {
		case "<<":
			d.shiftL = true
			return "shiftL(" + x + ", " + y + ")"
		case ">>":
			d.shiftR = true
			return "shiftR(" + x + ", " + y + ")"
		case "&^":
			return word(x + " & ~" + y)
		case "*":
			if js && e.Shape != program.Float {
				return word("Math.imul(" + x + ", " + y + ")")
			}
			fallthrough
		case "+", "-", "/", "%", "&", "|", "^":
			return word(x + " " + op + " " + y)
		case "==", "!=", "<", ">", "<=", ">=":
			if js && (op == "==" || op == "!=") {
				op += "="
			}
			if !js && e.Args[0].Shape == program.Word {
				return d.compareWord(op, x, y)
			}
		}
		return "(" + x + " " + op + " " + y + ")"
	default:
		if js {
			return "(" + arg(0) + " ? " + arg(1) + " : " + arg(2) + ")"
		}
		name := "select"
		if e.Shape == program.Word {
			d.selectWord = true
			name = "selectWord"
		}
		return name + "(" + arg(2) + ", " + arg(1) + ", " + arg(0) + ")"
	}
}

func (d *definitions) writeFunctions(s *strings.Builder, code string) {
	if d.equalWord {
		// A helper can hide a comparison with the largest word until
		// driver optimization. On Intel even testing the XOR against
		// zero can give the wrong answer in a fused shader.
		s.WriteString("fn equalWord(x: u32, y: u32) -> bool { return countLeadingZeros(x ^ y) == 32u; }\n")
	}
	if d.lessWord {
		// Fused comparisons can fail even with a literal bound. The
		// larger word owns the highest differing bit. Equal words tie at 32.
		s.WriteString("fn lessWord(x: u32, y: u32) -> bool { return countLeadingZeros(x & ~y) > countLeadingZeros(y & ~x); }\n")
	}
	if d.selectWord {
		// Even select(x, x+1, p) can become a faulty 0/1 selection.
		// Unsigned arithmetic recovers t for true, including when t < f.
		s.WriteString("fn selectWord(f: u32, t: u32, p: bool) -> u32 { return f + (t - f) * " + boolWord("p") + "; }\n")
	}
	if d.isMax || d.divMax || d.remMax {
		// On Intel, adding a result such as -x < 128 can change the
		// answer to x == 0xffffffff. Both halves must be all ones.
		s.WriteString("fn isMaxWord(x: u32) -> bool { return (x & (x >> 16u)) == 0xffffu; }\n")
	}
	if d.divMax {
		// Keep a chain of divisions within the shader parser's depth limit.
		s.WriteString("fn divMax(x: u32) -> u32 { return " + boolWord("isMaxWord(x)") + "; }\n")
	}
	if d.remMax {
		// The divisor itself is the only nonzero multiple in range.
		s.WriteString("fn remMax(x: u32) -> u32 { return select(x, 0u, isMaxWord(x)); }\n")
	}
	// For finite binary32 values, unsigned word order is reversed when
	// either operand is negative. This also orders -0 before +0.
	if d.minFloat {
		s.WriteString("fn minFloat(x: u32, y: u32) -> u32 { return select(x, y, (x > y) != ((x | y) >= 0x80000000u)); }\n")
	}
	if d.maxFloat {
		s.WriteString("fn maxFloat(x: u32, y: u32) -> u32 { return select(x, y, (x < y) != ((x | y) >= 0x80000000u)); }\n")
	}
	if d.toBits || d.fromBits {
		s.WriteString("const bits32 = new DataView(new ArrayBuffer(4));\n")
	}
	if d.toBits {
		s.WriteString("function Float32bits(x) { bits32.setFloat32(0, x); return bits32.getUint32(0); }\n")
	}
	if d.fromBits {
		s.WriteString("function Float32frombits(x) { bits32.setUint32(0, x); return bits32.getFloat32(0); }\n")
	}
	for _, x := range []struct {
		name, op string
		used     bool
	}{{"shiftL", "<<", d.shiftL}, {"shiftR", ">>", d.shiftR}} {
		if !x.used {
			continue
		}
		if d.js {
			if x.op == ">>" {
				x.op = ">>>"
			}
			fmt.Fprintf(s, "function %s(x, y) { return y < 32 ? (x %s y) >>> 0 : 0; }\n", x.name, x.op)
		} else {
			fmt.Fprintf(s, "fn %s(x: u32, y: u32) -> u32 { return select(0u, x %s (y & 31u), y < 32u); }\n", x.name, x.op)
		}
	}
	s.WriteString(code)
}

// Storage uses u32 even for booleans. Only demanded outputs cross to the CPU.
func shader(s *strings.Builder, g program.Graph, b plan.Batch) {
	for i, id := range b.Inputs {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read> in%d: ", i, id)
		if g.Nodes[id].Bulk != "" {
			s.WriteString("array<u32>;\n")
		} else {
			s.WriteString("u32;\n")
		}
	}
	next := len(b.Inputs)
	// Without resident words, uploads and readbacks have separate layouts.
	resident := len(b.Memory) != 0
	uploads := b.ScalarUploads()
	if resident {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read_write> words: array<u32, %d>;\n", next, len(b.Memory))
		next++
	} else if len(uploads) > 0 {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read> cpu: array<u32, %d>;\n", next, len(uploads))
		next++
	}
	if !resident && len(b.Outputs) > 0 {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read_write> words: array<u32, %d>;\n", next, len(b.Outputs))
		next++
	}
	for _, id := range b.Stores {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read_write> dst%d: u32;\n", next, id)
		next++
	}

	var ops []int
	for _, id := range b.Nodes {
		n := &g.Nodes[id]
		if n.Op != program.Source && n.Op != program.ReduceTree {
			ops = append(ops, id)
		}
	}
	replacements := kernels(s, g, ops)
	s.WriteString("@compute @workgroup_size(1) fn main() {\n")
	for i, id := range uploads {
		writeNumber(s, "  let v", id)
		if resident {
			writeNumber(s, " = words[", b.Memory[id])
		} else {
			writeNumber(s, " = cpu[", i)
		}
		writeText(s, "]", wgslDecodeSuffix(g.Nodes[id].Shape), ";\n")
	}
	for _, id := range b.Nodes {
		n := g.Nodes[id]
		fmt.Fprintf(s, "  let v%d = ", id)
		if root := b.FieldResult(g, id); root != id {
			if n.Endpoint() == "first" {
				fmt.Fprintf(s, "in%d[0u]", root)
			} else {
				fmt.Fprintf(s, "in%d[arrayLength(&in%d) - 1u]", root, root)
			}
		} else if n.Op == program.Source || n.Op == program.ReduceTree {
			writeNumber(s, "in", id)
			s.WriteString(wgslDecodeSuffix(n.Shape))
		} else if replacement := replacements[id]; replacement != "" {
			s.WriteString(replacement)
		} else {
			fmt.Fprintf(s, "op%d(v%d", n.Site, n.From)
			if n.Other >= 0 {
				fmt.Fprintf(s, ", v%d", n.Other)
			}
			s.WriteByte(')')
		}
		s.WriteString(";\n")
	}
	write := func(dst string, id int) {
		if g.Nodes[id].Shape == program.Boolean {
			fmt.Fprintf(s, "  %s = %s;\n", dst, boolWord("v"+strconv.Itoa(id)))
		} else {
			fmt.Fprintf(s, "  %s = v%d;\n", dst, id)
		}
	}
	for slot, id := range b.Outputs {
		if resident {
			slot = b.Memory[id]
		}
		write(fmt.Sprintf("words[%d]", slot), id)
	}
	for _, id := range b.Stores {
		write(fmt.Sprintf("dst%d", id), g.Nodes[id].From)
	}
	s.WriteString("}\n")
}

// A scalar call can use a bound known only after fusion. Specialize
// that use while keeping its producers and other calls independent.
func kernels(s *strings.Builder, g program.Graph, ids []int) map[int]string {
	var code strings.Builder
	defs := newDefinitions(false)
	var scope wordScope
	pass := wordPass{wordForms: &defs.forms, nodes: g.Nodes, values: make(wordValues)}
	var replacements map[int]string
	for _, id := range ids {
		n := &g.Nodes[id]
		if n.Op == program.Scalar && n.Kernel != nil {
			if x, negate := scope.scalar(id, pass); x.Op == "value" {
				if replacements == nil {
					replacements = make(map[int]string)
				}
				replacements[id] = defs.maximum(n.Shape, fmt.Sprintf("v%d", x.Ref), negate)
				continue
			}
		}
		defs.operator(&code, g, id)
	}
	defs.writeFunctions(s, code.String())
	return replacements
}

func symbol(f *program.Function, js bool) string {
	if js {
		return "cpu" + strconv.Itoa(f.Symbol)
	}
	return "op" + strconv.Itoa(f.Symbol)
}

// Lower the result first. Only operands retained by this target demand
// locals and callees. The checked graph is acyclic, so each callee is
// complete before we write the caller.
func (d *definitions) emit(s *strings.Builder, f *program.Function) [2]bool {
	if reads, ok := d.functions[f.Symbol]; ok {
		return reads
	}
	body := functionBody{locals: make([]binding, len(f.Locals))}
	result := d.expression(s, f, &body, f.Body)
	d.functions[f.Symbol] = body.reads

	name := symbol(f, d.js)
	let := "let"
	if d.js {
		let = "const"
		fmt.Fprintf(s, "function %s(x", name)
		if len(f.Params) == 2 {
			s.WriteString(", y")
		}
		s.WriteString(") {")
	} else {
		fmt.Fprintf(s, "fn %s(x: %s", name, scalar(f.Params[0]))
		if len(f.Params) == 2 {
			fmt.Fprintf(s, ", y: %s", scalar(f.Params[1]))
		}
		fmt.Fprintf(s, ") -> %s {", scalar(f.Result))
	}
	for i, local := range body.locals {
		switch {
		case local.value == "":
			continue
		case local.when == "":
			fmt.Fprintf(s, " %s t%d = %s;", let, i, local.value)
		case d.js:
			fmt.Fprintf(s, " const t%d = %s && %s;", i, local.when, local.value)
		default:
			fmt.Fprintf(s, " var t%d: %s; if (%s) { t%d = %s; }", i, scalar(f.Locals[i].Shape), local.when, i, local.value)
		}
	}
	fmt.Fprintf(s, " return %s; }\n", result)
	return body.reads
}

// Both transferred and resident booleans occupy one u32.
func wgslDecodeSuffix(shape program.Shape) string {
	if shape == program.Boolean {
		return " != 0u"
	}
	return ""
}

func decodeJS(s *strings.Builder, shape program.Shape, slot int) {
	get := "data.getUint32("
	if shape == program.Float {
		get = "data.getFloat32("
	}
	writeNumber(s, get, 4*slot)
	s.WriteString(", true)")
	if shape == program.Boolean {
		s.WriteString(" !== 0")
	}
}
