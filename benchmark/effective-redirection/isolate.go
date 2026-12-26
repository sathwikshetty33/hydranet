// Command isolate runs the production CiliumIsolator.Start and Isolate methods
// for a preflight Pod or a sequential list of benchmark Pods. It does not
// implement policy updates itself.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumisolator "github.com/sathwikshetty33/hydranet/core/isolator/cilium"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
)

type event struct {
	Event     string `json:"event"`
	Trial     int    `json:"trial,omitempty"`
	Pod       string `json:"pod,omitempty"`
	Timestamp string `json:"timestamp"`
	Error     string `json:"error,omitempty"`
}

func emit(e event) {
	b, _ := json.Marshal(e)
	fmt.Println(string(b))
}

func main() {
	podArg := flag.String("pod", "", "one namespace/name to isolate")
	podsFile := flag.String("pods-file", "", "newline-delimited namespace/name targets")
	spacing := flag.Duration("spacing", 2500*time.Millisecond, "delay between isolation calls")
	hold := flag.Bool("hold", false, "keep the isolator and admission server running after calls")
	interactive := flag.Bool("interactive", false, "wait for a newline between calls after the configured spacing")
	gateBeforeFirst := flag.Bool("gate-before-first", false, "wait for a newline before the first isolation call as well")
	startDelay := flag.Duration("start-delay", 0, "wait after production Start before the first isolation call")
	flag.Parse()

	if (*podArg == "") == (*podsFile == "") {
		fatal("specify exactly one of -pod or -pods-file")
	}
	nodeName := strings.TrimSpace(os.Getenv("NODENAME"))
	if nodeName == "" {
		fatal("NODENAME must identify the local Kubernetes node")
	}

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
	iso, err := ciliumisolator.NewCiliumIsolator(kube, ciliumisolator.Config{})
	if err != nil {
		fatal(err.Error())
	}
	if err := iso.Start(ctx); err != nil {
		fatal("production Start failed: " + err.Error())
	}
	emit(event{Event: "STARTED", Timestamp: time.Now().UTC().Format(time.RFC3339Nano)})

	var targets []string
	if *podArg != "" {
		targets = []string{*podArg}
	} else {
		f, err := os.Open(*podsFile)
		if err != nil {
			fatal(err.Error())
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				targets = append(targets, line)
			}
		}
		err = scanner.Err()
		_ = f.Close()
		if err != nil {
			fatal(err.Error())
		}
	}

	input := bufio.NewScanner(os.Stdin)
	if *gateBeforeFirst {
		emit(event{Event: "WAITING_FOR_BASELINE", Timestamp: time.Now().UTC().Format(time.RFC3339Nano)})
		if !input.Scan() {
			return
		}
	}
	if *startDelay > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(*startDelay):
		}
	}
	for i, target := range targets {
		parts := strings.SplitN(target, "/", 2)
		if len(parts) != 2 {
			fatal("pod target must be namespace/name: " + target)
		}
		pod := &corev1.Pod{}
		if err := kube.Get(ctx, types.NamespacedName{Namespace: parts[0], Name: parts[1]}, pod); err != nil {
			fatal("get target " + target + ": " + err.Error())
		}
		t0 := time.Now().UTC()
		emit(event{Event: "T0", Trial: i + 1, Pod: target, Timestamp: t0.Format(time.RFC3339Nano)})
		err := iso.Isolate(ctx, pod)
		t1 := time.Now().UTC()
		if err != nil {
			emit(event{Event: "ISOLATE_ERROR", Trial: i + 1, Pod: target, Timestamp: t1.Format(time.RFC3339Nano), Error: err.Error()})
		} else {
			emit(event{Event: "T1", Trial: i + 1, Pod: target, Timestamp: t1.Format(time.RFC3339Nano)})
		}
		if i+1 < len(targets) {
			if *spacing > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(*spacing):
				}
			}
			if *interactive && !input.Scan() {
				return
			}
		}
	}
	emit(event{Event: "ISOLATION_CALLS_COMPLETE", Timestamp: time.Now().UTC().Format(time.RFC3339Nano)})
	if *hold {
		<-ctx.Done()
	}
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}
