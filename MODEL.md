# Computing model

[Examples](README.md#run-the-examples) · [Operations](#operations) · [Event lifetime](#opening-and-closing-events) · [Readiness](#when-an-answer-becomes-usable) · [Fields](#whole-fields-and-single-elements) · [Plan traces](#reading-a-plan) · [Placement](#what-placement-minimizes) · [Go packages](#composing-go-packages) · [Compiler source](#compiler-source) · [Browser checks](#browser-checks)

## From a declaration to a browser event

In Go, each consumer declares **which value it needs** and **when it needs it**. The compiler considers all consumers together when it decides **where to compute the value** and which transfers they can share.

In the [dashboard’s default mode](examples/dashboard/dashboard.go), an alert and a click handler both read the flag `high`. A click can start while the GPU is still computing the flag. If the chart changes before the answer arrives, the click still receives the flag for the view the user saw.

| Stage | What happens |
|---|---|
| Declare in Go | The compiler runs package initialization and `Build`. Helpers pass event and value handles to connect producers to consumers. Compile only trusted packages. |
| Plan the work | The compiler checks [event bindings](#a-value-has-an-owner) and [readiness](#when-an-answer-becomes-usable), then plans [placement and transfers](#what-placement-minimizes) for all results and child requirements. |
| Bind in the browser | The generated ES module exports `create`. Initialize it with `const open = await create(device)` for WebGPU or `const open = await create()` for a CPU-only module. |
| Run an event | Each call to `open` supplies live inputs for a new view. JavaScript runs CPU work and submits WebGPU commands. The browser needs no Go runtime. |

In **Alert only** mode the dashboard reads back four bytes per view. One view with ten clicks transfers four bytes. Two views with no clicks transfer eight. Use [`lane explain`](#reading-a-plan) to see which event initiates each transfer. [Displaying the two peaks](README.md#how-consumers-determine-placement) changes the plan.

## A value has an owner

`Build` describes a tree of repeatable events and a directed acyclic graph of values. A Go handle identifies a declaration in that graph. Calling `open` or `child` creates one *occurrence* of an event in the browser. Together, **a declaration and an occurrence of its owning event** identify a live value.

Passing a handle to two helpers shares one declaration. Calling `Map` twice creates separate declarations, even with the same function and operand. In the [two-view example](README.md#use-lane-in-a-go-module), `view7` and `view8` each supply a version of `high`. The call `view7.child("press")` selects the version for view 7, regardless of which result the application awaits first.

An event can use its own values and those of its ancestors. A unary kernel belongs to its operand’s event. If both operands of a binary kernel belong to the same event, that event owns the result. Otherwise, one event must be an ancestor of the other, and the deeper event owns the result. Siblings cannot be combined because neither identifies a particular occurrence of the other.

### Operations

| Operation | Browser contract |
|---|---|
| `CPUInput` | An integer in the uint32 range, a finite float32 number, a Boolean or a borrowed `Uint32Array` that stays immutable through its last use. |
| `GPUInput` | An unmapped buffer on the bound device. Scalars use the first four bytes of a `STORAGE` buffer. Use word-aligned fields with `COPY_SRC` for selection or direct readback and `STORAGE` for compute passes. A field used both ways needs both flags. |
| `Texture` | A single-layer, single-sampled `r32uint` 2D texture. `Len` counts texels in mip zero. `At` reads one texel in row-major order and requires `COPY_SRC`. |
| `Carry` | Publish a successor of a root input for the [next timeline revision](INTEGRATION.md#a-frame-is-a-version). |
| `Cost`, `Memo` | Price a scalar kernel for placement, cache a ready scalar kernel or [update a CPU reduction](INTEGRATION.md#updating-a-reduction-across-frames) across occurrences. |
| `Scan`, `Rank`, `Gather`, `ScatterMax`, `Compact` | Apply a [collective operation](INTEGRATION.md#fields-and-numerical-kernels) to one or two equal-length fields. |
| `Map`, `Map2` | Apply a pure function. Ready CPU inputs stay on the CPU. The compiler places operations with pending inputs on either device. |
| `OnCPU`, `OnCPU2`, `OnGPU`, `OnGPU2` | Require that location. A GPU kernel can consume a deferred CPU result in another pass. |
| `Each`, `EachWith`, `EachIndex`, `Zip` | Transform words alone, with a [shared scalar](#one-scalar-for-a-field), with their indices or with words from an equal-length field. A full mixed expression runs on the GPU. |
| `Len` | Read the field's word count on the CPU at entry. The count may be zero and must fit in a `uint32`. |
| `Reduce` | Combine adjacent pairs of a nonempty field into one scalar on the same device. Promote an unpaired tail unchanged. |
| `At` | Select a word with an in-range index that is ready on the CPU. Within one occurrence, selections with the same GPU source field and index handles share one [four-byte copy](https://www.w3.org/TR/webgpu/#buffer-copy-commands). |
| `Now` | Read a scalar or a CPU field snapshot from `results[name]` at entry. The compiler rejects any possibly pending path. |
| `Later` | Receive an independently cancelable promise in `results[name]`, including for a ready value. A field result is a fresh `Uint32Array`. |
| `Require` | Require a scalar or field from a strict ancestor before a child can start. The returned handle is ready in that child. |
| `After` | Create a child, add one requirement and return both the child and the ready handle. |
| `Store` | Pass a distinct unmapped `STORAGE` buffer in `inputs[name]` with room for one scalar or a whole nonempty field from either device. The promise returns that buffer. |

Buffer words are little-endian. A Boolean in a GPU buffer uses zero for false and any nonzero word for true. Outputs encode false as 0 and true as 1.

### Opening and closing events

Reuse the function returned by `create`. By default, each call requests WebGPU pipelines in batches of up to 32. Requests within a batch start together. The next batch starts after every pipeline in the current batch passes validation. If a request fails, `create` rejects and skips the remaining batches. Requests already in flight may still finish.

If a target loses the device during concurrent pipeline creation, try `go run ./cmd/lane build -serial-pipelines ./examples/parallel`. This uses the synchronous WebGPU constructor and waits for each pipeline's error scopes before starting the next. The first rejection stops setup. A synchronous call can block the browser thread during initialization. Both modes emit the same shaders, event handlers and dispatch order. A device lost after startup still requires a fresh device and a new call to `create`.

To cancel startup, pass an optional `AbortSignal` to `create(device, signal)`. It checks the signal on entry and after each successful batch or serial pipeline. If aborted, it rejects with the signal's reason. Work already in flight can finish or fail first. Cancellation leaves the device, other calls to `create` and previously returned functions usable.

The [dashboard console example](README.md#web-page--share-a-result-with-later) uses the following calls. The application supplies `left` and `right` as separate GPU buffers.

| Browser call | Effect on this view |
|---|---|
| `const view = open({ left, right })` | Start one view and its readback. A later call to `open` starts an independent view. |
| `const press = view.child("press")` | Start one click on this view. Its `inspect` promise shares the view’s flag with `alert`. |
| `view.cancel("alert")` | If delivery is pending, reject just that promise with `AbortError` and return `true`. Otherwise return `false`. |
| `view.close()` | Prevent new children of this view. Existing children, pending results and submitted work continue. |
| `await press.results.inspect` | Read this view’s flag, even after the view closes or another view finishes. |

For a child with [requirements](#combining-requirements), wait for `parent.ready[name]` before calling `parent.child(name, inputs)`. Readiness allows the call. The application still decides whether and when to make it.

The handler checks admission before reading the child's inputs. It reads each required input and store destination once, before issuing any GPU work for that occurrence. If a getter throws, the call fails without starting an upload, a dispatch or a readback. A [store receipt](#store-receipts-and-buffer-reuse) can still reject after submission.

## When an answer becomes usable

**Placement** tells you where an operation runs. **Readiness** tells you whether its result is available when the handler starts. An `OnCPU` kernel that depends on a GPU result must still wait for a readback.

| What the handler needs | Declare in Go | Read in the browser |
|---|---|---|
| A decision on entry | `Now` with a ready value | Read `step.results.cursor` as soon as the step opens. |
| A result that can arrive after entry | `Later` | Open the press immediately, then await `press.results.inspect`. |
| An ancestor’s pending value on entry | `After` for a new child or `Require` for an existing child, then `Now` with the returned handle | Await `probe.ready.confirm`, open the child and read `confirm.results.id`. |

In [Drift](examples/particles/particles.go), each step has two deadlines. Both coordinates are ready on the CPU, so the [game](examples/particles/game.mjs) can read `step.results.cursor` immediately. `EachWith` uses that packed cursor to move and test 8,192 particles on the GPU. Scoring depends on the outcome of those tests.

The compiler emits two field passes. Both evaluate `drift` with the same input field and cursor. One writes the [renderer’s vertex buffer](examples/particles/field.mjs). The other extracts the capture bit from each updated position for a reduction. Only the four-byte cursor goes to the GPU and only the four-byte count comes back. The game submits the draw as soon as the store succeeds. After submitting the draw and receiving the count, it can swap the buffers or restart. [Try a step with two particles](README.md#2d-game--move-now-and-score-later).

In the [picking example](examples/picking/picking.go), the renderer supplies an object ID for each pixel of a 512 × 384 view. The [application](examples/picking/index.html) clamps each coordinate before computing `y*512 + x`. This matters because `At` checks the linear index against the field length. The invalid coordinate `(512, 0)` would otherwise select the same word as `(0, 1)`.

The preview can start before the ID arrives. Confirmation needs the same ID on entry.

```go
lane.Later(probe, "preview", id)
confirm, ready := lane.After(probe, "confirm", id)
lane.Now(confirm, "id", ready)
```

`After` returns the child and a handle to the same ID with a readiness guarantee in that child. Passing the original `id` to `Now` [fails at compile time](#diagnosing-a-rejected-now). If you already have a child declared with `confirm := probe.Child("confirm")`, obtain the same guarantee with `ready := lane.Require(confirm, id)`.

In the browser, supply the renderer’s `device` and `ids` texture. Wait for `probe.ready.confirm` before opening the child, even if the preview has been canceled.

```js
import { create } from "./picking.mjs";

const open = await create(device);
const view = open({ ids });
const probe = view.child("probe", { x: 256, y: 163 });
probe.cancel("preview");
view.close();
await probe.ready.confirm;
const id = probe.child("confirm").results.id;
```

The preview and confirmation share one four-byte copy. Canceling the pending preview rejects its promise with `AbortError`. Closing the view prevents new probes. The existing probe can still confirm the same ID repeatedly until `probe.close()`. Calling `child("confirm")` too early throws before it reads any inputs or queues a request. If the transfer fails, `probe.ready.confirm` rejects.

### When the index is pending

`At` needs the index on the CPU to compute the byte offset, even if `Later` will deliver the selected word. If the view produces a pending index, use `After` to start a lookup once that index is ready.

```go
lookup, readyIndex := lane.After(view, "lookup", index)
lane.Later(lookup, "id", lane.At(ids, readyIndex))
```

In the browser, await `view.ready.lookup` before opening `lookup`. If the child already exists, use `lane.Require(lookup, index)` for an ancestor's index. If a requirement on this path already supplies that index, pass its returned handle to `At`.

### Borrowed fields and word copies

The caller owns input and destination buffers. The [plan](#reading-a-plan) lists the events that can read the original words of each field. Keep those words unchanged until every CPU read has finished or every GPU read has been submitted on the same queue. First make sure no new reader can open. An existing child can still open its own children after the parent closes.

For example, the [renderer](examples/picking/scene.mjs) keeps the ID attachment alive until the last probe submits its one-texel copy. Only four bytes cross to the host per probe. The [simulation](INTEGRATION.md#confirm-a-position-after-slot-reuse) reuses a position buffer while a confirmation still needs the selected value.

When a child needs the words of a required CPU field, the owner keeps a private snapshot. Other descendants can read that snapshot too. A child that uses only `Len` needs just the original count. A writable local result alone gives no guarantee about later reads of the input. Follow the plan for the full set of readers and account separately for aliases outside the program.

To read a single word from a GPU buffer, `lane` copies four bytes from byte offset `4 * index` into a staging buffer. A reduction can use the same path to read its root at index zero.

Several copies can share a submission with a compute dispatch. The mapped range holds scalar shader outputs first, then selected words. A [store receipt](#store-receipts-and-buffer-reuse) returns the destination buffer and takes no space in that range.

In the [frame example](cmd/lane/testdata/frame/frame.go), `point` and `copy` share a submission. Its four-byte map holds only the word selected by `point`. Both results depend on the same map and device error checks, so a failed readback also rejects the `copy` receipt.

### Diagnosing a rejected `Now`

A rejected `Now` names the result, its owning event and one dependency that can delay it. The compiler checks readiness before choosing transfers. A CPU kernel can inherit a wait from either operand, even when the other operand is ready.

For a word selected from a collective, the error identifies both the selection and the field. For example, `selected in view/probe from Scan v1 in view` means the probe chose the index and its parent declared the scan. Look up `v1` in the [plan](#reading-a-plan) after switching the result to `Later`.

| When `Now` rejects a value | How to use it on entry |
|---|---|
| The event produces the value itself. | Create a child with `After` and use its ready handle in the child. |
| An ancestor produces the value. | Call `Require` on the consuming event and use the returned handle. |
| An event on this path already requires the value. | Reuse the ready handle from that requirement. A sibling's handle belongs to a different path. |

If the handler can start before the value arrives, use `Later` in the original event.

### Combining requirements

The [two-point selection](cmd/lane/testdata/requirements/requirements.go) captures the start in a view and the end in a probe on that view. Confirmation needs both endpoints and a snapshot of the view’s labels. Each helper can add its own requirement to the same child, in any order during `Build`. The two endpoint declarations expand to the following calls.

```go
confirm := probe.Child("confirm")
lane.Now(confirm, "start", lane.Require(confirm, start))
lane.Now(confirm, "end", lane.Require(confirm, end))
```

Each required value must come from the child’s parent or a more distant ancestor. A value produced in the child would require starting the child first. A sibling has no unique occurrence on this path. Requiring the same handle twice in one child returns the same ready handle. A requirement stays in force even if the helper discards the handle.

The browser exposes one readiness promise, `probe.ready.confirm`, for all three requirements. The compiler groups values by the operation that publishes them. The promise resolves when every group succeeds. The first failure rejects it even if another group is still pending. If all required values are ready when the parent opens, the child can start synchronously. Closing the parent still prevents new children.

Run `go run ./cmd/lane explain ./cmd/lane/testdata/requirements repeat`. The Boolean result `repeat` reads only the child’s `repeatKey` input. Its trace still lists the labels and both endpoints as `ready before admission`. Admission is the point at which the child may start, so the same prerequisites apply to every result in that child.

### Store receipts and buffer reuse

The compiler can bind the destination directly to the final pass of a [collective](INTEGRATION.md#keep-the-draw-on-the-gpu). This requires a single store of the result in that occurrence and a writer that defines every word in the logical extent. A shared result stays in private storage. `ScatterMax` also uses private storage because its atomic updates need an initially zero field. A reduction can write the first word directly when its root and store are the entire scalar submission. An additional scalar observer can require a separate submission or map.

Queue producers before their consumers on the same device. Give each `Store` a destination distinct from every input, borrowed field and other destination still in use. Pass it by the store’s name when opening the event.

- **Submission.** For a field or a scalar with all device inputs available on entry, the handler submits the write before returning. If a required CPU value is pending, the handler keeps the destination and submits only after the prerequisites succeed.
- **Receipt.** Await `occurrence.results[name]` to get the buffer back. A rejection can follow an issued write. A later pass can consume an earlier pass’s output on the queue before validation or a shared map reports a failure.
- **Cancellation.** Canceling delivery or closing the event leaves the work intact. If you cancel a delayed store’s receipt, await `occurrence.done` before reusing the destination.

Events with staged submissions and [timeline roots](INTEGRATION.md#a-frame-is-a-version) with GPU work expose `done`. It fulfills after local jobs settle and private storage is released, even if the only result was canceled or a job failed. Check the store receipt for the outcome. Child events can still be active, and `done` provides no GPU completion fence.

An engine can [retain a single revision](INTEGRATION.md#retain-a-single-revision) for a later draw. Each held frame protects its input and output slots. Each retained revision protects just its own slot. A GPU destination is available when the same index is free in every ring. [`whenReady()`](INTEGRATION.md#wait-for-room-to-advance) reports the current revision once the writer is idle and has room to advance. It reserves no slot.

If an upload or earlier pass fails before supplying its data, `lane` skips the dependent passes. Independent passes can still run. Device loss rejects pending device work. Call `create` with the replacement device.

## Whole fields and single elements

Use a whole field when every element contributes to the result. Use `At` for a single position. Both can start from the same expression.

```go
func squarePlusOne(x uint32) uint32 { return x*x + 1 }
func add(x, y uint32) uint32 { return x + y }
func sub(x, y uint32) uint32 { return x - y }

func Build(view lane.Event) {
	a := lane.GPUInput[[]uint32](view, "a")
	b := lane.GPUInput[[]uint32](view, "b")
	mapped := lane.Zip(add, lane.Each(squarePlusOne, a), b)
	lane.Store(view, "mapped", mapped)
	lane.Later(view, "root", lane.Reduce(sub, mapped))
}
```

The store and reduction both use `mapped`. When the inputs fit in a single pass, each consumer evaluates `mapped` in its own first pass. Within a pass, repeated uses of the same handle share one local per element. Across the two passes, the GPU evaluates the expression twice and avoids a temporary field. The stored array stays on the GPU. Only the reduction root crosses to the CPU, in one four-byte copy.

### Selecting one word

If the view needs only one element of `mapped`, replace the store and reduction with these declarations.

```go
index := lane.CPUInput[uint32](view, "index")
lane.Later(view, "sample", lane.At(mapped, index))
```

For `a = [2, 3]`, `b = [10, 20]` and `index = 1`, the GPU copies just `3` and `20`. The CPU computes `3*3 + 1 + 20` and returns `30`. Other selections in the same occurrence can [share these copies](#sharing-a-selected-word) by using the same index handle.

The index must be in range and [ready on the CPU](#when-the-index-is-pending). Even for one element, the handler checks that the inputs to each `Zip` have equal lengths before submitting GPU work. A parent’s check also covers its children while the inputs remain immutable.

For CPU inputs `x` and `i`, consider `lane.At(lane.Scan(x), i)`. The scan has the same length as `x`, so the handler can reject an out-of-range index before allocating the result array or computing any sums. The same holds if a scalar kernel converts a one-based input to a zero-based index.

If the index depends on a field element or a reduction, the handler runs the CPU operations through that read before checking the bound. This keeps each read ahead of any operation that [reuses its array](#reusing-a-cpu-array).

### Reducing a field

On the CPU, a reduction alone computes each word as it goes. If the same event also needs a snapshot of that field, the first reduction saves each word before combining it. Further reductions of the same handle in that event read the snapshot. Each reduction preserves pair order, and field recipients can modify their copies independently.

If the reducer returns its first argument, every pair keeps its left word. The first word survives the entire tree, including odd tails. Returning the second argument keeps the last word. For either case, the compiler evaluates just that endpoint of a fused expression.

The compiler follows immutable bindings and named helpers when it checks the return value. For example, these two reducers read opposite ends of a nonempty field.

```go
func first(a, b uint32) uint32 { return a }

func last(a, b uint32) uint32 {
	end := b
	return first(end, a)
}
```

Both arguments must satisfy the [kernel rules](#kernel-rules), even when the helper ignores one. Equal-length checks and independently requested snapshots still apply. If the compiler cannot identify a single endpoint, it keeps the ordered tree.

The compiler recognizes operations that leave a `uint32` unchanged. For example, `(a & math.MaxUint32) + 0` selects the first word and `max(0, b, b)` selects the last. If `z` is a parameter or an immutable local, `z - z`, `z ^ z` and `z % 1` each give zero. A reducer that returns `a | (z - z)` therefore reads just the first word.

Complementary masks can also preserve an endpoint. For example, with `mask := a ^ b`, the expression `(a & mask) | (a &^ mask)` restores every bit of `a`. The two parts have no set bits in common, so combining them with `^` or `+` gives the same result. The reducer reads only the first word, even though the mask depends on both arguments.

These simplifications apply only to unsigned words. Adding zero to a floating-point value can change the sign of zero.

A pair of [bit conversions](https://go.dev/src/math/unsafe.go) can also preserve an endpoint. For example, `math.Float32bits(math.Float32frombits(b))` returns the original word. The compiler reads only the last word, even when a helper applies either conversion directly to a parameter.

Converting the number itself has a different effect. In `math.Float32bits(float32(b))`, the inner conversion rounds the value of `b` to binary32. For `b = 1`, the result is `0x3f800000`, the bit pattern for `1.0`.

Suppose a CPU event declares `mapped := lane.Each(step, x)`, then requests `lane.Scan(mapped)` and `lane.Reduce(last, mapped)`. The scan computes each mapped word as it goes. The reduction evaluates `step` once more at the last index. This avoids allocating a temporary array the size of `x`. If the event also publishes `mapped`, the scan saves those words and the reduction reads the last one from that snapshot. The [plan](#reading-a-plan) identifies the selected endpoint in either case.

When only the host needs an endpoint of a GPU collective, the compiler copies four bytes from the private result. A scalar shader can read both endpoints through one read-only binding to that result. The binding spans the logical field, even if a [store](#store-receipts-and-buffer-reuse) also writes the field into a larger destination.

For example, a shader can add the first and last ranks, return the sum to the CPU and store the last rank on the GPU. The scalar pass uses three bindings for the rank field, the output words and the store destination. Both ranks come from one field. Calls to `Rank` with the same mask handle in the same event share that field. Two calls to `Scan` on the same input declare separate fields.

A [draw count](INTEGRATION.md#keep-the-draw-on-the-gpu) stored on its own takes one invocation after the rank pass. Projecting an external GPU field uses a shader so the field requires only `STORAGE` for the reduction.

### Ordered reductions

`Reduce` combines adjacent pairs from left to right. An unpaired word advances to the next level unchanged. For five words `a, b, c, d, e`, subtraction gives `((a-b)-(c-d))-e` with uint32 wraparound. The order is the same on both devices, even when the function is nonassociative.

Run `go run ./cmd/lane explain ./examples/parallel reference` to trace the CPU reduction. The handler reads the field once and keeps one partial result for each set bit in the number of words processed. After five words, it holds the result for the first four and the fifth word. It combines these two results to finish the tree.

For ordinary CPU reductions, `create` allocates one 53-word scratch array, one slot per bit of a JavaScript safe integer. Each reduction runs synchronously and starts its count at zero, so it never reads a slot left over from an earlier reduction. The result is a scalar, so later reductions can reuse every slot. A program with only endpoint reads or memoized reductions needs no such array.

With [`Memo` on a ready reduction](INTEGRATION.md#updating-a-reduction-across-frames), each declaration keeps its own tree within a `create` call. Declarations that use the same reducer share the update code. The handler checks the input domain on every occurrence. It builds a fresh tree directly on first use or when the length changes. First and last projections bypass the tree.

To update an existing tree, the handler compares words at the same positions. At each level, one 32-bit mask marks the affected pairs in a group of up to 64 words. The handler scans masks from the first affected group through the last, including any gaps. It recomputes only marked pairs and carries a changed odd tail forward. An unchanged parent stops propagation along that path. A single edit requires at most one mask per level after the input scan.

On the GPU, each workgroup combines up to 64 adjacent words in six levels with [workgroup barriers](https://www.w3.org/TR/WGSL/#sync-builtin-functions). Each following [compute pass](https://www.w3.org/TR/webgpu/#compute-passes) reads the preceding roots. Only valid pairs invoke the function.

The GPU alternates between at most two private buffers for each reduction. A pass binds only the prefix it needs. For example, 262,145 words produce 4,097 roots, then 65, then two, then one. The last two passes reuse the first two allocations. When the final pass writes a caller's destination directly, only the first word changes.

The [parallel example](examples/parallel/verify.html) checks each device against an independent calculation. The final runs use identical inputs on both devices and compare the roots directly, starting at 4,097 words and ending at one.

### One scalar for a field

Use `EachWith(f, x, a)` when every element needs the same parameter. The [simulation](INTEGRATION.md#a-frame-is-a-version) uses a time step that can change on every frame.

```go
func displacement(speed uint32, dt float32) uint32 {
	return math.Float32bits(math.Float32frombits(speed) * dt)
}
```

The kernel takes a word and a `uint32`, `bool` or `float32` parameter and returns a word. The field and scalar must belong to the same event or one ancestor chain. The deeper event owns the result and needs the scalar on entry.

If that event produces a pending scalar, use `After` and call `EachWith` in the new child. If an ancestor produces it, call `Require` on the consuming event. In either case, pass the returned ready handle to `EachWith`. Reuse an existing ready handle when one is already in scope.

- `Len(EachWith(f, x, a))` needs only the extent of `x`. The parameter supplies no length and this use alone reads no scalar payload.
- `At(EachWith(f, x, a), i)` applies `f` on the CPU to the selected word and the bound scalar. It shares the indexed read with `At(x, i)`.
- A GPU pass reads all its parameters through one storage binding. A parameter occupies one word per consuming occurrence, shared across field passes and scalar dispatches. If the CPU computes the field before upload, its parameter needs no separate transfer for that use.

### Positions and length

Use `EachIndex` when the kernel needs the word's position. In the [layer example](examples/fields/fields.go), each of eight layers contributes an offset plus the current index. The kernel removes the index contribution from their sum.

```go
func baseline(index, word uint32) uint32 { return word - 8*index }
```

For a field `total` and a ready index `i`, selecting `At(EachIndex(baseline, total), i)` gives the same word as applying `baseline` to `i` and `At(total, i)`. The position starts at zero and spans the entire field. It stays the same across workgroups and split passes. No array of indices is needed.

`Len(total)` returns the number of words, including zero for an empty field. The handler checks that the distinct inputs to the expression have equal lengths and that the count fits in a `uint32`. It divides a GPU buffer’s byte size by four or multiplies a texture’s width by its height. Both counts are ready for `Now` without a readback.

When a child needs only the length of an ancestor’s field, the owner saves the count. For example, a child can check a local mask against that count without retaining the original texture. If the child requires a published field, it still waits for admission.

A field used only for its size needs no additional usage flag. If a child also reads a texel with `At`, create the texture with `COPY_SRC` even when the parent only asks for its size.

Run `go run ./cmd/lane explain ./examples/fields count` to trace the count for the base field and eight layers. The first line shows the full `Zip` expression. The plan computes one CPU count and checks it against the other eight lengths. Only the consumers that need the words cause the element kernels to run.

## Combining CPU and GPU fields

In [the mixed field example](examples/fields/fields.go), the CPU supplies two correction arrays. The GPU supplies the initial values. The caller keeps those inputs immutable through their last use.

A CPU field can be a `Uint32Array` from another window or frame. The handler reads the [view’s word count](https://tc39.es/ecma262/multipage/indexed-collections.html#sec-get-%25typedarray%25.prototype.length) once when it accepts the input. For example, `data.subarray(1, 3)` on a four-word array contributes two words. Its first word has index zero, and uploading that view transfers eight bytes. Custom `length` or `byteLength` properties leave these bounds unchanged.

```go
delta := lane.Zip(difference, left, right)
corrected := lane.Zip(add, base, lane.Each(adjust, delta))
lane.Store(view, "offsets", delta)
lane.Store(view, "target", corrected)
lane.Now(view, "changes", delta)
lane.Later(view, "words", corrected)
lane.Later(view, "sum", lane.Reduce(add, corrected))
```

For `N` words, opening one `view` transfers `8N + 4` bytes across the CPU–GPU boundary.

| Direction | Payload | Consumers |
|---|---|---|
| CPU → GPU | `4N` bytes for `delta` | Both `offsets` and the computation of `corrected` use this upload. |
| GPU → CPU | `4N` bytes for `corrected` | `words` and later requests for the whole field share the private snapshot. |
| GPU → CPU | 4 bytes for the reduction root | `sum` receives one scalar. |

The GPU computes `corrected` once. The store, readback and reduction consume it before the private buffer is released. The handler fills the [initial mapping](https://www.w3.org/TR/webgpu/#dom-gpubufferdescriptor-mappedatcreation) before submission. Readback uses a separate staging buffer and copies the words before [unmapping](https://www.w3.org/TR/webgpu/#dom-gpubuffer-unmap).

### Field snapshots

The event that **owns** a field checks its extent when a host result or child requirement requests the whole field. A pending field starts one readback there, even when only a future child will observe it. A raw GPU input needs `COPY_SRC` for this operation. A computed GPU field reads its inputs through `STORAGE`.

Suppose `pair := lane.Zip(add, x, y)` belongs to `view`. If its only use is `lane.Store(child, "out", pair)`, the child checks that `x` and `y` have equal lengths when it opens. With `lane.Later(child, "out", pair)` or `lane.Require(child, pair)`, the view checks the lengths when it captures the snapshot. A mismatch then prevents the view from opening.

Within one event, the first CPU loop that computes a required snapshot saves its words. For example, if `pair` is also a result and a reduction consumes `lane.Each(adjust, pair)`, the loop saves each sum before reducing the adjusted words. Later whole-field computations and uploads in that event can read the saved sums. The compiler allocates no extra field for this reuse.

If a child requests `pair` as a result or reads its words through a ready handle, the view keeps a private snapshot. Descendant CPU loops and uploads can read the saved sums directly. For example, each press can apply a different mask with `lane.Compact(pair, mask)` without adding the two fields again.

If a child reads both `Len(ready)` and `At(ready, i)`, the same private array supplies the count and the word. If it reads only `Len(ready)`, the count survives even when the caller transfers a writable result before opening the child.

Both uses require successful publication. For a GPU field, the owner still submits the copy and checks the mapped range. It decodes the words into a `Uint32Array` only if a result or a child needs them.

Each recipient gets a writable `Uint32Array`. Changing it leaves other results and the ready handle returned by `After` intact. Repeated and nested `After` calls can reuse the same private snapshot. Canceling a pending delivery skips its copy.

In the [frame example](cmd/lane/testdata/frame/frame.go), the CPU sums the current field. A probe opened on that frame can read the same words as `previous` even after the next revision commits. Pass the function from `create` directly to [`timeline`](INTEGRATION.md#a-frame-is-a-version) so the reduction and the probe can share the timeline’s private array. A tracing wrapper can retain the input, so the handler copies it before summing. Each confirmation still gets its own writable copy.

When all results are local and the event owns the snapshot exclusively, the last delivery can take the snapshot itself. For example, with two `Now` results and one `Later`, both immediate results get copies and the deferred result takes the snapshot.

For `Compact` over two CPU inputs, a single local `Now` can take the output array directly. If a child uses `At` to read a packed word or uploads the packed field, the parent keeps the array and returns a copy. A child that needs only the length can use the original input metadata.

### Reusing a CPU array

In `lane.Scan(lane.Rank(mask))`, the scan can replace each rank with its running sum. Both loops then use one array. An earlier CPU lookup can read the ranks before the scan starts. Publishing the ranks or reading them in a child keeps the array separate.

The [planner](internal/plan/ownership.go) tracks the last reader of each private CPU array in the event. Point selections, reductions and CPU collectives finish reading before the next operation starts. A length query alone reads no words.

Reuse can also pass through a chain of pointwise operations. For example, `lane.Scan(lane.Each(adjust, lane.Rank(mask)))` can use one array. The scan reads each rank and applies `adjust` before overwriting that position. An `At` on the ranks can finish between the declaration of `Each` and the scan because the map runs inside the scan. A publication, a GPU upload or a child that needs the original words prevents the overwrite.

A `Zip` can read two computed fields. In `lane.Scan(lane.Zip(sub, sums, ranks))`, the loop reads both words and subtracts the rank from the sum before writing the running total. If both arrays are private and this is their last use, the scan can reuse either one. If a later operation needs the sums, the scan can still reuse the ranks. Borrowed inputs and fields supplied by `Require` or `After` stay unchanged.

Several loops in the same event can share a map. Suppose `weighted := lane.Each(weight, ranks)`. If `lane.Reduce(add, weighted)` finishes before `lane.Scan(weighted)`, the scan can reuse the ranks. Reversing the two operations keeps the ranks intact for the reduction. The same rule applies when each loop uses a different map of the ranks.

Both inputs to `Compact` can read the same private array. In `lane.Compact(sums, lane.Each(odd, sums))`, the loop reads a sum, tests it and writes a selected value at or behind the current position. Both inputs can also transform that word. The loop clears the unused tail after the last read.

In `lane.Gather(sums, lane.Each(index, sums))`, a lookup can revisit an earlier word, so the gather needs a separate destination. With `lane.Gather(sums, lane.Zip(index, sums, ranks))`, the gather can reuse private ranks because only the addresses read them. Once the gather finishes, a later scan can reuse `sums` if it is the last reader. This holds even when the scan reads through a map declared before the gather.

The [schedule checker](internal/plan/publication.go) visits live declarations in reverse order. For each proposed overwrite, it checks that no publication or later reader needs the original words and that all earlier reads finish in time.

`Scan` and `Rank` can reuse their input. `Compact` can reuse either input because it writes at or behind the current position, then clears the unused suffix. `Gather` can reuse its addresses because it reads them in order. It keeps the data intact for repeated lookups. `ScatterMax` starts with a fresh array of zeros.

For `Gather(EachIndex(f, x), addresses)` on the CPU, a valid address `j` selects `f(j, x[j])`. An out-of-range address returns zero. When no snapshot is needed, the loop computes each selected word directly. Repeated addresses can evaluate the same word again.

If another result needs the complete input `x`, the gather can still apply `f` only at valid addresses. The handler saves the complete mapped field when another result needs it or when splitting the loops would repeat a shared computation.

Run `lane explain` to see which array each operation reuses. A trace for one result preserves the storage decisions for the whole program.

### Sharing a selected word

A probe can compare the original and corrected values before the whole field arrives.

```go
probe := view.Child("probe")
index := lane.CPUInput[uint32](probe, "index")
lane.Later(probe, "sample", lane.At(corrected, index))
lane.Later(probe, "original", lane.At(base, index))
```

Both calls select `base[index]`. The compiler shares that read, including when separate helpers make the calls. Each probe copies four bytes from the GPU and reads the two correction words locally. Canceling `original` leaves `sample` pending until its own result is ready. A child admitted with `After(view, "inspect", corrected)` can use the published array on the CPU without another transfer.

Sharing follows the event, field and index declarations. A new probe reads its own word. Two distinct index handles keep separate reads even when their values happen to match. The compiler also reuses the pointwise calculation when both calls select the same `Each`, `EachWith`, `EachIndex` or `Zip` expression by handle.

For [collectives](INTEGRATION.md#read-the-visible-instance-count), projection stops at the collective result. For example, `At(Scan(x), i)` returns the prefix through `i`. The selecting occurrence checks the index and the original field lengths before submitting work. It retains the private GPU result until all readers have submitted. Every selected word depends on successful production and readback. A selection alone causes no whole-field readback.

Selecting one word preserves the length requirements of the whole expression. Run `go run ./cmd/lane explain ./examples/fields view/probe/sample`. The last three lines show how the selected words combine.

```text
  v13 = CPU difference(v11, v12) at fields.go:33:11, Zip requires len(v1) = len(v2)
  v14 = CPU adjust(v13) at fields.go:34:35
  v15 = CPU add(v10, v14) at fields.go:34:15, Zip requires len(v0) = len(v1)
```

The first `Zip` pairs `left` (`v1`) with `right` (`v2`). The second pairs `base` (`v0`) with the adjusted differences, whose length is already known to equal `len(v1)`. The probe can reuse the view’s checks.

For example, take CPU fields `x = [3]` and `y = [4, 5]` and a ready index `i = 0`. The index is valid in both fields. The order of the operations determines which inputs the program accepts.

| Expression | Result |
|---|---|
| `lane.At(lane.Zip(add, x, y), i)` | The length check throws `RangeError` when the event opens. |
| `lane.OnCPU2(add, lane.At(x, i), lane.At(y, i))` | The two selections read 3 and 4 independently. The sum is 7. |

### Splitting a field expression

A whole-field result, store or reduction requires nonempty inputs. When a fused expression exceeds the binding limit, the compiler splits it across ordered passes. In `view/stack`, two passes combine nine input buffers into `total`. The handler exposes its length on entry. The GPU uses the resident total for the indexed store and checksum. Only the requested array and one checksum word cross to the host.

## Multiple passes

The compiler emits handlers with fixed operands, buffers and offsets. Each handler submits reads of GPU scalar inputs on entry and keeps any scalars needed by later passes in private device storage for that occurrence. CPU operations run once their own inputs are available. When a scalar crosses an event boundary, the receiving occurrence uses the version published by its ancestor. Use `After` if the child needs the value on entry.

For a GPU input `x`, let `y = lane.OnCPU(inc, x)` and request `lane.OnGPU2(add, x, y)` through `Later`.

1. The first GPU pass keeps `x` on the device and reads back four bytes for the CPU.
2. The CPU computes `y` and uploads four bytes.
3. The second GPU pass adds the resident `x` to `y` and returns the four-byte sum.

The total payload is 12 bytes. A second observer of the same sum adds no transfer.

When the scalar shaders need no uploads or readbacks, the compiler can keep each store in the pass that computes its value. It preserves store order. If two stores share a producer or input binding, the compiler groups them with every store between them. It can use private storage to split a group that exceeds the binding limit or to save a dispatch when the buffer fits.

The compiler shares an upload buffer when a scalar pass reads a field parameter. Otherwise, field parameters and scalar uploads use separate buffers. Each starts at word zero and must fit the target independently. A failed field upload leaves unrelated scalar passes free to submit, even when they upload a value after a CPU round trip.

In the [parameter example](cmd/lane/testdata/parameters/parameters.go), `view/staged` uploads `delta` to adjust a field. It also reads a word from the GPU, doubles it on the CPU and uploads the result. The event uploads eight bytes, four in each buffer. Run `go run ./cmd/lane explain ./cmd/lane/testdata/parameters view/staged/result` to trace the scalar upload. Compare it with `view/shared/result`, which also uses `delta`.

The [batch example](cmd/lane/testdata/rounds/rounds.go) fits eight independent input and destination pairs into two passes of eight bindings each, with no private scalar buffer. Run `go run ./cmd/lane explain ./cmd/lane/testdata/rounds view/batch/out6` to trace a receipt in the second pass. A missing destination in the first pass rejects that pass’s receipts and leaves the second pass free to submit.

`lane explain` lists the host prerequisites and earlier passes for each staged scalar dispatch. Each pass packs its observed outputs into one mapped range. Staged events submit selections and independent root copies separately. The compiler checks the earlier publications, single writers, resident locations and readback ranges before emitting these passes. Uploads share a little-endian temporary because [writeBuffer](https://www.w3.org/TR/webgpu/#dom-gpuqueue-writebuffer) copies the supplied bytes during the call.

### How the compiler checks a plan

Before choosing a placement, the compiler checks the handle passed to each `Now`. A pending handle fails this check even when the eventual plan would run the last operation on the CPU.

Before emitting the module, the compiler walks backward from every result, store and child requirement. It checks the selected placements, the uploads each event needs and the results that must reach the host. Each child’s requirements must be ready before the handler reads its ordinary inputs.

The checker compares each pass’s storage bindings and each scalar buffer’s size with the target profile. A pass can read and write distinct words in one resident buffer using a single binding. An indexed copy from a GPU input needs no storage binding. For an ID texture, the checker permits a length query or an indexed copy and rejects whole-field downloads and storage access.

Within a field pass, each word has one definition. The shader either loads it from an input buffer or computes it from earlier words. Several operations can reuse the same word. The compiler checks this rule separately for each pass, so a later pass can load a value computed in an earlier one.

A [collective](INTEGRATION.md#fields-and-numerical-kernels) can compute a pointwise input at the current index. For example, `Gather(x, EachIndex(address, x))` can use two bindings. The shader reads `x[i]` to compute the address `j`, then reads `x[j]` from the same buffer if `j` is in range. The compiler checks that each read at another index still has a buffer.

The checker also verifies where each collective runs. A CPU `Compact` reads the mask directly. A GPU `Compact` reads inclusive ranks, which the CPU can compute and upload. For example, the mask `[1, 1, 1]` selects all three words and gives ranks `[1, 2, 3]`. When both inputs are ready on the CPU, a GPU store receives the packed field.

A pass that waits for a CPU result cannot bind a GPU scalar input or a temporary reduction buffer directly. The handler submits those reads before it returns. A later pass can load the saved words from device storage. The compiler checks this rule even when an unrelated store introduces the wait.

Slot numbers are local to a publication. In a direct batch, device results come first, then independent word copies, then store receipts. Each staged pass has its own results and receipts. Receipts occupy positions without adding mapped bytes. The compiler checks the producer at each position as well as the total word count.

## Reading a plan

Run `go run ./cmd/lane explain ./examples/dashboard` from the module root. To inspect the exact plan behind a module, use `go run ./cmd/lane build -export-plan ./examples/dashboard`. The compiler runs `Build` once and emits both the handlers and the full explanation from the same checked plan. The module exports the explanation as a string named `plan`. You can read it before opening a device.

```js
import { plan } from "./lane.mjs";

console.log(plan);
```

The text includes source locations and is intended for readers. Ordinary builds omit it. Here is the full explanation for the dashboard.

```text
4 transfer bytes for one occurrence of each event
view: upload 0 bytes, read back 4 bytes, 3 storage bindings
  v0 = GPU input view/left (STORAGE, binding 0), keep through GPU submission at view
  v1 = GPU input view/right (STORAGE, binding 1), keep through GPU submission at view
  v2 = GPU (automatic) Above(v0, v1) at dashboard.go:17:10
  copy 4 bytes for v2 once per view, decode word 0 (4 bytes in one map)
  view/alert: Later v2
view/press: upload 0 bytes, read back 0 bytes, 0 storage bindings
  view/press/inspect: Later v2, bound to view (1 parent hop)
```

Read the trace from the result back to its producer.

1. `view/press/inspect` uses `v2` from its parent. The press reads back zero bytes.
2. `view/alert` uses the same `v2`. The view copies one word into a four-byte mapped range.
3. `v2` applies `Above` to `left` (`v0`) and `right` (`v1`). The source location identifies the `Map2` call that declared this operation.

Labels identify declarations. Opening another view supplies a new value for the same label. The total at the top counts one occurrence of each event. To estimate traffic for an interaction, multiply each event’s byte counts by the number of times it opens, then sum the contributions. Substitute the actual field lengths for any [variable-size transfers](#whole-field-transfers).

### Tracing one result

From `examples/dashboard`, `lane explain inspect` and `lane explain view/press/inspect` show the same trace. The path follows the event that declares the result. Here, `view` computes the flag and `press` declares `inspect`.

Try `lane explain view/inspect`. The compiler rejects that path and suggests `view/press/inspect` because only one event declares `inspect`. When several events declare the same result name, enter the short name to list the matching paths.

With one argument, a dot or slash selects a package unless the argument starts with `view/`. To trace a result named `tile.id`, specify the package with `lane explain . tile.id` or use the full path, such as `lane explain view/tile.id`.

The trace includes the result’s admission gates. Filtering keeps the compiled placement, pass numbers and buffer offsets. A result at word 1 in an eight-byte map remains at word 1 even when word 0 is hidden.

For each input shown, even a filtered trace lists the readers from the whole program. Run `go run ./cmd/lane explain ./examples/simulation moved` to see why.

```text
  v1 = borrow GPU field view/positions (COPY_SRC | STORAGE)
    keep words through GPU submission at view, view/probe
```

The view reads positions to advance the simulation. Each probe can copy one position from the same input. These paths describe possible readers. They give no ordering between siblings and no count of how many times a child will open. The engine decides when it has admitted the last reader.

Result expressions and errors for a pending `Now` use short input names. If two inputs in the expression share a name, the compiler includes their event paths, as in `changed(view/id, view/pick/id)`. It also includes the path when an input name looks like a plan label. In `At(view/v1, view/v0)`, the field is named `v1` and the index is named `v0`. The plan assigns its own numbers to these values.

Plan traces, compiler diagnostics and input checks use Go escapes for nonprinting characters, double quotes and backslashes in declared names. A tab appears as `\t`, while a literal backslash followed by `t` appears as `\\t`. Use the original names for result lookup and browser properties.

The compiler also quotes names that could be mistaken for expression syntax. In `Zip("Scan(ids)", Scan(ids))`, the first operand is a field named `Scan(ids)`. The second is the result of scanning `ids`.

Run `go run ./cmd/lane explain ./examples/visibility vertices` to trace a collective. The result expression shows `Compact(ids, mask)`. In the plan, `v2 = GPU Rank(v1)` counts the selected entries through each position in the mask. Then `Compact(v0, v2)` uses those counts to pack the IDs in order.

Run `go run ./cmd/lane explain ./examples/picking preview`, then replace `preview` with `id`. Each trace names the other result because both use the same word from one probe. Only the `id` trace shows that `confirm` must wait for the word. A ready handle from [`After` or `Require`](#combining-requirements) preserves the original value, so the probe reads back just four bytes.

Two results can share a submission even when their values are independent. Suppose a GPU word shares its readback with a reduction root. If the reduction fails, both results reject. The trace for the word identifies the field pass that must succeed and shows one four-byte copy in the eight-byte map. The same dependency can arise when the reduction feeds a store in the shared submission.

### Tracing float32 rounding

Run `go run ./cmd/lane explain ./examples/simulation moved`. The first line points to a computation that can affect the stored words. The second names the input that will receive them if the [frame commits](INTEGRATION.md#a-frame-is-a-version).

```text
view/moved: GPU storage Store(Zip(positions, EachWith(speeds, dt))), check rounding at v6 (float32 arithmetic)
carry view/moved into view/positions on the next revision
```

Follow `v6` to [`advance`](examples/simulation/simulation.go). It decodes the position and displacement, adds them and encodes the new position. Both this addition and the multiplication in `displacement` can round. The next revision reads the stored words as its starting positions.

For each result, `explain` identifies one declaration where a runtime `uint32` to `float32` conversion or a `float32` addition, subtraction, multiplication or division can contribute to the value. It follows helper calls and local bindings. When the compiler [resolves a condition](#known-boolean-conditions), the trace follows the selected branch. For a condition that depends on live inputs, it considers both branches. An admission gate contributes only when the result uses its value. `Len` reads no elements.

The note covers one occurrence, starting from the supplied inputs. It flags a place to inspect. An operation can be exact for particular inputs, and an unmarked result can still depend on inputs rounded in an earlier frame. See [comparisons across devices](INTEGRATION.md#comparisons-across-devices) for an example.

### Matching a trace to a buffer

Run `go run ./cmd/lane explain ./examples/fields view/probe/sample` to trace a single point. The probe copies four bytes from `view/base`. The input still shows `COPY_SRC | STORAGE` because the same buffer also feeds a shader. Supply both flags when creating the buffer.

If `inspect` selects a word past the end of the field, the `RangeError` includes `v5 as v16 in view/inspect`. Run `go run ./cmd/lane explain ./examples/fields view/inspect/sample` to follow those labels. The view publishes the corrected field (`v5`). The child reads the same snapshot through its ready handle (`v16`).

Scalar binding numbers are local to a pass. Match the [pipeline label](https://www.w3.org/TR/webgpu/#dom-gpuobjectdescriptorbase-label) and binding number in a browser error to the plan. In `go run ./cmd/lane explain ./cmd/lane/testdata/rounds before`, binding 0 in pass 1 of `view/press` refers to input `0`. Binding 0 in pass 2 refers to input `7`.

Trace `go run ./cmd/lane explain ./cmd/lane/testdata/rounds odd` to follow a reduction across pipelines. The field pass labeled `v31 of view/check` shows `[0=v30, 1=output]`. It reads the field at binding 0 and writes partial results at binding 1. If the reduction needs more levels, each reads the previous level at 0 and writes the next at 1. The scalar shader for `view/check` then reads the final word at `scalar binding 0`. A root copied directly to the CPU has no scalar binding.

Run `go run ./cmd/lane explain ./cmd/lane/testdata/rounds view/staged/dst` to trace the two ends of a scan. Both reductions read `v39` at binding 0 in the first scalar pass. One reads the first word, the other the last. Only their sum crosses to the CPU. The second pass combines the saved last word with the CPU result `v44`.

`Scan` and `Rank` can share a pipeline across events. Run `go run ./cmd/lane explain ./examples/simulation view/export/prefix` to see both the store path and the pipeline label. A destination error names `view/export/prefix`. For a shader error, match the pipeline label to its bindings. The first dispatch reads the IDs at binding 0 and writes ranks and block totals at bindings 1 and 2. When the field spans multiple blocks, `scan block totals` computes prefixes of the totals and `scan offsets` adds each preceding prefix to the corresponding block.

### Submission and completion

Run `go run ./cmd/lane explain ./cmd/lane/testdata/guarded view/dest`. The [store](cmd/lane/testdata/guarded/guarded.go) spans three passes.

```text
  pass 1 of view: submits on entry, 4-byte map
  pass 2 of view: submits on entry, depends on pass 1
  pass 3 of view: submits on entry, depends on pass 2
```

Queue order lets the handler submit all three passes before returning. The four-byte map delivers `middle`. A failure of that map also rejects the store receipt, even if the write has already been submitted. The trace shows the shared map without counting another copy for the store. Change the result to `view/split/dest` to see an independent pass 2 that can succeed even if pass 1 fails.

In the [parallel example](examples/parallel/parallel.go), run `go run ./cmd/lane explain ./examples/parallel target`. Pass 2 waits for `v10` on the CPU. Pass 3 inherits that prerequisite and also needs `v12`. Each value uploads once. The store uses the final scalar on the GPU. The `final` result and the `commit` admission gate share one copy of that scalar to the CPU. The store receipt also depends on the success of that map. If you cancel the delayed receipt, await `done` on its occurrence before reusing the destination.

## What placement minimizes

The compiler minimizes scalar traffic plus any declared execution prices under its scheduling rules. It counts one occurrence of each declared event and measures transfers in 32-bit words. The default prices are zero. `Cost(x, cpu, gpu)` adds the chosen device's price once for each live, priced scalar kernel. The byte count in `explain` always reports transfers separately.

| Transfer | Charge |
|---|---|
| GPU scalar → CPU | One word per distinct scalar that must reach the host |
| CPU scalar → GPU | One word per scalar per event that uploads it |
| Selected GPU word → CPU | One word per distinct pair of source field and index handles in each event |

Reusing a declaration shares its slot. The objective excludes event frequency, driver overhead, device-local traffic, peak storage and latency. [Whole-field transfers](#whole-field-transfers) depend on field length.

For example, let `s = Map2(add, a, b)` for two GPU scalars in one event.

| What consumers need | Placement of `add` | Payload |
|---|---|---|
| CPU needs only `s` | GPU | 4 bytes for `s` |
| CPU needs `a`, `b` and `s` | CPU | 8 bytes for `a` and `b` |
| GPU needs only `s` through `Store` | GPU | 0 bytes |

### Scalar placement

The call to `Map2` is identical in all three programs. The choice depends on the consumers. The compiler links them and prunes unused values. Pins, readiness and the need to submit a store before the handler returns can fix a scalar’s placement. If they fix every live scalar, the compiler counts the shared transfers directly. The [shared sum benchmark](BENCHMARKS.md#plan-a-shared-sum) shows how a delayed store can leave a choice open.

When a choice remains, the compiler solves a directed minimum cut with the GPU at the source and the CPU at the sink. A unit edge charges one word for crossing the cut. Hard edges rule out invalid choices. A priced vertex has an edge from the GPU source charging CPU execution and an edge to the CPU sink charging GPU execution. Exactly one price crosses the cut. The capacity of every hard edge exceeds the sum of all possible transfer charges and the larger price of each kernel.

- Pins, readiness and any required immediate store dependencies have capacity greater than the sum of all unit costs.
- A GPU producer feeds a single unit edge followed by hard edges to all consumers. The unit edge is charged once if any consumer needs the host value. A direct host result adds the sink as a consumer.
- The reverse construction groups uploads. Each potential GPU consumer points to a shared vertex for the operand and event. One unit edge connects that vertex to the producer for a local use or to the host for a captured operand. A captured GPU result can incur both a readback and a later upload.

In general, for tails T and heads H, put a unit edge between two auxiliary vertices. Connect T to the first and the second to H with hard edges. The cheapest extension of a placement costs one exactly when some tail is on the GPU and some head is on the CPU. Single endpoints need no auxiliary vertex. The compiler checks the flow bounds, internal balances, cut equality and the number of materialized words. Residual reachability selects the smallest GPU side on ties in each cut.

The compiler allows up to eight storage bindings per pass and 128 MiB per scalar buffer. A direct submission packs scalar outputs, selections and independent reduction roots into one readback. If that map would be too large, the scheduler can separate the selections and roots from the scalar passes. Each pass maps its outputs from a contiguous range of resident storage. The event total in `explain` counts all the bytes transferred across those maps.

If a schedule exceeds a resource limit, the compiler checks whether changing placement in that event could help. All indexed copies must fit in one map. A reduction root can instead feed a GPU operation. For example, if two roots would overflow a one-word map, moving a consumer to the GPU can leave one root in the map and publish the other result in a separate pass.

The [planner](internal/plan/terminal.go) groups maps by root when the event's pending scalar work consists of reduction roots, indexed copies and terminal maps of those roots. Each such map takes one local root, possibly as both arguments. It can supply several host results or pass its value to a child. A further operation or scalar store in the same event requires the general search.

For example, suppose two maps share a root. When both run on the CPU, the direct copy batch reads the root once. When one runs on the GPU, the resident buffer holds two words, the mapped result and the root for the CPU map. When both run on the GPU, they publish two results. A separate observer of the root would then require a third resident word.

For each number of GPU maps, the planner respects pins and selects the lowest GPU minus CPU prices. It combines shared roots by keeping a cheapest assignment for each pair of direct and resident word counts. Each independent map with a private root always transfers one word, so a single price sort suffices to fit those maps into the remaining space.

For unpriced events, the compiler also checks how much of the minimum traffic can use a second buffer. A direct submission can put ready uploads there. A staged submission can separate indexed copies and independent reduction roots from resident storage. If neither layout has enough capacity, the compiler stops searching that branch.

Even with execution prices, some outputs must cross to the CPU. Suppose eight GPU inputs each supply a different result through a separate kernel. All eight kernels also use the same CPU offset. Moving a kernel to the CPU changes which word crosses, from its result to its input. Eight distinct words still have to fit. The compiler checks for such independent paths before trying other placements. If the kernels share one GPU input instead, a single readback can supply all eight CPU computations.

The [general search](internal/plan/fit.go) groups consecutive movable scalar maps with identical operands when no operation in the same event consumes their results. At a fixed GPU count every assignment in the group requires the same input transfers, waits and output space. The compiler chooses the cheapest maps for that count. Each result still runs its own kernel. A map with a local consumer keeps its own placement decision.

Once the other placements in an event are fixed, the compiler can fit the final group directly. While both devices use the operands, each additional GPU map publishes one more word. It lowers the total cost only if it saves more than one unit of execution cost. The compiler tries the cheapest mixed split and, if necessary, reduces the GPU count by the excess words. A smaller readback may fit in a single map again. Pending uploads or a binding limit can still require [staging](internal/plan/stage.go). The all-CPU and all-GPU choices are separate because either can eliminate an operand transfer.

The search splits by the first changed count. Each constrained minimum gives a lower bound that can rule out more expensive choices. Captured scalars pass through the host, so changing another event cannot repair this event's capacity. The planner keeps a minimum-cost feasible assignment for each repaired event before solving the next one. Search within one event can still take exponential time in the number of independent decisions. The guarantee covers placements under this scheduler. The browser also checks the supplied [device limits](https://www.w3.org/TR/webgpu/#limits), field sizes and dispatch grid.

### Whole-field transfers

`check` and `explain` add a term `4*len(vN)` for each full upload or readback. A host result fixes one whole readback for each distinct pending field at its owner. For GPU consumers within one event, the compiler minimizes the number of uploaded fields among ready input fields and their ready pointwise expressions. All fields joined by a pointwise expression have the same length, so the minimum also minimizes upload bytes within each connected group.

Every path from a device consumer to a CPU field must cross a field upload. The compiler follows pending expressions back to the first ready fields and counts each distinct declaration once. If it finds none, all field inputs already reside on the device. If it finds just one, uploading that field covers every path to a CPU field.

The compiler chooses the field cut first. A scalar needed in a GPU field pass then contributes a fixed one-word charge to scalar placement. Additional uses of that parameter on the GPU in the same event are free of further transfer charges. The field cut minimizes whole fields, so ties can differ in their scalar costs.

With several ready fields, uploading a shared operand can cost less than uploading each result separately. The compiler splits each ready declaration into two vertices joined by a unit edge. Hard edges connect the device to the required fields, expressions to their operands and CPU sources to the host. A minimum cut selects a smallest set of uploads covering all paths. Device demand, full readbacks and single-point selections stay fixed. The objective excludes dispatch count, device memory and elapsed time.

## Composing Go packages

The application supplies one `Build` entry point. A helper in another package can take an event or a value handle, add declarations and return handles to the caller. The compiler plans all these declarations together. Passing a handle through a package boundary incurs no transfer.

The [parallel example](examples/parallel/parallel.go) calls [`transform.Apply`](examples/parallel/transform/transform.go) twice. With GPU inputs, its mapped words feed a store and a reduction. With CPU inputs, the same helper computes the reference field. Each call makes a separate declaration. The two computations share the Go definition.

Run `go run ./cmd/lane explain ./examples/parallel final` to trace `transform.Add`. Its full import path identifies the function. The location after `at` identifies the operator that uses it. The `Zip` call is in `./transform/transform.go`, while both `OnGPU2` calls are in `parallel.go`. Locations under the application's import path start with `./`. Other imported callers use their full import paths.

The same `transform.Add` also serves as a helper inside `inc`. Each JavaScript module or shader that needs the function gets one definition. Each call keeps its own arguments. To share a computed result, pass the same value handle.

The compiler checks the entire kernel before deciding which helpers each target needs. For example, if `score` returns a `uint32`, then `score(x) >> 32` always yields zero. Both targets can omit `score` when this is its only use.

### Known Boolean conditions

Use a Go constant to choose a kernel implementation at build time.

```go
const approximate = false

func decide(x uint32) bool {
	if approximate {
		return float32(x) >= 3400182528
	}
	return x >= 3400182528
}
```

With this setting, JavaScript and WGSL contain only the integer comparison. The [result trace](#tracing-float32-rounding) has no rounding note for this operation. Changing the constant to `true` selects the conversion and makes [rounding relevant to the decision](INTEGRATION.md#comparisons-across-devices).

The compiler follows a known Boolean through immutable locals, negation, comparisons with Boolean literals and logical operators. A helper can return a constant, a parameter or its negation. For example, if `Enabled(on bool)` returns `on == true`, then `Enabled(approximate)` selects the same branch as `approximate`, even when another package defines the helper.

The compiler can also resolve a condition when the Boolean input varies. If `visible` is a parameter or immutable local and `hidden := !visible`, then `visible && hidden` is always false and `visible || hidden` is always true. A repeated test such as `visible && visible` still depends on `visible` and reduces to that single value.

For `uint32` comparisons, the compiler also uses known word values and the bounds of the type. If `mask` is a constant zero, `flags & mask != 0` is always false. The compiler omits the guarded computation and any rounding note that would come from it. A test such as `flags <= 0` still depends on the input because zero is a valid word.

The compiler also drops a condition when both branches return the same parameter or local. Both branches and all operands must still satisfy the [kernel rules](#kernel-rules). A reducer that simplifies to its first or second argument can read just the corresponding [endpoint](INTEGRATION.md#read-the-visible-instance-count).

### Unused helper arguments

A constant can also remove work from a helper's caller. Here the high bit of a packed color word marks a selected pixel.

```go
const highlight = false

func shade(color uint32, selected bool) uint32 {
	if highlight && selected {
		return 0xffffff
	}
	return color & 0xffffff
}

func pixel(word uint32) uint32 {
	return shade(word, word>>31 != 0)
}
```

With highlighting disabled, `shade` reads only `color`. Both targets omit the shift and comparison in `pixel`. The compiler keeps the helper's signature and passes `false` in the unused position. Setting `highlight` to `true` restores the test.

The compiler checks every argument against the [kernel rules](#kernel-rules) before it removes any work. This optimization applies inside scalar kernels. Passing two values to `lane.Map2` still declares both inputs and their readiness requirements.

### Build context

The compiler uses the dependencies and files selected by the Go tool. You can use a version from the module cache, a local replacement or a workspace. In module mode, `GOFLAGS=-modfile=preview.mod` selects [an alternate module file](https://go.dev/ref/mod#build-commands) and its companion `preview.sum`. Keep `go.mod` in place so Go can locate the module root.

With `GOFLAGS=-overlay=edits.json`, the compiler reads the edited sources and reports locations under their original package paths. You can combine both flags. The native builder applies its temporary edits to the selected files without overwriting them.

Package initialization and `Build` see the files selected by [`//go:embed`](https://pkg.go.dev/embed) with your overlay applied. Wildcards exclude files added by the compiler. If you embed a Go source file, you read its contents before the compiler adds kernel call sites.

The Go build's `GOARCH` also determines the size of `uint` during constant evaluation. A kernel that adds `uint32(bits.UintSize)` adds 32 on a 386 build and 64 on an amd64 build. Both JavaScript and WGSL use the value fixed at build time. Use an explicit width when the result must be identical across builds.

## Translation and checks

Package initialization, `Build` and helpers that construct the graph run as ordinary Go code. Compile only trusted packages. The compiler translates the kernels and helpers used by the selected plan into JavaScript and [WGSL](https://www.w3.org/TR/WGSL/). The browser runs the plan without searching the graph.

### Kernel rules

- **Definition.** Use named, non-generic functions in the application or imported packages. Packages that declare operations or supply kernels must use pure Go. Each translated function takes one or two `uint32`, `float32` or `bool` arguments and returns one of those scalar types.
- **Bindings.** Use local constants and bind one name per `:=`. An `if` or `else if` can introduce a name, as in `if tile := x & 255; tile != 0 { return tile }`. The name stays in [scope](https://go.dev/ref/spec#Declarations_and_scope) through the condition and both branches.
- **Control flow.** Each branch must return. An `if` or `else if` chain can end with an `else` block or fall through to a final return. Call other supported functions directly and keep the call graph acyclic. Methods, function variables, mutation, captures and loops are unsupported.
- **Evaluation.** Local names may shadow other names. The compiler resolves each name by Go object identity. A local that simply names another local shares its binding. Initializers and branches must be pure and safe to evaluate for all inputs because either target can evaluate them eagerly.
- **Arithmetic.** Use `uint32` arithmetic, comparisons, Boolean logic and bitwise operations. Division and remainder require a nonzero constant divisor. JavaScript uses `Math.imul` for the low word of products. See the [mixed computation](cmd/lane/testdata/mixed/mixed.go) for examples.
- **Deep expressions.** The compiler names intermediate results to limit shader nesting. It preserves arithmetic grouping and keeps new bindings on the right of `&&` or `||` under the original short-circuit condition.
- **Extrema.** Call Go’s [`min` and `max`](https://go.dev/ref/spec#Min_and_max) with one or more `uint32` or finite `float32` operands. Both targets order negative zero before positive zero, even though the two [compare equal](INTEGRATION.md#comparisons-across-devices). The compiler groups the operands in a balanced tree, so a call with 256 operands needs eight levels of comparisons. A user-defined function named `min` or `max` follows the usual kernel rules.
- **Conversions.** Go evaluates constant conversions. Runtime conversions between identical scalar types, including aliases, emit no code. Converting a `uint32` to `float32` rounds the integer to binary32.
- **Bit representation.** Call `math.Float32bits` and `math.Float32frombits` inside a kernel or pass them directly to a scalar operator. For example, `lane.Map(math.Float32bits, x)` gives the bits of a `float32` as a `uint32`. Within a kernel, the compiler cancels adjacent inverse calls in either order. Separate `Map` calls retain their own placement and readiness requirements.
- **Floating point.** JavaScript uses `Math.fround` for individual arithmetic results. WGSL uses `f32`. Use finite values and keep device rounding, contraction and subnormal handling in mind. See the [numerical contract](INTEGRATION.md#fields-and-numerical-kernels) and [trace a rounding operation](#tracing-float32-rounding).

Pass the kernel by name as the first argument to each operator. For example, `lane.Map(inc, x)` identifies the function to translate. Go also permits `lane.Map(pair(x))` when `pair` returns a function and a value, but the compiler cannot identify the kernel at that call site. A helper containing this form can stay in the package. If construction calls the operator, compilation stops before emission.

### Tracing a rejected kernel

A translation error points to the rejected expression and follows the calls back to the operator used by `Build`. For example, if `Add` reads a package variable named `bias`, a call through `Next` can produce this trace.

```text
./steps/math.go:3:37: kernel Add: live capture bias
  called by Next at ./engine/engine.go:5:36
  used by Map at ./engine/engine.go:7:9
```

Pass a changing bias as a second input with `Map2`. For a fixed bias, use a Go constant.

### Shift widths

A shift evaluated at run time must produce a `uint32`, and a variable shift count must be a `uint32`. Both `uint32(1 << n)` and `uint32(1) << n` generate the same code. In the first form, Go uses the [conversion](https://go.dev/ref/spec#Conversions) to infer the type of the shifted value. A `uint32` return type can supply the same context, as in `return 1.0 << n`.

A [Go shift](https://go.dev/ref/spec#Operators) on a `uint32` by 32 or more yields zero. The compiler follows known counts through immutable locals and helpers that return a constant word. For example, with `width := uint32(32)`, a reducer that returns `x | (y << width)` reads just the first word. Both targets guard counts that remain unknown.

When a shift simplifies to a known word, the shader binds that word to a local if later arithmetic needs it. This lets `(x >> 32) - 1` wrap to `0xffffffff` at run time.

In `math.Float32bits(-1) << 1`, the Go call produces a runtime word. The shift discards the sign bit and leaves `0x7f000000`. WGSL rejects a constant left shift that discards a set bit. The compiler binds the conversion to a local so the shader performs the same runtime shift as Go.

### Compiler source

Follow the dashboard’s `inspect` result through the [compiler](cmd/lane/main.go). The [Go reference](internal/host/host.go) and the planner both start from the linked program. The reference evaluates the original Go functions independently of placement.

| Question | Where to look |
|---|---|
| Which view supplies the flag? | The [dashboard](examples/dashboard/dashboard.go) declares the press as a child of the view. The [linked graph](internal/program/program.go) records this parent relationship. |
| How does `Above` become a shader? | The [kernel translator](cmd/lane/kernel.go) checks `max(left, right) > 20` using Go’s types. The compiler [simplifies checked expressions](cmd/lane/normalize.go) before the [shader emitter](internal/webgpu/shader.go) writes WGSL. |
| Can the press use `Now`? | The flag depends on a GPU input. The [readiness check](internal/plan/diagnostic.go) follows that dependency and explains why `Now` would fail. |
| Why is there one readback? | The [dependency walk](internal/program/demand.go) traces both results to the same flag. The [planner](internal/plan/demand.go) shares one publication between them and [checks the schedule](internal/plan/verify.go). |
| Where do the four bytes appear? | The [trace](internal/plan/explain.go) identifies the word and its owner. The [transfer summary](internal/plan/traffic.go) counts the readback once per view. |
| How does each press receive its result? | The [module](internal/webgpu/module.go) emits [handlers](internal/webgpu/event.go) that share the view’s [submission](internal/webgpu/submit.go). The [runtime](internal/webgpu/runtime.go) lets each press cancel its own delivery. |

For a field such as the [picking texture](examples/picking/picking.go), start with [shape and bounds checks](internal/webgpu/domain.go). Follow [field transfers](internal/webgpu/transfer.go) or the [single-word read](internal/webgpu/submit.go) for a selected pixel.

### Compiler and replay tests

Run `go test ./...` from the module root. The suite checks the compiler and compares small placement problems with exhaustive search.

- The [Go reference](internal/host/host.go) evaluates the original functions and models one publication per occurrence. `iox` distinguishes terminal outcomes from progress signals. A `tempo` product records the first terminal outcome and tracks whether the occurrence still accepts children.
- Child admission and deferred delivery combine producer decisions with `cove`. Both require every producer to succeed. A known failure ends the wait even if an earlier producer is still pending. Each deferred result has a one-shot `kont` continuation that reads the sample. A pending result keeps its continuation for the next turn. Failure or cancellation discards only that result’s read. The [replay tests](internal/host/host_test.go) check that grouping producers preserves the first failure in dependency order.
- The [Go timeline](internal/host/timeline.go) checks inputs, field lengths and indices against the current revision. If a required publication failed, replay skips the remaining computations and preserves the revision. Otherwise it reads the carried results before returning the frame. An unrelated delayed result can still fail independently. The [timeline tests](internal/host/domain_test.go) cover retry, cancellation and child reads from older frames.
- With Node.js 22 or later, the tests also run generated modules on a simulated device. The [publication tests](cmd/lane/testdata/publication.mjs) control completion order. One test cancels the only carried result while a readback is pending, then checks that the timeline waits for cleanup before accepting a retry.

### Browser checks

Use the browser checks to exercise generated shaders and queue behavior. Start the [preview server](examples/serve.go) from the module root.

```sh
go run ./examples/serve.go
```

The [preview](https://127.0.0.1:8080/) listens on loopback and requires [HTTP/2 over TLS](https://www.rfc-editor.org/rfc/rfc9113.html#section-3.2). By default it generates a temporary certificate in memory. To use a trusted certificate for `127.0.0.1`, pass `-cert cert.pem -key key.pem`.

At startup the server [runs package initialization and `Build`](#translation-and-checks) once for each listed example and compiler fixture. The three interactive pages use [`-export-plan`](#reading-a-plan) to display their plans without a second compilation or a separate request. It serves only the selected pages, stylesheets, scripts and compiled modules from memory. Restart it after editing an example. Files written by `lane build -o` have no effect on the preview.

The [server](examples/internal/preview/server.go) uses [zh2](https://code.hybscloud.com/zh2) for routing, framing and flow control. An [iobuf](https://code.hybscloud.com/iobuf) pool gives each connection exclusive use of an input buffer and an HTTP/2 engine. The preview requires a 64-bit Go toolchain. The compiler and browser modules do not depend on the server.

To run the full suite, use `go run ./examples/serve.go -verify google-chrome`. Substitute the path to a Chromium browser if needed. This mode builds the programs, starts a temporary loopback server and runs the pages headlessly with SwiftShader, a software WebGPU adapter. Add `-software=false` to leave adapter selection to the browser. Check the reported adapter before attributing results to hardware.

The verifier limits [Chromium’s certificate exception](https://chromium.googlesource.com/chromium/src/+/main/services/network/public/cpp/network_switches.cc#31) to the temporary public key. It reads the completed report from the browser’s standard output. It makes no changes to the system trust store.

The server uses sequential pipeline creation for interactive previews and for `-verify` with `-software=false`. The SwiftShader checks exercise concurrent startup. Use `-repeat 5` to run the same modules in five fresh browser processes. Each run reports every page. A failed check, early exit or timeout stops the command before the next run. The indirect draw check reports the adapter, point count, mask and current operation on failure.

Open an example check in the running preview or follow its Go source to inspect the declarations.

| Example check | Go source | What it verifies |
|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/verify.html) | [dashboard](examples/dashboard/dashboard.go) · [details](examples/dashboard/details/details.go) · [pinned](examples/dashboard/pinned/pinned.go) | All three plans agree with a handwritten comparison. A click still identifies a chart after replacement. |
| [Drift](https://127.0.0.1:8080/particles/verify.html) | [particles](examples/particles/particles.go) | Immediate cursor, every particle and capture count over five steps, rendered pixels, pause and restart during a step |
| [Beacon Towers](https://127.0.0.1:8080/picking/verify.html) | [picking](examples/picking/picking.go) | Selection across camera and view changes, scoring and restart |
| [Simulation](https://127.0.0.1:8080/simulation/verify.html) | [simulation](examples/simulation/simulation.go) | Drawing a retained revision, reusing its slot, float32, prefix counts, selected compacted IDs and workgroup boundaries |
| [Indirect draw](https://127.0.0.1:8080/visibility/verify.html) | [visibility](examples/visibility/visibility.go) | Device-only draw inputs, reused vertex storage and preserved indirect arguments |
| [Stereo selection](https://127.0.0.1:8080/inspection/verify.html) | [inspection](examples/inspection/inspection.go) | Two eye images and one voxel, overlapping revisions, cancellation and device replacement |
| [Parallel fields](https://127.0.0.1:8080/parallel/verify.html) | [parallel](examples/parallel/parallel.go) | Every stored word, reduction and CPU result against independent arithmetic |
| [Mixed fields](https://127.0.0.1:8080/fields/verify.html) | [fields](examples/fields/fields.go) | CPU and GPU stores, snapshot isolation, cancellation, field length and global indices across split passes |

| Compiler check | Go source | What it verifies |
|---|---|---|
| [Mixed computation](https://127.0.0.1:8080/mixed/verify.html) | [mixed](cmd/lane/testdata/mixed/mixed.go) | Integer results, signed zero across placements, scalar and field shifts after bit conversion, and independent reads of destination buffers |
| [Multiple passes](https://127.0.0.1:8080/rounds/verify.html) | [rounds](cmd/lane/testdata/rounds/rounds.go) | Storage limits, snapshots, parent versions and late observers |
| [Field parameters](https://127.0.0.1:8080/parameters/verify.html) | [parameters](cmd/lane/testdata/parameters/parameters.go) | Distinct parent versions, shared parameters, independent stores and readbacks, fused prefixes, compaction and reduction |
| [Joint admission](https://127.0.0.1:8080/requirements/verify.html) | [requirements](cmd/lane/testdata/requirements/requirements.go) | Two selections across overlapping views, early calls, cancellation and repeated confirmation |
| [Frame snapshots](https://127.0.0.1:8080/frame/verify.html) | [frame](cmd/lane/testdata/frame/frame.go) | CPU sums, GPU stores and repeated reads of earlier revisions after release, with and without a tracing wrapper |
| [Selection across frames](https://127.0.0.1:8080/selection/verify.html) | [selection](cmd/lane/testdata/selection/selection.go) | Immediate CPU results and deferred GPU results use the original view after the timeline advances. |
