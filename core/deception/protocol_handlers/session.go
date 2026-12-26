package protocolhandler

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
)

// StreamSession is one intercepted TCP connection. The engine owns Conn: it sets the
// deadlines, and closes it when the handler returns or the engine stops.
type StreamSession struct {
	Conn   net.Conn
	Source net.Addr
	// Destination is the address the client wanted to reach.
	Destination netip.AddrPort
	// TLS is set if the service speaks TLS. PostgreSQL and MySQL start it on request, the
	// other handlers with the first byte.
	TLS *tls.Config
	// Observe records one request and the outcome for the session log. Handlers leave
	// out credentials and values. May be nil.
	Observe func(request, outcome string)
}

// Observed calls Observe if it is set.
func (s StreamSession) Observed(request, outcome string) {
	if s.Observe != nil {
		s.Observe(request, outcome)
	}
}

// StartTLS makes TLS part of Conn if the service speaks it.
func (s *StreamSession) StartTLS() {
	if s.TLS != nil {
		s.Conn = tls.Server(s.Conn, s.TLS)
	}
}

type DatagramSession struct {
	Conn        *net.UDPConn
	Source      net.Addr
	Destination netip.AddrPort
}

// DecodeSettings reads a profile's protocol settings into out. Unknown fields are an
// error, so that a typing mistake does not go unnoticed.
func DecodeSettings(settings json.RawMessage, out any) error {
	if len(settings) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(settings))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the settings")
	}
	return nil
}
