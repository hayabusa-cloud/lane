// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package inspection checks a voxel selection against both rendered eyes.
package inspection

import (
	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/linear"
)

func agree(a, b uint32) uint32 {
	if a == b {
		return a
	}
	return 0
}

// Build binds the stereo pair and its volume to one scene revision.
// A probe names two pixels on one scanline and a candidate voxel.
func Build(view lane.Event) {
	revision := lane.CPUInput[uint32](view, "revision")
	width := lane.CPUInput[uint32](view, "pixels")
	volume := linear.Volume{
		Words:  lane.GPUInput[[]uint32](view, "voxels"),
		Width:  lane.CPUInput[uint32](view, "width"),
		Height: lane.CPUInput[uint32](view, "height"),
	}
	probe := view.Child("probe")
	row := lane.CPUInput[uint32](probe, "row")
	eye := func(name string) lane.Value[uint32] {
		image := linear.Grid{Words: lane.Texture(view, name), Width: width}
		return image.At(lane.CPUInput[uint32](probe, name+"X"), row)
	}
	left, right := eye("left"), eye("right")
	x := lane.CPUInput[uint32](probe, "x")
	y := lane.CPUInput[uint32](probe, "y")
	z := lane.CPUInput[uint32](probe, "z")
	voxel := volume.At(x, y, z)
	lane.Later(probe, "preview", left)
	confirm, a := lane.After(probe, "confirm", left)
	b := lane.Require(confirm, right)
	c := lane.Require(confirm, voxel)
	lane.Now(confirm, "revision", revision)
	lane.Now(confirm, "object", lane.Map2(agree, lane.Map2(agree, a, b), c))
}
