// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Each page owns one device. Stop input and keep the first failure visible
// even if several pending results reject together.
const session = new AbortController();
export const signal = session.signal;

// The preview and its parent check load separate copies of this module.
// Share the release decision on the device before a pending read can reject.
const released = Symbol.for("lane.preview.released");
export function releaseDevice(device) {
  if (device[released]) return;
  device[released] = true;
  device.destroy();
}

export async function connect() {
  // A cached page can resume. A departing page can still be awaiting a device.
  window.addEventListener("pagehide", event => {
    if (!event.persisted) session.abort();
  }, {signal});
  const adapter = await navigator.gpu?.requestAdapter();
  signal.throwIfAborted();
  if (!adapter) throw Error("WebGPU is unavailable.");
  const device = await adapter.requestDevice();
  if (signal.aborted) {
    releaseDevice(device);
    throw signal.reason;
  }
  signal.addEventListener("abort", () => releaseDevice(device), {once:true});
  device.addEventListener("uncapturederror", event => stop(event.error), {signal});
  device.lost.then(() => {
    device[released] = true;
    stop(Error("Device lost. Reload the page."));
  });
  document.body.classList.add("ready");
  return device;
}

// An action runs immediately and returns either nothing or a promise.
export function on(target, type, action) {
  target.addEventListener(type, event => {
    try {
      action(event)?.catch(stop);
    } catch (error) { stop(error); }
  }, {signal});
}

export function stop(error) {
  if (signal.aborted) return;
  // Hide the empty play area only if the page never acquired a device.
  if (!document.body.classList.replace("ready", "stopped")) {
    document.body.classList.add("plan-only");
    document.querySelector("details").open = true;
  }
  for (const button of document.querySelectorAll("button")) button.disabled = true;
  document.querySelector("output").value = error.message;
  session.abort();
}
