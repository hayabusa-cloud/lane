// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package host

import (
	"errors"
	"slices"

	"code.hybscloud.com/cove"
	"code.hybscloud.com/lane/internal/program"
)

// Timeline replays one revision at a time with ordinary Go values.
// The reference deliberately knows nothing about GPU buffer rotation.
type Timeline struct {
	*replay
	state               []carry
	revision            uint64
	requiresPublication bool
}

// Each binding pairs a root input with its successor across revisions.
type carry struct {
	slot  int
	next  int // successor slot, complemented for a fixed-extent field store
	value any
}

func NewTimeline(g *program.Graph, seed map[string]any) (*Timeline, error) {
	r, err := prepare(g)
	if err != nil {
		return nil, err
	}
	t := &Timeline{replay: r, state: make([]carry, len(g.Carry))}
	for i, c := range g.Carry {
		n := &g.Nodes[c.Input]
		x := seed[n.Input]
		if err := r.checkInput(c.Input, x); err != nil {
			return nil, err
		}
		u := &g.Uses[c.Port]
		// Only a deferred successor makes the whole tuple depend on
		// publication. An unrelated Later can fail independently.
		if !u.Now {
			t.requiresPublication = true
		}
		next := r.bindings[u.Node].slot
		if n.Shape == program.Words {
			if n.GPUInput() {
				if len(x.([]uint32)) == 0 {
					return nil, errors.New("empty GPU state for " + g.OperandLabel(c.Input))
				}
				next = ^next
			}
			// Each binding reads the private field once at commit.
			r.bindings[u.Node].addReader()
		}
		slot := -1
		if b := &r.bindings[c.Input]; b.need != unused {
			slot = b.slot
			// The seed and committed successors are already private.
			b.evaluate = false
		}
		t.state[i] = carry{slot: slot, next: next, value: snapshot(x)}
	}
	return t, nil
}

func snapshot(x any) any {
	if xs, ok := x.([]uint32); ok {
		return slices.Clone(xs)
	}
	return x
}

func (t *Timeline) Revision() uint64 { return t.revision }

// Snapshot returns independent values of the requested current revision.
// Replay copies fields on either device and needs no storage reservation.
func (t *Timeline) Snapshot(expected uint64) (map[string]any, error) {
	if expected != t.revision {
		return nil, errors.New("stale timeline revision")
	}
	bindings := make(map[string]any, len(t.state))
	for i, c := range t.g.Carry {
		bindings[t.g.Nodes[c.Input].Input] = snapshot(t.state[i].value)
	}
	return bindings, nil
}

// Advance checks all fixed field extents before publishing the supplied
// device outcome. A failed result leaves all of the old bindings intact.
func (t *Timeline) Advance(expected uint64, inputs map[string]any, failure error) (*Occurrence, error) {
	if expected != t.revision || expected >= 1<<53-1 {
		return nil, errors.New("stale timeline revision")
	}
	a := t.begin(0, nil)
	if err := a.check(inputs, t.state); err != nil {
		return nil, err
	}
	a.o.Publish(failure)
	p, _ := a.o.history.Parts()
	if t.requiresPublication && !cove.Need(p, publication.permitted) {
		return nil, p.failure
	}
	o := a.finish(t.g.Carry)
	// Commit only after the whole tuple succeeds. Delayed results can
	// still read the same field, but cannot take its private array.
	for i, c := range t.state {
		slot := c.next
		if slot < 0 {
			slot = ^slot
		}
		next := &o.values[slot]
		if next.field != 0 {
			next.field |= borrowedField
		}
		t.state[i].value = next.release()
	}
	t.revision++
	return o, nil
}
