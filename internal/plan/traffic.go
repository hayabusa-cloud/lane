// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package plan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// CheckSummary reports the linked declarations and their planned traffic.
func (p Plan) CheckSummary() string {
	events, results := len(p.Graph.Events), len(p.Graph.Uses)
	var s strings.Builder
	fmt.Fprintf(&s, "checked %d event%s, %d result%s, ", events, plural(events), results, plural(results))
	p.writeTraffic(&s)
	return s.String()
}

func (b Batch) summary(s *strings.Builder, path string) {
	bindings := max(b.FieldBindings, b.Bindings())
	fmt.Fprintf(s, "%s: upload %s bytes, read back %s bytes, %d storage binding%s\n", path,
		payload(4*len(b.Uploads), b.FieldUploads), payload(b.Bytes(), b.FieldReads), bindings, plural(bindings))
	if len(b.Stages) == 0 {
		return
	}
	fmt.Fprintf(s, "  %d resident bytes", 4*len(b.Memory))
	if len(b.Reads) > 0 {
		fmt.Fprintf(s, ", %d bytes in separate copies", 4*len(b.Reads))
	}
	s.WriteByte('\n')
	for k, stage := range b.Stages {
		fmt.Fprintf(s, "  pass %d: storage bindings %d, read back %d bytes, ", k+1, stage.Bindings(), 4*len(stage.Outputs))
		stage.prerequisites(s)
		s.WriteByte('\n')
	}
}

// Placement prices scalar words, even when several share a single map.
// Runtime field extents contribute to the payload separately.
func (p Plan) writeTraffic(s *strings.Builder) {
	var fields []int
	for _, b := range p.Events {
		fields = append(fields, b.FieldUploads...)
		fields = append(fields, b.FieldReads...)
	}
	s.WriteString(payload(4*p.Words, fields))
	s.WriteString(" transfer bytes for one occurrence of each event")
	if p.Cost != p.Words {
		execution := p.Cost - p.Words
		fmt.Fprintf(s, ", placement cost %d (%d scalar word%s transferred + %d execution unit%s)",
			p.Cost, p.Words, plural(p.Words), execution, plural(execution))
	}
}

func payload(bytes int, fields []int) string {
	if len(fields) == 0 {
		return strconv.Itoa(bytes)
	}
	var s strings.Builder
	if bytes > 0 {
		s.WriteString(strconv.Itoa(bytes))
	}
	for _, id := range fields {
		if s.Len() > 0 {
			s.WriteString(" + ")
		}
		fmt.Fprintf(&s, "4*len(v%d)", id)
	}
	return s.String()
}

func (p Plan) fieldTraffic(s *strings.Builder, path string, event int, live, read, phases []bool, uploads map[[2]int]bool) {
	b := &p.Events[event]
	if len(b.FieldUploads)+len(b.FieldReads)+len(b.Passes) == 0 {
		return
	}
	// A shared submission needs every reduction feeding it to succeed.
	// Only the selected value's own dependencies contribute transfers.
	type use uint8
	const (
		shared use = iota + 1
		value
	)
	used := make(map[int]use)
	for _, i := range b.FieldReads {
		if read[i] {
			used[i] = value
		}
	}
	for _, i := range b.Fields {
		n := p.Graph.Nodes[i]
		root := b.FieldResult(p.Graph, i)
		if live[i] {
			used[root] = value
		} else if (n.Op == program.ReduceTree || n.Op == program.Index) && phases[p.phase(i)] {
			used[root] = max(used[root], shared)
		}
	}
	for _, pass := range slices.Backward(b.Passes) {
		if need := used[pass.Output]; need != 0 {
			for _, i := range pass.Inputs {
				used[i] = max(used[i], need)
			}
		}
	}
	for _, i := range b.FieldUploads {
		if used[i] == value {
			fmt.Fprintf(s, "  upload 4*len(v%d) bytes once per %s\n", i, path)
		}
	}
	for k, pass := range b.Passes {
		need := used[pass.Output]
		if need == 0 {
			continue
		}
		fmt.Fprintf(s, "  field pass %d: %s", k+1, program.Label(pass.Label(p.Graph, event, false)))
		prefix := pass.PrefixPipeline(p.Graph, event)
		if prefix != "" {
			fmt.Fprintf(s, " (pipeline %s)", prefix)
		}
		if need == shared {
			s.WriteString(" must succeed for this result\n")
			continue
		}
		if len(pass.Ops) > 0 {
			s.WriteString(", GPU computes")
			for _, id := range pass.Ops {
				fmt.Fprintf(s, " v%d", id)
				if n := &p.Graph.Nodes[id]; n.Parameter {
					uploads[[2]int{event, n.Other}] = true
				}
			}
		}
		op := pass.Collective(p.Graph)
		if op != "" && pass.Output != pass.Root {
			s.WriteString(" direct to destination")
		}
		n := len(pass.Inputs)
		fmt.Fprintf(s, "\n    %d storage bindings [", pass.Bindings(p.Graph))
		for slot, i := range pass.Inputs {
			fmt.Fprintf(s, "%d=v%d, ", slot, i)
		}
		if pass.UsesParameters(p.Graph) {
			fmt.Fprintf(s, "%d=parameters, ", n)
			n++
		}
		if prefix != "" {
			fmt.Fprintf(s, "%d=output, %d=block totals]\n", n, n+1)
			s.WriteString("    for multiple blocks, " + ScanBlocksLabel + " [0=current totals, 1=next totals]\n")
			s.WriteString("    then " + ScanOffsetsLabel + " [0=output, 1=block prefixes]\n")
			continue
		}
		fmt.Fprintf(s, "%d=output]\n", n)
		if n := &p.Graph.Nodes[pass.Output]; n.Endpoint() != "" {
			fmt.Fprintf(s, "    one invocation reads the %s word\n", n.Endpoint())
		} else if n.Op == program.ReduceTree {
			fmt.Fprintf(s, "    %s [0=previous level, 1=next level]\n", program.Label(pass.Label(p.Graph, event, true)))
		}
	}
	for _, i := range b.FieldReads {
		if read[i] {
			fmt.Fprintf(s, "  read back 4*len(v%d) bytes once per %s\n", i, path)
		}
	}
}
