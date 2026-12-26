package deception

import (
	"context"
	"net"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

// ConnectionMetadata contains normalized connection details supplied by a
// transport-specific metadata adapter. Destination is the original destination
// of the intercepted connection when the transport can provide it.
type ConnectionMetadata struct {
	Source      net.Addr
	Destination protocolhandler.Destination
	Transport   string
}

// MetadataAdapter obtains connection metadata and returns the connection that
// the protocol handler should use. An adapter that consumes a transport
// preamble must return a connection that preserves any buffered application
// bytes, for example by wrapping the original connection in a bufio.Reader.
// The receiver does not infer an original destination when one is unavailable.
type MetadataAdapter interface {
	Adapt(ctx context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error)
}

// MetadataAdapterFunc adapts a function to MetadataAdapter.
type MetadataAdapterFunc func(context.Context, net.Conn) (net.Conn, ConnectionMetadata, error)

func (f MetadataAdapterFunc) Adapt(ctx context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error) {
	return f(ctx, conn)
}
