package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

// talk sends all input and returns the answers and the log.
func talk(t *testing.T, h protocolhandler.StreamHandler, input string) (string, string) {
	t.Helper()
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
	return string(out), strings.Join(log, "\n")
}

func command(args ...string) string {
	out := fmt.Sprintf("*%d\r\n", len(args))
	for _, a := range args {
		out += fmt.Sprintf("$%d\r\n%s\r\n", len(a), a)
	}
	return out
}

func handler(t *testing.T) protocolhandler.StreamHandler {
	t.Helper()
	h, err := New(json.RawMessage(`{"values": {"session:1": "alice"}, "config": {"dir": "/data", "maxmemory": "0"}}`))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestCommands(t *testing.T) {
	for _, c := range [][2]string{
		{"PING\r\n", "+PONG\r\n"},
		{command("get", "session:1"), "$5\r\nalice\r\n"},
		{command("GET", "nothing"), "$-1\r\n"},
		{command("SET", "k", "v") + command("GET", "k") + command("DBSIZE"), "+OK\r\n$1\r\nv\r\n:2\r\n"},
		{command("DEL", "session:1", "x") + command("KEYS", "*"), ":1\r\n*0\r\n"},
		{command("KEYS", "session:*"), "*1\r\n$9\r\nsession:1\r\n"},
		{command("CONFIG", "GET", "d*"), "*2\r\n$3\r\ndir\r\n$5\r\n/data\r\n"},
		{command("HELLO", "3") + command("GET", "nothing") + command("CONFIG", "GET", "dir"), "%7\r\n$6\r\nserver\r\n$5\r\nredis\r\n$7\r\nversion\r\n$5\r\n7.2.5\r\n" +
			"$5\r\nproto\r\n:3\r\n$2\r\nid\r\n:1\r\n$4\r\nmode\r\n$10\r\nstandalone\r\n$4\r\nrole\r\n$6\r\nmaster\r\n$7\r\nmodules\r\n*0\r\n" +
			"_\r\n%1\r\n$3\r\ndir\r\n$5\r\n/data\r\n"},
		{command("HELLO", "4"), "-NOPROTO unsupported protocol version\r\n"},
		{command("GET"), "-ERR wrong number of arguments for 'get' command\r\n"},
		{command("FLUSHX\r\n+OK", "a"), "-ERR unknown command 'FLUSHX  +OK', with args beginning with: 'a' \r\n"},
		{"\r\n*0\r\nPING\r\n", "+PONG\r\n"},
	} {
		if got, _ := talk(t, handler(t), c[0]+command("QUIT")); got != c[1]+"+OK\r\n" {
			t.Errorf("%q: %q", c[0], got)
		}
	}
}

func TestSessionsAreSeparate(t *testing.T) {
	h := handler(t)
	talk(t, h, command("SET", "session:1", "changed")+command("QUIT"))
	if got, _ := talk(t, h, command("GET", "session:1")+command("QUIT")); !strings.Contains(got, "alice") {
		t.Errorf("another session changed the value: %q", got)
	}
}

func TestLimits(t *testing.T) {
	big := strings.Repeat("x", 60000)
	input := ""
	for i := range 20 {
		input += command("SET", fmt.Sprint(i), big)
	}
	if got, _ := talk(t, handler(t), input+command("QUIT")); strings.Count(got, "+OK") != 5 || strings.Count(got, "-OOM") != 16 {
		t.Errorf("%d OK, %d OOM", strings.Count(got, "+OK"), strings.Count(got, "-OOM"))
	}
	for _, bad := range []string{"*1\r\n$999999999\r\n", "*99999\r\n", "*1\r\n$-5\r\n", "*2\r\n+a\r\n", "*1\r\n$1\r\nabc", strings.Repeat("a", 10000)} {
		if got, _ := talk(t, handler(t), bad); !strings.HasPrefix(got, "-ERR Protocol error") {
			t.Errorf("%.30q: %q", bad, got)
		}
	}
}

func TestLogHasNoValues(t *testing.T) {
	_, log := talk(t, handler(t), command("AUTH", "s3cret")+command("SET", "k", "s3cret")+command("ECHO", "s3cret")+command("QUIT"))
	if strings.Contains(log, "s3cret") || !strings.Contains(log, "SET k -> ok") || !strings.Contains(log, "AUTH (1 arguments) -> ok") {
		t.Errorf("log:\n%s", log)
	}
}
