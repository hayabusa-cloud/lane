// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package requirements combines two independently selected points.
package requirements

import "code.hybscloud.com/lane"

func endpoint(c lane.Event, name string, id lane.Value[uint32]) {
	lane.Now(c, name, lane.Require(c, id))
}

func Build(view lane.Event) {
	ids := lane.GPUInput[[]uint32](view, "ids")
	start := lane.At(ids, lane.CPUInput[uint32](view, "start"))
	labels := lane.CPUInput[[]uint32](view, "labels")
	lane.Now(view, "legend", labels)
	lane.Later(view, "preview", start)

	probe := view.Child("probe")
	end := lane.At(ids, lane.CPUInput[uint32](probe, "end"))
	lane.Later(probe, "preview", end)
	confirm := probe.Child("confirm")
	lane.Now(confirm, "repeat", lane.CPUInput[bool](confirm, "repeatKey"))
	lane.Now(confirm, "labels", lane.Require(confirm, labels))
	endpoint(confirm, "start", start)
	endpoint(confirm, "end", end)
}
