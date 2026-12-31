# Measuring lane

The Go benchmarks measure linking, planning, module generation and execution in the Go reference implementation. Use the [dashboard](README.md#run-the-examples) with WebGPU to time delivery in the browser after a result has arrived from the GPU.

| Workload | One operation | Outside the measurement |
|---|---|---|
| [`BenchmarkScalarPlan`](#plan-a-shared-sum) | Plan and verify a shared sum with an immediate or delayed store. | Linking, module generation and execution |
| [`BenchmarkStagedPlan`](#plan-scalar-passes) | Schedule and verify scalar passes with two storage bindings, varying the number of inputs, shared dependencies and results. | Linking, module generation and execution |
| [`BenchmarkFieldPlan`](#plan-field-uploads) | Plan and verify one store with a shared field operand. | Linking, module generation and execution |
| [`BenchmarkBalancedMaps`](#fit-independent-maps-into-two-buffers) | Fit ten priced maps into two five-word buffers. | Linking, module generation and execution |
| [`BenchmarkSharedMaps`](#fit-maps-that-share-reduction-roots) | Fit twelve priced maps of six roots into two four-word buffers. | Linking, module generation and execution |
| [`BenchmarkTerminalRun`](#place-maps-of-a-shared-gpu-input) | Fit ten maps of one GPU scalar into a five-word readback. | Linking, module generation and execution |
| [`BenchmarkRequirements`](#combine-child-requirements) | Link or emit a child that requires 4,096 GPU fields. | Package loading, planning and browser execution |
| [`BenchmarkModule`](#emit-a-module) | Emit JavaScript and WGSL for one linked plan. | Go package loading, planning and browser startup |
| [`BenchmarkField`](#evaluate-word-fields-in-go) | Transform and reduce 65 or 65,539 words and check the sum in Go. | Input and graph construction |
| [`BenchmarkReplay`](#replay-a-view-and-a-press-in-go) | Open one view and one press in Go and check both results. | Linking, browser execution and GPU work |
| [`BenchmarkTimeline`](#advance-a-timeline-in-go) | Commit two successors, check a result and close the frame. | Linking, timeline setup and browser execution |
| [`BenchmarkTimelineField`](#advance-a-timeline-in-go) | Carry an unchanged field and edit the returned array. | Linking, timeline setup and browser execution |
| [Dashboard comparison](#compare-a-complete-webgpu-view) | Submit, read back and check two consumers of a flag in compiled and handwritten code. | Input setup, pipeline creation, rendering and event dispatch |
| [`measurePress`](#deliver-a-result-after-readback) | Open a press, await and check its result, then close it in the browser. | Rendering, view setup and the initial GPU readback |

## Reproduce the Go measurements

Run this command from the module root with Go 1.27 or later to match the [Benchmarks workflow](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml). It runs one package at a time with `GOMAXPROCS=1`. Each benchmark runs ten times. The workflow reports each subbenchmark separately.

```sh
GOMAXPROCS=1 go test -p 1 -run '^$' -bench . -benchmem -benchtime=300ms -count=10 -cpu=1 -timeout 120s ./internal/plan ./internal/host ./internal/webgpu
```

The workflow checks for ten samples of each listed benchmark and reports their means. Download the `lane-benchmarks` artifact for the individual samples, Go version and runner details. The commands below run individual workloads with the local CPU settings.

Keep the workload, input size, machine, Go version and CPU settings fixed across comparisons. Each sample reports averages per operation.

| Metric | What it measures |
|---|---|
| `ns/op` | Elapsed time in nanoseconds |
| `B/op` | Bytes allocated on the Go heap |
| `allocs/op` | Number of heap allocations |

For bytes exchanged between the CPU and GPU, read the [transfer counts in the execution plan](MODEL.md#what-placement-minimizes).

## Plan a shared sum

The [scalar benchmark](internal/plan/cut_test.go) links a view with a GPU input and a CPU input. Two results share their sum. A GPU store also uses the sum. Each iteration plans and verifies the view, then checks the placement of the addition and the three transferred words.

- `Immediate` must submit the store before the handler returns. This fixes the addition on the GPU. The planner can use the fixed placements directly.
- `Delayed` introduces a CPU operation that needs the GPU input. The store must wait, so the [placement algorithm](MODEL.md#scalar-placement) can choose where to add. It selects the CPU.

Compare each case across revisions. The delayed case includes an additional operation and a different submission schedule.

```sh
go test -timeout 120s -run='^$' -bench='^BenchmarkScalarPlan$' -benchmem -benchtime=300ms -count=10 ./internal/plan
```

## Plan scalar passes

[`BenchmarkStagedPlan`](internal/plan/stage_test.go) limits each pass to two storage bindings. The cases vary how many passes the planner schedules and how many words each pass reads or writes. Each iteration checks the pass count and the number of words transferred between the CPU and GPU.

| Case | Workload | Passes | Transferred words |
|---|---|---:|---:|
| `Inputs` | Read back 1,024 distinct GPU inputs. | 1,024 | 1,024 |
| `Loads` | Add 1,024 distinct CPU inputs to a GPU value and read back the sum. | 1 | 1,025 |
| `Prior` | Read back 1,024 GPU inputs and their sum. The last pass reads a word from each earlier pass. | 1,024 | 1,025 |
| `Results` | Read back 1,024 additions of the same GPU input and one independent GPU input. | 2 | 1,025 |
| `Waits` | Select 1,024 words from a GPU field. Each GPU addition waits for its own selected word to return from the CPU, then sends its result back. | 1,024 | 3,072 |
| `SharedWait` | Select one word from a GPU field. All 1,024 additions in a chain share its upload. Read back the final sum. | 1 | 3 |
| `Stores` | Keep one GPU input on the device and write it to 1,024 destinations. | 1,025 | 0 |

Change `n` in the fixture to compare graph sizes. The planner runs during compilation. These times exclude browser submissions and GPU execution.

```sh
go test -run='^$' -bench='^BenchmarkStagedPlan$' -benchmem -benchtime=300ms -count=10 ./internal/plan
```

## Plan field uploads

The [fixture](internal/plan/fields_test.go) starts with a GPU field. Each of 256 successive `Zip` operations combines the previous result with the same ready CPU expression. A single `Store` consumes the final field.

The benchmark links the graph once. Each iteration plans and verifies the batch, then checks for one upload and one device pass. To vary the size of the graph while keeping the [upload decision](MODEL.md#whole-field-transfers) fixed, change the number of `Zip` calls.

```sh
go test -timeout 120s -run='^$' -bench='^BenchmarkFieldPlan$' -benchmem -benchtime=300ms -count=10 ./internal/plan
```

## Fit independent maps into two buffers

[BenchmarkBalancedMaps](internal/plan/stage_test.go) builds ten independent reductions before timing starts. Each root feeds one addition. CPU execution is free and the GPU prices run from one to ten. The direct readback and resident buffers can each hold five words. The cheapest feasible split pays for ten transfers and the five lowest GPU prices, for a total cost of 25. Each iteration plans the program and checks both totals.

```sh
go test -run='^$' -bench='^BenchmarkBalancedMaps$' -benchmem -benchtime=300ms -count=10 ./internal/plan
```

## Fit maps that share reduction roots

[`BenchmarkSharedMaps`](internal/plan/stage_test.go) gives each of six reduction roots two terminal maps. The CPU price is zero. The GPU price per map ranges from one to six by root. At least two roots must leave the four-word direct copy batch. For each one, moving a single map uses two resident words because the remaining CPU map still needs the root. Moving both maps would use the same space and cost more. The benchmark checks eight transferred words and a total cost of eleven.

```sh
go test -run='^$' -bench='^BenchmarkSharedMaps$' -benchmem -benchtime=300ms -count=10 ./internal/plan
```

## Place maps of a shared GPU input

[`BenchmarkTerminalRun`](internal/plan/runs_test.go) varies the CPU price from two through eleven. Each GPU result takes one word. When any map runs on the CPU, the shared input also occupies one word. The cheapest feasible assignment runs four maps on the GPU and pays 27 price units for the other six. The benchmark checks a total cost of 32, including five transfers.

To measure [placement](MODEL.md#scalar-placement) at a larger size, pass 256 to `terminalRun` and set `TransferBytes` to 512. Update the checks to expect 128 transferred words and a total cost of 8,642. The 129 CPU maps cost 2 through 130. The remaining 127 maps publish one word each, leaving the last slot for the shared input.

```sh
go test -run='^$' -bench='^BenchmarkTerminalRun$' -benchmem -benchtime=300ms -count=10 ./internal/plan
```

## Combine child requirements

The [fixture](internal/webgpu/module_test.go) declares a child that needs 4,096 GPU fields before it can open. A second pass requests the same fields in reverse order. The child returns only the first field. All 4,096 [requirements](MODEL.md#combining-requirements) still govern admission.

`Link` builds the graph and checks that each field has one projection. `Emit` starts with the completed plan and generates the module, including the code that waits for the downloads. Neither benchmark performs a download.

```sh
go test -timeout 120s -run='^$' -bench='^BenchmarkRequirements$' -benchmem -benchtime=300ms -count=10 ./internal/webgpu
```

## Emit a module

The [fixture](internal/webgpu/module_test.go) declares two GPU inputs on a view and a third on a press. A detail event reads the press’s input. The benchmark links the declarations and computes the plan before timing starts. Each iteration calls [`Options.Module`](internal/webgpu/module.go) with the default options and includes the cost of allocating the complete ES module in memory.

```sh
go test -timeout 120s -run='^$' -bench=BenchmarkModule -benchmem -benchtime=300ms -count=12 ./internal/webgpu
```

### Count argument transfers in nested helpers

The compiler can repeat work without allocating more memory. [TestNestedArguments](internal/webgpu/module_test.go) compiles a comparison through 64 or 128 helpers. Each level passes the previous call’s result to a shared helper. The test also covers wrappers that swap the arguments or compute one of them.

```sh
reports=$(mktemp -d)
for depth in 64 128; do
    go test -run "^TestNestedArguments$/^$depth$" -count=1 -covermode=count \
        -coverprofile="$reports/$depth.out" ./internal/webgpu
    go tool cover -html="$reports/$depth.out" -o "$reports/$depth.html"
done
echo "$reports"
```

Open both HTML reports and select [`affine.go`](internal/webgpu/affine.go). Hover over the loop header in `wordForms.arguments` to count argument transfers and the first statement in `wordForms.expr` to count expression visits. Both counts should roughly double with depth. A fourfold increase suggests that the compiler repeatedly walks the same caller chain or operand.

Repeat with `TestNestedMasks` to check both operand orders when a caller supplies a fresh constant or forwards its own argument.

Use `TestScalarMasks` when an earlier operation in the shader pass supplies `k`. The test calls the same helper with `3` and `x + 3`. Only the first call has a fixed input. Replace the `-run` argument above to measure each case separately.

| Test filter | What to count in the coverage report |
|---|---|
| `-run "^TestScalarMasks$/^$depth$/^direct$"` | The assignment `s = s.caller` in [`wordScope.bind`](internal/webgpu/word.go) when each helper adds `k` directly. |
| `-run "^TestScalarMasks$/^$depth$/^computed$"` | The switch in [`wordProbe.eval`](internal/webgpu/constant.go) when each helper adds `k ^ 2`. |

Both counts should roughly double with depth. A fourfold increase suggests that each helper walks the same chain of callers or evaluates the nested calls again.

### Measure field length lookups

Run the [linker tests](internal/plan/fields_test.go) to check input order and compare allocations when length queries share field expressions.

```sh
go test -count=1 -run '^Test(Length(Chain|Order|Prefixes)|(Nested|Layer)Lengths)$' ./internal/plan
```

| Test | What it checks |
|---|---|
| `TestLengthChain` | A chain of 512 maps can reuse the original field's input list when each map has a length query. The comparison uses 512 independent maps. |
| `TestLengthOrder` | Asking for lengths in reverse order or through separate branches should still reuse the shared inputs of nested `Zip` calls. |
| `TestNestedLengths` | Each branch has its own layer. Reusing an early join or asking for its length should let the other branches keep sharing the longer chain. |
| `TestLayerLengths` | The linker should reuse the common chain of `Zip` calls whether queries share operands within a layer or across layers. |
| `TestLengthPrefixes` | Two results share a growing sequence of fields. Asking for both lengths should avoid building a separate input list for every prefix. |

To measure traversal separately from allocations, count how often the linker descends into a field. The two test sizes double both the number of joins and the number of branches.

```sh
reports=$(mktemp -d)
for depth in 256 512; do
    go test -run "^TestNestedLengths$/^$depth$" -count=1 -covermode=count \
        -coverpkg=./internal/program -coverprofile="$reports/$depth.out" ./internal/plan
    go tool cover -html="$reports/$depth.out" -o "$reports/$depth.html"
done
```

Open both reports and compare the counts for `visit(n.From)` and `visit(leaf)` in [`lengthLeaves`](internal/program/field.go). The first counts uncached field operations and the second counts visits to cached inputs. Both should roughly double. A fourfold increase would suggest that each branch walks the shared chain again.

To check sharing across layers, use `-run "^TestLayerLengths$/^$depth$/^triangle$"` in the loop above. Substitute the case name to compare these patterns.

- In `triangle`, each layer adds three fields to the common chain. The queries combine them in pairs, so each pair of queries shares a different field.
- In `adjacent`, each query combines two neighboring layers. The `ring` case also combines the last layer with the first.
- In `sharedMap` and `sharedZip`, the last four layers of `adjacent` also share a short expression. In `equalUses`, every layer uses both expressions. The linker should reuse the long chain in all three cases.
- In `chainInside` and `chainOutside`, every layer uses the chain directly and through another `Zip`. The two cases swap the nesting order. Reusing the chain should save work on both paths.
- In `sparseChain`, every layer uses the wrapped chain and a separate short field. Only the last four layers also use the chain directly. Reusing the wrapper should save the most work.
- In `twoChains` and `threeChains`, every layer uses the same two or three independent chains. Each chain grows with the number of layers. Traversal stays linear only if the linker reuses all of them.
- In `interleaved`, a separate length query touches each interior layer between the two adjacent pairs that use it. The `interleavedRing` case closes the ring and adds those queries at both ends. The `interleavedChains` case keeps the row open and uses two independent chains.
- In `allLayers`, a final query combines every layer after the individual length queries. In `allOperands`, it also uses a second field from each query. The linker should still reuse the common chain.
- In `one` and `both`, two queries use the chain and share one or two operands.
- In `chainFirst` and `chainLast`, only one field in each pair uses the chain. The two cases change only which field is declared first. The `indirect` case adds an `EachIndex` call per layer between that field and the chain.

The [benchmark workflow](.github/workflows/benchmarks.yml) counts executed statements in `internal/program` separately for each case. It flags a threefold increase or more when both dimensions double.

To check module generation, use [`TestFieldLengthClasses`](internal/webgpu/domain_test.go). It pairs 64 or 128 fields with one shared field using `Len(Zip(...))`. Each new field comes first. Two child events reuse the lengths established by the parent. Only one child also knows that the common length is nonzero.

In the [coverage commands above](#count-argument-transfers-in-nested-helpers), replace `TestNestedArguments` with `TestFieldLengthClasses`. Open [`domain.go`](internal/webgpu/domain.go) in each report and hover over `i = p - 1` in `domains.root`. Each execution follows one link between fields of equal length during compilation. Doubling the field count should roughly double the number of links followed.

The test also checks how many length comparisons the compiler emits for the parent and both children.

### Check indexed reads after a scan

[`TestCollectiveOrigins`](internal/webgpu/domain_test.go) gathers words from a child event’s snapshot, applies a chain of scans and reads several positions from the last scan. Each read needs its own bounds check. All checks use the length of the same snapshot.

Run the coverage commands under [Measure field length lookups](#measure-field-length-lookups) with `TestCollectiveOrigins` in place of `TestNestedLengths`, depths `64 128` and package `./internal/webgpu`. In [`lengthBase`](internal/program/field.go), compare the counts for `return ^origin`. Doubling both the number of scans and the number of reads should double the count. Following the whole chain for each read would quadruple it.

## Evaluate word fields in Go

For each input word `x`, the [Go reference](internal/host/host_test.go) computes `x*x + 1 + x` with `uint32` arithmetic and sums the results. Both field sizes leave an unpaired word on the first level of the reduction tree. The benchmark builds the input and computes the expected sum before timing starts.

Each iteration prepares a replay, evaluates the field and checks the sum. Compare `B/op` and `allocs/op` across the two sizes to see how much storage grows with the input and whether the number of allocations changes.

```sh
go test -timeout 120s -run='^$' -bench='^BenchmarkField$' -benchmem -benchtime=300ms -count=10 ./internal/host
```

## Replay a view and a press in Go

The [Go reference](internal/host/host_test.go) links the dashboard once. Each iteration prepares a replay, opens a view with peak counts of 20 and 21 and starts a press before the flag is ready. It then publishes the flag, closes the view and checks that both the alert and the press receive `true`. The timer includes creation of both requests.

```sh
go test -timeout 120s -run='^$' -bench=BenchmarkReplay -benchmem -benchtime=300ms -count=12 ./internal/host
```

## Advance a timeline in Go

[`BenchmarkTimeline`](internal/host/domain_test.go) prepares a timeline once and measures successive frames. Each frame reads an ordinary input and swaps two carried words. The benchmark checks that the first word alternates between 2 and 1, then closes the frame. Use this workload to measure the cost of advancing an existing timeline. The [view and press benchmark](#replay-a-view-and-a-press-in-go) includes preparation of a new replay on every iteration.

[`BenchmarkTimelineField`](internal/host/domain_test.go) carries the same 65,536 words across frames. Each step checks the first word and overwrites it in the returned array. The next step must still see the original value. Use `B/op` to check how much storage replay uses per frame. One writable copy of the field takes 256 KiB.

```sh
go test -timeout 120s -run='^$' -bench='^BenchmarkTimeline(Field)?$' -benchmem -benchtime=300ms -count=10 ./internal/host
```

## Count GPU work for an indirect draw

Run `go test -count=1 -run '^TestFieldReplay$' ./cmd/lane` with Node.js available. The [replay](cmd/lane/testdata/fields.mjs) counts commands and requested buffer sizes on a simulated device. The two programs use the same resident inputs and separate vertex and argument destinations for 65,539 objects.

| Count source | Compute dispatches | Temporary buffers | Total bytes requested |
|---|---:|---:|---:|
| Independent sum of nonzero flags | 9 | 6 | 270,496 |
| Last rank shared with compaction | 7 | 4 | 266,328 |

Both programs issue three submissions and transfer zero words to the host. The shared version makes the draw count depend on successful ranking. The independent sum can succeed after a failed rank. These counts measure the cost of the two declarations under the same compiler. They exclude caller storage, driver allocations, timing and power. Use the [browser check](examples/visibility/verify.html) to validate the resulting draw.

## Compare a complete WebGPU view

Run the [paired comparison](examples/dashboard/measure.mjs) from the module root. Substitute your Chromium executable for `google-chrome`. Check the reported adapter before interpreting the measurements. Omit `-software=false` to request SwiftShader.

```sh
go run ./examples/serve.go -verify google-chrome -software=false -measure
```

Each view submits one comparison, copies and maps four bytes, then delivers the same flag to two observers. Preloaded inputs alternate between `(20, 19)` and `(20, 21)`. Both paths check the expected answers and collect WebGPU errors. A failed check invalidates the run. The [handwritten path](examples/dashboard/verify.html) shares a promise between two readers. The compiled path opens and closes both the view and press and supports independent cancellation. The workload exercises successful deliveries only.

After one warmup pair, the page records ten pairs of rounds, alternating which path runs first. Each round lasts at least 250 ms with one view in flight. The CSV reports completed views and two averages in microseconds per view. `submit_us_per_view` covers the synchronous call through creation of the pending answer pair. `total_us_per_view` also includes waiting, checking the answers and loop overhead. Compare paired samples on the same adapter. Timer resolution can distort short intervals. Neither elapsed interval measures CPU time or energy consumption.

## Deliver a result after readback

[Start the preview](README.md#run-the-examples) and run the [dashboard check](https://127.0.0.1:8080/verify.html). Then open the [dashboard](https://127.0.0.1:8080/) and run the following code in its browser console.

The two views have peak counts of `(20, 19)` and `(20, 21)`, so their flags are `false` and `true`. Waiting for both alerts before starting the timer takes the initial readbacks out of the measurement. Alternating views checks that each press receives the right version.

```js
async function measurePress(ms = 300, rounds = 12) {
  const { create } = await import("./dashboard.mjs");
  const adapter = await navigator.gpu.requestAdapter();
  const device = await adapter.requestDevice();
  try {
    const open = await create(device);
    function word(x) {
      const peak = device.createBuffer({ size: 4, usage: GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_DST });
      device.queue.writeBuffer(peak, 0, new Uint32Array([x]));
      return peak;
    }
    const views = [19, 21].map(x => open({ left: word(20), right: word(x) }));
    await Promise.all(views.map(v => v.results.alert));
    const samples = [];
    for (let round = 0; round <= rounds; round++) {
      await new Promise(requestAnimationFrame);
      const start = performance.now();
      let n = 0;
      do {
        for (let j = 0; j < 512; j++) {
          const i = n++ & 1;
          const p = views[i].child("press");
          if (await p.results.inspect !== Boolean(i)) throw new Error("wrong view");
          p.close();
        }
      } while (performance.now() - start < ms);
      const elapsed = performance.now() - start;
      if (round) samples.push({ n, nsPerPress: 1e6 * elapsed / n });
    }
    for (const v of views) v.close();
    return samples;
  } finally {
    device.destroy();
  }
}
console.table(await measurePress());
```

By default, the first round warms up the code and the next 12 rounds produce one row each. A round runs for at least 300 ms, checking the clock every 512 presses. Each press finishes before the next starts.

`n` counts completed presses. `nsPerPress` divides the round’s elapsed time in nanoseconds by `n`. It includes opening the child, awaiting and checking the result, and closing the child. Input event dispatch, rendering and display latency are outside the loop. The round averages cannot tell you how long the slowest individual presses took.

For comparisons, alternate builds in a foreground tab on the same machine. Record browser and device versions, keep power settings fixed and preserve cancellation and error behavior. Compare the median and spread across rounds.
