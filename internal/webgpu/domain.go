// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

// Word readers use a private array at a gate. CPU inputs have a length
// captured at their owner. GPU inputs expose their size in bytes.
func fieldLength(g program.Graph, i int) string {
	n := &g.Nodes[i]
	if n.Texture {
		return fmt.Sprintf("(v%[1]d.width * v%[1]d.height)", i)
	}
	if n.Pending {
		return fmt.Sprintf("v%d.size / 4", i)
	}
	if n.Op == program.Guard {
		return fmt.Sprintf("v%d.length", i)
	}
	return fmt.Sprintf("n%d", i)
}

// Events are visited parent first. Forwarded counts reuse the original
// number, so a later handler need not capture the buffer or texture.
func (d domains) captureCount(g program.Graph, i int) int {
	if owner, ok := d.counts[i]; ok {
		return owner
	}
	// A CPU input already binds its length at entry.
	if n := &g.Nodes[i]; n.GPUInput() || n.Op == program.Guard {
		d.counts[i] = i
	}
	return i
}

func (d domains) fieldCount(g program.Graph, i int) string {
	if owner, ok := d.counts[i]; ok {
		return fmt.Sprintf("n%d", owner)
	}
	return fieldLength(g, i)
}

func fieldBytes(g program.Graph, i int) string {
	if g.Nodes[i].Pending && !g.Nodes[i].Texture {
		return fmt.Sprintf("v%d.size", i)
	}
	return "4 * " + fieldLength(g, i)
}

func indexCheck(s *strings.Builder, g program.Graph, n *program.Node, indent string) {
	length := fieldLength(g, g.FieldOrigin(n.From))
	msg := quoted(" out of range for " + g.OperandLabel(n.From) + " (length ")
	s.WriteString(indent)
	writeNumber(s, "if (v", n.Other)
	writeText(s, " >= ", length, ") throw new RangeError(")
	writeNumber(s, "'word index ' + v", n.Other)
	writeText(s, " + ", msg, " + ", length, " + ')');\n")
}

// A root represents fields of equal length. Its rank bounds the number
// of links to the root. A length query alone permits empty fields.
type lengthClass struct {
	id       int
	rank     int
	nonempty bool
}

type domains struct {
	parent map[int]int
	saved  map[int]int
	counts map[int]int // field or count-only gate to the owner of its numeric binding
	inputs *program.FieldLists
}

// A fork shares the table until the next sibling. With no inherited
// facts, restoring the branch only requires clearing the table.
func (d domains) fork() domains {
	branch := domains{parent: d.parent, counts: d.counts, inputs: d.inputs}
	if len(d.parent) != 0 {
		branch.saved = make(map[int]int)
	}
	return branch
}

func (d domains) link(i, parent int) {
	// Each link changes a root or binds a previously unchecked field.
	// Only the first change needs to save the binding on entry.
	if _, saved := d.saved[i]; d.saved != nil && !saved {
		d.saved[i] = d.parent[i]
	}
	d.parent[i] = parent
}

func (d domains) restore() {
	if d.saved == nil {
		clear(d.parent)
		return
	}
	for i, old := range d.saved {
		if old == 0 {
			delete(d.parent, i)
		} else {
			d.parent[i] = old
		}
	}
	clear(d.saved)
}

// A positive entry is a one-based parent index. At a root we store
// -(2*rank + nonempty), using one bit for the nonempty check. Zero
// represents an unchecked singleton and marks a missing entry on restore.
func (d domains) root(i int) lengthClass {
	for {
		p := d.parent[i]
		if p <= 0 {
			return lengthClass{id: i, rank: -p / 2, nonempty: p&1 != 0}
		}
		i = p - 1
	}
}

func (d domains) record(c lengthClass) {
	state := 2 * c.rank
	if c.nonempty {
		state++
	}
	d.link(c.id, -state)
}

// join reports whether the handler needs a length comparison. Each
// rank increase at least doubles the class size. Lookups stay read-only
// so a child never needs to undo changes made by a lookup.
func (d domains) join(x, y int) bool {
	a, b := d.root(x), d.root(y)
	if a.id == b.id {
		return false
	}
	if a.rank < b.rank {
		a, b = b, a
	}
	d.link(b.id, a.id+1)
	if a.rank == b.rank || b.nonempty && !a.nonempty {
		if a.rank == b.rank {
			a.rank++
		}
		a.nonempty = a.nonempty || b.nonempty
		d.record(a)
	}
	return true
}

