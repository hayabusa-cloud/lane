// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package lane declares versioned CPU and GPU computations for browser events.
//
// The compiler calls the application's Build function once in native Go.
// Pass [Value] handles between helpers to share a computation. Use [Now]
// for a result needed on entry, [Later] for asynchronous delivery, and
// [Require] or [After] to delay a child until its inputs are ready.
//
// The compiler chooses where to run [Map] and [Map2] and emits a JavaScript
// module with WebGPU shaders for device work. Each child observes the values
// of the specific parent occurrence on which it was opened.
package lane

import "code.hybscloud.com/lane/internal/program"

// Event declares a repeatable trigger. Build receives the root, named view.
// Each occurrence of e.Child(name) binds one specific occurrence of e.
// Names of children, inputs and results must be unique within an event.
// Use nonblank UTF-8 names without slashes, CR, LF or NUL.
type Event = program.Event

// Value identifies one scalar or field producer. Each occurrence of its event
// supplies a new version. Copying the handle preserves its identity.
type Value[T any] = program.Value[T]

// GPUInput declares a GPUBuffer. A scalar uses the first little-endian word
// of a STORAGE buffer. For bool, any nonzero word is true. A []uint32 field
// uses COPY_SRC for At or direct host results and STORAGE for compute
// passes. Keep it immutable through its last submitted use.
func GPUInput[T uint32 | bool | float32 | []uint32](e Event, name string) Value[T] {
	return program.Input[T](e, name, program.GPU)
}

// CPUInput declares a JavaScript uint32, finite float32, boolean or borrowed Uint32Array.
// Keep a field immutable through the last use by any bound occurrence.
func CPUInput[T uint32 | bool | float32 | []uint32](e Event, name string) Value[T] {
	return program.Input[T](e, name, program.CPU)
}

// Each maps f over a word field. The compiler fuses expressions
// within each pass. At needs only the selected element.
func Each(f func(uint32) uint32, x Value[[]uint32]) Value[[]uint32] {
	return program.Each(0, f, x)
}

// EachWith maps f(word, param) over x. All elements use the same scalar
// from the owning occurrence. The parameter must be ready on the CPU.
// For a pending value, pass the ready handle from After or Require.
func EachWith[T uint32 | bool | float32](f func(uint32, T) uint32, x Value[[]uint32], param Value[T]) Value[[]uint32] {
	return program.EachWith(0, f, x, param)
}

// EachIndex maps f(index, word) over x. The index counts from zero across
// the entire field, including when several workgroups evaluate it.
func EachIndex(f func(index, word uint32) uint32, x Value[[]uint32]) Value[[]uint32] {
	return program.EachIndex(0, f, x)
}

// Len returns the word count of x, ready at entry even for a GPU input.
// It uses only field sizes. The count must fit uint32 and may be zero.
// A Zip still requires equal lengths and a child still honors its gates.
func Len(x Value[[]uint32]) Value[uint32] {
	return program.Len(x)
}

// Zip combines equal-length fields element by element. A whole-field
// consumer of a mixed expression uses the GPU and shares CPU uploads.
func Zip(f func(uint32, uint32) uint32, x, y Value[[]uint32]) Value[[]uint32] {
	return program.Zip(0, f, x, y)
}

// Reduce combines adjacent pairs on the field's device, promoting the last
// element of an odd level unchanged. The field must be nonempty. The tree
// order is fixed even for a non-associative function.
func Reduce(f func(uint32, uint32) uint32, x Value[[]uint32]) Value[uint32] {
	return program.Reduce(0, f, x)
}

// At selects one word. The index must be in range and ready on the CPU.
// At evaluates [Each], [EachWith], [EachIndex] and [Zip] at that position
// on the CPU. [Zip] still requires equal field lengths.
//
// Within one event occurrence, selections with the same index handle
// share one four-byte copy per GPU source field. For a GPU collective,
// the selecting occurrence copies only the selected words and can reuse
// the same GPU result across indices.
func At(words Value[[]uint32], index Value[uint32]) Value[uint32] {
	return program.At(words, index)
}

// Require makes successful publication of x a prerequisite for child.
// The producer must belong to a strict ancestor of child. The returned
// handle is ready on entry to child. The original handle is unchanged.
//
// Helpers may add requirements independently. All must succeed, even if a
// returned handle is unused. Requiring the same value twice shares the
// projection. Await the parent's ready[name] before calling child in the
// browser. Early calls fail without reading or queuing input.
func Require[T uint32 | bool | float32 | []uint32](child Event, x Value[T]) Value[T] {
	return program.Require(child, x)
}

// After creates parent.Child(name) and applies Require to x in that child.
func After[T uint32 | bool | float32 | []uint32](parent Event, name string, x Value[T]) (Event, Value[T]) {
	return program.After(parent, name, x)
}

// Map applies a pure named function. Ready CPU inputs stay on the CPU.
// For pending inputs, placement minimizes transfers plus declared costs across the
// linked program, counting one occurrence per event.
func Map[A, B uint32 | bool | float32](f func(A) B, x Value[A]) Value[B] {
	return program.Apply(0, program.Auto, f, x)
}

