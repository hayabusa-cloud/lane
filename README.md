# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

**English** | [简体中文](README.zh-CN.md) | [Español](README.es.md) | [日本語](README.ja.md) | [Français](README.fr.md)

Write CPU and GPU computations in Go and run them in the browser.

## Overview

`lane` is a Go programming model and compiler for computations that span the CPU and GPU in a web browser. You write functions in Go and declare which parts of your application need each result and when.

Each view on the [dashboard](#web-page--share-a-result-with-later) shows a latency chart. An alert tells you whether any bar represents more than 20 requests. If you click view 7 just before the dashboard refreshes, the result should match the alert on view 7, even if the application reads the alert for view 8 first.

Opening a view and clicking it are both **events**. You declare each event once in Go. Each time you open a view, it gets its own **version** of the result. Declaring the click as a child of the view binds it to that version.

Use `Later` if the click handler can start immediately and wait for the answer. Use `Now` if the answer must be ready when the event starts.

The compiler considers all uses of a value together to [decide where to compute it](#how-consumers-determine-placement) and which transfers to share. In the dashboard’s default mode, the alert and every click on a view share one *readback*, a four-byte copy from the GPU to the CPU.

At build time, `lane` runs your Go function `Build` once to collect the declarations. It generates a JavaScript module with any WGSL shaders needed for WebGPU. Your application imports the module and supplies the inputs for each event. The browser needs no Go runtime.

[Use lane in a Go module](#use-lane-in-a-go-module) · [Run the examples](#run-the-examples) · [Inspect the plan](#inspect-the-plan) · [Events, kernels and data](#events-kernels-and-data) · [Tests and benchmarks](#tests-and-benchmarks)

## Use lane in a Go module

The [dashboard](#web-page--share-a-result-with-later) starts with two counts from the GPU. Its [renderer](examples/dashboard/histogram.mjs) finds the tallest bar in each half of a latency chart. `Above` checks whether either count exceeds 20 requests.

### Declare the alert in Go

In a module that uses Go 1.27 or later, create `dashboard/dashboard.go`. Start with `package dashboard` and `import "code.hybscloud.com/lane"`, then add the functions below. This example puts the body of the [dashboard’s `Alert` helper](examples/dashboard/dashboard.go) directly in `Build`.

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

In Go, `high` is a `lane.Value[bool]` handle for the alert flag. Passing the same handle to both calls to `Later` lets the alert and the click share one comparison.

Run these commands from your module root to add `lane` and generate `dashboard.mjs`. If you use a local checkout of `lane`, add a `replace` directive first.

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

### Read the results in JavaScript

Run this code in a browser module next to `dashboard.mjs`, served over HTTPS or from localhost. You can also [start the examples](#run-the-examples) and paste it into the dashboard’s browser console.

The `word` helper puts each peak count into a WebGPU `STORAGE` buffer. The example opens views 7 and 8, then reads the newer alert before the result of the click on view 7.

```js
const { create } = await import("./dashboard.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const open = await create(device);

  function word(count) {
    const buffer = device.createBuffer({
      size: 4, usage: GPUBufferUsage.STORAGE, mappedAtCreation: true,
    });
    new DataView(buffer.getMappedRange()).setUint32(0, count, true);
    buffer.unmap();
    return buffer;
  }

  const view7 = open({ left: word(20), right: word(17) });
  const press = view7.child("press");
  const view8 = open({ left: word(18), right: word(21) });
  view7.close();

  console.log(await view8.results.alert, await press.results.inspect);
  view8.close();
} finally {
  device.destroy();
}
```

The console prints `true false`. The tallest bar in view 8 has 21 requests. Even after `view7.close()`, the click reports the result for view 7, where the tallest bar has 20.

In an application, reuse `open` across views. Call `device.destroy()` only when the application has finished using the device. For a CPU-only module, call `await create()` without a device. To make [initialization cancelable](MODEL.md#opening-and-closing-events), pass an `AbortSignal` as the second argument to `create(device, signal)`.

## Run the examples

From the repository root, start the preview server with a 64-bit build of Go 1.27 or later.

```sh
go run ./examples/serve.go
```

The server compiles the examples at startup and serves them from memory over HTTP/2 using [zh2](https://code.hybscloud.com/zh2). Restart it after editing an example.

The default HTTPS certificate is temporary, so your browser may show a warning. To use a certificate your browser trusts for `127.0.0.1`, add `-cert cert.pem -key key.pem`.

Open these three interactive examples in a browser with WebGPU support. The same server also hosts the [larger examples](#larger-examples).

| Example | Result timing | Browser code | Readback |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#web-page--share-a-result-with-later) · Wait inside the click handler | `await press.results.inspect` | 4, 8 or 12 bytes per view |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` and `Later`](#2d-game--move-now-and-score-later) · Move immediately and score later | `step.results.cursor` and `await step.results.caught` | 4 bytes per step |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#3d-game--confirm-a-selection-with-after) · Wait for the ID before confirming | `await probe.ready.confirm` | 4 bytes per selection |

Expand **Execution plan** on any page to see which operations run on each device. You can compare plans without WebGPU. The console examples require WebGPU and run on their respective pages.

### Web page · Share a result with Later

In **Alert only** mode, click **View 7**, then **New view**. The dashboard now shows views 8 and 9. The selection still reads `Picked view 7 · 20 or below`.

The [Go declaration](#declare-the-alert-in-go) gives the alert and each click the same flag. In JavaScript, `open({ left, right })` creates a [view instance](MODEL.md#a-value-has-an-owner) and starts the readback. The click handler calls `view.child("press")` on that instance and reads the answer with `await press.results.inspect`.

Each `Later` request has its own cancelable promise. Ten clicks on one view still share the same four bytes. Opening two views transfers eight bytes even if nobody clicks.

Switch to **Show peaks**, then **Pin to GPU**. The alerts stay the same. Compare where the calculation runs and [how many bytes return to the CPU](#how-consumers-determine-placement).

<details>
<summary>Browser console · Cancel the alert and keep the click</summary>

```js
const { create } = await import("./dashboard.mjs");
const { histogram, samples } = await import("./histogram.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const open = await create(device);
  const draw = await histogram(device);

  for (const number of [7, 8]) {
    const view = draw(document.createElement("canvas"), samples(number), open);
    const press = view.child("press");
    const alert = view.results.alert.catch(error => error.name);
    view.cancel("alert");
    view.close();
    console.log(number, await alert, await press.results.inspect);
  }
} finally {
  device.destroy();
}
```

The console prints `7 AbortError false` and `8 AbortError true`. Canceling the alert rejects its promise. Closing the view prevents new clicks and lets the existing click finish. The [dashboard check](https://127.0.0.1:8080/verify.html) compares the result with a handwritten WebGPU pass.

</details>

### 2D game · Move now and score later

In [Drift](examples/particles/index.html), move the ring with the pointer or arrow keys and press **Step**. The cursor coordinates appear immediately. The score changes when the GPU reports how many gold particles entered the ring. Press **Play** to collect 160 in 480 steps.

Each step starts with two cursor coordinates on the CPU and 8,192 particles on the GPU. The [Go program](examples/particles/particles.go) declares both the immediate cursor position and the deferred capture count in `Build`.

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

`Now` lets the [game](examples/particles/game.mjs) read the cursor position immediately. The CPU packs both coordinates into one four-byte word and uploads it once per step. `EachWith` uses that word for every particle. `Store` writes the updated particles to a 32 KiB buffer that the [renderer](examples/particles/field.mjs) draws from directly.

`Reduce` sums the new captures. The GPU sends just that four-byte count back to the CPU. After submitting the draw and receiving the count, the game swaps the buffers for the next step.

<details>
<summary>Browser console · Catch one of two particles</summary>

```js
const { create } = await import("./particles.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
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
} finally {
  device.destroy();
}
```

The console prints `1124 1`. The cursor encodes `(100, 1)` as `100 + 1024`. One particle reaches the center. The other lands 33 units away, just outside the ring’s radius of 32. The [browser check](https://127.0.0.1:8080/particles/verify.html) compares every particle with a separate calculation.

</details>

### 3D game · Confirm a selection with After

In Beacon Towers, a preview can start while the GPU is still identifying a block. Confirmation can start only once the block ID is ready.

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

The preview and confirmation share one four-byte readback. `After` declares a child event, `confirm`, that can start only when the ID is ready. The returned handle `ready` carries that guarantee, so `Now` can use it. Passing the original `id` to `Now` fails at compile time.

In JavaScript, use `await probe.ready.confirm` before calling `probe.child("confirm")`. An early call throws without queuing the event.

<details>
<summary>Browser console · Close the scene before confirming</summary>

```js
const { renderer } = await import("./scene.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const draw = await renderer(device);
  const scene = draw(document.createElement("canvas"), 7);
  const probe = scene.probe(256, 163);
  scene.close();

  await probe.ready.confirm;
  console.log(await probe.results.preview, probe.child("confirm").results.id);
  probe.close();
} finally {
  device.destroy();
}
```

The console prints `713 713`. Closing the scene prevents new probes. The existing probe retains the selected ID. The [selection check](https://127.0.0.1:8080/picking/verify.html) also covers scoring and restart.

</details>

For an existing child, pass `lane.Require(confirm, id)` to `Now`. Several helpers can [add requirements independently](MODEL.md#combining-requirements). In the [two-point example](cmd/lane/testdata/requirements/requirements.go), one readiness promise covers both endpoints and a label array. The [browser check](https://127.0.0.1:8080/requirements/verify.html) confirms two selections in reverse order.

### Larger examples

Open a page to run its check, then follow the source links to see how the program works.

| Browser check | What to follow in the source |
|---|---|
| [Parallel computation](https://127.0.0.1:8080/parallel/verify.html) | Compare the CPU and GPU results for the [same function](examples/parallel/transform/transform.go), then follow a [CPU result into the next GPU pass](examples/parallel/parallel.go). |
| [Mixed fields](https://127.0.0.1:8080/fields/verify.html) | [Two stores and a reduction](examples/fields/fields.go) share one upload. |
| [Simulation](https://127.0.0.1:8080/simulation/verify.html) | `Carry` commits [the CPU tick and GPU positions](INTEGRATION.md#a-frame-is-a-version) together. If either update fails, the revision stays unchanged. |
| [Indirect drawing](https://127.0.0.1:8080/visibility/verify.html) | The [draw](INTEGRATION.md#keep-the-draw-on-the-gpu) keeps the packed IDs and vertex count on the GPU. |
| [Stereo selection](https://127.0.0.1:8080/inspection/verify.html) | [Both eye images and a voxel](INTEGRATION.md#confirm-a-stereo-selection) must agree on one object ID in the same revision. |

The simulation carries positions from one frame to the next. Run `go run ./cmd/lane explain ./examples/simulation moved` and look for `carry view/moved into view/positions on the next revision`. When the frame commits, its `moved` result becomes the `positions` input for the next frame.

## Inspect the plan

Trace the dashboard’s `inspect` result without a GPU or a running preview server. Run these commands from the repository root. Each one [runs the package’s initialization code and `Build`](MODEL.md#translation-and-checks).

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

`1 parent hop` means the click reads a value from its parent view. The GPU evaluates `Above` once per view. The alert and the click both read `word 0`, the same four bytes. Omit `inspect` to see the [full plan](MODEL.md#reading-a-plan). If several results share a name, use the full path `view/press/inspect`.

`build` writes the module to `lane.mjs` in the current directory. Add `-export-plan` to include the full explanation as a string named `plan` that you can import alongside `create`. The preview uses this option so each page shows the plan that produced its module.

### How consumers determine placement

The [dashboard](https://127.0.0.1:8080/) switches between three separately compiled Go programs. All three use the same `Above` function. In the first two, `Map2` leaves the choice of CPU or GPU to the compiler.

| Mode | What the CPU needs | Where `Above` runs | GPU → CPU per view |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | Flag | GPU | 4 bytes |
| [Show peaks](examples/dashboard/details/details.go) | Both peaks and the flag | CPU | 8 bytes |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | Both peaks and the flag, with `OnGPU2` | GPU | 12 bytes |

The difference between **Alert only** and **Show peaks** is what the CPU needs to display. The [details panel](examples/dashboard/details/details.go) reuses the `Alert` helper unchanged and asks for the two counts as well.

```go
left, right := dashboard.Alert(view)
lane.Later(view, "leftCount", left)
lane.Later(view, "rightCount", right)
```

Once both counts reach the CPU, it can compute the flag without another transfer. **Pin to GPU** uses `OnGPU2` to keep the comparison on the GPU, so the CPU needs a third word for the flag. Compare the three plans from the repository root.

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

With automatic placement, scalar operations stay on the CPU when all their inputs are ready there. Where the compiler has a choice, it [minimizes the combined cost](MODEL.md#what-placement-minimizes) of scalar transfers and execution. `Cost` lets you price execution on each device in units of one 32-bit word transferred. Both prices default to zero. The model counts each event once and excludes event frequency and latency.

### Check when a result is ready

**Placement** tells you where the function runs. [**Readiness**](MODEL.md#when-an-answer-becomes-usable) tells you when its result is available. In **Show peaks**, `Above` runs on the CPU but still waits for both counts from the GPU. Requesting the flag with `Now` would fail at compile time.

In [your Go module](#use-lane-in-a-go-module), replace `lane.Later(press, "inspect", high)` with `lane.Now(press, "inspect", high)` in `dashboard/dashboard.go`. Run `go run code.hybscloud.com/lane/cmd/lane check ./dashboard` from the module root. The Go types still match. The [readiness check fails](MODEL.md#diagnosing-a-rejected-now) because a click can arrive before the GPU result.

- To start handling the click immediately, restore `Later` and use `await press.results.inspect` when you need the answer.
- To read the flag on entry, use `lane.Now(press, "inspect", lane.Require(press, high))`. In the JavaScript example, insert `await view7.ready.press` before `const press = view7.child("press")`. You can then read `press.results.inspect` without `await`.

After either change, rebuild `dashboard.mjs` and reload your page. Both versions print `true false`.

## Events, kernels and data

[Computing model](MODEL.md) · [Browser integration](INTEGRATION.md)

- Declare events and values on one goroutine during `Build`. An event can read its own values and those of any ancestor, including its parent. Pass a handle to [other Go packages](MODEL.md#composing-go-packages) to share a computation. Two calls to `Map` declare two computations.
- Give inputs, children and results distinct names within each event. Use nonblank UTF-8 names without `/`, CR, LF or NUL.
- A *kernel* is a Go function translated for the browser. Pass a pure, named, non-generic function directly to the operator. It takes one or two scalars and returns one scalar. The [kernel rules](MODEL.md#kernel-rules) cover expressions, eager evaluation and numerical limits.

### Result timing

| Go | How the browser uses the result |
|---|---|
| `Now` | Read `event.results[name]` as soon as the event starts. |
| `Later` | Use `await event.results[name]` when you need the answer. The event can start while the result is pending. |
| `After` | Declare a new child that waits for an ancestor’s value. Use `await parent.ready[name]` before opening the child. |
| `Require` | Add a requirement to an existing child. The same `parent.ready[name]` promise covers all its requirements. |

### Inputs and fields

Supply inputs by name when you open an event. A single value such as a `uint32` is a *scalar*. An array of 32-bit words is a *field*. For `GPUInput`, pass an unmapped `GPUBuffer` on the device you passed to `create`.

| Go type | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · Integer from 0 through 2³² − 1 | First little-endian word of a `STORAGE` buffer |
| `bool` | `boolean` | Same layout as `uint32`. Any nonzero word is true. |
| `float32` | `number` · Finite after rounding to binary32 | First word of a `STORAGE` buffer interpreted as `f32` |
| `[]uint32` | `Uint32Array` | Size in bytes divisible by four. Use `COPY_SRC` for selection or direct readback, `STORAGE` for computation, or both as needed. |

### Field operations

`Len` reads the word count, which can be zero, without fetching elements. For `At`, supply an [in-range index ready on the CPU](MODEL.md#when-the-index-is-pending). In one occurrence, [reusing the field and index handles](MODEL.md#sharing-a-selected-word) shares one four-byte copy per GPU source.

Use `Each` to transform each word or `EachIndex` to include its position. [`EachWith`](MODEL.md#one-scalar-for-a-field) supplies the same ready scalar to every word, such as the time step for a frame. `Zip` combines equal-length fields. Whole-field results, stores and reductions require nonempty fields.

[`Reduce`](MODEL.md#ordered-reductions) combines adjacent pairs in the same order on the CPU and GPU. For example, subtracting the words in `[10, 3, 5, 1, 2]` gives `((10 - 3) - (5 - 1)) - 2 = 1`. If only a few words change between frames, [`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) can save work on a ready CPU reduction by keeping the previous tree in memory.

The [indirect draw example](examples/visibility/visibility.go) needs the IDs of visible objects and their count. Given IDs `[7, 4, 9]` and a mask `[1, 0, 2]`, each nonzero entry selects the corresponding ID.

| Operation | Result | Meaning |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | Keep selected IDs in order and pad with zeros. |
| `Rank` | `[1, 1, 2]` | Count selected IDs through each position. In this point draw, the last word gives the vertex count. |

When the CPU needs only the packed IDs, the compiler can compute each ID and mask entry in the same loop that packs the selected IDs.

### Buffer lifetime

- Keep borrowed fields unchanged through the last CPU read or GPU submission, including uses by descendants. Each returned `Uint32Array` is an [independent snapshot](MODEL.md#field-snapshots).
- Give each `Store` a distinct, unmapped `STORAGE` buffer large enough for the result. Keep it separate from inputs and other active destinations. Use `await occurrence.results[name]` to get the buffer back. The receipt can reject after submission.
- If you cancel the receipt for a delayed write, [await local cleanup](MODEL.md#store-receipts-and-buffer-reuse) with `await occurrence.done` before reuse. Children and GPU work may still be running.
- After device loss, call `create` with a replacement device.

## Tests and benchmarks

- `go test ./...` checks the compiler and Go reference implementation. With Node.js 22 or later, it also replays completion orders on a simulated device.
- `go run ./examples/serve.go -verify google-chrome` runs the [browser checks](MODEL.md#browser-checks) with SwiftShader, a software WebGPU adapter. Replace `google-chrome` with the path to another Chromium browser if needed. To let the browser choose the adapter, add `-software=false` and check which adapter it reports.
- The [benchmark guide](BENCHMARKS.md) shows how to measure compilation, Go replay and browser delivery separately.

## License

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
