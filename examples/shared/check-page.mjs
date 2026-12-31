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
    async function loseDevice() {
      const context = get("canvas").getContext("webgpu");
      const {device} = context.getConfiguration();
      const releases = countReleases(device);
      const before = get("output").value;
      // Losing the device must reject the wait even as its condition becomes true.
      const failure = until(() => !page.body.classList.contains("ready")).catch(error => error.message);
      releaseDevice(device);
      // A pending map can reject before device.lost settles.
      const message = await failure;
      await device.lost;
      if (releases() !== 1) throw Error("Expected one device release during loss");
      if (!message || message === before || get("output").value !== message ||
          page.body.matches(".ready, .plan-only") || !get("pre").textContent) {
        throw Error("Expected a stable error and plan after device loss");
      }
    }
    await run(get, until, loseDevice);
  } finally {
    frame.remove();
  }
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
