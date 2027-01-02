// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

func quoted(name string) string {
	// Most event and port names need no escaping. Keep JSON's escaping
	// for controls, Unicode, markup and string delimiters.
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < ' ' || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			b, _ := json.Marshal(name)
			return string(b)
		}
	}
	return `"` + name + `"`
}

// Write repeated source fragments directly. Formatting through an interface
// can allocate for each identifier and byte offset in a large handler.
func writeText(s *strings.Builder, parts ...string) {
	for _, part := range parts {
		s.WriteString(part)
	}
}

func writeNumber(s *strings.Builder, prefix string, n int) {
	var digits [20]byte
	s.WriteString(prefix)
	s.Write(strconv.AppendInt(digits[:0], int64(n), 10))
}

// Erase the capabilities the linked program never uses. In particular,
// a CPU-only application does not need a GPUDevice, and a selection-only
// application does not compile or dispatch an identity shader.
type features struct {
	Device, Pipeline, Endpoint bool
	Children, Gates, Done      bool
	Inputs, Outputs            bool
	Uploads, Stores            bool
	Reads, WordRead            readSources
	firstRead                  readSources // first kind when all packed jobs share a split
	readSplit                  int
	FloatUploads               bool
	optional                   submitGuards
	staged                     stageFeatures
	Field, Scan                fieldTargets
	FieldUploads               bool
	FieldReads                 fieldReads
	Parameters                 bool
	noResult, settle           bool
	ready, pending             delivery
}

// Direct jobs publish shader outputs, selected words, or store receipts.
// Only shader outputs need both a dispatch and a copy into the map.
func (f *features) hasDispatch() bool   { return f.Outputs || f.Stores }
func (f *features) hasReadback() bool   { return f.Outputs || f.Reads != 0 }
func (f *features) splitReadback() bool { return f.Outputs && f.Reads != 0 }

// Standalone and packed copies specialize their sources independently.
type readSources uint8

const (
	bufferReads readSources = 1 << iota
	textureReads
	mixedReads = bufferReads | textureReads
)

func readSource(g program.Graph, i int) readSources {
	n := &g.Nodes[i]
	if n.Op == program.Index && g.Nodes[n.From].Texture {
		return textureReads
	}
	return bufferReads
}

// A span covers positions in the selection list, excluding shader outputs.
// Each call to the shared copy loop starts at position zero.
type readSpan struct{ start, end int }

func (s *readSpan) include(i int) {
	if s.end == 0 || i < s.start {
		s.start = i
	}
	s.end = max(s.end, i+1)
}

func (f *features) taggedReads() bool {
	return f.Reads == mixedReads && f.firstRead == 0
}

// Select helpers independently for results ready on entry and results
// waiting for a publication. A module can have both kinds of Later.
type delivery struct{ used, single, grouped, copies, successors, take bool }

func (f *features) request(pending bool) *delivery {
	d := &f.ready
	if pending {
		d = &f.pending
	}
	d.used = true
	return d
}

// Only events with multiple delayed ports need a cancellation switch.
// A switch can select both kinds of request. Determine their calling
// conventions before emitting any event that shares those helpers.
func (f *features) groupRequests(g *program.Graph, ports []int) {
	if len(ports) < 2 || f.ready.grouped && f.pending.grouped {
		return
	}
	var first *delivery
	for _, i := range ports {
		u := &g.Uses[i]
		if u.Now {
			continue
		}
		d := f.request(g.Nodes[u.Node].Pending)
		if first == nil {
			first = d
			continue
		}
		first.grouped, d.grouped = true, true
		if f.ready.grouped && f.pending.grouped {
			return
		}
	}
}

// Limit outstanding creations per device setup. Emit the boundaries here
// so the browser needs no request queue or scheduling loop.
const pipelineBatchSize = 32

// Cancellation belongs to one create call, even when the device is shared.
// Check each successful wait before starting more work or returning open.
const checkSetup = "  signal?.throwIfAborted();\n"
const pipelineEnd = ";\n" + checkSetup

// Each batch binds names in request order, regardless of completion order.
type pipelines struct {
	serial bool
	ends   []int // byte offsets after full batches that have a successor
	names  []string
	code   *strings.Builder
}

func (p *pipelines) begin(name, label string, count, bytes int) *strings.Builder {
	if p.code == nil {
		p.code = new(strings.Builder)
		p.code.Grow(512)
	} else if p.serial {
		p.code.WriteString(pipelineEnd)
	} else if len(p.names)%pipelineBatchSize == 0 {
		p.ends = append(p.ends, p.code.Len())
	} else {
		p.code.WriteString(",\n    ")
	}
	if p.serial {
		fmt.Fprintf(p.code, "  const %s = await ", name)
	} else {
		p.names = append(p.names, name)
	}
	p.code.WriteString("gpu.pipeline(")
	p.code.WriteString(quoted(label))
	fmt.Fprintf(p.code, ", %d, %d, `\n", count, bytes)
	return p.code
}

