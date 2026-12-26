package deception

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
)

func TestProxyV2AdapterExtractsDestinationAndPreservesPayload(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	writeDone := make(chan error, 1)
	go func() {
		header := append([]byte(nil), proxyV2Signature...)
		header = append(header, 0x21, 0x11, 0, 12)
		header = append(header, net.ParseIP("198.51.100.3").To4()...)
		header = append(header, net.ParseIP("203.0.113.7").To4()...)
		var ports [4]byte
		binary.BigEndian.PutUint16(ports[:2], 51432)
		binary.BigEndian.PutUint16(ports[2:], 8080)
		header = append(header, ports[:]...)
		header = append(header, []byte("GET / HTTP/1.0\r\n\r\n")...)
		_, err := client.Write(header)
		writeDone <- err
	}()
	_, trustedNetwork, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	trustedServer := remoteAddrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP("127.0.0.2"), Port: 12345}}
	adapted, metadata, err := (ProxyV2Adapter{TrustedProxies: []*net.IPNet{trustedNetwork}}).Adapt(context.Background(), trustedServer)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Destination.IP.String() != "203.0.113.7" || metadata.Destination.Port != 8080 {
		t.Fatalf("unexpected destination: %#v", metadata.Destination)
	}
	if metadata.Source.String() != "198.51.100.3:51432" {
		t.Fatalf("unexpected source: %s", metadata.Source)
	}
	buffer := make([]byte, len("GET / HTTP/1.0\r\n\r\n"))
	if _, err := io.ReadFull(adapted, buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != "GET / HTTP/1.0\r\n\r\n" {
		t.Fatalf("payload was not preserved: %q", buffer)
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
}

func TestProxyV2AdapterRejectsUntrustedPeer(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_, trustedNetwork, err := net.ParseCIDR("192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	peer := remoteAddrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP("198.51.100.8"), Port: 12345}}
	if _, _, err := (ProxyV2Adapter{TrustedProxies: []*net.IPNet{trustedNetwork}}).Adapt(context.Background(), peer); err == nil {
		t.Fatal("expected untrusted PROXY v2 peer to be rejected")
	}
}

type remoteAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c remoteAddrConn) RemoteAddr() net.Addr { return c.remote }
