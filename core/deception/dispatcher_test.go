package deception

import (
	"context"
	"errors"
	"net"
	"testing"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

func TestRegistryResolveAndReject(t *testing.T) {
	profiles := []protocolhandler.ServiceProfile{
		{Name: "web-a", Protocol: "http", Destinations: []protocolhandler.Destination{{IP: net.ParseIP("192.0.2.10"), Port: 8080}}},
		{Name: "web-b", Protocol: "http", Destinations: []protocolhandler.Destination{{IP: net.ParseIP("192.0.2.11"), Port: 8080}}},
	}
	registry, err := NewServiceProfileRegistry(profiles)
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.Resolve(protocolhandler.Destination{IP: net.ParseIP("192.0.2.11"), Port: 8080})
	if err != nil || got.Name != "web-b" {
		t.Fatalf("resolve got profile=%q err=%v", got.Name, err)
	}
	if _, err := registry.Resolve(protocolhandler.Destination{IP: net.ParseIP("192.0.2.99"), Port: 8080}); !errors.Is(err, ErrUnknownDestination) {
		t.Fatalf("expected unknown destination, got %v", err)
	}
	if _, err := registry.Resolve(protocolhandler.Destination{Port: 8080}); !errors.Is(err, ErrInvalidDestination) {
		t.Fatalf("expected invalid destination, got %v", err)
	}
}

func TestRegistryRejectsAmbiguousAndDuplicateProfiles(t *testing.T) {
	destination := protocolhandler.Destination{IP: net.ParseIP("192.0.2.10"), Port: 8080}
	registry, err := NewServiceProfileRegistry([]protocolhandler.ServiceProfile{
		{Name: "one", Protocol: "http", Destinations: []protocolhandler.Destination{destination}},
		{Name: "two", Protocol: "http", Destinations: []protocolhandler.Destination{destination}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Resolve(destination); !errors.Is(err, ErrAmbiguousDestination) {
		t.Fatalf("expected ambiguity, got %v", err)
	}
	if err := registry.Register(protocolhandler.ServiceProfile{Name: "one", Protocol: "http", Destinations: []protocolhandler.Destination{destination}}); err == nil {
		t.Fatal("expected duplicate profile name to be rejected")
	}
}

type recordingHandler struct{ called bool }

func (*recordingHandler) Protocol() string { return "http" }
func (h *recordingHandler) Handle(context.Context, protocolhandler.StreamSession) error {
	h.called = true
	return nil
}

func TestDispatcherSelectsHandlerByResolvedProfile(t *testing.T) {
	registry, err := NewServiceProfileRegistry([]protocolhandler.ServiceProfile{{
		Name: "service", Protocol: "http", Destinations: []protocolhandler.Destination{{IP: net.ParseIP("192.0.2.10"), Port: 80}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler := &recordingHandler{}
	dispatcher, err := NewProtocolDispatcher(registry, handler)
	if err != nil {
		t.Fatal(err)
	}
	err = dispatcher.Handle(context.Background(), protocolhandler.StreamSession{Destination: protocolhandler.Destination{IP: net.ParseIP("192.0.2.10"), Port: 80}})
	if err != nil || !handler.called {
		t.Fatalf("dispatcher did not select handler: called=%t err=%v", handler.called, err)
	}
}

func TestMetricsSnapshotTracksConnectionsAndDispatch(t *testing.T) {
	m := NewMetrics()
	m.connectionStarted()
	m.dispatched("http", 12)
	m.connectionFinished(23)
	snapshot := m.Snapshot()
	if snapshot.ActiveConnections != 0 || snapshot.TotalConnections != 1 || snapshot.ProtocolConnections["http"] != 1 {
		t.Fatalf("unexpected metrics snapshot: %#v", snapshot)
	}
}
