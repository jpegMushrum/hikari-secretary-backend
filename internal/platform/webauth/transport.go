package webauth

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"syscall"
	"time"
)

// Each Telegram client wraps its own connection pool for diagnostics.
// Never pass request URLs, headers, payloads or raw errors to the logger.
type loginTransport struct {
	base   http.RoundTripper
	logger *slog.Logger
}

func (t loginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	stage := "token_exchange"
	if req.URL.Path == "/.well-known/jwks.json" {
		stage = "jwks"
	}
	start := time.Now()
	trace := &loginTrace{phase: "connection"}
	ctx := httptrace.WithClientTrace(req.Context(), trace.hooks())
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	finish := func(err error) {
		logger := t.logger.With("stage", stage, "duration_ms", time.Since(start).Milliseconds())
		phase, connection, version, protocol := trace.snapshot()
		if resp != nil {
			phase = "read_body"
			protocol = resp.Proto
			if resp.TLS != nil {
				version = resp.TLS.Version
			}
			logger = logger.With("http_status", resp.StatusCode)
		}
		if connection != "" {
			logger = logger.With("connection", connection)
		}
		if version != 0 {
			logger = logger.With("tls", tls.VersionName(version))
		}
		if protocol != "" {
			logger = logger.With("http", protocol)
		}
		const message = "Telegram login HTTP"
		switch {
		case err != nil:
			logger.Warn(message, "phase", phase, "result", networkReason(err, phase))
		case resp.StatusCode != http.StatusOK:
			logger.Warn(message, "result", "http_status")
		default:
			logger.Info(message, "result", "ok")
		}
	}
	if err != nil {
		finish(err)
	} else {
		// RoundTrip only waits for headers. The key download may fail later.
		resp.Body = &loginBody{ReadCloser: resp.Body, finish: finish}
	}
	return resp, err
}

type loginBody struct {
	io.ReadCloser
	finish func(error)
	once   sync.Once
}

func (b *loginBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.once.Do(func() { b.finish(err) })
	}
	return n, err
}

func (b *loginBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.finish(err) })
	return err
}

// httptrace callbacks can run concurrently, even after RoundTrip returns.
type loginTrace struct {
	mu                          sync.Mutex
	phase, connection, protocol string
	version                     uint16
}

func (tr *loginTrace) snapshot() (string, string, uint16, string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.phase, tr.connection, tr.version, tr.protocol
}

func (tr *loginTrace) setPhase(phase string) {
	tr.mu.Lock()
	tr.phase = phase
	tr.mu.Unlock()
}

func (tr *loginTrace) hooks() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { tr.setPhase("dns") },
		ConnectStart:      func(string, string) { tr.setPhase("connect") },
		TLSHandshakeStart: func() { tr.setPhase("tls_handshake") },
		GotConn: func(info httptrace.GotConnInfo) {
			tr.mu.Lock()
			defer tr.mu.Unlock()
			tr.phase = "write_request"
			tr.connection = "new"
			if info.Reused {
				tr.connection = "reused"
			}
			if conn, ok := info.Conn.(*tls.Conn); ok {
				state := conn.ConnectionState()
				tr.version = state.Version
				switch state.NegotiatedProtocol {
				case "h2":
					tr.protocol = "HTTP/2.0"
				case "http/1.1":
					tr.protocol = "HTTP/1.1"
				}
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				tr.setPhase("wait_headers")
			}
		},
	}
}

func networkReason(err error, phase string) string {
	var cert *tls.CertificateVerificationError
	var dns *net.DNSError
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &cert):
		return "certificate_error"
	case errors.As(err, &dns):
		return "dns_error"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.EPIPE):
		return "broken_pipe"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed):
		return "connection_closed"
	case phase == "tls_handshake":
		return "tls_error"
	default:
		return "network_error"
	}
}
