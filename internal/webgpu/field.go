// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// All field passes in an event use the same upload prefix. The same
// declaration can have a different slot in a child event.
type parameterSlots map[int]int

// A CPU loop reads the arrays available on entry. A shader reads its
// bound buffers and scalar parameters in the pass's binding order.
type fieldCode struct {
	arrays cpuSnapshots
	params parameterSlots
	indent string
	index  byte
}

func shaderWords(s *strings.Builder, g program.Graph, inputs, ops []int, params parameterSlots) {
	fieldCode{params: params, indent: "  ", index: 'i'}.write(s, g, inputs, ops)
}

func (snapshots cpuSnapshots) at(indent string, index byte) fieldCode {
	return fieldCode{arrays: snapshots, indent: indent, index: index}
}

func (c fieldCode) write(s *strings.Builder, g program.Graph, inputs, ops []int) {
	decl, call := "let w", " = op"
	if c.arrays != nil {
		decl, call = "const w", " = cpu"
	}
	for _, i := range inputs {
		s.WriteString(c.indent)
		writeNumber(s, decl, i)
		if c.arrays == nil {
			writeNumber(s, " = in", i)
		} else {
			s.WriteString(" = ")
			writeNumber(s, c.arrays.prefix(i), i)
		}
		s.WriteByte('[')
		s.WriteByte(c.index)
		s.WriteString("];\n")
	}
	for _, i := range ops {
		n := &g.Nodes[i]
		s.WriteString(c.indent)
		writeNumber(s, decl, i)
		writeNumber(s, call, n.Site)
		s.WriteByte('(')
		if n.Indexed {
			s.WriteByte(c.index)
			s.WriteString(", ")
		}
		writeNumber(s, "w", n.From)
		switch {
		case n.Parameter && c.arrays != nil:
			writeNumber(s, ", v", n.Other)
		case n.Parameter:
			writeNumber(s, ", params[", c.params[n.Other])
			writeText(s, "]", wgslDecodeSuffix(g.Nodes[n.Other].Shape))
		case n.Other >= 0:
			writeNumber(s, ", w", n.Other)
		}
		s.WriteString(");\n")
	}
}

func (snapshots cpuSnapshots) needsSave(i int) bool {
	filled, required := snapshots[i]
	return required && !filled
}

// Keep the entry bindings until every read in the loop has been emitted.
// A gather can read a later element of an input being saved at i.
type fieldLoop struct {
	arrays             cpuSnapshots
	inputs, ops, saves []int
}

func (snapshots cpuSnapshots) loop(inputs, ops []int) fieldLoop {
	// FieldOps lists each word once. Use the same order for snapshot
	// declarations, stores and publication.
	var saves []int
	if len(snapshots) != 0 {
		for _, ids := range [][]int{inputs, ops} {
			for _, i := range ids {
				if snapshots.needsSave(i) {
					saves = append(saves, i)
				}
			}
		}
	}
	return fieldLoop{arrays: snapshots, inputs: inputs, ops: ops, saves: saves}
}

func (l fieldLoop) declare(s *strings.Builder, count, indent string) {
	for _, i := range l.saves {
		s.WriteString(indent)
		writeNumber(s, "const snapshot", i)
		writeText(s, " = new Uint32Array(", count, ");\n")
	}
}

func (l fieldLoop) words(s *strings.Builder, g program.Graph, indent string) {
	l.arrays.at(indent, 'i').write(s, g, l.inputs, l.ops)
	for _, i := range l.saves {
		s.WriteString(indent)
		writeNumber(s, "snapshot", i)
		writeNumber(s, "[i] = w", i)
		s.WriteString(";\n")
	}
}

func (l fieldLoop) finish() {
	for _, i := range l.saves {
		l.arrays[i] = true
	}
}

func (snapshots cpuSnapshots) prefix(i int) string {
	if snapshots[i] {
		return "snapshot"
	}
	return "v"
}

func (snapshots cpuSnapshots) array(i int) string {
	return snapshots.prefix(i) + strconv.Itoa(i)
}

