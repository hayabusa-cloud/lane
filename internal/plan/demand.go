// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import "code.hybscloud.com/lane/internal/program"

// Host results and whole-field gates fix the publications needed before
// choosing scalar placement. A guard borrows its ancestor's publication.
func publications(g program.Graph, live []bool, only *program.Port) []bool {
	publish := make([]bool, len(g.Nodes))
	for i := range g.Uses {
		u := &g.Uses[i]
		if only == nil || only == u {
			n := g.Nodes[u.Node]
			publish[u.Node] = n.Op != program.Store
		}
	}
	for _, e := range g.Events {
		for _, i := range e.Gates {
			if n := &g.Nodes[i]; live[i] && n.Shape == program.Words {
				publish[n.From] = true
			}
		}
	}
	return publish
}

// Follow edges of the selected plan. Publish a scalar once per owner and
// upload it once per consuming occurrence. A capture crosses through the
// host even when both ends run on the GPU. Whole fields use separate passes.
func (p Plan) transfers(live, publish []bool, upload func(event, node int)) {
	g := p.Graph
	for i := range g.Nodes {
		if !live[i] {
			continue
		}
		n := &g.Nodes[i]
		if n.Shape != program.Words && !p.Device[i] {
			publish[i] = false
		}
		for _, j := range []int{n.From, n.Other} {
			if j < 0 || g.Nodes[j].Shape == program.Words {
				continue
			}
			captured := g.Nodes[j].Event != n.Event
			if p.Device[j] && (captured || !p.Device[i]) {
				publish[j] = true
			}
			if p.Device[i] && (captured || !p.Device[j]) {
				upload(n.Event, j)
			}
		}
	}
}
