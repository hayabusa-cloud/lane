// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package picking reads a single visible object ID from a rendered view.
package picking

import "code.hybscloud.com/lane"

// The renderer writes one uint32 per pixel, 512 words per row.
func address(x, y uint32) uint32 { return y*512 + x }

// Build binds each probe to a view. A preview can be canceled without
// discarding the identity needed by a later confirmation.
func Build(view lane.Event) {
	ids := lane.Texture(view, "ids")
	probe := view.Child("probe")
	x := lane.CPUInput[uint32](probe, "x")
	y := lane.CPUInput[uint32](probe, "y")
	id := lane.At(ids, lane.Map2(address, x, y))
	lane.Later(probe, "preview", id)

	confirm, ready := lane.After(probe, "confirm", id)
	lane.Now(confirm, "id", ready)
}
