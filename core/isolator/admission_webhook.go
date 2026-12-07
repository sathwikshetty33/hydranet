package isolator

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	DefaultWebhookPath = "/mutate"
	DefaultHealthPath  = "/healthz"
	MaxAdmissionBody   = 2 << 20
)

type AdmissionWebhookConfig struct {
	Address  string
	CertFile string
	KeyFile  string
}

type AdmissionWebhook struct {
	config   AdmissionWebhookConfig
	isolator *CiliumIsolator

	mu       sync.Mutex
	server   *http.Server
	listener net.Listener
	started  bool
}

func NewAdmissionWebhook(
	config AdmissionWebhookConfig,
	isolator *CiliumIsolator,
	ctx context.Context,
) (*AdmissionWebhook, error) {
	if strings.TrimSpace(config.Address) == "" {
		return nil, fmt.Errorf("webhook address cannot be empty")
	}

	if strings.TrimSpace(config.CertFile) == "" {
		return nil, fmt.Errorf("webhook certificate file cannot be empty")
	}

	if strings.TrimSpace(config.KeyFile) == "" {
		return nil, fmt.Errorf("webhook key file cannot be empty")
	}
	return &AdmissionWebhook{
		config:   config,
		isolator: isolator,
	}, nil
}

func (w *AdmissionWebhook) Start(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("context cannot be nil")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.started {
		return fmt.Errorf("admission webhook is already started")
	}

	certificate, err := tls.LoadX509KeyPair(
		w.config.CertFile,
		w.config.KeyFile,
	)
	if err != nil {
		return fmt.Errorf("failed to load webhook TLS certificate: %w", err)
	}

	listener, err := net.Listen("tcp", w.config.Address)
	if err != nil {
		return fmt.Errorf("failed to bind webhook listener: %w", err)
	}

	tlsListener := tls.NewListener(listener, &tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS12,
	})

	mux := http.NewServeMux()
	mux.HandleFunc(DefaultWebhookPath, w.handleAdmission)
	mux.HandleFunc(DefaultHealthPath, w.handleHealth)

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	if err := ctx.Err(); err != nil {
		_ = tlsListener.Close()
		return err
	}

	w.server = server
	w.listener = tlsListener
	w.started = true
	runCtx, cancel := context.WithCancel(ctx)

	go func() {
		err := server.Serve(tlsListener)

		if err != nil && err != http.ErrServerClosed {
			// We here incase of a webhook server error are logging the error
			// and not cancelling the parent context so the whole process does
			// not stop. We should still think this the right decision choice.
			log.Printf("ERROR: admission webhook server failed: %v", err)
			defer cancel()
			w.mu.Lock()
			w.started = false
			w.mu.Unlock()
		}
	}()

	go func() {
		<-runCtx.Done()

		shutdownCtx, cancel := context.WithTimeout(
			context.Background(),
			10*time.Second,
		)
		defer cancel()

		_ = w.Shutdown(shutdownCtx)
	}()

	return nil
}

func (w *AdmissionWebhook) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("context cannot be nil")
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.started || w.server == nil {
		return nil
	}

	err := w.server.Shutdown(ctx)

	if err != nil {
		// Force-close connections if graceful shutdown timed out.
		_ = w.server.Close()
	}

	w.started = false
	w.server = nil
	w.listener = nil

	return err
}

