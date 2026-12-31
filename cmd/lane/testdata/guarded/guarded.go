// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package guarded

import (
	"strconv"

	"code.hybscloud.com/lane"
)

func add(x, y uint32) uint32 { return x + y }

// The scalar store spans three passes. The field store is independent.
func Build(view lane.Event) {
	lane.Store(view, "independent", lane.GPUInput[[]uint32](view, "source"))
	x := lane.CPUInput[uint32](view, "bias")
	for i := range 15 {
		x = lane.OnGPU2(add, x, lane.GPUInput[uint32](view, strconv.Itoa(i)))
		if i == 6 {
			lane.Later(view, "middle", x)
		}
	}
	lane.Store(view, "dest", x)

	// The last pass here reads its own input directly. Only the first
	// pass needs scratch storage for its seven host results.
	child := view.Child("split")
	for i := range 7 {
		name := strconv.Itoa(i)
		lane.Later(child, "result"+name, lane.GPUInput[uint32](child, name))
	}
	lane.Store(child, "dest", lane.GPUInput[uint32](child, "data"))

	// Both paths return a mapped word and two receipts. The CPU sum
	// forces an additional pass in the second child.
	for _, name := range []string{"direct", "staged"} {
		e := view.Child(name)
		x := lane.GPUInput[uint32](e, "data")
		lane.Later(e, "value", x)
		lane.Store(e, "left", x)
		lane.Store(e, "right", x)
		if name == "staged" {
			lane.Store(e, "sum", lane.OnCPU2(add, x, x))
		}
	}

	// The CPU reaction observes the scalar batch immediately. Its own
	// answer and the field have no consumers until a later event.
	probe := view.Child("probe")
	word := lane.GPUInput[uint32](probe, "word")
	field := lane.GPUInput[[]uint32](probe, "field")
	sum := lane.OnCPU2(add, word, word)
	inspect := probe.Child("inspect")
	lane.Later(inspect, "sum", sum)
	lane.Later(inspect, "words", field)
}
