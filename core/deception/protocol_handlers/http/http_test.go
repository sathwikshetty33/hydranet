package http

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const settings = `{"server": "nginx/1.27.0",
 "responses": [
  {"method": "GET", "path": "/api/users", "headers": {"Content-Type": "application/json"}, "body": "[]"},
  {"method": "post", "path": "/api/users", "status": 201},
  {"path": "/any", "body": "any method"}],
 "default": {"status": 403, "body": "forbidden"}}`

func serve(t *testing.T, settings string) (*httptest.Server, func() []string) {
	t.Helper()
	h, err := New(json.RawMessage(settings))
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			h.Handle(context.Background(), protocolhandler.StreamSession{Conn: conn, Observe: func(r, o string) { log = append(log, r+" -> "+o) }})
			conn.Close()
		}
	}()
	return &httptest.Server{URL: "http://" + listener.Addr().String()}, func() []string {
		listener.Close()
		http.DefaultClient.CloseIdleConnections()
		<-done
		return log
	}
}

func TestAnswers(t *testing.T) {
	server, finish := serve(t, settings)
	for _, c := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"GET", "/api/users?token=s3cret&page=1", "", 200, "[]"},
		{"HEAD", "/api/users", "", 200, ""},
		{"POST", "/api/users", `{"password": "s3cret"}`, 201, ""},
		{"DELETE", "/any", "", 200, "any method"},
		{"GET", "/unknown", "", 403, "forbidden"},
		{"DELETE", "/api/users", "", 403, "forbidden"},
	} {
		request, _ := http.NewRequest(c.method, server.URL+c.path, strings.NewReader(c.body))
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(answer.Body)
		answer.Body.Close()
		if answer.StatusCode != c.status || string(body) != c.want {
			t.Errorf("%s %s: %d %q", c.method, c.path, answer.StatusCode, body)
		}
		if answer.Header.Get("Server") != "nginx/1.27.0" {
			t.Errorf("Server %q", answer.Header.Get("Server"))
		}
	}
	log := strings.Join(finish(), "\n")
	if strings.Contains(log, "s3cret") {
		t.Errorf("the log has a secret:\n%s", log)
	}
	if !strings.Contains(log, "GET /api/users?token&page -> 200") || !strings.Contains(log, "POST /api/users (22 bytes) -> 201") {
		t.Errorf("log:\n%s", log)
	}
}

func TestPathPatterns(t *testing.T) {
	server, finish := serve(t, `{"responses": [{"path": "/api/*", "body": "api"}, {"path": "/api/users/*", "body": "user"},
		{"path": "/api/users/me", "body": "me"}, {"method": "POST", "path": "/api/users/*", "status": 201}]}`)
	for path, want := range map[string]string{"/api/x/y": "api", "/api/users/7": "user", "/api/users/me": "me", "/api": "", "/other": ""} {
		answer, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(answer.Body)
		answer.Body.Close()
		if string(body) != want {
			t.Errorf("%s: %q", path, body)
		}
	}
	finish()
}

func TestDoesNotRevealTheLibrary(t *testing.T) {
	for _, request := range []string{"GET / HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n", "not http\r\n\r\n",
		"POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 99999999\r\n\r\n"} {
		server, finish := serve(t, `{}`)
		conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, request)
		answer, _ := io.ReadAll(conn)
		conn.Close()
		if !strings.HasPrefix(string(answer), "HTTP/1.1 4") || strings.Contains(strings.ToLower(string(answer)), "fasthttp") {
			t.Errorf("%q: %q", request, answer)
		}
		finish()
	}
}

func TestInvalidSettings(t *testing.T) {
	for _, s := range []string{`{"responses": [{"path": "x"}]}`, `{"responses": [{"path": "/", "status": 99}]}`, `{"unknown": 1}`,
		`{"responses": [{"path": "/"}, {"path": "/"}]}`, `{"default": {"path": "/"}}`} {
		if _, err := New(json.RawMessage(s)); err == nil {
			t.Errorf("%s was accepted", s)
		}
	}
}
