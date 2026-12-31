// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Each page owns one device. Stop input and keep the first failure visible
// even if several pending results reject together.
const session = new AbortController();
export const signal = session.signal;

export async function connect() {
  const adapter = await navigator.gpu?.requestAdapter();
  if (!adapter) throw Error("WebGPU is unavailable.");
  const device = await adapter.requestDevice();
  signal.addEventListener("abort", () => device.destroy(), {once:true});
  device.addEventListener("uncapturederror", event => stop(event.error), {signal});
  device.lost.then(() => stop(Error("Device lost. Reload the page.")));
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
  if (!document.body.classList.contains("ready")) {
    document.body.classList.add("plan-only");
    document.querySelector("details").open = true;
  }
  document.body.classList.remove("ready");
  for (const button of document.querySelectorAll("button")) button.disabled = true;
  document.querySelector("output").value = error.message;
  session.abort();
}
