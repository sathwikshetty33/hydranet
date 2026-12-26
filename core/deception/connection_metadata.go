package deception

import (
	"context"
	"net"
	"net/netip"
)

// ConnectionMetadata says who opened an intercepted connection and what they wanted to
// reach.
type ConnectionMetadata struct {
	Source      netip.AddrPort
	Destination netip.AddrPort
}

// MetadataAdapter reads the metadata that a proxy sends ahead of the application's bytes.
// The returned connection continues with the first application byte. An isolation backend
// other than Cilium can bring its own adapter.
type MetadataAdapter interface {
	Adapt(ctx context.Context, conn net.Conn) (net.Conn, ConnectionMetadata, error)
}
