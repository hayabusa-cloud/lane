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

// The timeline supplies only carried sources and their GPU destinations.
// In particular, a source used as a CPU successor can be an ordinary
// input. Resolve each property on its owner so getters see that receiver.
func carried(g program.Graph, id int) bool {
	n := g.Nodes[id]
	if n.Event != 0 {
		return false
	}
	for _, c := range g.Carry {
		if c.Input == id || n.Op == program.Store && g.Uses[c.Port].Node == id {
			return true
		}
	}
	return false
}

func input(g program.Graph, id int) string {
	n := g.Nodes[id]
	object := "inputs"
	if carried(g, id) {
		object = "frame"
	}
	return object + "[" + quoted(n.Input) + "]"
}

// Keep the visibility boundary outside the event tree. A failed attempt
// may have written scratch storage, but cannot publish a partial revision.
func timeline(s *strings.Builder, p plan.Plan, owners fieldOwners) {
	g := p.Graph
	if len(g.Carry) == 0 {
		return
	}
	var init, bind, snapshot, publish, clearFields strings.Builder
	var gpu, usage, pending []string
	// Only scalars need the value returned by the join. The timeline
	// retains CPU fields before their public results become writable.
	// Number the pending ports independently of the ready ones.
	for _, c := range g.Carry {
		if u := g.Uses[c.Port]; !u.Now {
			pending = append(pending, "view.results["+quoted(u.Name)+"]")
		}
	}
	slot := 0
	scalars := false
	for i, c := range g.Carry {
		n, u := g.Nodes[c.Input], g.Uses[c.Port]
		key, name := quoted(n.Input), quoted(u.Name)
		current := "state" + strconv.Itoa(i)
		if n.GPUInput() {
			id := len(gpu)
			gpu = append(gpu, "seed["+key+"]")
			flags := "GPUBufferUsage.STORAGE"
			if p.Usage[c.Input]&plan.Copy != 0 {
				flags += " | GPUBufferUsage.COPY_SRC"
			}
			usage = append(usage, flags)
			current = fmt.Sprintf("current.buffers[%d]", id)
			fmt.Fprintf(&bind, "        [%s]: target.buffers[%d],\n", name, id)
		} else {
			value := "v" + strconv.Itoa(c.Input)
			bindSource(&init, p, c.Input, value, "", "seed["+key+"]", "  ")
			if n.Shape == program.Words {
				value = "new Uint32Array(" + value + ")"
			}
			fmt.Fprintf(&init, "  let %s = %s;\n", current, value)
			result := "view.results[" + name + "]"
			if n.Shape == program.Words {
				port := owners.next[u.Node]
				result = "fields[" + quoted(g.Uses[port].Name) + "]"
				if c.Port == port {
					fmt.Fprintf(&clearFields, "      %s = undefined;\n", result)
				}
			} else if !u.Now {
				scalars = true
				result = "value"
				if len(pending) > 1 {
					result = "values[" + strconv.Itoa(slot) + "]"
				}
			}
			fmt.Fprintf(&publish, "      %s = %s;\n", current, result)
		}
		if !u.Now {
			slot++
		}
		fmt.Fprintf(&bind, "        [%s]: %s,\n", key, current)
		if n.Shape == program.Words && !n.GPUInput() {
			current += ".slice()"
		}
		fmt.Fprintf(&snapshot, "      [%s]: %s,\n", key, current)
	}
	if len(gpu) > 0 {
		// A release callback can outlive the frame and the timeline.
		// Give it only the close operation and its own slot reservation.
		s.WriteString(`
function reserve(retire, source, target, close) {
  source.refs++;
  if (target) target.refs++;
  return function release() {
    if (!retire) return;
    close?.();
    retire(source, target);
    retire = source = target = close = undefined;
  };
}
`)
	}
	// Only the synchronous call to open can claim this writer. Nested
	// advances restore the enclosing offer before either one suspends.
	s.WriteString(`
let opening;

export function timeline(open, seed) {
  let revision = 0, busy = false;
`)
	s.WriteString(init.String())
	if len(owners.next) > 0 {
		// One writer at a time. Clear these slots after both commit and
		// rollback so a failed attempt cannot keep a download alive.
		s.WriteString("  const fields = Object.create(null);\n  const writer = {fields")
		if owners.direct {
			s.WriteString(", open")
		}
		s.WriteString("};\n")
	} else {
		s.WriteString("  const writer = {};\n")
	}
	if len(gpu) > 0 {
		fmt.Fprintf(s, `  const banks = [%s];
  const usage = [%s];
  const count = banks[0]?.length;
  if (count < 2 || banks.some(b => !Array.isArray(b) || b.length !== count))
    throw new TypeError("expected equally sized rings of distinct GPU buffers");
  const slots = Array.from({length:count}, (_, i) => ({index:i, buffers:banks.map(b => b[i]), refs:0}));
  const seen = new Set();
  for (const slot of slots) {
    for (const [j, v] of slot.buffers.entries()) {
      if (!v || seen.has(v) || v.size !== slots[0].buffers[j].size || !(v.size >= 4) ||
          v.size %% 4 !== 0 || v.mapState !== "unmapped" || (v.usage & usage[j]) !== usage[j])
        throw new TypeError("expected distinct unmapped GPU buffers with matching sizes and usage");
      seen.add(v);
    }
  }
  // All slots before first are occupied. Only release can reopen one,
  // even while an advance is pending. Keep that rewind on commit or retry.
  let current = slots[0], first = 1;
  function free(slot) { return slot !== current && !slot.refs; }
  function destination() {
    while (first < count) {
      const slot = slots[first];
      if (free(slot)) return slot;
      first++;
    }
  }
  function drop(slot) {
    slot.refs--;
    if (slot.index < first && free(slot)) first = slot.index;
  }
  function retire(source, target) {
    drop(source);
    if (target) drop(target);
    wake?.();
  }
`, strings.Join(gpu, ", "), strings.Join(usage, ", "))
	}
	s.WriteString(`  function snapshot() {
    return Object.freeze({
`)
	s.WriteString(snapshot.String())
	s.WriteString(`    });
  }
  function retain(expected) {
    if (expected !== revision) throw new RangeError("stale timeline revision");
`)
	if len(gpu) > 0 {
		// During an advance, current still names the committed source.
		// One handle protects a whole bank index, independently of frames.
		s.WriteString(`    const bindings = snapshot();
    const release = reserve(retire, current);
    return Object.freeze({revision, bindings, release});
`)
	} else {
		s.WriteString("    return Object.freeze({revision, bindings:snapshot(), release:ignore});\n")
	}
	s.WriteString("  }\n")
	// The promise grants no reservation. Only finishing an attempt or
	// releasing a slot can make a blocked timeline available again.
	s.WriteString(`  let waiting, wake;
  function available() {
    return !busy`)
	if len(gpu) > 0 {
		s.WriteString(" && destination() !== undefined")
	}
	s.WriteString(`;
  }
  function whenReady() {
    if (waiting) return waiting;
    if (revision === Number.MAX_SAFE_INTEGER) return Promise.reject(new RangeError("timeline exhausted"));
    if (available()) return Promise.resolve(revision);
    waiting = new Promise((resolve, reject) => {
      wake = () => {
        if (revision === Number.MAX_SAFE_INTEGER) reject(new RangeError("timeline exhausted"));
        else if (available()) resolve(revision);
        else return;
        waiting = wake = undefined;
      };
    });
    return waiting;
  }
  async function advance(expected, inputs) {
    if (busy || expected !== revision || revision === Number.MAX_SAFE_INTEGER)
      throw new RangeError("busy or stale timeline revision");
`)
	if len(gpu) > 0 {
		s.WriteString(`    const target = destination();
    if (!target) throw new RangeError("no free GPU revision");
`)
	}
	s.WriteString("    busy = true;\n    let view")
	if len(pending) > 1 {
		s.WriteString(", pending")
	}
	s.WriteString(`;
    try {
      writer.frame = {
`)
	s.WriteString(bind.String())
	// A default parameter can keep the original argument in the suspended
	// frame. Default at the call and clear the argument even if open throws.
	s.WriteString(`      };
      const previous = opening;
      opening = writer;
      let returned;
      try {
        returned = open(writer.frame, inputs === undefined ? {} : inputs);
      } finally {
        opening = previous;
        writer.frame = undefined;
        inputs = undefined;
        view = writer.view ?? returned;
`)
	if len(pending) > 1 {
		// A wrapper can lose the return value after all these jobs started.
		fmt.Fprintf(s, "        if (view) pending = [%s];\n", strings.Join(pending, ", "))
	}
	s.WriteString(`      }
      if (view !== returned) throw new TypeError("expected open to return its view");
`)
	switch len(pending) {
	case 0:
		// Keep the attempt busy until the caller yields, even for Now.
		s.WriteString("      await 0;\n")
	case 1:
		if scalars {
			fmt.Fprintf(s, "      const value = await %s;\n", pending[0])
		} else {
			fmt.Fprintf(s, "      await %s;\n", pending[0])
		}
	default:
		if !scalars {
			s.WriteString("      await Promise.all(pending);\n")
		} else {
			s.WriteString("      const values = await Promise.all(pending);\n")
		}
	}
	if len(owners.next) > 0 {
		// Observe the original receipts before rejecting a lost binding.
		// A failed attempt must retire its jobs before it can be retried.
		s.WriteString(`      if (!writer.view) throw new TypeError("expected open to forward the original frame");
`)
	}
	s.WriteString(publish.String())
	if len(gpu) > 0 {
		s.WriteString(`      const release = reserve(retire, current, target, view.close);
      current = target;
`)
	} else {
		s.WriteString("      const release = view.close;\n")
	}
	s.WriteString(`      return Object.freeze({revision:++revision, view, release});
    } catch (error) {
      if (view) {
        view.close();
`)
	if len(pending) == 1 {
		fmt.Fprintf(s, "        await %s.then(ignore, ignore);\n", pending[0])
	} else if len(pending) > 1 {
		s.WriteString("        await Promise.allSettled(pending);\n")
	}
	s.WriteString(`        await view.done;
      }
      throw error;
    } finally {
      writer.view = undefined;
`)
	s.WriteString(clearFields.String())
	s.WriteString(`      busy = false;
      wake?.();
    }
  }
  return Object.freeze({get revision() { return revision; }, snapshot, retain, whenReady, advance});
}
`)
}
