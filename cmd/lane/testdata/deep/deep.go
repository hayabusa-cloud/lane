// ©Hayabusa Cloud Co., Ltd. 2027. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package deep carries bindings across a long path of repeatable children.
package deep

import "code.hybscloud.com/lane"

func Build(view lane.Event) {
	const gateDepth, depth = 64, 768
	ids := lane.GPUInput[[]uint32](view, "ids")
	pick := lane.At(ids, lane.CPUInput[uint32](view, "index"))
	labels := lane.CPUInput[[]uint32](view, "labels")
	lane.Now(view, "legend", labels)

	parent := view
	for range gateDepth - 1 {
		parent = parent.Child("next")
	}
	confirm, ready := lane.After(parent, "confirm", pick)
	row := lane.CPUInput[uint32](confirm, "row")
	leaf := confirm
	for range depth - gateDepth {
		leaf = leaf.Child("next")
	}
	lane.Now(leaf, "id", ready)
	lane.Later(leaf, "original", pick)
	lane.Now(leaf, "label", lane.At(labels, row))
}
