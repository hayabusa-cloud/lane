// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

import assert from "node:assert/strict";
import {pathToFileURL} from "node:url";

const {create} = await import(pathToFileURL(process.argv[2]));
const open = await create();
const imul = Math.imul;

function merge(a, b) { return imul(a,b) + a - b; }
function diff(a, b) { return a - b; }

// Rebuild every pair independently. Compare complete rows to predict
// precisely which calls an incremental evaluation must make.
function reference(words, old = [], combine = merge) {
  const rows = [[...words]], calls = [];
  for (let k = 0; rows[k].length > 1; k++) {
    const src = rows[k], dst = [];
    for (let i = 0; i < src.length; i += 2) {
      const a = src[i], b = src[i+1];
      if (b === undefined) {
        dst.push(a);
        continue;
      }
      if (old[k]?.[i] !== a || old[k]?.[i+1] !== b) calls.push([a,b]);
      dst.push(combine(a,b) >>> 0);
    }
    rows.push(dst);
  }
  return {root:rows.at(-1)[0], rows, calls};
}

function trace(run, want) {
  const calls = [];
  try {
    Math.imul = (a,b) => { calls.push([a,b]); return imul(a,b); };
    const result = run();
    assert.deepEqual(calls, want);
    return result;
  } finally {
    Math.imul = imul;
  }
}

for (const n of [1,2,3,5,9,16,63,64,65,129,4097,65539,3]) {
  const x = Uint32Array.from({length:n}, (_,i) => i * 37 + 1);
  let old;
  for (const edits of [[],[],[n-1],[0,1],[0,n-1,3],[1,2,4,5,6],[62,63,64,126,128,4095],[]]) {
    for (const i of edits) if (i < n) x[i] ^= 0x80000007;
    const want = reference(x, old);
    const frame = trace(() => open({x}), want.calls);
    assert.equal(frame.results.root, want.root);
    assert.equal(await frame.results.preview, want.root);
    assert.equal(frame.child("saved").results.value, want.root);
    // A different reducer over an existing snapshot can compare whole pairs.
    const {points, delta} = frame.child("copy").results;
    assert.equal(delta, reference(points, [], diff).root);
    frame.close();
    old = want.rows;
  }
}

// A 2^k+1 field promotes the last word unchanged up to the root.
// Count cache traffic separately from the mandatory scan of the leaves.
// Only arrays allocated on the initial open are instrumented.
{
  const run = await create();
  const ArrayType = Uint32Array;
  const x = new ArrayType(4097).fill(65536);
  const root = reference(x).root;
  const levels = Math.ceil(Math.log2(x.length));
  let reads = 0, writes = 0;
  const count = {
    get(a, key) {
      if (key !== "length") reads++;
      return a[key];
    },
    set(a, key, value) {
      writes++;
      a[key] = value;
      return true;
    }
  };
  try {
    globalThis.Uint32Array = class extends ArrayType {
      constructor(...args) { super(...args); return new Proxy(this, count); }
    };
    const initial = run({x});
    assert.equal(initial.results.root, root);
    initial.close();
  } finally {
    globalThis.Uint32Array = ArrayType;
  }
  // At most one write per snapshot word, leaf and parent on reset.
  assert(writes <= 3*x.length + levels, "marked an entire fresh tree");
  reads = 0;
  x[x.length-1] = 1;
  const frame = run({x});
  assert.equal(frame.results.root, 0xffffffff);
  // Per level, one mark, one mask, two children and the old parent suffice.
  assert(reads <= x.length + 5*levels, "scanned groups outside the edited range");
  frame.close();
}

// The first pair changes but its result remains one. No ancestor runs.
const x = Uint32Array.of(4,0xffffffff,9,2,5);
const first = open({x});
const y = x.slice();
y[0] = 99;
const second = trace(() => open({x:y}), [[99,0xffffffff]]);
assert.equal(first.results.root, second.results.root);
assert.ok(first.cancel("preview"));
await assert.rejects(first.results.preview);
const other = await create();
trace(() => other({x:y}), reference(y).calls).close();
assert.throws(() => open({x:new Uint32Array()}), RangeError);
trace(() => open({x:y.slice()}), []).close();

// Capture a result from the previous occurrence after replacing the cache.
open({x:Uint32Array.of(9)}).close();
assert.equal(first.child("saved").results.value, reference(x).root);
const points = x.map((v,i) => v + i*7);
const copy = first.child("copy").results;
copy.points.fill(0);
const again = first.child("copy").results;
assert.deepEqual(again.points, points);
assert.equal(again.tail, points.at(-1));
assert.equal(again.total, reference(points).root);

// Private pointwise keys include both inputs. A failed domain check
// cannot publish new keys, and fresh array identity alone changes none.
const z = Uint32Array.of(2,4,6,8,10);
const change = (view,y) => view.child("change",{y}).results.total;
const words = points.map((v,i) => v-z[i]);
const prior = reference(words);
assert.equal(change(first,z), prior.root);
assert.throws(() => change(first,z.subarray(1)), RangeError);
assert.equal(trace(() => change(first,z.slice()), []), prior.root);
z[4]++;
words[4]--;
const want = reference(words, prior.rows);
assert.equal(trace(() => change(first,z), [[4,7], ...want.calls]), want.root);
words[0] += y[0]-x[0];
const last = reference(words, want.rows);
assert.equal(trace(() => change(second,z), [[0,7], ...last.calls]), last.root);
first.close();
second.close();

// Interrupt a row after its first write. A retry must start with a
// complete tree even if all the input words now equal the saved leaves.
const retry = Uint32Array.of(1,2,3,4,5);
open({x:retry}).close();
retry.fill(123);
try {
  let calls = 0;
  Math.imul = (a,b) => {
    if (++calls === 2) throw Error("interrupted merge");
    return imul(a,b);
  };
  assert.throws(() => open({x:retry}), /interrupted merge/);
} finally {
  Math.imul = imul;
}
const rebuilt = reference(retry);
assert.equal(trace(() => open({x:retry}), rebuilt.calls).results.root, rebuilt.root);
