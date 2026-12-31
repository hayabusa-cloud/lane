// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package program

import "fmt"

// Demand marks dependencies of a result and the gates on its event path.
// With no selected result, every result and every gate matters, including
// a gate whose projection is unused.
func (g Graph) Demand(only *Port) []bool {
	live := make([]bool, len(g.Nodes))
	g.markDemand(live, only)
	return live
}

func (g Graph) markDemand(live []bool, only *Port) {
	gates := func(e Trigger) {
		for _, id := range e.Gates {
			live[id] = true
		}
	}
	if only == nil {
		for _, u := range g.Uses {
			live[u.Node] = true
		}
		for _, e := range g.Events {
			gates(e)
		}
	} else {
		live[only.Node] = true
		for i := only.Event; i >= 0; i = g.Events[i].Parent {
			gates(g.Events[i])
		}
	}
	// Operands always precede their consumers, including late requirements.
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		if !live[i] {
			continue
		}
		for j := range g.Nodes[i].Dependencies {
			live[j] = true
		}
	}
}

// CheckTextureAccess distinguishes an unsupported whole-field read from
// a pending word before suggesting a wait. During Build, length domains
// can still be unresolved. Their leaves supply only metadata.
func (g Graph) CheckTextureAccess(event, node int) error {
	return g.checkTextureAccess(event, node, -1)
}

func (g Graph) checkTextureAccess(event, node, point int) error {
	if g.Nodes[node].Texture {
		return g.TextureError(node)
	}
	live := make([]bool, len(g.Nodes))
	if point >= 0 && g.Nodes[point].Pending {
		// At rejects a pending index before project runs. Only the
		// collectives in the selected expression need whole fields.
		_, ops := g.FieldOps(point, nil)
		for _, i := range ops {
			if g.Nodes[i].Bulk != "" {
				live[i] = true
			}
		}
	}
	g.markDemand(live, &Port{Event: event, Node: node})
	for i, used := range live {
		n := &g.Nodes[i]
		if !used || n.Op == Length || n.Op == Index {
			continue
		}
		for j := range n.Dependencies {
			if g.Nodes[j].Texture {
				return g.TextureError(j)
			}
		}
	}
	return nil
}

// TextureError identifies a texture used as a whole field.
func (g Graph) TextureError(i int) error {
	return fmt.Errorf("texture %q supports only Len for the texel count and At for one texel", g.operandName(i))
}
