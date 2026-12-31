// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package preview serves the compiled examples over HTTP/2 on loopback.
package preview

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"code.hybscloud.com/iobuf"
	"code.hybscloud.com/iox"
	"code.hybscloud.com/zh2"
	"code.hybscloud.com/zh2/route"
)

// Server shares the fixed routes across connections. Each connection owns
// its own HTTP/2 state and all of its stream callbacks.
type Server struct {
	listener net.Listener
	config   *tls.Config
	options  zh2.Options
	pool     *iobuf.BoundedPool[*connection]
}

// A slot keeps its input buffer and HTTP/2 storage across browser runs.
type connection struct {
	core  *zh2.Conn
	input [16 << 10]byte
}

// Listen binds a loopback port for up to eight concurrent connections.
// Pass zero for a free port. Keep the file bytes immutable until Serve returns.
func Listen(port int, certificate tls.Certificate, files map[string][]byte) (*Server, error) {
	const streams = 8
	// One HEADERS and at most one DATA command per stream. The core
	// splits an admitted body into frames as peer credit becomes available.
	opts := zh2.Options{
		Streams: streams, Commands: 2 * streams, Loans: 1,
		OnComplete: func(t zh2.Ticket) { _ = t.Return() },
	}
	for _, data := range files {
		opts.CommandBytes = max(opts.CommandBytes, len(data))
	}
	opts.OnHeaders = routes(files).Wrap(nil)
	l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	pool := iobuf.NewBoundedPool[*connection](8)
	pool.Fill(func() *connection { return new(connection) })
	pool.SetNonblock(true)
	return &Server{listener: l, options: opts, pool: pool, config: &tls.Config{
		Certificates: []tls.Certificate{certificate},
		NextProtos:   []string{"h2"},
	}}, nil
}

// URL is the origin of the preview, without a trailing slash.
func (s *Server) URL() string { return "https://" + s.listener.Addr().String() }

// Close stops the listener and causes Serve to close active connections.
func (s *Server) Close() error { return s.listener.Close() }

// Serve runs each TLS connection on one owner and waits for them all on exit.
func (s *Server) Serve() error {
	ctx, cancel := context.WithCancel(context.Background())
	var owners sync.WaitGroup
	defer owners.Wait()
	defer cancel()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		slot, err := s.pool.Get()
		if err != nil {
			conn.Close()
			if iox.IsWouldBlock(err) {
				continue
			}
			return err
		}
		owners.Go(func() {
			defer s.release(slot)
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			err := s.pool.Value(slot).serve(tls.Server(conn, s.config), s.options)
			if err != nil && ctx.Err() == nil && !errors.Is(err, iox.EOF) {
				log.Print(err)
			}
		})
	}
}

func (s *Server) release(slot int) {
	var backoff iox.Backoff
	for iox.IsWouldBlock(s.pool.Put(slot)) {
		backoff.Wait()
	}
}

func (p *connection) serve(conn *tls.Conn, options zh2.Options) error {
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	if err := conn.Handshake(); err != nil {
		return err
	}
	if conn.ConnectionState().NegotiatedProtocol != "h2" {
		return errors.New("preview requires HTTP/2")
	}
	if p.core == nil {
		var err error
		p.core, err = zh2.NewConn(zh2.ServerRole, options)
		if err != nil {
			return err
		}
	} else if err := p.core.Reuse(zh2.ServerRole); err != nil {
		return err
	}
	c := p.core
	defer c.Abort(zh2.ErrClosed)
	if err := c.Start(); err != nil {
		return err
	}
	for {
		if err := conn.SetDeadline(time.Now().Add(2 * time.Minute)); err != nil {
			return err
		}
		if err := flush(c, conn); err != nil {
			return err
		}
		n, readErr := conn.Read(p.input[:])
		for data := p.input[:n]; len(data) > 0; {
			used, err := c.Input(data, 32)
			data = data[used:]
			if c.Closed() || iox.IsFailure(err) {
				return err
			}
		}
		if readErr != nil {
			return readErr
		}
	}
}

func flush(c *zh2.Conn, conn *tls.Conn) error {
	for {
		out, err := c.NextOutput()
		if iox.IsWouldBlock(err) {
			return nil
		}
		if err != nil {
			return err
		}
		ready, err := out.Ready()
		if !ready {
			_ = out.Discard()
			if err != nil {
				return err
			}
			continue
		}
		if err := out.Accept(); err != nil {
			_ = out.Discard()
			return err
		}
		n, writeErr := conn.Write(out.Bytes())
		if err := out.Advance(n, writeErr); err != nil {
			return err
		}
	}
}

func routes(files map[string][]byte) route.Handler {
	type asset struct {
		headers []zh2.Header
		body    []byte
	}
	assets := make(map[string]asset, len(files))
	for name, body := range files {
		media := "text/html; charset=utf-8"
		switch path.Ext(name) {
		case ".mjs":
			media = "text/javascript; charset=utf-8"
		case ".css":
			media = "text/css; charset=utf-8"
		}
		h := []zh2.Header{
			{Name: ":status", Value: "200"},
			{Name: "content-type", Value: media},
			{Name: "cache-control", Value: "no-store"},
		}
		if name != "/checks" {
			h = append(h, zh2.Header{Name: "content-length", Value: strconv.Itoa(len(body))})
		}
		assets[name] = asset{h, body}
	}
	missing := []zh2.Header{{Name: ":status", Value: "404"}}
	method := []zh2.Header{{Name: ":status", Value: "405"}, {Name: "allow", Value: "GET, HEAD"}}
	return func(stream zh2.StreamRef, target route.Target, _ bool) {
		name, _, _ := strings.Cut(target.RawPath(), "?")
		file, found := assets[name]
		var err error
		switch {
		case target.Method() != "GET" && target.Method() != "HEAD":
			_, err = stream.SendHeaders(method, true)
		case !found:
			_, err = stream.SendHeaders(missing, true)
		default:
			head := target.Method() == "HEAD" || len(file.body) == 0
			_, err = stream.SendHeaders(file.headers, head)
			if err == nil && !head {
				// The verifier replaces its open document after all pages finish.
				_, err = stream.SendData(file.body, name != "/checks")
			}
		}
		if err != nil {
			log.Printf("preview response: %v", err)
			_ = stream.Reset(zh2.ErrCodeInternalError)
		}
	}
}
