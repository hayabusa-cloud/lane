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

// Staged events submit their reads separately. A direct dispatch instead
// packs selections after its outputs, even when there is only one selection.
func wordRead(b plan.Batch) bool {
	return len(b.Reads) == 1 && (len(b.Stages) > 0 || b.Bindings() == 0)
}

// Return the job that owns the staging buffer. Its result can reject earlier
// if a reduction supplying one of its words fails validation.
func (h *handlers) submit(s *strings.Builder, id, phase int, indent string, local []bool) string {
	p := h.plan
	g, b := p.Graph, p.Events[id]
	batch, pipe := "batch"+strconv.Itoa(id), ""
	switch {
	case phase > 0:
		stage := b.Stages[phase-1]
		b.Inputs, b.Stores, b.Reads = stage.Inputs, stage.Stores, nil
		batch, pipe = stageName(id, phase), fmt.Sprintf("pipe%d_%d", id, phase)
	case len(b.Stages) > 0:
		b = plan.Batch{Reads: b.Reads}
	case b.Bindings() > 0:
		pipe = "pipeline" + strconv.Itoa(id)
	}
	var deps prerequisites
	deps.roots(g, b, b.Inputs, b.Reads)
	if b.SharedParameters {
		deps.field(fmt.Sprintf("params%d", id))
	}
	job := batch
	if len(deps.ready) > 0 {
		job = "run_" + batch
	}
	fmt.Fprintf(s, "%sconst %s = ", indent, job)
	if len(deps.ready) > 0 {
		s.WriteString(deps.guard())
		s.WriteString(" && ")
	}
	if wordRead(b) {
		i := b.Reads[0]
		s.WriteString("gpu.readWord(")
		readArgs(s, g, b, i)
		if h.features.WordRead == mixedReads && readSource(g, i) == textureReads {
			s.WriteString(", true")
		}
	} else {
		h.batchCall(s, id, pipe, b)
	}
	s.WriteString(");\n")
	if len(deps.ready) > 0 {
		fmt.Fprintf(s, "%sconst %s = %s;\n", indent, batch, deps.join(job))
	}
	if local == nil || len(b.Stores) > 0 || job == batch && needsDone(p, id) {
		// Every store has a receipt. Cleanup observes the physical job.
		return job
	}
	// One subscription observes every slot in the shared map.
	for _, ids := range [][]int{b.Outputs, b.Reads} {
		for _, i := range ids {
			if local[i] {
				return job
			}
		}
	}
	// Failure may precede the first observer in a child.
	fmt.Fprintf(s, "%sbatch%d.catch(ignore);\n", indent, id)
	return job
}

func readArgs(s *strings.Builder, g program.Graph, b plan.Batch, i int) {
	n := &g.Nodes[i]
	if b.FieldResult(g, i) == i {
		writeNumber(s, "fieldResult", i)
		s.WriteString(".buffer, 0")
		return
	}
	if n.Op == program.ReduceTree || g.Nodes[n.From].Bulk != "" {
		writeNumber(s, "part", n.From)
		s.WriteString(".buffer")
	} else {
		writeNumber(s, "v", n.From)
	}
	switch {
	case n.Op != program.ReduceTree:
		writeNumber(s, ", v", n.Other)
	case n.Endpoint() == "first":
		s.WriteString(", 0")
	default:
		writeNumber(s, ", part", n.From)
		s.WriteString(".buffer.size / 4 - 1")
	}
}

// Bind external scalars and materialized roots to exactly one word.
// A private collective has the exact extent needed by WGSL arrayLength.
func inputEntries(s *strings.Builder, g program.Graph, b plan.Batch, inputs []int) {
	for i, j := range inputs {
		if i != 0 {
			s.WriteString(", ")
		}
		writeNumber(s, "{binding: ", i)
		s.WriteString(", resource: {buffer: ")
		s.WriteString(buffer(g, b, j))
		if g.Nodes[j].Bulk == "" {
			s.WriteString(", size: 4")
		}
		s.WriteString("}}")
	}
}

func storeArgs(s *strings.Builder, g program.Graph, b plan.Batch, stores []int) {
	s.WriteString(", [")
	for i, id := range stores {
		if i != 0 {
			s.WriteString(", ")
		}
		s.WriteString(buffer(g, b, id))
	}
	s.WriteByte(']')
}

// Only a shared parameter lets the dispatch borrow a prepared buffer.
func directUploads(b plan.Batch) []int {
	if b.SharedParameters {
		return nil
	}
	return b.ScalarUploads()
}

