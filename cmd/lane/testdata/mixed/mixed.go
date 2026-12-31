// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package mixed

import (
	"math"

	"code.hybscloud.com/lane"
)

func combine(a, b uint32) uint32      { return a*0xfffffff1 + b }
func bit(n uint32) uint32             { return 1.0 << n }
func shift(a, b uint32) uint32        { return (a << b) ^ (a >> b) ^ bit(b) }
func clear(x uint32) uint32           { return (x&^3)/3 + x%7 }
func equal(x, y uint32) bool          { return x == y }
func invert(b bool) bool              { return !b }
func occupied(word, cell uint32) bool { return (word>>cell)&1 != 0 }

func fixed(x uint32) uint32 {
	const wide = uint64(1 << 32)
	return (x<<1.0 | x>>31) ^ x<<wide ^ (x>>32 - 1)
}

func bits(x float32) uint32 { return math.Float32bits(x) }

// Both shifts discard a sign bit. WGSL must accept the runtime bitcast
// and the known word recovered from the inverse conversions.
func shiftedBits(x uint32) uint32 {
	one := uint32(1)
	return x + (bits(-1) << 1) + (bits(math.Float32frombits(0xc0000000)) << one)
}

func first(a, _ uint32) uint32       { return a }
func last(_, b uint32) uint32        { return b }
func bound(x float32) float32        { return max(-0.5, min(x, 1.5)) }
func lowBits(x, y float32) uint32    { return math.Float32bits(min(x, y)) }
func high(x, y float32) float32      { return max(x, y) }
func same(x, y float32) bool         { return x == y }
func negatedBits(x float32) uint32   { return math.Float32bits(-x) }
func negate(x float32) float32       { return math.Float32frombits(negatedBits(x)) }
func offset(x uint32) float32        { return (float32(x&255) - 1) * 0.5 }
func boundedWord(i, x uint32) uint32 { return min(max(x, i, 7), 0xfffffffe) }

func nearWrap(x uint32) bool    { return -x < 128 }
func atMax(x uint32) bool       { return x == 0xffffffff }
func viaEqual(x uint32) bool    { return equal(x, 0xffffffff) }
func nextIs(x, y uint32) bool   { return equal(x+1, y) }
func wraps(x uint32) bool       { return nextIs(x, 0) }
func match(x, n uint32) bool    { return x == n-1 }
func shifted(x, n uint32) bool  { return x+1 == n-1 }
func atEnd(x uint32) bool       { return match(x, 0) }
func one(uint32) uint32         { return 1 }
func inc(x uint32) uint32       { return x + 1 }
func twice(x uint32) uint32     { return inc(inc(x)) }
func four(x uint32) uint32      { return twice(twice(x)) }
func repeated(x uint32) bool    { return four(x) == 3 }
func flip(x uint32) uint32      { return x ^ 7 }
func flipPair(x uint32) uint32  { return flip(flip(x)) }
func maskEnd(x uint32) bool     { return x == flipPair(flipPair(0xffffffff)) }
func three(x uint32) bool       { return x == 3 }
func maximum(uint32) uint32     { return 0xffffffff }
func quotient(x uint32) uint32  { return x / 0xffffffff }
func factored(x uint32) uint32  { return x / 65535 / 65537 }
func divideA(x uint32) uint32   { return x / 65535 }
func divideB(x uint32) uint32   { return x / 65537 }
func viaDivide(x uint32) uint32 { return divideA(x) / 65537 }
func reached(x, n uint32) bool  { return x/65535 >= n }
func atLimit(x uint32) bool     { return reached(x, 65537) }
func clipped(x uint32) bool     { return min(1, ^x) == 0 }

// These comparisons still need both operands after specialization.
func limit(x uint32) uint32 {
	if x == 0 {
		return 0xffffffff
	}
	return x
}

func conditional(x uint32) bool { return x == limit(0) }
func different(x uint32) bool   { return limit(0) != x }
func atBound(x uint32) bool     { return x >= limit(0) }
func past(x uint32) bool        { return x > limit(0)-1 }
func reversed(x uint32) bool    { return limit(0) <= x }
func capped(x uint32) bool      { return min(x-limit(0), 1) < 1 }
func unmasked(x uint32) bool    { return flipPair(flipPair(x+1)) == 0 }
func appendBit(x uint32) uint32 { return x*2 + 1 }
func append2(x uint32) uint32   { return appendBit(appendBit(x)) }
func append4(x uint32) uint32   { return append2(append2(x)) }
func append8(x uint32) uint32   { return append4(append4(x)) }
func filled(x uint32) bool      { return x == append8(0xffffff) }

