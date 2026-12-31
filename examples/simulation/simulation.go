// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package simulation advances a set of positions and packs visible IDs.
// Each attribute has its own field, so a visibility query reads no positions.
package simulation

import (
	"math"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/linear"
)

func displacement(speed uint32, dt float32) uint32 {
	return math.Float32bits(math.Float32frombits(speed) * dt)
}

func advance(x, dx uint32) uint32 {
	return math.Float32bits(math.Float32frombits(x) + math.Float32frombits(dx))
}

func position(bits uint32) float32 { return math.Float32frombits(bits) }
func last(_, n uint32) uint32      { return n }
func tick(n uint32) uint32         { return n + 1 }
func scale(x, dt float32) float32  { return x * dt }
func half(x float32) float32       { return -x / 2 }
func visible(i uint32) uint32      { return i & 1 }
func higher(x, y uint32) uint32    { return max(x, y) }

// Build keeps two versions of the positions on the device. A caller can
// retain more frames by providing additional storage slots at startup.
func Build(view lane.Event) {
	clock := lane.CPUInput[uint32](view, "tick")
	positions := lane.GPUInput[[]uint32](view, "positions")
	speeds := lane.GPUInput[[]uint32](view, "speeds")
	dt := lane.CPUInput[float32](view, "dt")
	delta := lane.EachWith(displacement, speeds, dt)
	lane.Carry("time", clock, lane.Map(tick, clock))
	lane.Carry("moved", positions, lane.Zip(advance, positions, delta))

	// The scalar path shares the field pass's upload of dt.
	v := lane.GPUInput[float32](view, "velocity")
	d := lane.Map2(scale, v, dt)
	lane.Cost(d, 6, 1)
	lane.Later(view, "distance", d)
	lane.Later(view, "corrected", lane.OnGPU(half, lane.OnCPU(half, d)))
	weight := lane.Map(half, dt)
	point := linear.Vec4{dt, weight, dt, weight}
	matrix := linear.Mat4{point, point, point, point}
	component := matrix.Apply(point)[0]
	lane.Memo(component)
	lane.Now(view, "component", component)

	ids := lane.GPUInput[[]uint32](view, "ids")
	address := lane.CPUInput[[]uint32](view, "address")
	// A sparse edit changes the lookup range before the device returns
	// the gathered IDs. Unchanged branches keep their previous maxima.
	high := lane.Reduce(higher, address)
	lane.Memo(high)
	lane.Now(view, "maxAddress", high)
	mask := lane.Each(visible, ids)
	ranks := lane.Rank(mask)
	packed := lane.Compact(ids, mask)
	// Only the last prefix is needed for the number of visible objects.
	count := lane.Reduce(last, ranks)
	lane.Later(view, "visibleCount", count)
	draw, ready := lane.After(view, "draw", count)
	lane.Now(draw, "instances", ready)
	lane.Later(draw, "selected", lane.At(packed, lane.CPUInput[uint32](draw, "index")))

	// The check page also compares every word against a serial reference.
	lane.Later(view, "ranks", ranks)
	lane.Later(view, "packed", packed)
	lane.Later(view, "lookup", lane.Gather(ids, address))
	lane.Later(view, "maxima", lane.ScatterMax(ids, address))

	// A renderer may request GPU buffers independently of the host check.
	export := view.Child("export")
	lane.Store(export, "prefix", ranks)
	lane.Store(export, "ordered", lane.Gather(ids, address))

	grid := linear.Grid{Words: ids, Width: lane.CPUInput[uint32](view, "width")}
	pick := view.Child("pick")
	lane.Later(pick, "id", grid.At(lane.CPUInput[uint32](pick, "x"), lane.CPUInput[uint32](pick, "y")))

	// Read one position from the input revision. Confirmation needs
	// only that word and its tick, even after the slot has been reused.
	probe := view.Child("probe")
	word := lane.At(positions, lane.CPUInput[uint32](probe, "index"))
	x := lane.OnCPU(position, word)
	lane.Later(probe, "preview", x)
	confirm, selected := lane.After(probe, "confirm", x)
	lane.Now(confirm, "x", selected)
	lane.Now(confirm, "tick", clock)
}
