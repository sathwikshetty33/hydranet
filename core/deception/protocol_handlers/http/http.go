// Package http imitates an HTTP/1.x server with configured answers. HTTP/2 is
// in http2.go.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"

	"github.com/valyala/fasthttp"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const maxBody = 64 << 10

// Response is the answer to one method and path.
type Response struct {
	Method  string            `json:"method"` // empty: every method
	Path    string            `json:"path"`   // without the query; a final * matches every ending
	Status  int               `json:"status"` // default 200
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// Settings of an http profile. A request matches by method and path; the query is ignored.
// An exact path goes before a pattern, and a longer pattern before a shorter one.
// HEAD gets the answer of GET without the body, unless it has its own.
type Settings struct {
	Server    string     `json:"server"` // Server header; empty: none
	Responses []Response `json:"responses"`
	// Default answers everything else. Its default status is 404.
	Default Response `json:"default"`
}

type route struct{ method, path string }

type Handler struct {
	serverName string
	routes     map[route]Response
	patterns   []string // without the *, longest first
	fallback   Response
}

func New(raw json.RawMessage) (protocolhandler.StreamHandler, error) {
	var s Settings
	if err := protocolhandler.DecodeSettings(raw, &s); err != nil {
		return nil, fmt.Errorf("http settings: %w", err)
	}
	if s.Default.Method != "" || s.Default.Path != "" {
		return nil, fmt.Errorf("http settings: the default response has no method or path")
	}
	if s.Default.Status == 0 {
		s.Default.Status = fasthttp.StatusNotFound
	}
	h := &Handler{serverName: s.Server, routes: make(map[route]Response), fallback: s.Default}
	for _, r := range s.Responses {
		if !strings.HasPrefix(r.Path, "/") {
			return nil, fmt.Errorf("http settings: path %q must start with /", r.Path)
		}
		if r.Status == 0 {
			r.Status = fasthttp.StatusOK
		}
		key := route{strings.ToUpper(r.Method), r.Path}
		if _, ok := h.routes[key]; ok {
			return nil, fmt.Errorf("http settings: %s %s is listed twice", key.method, key.path)
		}
		h.routes[key] = r
		if prefix, ok := strings.CutSuffix(r.Path, "*"); ok && !slices.Contains(h.patterns, prefix) {
			h.patterns = append(h.patterns, prefix)
		}
	}
	for _, r := range append(s.Responses, s.Default) {
		if r.Status != 0 && (r.Status < 200 || r.Status > 599) {
			return nil, fmt.Errorf("http settings: invalid status %d", r.Status)
		}
	}
	slices.SortFunc(h.patterns, func(a, b string) int { return len(b) - len(a) })
	return h, nil
}

func (h *Handler) Protocol() string { return "http" }

func (h *Handler) Handle(ctx context.Context, session protocolhandler.StreamSession) error {
	if second, err := usesHTTP2(ctx, &session); err != nil {
		return err
	} else if second {
		h.serveHTTP2(session)
		return nil
	}
	server := fasthttp.Server{
		Name:                  h.serverName,
		NoDefaultServerHeader: true, // it would say "fasthttp"
		MaxRequestBodySize:    maxBody,
		Logger:                log.New(io.Discard, "", 0), // errors are in the session record
		Handler: func(ctx *fasthttp.RequestCtx) {
			answer := h.answer(string(ctx.Method()), string(ctx.Path()))
			for name, value := range answer.Headers {
				ctx.Response.Header.Set(name, value)
			}
			ctx.SetStatusCode(answer.Status)
			ctx.SetBodyString(answer.Body)
			var parameters []string
			for name := range ctx.QueryArgs().All() {
				parameters = append(parameters, string(name))
			}
			session.Observed(summary(string(ctx.Method()), string(ctx.Path()), parameters, len(ctx.PostBody())), fmt.Sprint(answer.Status))
		},
		ErrorHandler: func(ctx *fasthttp.RequestCtx, err error) {
			status := fasthttp.StatusBadRequest
			if errors.Is(err, fasthttp.ErrBodyTooLarge) {
				status = fasthttp.StatusRequestEntityTooLarge
			}
			ctx.SetStatusCode(status)
			ctx.SetBodyString(fasthttp.StatusMessage(status))
			ctx.SetConnectionClose()
			session.Observed("malformed or too large request", fmt.Sprint(status))
		},
	}
	return server.ServeConn(session.Conn)
}

func (h *Handler) answer(method, path string) Response {
	methods := []string{method, ""}
	if method == fasthttp.MethodHead {
		methods = []string{method, fasthttp.MethodGet, ""}
	}
	paths := []string{path}
	for _, prefix := range h.patterns {
		if strings.HasPrefix(path, prefix) {
			paths = append(paths, prefix+"*")
		}
	}
	for _, p := range paths {
		for _, m := range methods {
			if r, ok := h.routes[route{m, p}]; ok {
				return r
			}
		}
	}
	return h.fallback
}

// summary is the request line with the names of the query parameters, but not their
// values, and the size of the body. Headers are left out: they hold tokens and cookies.
func summary(method, path string, parameters []string, body int) string {
	text := method + " " + path
	if len(parameters) > 0 {
		text += "?" + strings.Join(parameters, "&")
	}
	if body > 0 {
		text += fmt.Sprintf(" (%d bytes)", body)
	}
	return text
}
