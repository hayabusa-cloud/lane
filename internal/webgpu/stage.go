// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func (p *prerequisites) roots(g program.Graph, b plan.Batch, groups ...[]int) {
	seen := make(map[int]bool)
	for _, ids := range groups {
		for _, id := range ids {
			root := b.FieldResult(g, id)
			if root == id && g.Nodes[id].Op == program.ReduceTree {
				p.field(fmt.Sprintf("fieldResult%d", id))
			} else if g.Nodes[root].Bulk != "" && !seen[root] {
				seen[root] = true
				p.field(fmt.Sprintf("part%d", root))
			}
		}
	}
}

func stageName(event, phase int) string { return fmt.Sprintf("stage%d_%d", event, phase) }

func stagePipelines(setup *pipelines, p plan.Plan, id int) {
	b := p.Events[id]
	path := p.Graph.Path(id)
	for i, stage := range b.Stages {
		label := fmt.Sprintf("pass %d of %s", i+1, path)
		s := setup.begin(fmt.Sprintf("pipe%d_%d", id, i+1), label, stage.Bindings(), max(1, len(b.Memory))*4)
		batch := plan.Batch{Inputs: stage.Inputs, Nodes: stage.Nodes, Stores: stage.Stores, Uploads: stage.Loads, Outputs: stage.Persist}
		if stage.UsesMemory() {
			batch.Memory = b.Memory
		}
		shader(s, p.Graph, batch)
		s.WriteString("`)")
	}
}

type stageFeatures struct {
	parameters, uploads, floats bool
	active, stores, readback    bool
	checkWrites, checkPasses    bool
}

