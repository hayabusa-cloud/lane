// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Compare two successful deliveries from a single submission. Keep pipeline
// creation and the two immutable input pairs outside the timed rounds.
export async function measure(device, open, reference, peaks) {
  function compiled(peak) {
    const view = open(peak), press = view.child("press");
    const answers = Promise.all([view.results.alert, press.results.inspect]);
    press.close();
    view.close();
    return answers;
  }

  function direct(peak) {
    // The reference submits and starts the map before its first await.
    device.pushErrorScope("internal");
    device.pushErrorScope("out-of-memory");
    device.pushErrorScope("validation");
    const ready = Promise.all([reference(peak), device.popErrorScope(),
      device.popErrorScope(), device.popErrorScope()]).then(([flag, validation, memory, internal]) => {
      const error = validation || memory || internal;
      if (error) throw error;
      return flag;
    });
    return Promise.all([ready.then(flag => flag), ready.then(flag => flag)]);
  }

  const rows = ["round,path,views,submit_us_per_view,total_us_per_view"];
  async function sample(round, start) {
    let views = 0, submit = 0;
    const begin = performance.now();
    do {
      for (const [i, peak] of peaks.entries()) {
        const t = performance.now();
        const pending = start(peak);
        submit += performance.now() - t;
        const [alert, inspect] = await pending;
        if (alert !== (i === 1) || inspect !== alert) throw Error(start.name+" returned the wrong view");
        views++;
      }
    } while (performance.now() - begin < 250);
    const elapsed = performance.now() - begin;
    if (round) rows.push([round, start.name, views,
      (1000*submit/views).toFixed(3), (1000*elapsed/views).toFixed(3)].join(","));
  }

  try {
    for (let round = 0; round <= 10; round++) {
      for (const start of round%2 ? [compiled, direct] : [direct, compiled]) await sample(round, start);
    }
    return rows;
  } finally {
    for (const {left, right} of peaks) { left.destroy(); right.destroy(); }
  }
}
