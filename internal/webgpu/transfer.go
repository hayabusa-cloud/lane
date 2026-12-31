// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

// Bind one immutable CPU publication or write straight into the initial
// mapping of an upload. The loop uses the same word code as a reduction.
func (snapshots cpuSnapshots) materialize(s *strings.Builder, g program.Graph, i int, upload bool, indent string) {
	leaves, ops := g.FieldOps(i, snapshots)
	snapshots.materializeOps(s, g, i, leaves, ops, upload, indent)
}

func (snapshots cpuSnapshots) materializeOps(s *strings.Builder, g program.Graph, i int, leaves, ops []int, upload bool, indent string) {
	// A saved subtree has the same extent as its first input. Keep
	// using the count captured at admission in the generated loop.
	first := g.FieldOrigin(leaves[0])
	count := fieldLength(g, first)
	if upload {
		fmt.Fprintf(s, "%sconst part%d = gpu.upload(4 * %s, data => {\n", indent, i, count)
		if len(ops) == 0 {
			fmt.Fprintf(s, "%s  for (let i = 0; i < %s; i++) data.setUint32(4 * i, %s[i], true);\n%s});\n", indent, count, snapshots.array(i), indent)
			return
		}
	} else if len(ops) == 0 {
		fmt.Fprintf(s, "%sconst snapshot%d = new Uint32Array(v%d);\n", indent, i, i)
		snapshots[i] = true
		return
	}
	loop := snapshots.loop(leaves, ops)
	loop.declare(s, count, indent)
	outer := indent
	if upload {
		outer += "  "
	}
	fmt.Fprintf(s, "%sfor (let i = 0; i < %s; i++) {\n", outer, count)
	loop.words(s, g, outer+"  ")
	if upload {
		fmt.Fprintf(s, "%s    data.setUint32(4 * i, w%d, true);\n%s  }\n%s});\n", indent, i, indent, indent)
	} else {
		fmt.Fprintf(s, "%s}\n", indent)
	}
	loop.finish()
}

