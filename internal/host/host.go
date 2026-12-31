// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package host is the single-owner Go reference for lane programs.
// It executes the original functions, without consulting a readback plan.
package host

import (
	"errors"
	"fmt"
	"slices"

	"code.hybscloud.com/cove"
	"code.hybscloud.com/iox"
	"code.hybscloud.com/kont"
	"code.hybscloud.com/lane/internal/program"
	"code.hybscloud.com/tempo"
)

// Occurrence represents one invocation in an offline replay. Parent links,
// rather than the plan's slot numbers, identify the owner of each result.
type Occurrence struct {
	*replay
	event   int
	edge    [2]*Occurrence // parent and self, in dependency order
	values  []sample
	ports   []delivery
	history tempo.Product[publication, closed, event, cove.Decision, bool]
}

func (o *Occurrence) parent() *Occurrence { return o.edge[0] }
func (o *Occurrence) self() []*Occurrence { return o.edge[1:] }

func Start(g *program.Graph, inputs map[string]any) (*Occurrence, error) {
	r, err := prepare(g)
	if err != nil {
		return nil, err
	}
	return r.start(0, nil, inputs)
}

func (o *Occurrence) Child(name string, inputs map[string]any) (*Occurrence, error) {
	_, stopped := o.history.Parts()
	id, ok := o.g.ChildIndex(o.event, name)
	if stopped.Observe() || !ok {
		return nil, fmt.Errorf("cannot admit child %q", name)
	}
	if err := o.admit(o.g.Events[id].Gates); err != nil {
		return nil, err
	}
	return o.start(id, o, inputs)
}

// Check every requirement before touching inputs or allocating a child.
// An observed failure is terminal even if an earlier source is pending.
func (o *Occurrence) admit(gates []int) error {
	decision := cove.Permit
	for _, gate := range gates {
		p := o.source(o.g.Nodes[gate].From).observe()
		decision = decision.And(p.Observe())
		if decision == cove.Reject {
			return p.failure
		}
	}
	if decision == cove.Hold {
		return iox.ErrWouldBlock
	}
	return nil
}

func (o *Occurrence) Close() { o.record(event{close: true}) }

// A sample carries the source value and its distinct producers in order.
type sample struct {
	value  any
	owners []*Occurrence

	// A live field counts deliveries and commits with a borrowedField bit.
	// Once its words are released, only the original length remains.
	field uint
}

func (o *Occurrence) succeeded() bool {
	p, _ := o.history.Parts()
	return p.permitted()
}

// An ancestor may have published since this sample was computed. Trim
// successes at either end so a running sum need not copy its full history.
// Interior entries stay in place because other samples can share the list.
func (s *sample) trimSuccesses() {
	for i, o := range s.owners {
		if o.succeeded() {
			continue
		}
		if i != 0 {
			s.owners = s.owners[i:]
		}
		for len(s.owners) > 1 && s.owners[len(s.owners)-1].succeeded() {
			s.owners = s.owners[:len(s.owners)-1]
		}
		return
	}
	s.owners = nil
}

// joinOwners preserves the first occurrence of each producer in dependency order.
// Never append into an operand. A sibling can still depend on that list.
func joinOwners(a, b []*Occurrence) []*Occurrence {
	// If either list is a prefix, the other already has the required order.
	shared := 0
	for shared < len(a) && shared < len(b) && a[shared] == b[shared] {
		shared++
	}
	if shared == len(a) {
		return b
	}
	if shared == len(b) {
		return a
	}
	if len(a) == 1 && len(b) == 1 && a[0] == b[0].parent() {
		return b[0].edge[:]
	}
	// Each list is already distinct. Only the two suffixes can overlap.
	left, right := a[shared:], b[shared:]
	out := a
	for i, o := range right {
		if slices.Contains(left, o) {
			continue
		}
		if len(out) == len(a) {
			out = make([]*Occurrence, len(a), len(a)+len(right)-i)
			copy(out, a)
		}
		out = append(out, o)
	}
	return out
}

// Specialize Decision.And over the producer histories. Skip permanent
// successes, but keep the first hold even when a later producer fails.
// Advance only this sample's slice, leaving shared entries intact.
func (s *sample) observe() publication {
	decision := cove.Permit
	for i, o := range s.owners {
		p, _ := o.history.Parts()
		if p.decision == cove.Permit {
			continue
		}
		if i != 0 && decision == cove.Permit {
			s.owners = s.owners[i:]
		}
		decision = p.decision
		if decision == cove.Reject {
			return p
		}
	}
	if decision == cove.Permit && len(s.owners) != 0 {
		s.owners = nil
	}
	return publication{decision: decision}
}

