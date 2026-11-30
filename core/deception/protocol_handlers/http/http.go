package http

type HTTPHandler struct{}

func (h *HTTPHandler) Protocol() string {
	return "http"
}
