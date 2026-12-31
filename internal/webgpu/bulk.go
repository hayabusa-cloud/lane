// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"slices"
	"strings"

	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
)

// Keep a computed operand if another loop will read it. Two paths to
// the same word within one collective need only a shared local.
func (snapshots cpuSnapshots) shareOperands(g program.Graph, b plan.Batch) {
	// Publication already requires a snapshot, even before its first write.
	candidate := func(i int) bool {
		if !cpuPointwise(g, i) {
			return false
		}
		_, saved := snapshots[i]
		return !saved
	}
	start := slices.IndexFunc(b.Prefix, func(i int) bool {
		n := &g.Nodes[i]
		return n.Bulk != "" && (candidate(n.From) || candidate(n.Other))
	})
	if start < 0 {
		return
	}
	// Find direct operands reachable from a later whole-field read.
	// An endpoint can evaluate one word at its index.
	first := make(map[int]int)
	var read func(int)
	read = func(i int) {
		if _, seen := first[i]; seen || !snapshots.needsEval(g, i) {
			return
		}
		first[i] = 0
		for j := range g.Nodes[i].Dependencies {
			read(j)
		}
	}
	for _, ids := range [][]int{b.Snapshots, b.FieldUploads} {
		for _, i := range ids {
			read(i)
		}
	}
	required := len(snapshots)
	keep := func(i int) {
		if _, later := first[i]; later {
			snapshots[i] = false
		}
	}
	for pos, i := range slices.Backward(b.Prefix) {
		n := &g.Nodes[i]
		if n.Op == program.ReduceTree && n.Endpoint() == "" {
			read(n.From)
			continue
		}
		if n.Bulk == "" {
			continue
		}
		if n.Bulk == "Gather" && candidate(n.From) {
			// An address computed from the data needs both A[i] and A[y].
			keep(n.Other)
			read(n.Other)
			keep(n.From)
		} else {
			for j := range n.Dependencies {
				keep(j)
			}
		}
		// No earlier collective can request new storage. Earlier reads
		// matter only if they might fill a snapshot we just requested.
		if pos == start && len(snapshots) == required {
			return
		}
		for j := range n.Dependencies {
			read(j)
		}
	}

	// Replay reads in order. A saved field supplies all later loops
	// without reading its operands again. For an inline expression,
	// two distinct loops suffice to discover all sharing below it.
	loop := 0
	var visit func(int)
	visit = func(i int) {
		at, ok := first[i]
		if !ok || at == loop {
			return
		}
		if at == 0 {
			first[i] = loop
		} else {
			delete(first, i)
			if _, saved := snapshots[i]; saved {
				return
			}
		}
		for j := range g.Nodes[i].Dependencies {
			visit(j)
		}
	}
	for _, i := range b.Prefix {
		n := &g.Nodes[i]
		if n.Bulk == "" && (n.Op != program.ReduceTree || n.Endpoint() != "") {
			continue
		}
		loop++
		visit(n.From)
		if n.Bulk == "Gather" {
			loop++ // The data must be complete before the address loop.
		}
		visit(n.Other)
	}
	for _, i := range slices.Backward(b.Snapshots) {
		loop++
		visit(i)
		delete(first, i) // A publication always needs its own storage.
	}
	for _, i := range b.FieldUploads {
		loop++
		visit(i)
	}
	// Only fields without a second reader remain. The reverse walk
	// excluded inherited bindings, so these can only be local scratch.
	for i := range first {
		delete(snapshots, i)
	}
}

func cpuPointwise(g program.Graph, i int) bool {
	if i < 0 {
		return false
	}
	n := &g.Nodes[i]
	return n.Op == program.Field && !n.Pending && n.Bulk == ""
}

func (snapshots cpuSnapshots) needsEval(g program.Graph, i int) bool {
	return cpuPointwise(g, i) && !snapshots[i]
}

