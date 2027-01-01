// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

import { releaseDevice } from "./preview.mjs";

export async function requestAdapter() {
  if (!navigator.gpu) throw Error("WebGPU is unavailable.");
  const adapter = await navigator.gpu.requestAdapter();
  if (!adapter) throw Error("No compatible WebGPU adapter was found.");
  return adapter;
}

// A final GPU error can arrive after the last assertion. Collect it before
// releasing the device, including work issued outside compiled modules.
export async function checkDevice(adapter, run) {
  const device = await adapter.requestDevice();
  let result, errors;
  try {
    device.pushErrorScope("internal");
    device.pushErrorScope("out-of-memory");
    device.pushErrorScope("validation");
    try {
      result = await run(device);
    } finally {
      errors = await Promise.all([device.popErrorScope(), device.popErrorScope(), device.popErrorScope()]);
    }
  } finally {
    device.destroy();
  }
  for (const error of errors) if (error) throw error;
  const info = await device.lost;
  if (info.reason !== "destroyed") throw Error(info.message || "Unexpected device loss");
  return result;
}

async function expectCancellation(pending, signal) {
  try {
    await pending;
  } catch (error) {
    if (signal.aborted && error === signal.reason) return;
    throw error;
  }
  throw Error("Renderer finished after cancellation");
}

// Cancel before setup, during its first wait and as the last pipeline
// completes. The caller reuses this device for the normal draw.
export async function checkCanceledSetup(device, setup) {
  const aborted = AbortSignal.abort();
  device.createShaderModule = () => { throw Error("Started a shader after cancellation"); };
  try {
    await expectCancellation(setup(aborted), aborted);
  } finally {
    delete device.createShaderModule;
  }

  const first = new AbortController();
  const pending = setup(first.signal);
  first.abort();
  const render = device.createRenderPipelineAsync.bind(device);
  device.createRenderPipelineAsync = () => { throw Error("Started a render pipeline after cancellation"); };
  try {
    await expectCancellation(pending, first.signal);

    const last = new AbortController();
    device.createRenderPipelineAsync = async descriptor => {
      const pipeline = await render(descriptor);
      last.abort();
      return pipeline;
    };
    await expectCancellation(setup(last.signal), last.signal);
  } finally {
    delete device.createRenderPipelineAsync;
  }
}

// Run the page's own startup in a fresh realm. Interrupt a successful wait
// before the renderer resumes, then wait for the entry module to finish.
export async function checkStartupExit(wait, next, occurrence = 1) {
  const html = await (await fetch("./")).text();
  const frame = document.createElement("iframe");
  frame.hidden = true;
  document.body.append(frame);
  try {
    const page = frame.contentDocument, win = frame.contentWindow;
    const gpu = win.GPUDevice.prototype;
    const owner = wait in gpu ? gpu : win.GPUShaderModule.prototype;
    const run = owner[wait], destroy = gpu.destroy;
    let interrupted = false, releases = 0, lost, late = false;
    gpu.destroy = function() {
      releases++;
      lost = this.lost;
      destroy.call(this);
    };
    owner[wait] = function(...args) {
      const pending = run.apply(this, args);
      if (--occurrence === 0) pending.then(() => {
        interrupted = true;
        gpu[next] = () => { late = true; throw Error(next); };
        win.dispatchEvent(new PageTransitionEvent("pagehide"));
      }, () => {});
      return pending;
    };

    // Scripts inserted by innerHTML are inert. Start the module once and
    // observe completion even when its top-level await outlives page load.
    page.documentElement.innerHTML = html;
    const entry = page.querySelector('script[type="module"]');
    const script = page.createElement("script");
    script.type = "module";
    const start = entry.src ? `await import(${JSON.stringify(entry.src)});` : entry.textContent;
    await new Promise((resolve, reject) => {
      win.finished = resolve;
      win.onerror = message => reject(Error(message));
      script.onerror = () => reject(Error("Could not load the example"));
      script.textContent = start + "\nwindow.finished();";
      entry.replaceWith(script);
    });
    if (!interrupted || releases !== 1) throw Error("Expected one release during " + wait);
    if (late) throw Error("Called " + next + " after page exit");
    if ((await lost).reason !== "destroyed") throw Error("Unexpected device loss during " + wait);
  } finally {
    frame.remove();
  }
}

