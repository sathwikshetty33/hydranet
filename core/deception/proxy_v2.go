package deception

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

var proxyV2Signature = []byte{'\r', '\n', '\r', '\n', 0, '\r', '\n', 'Q', 'U', 'I', 'T', '\n'}

// ProxyV2Adapter extracts source and original-destination addresses from a
// PROXY Protocol v2 TCP preamble. Headers are accepted only from a configured
// proxy address range; the adapter must not be exposed to untrusted clients.
type ProxyV2Adapter struct {
	TrustedProxies []*net.IPNet
}

func (a ProxyV2Adapter) Adapt(ctx context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, ConnectionMetadata{}, err
	}
	if len(a.TrustedProxies) == 0 || !a.trusted(conn.RemoteAddr()) {
		return nil, ConnectionMetadata{}, fmt.Errorf("PROXY v2 peer %q is not a configured trusted proxy", conn.RemoteAddr())
	}
	reader := bufio.NewReader(conn)
	var header [16]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, ConnectionMetadata{}, fmt.Errorf("read PROXY v2 header: %w", err)
	}
	for i := range proxyV2Signature {
		if header[i] != proxyV2Signature[i] {
			return nil, ConnectionMetadata{}, errors.New("invalid PROXY v2 signature")
		}
	}
	if header[12]>>4 != 2 {
		return nil, ConnectionMetadata{}, errors.New("unsupported PROXY protocol version")
	}
	command := header[12] & 0x0f
	family := header[13] >> 4
	transport := header[13] & 0x0f
	length := int(binary.BigEndian.Uint16(header[14:16]))
	if length > 4096 {
		return nil, ConnectionMetadata{}, errors.New("oversized PROXY v2 address block")
	}
	addressBlock := make([]byte, length)
	if _, err := io.ReadFull(reader, addressBlock); err != nil {
		return nil, ConnectionMetadata{}, fmt.Errorf("read PROXY v2 address block: %w", err)
	}
	metadata := ConnectionMetadata{Transport: "proxy-v2"}
	if command == 0 {
		return &bufferedConn{Conn: conn, reader: reader}, metadata, nil
	}
	if command != 1 {
		return nil, ConnectionMetadata{}, errors.New("unsupported PROXY v2 command")
	}
	if transport != 1 {
		return nil, ConnectionMetadata{}, errors.New("PROXY v2 transport is not stream")
	}
	switch family {
	case 1:
		if length < 12 {
			return nil, ConnectionMetadata{}, errors.New("short PROXY v2 IPv4 address block")
		}
		metadata.Source = &net.TCPAddr{IP: net.IP(append([]byte(nil), addressBlock[0:4]...)), Port: int(binary.BigEndian.Uint16(addressBlock[8:10]))}
		metadata.Destination = protocolhandler.Destination{IP: net.IP(append([]byte(nil), addressBlock[4:8]...)), Port: binary.BigEndian.Uint16(addressBlock[10:12])}
	case 2:
		if length < 36 {
			return nil, ConnectionMetadata{}, errors.New("short PROXY v2 IPv6 address block")
		}
		metadata.Source = &net.TCPAddr{IP: net.IP(append([]byte(nil), addressBlock[0:16]...)), Port: int(binary.BigEndian.Uint16(addressBlock[32:34]))}
		metadata.Destination = protocolhandler.Destination{IP: net.IP(append([]byte(nil), addressBlock[16:32]...)), Port: binary.BigEndian.Uint16(addressBlock[34:36])}
	default:
		return nil, ConnectionMetadata{}, errors.New("unsupported PROXY v2 address family")
	}
	return &bufferedConn{Conn: conn, reader: reader}, metadata, nil
}

func (a ProxyV2Adapter) trusted(address net.Addr) bool {
	if address == nil {
		return false
	}
	var ip net.IP
	switch value := address.(type) {
	case *net.TCPAddr:
		ip = value.IP
	default:
		host, _, err := net.SplitHostPort(address.String())
		if err != nil {
			return false
		}
		ip = net.ParseIP(host)
	}
	if ip == nil {
		return false
	}
	for _, network := range a.TrustedProxies {
		if network != nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

var _ MetadataAdapter = ProxyV2Adapter{}
var _ net.Conn = (*bufferedConn)(nil)
