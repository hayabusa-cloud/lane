// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package frame

import "code.hybscloud.com/lane"

func add(x, y uint32) uint32 { return x + y }

// Build sums the current field on the CPU and downloads its successor.
// A probe can confirm its own two reads even if the update fails.
func Build(v lane.Event) {
	state := lane.CPUInput[[]uint32](v, "state")
	data := lane.GPUInput[[]uint32](v, "data")
	other := lane.GPUInput[[]uint32](v, "other")
	point := lane.At(data, lane.CPUInput[uint32](v, "i"))
	lane.Now(v, "sum", lane.Reduce(add, state))
	lane.Carry("next", state, data)
	lane.Later(v, "whole", other)
	lane.Later(v, "point", point)
	lane.Store(v, "copy", lane.GPUInput[uint32](v, "score"))

	// Each confirmation reads the same field that supplied the sum.
	confirm := v.Child("probe").Child("confirm")
	lane.Now(confirm, "previous", state)
	lane.Now(confirm, "whole", lane.Require(confirm, other))
	lane.Now(confirm, "point", lane.Require(confirm, point))
}
