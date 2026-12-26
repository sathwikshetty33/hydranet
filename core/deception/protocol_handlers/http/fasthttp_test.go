package http

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

func TestHTTPHandlerUsesResponseProfile(t *testing.T) {
	client, server := net.Pipe()
	handler := &FastHttpHandler{}
	done := make(chan error, 1)
	go func() {
		done <- handler.HandleProfile(context.Background(), protocolhandler.StreamSession{Conn: server}, protocolhandler.ServiceProfile{
			HTTP: protocolhandler.HTTPResponseProfile{StatusCode: 201, Headers: map[string]string{"X-Deception": "enabled"}, Body: []byte("synthetic")},
		})
	}()
	_ = client.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}
	text := string(response)
	if !strings.Contains(text, "201 Created") || !strings.Contains(text, "X-Deception: enabled") || !strings.HasSuffix(text, "synthetic") {
		t.Fatalf("unexpected HTTP response: %q", text)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
