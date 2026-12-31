// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package rounds

import (
	"strconv"

	"code.hybscloud.com/lane"
)

func add(x, y uint32) uint32   { return x + y }
func odd(x uint32) bool        { return x&1 != 0 }
func flip(x bool) bool         { return !x }
func first(x, _ uint32) uint32 { return x }
func last(_, y uint32) uint32  { return y }

// Build exercises scalar carries, host selection and version capture.
func Build(v lane.Event) {
	f := lane.GPUInput[[]uint32](v, "field")
	root := lane.Reduce(add, f)
	lane.Later(v, "root", root)

	// Nine distinct storage inputs cannot fit in a single scalar pass.
	press := v.Child("press")
	x := lane.CPUInput[uint32](press, "x")
	for i := range 9 {
		x = lane.OnGPU2(add, x, lane.GPUInput[uint32](press, strconv.Itoa(i)))
	}
	lane.Later(press, "before", x)
	y := lane.At(f, lane.CPUInput[uint32](press, "index"))
	z := lane.OnGPU2(add, x, lane.OnCPU2(add, y, root))
	flag := lane.OnGPU(odd, z)
	lane.Later(press, "flag", flag)
	lane.Store(press, "target", lane.OnGPU(flip, lane.OnCPU(flip, flag)))
	lane.Later(press.Child("repeat"), "value", z)

	lane.Store(v.Child("copy"), "target", root)
	check := v.Child("check")
	r := lane.Reduce(add, lane.GPUInput[[]uint32](check, "data"))
	lane.Later(check, "odd", lane.OnGPU(odd, r))

	// The draw, its preview and the child need the same count. The field
	// snapshot settles independently.
	draw := v.Child("draw")
	ranks := lane.Rank(lane.GPUInput[[]uint32](draw, "mask"))
	count := lane.Reduce(last, ranks)
	lane.Later(draw, "ranks", ranks)
	lane.Later(draw, "count", count)
	lane.Store(draw, "args", count)
	inspect, ready := lane.After(draw, "inspect", count)
	lane.Now(inspect, "instances", ready)

	// Both endpoints borrow one private prefix, even with a whole-field
	// destination. The last word must survive a trip through the CPU.
	staged := v.Child("staged")
	prefix := lane.Scan(lane.GPUInput[[]uint32](staged, "values"))
	a := lane.Reduce(first, prefix)
	b := lane.Reduce(last, prefix)
	sum := lane.OnGPU2(add, a, b)
	lane.Store(staged, "prefix", prefix)
	lane.Later(staged, "sum", sum)
	lane.Store(staged, "dst", lane.OnGPU2(add, b, lane.OnCPU2(add, sum, sum)))

	// Both endpoints and a selected word share the same gather.
	join := v.Child("join")
	values := lane.GPUInput[[]uint32](join, "values")
	addr := lane.GPUInput[[]uint32](join, "addr")
	gather := lane.Gather(values, addr)
	peak := lane.Reduce(last, lane.ScatterMax(values, addr))
	head := lane.Reduce(first, lane.Compact(values, addr))
	lane.Later(join, "sum", lane.OnGPU2(add, peak, head))
	lane.Later(join, "sample", lane.At(gather, lane.CPUInput[uint32](join, "index")))
	tail := lane.Reduce(last, gather)
	lane.Later(join, "ends", lane.OnGPU2(add, lane.Reduce(first, gather), tail))
	lane.Store(join, "end", tail)

	// Each collective owns its maps. The gather reads at the shifted
	// address, while the scatter and compaction add the source index.
	shift := v.Child("shift")
	data := lane.GPUInput[[]uint32](shift, "data")
	offset := lane.GPUInput[[]uint32](shift, "offset")
	lane.Later(shift, "lookup", lane.Gather(data, lane.EachIndex(add, offset)))
	lane.Later(shift, "maxima", lane.ScatterMax(lane.EachIndex(add, data), lane.EachIndex(add, offset)))
	lane.Store(shift, "packed", lane.Compact(lane.EachIndex(add, data), offset))

	// Each pass can use all eight bindings for four independent pairs.
	batch := v.Child("batch")
	for i := range 8 {
		x := lane.GPUInput[uint32](batch, "in"+strconv.Itoa(i))
		lane.Store(batch, "out"+strconv.Itoa(i), lane.OnGPU2(add, x, x))
	}
}
