// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package selection

import "code.hybscloud.com/lane"

// Each view has a distinct range of 100 IDs. Zero denotes empty space.
func visible(id, revision uint32) uint32 {
	if id/100 == revision {
		return id
	}
	return 0
}

func next(revision uint32) uint32 { return revision + 1 }

func Build(view lane.Event) {
	revision := lane.CPUInput[uint32](view, "revision")
	selected := lane.CPUInput[uint32](view, "selected")
	lane.Carry("next", revision, lane.Map(next, revision))
	lane.Carry("selection", selected, lane.CPUInput[uint32](view, "id"))

	probe := view.Child("probe")
	id := lane.CPUInput[uint32](probe, "id")
	lane.Now(probe, "cpu", lane.OnCPU2(visible, id, revision))
	lane.Later(probe, "gpu", lane.OnGPU2(visible, id, revision))
}
