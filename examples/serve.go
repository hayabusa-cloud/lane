// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build ignore

// Run go run ./examples/serve.go from the module root to preview the examples.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"code.hybscloud.com/lane/examples/internal/preview"
)

func main() {
	browser := flag.String("verify", "", "run the browser checks in the specified headless Chromium executable")
	software := flag.Bool("software", true, "request SwiftShader for headless checks instead of the browser's default adapter")
	repeat := flag.Int("repeat", 1, "run the checks in fresh browser processes using the same compiled modules")
	measure := flag.Bool("measure", false, "run only the paired dashboard measurements with -verify")
	cert := flag.String("cert", "", "PEM certificate for the interactive preview")
	key := flag.String("key", "", "PEM key for the interactive preview")
	flag.Parse()
	if (*cert == "") != (*key == "") || *browser != "" && *cert != "" {
		log.Fatal("use -cert and -key together for interactive preview only")
	}
	if *repeat < 1 || *repeat != 1 && *browser == "" {
		log.Fatal("-repeat requires -verify and a positive count")
	}
	if *measure && *browser == "" {
		log.Fatal("-measure requires -verify")
	}

	files := map[string][]byte{
		"/site.css":       read("examples/shared/site.css"),
		"/preview.mjs":    read("examples/shared/preview.mjs"),
		"/check-page.mjs": read("examples/shared/check-page.mjs"),
	}
	assets := map[string][]string{
		"dashboard": {"histogram.mjs", "measure.mjs"},
		"particles": {"game.mjs", "field.mjs"},
		"picking":   {"scene.mjs"},
	}
	// Each entry mounts one trusted package at the directory of its start
	// page. The compiler fixtures run with the examples but have no title.
	sites := []struct{ title, start, dir string }{
		{"Dashboard", "/", "examples/dashboard"},
		{"Particles", "/particles/", "examples/particles"},
		{"3D towers", "/picking/", "examples/picking"},
		{"Simulation", "/simulation/verify.html", "examples/simulation"},
		{"Indirect", "/visibility/verify.html", "examples/visibility"},
		{"Stereo", "/inspection/verify.html", "examples/inspection"},
		{"Reduction", "/parallel/verify.html", "examples/parallel"},
		{"Fields", "/fields/verify.html", "examples/fields"},
		{"", "/mixed/verify.html", "cmd/lane/testdata/mixed"},
		{"", "/rounds/verify.html", "cmd/lane/testdata/rounds"},
		{"", "/parameters/verify.html", "cmd/lane/testdata/parameters"},
		{"", "/requirements/verify.html", "cmd/lane/testdata/requirements"},
		{"", "/frame/verify.html", "cmd/lane/testdata/frame"},
		{"", "/selection/verify.html", "cmd/lane/testdata/selection"},
	}
	// Only the software checks exercise concurrent pipeline creation.
	serial := *browser == "" || !*software
	checks := browserChecks{pageTimeout: 15 * time.Second}
	if *measure {
		checks.pageTimeout = time.Minute
	}
	for _, site := range sites {
		prefix, _ := path.Split(site.start)
		if *measure && prefix != "/" {
			continue
		}
		name := path.Base(site.dir)
		interactive := site.start == prefix
		files[prefix+name+".mjs"] = compile(site.dir, serial, interactive)
		if interactive {
			files[prefix] = read(site.dir + "/index.html")
		}
		for _, asset := range assets[name] {
			files[prefix+asset] = read(site.dir + "/" + asset)
		}
		page := prefix + "verify.html"
		files[page] = read(site.dir + "/verify.html")
		if *measure {
			page += "?measure"
		}
		checks.pages = append(checks.pages, page)
	}
	// Each dashboard mode is a separate Go declaration compiled at startup.
	for _, mode := range []string{"details", "pinned"} {
		dir := "examples/dashboard/" + mode
		files["/"+mode+".mjs"] = compile(dir, serial, true)
	}
	var certificate tls.Certificate
	var pin string
	var err error
	if *cert == "" {
		certificate, pin, err = preview.Certificate()
	} else {
		certificate, err = tls.LoadX509KeyPair(*cert, *key)
	}
	if err != nil {
		log.Fatal(err)
	}
	port := 8080
	if *browser != "" {
		port = 0
		files["/checks"] = checks.document()
	}
	server, err := preview.Listen(port, certificate, files)
	if err != nil {
		log.Fatal(err)
	}
	if *browser == "" {
		if *cert == "" {
			log.Print("Preview uses a temporary certificate. Use -cert and -key for a trusted loopback certificate.")
		}
		for _, site := range sites {
			if site.title != "" {
				log.Printf("%-10s %s%s", site.title, server.URL(), site.start)
			}
		}
		log.Fatal(server.Serve())
	}
	go func() {
		if err := server.Serve(); err != nil {
			log.Fatal(err)
		}
	}()
	defer server.Close()
	for i := range *repeat {
		log.Printf("Browser run %d/%d", i+1, *repeat)
		if err := checks.verify(*browser, *software, server.URL()+"/checks", pin); err != nil {
			log.Fatal(err)
		}
	}
}

