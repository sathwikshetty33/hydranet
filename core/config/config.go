package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/sathwikshetty33/hydranet/core/deception"
	"github.com/sathwikshetty33/hydranet/core/isolator"
	"github.com/sathwikshetty33/hydranet/core/isolator/cilium"
	"github.com/sathwikshetty33/hydranet/core/telemetry"
)

type HydranetAgent struct {
	TelemetryCollector telemetry.TelemetryCollector
	Isolator           isolator.Isolator
	DeceptionService   deception.DeceptionService
}

func NewHydranetAgent() (*HydranetAgent, error) {
	collector, err := newTelemetryCollector()
	if err != nil {
		return nil, err
	}
	isolator, err := NewIsolator()
	if err != nil {
		return nil, err
	}
	deceptionService, err := newDeceptionServiceFromEnv()
	if err != nil {
		return nil, fmt.Errorf("configure deception service: %w", err)
	}

	return &HydranetAgent{
		TelemetryCollector: collector,
		Isolator:           isolator,
		DeceptionService:   deceptionService,
	}, nil
}

func newTelemetryCollector() (telemetry.TelemetryCollector, error) {
	collector := strings.ToLower(
		strings.TrimSpace(os.Getenv("TELEMETRYCOLLECTOR")),
	)

	if collector == "" {
		collector = "tetragon"
		log.Printf("Using default Tetragon collector")
	} else {
		log.Printf("Using Telemetry collector: %v", collector)
	}

	switch collector {
	case "tetragon":
		socketPath := os.Getenv("SOCKETPATH")
		if socketPath == "" {
			socketPath = "/var/run/tetragon/tetragon.sock"
		}

		return telemetry.NewTetragonCollector(socketPath), nil

	default:
		return nil, fmt.Errorf(
			"unknown telemetry collector: %s", collector,
		)
	}
}

func NewKubeClient() (client.Client, error) {
	config, err := rest.InClusterConfig()

	if err != nil {
		kubeconfig := os.Getenv("KUBECONFIG")

		if kubeconfig == "" {
			home, homeErr := os.UserHomeDir()
			if homeErr != nil {
				return nil, fmt.Errorf("get home directory: %w", homeErr)
			}

			kubeconfig = filepath.Join(home, ".kube", "config")
		}

		config, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			return nil, fmt.Errorf("load Kubernetes configuration: %w", err)
		}
	}

	scheme := runtime.NewScheme()

	if err := corev1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("register core Kubernetes API: %w", err)
	}

	if err := ciliumv2.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("register Cilium API: %w", err)
	}

	kubeClient, err := client.New(config, client.Options{
		Scheme: scheme,
	})
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes client: %w", err)
	}

	return kubeClient, nil
}

func NewIsolator() (isolator.Isolator, error) {
	isolatorType := strings.ToLower(
		strings.TrimSpace(os.Getenv("ISOLATOR")),
	)

	if isolatorType == "" {
		isolatorType = "cilium"
	}
	switch isolatorType {
	case "cilium":
		receiverNamespace, receiverService, receiverPort, err := deceptionUpstreamFromEnv()
		if err != nil {
			return nil, err
		}
		kubeClient, err := NewKubeClient()
		if err != nil {
			return nil, fmt.Errorf("initialize Kubernetes client: %w", err)
		}
		return cilium.NewCiliumIsolator(
			kubeClient,
			cilium.Config{
				ReceiverNamespace: receiverNamespace,
				ReceiverService:   receiverService,
				ReceiverPort:      receiverPort,
			},
		)
	default:
		return nil, fmt.Errorf(
			"unsupported isolator type: %q",
			isolatorType,
		)
	}
}