// Field parameters and direct scalar uploads use the same four-byte
// slots. The caller supplies either a local or an entry in values.
func uploadSlot(s *strings.Builder, shape program.Shape, slot int) {
	set := "  data.setUint32("
	if shape == program.Float {
		set = "  data.setFloat32("
	}
	writeNumber(s, set, 4*slot)
}

// Only a batch containing floats needs a specialized writer. It takes
// the same values array as the word loop and captures no occurrence.
func uploadWriter(s *strings.Builder, g program.Graph, event int, uploads []int) {
	fmt.Fprintf(s, "function pack%d(data, values) {\n", event)
	for slot, id := range uploads {
		uploadSlot(s, g.Nodes[id].Shape, slot)
		writeNumber(s, ", values[", slot)
		s.WriteString("], true);\n")
	}
	s.WriteString("}\n")
}

type readbackLayout struct {
	shapes string // one byte per mapped scalar, including selected words
	stores int    // receipts follow the mapped values
}

// Direct and staged copies both start at offset zero in the mapping.
// Share the decoder across occurrences, keeping each result array private.
func (h *handlers) decoder(outputs []int, reads, stores int) string {
	if len(outputs)+reads == 0 {
		return "null"
	}
	var shapes strings.Builder
	shapes.Grow(len(outputs) + reads)
	for _, id := range outputs {
		shapes.WriteByte(byte(h.plan.Graph.Nodes[id].Shape))
	}
	for range reads {
		shapes.WriteByte(byte(program.Word))
	}
	layout := readbackLayout{shapes.String(), stores}
	if name, ok := h.decoders[layout]; ok {
		return name
	}
	if h.decoders == nil {
		h.decoders = make(map[readbackLayout]string)
	}
	name := "unpack" + strconv.Itoa(len(h.decoders))
	h.decoders[layout] = name
	s := h.helpers
	writeText(s, "function ", name, "(data")
	if stores > 0 {
		s.WriteString(", stores")
	}
	s.WriteString(") { return [")
	for slot := range len(layout.shapes) {
		if slot != 0 {
			s.WriteString(", ")
		}
		decodeJS(s, program.Shape(layout.shapes[slot]), slot)
	}
	for i := range stores {
		writeNumber(s, ", stores[", i)
		s.WriteByte(']')
	}
	s.WriteString("]; }\n")
	return name
}

// The signature covers the whole module. A guard is needed only when
// a call reaching that operation omits its operand.
type submitGuards struct {
	pipeline, readback      bool // all direct calls
	output, stores, uploads bool // dispatches
	pack                    bool // uploads
}

func (h *handlers) batchCall(s *strings.Builder, event int, pipe string, b plan.Batch) {
	g, f := h.plan.Graph, &h.features
	uploads := directUploads(b)
	s.WriteString("gpu.submit(")
	if pipe != "" {
		f.Inputs = f.Inputs || len(b.Inputs) > 0 || b.SharedParameters
		f.optional.output = f.optional.output || len(b.Outputs) == 0
		f.optional.stores = f.optional.stores || len(b.Stores) == 0
		f.optional.uploads = f.optional.uploads || len(uploads) == 0
		s.WriteString(pipe)
		s.WriteString(", [")
		inputEntries(s, g, b, b.Inputs)
		if b.SharedParameters {
			if len(b.Inputs) > 0 {
				s.WriteString(", ")
			}
			fmt.Fprintf(s, "{binding: %d, resource: {buffer: params%d.buffer}}", len(b.Inputs), event)
		}
		s.WriteByte(']')
	} else if f.hasDispatch() {
		f.optional.pipeline = true
		s.WriteString("null, null")
	}
	if f.hasReadback() {
		size := b.Bytes()
		f.optional.readback = f.optional.readback || size == 0
		if f.hasDispatch() {
			s.WriteString(", ")
		}
		writeNumber(s, "", size)
		s.WriteString(", ")
		s.WriteString(h.decoder(b.Outputs, len(b.Reads), len(b.Stores)))
		if f.splitReadback() {
			writeNumber(s, ", ", 4*len(b.Outputs))
		}
	}

	// Visit only parameters in the signature. Defer writing null until
	// a later argument needs the skipped positions.
	gaps := 0
	argument := func(present bool) bool {
		if !present {
			gaps++
			return false
		}
		for range gaps {
			s.WriteString(", null")
		}
		gaps = 0
		return true
	}
	var pack bool
	if f.Uploads && argument(len(uploads) > 0) {
		s.WriteString(", [")
		for i, j := range uploads {
			if i > 0 {
				s.WriteString(", ")
			}
			writeNumber(s, "v", j)
			pack = pack || g.Nodes[j].Shape == program.Float
		}
		s.WriteByte(']')
	}
	if f.Reads != 0 && argument(len(b.Reads) > 0) {
		s.WriteString(", [")
		tagged := f.taggedReads()
		for i, j := range b.Reads {
			if i > 0 {
				s.WriteString(", ")
			}
			readArgs(s, g, b, j)
			if tagged {
				if readSource(g, j) == textureReads {
					s.WriteString(", 1")
				} else {
					s.WriteString(", 0")
				}
			}
		}
		s.WriteByte(']')
	}
	if f.Stores && argument(len(b.Stores) > 0) {
		storeArgs(s, g, b, b.Stores)
	}
	// The writer comes last, so earlier calls need no placeholder.
	if len(uploads) == 0 {
		return
	}
	if argument(pack) {
		f.FloatUploads = true
		uploadWriter(h.helpers, g, event, uploads)
		fmt.Fprintf(s, ", pack%d", event)
	} else {
		f.optional.pack = true
	}
}

