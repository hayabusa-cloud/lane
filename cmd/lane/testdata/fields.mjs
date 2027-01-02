// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.


import assert from "node:assert/strict";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { setImmediate as turn } from "node:timers/promises";
import { runInNewContext } from "node:vm";

const load = name => import(pathToFileURL(join(process.argv[2], name + ".mjs")));
const words = (...xs) => Uint32Array.of(...xs);
const ends = await (await load("ends")).create();
assert.throws(() => ends({mask:words()}), /nonempty/);
for (const n of [1,2,3,63,64,65,127,128,129,4097]) {
  const mask = Uint32Array.from({length:n}, (_,i) => [0xffffffff,0,1,0x80000000,3][i%5]);
  const view = ends({mask});
  assert.equal(view.results.raw, mask.at(-1));
  let sum = 0;
  assert.deepEqual(view.results.prefix, mask.map((x,i) => sum += (i ^ Math.max(x,5))));
  assert.equal(view.results.start, 0xffffffff);
  assert.equal(view.results.end, ((n-1)^Math.max(mask.at(-1),5))>>>0);
  assert.equal(view.results.double, (2*view.results.end)>>>0);
  let count = 0;
  assert.deepEqual(view.results.rank, mask.map(x => count += x !== 0));
  assert.equal(view.results.count, count);
  assert.equal(view.results.edge, (count+mask.at(-1))>>>0);
  view.results.rank.fill(0);
  assert.equal(view.child("child").results.kept, count);
  assert.throws(() => view.child("both", {other:words()}), /nonempty/);
  assert.throws(() => view.child("both", {other:new Uint32Array(n+1)}), /equal nonempty/);
  const other = new Uint32Array(n).fill(3);
  const both = view.child("both", {other}).results;
  assert.equal(both.head, 3);
  assert.deepEqual(both.input, other);
  both.input.fill(0);
  assert.equal(other[0], 3);
  assert.equal(both.last, (mask.at(-1)^3)>>>0);
  assert.deepEqual(both.words, mask.map(x => x^3));
  sum = 0;
  assert.deepEqual(both.prefix, both.words.map(x => sum += x));
  view.close();
}
const cpuModule = await load("cpu");
const cpu = await cpuModule.create();

// A short tree must ignore stale roots from a taller tree. A getter can
// open another child between two reductions in the same handler.
{
  const data = Uint32Array.from({length:4097}, (_, i) => Math.imul(i+19, 0x9e3779b1));
  const parent = cpu({x:words(3)});
  const pair = inputs => parent.child("pair", inputs).results;
  const ArrayType = Uint32Array;
  let allocations = 0;
  try {
    globalThis.Uint32Array = class extends ArrayType {
      constructor(...args) { super(...args); allocations++; }
    };
    assert.throws(() => pair({x:data, y:data.subarray(0, 0)}), /nonempty/);
    for (const n of [4097, 1, 128, 65, 3, 64, 63, 2, 127, 129, 7]) {
      const x = data.subarray(0, n);
      let row = [...x];
      while (row.length > 1) {
        const next = [];
        for (let i = 0; i < row.length; i += 2)
          next.push(i+1 < row.length ? (row[i]-row[i+1]) >>> 0 : row[i]);
        row = next;
      }
      const result = pair({x, get y() {
        assert.equal(pair({x, y:data}).left, row[0]);
        return x;
      }});
      assert.equal(result.left, row[0]);
      assert.equal(result.right, x.reduce((a,b) => (a+b) >>> 0));
    }
    assert.equal(allocations, 0);
    await cpuModule.create();
    assert.equal(allocations, 1);
  } finally {
    globalThis.Uint32Array = ArrayType;
    parent.close();
  }
}

const foreign = runInNewContext("Uint32Array.of(0, 7, 9, 0).subarray(1, 3)");
Object.defineProperty(foreign, "length", {value:1});
const observed = cpu({x:foreign}).results;
assert.deepEqual(observed.one, words(7,9));
assert.equal(observed.count, 2);
assert.deepEqual(observed.indexed, words(-21,-26));
assert.equal(observed.indexedSum, (-21-26) >>> 0);
assert.equal(await observed.indexedDiff, 5);
const empty = Object.defineProperty(words(), "byteLength", {value:4});
assert.throws(() => cpu({x:empty}), /nonempty field/);
const signed = Object.defineProperty(new Int32Array(2), Symbol.toStringTag, {value:"Uint32Array"});
for (const x of [signed, new Float32Array(2), new DataView(new ArrayBuffer(8)), undefined])
  assert.throws(() => cpu({x}), /view\/x.*Uint32Array/);
