// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package dashboard shares a histogram alert with every click on its view.
package dashboard

import "code.hybscloud.com/lane"

// Above reports whether any latency bin exceeds 20 requests.
func Above(left, right uint32) bool { return max(left, right) > 20 }

// Alert leaves placement open. A details panel can request the same inputs.
func Alert(view lane.Event) (lane.Value[uint32], lane.Value[uint32]) {
	left := lane.GPUInput[uint32](view, "left")
	right := lane.GPUInput[uint32](view, "right")
	high := lane.Map2(Above, left, right)
	lane.Later(view, "alert", high)
	press := view.Child("press")
	lane.Later(press, "inspect", high)
	return left, right
}

// Build requests only the shared flag.
func Build(view lane.Event) { Alert(view) }
