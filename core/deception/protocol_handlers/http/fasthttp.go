package http

import (
	"context"
	"fmt"

	protocol_handlers "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
	"github.com/valyala/fasthttp"
)

type FastHttpHandler struct {
	HTTPHandler
}

func (h *HTTPHandler) Handle(
	ctx context.Context,
	session protocol_handlers.StreamSession,
) error {

	if err := ctx.Err(); err != nil {
		_ = session.Conn.Close()
		return err
	}

	stop := make(chan struct{})

	go func() {
		select {
		case <-ctx.Done():
			_ = session.Conn.Close()
		case <-stop:
		}
	}()

	err := fasthttp.ServeConn(
		session.Conn,
		func(reqCtx *fasthttp.RequestCtx) {},
	)

	close(stop)

	if ctx.Err() != nil {
		return ctx.Err()
	}

	if err != nil {
		return fmt.Errorf("serve HTTP connection: %w", err)
	}

	return nil
}
