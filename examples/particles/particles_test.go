// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package particles_test

import (
	"slices"
	"testing"

	"code.hybscloud.com/iox"
	"code.hybscloud.com/lane/examples/particles"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
	"code.hybscloud.com/lane/internal/webgpu"
)

func TestCapture(t *testing.T) {
	g, err := program.Link(particles.Build)
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Direct(g, webgpu.Profile())
	if err != nil {
		t.Fatal(err)
	}
	step := p.Events[0]
	if step.Bytes() != 4 || len(step.Uploads) != 1 || len(step.FieldUploads)+len(step.FieldReads) != 0 {
		t.Fatalf("want one cursor upload and one count readback, got %v", step)
	}

	// Start one step before the center, its radius, just outside, and a wrap.
	const gold, flash uint32 = 1 << 30, 1 << 31
	field := []uint32{gold | 99, gold | 67, gold | 66, 99, gold | 1023 | 511<<10, 127 | 1<<10}
	for i := range 2 {
		s, err := host.Start(&g, map[string]any{"field": field, "x": uint32(100), "y": uint32(1 + i)})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Result("cursor"); err != nil || got != uint32(1124+i*1024) {
			t.Fatal(got, err)
		}
		if _, err := s.Result("caught"); err != iox.ErrWouldBlock {
			t.Fatal("early count", err)
		}
		s.Publish(nil)
		count, err := s.Result("caught")
		if err != nil || count != []uint32{2, 1}[i] {
			t.Fatal(i, count, err)
		}
		buf, err := s.Result("vertices")
		if err != nil {
			t.Fatal(err)
		}
		field = buf.([]uint32)
		if i == 0 && !slices.Equal(field, []uint32{flash | 1124, flash | 1092, gold | 1091, 1124, gold, 128}) {
			t.Fatalf("wrong step: %x", field)
		}
		if i == 1 && (field[0]|field[1])&(gold|flash) != 0 {
			t.Fatal("capture repeated")
		}
	}
}