// A gather reads at the selected address, but each outstanding snapshot
// must be filled in order. Propagate both uses back through the word DAG.
func (snapshots cpuSnapshots) splitGather(g program.Graph, inputs, ops []int) (fullInputs, fullOps, pointInputs, pointOps []int) {
	// A chain above a saved field already forms two contiguous walks.
	// No other input can enter the selected part before the first join.
	for k, i := range slices.Backward(ops) {
		if _, required := snapshots[i]; required {
			return inputs, ops[:k+1], ops[k : k+1], ops[k+1:]
		}
		n := &g.Nodes[i]
		if n.Other >= 0 && !n.Parameter && n.From != n.Other {
			break
		}
	}

	const (
		full  = 1 // loop position
		point = 2 // selected address
	)
	root := ops[len(ops)-1]
	reads := make(map[int]byte, len(ops))
	reads[root] = point
	for _, i := range slices.Backward(ops) {
		use := reads[i]
		if _, required := snapshots[i]; required {
			// Once saved, the array can supply either position.
			use = full
		} else if use == full|point {
			// One complete pass evaluates the shared kernel only once.
			return inputs, ops, nil, nil
		}
		n := &g.Nodes[i]
		reads[n.From] |= use
		if n.Other >= 0 && !n.Parameter {
			reads[n.Other] |= use
		}
	}

	// Keep the topological order in both loops. Only the selected loop
	// needs new input bindings for the snapshots filled by the first.
	fullInputs, fullOps = inputs[:0], ops[:0]
	for _, i := range inputs {
		if reads[i]&full != 0 {
			fullInputs = append(fullInputs, i)
		}
		if reads[i]&point != 0 {
			pointInputs = append(pointInputs, i)
		}
	}
	for _, i := range ops {
		if _, required := snapshots[i]; required || reads[i] == full {
			fullOps = append(fullOps, i)
			if reads[i]&point != 0 {
				pointInputs = append(pointInputs, i)
			}
		} else {
			pointOps = append(pointOps, i)
		}
	}
	return fullInputs, fullOps, pointInputs, pointOps
}

func (snapshots cpuSnapshots) gatherData(s *strings.Builder, g program.Graph, root int, indent string) (inputs, ops []int) {
	inputs, ops = g.FieldOps(root, snapshots)
	// Immutable inputs already support random access. Only computed
	// fields can require a separate evaluation before selection.
	if slices.ContainsFunc(ops, snapshots.needsSave) {
		var fullInputs, fullOps []int
		fullInputs, fullOps, inputs, ops = snapshots.splitGather(g, inputs, ops)
		last := fullOps[len(fullOps)-1]
		snapshots[last] = false
		snapshots.materializeOps(s, g, last, fullInputs, fullOps, false, indent)
		if last == root {
			return nil, nil
		}
	}
	return inputs, ops
}

