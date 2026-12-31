// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package cpu

import "code.hybscloud.com/lane"

func mix(a, b uint32) uint32   { return a*0xfffffff1 + b }
func shift(a, b uint32) uint32 { return a<<b | a>>b }
func high(x uint32) bool       { return x > 0x7fffffff }
func outside(x uint32) bool    { return uint32(1)<<x == 0 }
func bit(n uint32) uint32      { return 1.0 << n }
func top(n uint32) uint32      { return (0x80000000 + 0i) >> n }

func fixed(x uint32) uint32 {
	const wide = uint64(1 << 32)
	return x>>1.0 | x<<31 | x>>wide | x<<32
}

func reduce(x uint32) uint32 { return (x&^3)/3 + x%7 }
func choose(x uint32, ok bool) uint32 {
	if !ok {
		return -x
	}
	return ^x
}

func Build(v lane.Event) {
	t := lane.CPUInput[[]uint32](v, "data")
	x := lane.At(t, lane.CPUInput[uint32](v, "index"))
	n := lane.CPUInput[uint32](v, "count")
	y := lane.Map2(mix, x, n)
	flag := lane.OnCPU(high, y)
	lane.Now(v, "original", n)
	lane.Now(v, "high", flag)
	lane.Now(v, "outside", lane.Map(outside, n))
	lane.Now(v, "bit", lane.Map(bit, n))
	lane.Now(v, "top", lane.Map(top, n))
	lane.Now(v, "shifted", lane.Map2(shift, y, n))
	lane.Now(v, "fixed", lane.Map(fixed, x))
	lane.Now(v, "choice", lane.Map2(choose, y, flag))
	lane.Now(v, "reduced", lane.Map(reduce, y))
	lane.Later(v, "delayed", y)
	p, ready := lane.After(v, "press", y)
	lane.Now(p, "immediate", ready)
}
