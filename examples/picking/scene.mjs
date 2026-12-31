// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Rendering belongs to the application. The same depth test chooses
// the visible color and object ID. Only the latter is needed for a pick.
import { create } from "./picking.mjs";

export async function renderer(device, signal) {
  const open = await create(device, signal);
  signal?.throwIfAborted();
  const format = navigator.gpu.getPreferredCanvasFormat();
  const shader = device.createShaderModule({code: `
    @group(0) @binding(0) var<uniform> camera: vec4f;
    struct Vertex {
      @builtin(position) pos: vec4f,
      @location(0) uv: vec2f,
      @location(1) @interpolate(flat) tint: vec3f,
      @location(2) @interpolate(flat) id: u32,
    }
    @vertex fn vertex(@builtin(vertex_index) i: u32, @builtin(instance_index) instance: u32) -> Vertex {
      let serial = instance / 625u;
      let goal = instance / 25u % 25u;
      let block = instance % 25u;
      let face = i / 6u;
      let point = array(vec2f(0,0), vec2f(1,0), vec2f(1,1),
                        vec2f(0,0), vec2f(1,1), vec2f(0,1))[i % 6u];
      let a = point.x * 0.90 - 0.45;
      let b = point.y * 0.90 - 0.45;
      let k = (block * 13u + block * block + serial * 7u) % 17u;
      let lit = block == goal && camera.z > 0.0;
      let h = select(0.22 + f32(k) * 0.066, 1.35, block == 12u || block == goal);
      let height = select(h, 1.82, lit);
      // The camera can orbit the entire block, so draw all four walls.
      let local = array(vec3f(a,height,b), vec3f(a,height*point.y,0.45),
                        vec3f(0.45,height*point.y,a), vec3f(a,height*point.y,-0.45),
                        vec3f(-0.45,height*point.y,a))[face];
      let p = local + vec3f(f32(block % 5u)-2.0, 0.0, f32(block / 5u)-2.0);
      let across = p.x*camera.x - p.z*camera.y;
      let depth = p.x*camera.y + p.z*camera.x;
      let clip = vec4f(0.24*across, 0.256*(p.y-0.75)-0.19*depth, 0.62-0.07*depth-0.066*p.y, 1.0);
      let palette = array(vec3f(0.0,0.68,0.85),vec3f(0.36,0.79,0.9),
                          vec3f(0.27,0.52,0.68),vec3f(1.0,0.72,0.10));
      let color = select(palette[select(k % 3u, 3u, block == goal)], vec3f(0.12,0.78,0.55), lit);
      let shade = array(1.0,0.66,0.43,0.54,0.76)[face];
      let light = select(shade*(0.5+0.5*point.y),1.0,face==0u);
      return Vertex(clip,point,color*light,serial*100u+block+1u);
    }
    struct Pixel {
      @location(0) color: vec4f,
      @location(1) id: u32,
    }
    @fragment fn fragment(v: Vertex) -> Pixel {
      let d = min(v.uv,vec2f(1)-v.uv);
      let edge = 1.0 - smoothstep(0.0,0.022,min(d.x,d.y));
      let inset = 1.0-smoothstep(0.0,0.017,abs(min(d.x,d.y)-0.105));
      let rim = mix(v.tint,vec3f(1.0),edge*0.34);
      return Pixel(vec4f(rim*(1.0-0.22*inset),1.0),v.id);
    }`});
  const pipeline = await device.createRenderPipelineAsync({
    layout: "auto",
    vertex: {module: shader, entryPoint: "vertex"},
    fragment: {module: shader, entryPoint: "fragment", targets: [{format}, {format:"r32uint"}]},
    depthStencil: {format:"depth24plus", depthWriteEnabled:true, depthCompare:"less"}
  });
  signal?.throwIfAborted();
  const camera = device.createBuffer({size:16, usage:GPUBufferUsage.UNIFORM | GPUBufferUsage.COPY_DST});
  const bind = device.createBindGroup({layout:pipeline.getBindGroupLayout(0),
    entries:[{binding:0,resource:{buffer:camera}}]});
  const pose = new Float32Array(4);
  const size = [512, 384];
  // Depth is cleared and discarded in each pass. Only the ID attachment
  // must remain readable while a scene is open for probes.
  const depth = device.createTexture({size, format:"depth24plus", usage:GPUTextureUsage.RENDER_ATTACHMENT}).createView();
  function attachment() {
    const texture = device.createTexture({size, format:"r32uint",
      usage:GPUTextureUsage.RENDER_ATTACHMENT | GPUTextureUsage.COPY_SRC});
    return {texture, view:texture.createView()};
  }
  let spare;
  return (canvas, number, angle = 45, lit = false) => {
    if (canvas.width !== size[0] || canvas.height !== size[1]) [canvas.width, canvas.height] = size;
    // A canvas can be unconfigured or handed back by another renderer.
    const context = canvas.getContext("webgpu");
    const config = context.getConfiguration?.();
    if (config?.device !== device || config.format !== format ||
        config.alphaMode !== "premultiplied" || !(config.usage & GPUTextureUsage.RENDER_ATTACHMENT)) {
      context.configure({device, format, alphaMode:"premultiplied"});
    }
    const radians = angle * Math.PI / 180;
    pose[0] = Math.cos(radians);
    pose[1] = Math.sin(radians);
    pose[2] = Number(lit);
    device.queue.writeBuffer(camera,0,pose);
    let ids = spare ?? attachment();
    spare = undefined;
    try {
      const encoder = device.createCommandEncoder();
      const pass = encoder.beginRenderPass({
        colorAttachments: [
          {view:context.getCurrentTexture().createView(), loadOp:"clear", storeOp:"store",
           clearValue:[0,0,0,0]},
          {view:ids.view, loadOp:"clear", storeOp:"store", clearValue:[0,0,0,0]}
        ],
        depthStencilAttachment: {view:depth, depthLoadOp:"clear", depthStoreOp:"discard", depthClearValue:1}
      });
      pass.setPipeline(pipeline);
      pass.setBindGroup(0,bind);
      // Encode (view, goal, block) in the instance index, 25 blocks per view.
      const goal = (number * 7 + 13) % 25;
      pass.draw(30, 25, 0, (number*25 + goal)*25);
      pass.end();
      device.queue.submit([encoder.finish()]);
      const view = open({ids:ids.texture});
      return {
        target: number*100 + goal + 1,
        probe(x,y) { return view.child("probe", {x,y}); },
        // Probe copies precede the next draw on this queue. Keep one
        // attachment for that draw, even if a confirmation is pending.
        close() {
          if (!ids) return;
          view.close();
          if (spare) ids.texture.destroy();
          else spare = ids;
          ids = undefined;
        }
      };
    } catch (error) {
      ids.texture.destroy();
      throw error;
    }
  };
}