// Track only the blocks present in this submit helper. Return the updated
// slice by value so the module's fragment array stays on the stack.
type submitCode struct {
	parts fragments
	depth int
}

func (c submitCode) line(parts ...string) submitCode {
	// The deepest line is inside bindDevice, submit, try, checked,
	// the pipeline guard and one binding guard.
	const prefix = "\n            "
	c.parts = append(c.parts, prefix[:1+2*c.depth])
	c.parts = append(c.parts, parts...)
	return c
}

func (c submitCode) guard(optional bool, name string) submitCode {
	if optional {
		c = c.line("if (", name, ") {")
		c.depth++
	}
	return c
}

func (c submitCode) endGuard(optional bool) submitCode {
	if optional {
		c.depth--
		c = c.line("}")
	}
	return c
}

const createStaging = "staging = device.createBuffer({ size, usage: GPUBufferUsage.COPY_DST | GPUBufferUsage.MAP_READ });"

func (f features) submit(p fragments) fragments {
	dispatch, readback := f.hasDispatch(), f.hasReadback()
	p = append(p, "  async function submit(")
	p = p.names([]featureName{
		{dispatch, "pipeline, entries"},
		{readback, "size, decode"},
		{f.splitReadback(), "prefix"},
		{f.Uploads, "uploads"},
		{f.Reads != 0, "reads"},
		{f.Stores, "stores"},
		{f.FloatUploads, "pack"},
	})
	c := submitCode{parts: append(p, ") {"), depth: 2}
	cleanup := readback || f.Uploads
	if cleanup {
		c = c.line("let ")
		c.parts = c.parts.names([]featureName{
			{f.Outputs, "output"},
			{readback, "staging"},
			{f.Uploads, "upload"},
		})
		c.parts = append(c.parts, ";")
		c = c.line("try {")
		c.depth++
	}
	c = c.line("await checked(() => {")
	c.depth++
	sizeGuard := ""
	if f.optional.readback {
		sizeGuard = "if (size) "
	}
	if f.Reads != 0 {
		c = c.line("const encoder = device.createCommandEncoder();")
		c = c.line(sizeGuard, createStaging)
	}
	if dispatch {
		c = c.guard(f.optional.pipeline, "pipeline")
		c = f.dispatch(c)
		c = c.endGuard(f.optional.pipeline)
	}
	if f.Reads != 0 {
		c.parts = f.copyReads(c.parts)
	}
	c = c.line("device.queue.submit([encoder.finish()]);")
	if readback {
		c = c.line(sizeGuard, "return staging.mapAsync(GPUMapMode.READ);")
	}
	c.depth--
	c = c.line("});")
	switch {
	case !readback:
		c = c.line("return stores;")
	case f.Stores:
		if f.optional.readback {
			c = c.line("if (!size) return stores;")
		}
		c = c.line("return decode(new DataView(staging.getMappedRange()), stores);")
	default:
		c = c.line("return decode(new DataView(staging.getMappedRange()));")
	}
	if cleanup {
		c.depth--
		c = c.line("} finally {")
		if readback {
			c = c.line("  // A validation error can arrive after mapAsync has succeeded.")
			c = c.line("  if (staging?.mapState === \"mapped\") staging.unmap();")
		}
		if f.Uploads {
			c = c.line("  if (upload?.mapState === \"mapped\") upload.unmap();")
			c = c.line("  upload?.destroy();")
		}
		if readback {
			c = c.line("  staging?.destroy();")
		}
		if f.Outputs {
			c = c.line("  output?.destroy();")
		}
		c = c.line("}")
	}
	return append(c.parts, "\n  }\n\n")
}

