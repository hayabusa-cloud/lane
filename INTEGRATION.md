# Using lane in a browser frame loop

A frame can leave the screen while the GPU is still working on a selection. Bind the selection to the view that received the input. The application can then draw the next frame while the browser finishes reading the original result.

Start the [HTTPS preview](README.md#run-the-examples) with `go run ./examples/serve.go` from this checkout. Open the [simulation](https://127.0.0.1:8080/simulation/verify.html), [picking](https://127.0.0.1:8080/picking/verify.html) and [indirect draw](https://127.0.0.1:8080/visibility/verify.html) checks in a WebGPU browser.

## A frame is a version

In the [simulation](examples/simulation/simulation.go), positions and speeds stay on the GPU. The CPU supplies one time step `dt` for the entire frame. Each object moves by its own speed times that interval.

```go
clock := lane.CPUInput[uint32](view, "tick")
positions := lane.GPUInput[[]uint32](view, "positions")
speeds := lane.GPUInput[[]uint32](view, "speeds")
dt := lane.CPUInput[float32](view, "dt")
delta := lane.EachWith(displacement, speeds, dt)
lane.Carry("time", clock, lane.Map(tick, clock))
lane.Carry("moved", positions, lane.Zip(advance, positions, delta))
```

[`EachWith`](MODEL.md#one-scalar-for-a-field) passes the same `dt` to every invocation of `displacement`. `Zip` pairs each position with its displacement. The compiler fuses both operations into one pass that reads the two equal-length buffers and writes the next positions. A scalar calculation in the same frame shares the four-byte upload of `dt`.

`Carry(name, input, next)` declares one successor of a root input. The result has the same Go type as the input. CPU state publishes a ready value or a deferred result according to the producer. GPU state publishes a [store receipt](MODEL.md#store-receipts-and-buffer-reuse). Each step is an ordinary acyclic program. The feedback edge crosses a revision boundary.

Run `go run ./cmd/lane explain ./examples/simulation moved` to trace one successor. The line `carry view/moved into view/positions on the next revision` shows that the next frame reads the buffer written by this frame. The store receipt requires no readback.

`create` returns a function that opens one view. For an independent view, call `open(inputs)` with all input and destination bindings.

A program with `Carry` also exports `timeline`. Pass it the function returned by `create` and the initial state. The timeline supplies the carried inputs and their GPU destinations. Pass the remaining inputs to `advance`. Their getters run on the object you supply. If a getter throws, `advance` rejects before issuing GPU work and you can retry the same revision.

A tracing wrapper receives `(frame, inputs)`. Call `open(frame, inputs)` once with both objects unchanged and return that view synchronously. For CPU field successors, the frame identifies the pending revision. Passing a copy makes `advance` reject and leaves the previous revision current.

If the wrapper throws after opening the view, the timeline closes the view to new children and waits for the carried results and local cleanup. During that wait, another `advance` rejects as busy. Once the original call rejects with the tracing error, you can retry the same revision. Existing children still have their own [lifetimes](MODEL.md#opening-and-closing-events).

Seed the timeline with initial CPU values and one array of buffers per carried GPU input. Slot zero holds the initial state. The caller owns the buffers. Use distinct buffers, equal sizes within a ring and the same number of slots in each ring. Every position slot in the simulation needs `STORAGE` for the update and `COPY_SRC` for a probe. The example adds `VERTEX` for drawing and `COPY_DST` for initialization.

```js
import {create, timeline} from "./simulation.mjs";

const open = await create(device);
const world = timeline(open, {tick: 0, positions: [front, back]});
const frame = await world.advance(0, {dt, speeds, velocity, ids, address, width});
try {
  const positions = await frame.view.results.moved;
  draw(positions);
  const visible = await frame.view.results.packed;
  console.log(frame.revision, visible);
} finally {
  await frame.view.done;
  frame.release();
}
```

- `advance(expected, inputs)` rejects a stale revision, an overlapping attempt or a full ring before opening an event. Publication is asynchronous even when all successors are ready. In this simulation, the tick is ready immediately, so the timeline waits only for the `moved` receipt before publishing both successors.
- Each CPU field result is a writable array. Editing it leaves the next revision unchanged, even if a tracing wrapper sees the result before `advance` settles.
- Independent reads can still be pending after publication. Keep their inputs alive through the [last use](MODEL.md#opening-and-closing-events).
- If a carried result fails or you cancel its delivery, the previous revision stays current. Even a single readback can outlive its canceled result. The timeline waits for [local cleanup](MODEL.md#store-receipts-and-buffer-reuse) before rejecting `advance` with the original error. You can then retry the same revision. A retry cannot undo writes already submitted.
- `timeline` reads each CPU seed once with the same conversions as an event. The first snapshot already contains the rounded `float32` values. Each GPU slot must be distinct, unmapped, word-aligned and large enough for at least one word. All slots need `STORAGE` and any additional input usage reported by `explain`.
- Keep each ring slot under the timeline's control. Never pass one as a separate writable destination. [Retain a revision](#retain-a-single-revision) if a reader will need the buffer after the simulation advances.
- A receipt permits later use in submission order on the same queue. A receipt or `done` supplies no hardware fence. Follow the [event lifetime rules](MODEL.md#opening-and-closing-events) for cancellation and outstanding children.

The timeline starts at revision 0 and advances once per successful step. A simulation can start at any tick. For example, if you seed it at tick 2, the first call to `advance` still expects revision 0.

### Retain a single revision

A renderer may still need the positions from tick 2 when the simulation reaches tick 5. Choose what to keep based on the work that remains.

| What you still need | What to keep | When to release it |
|---|---|---|
| The current bindings for immediate use | `world.snapshot()` | No release. Submit all GPU reads before the timeline can reuse the slot. |
| One revision for a later draw | `world.retain(expected)` | Call `release()` on the handle after submitting the last read of that revision. |
| A frame’s events or both ends of the step | The frame returned by `advance` | Call `frame.release()` once all readers of its source and destination have finished or submitted their work. |

The retained handle gives you the revision number, its `bindings` and a `release` function. Like a snapshot, the bindings use input names as keys. CPU arrays are private copies. Retaining a revision keeps its GPU slot out of rotation without copying the buffers. Submit all reads on the same device queue before release.

As in the [simulation check](examples/simulation/verify.html), the front buffer already holds the positions for tick 2. The new timeline starts at local revision 0. One slot holds the displayed positions while the other two alternate.

```js
const play = timeline(open, {tick: 2, positions: [front, back, spare]});
const display = play.retain(0);
try {
  for (let i = 0; i < 3; i++) {
    const revision = await play.whenReady();
    const frame = await play.advance(revision, inputs);
    await frame.view.done;
    frame.release();
  }
  // The simulation has reached tick 5. Submit the draw for tick 2.
  draw(display.bindings.positions);
} finally {
  display.release();
}
```

While a step is pending, `retain` sees the last committed revision. A stale request throws `RangeError`. Each handle has its own release. Releasing one handle twice leaves other readers’ slots protected. Releasing a frame also closes its root to new children. Existing children remain open.

### Wait for room to advance

`whenReady()` resolves to the current revision when the writer is idle and a destination is available. Blocked callers share one promise. The timeline checks for space on release and after an attempt finishes, including cleanup after failure.

If your frame or retained handle is blocking the next step, finish its reads and release it before waiting. A wakeup reserves no slot. Another caller may advance first, so pass the observed revision to `advance` and handle a refusal. At `Number.MAX_SAFE_INTEGER`, `whenReady()` rejects because the timeline has exhausted its revisions.

Two slots suffice for serial steps. With up to `k` held frames and `m` separately retained revisions, `2k + m + 2` slots per ring guarantee room for one more step. Fewer can suffice when readers share a revision.

### Confirm a position after slot reuse

A probe selects one position from the **input** to a simulation step. Its preview and confirmation share a single four-byte copy. Trace it with `go run ./cmd/lane explain ./examples/simulation view/probe/confirm/x`.

In the [browser check](examples/simulation/verify.html), the last position starts at 1.25. With two slots, a second advance is refused while the first frame is held. Once the probe has submitted its copy and all other users of both slots are finished or ordered on the same queue, the engine releases the frame.

```js
const probe = first.view.child("probe", {index: n - 1});
const canceled = probe.results.preview.catch(error => error.name);
probe.cancel("preview");
first.release();
const second = await state.advance(1, inputs);
await probe.ready.confirm;
const {x, tick} = probe.child("confirm").results;
console.log(x, tick, await canceled); // 1.25, 0, "AbortError"
```

With a speed of 0.5 and two steps of 0.5, the last position reaches 1.75. The check reads the reused slot before opening the confirmation, which still returns 1.25 at tick 0. Canceling the preview leaves the confirmation's copy intact. If a child can request a fresh index later, retain the frame until that child can no longer read the slot.

The 65-element case changes the second interval to 1.0. It retains tick 2 while the simulation advances to tick 5, then [draws both revisions indirectly](#keep-the-draw-on-the-gpu) into the same ID texture. A probe at the center pixel sees the object at tick 2 and the background at tick 5. The first confirmation still returns object 713 after the redraw.

### Confirm a pick after a redraw

In [Beacon Towers](examples/picking/picking.go), the [renderer](examples/picking/scene.mjs) writes the visible object ID at each pixel into an `r32uint` texture. Create it with one layer, one sample and `RENDER_ATTACHMENT | COPY_SRC` usage. Bind it to the view with `lane.Texture(view, "ids")`.

Clamp the coordinates to the view before computing the row-major index. `Len` counts the texels in mip zero. `At` copies just the selected texel. The preview and confirmation share that copy, so the renderer can destroy the texture once every probe has submitted its copy.

The [browser check](examples/picking/verify.html) removes view 7 before confirming the pick. The confirmation still returns block 713 from view 7.

## Fields and numerical kernels

Use [linear](linear/linear.go) for row-major grids and volumes, homogeneous vectors and matrices. A Go structure or array can group independent handles. Ordinary Go loops build the component expressions once. Only components reachable from consumers require code in the browser.

The scalar fragment supports finite `float32` values, arithmetic, comparisons, `uint32` to `float32` conversion and `math.Float32bits` and `math.Float32frombits`. CPU inputs are finite numbers rounded to binary32. Storage and transfers preserve a 32-bit word. Use the two bit conversions in a word kernel to process floating-point fields. Keep intermediate values finite, avoid subnormal operands and results, and allow device rounding differences.

| Operator | Result for a nonempty field of length n |
|---|---|
| `Scan(x)` | Inclusive prefix sums modulo 2³² |
| `Rank(mask)` | Number of nonzero words through each position, including that position |
| `Gather(x, address)` | Word at each address, with zero for an out-of-range index |
| `ScatterMax(x, address)` | Largest unsigned word sent to each index, with zero for untouched indices and out-of-range writes discarded |
| `Compact(x, mask)` | Words with nonzero mask in source order, padded with zeros to length n |

Binary field operations require equal extents. Each collective materializes a result. When both inputs are ready on the CPU, `Compact` walks the mask once and advances the output position for each nonzero entry. GPU compaction uses a field of inclusive ranks so each selected word can find its destination independently.

Consider `Compact(EachIndex(id, objects), Each(visible, flags))`. On the CPU, one loop can compute both inputs and pack the result. When only the packed result is needed, that loop allocates just the output array. On the GPU, the rank pass can evaluate `visible` and the packing pass can compute `id` only for selected objects. The index passed to `id` is the object's position in the original field.

To pack positions and colors for the same visible objects, pass the same mask handle to both `Compact` calls in one event. The GPU stores can share one rank computation or one upload of CPU ranks. If that shared work fails, both receipts reject. Each store still owns its destination and receipt.

A GPU scan computes 64-word workgroup prefixes, scans private block totals in place and adds the preceding blocks' sums. A GPU scatter resolves collisions with an unsigned atomic maximum.

Large fields can span several rows of workgroups. The runtime chooses the fewest rows allowed by [`maxComputeWorkgroupsPerDimension`](https://www.w3.org/TR/webgpu/#limits), then the smallest width that covers every block. For example, a scan of 4,194,304 words needs 65,536 blocks in its first dispatch. With a limit of 65,535 per dimension, it uses two rows of 32,768. The shader uses the actual row width to preserve the original word indices.

The compiler can [fuse a pointwise calculation](MODEL.md#how-the-compiler-checks-a-plan) into its only consumer when the combined pass fits the device's binding limit. The shader can compute a word at its current index `i`. A read at another index still needs a buffer.

| GPU operation | Can compute at index `i` | Requires a buffer for |
|---|---|---|
| `Scan`, `Rank` | Input word | Block totals |
| `Gather` | Address | Data read at the computed address |
| `ScatterMax` | Data and address | Zero-initialized output for atomic updates |
| `Compact` | Data for a selected position | Ranks at the current, preceding and final positions |

For example, `Scan(Zip(add, x, y))` needs four storage bindings to run in one pass. Two bind the inputs, one binds the output and one binds the block totals. If the target has room for only three, the compiler computes the sums in a separate pass.

Run `go run ./cmd/lane explain ./cmd/lane/testdata/rounds view/shift/packed` to trace a [packing pass](cmd/lane/testdata/rounds/rounds.go). The shader reads the data and ranks, adds the original index to each selected word and writes directly to the caller's destination.

### Comparisons across devices

The two zeros compare equal, but `math.Float32bits` distinguishes them. Given negative and positive zero in either order, `min` selects negative zero and `max` selects positive zero. Because [WGSL](https://www.w3.org/TR/WGSL/#floating-point-evaluation) permits floating-point operations to ignore the sign of zero, the shader selects the original 32-bit word. Earlier arithmetic can still affect which values reach the comparison.

A Boolean comparison can expose a rounding difference. Consider a kernel that tests `float32(x+y) >= 3400182528` for two `uint32` inputs. If the sum is 3,400,182,447, [JavaScript](https://tc39.es/ecma262/multipage/numbers-and-dates.html#sec-math.fround) rounds up to 3,400,182,528. [WGSL](https://www.w3.org/TR/WGSL/#floating-point-conversion) also permits the lower neighbor, 3,400,182,272. The two values give opposite answers.

Adding a reader of `x` can [move the comparison](MODEL.md#what-placement-minimizes) between devices. If the application compares unsigned word totals, use `x+y >= 3400182528` and account for `uint32` wraparound. If it requires floating-point computation, [trace the operations](MODEL.md#tracing-float32-rounding) feeding the decision and check that every permitted rounding gives the same answer over the allowed inputs.

### Read the visible instance count

For the mask `[1, 0, 2]`, `Rank` yields `[1, 1, 2]` and `Scan` yields `[1, 1, 3]`. The last rank counts the visible objects. If the CPU needs that count, read one word and use it to admit the draw.

```go
ranks := lane.Rank(mask)
count := lane.Reduce(last, ranks)
draw, ready := lane.After(view, "draw", count)
lane.Now(draw, "instances", ready)
```

Define `func last(_, b uint32) uint32 { return b }`. Each pair keeps its right word and an odd tail advances unchanged. The root is the last rank for every nonempty input. When only the host needs that word, the compiler copies four bytes directly from the rank buffer.

The [simulation](examples/simulation/simulation.go) also exposes the same count to a preview. Run `go run ./cmd/lane explain ./examples/simulation visibleCount` to see the shared readback. The check page separately requests the whole field for comparison.

`At` runs a GPU collective in the event that selects from it. Multiple indices in one occurrence can share the device result. A new child that selects another word from the original expression runs the collective again. For repeated lookups, consider binding the whole field with `After` once and reading the resulting CPU snapshot. Keep the input loans alive through the last submission.

### Keep the draw on the GPU

A renderer can consume the count directly. The [visibility example](examples/visibility/visibility.go) accepts two nonempty GPU fields of equal length. Each nonzero mask word selects one ID.

```go
lane.Store(view, "vertices", lane.Compact(ids, mask))
lane.Store(view, "args", lane.Reduce(last, lane.Rank(mask)))
```

With the same `last` reducer, the compiler emits one invocation to write the last rank to the count slot.

Provide separate `STORAGE | VERTEX` and `STORAGE | INDIRECT` buffers. Initialize the four draw arguments to `[0, 1, 0, 0]` for one instance with zero offsets. Compaction fills the vertex prefix in source order and clears unused words up to the length of `ids`. A larger buffer keeps its remaining words.

The [browser check](examples/visibility/verify.html) calls `pass.drawIndirect(args, 0)` after opening the view. Both stores submit before the handler returns. Queue order allows the render pass to use the outputs immediately. Inspect both receipts to detect failures. Only the verification code reads back pixels and buffer contents.

Run `go run ./cmd/lane explain ./examples/visibility` to inspect the two stores. Both depend on one rank computation and require zero host transfers for resident inputs. A failed rank rejects both receipts. A missing argument buffer fails only the count store. A separately declared sum over a normalized mask retains its own execution and failure dependencies.

### Share the count with a preview

Keep the same count handle when the renderer, a preview and a child all need the answer.

```go
ranks := lane.Rank(mask)
count := lane.Reduce(last, ranks)
lane.Store(view, "args", count)
lane.Later(view, "count", count)
inspect, ready := lane.After(view, "inspect", count)
lane.Now(inspect, "instances", ready)
```

The scalar shader reads the last rank directly and writes both the argument and the word for readback. The store receipt, preview and child gate share the outcome of the four-byte map. Canceling the preview leaves the gate intact. Adding `lane.Later(view, "ranks", ranks)` starts a separate field download. The child can open while that download is still pending.

Run `go run ./cmd/lane explain ./cmd/lane/testdata/rounds view/draw/count` to trace the [combined case](cmd/lane/testdata/rounds/rounds.go).

### Confirm a stereo selection

The [voxel inspector](examples/inspection/inspection.go) pairs two `r32uint` images with a volume of object IDs from one revision. A probe selects one pixel in each eye and a voxel at `(z * height + y) * width + x`. Supply in-range coordinates and the actual dimensions. The compiler packs the three words into one 12-byte map. Canceling the left-eye preview leaves all three requirements for confirmation intact.

Run `go run ./cmd/lane explain ./examples/inspection object`. The confirmation returns the revision and the agreed ID, or zero for a disagreement or empty space. The [browser check](examples/inspection/verify.html) also destroys the device and restores the last scene on a replacement. The application retains the scene data and creates new resources and handlers. Outstanding requests stay bound to their original device.

## Choosing where to spend work

`Memo(x)` keeps the most recent arguments and result for a ready scalar kernel. One cache belongs to one declaration in one call to `create`. It compares primitive arguments with `Object.is`, including the sign of zero. Distinct occurrences retain independent result delivery.

For `lane.Memo(lane.Map(f, lane.Map(g, x)))`, an unchanged `x` skips both kernels when only `f` consumes the result of `g`. If `x` changes but `g(x)` stays equal, only `g` runs. A separate observer of `g(x)` keeps that computation outside the cache.

The [simulation](examples/simulation/simulation.go) requests one component of a matrix product. Run `go run ./cmd/lane explain ./examples/simulation component` to see which operations a repeated time step skips. Use memoization when the saved work exceeds the comparison cost.

`Cost(x, cpu, gpu)` prices a scalar kernel in units of one transferred word. In the simulation, a GPU velocity and a CPU time step can be multiplied on either device. CPU execution costs one readback plus six price units. GPU execution costs one upload, one readback and one price unit. Run `go run ./cmd/lane explain ./examples/simulation` to inspect the whole plan. Prices cannot override readiness, explicit placement or device constraints. They estimate relative cost. Measure CPU time and joules on the target device before drawing conclusions about energy use.

### Updating a reduction across frames

In the [simulation](examples/simulation/simulation.go), a CPU field supplies the addresses for a GPU gather. The engine can inspect the highest requested address as soon as the frame opens.

```go
high := lane.Reduce(higher, address)
lane.Memo(high)
lane.Now(view, "maxAddress", high)
```

Here `higher(x, y uint32) uint32` returns `max(x, y)`. The first frame builds the whole tree. On each subsequent frame of the same length, the handler scans the input words for changes. A single edit affects at most one pair per level. If that pair still has the same maximum, the update stops there. A change in length rebuilds the tree.

The [browser check](examples/simulation/verify.html) changes the final address and compares the results for both frames while the GPU computes the new lookup.

Choose `Memo` when edits are sparse or combining a pair is expensive. It retains a tree whose size grows linearly with the field. A private pointwise expression feeding the tree can also skip unchanged positions. Changing an `EachWith` parameter makes the handler reevaluate every affected word. A requested field snapshot still gets every word.

When most words change, try the [ordinary reduction](MODEL.md#ordered-reductions) first. It recomputes the tree using one 53-word scratch array shared by all ordinary CPU reductions in the same `create` call. It keeps no cache of previous inputs.

The cache belongs to the declaration and its `create` call. It retains private words and compares their values, so a new array can hit the cache. Wait for the last use of a borrowed input before editing it. Each occurrence retains its own result. A pending GPU reduction needs an explicit host snapshot before CPU reuse, for example through [`After`](MODEL.md#combining-requirements) on its input field.