func (p *pipelines) emit(parts fragments) fragments {
	if p.code == nil {
		return parts
	}
	code := p.code.String()
	if p.serial {
		return append(parts, code, pipelineEnd)
	}
	names, start := p.names, 0
	for _, end := range p.ends {
		parts = appendBatch(parts, names[:pipelineBatchSize], code[start:end])
		names, start = names[pipelineBatchSize:], end
	}
	return appendBatch(parts, names, code[start:])
}

func appendBatch(parts fragments, names []string, code string) fragments {
	if len(names) == 1 {
		return append(parts, "  const ", names[0], " = await ", code, pipelineEnd)
	}
	return append(parts, "  const [", strings.Join(names, ", "), "] = await Promise.all([\n    ", code, "\n  ])", pipelineEnd)
}

// Options affect module packaging and initialization, leaving placement intact.
type Options struct {
	ExportPlan      bool
	SerialPipelines bool
}

// Module emits lexical handlers. A CPU-only plan needs no GPUDevice.
func (o Options) Module(p plan.Plan) []byte {
	var s, code strings.Builder
	defs := newDefinitions(true)
	reducers := make(map[int]bool)
	var leafScans int
	var cpuFields bool
	var maxReadback int
	var buffers, textures readSpan
	h := handlers{plan: p, helpers: &code}
	h.owners.last, h.projected = p.Recipients()
	sizes := domains{parent: make(map[int]int), counts: make(map[int]int), inputs: new(program.FieldLists)}
	f := &h.features
	f.Children = len(p.Events) > 1
	for id, b := range p.Events {
		e := &p.Graph.Events[id]
		f.groupRequests(&p.Graph, e.Ports)
		f.Done = f.Done || needsDone(p, id)
		f.Parameters = f.Parameters || b.Parameters > 0
		f.FieldUploads = f.FieldUploads || len(b.FieldUploads) > 0 || b.Parameters > 0
		for _, i := range b.FieldReads {
			f.FieldReads |= h.owners.fieldRead(i)
		}
		if len(b.Memory) == 0 {
			f.Outputs = f.Outputs || len(b.Outputs) > 0
			f.Stores = f.Stores || len(b.Stores) > 0
			f.Uploads = f.Uploads || len(directUploads(b)) > 0
		} else if len(b.Stores) > 0 {
			// Earlier readbacks must leave room for this argument.
			f.staged.stores = true
		}
		if len(b.Reads) > 0 {
			maxReadback = max(maxReadback, b.DirectBytes())
			if wordRead(b) {
				f.WordRead |= readSource(p.Graph, b.Reads[0])
			} else {
				for pos, i := range b.Reads {
					source := readSource(p.Graph, i)
					f.Reads |= source
					if source == textureReads {
						textures.include(pos)
					} else {
						buffers.include(pos)
					}
				}
			}
		}
		f.Gates = f.Gates || len(e.Gates) != 0
		for _, ids := range [][]int{b.Prefix, b.Suffix, b.Snapshots, b.FieldUploads} {
			for _, i := range ids {
				defs.operator(&code, p.Graph, i)
			}
		}
		for _, i := range b.Prefix {
			n := &p.Graph.Nodes[i]
			if n.Op == program.Source && n.Shape == program.Words && n.Place == program.CPU {
				cpuFields = true
			}
			if n.Op == program.Guard && h.projected[i] == plan.GateCount {
				sizes.counts[i] = sizes.captureCount(p.Graph, p.Graph.FieldOrigin(n.From))
			}
			if n.Op == program.Length && id != 0 {
				for _, j := range n.Domain {
					if p.Graph.Nodes[j].Event != id {
						sizes.captureCount(p.Graph, j)
					}
				}
			}
			if n.Op != program.ReduceTree {
				continue
			}
			defs.operator(&code, p.Graph, n.From)
			if !n.Memo || n.Endpoint() != "" {
				continue
			}
			leafScans++
			if reducers[n.Site] {
				continue
			}
			if len(reducers) == 0 {
				code.WriteString(treeStorage)
			}
			treeUpdater(&code, n.Site)
			reducers[n.Site] = true
		}
	}
	h.owners.next = nextFields(p.Graph)
	// Disjoint spans admit the same split for every packed job.
	if f.Reads == mixedReads {
		switch {
		case textures.end <= buffers.start:
			f.firstRead, f.readSplit = textureReads, textures.end
		case buffers.end <= textures.start:
			f.firstRead, f.readSplit = bufferReads, buffers.end
		}
	}
	// Each leaf scan emits its own input loop. A timeline adds the
	// revision and reservation code once, across all carried inputs.
	size := code.Len() + 2048 + 1024*leafScans
	if len(p.Graph.Carry) != 0 {
		size += 4096
	}
	s.Grow(size)
	if cpuFields || len(h.owners.next) > 0 {
		// Read across realms even if a subclass shadows the accessors.
		// A timeline seed alone needs only the type check.
		s.WriteString(`const typedArray = Object.getPrototypeOf(Uint32Array.prototype);
const arrayType = Object.getOwnPropertyDescriptor(typedArray, Symbol.toStringTag).get;
`)
		if cpuFields {
			s.WriteString("const arrayLength = Object.getOwnPropertyDescriptor(typedArray, \"length\").get;\n")
		}
	}
	defs.writeFunctions(&s, code.String())
	s.WriteString("\nexport async function create(device, signal = undefined) {\n" + checkSetup)
	// All events use this device. Pipelines check their own storage bounds.
	if maxReadback > 0 {
		fmt.Fprintf(&s, "  if (device.limits.maxBufferSize < %d) throw new RangeError('readback exceeds device limits');\n", maxReadback)
	}
	setup := pipelines{serial: o.SerialPipelines}
	prefixes := make(map[string]bool)
	for i, b := range p.Events {
		var slots parameterSlots
		if b.Parameters != 0 {
			slots = make(parameterSlots, b.Parameters)
			for slot, id := range b.Uploads[:b.Parameters] {
				slots[id] = slot
			}
		}
		for _, pass := range b.Passes {
			var params parameterSlots
			if pass.UsesParameters(p.Graph) {
				params = slots
			}
			if name := pass.PrefixPipeline(p.Graph, i); name != "" {
				if !prefixes[name] {
					prefixPipeline(&setup, p.Graph, name, pass, params)
					prefixes[name] = true
				}
				continue
			}
			if pass.Collective(p.Graph) != "" {
				bulkPipeline(&setup, p.Graph, i, pass, params)
				continue
			}
			fieldPipeline(&setup, p.Graph, i, pass, params, false)
			if n := &p.Graph.Nodes[pass.Output]; n.Endpoint() != "" {
				f.Endpoint = true
			} else if n.Op == program.ReduceTree {
				fieldPipeline(&setup, p.Graph, i, pass, nil, true)
			}
		}
		if len(b.Stages) > 0 {
			stagePipelines(&setup, p, i)
			continue
		}
		if b.Bindings() == 0 {
			continue
		}
		dst := setup.begin("pipeline"+strconv.Itoa(i), p.Graph.Path(i), b.Bindings(), 4*max(1, len(b.Outputs), len(b.ScalarUploads())))
		shader(dst, p.Graph, b)
		dst.WriteString("`)")
	}
	if len(prefixes) > 0 {
		scanPipelines(&setup)
	}
	f.Pipeline = setup.code != nil
	f.Device = f.Pipeline || f.Reads != 0 || f.FieldReads != 0 || f.WordRead != 0
	if f.Device {
		s.WriteString("  const gpu = runtime(device);\n")
	}
	// Insert the pipeline declarations at assembly time without copying
	// their shader sources through the handler buffer.
	view := s.Len()
	// The kernel definitions are already in s. Reuse their builder for
	// module helpers that must not capture event state.
	code.Reset()
	if f.ready.grouped || f.pending.grouped {
		// Room for a short cancellation switch and a scalar decoder.
		code.Grow(320)
	}
	h.blocks = cpuStorage(&s, p)
	if len(p.Graph.Carry) > 0 {
		// Claim this frame before any getter can open another view.
		s.WriteString(`  return function view(frame = {}, inputs = frame) {
    const owner = opening?.frame === frame ? opening : undefined;
    if (owner) opening = undefined;
`)
		if len(h.owners.next) > 0 {
			s.WriteString("    const fields = owner?.fields;\n")
		}
	} else {
		s.WriteString("  return function view(inputs = {}) {\n")
	}
	h.event(&s, sizes, make(cpuSnapshots), 0, 0, "    ")
	if len(p.Graph.Carry) > 0 {
		// A tracing wrapper can throw before returning this view to advance.
		s.WriteString("    if (owner) owner.view = root;\n    return root;\n")
	}
	s.WriteString("  };\n}\n")
	timeline(&s, p, h.owners)
	if o.ExportPlan {
		// An unfiltered explanation needs no result lookup. Keep it outside
		// create so every device and occurrence shares the same constant.
		trace, _ := p.Explain("")
		s.WriteString("\nexport const plan = ")
		s.WriteString(quoted(trace))
		s.WriteString(";\n")
	}
	js := s.String()
	return f.module(code.String(), js[:view], &setup, h.lifted, js[view:])
}
