// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package host

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// A replay tree shares the reverse demand closure of the linked graph.
// Assign dense, event-local indices independently of browser placement.
type replay struct {
	g        *program.Graph
	bindings []binding
	layouts  []layout
}

// Fields with no outstanding word readers occupy the first two ranges.
// The second range preserves lengths for later child admission.
type layout struct {
	temporary, extents, slots int
}

// The count saturates for repeated descendant reads and projections.
// Bit 31 prevents a writable result from taking timeline storage
// even when the last local read clears the slot.
const (
	borrowedField = 1 << 31
	retainedField = borrowedField - 1
)

// Combine uses in reverse declaration order. A word read takes
// precedence over any number of length checks on the same field.
type demand uint8

const (
	unused demand = iota
	lengthOnly
	fullValue
)

// A second word consumer rules out destructive reuse. Only readers that
// survive evaluation need the words to remain available for delivery.
type binding struct {
	slot            int
	readers         uint32
	need            demand
	publish, shared bool
	evaluate        bool
}

func (b *binding) needLength(inherited bool) {
	b.need = max(b.need, lengthOnly)
	if inherited {
		b.slot = -1 // save the length if no word reader survives
	}
}

func (b binding) temporary(n *program.Node) bool {
	// A length-only projection never holds an array to release.
	return n.Shape == program.Words && b.readers == 0 && !(n.Op == program.Guard && b.need == lengthOnly)
}

func (b *binding) addReader() {
	if b.readers != retainedField {
		b.readers++
	}
}

func prepare(g *program.Graph) (*replay, error) {
	r := &replay{g: g, bindings: make([]binding, len(g.Nodes)), layouts: make([]layout, len(g.Events))}
	for _, u := range g.Uses {
		n := g.Nodes[u.Node]
		if u.Now && n.Pending {
			return nil, fmt.Errorf("%s: %s/%s requires a ready value at entry (Now)", u.At, g.EventLabel(u.Event), program.Label(u.Name))
		}
		b := &r.bindings[u.Node]
		if n.Shape == program.Words {
			b.publish = n.Op != program.Store
			if u.Hops != 0 || n.Op == program.Guard {
				b.readers = retainedField
			} else {
				b.addReader()
			}
		}
		b.need = fullValue
	}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		b := &r.bindings[i]
		n := &g.Nodes[i]
		if n.Op == program.Guard {
			// Admission always observes the publication. Only a reader
			// of the projected words needs the array to survive it.
			if n.Shape == program.Words {
				src := &r.bindings[n.From]
				src.publish = true
				if b.need != fullValue {
					src.needLength(true)
					continue
				}
			}
			b.need = fullValue
		} else if b.need == unused {
			continue
		}
		// Len needs only leaf lengths. Projected Zip checks them too,
		// even when a collective already supplies the selected words.
		if len(n.Domain) != 0 {
			for _, j := range n.Domain {
				r.bindings[j].needLength(g.Nodes[j].Event != n.Event)
			}
			if n.Op == program.Length {
				continue
			}
		}
		materialize := b.publish || n.Bulk != "" && !n.Pending
		deferred := b.readers == retainedField && !materialize
		for j := range n.Dependencies {
			arg := &r.bindings[j]
			arg.shared, arg.need = arg.need == fullValue, fullValue
			// Descendants can pull a deferred expression repeatedly.
			// Once the owner saves its words, the pull stops there.
			if g.Nodes[j].Shape == program.Words && (g.Nodes[j].Event != n.Event || deferred) {
				arg.readers = retainedField
			}
		}
		// Reserve both ranges before assigning the remaining slots.
		if b.temporary(n) {
			l := &r.layouts[n.Event]
			if b.slot >= 0 {
				b.slot = l.temporary
				l.temporary++
			}
			l.slots++
		}
		if n.Op == program.Source || n.Op == program.Field {
			// Local operations can read a source loan directly. Capture
			// its words only if a reader survives evaluation.
			b.evaluate = materialize && (n.Op != program.Source || b.readers != 0)
		} else {
			b.evaluate = n.Op != program.Guard
		}
	}
	for i := range g.Nodes {
		b := &r.bindings[i]
		if b.need == unused {
			continue
		}
		n := &g.Nodes[i]
		l := &r.layouts[n.Event]
		if !b.temporary(n) {
			b.slot = l.slots
			l.slots++
		} else if b.slot < 0 {
			b.slot = l.temporary + l.extents
			l.extents++
		}
	}
	return r, nil
}

// Scalar operations and stores inherit their operands' publication duties.
func (o *Occurrence) operand(id int) (any, []*Occurrence) {
	if id < 0 {
		return nil, nil
	}
	s := o.source(id)
	if len(s.owners) != 0 && o.g.Nodes[id].Event != o.event {
		s.trimSuccesses()
	}
	return s.value, s.owners
}

