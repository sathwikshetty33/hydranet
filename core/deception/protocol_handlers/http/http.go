package http

import protocol_handler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"

type HTTPHandler struct{}

func (h *HTTPHandler) Protocol() string {
	return "http"
}

func NewHttpHandler() protocol_handler.StreamHandler {
	return &FastHttpHandler{
		HTTPHandler: HTTPHandler{},
	}
}