// Immediately submit all input snapshots. Defer only passes that need a
// host answer. Every promise and address is fixed at compile time.
func (h *handlers) stages(s *strings.Builder, id int, indent string, jobs []string) {
	f := &h.features.staged
	f.active = true
	p := h.plan
	b, g := p.Events[id], p.Graph
	mem := fmt.Sprintf("work%d", id)
	prepared := 0
	// Only scalar uploads and mapped outputs cross this buffer's boundary.
	// Independent copies read their own sources.
	if b.ResidentParameters() {
		f.parameters = true
		prepared = b.Parameters
		fmt.Fprintf(s, "%sconst %s = gpu.space(0, 0, params%d);\n", indent, mem, id)
	} else {
		fmt.Fprintf(s, "%sconst %s = gpu.space(%d, GPUBufferUsage.STORAGE", indent, mem, len(b.Memory)*4)
		if len(b.ScalarUploads()) > 0 {
			s.WriteString(" | GPUBufferUsage.COPY_DST")
		}
		if len(b.Outputs) > 0 {
			s.WriteString(" | GPUBufferUsage.COPY_SRC")
		}
		s.WriteString(");\n")
	}
	all := append([]string{mem + ".ready"}, jobs...)
	// Emit a host expression just before its first upload. Its device
	// publications have a strictly smaller phase, checked by VerifyStages.
	declared := make(map[int]bool)
	var host func(int)
	host = func(i int) {
		if i < 0 || declared[i] {
			return
		}
		n := g.Nodes[i]
		if n.Event != id || !n.Pending || p.Device[i] || n.Op == program.Index {
			return
		}
		host(n.From)
		host(n.Other)
		deferred(s, p, i, indent)
		declared[i] = true
	}
	uploaded := make(map[int]bool)
	for k, stage := range b.Stages {
		name := stageName(id, k+1)
		all = append(all, name)
		var deps prerequisites
		delayed := len(stage.Wait) > 0
		if stage.UsesMemory() {
			deps.ready = append(deps.ready, mem+".ready")
		}
		// A delayed pass already waits for completion. Only an immediate
		// consumer needs to know whether the producer reached the queue.
		require := func(job, result string, check *bool) {
			if !delayed {
				*check = true
				deps.issued = append(deps.issued, mem+".issued("+job+")")
			}
			deps.ready = append(deps.ready, result)
		}
		for _, j := range stage.Loads {
			if (!p.Device[j] || g.Nodes[j].Event != id) && b.Memory[j] >= prepared {
				put := fmt.Sprintf("put%d_%d", id, j)
				require(put, put, &f.checkWrites)
				if !uploaded[j] {
					f.uploads = true
					uploaded[j] = true
					all = append(all, put)
					asFloat := ""
					if g.Nodes[j].Shape == program.Float {
						f.floats = true
						asFloat = ", true"
					}
					if g.Nodes[j].Pending {
						host(j)
						v, slot := source(p, j)
						fmt.Fprintf(s, "%sconst %s = %s.then(a => %s.put(%d, a[%d]%s));\n", indent, put, v, mem, b.Memory[j]*4, slot, asFloat)
					} else {
						fmt.Fprintf(s, "%sconst %s = %s.put(%d, v%d%s);\n", indent, put, mem, b.Memory[j]*4, j, asFloat)
					}
				}
			}
		}
		for _, d := range stage.Prior {
			prior := stageName(id, d)
			require("run_"+prior, prior, &f.checkPasses)
		}
		deps.roots(g, b, stage.Inputs)
		switch {
		case delayed:
			fmt.Fprintf(s, "%sconst %s = Promise.all([%s]).then(() => ", indent, name, strings.Join(deps.ready, ", "))
		case len(deps.ready) == 0:
			fmt.Fprintf(s, "%sconst %s = ", indent, name)
		default:
			fmt.Fprintf(s, "%sconst run_%s = ", indent, name)
			if len(deps.issued) > 0 {
				s.WriteString(deps.guard())
				s.WriteString(" && ")
			}
			all = append(all, "run_"+name)
		}
		fmt.Fprintf(s, "%s.run(pipe%d_%d, [", mem, id, k+1)
		inputEntries(s, g, b, stage.Inputs)
		fmt.Fprintf(s, "], %t", stage.UsesMemory())
		if len(stage.Stores) > 0 {
			storeArgs(s, g, b, stage.Stores)
		} else if f.stores && len(stage.Outputs) > 0 {
			// Only a following readback needs a placeholder for this slot.
			s.WriteString(", null")
		}
		if len(stage.Outputs) > 0 {
			f.readback = true
			fmt.Fprintf(s, ", %d, %d, %s", stage.Base*4, len(stage.Outputs)*4, h.decoder(stage.Outputs, 0, len(stage.Stores)))
		}
		if delayed {
			s.WriteByte(')')
		}
		s.WriteString(");\n")
		if !delayed && len(deps.ready) > 0 {
			fmt.Fprintf(s, "%sconst %s = %s;\n", indent, name, deps.join("run_"+name))
		}
	}
	for _, i := range b.Suffix {
		host(i)
	}
	h.joinJobs(s, id, indent, all, mem+".release")
}

