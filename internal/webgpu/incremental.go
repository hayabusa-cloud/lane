// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

import (
	"fmt"
	"strings"

	"code.hybscloud.com/lane/internal/program"
)

// Every row holds exactly its logical extent. Each dirty bit denotes
// one parent, so a word covers 64 children of the preceding level.
const treeStorage = `function newTree(n, inputs) {
  const rows = [new Uint32Array(n)];
  for (let m = n; m > 1; ) {
    m = Math.ceil(m / 2);
    rows.push(new Uint32Array(m));
  }
  const keys = inputs ? new Array(inputs) : undefined;
  for (let i = 0; i < inputs; i++) keys[i] = new Uint32Array(n);
  const dirty = n > 1 ? new Uint32Array(Math.ceil(n / 64)) : undefined;
  return {rows, keys, dirty};
}
`

// A scalar changes the key for every leaf. Compare each parameter once,
// preserving the sign of zero for bit-conversion kernels.
func (l fieldLoop) compareParams(s *strings.Builder, g program.Graph, indent string) string {
	seen := make(map[int]bool)
	for _, i := range l.ops {
		n := &g.Nodes[i]
		if !n.Parameter || seen[n.Other] {
			continue
		}
		if len(seen) == 0 {
			writeText(s, indent, "  const same = !cold")
		}
		seen[n.Other] = true
		writeNumber(s, " && Object.is(tree.p", n.Other)
		writeNumber(s, ", v", n.Other)
		s.WriteByte(')')
	}
	if len(seen) == 0 {
		return "!cold"
	}
	s.WriteString(";\n")
	for _, i := range l.ops {
		if n := &g.Nodes[i]; n.Parameter && seen[n.Other] {
			delete(seen, n.Other)
			s.WriteString(indent)
			writeNumber(s, "  tree.p", n.Other)
			writeNumber(s, " = v", n.Other)
			s.WriteString(";\n")
		}
	}
	return "same"
}

// The index is implicit in the key. FieldOps lists distinct inputs, so
// a diamond needs only one key per source and position.
func (l fieldLoop) keyedWords(s *strings.Builder, g program.Graph, indent, check string) {
	code := l.arrays.at(indent, 'i')
	code.write(s, g, l.inputs, nil)
	writeText(s, indent, "if (", check)
	for k, id := range l.inputs {
		writeNumber(s, " && keys[", k)
		writeNumber(s, "][i] === w", id)
	}
	s.WriteString(") continue;\n")
	for k, id := range l.inputs {
		s.WriteString(indent)
		writeNumber(s, "keys[", k)
		writeNumber(s, "][i] = w", id)
		s.WriteString(";\n")
	}
	code.write(s, g, nil, l.ops)
}

// All declarations with the same reducer share this code. Each call
// uses its own tree. Consume group j before merging all its successor
// bits into group floor(j/2), which cannot overwrite an unread mask.
func treeUpdater(s *strings.Builder, site int) {
	fmt.Fprintf(s, `function update%d(rows, dirty, cold, first, end) {
  for (let k = 1; (cold || end) && k < rows.length; k++) {
    const src = rows[k-1], dst = rows[k];
    if (cold) {
      for (let p = 0; p < dst.length; p++) {
        const i = 2*p;
        dst[p] = i+1 < src.length ? cpu%[1]d(src[i], src[i+1]) : src[i];
      }
      continue;
    }
    const stop = end;
    end = 0;
    for (let j = first; j < stop; j++) {
      let mask = dirty[j];
      if (!mask) continue;
      dirty[j] = 0;
      let next = 0;
      for (; mask; mask &= mask-1) {
        const p = j*32 + 31 - Math.clz32(mask & -mask), i = 2*p;
        const x = i+1 < src.length ? cpu%[1]d(src[i], src[i+1]) : src[i];
        if (dst[p] === x) continue;
        dst[p] = x;
        next |= 1 << ((p >>> 1) & 31);
      }
      if (next && dst.length > 1) {
        const group = Math.floor(j / 2);
        if (!end) first = group;
        end = group + 1;
        dirty[group] |= next;
      }
    }
  }
  return rows[rows.length-1][0];
}
`, site)
}

// A ready array can be compared one pair at a time. Both words map
// to the same bit. The two XORs are zero together exactly when the
// pair is unchanged. An odd tail has no right neighbor to read.
func changedPairs(array string) string {
	return fmt.Sprintf(`  let i = 0;
  for (; i+1 < n; i += 2) {
    const a = %[1]s[i], b = %[1]s[i+1];
    if (((leaves[i] ^ a) | (leaves[i+1] ^ b)) === 0) continue;
    leaves[i] = a;
    leaves[i+1] = b;
    if (cold) continue;
    const j = Math.floor(i / 64);
    if (!end) first = j;
    end = j + 1;
    dirty[j] |= 1 << ((i >>> 1) & 31);
  }
  if (i < n) {
    const x = %[1]s[i];
    if (leaves[i] !== x) {
      leaves[i] = x;
      if (!cold && n > 1) {
        const j = Math.floor(i / 64);
        if (!end) first = j;
        end = j + 1;
        dirty[j] |= 1 << ((i >>> 1) & 31);
      }
    }
  }
`, array)
}

// Marks arrive in increasing order, so the first and last bound the
// scan. At each level a successor can precede the old first group.
func (l fieldLoop) incrementalTree(s *strings.Builder, g program.Graph, id int, count, indent string) {
	n := &g.Nodes[id]
	// A fresh snapshot needs every word, even on a hit. Only a private
	// pointwise expression can skip evaluation on matching input keys.
	keys := 0
	if len(l.saves) == 0 && len(l.ops) != 0 {
		keys = len(l.inputs)
	}
	block := func(src string) {
		for line := range strings.Lines(src) {
			writeText(s, indent, line)
		}
	}
	block(fmt.Sprintf(`let v%[1]d;
{
  const n = %[2]s;
  const cold = !tree%[1]d || tree%[1]d.rows[0].length !== n;
  const tree = cold ? newTree(n, %[3]d) : tree%[1]d;
  tree%[1]d = undefined;
  const {rows, keys, dirty} = tree;
  const leaves = rows[0];
  let first = 0, end = 0;
`, id, count, keys))
	if len(l.saves) == 0 && len(l.ops) == 0 {
		block(changedPairs(l.arrays.array(n.From)))
	} else {
		var check string
		if keys != 0 {
			check = l.compareParams(s, g, indent)
		}
		writeText(s, indent, "  for (let i = 0; i < n; i++) {\n")
		if keys != 0 {
			l.keyedWords(s, g, indent+"    ", check)
		} else {
			l.words(s, g, indent+"    ")
		}
		// Update keys and snapshots before skipping an unchanged leaf.
		block(fmt.Sprintf(`    if (leaves[i] === w%[1]d) continue;
    if (!cold && n > 1) {
      const j = Math.floor(i / 64);
      if (!end) first = j;
      end = j + 1;
      dirty[j] |= 1 << ((i >>> 1) & 31);
    }
    leaves[i] = w%[1]d;
  }
`, n.From))
		l.finish()
	}
	block(fmt.Sprintf(`  v%[1]d = update%[2]d(rows, dirty, cold, first, end);
  tree%[1]d = tree;
}
`, id, n.Site))
}
