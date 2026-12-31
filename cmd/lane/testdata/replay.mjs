// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// This schedule driver supplies the shader's output word explicitly.
// Run the dashboard in a WebGPU browser to exercise WGSL execution.
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
import { setImmediate as turn } from "node:timers/promises";
const { create } = await import(pathToFileURL(process.argv[2]));
const { views: expectedViews, turns } = JSON.parse(process.argv[3]);
globalThis.GPUBufferUsage = { MAP_READ: 1, COPY_SRC: 4, COPY_DST: 8, STORAGE: 128 };
globalThis.GPUMapMode = { READ: 1 };
const word = () => ({ size: 4, usage: 128, mapState: "unmapped" });
const input = { left: word(), right: word() };

function target(bytes = 4) {
  const loss = Promise.withResolvers();
  const maps = [], scopes = [], buffers = [];
  let copies = 0, submits = 0;
  const device = {
    lost: loss.promise, lose: loss.resolve,
    limits: { maxStorageBuffersPerShaderStage: 3, maxBindingsPerBindGroup: 3,
              maxStorageBufferBindingSize: bytes, maxBufferSize: bytes },
    pushErrorScope(filter) { scopes.push(filter); },
    popErrorScope() { return Promise.resolve(scopes.pop() === "validation" ? this.invalid : null); },
    createShaderModule({code}) {
      assert.match(code, bytes === 4 ? /return lessWord\(20u, max\(x, y\)\);/ : /return lessWord\(20u, x\);/);
      return { code };
    },
    async createComputePipelineAsync({label}) { return { label, getBindGroupLayout: () => ({}) }; },
    createBuffer({size, usage}) {
      assert.equal(size, bytes);
      assert.equal(usage, buffers.length % 2 ? 9 : 132);
      const buffer = {
        mapped: false, destroyed: false, bytes: new ArrayBuffer(size),
        get mapState() { return this.mapped ? "mapped" : "unmapped"; },
        async mapAsync(mode) {
          assert.equal(mode, 1);
          assert.equal(submits, maps.length + 1);
          const gate = Promise.withResolvers();
          maps.push(gate);
          const words = await gate.promise;
          if (this.destroyed) throw new Error("destroyed");
          const data = new DataView(this.bytes);
          if (bytes === 4) data.setUint32(0, words, true);
          else words.forEach((word, i) => data.setUint32(i * 4, word, true));
          this.mapped = true;
        },
        getMappedRange() { assert(this.mapped); return this.bytes; },
        unmap() { assert(this.mapped); this.mapped = false; this.bytes.transfer(); },
        destroy() { assert(!this.destroyed); this.destroyed = true; }
      };
      buffers.push(buffer);
      return buffer;
    },
    createBindGroup({entries}) {
      assert.equal(entries[0].resource.buffer, input.left);
      if (bytes === 4) assert.equal(entries[1].resource.buffer, input.right);
      assert.equal(entries.at(-1).resource.buffer, buffers.at(-2));
    },
    createCommandEncoder() {
      return {
        beginComputePass() { return {
          setPipeline() {}, setBindGroup() {}, end() {},
          dispatchWorkgroups(n) { assert.equal(n, 1); }
        }; },
        copyBufferToBuffer(a, ao, b, bo, size) {
          assert.equal(a, buffers.at(-2)); assert.equal(b, buffers.at(-1));
          assert.deepEqual([ao, bo, size], [0, 0, bytes]);
          copies++;
        },
        finish() {}
      };
    },
    queue: { submit() { submits++; } },
    maps, buffers,
    check(n) {
      assert.equal(submits, n); assert.equal(copies, n);
      assert.equal(buffers.length, 2*n); assert.equal(scopes.length, 0);
      for (const b of buffers) assert(b.destroyed && !b.mapped);
    }
  };
  return device;
}

function* permutations(s) {
  if (!s) yield "";
  for (const e of s) for (const tail of permutations(s.replace(e, ""))) yield e + tail;
}

let orders = 0;
for (const order of permutations("AVBPQ")) {
  if (/[BPQ]/.test(order.split("V")[0])) continue;
  const gpu = target(), view = await create(gpu);
  const a = view(input), results = [];
  let b;
  for (const e of order) {
    if (e === "A") gpu.maps[0].resolve(0);
    else if (e === "V") b = view(input);
    else if (e === "B") gpu.maps[1].resolve(1);
    else results.push(a.child("press").results.inspect);
    await turn();
  }
  assert.deepEqual(await Promise.all([a.results.alert, b.results.alert, ...results]), expectedViews);
  gpu.check(2);
  orders++;
}
assert.equal(orders, 30);

for (const order of permutations("ABC")) {
  const gpu = target(), view = await create(gpu), a = view(input), b = a.child("press");
  const observe = p => p.catch(error => error.name);
  for (const e of order) {
    if (e === "A") a.cancel("alert");
    if (e === "B") b.cancel("inspect");
    if (e === "C") gpu.maps[0].resolve(1);
    await turn();
  }
  const expected = e => order.indexOf(e) < order.indexOf("C") ? "AbortError" : true;
  assert.equal(await observe(a.results.alert), expected("A"));
  assert.equal(await observe(b.results.inspect), expected("B"));
  assert.equal(a.cancel("alert"), false);
  assert.equal(await a.child("press").results.inspect, true);
  assert.throws(() => a.child("other"), RangeError);
  a.close();
  assert.throws(() => a.child("press"), RangeError);
  gpu.check(1);
}