func cpuBulk(s *strings.Builder, p plan.Plan, snapshots cpuSnapshots, id int, indent string) {
	g := p.Graph
	n := g.Nodes[id]
	count := fieldLength(g, g.FieldOrigin(id))
	var pointInputs, pointOps []int
	left := snapshots.needsEval(g, n.From)
	if n.Bulk == "Gather" && left {
		pointInputs, pointOps = snapshots.gatherData(s, g, n.From, indent)
		left = false
	}
	// Walk both computed arguments together. A plain data array can
	// stay behind the mask test when only the mask needs computation.
	right := snapshots.needsEval(g, n.Other)
	var inputs, ops []int
	switch {
	case left && right:
		inputs, ops = g.FieldOps(id, snapshots)
		ops = ops[:len(ops)-1] // The collective itself follows the pointwise code.
	case left:
		inputs, ops = g.FieldOps(n.From, snapshots)
	case right:
		inputs, ops = g.FieldOps(n.Other, snapshots)
	}
	loop := snapshots.loop(inputs, ops)
	loop.declare(s, count, indent)
	word := func(i int, computed bool) string {
		if computed || slices.Contains(inputs, i) {
			return fmt.Sprintf("w%d", i)
		}
		return snapshots.array(i) + "[i]"
	}
	src, reuse := p.Reuse(id)
	if reuse {
		fmt.Fprintf(s, "%sconst v%d = snapshot%d, snapshot%d = v%d;\n", indent, id, src, id, id)
	} else {
		fmt.Fprintf(s, "%sconst v%d = new Uint32Array(%s), snapshot%d = v%d;\n", indent, id, count, id, id)
	}
	// An in-place compaction leaves old words beyond the packed prefix.
	clearTail := reuse && n.Bulk == "Compact"
	if clearTail {
		fmt.Fprintf(s, "%[1]slet used%[2]d = 0;\n%[1]sfor (let i = 0; i < v%[2]d.length; i++) {\n", indent, id)
	} else {
		fmt.Fprintf(s, "%sfor (let i = 0, sum = 0; i < v%d.length; i++) {\n", indent, id)
	}
	loop.words(s, g, indent+"  ")
	if n.Other >= 0 {
		fmt.Fprintf(s, "%s  const y = %s;\n", indent, word(n.Other, right))
	}
	// Identical operands share the word captured before any overwrite.
	x := "y"
	if n.From != n.Other && n.Bulk != "Gather" {
		x = word(n.From, left)
	}
	switch n.Bulk {
	case "Scan":
		fmt.Fprintf(s, "%s  sum = v%d[i] = (sum + %s) >>> 0;\n", indent, id, x)
	case "Rank":
		fmt.Fprintf(s, "%s  v%d[i] = sum += %s !== 0;\n", indent, id, x)
	case "Gather":
		if len(pointOps) == 0 {
			fmt.Fprintf(s, "%s  v%d[i] = y < v%d.length ? %s[y] : 0;\n", indent, id, id, snapshots.array(n.From))
			break
		}
		fmt.Fprintf(s, "%s  if (y < v%d.length) {\n", indent, id)
		snapshots.at(indent+"    ", 'y').write(s, g, pointInputs, pointOps)
		fmt.Fprintf(s, "%s    v%d[i] = w%d;\n%s  }", indent, id, n.From, indent)
		if reuse {
			fmt.Fprintf(s, " else v%d[i] = 0;", id)
		}
		s.WriteByte('\n')
	case "ScatterMax":
		fmt.Fprintf(s, "%s  if (y < v%d.length) v%d[y] = Math.max(v%d[y], %s);\n", indent, id, id, id, x)
	case "Compact":
		if clearTail {
			fmt.Fprintf(s, "%s  if (y !== 0) v%[2]d[used%[2]d++] = %[3]s;\n", indent, id, x)
		} else {
			fmt.Fprintf(s, "%s  if (y !== 0) v%d[sum++] = %s;\n", indent, id, x)
		}
	}
	fmt.Fprintf(s, "%s}\n", indent)
	loop.finish()
	if clearTail {
		s.WriteString(indent)
		fmt.Fprintf(s, "v%[1]d.fill(0, used%[1]d);\n", id)
	}
	snapshots[id] = true
}

const groupIndex = `@compute @workgroup_size(64) fn main(@builtin(workgroup_id) group: vec3u,
    @builtin(num_workgroups) grid: vec3u, @builtin(local_invocation_index) lane: u32) {
  let block = group.y * grid.x + group.x;
  let i = block * 64u + lane;
`