func read(name string) []byte {
	data, err := os.ReadFile(name)
	if err != nil {
		log.Fatal(err)
	}
	return data
}

type browserChecks struct {
	pages       []string
	pageTimeout time.Duration
}

// Keep the document open while the frames run. Replacing it with the
// report finishes the page load that headless Chromium waits for.
func (c browserChecks) document() []byte {
	paths, _ := json.Marshal(c.pages)
	return fmt.Appendf(nil, `<!doctype html><body><script>
(async () => {
  const results = [];
  for (const path of %s) {
    const frame = document.createElement("iframe");
    frame.src = path;
    const result = await new Promise(resolve => {
      let status;
      const observer = new MutationObserver(check);
      // A stalled load must not prevent the remaining checks from running.
      const timeout = setTimeout(() => {
        finish(status ? "FAIL timed out at " + status.textContent : "FAIL timed out loading page");
      }, %d);
      function finish(text) {
        frame.onload = null;
        clearTimeout(timeout);
        observer.disconnect();
        resolve(text);
      }
      function check() {
        const text = status.textContent;
        if (/^(PASS|FAIL)(?:\s|$)/.test(text)) finish(text);
      }
      frame.onload = () => {
        const page = frame.contentDocument;
        if (!page) return finish("FAIL inaccessible page");
        status = page.querySelector("output, pre");
        if (!status) return finish("FAIL missing result");
        observer.observe(status, {childList: true, characterData: true, subtree: true});
        check();
      };
      document.body.append(frame);
    });
    results.push(result);
    frame.remove();
  }
  document.open();
  document.write("<pre>" + encodeURIComponent(JSON.stringify(results)) + "</pre>");
  document.close();
})();
</script>`, paths, c.pageTimeout.Milliseconds())
}

func (c browserChecks) verify(browser string, software bool, target, pin string) error {
	// Pages run sequentially. Allow for browser startup and report delivery
	// even if every page times out.
	timeout := time.Duration(len(c.pages))*c.pageTimeout + 30*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), max(2*time.Minute, timeout))
	defer cancel()
	args := []string{"--headless", "--dump-dom", "--no-first-run", "--disable-background-networking", "--disable-component-update", "--ignore-certificate-errors-spki-list=" + pin}
	if software {
		args = append(args, "--enable-unsafe-webgpu", "--use-webgpu-adapter=swiftshader")
		switch runtime.GOOS {
		case "linux":
			// Chromium selects its Vulkan implementation separately from
			// the WebGPU adapter. Use SwiftShader for both on headless Linux.
			args = append(args, "--enable-features=Vulkan", "--use-vulkan=swiftshader")
		case "windows":
			// SwiftShader handles WebGPU. Use WARP for ANGLE so canvas
			// compositing also works without a hardware GPU.
			args = append(args, "--use-angle=d3d11-warp")
		}
	}
	cmd := exec.CommandContext(ctx, browser, append(args, target)...)
	cmd.Stderr = os.Stderr
	html, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	_, raw, _ := strings.Cut(string(html), "<pre>")
	raw, _, ok := strings.Cut(raw, "</pre>")
	data, err := url.PathUnescape(raw)
	var report []string
	if !ok || err != nil || json.Unmarshal([]byte(data), &report) != nil {
		return fmt.Errorf("browser exited without a valid report")
	}
	if len(report) != len(c.pages) {
		return fmt.Errorf("received %d of %d browser results", len(report), len(c.pages))
	}
	failures := 0
	for i, result := range report {
		if words := strings.Fields(result); len(words) == 0 || words[0] != "PASS" {
			failures++
		}
		log.Print(c.pages[i], " ", result)
	}
	if failures != 0 {
		return fmt.Errorf("%d of %d browser checks failed", failures, len(report))
	}
	return nil
}

// Compile each package once. Interactive pages import their explanation
// from the same build as the handlers they run. Requests never run Go.
func compile(dir string, serial, exportPlan bool) []byte {
	log.Print("Building ", dir)
	args := []string{"run", "./cmd/lane", "build", "-o", "-"}
	if serial {
		args = append(args, "-serial-pipelines")
	}
	if exportPlan {
		args = append(args, "-export-plan")
	}
	cmd := exec.Command("go", append(args, "./"+dir)...)
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	if err != nil {
		log.Fatalf("build %s: %v", dir, err)
	}
	return output
}
