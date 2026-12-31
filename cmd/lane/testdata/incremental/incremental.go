// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package incremental

import "code.hybscloud.com/lane"

func merge(a, b uint32) uint32  { return a*b + a - b }
func offset(i, x uint32) uint32 { return i*7 + x }
func diff(x, y uint32) uint32   { return x - y }
func last(_, y uint32) uint32   { return y }

func Build(e lane.Event) {
	x := lane.CPUInput[[]uint32](e, "x")
	root := lane.Reduce(merge, x)
	lane.Memo(root)
	lane.Now(e, "root", root)
	lane.Later(e, "preview", root)
	child, ready := lane.After(e, "saved", root)
	lane.Now(child, "value", ready)

	change := e.Child("change")
	y := lane.CPUInput[[]uint32](change, "y")
	words := lane.Zip(diff, lane.EachIndex(offset, x), y)
	total := lane.Reduce(merge, words)
	lane.Memo(total)
	lane.Now(change, "total", total)

	copy := e.Child("copy")
	points := lane.EachIndex(offset, lane.Require(copy, x))
	r := lane.Reduce(merge, points)
	lane.Memo(r)
	lane.Now(copy, "total", r)
	lane.Now(copy, "points", points)
	delta := lane.Reduce(diff, points)
	lane.Memo(delta)
	lane.Now(copy, "delta", delta)
	tail := lane.Reduce(last, points)
	lane.Memo(tail)
	lane.Now(copy, "tail", tail)
}