const x = words(2, 0x80000001, 18, 19, 0xffffffff);
const shift = x => (x << (x & 7)) >>> 0;
const inc = x => {
  const y = shift(x);
  return y < x ? shift(y) + 1 : x < 11 ? y + 11 : y - x;
};
const expected = x.map(inc);
// Each call to the measured kernel performs one multiplication.
function counted(open, inputs, expectedProducts) {
  const imul = Math.imul;
  let products = 0;
  try {
    Math.imul = (x, y) => { products++; return imul(x, y); };
    const result = open(inputs);
    assert.equal(products, expectedProducts);
    return result;
  } finally {
    Math.imul = imul;
  }
}
const a = counted(cpu, {x}, x.length);
// Failed checks must neither run an independent scan nor evict the
// previous successful reduction. Each valid scan still reads every word.
{
  const check = inputs => a.child("check", inputs).results;
  const data = words(1, 2, 3);
  const input = {data, i:1, other:data};
  const first = counted(check, input, 6);
  assert.equal(first.total, -15 >>> 0);
  assert.equal(first.sample, -8 >>> 0);
  assert.equal(first.before, -3 >>> 0);
  assert.equal(first.value, 1);
  assert.equal(first.size, 3);
  const changed = words(7, 8, 9);
  const reject = (args, reason) => counted(inputs => assert.throws(() => check(inputs), reason), args, 0);
  reject({data:words(), get i() { throw Error("late read"); }}, /nonempty/);
  reject({data:changed, i:3, get other() { throw Error("late read"); }}, /out of range/);
  reject({data:changed, i:0, get other() { throw Error("late read"); }}, /word index 255 out of range/);
  reject({data:changed, i:1, other:words(1)}, /equal lengths/);
  reject({data:changed, i:1}, /invalid input/);
  assert.deepEqual(counted(check, input, 3), first);
}
// These two index declarations are 64 IDs apart and share the first step.
{
  const items = Uint32Array.from({length:65}, (_, i) => i + 10);
  const span = a.child("span", {items}).results;
  assert.equal(span.end, 74);
  assert.equal(span.start, 10);
}
// The selected product can serve as an index only after the Zip is valid.
{
  const left = words(1,2);
  const pick = inputs => a.child("pick", inputs).results;
  function reject(right, i, reason, products = 0) {
    const args = {left, right, i, get after() { throw Error("late read"); }};
    counted(inputs => assert.throws(() => pick(inputs), reason), args, products);
  }
  reject(words(3), 0, /Zip requires equal lengths/);
  reject(words(0), 0, /Zip requires equal lengths/);
  reject(words(3), 1, /word index 1 out of range.*right/);
  reject(words(3,0), 0, /word index 3 out of range.*left/, 1);
  const valid = counted(pick, {left, right:words(1,0), i:0, after:7}, 1);
  assert.equal(valid.word, 2);
  assert.equal(valid.last, 7);
  // Publishing the whole field adds a length check before the index input.
  const whole = inputs => a.child("whole", inputs).results;
  assert.throws(() => whole({left, right:words(3), get i() { throw Error("late index"); }}),
    /equal nonempty fields.*left.*right/);
  const both = whole({left, right:words(1,0), i:0, after:7});
  assert.deepEqual(both.all, words(1,0));
  assert.equal(both.word, valid.word);
}
// Both fields use inc, but only the second one needs low.
assert.deepEqual(a.results.masked, x.map(word => inc(word & 7)));
const indexed = x.map((word, i) => i - 3*word);
const lowBits = indexed.map(x => x & 255);
const highBits = indexed.map(x => x & ~255);
const diff = ([a, b, c, d, e]) => ((a-b)-(c-d)-e) >>> 0;
assert.deepEqual(a.results.lowBits, lowBits);
assert.equal(a.results.lowDiff, diff(lowBits));
a.results.lowBits.fill(0);
assert.deepEqual(a.results.highBits, highBits);
assert.equal(a.results.highDiff, diff(highBits));
assert.deepEqual(a.results.indexed, indexed);
assert.equal(a.results.count, x.length);
assert.equal(a.results.indexedSum, indexed.reduce((a,b) => (a+b) >>> 0, 0));
a.results.indexed.fill(0);
assert.equal(await a.results.indexedDiff, diff(indexed));
a.results.one.fill(9);
assert.deepEqual(a.results.three, x);
a.results.three.fill(0);
a.results.mapped.fill(0);
assert.deepEqual(await a.results.two, x);
x.fill(0);
await a.ready.child;
a.child("child").results.copy.fill(0);
const child = a.child("child");
assert.deepEqual(child.results.copy, expected);
assert.equal(child.results.last, expected.at(-1));
assert.equal(child.results.root, expected.reduce((x, y) => x + y, 0) >>> 0);

// The gate keeps a private copy of x. The only copy of y belongs to
// the caller, so descendants still need its original input.
const borrow = await (await load("borrow")).create();
for (const x of [words(3, 7, 11), words(29, 31, 37)]) {
  const before = x.slice();
  const view = borrow({x, y:words(41, 43, 47)});
  // A forwarded count belongs to the occurrence even after transfer.
  for (const size of [2, 1]) {
    const right = new Uint32Array(size);
    const counts = view.child("counts", {left:words(1, 2), right});
    counts.results.words.buffer.transfer();
    right.buffer.transfer();
    const compare = () => counts.child("check").child("compare").results.count;
    if (size === 2) assert.equal(compare(), 2);
    else assert.throws(compare, /Zip requires equal lengths/);
  }
  // A forward gather cannot read the part of a snapshot still being filled.
  assert.deepEqual(view.results.reverse, before.toReversed());
  assert.deepEqual(view.results.indexed, words(47 + 2, 43 + 1, 41));
  structuredClone(x, {transfer:[x.buffer]});
  view.results.local.fill(0);
  view.results.movable.fill(0);
  await view.ready.save;
  view.child("save").results.copy.fill(0);
  assert.deepEqual(view.child("save").results.copy, before);
  const read = view.child("read", {i:1, a:words(2, 0, 1)});
  assert.equal(read.results.word, before[1]);
  assert.equal(read.results.other, 43);
  assert.equal(read.results.total, before.reduce((x, y) => x+y, 3));
  assert.deepEqual(read.results.picked, words(before[2], before[0], before[1]));
  view.close();
  for (const i of [2, 0]) assert.equal(read.child("again", {i}).results.word, before[i]);
}

