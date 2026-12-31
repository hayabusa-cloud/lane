// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package linear builds vector and matrix expressions from lane scalars
// and addresses row-major grids and volumes.
// Indices and rows are Go construction data. The compiler sees only the
// scalar dependencies of the components requested by consumers.
package linear

import "code.hybscloud.com/lane"

// Vec4 holds four scalar declarations, for example a homogeneous point.
type Vec4 [4]lane.Value[float32]

// Mat4 is a row-major matrix.
type Mat4 [4]Vec4

func add(x, y float32) float32 { return x + y }
func mul(x, y float32) float32 { return x * y }

// Dot computes the sum of the component products in two pairs.
func (x Vec4) Dot(y Vec4) lane.Value[float32] {
	var products Vec4
	for i := range products {
		products[i] = lane.Map2(mul, x[i], y[i])
	}
	return lane.Map2(add, lane.Map2(add, products[0], products[1]), lane.Map2(add, products[2], products[3]))
}

// Apply computes m times the column vector x.
func (m Mat4) Apply(x Vec4) (y Vec4) {
	for i, row := range m {
		y[i] = row.Dot(x)
	}
	return y
}

// Grid is a row-major, two-dimensional view of a field of words.
type Grid struct {
	Words lane.Value[[]uint32]
	Width lane.Value[uint32]
}

func stride(y, width uint32) uint32 { return y * width }
func offset(row, x uint32) uint32   { return row + x }

// At selects one element. The coordinates must be ready, in bounds,
// and their linear index must fit uint32.
func (g Grid) At(x, y lane.Value[uint32]) lane.Value[uint32] {
	return lane.At(g.Words, lane.Map2(offset, lane.Map2(stride, y, g.Width), x))
}

// Volume views a field as consecutive row-major slices of equal dimensions.
type Volume struct {
	Words         lane.Value[[]uint32]
	Width, Height lane.Value[uint32]
}

// At selects one voxel with x varying fastest. Coordinates must be ready,
// in bounds, and the linear index must fit uint32.
func (v Volume) At(x, y, z lane.Value[uint32]) lane.Value[uint32] {
	row := lane.Map2(offset, lane.Map2(stride, z, v.Height), y)
	return Grid{v.Words, v.Width}.At(x, row)
}