func (o *Occurrence) owner(id int) *Occurrence {
	for o.event != o.g.Nodes[id].Event {
		o = o.parent()
	}
	return o
}

func (o *Occurrence) source(id int) *sample {
	return &o.owner(id).values[o.bindings[id].slot]
}

func (r *replay) checkInput(i int, x any) error {
	var ok bool
	var want string
	switch r.g.Nodes[i].Shape {
	case program.Float:
		f, valid := x.(float32)
		ok = valid && f >= -math.MaxFloat32 && f <= math.MaxFloat32
		want = "finite float32"
	case program.Boolean:
		_, ok = x.(bool)
		want = "bool"
	case program.Words:
		_, ok = x.([]uint32)
		want = "[]uint32"
	default:
		_, ok = x.(uint32)
		want = "uint32"
	}
	if !ok {
		return fmt.Errorf("missing or invalid input %s (expected %s)", r.g.OperandLabel(i), want)
	}
	return nil
}

// Admission runs only the computations needed to validate an occurrence.
// A timeline can reject it before evaluating results or binding deliveries.
type admission struct {
	o       *Occurrence
	pending []int
}

func (a *admission) check(inputs map[string]any, state []carry) error {
	o := a.o
	o.values = make([]sample, o.layouts[o.event].slots)
	// Only the root receives state. A successor can replace a field
	// without reading it, in which case the old field has no live slot.
	for _, c := range state {
		if c.slot >= 0 {
			o.values[c.slot].value = c.value
		}
		// A carried Store inherits the old extent even when the input
		// is dead. Only its length is read before the store replaces it.
		if c.next < 0 {
			o.values[^c.next].value = c.value
		}
	}
	nodes := o.g.Events[o.event].Nodes
	for pos, i := range nodes {
		b := o.bindings[i]
		if b.need == unused {
			continue
		}
		n := &o.g.Nodes[i]
		s := &o.values[b.slot]
		s.field = uint(b.readers)
		if len(n.Domain) > 0 {
			count := o.source(n.Domain[0]).length()
			if n.Op == program.Length && uint64(count) > 1<<32-1 {
				return errors.New("field length exceeds uint32")
			}
			for _, j := range n.Domain[1:] {
				if o.source(j).length() != count {
					return errors.New(o.g.DomainOp(i) + " requires equal lengths")
				}
			}
			if n.Op == program.Length {
				s.value = uint32(count)
				continue
			}
		}
		switch n.Op {
		case program.Source:
			// Carried fields are already private. Even a nil slice in
			// the state has a non-nil interface.
			if s.value == nil {
				s.value = inputs[n.Input]
			} else if n.Shape == program.Words {
				s.field |= borrowedField
			}
			if err := o.checkInput(i, s.value); err != nil {
				return err
			}
			if b.publish && s.length() == 0 {
				return errors.New("field result requires a nonempty field")
			}
			if n.Pending && (n.Shape != program.Words || b.publish) {
				s.owners = o.self()
			}
		case program.Guard:
			source := o.source(n.From)
			if b.need == lengthOnly {
				s.field = uint(source.length())
			} else {
				s.value = source.value
			}
			continue
		case program.Field:
			if !b.evaluate {
				continue
			}
			domain, err := o.checkField(i)
			if err != nil {
				return err
			}
			if domain.length() == 0 {
				return errors.New("field result requires a nonempty field")
			}
		case program.ReduceTree:
			domain, err := o.checkField(n.From)
			if err != nil {
				return err
			}
			if domain.length() == 0 {
				return errors.New("Reduce requires a nonempty field")
			}
		case program.Store:
			if n.Shape == program.Words {
				if err := o.checkStore(i, s); err != nil {
					return err
				}
			}
		case program.Index:
			domain, err := o.checkField(n.From)
			if err != nil {
				return err
			}
			word := o.source(n.Other)
			if word.value == nil {
				o.resolve(n.Other, fullValue)
			}
			index := word.value.(uint32)
			count := domain.length()
			if uint64(index) >= uint64(count) {
				return fmt.Errorf("word index %d out of range for %s (length %d)", index, o.g.OperandLabel(n.From), count)
			}
		}
		if b.evaluate && a.pending == nil {
			a.pending = nodes[pos:]
		}
	}
	return nil
}

