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
	return h.HandleProfile(ctx, session, protocol_handlers.ServiceProfile{})
}

func (h *HTTPHandler) HandleProfile(
	ctx context.Context,
	session protocol_handlers.StreamSession,
	profile protocol_handlers.ServiceProfile,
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
		func(reqCtx *fasthttp.RequestCtx) {
			status := profile.HTTP.StatusCode
			if status == 0 {
				status = fasthttp.StatusOK
			}
			reqCtx.SetStatusCode(status)
			for name, value := range profile.HTTP.Headers {
				reqCtx.Response.Header.Set(name, value)
			}
			if reqCtx.Response.Header.Peek("Content-Type") == nil {
				reqCtx.Response.Header.SetContentType("text/plain; charset=utf-8")
			}
			reqCtx.SetBody(profile.HTTP.Body)
		},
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
