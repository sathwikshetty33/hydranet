package deception

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"runtime/debug"
	"sync"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

// Config configures the engine. The limits protect the agent, which shares its process
// with the engine, from a compromised Pod.
type Config struct {
	Address  string
	Metadata MetadataAdapter
	Profiles []ServiceProfile
	// Endpoints is needed if a profile names a Service.
	Endpoints EndpointWatcher
	// PodName finds the namespace/name of a Pod for the records. May be nil.
	PodName func(ctx context.Context, address netip.Addr) string

	MaxConnections          int           // over all sources
	MaxConnectionsPerSource int           // per source IP
	IdleTimeout             time.Duration // without a byte in either direction
	SessionTimeout          time.Duration // in total

	Report func(*SessionRecord) // default LogSession
}

// Engine accepts all intercepted connections on one listener and answers them itself. It
// never opens a connection.
type Engine struct {
	config   Config
	registry *Registry
	slots    chan struct{}

	mu        sync.Mutex
	listener  net.Listener
	cancel    context.CancelFunc
	perSource map[netip.Addr]int
	wg        sync.WaitGroup
}

var _ DeceptionService = (*Engine)(nil)

func NewEngine(config Config) (*Engine, error) {
	if config.Address == "" || config.Metadata == nil {
		return nil, errors.New("the deception engine needs an address and a metadata adapter")
	}
	if config.MaxConnections <= 0 || config.MaxConnectionsPerSource <= 0 ||
		config.IdleTimeout <= 0 || config.SessionTimeout <= 0 {
		return nil, errors.New("the limits of the deception engine must be positive")
	}
	registry, err := NewRegistry(config.Profiles)
	if err != nil {
		return nil, err
	}
	if len(registry.followed) > 0 && config.Endpoints == nil {
		return nil, errors.New("a profile names a Service, but the engine cannot look up Services")
	}
	if config.Report == nil {
		config.Report = LogSession
	}
	return &Engine{
		config:    config,
		registry:  registry,
		slots:     make(chan struct{}, config.MaxConnections),
		perSource: make(map[netip.Addr]int),
	}, nil
}

// Start finds the Pods of the Services, opens the listener and returns. The engine runs
// until ctx ends or Shutdown.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.listener != nil {
		return errors.New("deception engine is already started")
	}
	ctx, cancel := context.WithCancel(ctx)
	if ports := e.registry.ports(); len(ports) > 0 {
		if err := e.config.Endpoints.Watch(ctx, ports, e.registry.update); err != nil {
			cancel()
			return fmt.Errorf("follow the imitated Services: %w", err)
		}
	}
	listener, err := net.Listen("tcp", e.config.Address)
	if err != nil {
		cancel()
		return fmt.Errorf("listen for intercepted connections: %w", err)
	}
	e.cancel = cancel
	e.listener = listener
	e.wg.Add(1)
	go e.accept(ctx, listener)
	return nil
}

// Addr is the address of the listener, or nil before Start.
func (e *Engine) Addr() net.Addr {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.listener == nil {
		return nil
	}
	return e.listener.Addr()
}

// Shutdown closes the listener and all connections, and waits for their handlers.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	cancel := e.cancel
	e.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for deception sessions: %w", ctx.Err())
	}
}

func (e *Engine) accept(ctx context.Context, listener net.Listener) {
	defer e.wg.Done()
	defer context.AfterFunc(ctx, func() { listener.Close() })()
	for ctx.Err() == nil {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// For example out of file descriptors. The engine must survive that.
			log.Printf("deception: accept: %v", err)
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
			}
			continue
		}
		select {
		case e.slots <- struct{}{}:
			e.wg.Add(1)
			go e.serve(ctx, conn)
		default:
			// Closing is better than waiting: other Pods must still reach the engine.
			e.config.Report(&SessionRecord{Time: time.Now(), Source: conn.RemoteAddr().String(), Outcome: OutcomeOverLimit})
			conn.Close()
		}
	}
}

