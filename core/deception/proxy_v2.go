package deception

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
)

const (
	proxyV2Signature = "\r\n\r\n\x00\r\nQUIT\n"
	maxProxyV2Block  = 4096 // addresses and optional fields
)

// ProxyV2Adapter reads a PROXY protocol v2 header, which Envoy sends as the first bytes
// of a connection. Anyone who can send a header can claim any source and destination, so
// only peers that Trusted accepts are read.
type ProxyV2Adapter struct {
	Trusted func(ctx context.Context, peer netip.Addr) bool
}

var _ MetadataAdapter = ProxyV2Adapter{}

func (a ProxyV2Adapter) Adapt(ctx context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error) {
	var none ConnectionMetadata
	peer, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil || !a.Trusted(ctx, peer.Addr().Unmap()) {
		return nil, none, fmt.Errorf("%s is not a trusted proxy", conn.RemoteAddr())
	}
	reader := bufio.NewReader(conn)
	var header [16]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, none, fmt.Errorf("read PROXY v2 header: %w", err)
	}
	if string(header[:12]) != proxyV2Signature {
		return nil, none, errors.New("no PROXY v2 header")
	}
	length := int(binary.BigEndian.Uint16(header[14:]))
	if length > maxProxyV2Block {
		return nil, none, errors.New("PROXY v2 header is too long")
	}
	block := make([]byte, length)
	if _, err := io.ReadFull(reader, block); err != nil {
		return nil, none, fmt.Errorf("read PROXY v2 addresses: %w", err)
	}
	if header[12] != 0x21 { // version 2, command PROXY; LOCAL has no addresses
		return nil, none, fmt.Errorf("unsupported PROXY version or command %#x", header[12])
	}
	var size int
	switch header[13] {
	case 0x11: // TCP over IPv4
		size = 4
	case 0x21: // TCP over IPv6
		size = 16
	default:
		return nil, none, fmt.Errorf("unsupported PROXY v2 address family %#x", header[13])
	}
	if length < 2*size+4 {
		return nil, none, errors.New("PROXY v2 addresses are too short")
	}
	address := func(at, port int) netip.AddrPort {
		ip, _ := netip.AddrFromSlice(block[at : at+size])
		return netip.AddrPortFrom(ip, binary.BigEndian.Uint16(block[port:]))
	}
	return &bufferedConn{Conn: conn, reader: reader}, ConnectionMetadata{
		Source:      address(0, 2*size),
		Destination: address(size, 2*size+2),
	}, nil
}

// bufferedConn returns the bytes that were read together with the header first.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
