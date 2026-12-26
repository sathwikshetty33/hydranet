package mysql

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const shop = `{"database": "shop", "tables": {"users": {"columns": ["id", "name"], "rows": [["1", "ann"], ["2", "bob"]]}}}`

func packet(sequence byte, body string) string {
	return string([]byte{byte(len(body)), byte(len(body) >> 8), byte(len(body) >> 16), sequence}) + body
}

func login(user, password, database, plugin string) string {
	capabilities := uint32(clientConnectWithDB | clientSecure | clientPluginAuth)
	body := string(binary.LittleEndian.AppendUint32(nil, capabilities)) + strings.Repeat("\x00", 28)
	return packet(1, body+user+"\x00"+string(rune(len(password)))+password+database+"\x00"+plugin+"\x00")
}

// talk sends the input and returns the first byte and text of every answer, and the log.
func talk(t *testing.T, settings, input string) ([]string, string) {
	t.Helper()
	h, err := New(json.RawMessage(settings))
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	client.SetDeadline(time.Now().Add(5 * time.Second))
	var log []string
	go func() {
		h.Handle(context.Background(), protocolhandler.StreamSession{Conn: server, Observe: func(r, o string) { log = append(log, r+" -> "+o) }})
		server.Close()
	}()
	go io.WriteString(client, input)
	out, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}
	var answers []string
	for len(out) >= 4 {
		size := int(out[0]) | int(out[1])<<8 | int(out[2])<<16
		answers = append(answers, string(out[4:4+size]))
		out = out[4+size:]
	}
	return answers, strings.Join(log, "\n")
}

func TestLogin(t *testing.T) {
	quit := packet(0, "\x01")
	answers, log := talk(t, shop, login("app", "s3cret", "shop", nativePassword)+quit)
	if len(answers) != 2 || !strings.Contains(answers[0], "MariaDB") || answers[1][0] != 0 || log != "login user=app database=shop -> accepted" {
		t.Errorf("%q, log %s", answers, log)
	}
	if answers, _ := talk(t, shop, login("app", "s3cret", "shop", cachingSHA2)+quit); len(answers) != 3 || answers[1] != "\x01\x03" {
		t.Errorf("caching_sha2_password: %q", answers)
	}
	for settings, want := range map[string]string{
		`{"auth": "reject"}`:    "#28000Access denied for user 'app'@'localhost' (using password: YES)",
		`{"username": "admin"}`: "#28000Access denied",
		`{"database": "other"}`: "#42000Unknown database 'shop'",
	} {
		if answers, _ := talk(t, settings, login("app", "s3cret", "shop", nativePassword)); len(answers) != 2 || !strings.Contains(answers[1], want) {
			t.Errorf("%s: %q", settings, answers)
		}
	}
}