// A child can read a materialized collective through a point or through
// a fused expression. Neither may observe a caller's writable result.
const collect = await (await load("collect")).create();
const ids = words(7, 0, 9, 12, 8);
assert.throws(() => collect({x:ids, mask:words(1)}), /equal nonempty/);
for (const cancel of [false, true]) {
  const view = collect({x:ids, mask:words(2, 2, 0, 1, 0xffffffff)});
  assert.deepEqual(view.results.packed, words(7, 0, 12, 8, 0));
  view.results.packed.fill(0);
  // Only weighted has a private publication for the child. Recompute
  // adjusted from the scan after its local recipient overwrites it.
  view.results.adjusted.fill(0);
  view.results.weighted.fill(0);
  if (cancel) {
    assert.equal(view.cancel("prefix"), true);
    await assert.rejects(view.results.prefix, {name:"AbortError"});
  } else {
    const prefix = await view.results.prefix;
    assert.deepEqual(prefix, words(7, 7, 19, 27, 27));
    prefix.fill(0);
  }
  assert.throws(() => view.child("pick", {i:0, y:words(1)}), /equal nonempty/);
  for (const i of [0, 2]) {
    const pick = counted(inputs => view.child("pick", inputs), {i, y:ids}, 0).results;
    assert.equal(pick.word, i === 0 ? 7 : 12);
    assert.deepEqual(pick.sum, words(15, 8, 29, 40, 36));
    assert.deepEqual(pick.kept, words(14, 26, 0, 0, 0));
    assert.equal(pick.total, 100);
    const original = await pick.original;
    assert.deepEqual(original, words(14, 1, 26, 19, 4));
    original.fill(0);
    pick.sum.fill(0);
  }
  const derived = counted(inputs => view.child("derive", inputs),
    {values:ids, indices:words(3, -1, 3, 10, 0)}, ids.length).results;
  assert.deepEqual(derived.odd, words(1, 27, 0, 0, 0));
  assert.deepEqual(derived.sum, words(21, 22, 54, 89, 109));
  assert.deepEqual(derived.picked, words(21, 15, 21, 0, 2));
  assert.deepEqual(derived.max, words(1, 20, 0, 0, 20));
  // A compacted address of zero selects ids[0]. An invalid one reads zero.
  const chain = bits => view.child("chain", {bits}).results;
  assert.throws(() => chain(words(1)), /equal nonempty/);
  const bits = words(3, 0, -3, 0, 1);
  const first = chain(bits);
  // The lookup finishes before the scan takes the rank array.
  assert.deepEqual(first.picked, words(0, 0, 9, 9, 12));
  first.picked.fill(42);
  assert.deepEqual(first.lookup, words(0, 8, 0, 7, 7));
  assert.deepEqual(first.running, words(3, 6, 6, 6, 7));
  assert.deepEqual(first.backward, words(0, 3, 0, 3, 3));
  first.running.fill(42);
  assert.deepEqual(await first.adjusted, words(4, 4, 1, 1, 2));
  assert.deepEqual(first.filtered, words(7, 0, 8, 0, 0));
  // The sums are [3,3,0,0,1]. Packing may overwrite each consumed word.
  // The lookup at index 2 still needs the original word at index 0.
  assert.deepEqual(first.nonzero, words(3, 3, 1, 0, 0));
  assert.deepEqual(first.odd, words(3, 3, 1, 0, 0));
  assert.equal(first.totalBefore, 7);
  assert.deepEqual(first.even, words(2, 2, 0, 0, 0));
  assert.deepEqual(first.selfLookup, words(0, 0, 3, 3, 3));
  assert.deepEqual(first.mapped, words(8, 8, 0, 0, 9));
  // Lookup 2 still needs the original word at 1 after lookup 1.
  assert.deepEqual(first.alias, words(1, 1, 3, 3, 0));
  assert.deepEqual(first.counts, words(1, 2, 3, 4, 5));
  assert.deepEqual(first.indirect, words(28, 7, 0, 7, 7));
  assert.deepEqual(first.indexed, words(27, 27, 14, 14, 1));
  // A reused address array must lose invalid indices without evaluating them.
  const sparse = counted(chain, words(4, 1, -5, -1, 3), 3);
  assert.deepEqual(sparse.indexed, words(20, 0, 14, 0, 20));
  assert.deepEqual(sparse.mapped, words(0, 0, 0, 7, 12));
  // The private sums are [4,5,0,2^32-1,2]. Clear every unselected tail.
  assert.deepEqual(sparse.odd, words(5, -1, 0, 0, 0));
  assert.equal(sparse.totalBefore, 10);
  assert.deepEqual(sparse.even, words(6, 2, 4, 0, 0));
  // Compute all five published words and only the three valid selections.
  const selected = counted(inputs => view.child("select", inputs),
    {data:ids, address:words(3, 0, 3, 5, -1)}, 8).results;
  assert.deepEqual(selected.all, words(14, 1, 20, 27, 20));
  assert.deepEqual(selected.picked, words(57, 28, 57, 0, 0));
  assert.deepEqual(first.inherited, words(7, 16, 36, 0, 0));
  first.inherited.fill(0);
  assert.deepEqual(chain(words(0, 0, 0, 0, 0)).lookup, words(7, 7, 7, 7, 7));
  assert.deepEqual(chain(bits).inherited, words(7, 16, 36, 0, 0));
  assert.deepEqual(bits, words(3, 0, -3, 0, 1));
  assert.deepEqual(ids, words(7, 0, 9, 12, 8));
}

// This replay controls validation and publication order. The browser page
// checks the arithmetic of actual compute passes.
const usage = globalThis.GPUBufferUsage = {STORAGE:16, MAP_READ:1, COPY_SRC:4, COPY_DST:8};
globalThis.GPUMapMode = {READ:1};
const loss = Promise.withResolvers();
const maps = [], uploads = [], copies = [], writes = [], live = new Set();
let scopes = 0, submissions = 0, failScope, failBind, failUpload;
const grids = [];
let encoders = 0, buffers = 0, bytes = 0;
const buffer = (size = 8, usage = 28) => ({size, usage, mapState:"unmapped"});
// Len needs no GPUDevice and observes only metadata, even under EachIndex.
const size = await (await load("size")).create();
for (const n of [0, 17, 0xffffffff]) {
  const x = buffer(4*n, 0);
  assert.equal(size({x,y:x,last:x}).results.count, n);
}
assert.throws(() => size({x:buffer(12), y:buffer(4), last:buffer(12)}), /equal lengths/);
assert.throws(() => size({x:buffer(), y:buffer(), last:buffer(12)}), /equal lengths.*view\/x.*view\/y.*view\/last/);
assert.throws(() => size({x:buffer(4*2**32), y:buffer(4), last:buffer(4)}), /exceeds uint32/);
{
  const x = buffer();
  const view = size({x,y:x,last:x});
  const ids = {width:7, height:5, dimension:"2d", depthOrArrayLayers:1, format:"r32uint", sampleCount:1, usage:16};
  const frame = view.child("frame", {ids});
  assert.equal(frame.results.pixels, 35);
  assert.throws(() => view.child("frame", {ids:{...ids, format:"rgba8unorm"}}), /r32uint/);
  Object.defineProperty(ids, "width", {get() { assert.fail("late texture access"); }});
  assert.equal(frame.child("match", {mask:new Uint32Array(35)}).results.pixels, 35);
  assert.throws(() => frame.child("match", {mask:words(1)}), /equal lengths/);
}

