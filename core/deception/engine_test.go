package deception

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const pod = "10.1.0.5:4000"

func profiles(t *testing.T, text string) []ServiceProfile {
	t.Helper()
	var out []ServiceProfile
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

const twoServices = `[
 {"name": "orders", "protocol": "http", "destinations": ["10.1.0.9:8080", "10.1.0.10:8080"],
  "settings": {"responses": [{"path": "/health", "body": "orders ok"}]}},
 {"name": "users", "protocol": "http", "destinations": ["10.1.0.11:8080"],
  "settings": {"responses": [{"path": "/health", "body": "users ok"}]}},
 {"name": "cache", "protocol": "redis", "destinations": ["10.1.0.12:6379"], "settings": {}}]`

func start(t *testing.T, change func(*Config)) (*Engine, chan *SessionRecord) {
	t.Helper()
	records := make(chan *SessionRecord, 100)
	config := Config{
		Address: "127.0.0.1:0", Metadata: trust("127.0.0.0/8"),
		Profiles: profiles(t, twoServices), MaxConnections: 10, MaxConnectionsPerSource: 5,
		IdleTimeout: 5 * time.Second, SessionTimeout: 10 * time.Second, Report: func(r *SessionRecord) { records <- r },
	}
	if change != nil {
		change(&config)
	}
	e, err := NewEngine(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := e.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return e, records
}

func dial(t *testing.T, e *Engine, source, destination string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", e.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, proxyHeader(source, destination))
	return conn
}

func get(t *testing.T, conn net.Conn, path string) string {
	t.Helper()
	io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: anything\r\n\r\n")
	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(answer.Body)
	return string(body)
}

func next(t *testing.T, records chan *SessionRecord) *SessionRecord {
	t.Helper()
	select {
	case r := <-records:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no session record")
		return nil
	}
}

func TestServicesOnOneListener(t *testing.T) {
	e, records := start(t, nil)
	orders, users := dial(t, e, pod, "10.1.0.10:8080"), dial(t, e, pod, "10.1.0.11:8080")
	if got := get(t, orders, "/health"); got != "orders ok" {
		t.Errorf("orders: %q", got)
	}
	if got := get(t, users, "/health"); got != "users ok" {
		t.Errorf("users: %q", got)
	}
	get(t, orders, "/login?password=hunter2") // same connection
	orders.Close()
	r := next(t, records)
	if r.Outcome != OutcomeCompleted || r.Profile != "orders" || r.Protocol != "http" || r.Source != pod ||
		r.Destination != "10.1.0.10:8080" || r.Requests != 2 {
		t.Errorf("record %+v", r)
	}
	if r.Exchanges[1] != (Exchange{"GET /login?password", "404"}) {
		t.Errorf("exchange %+v", r.Exchanges[1])
	}
}

func TestUnknownDestinationIsClosed(t *testing.T) {
	e, records := start(t, nil)
	conn := dial(t, e, pod, "10.1.0.99:8080")
	if data, _ := io.ReadAll(conn); len(data) != 0 {
		t.Errorf("got %q", data)
	}
	if r := next(t, records); r.Outcome != OutcomeUnknownDestination || r.Destination != "10.1.0.99:8080" {
		t.Errorf("record %+v", r)
	}
}

func TestLimitPerSource(t *testing.T) {
	e, records := start(t, func(c *Config) { c.MaxConnectionsPerSource = 1 })
	first := dial(t, e, pod, "10.1.0.12:6379")
	io.WriteString(first, "PING\r\n")
	io.ReadFull(first, make([]byte, 7)) // the session is running
	io.ReadAll(dial(t, e, "10.1.0.5:4001", "10.1.0.12:6379"))
	if r := next(t, records); r.Outcome != OutcomeOverLimit {
		t.Errorf("record %+v", r)
	}
	other := dial(t, e, "10.1.0.6:4000", "10.1.0.12:6379")
	io.WriteString(other, "PING\r\n")
	if _, err := io.ReadFull(other, make([]byte, 7)); err != nil {
		t.Errorf("another Pod was refused: %v", err)
	}
}

func TestLimitInTotal(t *testing.T) {
	e, records := start(t, func(c *Config) { c.MaxConnections = 1 })
	first := dial(t, e, pod, "10.1.0.12:6379")
	io.WriteString(first, "PING\r\n")
	io.ReadFull(first, make([]byte, 7))
	io.ReadAll(dial(t, e, "10.1.0.6:4000", "10.1.0.12:6379"))
	if r := next(t, records); r.Outcome != OutcomeOverLimit {
		t.Errorf("record %+v", r)
	}
}

func TestIdleAndOldSessionsEnd(t *testing.T) {
	for _, destination := range []string{"10.1.0.9:8080", "10.1.0.12:6379"} {
		e, records := start(t, func(c *Config) { c.IdleTimeout = 100 * time.Millisecond })
		io.ReadAll(dial(t, e, pod, destination))
		if r := next(t, records); r.DurationMS > 2000 {
			t.Errorf("%s: idle session took %d ms", destination, r.DurationMS)
		}
		e, records = start(t, func(c *Config) { c.SessionTimeout = 300 * time.Millisecond })
		conn := dial(t, e, pod, destination)
		for { // never idle
			if _, err := io.WriteString(conn, "G"); err != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if r := next(t, records); r.DurationMS > 2000 {
			t.Errorf("%s: session took %d ms", destination, r.DurationMS)
		}
	}
}

type panicking struct{}

func (panicking) Protocol() string { return "http" }
func (panicking) Handle(context.Context, protocolhandler.StreamSession) error {
	panic("bug")
}

func TestHandlerPanicDoesNotEndTheAgent(t *testing.T) {
	e, records := start(t, nil)
	e.registry.Load().services[netip.MustParseAddrPort("10.1.0.50:1")] = service{name: "broken", handler: panicking{}}
	io.ReadAll(dial(t, e, pod, "10.1.0.50:1"))
	if r := next(t, records); r.Outcome != OutcomeHandlerPanic {
		t.Errorf("record %+v", r)
	}
	if got := get(t, dial(t, e, pod, "10.1.0.9:8080"), "/health"); got != "orders ok" {
		t.Errorf("after the panic: %q", got)
	}
}

func TestShutdownClosesSessions(t *testing.T) {
	e, _ := start(t, nil)
	conn := dial(t, e, pod, "10.1.0.12:6379")
	io.WriteString(conn, "PING\r\n")
	io.ReadFull(conn, make([]byte, 7))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("the connection is still open")
	}
}

func TestInvalidProfiles(t *testing.T) {
	for name, text := range map[string]string{
		"none":                  `[]`,
		"same destination":      strings.Replace(twoServices, "10.1.0.11:8080", "10.1.0.9:8080", 1),
		"same name":             strings.Replace(twoServices, `"users"`, `"orders"`, 1),
		"unsupported protocol":  strings.Replace(twoServices, `"redis"`, `"smtp"`, 1),
		"typing mistake":        strings.Replace(twoServices, `"body"`, `"bdoy"`, 1),
		"port 0":                strings.Replace(twoServices, "10.1.0.12:6379", "10.1.0.12:0", 1),
		"without a destination": `[{"name": "a", "protocol": "http"}]`,
		"service without name":  `[{"name": "a", "protocol": "http", "service": "shop"}]`,
		"same service":          `[{"name": "a", "protocol": "http", "service": "shop/a"}, {"name": "b", "protocol": "http", "service": "shop/a"}]`,
		"no certificate":        `[{"name": "a", "protocol": "http", "service": "shop/a", "tls": {"cert_file": "/none", "key_file": "/none"}}]`,
	} {
		if _, err := NewRegistry(profiles(t, text)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// fakeEndpoints keeps the update function of the engine.
type fakeEndpoints struct {
	update func(map[ServicePort][]netip.AddrPort)
}

func (f *fakeEndpoints) Watch(_ context.Context, _ []ServicePort, update func(map[ServicePort][]netip.AddrPort)) error {
	f.update = update
	return nil
}

func TestFollowsTheServicesPods(t *testing.T) {
	endpoints := &fakeEndpoints{}
	e, records := start(t, func(c *Config) {
		c.Endpoints = endpoints
		c.Profiles = append(c.Profiles, profiles(t, `[{"name": "api", "protocol": "http", "service": "shop/api", "settings": {"default": {"body": "api"}}}]`)...)
		c.PodName = func(_ context.Context, a netip.Addr) string { return "shop/pod-" + a.String() }
	})
	set := func(addresses ...string) {
		var list []netip.AddrPort
		for _, a := range addresses {
			list = append(list, netip.MustParseAddrPort(a))
		}
		endpoints.update(map[ServicePort][]netip.AddrPort{{"shop", "api", ""}: list})
	}
	set("10.1.0.60:80", "10.1.0.9:8080") // the second is a fixed destination of orders
	if got := get(t, dial(t, e, pod, "10.1.0.60:80"), "/"); got != "api" {
		t.Errorf("got %q", got)
	}
	if got := get(t, dial(t, e, pod, "10.1.0.9:8080"), "/health"); got != "orders ok" {
		t.Errorf("a fixed destination was replaced: %q", got)
	}
	set("10.1.0.61:80")
	if data, _ := io.ReadAll(dial(t, e, pod, "10.1.0.60:80")); len(data) != 0 {
		t.Errorf("the old Pod still answers: %q", data)
	}
	if r := next(t, records); r.Outcome != OutcomeUnknownDestination || r.Pod != "shop/pod-10.1.0.5" {
		t.Errorf("record %+v", r)
	}
	if got := get(t, dial(t, e, pod, "10.1.0.61:80"), "/"); got != "api" {
		t.Errorf("the new Pod: %q", got)
	}
	if _, err := NewEngine(Config{Address: "a", Metadata: ProxyV2Adapter{}, MaxConnections: 1, MaxConnectionsPerSource: 1, IdleTimeout: 1,
		SessionTimeout: 1, Profiles: profiles(t, `[{"name": "a", "protocol": "http", "service": "a/b"}]`)}); err == nil {
		t.Error("a Service was accepted without a way to look it up")
	}
}

func TestUpdate(t *testing.T) {
	endpoints := &fakeEndpoints{}
	e, _ := start(t, func(c *Config) { c.Endpoints = endpoints })
	if err := e.Update(profiles(t, `[{"name": "new", "protocol": "http", "service": "shop/new", "settings": {"default": {"body": "new"}}}]`)); err != nil {
		t.Fatal(err)
	}
	endpoints.update(map[ServicePort][]netip.AddrPort{{"shop", "new", ""}: {netip.MustParseAddrPort("10.1.0.9:8080")}})
	if got := get(t, dial(t, e, pod, "10.1.0.9:8080"), "/health"); got != "new" {
		t.Errorf("got %q", got)
	}
	if err := e.Update(profiles(t, `[{"name": "a", "protocol": "smtp"}]`)); err == nil {
		t.Error("invalid profiles were accepted")
	}
	if got := get(t, dial(t, e, pod, "10.1.0.9:8080"), "/"); got != "new" {
		t.Errorf("after invalid profiles: %q", got)
	}
}

func TestTLS(t *testing.T) {
	certFile, keyFile := certificate(t)
	settings := fmt.Sprintf(`"tls": {"cert_file": %q, "key_file": %q}`, certFile, keyFile)
	e, _ := start(t, func(c *Config) {
		c.Profiles = profiles(t, `[{"name": "web", "protocol": "http", "destinations": ["10.1.0.9:443"], "settings": {"default": {"body": "secure"}}, `+settings+`},
			{"name": "cache", "protocol": "redis", "destinations": ["10.1.0.9:6379"], `+settings+`},
			{"name": "pg", "protocol": "postgres", "destinations": ["10.1.0.9:5432"], `+settings+`}]`)
	})
	secure := func(conn net.Conn) net.Conn { return tls.Client(conn, &tls.Config{InsecureSkipVerify: true}) }
	if got := get(t, secure(dial(t, e, pod, "10.1.0.9:443")), "/"); got != "secure" {
		t.Errorf("https: %q", got)
	}
	cache := secure(dial(t, e, pod, "10.1.0.9:6379"))
	io.WriteString(cache, "PING\r\n")
	answer := make([]byte, 7)
	if io.ReadFull(cache, answer); string(answer) != "+PONG\r\n" {
		t.Errorf("redis: %q", answer)
	}
	pg := dial(t, e, pod, "10.1.0.9:5432")
	pg.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}) // SSLRequest
	if io.ReadFull(pg, answer[:1]); answer[0] != 'S' {
		t.Errorf("postgres answered %q", answer[:1])
	}
	pg = secure(pg)
	io.WriteString(pg, "\x00\x00\x00\x10\x00\x03\x00\x00user\x00a\x00\x00")
	if io.ReadFull(pg, answer[:1]); answer[0] != 'R' {
		t.Errorf("postgres over TLS answered %q", answer[:1])
	}
}

func certificate(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1)}, &x509.Certificate{}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	certFile, keyFile = filepath.Join(t.TempDir(), "tls.crt"), filepath.Join(t.TempDir(), "tls.key")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
	return certFile, keyFile
}

func TestSessionLogIsBounded(t *testing.T) {
	r := &SessionRecord{}
	for range 1000 {
		r.observe(strings.Repeat("x", 5000), "ok")
	}
	if line, _ := json.Marshal(r); r.Requests != 1000 || len(line) > 15000 {
		t.Errorf("%d requests, %d bytes", r.Requests, len(line))
	}
}