func TestQueries(t *testing.T) {
	in := login("app", "x", "shop", nativePassword)
	for _, q := range []string{"\x03SELECT name FROM users WHERE id = 2", "\x03SELECT * FROM cards WHERE n = 's3cret'", "\x03DELETE FROM users", "\x03SET NAMES utf8mb4", "\x02shop", "\x02mysql", "\x0e", "\x99"} {
		in += packet(0, q)
	}
	answers, log := talk(t, shop, in+packet(0, "\x01"))
	got := fmt.Sprintf("%q", answers[2:])
	for _, want := range []string{`"\x01"`, `"\x03bob"`, "Table 'shop.cards' doesn't exist", "DELETE command denied to user 'app'@'localhost' for table `shop`.`users`", "to database 'mysql'"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	if len(answers) != 2+5+7 {
		t.Errorf("%d answers", len(answers))
	}
	if strings.Contains(log, "s3cret") || !strings.Contains(log, "SELECT * FROM cards WHERE n = '?' -> error") {
		t.Errorf("log:\n%s", log)
	}
}

func TestChangesAndRollback(t *testing.T) {
	in := login("app", "x", "shop", nativePassword)
	for _, q := range []string{"SET autocommit=0", "INSERT INTO users (name) VALUES ('eve')", "COMMIT", "DELETE FROM users", "ROLLBACK", "SELECT count(*) FROM users"} {
		in += packet(0, "\x03"+q)
	}
	settings := strings.Replace(shop, `"database"`, `"writable": true, "database"`, 1)
	settings = strings.Replace(settings, `"id"`, `"id int"`, 1)
	answers, _ := talk(t, settings, in+packet(0, "\x01"))
	if insert := answers[3]; insert[:3] != "\x00\x01\x03" { // one row, number 3
		t.Errorf("insert %q", insert)
	}
	if row := answers[len(answers)-2]; row != "\x013" {
		t.Errorf("count %q", row)
	}
}

func TestPreparedStatement(t *testing.T) {
	in := login("app", "x", "shop", nativePassword) + packet(0, "\x16SELECT name FROM users WHERE id = ? AND name <> 'a?'") +
		packet(0, "\x17\x01\x00\x00\x00\x00\x01\x00\x00\x00") + packet(0, "\x19\x01\x00\x00\x00") + packet(0, "\x17\x01\x00\x00\x00") + packet(0, "\x17") + packet(0, "\x01")
	answers, _ := talk(t, shop, in)
	// prepared: 1 column, 1 parameter
	if !bytes.HasPrefix([]byte(answers[2]), []byte{0, 1, 0, 0, 0, 1, 0, 1, 0}) {
		t.Errorf("prepared %q", answers[2])
	}
	if row := answers[len(answers)-5]; row != "\x00\x00\x03ann" {
		t.Errorf("row %q", row)
	}
	if last := answers[len(answers)-2]; !strings.Contains(last, "Unknown prepared statement") {
		t.Errorf("after close: %q", last)
	}
}

func TestBrokenInput(t *testing.T) {
	in := login("app", "x", "shop", nativePassword)
	for _, bad := range []string{"", "\x00", packet(1, ""), packet(1, "short"), "\xff\xff\xff\x00", packet(1, strings.Repeat("\x00", 33)),
		packet(1, strings.Repeat("\xff", 60)), in + packet(0, ""), in + packet(0, "\x03"), in + "\xff\xff\xff\x00",
		in + strings.Repeat(packet(0, "\x16"+strings.Repeat("x", 60000)), 10)} {
		client, server := net.Pipe()
		h, _ := New(json.RawMessage(shop))
		done := make(chan struct{})
		go func() {
			h.Handle(context.Background(), protocolhandler.StreamSession{Conn: server})
			server.Close()
			close(done)
		}()
		go io.Copy(io.Discard, client)
		go func() { io.WriteString(client, bad); time.Sleep(50 * time.Millisecond); client.Close() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%.20q does not end", bad)
		}
	}
}

func TestReadParameters(t *testing.T) {
	body := "\x00\x01\x00\x00\x00" + "\x02" + "\x01" + "\x08\x00\xfd\x00\xfd\x00\x03\x00" + "\xfe\xff\xff\xff\xff\xff\xff\xff" + "\x03bob" + "\x07\x00\x00\x00"
	var got []string
	for _, p := range readParameters(body, 4) {
		if p == nil {
			got = append(got, "NULL")
		} else {
			got = append(got, *p)
		}
	}
	if strings.Join(got, ",") != "-2,NULL,bob,7" {
		t.Error(got)
	}
}

func TestDatesAndFloats(t *testing.T) {
	// a datetime, a date and the double 14.5
	body := "\x00\x00\x00\x00\x00" + "\x00\x01" + "\x0c\x00\x0a\x00\x05\x00" + "\x07\xea\x07\x0c\x01\x02\x03\x04" + "\x04\xea\x07\x0c\x01" + "\x00\x00\x00\x00\x00\x00\x2d\x40"
	want := []string{"2026-12-01 02:03:04", "2026-12-01 00:00:00", "14.5"}
	for i, p := range readParameters(body, 3) {
		if p == nil || *p != want[i] {
			t.Errorf("parameter %d: got %v, want %q", i, p, want[i])
		}
	}
}

func FuzzReadParameters(f *testing.F) {
	f.Add("\x00\x01\x00\x00\x00\x00\x01\x08\x00\x00", 1)
	f.Fuzz(func(_ *testing.T, body string, count int) { readParameters(body, count&0xffff) })
}
