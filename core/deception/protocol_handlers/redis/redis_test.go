package redis

import (
	"bufio"
	"bytes"
	"testing"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

func TestRESPCommandsAndErrors(t *testing.T) {
	h := NewHandler()
	profile := protocolhandler.ServiceProfile{Name: "cache", Redis: protocolhandler.RedisResponseProfile{Values: map[string]string{"seed": "value"}}}
	tests := []struct {
		command string
		want    string
	}{
		{"*1\r\n$4\r\nPING\r\n", "+PONG\r\n"},
		{"*2\r\n$4\r\nECHO\r\n$2\r\nhi\r\n", "$2\r\nhi\r\n"},
		{"*2\r\n$3\r\nGET\r\n$4\r\nseed\r\n", "$5\r\nvalue\r\n"},
		{"*3\r\n$3\r\nSET\r\n$3\r\nkey\r\n$3\r\nnew\r\n", "+OK\r\n"},
		{"*2\r\n$3\r\nGET\r\n$3\r\nkey\r\n", "$3\r\nnew\r\n"},
	}
	for _, test := range tests {
		args, err := readCommand(bufio.NewReader(bytes.NewBufferString(test.command)))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(h.execute(profile, args)); got != test.want {
			t.Errorf("response=%q want=%q", got, test.want)
		}
	}
	args, err := readCommand(bufio.NewReader(bytes.NewBufferString("*1\r\n$7\r\nUNKNOWN\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(h.execute(profile, args)); len(got) == 0 || got[0] != '-' {
		t.Fatalf("unknown command did not return RESP error: %q", got)
	}
}

func TestRESPRejectsMalformedArray(t *testing.T) {
	if _, err := readCommand(bufio.NewReader(bytes.NewBufferString("*0\r\n"))); err == nil {
		t.Fatal("expected malformed array error")
	}
}
