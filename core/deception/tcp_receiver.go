package deception

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

// StreamSessionHandler processes a fully accepted stream session.
type StreamSessionHandler func(context.Context, protocolhandler.StreamSession) error

// TCPReceiverConfig configures the shared TCP listener.
type TCPReceiverConfig struct {
	Address        string
	MaxConnections int
	ConnTimeout    time.Duration
	Metadata       MetadataAdapter
	Handler        StreamSessionHandler
	OnError        func(error)
	Metrics        *Metrics
}

// TCPReceiver accepts intercepted TCP connections and passes normalized
// sessions to a handler. It owns the listener and all accepted connections.
type TCPReceiver struct {
	config TCPReceiverConfig

	mu         sync.Mutex
	listener   net.Listener
	active     map[net.Conn]struct{}
	semaphore  chan struct{}
	started    bool
	stopping   bool
	acceptDone chan struct{}
	connWG     sync.WaitGroup
}

func NewTCPReceiver(config TCPReceiverConfig) (*TCPReceiver, error) {
	if config.Address == "" {
		return nil, errors.New("TCP receiver address is required")
	}
	if config.MaxConnections <= 0 {
		return nil, errors.New("TCP receiver MaxConnections must be positive")
	}
	if config.ConnTimeout < 0 {
		return nil, errors.New("TCP receiver ConnTimeout cannot be negative")
	}
	if config.Metadata == nil {
		return nil, errors.New("TCP receiver metadata adapter is required")
	}
	if config.Handler == nil {
		return nil, errors.New("TCP receiver handler is required")
	}
	return &TCPReceiver{
		config:    config,
		active:    make(map[net.Conn]struct{}),
		semaphore: make(chan struct{}, config.MaxConnections),
	}, nil
}

// Start opens the listener and serves until the context is cancelled or the
// receiver is shut down. Start may only be called once per receiver.
func (r *TCPReceiver) Start(ctx context.Context) error {
	if ctx == nil {
		return errors.New("TCP receiver context is required")
	}
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return errors.New("TCP receiver has already been started")
	}
	if r.stopping {
		r.mu.Unlock()
		return errors.New("TCP receiver is shutting down")
	}
	r.started = true
	listener, err := net.Listen("tcp", r.config.Address)
	if err != nil {
		r.started = false
		r.mu.Unlock()
		return fmt.Errorf("listen for intercepted TCP connections: %w", err)
	}
	r.listener = listener
	r.acceptDone = make(chan struct{})
	r.mu.Unlock()

	go r.accept(ctx, listener)
	return nil
}

// Addr returns the bound listener address after Start succeeds.
func (r *TCPReceiver) Addr() net.Addr {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listener == nil {
		return nil
	}
	return r.listener.Addr()
}

func (r *TCPReceiver) accept(ctx context.Context, listener net.Listener) {
	defer close(r.acceptDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
			r.closeActive()
		case <-r.acceptDone:
		}
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				r.mu.Lock()
				stopping := r.stopping
				r.mu.Unlock()
				if !stopping && !errors.Is(err, net.ErrClosed) {
					r.report(fmt.Errorf("accept intercepted TCP connection: %w", err))
				}
			}
			return
		}

		select {
		case r.semaphore <- struct{}{}:
		case <-ctx.Done():
			_ = conn.Close()
			return
		}

		r.mu.Lock()
		if r.stopping {
			r.mu.Unlock()
			<-r.semaphore
			_ = conn.Close()
			return
		}
		r.active[conn] = struct{}{}
		r.connWG.Add(1)
		r.mu.Unlock()
		if r.config.Metrics != nil {
			r.config.Metrics.connectionStarted()
		}
		go r.serve(ctx, conn)
	}
}

func (r *TCPReceiver) serve(ctx context.Context, conn net.Conn) {
	started := time.Now()
	defer func() {
		_ = conn.Close()
		r.mu.Lock()
		delete(r.active, conn)
		r.mu.Unlock()
		<-r.semaphore
		if r.config.Metrics != nil {
			r.config.Metrics.connectionFinished(time.Since(started))
		}
		r.connWG.Done()
	}()

	if r.config.ConnTimeout > 0 {
		if err := conn.SetDeadline(time.Now().Add(r.config.ConnTimeout)); err != nil {
			r.report(fmt.Errorf("set intercepted connection deadline: %w", err))
			return
		}
	}
	adaptedConn, metadata, err := r.config.Metadata.Adapt(ctx, conn)
	if err != nil {
		if r.config.Metrics != nil {
			r.config.Metrics.metadataFailed()
		}
		r.report(fmt.Errorf("extract intercepted connection metadata: %w", err))
		return
	}
	if adaptedConn == nil {
		if r.config.Metrics != nil {
			r.config.Metrics.metadataFailed()
		}
		r.report(errors.New("metadata adapter returned a nil connection"))
		return
	}
	session := protocolhandler.StreamSession{
		Conn:        adaptedConn,
		Source:      metadata.Source,
		Destination: metadata.Destination,
	}
	if session.Source == nil {
		session.Source = conn.RemoteAddr()
	}
	if err := r.config.Handler(ctx, session); err != nil && ctx.Err() == nil {
		if r.config.Metrics != nil {
			r.config.Metrics.handlerFailed()
			if errors.Is(err, ErrUnknownDestination) {
				r.config.Metrics.unknownDestination()
			}
		}
		r.report(fmt.Errorf("handle intercepted TCP connection: %w", err))
	}
}

func (r *TCPReceiver) report(err error) {
	if r.config.OnError != nil {
		r.config.OnError(err)
		return
	}
	log.Printf("deception TCP receiver: %v", err)
}

// Shutdown stops accepting connections, closes active connections, and waits
// for their handlers to return or for ctx to expire.
func (r *TCPReceiver) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return errors.New("TCP receiver shutdown context is required")
	}
	r.mu.Lock()
	if !r.started {
		r.stopping = true
		r.mu.Unlock()
		return nil
	}
	r.stopping = true
	listener := r.listener
	acceptDone := r.acceptDone
	r.mu.Unlock()

	if listener != nil {
		_ = listener.Close()
	}
	r.closeActive()
	if acceptDone != nil {
		<-acceptDone
	}

	done := make(chan struct{})
	go func() {
		r.connWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *TCPReceiver) closeActive() {
	r.mu.Lock()
	conns := make([]net.Conn, 0, len(r.active))
	for conn := range r.active {
		conns = append(conns, conn)
	}
	r.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}
