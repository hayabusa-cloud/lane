// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package preview_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"code.hybscloud.com/lane/examples/internal/preview"
)

// Use an independent HTTP/2 implementation and trust only this preview key.
func start(t *testing.T, files map[string][]byte) (string, *http.Client) {
	t.Helper()
	cert, pin, err := preview.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(cert.Leaf.RawSubjectPublicKeyInfo)
	if pin != base64.StdEncoding.EncodeToString(hash[:]) {
		t.Fatal("wrong browser pin")
	}
	server, err := preview.Listen(0, cert, files)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve() }()
	roots := x509.NewCertPool()
	roots.AddCert(cert.Leaf)
	var protocols http.Protocols
	protocols.SetHTTP2(true)
	tr := &http.Transport{
		Protocols:       &protocols,
		TLSClientConfig: &tls.Config{RootCAs: roots},
		MaxConnsPerHost: 1,
		HTTP2:           &http.HTTP2Config{MaxReceiveBufferPerStream: 32 << 10},
	}
	t.Cleanup(func() {
		defer tr.CloseIdleConnections()
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server left active connections open")
		}
	})
	return server.URL(), &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func TestAssets(t *testing.T) {
	origin, client := start(t, map[string][]byte{
		"/": []byte("home"), "/site.css": []byte("css"), "/empty": nil, "/app.mjs": []byte("export const plan = 'ok';"),
	})
	for _, test := range []struct {
		method, path string
		status       int
		media, body  string
	}{
		{"GET", "/?measure", 200, "text/html", "home"},
		{"GET", "/site.css", 200, "text/css", "css"},
		{"GET", "/app.mjs", 200, "text/javascript", "export const plan = 'ok';"},
		{"GET", "/empty", 200, "text/html", ""},
		{"HEAD", "/", 200, "text/html", ""},
		{"GET", "/main.go", 404, "", ""},
		{"GET", "/../site.css", 404, "", ""},
		{"POST", "/checks", 405, "", ""},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			req, err := http.NewRequest(test.method, origin+test.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.ProtoMajor != 2 || resp.TLS.NegotiatedProtocol != "h2" ||
				resp.StatusCode != test.status || string(body) != test.body ||
				!strings.HasPrefix(resp.Header.Get("Content-Type"), test.media) {
				t.Fatalf("%s %s %v %q, %v", resp.Proto, resp.Status, resp.Header, body, err)
			}
			if test.method == "HEAD" && resp.ContentLength != 4 {
				t.Errorf("HEAD length = %d", resp.ContentLength)
			}
			if test.status == 405 && resp.Header.Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow = %q", resp.Header.Get("Allow"))
			}
		})
	}
}

func TestOpenCheck(t *testing.T) {
	module := bytes.Repeat([]byte("export {};\n"), 12000)
	origin, client := start(t, map[string][]byte{
		"/checks": []byte("run"), "/app.mjs": module,
	})
	// Keep the document open across more requests than the command budget.
	// Each module exceeds both a DATA frame and the client's flow window.
	for range 10 {
		page, err := client.Get(origin + "/checks")
		if err != nil {
			t.Fatal(err)
		}
		var prefix [3]byte
		if _, err := io.ReadFull(page.Body, prefix[:]); err != nil || string(prefix[:]) != "run" || page.ContentLength != -1 {
			t.Fatalf("open page %q, length %d, %v", prefix, page.ContentLength, err)
		}
		for range 10 {
			resp, err := client.Get(origin + "/app.mjs")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || !bytes.Equal(body, module) || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") {
				t.Fatalf("%s %v, read %d bytes: %v", resp.Status, resp.Header, len(body), err)
			}
		}
		// Drop the unfinished page and reconnect through a full pool rotation.
		page.Body.Close()
		client.CloseIdleConnections()
	}
}

func TestRequiresHTTP2(t *testing.T) {
	origin, client := start(t, nil)
	addr := strings.TrimPrefix(origin, "https://")
	for _, protocols := range [][]string{{"http/1.1"}, nil} {
		config := client.Transport.(*http.Transport).TLSClientConfig.Clone()
		config.NextProtos = protocols
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, config)
		if err != nil {
			if len(protocols) == 0 || !strings.Contains(err.Error(), "no application protocol") {
				t.Fatalf("ALPN %v: %v", protocols, err)
			}
			continue
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var b [1]byte
		n, err := conn.Read(b[:])
		conn.Close()
		if n != 0 || err != io.EOF {
			t.Fatalf("ALPN %v: got %d bytes, %v", protocols, n, err)
		}
	}
}

func TestConnectionLimit(t *testing.T) {
	origin, client := start(t, nil)
	addr := strings.TrimPrefix(origin, "https://")
	config := client.Transport.(*http.Transport).TLSClientConfig.Clone()
	config.NextProtos = []string{"h2"}
	dial := func() (*tls.Conn, error) {
		return tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, config)
	}
	for range 8 {
		conn, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	if extra, err := dial(); err == nil {
		extra.Close()
		t.Fatal("server admitted a ninth connection while all slots were held")
	}
}
