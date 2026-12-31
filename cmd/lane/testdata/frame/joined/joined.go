// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package joined advances two fields from one download alongside a ready
// field and a scalar read. The last local reader of the ready field waits.
package joined

import "code.hybscloud.com/lane"

func Build(v lane.Event) {
	data := lane.GPUInput[[]uint32](v, "data")
	local := lane.CPUInput[[]uint32](v, "local")
	lane.Carry("first", lane.CPUInput[[]uint32](v, "a"), data)
	lane.Carry("ready", lane.CPUInput[[]uint32](v, "b"), local)
	lane.Carry("__proto__", lane.CPUInput[[]uint32](v, "c"), data)
	lane.Carry("sample", lane.CPUInput[uint32](v, "d"), lane.At(data, lane.CPUInput[uint32](v, "i")))
	lane.Later(v, "preview", local)
}