func (snapshots cpuSnapshots) endpoint(s *strings.Builder, g program.Graph, id int, inputs, ops []int, index, indent string) {
	root := g.Nodes[id].From
	if filled, required := snapshots[root]; required {
		if !filled {
			// A separate consumer needs every word.
			snapshots.materialize(s, g, root, false, indent)
		}
		fmt.Fprintf(s, "%sconst v%d = snapshot%d[%s];\n", indent, id, root, index)
		return
	}
	if len(ops) == 0 {
		fmt.Fprintf(s, "%sconst v%d = v%d[%s];\n", indent, id, root, index)
		return
	}
	n := &g.Nodes[root]
	if len(ops) == 1 && n.From != n.Other {
		fmt.Fprintf(s, "%sconst v%d = cpu%d(", indent, id, n.Site)
		if n.Indexed {
			fmt.Fprintf(s, "%s, ", index)
		}
		fmt.Fprintf(s, "%s[%s]", snapshots.array(n.From), index)
		if n.Parameter {
			fmt.Fprintf(s, ", v%d", n.Other)
		} else if n.Other >= 0 {
			fmt.Fprintf(s, ", %s[%s]", snapshots.array(n.Other), index)
		}
		s.WriteString(");\n")
		return
	}
	// Keep one local per shared word, scoped to this projection.
	fmt.Fprintf(s, "%slet v%d;\n%s{\n%s  const i = %s;\n", indent, id, indent, indent, index)
	snapshots.at(indent+"  ", 'i').write(s, g, inputs, ops)
	fmt.Fprintf(s, "%s  v%d = w%d;\n%s}\n", indent, id, root, indent)
}

func cpuTree(s *strings.Builder, g program.Graph, snapshots cpuSnapshots, id int, indent string) {
	n := g.Nodes[id]
	var count string
	var inputs, ops []int
	if snapshots[n.From] {
		inputs = []int{n.From}
		count = fmt.Sprintf("snapshot%d.length", n.From)
	} else {
		inputs, ops = g.FieldOps(n.From, snapshots)
		count = fieldLength(g, g.FieldOrigin(n.From))
	}
	if end := n.Endpoint(); end != "" {
		index := "0"
		if end == "last" {
			index = count + " - 1"
		}
		snapshots.endpoint(s, g, id, inputs, ops, index, indent)
		return
	}
	loop := snapshots.loop(inputs, ops)
	loop.declare(s, count, indent)
	if n.Memo {
		loop.incrementalTree(s, g, id, count, indent)
		return
	}
	// Each trailing one in i is an older left subtree to merge. Count
	// the trailing zeros of i+1 so every division in the carry is exact.
	fmt.Fprintf(s, "%sfor (let i = 0; i < %s; i++) {\n", indent, count)
	loop.words(s, g, indent+"  ")
	fmt.Fprintf(s, "%s  let x = w%d, k = 0;\n", indent, n.From)
	fmt.Fprintf(s, "%s  for (let j = i + 1; j %% 2 === 0; j /= 2) x = cpu%d(roots[k++], x);\n", indent, n.Site)
	fmt.Fprintf(s, "%s  roots[k] = x;\n%s}\n", indent, indent)
	loop.finish()
	// Merge only occupied slots from the shortest right tail upward.
	fmt.Fprintf(s, "%slet v%d;\n%sfor (let j = %s, k = 0; j; j = Math.floor(j / 2), k++) {\n", indent, id, indent, count)
	fmt.Fprintf(s, "%s  if (j %% 2) v%d = v%d === undefined ? roots[k] : cpu%d(roots[k], v%d);\n", indent, id, id, n.Site, id)
	fmt.Fprintf(s, "%s}\n", indent)
}

// The first bindings follow the plan's input order. Prefix passes bind
// their block totals immediately after the destination.
func fieldBuffers(s *strings.Builder, inputs []int, params parameterSlots, dstType string) {
	for j, i := range inputs {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read> in%d: array<u32>;\n", j, i)
	}
	next := len(inputs)
	if len(params) != 0 {
		fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read> params: array<u32, %d>;\n", next, len(params))
		next++
	}
	fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read_write> dst: array<", next)
	s.WriteString(dstType)
	s.WriteString(">;\n")
}

