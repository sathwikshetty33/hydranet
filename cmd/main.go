package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sathwikshetty33/hydranet/core/config"
)

func main() {

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	hydranetAgent, err := config.NewHydranetAgent()
	if err != nil {
		log.Printf("Error while configuring the agent: %v", err)
		return
	}

	if err := hydranetAgent.TelemetryCollector.Start(ctx); err != nil {
		// TODO: Add a retry mechanism with exponential backoff here.
		log.Printf("Error while starting Telemetry collector: %v", err)
		return
	}

	if hydranetAgent.DeceptionService != nil {
		if err := hydranetAgent.DeceptionService.Start(ctx); err != nil {
			log.Printf("Error while starting Deception Engine: %v", err)
			return
		}
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := hydranetAgent.DeceptionService.Shutdown(shutdownCtx); err != nil {
				log.Printf("Error while shutting down Deception Engine: %v", err)
			}
		}()
	}

	if err := hydranetAgent.Isolator.Start(ctx); err != nil {
		log.Printf("Error while starting Isolator: %v", err)
		return
	}

	log.Println("HydraNet agent started successfully")

	for {
		select {
		case event, ok := <-hydranetAgent.TelemetryCollector.Events():
			if !ok {
				log.Println("Tetragon event stream closed")
				return
			}
			log.Printf(
				"SYSCALL | Time=%s | Node=%s | Pod=%s/%s | Container=%s | PID=%d | ExecID=%s | SyscallID=%d | Phase=%s",
				event.Timestamp.Format("15:04:05.000"),
				event.NodeName,
				event.PodNamespace,
				event.PodName,
				event.ContainerName,
				event.PID,
				event.ProcessExecID,
				event.SyscallID,
				event.Phase,
			)

		case <-ctx.Done():
			log.Println("Shutting down HydraNet agent...")
			return
		}
	}
}
