// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package program links cold declarations in construction order.
// Graph indices are local to a single invocation of Build.
package program

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Graph struct {
	Carry  []Binding `json:",omitempty"`
	Events []Trigger
	Nodes  []Node
	Uses   []Port
}

type Trigger struct {
	Name                   string
	Parent                 int
	Children, Nodes, Ports []int // membership in construction order
	Gates                  []int // unique projections, independent of ordinary uses

	// Native lookup uses negative child IDs, zero for inputs and
	// one-based result positions. The root (event zero) is never a child.
	names map[string]int
}

// ChildIndex looks up a direct child of parent during native replay.
func (g *Graph) ChildIndex(parent int, name string) (int, bool) {
	e := &g.Events[parent]
	if len(e.Children) == 1 {
		id := e.Children[0]
		return id, g.Events[id].Name == name
	}
	id := -e.names[name]
	return id, id > 0
}

// ResultIndex returns the result's position in this event's Ports.
func (e *Trigger) ResultIndex(name string) (int, bool) {
	i := e.names[name]
	return i - 1, i > 0
}

// Place constrains implementation. It does not imply CPU readiness.
type Place uint8

const (
	Auto Place = iota
	CPU
	GPU
)

type Op uint8

const (
	Source Op = iota
	Scalar
	Index
	Guard
	Store
	Field
	ReduceTree
	Length
)

type Shape uint8

const (
	Word Shape = iota
	Boolean
	Words
	Float
)

type Node struct {
	Bulk        string  `json:",omitempty"`
	Cost        *Cost   `json:",omitempty"`
	Kernel      *Kernel `json:"-"`
	Event       int
	Input       string
	From, Other int
	origin      int // field leaf or ^base, first count on a leaf, previous unresolved count on Length
	Site        int // source site during construction, shared kernel symbol after linking
	Op          Op
	Place       Place
	Shape       Shape
	Pending     bool
	Texture     bool `json:",omitempty"`
	Memo        bool `json:",omitempty"`
	Indexed     bool // field kernel takes the global index before its word
	Parameter   bool `json:",omitempty"` // Other is a ready scalar shared by all elements

	Domain []int                              `json:",omitempty"` // input and guard leaves compared by Len or a projected Zip
	Eval   func(any, any) any                 `json:"-"`
	Word   func(uint32, uint32) uint32        `json:"-"` // typed field kernels for reference loops
	Apply  func(dst, src []uint32, param any) `json:"-"`
}

// Dependencies yields each distinct input once, in argument order.
// A call such as Zip(f, x, x) reads x twice but is only one consumer.
// Length keeps the original expression in From and uses only leaf metadata.
func (n *Node) Dependencies(yield func(int) bool) {
	if n.Op == Length {
		for _, i := range n.Domain {
			if !yield(i) {
				return
			}
		}
		return
	}
	if n.From >= 0 && yield(n.From) && n.Other >= 0 && n.Other != n.From {
		yield(n.Other)
	}
}

func (n Node) HasKernel() bool {
	return n.Op == Scalar || n.Op == Field && n.Bulk == "" || n.Op == ReduceTree
}

func (n Node) GPUInput() bool { return n.Op == Source && n.Place == GPU }

// Kernel binds one operator site to a shared Go function.
type Kernel struct {
	Name, At string
	Entry    *Function
}

// Function is a vertex in the checked call graph. Each call names an
// element of Calls. Callees have smaller symbols than their callers.
type Function struct {
	Symbol int
	Calls  []*Function
	Params []Shape
	Result Shape
	Locals []Expr // A "guard" initializer binds its second operand only when the first is true.
	Body   Expr
}

type Expr struct {
	Shape Shape
	Op    string
	Ref   int // local or call index, or fixed shift count in [1, 31]
	Args  []Expr
}

type Port struct {
	Event, Node, Hops int
	Name, At          string
	Now               bool
}

type builder struct {
	Graph
	points  map[point]int
	ranks   map[[2]int]int      // declaring event and mask to inclusive rank
	gates   map[int]map[int]int // child to source to projection, during construction only
	lastLen int                 // last unresolved count, zero when none
}

