// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package parameters exercises scalar bindings across field consumers.
package parameters

import (
	"math"
	"strconv"

	"code.hybscloud.com/lane"
)

func add(a, b uint32) uint32              { return a + b }
func last(_, b uint32) uint32             { return b }
func bits(a uint32, value float32) uint32 { return a ^ math.Float32bits(value) }
func invert(a uint32, flip bool) uint32 {
	if flip {
		return ^a
	}
	return a
}

func Build(v lane.Event) {
	x := lane.CPUInput[[]uint32](v, "x")
	delta := lane.CPUInput[uint32](v, "delta")
	offset := lane.EachWith[uint32](add, x, delta)
	lane.Now(v, "last", lane.Reduce(last, offset))
	sign := lane.CPUInput[float32](v, "sign")
	y := lane.EachWith(bits, offset, sign)
	sum := lane.Reduce(add, y)
	lane.Memo(sum)
	lane.Now(v, "sum", sum)
	probe := v.Child("probe")
	lane.Now(probe, "word", lane.At(y, lane.CPUInput[uint32](probe, "index")))

	draw := v.Child("draw")
	data := lane.GPUInput[[]uint32](draw, "data")
	flip := lane.CPUInput[bool](draw, "flip")
	// Each pass can fuse its own expression and share the scalar words.
	lane.Store(draw, "prefix", lane.Scan(lane.EachWith(add, data, delta)))
	lane.Store(draw, "packed", lane.Compact(lane.EachWith(invert, data, flip), data))
	values := lane.EachWith(invert, lane.EachWith(add, data, delta), flip)
	lane.Store(draw, "total", lane.Reduce(add, values))
	lane.Store(draw, "scalar", lane.OnGPU2(add, lane.GPUInput[uint32](draw, "start"), delta))

	// The scalar store uploads its own operand on entry or after a
	// readback. Only the last event also reads the field parameter.
	for _, name := range []string{"direct", "staged", "shared"} {
		event := v.Child(name)
		data := lane.GPUInput[[]uint32](event, "data")
		lane.Store(event, "adjust", lane.EachWith(add, data, delta))
		x := lane.GPUInput[uint32](event, "start")
		if name == "direct" {
			lane.Store(event, "result", lane.OnGPU2(bits, x, sign))
			continue
		}
		doubled := lane.OnCPU2(add, x, x)
		if name == "shared" {
			x = lane.OnGPU2(add, x, delta)
		}
		lane.Store(event, "result", lane.OnGPU2(add, x, doubled))
	}

	// Only the field store needs the parameter. The scalar passes either
	// write independent destinations or publish their own readback.
	for _, name := range []string{"batch", "read"} {
		event := v.Child(name)
		data := lane.GPUInput[[]uint32](event, "data")
		lane.Store(event, "adjust", lane.EachWith(add, data, delta))
		for i := range 8 {
			key := strconv.Itoa(i)
			word := lane.GPUInput[uint32](event, "x"+key)
			if name == "batch" {
				lane.Store(event, "out"+key, word)
			} else {
				lane.Later(event, "out"+key, word)
			}
		}
	}
}