// The first dispatch fuses the field expression. Subsequent levels operate
// on exactly one root per previous tile, without neutral-element padding.
func fieldPipeline(setup *pipelines, g program.Graph, event int, pass plan.FieldPass, params parameterSlots, again bool) {
	id := pass.Output
	n := g.Nodes[id]
	inputs, ops := pass.Inputs, pass.Ops
	name := fieldName(g, event, id)
	label := pass.Label(g, event, again)
	if again {
		name = fmt.Sprintf("tree%d", id)
		inputs = inputs[:1]
		ops = nil
	}
	reduce := n.Op == program.ReduceTree
	bindings := pass.Bindings(g)
	if again {
		bindings = 2
	}
	s := setup.begin(name, label, bindings, 4*max(1, len(params)))
	fieldBuffers(s, inputs, params, "u32")
	end := n.Endpoint()
	if reduce && end == "" {
		ops = append(ops[:len(ops):len(ops)], id)
	}
	kernels(s, g, ops)
	s.WriteString("fn loadWord(i: u32) -> u32 {\n")
	if again {
		fmt.Fprintf(s, "  return in%d[i];\n", inputs[0])
	} else {
		shaderWords(s, g, pass.Inputs, pass.Ops, params)
		fmt.Fprintf(s, "  return w%d;\n", pass.Root)
	}
	s.WriteString("}\n")
	if end != "" {
		index := "0u"
		if end == "last" {
			index = fmt.Sprintf("arrayLength(&in%d) - 1u", inputs[0])
		}
		fmt.Fprintf(s, "@compute @workgroup_size(1) fn main() { dst[0] = loadWord(%s); }\n`)", index)
		return
	}
	if reduce {
		s.WriteString("var<workgroup> tile: array<u32, 64>;\n")
	}
	s.WriteString(`@compute @workgroup_size(64) fn main(@builtin(workgroup_id) group: vec3u,
    @builtin(num_workgroups) grid: vec3u, @builtin(local_invocation_index) lane: u32) {
  let block = group.y * grid.x + group.x;
  let base = 64u * block;
  let i = base + lane;
`)
	fmt.Fprintf(s, "  let n = arrayLength(&in%d);\n", inputs[0])
	if reduce {
		fmt.Fprintf(s, `  if (i < n) { tile[lane] = loadWord(i); }
  for (var d = 1u; d < 64u; d *= 2u) {
    workgroupBarrier();
    if (lane %% (2u * d) == 0u && i + d < n) {
      tile[lane] = op%d(tile[lane], tile[lane + d]);
    }
  }
  if (lane == 0u && base < n) { dst[block] = tile[0]; }
`, n.Site)
	} else {
		s.WriteString("  if (i < n) { dst[i] = loadWord(i); }\n")
	}
	s.WriteString("}\n`)")
}

// An ancestor's pure expression can be materialized in several events.
func fieldName(g program.Graph, event, id int) string {
	if g.Nodes[id].Op == program.Field {
		return fmt.Sprintf("part%d_%d", event, id)
	}
	return fmt.Sprintf("field%d", id)
}

// Each dispatch helper serves only the targets its call sites use. Private
// consumers bind the issued buffer directly. Only a store publishes a receipt.
type fieldTargets uint8

const (
	privateField fieldTargets = 1 << iota
	storedField
)

func (t fieldTargets) begin(p fragments, arity string) fragments {
	if t&storedField != 0 {
		p = append(p, ", destination")
	}
	p = append(p, ") {\n")
	if t == privateField|storedField {
		// A missing store input still passes an explicit undefined.
		p = append(p, "    const store = arguments.length === ", arity, ";\n")
	}
	return append(p, "    let buffer;\n    const ready = checked(() => {\n")
}

func (t fieldTargets) onStore(p fragments, indent, statement string) fragments {
	switch t {
	case privateField:
		return p
	case storedField:
		return append(p, indent, statement, "\n")
	default:
		return append(p, indent, "if (store) ", statement, "\n")
	}
}

