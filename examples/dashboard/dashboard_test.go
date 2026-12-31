// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package dashboard_test

import (
	"testing"

	"code.hybscloud.com/lane"
	"code.hybscloud.com/lane/examples/dashboard"
	"code.hybscloud.com/lane/examples/dashboard/details"
	"code.hybscloud.com/lane/examples/dashboard/pinned"
	"code.hybscloud.com/lane/internal/host"
	"code.hybscloud.com/lane/internal/plan"
	"code.hybscloud.com/lane/internal/program"
	"code.hybscloud.com/lane/internal/webgpu"
)

func TestConsumers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(lane.Event)
		bytes int
	}{
		{"alert", dashboard.Build, 4}, {"details", details.Build, 8}, {"pinned", pinned.Build, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := program.Link(tc.build)
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan.Direct(g, webgpu.Profile())
			if err != nil {
				t.Fatal(err)
			}
			if p.Events[0].Bytes() != tc.bytes || p.Events[1].Bytes() != 0 {
				t.Fatal("unexpected transfers", p.Events)
			}
			for _, pair := range [][2]uint32{{20, 20}, {20, 21}, {21, 19}} {
				v, err := host.Start(&g, map[string]any{"left": pair[0], "right": pair[1]})
				if err != nil {
					t.Fatal(err)
				}
				press, err := v.Child("press", nil)
				if err != nil {
					t.Fatal(err)
				}
				v.Close()
				v.Publish(nil)
				want := pair[0] > 20 || pair[1] > 20
				if got, err := v.Result("alert"); err != nil || got != want {
					t.Fatal(pair, got, err)
				}
				if got, err := press.Result("inspect"); err != nil || got != want {
					t.Fatal(pair, got, err)
				}
				if tc.bytes > 4 {
					for i, name := range []string{"leftCount", "rightCount"} {
						if got, err := v.Result(name); err != nil || got != pair[i] {
							t.Fatal(pair, name, got, err)
						}
					}
				}
			}
		})
	}
}
