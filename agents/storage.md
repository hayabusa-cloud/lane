# Choose what to keep across frames

Start with the smallest result the next consumer needs. Use `Each` or `Zip` for pointwise work, [`EachWith`](../MODEL.md#one-scalar-for-a-field) for a shared ready scalar and [`EachIndex` or `Len`](../MODEL.md#positions-and-length) for positions or length. Length alone reads no elements.

| Consumer | What to keep |
|---|---|
| One selection | Use `At` with an in-range, CPU-ready index. Reuse the field and index handles in the same occurrence to [share the read](../MODEL.md#sharing-a-selected-word). |
| One summary | Use [`Reduce`](../MODEL.md#ordered-reductions) on a nonempty field. Returning the first or last argument selects an [endpoint](../INTEGRATION.md#read-the-visible-instance-count). |
| Many CPU lookups | Use `After` on the whole field if children should share a [CPU snapshot](../MODEL.md#field-snapshots). |
| A draw | Use `Store` with a distinct destination. In [Drift](../examples/particles/game.mjs), draw from the buffer returned by `await step.results.vertices`. Submit the draw and await the capture count before swapping buffers. |

Before tuning [`Cost` or `Memo`](../INTEGRATION.md#choosing-where-to-spend-work), check [numerical comparisons across devices](../INTEGRATION.md#comparisons-across-devices) and measure the workload.

## Before reusing storage

- **Borrowed inputs.** Rule out new readers. Keep fields immutable until the owner and all descendants finish their CPU reads and submit their GPU reads. See [mixed fields](../examples/fields/fields.go) and [reduction](../examples/parallel/parallel.go).
- **Store destinations.** Keep each destination distinct from all live inputs and other destinations until its [receipt](../MODEL.md#store-receipts-and-buffer-reuse) settles. A rejected receipt can follow an issued write. If you cancel a delayed receipt, await `occurrence.done` before reuse. It covers local cleanup only. Order subsequent GPU uses on the same queue.
- **Carried state.** For [`Carry`](../INTEGRATION.md#a-frame-is-a-version), supply distinct GPU slots. Call `advance` with the expected revision. Call `frame.release()` once all readers of both revisions finish or submit their reads. This closes the root while existing children stay open. For a later draw, [retain one revision](../INTEGRATION.md#retain-a-single-revision) and release that handle after submission.

If a frame you hold blocks the next step, finish its reads and release it before awaiting [`whenReady()`](../INTEGRATION.md#wait-for-room-to-advance). The returned revision reserves no slot.

## Check a selection after reuse

Run `go run ./cmd/lane explain ./examples/simulation view/probe/confirm/x` from the repository root. The probe copies one word from the input positions. In the [simulation check](../examples/simulation/verify.html), the slot later holds 1.75. Confirmation still returns 1.25 at tick 0. A child that could select a fresh index would still need the original slot.
