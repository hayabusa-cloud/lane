# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

**English** | [简体中文](README.zh-CN.md) | [Español](README.es.md) | [日本語](README.ja.md) | [Français](README.fr.md)

Write CPU and GPU computations in Go and run them in the browser.

## Overview

`lane` is a Go programming model and compiler for running computations across the CPU and GPU in a web browser. You write the calculations as Go functions and declare which parts of your application need each result and when.

Consider a [dashboard](#web-page--share-a-result-with-later) with two charts, View 7 and View 8. Each chart shows an alert if its tallest bar contains more than 20 samples. A click on View 7 should report the same answer as its alert, even if the GPU finishes View 8 first.

Opening a view and clicking it are both **events**. You declare each event once in Go. Each time you open a view, the calculation produces a new **version** of the result. Declaring the click as a child of the view ties it to the version the user clicked.

The click handler can start immediately and wait for that version with `Later`. Other decisions, such as moving a cursor in a game, need an answer on entry. You declare those with `Now`. The compiler considers these timing requirements together when it [plans work across the CPU and GPU](#how-consumers-determine-placement). In the dashboard’s default mode, the alert and all clicks on one view share a single *readback*, a four-byte copy from the GPU to the CPU.

At build time, `lane` runs your Go function `Build` once and generates a JavaScript module with any WGSL shaders needed for WebGPU. Your application imports the module, supplies inputs and displays the results. The browser needs no Go runtime.

[Run the examples](#run-the-examples) · [Inspect the plan](#inspect-the-plan) · [Use lane in a Go module](#use-lane-in-a-go-module) · [Computing model](MODEL.md) · [Browser integration](INTEGRATION.md)

## Run the examples

From the repository root, start the preview server with a 64-bit build of Go 1.27 or later.

```sh
go run ./examples/serve.go
```

The server compiles the examples at startup and serves them from memory over HTTP/2 with [zh2](https://code.hybscloud.com/zh2). Restart it after editing an example.

The default HTTPS certificate is temporary, so your browser may show a warning. To use a certificate your browser trusts for `127.0.0.1`, add `-cert cert.pem -key key.pem`.

Open these pages in a browser with WebGPU support. Each example shows a different point at which the application needs a result.

| Example | Result timing | Browser code | Readback |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#web-page--share-a-result-with-later) · Wait inside the click handler | `await press.results.inspect` | 4, 8 or 12 bytes per view |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` and `Later`](#2d-game--move-now-and-score-later) · Move the cursor immediately and count captures later | `step.results.cursor` | 4 bytes per step |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#3d-game--confirm-a-selection-with-after) · Wait for the ID before confirming | `await probe.ready.confirm` | 4 bytes per selection |

Open **Execution plan** on any page to see how the compiler placed the work. You can compare the plans even without WebGPU. To run the scripts below, use the browser console on the corresponding page with WebGPU enabled.

### Web page · Share a result with Later

On the dashboard, select **View 7**, then **New view**. The charts now show views 8 and 9, but the selection still reads `Picked view 7 · 20 or below`.

Start in **Alert only** mode. The [renderer](examples/dashboard/histogram.mjs) counts requests in each latency range on the GPU and finds the tallest bar in each half of the chart. The [dashboard](examples/dashboard/dashboard.go) compares the larger of those two counts with 20. Here is the declaration with its helper inlined.

```go
func Above(left, right uint32) bool { return max(left, right) > 20 }

func Build(view lane.Event) {
	left := lane.GPUInput[uint32](view, "left")
	right := lane.GPUInput[uint32](view, "right")
	high := lane.Map2(Above, left, right)
	lane.Later(view, "alert", high)
	press := view.Child("press")
	lane.Later(press, "inspect", high)
}
```

In Go, `high` is a `Value[bool]` that identifies the computation. Both calls to `Later` refer to it. In JavaScript, `open({ left, right })` creates a [view instance](MODEL.md#a-value-has-an-owner) and starts the readback. Calling `view.child("press")` ties a click to that particular view.

The click handler can start immediately and wait for the answer with `await press.results.inspect`. Each `Later` result has its own cancelable promise, but all clicks on the same view share the transfer. One view with ten clicks transfers four bytes. Two views with no clicks transfer eight.

Switch to **Show peaks**, then **Pin to GPU**. The alerts stay the same. Watch where the comparison runs and [how many bytes return](#how-consumers-determine-placement).

<details>
<summary>Browser console · Cancel the alert and keep the click</summary>

```js
const { create } = await import("./dashboard.mjs");
const adapter = await navigator.gpu.requestAdapter();
const device = await adapter.requestDevice();
const open = await create(device);

function word(count) {
  const buffer = device.createBuffer({
    size: 4, usage: GPUBufferUsage.STORAGE, mappedAtCreation: true,
  });
  new DataView(buffer.getMappedRange()).setUint32(0, count, true);
  buffer.unmap();
  return buffer;
}

for (const count of [20, 21]) {
  const left = word(19), right = word(count);
  const view = open({ left, right });
  const press = view.child("press");
  const alert = view.results.alert.catch(error => error.name);
  view.cancel("alert");
  view.close();
  console.log(count, await alert, await press.results.inspect);
  left.destroy();
  right.destroy();
}
device.destroy();
```

The console prints `20 AbortError false` and `21 AbortError true`. Canceling the alert rejects its promise. Closing the view prevents new clicks and lets the existing click finish. The [dashboard check](https://127.0.0.1:8080/verify.html) compares the result with a handwritten WebGPU pass.

</details>

### 2D game · Move now and score later

In [Drift](examples/particles/index.html), move the ring with the pointer or arrow keys and press **Step**. The cursor coordinates appear immediately. The score changes when the GPU reports how many gold particles entered the ring. Press **Play** to collect 160 in 480 steps.

The [Go program](examples/particles/particles.go) declares both results in `Build`. Each step starts with two coordinates on the CPU and 8,192 particles on the GPU.

```go
x := lane.CPUInput[uint32](step, "x")
y := lane.CPUInput[uint32](step, "y")
cursor := lane.Map2(center, x, y)
lane.Now(step, "cursor", cursor)

field := lane.GPUInput[[]uint32](step, "field")
next := lane.EachWith(drift, field, cursor)
lane.Store(step, "vertices", next)
lane.Later(step, "caught", lane.Reduce(add, lane.Each(hit, next)))
```

`Now` lets the [game](examples/particles/game.mjs) read the packed cursor immediately. `EachWith` uses that same four-byte word for every particle. `Store` writes the updated field into a 32 KiB buffer that the [renderer](examples/particles/field.mjs) draws from directly.

`Reduce` adds up the new captures. Only that four-byte count comes back to the CPU. Once the draw has been submitted and the count has arrived, the game swaps the two buffers for the next step.

<details>
<summary>Browser console · Catch one of two particles</summary>

```js
const { create } = await import("./particles.mjs");
const adapter = await navigator.gpu.requestAdapter();
const device = await adapter.requestDevice();
const open = await create(device);
const { STORAGE, COPY_DST, VERTEX } = GPUBufferUsage;
const field = device.createBuffer({ size: 8, usage: STORAGE | COPY_DST });
const vertices = device.createBuffer({ size: 8, usage: STORAGE | VERTEX });

const gold = 1 << 30;
device.queue.writeBuffer(field, 0, new Uint32Array([gold | 99, gold | 66]));
const step = open({ x: 100, y: 1, field, vertices });
const { cursor, caught } = step.results;
step.close();
await step.results.vertices;
console.log(cursor, await caught);
device.destroy();
```

The console prints `1124 1`. The cursor encodes `(100, 1)` as `100 + 1024`. One particle reaches the center. The other lands 33 units away, just outside the ring’s radius of 32. The [browser check](https://127.0.0.1:8080/particles/verify.html) compares every particle with a separate calculation.

</details>

### 3D game · Confirm a selection with After

In Beacon Towers, the preview can wait for the GPU to identify a block. The game needs that ID as soon as confirmation starts.

Select the gold roof at the center of view 7. Rotate the camera, choose **New view**, then **Confirm selection**. The game reports `Confirmed block 713 from view 7`. Confirm the gold tower in three different views to win.

To identify the block you see, the [renderer](examples/picking/scene.mjs) writes its color and object ID using the same depth test. The [game](examples/picking/index.html) keeps the coordinates within the 512 × 384 image. A [probe](examples/picking/picking.go) reads the ID at that pixel from the `r32uint` texture.

```go
func address(x, y uint32) uint32 { return y*512 + x }

func Build(view lane.Event) {
	ids := lane.Texture(view, "ids")
	probe := view.Child("probe")
	x := lane.CPUInput[uint32](probe, "x")
	y := lane.CPUInput[uint32](probe, "y")
	id := lane.At(ids, lane.Map2(address, x, y))
	lane.Later(probe, "preview", id)

	confirm, ready := lane.After(probe, "confirm", id)
	lane.Now(confirm, "id", ready)
}
```

The preview and confirmation share one four-byte readback. `After` creates the `confirm` child event and requires the ID to be ready before that event can start. It returns a handle, `ready`, that you can pass to `Now`. Passing the original `id` to `Now` fails at compile time.

In JavaScript, run `await probe.ready.confirm` before calling `probe.child("confirm")`. An early call throws without queuing the event.

<details>
<summary>Browser console · Close the scene before confirming</summary>

```js
const { renderer } = await import("./scene.mjs");
const adapter = await navigator.gpu.requestAdapter();
const device = await adapter.requestDevice();
const draw = await renderer(device);
const scene = draw(document.createElement("canvas"), 7);
const probe = scene.probe(256, 163);
scene.close();

await probe.ready.confirm;
console.log(await probe.results.preview, probe.child("confirm").results.id);
probe.close();
device.destroy();
```

The console prints `713 713`. Closing the scene prevents new probes. The existing probe retains the selected ID. The [selection check](https://127.0.0.1:8080/picking/verify.html) also covers scoring and restart.

</details>

For an existing child, pass `lane.Require(confirm, id)` to `Now`. Several helpers can [add requirements independently](MODEL.md#combining-requirements). In the [two-point example](cmd/lane/testdata/requirements/requirements.go), one readiness promise covers both endpoints and a label array. The [browser check](https://127.0.0.1:8080/requirements/verify.html) confirms two selections in reverse order.

## Inspect the plan

To see how the compiler shares the dashboard result, open a second terminal at the repository root. Like the preview server, all three commands [run the package’s initialization code and `Build`](MODEL.md#translation-and-checks).

```sh
go run ./cmd/lane check ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard inspect
go run ./cmd/lane build ./examples/dashboard
```

`check` reports two events, two results and four bytes transferred. The output of `explain` traces the click’s `inspect` result back to the view that computed it.

```text
view/press/inspect: Later Above(left, right), bound to view (1 parent hop)
  v0 = GPU input view/left (STORAGE, binding 0), keep through GPU submission at view
  v1 = GPU input view/right (STORAGE, binding 1), keep through GPU submission at view
  v2 = GPU (automatic) Above(v0, v1) at dashboard.go:17:10
  copy 4 bytes for v2 once per view, decode word 0 (4 bytes in one map)
  share the same word with view/alert
```

The click is one step below its parent view, shown here as `1 parent hop`. The GPU evaluates `Above` once per view. Both handlers read the same four bytes, labeled `word 0`. Omit `inspect` to see the [full plan](MODEL.md#reading-a-plan). If several results share a name, use the full path `view/press/inspect`.

`build` writes the module to `lane.mjs` in the current directory. Add `-export-plan` to include the full explanation as a string named `plan` that you can import alongside `create`. The preview uses this option so each page shows the plan that produced its module.

**Try changing the timing.** Replace `lane.Later(press, "inspect", high)` with `lane.Now(press, "inspect", high)` and rerun `check`. The types still match, but the [readiness check fails](MODEL.md#diagnosing-a-rejected-now). The click may arrive before the GPU result.

- To start the click handler immediately, restore `Later` and use `await press.results.inspect` inside the handler.
- To read the flag immediately on entry, use `lane.Now(press, "inspect", lane.Require(press, high))`. Run `await view.ready.press` before starting the handler, then read `view.child("press").results.inspect` directly.

## Use lane in a Go module

To use the same example in your own Go module, create `dashboard/dashboard.go`. Start with `package dashboard` and `import "code.hybscloud.com/lane"`, then add the two functions from the [dashboard example](#web-page--share-a-result-with-later). Run the commands below from your module root. If you are using a local checkout of `lane`, add a `replace` directive first.

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

Suppose your renderer writes the two peaks for each view into `STORAGE` buffers on the same WebGPU `device`. Let `left7` and `right7` hold 19 and 20, and `left8` and `right8` hold 19 and 21. In a browser module, open both views and await the newer alert first.

```js
import { create } from "./dashboard.mjs";

const open = await create(device);
const view7 = open({ left: left7, right: right7 });
const press = view7.child("press");
const view8 = open({ left: left8, right: right8 });
view7.close();

console.log(await view8.results.alert, await press.results.inspect);
view8.close();
```

The console prints `true false`. The alert shows that the tallest bar in view 8 exceeded 20 samples. Even after `view7.close()`, the click still reports the result for view 7, where no bar exceeded 20. Reuse `open` for subsequent views. A CPU-only module needs just `await create()`.

## How consumers determine placement

The three buttons on the [dashboard](https://127.0.0.1:8080/) select separately compiled Go programs. Each uses the same `Above` function. In the first two, `Map2` lets the compiler choose where to run it.

| Mode | What the CPU needs | Where `Above` runs | GPU → CPU per view |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | Flag | GPU | 4 bytes |
| [Show peaks](examples/dashboard/details/details.go) | Both peaks and the flag | CPU | 8 bytes |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | Both peaks and the flag, with `OnGPU2` | GPU | 12 bytes |

**Show peaks** adds two calls to `Later` for the inputs. Once both counts reach the CPU, it can compute the flag with no extra transfer. **Pin to GPU** makes the GPU compute the flag as well, so the CPU must receive a third word. Compare the plans from the repository root.

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

**Placement** tells you where a function runs. [**Readiness**](MODEL.md#when-an-answer-becomes-usable) tells you when you can use its result. Even in **Show peaks**, the CPU must wait for both counts. Asking for the flag with `Now` would fail at compile time.

Automatic placement keeps scalar operations on the CPU when all inputs are ready there. Where it has a choice, the compiler [minimizes the combined cost](MODEL.md#what-placement-minimizes) of scalar transfers and execution. `Cost` sets execution prices in units of one transferred word. Prices default to zero. The model counts one occurrence per event and excludes frequency and latency.

## Events, kernels and data

- Declare events and values on one goroutine during `Build`. An event can read its own values and those of any ancestor, including its parent. Pass a handle to [other Go packages](MODEL.md#composing-go-packages) to share a computation. Two calls to `Map` declare two computations.
- Give inputs, children and results distinct names within each event. Use nonblank UTF-8 names without `/`, CR, LF or NUL.
- A *kernel* is a Go function translated for the browser. Pass a pure, named, non-generic function directly to the operator. It takes one or two scalars and returns one scalar. The [kernel rules](MODEL.md#kernel-rules) cover expressions, eager evaluation and numerical limits.

### Inputs and fields

Supply inputs by name when you open an event. A single value such as a `uint32` is a *scalar*. An array of 32-bit words is a *field*. For `GPUInput`, pass an unmapped `GPUBuffer` on the device you passed to `create`.

| Go type | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · Integer from 0 through 2³² − 1 | First little-endian word of a `STORAGE` buffer |
| `bool` | `boolean` | Same layout as `uint32`. Any nonzero word is true. |
| `float32` | `number` · Finite after rounding to binary32 | First word of a `STORAGE` buffer interpreted as `f32` |
| `[]uint32` | `Uint32Array` | Size in bytes divisible by four. Use `COPY_SRC` for selection or direct readback, `STORAGE` for computation, or both as needed. |

`Len` reads the word count, which can be zero, without fetching elements. For `At`, supply an [in-range index ready on the CPU](MODEL.md#when-the-index-is-pending). In one occurrence, [reusing the field and index handles](MODEL.md#sharing-a-selected-word) shares one four-byte copy per GPU source.

Use `Each` to transform each word or `EachIndex` to include its position. [`EachWith`](MODEL.md#one-scalar-for-a-field) supplies the same ready scalar to every word, such as the time step for a frame. `Zip` combines equal-length fields. Whole-field results, stores and reductions require nonempty fields.

[`Reduce`](MODEL.md#ordered-reductions) combines adjacent pairs in the same order on the CPU and GPU. For example, subtracting the words in `[10, 3, 5, 1, 2]` gives `((10 - 3) - (5 - 1)) - 2 = 1`. If only a few words change between frames, [`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) can save work on a ready CPU reduction by keeping the previous tree in memory.

For example, an [indirect draw](examples/visibility/visibility.go) needs both the visible object IDs and their count. Given IDs `[7, 4, 9]` and a mask `[1, 0, 2]`, each nonzero mask entry selects the corresponding ID.

| Operation | Result | Meaning |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | Keep selected IDs in order and pad with zeros. |
| `Rank` | `[1, 1, 2]` | Count selections through each position. The last word gives the vertex count. |

When the CPU needs only the packed IDs, the compiler can compute each ID and mask entry in the same loop that packs the selected IDs.

### Buffer lifetime

- Keep borrowed fields unchanged through the last CPU read or GPU submission, including uses by descendants. Each returned `Uint32Array` is an [independent snapshot](MODEL.md#field-snapshots).
- Give each `Store` a distinct, unmapped `STORAGE` buffer large enough for the result. Keep it separate from inputs and other active destinations. Use `await occurrence.results[name]` to get the buffer back. The receipt can reject after submission.
- If you cancel the receipt for a delayed write, [await local cleanup](MODEL.md#store-receipts-and-buffer-reuse) with `await occurrence.done` before reuse. Children and GPU work may still be running.
- After device loss, call `create` with a replacement device.

## Larger examples

The simulation carries positions from one frame to the next. Run `go run ./cmd/lane explain ./examples/simulation moved` and look for `carry view/moved into view/positions on the next revision`. When the frame commits, its `moved` result becomes the `positions` input for the next frame.

| Browser check | What to follow in the source |
|---|---|
| [Parallel computation](https://127.0.0.1:8080/parallel/verify.html) | Compare the CPU and GPU results for the [same function](examples/parallel/transform/transform.go), then follow a [CPU result into the next GPU pass](examples/parallel/parallel.go). |
| [Mixed fields](https://127.0.0.1:8080/fields/verify.html) | [Two stores and a reduction](examples/fields/fields.go) share one upload. |
| [Simulation](https://127.0.0.1:8080/simulation/verify.html) | `Carry` commits [the CPU tick and GPU positions](INTEGRATION.md#a-frame-is-a-version) together. If either update fails, the revision stays unchanged. |
| [Indirect drawing](https://127.0.0.1:8080/visibility/verify.html) | The [draw](INTEGRATION.md#keep-the-draw-on-the-gpu) keeps the packed IDs and vertex count on the GPU. |
| [Stereo selection](https://127.0.0.1:8080/inspection/verify.html) | [Both eye images and a voxel](INTEGRATION.md#confirm-a-stereo-selection) must agree on one object ID in the same revision. |

## Tests and benchmarks

- `go test ./...` checks the compiler and Go reference implementation. With Node.js 22 or later, it also replays completion orders on a simulated device.
- `go run ./examples/serve.go -verify google-chrome` runs the [browser checks](MODEL.md#browser-checks) with Chromium and SwiftShader, a software WebGPU adapter. Use the interactive preview to test hardware.
- The [benchmark guide](BENCHMARKS.md) shows how to measure compilation, Go replay and browser delivery separately.

## License

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