func (w *AdmissionWebhook) handleHealth(
	response http.ResponseWriter,
	request *http.Request,
) {
	if request.Method != http.MethodGet {
		http.Error(
			response,
			"method not allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	response.WriteHeader(http.StatusOK)
	_, _ = response.Write([]byte("ok"))
}

func (w *AdmissionWebhook) handleAdmission(
	response http.ResponseWriter,
	request *http.Request,
) {
	if request.Method != http.MethodPost {
		http.Error(
			response,
			"method not allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	if !strings.HasPrefix(
		request.Header.Get("Content-Type"),
		"application/json",
	) {
		http.Error(
			response,
			"expected application/json",
			http.StatusUnsupportedMediaType,
		)
		return
	}

	request.Body = http.MaxBytesReader(
		response,
		request.Body,
		MaxAdmissionBody,
	)

	body, err := io.ReadAll(request.Body)
	if err != nil {
		http.Error(
			response,
			"failed to read AdmissionReview",
			http.StatusBadRequest,
		)
		return
	}

	review := &admissionv1.AdmissionReview{}

	if err := json.Unmarshal(body, review); err != nil {
		http.Error(
			response,
			"invalid AdmissionReview",
			http.StatusBadRequest,
		)
		return
	}

	if review.Request == nil {
		http.Error(
			response,
			"missing AdmissionRequest",
			http.StatusBadRequest,
		)
		return
	}

	admissionResponse := w.mutate(review.Request)
	admissionResponse.UID = review.Request.UID

	responseReview := &admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "admission.k8s.io/v1",
			Kind:       "AdmissionReview",
		},
		Response: admissionResponse,
	}

	response.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(response).Encode(responseReview); err != nil {
		http.Error(
			response,
			"failed to encode AdmissionReview response",
			http.StatusInternalServerError,
		)
		return
	}
}

// Creates the AdmissionResponse for a Pod CREATE request.
func (w *AdmissionWebhook) mutate(
	request *admissionv1.AdmissionRequest,
) *admissionv1.AdmissionResponse {
	// This webhook is configured for Pod CREATE requests.
	// Other operations are allowed without mutation.
	if request.Operation != admissionv1.Create {
		return admissionAllowed()
	}

	// Ensure the request is for a core Kubernetes Pod.
	if request.Kind.Group != "" ||
		request.Kind.Version != "v1" ||
		request.Kind.Kind != "Pod" {
		return admissionDenied(
			"Hydranet webhook received an unexpected resource",
			400,
		)
	}

	pod := &corev1.Pod{}

	if err := json.Unmarshal(request.Object.Raw, pod); err != nil {
		return admissionDenied(
			"failed to decode Pod object",
			400,
		)
	}

	// Preserve an existing valid identity.
	if pod.Labels != nil {
		if identity, exists := pod.Labels[w.isolator.config.PodIdentityLabel]; exists {
			if identity == "" || identity == InitialIdentityValue {
				return admissionDenied(
					"Pod contains an invalid Hydranet identity label",
					400,
				)
			}

			return admissionAllowed()
		}
	}

	// Generate an identity for a Pod that does not have one.
	identity, err := uuid.NewUUID()
	if err != nil {
		return admissionDenied(
			"failed to generate Hydranet Pod identity",
			500,
		)
	}

	patch, err := createIdentityPatch(
		pod,
		w.isolator.config.PodIdentityLabel,
		identity.String(),
	)
	if err != nil {
		return admissionDenied(
			"failed to create Pod mutation patch",
			500,
		)
	}

	patchType := admissionv1.PatchTypeJSONPatch

	return &admissionv1.AdmissionResponse{
		Allowed:   true,
		Patch:     patch,
		PatchType: &patchType,
	}
}

func createIdentityPatch(
	pod *corev1.Pod,
	labelKey string,
	identity string,
) ([]byte, error) {
	var patch []map[string]interface{}

	if pod.Labels == nil {
		// The labels map does not exist.
		patch = []map[string]interface{}{
			{
				"op":   "add",
				"path": "/metadata/labels",
				"value": map[string]string{
					labelKey: identity,
				},
			},
		}
	} else {
		// Add only the Hydranet identity label.
		// Preserve all other existing labels.
		patch = []map[string]interface{}{
			{
				"op":    "add",
				"path":  "/metadata/labels/" + escapeJSONPointer(labelKey),
				"value": identity,
			},
		}
	}

	return json.Marshal(patch)
}

func escapeJSONPointer(value string) string {
	value = strings.ReplaceAll(value, "~", "~0")
	value = strings.ReplaceAll(value, "/", "~1")
	return value
}

func admissionAllowed() *admissionv1.AdmissionResponse {
	return &admissionv1.AdmissionResponse{
		Allowed: true,
	}
}

func admissionDenied(
	message string,
	code int32,
) *admissionv1.AdmissionResponse {
	return &admissionv1.AdmissionResponse{
		Allowed: false,
		Result: &metav1.Status{
			Status:  metav1.StatusFailure,
			Reason:  metav1.StatusReasonInvalid,
			Message: message,
			Code:    code,
		},
	}
}