func (h *handlers) fieldCalls(s *strings.Builder, snapshots cpuSnapshots, event int, indent string, done bool, local []bool) (jobs []string, retained []int) {
	b, g := h.plan.Events[event], h.plan.Graph
	if len(b.Snapshots)+len(b.Passes) == 0 {
		return nil, nil
	}
	// done waits for each physical job. A fail-fast join can reject while
	// a sibling is still mapping its staging buffer.
	join := func(name, job string, deps prerequisites) string {
		if done {
			run := "run_" + name
			fmt.Fprintf(s, "%sconst %s = %s;\n", indent, run, job)
			jobs = append(jobs, run)
			job = run
		}
		return deps.join(job)
	}
	// Visit consumers first so one loop can fill all required operands.
	for _, i := range slices.Backward(b.Snapshots) {
		if snapshots.needsSave(i) {
			snapshots.materialize(s, g, i, false, indent)
		}
	}
	if b.Parameters > 0 {
		// Only a direct dispatch sharing the field buffer needs all
		// its scalar operands here. Staged work writes later slots.
		count, words := b.Parameters, b.Parameters
		usage := ""
		if b.ResidentParameters() {
			words = len(b.Memory)
			if len(b.Uploads) > count {
				usage += " | GPUBufferUsage.COPY_DST"
			}
			if len(b.Outputs) > 0 {
				usage += " | GPUBufferUsage.COPY_SRC"
			}
		} else if b.SharedParameters {
			count, words = len(b.Uploads), len(b.Uploads)
		}
		fmt.Fprintf(s, "%sconst params%d = gpu.upload(%d, data => {\n", indent, event, 4*words)
		for slot, i := range b.Uploads[:count] {
			s.WriteString(indent)
			uploadSlot(s, g.Nodes[i].Shape, slot)
			writeNumber(s, ", v", i)
			s.WriteString(", true);\n")
		}
		if usage != "" {
			usage = ", GPUBufferUsage.STORAGE" + usage
		}
		fmt.Fprintf(s, "%s}%s);\n", indent, usage)
		if done && !b.ResidentParameters() {
			jobs = append(jobs, fmt.Sprintf("params%d.ready", event))
		}
	}
	for _, i := range b.FieldUploads {
		snapshots.materialize(s, g, i, true, indent)
		if done {
			jobs = append(jobs, fmt.Sprintf("part%d.ready", i))
		}
	}
	last := make(map[int]int)
	for k, pass := range b.Passes {
		for _, i := range pass.Inputs {
			last[i] = k
		}
	}
	for _, i := range b.FieldReads {
		last[i] = len(b.Passes)
	}
	// A copy and a scalar dispatch can both borrow one private field.
	// Keep it through both submissions and release it once.
	for _, i := range b.Fields {
		if j := b.FieldResult(g, i); j != i && last[j] <= len(b.Passes) {
			last[j] = len(b.Passes) + 1
			retained = append(retained, j)
		}
	}
	private := func(i int) bool { return !g.Nodes[i].GPUInput() }
	for k, pass := range b.Passes {
		id := pass.Output
		n := g.Nodes[id]
		name := fmt.Sprintf("fieldResult%d", id)
		tree, dest := "null", ""
		switch n.Op {
		case program.Store:
			dest = ", " + buffer(g, b, id)
		case program.ReduceTree:
			if n.Endpoint() != "" {
				tree = "true"
			} else {
				tree = fmt.Sprintf("tree%d", id)
			}
			if b.RootStore != 0 {
				name = fmt.Sprintf("fieldResult%d", b.RootStore)
				dest = ", " + buffer(g, b, b.RootStore)
			}
		default:
			name = fmt.Sprintf("part%d", id)
		}
		var sources []string
		var deps prerequisites
		for _, i := range pass.Inputs {
			if private(i) {
				sources = append(sources, deps.field(fmt.Sprintf("part%d", i)))
			} else {
				sources = append(sources, fmt.Sprintf("v%d", i))
			}
		}
		if pass.UsesParameters(g) {
			sources = append(sources, deps.field(fmt.Sprintf("params%d", event)))
		}
		target := privateField
		if dest != "" {
			target = storedField
		}
		var call string
		if first := pass.PrefixPipeline(g, event); first != "" {
			h.features.Scan |= target
			call = fmt.Sprintf("gpu.scan(%s, %s, scanBlocks, addPrefix, [%s]%s)",
				quoted(pass.Label(g, event, false)), first, strings.Join(sources, ", "), dest)
		} else {
			h.features.Field |= target
			call = fmt.Sprintf("gpu.field(%s, %s, [%s]%s)", fieldName(g, event, id), tree, strings.Join(sources, ", "), dest)
		}
		switch {
		case len(deps.ready) == 0:
			if done {
				job := name
				if dest == "" {
					job += ".ready"
				}
				jobs = append(jobs, job)
			}
		case dest != "":
			call = join(name, deps.guard()+" && "+call, deps)
		default:
			// No private buffer means the producer failed synchronously.
			// Keep its rejection for every consumer of this intermediate.
			call = deps.guard() + " ? " + call + " : {}"
		}
		fmt.Fprintf(s, "%sconst %s = %s;\n", indent, name, call)
		if len(deps.ready) > 0 && dest == "" {
			ready := join(name, name+".ready", deps)
			fmt.Fprintf(s, "%s%s.ready = %s;\n", indent, name, ready)
		}
		for _, i := range pass.Inputs {
			if private(i) && last[i] == k {
				fmt.Fprintf(s, "%spart%d.buffer?.destroy();\n", indent, i)
			}
		}
	}
	for _, i := range b.FieldReads {
		id := strconv.Itoa(i)
		name := "snapshot" + id
		var call, flag string
		if h.features.FieldReads == mixedFields && h.owners.fieldRead(i) == checkField {
			flag = ", true"
		}
		if private(i) {
			var deps prerequisites
			buffer := deps.field("part" + id)
			call = join(name, buffer+" && gpu.download("+buffer+flag+")", deps)
		} else {
			call = "gpu.download(v" + id + flag + ")"
			if done {
				jobs = append(jobs, name)
			}
		}
		writeText(s, indent, "const ", name, " = ", call, ";\n")
		// A direct download is already observed by done. A derived
		// publication can reject independently of its physical copy.
		if local != nil && !local[i] && (!done || private(i)) {
			writeText(s, indent, name, ".catch(ignore);\n")
		}
		if private(i) && last[i] == len(b.Passes) {
			writeText(s, indent, "part", id, ".buffer?.destroy();\n")
		}
	}
	return jobs, retained
}

// Queue order permits immediate use of an issued producer. Publication
// also requires its eventual success. Keep the two checks together so a
// skipped operation inherits the original rejection.
type prerequisites struct {
	issued []string
	ready  []string
}

func (p *prerequisites) field(name string) string {
	buffer := name + ".buffer"
	p.issued = append(p.issued, buffer)
	p.ready = append(p.ready, name+".ready")
	return buffer
}

