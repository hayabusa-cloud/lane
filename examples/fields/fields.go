// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package fields combines CPU corrections with a GPU field. One upload
// serves the corrected values, the reduction and both GPU destinations.
package fields

import (
	"strconv"

	"code.hybscloud.com/lane"
)

func add(x, y uint32) uint32        { return x + y }
func difference(x, y uint32) uint32 { return x - y }

// Each of the eight layers contains its own offset plus the word index.
func baseline(index, word uint32) uint32 { return word - 8*index }

func triple(x uint32) uint32 { return x * 3 }
func adjust(x uint32) uint32 {
	scaled := triple(x)
	return scaled + 1
}

// Build returns snapshots and keeps the corrected field available for
// a later CPU query. A probe only needs one word from the original GPU input.
func Build(view lane.Event) {
	base := lane.GPUInput[[]uint32](view, "base")
	left := lane.CPUInput[[]uint32](view, "left")
	right := lane.CPUInput[[]uint32](view, "right")
	delta := lane.Zip(difference, left, right)
	corrected := lane.Zip(add, base, lane.Each(adjust, delta))

	lane.Store(view, "offsets", delta)
	lane.Store(view, "target", corrected)
	lane.Now(view, "changes", delta)
	lane.Later(view, "words", corrected)
	lane.Later(view, "sum", lane.Reduce(add, corrected))

	probe := view.Child("probe")
	index := lane.CPUInput[uint32](probe, "index")
	// Both selections read the same GPU word. The correction runs on the CPU.
	lane.Later(probe, "sample", lane.At(corrected, index))
	lane.Later(probe, "original", lane.At(base, index))
	lane.Later(probe, "snapshot", corrected)

	inspect, words := lane.After(view, "inspect", corrected)
	lane.Now(inspect, "sample", lane.At(words, lane.CPUInput[uint32](inspect, "index")))

	// Nine source fields exceed the target's eight storage bindings.
	stack := view.Child("stack")
	total := base
	for i := range 8 {
		layer := lane.GPUInput[[]uint32](stack, "layer"+strconv.Itoa(i))
		total = lane.Zip(add, total, layer)
	}
	lane.Now(stack, "count", lane.Len(total))
	lane.Later(stack, "layers", total)
	normalized := lane.EachIndex(baseline, total)
	lane.Store(stack, "normalized", normalized)
	lane.Later(stack, "checksum", lane.Reduce(add, normalized))
}