func (e *Engine) serve(ctx context.Context, raw net.Conn) {
	defer e.wg.Done()
	defer func() { <-e.slots }()
	defer raw.Close()
	defer context.AfterFunc(ctx, func() { raw.Close() })()

	start := time.Now()
	record := &SessionRecord{Time: start, Source: raw.RemoteAddr().String()}
	err := e.session(ctx, newTimedConn(raw, e.config.IdleTimeout, start.Add(e.config.SessionTimeout)), record)
	if err != nil {
		record.Error = clip(err.Error())
	}
	record.DurationMS = time.Since(start).Milliseconds()
	raw.Close() // the client does not wait for the lookup of its name
	if source, err := netip.ParseAddrPort(record.Source); err == nil && e.config.PodName != nil && record.Outcome != OutcomeBadMetadata {
		record.Pod = e.config.PodName(ctx, source.Addr().Unmap())
	}
	e.config.Report(record)
}

// session handles one connection and sets the record's outcome.
func (e *Engine) session(ctx context.Context, conn net.Conn, record *SessionRecord) (err error) {
	defer func() {
		// A bug in a protocol handler must not end the agent.
		if p := recover(); p != nil {
			log.Printf("deception: handler panic: %v\n%s", p, debug.Stack())
			record.Outcome, err = OutcomeHandlerPanic, fmt.Errorf("panic: %v", p)
		}
	}()

	record.Outcome = OutcomeBadMetadata
	conn, metadata, err := e.config.Metadata.Adapt(ctx, conn)
	if err != nil {
		return err
	}
	record.Source, record.Destination = metadata.Source.String(), metadata.Destination.String()

	source := metadata.Source.Addr().Unmap()
	if !e.enter(source) {
		record.Outcome = OutcomeOverLimit
		return nil
	}
	defer e.leave(source)

	target, ok := e.registry.find(metadata.Destination)
	if !ok {
		// Never forwarded: the engine only closes the connection.
		record.Outcome = OutcomeUnknownDestination
		return nil
	}
	record.Profile, record.Protocol = target.name, target.handler.Protocol()

	record.Outcome = OutcomeCompleted
	err = target.handler.Handle(ctx, protocolhandler.StreamSession{
		Conn:        conn,
		Source:      net.TCPAddrFromAddrPort(metadata.Source),
		Destination: metadata.Destination,
		TLS:         target.tls,
		Observe:     record.observe,
	})
	switch {
	case err == nil || ctx.Err() != nil:
		return nil
	case errors.Is(err, os.ErrDeadlineExceeded):
		record.Outcome = OutcomeTimeout
		return nil
	}
	record.Outcome = OutcomeHandlerError
	return err
}

func (e *Engine) enter(source netip.Addr) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.perSource[source] >= e.config.MaxConnectionsPerSource {
		return false
	}
	e.perSource[source]++
	return true
}

func (e *Engine) leave(source netip.Addr) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.perSource[source]--; e.perSource[source] == 0 {
		delete(e.perSource, source)
	}
}

// timedConn ends a connection that is idle or too old. Handlers cannot change its
// deadlines; fasthttp, for one, would clear them.
type timedConn struct {
	net.Conn
	idle time.Duration
	end  time.Time
}

func newTimedConn(conn net.Conn, idle time.Duration, end time.Time) *timedConn {
	return &timedConn{Conn: conn, idle: idle, end: end}
}

func (c *timedConn) deadline() time.Time {
	if next := time.Now().Add(c.idle); next.Before(c.end) {
		return next
	}
	return c.end
}

func (c *timedConn) Read(p []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(c.deadline()); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *timedConn) Write(p []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(c.deadline()); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func (c *timedConn) SetDeadline(time.Time) error      { return nil }
func (c *timedConn) SetReadDeadline(time.Time) error  { return nil }
func (c *timedConn) SetWriteDeadline(time.Time) error { return nil }
