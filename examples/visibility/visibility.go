// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package visibility prepares a point draw from a GPU visibility mask.
package visibility

import "code.hybscloud.com/lane"

func last(_, b uint32) uint32 { return b }

// Build writes the visible IDs to a vertex buffer and the vertex count
// to the first word of a drawIndirect argument buffer. The renderer
// initializes the remaining words to one instance and zero offsets.
func Build(view lane.Event) {
	ids := lane.GPUInput[[]uint32](view, "ids")
	mask := lane.GPUInput[[]uint32](view, "mask")
	lane.Store(view, "vertices", lane.Compact(ids, mask))
	lane.Store(view, "args", lane.Reduce(last, lane.Rank(mask)))
}