const device = {
  lost: loss.promise,
  limits:{maxBufferSize:512, maxStorageBufferBindingSize:256, maxStorageBuffersPerShaderStage:8,
          maxBindingsPerBindGroup:8, maxComputeWorkgroupsPerDimension:4},
  pushErrorScope() { scopes++; },
  popErrorScope() {
    assert(scopes-- > 0);
    const r = failScope;
    failScope = undefined;
    return Promise.resolve(r);
  },
  createShaderModule() {},
  async createComputePipelineAsync({label}) { return {label, getBindGroupLayout(){}}; },
  createBindGroup({entries}) {
    if (failBind) throw Error("bind failed");
    for (const {resource:{buffer}} of entries) assert.equal(buffer.mapState,"unmapped");
  },
  createCommandEncoder() {
    encoders++;
    return {
      copyBufferToBuffer(src, offset, dst, start, bytes) {
        if (src.destroy) assert(live.has(src),"copy after destroy");
        copies.push({src, offset, size:dst.size, start, bytes});
      },
      beginComputePass() {
        return {setPipeline(){}, setBindGroup(){}, dispatchWorkgroups(x,y=1){grids.push([x,y]);}, end(){}};
      },
      finish() {}
    };
  },
  queue:{
    submit(){submissions++;},
    writeBuffer(b, offset, data) {
      assert(live.has(b) && (b.usage & usage.COPY_DST));
      writes.push([offset, data.getUint32(0, true)]);
    }
  },
  createBuffer({size, usage:flags, mappedAtCreation}) {
    buffers++;
    bytes += size;
    const data = new ArrayBuffer(size);
    const b = {
      ...buffer(size, flags), mapState:mappedAtCreation ? "mapped" : "unmapped",
      async mapAsync() {
        const gate = Promise.withResolvers();
        maps.push(gate);
        const xs = await gate.promise;
        if (!live.has(this)) throw Error("destroyed");
        new Uint32Array(data).set(xs);
        this.mapState = "mapped";
      },
      getMappedRange() {
        assert.equal(this.mapState, "mapped");
        if (failUpload && mappedAtCreation) throw Error("upload failed");
        return data;
      },
      unmap() {
        assert.equal(this.mapState, "mapped");
        if (mappedAtCreation) uploads.push(new Uint32Array(data).slice());
        data.transfer();
        this.mapState = "unmapped";
      },
      destroy() {
        assert.equal(this.mapState, "unmapped");
        assert(live.delete(this), "unexpected destroy");
      }
    };
    live.add(b);
    return b;
  }
};
const clean = async () => {
  await turn();
  assert.equal(live.size, 0);
  assert.equal(scopes, 0);
  assert.equal(maps.length, 0);
};
// The rank pass, direct compaction and last-word projection precede
// return. No host copy or final scalar forwarding pass is allowed.
{
  const draw = await (await load("visibility")).create(device);
  const inputs = {ids:buffer(), mask:buffer(), vertices:buffer(12), args:buffer(16)};
  const view = draw(inputs);
  assert.equal(submissions, 3);
  assert.equal(copies.length + uploads.length + maps.length, 0);
  assert.equal(await view.results.args, inputs.args);
  assert.equal(await view.results.vertices, inputs.vertices);
  await clean();
  const missing = draw({...inputs,args:undefined});
  await assert.rejects(missing.results.args,/invalid field binding/);
  assert.equal(await missing.results.vertices,inputs.vertices);
  failScope = Error("rank validation");
  const badRank = draw(inputs);
  await Promise.all(Object.values(badRank.results).map(p => assert.rejects(p,/rank validation/)));
  const independent = await (await load("independent")).create(device);
  failScope = Error("independent rank");
  const other = independent(inputs);
  await assert.rejects(other.results.vertices,/independent rank/);
  assert.equal(await other.results.args,inputs.args);
  // Nine blocks fit in three rows of three. Five need one padding block.
  // The offsets and compaction use the original grid. Only the independent
  // count needs a second reduction level instead of one endpoint read.
  const limits = device.limits;
  device.limits = {...limits, maxBufferSize:1<<20, maxStorageBufferBindingSize:1<<20};
  const fields = n => ({ids:buffer(4*n), mask:buffer(4*n), vertices:buffer(4*n), args:buffer(16)});
  for (const [n, grid] of [[513,[3,3]], [257,[3,2]]]) {
    for (const open of [independent, draw]) {
      grids.length = 0;
      await Promise.all(Object.values(open(fields(n)).results));
      const expected = [grid, [1,1], grid, grid];
      if (open === independent) expected.push(grid);
      expected.push([1,1]);
      assert.deepEqual(grids, expected);
      await clean();
    }
  }
  const before = [encoders, buffers, submissions];
  const large = independent(fields(1025));
  await assert.rejects(large.results.vertices, /scan grid exceeds device limits for v2 of view/);
  await assert.rejects(large.results.args, /field grid exceeds device limits for v6 of view/);
  assert.deepEqual([encoders, buffers, submissions], before);
  await clean();
  // Three scan levels. Keep the original independent count as a control.
  device.limits.maxComputeWorkgroupsPerDimension = 65535;
  for (const open of [independent, draw]) {
    grids.length = buffers = bytes = 0;
    const view = open(fields(65539));
    await Promise.all(Object.values(view.results));
    assert.deepEqual([grids.length, buffers, bytes], open === draw ? [7,4,266328] : [9,6,270496]);
    await clean();
  }
  device.limits = limits;
  failBind = true;
  const lost = draw(inputs);
  for (const receipt of Object.values(lost.results)) await assert.rejects(receipt,/bind failed/);
  failBind = false;
  await clean();
}
// Four reduction levels. The last two use logical prefixes of the
// first two allocations. A final Store must still bind the caller's dst.
{
  const n = 64**3 + 1, x = buffer(n*4), dst = buffer(16);
  let trace, ids, fail;
  const tree = await (await load("tree")).create({
    ...device,
    limits:{...device.limits, maxBufferSize:2**21, maxStorageBufferBindingSize:2**21,
            maxComputeWorkgroupsPerDimension:65535},
    createBindGroup(group) {
      device.createBindGroup(group);
      trace.push(group.entries.flatMap(({resource:{buffer:b,size}}) => {
        if (b.destroy) assert(live.has(b));
        if (!ids.has(b)) ids.set(b,ids.size);
        return [ids.get(b), b.size/4, size/4];
      }));
      if (fail === "bind" && trace.length === 4) throw Error("late bind");
    },
    queue:{submit() {
      if (fail === "submit") throw Error("late submit");
      device.queue.submit();
    }}
  });
  const start = () => {
    trace = [];
    ids = new Map([[x,0],[dst,1]]);
  };
  for (fail of ["bind","submit","validation",null]) {
    start();
    if (fail === "validation") failScope = Error("late validation");
    const view = tree({x});
    const expected = [[0,n,n,2,4097,4097],[2,4097,4097,3,65,65],
                      [3,65,65,2,4097,2],[2,4097,2,3,65,1]];
    assert.deepEqual(trace,expected);
    if (!fail || fail === "validation") {
      const copy = copies.pop();
      assert.equal(ids.get(copy.src),3);
      assert.deepEqual([copy.offset,copy.bytes,copy.size],[0,4,4]);
      maps.shift().resolve([13]);
    }
    if (fail) {
      await assert.rejects(view.results.root, new RegExp("late "+fail));
    } else {
      assert.equal(await view.results.root,13);
      console.log("private tree",JSON.stringify(trace));
      start();
      const child = view.child("save",{y:x,dst});
      assert.equal(await child.results.dst,dst);
      expected[3] = [2,4097,2,1,4,1];
      assert.deepEqual(trace,expected);
      console.log("stored tree",JSON.stringify(trace));
      child.close();
    }
    view.close();
    await clean();
  }
}
// Two host projections, an independent field destination and a child gate
// share the rank. The original input grants only storage access.
{
  const open = await (await load("endpoints")).create(device);
  const x = buffer(12, usage.STORAGE), prefix = buffer(12, usage.STORAGE);
  const start = submissions, passes = grids.length;
  copies.length = 0;
  const v = open({x, prefix});
  assert.equal(submissions - start, 3);
  assert.equal(grids.length - passes, 2);
  assert.deepEqual(copies.map(c => [c.offset,c.start,c.bytes,c.size]), [[0,0,4,8],[8,4,4,8]]);
  assert.equal(copies[0].src, copies[1].src);
  assert(!live.has(copies[0].src));
  assert(v.cancel("first"));
  await assert.rejects(v.results.first, {name:"AbortError"});
  assert.equal(await v.results.prefix, prefix);
  assert.throws(() => v.child("confirm", {}), /not ready/);
  maps.pop().resolve([1,2]);
  assert.equal(await v.results.last, 2);
  await v.ready.confirm;
  assert.equal(v.child("confirm", {}).results.count, 2);
  // An external storage-only buffer still needs a projection shader.
  const child = v.child("raw", {data:x});
  assert.notEqual(copies.pop().src, x);
  maps.pop().resolve([9]);
  assert.equal(await child.results.end, 9);
  await clean();
  for (const refused of [true,false]) {
    failBind = refused;
    if (!refused) failScope = Error("rank validation");
    const bad = open({x, prefix});
    failBind = false;
    assert.equal(maps.length, refused ? 0 : 1);
    if (!refused) maps.pop().resolve([1,2]);
    for (const result of [...Object.values(bad.results), bad.ready.confirm])
      await assert.rejects(result, refused ? /bind failed/ : /rank validation/);
    await clean();
  }
  copies.length = 0;
}
const raw = await (await load("raw")).create(device);
assert.throws(() => raw({data:buffer(8,usage.STORAGE)}), /view\/data.*COPY_SRC/);
assert.throws(() => raw({data:buffer(7)}), /word-aligned/);
assert.throws(() => raw({data:{...buffer(), mapState:"mapped", get size() {
  assert.fail("read size before checking map state");
}}}), /unmapped/);
assert.throws(() => raw({data:buffer(0)}), /nonempty/);
const source = buffer(8, usage.COPY_SRC);
const v = raw({data:source});
Object.defineProperty(source, "size", {get() { assert.fail("late buffer access"); }});
const check = v.child("check");
assert.throws(() => check.child("size"), /not ready/);
assert.throws(() => v.child("confirm"), /not ready/);
// An unused projection still gates every input read.
let keyReads = 0;
const accept = () => v.child("accept", {get key() { return ++keyReads; }});
assert.throws(accept, /not ready/);
assert.equal(keyReads, 0);
const r = v.child("observe");
assert(r.cancel("raw"));
maps.shift().resolve([11, 12]);
await assert.rejects(r.results.raw, {name:"AbortError"});
await check.ready.size;
assert.equal(check.child("size").results.count, 2);
const repeat = v.child("check");
await repeat.ready.size;
assert.equal(repeat.child("size").results.count, 2);
assert.equal(await v.ready.accept, undefined);
for (const key of [1, 2]) {
  const child = accept();
  assert.equal(child.results.value, key);
  assert.equal(child.child("next").results.echo, key);
  assert.equal(await child.ready.next, undefined);
  child.close();
}
(await v.child("observe").results.raw).fill(13);
assert.deepEqual(await v.child("observe").results.raw, words(11,12));
// Confirm and detail share a publication. Each delivered array is writable.
await v.ready.confirm;
for (const cancel of [true, false]) {
  const confirm = v.child("confirm");
  assert.equal(confirm.results.size, 2);
  if (cancel) {
    assert(confirm.cancel("copy"));
    await assert.rejects(confirm.results.copy, {name:"AbortError"});
  } else {
    const copy = await confirm.results.copy;
    assert.deepEqual(copy, words(11,12));
    copy.fill(0);
  }
  await confirm.ready.detail;
  for (let i = 0; i < 2; i++) {
    const detail = confirm.child("detail");
    const {now, original} = detail.results;
    assert.deepEqual(now, words(11,12));
    now.buffer.transfer();
    const value = await original;
    assert.deepEqual(value, words(11,12));
    value.buffer.transfer();
    assert.equal(detail.child("count").results.size, 2);
  }
}
assert.equal(copies.length, 1);
// Both maps must succeed. Only the second field supplies words.
{
  const measure = () => v.child("measure", {values:buffer(16), ids:buffer()});
  const get = DataView.prototype.getUint32;
  let reads = 0;
  try {
    DataView.prototype.getUint32 = function(...args) { reads++; return get.apply(this,args); };
    const m = measure();
    const [scan,ids] = maps.splice(0);
    ids.resolve([7,9]);
    await turn();
    assert.throws(() => m.child("join"), /not ready/);
    scan.resolve([1,3,6,10]);
    await m.ready.join;
    for (let i = 0; i < 2; i++) {
      const result = m.child("join").results;
      assert.equal(result.size, 4);
      assert.deepEqual(result.ids, words(7,9));
      result.ids.buffer.transfer();
    }
    assert.equal(reads, 2);
  } finally {
    DataView.prototype.getUint32 = get;
  }
  const failed = measure();
  maps.shift().reject(Error("scan map failed"));
  maps.shift().resolve([7,9]);
  await assert.rejects(failed.ready.join, /scan map failed/);
  assert.throws(() => failed.child("join"), /not ready/);
  await clean();
}
for (const cancel of [null, "left", "right"]) {
  const pair = v.child("pair", {data:buffer()});
  assert.throws(() => pair.child("accepted"), /not ready/);
  // The count is ready while the two field results still await one map.
  assert.equal(await pair.results.count, 2);
  assert(!pair.cancel("count"));
  if (cancel) assert(pair.cancel(cancel));
  maps.shift().resolve([7,9]);
  for (const name of ["right", "left"]) {
    if (name === cancel) {
      await assert.rejects(pair.results[name], {name:"AbortError"});
    } else {
      const result = await pair.results[name];
      assert.deepEqual(result, words(7,9));
      result.buffer.transfer();
    }
  }
  await pair.ready.accepted;
  assert.equal(pair.child("accepted").results.size, 2);
  // Subscribe after both writable deliveries have settled or been canceled.
  const inspect = pair.child("inspect");
  assert.throws(() => inspect.child("late"), /not ready/);
  await inspect.ready.late;
  assert.equal(inspect.child("late").results.size, 2);
}
const failedPair = v.child("pair", {data:buffer()});
maps.shift().reject(Error("pair failed"));
for (const p of [failedPair.ready.accepted, failedPair.results.left, failedPair.results.right])
  await assert.rejects(p, /pair failed/);
