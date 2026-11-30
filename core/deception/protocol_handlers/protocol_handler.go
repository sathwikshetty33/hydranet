package protocolhandler

import "context"

type ProtocolHandler[S any] interface {
	Protocol() string

	Handle(
		ctx context.Context,
		session S,
	) error
}

type StreamHandler = ProtocolHandler[StreamSession]

type DatagramHandler = ProtocolHandler[DatagramSession]
