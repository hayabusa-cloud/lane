// ©Hayabusa Cloud Co., Ltd. 2027. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// A lifted handler shares create's device and kernels. Its other free
// variables come from the particular occurrence opening this child.
type captures struct {
	root   int
	parent *captures
	names  []string
	seen   map[string]bool
	fields map[int]bool
}

// An operand can only belong to this event or an ancestor. Parents have
// smaller event IDs, even when declarations from siblings interleave.
// Forward each binding through every intervening function in first-use order.
func (c *captures) use(owner int, name string) {
	for ; c != nil && owner < c.root; c = c.parent {
		if c.seen[name] {
			return
		}
		c.seen[name] = true
		c.names = append(c.names, name)
	}
}

func (h *handlers) lift(s *strings.Builder, sizes domains, snapshots cpuSnapshots, id int, indent string) {
	c := &captures{root: id, parent: h.scope, seen: make(map[string]bool), fields: make(map[int]bool)}
	h.scope = c
	var body strings.Builder
	h.event(&body, sizes, snapshots, id, 0, "    ")
	h.scope = c.parent

	// Read projections at the call, after the parent's admission check.
	// Use direct arguments for ordinary captures and bound the call arity
	// for wide cuts. The same names form the argument and parameter lists.
	args := "inputs"
	if len(c.names) > 0 {
		names := strings.Join(c.names, ", ")
		if len(c.names) > 256 {
			names = "{" + names + "}"
		}
		args += ", " + names
	}
	call := "child" + strconv.Itoa(id) + "(" + args + ")"
	writeText(s, indent, "return ", call, ";\n")
	h.lifted = append(h.lifted, "  function ", call, " {\n", body.String(), "  }\n")
}

// A publication uses its owner's promise or private snapshot. Several
// scalar values may refer to different slots in the same promise.
func (c *captures) value(p *plan.Plan, i int) {
	n := p.Graph.Nodes[i]
	if n.Event >= c.root {
		return
	}
	if n.Pending {
		name, _ := source(*p, i)
		c.use(n.Event, name)
	} else {
		c.use(n.Event, readyPrefix(n)+strconv.Itoa(i))
	}
}

// Match fieldLength. A CPU input binds its count separately at entry.
func (c *captures) extent(g *program.Graph, i int) {
	n := &g.Nodes[i]
	if n.Pending || n.Op == program.Guard {
		c.use(n.Event, "v"+strconv.Itoa(i))
	} else {
		c.use(n.Event, "n"+strconv.Itoa(i))
	}
}

// A fused loop reads its operands here. Stop at arrays already bound
// on this path, including any private snapshot of an ancestor expression.
func (c *captures) operand(p *plan.Plan, snapshots cpuSnapshots, i int) {
	g := &p.Graph
	n := &g.Nodes[i]
	if n.Shape != program.Words {
		c.value(p, i)
		return
	}
	if c.fields[i] {
		return
	}
	c.fields[i] = true
	if n.Op == program.Field && !snapshots[i] {
		for j := range n.Dependencies {
			c.operand(p, snapshots, j)
		}
		return
	}
	c.extent(g, g.FieldOrigin(i))
	c.use(n.Event, snapshots.array(i))
}

func (h *handlers) capture(id int, sizes domains, snapshots cpuSnapshots) {
	c, g, b := h.scope, &h.plan.Graph, &h.plan.Events[id]
	e := &g.Events[id]
	// A projected value is bound in the parent, one level before its
	// declared event. A count-only projection reuses the original count.
	if id == c.root {
		for _, i := range e.Gates {
			if h.projected[i] == plan.GateValue {
				c.use(e.Parent, "v"+strconv.Itoa(i))
			}
		}
	}
	for _, port := range e.Ports {
		c.value(&h.plan, g.Uses[port].Node)
	}
	for _, child := range e.Children {
		for _, gate := range g.Events[child].Gates {
			i := g.Nodes[gate].From
			if g.Nodes[i].Pending || h.projected[gate] == plan.GateValue {
				c.value(&h.plan, i)
			}
		}
	}
	for _, i := range b.Uploads {
		c.value(&h.plan, i)
	}

	// Follow the scheduled uploads and pass bindings. A private CPU
	// snapshot of a store's expression need not supply the upload.
	b.VisitFieldReads(g.Nodes, h.owners.last, func(i int) {
		c.operand(&h.plan, snapshots, i)
	}, func(i int) {
		c.use(g.Nodes[i].Event, "v"+strconv.Itoa(i))
	})
	for _, ids := range [][]int{b.Prefix, b.Suffix, b.Reads} {
		for _, i := range ids {
			n := &g.Nodes[i]
			for _, j := range n.Domain {
				if owner, ok := sizes.counts[j]; ok {
					c.use(g.Nodes[owner].Event, "n"+strconv.Itoa(owner))
				} else {
					c.extent(g, j)
				}
			}
			if n.Op == program.Guard || n.Op == program.Length {
				continue
			}
			for j := range n.Dependencies {
				if g.Nodes[j].Shape != program.Words {
					c.value(&h.plan, j)
				}
			}
		}
	}
}