assert.throws(() => failedPair.child("accepted"), /not ready/);
const failedInspect = failedPair.child("inspect");
await assert.rejects(failedInspect.ready.late, /pair failed/);
assert.throws(() => failedInspect.child("late"), /not ready/);
await clean();
const late = raw({data:buffer()});
maps.shift().reject(Error("bad map"));
await turn();
await assert.rejects(late.ready.confirm, /bad map/);
await assert.rejects(late.ready.accept, /bad map/);
assert.throws(() => late.child("accept"), /not ready/);
assert.throws(() => late.child("confirm"), /not ready/);
await assert.rejects(late.child("observe").results.raw, /bad map/);
const big = raw({data:buffer(516)});
await assert.rejects(big.child("observe").results.raw, /device limits/);
failScope = Error("invalid copy");
const invalid = raw({data:buffer()});
maps.shift().resolve([1,2]);
await assert.rejects(invalid.child("observe").results.raw, /invalid copy/);
await clean();

const push = await (await load("push")).create(device);
const params = () => ({x:words(1,6), y:words(3,4), target:buffer()});
assert.throws(() => push({...params(), get target() { throw Error("missing target"); }}), /missing target/);
assert.equal(uploads.length, 0);
const input = params();
// The upload at entry uses the input. Later uploads use the gate's snapshot.
Object.defineProperties(input.x, {
  length: {get() { throw Error("read .length"); }},
  byteLength: {get() { throw Error("read .byteLength"); }}
});
const sent = counted(push, input, 2);
input.x.fill(0xffffffff);
assert.deepEqual(sent.results.local, words(1,6));
sent.results.local.fill(0);
assert.deepEqual(sent.results.scaled, words(2,12));
sent.results.scaled.fill(0);
assert.deepEqual(sent.results.next, words(3,13));
assert.equal(await sent.results.target, input.target);
assert.deepEqual(uploads.shift(), words(-1,8));
const before = submissions;
assert.throws(() => sent.child("point",{z:buffer(4),j:0}), /equal lengths.*view\/point\/z.*view\/x/);
// The first scan yields [2, 0]. Its last reader can overwrite it with
// [2, 2] to compute position 1 in the CPU table. The GPU index is the
// entry minus its position. Neither check needs the scan of doubled entries.
const lookup = indices => sent.child("lookup", {offsets:words(2,-2), indices, data:buffer()});
assert.throws(() => lookup(words(0)), /word index 1 out of range/);
counted(xs => assert.throws(() => lookup(xs), /word index 2 out of range/), words(0,3), 0);
assert.equal(submissions, before);
const selected = counted(lookup, words(0,2), 2);
assert.equal(selected.results.previous, 2);
assert.deepEqual(selected.results.running, words(0,4));
assert.equal(copies.at(-1).offset, 4);
maps.shift().resolve([13]);
assert.equal(await selected.results.word, 13);
await clean();
const point = sent.child("point",{z:buffer(),j:1});
assert.equal(maps.length,1);
maps.shift().resolve([9]);
assert.equal(await point.results.value,(1-9-6) >>> 0);
assert.equal(await point.results.raw,9);
await clean();
const dest = buffer();
assert.equal(await sent.child("copy",{dest}).results.dest,dest);
assert.deepEqual(uploads.shift(),words(1,6));
const transfer = counted(inputs => sent.child("transfer", inputs), {dest}, 0);
assert.deepEqual(transfer.results.source, words(2,12));
transfer.results.source.fill(0);
assert.equal(await transfer.results.dest, dest);
assert.deepEqual(uploads.shift(), words(2,12));
sent.results.prefix.fill(0);
assert.equal(await sent.child("publish",{dest}).results.dest,dest);
assert.deepEqual(uploads.shift(),words(1,7));
const send = inputs => sent.child("send", inputs);
counted(inputs => assert.throws(() => send(inputs), /missing target/),
  {data:words(1,7), get dest() { throw Error("missing target"); }}, 0);