func flag(x uint32, ok bool) uint32 {
	if ok {
		return x
	}
	return 0
}

func Build(v lane.Event) {
	a := lane.GPUInput[uint32](v, "a")
	b := lane.GPUInput[uint32](v, "b")
	host := lane.CPUInput[uint32](v, "host")
	ok := lane.CPUInput[bool](v, "ok")
	// A shared CPU input crosses just once. The joined producer saves
	// a word if it runs on the GPU.
	m := lane.Map2(combine, a, b)
	lane.Store(v, "surface", m)
	masked := lane.OnGPU2(flag, m, ok)
	x := lane.OnGPU2(shift, masked, host)
	y := lane.OnGPU2(combine, m, host)
	lane.Later(v, "x", x)
	lane.Later(v, "y", y)
	lane.Later(v, "z", lane.OnGPU(clear, y))
	lane.Later(v, "fixed", lane.OnGPU(fixed, y))
	lane.Later(v, "same", lane.OnCPU2(equal, x, y))
	lane.Now(v, "off", lane.OnCPU(invert, ok))
	lane.Later(v, "again", lane.Map(clear, x))
	table := lane.GPUInput[[]uint32](v, "table")
	sample := lane.At(table, lane.CPUInput[uint32](v, "index"))
	lane.Later(v, "sample", sample)
	region := v.Child("region")
	word := lane.At(table, lane.CPUInput[uint32](region, "tile"))
	other := lane.At(table, lane.CPUInput[uint32](region, "other"))
	lane.Later(region, "pair", lane.Map2(combine, word, other))
	lane.Later(region, "joined", lane.OnCPU2(combine, word, y))
	lane.Later(region, "bit", lane.OnCPU2(occupied, word, host))
	press, ready := lane.After(region, "press", word)
	cell := lane.CPUInput[uint32](press, "cell")
	lane.Now(press, "hit", lane.Map2(occupied, ready, cell))

	render := v.Child("render")
	left := lane.GPUInput[uint32](render, "left")
	right := lane.GPUInput[uint32](render, "right")
	lane.Store(render, "dest", lane.Map2(combine, left, right))
	lane.Store(render, "match", lane.Map2(equal, left, right))

	convert := v.Child("convert")
	bits := lane.Map(math.Float32bits, lane.CPUInput[float32](convert, "value"))
	lane.Now(convert, "valueBits", bits)
	decoded := lane.OnGPU(math.Float32frombits, bits)
	lane.Later(convert, "shifted", lane.OnGPU(shiftedBits, lane.OnGPU(math.Float32bits, decoded)))
	lane.Later(convert, "words", lane.Each(shiftedBits, table))
	lane.Later(convert, "offset", lane.OnGPU(offset, bits))

	// Exercise the same float representation in a packed upload and
	// after a CPU operation that has to wait for a GPU readback.
	pack := v.Child("pack")
	lane.Later(pack, "word", lane.OnGPU(clear, lane.CPUInput[uint32](pack, "n")))
	lane.Later(pack, "bits", lane.OnGPU(math.Float32bits, lane.CPUInput[float32](pack, "value")))
	lane.Later(pack, "flag", lane.OnGPU(invert, lane.CPUInput[bool](pack, "ok")))
	relay := v.Child("relay")
	lane.Later(relay, "word", lane.OnGPU(clear, lane.CPUInput[uint32](relay, "n")))
	flipped := lane.OnCPU(negate, lane.GPUInput[float32](relay, "value"))
	lane.Later(relay, "bits", lane.OnGPU(negatedBits, flipped))

	// Observing both inputs moves lowBits to the CPU. The sign of the
	// selected zero must survive either placement.
	for _, name := range []string{"alone", "shared"} {
		e := v.Child(name)
		x := lane.GPUInput[float32](e, "x")
		y := lane.GPUInput[float32](e, "y")
		lane.Later(e, "low", lane.Map2(lowBits, x, y))
		lane.Later(e, "high", lane.OnGPU2(high, x, y))
		lane.Later(e, "equal", lane.OnGPU2(same, x, y))
		lane.Later(e, "negated", lane.OnGPU(negate, x))
		if name == "shared" {
			lane.Later(e, "left", x)
			lane.Later(e, "right", y)
		}
	}

	ends := v.Child("ends")
	value := lane.CPUInput[float32](ends, "value")
	lane.Now(ends, "cpu", lane.OnCPU(bound, value))
	lane.Later(ends, "gpu", lane.OnGPU(bound, value))
	for _, source := range []string{"local", "device"} {
		var data lane.Value[[]uint32]
		if source == "local" {
			data = lane.CPUInput[[]uint32](ends, source)
		} else {
			data = lane.GPUInput[[]uint32](ends, source)
		}
		values := lane.EachIndex(boundedWord, data)
		if source == "device" {
			lane.Later(ends, "sums", lane.Scan(data))
			// Give the scan its own expression so its indexed load can
			// fuse without materializing the other two endpoint requests.
			lane.Later(ends, "boundedSums", lane.Scan(lane.EachIndex(boundedWord, data)))
		}
		lane.Later(ends, source+"First", lane.Reduce(first, values))
		lane.Later(ends, source+"Last", lane.Reduce(last, values))
	}

	// An independent result in the same dispatch must preserve the flag.
	for _, name := range []string{
		"single", "paired", "viaEqual", "wraps", "atEnd", "shifted",
		"repeated", "masked", "twiceEach", "constant",
		"conditional", "different", "unmasked", "filled",
		"atBound", "past", "reversed", "capped",
		"atLimit", "clipped", "quotient", "factored", "viaDivide", "split",
	} {
		e := v.Child(name)
		x := lane.CPUInput[uint32](e, "x")
		if name != "single" {
			lane.Later(e, "near", lane.OnGPU(nearWrap, x))
		}
		switch name {
		case "viaEqual":
			lane.Later(e, "value", lane.OnGPU(viaEqual, x))
		case "wraps":
			lane.Later(e, "value", lane.OnGPU(wraps, x))
		case "atEnd":
			lane.Later(e, "value", lane.OnGPU(atEnd, x))
		case "shifted":
			lane.Later(e, "value", lane.OnGPU2(shifted, x, lane.OnGPU(one, x)))
		case "repeated":
			lane.Later(e, "value", lane.OnGPU(repeated, x))
		case "masked":
			lane.Later(e, "value", lane.OnGPU(maskEnd, x))
		case "conditional":
			lane.Later(e, "value", lane.OnGPU(conditional, x))
		case "different":
			lane.Later(e, "value", lane.OnGPU(different, x))
		case "atBound":
			lane.Later(e, "value", lane.OnGPU(atBound, x))
		case "past":
			lane.Later(e, "value", lane.OnGPU(past, x))
		case "reversed":
			lane.Later(e, "value", lane.OnGPU(reversed, x))
		case "capped":
			lane.Later(e, "value", lane.OnGPU(capped, x))
		case "unmasked":
			lane.Later(e, "value", lane.OnGPU(unmasked, x))
		case "filled":
			lane.Later(e, "value", lane.OnGPU(filled, x))
		case "twiceEach":
			y := lane.OnGPU(twice, x)
			lane.Later(e, "value", lane.OnGPU(three, lane.OnGPU(twice, y)))
		case "constant":
			lane.Later(e, "value", lane.OnGPU2(equal, x, lane.OnGPU(maximum, x)))
		case "atLimit":
			lane.Later(e, "value", lane.OnGPU(atLimit, x))
		case "clipped":
			lane.Later(e, "value", lane.OnGPU(clipped, x))
		case "quotient":
			lane.Later(e, "value", lane.OnGPU(quotient, x))
		case "factored":
			lane.Later(e, "value", lane.OnGPU(factored, x))
		case "viaDivide":
			lane.Later(e, "value", lane.OnGPU(viaDivide, x))
		case "split":
			lane.Later(e, "value", lane.OnGPU(divideB, lane.OnGPU(divideA, x)))
		default:
			lane.Later(e, "value", lane.OnGPU(atMax, x))
		}
	}
}
