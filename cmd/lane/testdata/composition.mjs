// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
import { join } from "node:path";

const load = name => import(pathToFileURL(join(process.argv[2], name + ".mjs")));
const cpu = await (await load("cpu")).create();
const cases = JSON.parse(process.argv[3]);
for (const {x, n, ...want} of cases) {
  const inputs = {data: new Uint32Array([123, x]), index: 1, count: n};
  const view = cpu(inputs);
  const {delayed, ...now} = view.results;
  inputs.count = 0;
  assert.deepEqual({...now, delayed: await delayed}, want);
  assert.equal(view.child("press").results.immediate, want.delayed);
  assert(!view.cancel("high"));
  assert(!view.cancel("delayed"));
  view.close();
  assert.throws(() => view.child("press"), RangeError);
}
// A uint32 has one zero, even when the input is a rounded coordinate.
{
  const data = Uint32Array.of(0);
  let reads = 0;
  const view = cpu({data, index: 0, get count() { reads++; return Math.trunc(-0.5); }});
  assert.equal(view.results.original, 0);
  assert.equal(await view.results.delayed, view.results.original);
  assert.equal(reads, 1);
  view.close();
  const object = { [Symbol.toPrimitive]() { assert.fail("coerced a word input"); } };
  for (const count of [-1, 0.5, 2 ** 32, NaN, Infinity, "0", undefined, false, object, 0n, Symbol()]) {
    assert.throws(() => cpu({data, index: 0, count}), {name:"TypeError", message:/view\/count.*uint32/});
  }
}
// A ready value still belongs to its view and has a separate delivery turn.
// Synchronous cancellation rejects immediately. The other result settles
// in its first reaction, so its observer runs one microtask later.
{
  const first = cpu({data: new Uint32Array([1]), index: 0, count: 1});
  const second = cpu({data: new Uint32Array([2]), index: 0, count: 2});
  const order = [];
  first.results.delayed.then(x => order.push(x));
  second.results.delayed.catch(error => order.push(error.name));
  const answer = first.child("press").results.immediate;
  first.close();
  assert.equal(second.cancel("original"), false);
  assert.equal(second.cancel({toString: () => "delayed"}), false);
  assert(second.cancel("delayed"));
  assert(!second.cancel("delayed"));
  await Promise.resolve();
  assert(!first.cancel("delayed"));
  assert.deepEqual(order, ["AbortError"]);
  await Promise.resolve();
  assert.deepEqual(order, ["AbortError", answer]);
}
assert.throws(() => cpu({data: [1]}), {name:"TypeError", message:/view\/data.*Uint32Array/});
assert.throws(() => cpu({data: new Uint32Array([1]), index: 1}),
  {name:"RangeError", message:/word index 1 out of range for view\/data \(length 1\)/});
const windowed = Uint32Array.of(99, 7, 9, 99).subarray(1, 3);
Object.defineProperty(windowed, "length", {value:3});
assert.throws(() => cpu({data:windowed, index:2, count:1}),
  {name:"RangeError", message:/word index 2 out of range for view\/data \(length 2\)/});

// A controlled copy queue. Every selected word comes from the field
// actually passed to copyBufferToBuffer. Map completion is independent.
globalThis.GPUTextureUsage = {COPY_SRC:1};
globalThis.GPUBufferUsage = {MAP_READ: 1, COPY_SRC: 4, COPY_DST: 8};
globalThis.GPUMapMode = {READ: 1};
const maps = [], offsets = [], scopes = [];
const loss = Promise.withResolvers();
let retired = 0, unmapped = 0, errors = {};
const device = {
  lost: loss.promise, limits: {maxBufferSize: 4096},
  pushErrorScope(filter) { scopes.push(filter); },
  popErrorScope() { return Promise.resolve(errors[scopes.pop()] ?? null); },
  queue: {submit() {}},
  createCommandEncoder() {
    return {
      copyTextureToBuffer({texture,origin}, {buffer,offset}, size) {
        assert.deepEqual(size, [1,1]);
        assert.deepEqual(origin, [1,1]);
        this.copyBufferToBuffer(texture, 4*(origin[1]*texture.width+origin[0]), buffer, offset, 4);
      },
      copyBufferToBuffer(field, offset, buffer, dst, bytes) {
        assert.equal(dst, 0);
        assert.equal(bytes, 4);
        offsets.push(offset);
        buffer.data.setUint32(0, field.ids[offset/4], true);
      },
      finish() {}
    };
  },
  createBuffer({size, usage}) {
    assert.equal(size, 4);
    assert.equal(usage, 9);
    return {
      data: new DataView(new ArrayBuffer(4)), mapState: "unmapped",
      async mapAsync() {
        const gate = Promise.withResolvers();
        maps.push(gate);
        await gate.promise;
        this.mapState = "mapped";
      },
      getMappedRange() { assert.equal(this.mapState, "mapped"); return this.data.buffer; },
      unmap() { this.mapState = "unmapped"; this.data.buffer.transfer(); unmapped++; },
      destroy() { assert.equal(this.mapState, "unmapped"); retired++; }
    };
  }
};
const {create} = await load("picking");
const open = await create(device);
const field = value => ({ids:{size:4096, usage:4, mapState:"unmapped", ids:{513:value}}});
const coord = {x:1, y:1};
const texture = value => ({ids:{width:512,height:2,dimension:"2d",depthOrArrayLayers:1,
  format:"r32uint",sampleCount:1,usage:1,ids:{513:value}}});
