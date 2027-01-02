// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package webgpu

// Keep static JavaScript as fragments until the module's exact size is
// known. Feature selection happens once, with no runtime template parser.
type fragments []string

func (f features) module(helpers, prelude string, setup *pipelines, lifted fragments, body string) []byte {
	// Device modules can combine direct, staged and field submissions.
	// Keep both reservations constant so the backing arrays stay on the stack.
	var p fragments
	if f.Device {
		p = make(fragments, 0, 384)
	} else {
		p = make(fragments, 0, 128)
	}
	p = append(p, `// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

`)
	if f.Device {
		p = f.runtime(p, setup.serial)
	}
	p = append(f.occurrences(p), helpers, prelude)
	p = setup.emit(p)
	p = append(p, lifted...)
	p = append(p, body)
	size := 0
	for _, part := range p {
		size += len(part)
	}
	module := make([]byte, 0, size)
	for _, part := range p {
		module = append(module, part...)
	}
	return module
}

// All result paths share one argument order. A handler can omit trailing
// arguments, but must keep a slot for each feature before its done promise.
func (f features) occurrences(p fragments) fragments {
	p = append(p, `function ignore() {}
function noChild() { throw new RangeError("no child admission"); }
`)
	if f.noResult {
		p = append(p, "function noResult() { return false; }\n")
	}
	p = append(p, "\n")
	args, done := "", ""
	if f.Gates {
		args = ", admit, ready"
	} else if f.Children {
		args = ", admit"
	}
	if f.Done {
		done = ", done"
		args += done
	}
	if f.settle {
		// allSettled retains completed readbacks until the slowest job
		// finishes. Count outcomes and drop the captured list instead.
		// A skipped submission can leave an undefined job.
		p = append(p, `function settle(jobs) {
  return new Promise(resolve => {
    let remaining = jobs.length;
    const finish = () => { if (--remaining === 0) resolve(); };
    for (const job of jobs) Promise.resolve(job).then(finish, finish);
    jobs = undefined;
  });
}

`)
	}
	if f.pending.used {
		p = f.pending.emit(p, args, false)
	}
	if f.ready.used {
		p = f.ready.emit(p, args, true)
	}
	p = append(p, "function occurrence(results, cancel", args, `) {
  Object.freeze(results);
  `)
	if f.Children {
		p = append(p, "if (!admit) ")
	}
	p = append(p, "return Object.freeze({ results, child: noChild, cancel, close: ignore", done, " });\n")
	if !f.Children {
		return append(p, "}\n")
	}
	p = append(p, `  return Object.freeze({
    results,
`)
	if f.Done {
		p = append(p, "    done,\n")
	}
	if f.Gates {
		p = append(p, "    ready,\n")
	}
	return append(p, `    child(name, inputs = null) { return admit(name, inputs); },
    cancel,
    close() { admit = noChild; }
  });
}
`)
}

// Each request keeps its own cancellation right until its reaction runs.
// A ready value needs that turn, but has no batch, slot or producer error.
func (d delivery) emit(p fragments, extra string, ready bool) fragments {
	suffix, args, value := "", "batch, slot", "values[slot]"
	if ready {
		suffix, args, value = "Ready", "value", "answer"
		p = append(p, `const turn = Promise.resolve();
function requestReady(results, name, value`)
	} else {
		p = append(p, `// A request owns one rejection capability. A sibling or late child may
// still need the batch after this request has been canceled.
function request(results, name, batch, slot`)
	}
	if d.copies {
		p = append(p, ", copy")
	}
	if d.successors {
		p = append(p, ", fields")
	}
	p = append(p, `) {
  let pending;
  const promise = new Promise((resolve, reject) => {
    pending = reject;
`)
	if ready {
		// The cancellation closure can outlive the owner's field snapshot.
		p = append(p, `    turn.then(() => {
      const answer = value;
      value = undefined;
`)
	} else {
		p = append(p, "    batch.then(values => {\n")
		if d.take {
			// A canceled final request must drop the field too. Later
			// admissions observe only fulfillment and the saved count.
			value = "answer"
			p = append(p, "      const answer = slot === null ? values.pop() : values[slot];\n")
		}
	}
	p = append(p, `      if (!pending) return;
      pending = null;
`)
	if d.successors {
		p = append(p, "      if (fields) { fields[name] = ", value, "; copy = true; }\n")
	}
	if d.copies {
		p = append(p, "      try { resolve(copy ? ", value, ".slice() : ", value, `); }
      catch (error) { reject(error); }
`)
	} else {
		p = append(p, "      resolve(", value, ");\n")
	}
	if !ready {
		p = append(p, `    }, error => {
      if (!pending) return;
      pending = null;
      reject(error);
`)
	}
	p = append(p, "    });\n")
	if !ready {
		// The cancel function shares this scope and can outlive delivery.
		// Once subscribed, the reactions no longer need the batch promise.
		p = append(p, "    batch = undefined;\n")
	}
	p = append(p, `  });
  // A consumer may attach to a rejected result in a later turn.
  promise.catch(ignore);
  results[name] = promise;
`)
	// If no switch selects this request, its cancellation function can
	// check the port itself and serve as occurrence.cancel directly.
	cancel := "cancel"
	if d.grouped {
		cancel = "port => port === name && cancel()"
		p = append(p, "  return () => {\n    if (!pending) return false;\n")
	} else {
		p = append(p, "  return port => {\n    if (port !== name || !pending) return false;\n")
	}
	p = append(p, `    const reject = pending;
    pending = null;
    reject(new DOMException("request canceled", "AbortError"));
    return true;
  };
}

`)
	if !d.single {
		return p
	}
	return append(p, "function single", suffix, "(name, ", args, extra, `) {
  const results = Object.create(null);
  const cancel = request`, suffix, "(results, name, ", args, `);
  return occurrence(results, `, cancel, extra, `);
}

`)
}

