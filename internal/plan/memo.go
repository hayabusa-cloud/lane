// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"slices"

	"code.hybscloud.com/lane/internal/program"
)

// MemoBlock computes one Memo from distinct ready inputs. Steps are
// private scalar kernels. Args names the immediate operands of Root.
type MemoBlock struct {
	Root              int
	Keys, Steps, Args []int
}

// MemoBlocks assigns an operation to a block only when all live paths
// through that operation lead to the same Memo in the same occurrence.
// A missing entry has no consumer yet. A nil entry has an outside use.
func (p Plan) MemoBlocks() map[int]*MemoBlock {
	g := p.Graph
	var blocks map[int]*MemoBlock
	for _, b := range p.Events {
		for _, i := range b.Prefix {
			if n := &g.Nodes[i]; n.Memo && n.Op == program.Scalar {
				if blocks == nil {
					blocks = make(map[int]*MemoBlock)
				}
				blocks[i] = &MemoBlock{Root: i}
			}
		}
	}
	if blocks == nil {
		return nil
	}
	live := g.Demand(nil)
	for _, u := range g.Uses {
		if !g.Nodes[u.Node].Memo {
			blocks[u.Node] = nil
		}
	}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		if !live[i] {
			continue
		}
		n := &g.Nodes[i]
		block := blocks[i]
		for j := range n.Dependencies {
			arg := &g.Nodes[j]
			if arg.Op != program.Scalar || arg.Pending || arg.Memo || len(arg.Domain) != 0 {
				continue
			}
			if other, seen := blocks[j]; arg.Event != n.Event || seen && other != block {
				blocks[j] = nil
			} else {
				blocks[j] = block
			}
		}
	}
	// Walk forward so private diamonds execute once, in declaration order.
	seen := make(map[[2]int]bool)
	for i := range g.Nodes {
		b := blocks[i]
		if b == nil {
			continue
		}
		if i != b.Root {
			b.Steps = append(b.Steps, i)
		}
		for j := range g.Nodes[i].Dependencies {
			if i == b.Root && !slices.Contains(b.Args, j) {
				b.Args = append(b.Args, j)
			}
			key := [2]int{b.Root, j}
			if blocks[j] != b && !seen[key] {
				seen[key] = true
				b.Keys = append(b.Keys, j)
			}
		}
	}
	return blocks
}