func (f stageFeatures) runtime(p fragments) fragments {
	if f.uploads {
		p = append(p, `  // writeBuffer snapshots its source bytes during the call.
  const uploadWord = new DataView(new ArrayBuffer(4));
`)
	}
	check := f.checkWrites || f.checkPasses
	if check {
		p = append(p, `  // Mark only private jobs refused before submission. An eager successor
  // can use an issued job without waiting for its map or validation.
  const refused = Symbol();
  function issued(job) { return job && !job[refused]; }
`)
	}
	stores := ""
	if f.stores {
		stores = ", stores"
	}
	if f.readback {
		p = append(p, "  async function read(job, staging, decode", stores, `) {
    try {
      await job;
      return decode(new DataView(staging.getMappedRange())`, stores, `);
    } finally {
      if (staging.mapState === "mapped") staging.unmap();
      staging.destroy();
    }
  }
`)
	}
	p = append(p, "  function space(size, usage")
	if f.parameters {
		p = append(p, ", prepared) {\n    let buffer = prepared?.buffer;\n    const ready = prepared?.ready ?? ")
	} else {
		p = append(p, ") {\n    let buffer;\n    const ready = ")
	}
	p = append(p, `checked(() => {
      buffer = device.createBuffer({size, usage});
    });
`)
	if check {
		p = append(p, "    if (!buffer) ready[refused] = true;\n")
	}
	if f.uploads {
		p = append(p, "    function put(offset, word")
		if f.floats {
			p = append(p, ", asFloat")
		}
		p = append(p, ") {\n      if (!buffer) return ready;\n")
		p = p.startJob(f.checkWrites, "written")
		p = append(p, "        ")
		if f.floats {
			p = append(p, "if (asFloat) uploadWord.setFloat32(0, word, true);\n        else ")
		}
		p = append(p, `uploadWord.setUint32(0, word, true);
        device.queue.writeBuffer(buffer, offset, uploadWord);
`)
		if f.checkWrites {
			p = append(p, "        written = true;\n")
		}
		p = append(p, "      });\n")
		if f.checkWrites {
			p = append(p, "      if (!written) job[refused] = true;\n      return job;\n")
		}
		p = append(p, "    }\n")
	}
	p = append(p, "    function run(pipeline, entries, memory", stores)
	if f.readback {
		p = append(p, ", offset, bytes, decode")
	}
	p = append(p, ") {\n      if (memory && !buffer) return ready;\n")
	// A failed submission still owns its staging buffer even without
	// an immediate consumer. A submitted read releases it after mapping.
	track := f.readback || f.checkPasses
	locals := "submitted"
	if f.readback {
		locals = "staging, submitted"
	}
	p = p.startJob(track, locals)
	p = append(p, `        function check(b, binding) {
          if (!b || b.size < 4 || !(b.usage & GPUBufferUsage.STORAGE) || b.mapState !== "unmapped") {
            throw new TypeError("expected unmapped GPU storage buffer at binding " + binding + " in " + pipeline.label);
          }
        }
        for (const e of entries) check(e.resource.buffer, e.binding);
        if (memory) entries.push({binding: entries.length, resource: {buffer}});
`)
	if f.stores {
		p = append(p, `        if (stores) for (const b of stores) {
          check(b, entries.length);
          entries.push({binding: entries.length, resource: {buffer: b, size: 4}});
        }
`)
	}
	p = append(p, `        const group = device.createBindGroup({layout: pipeline.getBindGroupLayout(0), entries});
        const encoder = device.createCommandEncoder();
        const pass = encoder.beginComputePass();
        pass.setPipeline(pipeline);
        pass.setBindGroup(0, group);
        pass.dispatchWorkgroups(1);
        pass.end();
`)
	if f.readback {
		p = append(p, `        if (bytes) {
          staging = device.createBuffer({size: bytes, usage: GPUBufferUsage.COPY_DST | GPUBufferUsage.MAP_READ});
          encoder.copyBufferToBuffer(buffer, offset, staging, 0, bytes);
        }
`)
	}
	p = append(p, "        device.queue.submit([encoder.finish()]);\n")
	if track {
		p = append(p, "        submitted = true;\n")
	}
	if f.readback {
		p = append(p, "        if (bytes) return staging.mapAsync(GPUMapMode.READ);\n")
	}
	if f.stores {
		p = append(p, "        return stores;\n")
	}
	p = append(p, "      });\n")
	if f.readback {
		p = append(p, `      if (submitted && bytes) return read(job, staging, decode`, stores, `);
      if (!submitted) staging?.destroy();
`)
	}
	if f.checkPasses {
		p = append(p, "      if (!submitted) job[refused] = true;\n")
	}
	if track {
		p = append(p, "      return job;\n")
	}
	p = append(p, "    }\n    return {ready, ")
	if f.uploads {
		p = append(p, "put, ")
	}
	p = append(p, "run, ")
	if check {
		p = append(p, "issued, ")
	}
	return append(p, `release() { buffer?.destroy(); }};
  }

`)
}

func (p fragments) startJob(track bool, locals string) fragments {
	if !track {
		return append(p, "      return checked(() => {\n")
	}
	return append(p, "      let ", locals, " = false;\n      const job = checked(() => {\n")
}
