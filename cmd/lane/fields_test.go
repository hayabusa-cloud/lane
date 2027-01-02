// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package main_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"code.hybscloud.com/iox"
	"code.hybscloud.com/lane"
	cli "code.hybscloud.com/lane/cmd/lane"
	"code.hybscloud.com/lane/examples/fields"
	"code.hybscloud.com/lane/examples/visibility"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/program"
)

func TestFieldReference(t *testing.T) {
	g, err := program.Link(fields.Build)
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{"base": []uint32{1, 2, 3}, "left": []uint32{1, 10, 10}, "right": []uint32{2, 4, 5}}
	view, err := host.Start(&g, inputs)
	if err != nil {
		t.Fatal(err)
	}
	request := map[string]any{"index": uint32(2)}
	if _, err = view.Child("inspect", request); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	probe, err := view.Child("probe", request)
	if err != nil {
		t.Fatal(err)
	}
	probe.Publish(nil)
	if v, err := probe.Result("original"); err != nil || v != uint32(3) {
		t.Fatal(v, err)
	}
	if v, err := probe.Result("sample"); err != nil || v != uint32(19) {
		t.Fatal(v, err)
	}
	if _, err := probe.Result("snapshot"); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	check := func(o *host.Occurrence, name string, want []uint32) []uint32 {
		t.Helper()
		v, err := o.Result(name)
		if err != nil || !slices.Equal(v.([]uint32), want) {
			t.Fatal(name, v, err)
		}
		return v.([]uint32)
	}
	delta := []uint32{0xffffffff, 6, 5}
	corrected := []uint32{0xffffffff, 21, 19}
	check(view, "changes", delta)[1] = 0
	view.Publish(nil)
	check(view, "words", corrected)[2] = 0
	check(view, "target", corrected)
	check(view, "offsets", delta)
	check(probe, "snapshot", corrected)
	inspect, err := view.Child("inspect", request)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := inspect.Result("sample"); err != nil || v != uint32(19) {
		t.Fatal(v, err)
	}
	if v, err := view.Result("sum"); err != nil || v != uint32(39) {
		t.Fatal(v, err)
	}

	layers := make(map[string]any)
	for i := range 8 {
		k := uint32(i)
		layers["layer"+strconv.Itoa(i)] = []uint32{k, k + 1, k + 2}
	}
	stack, err := view.Child("stack", layers)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := stack.Result("count"); err != nil || v != uint32(3) {
		t.Fatal(v, err)
	}
	if _, err := stack.Result("checksum"); err != iox.ErrWouldBlock {
		t.Fatal(err)
	}
	stack.Publish(nil)
	check(stack, "layers", []uint32{29, 38, 47})
	check(stack, "normalized", []uint32{29, 30, 31})
	if v, err := stack.Result("checksum"); err != nil || v != uint32(90) {
		t.Fatal(v, err)
	}

	raw, err := program.Link(func(v lane.Event) {
		x := lane.GPUInput[[]uint32](v, "raw")
		lane.Later(v, "result", x)
		lane.Store(v.Child("store"), "out", x)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(&raw, map[string]any{"raw": []uint32{}}); err == nil {
		t.Fatal("empty result")
	}
	xs := []uint32{2, 3}
	root, err := host.Start(&raw, map[string]any{"raw": xs})
	if err != nil {
		t.Fatal(err)
	}
	store, err := root.Child("store", nil)
	if err != nil {
		t.Fatal(err)
	}
	store.Publish(nil)
	check(store, "out", xs)
	failure := errors.New("mapping failed")
	root.Publish(failure)
	if _, err := root.Result("result"); err != failure {
		t.Fatal(err)
	}
}

func TestFieldReplay(t *testing.T) {
	dir := t.TempDir()
	script, err := filepath.Abs("testdata/fields.mjs")
	if err != nil {
		t.Fatal(err)
	}
	build := func(name, pkg string) {
		t.Helper()
		if err := cli.Run([]string{"build", "-o", filepath.Join(dir, name+".mjs"), pkg}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	build("fields", "../../examples/fields")
	build("parameters", "./testdata/parameters")
	build("visibility", "../../examples/visibility")
	js, err := os.ReadFile(filepath.Join(dir, "visibility.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"mapAsync", "gpu.submit(", "gpu.upload(", "copyBufferToBuffer(", "reduction tree for"} {
		if bytes.Contains(js, []byte(unwanted)) {
			t.Fatalf("indirect draw still uses %s", unwanted)
		}
	}
	var out bytes.Buffer
	if err := cli.Run([]string{"explain", "../../examples/visibility", "args"}, &out); err != nil ||
		!strings.Contains(out.String(), "one invocation reads the last word") || strings.Contains(out.String(), "reduction tree for") {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	if err := cli.Run([]string{"check", "../../examples/fields"}, &out); err != nil || !strings.Contains(out.String(), "12 + 4*len(v3) + 4*len(v5) + 4*len(v34)") {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	if err := cli.Run([]string{"explain", "../../examples/fields", "checksum"}, &out); err != nil || !strings.Contains(out.String(), "indexed pointwise baseline(index, v34)") {
		t.Fatal(out.String(), err)
	}
	application(t)
	const header = `package app
import "code.hybscloud.com/lane"
`
	// The count here has an independent failure domain, even though
	// successful draws agree with the shared rank in visibility.
	put(t, "app.go", header+`
func selected(x uint32) uint32 { if x != 0 { return 1 }; return 0 }
func add(a, b uint32) uint32 { return a + b }
func Build(v lane.Event) {
	x := lane.GPUInput[[]uint32](v, "ids")
	m := lane.GPUInput[[]uint32](v, "mask")
	lane.Store(v, "vertices", lane.Compact(x, m))
	lane.Store(v, "args", lane.Reduce(add, lane.Each(selected, m)))
}
`)
	build("independent", ".")
	put(t, "app.go", header+`
func sub(a, b uint32) uint32 { return a - b }
func Build(v lane.Event) {
	x := lane.GPUInput[[]uint32](v, "x")
	lane.Later(v, "root", lane.Reduce(sub, x))
	e := v.Child("save")
	lane.Store(e, "dst", lane.Reduce(sub, lane.GPUInput[[]uint32](e, "y")))
}
`)
	build("tree", ".")
	put(t, "app.go", header+`
func first(a, _ uint32) uint32 { return a }
func last(_, b uint32) uint32 { return b }
func Build(v lane.Event) {
	x := lane.GPUInput[[]uint32](v, "x")
	r := lane.Rank(x)
	lane.Later(v, "first", lane.Reduce(first, r))
	n := lane.Reduce(last, r)
	lane.Later(v, "last", n)
	confirm, count := lane.After(v, "confirm", n)
	lane.Now(confirm, "count", count)
	lane.Store(v, "prefix", r)
	raw := v.Child("raw")
	lane.Later(raw, "end", lane.Reduce(last, lane.GPUInput[[]uint32](raw, "data")))
}
`)
	build("endpoints", ".")
	out.Reset()
	if err := cli.Run([]string{"explain", ".", "last"}, &out); err != nil ||
		!strings.Contains(out.String(), "copy the last word of v1 directly") ||
		!strings.Contains(out.String(), "field pass 1: v1 of view (pipeline rank), GPU computes v1") ||
		strings.Contains(out.String(), "field pass 2:") {
		t.Fatal(out.String(), err)
	}
	put(t, "app.go", header+`
func min(x, y uint32) uint32 { return x ^ y }
func shadow(i, x uint32) uint32 { return min(i, max(x, 2, 5)) }
func add(x, y uint32) uint32 { return x+y }
func first(a, _ uint32) uint32 { return a }
func last(_, b uint32) uint32 { return b }
func identity(a uint32) uint32 { return max(a) }
func Build(v lane.Event) {
	m := lane.CPUInput[[]uint32](v, "mask")
	lane.Now(v, "raw", lane.Reduce(last, m))
	x := lane.EachIndex(shadow, m)
	lane.Now(v, "prefix", lane.Scan(x))
	lane.Now(v, "start", lane.Reduce(first, x))
	lane.Now(v, "end", lane.Reduce(last, x))
	lane.Now(v, "double", lane.Reduce(last, lane.Zip(add, x, x)))
	r := lane.Rank(lane.Each(identity, m))
	lane.Now(v, "rank", r)
	lane.Now(v, "count", lane.Reduce(last, r))
	lane.Now(v, "edge", lane.Reduce(last, lane.Zip(add, r, m)))
	child := v.Child("child")
	lane.Now(child, "kept", lane.Reduce(last, r))
	both := v.Child("both")
	other := lane.CPUInput[[]uint32](both, "other")
	lane.Now(both, "head", lane.Reduce(first, other))
	lane.Now(both, "input", other)
	y := lane.Zip(min, m, other)
	lane.Now(both, "prefix", lane.Scan(y))
	lane.Now(both, "last", lane.Reduce(last, y))
	lane.Now(both, "words", y)
}
`)
	build("ends", ".")
	js, err = os.ReadFile(filepath.Join(dir, "ends.mjs"))
	if err != nil || bytes.Contains(js, []byte("const roots =")) {
		t.Fatal("endpoint reduction still builds a CPU tree", err)
	}
	// The child also publishes its borrowed input and the Zip operand.
	// Its scan saves the Zip in the same loop.
	if bytes.Count(js, []byte("new Uint32Array(")) != 5 || bytes.Count(js, []byte("for (let i =")) != 3 {
		t.Error("expected three collective loops and two additional arrays for the published fields")
	}
	if bytes.Contains(js, []byte(" = (() =>")) || !bytes.Contains(js, []byte("(w2, w2)")) {
		t.Error("expected direct endpoint reads with one shared word for the doubled value")
	}
	out.Reset()
	if err := cli.Run([]string{"explain", "."}, &out); err != nil ||
		!strings.Contains(out.String(), "use the first word of v2") ||
		!strings.Contains(out.String(), "use the last word of v2") {
		t.Fatal(out.String(), err)
	}
	put(t, "app.go", header+`
func Build(v lane.Event){
	x:=lane.GPUInput[[]uint32](v,"data")
	lane.Later(v.Child("observe"),"raw",x)
	check:=v.Child("check").Child("size")
	lane.Now(check,"count",lane.Len(lane.Require(check,x)))
	accept,received:=lane.After(v,"accept",x)
	key:=lane.CPUInput[uint32](accept,"key")
	lane.Now(accept,"value",key)
	next,_:=lane.After(accept,"next",received)
	lane.Now(next,"echo",key)
	confirm,words:=lane.After(v,"confirm",x)
	lane.Now(confirm,"size",lane.Len(words))
	lane.Later(confirm,"copy",words)
	detail,again:=lane.After(confirm,"detail",words)
	lane.Now(detail,"now",again)
	lane.Later(detail,"original",words)
	count,bound:=lane.After(detail,"count",again)
	lane.Now(count,"size",lane.Len(bound))
	pair:=v.Child("pair")
	y:=lane.GPUInput[[]uint32](pair,"data")
	lane.Later(pair,"count",lane.Len(y))
	lane.Later(pair,"left",y)
	lane.Later(pair,"right",y)
	accepted,field:=lane.After(pair,"accepted",y)
	lane.Now(accepted,"size",lane.Len(field))
	late,original:=lane.After(pair.Child("inspect"),"late",y)
	lane.Now(late,"size",lane.Len(original))
	measure:=v.Child("measure")
	scan:=lane.Scan(lane.GPUInput[[]uint32](measure,"values"))
	ids:=lane.GPUInput[[]uint32](measure,"ids")
	join,extent:=lane.After(measure,"join",scan)
	lane.Now(join,"size",lane.Len(extent))
	lane.Now(join,"ids",lane.Require(join,ids))
}
`)
	build("raw", ".")
	put(t, "app.go", header+`
func combine(i, x uint32) uint32 { return i+x }
func Build(e lane.Event) {
	x := lane.GPUInput[[]uint32](e,"data")
	i := lane.CPUInput[uint32](e,"i")
	j := lane.CPUInput[uint32](e,"j")
	ranks := lane.Scan(x)
	v := lane.At(ranks,i)
	lane.Later(e,"first",v)
	lane.Later(e,"shifted",lane.At(lane.EachIndex(combine,ranks),i))
	lane.Later(e,"last",lane.At(ranks,j))
	confirm,ready := lane.After(e,"confirm",v)
	lane.Now(confirm,"id",ready)
	next := lane.Scan(lane.GPUInput[[]uint32](confirm,"next"))
	lane.Later(confirm,"all",next)
	lane.Later(confirm,"sibling",lane.At(next,lane.CPUInput[uint32](confirm,"k")))
}
`)
	build("select", ".")
	points, err := os.ReadFile(filepath.Join(dir, "select.mjs"))
	if err != nil || !bytes.Contains(points, []byte("gpu.pipeline(\"scan\"")) || bytes.Contains(points, []byte("gpu.pipeline(\"rank\"")) {
		t.Fatalf("unexpected prefix pipelines: %v", err)
	}
	put(t, "app.go", header+`
func Build(v lane.Event) {
	x := lane.GPUInput[[]uint32](v,"data")
	lane.Store(v,"prefix",lane.Scan(x))
}
`)
	build("scan", ".")
	direct, err := os.ReadFile(filepath.Join(dir, "scan.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, js := range [][]byte{points, direct} {
		if bytes.Contains(js, []byte("function field(")) {
			t.Fatal("scan-only program includes the general field runtime")
		}
	}
	put(t, "app.go", header+`
func sub(x,y uint32) uint32 { return x-y }
func Build(v lane.Event) {
	x := lane.GPUInput[[]uint32](v,"x")
	y := lane.GPUInput[[]uint32](v,"y")
	right := lane.EachIndex(sub,y)
	ranks := lane.Rank(lane.Zip(sub,x,right))
	lane.Later(v,"right",right)
	lane.Store(v,"out",ranks)
	lane.Store(v.Child("again"),"out",ranks)
	lane.Store(v.Child("other"),"out",ranks)
}
`)
	build("joined", ".")
	put(t, "app.go", header+`
func shift(x uint32) uint32 { return x << (x & 7) }
func low(x uint32) uint32 { return x & 7 }
func lowByte(x uint32)uint32{return x&255}
func before(x,y uint32)bool{return x<y}
func inc(x uint32)uint32{
	const bias uint32=11
	y:=shift(x)
	if before(y,x) {
		y:=shift(y)
		return y+1
	} else if before(x,bias){
		return y+bias
	} else {return y-x}
}
func Build(v lane.Event){
	x:=lane.CPUInput[[]uint32](v,"x")
	lane.Now(v,"one",x)
	lane.Later(v,"two",x)
	lane.Now(v,"three",x)
	y:=lane.Each(inc,x)
	indexed:=lane.EachIndex(weight,x)
	lane.Now(v,"indexed",indexed)
	lane.Now(v,"count",lane.Len(indexed))
	lowBits:=lane.Each(lowByte,indexed)
	lane.Now(v,"lowDiff",lane.Reduce(sub,lowBits))
	lane.Now(v,"lowBits",lowBits)
	lane.Now(v,"indexedSum",lane.Reduce(funcAdd,indexed))
	lane.Later(v,"indexedDiff",lane.Reduce(sub,indexed))
	highBits:=lane.Zip(sub,indexed,lowBits)
	lane.Now(v,"highBits",highBits)
	lane.Now(v,"highDiff",lane.Reduce(sub,highBits))
	lane.Now(v,"mapped",y)
	lane.Now(v,"masked",lane.Each(inc,lane.Each(low,x)))
	child,z:=lane.After(v,"child",y)
	lane.Now(child,"copy",z)
	n:=lane.Len(z)
	lane.Now(child,"last",lane.At(z,lane.Map(previous,n)))
	lane.Now(child,"root",lane.Reduce(funcAdd,z))
	pair:=v.Child("pair")
	lane.Now(pair,"left",lane.Reduce(sub,lane.CPUInput[[]uint32](pair,"x")))
	lane.Now(pair,"right",lane.Reduce(funcAdd,lane.CPUInput[[]uint32](pair,"y")))
	check:=v.Child("check")
	data:=lane.CPUInput[[]uint32](check,"data")
	total:=lane.Reduce(funcAdd,lane.EachIndex(weight,data))
	lane.Memo(total)
	lane.Now(check,"total",total)
	sums:=lane.Scan(lane.EachIndex(weight,data))
	i:=lane.CPUInput[uint32](check,"i")
	lane.Now(check,"sample",lane.At(sums,i))
	j:=lane.OnCPU(lowByte,lane.OnCPU(previous,i))
	lane.Memo(j)
	lane.Now(check,"before",lane.At(sums,j))
	lane.Now(check,"value",lane.At(data,j))
	lane.Now(check,"size",lane.Len(lane.Zip(sub,data,lane.CPUInput[[]uint32](check,"other"))))
	span:=v.Child("span")
	items:=lane.CPUInput[[]uint32](span,"items")
	end:=lane.OnCPU(previous,lane.Len(items))
	start:=end
	for range 64 { start=lane.OnCPU(previous,start) }
	lane.Now(span,"end",lane.At(items,end))
	lane.Now(span,"start",lane.At(items,start))
	for _,name:=range []string{"pick","whole"} {
		pick:=v.Child(name)
		left:=lane.CPUInput[[]uint32](pick,"left")
		right:=lane.CPUInput[[]uint32](pick,"right")
		products:=lane.Zip(mul,left,right)
		if name=="whole" { lane.Now(pick,"all",products) }
		pos:=lane.At(products,lane.CPUInput[uint32](pick,"i"))
		lane.Now(pick,"word",lane.At(left,pos))
		lane.Now(pick,"last",lane.CPUInput[uint32](pick,"after"))
	}
}
func mul(x,y uint32)uint32{return x*y}
func funcAdd(a,b uint32)uint32{return a+b}
func sub(a,b uint32)uint32{return a-b}
func weight(i,x uint32)uint32{return i-3*x}
func previous(n uint32)uint32{return n-1}
`)
	build("cpu", ".")
	out.Reset()
	if err := cli.Run([]string{"explain", ".", "view/pair/left"}, &out); err != nil ||
		strings.Count(out.String(), "reuse the shared scratch array") != 1 {
		t.Fatal(out.String(), err)
	}
	put(t, "app.go", header+`
func add(x,y uint32)uint32{return x+y}
func inc(x uint32)uint32{return x+1}
func weight(i,x uint32)uint32{return i+2*x}
func odd(x uint32)uint32{return x&1}
func Build(v lane.Event){
	x:=lane.CPUInput[[]uint32](v,"x")
	mask:=lane.CPUInput[[]uint32](v,"mask")
	packed:=lane.Compact(x,mask)
	prefix:=lane.Scan(packed)
	adjusted:=lane.Each(inc,prefix)
	weighted:=lane.EachIndex(weight,packed)
	lane.Now(v,"packed",packed)
	lane.Later(v,"prefix",prefix)
	lane.Now(v,"adjusted",adjusted)
	lane.Now(v,"weighted",weighted)
	c:=v.Child("pick")
	lane.Now(c,"word",lane.At(packed,lane.CPUInput[uint32](c,"i")))
	y:=lane.CPUInput[[]uint32](c,"y")
	lane.Now(c,"sum",lane.Zip(add,adjusted,y))
	lane.Later(c,"original",weighted)
	lane.Now(c,"kept",lane.Compact(weighted,lane.Each(odd,y)))
	lane.Now(c,"total",lane.Reduce(add,lane.Zip(add,weighted,y)))
	d:=v.Child("derive")
	values:=lane.EachIndex(weight,lane.CPUInput[[]uint32](d,"values"))
	indices:=lane.Each(inc,lane.CPUInput[[]uint32](d,"indices"))
	lane.Now(d,"odd",lane.Compact(values,lane.Each(odd,values)))
	lane.Now(d,"sum",lane.Scan(lane.Zip(add,values,packed)))
	lane.Now(d,"picked",lane.Gather(lane.Each(inc,values),indices))
	lane.Now(d,"max",lane.ScatterMax(values,indices))
	chain:=v.Child("chain")
	bits:=lane.CPUInput[[]uint32](chain,"bits")
	ranks:=lane.Rank(bits)
	lane.Now(chain,"picked",lane.Gather(x,ranks))
	offsets:=lane.Scan(ranks)
	lane.Now(chain,"lookup",lane.Gather(x,lane.Compact(offsets,bits)))
	prefixes:=lane.Scan(bits)
	lane.Later(chain,"adjusted",lane.Each(inc,prefixes))
	lane.Now(chain,"running",lane.Scan(prefixes))
	lane.Now(chain,"backward",lane.Gather(prefixes,bits))
	lane.Now(chain,"filtered",lane.Compact(x,lane.Scan(bits)))
	sums:=lane.Scan(bits)
	lane.Now(chain,"nonzero",lane.Compact(sums,sums))
	filter:=lane.Scan(bits)
	lane.Now(chain,"odd",lane.Compact(filter,lane.Each(odd,filter)))
	valuesBefore:=lane.Scan(bits)
	both:=lane.Each(inc,valuesBefore)
	lane.Now(chain,"totalBefore",lane.Reduce(add,valuesBefore))
	lane.Now(chain,"even",lane.Compact(lane.Each(inc,both),lane.Each(odd,both)))
	addresses:=lane.Scan(bits)
	lane.Now(chain,"selfLookup",lane.Gather(addresses,addresses))
	lane.Now(chain,"mapped",lane.Gather(x,lane.Each(inc,lane.Scan(bits))))
	shared:=lane.Scan(bits)
	lane.Now(chain,"alias",lane.Gather(shared,lane.Each(inc,shared)))
	lane.Now(chain,"counts",lane.Rank(lane.Scan(x)))
	lane.Now(chain,"indirect",lane.Gather(lane.Scan(x),bits))
	lane.Now(chain,"indexed",lane.Gather(lane.EachIndex(weight,x),lane.Scan(bits)))
	lane.Now(chain,"inherited",lane.Compact(lane.Scan(x),bits))
	selectWords:=v.Child("select")
	base:=lane.EachIndex(weight,lane.CPUInput[[]uint32](selectWords,"data"))
	address:=lane.CPUInput[[]uint32](selectWords,"address")
	lane.Now(selectWords,"all",base)
	lane.Now(selectWords,"picked",lane.Gather(lane.EachIndex(weight,base),address))
}
`)
	build("collect", ".")
	put(t, "app.go", header+`
func sub(x,y uint32)uint32{return x-y}
func inc(x uint32)uint32{return x+1}
func scale(x uint32)uint32{return x*2}
func Build(v lane.Event){
	x:=lane.CPUInput[[]uint32](v,"x")
	y:=lane.CPUInput[[]uint32](v,"y")
	scaled:=lane.Each(scale,x)
	lane.Now(v,"scaled",scaled)
	lane.Now(v,"next",lane.Each(inc,scaled))
	lane.Store(v,"target",lane.Zip(sub,scaled,y))
	lane.Require(v.Child("hold"),x)
	lane.Now(v,"local",x)
	lane.Store(v.Child("copy"),"dest",x)
	transfer:=v.Child("transfer")
	lane.Now(transfer,"source",scaled)
	lane.Store(transfer,"dest",scaled)
	prefix:=lane.Scan(x)
	lane.Now(v,"prefix",prefix)
	lane.Store(v.Child("publish"),"dest",prefix)
	send:=v.Child("send")
	doubled:=lane.Each(scale,lane.CPUInput[[]uint32](send,"data"))
	lane.Now(send,"running",lane.Scan(doubled))
	lane.Store(send,"dest",doubled)
	shared:=v.Child("shared")
	base:=lane.CPUInput[[]uint32](shared,"data")
	a,b:=lane.Each(scale,base),lane.Each(inc,base)
	preview:=shared.Child("preview")
	lane.Now(preview,"a",a)
	lane.Now(preview,"b",b)
	for range 64 { shared=shared.Child("next") }
	lane.Store(shared,"a",a)
	lane.Store(shared,"b",b)
	pack:=v.Child("pack")
	flags:=lane.Each(scale,x)
	lane.Store(pack,"a",lane.Compact(lane.GPUInput[[]uint32](pack,"positions"),flags))
	lane.Store(pack,"b",lane.Compact(lane.GPUInput[[]uint32](pack,"colors"),flags))
	read:=v.Child("read")
	data:=lane.Zip(sub,lane.GPUInput[[]uint32](read,"data"),x)
	sum:=lane.Reduce(sub,data)
	lane.Later(read,"words",data)
	lane.Later(read,"sum",sum)
	lane.Store(read,"dest",lane.OnCPU(inc,sum))
	point:=v.Child("point")
	z:=lane.GPUInput[[]uint32](point,"z")
	j:=lane.CPUInput[uint32](point,"j")
	weighted:=lane.EachIndex(sub,z)
	joined:=lane.Zip(sub,weighted,x)
	lane.Later(point,"value",lane.At(joined,j))
	lane.Later(point,"raw",lane.At(z,j))
	lookup:=v.Child("lookup")
	offsets:=lane.Scan(lane.CPUInput[[]uint32](lookup,"offsets"))
	lane.Now(lookup,"previous",lane.Reduce(sub,offsets))
	offset:=lane.Reduce(sub,lane.Scan(offsets))
	indices:=lane.CPUInput[[]uint32](lookup,"indices")
	pos:=lane.OnCPU(inc,offset)
	entry:=lane.At(indices,pos)
	lane.Now(lookup,"running",lane.Scan(lane.Each(scale,indices)))
	index:=lane.OnCPU2(sub,entry,pos)
	lane.Later(lookup,"word",lane.At(lane.GPUInput[[]uint32](lookup,"data"),index))
}
`)
	build("push", ".")
	put(t, "app.go", header+`
func add(a,b uint32)uint32{return a+b}
func reverse(i,x uint32)uint32{return 2-i}
func Build(v lane.Event){
	x:=lane.CPUInput[[]uint32](v,"x")
	y:=lane.CPUInput[[]uint32](v,"y")
	lane.Now(v,"local",x)
	lane.Now(v,"movable",y)
	lane.Now(v,"reverse",lane.Gather(x,lane.EachIndex(reverse,x)))
	lane.Now(v,"indexed",lane.Gather(lane.EachIndex(add,y),lane.EachIndex(reverse,y)))
	save,ready:=lane.After(v,"save",x)
	lane.Now(save,"copy",ready)
	read:=v.Child("read")
	i:=lane.CPUInput[uint32](read,"i")
	a:=lane.CPUInput[[]uint32](read,"a")
	lane.Now(read,"word",lane.At(x,i))
	lane.Now(read,"other",lane.At(y,i))
	total:=lane.Reduce(add,lane.Zip(add,x,a))
	lane.Memo(total)
	lane.Now(read,"total",total)
	lane.Now(read,"picked",lane.Gather(x,a))
	again:=read.Child("again")
	lane.Now(again,"word",lane.At(x,lane.CPUInput[uint32](again,"i")))
	counts:=v.Child("counts")
	left:=lane.CPUInput[[]uint32](counts,"left")
	right:=lane.CPUInput[[]uint32](counts,"right")
	lane.Now(counts,"words",left)
	check,first:=lane.After(counts,"check",left)
	second:=lane.Require(check,right)
	compare,field:=lane.After(check,"compare",first)
	lane.Now(compare,"count",lane.Len(lane.Zip(add,field,second)))
}
`)
	build("borrow", ".")
	put(t, "app.go", header+`
func sub(i,x uint32)uint32{return i-x}
func Build(v lane.Event){
	x:=lane.GPUInput[[]uint32](v,"x")
	y:=lane.GPUInput[[]uint32](v,"y")
	last:=lane.GPUInput[[]uint32](v,"last")
	z:=lane.Zip(sub,lane.EachIndex(sub,x),y)
	lane.Now(v,"count",lane.Len(lane.Zip(sub,lane.Zip(sub,z,z),last)))
	frame:=v.Child("frame")
	ids:=lane.Texture(frame,"ids")
	lane.Now(frame,"pixels",lane.Len(ids))
	match:=frame.Child("match")
	mask:=lane.CPUInput[[]uint32](match,"mask")
	lane.Now(match,"pixels",lane.Len(lane.Zip(sub,ids,mask)))
}
`)
	build("size", ".")
	shape, err := os.ReadFile(filepath.Join(dir, "size.mjs"))
	if err != nil || bytes.Contains(shape, []byte("GPUBufferUsage")) || bytes.Contains(shape, []byte("GPUTextureUsage")) ||
		bytes.Contains(shape, []byte("cpu1(")) || bytes.Contains(shape, []byte("runtime(")) {
		t.Fatalf("unexpected payload work for Len: %v\n%s", err, shape)
	}
	if bytes.Count(shape, []byte("Zip requires equal lengths")) != 2 || bytes.Count(shape, []byte("field length exceeds uint32")) != 3 {
		t.Fatalf("expected one bound per count and one equality check per joined domain:\n%s", shape)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node 22+ required for replay")
	}
	cmd := exec.CommandContext(t.Context(), node, "--unhandled-rejections=strict", script, dir)
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	t.Log(string(log))
}

func TestVisibilityReference(t *testing.T) {
	g, err := program.Link(visibility.Build)
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 130; n++ {
		ids, mask := make([]uint32, n), make([]uint32, n)
		want := make([]uint32, n)
		var count uint32
		for i := range ids {
			ids[i] = uint32(i)
			mask[i] = uint32(i+1) % 4
			if mask[i] != 0 {
				want[count] = ids[i]
				count++
			}
		}
		o, err := host.Start(&g, map[string]any{"ids": ids, "mask": mask})
		if err != nil {
			t.Fatal(err)
		}
		o.Publish(nil)
		if x, err := o.Result("vertices"); err != nil || !slices.Equal(x.([]uint32), want) {
			t.Fatal(n, x, err)
		}
		if x, err := o.Result("args"); err != nil || x != count {
			t.Fatal(n, x, err)
		}
		o.Close()
	}
}
