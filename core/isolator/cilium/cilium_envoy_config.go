package cilium

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	CiliumAPIGroup   = "cilium.io"
	CiliumAPIVersion = "v2"
	CCECResourceKind = "CiliumClusterwideEnvoyConfig"

	SharedConfigName = "hydranet-envoy"
	SharedListener   = "hydranet-redirect"

	OriginalSourceAddressAnnotation = "cec.cilium.io/use-original-source-address"
	ProxyProtocolUpstreamTransport  = "envoy.transport_sockets.upstream_proxy_protocol"
)

type EnvoyConfig struct {
	ReceiverNamespace string
	ReceiverService   string
	ReceiverPort      int32
}

type CiliumEnvoyConfigManager struct {
	client client.Client
	config EnvoyConfig
}

func NewCiliumEnvoyConfigManager(
	kubeClient client.Client,
	config EnvoyConfig,
) (*CiliumEnvoyConfigManager, error) {
	if kubeClient == nil {
		return nil, fmt.Errorf("kubernetes client cannot be nil")
	}

	if config.ReceiverNamespace == "" {
		return nil, fmt.Errorf("receiver namespace cannot be empty")
	}

	if config.ReceiverService == "" {
		return nil, fmt.Errorf("receiver service cannot be empty")
	}

	if config.ReceiverPort < 1 || config.ReceiverPort > 65535 {
		return nil, fmt.Errorf("receiver port must be between 1 and 65535")
	}

	return &CiliumEnvoyConfigManager{
		client: kubeClient,
		config: config,
	}, nil
}

func ccecObject() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}

	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   CiliumAPIGroup,
		Version: CiliumAPIVersion,
		Kind:    CCECResourceKind,
	})

	return obj
}

func (m *CiliumEnvoyConfigManager) desired() *unstructured.Unstructured {
	serviceName := fmt.Sprintf(
		"%s/%s:%d",
		m.config.ReceiverNamespace,
		m.config.ReceiverService,
		m.config.ReceiverPort,
	)

	clusterName := fmt.Sprintf(
		"%s:%s:%d",
		m.config.ReceiverNamespace,
		m.config.ReceiverService,
		m.config.ReceiverPort,
	)

	obj := ccecObject()
	obj.SetName(SharedConfigName)

	// Disable original source address preservation for upstream
	// connections. Envoy must establish its own connection to
	// the HydraNet receiver rather than reuse the source Pod's
	// IP address and port.
	obj.SetAnnotations(map[string]string{
		OriginalSourceAddressAnnotation: "false",
	})

	obj.Object["spec"] = map[string]interface{}{
		"backendServices": []interface{}{
			map[string]interface{}{
				"name":      m.config.ReceiverService,
				"namespace": m.config.ReceiverNamespace,
				"number": []interface{}{
					fmt.Sprintf("%d", m.config.ReceiverPort),
				},
			},
		},

		"resources": []interface{}{
			map[string]interface{}{
				"@type": "type.googleapis.com/envoy.config.listener.v3.Listener",
				"name":  SharedListener,
				// The listener address is intentionally omitted.
				// Cilium allocates and registers the proxy port
				// independently on each node.

				"filter_chains": []interface{}{
					map[string]interface{}{
						"filters": []interface{}{
							map[string]interface{}{
								"name": "envoy.filters.network.tcp_proxy",
								"typed_config": map[string]interface{}{
									"@type":        "type.googleapis.com/envoy.extensions.filters.network.tcp_proxy.v3.TcpProxy",
									"stat_prefix":  "hydranet_redirect",
									"cluster":      clusterName,
									"idle_timeout": "300s",
								},
							},
						},
					},
				},
			},

			map[string]interface{}{
				"@type":           "type.googleapis.com/envoy.config.cluster.v3.Cluster",
				"name":            clusterName,
				"connect_timeout": "5s",
				"type":            "EDS",
				"lb_policy":       "ROUND_ROBIN",
				// Carry the intercepted connection's addresses to the shared
				// receiver. In Cilium's redirect path the destination is the
				// backend endpoint IP/port, which the profile registry maps.
				"transport_socket": map[string]interface{}{
					"name": ProxyProtocolUpstreamTransport,
					"typed_config": map[string]interface{}{
						"@type": "type.googleapis.com/envoy.extensions.transport_sockets.proxy_protocol.v3.ProxyProtocolUpstreamTransport",
						"config": map[string]interface{}{
							"version": "V2",
						},
						"transport_socket": map[string]interface{}{
							"name": "envoy.transport_sockets.raw_buffer",
							"typed_config": map[string]interface{}{
								"@type": "type.googleapis.com/envoy.extensions.transport_sockets.raw_buffer.v3.RawBuffer",
							},
						},
					},
				},

				"eds_cluster_config": map[string]interface{}{
					"service_name": serviceName,
				},
			},
		},
	}

	return obj
}

// DesiredResource returns the exact CCEC object that the manager
// will create.
func (m *CiliumEnvoyConfigManager) DesiredResource() *unstructured.Unstructured {
	return m.desired().DeepCopy()
}

