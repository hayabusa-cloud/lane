// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.


import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
import { join } from "node:path";
import { setImmediate as turn } from "node:timers/promises";

// Schedule publications by hand. Real GPU arithmetic is checked in the
// browser. This replay observes binding, write, cancellation and lifetime.
const load = name => import(pathToFileURL(join(process.argv[2], name + ".mjs")));
const usage = globalThis.GPUBufferUsage = {STORAGE: 16, MAP_READ: 1, COPY_SRC: 4, COPY_DST: 8};
globalThis.GPUMapMode = {READ: 1};
const loss = Promise.withResolvers();
const owned = new Set(), maps = [], writes = [], bindings = [];
let rejectWrite = false, rejectAllocation = false, rejectPass = false, submissions = 0;
let failBinding = false;
const buffer = (n = 1) => ({size: n * 4, usage: 28, mapState: "unmapped"});
const device = {
  lost: loss.promise,
  limits: {maxBufferSize: 1048576, maxStorageBuffersPerShaderStage: 8,
    maxStorageBufferBindingSize: 1048576, maxBindingsPerBindGroup: 8, maxComputeWorkgroupsPerDimension: 4},
  pushErrorScope() {}, popErrorScope() { return Promise.resolve(null); },
  createShaderModule({code}) { return code; },
  async createComputePipelineAsync({label}) { return {label, getBindGroupLayout() {}}; },
  createBindGroup({entries}) {
    if (failBinding) throw Error("bind failed");
    for (const {resource:{buffer}} of entries) {
      if (buffer.destroy) assert(owned.has(buffer), "binding a released buffer");
    }
    bindings.push(entries.map(entry => entry.resource.buffer));
  },
  createCommandEncoder() {
    return {
      beginComputePass() {
        return {setPipeline() {}, setBindGroup() {}, dispatchWorkgroups() {}, end() {}};
      },
      copyBufferToBuffer(src, offset, dst) {
        assert(src.usage & usage.COPY_SRC);
        assert(dst.usage & usage.COPY_DST);
      },
      finish() {}
    };
  },
  queue: {
    writeBuffer(b, offset, data) {
      if (rejectWrite) throw Error("write failed");
      assert(owned.has(b));
      assert(b.usage & usage.COPY_DST);
      writes.push([offset, data.getUint32(0, true)]);
    },
    submit() {
      if (rejectPass && submissions === 1) {
        rejectPass = false;
        throw Error("submission failed");
      }
      submissions++;
    }
  },
  createBuffer({size, usage: flags}) {
    if (rejectAllocation && (flags & usage.STORAGE)) throw Error("allocation failed");
    const b = {
      size, usage: flags, mapState: "unmapped",
      async mapAsync() {
        assert(flags & usage.MAP_READ);
        const gate = Promise.withResolvers();
        maps.push(gate);
        const n = await gate.promise;
        this.data = new ArrayBuffer(size);
        new DataView(this.data).setUint32(0, n, true);
        this.mapState = "mapped";
      },
      getMappedRange() { return this.data; },
      unmap() { this.data.transfer(); this.mapState = "unmapped"; },
      destroy() {
        assert.equal(this.mapState, "unmapped");
        assert(owned.delete(this), "unexpected or repeated destruction");
      }
    };
    owned.add(b);
    return b;
  }
};

// Withhold one validation result after the first group completes.
// Later groups must preserve the binding order and stop on failure.
{
  const {create} = await load("pipelines");
  const checks = Promise.withResolvers(), requests = [], used = [];
  const building = create({
    ...device,
    createBindGroup() {},
    queue: {submit() {}},
    popErrorScope() { return requests.length === 1 ? checks.promise : Promise.resolve(null); },
    createComputePipelineAsync({label}) {
      const {promise, resolve} = Promise.withResolvers();
      requests.push(() => resolve({label, getBindGroupLayout() { used.push(label); }}));
      return promise;
    }
  });
  assert.equal(requests.length, 32);
  for (const finish of requests.toReversed()) finish();
  await turn();
  assert.equal(requests.length, 32);
  checks.resolve(null);
  await turn();
  assert.equal(requests.length, 64);
  for (const finish of requests.slice(32).reverse()) finish();
  await turn();
  assert.equal(requests.length, 65);
  requests[64]();
  const root = (await building)();
  const mapped = root.child("0", {x:buffer(), copy:{...buffer(), mapState:"mapped"}});
  await assert.rejects(mapped.results.copy, /storage destination at binding 1 in view\/0$/);
  assert.equal(used.length, 0);
  mapped.close();
  for (const i of [0, 31, 32, 63, 64]) {
    const copy = buffer();
    const child = root.child(String(i), {x:buffer(), copy});
    assert.equal(await child.results.copy, copy);
    assert.equal(used.pop(), "view/" + i);
    child.close();
  }
  root.close();

  let issued = 0;
  const late = Promise.withResolvers();
  await assert.rejects(create({
    ...device,
    async createComputePipelineAsync() {
      issued++;
      if (issued === 33) return late.promise;
      if (issued === 34) throw Error("pipeline refused");
    }
  }), /pipeline refused/);
  assert.equal(issued, 64);
  late.reject(Error("late sibling failure"));
}