// Event declares a trigger within one build.
type Event struct {
	b  *builder
	id int
}

// Value identifies a typed producer in the current build.
type Value[T any] struct {
	event Event
	id    int
	_     [0]func(T)
}

type diagnostic struct{ error }

func fail(at, format string, args ...any) {
	panic(diagnostic{fmt.Errorf("%s: %s", at, fmt.Sprintf(format, args...))})
}

func location(skip int) string {
	_, file, line, _ := runtime.Caller(skip + 1)
	return fmt.Sprintf("%s:%d", filepath.Base(file), line)
}

// Link runs trusted native construction. Only declaration errors become diagnostics.
func Link(build func(Event)) (g Graph, err error) {
	b := new(builder)
	defer func() {
		// Close all handles without retaining the graph through the builder.
		*b = builder{}
		if p := recover(); p != nil {
			if d, ok := p.(diagnostic); ok {
				err = d.error
				return
			}
			panic(p)
		}
	}()
	b.Events = []Trigger{{Name: "view", Parent: -1}}
	build(Event{b, 0})
	if len(b.Uses) == 0 {
		return Graph{}, fmt.Errorf("Build declares no CPU results or GPU stores")
	}
	if b.lastLen != 0 {
		b.linkLengths()
	}
	return b.Graph, nil
}

// Path returns the original names for lookup and device labels.
func (g Graph) Path(event int) string {
	if g.Events[event].Parent < 0 {
		return g.Events[event].Name
	}
	return eventPath(g.Events, event)
}

// Label displays a name or path on one line without surrounding quotes.
// Keep slashes intact so a parent's label is still a prefix of its child's.
func Label(name string) string {
	for _, r := range name {
		if r == '\\' || r == '"' || !strconv.IsPrint(r) {
			q := strconv.Quote(name)
			return q[1 : len(q)-1]
		}
	}
	return name
}

// EventLabel renders an event path for diagnostics and plan traces.
func (g Graph) EventLabel(event int) string {
	return Label(g.Path(event))
}

// OperandLabel identifies an input, a field bound at admission or a
// collective by its declaration, even when a child selects the word.
func (g Graph) OperandLabel(id int) string {
	return Label(g.operandName(id))
}

func (g Graph) operandName(id int) string {
	n := &g.Nodes[id]
	path := g.Path(n.Event)
	if n.Input != "" {
		return path + "/" + n.Input
	}
	if n.Op == Guard {
		src := &g.Nodes[n.From]
		if src.Input != "" {
			return fmt.Sprintf("%s/%s as v%d in %s", g.Path(src.Event), src.Input, id, path)
		}
		return fmt.Sprintf("v%d as v%d in %s", n.From, id, path)
	}
	return fmt.Sprintf("%s v%d in %s", n.Bulk, id, path)
}

// Parent links run from leaf to root. Fill one buffer from the end to
// avoid repeated concatenation or a stack of ancestors.
func eventPath(events []Trigger, event int) string {
	n := len(events[event].Name)
	for p := events[event].Parent; p >= 0; p = events[p].Parent {
		n += 1 + len(events[p].Name)
	}
	path := make([]byte, n)
	for {
		e := &events[event]
		n -= len(e.Name)
		copy(path[n:], e.Name)
		if e.Parent < 0 {
			return string(path)
		}
		n--
		path[n] = '/'
		event = e.Parent
	}
}

func (e Event) check(at string) {
	if e.b == nil || e.b.Events == nil {
		fail(at, "unbound event or closed build")
	}
}

// Check all premises before registering a name. Build can recover from
// a rejected declaration and continue constructing the same event.
func (e Event) checkName(name, at string) {
	e.check(at)
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "/\n\r\x00") || !utf8.ValidString(name) {
		fail(at, "invalid name %q in %s", name, e.b.EventLabel(e.id))
	}
	if _, exists := e.b.Events[e.id].names[name]; exists {
		fail(at, "duplicate name %q in %s", name, e.b.EventLabel(e.id))
	}
}