// Map2 combines two values at the deeper event on one ancestor chain.
func Map2[A, B, C uint32 | bool | float32](f func(A, B) C, x Value[A], y Value[B]) Value[C] {
	return program.Apply2(0, program.Auto, f, x, y)
}

// OnCPU pins a unary kernel to the CPU. A pending operand stays deferred.
func OnCPU[A, B uint32 | bool | float32](f func(A) B, x Value[A]) Value[B] {
	return program.Apply(0, program.CPU, f, x)
}

// OnCPU2 pins a binary kernel to the CPU. It follows Map2's binding rule.
func OnCPU2[A, B, C uint32 | bool | float32](f func(A, B) C, x Value[A], y Value[B]) Value[C] {
	return program.Apply2(0, program.CPU, f, x, y)
}

// OnGPU pins a unary kernel to the GPU. A pending CPU result schedules
// another dispatch when it arrives.
func OnGPU[A, B uint32 | bool | float32](f func(A) B, x Value[A]) Value[B] {
	return program.Apply(0, program.GPU, f, x)
}

// OnGPU2 pins a binary kernel to the GPU. It follows Map2's binding rule.
func OnGPU2[A, B, C uint32 | bool | float32](f func(A, B) C, x Value[A], y Value[B]) Value[C] {
	return program.Apply2(0, program.GPU, f, x, y)
}

// Store writes a scalar or a whole nonempty field into a distinct caller-owned
// STORAGE buffer. The result promise returns that buffer. For a delayed
// submission, keep the destination until its receipt or, after cancellation,
// until the occurrence's done promise settles.
func Store[T uint32 | bool | float32 | []uint32](e Event, name string, x Value[T]) {
	program.Output(e, name, x)
}

// Now exposes a scalar or a fresh field snapshot at entry to e. Use Later
// or the handle returned by Require or After for pending inputs.
func Now[T any](e Event, name string, x Value[T]) {
	program.Use(e, name, x, true)
}

// Later requests one asynchronous result per occurrence of e.
// The producer must belong to e or one of its ancestors. Canceling one
// request leaves the shared readback and other requests intact. Each
// field result is an independent Uint32Array snapshot.
func Later[T any](e Event, name string, x Value[T]) {
	program.Use(e, name, x, false)
}

// Texture declares a single-layer, single-sampled r32uint 2D texture.
// Len counts texels in mip zero. At reads one texel in row-major order
// and requires COPY_SRC. Keep the texture alive and unchanged until the
// last probe has submitted its copy.
func Texture(e Event, name string) Value[[]uint32] {
	return program.Texture(e, name)
}

// Carry publishes next under name and binds it to input on the next
// timeline revision. Both values belong to the root. Seed the timeline
// by input name. An advance commits all successors together or leaves
// the revision unchanged.
//
// A CPU input receives a CPU result. For a GPU input, Carry declares a
// [Store] into a separate buffer supplied by the caller. A GPU field must
// fill the next buffer exactly. In the emitted module, retain(revision)
// keeps the current buffers available until the caller releases them.
// Use whenReady() to wait for room to advance.
func Carry[T uint32 | bool | float32 | []uint32](name string, input, next Value[T]) {
	program.Carry(name, input, next)
}

// Cost assigns CPU and GPU execution prices to a scalar kernel in units
// of one transferred word. Zero is the default on each device. Prices
// affect placement only where the computation has a choice.
func Cost[T any](x Value[T], cpu, gpu uint16) {
	program.Price(x, cpu, gpu)
}

// Memo reuses a ready scalar kernel's last result on equal arguments.
// For a ready Reduce, it compares field words and updates only affected
// branches of the ordered tree. This retains linear storage across calls.
// Each create call owns an independent cache.
func Memo[T any](x Value[T]) {
	program.Memo(x)
}

// Scan computes inclusive prefix sums modulo 2^32.
func Scan(x Value[[]uint32]) Value[[]uint32] {
	return program.Bulk("Scan", x, x)
}

// Rank counts nonzero words in each inclusive prefix of mask. Device
// compactions in the same event share these positions for the same mask.
// The last word is the number of selected elements.
func Rank(mask Value[[]uint32]) Value[[]uint32] {
	return program.Bulk("Rank", mask, mask)
}

// Gather reads x at each address. Out-of-range positions read zero.
// Both operands must have the same length.
func Gather(x, address Value[[]uint32]) Value[[]uint32] {
	return program.Bulk("Gather", x, address)
}

// ScatterMax writes x at the corresponding address. Collisions keep the
// largest word. Unwritten positions are zero. Out-of-range writes are
// discarded. Both operands must have the same length.
func ScatterMax(x, address Value[[]uint32]) Value[[]uint32] {
	return program.Bulk("ScatterMax", x, address)
}

// Compact packs words selected by a nonzero mask in their original order,
// padding with zero to the common length of x and mask.
func Compact(x, mask Value[[]uint32]) Value[[]uint32] {
	return program.Bulk("Compact", x, mask)
}
