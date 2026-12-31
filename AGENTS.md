# lane

`lane` compiles Go declarations into JavaScript and WebGPU shaders. Start with the event that needs each result.

## Declare the work

- Use one goroutine in `Build(view lane.Event)`. Each event can use its own values and those of its ancestors.
- [Share a `lane.Value[T]` handle](MODEL.md#composing-go-packages) across helpers to reuse one declaration. Calling `Map` twice declares two operations.
- `Map` and `Map2` choose CPU or GPU placement. Pass pure, named, nonrecursive [kernels](MODEL.md#kernel-rules) directly. In kernels, call helpers by name and bind one variable per `:=`.

## Choose when to wait

Each [event occurrence](MODEL.md#a-value-has-an-owner) owns a version of its values. On the [dashboard](agents/delivery.md), `view7.child("press")` reads view 7’s flag even if view 8 finishes first.

| Need | Declare in Go | Use in the browser |
|---|---|---|
| Read on entry | `lane.Now(e, name, x)` | Read `event.results[name]` directly. |
| Read later | `lane.Later(e, name, x)` | Await `event.results[name]` or cancel just this delivery with `event.cancel(name)`. |
| New child waiting for `x` | `child, ready := lane.After(parent, name, x)` | Await `parent.ready[name]` before calling `parent.child(name, inputs)`. |
| Existing child waiting for `x` | `ready := lane.Require(child, x)` | One promise covers all the child’s requirements. |

`After` and `Require` take an ancestor’s value. Use `ready` with `lane.Now` in the child. The original handle may remain pending. [`OnCPU`](MODEL.md#when-an-answer-becomes-usable) can still require a GPU readback.

## Browser events

- Reuse the function returned by `await create(device)`. Omit the device for CPU-only modules. After device loss, call `create` with a replacement device.
- [`parent.close()`](MODEL.md#opening-and-closing-events) prevents new children. Existing children, pending results and submitted work continue.

## Fields and buffers

- Use `At` for one word at an in-range, CPU-ready index. Keep borrowed fields immutable through their [last use](agents/storage.md), including descendant reads.
- Give each `Store` a distinct destination. After canceling a delayed [receipt](MODEL.md#store-receipts-and-buffer-reuse), await `occurrence.done` before reuse. It signals local cleanup only.
- With [`Carry`](INTEGRATION.md#a-frame-is-a-version), finish CPU reads and submit GPU reads of both revisions before calling `frame.release()`.

## Host execution

Prefer `code.hybscloud.com` packages when their contracts fit. Choose roles by ownership, progress and the next permitted action.

- `iox` classifies outcomes independently of progress already made.
- `kont` gives one owner a suspension to resume once or discard.
- `tempo` tracks what past events still require or permit.
- `cove` checks current requirements before dispatch.
- `takt` advances a permitted suspension and returns any successor.
- `sess` specifies the order and types of peer actions.

The [preview server](examples/internal/preview/server.go) uses `zh2` for HTTP/2 and `iobuf` for bounded connection storage. Keep both dependencies outside the compiler and generated modules.

For complex changes, use [Koto](https://code.hybscloud.com/Koto) as a reasoning language and intermediate representation to track committed actions and outstanding releases.

## Verify

In [your declaration package](README.md#use-lane-in-a-go-module), inspect transfers and waits with `go run code.hybscloud.com/lane/cmd/lane explain .`. Use trusted packages because `check`, `explain` and `build` run package initialization and `Build`.

From the repository root, test [compiler changes](MODEL.md#compiler-source) with `go test ./...`. Start [browser checks](MODEL.md#browser-checks) with `go run ./examples/serve.go`. Restart the server after editing an example.