// A private result starts at zero. A direct store must also overwrite
// missing gather entries and the unoccupied suffix of a compaction.
func bulkPipeline(setup *pipelines, g program.Graph, event int, pass plan.FieldPass, params parameterSlots) {
	id := pass.Output
	n := g.Nodes[pass.Root]
	s := setup.begin(fieldName(g, event, id), pass.Label(g, event, false), pass.Bindings(g), 4*max(1, len(params)))
	t := "u32"
	if n.Bulk == "ScatterMax" {
		t = "atomic<u32>"
	}
	fieldBuffers(s, pass.Inputs, params, t)
	ops := pass.Ops[:len(pass.Ops)-1]
	if len(ops) != 0 {
		kernels(s, g, ops)
	}
	s.WriteString(groupIndex)
	s.WriteString("  let n = arrayLength(&dst);\n  if (i >= n) { return; }\n")
	// A known scatter address can rule out a write before loading data.
	direct := slices.Contains(pass.Inputs, n.Other)
	if direct {
		fmt.Fprintf(s, "  let w%d = in%d[i];\n", n.Other, n.Other)
		if n.Bulk == "ScatterMax" {
			fmt.Fprintf(s, "  if (w%d >= n) { return; }\n", n.Other)
		}
	}
	// Pad the tail independently. Only a selected invocation needs
	// the data expression, evaluated at its original global index.
	if n.Bulk == "Compact" {
		if id != pass.Root {
			fmt.Fprintf(s, "  if (i >= in%d[n-1u]) { dst[i] = 0u; }\n", n.Other)
		}
		fmt.Fprintf(s, `  var before = 0u;
  if (i > 0u) { before = in%[1]d[i-1u]; }
  if (w%[1]d <= before) { return; }
`, n.Other)
	}
	// A gather reads its data at j. Load it at i as well only if a
	// pointwise operation uses that same binding to form the address.
	for _, input := range pass.Inputs {
		if input == n.Other {
			continue
		}
		if n.Bulk == "Gather" && input == n.From &&
			!slices.ContainsFunc(ops, func(i int) bool {
				return g.Nodes[i].From == input || g.Nodes[i].Other == input
			}) {
			continue
		}
		fmt.Fprintf(s, "  let w%d = in%d[i];\n", input, input)
	}
	shaderWords(s, g, nil, ops, params)
	switch n.Bulk {
	case "Gather":
		fmt.Fprintf(s, "  let j = w%d;\n  if (j < n) { dst[i] = in%d[j]; }", n.Other, n.From)
		if id != pass.Root {
			s.WriteString(" else { dst[i] = 0u; }")
		}
		s.WriteByte('\n')
	case "ScatterMax":
		if !direct {
			fmt.Fprintf(s, "  if (w%d >= n) { return; }\n", n.Other)
		}
		fmt.Fprintf(s, "  atomicMax(&dst[w%d], w%d);\n", n.Other, n.From)
	case "Compact":
		fmt.Fprintf(s, "  dst[before] = w%d;\n", n.From)
	}
	s.WriteString("}\n`)")
}

func prefixPipeline(setup *pipelines, g program.Graph, name string, pass plan.FieldPass, params parameterSlots) {
	n := pass.Bindings(g)
	s := setup.begin(name, name, n, 4*max(1, len(params)))
	fieldBuffers(s, pass.Inputs, params, "u32")
	fmt.Fprintf(s, "@group(0) @binding(%d) var<storage, read_write> totals: array<u32>;\n", n-1)
	ops := pass.Ops[:len(pass.Ops)-1]
	kernels(s, g, ops)
	s.WriteString("fn loadWord(i: u32) -> u32 {\n")
	shaderWords(s, g, pass.Inputs, ops, params)
	fmt.Fprintf(s, "  return w%d;\n}\n", g.Nodes[pass.Root].From)
	scanBody(s, "loadWord(i)", pass.Collective(g) == "Rank")
}