// Count every call and always forward it to the real device.
export function countReleases(device) {
  const destroy = device.destroy.bind(device);
  let count = 0;
  device.destroy = () => { count++; destroy(); };
  return () => count;
}

// Exercise the real controls without exposing test hooks in the examples.
export async function checkPage(run) {
  const frame = document.createElement("iframe");
  let releases;
  // A display:none frame cannot exercise keyboard focus.
  frame.style.cssText = "position:fixed;inset:0;opacity:0;pointer-events:none";
  frame.tabIndex = -1;
  frame.src = "./";
  try {
    await new Promise(resolve => {
      frame.onload = resolve;
      document.body.append(frame);
    });
    const page = frame.contentDocument;
    const get = selector => page.querySelector(selector);
    // The module can still be waiting for a device when the document loads.
    async function until(test) {
      function check() {
        if (page.body.matches(".plan-only, .stopped")) throw Error(get("output").value);
        return test();
      }
      if (check()) return;
      return new Promise((resolve, reject) => {
        const observer = new MutationObserver(() => {
          try {
            if (!check()) return;
            resolve();
          } catch (error) {
            reject(error);
          }
          observer.disconnect();
          clearTimeout(timer);
        });
        const timer = setTimeout(() => {
          observer.disconnect();
          reject(new Error("Timed out at " + get("output")?.value));
        }, 10000);
        observer.observe(page.body, {childList: true, characterData: true, attributes: true, subtree: true});
      });
    }
    async function loseDevice(read) {
      const before = get("output").value;
      if (!page.body.classList.contains("ready")) throw Error(before);
      const context = get("canvas").getContext("webgpu");
      const {device} = context.getConfiguration();
      if (read && read.buffer.mapState !== "pending") throw Error("Expected a pending read before device loss");
      releases = countReleases(device);
      // Losing the device must reject the wait even as its condition becomes true.
      const failure = until(() => !page.body.classList.contains("ready")).catch(error => error.message);
      releaseDevice(device);
      const [message, info, canceled] = await Promise.all([failure, device.lost, read?.promise.catch(error => error)]);
      if (info.reason !== "destroyed") throw Error(info.message || "Unexpected device loss");
      if (releases() !== 1) throw Error("Expected one device release during loss");
      // Only this read's cancellation may reach the page before device.lost.
      if (read && canceled?.name !== "AbortError") {
        throw canceled ?? Error("Expected the pending read to abort");
      }
      if (!message || message === before || get("output").value !== message ||
          !page.body.matches(".stopped:not(.ready, .plan-only)") || !get("pre").textContent) {
        throw Error("Expected a stable error and plan after device loss");
      }
      if (message !== "Device lost. Reload the page." && message !== canceled?.message) throw Error(message);
    }
    await run(get, until, loseDevice);
  } finally {
    frame.remove();
  }
  // A pagehide handler can release an already lost device during removal.
  if (releases && releases() !== 1) throw Error("Expected one device release through page exit");
}

// Interrupt a redraw after startup, while the page still owns its device.
export function checkRedrawFailure(selector) {
  return checkPage(async (get, until) => {
    const button = get(selector);
    await until(() => !button.disabled);
    const {device} = get("canvas").getContext("webgpu").getConfiguration();
    const message = "Interrupted redraw";
    device.createCommandEncoder = () => { throw Error(message); };
    try {
      button.click();
    } finally {
      delete device.createCommandEncoder;
    }
    if (get("output").value !== message || get("button:enabled")) throw Error("Redraw failure escaped");
    await device.lost;
    if (get("output").value !== message || !get("pre").textContent) throw Error("Lost error or plan");
  });
}
