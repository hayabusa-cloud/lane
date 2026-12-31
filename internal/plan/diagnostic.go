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

// Placement cannot make a pending handle ready on entry.
func checkReadiness(g program.Graph) error {
	for _, u := range g.Uses {
		if u.Now && g.Nodes[u.Node].Pending {
			return pendingNow(g, u)
		}
	}
	return nil
}

func pendingNow(g program.Graph, u program.Port) error {
	path, name := g.EventLabel(u.Event), program.Label(u.Name)
	if err := g.CheckTextureAccess(u.Event, u.Node); err != nil {
		return fmt.Errorf("%s: %s/%s: %w", u.At, path, name, err)
	}
	return fmt.Errorf("%s: %s/%s requires %s on the CPU at entry (Now)\n  The value from %s depends on %s and may still be pending.\n  %s",
		u.At, path, name, describe(g, u.Node),
		g.EventLabel(g.Nodes[u.Node].Event), pendingCause(g, u.Node), readyAdvice(g, u))
}

// Follow one pending operand at a time. This runs before placement, so
// report the declared dependency without predicting a particular transfer.
func pendingCause(g program.Graph, i int) string {
	for {
		n := &g.Nodes[i]
		switch {
		case n.Op == program.Source:
			return "GPU input " + g.OperandLabel(i)
		case n.Op == program.Index:
			field := g.OperandLabel(n.From)
			src := &g.Nodes[n.From]
			if src.Bulk == "" {
				return fmt.Sprintf("the word selected from %s in %s", field, g.EventLabel(n.Event))
			}
			if src.Event == n.Event {
				return "the word selected from " + field
			}
			return fmt.Sprintf("the word selected in %s from %s", g.EventLabel(n.Event), field)
		case n.Op == program.Scalar && n.Place == program.GPU:
			if k := n.Kernel; k != nil && k.At != "" {
				return fmt.Sprintf("GPU kernel %s at %s", k.Name, k.At)
			}
			return "a GPU kernel in " + g.EventLabel(n.Event)
		case g.Nodes[n.From].Pending:
			i = n.From
		default:
			i = n.Other
		}
	}
}

// A projection of the exact value is usable anywhere below its gate.
// Only a strict ancestor can supply a new requirement.
func readyAdvice(g program.Graph, u program.Port) string {
	owner := g.Nodes[u.Node].Event
	if u.Event == owner {
		return "Use Later, or create a child with After and pass its ready handle to Now in that child."
	}
	if e, ok := g.RequiringEvent(u.Event, u.Node); ok {
		return "Use the ready handle returned by Require or After for " + g.EventLabel(e) + "."
	}
	return "Use Later, or call Require on " + g.EventLabel(u.Event) + " and pass the returned handle to Now."
}