// Each tile contributes one total, including an odd tail. Inactive lanes
// contribute zero even if a fused operation maps zero to a nonzero word.
func scanBody(s *strings.Builder, load string, rank bool) {
	s.WriteString(`
var<workgroup> tile: array<u32,64>;
` + groupIndex + `  let n = arrayLength(&dst);
  var value = 0u;
  if (i < n) { value = `)
	s.WriteString(load)
	s.WriteString("; }\n")
	if rank {
		s.WriteString("  value = select(0u, 1u, value != 0u);\n")
	}
	s.WriteString(`  tile[lane] = value;
  for (var step = 1u; step < 64u; step *= 2u) {
    workgroupBarrier();
    if (lane >= step) { value += tile[lane - step]; }
    workgroupBarrier();
    tile[lane] = value;
  }
  if (i < n) { dst[i] = value; }
  if (lane == 63u && block < arrayLength(&totals)) { totals[block] = value; }
}
` + "`)")
}

func scanPipelines(setup *pipelines) {
	// Each invocation consumes its own private block total once. The
	// parent needs only the resulting prefixes, so update them in place.
	s := setup.begin("scanBlocks", plan.ScanBlocksLabel, 2, 4)
	s.WriteString(`@group(0) @binding(0) var<storage,read_write> dst: array<u32>;
@group(0) @binding(1) var<storage,read_write> totals: array<u32>;
`)
	scanBody(s, "dst[i]", false)
	s = setup.begin("addPrefix", plan.ScanOffsetsLabel, 2, 4)
	s.WriteString(`@group(0) @binding(0) var<storage,read_write> dst: array<u32>;
@group(0) @binding(1) var<storage,read> prefix: array<u32>;
` + groupIndex + `  if (block != 0u && i < arrayLength(&dst)) { dst[i] += prefix[block-1u]; }
}
` + "`)")
}

func (t fieldTargets) scanRuntime(p fragments) fragments {
	p = append(p, "  function scan(label, first, sum, add, sources")
	p = t.begin(p, "6")
	p = append(p, `      const limits = device.limits;
      const bytes = sources[0].size;
      if (bytes > limits.maxStorageBufferBindingSize || bytes > limits.maxBufferSize)
        throw new RangeError("scan exceeds device limits for " + label + " (" + bytes + " bytes)");
`)
	p = t.onStore(p, "      ", "checkDestination(destination, bytes, label);")
	p = append(p, `      // Later levels shrink. Offset dispatches reuse the same grids.
      const limit = limits.maxComputeWorkgroupsPerDimension;
      const blocks = Math.ceil(bytes / (4 * 64));
      if (blocks > limit * limit) throw new RangeError("scan grid exceeds device limits for " + label);
      const scratch = [];
      try {
        const encoder = device.createCommandEncoder();
        function alloc(n) {
          const b = device.createBuffer({size:4*n, usage:GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_SRC});
          scratch.push(b);
          return b;
        }
        function entry(buffer, binding) {
          return {binding, resource:{buffer, size:`)
	if t&storedField != 0 {
		p = append(p, "buffer === destination ? bytes : ")
	}
	p = append(p, `buffer.size}};
        }
        function dispatch(pipeline, count, dst, totals, inputs) {
          const n = inputs ? inputs.length : 0;
          const entries = new Array(n+2);
          for (let i = 0; i < n; i++) entries[i] = entry(inputs[i],i);
          entries[n] = entry(dst,n);
          entries[n+1] = entry(totals,n+1);
          dispatchBlocks(encoder, pipeline, entries, count, limit);
        }
        function level(dst, count, inputs) {
          const totals = alloc(count);
          dispatch(inputs ? first : sum,count,dst,totals,inputs);
          if (count > 1) {
            level(totals, Math.ceil(count/64));
            dispatch(add,count,dst,totals);
          }
        }
`)
	switch t {
	case privateField:
		p = append(p, "        const output = alloc(bytes/4);\n")
	case storedField:
		p = append(p, "        const output = destination;\n")
	default:
		p = append(p, "        const output = store ? destination : alloc(bytes/4);\n")
	}
	p = append(p, "        level(output,blocks,sources);\n")
	return t.finish(p, "        for (const b of scratch) if (b !== buffer) b.destroy();\n")
}