// Len and a single word of a Zip both require equal input lengths.
// Only Len binds the count as a uint32 result.
func (h *handlers) scalar(s *strings.Builder, sizes domains, id int, indent string) {
	g := h.plan.Graph
	n := &g.Nodes[id]
	leaves := n.Domain
	if len(leaves) == 0 {
		return
	}
	first := sizes.fieldCount(g, leaves[0])
	if n.Op == program.Length {
		v := "v" + strconv.Itoa(id)
		fmt.Fprintf(s, "%sconst %s = %s;\n", indent, v, first)
		fmt.Fprintf(s, "%sif (%s > 0xffffffff) throw new RangeError('field length exceeds uint32');\n", indent, v)
		first = v
	}
	var tests []string
	for _, i := range leaves[1:] {
		if sizes.join(leaves[0], i) {
			tests = append(tests, first+" !== "+sizes.fieldCount(g, i))
		}
	}
	if len(tests) > 0 {
		msg := g.DomainOp(id) + " requires equal lengths for " + fieldNames(g, leaves)
		fmt.Fprintf(s, "%sif (%s) throw new RangeError(%s);\n", indent, strings.Join(tests, " || "), quoted(msg))
	}
}

func fieldNames(g program.Graph, leaves []int) string {
	names := make([]string, len(leaves))
	for j, i := range leaves {
		names[j] = g.OperandLabel(i)
	}
	return strings.Join(names, ", ")
}

// A checked expression points to its first original input. That input
// supplies the loop count even if another leaf now represents its class.
func (d domains) checked(g program.Graph, i int) (int, bool) {
	if len(d.parent) == 0 {
		return 0, false
	}
	n := &g.Nodes[i]
	if n.Op != program.Field {
		return i, d.root(i).nonempty
	}
	if parent := d.parent[i]; parent > 0 {
		return parent - 1, true
	}
	// Only joins of distinct bases remain after following LengthBase.
	first, ok := d.checked(g, g.LengthBase(n.From))
	if !ok {
		return 0, false
	}
	other, ok := d.checked(g, g.LengthBase(n.Other))
	if !ok || d.root(first).id != d.root(other).id {
		return 0, false
	}
	// The operands already prove this expression's extent, even if a
	// larger expression still needs a check. Restore it with the branch.
	d.link(i, first+1)
	return first, true
}

func (d domains) shape(s *strings.Builder, g program.Graph, root int, indent string) int {
	root = g.LengthBase(root)
	if first, ok := d.checked(g, root); ok {
		return first
	}
	// A length base is either a leaf or a join of distinct bases.
	// Only a nested join needs a traversal to find its distinct inputs.
	n := &g.Nodes[root]
	if n.Op != program.Field {
		d.checkLengths(s, g, []int{root}, indent)
		return root
	}
	left, right := g.LengthBase(n.From), g.LengthBase(n.Other)
	inputs := []int{left, right}
	if g.Nodes[left].Op == program.Field || g.Nodes[right].Op == program.Field {
		inputs = g.FieldInputs(root, d.inputs)
	}
	d.checkLengths(s, g, inputs, indent)
	d.link(root, inputs[0]+1)
	return inputs[0]
}

func (sizes domains) checkLengths(s *strings.Builder, g program.Graph, leaves []int, indent string) {
	// Compare in the first input's native unit. Only a mixed pair
	// needs a conversion between bytes and words.
	extent := fieldLength
	if g.Nodes[leaves[0]].Pending {
		extent = fieldBytes
	}
	first := extent(g, leaves[0])
	var tests []string
	class := sizes.root(leaves[0])
	if !class.nonempty {
		tests = append(tests, "!"+first)
		class.nonempty = true
		sizes.record(class)
	}
	for _, i := range leaves[1:] {
		if sizes.join(leaves[0], i) {
			tests = append(tests, first+" !== "+extent(g, i))
		}
	}
	message := "expected nonempty field "
	if len(leaves) > 1 {
		message = "expected equal nonempty fields "
	}
	message += fieldNames(g, leaves)
	fmt.Fprintf(s, "%sif (%s) throw new RangeError(%s);\n", indent, strings.Join(tests, " || "), quoted(message))
}

// Validate device consumers after binding their destination buffers.
func (h *handlers) fieldChecks(s *strings.Builder, sizes domains, event int, indent string) {
	g, b := h.plan.Graph, h.plan.Events[event]
	for _, i := range b.Fields {
		n := &g.Nodes[i]
		first := sizes.shape(s, g, n.From, indent)
		// A carried buffer is the full input of the next step. An
		// unwritten tail would become visible as extra elements.
		if n.Op == program.Store && carried(g, i) {
			fmt.Fprintf(s, "%sif (%s?.size !== %s) throw new RangeError(%s);\n", indent, buffer(g, b, i), fieldBytes(g, first), quoted("wrong GPU state extent for "+program.Label(n.Input)))
		}
	}
	// Pending projections run later, but their input lengths are ready now.
	for _, i := range b.Suffix {
		h.scalar(s, sizes, i, indent)
	}
}
