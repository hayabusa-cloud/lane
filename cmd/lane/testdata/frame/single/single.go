// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package single carries one GPU download into the next CPU revision.
package single

import "code.hybscloud.com/lane"

func Build(v lane.Event) {
	state := lane.CPUInput[[]uint32](v, "state")
	data := lane.GPUInput[[]uint32](v, "data")
	lane.Carry("next", state, data)
	lane.Later(v, "preview", data)
}