// Compare the two sides of a delivery turn with the Go reference.
assert.equal(turns.length, 4);
for (const { late, failed, value, before, after } of turns) {
  const gpu = target(), view = await create(gpu), v = view(input);
  const publish = () => failed ? gpu.maps[0].reject(new Error("map failed")) : gpu.maps[0].resolve(1);
  if (late) {
    publish();
    await turn();
  }
  const a = v.child("press"), b = v.child("press");
  v.close();
  if (!late) publish();
  assert.equal(a.cancel("inspect"), before);
  await turn();
  assert.equal(b.cancel("inspect"), after);
  await assert.rejects(a.results.inspect, {name: "AbortError"});
  for (const result of [v.results.alert, b.results.inspect]) {
    if (failed) await assert.rejects(result, {message: value});
    else assert.equal(await result, value);
  }
  gpu.check(1);
}

// Publication precedes admission. Delivery still takes a reaction turn.
{
  const gpu = target(), view = await create(gpu), a = view(input);
  gpu.maps[0].resolve(0);
  assert.equal(await a.results.alert, false);
  const p = a.child("press"), q = a.child("press");
  a.close();
  assert.equal(p.cancel(), false);
  assert.equal(p.cancel({toString: () => "inspect"}), false);
  assert.equal(p.cancel("unknown"), false);
  assert.equal(p.cancel("inspect"), true);
  assert.equal(p.cancel("inspect"), false);
  await Promise.resolve();
  assert.equal(q.cancel("inspect"), false);
  await assert.rejects(p.results.inspect, {name: "AbortError"});
  assert.equal(await q.results.inspect, false);
  assert.throws(() => q.child("press"), RangeError);
  gpu.check(1);
}

// Only descendants observe this batch. Each request owns its cancellation.
{
  const { create } = await import(pathToFileURL(process.argv[4]));
  const gpu = target(8), view = await create(gpu), a = view({peak: input.left});
  assert.deepEqual(Object.keys(a.results), []);
  assert.equal(a.cancel("__proto__"), false);
  const p = a.child("press"), d = p.child("detail");
  assert(Object.isFrozen(p) && Object.isFrozen(p.results));
  assert.equal(Object.getPrototypeOf(p.results), null);
  assert.equal(Object.getPrototypeOf(d.results), null);
  assert.equal(p.cancel({toString: () => "__proto__"}), false);
  assert.equal(d.cancel("toString"), false);
  assert.equal(d.cancel("constructor"), true);
  assert.equal(d.cancel("constructor"), false);
  gpu.maps[0].resolve([21, 1]);
  await turn();
  await assert.rejects(d.results.constructor, {name: "AbortError"});
  assert.equal(await d.results.then, true);
  assert.equal(await d.results.raw, 21);
  assert.equal(await p.results.__proto__, true);
  assert.equal(d.cancel("then"), false);
  const b = view({peak: input.left});
  gpu.maps[1].reject(new Error("late failure"));
  await turn();
  const late = b.child("press");
  b.close();
  await turn();
  await assert.rejects(late.results.__proto__, /late failure/);
  await assert.rejects(late.child("detail").results.raw, /late failure/);
  gpu.check(2);
}

// Setup can fail and retry on a live device. Concurrent instances need
// independent pipelines but only one subscription to that device's loss.
{
  const gpu = target(), other = target();
  let observers = 0, pipelines = 0;
  const subscribe = gpu.lost.then.bind(gpu.lost);
  gpu.lost.then = handler => { observers++; return subscribe(handler); };
  const build = gpu.createComputePipelineAsync;
  gpu.createComputePipelineAsync = options => { pipelines++; return build(options); };
  gpu.invalid = Error("bad pipeline");
  await assert.rejects(create(gpu), /bad pipeline/);
  gpu.invalid = null;
  const [first, second, separate] = await Promise.all([create(gpu), create(gpu), create(other)]);
  assert.equal(pipelines, 3);
  assert.equal(observers, 1);
  const a = first(input), b = second(input), c = separate(input);
  gpu.lose({message: "disconnected"});
  await assert.rejects(a.results.alert, /disconnected/);
  await assert.rejects(b.results.alert, /disconnected/);
  await assert.rejects(create(gpu), /disconnected/);
  assert.equal(pipelines, 3);
  assert.equal(observers, 1);
  other.maps[0].resolve(1);
  assert.equal(await c.results.alert, true);
  for (const map of gpu.maps) map.resolve(0);
  await turn();
  gpu.check(2);
  other.check(1);
}

for (const how of ["validation", "map", "loss"]) {
  const gpu = target(), view = await create(gpu);
  if (how === "validation") gpu.invalid = new Error(how);
  const a = view(input), press = a.child("press");
  a.close();
  if (how === "loss") gpu.lose({message: how});
  else if (how === "map") gpu.maps[0].reject(new Error(how));
  else gpu.maps[0].resolve(0);
  await assert.rejects(a.results.alert, new RegExp(how));
  await assert.rejects(press.results.inspect, new RegExp(how));
  gpu.check(1);
  if (how === "loss") {
    gpu.maps[0].resolve(1);
    await assert.rejects(view(input).results.alert, /lost/);
    gpu.check(1);
  }
}
const gpu = target(), view = await create(gpu);
await assert.rejects(view({}).results.alert, /storage input at binding 0 in view$/);
gpu.check(0);
gpu.limits.maxBufferSize = 3;
await assert.rejects(create(gpu), RangeError);
console.log("30 view orders, 6 cancellation orders, 4 paired delivery schedules, 3 failure paths");