// Plan definitions and shared subexpressions both use v followed by a
// decimal node number. A name such as v01 cannot be a label.
func valueLabel(name string) bool {
	if len(name) < 2 || name[0] != 'v' || len(name) > 2 && name[1] == '0' {
		return false
	}
	for i := 1; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

// Keep a literal input such as "Scan(ids)" distinct from a call to Scan.
func inputOperand(name string) string {
	label := program.Label(name)
	if label != name || strings.ContainsAny(name, " (),") {
		return `"` + label + `"`
	}
	return name
}

func describe(g program.Graph, i int) string {
	// Count and print the source operands. The execution plan can share
	// one rank, but each Compact in the expression refers to its mask.
	other := func(n *program.Node) int {
		if n.Bulk == "Compact" && n.Pending {
			return g.Nodes[n.Other].From
		}
		return n.Other
	}
	// Count source references, including expressions that Len leaves
	// unevaluated. Those have no definition in the execution plan.
	uses := make(map[int]int)
	names := make(map[string]int)
	var count func(int)
	count = func(id int) {
		if id < 0 {
			return
		}
		uses[id]++
		if uses[id] > 1 {
			return
		}
		n := &g.Nodes[id]
		if n.Op == program.Source {
			names[n.Input]++
			return
		}
		count(n.From)
		count(other(n))
	}
	count(i)

	var s strings.Builder
	var write func(int)
	write = func(id int) {
		n := &g.Nodes[id]
		if n.Op == program.Source {
			name := n.Input
			if names[name] > 1 || valueLabel(name) {
				name = g.Path(n.Event) + "/" + name
			}
			s.WriteString(inputOperand(name))
			return
		}
		if uses[id] == 0 {
			fmt.Fprintf(&s, "v%d", id)
			return
		}
		shared := uses[id] > 1
		uses[id] = 0
		switch {
		case n.Op == program.Store:
			s.WriteString("Store")
		case n.Op == program.Length:
			s.WriteString("Len")
		case n.Op == program.Index:
			s.WriteString("At")
		case n.Op == program.Guard:
			s.WriteString("Require")
		case n.Bulk != "":
			s.WriteString(n.Bulk)
		case n.Indexed:
			s.WriteString("EachIndex")
		case n.Parameter:
			s.WriteString("EachWith")
		case n.Op == program.Field && n.Other >= 0:
			s.WriteString("Zip")
		case n.Op == program.Field:
			s.WriteString("Each")
		case n.Op == program.ReduceTree:
			s.WriteString("Reduce")
		case n.Kernel != nil:
			s.WriteString(n.Kernel.Name)
		default:
			fmt.Fprintf(&s, "v%d", id)
		}
		s.WriteByte('(')
		write(n.From)
		if operand := other(n); operand >= 0 {
			s.WriteString(", ")
			write(operand)
		}
		s.WriteByte(')')
		if shared {
			fmt.Fprintf(&s, " as v%d", id)
		}
	}
	write(i)
	return s.String()
}

// Follow the linked event tree. Sibling names are unique and a result
// belongs to exactly one event, even when local names repeat.
func qualified(g program.Graph, root, path string) *program.Port {
	if len(g.Events) == 0 || root != g.Events[0].Name {
		return nil
	}
	event := &g.Events[0]
	for {
		name, rest, more := strings.Cut(path, "/")
		if !more {
			for _, i := range event.Ports {
				if g.Uses[i].Name == name {
					return &g.Uses[i]
				}
			}
			return nil
		}
		child := slices.IndexFunc(event.Children, func(i int) bool { return g.Events[i].Name == name })
		if child < 0 {
			return nil
		}
		event = &g.Events[event.Children[child]]
		path = rest
	}
}

func lookup(g program.Graph, name string) (*program.Port, error) {
	if name == "" {
		return nil, nil
	}
	local := name
	root, path, full := strings.Cut(name, "/")
	if full {
		if u := qualified(g, root, path); u != nil {
			return u, nil
		}
		// A failed path can suggest a correction but cannot select a port.
		local = path[strings.LastIndexByte(path, '/')+1:]
	}

	var match *program.Port
	var choices []byte
	for i := range g.Uses {
		u := &g.Uses[i]
		if u.Name != local {
			continue
		}
		if match == nil {
			match = u
			continue
		}
		if full {
			return nil, fmt.Errorf("unknown result %q, multiple events declare %q", name, local)
		}
		if choices == nil {
			choices = strconv.AppendQuote(nil, g.Path(match.Event)+"/"+name)
		}
		choices = append(choices, " or "...)
		choices = strconv.AppendQuote(choices, g.Path(u.Event)+"/"+name)
	}
	switch {
	case match == nil:
		return nil, fmt.Errorf("unknown result %q", name)
	case full:
		return nil, fmt.Errorf("unknown result %q, use %q", name, g.Path(match.Event)+"/"+local)
	case choices != nil:
		return nil, fmt.Errorf("ambiguous result %q, use %s", name, choices)
	}
	return match, nil
}
