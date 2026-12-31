// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package parallel compares an ordered reduction on the CPU and GPU.
// The final scalar makes two trips back through the CPU.
package parallel

import (
	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/parallel/transform"
)

func sub(x, y uint32) uint32 { return x - y }
func inc(x uint32) uint32    { return transform.Add(x, 1) }

// Build leaves the mapped field on the GPU. The probe reads only two words.
func Build(view lane.Event) {
	a := lane.GPUInput[[]uint32](view, "a")
	b := lane.GPUInput[[]uint32](view, "b")
	mapped := transform.Apply(a, b)
	lane.Store(view, "mapped", mapped)
	root := lane.Reduce(sub, mapped)
	lane.Later(view, "root", root)

	c := lane.CPUInput[[]uint32](view, "c")
	lane.Now(view, "reference", lane.Reduce(sub, transform.Apply(c, c)))

	sum := lane.OnGPU2(transform.Add, root, lane.OnCPU(inc, root))
	final := lane.OnGPU2(transform.Add, sum, lane.OnCPU(inc, sum))
	lane.Store(view, "target", final)
	lane.Later(view, "final", final)

	probe := view.Child("probe")
	lane.Later(probe, "sample", lane.At(mapped, lane.CPUInput[uint32](probe, "index")))
	commit, answer := lane.After(view, "commit", final)
	lane.Now(commit, "answer", answer)
}