// Hold the first pipeline and finish the others in reverse order. Every
// request must own its error scopes and keep its original place in the plan.
const {create} = await load("parallel");
const jobs = [], scopes = [], used = [];
const starting = create({
  ...device,
  pushErrorScope(filter) { scopes.push(filter); },
  popErrorScope() { assert(scopes.pop()); return Promise.resolve(null); },
  createComputePipelineAsync({label, compute}) {
    assert.deepEqual(scopes, ["internal", "out-of-memory", "validation"]);
    const job = Promise.withResolvers();
    jobs.push({label, compute, ...job});
    return job.promise;
  }
});
assert.equal(jobs.length, 6);
assert.equal(scopes.length, 0);
let ready = false;
starting.then(() => { ready = true; });
for (const job of jobs.toReversed()) {
  if (job === jobs[0]) {
    await turn();
    assert.equal(ready, false);
  }
  job.resolve({label:job.label, getBindGroupLayout() { used.push(job.label); }});
}
const view = await starting;

// Sequential startup must preserve shader identity and wait for all
// three validation scopes before starting the next request.
const serial = (await load("serial")).create;
{
  const requested = [], checks = [];
  const building = serial({
    ...device,
    createComputePipeline({label,compute}) {
      requested.push({label,compute});
      return {label};
    },
    popErrorScope() {
      const check = Promise.withResolvers();
      checks.push(check);
      return check.promise;
    }
  });
  for (const [i,{label,compute}] of jobs.entries()) {
    assert.equal(requested.length,i+1);
    assert.deepEqual(requested[i],{label,compute});
    assert.equal(checks.length,3);
    checks.shift().resolve(null);
    checks.shift().resolve(null);
    await turn();
    assert.equal(requested.length,i+1);
    checks.shift().resolve(null);
    await turn();
  }
  assert.equal(typeof await building,"function");
}
{
  let attempts = 0;
  await assert.rejects(serial({
    ...device,
    createComputePipeline() { attempts++; return {}; },
    popErrorScope() { return Promise.resolve(attempts === 2 ? Error("second pipeline") : null); }
  }), /second pipeline/);
  assert.equal(attempts,2);
  const pending = Promise.withResolvers(), lost = Promise.withResolvers();
  const setup = serial({
    ...device, lost:lost.promise,
    createComputePipeline() { attempts++; return {}; },
    popErrorScope() { return pending.promise; }
  });
  lost.resolve({message:"during startup"});
  await assert.rejects(setup,/during startup/);
  pending.reject(Error("late failure after device loss"));
  await turn();
  assert.equal(attempts,3);
  await assert.rejects(serial({
    ...device,
    createComputePipeline() { throw Error("constructor refused"); }
  }), /constructor refused/);
}

// Cancellation belongs to one setup. Stop before the next shader or
// before publishing the constructor if the final group was in flight.
const batched = (await load("pipelines")).create;
for (const [build, stops] of [[serial, [0, 1, 2, jobs.length]], [batched, [0, 32, 64, 65]]]) {
  for (const stop of stops) {
    const session = new AbortController();
    let issued = 0;
    const gpu = {
      ...device,
      createShaderModule({code}) {
        if (++issued === stop) queueMicrotask(() => session.abort());
        return code;
      },
      createComputePipeline() { return {}; }
    };
    if (stop === 0) session.abort();
    await assert.rejects(build(gpu, session.signal), error => error === session.signal.reason);
    assert.equal(issued, stop);
    assert.equal(typeof await build(gpu), "function");
  }
}