func (t *Trigger) register(name string, index int) {
	if t.names == nil {
		t.names = make(map[string]int)
	}
	t.names[name] = index
}

func (e Event) registerInput(name, at string) {
	e.checkName(name, at)
	e.b.Events[e.id].register(name, 0)
}

// Child declares a repeatable trigger bound to an occurrence of e.
func (e Event) Child(name string) Event {
	e.checkName(name, location(1))
	return e.child(name)
}

func (e Event) child(name string) Event {
	id := len(e.b.Events)
	parent := &e.b.Events[e.id]
	parent.register(name, -id)
	parent.Children = append(parent.Children, id)
	e.b.Events = append(e.b.Events, Trigger{Name: name, Parent: e.id})
	return Event{e.b, id}
}

// Derive readiness once in topological order. A projection across an
// admission boundary discharges a pending operand. Length uses only
// metadata. Whole fields and reductions follow their inputs. An indexed
// copy yields a CPU word.
func appendNode[T any](e Event, n Node) Value[T] {
	n.Event = e.id
	var zero T
	switch any(zero).(type) {
	case float32:
		n.Shape = Float
	case bool:
		n.Shape = Boolean
	case []uint32:
		n.Shape = Words
	default:
		n.Shape = Word
	}
	nodes := e.b.Nodes
	n.Pending = n.Place == GPU || n.Op != Guard && n.Op != Length &&
		(n.From >= 0 && nodes[n.From].Pending || n.Other >= 0 && nodes[n.Other].Pending)
	if n.Op == Field || n.Op == ReduceTree {
		n.Place = CPU
		if n.Pending {
			n.Place = GPU
		}
	}
	id := len(e.b.Nodes)
	e.b.Nodes = append(e.b.Nodes, n)
	e.b.BindFieldOrigin(id)
	t := &e.b.Events[e.id]
	t.Nodes = append(t.Nodes, id)
	return Value[T]{event: e, id: id}
}

func Input[T uint32 | bool | float32 | []uint32](e Event, name string, place Place) Value[T] {
	e.registerInput(name, location(2))
	return appendNode[T](e, Node{Op: Source, Input: name, From: -1, Other: -1, Place: place})
}

// Apply retains the original function for the independent Go reference.
func Apply[A, B uint32 | bool | float32](site int, place Place, f func(A) B, x Value[A]) Value[B] {
	x.event.check(location(2))
	return appendNode[B](x.event, Node{Op: Scalar, Site: site, From: x.id, Other: -1, Place: place,
		Eval: func(a, _ any) any { return f(a.(A)) }})
}

// An operand on an ancestor is captured by the deeper occurrence. Siblings
// supply no unique projection, even when their event names coincide.
func join(a, b Event, at string) Event {
	a.check(at)
	b.check(at)
	if a.b != b.b {
		fail(at, "operands belong to different builds")
	}
	if a.distance(b) >= 0 {
		return a
	}
	if b.distance(a) >= 0 {
		return b
	}
	fail(at, "cannot join %s and %s: expected one ancestor chain", a.b.EventLabel(a.id), a.b.EventLabel(b.id))
	return Event{}
}

func (e Event) distance(owner Event) int {
	for p, hops := e.id, 0; p >= 0; p, hops = e.b.Events[p].Parent, hops+1 {
		if p == owner.id {
			return hops
		}
	}
	return -1
}

func Apply2[A, B, C uint32 | bool | float32](site int, place Place, f func(A, B) C, x Value[A], y Value[B]) Value[C] {
	e := join(x.event, y.event, location(2))
	return appendNode[C](e, Node{Op: Scalar, Site: site, From: x.id, Other: y.id, Place: place,
		Eval: func(a, b any) any { return f(a.(A), b.(B)) }})
}

