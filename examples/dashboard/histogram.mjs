// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Count samples once. Only the maximum of each half is passed to lane.
export async function histogram(device, signal) {
  signal?.throwIfAborted();
  const format = navigator.gpu.getPreferredCanvasFormat();
  const count = await device.createComputePipelineAsync({
    layout: "auto", compute: { entryPoint: "count", module: device.createShaderModule({code: `
      @group(0) @binding(0) var<storage, read> samples: array<u32>;
      @group(0) @binding(1) var<storage, read_write> bins: array<atomic<u32>, 16>;
      @group(0) @binding(2) var<storage, read_write> left: atomic<u32>;
      @group(0) @binding(3) var<storage, read_write> right: atomic<u32>;

      @compute @workgroup_size(64) fn count(@builtin(global_invocation_id) id: vec3u) {
        if (id.x >= arrayLength(&samples)) { return; }
        let n = atomicAdd(&bins[samples[id.x]], 1u) + 1u;
        if (samples[id.x] < 8u) { atomicMax(&left, n); } else { atomicMax(&right, n); }
      }`}) }
  });
  signal?.throwIfAborted();
  const bars = device.createShaderModule({code: `
    @group(0) @binding(0) var<storage, read> bins: array<u32, 16>;
    struct Bar { @builtin(position) pos: vec4f, @location(0) color: vec3f }
    @vertex fn vertex(@builtin(vertex_index) id: u32) -> Bar {
      let corners = array(vec2f(0,0), vec2f(1,0), vec2f(1,1),
                          vec2f(0,0), vec2f(1,1), vec2f(0,1));
      let p = corners[id % 6u];
      let bin = id / 6u;
      let x = (f32(bin) + 0.1 + 0.8 * p.x) / 8.0 - 1.0;
      let y = f32(bins[bin]) * p.y / 16.0 - 1.0;
      let tint = select(vec3f(0.0,0.678,0.847), vec3f(0.141,0.278,0.361), bin >= 8u);
      return Bar(vec4f(x, y, 0.0, 1.0), tint);
    }
    @fragment fn color(b: Bar) -> @location(0) vec4f {
      return vec4f(b.color, 1.0);
    }`});
  const draw = await device.createRenderPipelineAsync({
    layout: "auto", vertex: {module: bars, entryPoint: "vertex"},
    fragment: {module: bars, entryPoint: "color", targets: [{format}]}
  });
  signal?.throwIfAborted();

  return (canvas, samples, open) => {
    const context = canvas.getContext("webgpu");
    context.configure({device, format, alphaMode:"premultiplied"});
    let input, bins, left, right;
    try {
      input = device.createBuffer({size: samples.byteLength,
        usage: GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_DST});
      bins = device.createBuffer({size: 64, usage: GPUBufferUsage.STORAGE});
      left = device.createBuffer({size: 4, usage: GPUBufferUsage.STORAGE});
      right = device.createBuffer({size: 4, usage: GPUBufferUsage.STORAGE});
      device.queue.writeBuffer(input, 0, samples);
      const encoder = device.createCommandEncoder();
      const compute = encoder.beginComputePass();
      compute.setPipeline(count);
      compute.setBindGroup(0, device.createBindGroup({
        layout: count.getBindGroupLayout(0),
        entries: [input, bins, left, right].map((buffer, binding) => ({binding, resource: {buffer}}))
      }));
      compute.dispatchWorkgroups(Math.ceil(samples.length / 64));
      compute.end();

      const render = encoder.beginRenderPass({colorAttachments: [{
        view: context.getCurrentTexture().createView(), loadOp: "clear",
        clearValue: [0,0,0,0], storeOp: "store"
      }]});
      render.setPipeline(draw);
      render.setBindGroup(0, device.createBindGroup({
        layout: draw.getBindGroupLayout(0), entries: [{binding: 0, resource: {buffer: bins}}]
      }));
      render.draw(6 * 16);
      render.end();
      device.queue.submit([encoder.finish()]);
      // Queue order makes both peaks available to the selected program.
      return open({left, right});
    } finally {
      // Submitted work retains its inputs. Setup may have acquired only some of them.
      right?.destroy();
      left?.destroy();
      bins?.destroy();
      input?.destroy();
    }
  };
}

// Two distributions with adjacent peaks on opposite sides of the threshold.
export function samples(id) {
  const data = [];
  for (let bin = 0; bin < 16; bin++) {
    const count = bin === id % 16 ? 21 - id % 2 : 3 + ((bin * 7 + id * 3) % 16);
    for (let j = 0; j < count; j++) data.push(bin);
  }
  return Uint32Array.from(data);
}
