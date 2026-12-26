package postgres

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const users = `{"database": "app", "queries": [{"query": "SELECT id, name FROM users;", "columns": ["id", "name"], "rows": [["1", "alice"], ["2", "bob"]]}]}`

func message(kind byte, parts ...string) string {
	body := strings.Join(parts, "")
	return string(kind) + string(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))) + body
}

func startup(code uint32, parameters string) string {
	return string(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(len(parameters)+8)), code)) + parameters
}

// talk sends the input and returns the types of the answers, everything as text, and the log.
func talk(t *testing.T, settings, input string) (kinds, text, log string) {
	t.Helper()
	h, err := New(json.RawMessage(settings))
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	client.SetDeadline(time.Now().Add(5 * time.Second))
	var lines []string
	go func() {
		h.Handle(context.Background(), protocolhandler.StreamSession{Conn: server, Observe: func(r, o string) { lines = append(lines, r+" -> "+o) }})
		server.Close()
	}()
	go io.WriteString(client, input)
	out, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}
	for rest := string(out); rest != ""; {
		if rest[0] == 'N' && (len(rest) == 1 || rest[1] != 0) { // the answer to a TLS request
			kinds, rest = kinds+"N", rest[1:]
			continue
		}
		size := int(binary.BigEndian.Uint32([]byte(rest[1:5]))) + 1
		if rest[0] != 'S' && rest[0] != 'K' {
			kinds += rest[:1]
			if rest[0] == 'Z' {
				kinds += rest[5:6]
			}
		}
		rest = rest[size:]
	}
	return kinds, string(out), strings.Join(lines, "\n")
}

var (
	login = startup(protocol3, "user\x00app\x00database\x00app\x00\x00") + message('p', "s3cret\x00")
	bye   = message('X')
)

func TestLogin(t *testing.T) {
	if kinds, _, log := talk(t, users, startup(sslRequest, "")+login+bye); kinds != "NRRZI" || log != "login user=app database=app -> accepted" {
		t.Errorf("%s, log %s", kinds, log)
	}
	for settings, want := range map[string]string{
		`{"auth": "reject"}`:                     "password authentication failed",
		`{"database": "other"}`:                  `database "app" does not exist`,
		`{"username": "admin"}`:                  "password authentication failed",
		`{"username": "admin", "auth": "trust"}`: `role "app" does not exist`,
	} {
		if kinds, text, _ := talk(t, settings, login); !strings.HasSuffix(kinds, "E") || !strings.Contains(text, want) {
			t.Errorf("%s: %s %q", settings, kinds, text)
		}
	}
}

func TestSimpleQueries(t *testing.T) {
	kinds, text, log := talk(t, users, login+message('Q', "select id,  name FROM users\x00")+message('Q', "BEGIN\x00")+
		message('Q', "SELECT pg_read_file('it''s s3cret')\x00")+message('Q', "SELECT id, name FROM users\x00")+message('Q', "ROLLBACK\x00")+message('Q', "\x00")+bye)
	if kinds != "RRZI"+"TDDCZI"+"CZT"+"EZE"+"EZE"+"CZI"+"IZI" {
		t.Error(kinds)
	}
	if !strings.Contains(text, "alice") || !strings.Contains(text, "permission denied") || !strings.Contains(text, "SELECT 2") {
		t.Errorf("%q", text)
	}
	if strings.Contains(log, "s3cret") || !strings.Contains(log, "SELECT pg_read_file('?') -> error") {
		t.Errorf("log:\n%s", log)
	}
}

func TestSavepoint(t *testing.T) {
	in := login
	for _, q := range []string{"BEGIN", "SAVEPOINT a", "DROP TABLE users", "SELECT 1", "ROLLBACK TO SAVEPOINT a", "RELEASE a", "COMMIT"} {
		in += message('Q', q+"\x00")
	}
	if kinds, _, _ := talk(t, users, in+bye); kinds != "RRZI"+"CZT"+"CZT"+"EZE"+"EZE"+"CZT"+"CZT"+"CZI" {
		t.Error(kinds)
	}
}

func TestChangesLastForTheSession(t *testing.T) {
	const settings = `{"writable": true, "tables": {"t": {"columns": ["id int", "a"], "rows": [["1", "x"]]}}}`
	in := login
	for _, q := range []string{"INSERT INTO t (a) VALUES ('first')", "BEGIN", "DELETE FROM t", "ROLLBACK", "SELECT a FROM t WHERE id = 2"} {
		in += message('Q', q+"\x00")
	}
	in += message('P', "\x00INSERT INTO t (a) VALUES ('second') RETURNING id\x00\x00\x00") + message('B', "\x00\x00\x00\x00\x00\x00\x00\x00") +
		message('D', "P\x00") + message('E', "\x00\x00\x00\x00\x00") + message('S') + message('Q', "SELECT count(*) FROM t\x00")
	kinds, text, _ := talk(t, settings, in+bye)
	if kinds != "RRZI"+"CZI"+"CZT"+"CZT"+"CZI"+"TDCZI"+"12TDCZI"+"TDCZI" {
		t.Error(kinds)
	}
	for _, want := range []string{"INSERT 0 1\x00", "DELETE 2\x00", "\x00\x05first", "\x00\x00\x00\x013"} { // three rows, so Describe did not insert
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %q", want, text)
		}
	}
}

func TestExtendedQueries(t *testing.T) {
	sync := message('S')
	run := func(query string) string {
		return message('P', "\x00"+query+"\x00\x00\x00") + message('B', "\x00\x00\x00\x00\x00\x00\x00\x00") +
			message('D', "P\x00") + message('E', "\x00\x00\x00\x00\x00") + sync
	}
	kinds, _, _ := talk(t, users, login+run("SELECT id, name FROM users")+run("SET x = 1")+run("DROP TABLE users")+
		message('P', "s1\x00SELECT $1, $2\x00\x00\x00")+message('D', "Ss1\x00")+sync+message('B', "\x00none\x00")+message('E', "\x00")+sync+bye)
	if kinds != "RRZI"+"12TDDCZI"+"12nCZI"+"12nEZI"+"1tnZI"+"EZI" {
		t.Error(kinds)
	}
}

func TestLimitsAndBrokenInput(t *testing.T) {
	kinds, _, _ := talk(t, users, login+strings.Repeat(message('P', "\x00"+strings.Repeat("x", 60000)+"\x00\x00\x00"), 6)+message('S')+bye)
	if kinds != "RRZI1111"+"EZI" {
		t.Error(kinds)
	}
	for _, bad := range []string{"\x00\x00\x00\x01aaaa", "\xff\xff\xff\xffaaaa", startup(cancelRequest, "12345678"), startup(protocol3, "user"),
		login + "Q\xff\xff\xff\xff", login + message('D') + message('C') + message('B') + message('E') + message('P') + message('z') + bye} {
		client, server := net.Pipe()
		h, _ := New(nil)
		done := make(chan struct{})
		go func() {
			h.Handle(context.Background(), protocolhandler.StreamSession{Conn: server})
			server.Close()
			close(done)
		}()
		go func() { io.WriteString(client, bad); client.Close() }()
		io.Copy(io.Discard, client)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%.20q does not end", bad)
		}
	}
}