// A successful pipeline can still have a pending validation result.
const validation = Promise.withResolvers();
let firstScope = true;
const validating = create({
  ...device,
  popErrorScope() {
    if (!firstScope) return Promise.resolve(null);
    firstScope = false;
    return validation.promise;
  }
});
await turn();
validation.resolve(Error("invalid shader"));
await assert.rejects(validating, /invalid shader/);

// A later limit failure must reject startup and observe the requests
// already in flight, including their eventual failures.
const late = Promise.withResolvers();
await assert.rejects(create({
  ...device,
  limits: {...device.limits, maxStorageBufferBindingSize: 4},
  createComputePipelineAsync() { return late.promise; }
}), /storage bindings for pass 1 of view/);
late.reject(Error("late pipeline failure"));

const inputs = () => ({a:buffer(65), b:buffer(65), c:Uint32Array.of(3,8,2), mapped:buffer(65), target:buffer()});
assert.throws(() => view({...inputs(), a:buffer(3)}), /equal.*view\/a.*view\/b/);
assert.throws(() => view({...inputs(), c:new Uint32Array()}), /nonempty field view\/c/);
assert.throws(() => view({...inputs(), b:{...buffer(65), usage:4}}), /view\/b.*COPY_SRC \| STORAGE/);
assert.equal(owned.size, 0);
failBinding = true;
const failedField = view(inputs());
await assert.rejects(failedField.results.mapped, /bind failed/);
await assert.rejects(failedField.results.final, /bind failed|storage/);
await failedField.done;
assert.equal(owned.size, 0);
failBinding = false;
used.length = 0;
const args = inputs(), target = args.target;
const first = view(args);
args.target = null;
assert(first.cancel("target"));
first.close();
assert.equal(first.results.reference, (13 - 73 - 7) >>> 0);
assert.deepEqual(writes, []);
maps.shift().resolve(7);
await turn();
assert.deepEqual(writes, [[0,8]]);
maps.shift().resolve(15);
await turn();
assert.deepEqual(writes, [[0,8],[4,16]]);
assert(bindings.at(-1).includes(target));
assert(owned.size > 0);
maps.shift().resolve(31);
await first.done;
assert.deepEqual(used, ["view/mapped", "v5 of view", "reduction tree for v5 of view",
  "pass 1 of view", "pass 2 of view", "pass 3 of view"]);
assert.equal(await first.results.final, 31);
await assert.rejects(first.results.target, {name:"AbortError"});
assert.equal(owned.size, 0);