// Resolve a missing domain or value in operand order. Only domain checks
// can fail. Unwind every return link on failure, including in ancestors
// that can still admit another child.
func (o *Occurrence) resolve(root int, need demand) error {
	i := root
	var err error
	for {
		n := &o.g.Nodes[i]
		if err == nil {
			if owner, j := o.descend(i, n, need); owner != nil {
				o, i = owner, j
				continue
			}
		}
		b := o.bindings[i]
		s := &o.values[b.slot]
		parent := int(s.field)
		s.field = uint(b.readers)
		caller := o
		if child, ok := s.value.(*Occurrence); ok {
			caller, s.value = child, nil
		}
		if err == nil {
			switch {
			case need == lengthOnly:
				err = o.checkOperands(i, n, s)
			case n.Op == program.Field:
				o.applyField(n, s)
				if b.readers == retainedField && !b.evaluate {
					o.releaseOperands(n)
				}
			default:
				o.compute(i, n, s)
			}
		}
		if i == root {
			return err
		}
		o, i = caller, parent
	}
}

// An unfinished operand can save its consumer in the reader count slot.
// Across events it also saves the caller in place of the missing value.
// Resuming a consumer rechecks at most two operands.
func (o *Occurrence) descend(i int, n *program.Node, need demand) (*Occurrence, int) {
	for j := range n.Dependencies {
		if need == lengthOnly && n.Parameter && j == n.Other {
			break
		}
		owner := o.owner(j)
		arg := &owner.values[o.bindings[j].slot]
		_, domainOnly := arg.value.(*sample)
		if arg.value != nil && (need == lengthOnly || !domainOnly) {
			continue
		}
		arg.field = uint(i)
		if owner != o {
			arg.value = o
		}
		return owner, j
	}
	return nil, -1
}

// Later children read the cached field. Its exclusive local operands
// now need only their lengths. An ancestor can still serve other children.
func (o *Occurrence) releaseOperands(n *program.Node) {
	for j := range n.Dependencies {
		arg := &o.g.Nodes[j]
		b := o.bindings[j]
		if arg.Event == o.event && arg.Shape == program.Words && !b.shared {
			o.values[b.slot].keepLength()
		}
	}
}

func (a *admission) finish(bindings []program.Binding) *Occurrence {
	o := a.o
	// Finish the remaining work in declaration order before delivery.
	for _, i := range a.pending {
		b := o.bindings[i]
		if !b.evaluate {
			continue
		}
		n, s := &o.g.Nodes[i], &o.values[b.slot]
		// A bound may have consumed a field's last words. Other sources
		// and fields still hold a loan, a checked domain or an array.
		if n.Shape == program.Words {
			if s.value == nil && n.Op != program.Store {
				continue
			}
		} else if s.value != nil {
			continue // already computed for a bound
		}
		o.compute(i, n, s)
	}
	// In-place transforms can leave several slots pointing at one array.
	l := o.layouts[o.event]
	clear(o.values[:l.temporary])
	for i := l.temporary; i < l.temporary+l.extents; i++ {
		o.values[i].keepLength()
	}
	o.bindPorts(bindings)
	return o
}

func (o *Occurrence) compute(i int, n *program.Node, s *sample) {
	switch n.Op {
	case program.Source:
		s.value = slices.Clone(s.value.([]uint32))
		return
	case program.Field:
		o.field(i)
	case program.ReduceTree:
		s.value = tree(n.Word, o.field(n.From))
	case program.Index:
		s.value = o.field(n.From)[o.source(n.Other).value.(uint32)]
	case program.Store:
		if n.Shape == program.Words {
			o.storeField(n.From, s)
		} else {
			s.value, s.owners = o.operand(n.From)
		}
	case program.Scalar:
		x, a := o.operand(n.From)
		y, b := o.operand(n.Other)
		s.value = n.Eval(x, y)
		s.owners = joinOwners(a, b)
		if n.Place == program.GPU {
			s.owners = joinOwners(s.owners, o.self())
		}
		return
	}
	if n.Pending {
		s.owners = joinOwners(s.owners, o.self())
	}
}

func (o *Occurrence) checkStore(i int, dst *sample) error {
	from := o.g.Nodes[i].From
	domain, err := o.checkField(from)
	if err != nil {
		return err
	}
	n := domain.length()
	if n == 0 {
		return fmt.Errorf("Store %s requires a nonempty field", o.g.OperandLabel(i))
	}
	if old, fixed := dst.value.([]uint32); fixed && n != len(old) {
		return fmt.Errorf("wrong GPU state extent for %s (length %d, expected %d)", o.g.OperandLabel(i), n, len(old))
	}
	return nil
}

func (o *Occurrence) storeField(from int, dst *sample) {
	xs := o.field(from)
	if dst.value != nil {
		// Carried stores read root values. Share one private snapshot
		// across their commits, copying a caller's input on first use.
		b := o.bindings[from]
		src := &o.values[b.slot]
		if o.g.Nodes[from].Op == program.Source && !b.evaluate && src.field&borrowedField == 0 {
			src.value = slices.Clone(xs)
		}
		src.field |= borrowedField
		dst.value = src.value
	} else if o.canReuse(from) {
		dst.value = o.values[o.bindings[from].slot].value
	} else {
		dst.value = slices.Clone(xs)
	}
}