const sentTwice = counted(send, {dest, data:words(1,7)}, 2);
assert.deepEqual(sentTwice.results.running, words(2,16));
assert.equal(await sentTwice.results.dest, dest);
assert.deepEqual(uploads.shift(), words(2,14));
// The preview needs two private snapshots. The stores share one upload
// of the original field across the intervening child handlers.
{
  let parent = sent.child("shared", {data:words(3,7)});
  const preview = parent.child("preview").results;
  assert.deepEqual(preview.a, words(6,14));
  assert.deepEqual(preview.b, words(4,8));
  preview.a.fill(0);
  preview.b.fill(0);
  for (let i = 1; i < 64; i++) parent = parent.child("next");
  const a = buffer(), b = buffer();
  const stores = parent.child("next", {a,b}).results;
  const [left,right] = await Promise.all([stores.a, stores.b]);
  assert.equal(left, a);
  assert.equal(right, b);
  assert.deepEqual(uploads.splice(0), [words(3,7)]);
  await clean();
}
// Both stores depend on one rank upload per child. A bad destination
// affects just its store. Failed ranks invalidate both receipts.
{
  const pack = () => ({positions:buffer(), colors:buffer(), a:buffer(), b:buffer()});
  const targets = pack();
  const partial = sent.child("pack", {...targets, a:undefined});
  await assert.rejects(partial.results.a, /invalid field binding/);
  assert.equal(await partial.results.b, targets.b);
  failScope = Error("rank upload");
  const failed = sent.child("pack", pack());
  await Promise.all(Object.values(failed.results).map(p => assert.rejects(p, /rank upload/)));
  assert.deepEqual(uploads, [words(1,2), words(1,2)]);
  uploads.length = 0;
  await clean();
}
assert.throws(()=>push({...params(), y:words(1)}), /equal/);
const short = Object.defineProperties(words(1), {length:{value:2}, byteLength:{value:8}});
const submitted = submissions;
assert.throws(() => push({...params(), y:short}), /equal nonempty fields/);
assert.equal(submissions, submitted);
assert.equal(uploads.length, 0);
for (const target of [null, buffer(4), buffer(8, usage.COPY_SRC)]) {
  await assert.rejects(push({...params(), target}).results.target, /view\/target.*STORAGE.*8 bytes/);
}
await assert.rejects(push({...params(), x:new Uint32Array(65), y:new Uint32Array(65)}).results.target);
failUpload = true;
submissions = 0;
await assert.rejects(push(params()).results.target,/upload failed/);
assert.equal(submissions, 0, "a failed upload must not reach the destination");
failUpload = false;
await clean();
uploads.length = 0;

// Both readbacks have been submitted when their shared CPU upload fails
// validation. Delivery can reject immediately. Storage is still on loan.
for (const reverse of [false, true]) {
  failScope = Error("field validation failed");
  const read = sent.child("read", {data:buffer(), dest:buffer(4)});
  let settled = false;
  read.done.then(() => { settled = true; });
  if (reverse) assert(read.cancel("dest"));
  await turn();
  assert.equal(maps.length, 2);
  assert.equal(settled, false);
  for (const name of ["words", "sum", "dest"]) {
    const error = reverse && name === "dest" ? {name:"AbortError"} : /field validation failed/;
    await assert.rejects(read.results[name], error);
  }
  if (reverse) maps.reverse();
  maps.shift().resolve([1]);
  await turn();
  assert.equal(settled, false);
  maps.shift().resolve([2]);
  await read.done;
  assert.equal(live.size, 0);
  await clean();
}
assert.deepEqual(uploads, [words(1,6), words(1,6)]);
uploads.length = 0;