// Creates the shared CCEC if absent.
// Existing resources are validated and never overwritten.
func (m *CiliumEnvoyConfigManager) Ensure(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("context cannot be nil")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	desired := m.desired()
	existing := ccecObject()

	err := m.client.Get(
		ctx,
		types.NamespacedName{Name: SharedConfigName},
		existing,
	)

	if err == nil {
		return m.reconcileExisting(ctx, desired)
	}

	if !apierrors.IsNotFound(err) {
		return fmt.Errorf(
			"get shared CCEC %q: %w",
			SharedConfigName,
			err,
		)
	}

	if err := m.client.Create(ctx, desired); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf(
				"create shared CCEC %q: %w",
				SharedConfigName,
				err,
			)
		}

		// Another HydraNet instance may have created the
		// shared configuration concurrently.
		existing = ccecObject()

		if getErr := m.client.Get(
			ctx,
			types.NamespacedName{Name: SharedConfigName},
			existing,
		); getErr != nil {
			return fmt.Errorf(
				"get concurrently created shared CCEC %q: %w",
				SharedConfigName,
				getErr,
			)
		}

		return m.reconcileExisting(ctx, desired)
	}

	return nil
}

// reconcileExisting accepts the desired CCEC. It upgrades the ones that earlier HydraNet
// versions created: without the PROXY v2 transport, for this receiver or for the default
// one. Any other difference remains an error.
func (m *CiliumEnvoyConfigManager) reconcileExisting(
	ctx context.Context,
	desired *unstructured.Unstructured,
) error {
	defaultReceiver := &CiliumEnvoyConfigManager{config: EnvoyConfig{
		ReceiverNamespace: DefaultReceiverNamespace,
		ReceiverService:   DefaultReceiverService,
		ReceiverPort:      DefaultReceiverPort,
	}}
	upgradable := []*unstructured.Unstructured{
		m.desiredWithoutProxyProtocol(),
		defaultReceiver.desiredWithoutProxyProtocol(),
		defaultReceiver.desired(),
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := ccecObject()
		if err := m.client.Get(ctx, types.NamespacedName{Name: SharedConfigName}, current); err != nil {
			return fmt.Errorf("get shared CCEC %q during validation: %w", SharedConfigName, err)
		}
		err := validateExisting(current, desired)
		if err == nil {
			return nil
		}
		if !slices.ContainsFunc(upgradable, func(old *unstructured.Unstructured) bool {
			return validateExisting(current, old) == nil
		}) {
			return err
		}

		before := current.DeepCopy()
		current.Object["spec"] = desired.Object["spec"]
		patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
		if err := m.client.Patch(ctx, current, patch); err != nil {
			return fmt.Errorf("upgrade shared CCEC %q: %w", SharedConfigName, err)
		}
		return nil
	})
}

func (m *CiliumEnvoyConfigManager) desiredWithoutProxyProtocol() *unstructured.Unstructured {
	legacy := m.desired()
	resources, found, err := unstructured.NestedSlice(legacy.Object, "spec", "resources")
	if err != nil || !found || len(resources) < 2 {
		return legacy
	}
	cluster, ok := resources[1].(map[string]interface{})
	if !ok {
		return legacy
	}
	delete(cluster, "transport_socket")
	if err := unstructured.SetNestedSlice(legacy.Object, resources, "spec", "resources"); err != nil {
		return legacy
	}
	return legacy
}

func validateExisting(
	existing, desired *unstructured.Unstructured,
) error {
	// Validate the annotation controlling upstream source
	// address preservation.
	existingAnnotations := existing.GetAnnotations()
	desiredAnnotations := desired.GetAnnotations()

	expectedValue := desiredAnnotations[OriginalSourceAddressAnnotation]
	actualValue, found := existingAnnotations[OriginalSourceAddressAnnotation]

	if !found || actualValue != expectedValue {
		return fmt.Errorf(
			"existing CCEC %q has missing or unexpected annotation %q; "+
				"expected %q, got %q; refusing to overwrite",
			existing.GetName(),
			OriginalSourceAddressAnnotation,
			expectedValue,
			actualValue,
		)
	}

	// Validate the existing CCEC specification.
	existingSpec, found, err := unstructured.NestedFieldNoCopy(
		existing.Object,
		"spec",
	)

	if err != nil {
		return fmt.Errorf("read existing CCEC spec: %w", err)
	}

	if !found || !reflect.DeepEqual(
		existingSpec,
		desired.Object["spec"],
	) {
		actualJSON, _ := json.MarshalIndent(
			existingSpec, "", "  ",
		)

		desiredJSON, _ := json.MarshalIndent(
			desired.Object["spec"], "", "  ",
		)

		return fmt.Errorf(
			"existing CCEC %q has unexpected spec; "+
				"refusing to overwrite\nexisting: %s\ndesired: %s",
			SharedConfigName,
			actualJSON,
			desiredJSON,
		)
	}

	return nil
}
