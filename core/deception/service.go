package deception

import (
	"context"
	"errors"
	"net"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
	httpHandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/http"
	postgresHandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/postgres"
	redisHandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/redis"
)

type ServiceConfig struct {
	Address        string
	MaxConnections int
	ConnTimeout    time.Duration
	Metadata       MetadataAdapter
	Profiles       []protocolhandler.ServiceProfile
	OnError        func(error)
}

// Service composes the profile registry, protocol dispatcher, and shared
// receiver behind the existing DeceptionService lifecycle interface.
type Service struct {
	receiver *TCPReceiver
	metrics  *Metrics
}

func NewService(config ServiceConfig) (*Service, error) {
	if len(config.Profiles) == 0 {
		return nil, errors.New("at least one service profile is required")
	}
	registry, err := NewServiceProfileRegistry(config.Profiles)
	if err != nil {
		return nil, err
	}
	metrics := NewMetrics()
	dispatcher, err := NewProtocolDispatcher(registry,
		httpHandler.NewHttpHandler(),
		redisHandler.NewHandler(),
		postgresHandler.NewHandler(),
	)
	if err != nil {
		return nil, err
	}
	dispatcher.metrics = metrics
	receiver, err := NewTCPReceiver(TCPReceiverConfig{
		Address: config.Address, MaxConnections: config.MaxConnections,
		ConnTimeout: config.ConnTimeout, Metadata: config.Metadata,
		Handler: dispatcher.Handle, OnError: config.OnError, Metrics: metrics,
	})
	if err != nil {
		return nil, err
	}
	return &Service{receiver: receiver, metrics: metrics}, nil
}

func (s *Service) Start(ctx context.Context) error {
	if s == nil || s.receiver == nil {
		return errors.New("deception service is not initialized")
	}
	return s.receiver.Start(ctx)
}

func (s *Service) Shutdown(ctx context.Context) error {
	if s == nil || s.receiver == nil {
		return nil
	}
	return s.receiver.Shutdown(ctx)
}

func (s *Service) Addr() net.Addr {
	if s == nil || s.receiver == nil || s.receiver.Addr() == nil {
		return nil
	}
	return s.receiver.Addr()
}

func (s *Service) Metrics() MetricsSnapshot {
	if s == nil || s.metrics == nil {
		return MetricsSnapshot{}
	}
	return s.metrics.Snapshot()
}
