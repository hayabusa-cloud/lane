# Choose when a result arrives

On the [dashboard](../examples/dashboard/dashboard.go), a click on view 7 must read view 7’s flag even if view 8 finishes first. Share the `high` handle with the alert and open the press on view 7. Choose when to wait.

| Timing | Declare in `Build` | Read in the browser |
|---|---|---|
| Handle the press immediately | `lane.Later(press, "inspect", high)` | Open `press` with `view.child("press")`, then await `press.results.inspect`. |
| Require the flag on entry | `lane.Now(press, "inspect", lane.Require(press, high))` | Await `view.ready.press`, then read `view.child("press").results.inspect` directly. |

Changing only `Later` to `Now` [fails the readiness check](../MODEL.md#diagnosing-a-rejected-now). The flag depends on a GPU readback. `Require` returns a handle that is ready in the child. The original handle stays unchanged.

## Confirm a pick after a redraw

In [Beacon Towers](../examples/picking/picking.go), the probe itself selects the ID. Its preview can wait. Create a child for confirmation so the ID is ready on entry.

```go
lane.Later(probe, "preview", id)
confirm, ready := lane.After(probe, "confirm", id)
lane.Now(confirm, "id", ready)
```

Calling `probe.cancel("preview")` rejects a pending preview with `AbortError`. Confirmation still needs the copy. Close the old view after the last probe submits its copy. Keep the probe open and await `probe.ready.confirm` before reading `probe.child("confirm").results.id`.

If several helpers contribute to one child, pass each the child and use [`Require`](../MODEL.md#combining-requirements) with an ancestor’s value. Every requirement must succeed, even when a helper discards its returned handle. An early call fails without reading or queuing inputs.

## Check the owner and the copy

From the repository root, trace one result at a time. Use the full event path to disambiguate names. Omit the result for the [whole plan](../MODEL.md#reading-a-plan).

```sh
go run ./cmd/lane explain ./examples/dashboard view/press/inspect
go run ./cmd/lane explain ./examples/picking view/probe/confirm/id
```

Expect four bytes per view shared with `alert`, then four bytes per probe shared with `preview`. The [picking check](../examples/picking/verify.html) confirms block 713 from view 7 after view 8 reports 813. [Run the browser checks](../MODEL.md#browser-checks).