// bind returns the distance from e to the producer. A new child's
// strict ancestors are e and its ancestors, so check from e before
// registering the child and include its name in any path diagnostic.
func (e Event) bind(owner Event, name, at string, forChild bool) int {
	if owner.b == nil {
		fail(at, "%s: unbound value", Label(name))
	}
	if e.b != owner.b {
		fail(at, "%s: value belongs to another build", Label(name))
	}
	hops := e.distance(owner)
	if hops < 0 {
		path := e.b.EventLabel(e.id)
		name = Label(name)
		if forChild {
			path += "/" + name
		}
		fail(at, "%s at %s cannot bind producer at %s: expected this event or an ancestor", name, path, e.b.EventLabel(owner.id))
	}
	return hops
}

func After[T uint32 | bool | float32 | []uint32](parent Event, name string, x Value[T]) (Event, Value[T]) {
	at := location(2)
	parent.checkName(name, at)
	parent.bind(x.event, name, at, true)
	child := parent.child(name)
	return child, addGate(child, x)
}

func Require[T uint32 | bool | float32 | []uint32](child Event, x Value[T]) Value[T] {
	at := location(2)
	child.check(at)
	name := child.b.Events[child.id].Name
	if child.bind(x.event, name, at, false) == 0 {
		fail(at, "Require at %s needs a value from a strict ancestor", child.b.EventLabel(child.id))
	}
	index := child.gateIndex()
	gate, ok := index[x.id]
	if index == nil {
		gate = child.b.gate(child.id, x.id)
		ok = gate >= 0
	}
	if ok {
		return Value[T]{event: child, id: gate}
	}
	v := addGate(child, x)
	if index != nil {
		index[x.id] = v.id
	}
	return v
}

// Small children use the ordered list alone. Index a wider list once,
// including any initial After, and leave the index out of the linked graph.
func (e Event) gateIndex() map[int]int {
	gates := e.b.Events[e.id].Gates
	if len(gates) < 8 {
		return nil
	}
	if index := e.b.gates[e.id]; index != nil {
		return index
	}
	index := make(map[int]int, len(gates)+1)
	for _, gate := range gates {
		index[e.b.Nodes[gate].From] = gate
	}
	if e.b.gates == nil {
		e.b.gates = make(map[int]map[int]int)
	}
	e.b.gates[e.id] = index
	return index
}

func (g Graph) gate(event, source int) int {
	for _, id := range g.Events[event].Gates {
		if g.Nodes[id].From == source {
			return id
		}
	}
	return -1
}

// RequiringEvent finds the nearest ready projection of this exact source
// on the consumer's bound path. The original handle stays pending.
func (g Graph) RequiringEvent(event, source int) (int, bool) {
	for owner := g.Nodes[source].Event; event != owner; event = g.Events[event].Parent {
		if g.gate(event, source) >= 0 {
			return event, true
		}
	}
	return 0, false
}

func addGate[T any](e Event, x Value[T]) Value[T] {
	child := &e.b.Events[e.id]
	v := appendNode[T](e, Node{Op: Guard, From: x.id, Other: -1, Place: CPU})
	child.Gates = append(child.Gates, v.id)
	return v
}

func (e Event) port(p Port) int {
	t := &e.b.Events[e.id]
	t.register(p.Name, len(t.Ports)+1)
	id := len(e.b.Uses)
	t.Ports = append(t.Ports, id)
	p.Event = e.id
	e.b.Uses = append(e.b.Uses, p)
	return id
}

func Use[T any](e Event, name string, x Value[T], now bool) {
	at := location(2)
	e.checkName(name, at)
	hops := e.bind(x.event, name, at, false)
	e.port(Port{Node: x.id, Hops: hops, Name: name, At: at, Now: now})
}

// Output records a GPU consumer, with a separate receipt for its submission.
func Output[T uint32 | bool | float32 | []uint32](e Event, name string, x Value[T]) {
	at := location(2)
	e.checkName(name, at)
	e.bind(x.event, name, at, false)
	store(e, name, x, at)
}

func store[T any](e Event, name string, x Value[T], at string) int {
	v := appendNode[T](e, Node{Op: Store, Input: name, From: x.id, Other: -1, Place: GPU})
	return e.port(Port{Node: v.id, Name: name, At: at})
}
