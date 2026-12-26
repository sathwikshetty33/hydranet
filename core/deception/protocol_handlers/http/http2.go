package http

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http2"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const maxStreams = 16 // requests at the same time on one connection

// usesHTTP2 starts TLS if the service speaks it. The client then chooses HTTP/2 in the
// handshake, and otherwise with its first bytes.
func usesHTTP2(ctx context.Context, session *protocolhandler.StreamSession) (bool, error) {
	if session.TLS != nil {
		config := session.TLS.Clone()
		config.NextProtos = []string{"h2", "http/1.1"}
		conn := tls.Server(session.Conn, config)
		if err := conn.HandshakeContext(ctx); err != nil {
			return false, fmt.Errorf("TLS handshake: %w", err)
		}
		session.Conn = conn
		return conn.ConnectionState().NegotiatedProtocol == "h2", nil
	}
	reader := bufio.NewReader(session.Conn)
	start, err := reader.Peek(len("PRI "))
	session.Conn = &peekedConn{session.Conn, reader}
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	return string(start) == "PRI ", err
}

type peekedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (h *Handler) serveHTTP2(session protocolhandler.StreamSession) {
	server := &http2.Server{MaxConcurrentStreams: maxStreams}
	server.ServeConn(session.Conn, &http2.ServeConnOpts{
		BaseConfig: &http.Server{ErrorLog: log.New(io.Discard, "", 0), MaxHeaderBytes: 16 << 10},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer := h.answer(r.Method, r.URL.Path)
			body, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxBody))
			if tooLarge := (&http.MaxBytesError{}); errors.As(err, &tooLarge) {
				answer = Response{Status: http.StatusRequestEntityTooLarge}
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8") // as in HTTP/1.x
			if h.serverName != "" {
				w.Header().Set("Server", h.serverName)
			}
			for name, value := range answer.Headers {
				w.Header().Set(name, value)
			}
			w.WriteHeader(answer.Status)
			if r.Method != http.MethodHead {
				io.WriteString(w, answer.Body)
			}
			session.Observed(summary(r.Method, r.URL.Path, names(r.URL.RawQuery), int(body)), fmt.Sprint(answer.Status))
		}),
	})
}

// names returns the names of the query parameters in their order.
func names(query string) []string {
	var out []string
	for part := range strings.SplitSeq(query, "&") {
		if name, _, _ := strings.Cut(part, "="); name != "" {
			if plain, err := url.QueryUnescape(name); err == nil {
				name = plain
			}
			out = append(out, name)
		}
	}
	return out
}
