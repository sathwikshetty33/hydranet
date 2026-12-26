package deception

import (
	"context"
	"net"
	"testing"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

func TestTCPReceiverAdaptsAndDispatchesSession(t *testing.T) {
	got := make(chan protocolhandler.StreamSession, 1)
	receiver, err := NewTCPReceiver(TCPReceiverConfig{
		Address:        "127.0.0.1:0",
		MaxConnections: 2,
		Metadata: MetadataAdapterFunc(func(_ context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error) {
			return conn, ConnectionMetadata{
				Destination: protocolhandler.Destination{IP: net.ParseIP("192.0.2.10"), Port: 8080, Protocol: "http"},
				Transport:   "test",
			}, nil
		}),
		Handler: func(_ context.Context, session protocolhandler.StreamSession) error {
			got <- session
			buf := make([]byte, 1)
			_, _ = session.Conn.Read(buf)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := receiver.Start(ctx); err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("tcp", receiver.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	select {
	case session := <-got:
		if session.Conn == nil || session.Source == nil {
			t.Fatalf("session missing connection or peer address: %#v", session)
		}
		if session.Destination.Port != 8080 || session.Destination.Protocol != "http" {
			t.Fatalf("unexpected destination: %#v", session.Destination)
		}
	case <-time.After(time.Second):
		t.Fatal("receiver did not dispatch a session")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := receiver.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown receiver: %v", err)
	}
}

func TestNewTCPReceiverRequiresDependencies(t *testing.T) {
	_, err := NewTCPReceiver(TCPReceiverConfig{Address: "127.0.0.1:0", MaxConnections: 1})
	if err == nil {
		t.Fatal("expected missing metadata adapter and handler to be rejected")
	}
}

func TestTCPReceiverShutdownClosesActiveConnection(t *testing.T) {
	entered := make(chan struct{}, 1)
	receiver, err := NewTCPReceiver(TCPReceiverConfig{
		Address:        "127.0.0.1:0",
		MaxConnections: 1,
		Metadata: MetadataAdapterFunc(func(_ context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error) {
			return conn, ConnectionMetadata{}, nil
		}),
		Handler: func(_ context.Context, session protocolhandler.StreamSession) error {
			entered <- struct{}{}
			var buf [1]byte
			_, err := session.Conn.Read(buf[:])
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := receiver.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("tcp", receiver.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := receiver.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown receiver: %v", err)
	}
}
