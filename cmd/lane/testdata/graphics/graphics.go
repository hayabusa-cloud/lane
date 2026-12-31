// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package graphics

import "code.hybscloud.com/lane"

func scale(x float32) float32   { return x * 2 }
func distance(i uint32) float32 { return float32(i) }
func Build(e lane.Event) {
	id := lane.Texture(e, "image")
	words := lane.GPUInput[[]uint32](e, "words")
	i := lane.CPUInput[uint32](e, "i")
	lane.Now(e, "area", lane.Len(id))
	lane.Later(e, "pixel", lane.At(id, i))
	lane.Later(e, "word", lane.At(words, i))
	lane.Carry("next", words, words)
	// A ready successor between a GPU receipt and a deferred CPU word
	// occupies no slot in the join.
	lane.Carry("selected", lane.CPUInput[uint32](e, "index"), i)
	lane.Carry("sample", lane.CPUInput[uint32](e, "last"), lane.At(words, i))
	// Both GPU banks must advance and retire at the same slot index.
	palette := lane.GPUInput[uint32](e, "palette")
	lane.Carry("paint", palette, palette)
	lane.Later(e, "distance", lane.OnGPU(distance, i))
	v := lane.OnGPU(scale, lane.CPUInput[float32](e, "scale"))
	lane.Later(e, "value", v)
	lane.Store(e, "dst", v)
}
