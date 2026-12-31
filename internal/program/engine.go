// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package program

// Binding crosses a revision boundary, never an edge in the value DAG.
type Binding struct{ Input, Port int }

func Carry[T uint32 | bool | float32 | []uint32](name string, input, next Value[T]) {
	at := location(2)
	e := input.event
	e.check(at)
	g := &e.b.Graph
	n := g.Nodes[input.id]
	if e.id != 0 || n.Op != Source || n.Texture || e != next.event {
		fail(at, "Carry needs a root input and a successor in the same root")
	}
	for _, b := range g.Carry {
		if b.Input == input.id {
			fail(at, "duplicate Carry for %q", n.Input)
		}
	}
	e.checkName(name, at)
	var port int
	if n.Place == GPU {
		port = store(e, name, next, at)
	} else {
		port = e.port(Port{Node: next.id, Name: name, At: at, Now: !g.Nodes[next.id].Pending})
	}
	g.Carry = append(g.Carry, Binding{input.id, port})
}

func Texture(e Event, name string) Value[[]uint32] {
	e.registerInput(name, location(2))
	return appendNode[[]uint32](e, Node{Op: Source, Input: name, Texture: true, From: -1, Other: -1, Place: GPU})
}

type Cost struct{ CPU, GPU uint16 }

func Price[T any](x Value[T], cpu, gpu uint16) {
	at := location(2)
	x.event.check(at)
	n := &x.event.b.Nodes[x.id]
	if n.Op != Scalar || n.Cost != nil {
		fail(at, "Cost requires a scalar kernel with no previous price")
	}
	n.Cost = &Cost{cpu, gpu}
}

func Memo[T any](x Value[T]) {
	at := location(2)
	x.event.check(at)
	n := &x.event.b.Nodes[x.id]
	if n.Pending || n.Op != Scalar && n.Op != ReduceTree {
		fail(at, "Memo requires a ready scalar kernel or a ready reduction")
	}
	n.Memo = true
}
