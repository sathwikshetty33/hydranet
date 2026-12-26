package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/sathwikshetty33/hydranet/core/deception"
	deceptionkubernetes "github.com/sathwikshetty33/hydranet/core/deception/kubernetes"
	"github.com/sathwikshetty33/hydranet/core/isolator"
	"github.com/sathwikshetty33/hydranet/core/isolator/cilium"
	"github.com/sathwikshetty33/hydranet/core/telemetry"
)

type HydranetAgent struct {
	TelemetryCollector telemetry.TelemetryCollector
	Isolator           isolator.Isolator
	Deception          deception.DeceptionService // nil if it is off
}

func NewHydranetAgent() (*HydranetAgent, error) {
	collector, err := newTelemetryCollector()
	if err != nil {
		return nil, err
	}
	agent := &HydranetAgent{TelemetryCollector: collector}

	receiver := cilium.Config{ReplacePods: strings.EqualFold(strings.TrimSpace(os.Getenv("ISOLATION_REPLACE_PODS")), "true")}
	deceptionConfig, err := deceptionFromEnv()
	if err != nil {
		return nil, fmt.Errorf("configure the deception engine: %w", err)
	}
	if deceptionConfig != nil {
		kubeClient, err := NewKubeClient()
		if err != nil {
			return nil, fmt.Errorf("initialize Kubernetes client: %w", err)
		}
		clientset, err := newClientset()
		if err != nil {
			return nil, err
		}
		deceptionConfig.Engine.Endpoints = deceptionkubernetes.Endpoints{Client: clientset}
		deceptionConfig.Engine.PodName = deceptionkubernetes.NewPodNames(clientset).Find
		deceptionConfig.Engine.Metadata = deception.ProxyV2Adapter{Trusted: cilium.NewEnvoyAddresses(kubeClient).Contains}
		engine, err := deception.NewEngine(deceptionConfig.Engine)
		if err != nil {
			return nil, fmt.Errorf("configure the deception engine: %w", err)
		}
		agent.Deception = reloadingEngine{engine, deceptionConfig.ProfilesFile, 10 * time.Second}
		receiver.ReceiverNamespace = deceptionConfig.ReceiverNamespace
		receiver.ReceiverService = deceptionConfig.ReceiverService
		receiver.ReceiverPort = deceptionConfig.ReceiverPort
	}
	agent.Isolator, err = newIsolator(receiver)
	if err != nil {
		return nil, err
	}

	return agent, nil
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

func kubeConfig() (*rest.Config, error) {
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
	return config, nil
}

// newClientset creates the client that can watch.
func newClientset() (kubernetes.Interface, error) {
	config, err := kubeConfig()
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes clientset: %w", err)
	}
	return clientset, nil
}

func NewKubeClient() (client.Client, error) {
	config, err := kubeConfig()
	if err != nil {
		return nil, err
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

func newIsolator(ciliumConfig cilium.Config) (isolator.Isolator, error) {
	isolatorType := strings.ToLower(
		strings.TrimSpace(os.Getenv("ISOLATOR")),
	)

	if isolatorType == "" {
		isolatorType = "cilium"
	}
	switch isolatorType {
	case "cilium":
		kubeClient, err := NewKubeClient()
		if err != nil {
			return nil, fmt.Errorf("initialize Kubernetes client: %w", err)
		}
		return cilium.NewCiliumIsolator(
			kubeClient,
			ciliumConfig,
		)
	default:
		return nil, fmt.Errorf(
			"unsupported isolator type: %q",
			isolatorType,
		)
	}
}