func (f features) runtime(p fragments, serial bool) fragments {
	p = append(p, `// Device loss outlives any one setup attempt. Share its observer across
// retries and concurrent calls to create. Each call builds its own pipelines.
const runtimes = new WeakMap();

function runtime(device) {
  let gpu = runtimes.get(device);
  if (!gpu) {
    gpu = bindDevice(device);
    runtimes.set(device, gpu);
  }
  return gpu;
}

function bindDevice(device) {
  let lost;
  const pending = new Set();
  device.lost.then(info => {
    lost = new Error("WebGPU device lost: " + info.message);
    for (const reject of pending) reject(lost);
    pending.clear();
  });

  // Pop scopes in the same turn, before another occurrence can submit.
`)
	if f.hasReadback() || f.WordRead != 0 || f.FieldReads != 0 || f.staged.readback {
		p = append(p, "  // Validation can fail even if mapping a staging buffer succeeds.\n")
	}
	p = append(p, `  function checked(start) {
    if (lost) return Promise.reject(lost);
    device.pushErrorScope("internal");
    device.pushErrorScope("out-of-memory");
    device.pushErrorScope("validation");
    let work;
    try {
      work = start();
    } catch (error) {
      work = Promise.reject(error);
    }
    const tasks = [work, device.popErrorScope(), device.popErrorScope(), device.popErrorScope()];
    return new Promise((resolve, reject) => {
      pending.add(reject);
      Promise.all(tasks).then(([value, validation, memory, internal]) => {
        pending.delete(reject);
        const error = validation || memory || internal;
        if (error) reject(error);
        else resolve(value);
      }, error => {
        pending.delete(reject);
        reject(error);
      });
    });
  }

`)
	if f.Pipeline {
		create := "createComputePipelineAsync"
		if serial {
			create = "createComputePipeline"
		}
		// Return a rejected promise so a limit failure cannot bypass the
		// handlers for pipeline requests already issued in the same turn.
		p = append(p, `  function pipeline(label, count, bytes, code) {
    const limits = device.limits;
    if (count > limits.maxStorageBuffersPerShaderStage || count > limits.maxBindingsPerBindGroup ||
        bytes > limits.maxStorageBufferBindingSize || bytes > limits.maxBufferSize) {
      return Promise.reject(new RangeError("device cannot fit the lane storage bindings for " + label));
    }
    return checked(() => device.`, create, `({
      label, layout: "auto",
      compute: { module: device.createShaderModule({ label, code }), entryPoint: "main" }
    }));
  }

`)
	}
	if f.FieldUploads {
		p = f.uploadRuntime(p)
	}
	if f.FieldReads != 0 {
		p = f.downloadRuntime(p, 0)
	}
	if f.WordRead != 0 {
		p = f.downloadRuntime(p, f.WordRead)
	}
	if (f.Field|f.Scan)&storedField != 0 {
		p = append(p, checkDestination)
	}
	if f.Field|f.Scan != 0 {
		p = append(p, dispatchBlocks)
	}
	if f.Field != 0 {
		p = f.fieldRuntime(p)
	}
	if f.Scan != 0 {
		p = f.Scan.scanRuntime(p)
	}
	if f.staged.active {
		p = f.staged.runtime(p)
	}
	submit := f.hasDispatch() || f.Reads != 0
	if submit {
		p = f.submit(p)
	}
	p = append(p, "  return { ")
	p = p.names([]featureName{
		{f.Pipeline, "pipeline"},
		{f.Field != 0, "field"},
		{f.Scan != 0, "scan"},
		{f.FieldUploads, "upload"},
		{f.FieldReads != 0, "download"},
		{f.WordRead != 0, "readWord"},
		{f.staged.active, "space"},
		{submit, "submit"},
	})
	return append(p, " };\n}\n\n")
}

type featureName struct {
	enabled bool
	name    string
}

func (p fragments) names(members []featureName) fragments {
	separator := ""
	for _, member := range members {
		if member.enabled {
			p = append(p, separator, member.name)
			separator = ", "
		}
	}
	return p
}