// Publish the buffer only after submission. Until then the finally block
// must also release the tentative output on failure.
func (t fieldTargets) finish(p fragments, cleanup string) fragments {
	p = append(p, `        device.queue.submit([encoder.finish()]);
        buffer = output;
`)
	p = t.onStore(p, "        ", "return [destination];")
	p = append(p, "      } finally {\n", cleanup, "      }\n    });\n")
	switch t {
	case privateField:
		return append(p, "    return {buffer, ready};\n  }\n\n")
	case storedField:
		return append(p, "    return ready;\n  }\n\n")
	default:
		return append(p, "    return store ? ready : {buffer, ready};\n  }\n\n")
	}
}

const checkDestination = `  function checkDestination(destination, bytes, label) {
    if (!destination || destination.size < bytes ||
        !(destination.usage & GPUBufferUsage.STORAGE) || destination.mapState !== "unmapped")
      throw new RangeError("invalid field binding for " + label +
        " (expected unmapped STORAGE buffer of at least " + bytes + " bytes)");
  }

`

const dispatchBlocks = `  // The shader flattens group IDs using the dispatched width. Fill the
  // fewest rows that fit, then shorten them to leave less than one
  // column of padding across the grid.
  function dispatchBlocks(encoder, pipeline, entries, count, limit) {
    const group = device.createBindGroup({layout: pipeline.getBindGroupLayout(0), entries});
    const pass = encoder.beginComputePass();
    pass.setPipeline(pipeline);
    pass.setBindGroup(0, group);
    if (count <= limit) {
      pass.dispatchWorkgroups(count);
    } else {
      const rows = Math.ceil(count / limit);
      pass.dispatchWorkgroups(Math.ceil(count / rows), rows);
    }
    pass.end();
  }

`

func (f features) fieldRuntime(p fragments) fragments {
	t := f.Field
	p = append(p, `  // Each reduction level reads only the preceding prefix. Two decreasing
  // scratch buffers suffice for any depth.
  function field(first, tree, sources`)
	p = t.begin(p, "4")
	p = append(p, `      let current, spare;
      try {
        const limits = device.limits;
        const bytes = sources[0].size;
        if (bytes > limits.maxStorageBufferBindingSize || bytes > limits.maxBufferSize) {
          throw new RangeError("field exceeds device limits for " + first.label + " (" + bytes + " bytes)");
        }
`)
	p = t.onStore(p, "        ", "checkDestination(destination, tree ? 4 : bytes, first.label);")
	p = append(p, `        const limit = limits.maxComputeWorkgroupsPerDimension;
        let n = bytes / 4;
        let count = `)
	if f.Endpoint {
		// True denotes a single projection dispatch. The input binding
		// still spans the whole field for global indices and arrayLength.
		p = append(p, "tree === true ? 1 : ")
	}
	size := "n * 4"
	if f.Parameters {
		// Only the first level can include a parameter buffer. Later
		// levels reuse a larger scratch buffer with a shrinking extent.
		size = "pipeline === first ? buffer.size : n * 4"
	}
	p = append(p, `Math.ceil(n / 64);
        if (count > limit * limit) throw new RangeError("field grid exceeds device limits for " + first.label);
        const encoder = device.createCommandEncoder();
        let pipeline = first, output;
        for (;;) {
`)
	indent := "          "
	if t&storedField != 0 {
		p = append(p, "          output = destination;\n          if (")
		if t&privateField != 0 {
			p = append(p, "!store || ")
		}
		p = append(p, "tree && count > 1) {\n")
		indent = "            "
	}
	p = append(p, indent, "output = spare ?? device.createBuffer({size: tree ? count * 4 : bytes, usage: GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_SRC});\n",
		indent, "spare = current;\n", indent, "current = output;\n")
	if t&storedField != 0 {
		p = append(p, "          }\n")
	}
	p = append(p, `          const entries = sources.map((buffer, binding) => ({binding, resource: {buffer, size: `, size, `}}));
          entries.push({binding: entries.length, resource: {buffer: output, size: tree ? count * 4 : bytes}});
          dispatchBlocks(encoder, pipeline, entries, count, limit);
          if (!tree || count === 1) break;
          sources = [output];
          pipeline = tree;
          n = count;
          count = Math.ceil(n / 64);
        }
`)
	return t.finish(p, `        spare?.destroy();
        if (current !== buffer) current?.destroy();
`)
}
