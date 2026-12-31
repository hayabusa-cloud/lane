// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package ports exercises late subscribers to two words of one readback.
package ports

import "code.hybscloud.com/lane"

func above(x uint32) bool { return x > 20 }

func Build(view lane.Event) {
	peak := lane.GPUInput[uint32](view, "peak")
	high := lane.OnGPU(above, peak)

	press := view.Child("press")
	lane.Later(press, "__proto__", high)

	detail := press.Child("detail")
	lane.Later(detail, "constructor", high)
	lane.Later(detail, "then", high)
	lane.Later(detail, "raw", peak)
}
