// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

import { create, plan } from "./particles.mjs";
import { renderer, seed } from "./field.mjs";
import { connect, on, signal, stop } from "../preview.mjs";

const get = selector => document.querySelector(selector);
const canvas = get("canvas"), ring = get("#ring"), play = get("#play");
const stepButton = get("#step"), reset = get("#reset"), output = get("output");
const scoreLabel = get("#score"), ticksLabel = get("#ticks"), progressBar = get("#progress");
const cursorLabel = get("#cursor");

async function start(device) {
  const open = await create(device, signal);
  if (signal.aborted) return;
  const draw = await renderer(device, canvas, signal);
  if (signal.aborted) return;
  const initial = seed();
  const {STORAGE, VERTEX, COPY_DST} = GPUBufferUsage;
  const buffer = () => device.createBuffer({size:initial.byteLength, usage:STORAGE|VERTEX|COPY_DST});
  let field = buffer(), vertices = buffer();
  let x, y, score, ticks, running, frame, pointer;
  let busy = false, restarting = false;
  const goal = 160, limit = 480;
  const finished = () => ticks === limit || score >= goal;

  function aim(a,b) {
    const nextX = Math.max(0,Math.min(1023, Math.floor(a)));
    const nextY = Math.max(0,Math.min(511, Math.floor(b)));
    if (x === nextX && y === nextY) return;
    x = nextX;
    y = nextY;
    ring.classList.remove("hit");
    ring.style.left = x / 1024 * 100 + "%";
    ring.style.top = y / 512 * 100 + "%";
  }
  // The gain and total describe the same completed step.
  function progress(count) {
    scoreLabel.textContent = score + " / " + goal + " gold" + (count ? " (+" + count + ")" : "");
    ticksLabel.textContent = (limit-ticks) + " steps left";
    progressBar.style.width = (limit-ticks)*100/limit + "%";
  }
  function controls() {
    play.textContent = running ? "Pause" : ticks ? "Resume" : "Play";
    play.disabled = finished();
    stepButton.disabled = running || finished();
    stepButton.ariaDisabled = busy && !running ? "true" : null;
    output.value = finished() ? (score >= goal ? "Goal reached in " + ticks + " steps!" : "Time up. Try again.")
      : running ? "Space to pause" : ticks ? "Paused" : "Drag or use arrow keys to catch gold.";
  }
  function restart() {
    cancelAnimationFrame(frame);
    running = false;
    pointer = undefined;
    // A step still owns both buffers until its draw and count settle.
    if (busy) {
      restarting = true;
      play.disabled = true;
      return;
    }
    ticks = score = 0;
    restarting = false;
    aim(512,256);
    ring.classList.remove("hit");
    device.queue.writeBuffer(field, 0, initial);
    draw(field);
    cursorLabel.textContent = "";
    progress(0);
    controls();
  }
  async function advance() {
    // Refuse a second step without taking keyboard focus off the button.
    if (busy) return;
    busy = true;
    if (!running) stepButton.ariaDisabled = "true";
    const step = open({x, y, field, vertices});
    const {cursor, caught} = step.results;
    // Now is synchronous. A later pointer move cannot change this step.
    const cx = cursor & 1023, cy = cursor >>> 10;
    cursorLabel.textContent = "Cursor (" + cx + ", " + cy + ") · ";
    step.close();
    // Submit the draw as soon as the buffer is available. Wait for both
    // consumers before swapping the two buffers for the next step.
    const rendered = step.results.vertices.then(buffer => {
      if (!signal.aborted) draw(buffer);
    });
    const [, count] = await Promise.all([rendered, caught]);
    if (signal.aborted) return;
    busy = false;
    if (restarting) return restart();
    [field, vertices] = [vertices, field];
    score += count;
    ticks++;
    ring.classList.toggle("hit", count > 0 && x === cx && y === cy);
    if (finished()) running = false;
    progress(count);
    if (running) schedule();
    else controls();
  }
  function schedule() {
    frame = requestAnimationFrame(() => advance().catch(stop));
  }
  function toggle() {
    running = !running;
    if (!running) cancelAnimationFrame(frame);
    else if (!busy) schedule();
    controls();
  }
  signal.addEventListener("abort", () => cancelAnimationFrame(frame), {once:true});
  on(play, "click", toggle);
  on(stepButton, "click", advance);
  on(reset, "click", restart);
  reset.disabled = false;
  function steer(event) {
    const r = canvas.getBoundingClientRect();
    aim((event.clientX-r.left)*1024/r.width, (event.clientY-r.top)*512/r.height);
  }
  on(canvas, "pointerdown", event => {
    if (pointer !== undefined || !event.isPrimary || event.button !== 0) return;
    if (event.isTrusted) canvas.setPointerCapture(event.pointerId);
    pointer = event.pointerId;
    canvas.focus({preventScroll:true});
    steer(event);
  });
  on(canvas, "pointermove", event => {
    // Mouse and pen hover can steer only while no drag owns the cursor.
    if (pointer === undefined) {
      if (!event.isPrimary || event.buttons || event.pointerType === "touch") return;
    } else if (event.pointerId !== pointer) return;
    steer(event);
  });
  function endDrag(event) {
    if (event.pointerId !== pointer) return;
    pointer = undefined;
    if (event.type === "pointerup") steer(event);
  }
  on(canvas, "pointerup", endDrag);
  on(canvas, "pointercancel", endDrag);
  on(canvas, "lostpointercapture", endDrag);
  const arrows = {ArrowLeft:[-18,0],ArrowRight:[18,0],ArrowUp:[0,-18],ArrowDown:[0,18]};
  on(document, "keydown", event => {
    if (event.altKey || event.metaKey || event.ctrlKey || event.target.closest("details, a")) return;
    if (event.code === "Space" && event.target.tagName !== "BUTTON") {
      event.preventDefault();
      if (!event.repeat) play.click();
    }
    const d = arrows[event.key];
    if (d) {
      event.preventDefault();
      aim(x+d[0],y+d[1]);
    }
  });
  on(document, "visibilitychange", () => {
    if (document.hidden && running) toggle();
  });
  restart();
  ring.hidden = false;
}
try {
  get("pre").textContent = plan;
  const device = await connect();
  if (!signal.aborted) await start(device);
} catch (error) { stop(error); }
