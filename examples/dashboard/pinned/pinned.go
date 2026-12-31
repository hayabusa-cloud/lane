// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package pinned shows the extra transfer when a GPU comparison is mandatory.
package pinned

import (
	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/dashboard"
)

// Build requests the same results as details but fixes the comparison on the GPU.
func Build(view lane.Event) {
	left := lane.GPUInput[uint32](view, "left")
	right := lane.GPUInput[uint32](view, "right")
	high := lane.OnGPU2(dashboard.Above, left, right)
	lane.Later(view, "alert", high)
	lane.Later(view.Child("press"), "inspect", high)
	lane.Later(view, "leftCount", left)
	lane.Later(view, "rightCount", right)
}
