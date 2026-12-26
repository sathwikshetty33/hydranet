package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"github.com/sathwikshetty33/hydranet/core/isolator/cilium"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
)

type event struct {
	Name string `json:"event"`
	Time string `json:"time"`
	Err  string `json:"error,omitempty"`
}

func emit(name string, err error) {
	e := event{Name: name, Time: time.Now().UTC().Format(time.RFC3339Nano)}
	if err != nil {
		e.Err = err.Error()
	}
	b, _ := json.Marshal(e)
	fmt.Println(string(b))
}

func main() {
	node := strings.TrimSpace(os.Getenv("NODENAME"))
	if node == "" {
		fatal("NODENAME must be set")
	}
	podName := os.Getenv("TARGET_POD")
	podNS := os.Getenv("TARGET_NAMESPACE")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		fatal(err.Error())
	}
	if err := ciliumv2.AddToScheme(scheme); err != nil {
		fatal(err.Error())
	}
	cfg, err := clientconfig.GetConfig()
	if err != nil {
		fatal(err.Error())
	}
	kube, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fatal(err.Error())
	}
	iso, err := cilium.NewCiliumIsolator(kube, cilium.Config{})
	if err != nil {
		fatal(err.Error())
	}
	if err := iso.Start(ctx); err != nil {
		fatal("production Start failed: " + err.Error())
	}
	emit("STARTED", nil)
	if os.Getenv("START_ONLY") == "true" {
		return
	}
	if podName == "" || podNS == "" {
		fatal("TARGET_POD and TARGET_NAMESPACE must be set")
	}
	if startAt := strings.TrimSpace(os.Getenv("START_AT")); startAt != "" {
		deadline, parseErr := time.Parse(time.RFC3339Nano, startAt)
		if parseErr != nil {
			fatal("invalid START_AT: " + parseErr.Error())
		}
		if delay := time.Until(deadline); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				fatal(ctx.Err().Error())
			case <-timer.C:
			}
		}
	}
	pod := &corev1.Pod{}
	if err := kube.Get(ctx, types.NamespacedName{Namespace: podNS, Name: podName}, pod); err != nil {
		fatal(err.Error())
	}
	emit("T0", nil)
	if err := iso.Isolate(ctx, pod); err != nil {
		emit("ISOLATE_ERROR", err)
		os.Exit(1)
	}
	emit("T1", nil)
}

func fatal(message string) { fmt.Fprintln(os.Stderr, message); os.Exit(1) }