func (s sample) length() int {
	if s.value == nil {
		return int(s.field)
	}
	return len(s.value.([]uint32))
}

func (s *sample) keepLength() {
	s.field = uint(len(s.value.([]uint32)))
	s.value = nil
}

// A checked field points directly to a sample with words. Its original
// input may already be gone behind a materialized parent.
func (s *sample) domain() *sample {
	if first, ok := s.value.(*sample); ok {
		return first
	}
	return s
}

func (o *Occurrence) checkField(i int) (*sample, error) {
	o = o.owner(i)
	s := &o.values[o.bindings[i].slot]
	if s.value == nil {
		if err := o.resolve(i, lengthOnly); err != nil {
			return nil, err
		}
	}
	return s.domain(), nil
}

func (o *Occurrence) checkOperands(i int, n *program.Node, s *sample) error {
	first := o.source(n.From).domain()
	if n.Other >= 0 && !n.Parameter {
		other := o.source(n.Other).domain()
		if first.length() != other.length() {
			return errors.New(o.g.DomainOp(i) + " requires equal lengths")
		}
	}
	if n.Bulk != "" && first.length() == 0 {
		return errors.New("collective requires a nonempty field")
	}
	// Even an unshared collective is checked at its declaration and
	// again when a consumer needs its extent.
	s.value = first
	return nil
}

// Only the sole word consumer of a local expression can take its array.
// An admission check or a length projection still sees the same extent.
func (o *Occurrence) canReuse(i int) bool {
	n := &o.g.Nodes[i]
	return n.Op == program.Field && n.Event == o.event && !o.bindings[i].shared
}

// Pull a checked field once at the declaring occurrence.
func (o *Occurrence) field(i int) []uint32 {
	o = o.owner(i)
	s := &o.values[o.bindings[i].slot]
	if xs, ok := s.value.([]uint32); ok {
		return xs
	}
	o.resolve(i, fullValue)
	return s.value.([]uint32)
}

func (o *Occurrence) applyField(n *program.Node, s *sample) {
	xs := o.source(n.From).value.([]uint32)
	var ys []uint32
	if n.Other >= 0 && !n.Parameter {
		ys = o.source(n.Other).value.([]uint32)
	}
	if n.Bulk != "" {
		s.value = collective(n, xs, ys)
		return
	}
	switch {
	case o.canReuse(n.From):
		s.value = o.values[o.bindings[n.From].slot].value
	case n.Other >= 0 && o.canReuse(n.Other):
		s.value = o.values[o.bindings[n.Other].slot].value
	default:
		s.value = make([]uint32, len(xs))
	}
	out := s.value.([]uint32)
	switch {
	case n.Parameter:
		n.Apply(out, xs, o.source(n.Other).value)
	case n.Indexed:
		for i, x := range xs {
			out[i] = n.Word(uint32(i), x)
		}
	case n.Other >= 0:
		for i, x := range xs {
			out[i] = n.Word(x, ys[i])
		}
	default:
		for i, x := range xs {
			out[i] = n.Word(x, 0)
		}
	}
}

// Keep the reference output separate from both inputs, even when
// the browser can safely overwrite one of them.
func collective(n *program.Node, xs, ys []uint32) []uint32 {
	out := make([]uint32, len(xs))
	switch n.Bulk {
	case "Scan":
		var sum uint32
		for i, x := range xs {
			sum += x
			out[i] = sum
		}
	case "Rank":
		var rank uint32
		for i, x := range xs {
			if x != 0 {
				rank++
			}
			out[i] = rank
		}
	case "Gather":
		for i, j := range ys {
			if uint64(j) < uint64(len(xs)) {
				out[i] = xs[j]
			}
		}
	case "ScatterMax":
		for i, j := range ys {
			if uint64(j) < uint64(len(out)) {
				out[j] = max(out[j], xs[i])
			}
		}
	case "Compact":
		var used uint32
		for i, x := range xs {
			selected := ys[i] != 0
			if n.Pending {
				// A device pass receives inclusive ranks instead of the mask.
				selected = ys[i] != used
			}
			if selected {
				out[used] = x
				used++
			}
		}
	}
	return out
}

// A left subtree spans the largest power of two strictly below len(xs).
// This independent recursion implements the same ordered tree as pair levels.
func tree(f func(uint32, uint32) uint32, xs []uint32) uint32 {
	if len(xs) == 1 {
		return xs[0]
	}
	if len(xs) == 2 {
		return f(xs[0], xs[1])
	}
	m := 1 << (bits.Len(uint(len(xs)-1)) - 1)
	return f(tree(f, xs[:m]), tree(f, xs[m:]))
}
