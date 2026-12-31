// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package details adds the two peak counts to the original alert.
package details

import (
	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/dashboard"
)

// Build gives the CPU both inputs. It can now compute the flag locally.
func Build(view lane.Event) {
	left, right := dashboard.Alert(view)
	lane.Later(view, "leftCount", left)
	lane.Later(view, "rightCount", right)
}