func (r *replay) start(id int, parent *Occurrence, inputs map[string]any) (*Occurrence, error) {
	a := r.begin(id, parent)
	if err := a.check(inputs, nil); err != nil {
		return nil, err
	}
	return a.finish(nil), nil
}

func (r *replay) begin(id int, parent *Occurrence) admission {
	o := &Occurrence{replay: r, event: id}
	o.edge = [2]*Occurrence{parent, o}
	return admission{o: o}
}

func (o *Occurrence) bindPorts(bindings []program.Binding) {
	ports := o.g.Events[o.event].Ports
	o.ports = make([]delivery, len(ports))
	for i, index := range ports {
		port := o.g.Uses[index]
		d := &o.ports[i]
		owner := o
		for range port.Hops {
			owner = owner.parent()
		}
		b := o.bindings[port.Node]
		source := &owner.values[b.slot]
		// Carry appends bindings in root port order. Their results are
		// ready and no caller can cancel them before commit.
		if len(bindings) != 0 && bindings[0].Port == index {
			bindings = bindings[1:]
		} else if !port.Now {
			d.value = source
			d.pending = kont.Once((*sample).read)
			continue
		}
		d.value = source.read()
	}
}

func (o *Occurrence) port(name string) *delivery {
	if i, ok := o.g.Events[o.event].ResultIndex(name); ok {
		return &o.ports[i]
	}
	return nil
}

// Publish records the first terminal outcome of this producer. A Later
// request remains cancelable until its own delivery turn, even on a late join.
func (o *Occurrence) Publish(failure error) {
	outcome := iox.Classify(failure)
	if outcome != iox.OutcomeOK && outcome != iox.OutcomeFailure {
		panic("host: publication requires a terminal outcome")
	}
	o.record(event{outcome: outcome, failure: failure})
}

func (o *Occurrence) Cancel(name string) bool {
	d := o.port(name)
	if d == nil || d.pending == nil {
		return false
	}
	d.discard(ErrCanceled)
	return true
}

// Result takes one delivery turn for name and returns the retained outcome.
// A pending Later returns iox.ErrWouldBlock until its producer publishes.
// Replay each live callback with Result, even when its value is ignored.
func (o *Occurrence) Result(name string) (any, error) {
	d := o.port(name)
	if d == nil {
		return nil, fmt.Errorf("unknown result %q", name)
	}
	if d.pending != nil {
		return d.advance()
	}
	return d.value, d.err
}

type event struct {
	close   bool
	outcome iox.Outcome
	failure error
}

// Specialize Product.Step so the compiler can inline both transitions.
func (o *Occurrence) record(e event) {
	ready, stopped := o.history.Parts()
	o.history = tempo.Both(ready.Step(e), stopped.Step(e))
}

// Closing admission leaves the first publication, including its error, intact.
type publication struct {
	decision cove.Decision
	failure  error
}

func (p publication) Observe() cove.Decision { return p.decision }

func (p publication) permitted() bool { return p.Observe() == cove.Permit }

func (p publication) Step(e event) publication {
	if e.close || p.Observe() != cove.Hold {
		return p
	}
	if e.outcome == iox.OutcomeOK {
		return publication{decision: cove.Permit}
	}
	return publication{decision: cove.Reject, failure: e.failure}
}

type closed bool

func (c closed) Observe() bool       { return bool(c) }
func (c closed) Step(e event) closed { return c || closed(e.close) }

// A deferred port has exactly one continuation. Its private source occupies
// the result slot until the read is claimed or discarded.
type delivery struct {
	pending *kont.Affine[any, *sample]
	value   any // *sample while pending
	err     error
}

var ErrCanceled = errors.New("request canceled")

// Discard only this port's read. Siblings keep their own claims.
func (d *delivery) discard(err error) {
	d.pending.Discard()
	d.value.(*sample).release()
	d.pending = nil
	d.value = nil
	d.err = err
}

func (d *delivery) advance() (any, error) {
	source := d.value.(*sample)
	p := source.observe()
	if cove.Need(p, publication.permitted) {
		d.value = d.pending.Resume(source)
		d.pending = nil
	} else if p.Observe() == cove.Reject {
		d.discard(p.failure)
	} else {
		return nil, iox.ErrWouldBlock
	}
	return d.value, d.err
}

// A final local read can drop the slot even if another revision owns the words.
func (s *sample) release() any {
	value := s.value
	switch s.field & retainedField {
	case 0, retainedField:
	case 1:
		s.keepLength()
	default:
		s.field--
	}
	return value
}

func (s *sample) read() any {
	shared := s.field > 1
	value := s.release()
	if shared {
		return slices.Clone(value.([]uint32))
	}
	return value
}
