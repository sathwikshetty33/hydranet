package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/sathwikshetty33/hydranet/core/isolator/cilium"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
)

func main() {
	namespace := flag.String("receiver-namespace", "hydranet-envoy-test", "namespace containing the receiver Service")
	service := flag.String("receiver-service", "hydranet-test-receiver", "receiver Service name")
	port := flag.Int("receiver-port", 8080, "receiver Service port")
	printOnly := flag.Bool("print", false, "print the desired CCEC JSON and exit without contacting Kubernetes")
	flag.Parse()

	config := cilium.EnvoyConfig{
		ReceiverNamespace: *namespace,
		ReceiverService:   *service,
		ReceiverPort:      int32(*port),
	}
	restConfig, err := clientconfig.GetConfig()
	if err != nil {
		fatal(fmt.Errorf("load Kubernetes config: %w", err))
	}
	kubeClient, err := client.New(restConfig, client.Options{Scheme: runtime.NewScheme()})
	if err != nil {
		fatal(fmt.Errorf("create Kubernetes client: %w", err))
	}
	manager, err := cilium.NewCiliumEnvoyConfigManager(kubeClient, config)
	if err != nil {
		fatal(err)
	}
	if *printOnly {
		encoded, err := json.MarshalIndent(manager.DesiredResource().Object, "", "  ")
		if err != nil {
			fatal(err)
		}
		fmt.Println(string(encoded))
		return
	}
	if err := manager.Ensure(context.Background()); err != nil {
		fatal(err)
	}
	fmt.Printf("verified CiliumClusterwideEnvoyConfig %q matches desired Hydranet config\n", cilium.SharedConfigName)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