for (const where of ["map", "upload", "second map", "store"]) {
  const input = inputs();
  if (where === "store") input.target = null;
  const run = view(input);
  rejectWrite = where === "upload";
  const next = () => maps.shift();
  if (where === "map") next().reject(Error("map failed"));
  else next().resolve(42);
  await turn();
  if (where === "second map") next().reject(Error("map failed"));
  if (where === "store") next().resolve(85);
  await run.done;
  rejectWrite = false;
  for (const p of [run.results.final, run.ready.commit, run.results.target]) {
    await assert.rejects(p, where === "store" ? /storage buffer at binding 1 in pass 3 of view$/ : /failed/);
  }
  assert.equal(await run.results.mapped, input.mapped);
  assert.equal(owned.size + maps.length, 0);
}
// An immediate consumer needs its producers on the queue. It must not wait
// for a readback, and a synchronous refusal must stop the entire chain.
const guarded = await (await load("guarded")).create(device);
// Capture even the last pass's bindings before the independent field store.
for (const key of ["dest", "14"]) {
  const before = submissions;
  const bad = {bias:7, source:buffer(), independent:buffer(), get [key]() { throw Error("binding failed"); }};
  assert.throws(() => guarded(bad), /binding failed/);
  assert.equal(submissions, before);
  assert.equal(owned.size + maps.length, 0);
}
for (const [failure, count, error] of [
  ["allocation", 1, /allocation failed/],
  ["write", 1, /write failed/],
  ["first", 1, /pass 1 of view/],
  ["submit", 1, /submission failed/],
  ["second", 2, /pass 2 of view/],
  ["late map", 4, /map failed/],
  ["success", 4, null],
]) {
  const input = {bias:7, source:buffer(), independent:buffer(), dest:buffer()};
  for (let i = 0; i < 15; i++) input[i] = buffer();
  if (failure === "first") delete input[0];
  if (failure === "second") delete input[7];
  rejectAllocation = failure === "allocation";
  rejectWrite = failure === "write";
  rejectPass = failure === "submit";
  submissions = bindings.length = 0;
  const run = guarded(input);
  rejectAllocation = rejectWrite = rejectPass = false;
  assert.equal(submissions, count, failure);
  assert.equal(bindings.some(group => group.includes(input.dest)), count === 4);
  assert.equal(await run.results.independent, input.independent);
  if (failure === "late map") maps.shift().reject(Error("map failed"));
  else if (maps.length) maps.shift().resolve(31);
  if (!error || failure === "second") assert.equal(await run.results.middle, 31);
  else await assert.rejects(run.results.middle, error);
  if (error) await assert.rejects(run.results.dest, error);
  else assert.equal(await run.results.dest, input.dest);
  await run.done;
  assert.equal(owned.size + maps.length, 0);
  if (!error) {
    // Failure to allocate the first pass's scratch must not suppress a
    // separate pass that only copies a scalar between caller buffers.
    rejectAllocation = true;
    submissions = 0;
    const split = run.child("split", {...input, data:buffer()});
    rejectAllocation = false;
    assert.equal(submissions, 1);
    await assert.rejects(split.results.result0, /allocation failed/);
    assert.equal(await split.results.dest, input.dest);
    await split.done;
    assert.equal(owned.size + maps.length, 0);

    // Complete equal layouts in reverse order. Each decoder must use
    // the destinations captured by its own submission.
    const destinations = () => ({data:buffer(), left:buffer(), right:buffer(), sum:buffer()});
    const a = destinations(), b = destinations();
    const direct = run.child("direct", a), staged = run.child("staged", b);
    assert.equal(maps.length, 2);
    maps.pop().resolve(23);
    assert.equal(await staged.results.sum, b.sum);
    assert.equal(writes.at(-1)[1], 46);
    maps.pop().resolve(17);
    for (const [event, buffers, value] of [[direct, a, 17], [staged, b, 23]]) {
      assert.equal(await event.results.value, value);
      assert.equal(await event.results.left, buffers.left);
      assert.equal(await event.results.right, buffers.right);
      await event.done;
    }
    assert.equal(owned.size, 0);

    // Let both rejected publications sit for a turn without any
    // public observer. Repeated children must see the original errors.
    const probe = run.child("probe", {word:buffer(), field:buffer(3)});
    const words = Error("field failed"), scalar = Error("word failed");
    assert.equal(maps.length, 2);
    maps.shift().reject(words);
    maps.shift().reject(scalar);
    await turn();
    for (let i = 0; i < 2; i++) {
      const {results} = probe.child("inspect");
      await assert.rejects(results.sum, error => error === scalar);
      await assert.rejects(results.words, error => error === words);
    }
    assert.equal(owned.size, 0);
  }
}
const rounds = await (await load("rounds")).create(device);
const a = rounds({field:buffer(3)}), b = rounds({field:buffer(3)});
const old = a.child("copy",{target:buffer()}), current = b.child("copy",{target:buffer()});
// A missing destination rejects its pass. The next four stores can issue
// independently, even when allocation of private storage is unavailable.
for (const missing of [false, true]) {
  const pairs = {};
  for (let i = 0; i < 8; i++) {
    pairs["in" + i] = buffer();
    pairs["out" + i] = buffer();
  }
  if (missing) delete pairs.out2;
  submissions = bindings.length = 0;
  rejectAllocation = true;
  const batch = a.child("batch", pairs);
  rejectAllocation = false;
  assert.equal(submissions, missing ? 1 : 2);
  assert.deepEqual(bindings.at(-1), [pairs.in4, pairs.in5, pairs.in6, pairs.in7,
    pairs.out4, pairs.out5, pairs.out6, pairs.out7]);
  for (let i = 0; i < 8; i++) {
    const receipt = batch.results["out" + i];
    if (missing && i < 4) await assert.rejects(receipt, /binding 6 in pass 1 of view\/batch/);
    else assert.equal(await receipt, pairs["out" + i]);
  }
  await batch.done;
}
a.close();
b.close();
assert(a.cancel("root"));
maps.pop().resolve(61);
await current.done;
assert.equal(writes.at(-1)[1], 61);
// Only the parent reads back the reduction. The child uploads that word
// to its own storage and returns the destination as a receipt.
assert.equal(bindings.at(-1)[0].usage, usage.STORAGE | usage.COPY_DST);
assert(owned.size > 0);
maps.pop().resolve(17);
await old.done;
assert.equal(writes.at(-1)[1], 17);
assert.equal(owned.size, 0);
// A submitted rank can fail validation after either read has mapped.
// A missing rank, in contrast, must prevent both dependent submissions.
{
  let scope;
  const start = await (await load("rounds")).create({
    ...device,
    popErrorScope() {
      const held = scope;
      scope = undefined;
      return held?.promise ?? Promise.resolve(null);
    }
  });
  const parent = start({field:buffer()});
  maps.shift().resolve(1);
  await parent.results.root;
  for (const fault of ["bind", "validation", "snapshot", "count"]) {
    submissions = bindings.length = 0;
    const args = buffer(4), validation = Promise.withResolvers();
    if (fault === "validation") scope = validation;
    failBinding = fault === "bind";
    const draw = parent.child("draw", {mask:buffer(3), args});
    failBinding = false;
    const {count, ranks} = draw.results;
    assert.equal(submissions, fault === "bind" ? 0 : 3);
    if (fault !== "bind") {
      // The writer binds the actual rank, without an extraction pass.
      assert.equal(bindings.length, 2);
      assert.equal(bindings[1][0], bindings[0][1]);
      assert.equal(bindings[1][2], args);
      const [snapshot, word] = maps.splice(0);
      if (fault === "count") word.reject(Error("count failed"));
      else word.resolve(2);
      if (fault === "snapshot") {
        assert(draw.cancel("count"));
        await draw.ready.inspect;
        assert.equal(draw.child("inspect").results.instances, 2);
        snapshot.reject(Error("snapshot failed"));
      } else snapshot.resolve(1);
      if (fault === "validation") {
        await turn();
        assert.throws(() => draw.child("inspect"), /not ready/);
        validation.resolve(Error("validation failed"));
      }
    }
    if (fault === "count") assert.equal((await ranks)[0], 1);
    else await assert.rejects(ranks, new RegExp(fault + " failed"));
    if (fault === "snapshot") {
      await assert.rejects(count, {name:"AbortError"});
      assert.equal(await draw.results.args, args);
    } else {
      for (const p of [count, draw.ready.inspect, draw.results.args]) {
        await assert.rejects(p, new RegExp(fault + " failed"));
      }
    }
    await turn();
    assert.equal(owned.size + maps.length, 0);
  }
  // A failed scatter cannot submit its download. The other two
  // collectives use the original inputs and can still complete.
  for (const fail of [false, true]) {
    submissions = bindings.length = 0;
    rejectPass = fail;
    const data = buffer(4), offset = buffer(4), packed = buffer(5);
    const run = parent.child("shift", {data, offset, packed});
    assert.equal(bindings.length, 4);
    const [gather, scatter, rank, compact] = bindings;
    assert.equal(submissions, fail ? 4 : 6);
    for (const group of [gather, scatter]) {
      assert.equal(group[0], data);
      assert.equal(group[1], offset);
    }
    assert.equal(rank[0], offset);
    assert.equal(compact[0], data);
    assert.equal(compact[1], rank[1]);
    assert.equal(compact[2], packed);
    maps.shift().resolve(7);
    if (fail) await assert.rejects(run.results.maxima, /submission failed/);
    else {
      maps.shift().resolve(9);
      assert.equal((await run.results.maxima)[0], 9);
    }
    assert.equal((await run.results.lookup)[0], 7);
    assert.equal(await run.results.packed, packed);
    await turn();
    assert.equal(owned.size + maps.length, 0);
  }
  // Both scan endpoints share one binding. The second binding holds
  // the words that survive the host turn, including the last endpoint.
  for (const fail of [false, true]) {
    bindings.length = 0;
    const validation = Promise.withResolvers();
    scope = validation;
    const prefix = buffer(4), dst = buffer();
    const run = parent.child("staged", {values:buffer(3), prefix, dst});
    const [scan, copy, scalar] = bindings;
    assert.equal(copy[0], scan[1]);
    assert.equal(scalar[0], scan[1]);
    assert.equal(scalar.length, 2);
    assert.notEqual(scalar[1], scan[1]);
    maps.shift().resolve(21);
    await turn();
    assert.equal(bindings.length, 3);
    validation.resolve(fail ? Error("scan failed") : null);
    if (fail) {
      for (const answer of Object.values(run.results)) await assert.rejects(answer, /scan failed/);
      assert.equal(bindings.length, 3);
    } else {
      assert.equal(await run.results.sum, 21);
      assert.equal(await run.results.prefix, prefix);
      assert.equal(await run.results.dst, dst);
      assert.deepEqual(bindings[3], [scalar[1], dst]);
    }
    await run.done;
    assert.equal(owned.size + maps.length, 0);
  }
  parent.close();
}
// Cancel the only successor through a forwarding wrapper. Delivery ends
// immediately, but the timeline still owes cleanup of its one download.
{
  const {create, timeline} = await load("single");
  const open = await create(device);
  let active, replace = true;
  const state = timeline((frame, inputs) => {
    active = open(replace ? {...frame} : frame, inputs);
    // Register ahead of the timeline's own await on the same download.
    active.results.next.then(words => words.fill(99), () => {});
    return active;
  }, {state:Uint32Array.of(7)});
  // A lost binding still owns the download until the map retires.
  const lostFrame = state.advance(0, {data:buffer()});
  await assert.rejects(state.advance(0, {data:buffer()}), /busy/);
  maps.shift().resolve(8);
  await assert.rejects(lostFrame, /forward.*frame/);
  assert.equal(owned.size, 0);
  assert.equal(state.revision, 0);
  assert.deepEqual(state.snapshot().state, Uint32Array.of(7));
  replace = false;
  for (const fail of [false, true]) {
    let settled = false;
    const attempt = state.advance(0, {data:buffer()});
    const rejected = assert.rejects(attempt, {name:"AbortError"}).then(() => { settled = true; });
    assert(active.cancel("next"));
    await assert.rejects(active.results.next, {name:"AbortError"});
    await turn();
    assert.equal(owned.size, 1);
    assert.equal(settled, false, "retry allowed before the last map retired");
    await assert.rejects(state.advance(0, {data:buffer()}), /busy/);
    const map = maps.shift();
    if (fail) {
      map.reject(Error("late map failure"));
      await assert.rejects(active.results.preview, /late map failure/);
    } else {
      map.resolve(9);
      assert.deepEqual(await active.results.preview, Uint32Array.of(9));
    }
    await rejected;
    assert.equal(owned.size, 0);
    assert.equal(state.revision, 0);
    assert.deepEqual(state.snapshot().state, Uint32Array.of(7));
  }
  const retry = state.advance(0, {data:buffer()});
  maps.shift().resolve(10);
  (await retry).release();
  assert.deepEqual(await active.results.next, Uint32Array.of(99));
  assert.deepEqual(await active.results.preview, Uint32Array.of(10));
  assert.deepEqual(state.snapshot().state, Uint32Array.of(10));
}
// A failed trace must retire both downloads before a retry can reuse
// the field slots. A late map failure must preserve the tracing error.
{
  const {create, timeline} = await load("joined");
  const open = await create(device);
  const seed = {a:Uint32Array.of(1), b:Uint32Array.of(2), c:Uint32Array.of(3), d:4};
  const error = Error("trace after open");
  let fail = true;
  const state = timeline((frame, inputs) => {
    const view = open(frame, inputs);
    if (fail) throw error;
    return view;
  }, seed);
  const step = n => state.advance(0, {data:buffer(), local:Uint32Array.of(n), i:0});
  let settled = false;
  const rejected = assert.rejects(step(3), e => e === error).then(() => { settled = true; });
  const [field, sample] = maps.splice(0);
  sample.reject(Error("late failure"));
  await turn();
  assert.equal(settled, false);
  await assert.rejects(step(6), /busy/);
  field.resolve(7);
  await rejected;
  assert.equal(owned.size, 0);
  assert.equal(state.revision, 0);
  assert.deepEqual(state.snapshot(), seed);
  fail = false;
  const retry = step(6);
  for (const map of maps.splice(0)) map.resolve(9);
  const next = await retry;
  assert.deepEqual(await next.view.results.first, Uint32Array.of(9));
  assert.deepEqual(state.snapshot(), {a:Uint32Array.of(9), b:Uint32Array.of(6), c:Uint32Array.of(9), d:9});
  next.release();
}
// Even with no CPU field successor, a lost view can hold a GPU slot.
// Its receipt can finish while a separate read still owns storage.
{
  const {create, timeline} = await load("ring");
  const open = await create(device);
  const slots = [buffer(), buffer()];
  const forwarded = [];
  let lost;
  const state = timeline((frame, inputs) => {
    forwarded.push(inputs);
    const view = open(frame, inputs);
    if (lost) return view;
    lost = view;
    throw Error("trace failed");
  }, {stars:slots});
  const failed = assert.rejects(state.advance(0), /trace failed/);
  assert.throws(() => lost.child("inspect"), /no child admission/);
  assert.equal(await lost.results.next, slots[1]);
  await turn();
  await assert.rejects(state.advance(0), /busy/);
  maps.shift().resolve(7);
  await failed;
  assert.equal(owned.size, 0);
  assert.equal(state.snapshot().stars, slots[0]);
  const {release: unpin} = state.retain(0);
  const retry = await state.advance(0, undefined);
  assert.equal(state.snapshot().stars, slots[1]);
  maps.shift().resolve(9);
  await retry.view.done;
  const {release} = retry;
  release();
  assert.throws(() => retry.view.child("inspect"), /no child admission/);
  await assert.rejects(state.advance(1), /no free/);
  const ready = state.whenReady();
  unpin();
  const next = await state.advance(await ready, null);
  // Omitted and undefined inputs each get a fresh object. The wrapper
  // receives any explicit value unchanged, even after a failed attempt.
  assert.deepEqual(forwarded, [{}, {}, null]);
  assert.notEqual(forwarded[0], forwarded[1]);
  // Spent callbacks cannot release a new frame using the same slots.
  release();
  unpin();
  await assert.rejects(state.advance(2), /no free/);
  maps.shift().resolve(11);
  await next.view.done;
  next.release();
  assert.equal(await state.whenReady(), 2);
  assert.deepEqual(await retry.view.results.preview, Uint32Array.of(9));
}
// Both field successors observe one download. A scalar read decides
// whether they and the ready field commit, even after all ports are edited.
{
  const {create, timeline} = await load("joined");
  const open = await create(device);
  const seed = {a:Uint32Array.of(1), b:Uint32Array.of(2), c:Uint32Array.of(3), d:4};
  let view;
  const state = timeline((...args) => view = open(...args), seed);
  for (const fail of [true, false]) {
    const local = Uint32Array.of(fail ? 5 : 6);
    const step = state.advance(0, {data:buffer(), local, i:0});
    const [field, sample] = maps.splice(0);
    const result = view.results;
    result.ready.fill(90);
    const preview = await result.preview;
    assert.deepEqual(preview, local);
    preview.fill(91);
    field.resolve(fail ? 7 : 8);
    (await result.first).fill(92);
    const sibling = await result.__proto__;
    assert.deepEqual(sibling, Uint32Array.of(fail ? 7 : 8));
    sibling.fill(93);
    assert.deepEqual(state.snapshot(), seed);
    if (fail) {
      sample.reject(Error("sample failed"));
      await assert.rejects(step, /sample failed/);
      assert.equal(state.revision, 0);
      assert.deepEqual(state.snapshot(), seed);
    } else {
      sample.resolve(9);
      (await step).release();
      assert.equal(state.revision, 1);
      assert.deepEqual(state.snapshot(), {a:Uint32Array.of(8), b:local, c:Uint32Array.of(8), d:9});
    }
    assert.equal(owned.size, 0);
  }
}
// The CPU sum and a later confirmation read the same revision.
{
  const {create, timeline} = await load("frame");
  const open = await create(device);
  const inputs = {data:buffer(), other:buffer(), i:0, score:buffer(), copy:buffer()};

  // A direct timeline already owns the previous field. A wrapper can
  // retain the frame, so its probe still needs an independent snapshot.
  for (const direct of [true, false]) {
    let exposed, allocated = 0;
    const trace = (frame, inputs) => {
      exposed = frame.state;
      return open(frame, inputs);
    };
    const world = timeline(direct ? open : trace, {state:Uint32Array.of(5, 7, 11)});
    const Words = Uint32Array;
    let step;
    // Count both explicit copies and scratch arrays filled by the reduction.
    // Restore the constructor before any readback can allocate its result.
    try {
      globalThis.Uint32Array = new Proxy(Words, {
        construct(Type, args) {
          const words = new Type(...args);
          allocated += words.length;
          return words;
        }
      });
      step = world.advance(0, inputs);
    } finally {
      globalThis.Uint32Array = Words;
    }
    assert.equal(allocated, direct ? 0 : 3);
    for (const map of maps.splice(0)) map.resolve(6);
    const frame = await step;
    assert.equal(frame.view.results.sum, 23);
    const probe = frame.view.child("probe");
    frame.release();
    exposed?.fill(99);
    await probe.ready.confirm;
    assert.deepEqual(probe.child("confirm").results.previous, Uint32Array.of(5, 7, 11));
    probe.close();
  }

  let view, previous = 7;
  const state = timeline((...args) => view = open(...args), {state:Uint32Array.of(previous)});
  // No view exists to retire a job when a binding throws during open.
  for (const key of ["score", "copy"]) {
    const before = submissions;
    const bad = {...inputs, get [key]() { throw Error("binding failed"); }};
    await assert.rejects(state.advance(0, bad), /binding failed/);
    assert.equal(submissions, before);
    assert.equal(owned.size + maps.length, 0);
    assert.equal(state.revision, 0);
  }

  // Commit needs next. Confirmation needs whole and point. Retrying a
  // failed advance must wait for all three maps to retire.
  const orders = [
    ["next", "whole", "point"], ["next", "point", "whole"],
    ["whole", "next", "point"], ["whole", "point", "next"],
    ["point", "next", "whole"], ["point", "whole", "next"]
  ];
  for (const order of orders) {
    for (const fault of ["none", "next", "cancel", "whole", "point", "previews"]) {
      const schedule = order.join(" → ") + " (fault " + fault + ")";
      const revision = state.revision, value = previous + 1;
      const rollback = fault === "next" || fault === "cancel";
      const failedGate = fault === "whole" || fault === "point";
      let settled = false, retired = false;
      const attempt = state.advance(revision, inputs).finally(() => { settled = true; });
      const probe = view.child("probe");
      assert.equal(view.results.sum, previous, schedule);
      view.done.then(() => { retired = true; });
      const result = rollback
        ? assert.rejects(attempt, fault === "cancel" ? {name:"AbortError"} : /next failed/, schedule)
        : attempt;
      if (fault === "cancel") assert(view.cancel("next"));
      if (fault === "previews") {
        assert(view.cancel("whole"));
        assert(view.cancel("point"));
        await assert.rejects(view.results.whole, {name:"AbortError"});
        await assert.rejects(view.results.point, {name:"AbortError"});
      }
      assert.equal(maps.length, 3, schedule);
      const [next, whole, point] = maps.splice(0);
      const jobs = {next, whole, point};
      const finished = new Set();
      for (const name of order) {
        if (name === fault) jobs[name].reject(Error(name + " failed"));
        else jobs[name].resolve(name === "whole" ? 42 : value);
        finished.add(name);
        await turn();
        assert.equal(owned.size, 3 - finished.size, schedule);
        assert.equal(retired, finished.size === 3, schedule);
        assert.equal(settled, rollback ? retired : finished.has("next"), schedule);
        if (!settled) await assert.rejects(state.advance(revision, inputs), /busy/);
        if (failedGate || !finished.has("whole") || !finished.has("point")) {
          assert.throws(() => probe.child("confirm"), /not ready/);
        } else {
          assert.equal(probe.child("confirm").results.point, value);
        }
      }
      const frame = await result;
      if (!rollback) {
        (await view.results.next).fill(99);
        frame.release();
      }
      assert.throws(() => view.child("probe"), RangeError);
      assert.equal(state.revision, revision + Number(!rollback), schedule);
      assert.deepEqual(state.snapshot().state, Uint32Array.of(rollback ? previous : value), schedule);

      // The store shares the point's map. Canceling delivery leaves both
      // the receipt and the already admitted probe alive.
      if (fault === "point") {
        await assert.rejects(view.results.point, /point failed/);
        await assert.rejects(view.results.copy, /point failed/);
      } else {
        assert.equal(await view.results.copy, inputs.copy);
      }
      if (failedGate) {
        await assert.rejects(probe.ready.confirm, {message:fault + " failed"});
      } else {
        await probe.ready.confirm;
        for (let i = 0; i < 2; i++) {
          const {results} = probe.child("confirm");
          assert.deepEqual(results.previous, Uint32Array.of(previous));
          assert.deepEqual(results.whole, Uint32Array.of(42));
          assert.equal(results.point, value);
          results.previous.fill(91);
          results.whole.fill(92);
        }
      }
      probe.close();
      if (!rollback) previous = value;
    }
  }
}
const lost = view(inputs());
loss.resolve({message:"gone"});
await lost.done;
await assert.rejects(lost.results.final, /gone/);
assert.equal(owned.size, 0);
console.log("settlement, input capture, out-of-order replies, failures and loss");