// Selections fill the map after the shader outputs. An empty suffix
// skips the loop even when the caller omits the flat list entirely.
func (f features) copyReads(p fragments) fragments {
	start, stride := "0", "2"
	if f.Outputs {
		start = "prefix"
	}
	if f.taggedReads() {
		stride = "3" // a source tag follows each field and index
	}
	p = append(p, "\n        for (let i = 0, offset = ", start, "; offset < size; i += ", stride, ", offset += 4) {\n")
	if f.Reads&textureReads != 0 {
		indent := "          "
		if f.Reads == mixedReads {
			switch f.firstRead {
			case textureReads:
				p = append(p, "          if (i < ", strconv.Itoa(2*f.readSplit), ") {\n")
			case bufferReads:
				p = append(p, "          if (i >= ", strconv.Itoa(2*f.readSplit), ") {\n")
			default:
				p = append(p, "          if (reads[i + 2]) {\n")
			}
			indent = "            "
		}
		p = append(p, indent, "const field = reads[i], index = reads[i + 1];\n")
		p = copyTexel(p, indent, "field", "{buffer:staging, offset}")
		if f.Reads == mixedReads {
			p = append(p, "            continue;\n          }\n")
		}
	}
	if f.Reads&bufferReads != 0 {
		p = append(p, "          encoder.copyBufferToBuffer(reads[i], 4 * reads[i + 1], staging, offset, 4);\n")
	}
	return append(p, "        }")
}

// Validate borrowed storage at its actual binding before it enters the group.
func (c submitCode) checkBuffer(role, binding string) submitCode {
	c = c.line("  if (!buffer || buffer.size < 4 || !(buffer.usage & GPUBufferUsage.STORAGE) ||")
	c = c.line(`      buffer.mapState !== "unmapped") {`)
	c = c.line(`    throw new TypeError("expected unmapped GPU storage `, role, ` at binding " + `, binding, ` + " in " + pipeline.label);`)
	c = c.line("  }")
	return c
}

// Match the shader's binding order. Validate the initial entries before
// appending the private buffers and store destinations.
func (f features) dispatch(c submitCode) submitCode {
	if f.Inputs {
		c = c.line("for (const {binding, resource: {buffer}} of entries) {")
		c = c.checkBuffer("input", "binding")
		c = c.line("}")
	}
	if f.Uploads {
		c = c.guard(f.optional.uploads, "uploads")
		c = c.line("upload = device.createBuffer({ size: uploads.length * 4,")
		c = c.line("  usage: GPUBufferUsage.STORAGE, mappedAtCreation: true });")
		c = c.line("const data = new DataView(upload.getMappedRange());")
		const words = "for (let i = 0; i < uploads.length; i++) data.setUint32(i * 4, uploads[i], true);"
		switch {
		case !f.FloatUploads:
			c = c.line(words)
		case f.optional.pack:
			c = c.line("if (pack) pack(data, uploads);")
			c = c.line("else ", words)
		default:
			c = c.line("pack(data, uploads);")
		}
		c = c.line("upload.unmap();")
		c = c.line("entries.push({ binding: entries.length, resource: { buffer: upload } });")
		c = c.endGuard(f.optional.uploads)
	}
	bytes, field := "size", "size"
	if f.splitReadback() {
		bytes, field = "prefix", "size: prefix"
	}
	if f.Outputs {
		c = c.guard(f.optional.output, bytes)
		c = c.line("output = device.createBuffer({ ", field, ", usage: GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_SRC });")
		if f.Reads == 0 {
			c = c.line(createStaging)
		}
		c = c.line("entries.push({ binding: entries.length, resource: { buffer: output } });")
		c = c.endGuard(f.optional.output)
	}
	if f.Stores {
		c = c.guard(f.optional.stores, "stores")
		c = c.line("for (const buffer of stores) {")
		c = c.checkBuffer("destination", "entries.length")
		c = c.line("  entries.push({ binding: entries.length, resource: { buffer, size: 4 } });")
		c = c.line("}")
		c = c.endGuard(f.optional.stores)
	}
	c = c.line("const group = device.createBindGroup({ layout: pipeline.getBindGroupLayout(0), entries });")
	if f.Reads == 0 {
		c = c.line("const encoder = device.createCommandEncoder();")
	}
	c = c.line("const pass = encoder.beginComputePass();")
	c = c.line("pass.setPipeline(pipeline);")
	c = c.line("pass.setBindGroup(0, group);")
	c = c.line("pass.dispatchWorkgroups(1);")
	c = c.line("pass.end();")
	if f.Outputs {
		guard := ""
		if f.optional.output {
			guard = "if (output) "
		}
		c = c.line(guard, "encoder.copyBufferToBuffer(output, 0, staging, 0, ", bytes, ");")
	}
	return c
}
