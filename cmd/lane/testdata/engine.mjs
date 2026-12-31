// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

import assert from "node:assert/strict";
import {pathToFileURL} from "node:url";
import {join} from "node:path";
const moduleURL = name => pathToFileURL(join(process.argv[2],name+".mjs"));
const {create,timeline} = await import(moduleURL("revisions"));
const open = await create();
const input = new Uint32Array([0xffffffff,1,8,5,3]);
const seed = {input, ["__proto__"]:1, origin:1, paused:false};
let captures = 0;
const initial = timeline(open,{...seed,["__proto__"]:-0,origin:0.1,get input(){captures++;return input;}});
assert.equal(captures,1);
assert.equal(initial.snapshot().origin,Math.fround(0.1));
assert.equal(initial.snapshot()["__proto__"],0);
assert.equal(timeline(open,{...seed,origin:-0}).snapshot().origin,-0);
for(const bad of [{origin:1e100},{origin:NaN},{paused:0},{["__proto__"]:-1},{input:[]}])
  assert.throws(()=>timeline(open,{...seed,...bad}),TypeError);
assert.throws(()=>timeline(open,{...seed,["__proto__"]:0n}),
  {name:"TypeError",message:/view\/__proto__.*uint32/});
const values = {idx:new Uint32Array([1,0,9,3,3]), scale:0.5};
// A tracing wrapper can edit a ready result before advance even suspends.
{
  const trace = await create();
  let abandoned;
  const world = timeline((frame, inputs) => {
    if (!abandoned) {
      abandoned = frame;
      throw Error("trace failed");
    }
    const view = trace(frame, inputs);
    view.results.next.fill(99);
    return view;
  }, seed);
  await assert.rejects(world.advance(0, values), /trace failed/);
  const step = world.advance(0, values);
  assert.deepEqual(world.snapshot().input, input);
  const first = await step;
  assert.equal(first.view.results.next[0], 99);
  assert.deepEqual(world.snapshot().input, Uint32Array.of(0,2,9,6,4));
  first.release();
  const pending = world.advance(1, values);
  // Reopening the abandoned frame cannot stage an old result for this step.
  trace(abandoned, values).close();
  const second = await pending;
  assert.deepEqual(world.snapshot().input, Uint32Array.of(1,3,10,7,5));
  second.release();
}
// A nested advance must claim its own frame. Losing the original frame
// in a wrapper must leave every binding unchanged and allow a retry.
{
  const trace = await create();
  const other = timeline(trace, {...seed, input:Uint32Array.of(7,7,7,7,7)});
  let nested, replace = true;
  const world = timeline((frame, inputs) => {
    nested = other.advance(other.revision, inputs);
    return trace(replace ? {...frame} : frame, inputs);
  }, seed);
  await assert.rejects(world.advance(0, values), /forward.*frame/);
  (await nested).release();
  assert.equal(world.revision, 0);
  assert.deepEqual(world.snapshot(), seed);
  replace = false;
  (await world.advance(0, values)).release();
  (await nested).release();
  assert.deepEqual(world.snapshot().input, Uint32Array.of(0,2,9,6,4));
  assert.deepEqual(other.snapshot().input, Uint32Array.of(9,9,9,9,9));
}
// A trace that loses the return value must also close the ready view.
{
  let discarded;
  const world = timeline((frame, inputs) => { discarded = open(frame, inputs); }, seed);
  const failed = assert.rejects(world.advance(0, values), /return.*view/);
  assert.throws(() => discarded.child("sample", {index:0}), /no child admission/);
  await failed;
  assert.deepEqual(world.snapshot(), seed);
}
// Count the two integer products in the memoized diamond. A key change
// can leave the immediate operands unchanged. The inner hit still counts.
{
  const other = await create();
  const imul = Math.imul;
  let calls = 0, reads = 0;
  try {
    Math.imul = (x,y) => { calls++; return imul(x,y); };
    function check(view, origin, expected, work) {
      const before = reads;
      calls = 0;
      const frame = view({...seed, get origin() { reads++; return origin; }}, values);
      assert.equal(reads, before+1);
      assert.equal(frame.results.tag, expected);
      assert.equal(calls, work);
      return frame;
    }
    const first = check(open, 0, 0, 2);
    check(open, 0, 0, 0);
    check(open, -0, 0x80000000, 2);
    check(other, -0, 0x80000000, 2);
    check(open, 1, 0xbd000000, 2);
    check(open, 1.125, 0xbd000000, 1);
    check(open, 1.125, 0xbd000000, 0);
    assert.equal(first.results.tag, 0);
  } finally {
    Math.imul = imul;
  }
}
class Inputs {
  #scale = 0.5;
  reads = 0;
  get scale() { this.reads++; return this.#scale; }
  get idx() { return values.idx; }
  get input() { throw Error("carried input read from arguments"); }
}
const state = timeline(open, seed);
input.fill(0);
await assert.rejects(state.advance(0,{...values,scale:1e200}),TypeError);
await assert.rejects(state.advance(0,{...values,idx:new Uint32Array(3)}),RangeError);
assert.equal(state.revision,0);
for(const [i,{source,results:want}] of JSON.parse(process.argv[3]).entries()){
  const inputs = i === 2 ? {...values,scale:-0.5} : new Inputs();
  assert.equal(await state.whenReady(), i);
  const attempt = state.advance(i,inputs);
  assert.equal(state.revision,i);
  const saved = state.retain(i);
  assert.equal(saved.revision,i);
  assert(Object.isFrozen(saved) && Object.isFrozen(saved.bindings));
  const ready = state.whenReady();
  assert.equal(ready,state.whenReady());
  const overlap = assert.rejects(state.advance(i,inputs),/busy/);
  const frame = await attempt;
  assert.equal(await ready,i+1);
  assert.throws(()=>state.retain(i),/stale/);
  for (const [name,value] of Object.entries(source)) {
    const current = saved.bindings[name];
    assert.deepEqual(Array.isArray(value) ? [...current] : current,value,name);
  }
  saved.bindings.input.fill(99);
  saved.release();
  saved.release();
  await overlap;
  if (inputs instanceof Inputs) assert.equal(inputs.reads,1);
  const got = frame.view.results;
  for(const [name,value] of Object.entries(want))
    assert.deepEqual(Array.isArray(value) ? [...got[name]] : got[name],value,name);
  got.a.fill(0);
  got.next.fill(0);
  state.snapshot().input.fill(0);
  assert.equal(frame.view.child("sample",{index:4}).results.sum,want.a[4]);
  frame.release();
  assert.throws(()=>frame.view.child("sample",{index:4}),RangeError);
}
let reads=0;
await assert.rejects(state.advance(1,{get scale(){reads++;}}),RangeError);
assert.equal(reads,0);
const {timeline:gpu} = await import(moduleURL("simulation"));
globalThis.GPUBufferUsage = {STORAGE:128,COPY_SRC:4};
const slot = () => ({usage:128,mapState:"unmapped",size:4});
const {timeline:graphics} = await import(moduleURL("graphics"));
const readable = () => ({...slot(),usage:128|4});
const first = readable(), second = readable(), third = readable();
// A later point reader needs COPY_SRC even on a slot first used for a write.
const initialImage = {index:0,last:7,words:[readable(),readable()],palette:[slot(),slot()]};
assert.throws(()=>graphics(open,{...initialImage,words:[readable(),slot()]}),/usage/);
assert.throws(()=>gpu(open,{positions:[first,slot()],tick:0}),/usage/);
let receipt = Promise.withResolvers(), sample = Promise.withResolvers();
const image = graphics(({next,paint}, inputs)=>{
  assert.equal(next,initialImage.words[1]);
  assert.equal(paint,initialImage.palette[1]);
  return {results:{next:receipt.promise,selected:inputs.i,sample:sample.promise,paint:Promise.resolve(paint)},close(){}};
},initialImage);
const rejected = assert.rejects(image.advance(0,{i:1}), /sample failed/);
// A failed result can leave a second GPU job in flight. Keep the old
// tuple available, but wait for cleanup before signaling capacity.
const old = image.retain(0);
const cleanup = image.whenReady();
let observed = false;
cleanup.then(()=>{observed=true;});
sample.reject(Error("sample failed"));
await new Promise(resolve=>setImmediate(resolve));
assert.equal(observed,false);
await assert.rejects(image.advance(0,{i:2}), /busy/);
receipt.resolve(initialImage.words[1]);
await rejected;
assert.equal(await cleanup,0);
assert.deepEqual(image.snapshot(),{index:0,last:7,words:initialImage.words[0],palette:initialImage.palette[0]});
receipt = Promise.withResolvers();
sample = Promise.withResolvers();
const retry = image.advance(0,{i:2});
const duplicate = image.retain(0);
receipt.resolve(initialImage.words[1]);
sample.resolve(42);
(await retry).release();
assert.deepEqual(image.snapshot(),{index:2,last:42,words:initialImage.words[1],palette:initialImage.palette[1]});
assert.deepEqual(old.bindings,{index:0,last:7,words:initialImage.words[0],palette:initialImage.palette[0]});
const freed = image.whenReady();
duplicate.release();
duplicate.release();
assert.equal(image.whenReady(),freed);
await assert.rejects(image.advance(1),/free/);
old.release();
assert.equal(await freed,1);
const seedGPU = {positions:[first,second,third],tick:7};
for (const other of [first, {...second,usage:4}, {...second,mapState:"mapped"}, {...second,size:8}, null])
  assert.throws(()=>gpu(open,{positions:[first,other],tick:0}),/distinct/);
const error = new Error("receipt failed");
let failed = true,closed = 0;
const version = gpu(({positions,moved,tick})=>({
  results:{time:tick+1,moved:failed ? Promise.reject(error):Promise.resolve(moved)},
  close(){closed++}
}),seedGPU);
await assert.rejects(version.advance(0),e=>e===error);
assert.equal(closed,1);
assert.deepEqual(version.snapshot(),{positions:first,tick:7});
failed=false;
const a=await version.advance(0);
const b=await version.advance(1);
assert.equal(version.snapshot().positions,third);
b.release();
await assert.rejects(version.advance(2),/free/);
const capacity=version.whenReady();
a.release();
const winner=version.advance(2);
const expected=await capacity;
assert.equal(expected,2);
(await winner).release();
await assert.rejects(version.advance(expected),/stale/);
assert.equal(version.snapshot().positions,first);

// Slot zero becomes available while a write to slot two is pending.
// The next search must observe that release on both commit and rollback.
for (const rollback of [false, true]) {
  const gate = Promise.withResolvers();
  const targets = [];
  const world = gpu(({moved, tick}) => {
    targets.push(moved);
    const receipt = targets.length === 2 ? gate.promise : Promise.resolve(moved);
    return {results:{time:tick+1, moved:receipt}, close(){}};
  }, seedGPU);
  const display = world.retain(0);
  (await world.advance(0)).release();
  const step = world.advance(1);
  const ready = world.whenReady();
  display.release();
  assert.equal(world.whenReady(), ready);
  if (rollback) {
    gate.reject(error);
    await assert.rejects(step, e => e === error);
  } else {
    gate.resolve(third);
    (await step).release();
  }
  const revision = await ready;
  assert.equal(revision, rollback ? 1 : 2);
  (await world.advance(revision)).release();
  assert.equal(targets.length, 3);
  assert.equal(targets[0], second);
  assert.equal(targets[1], third);
  assert.equal(targets[2], first);
}

// Enumerate holds on four successive revisions. The oracle counts the
// distinct logical revisions, independently of physical buffer rotation.
for (let slots=2; slots<=6; slots++) {
  for (let mask=0; mask<256; mask++) {
    const bank = alloc => Array.from({length:slots}, (_,i)=>({...alloc(),i,stamp:0}));
    const words=bank(readable), palette=bank(slot), held=[];
    let opens=0;
    const world=graphics(({index,next,paint,words:x,palette:y})=>{
      opens++;
      assert.equal(x.i,y.i);
      assert.equal(next.i,paint.i);
      assert.notEqual(x.i,next.i);
      assert.equal(x.stamp,index);
      assert.equal(y.stamp,index);
      next.stamp=paint.stamp=index+1;
      return {results:{next:Promise.resolve(next),selected:index+1,
        sample:Promise.resolve(index),paint:Promise.resolve(paint)},close(){}};
    },{index:0,last:0,words,palette});
    for (let i=0; i<=4; i++) {
      const live = new Set([i]);
      const before = world.snapshot();
      const occupied = new Set([before.words]);
      for (const {versions} of held) {
        for (const {words,palette,index} of versions) {
          live.add(index);
          occupied.add(words);
          assert.equal(words.stamp,index);
          assert.equal(palette.stamp,index);
        }
      }
      const ready=world.whenReady();
      if (live.size===slots) {
        await assert.rejects(world.advance(i),/free/);
        assert.equal(opens,i);
        assert.equal(ready,world.whenReady());
        for (const h of held) h.release();
        assert.equal(await ready,i);
        break;
      }
      assert.equal(await ready,i);
      if (i===4) break;
      const keep=mask >> (2*i);
      if (keep & 1) {
        const a=world.retain(i), b=world.retain(i);
        a.release();
        a.release();
        held.push({versions:[b.bindings],release:b.release});
      }
      const frame=await world.advance(i);
      const after=world.snapshot();
      assert.equal(after.words, words.find(b => !occupied.has(b)));
      if (keep & 2) held.push({versions:[before,after],release:frame.release});
      else frame.release();
    }
    for (const h of held) h.release();
  }
}
