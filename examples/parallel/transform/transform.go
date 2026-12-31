// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package transform declares the same word computation for CPU and GPU fields.
package transform

import "code.hybscloud.com/lane"

// Add returns the low word of the sum.
func Add(x, y uint32) uint32 { return x + y }

func square(x uint32) uint32 { return x*x + 1 }

// Apply combines a transformed field with a second field of equal length.
// Its caller decides which words to observe and where to store the result.
func Apply(x, y lane.Value[[]uint32]) lane.Value[[]uint32] {
	return lane.Zip(Add, lane.Each(square, x), y)
}
