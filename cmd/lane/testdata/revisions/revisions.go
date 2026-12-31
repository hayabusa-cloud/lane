// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package revisions

import (
	"math"

	"code.hybscloud.com/lane"
)

func shift(x uint32) uint32 { return x + 1 }
func flags(x uint32) uint32 { return x & 1 }
func mix(x, y float32) float32 {
	if y < 0 {
		return -y
	}
	return x*y + 0.25
}
func xbits(x uint32) uint32 {
	return math.Float32bits(math.Float32frombits(x) * 2)
}
func index(x uint32) float32 { return float32(x) }

func bucket(x float32) uint32    { return (math.Float32bits(x) & 0xff000000) * 3 }
func product(x, y uint32) uint32 { return x * y }

func Build(e lane.Event) {
	x := lane.CPUInput[[]uint32](e, "input")
	y := lane.CPUInput[[]uint32](e, "idx")
	clock := lane.CPUInput[uint32](e, "__proto__")
	origin := lane.CPUInput[float32](e, "origin")
	paused := lane.CPUInput[bool](e, "paused")
	lane.Carry("base", origin, origin)
	lane.Carry("stopped", paused, paused)
	scale := lane.CPUInput[float32](e, "scale")
	v := lane.Map2(mix, lane.Map(index, clock), scale)
	lane.Memo(v)
	lane.Now(e, "v", v)
	// A diamond with one private common operand. Distinct origins can
	// give the same arguments to product, including after a cache miss.
	word := lane.Map(bucket, origin)
	tag := lane.Map2(product, word, lane.Map(shift, word))
	lane.Memo(tag)
	lane.Now(e, "tag", tag)
	lane.Now(e, "twice", lane.Each(xbits, y))
	lane.Carry("next", x, lane.Each(shift, x))
	lane.Carry("tick", clock, lane.Map(shift, clock))
	a := lane.Scan(x)
	lane.Now(e, "a", a)
	lane.Now(e, "b", lane.Gather(x, y))
	lane.Now(e, "c", lane.ScatterMax(x, y))
	lane.Now(e, "d", lane.Compact(x, lane.Each(flags, x)))
	lane.Now(e, "e", lane.Scan(a))
	lane.Now(e, "f", lane.Len(a))
	child := e.Child("sample")
	lane.Now(child, "sum", lane.At(a, lane.CPUInput[uint32](child, "index")))
}
