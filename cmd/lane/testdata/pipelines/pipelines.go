// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package pipelines

import (
	"strconv"

	"code.hybscloud.com/lane"
)

// Two full batches and one final pipeline, each used by a distinct child.
func Build(view lane.Event) {
	for i := range 65 {
		child := view.Child(strconv.Itoa(i))
		lane.Store(child, "copy", lane.GPUInput[uint32](child, "x"))
	}
}