const mixed = await (await load("fields")).create(device);
const fields = () => ({base:buffer(), left:words(4,7), right:words(5,5), offsets:buffer(), target:buffer()});
// Failure of the shared upload blocks both stores, the intermediate,
// the reduction and both readbacks. The CPU snapshot remains available.
failUpload = true;
submissions = 0;
const refused = mixed(fields());
failUpload = false;
assert.equal(submissions, 0);
assert.deepEqual(refused.results.changes, words(-1,2));
for (const p of [refused.results.offsets, refused.results.target, refused.results.words,
                 refused.results.sum, refused.ready.inspect])
  await assert.rejects(p, /upload failed/);
await clean();
uploads.length = 0;
for (const flag of [usage.STORAGE, usage.COPY_SRC]) {
  assert.throws(() => mixed({...fields(), base:buffer(8,flag)}), /view\/base.*COPY_SRC \| STORAGE/);
}
assert.throws(() => mixed({...fields(), base:buffer(12)}), /equal.*view\/base.*view\/left.*view\/right/);
const args = fields();
const view = mixed(args);
assert.throws(() => view.child("inspect",{index:0}),/view\/inspect.*not ready/);
assert.deepEqual(uploads, [words(-1,2)]);
assert.equal(maps.length, 2);
copies.length = 0;
const first = view.child("probe", {index:0}), second = view.child("probe", {index:1});
assert.deepEqual(copies, [0,4].map(offset => ({src:args.base, offset, size:4, start:0, bytes:4})));
assert(first.cancel("original"));
await assert.rejects(first.results.original, {name:"AbortError"});
maps.pop().resolve([3]);
assert.equal(await second.results.original, 3);
assert.equal(await second.results.sample, 10);
maps.pop().resolve([7]);
assert.equal(await first.results.sample, 5);
const failed = view.child("probe", {index:0});
maps.pop().reject(Error("probe failed"));
await assert.rejects(failed.results.original, /probe failed/);
await assert.rejects(failed.results.sample, /probe failed/);
maps.pop().resolve([15]);
assert.equal(await view.results.sum, 15);
assert(view.cancel("words"));
maps.pop().resolve([5,10]);
assert.deepEqual(await failed.results.snapshot, words(5,10));
await view.ready.inspect;
assert.equal(view.child("inspect",{index:1}).results.sample,10);
assert.throws(() => view.child("inspect",{index:2}),
  {name:"RangeError", message:/word index 2 out of range for v5 as v\d+ in view\/inspect \(length 2\)/});
await clean();
failBind = true;
const bad = mixed(fields());
for (const map of maps.splice(0)) map.resolve([0]);
for (const p of [bad.ready.inspect, bad.results.offsets, bad.results.target, bad.results.words, bad.results.sum])
  await assert.rejects(p);
