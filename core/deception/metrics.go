package deception

import (
	"sync"
	"sync/atomic"
	"time"
)

// MetricsSnapshot is a point-in-time view of receiver and dispatch activity.
type MetricsSnapshot struct {
	ActiveConnections       int64
	TotalConnections        uint64
	MetadataFailures        uint64
	UnknownDestinations     uint64
	HandlerErrors           uint64
	ProtocolConnections     map[string]uint64
	TotalResponseLatency    time.Duration
	TotalConnectionDuration time.Duration
}

// Metrics collects lightweight process-local Deception Engine measurements.
// It can be adapted to the application's chosen exporter without coupling
// protocol handlers to a telemetry framework.
type Metrics struct {
	active              atomic.Int64
	total               atomic.Uint64
	metadataFailures    atomic.Uint64
	unknownDestinations atomic.Uint64
	handlerErrors       atomic.Uint64
	responseLatency     atomic.Int64
	connectionDuration  atomic.Int64
	mu                  sync.Mutex
	protocols           map[string]uint64
}

func NewMetrics() *Metrics { return &Metrics{protocols: make(map[string]uint64)} }

func (m *Metrics) Snapshot() MetricsSnapshot {
	if m == nil {
		return MetricsSnapshot{}
	}
	m.mu.Lock()
	protocols := make(map[string]uint64, len(m.protocols))
	for key, value := range m.protocols {
		protocols[key] = value
	}
	m.mu.Unlock()
	return MetricsSnapshot{
		ActiveConnections: m.active.Load(), TotalConnections: m.total.Load(),
		MetadataFailures: m.metadataFailures.Load(), UnknownDestinations: m.unknownDestinations.Load(),
		HandlerErrors: m.handlerErrors.Load(), ProtocolConnections: protocols,
		TotalResponseLatency:    time.Duration(m.responseLatency.Load()),
		TotalConnectionDuration: time.Duration(m.connectionDuration.Load()),
	}
}

func (m *Metrics) connectionStarted() { m.total.Add(1); m.active.Add(1) }
func (m *Metrics) connectionFinished(d time.Duration) {
	m.active.Add(-1)
	m.connectionDuration.Add(int64(d))
}
func (m *Metrics) metadataFailed()     { m.metadataFailures.Add(1) }
func (m *Metrics) handlerFailed()      { m.handlerErrors.Add(1) }
func (m *Metrics) unknownDestination() { m.unknownDestinations.Add(1) }
func (m *Metrics) dispatched(protocol string, latency time.Duration) {
	m.responseLatency.Add(int64(latency))
	m.mu.Lock()
	if m.protocols == nil {
		m.protocols = make(map[string]uint64)
	}
	m.protocols[protocol]++
	m.mu.Unlock()
}
