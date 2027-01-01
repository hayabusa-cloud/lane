// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// The high bits identify the stream, the collectible and its one-step flash.
// Use a repeatable field so Restart always gives the same challenge.
export function seed() {
  let state = 73;
  function random() {
    state = (Math.imul(1664525, state) + 1013904223) >>> 0;
    return state / 4294967296;
  }
  return Uint32Array.from({length:8192}, (_, i) => {
    const x = Math.floor(1024 * random());
    const band = 256 + 112 * Math.sin(x / 137 + (i % 3) * 2);
    const y = Math.floor(band + (random() + random() - 1) * 142);
    const stream = Math.floor(random() * 2048);
    return x | (y << 10) | (stream << 19) | (i % 16 === 0 ? 1 << 30 : 0);
  });
}

// One instance reads one packed word directly from the Store destination.
export async function renderer(device, canvas, signal) {
  signal?.throwIfAborted();
  const format = navigator.gpu.getPreferredCanvasFormat();
  const module = device.createShaderModule({code:`
    struct Vertex {
      @builtin(position) pos: vec4f,
      @location(0) uv: vec2f,
      @location(1) color: vec3f,
    }
    @vertex fn vertex(@location(0) p: u32, @builtin(vertex_index) i: u32) -> Vertex {
      let corner = array(vec2f(-1,-1),vec2f(1,-1),vec2f(-1,1),
                         vec2f(-1,1),vec2f(1,-1),vec2f(1,1))[i];
      let xy = vec2f(f32(p & 1023u), f32((p >> 10u) & 511u));
      let stream = f32((p >> 19u) & 255u) / 255.0;
      let dust = mix(vec3f(0.0,0.44,0.68),vec3f(0.2,0.87,1.0),stream);
      let gold = (p & 0x40000000u) != 0u;
      let hit = (p >> 31u) != 0u;
      let color = select(select(dust, vec3f(1.0,0.66,0.14), gold), vec3f(1.0), hit);
      let radius = select(select(1.6+2.4*stream, 8.0, gold), 15.0, hit);
      let pos = (xy + corner*radius)/vec2f(512,-256) + vec2f(-1,1);
      return Vertex(vec4f(pos,0,1),corner,color);
    }
    @fragment fn fragment(v: Vertex) -> @location(0) vec4f {
      let d = dot(v.uv,v.uv);
      let a = 0.96*exp(-24*d) + 0.25*exp(-4*d);
      return vec4f(v.color*a, a);
    }`});
  const {messages} = await module.getCompilationInfo();
  signal?.throwIfAborted();
  for (const m of messages) if (m.type === "error") throw Error(m.lineNum + " " + m.message);
  const pipeline = await device.createRenderPipelineAsync({
    layout:"auto", vertex:{module,entryPoint:"vertex",buffers:[
      {arrayStride:4, stepMode:"instance", attributes:[{format:"uint32",offset:0,shaderLocation:0}]}
    ]},
    fragment:{module,entryPoint:"fragment",targets:[{format,blend:{
      color:{srcFactor:"one",dstFactor:"one"}, alpha:{srcFactor:"one",dstFactor:"one-minus-src-alpha"}
    }}]}
  });
  signal?.throwIfAborted();
  // Leave the canvas untouched until the renderer is ready.
  const context = canvas.getContext("webgpu");
  context.configure({device, format, alphaMode:"premultiplied"});
  return vertices => {
    const encoder = device.createCommandEncoder();
    const pass = encoder.beginRenderPass({colorAttachments:[{
      view:context.getCurrentTexture().createView(), loadOp:"clear", storeOp:"store",
      clearValue:[0,0,0,0]
    }]});
    pass.setPipeline(pipeline);
    pass.setVertexBuffer(0, vertices);
    pass.draw(6, vertices.size / 4);
    pass.end();
    device.queue.submit([encoder.finish()]);
  };
}