failBind = false;
await clean();
// A standalone scan needs its pipelines and storage checks, even when
// the program has no scalar dispatch, general field pass or readback.
{
  const scan = await (await load("scan")).create(device);
  const data = buffer(12, usage.STORAGE), prefix = buffer(16, usage.STORAGE);
  const start = submissions;
  for (const out of [undefined, buffer(8), buffer(12, usage.COPY_SRC)]) {
    await assert.rejects(scan({data, prefix: out}).results.prefix, /invalid field binding for view\/prefix .*12 bytes/);
  }
  await assert.rejects(scan({data:buffer(260), prefix:buffer(260)}).results.prefix, /scan exceeds device limits for view\/prefix/);
  assert.equal(submissions, start);
  const view = scan({data, prefix});
  assert.equal(submissions, start + 1);
  assert.equal(await view.results.prefix, prefix);
  await clean();

  // With two workgroups per dimension, four blocks fit exactly.
  const limits = {...device.limits, maxComputeWorkgroupsPerDimension:2,
                  maxBufferSize:2048, maxStorageBufferBindingSize:2048};
  const bounded = await (await load("scan")).create({...device, limits});
  const full = buffer(1024);
  assert.equal(await bounded({data:buffer(1024), prefix:full}).results.prefix, full);
  const before = [buffers, submissions];
  await assert.rejects(bounded({data:buffer(1028), prefix:buffer(1028)}).results.prefix,
                       /scan grid exceeds device limits for view\/prefix/);
  assert.deepEqual([buffers, submissions], before);
  await clean();
}
// The parent binds the saved right operand. Both children recompute it.
// All three prefix passes have the same root and first input.
{
  const joined = await load("joined");
  const small = {...device.limits, maxStorageBuffersPerShaderStage:3};
  await assert.rejects(joined.create({...device, limits:small}), /storage bindings for prefix4_0_2/);
  const shaders = [], groups = [];
  const open = await joined.create({
    ...device,
    createShaderModule({code}) {
      if (code.includes("@binding(3)")) shaders.push(code);
    },
    createBindGroup(group) {
      groups.push(group.entries);
      return device.createBindGroup(group);
    }
  });
  assert.equal(shaders.length, 2);
  assert.equal(shaders.filter(code => code.includes("let w2 = in2[i]")).length, 1);
  assert.equal(shaders.filter(code => code.includes("let w1 = in1[i]")).length, 1);
  const x = buffer(12), y = buffer(12), out = buffer(20);
  const view = open({x,y,out});
  for (const name of ["again","other"]) {
    await assert.rejects(view.child(name,{}).results.out, new RegExp("invalid field binding for view/"+name+"/out "));
  }
  const children = ["again","other"].map(name => view.child(name,{out:buffer(20)}));
  assert.equal(groups.length, 4);
  const saved = groups[0][1].resource.buffer;
  for (const [i, entries] of groups.slice(1).entries()) {
    assert.deepEqual(entries.map(e => e.binding), [0,1,2,3]);
    assert.equal(entries[0].resource.buffer, x);
    assert.equal(entries[1].resource.buffer, i ? y : saved);
    assert.equal(entries[2].resource.size, 12);
    assert.equal(entries[3].resource.size, 4);
  }
  maps.shift().resolve([1,2,3]);
  await view.results.right;
  for (const [i, v] of [view,...children].entries()) {
    assert.equal(await v.results.out, groups[i+1][2].resource.buffer);
  }
  await clean();
}
// Selecting two indices uses one scan and one eight-byte map. The same
// field can also supply a full snapshot without surrendering the point copy.
{
  const select = await (await load("select")).create(device);
  const data = buffer(12, usage.STORAGE);
  const params = {data,i:1,j:2};
  const start = submissions;
  assert.throws(() => select({...params,i:3}), /out of range/);
  assert.equal(submissions, start);
  copies.length = 0;
  const v = select(params);
  assert.equal(submissions, start+2);
  assert.equal(maps.length,1);
  assert.deepEqual(copies.map(c=>[c.offset,c.start,c.bytes,c.size]),[[4,0,4,8],[8,4,4,8]]);
  assert.equal(copies[0].src,copies[1].src);
  assert(!live.has(copies[0].src));
  assert(v.cancel("first"));
  maps.shift().resolve([7,11]);
  await assert.rejects(v.results.first,{name:"AbortError"});
  assert.equal(await v.results.shifted,8);
  assert.equal(await v.results.last,11);
  await v.ready.confirm;
  // Index 2 fits the parent's scan but is past the end of this child's scan.
  assert.throws(() => v.child("confirm",{k:2,next:buffer(8, usage.STORAGE)}),
    {name:"RangeError", message:/out of range for Scan .* in view\/confirm \(length 2\)/});
  assert.equal(submissions, start+2);
  const child = v.child("confirm",{k:2,next:data});
  v.close();
  assert.equal(child.results.id,7);
  assert.equal(maps.length,2);
  assert.equal(copies[2].src,copies[3].src);
  assert.notEqual(copies[0].src,copies[2].src);
  maps.pop().resolve([11]);
  assert.equal(await child.results.sibling,11);
  maps.pop().resolve([3,7,11]);
  assert.deepEqual(await child.results.all,words(3,7,11));
  await clean();
  for(const refused of [true,false]) {
    failBind=refused;
    if(!refused) failScope=Error("scan validation");
    const failed=select(params);
    assert.equal(maps.length,refused?0:1);
    if(!refused) maps.pop().resolve([7,11]);
    for(const answer of [...Object.values(failed.results),failed.ready.confirm])
      await assert.rejects(answer,refused?/bind failed/:/scan validation/);
    assert.throws(()=>failed.child("confirm",{k:0}),/not ready/);
    await clean();
  }
}
{
  const open = await (await load("parameters")).create(device);
  const x = words(1, 3, 7);
  const views = [];
  for (const [delta, sign] of [[2,0],[2,-0],[2,-0],[8,-0],[8,0],[0xffffffff,0]]) {
    const v = open({x, delta, sign});
    const bit = Object.is(sign, -0) ? 0x80000000 : 0;
    const values = x.map(w => (w + delta) ^ bit);
    assert.equal(v.results.last, (7 + delta) >>> 0);
    assert.equal(v.results.sum, values.reduce((a,b) => a+b) >>> 0);
    views.push([v,values]);
  }
  for (const [v,values] of views.reverse()) {
    for (let index = 0; index < x.length; index++)
      assert.equal(v.child("probe",{index}).results.word, values[index]);
  }
  const v = views[0][0];
  const input = {data:buffer(12), flip:true, start:buffer(4), prefix:buffer(12),
    packed:buffer(12), total:buffer(4), scalar:buffer(4)};
  uploads.length = 0;
  const draw = v.child("draw",input);
  for (const [key, receipt] of Object.entries(draw.results)) assert.equal(await receipt,input[key]);
  assert.deepEqual(uploads, [words(0xffffffff,1)]);
  await clean();
  failUpload = true;
  const before = submissions;
  const failed = v.child("draw",input);
  failUpload = false;
  for (const receipt of Object.values(failed.results)) await assert.rejects(receipt,/upload failed/);
  // The independent rank pass can still run.
  assert.equal(submissions, before + 1);
  await clean();

  // The first upload can fail even when the scalar pass uploads its own
  // operand. Check both synchronous refusal and validation after issue.
  const disjoint = {data:buffer(12), adjust:buffer(12), start:buffer(4), result:buffer(4)};
  for (const name of ["direct", "staged"]) {
    uploads.length = 0;
    const start = submissions;
    const validation = Promise.withResolvers();
    failScope = validation.promise;
    const event = v.child(name, disjoint);
    const bad = assert.rejects(event.results.adjust, /field validation/);
    if (name === "staged") maps.shift().resolve([23]);
    assert.equal(await Promise.race([event.results.result, turn()]), disjoint.result);
    if (name === "direct") {
      assert.deepEqual(uploads, [words(0xffffffff), words(0)]);
    } else {
      assert.deepEqual(writes.splice(0), [[0,46]]);
      let done = false;
      event.done.then(() => { done = true; });
      await turn();
      assert(!done);
    }
    assert.equal(submissions-start, name === "direct" ? 2 : 3);
    validation.resolve(Error("field validation"));
    await Promise.all([bad, event.done]);
    await clean();
  }
  failUpload = true;
  const staged = v.child("staged", disjoint);
  failUpload = false;
  const refused = assert.rejects(staged.results.adjust, /upload failed/);
  maps.shift().resolve([7]);
  assert.equal(await staged.results.result, disjoint.result);
  assert.deepEqual(writes.splice(0), [[0,14]]);
  await Promise.all([refused, staged.done]);
  await clean();

  // A genuine scalar reader keeps the shared parameter at word zero.
  uploads.length = 0;
  const shared = v.child("shared", disjoint);
  maps.shift().resolve([23]);
  assert.equal(await shared.results.result, disjoint.result);
  assert.equal(await shared.results.adjust, disjoint.adjust);
  await shared.done;
  assert.equal(uploads.length, 1);
  assert.equal(uploads[0][0], 0xffffffff);
  assert.deepEqual(writes.splice(0), [[4,46]]);
  await clean();

  // Refusal of the field upload cannot suppress independent scalar
  // submissions, including passes that need private readback storage.
  const separate = {data:buffer(12), adjust:buffer(12)};
  for (let i=0; i<8; i++) {
    separate["x"+i] = buffer(4);
    separate["out"+i] = buffer(4);
  }
  for (const name of ["batch", "read"]) {
    const start = submissions;
    failUpload = true;
    const event = v.child(name, separate);
    failUpload = false;
    const {adjust, ...others} = event.results;
    const rejected = assert.rejects(adjust, /upload failed/);
    const ready = Promise.all(Object.values(others));
    assert.equal(submissions - start, 2);
    if (name === "read") {
      maps.shift().resolve([1,2,3,4,5,6,7]);
      maps.shift().resolve([8]);
    }
    const results = await ready;
    for (let i=0; i<8; i++)
      assert.equal(results[i], name === "batch" ? separate["out"+i] : i+1);
    await Promise.all([rejected, event.done]);
    await clean();
  }
}
const lost = raw({data:buffer()});
loss.resolve({message:"lost field"});
await assert.rejects(lost.child("observe").results.raw,/lost field/);
maps.shift().resolve([0,0]);
await clean();
console.log("field snapshots, upload sharing, late observation, validation, loss and cleanup passed");
