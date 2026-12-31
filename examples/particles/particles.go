// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package particles moves a field of particles and counts new captures.
package particles

import "code.hybscloud.com/lane"

// Pack coordinates in a 1024 × 512 field. Only one word needs uploading.
func center(x, y uint32) uint32 { return min(x, 1023) | min(y, 511)<<10 }

// Bits 0–18 encode position, 19–29 identify a stream, 30 marks gold
// and 31 flashes for one step when a gold particle enters the collector.
func drift(p, cursor uint32) uint32 {
	stream := p >> 19 & 2047
	x := (p + 1 + (stream & 3)) & 1023
	// Alternate between +1 and -1 every 128 columns, wrapping at the edges.
	y := ((p >> 10) + 1 - ((x + stream) >> 6 & 2)) & 511
	dx := x - (cursor & 1023)
	dy := y - (cursor >> 10)
	next := p&0x7ff80000 | center(x, y)
	if p&(1<<30) != 0 && dx*dx+dy*dy <= 32*32 {
		return (next & 0x3fffffff) | (1 << 31)
	}
	return next
}

func hit(p uint32) uint32    { return p >> 31 }
func add(a, b uint32) uint32 { return a + b }

// Build lets the renderer use the updated field directly. Only the count returns.
func Build(step lane.Event) {
	x := lane.CPUInput[uint32](step, "x")
	y := lane.CPUInput[uint32](step, "y")
	cursor := lane.Map2(center, x, y)
	lane.Now(step, "cursor", cursor)

	field := lane.GPUInput[[]uint32](step, "field")
	next := lane.EachWith(drift, field, cursor)
	lane.Store(step, "vertices", next)
	lane.Later(step, "caught", lane.Reduce(add, lane.Each(hit, next)))
}
