// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package ring carries a GPU field while an independent read is in flight.
package ring

import "code.hybscloud.com/lane"

func Build(v lane.Event) {
	stars := lane.GPUInput[[]uint32](v, "stars")
	lane.Carry("next", stars, stars)
	lane.Later(v, "preview", stars)
	lane.Now(v.Child("inspect"), "count", lane.Len(stars))
}
