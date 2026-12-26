package deception

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// proxyHeader is what Envoy sends ahead of the application's bytes.
func proxyHeader(source, destination string) string {
	src, dst := netip.MustParseAddrPort(source), netip.MustParseAddrPort(destination)
	family := byte(0x11)
	if src.Addr().Is6() {
		family = 0x21
	}
	block := append(src.Addr().AsSlice(), dst.Addr().AsSlice()...)
	block = binary.BigEndian.AppendUint16(block, src.Port())
	block = binary.BigEndian.AppendUint16(block, dst.Port())
	block = append(block, 0x04, 0, 1, 0) // an optional field, which is skipped
	head := append([]byte(proxyV2Signature), 0x21, family)
	return string(append(binary.BigEndian.AppendUint16(head, uint16(len(block))), block...))
}

type peer struct {
	net.Conn
	address string
}

func (p peer) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(p.address))
}

func trust(prefix string) ProxyV2Adapter {
	return ProxyV2Adapter{Trusted: func(_ context.Context, a netip.Addr) bool { return netip.MustParsePrefix(prefix).Contains(a) }}
}

func adapt(t *testing.T, from, bytes string) (net.Conn, ConnectionMetadata, error) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	go func() { io.WriteString(client, bytes); client.Close() }()
	return trust("10.0.0.0/24").Adapt(context.Background(), peer{server, from})
}

func TestProxyV2(t *testing.T) {
	for _, a := range [][2]string{{"10.1.0.5:4000", "10.1.0.9:8080"}, {"[fd00::5]:4000", "[fd00::9]:8080"}} {
		conn, m, err := adapt(t, "10.0.0.7:999", proxyHeader(a[0], a[1])+"GET / payload")
		if err != nil {
			t.Fatal(err)
		}
		if m.Source.String() != a[0] || m.Destination.String() != a[1] {
			t.Errorf("got %v", m)
		}
		if rest, _ := io.ReadAll(conn); string(rest) != "GET / payload" {
			t.Errorf("application bytes changed: %q", rest)
		}
	}
}

func TestProxyV2Rejects(t *testing.T) {
	good := proxyHeader("10.1.0.5:4000", "10.1.0.9:8080")
	for name, c := range map[string][2]string{
		"untrusted peer": {"10.1.0.5:999", good},
		"no header":      {"10.0.0.7:999", "GET / HTTP/1.1\r\nHost: a\r\n\r\n"},
		"cut off":        {"10.0.0.7:999", good[:20]},
		"local command":  {"10.0.0.7:999", strings.Replace(good, "\x21\x11", "\x20\x11", 1)},
		"udp":            {"10.0.0.7:999", strings.Replace(good, "\x21\x11", "\x21\x12", 1)},
		"short block":    {"10.0.0.7:999", proxyV2Signature + "\x21\x11\x00\x04abcd"},
		"long block":     {"10.0.0.7:999", proxyV2Signature + "\x21\x11\xff\xff"},
	} {
		if _, _, err := adapt(t, c[0], c[1]); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