func (p prerequisites) guard() string { return strings.Join(p.issued, " && ") }

func (p prerequisites) join(job string) string {
	return "Promise.all([" + job + ", " + strings.Join(p.ready, ", ") + "]).then(a => a[0])"
}

func (f features) uploadRuntime(p fragments) fragments {
	args, flags := "", "usage: GPUBufferUsage.STORAGE"
	if f.staged.parameters {
		args, flags = ", usage = GPUBufferUsage.STORAGE", "usage"
	}
	return append(p, `  function upload(size, fill`, args, `) {
    let buffer;
    const ready = checked(() => {
      if (size > device.limits.maxBufferSize || size > device.limits.maxStorageBufferBindingSize)
        throw new RangeError("field upload exceeds device limits");
      const temp = device.createBuffer({size, `, flags, `, mappedAtCreation: true});
      try {
        fill(new DataView(temp.getMappedRange()));
        temp.unmap();
      } catch (error) {
        if (temp.mapState === "mapped") temp.unmap();
        temp.destroy();
        throw error;
      }
      buffer = temp;
    });
    return {buffer, ready};
  }

`)
}

func copyTexel(p fragments, indent, field, destination string) fragments {
	return append(p, indent, "const origin = [index % ", field, ".width, Math.floor(index / ", field, ".width)];\n",
		indent, "encoder.copyTextureToBuffer({texture:", field, ", origin}, ", destination, ", [1, 1]);\n")
}

// An admission without a word reader still observes the checked map.
type fieldReads uint8

const (
	checkField fieldReads = 1 << iota
	decodeField
	mixedFields = checkField | decodeField
)

func (owners fieldOwners) fieldRead(i int) fieldReads {
	if _, needed := owners.last[i]; needed {
		return decodeField
	}
	return checkField
}

// A single word and a whole field have the same staging lifetime. Only
// modules with both kinds of field publication need a decoder switch.
func (f features) downloadRuntime(p fragments, sources readSources) fragments {
	word := sources != 0
	signature, offset := "download(source)", "0"
	if word {
		signature, offset = "readWord(source, index)", "4 * index"
		if sources == mixedReads {
			signature = "readWord(source, index, texture)"
		}
	} else if f.FieldReads == mixedFields {
		signature = "download(source, checkOnly)"
	}
	p = append(p, "  async function ", signature, ` {
    let staging;
    try {
      await checked(() => {
`)
	if word {
		// The four-byte limit was checked at device binding.
		p = append(p, "        const size = 4;\n")
	} else {
		p = append(p, `        const size = source.size;
        if (size > device.limits.maxBufferSize) throw new RangeError("field readback exceeds device limits");
`)
	}
	p = append(p, `        staging = device.createBuffer({size, usage: GPUBufferUsage.COPY_DST | GPUBufferUsage.MAP_READ});
        const encoder = device.createCommandEncoder();
`)
	switch sources {
	case mixedReads:
		p = append(p, "        if (texture) {\n")
		p = copyTexel(p, "          ", "source", "{buffer:staging, offset:0}")
		p = append(p, `        } else {
          encoder.copyBufferToBuffer(source, 4 * index, staging, 0, size);
        }
`)
	case textureReads:
		p = copyTexel(p, "        ", "source", "{buffer:staging, offset:0}")
	default:
		p = append(p, "        encoder.copyBufferToBuffer(source, ", offset, ", staging, 0, size);\n")
	}
	p = append(p, `        device.queue.submit([encoder.finish()]);
        return staging.mapAsync(GPUMapMode.READ);
      });
`)
	switch {
	case !word && f.FieldReads == checkField:
		p = append(p, "      staging.getMappedRange();\n")
	case !word && f.FieldReads == mixedFields:
		p = append(p, `      const range = staging.getMappedRange();
      if (checkOnly) return;
      const data = new DataView(range);
`)
	default:
		p = append(p, "      const data = new DataView(staging.getMappedRange());\n")
	}
	if word {
		p = append(p, "      return [data.getUint32(0, true)];\n")
	} else if f.FieldReads&decodeField != 0 {
		p = append(p, `      const words = new Uint32Array(data.byteLength / 4);
      for (let i = 0; i < words.length; i++) words[i] = data.getUint32(4 * i, true);
      return [words];
`)
	}
	return append(p, `    } finally {
      if (staging?.mapState === "mapped") staging.unmap();
      staging?.destroy();
    }
  }

`)
}
