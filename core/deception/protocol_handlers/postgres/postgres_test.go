package postgres

import (
	"encoding/binary"
	"net"
	"testing"
)

func TestParseStartup(t *testing.T) {
	got, err := parseStartup([]byte("user\x00alice\x00database\x00app\x00\x00"))
	if err != nil {
		t.Fatal(err)
	}
	if got["user"] != "alice" || got["database"] != "app" {
		t.Fatalf("unexpected startup parameters: %#v", got)
	}
}

func TestReadStartup(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		packet := make([]byte, 12)
		binary.BigEndian.PutUint32(packet[:4], uint32(len(packet)))
		binary.BigEndian.PutUint32(packet[4:8], protocolVersion3)
		copy(packet[8:], []byte{'x', 0, 0, 0})
		_, _ = client.Write(packet)
	}()
	data, code, err := readStartup(server)
	if err != nil {
		t.Fatal(err)
	}
	if code != protocolVersion3 || string(data) != "x\x00\x00\x00" {
		t.Fatalf("code=%d data=%q", code, data)
	}
}