assert.throws(() => open(field(7)), /r32uint/);
const inputs = texture(7);
assert.throws(() => open({ids:{...inputs.ids, usage:16}}), /COPY_SRC/);
const first = open(inputs);
inputs.ids = texture(8).ids;
const second = open(inputs);
const a = first.child("probe", coord), b = second.child("probe", coord);
first.close();
assert.throws(() => first.child("probe", coord), RangeError);
assert.throws(() => a.child("confirm"), /ready/);
assert.throws(() => second.child("probe", {x:0, y:2}),
  {name:"RangeError", message:/word index 1024 out of range for view\/ids \(length 1024\)/});
assert.throws(() => second.child("probe", {x:-1, y:0}), {name:"TypeError", message:/view\/probe\/x.*uint32/});
assert(a.cancel("preview"));
await assert.rejects(a.results.preview, {name:"AbortError"});
maps[1].resolve();
await b.ready.confirm;
assert.equal(b.child("confirm").results.id, 8);
assert.throws(() => a.child("confirm"), /ready/);
maps[0].resolve();
await a.ready.confirm;
assert.equal(a.child("confirm").results.id, 7);
assert.equal(a.child("confirm").results.id, 7);
a.close();
assert.throws(() => a.child("confirm"), RangeError);
const failed = second.child("probe", coord);
maps[2].reject(new Error("map failure"));
await assert.rejects(failed.results.preview, /map failure/);
await assert.rejects(failed.ready.confirm, /map failure/);
assert.throws(() => failed.child("confirm"), /ready/);
// A successful map is insufficient if any validation scope failed. Prefer
// the innermost error and release staging even when no port can receive it.
for (const scope of ["validation", "out-of-memory", "internal"]) {
  const error = new Error(scope);
  errors = {internal: new Error("outer"), [scope]: error};
  const invalid = second.child("probe", coord);
  assert.equal(scopes.length, 0);
  maps.at(-1).resolve();
  await assert.rejects(invalid.results.preview, e => e === error);
  await assert.rejects(invalid.ready.confirm, e => e === error);
  assert.throws(() => invalid.child("confirm"), /ready/);
}
errors = {};
assert.deepEqual(offsets, Array(6).fill(2052));
const select = await (await load("requirements")).create(device);
function selection() {
  const data = field(7);
  data.ids.ids[514] = 11;
  const view = select({...data, start:513, labels:new Uint32Array([1, 2])});
  const probe = view.child("probe", {end:514});
  view.results.legend.fill(0);
  view.close();
  return {view, probe, start:maps.at(-2), end:maps.at(-1)};
}
for (const reverse of [false, true]) {
  const {view, probe, start, end} = selection();
  let reads = 0;
  const confirm = () => probe.child("confirm", {get repeatKey() { reads++; return false; }});
  assert.throws(confirm, /not ready/);
  const [first, last] = reverse ? [end, start] : [start, end];
  const [published, pending] = reverse ? [probe, view] : [view, probe];
  assert(pending.cancel("preview"));
  await assert.rejects(pending.results.preview, {name:"AbortError"});
  first.resolve();
  await published.results.preview;
  assert.throws(confirm, /not ready/);
  assert.equal(reads, 0);
  last.resolve();
  await probe.ready.confirm;
  for (const inputs of [undefined, null]) {
    assert.throws(() => probe.child("confirm", inputs), {name:"TypeError", message:/repeatKey.*boolean/});
  }
  for (let n = 0; n < 2; n++) {
    const r = confirm().results;
    assert.deepEqual({...r}, {repeat:false, labels:new Uint32Array([1, 2]), start:7, end:11});
    r.labels.fill(0);
  }
  probe.close();
  assert.throws(confirm, RangeError);
  assert.equal(reads, 2);
}
{
  const {view, probe, start, end} = selection();
  end.reject(new Error("failed endpoint"));
  await assert.rejects(probe.ready.confirm, /failed endpoint/);
  start.resolve();
  await view.results.preview;
  assert.throws(() => probe.child("confirm"), /not ready/);
}
assert.deepEqual(offsets.slice(6), [2052,2056,2052,2056,2052,2056]);
// A long path must load and open before any child is requested. Interleave
// roots, then reuse one admitted parent with two different local inputs.
{
  const gateDepth = 64, depth = 768;
  const deep = await (await load("deep")).create(device);
  function walk(event, count) {
    for (let i = 0; i < count; i++) {
      const parent = event;
      event = parent.child("next");
      parent.close();
    }
    return event;
  }
  function start(id) {
    const view = deep({...field(id), index:513, labels:Uint32Array.of(id, id+1)});
    view.results.legend.fill(0);
    return {id, parent:walk(view, gateDepth - 1), map:maps.at(-1)};
  }
  const old = start(7), current = start(11);
  for (const {parent, map, id} of [current, old]) {
    assert.throws(() => parent.child("confirm", {get row() { assert.fail(); }}), /not ready/);
    map.resolve();
    await parent.ready.confirm;
    const left = parent.child("confirm", {row:0}), right = parent.child("confirm", {row:1});
    parent.close();
    for (const [event, row] of [[right, 1], [left, 0]]) {
      const r = walk(event, depth - gateDepth).results;
      assert.equal(r.id, id);
      assert.equal(await r.original, id);
      assert.equal(r.label, id + row);
    }
  }
}
const lost = second.child("probe", coord);
loss.resolve({message:"gone"});
await assert.rejects(lost.ready.confirm, /gone/);
assert.equal(offsets.at(-1), 2052);
assert.equal(unmapped, 12);
assert.equal(retired, 15);
console.log(cases.length, "CPU cases, joint admission, bound fields, failed map, scopes and loss");
