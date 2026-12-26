package cilium

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimmetav1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	policyapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	DefaultPodIdentityLabel = "hydranet.io/pod-id"
	DefaultPolicyName       = "hydranet-isolation"

	DefaultEnvoyConfigName   = "hydranet-envoy"
	DefaultEnvoyListenerName = "hydranet-redirect"

	// Where redirected traffic goes when the deception engine is off.
	DefaultReceiverNamespace = "hydranet-envoy-test"
	DefaultReceiverService   = "hydranet-test-receiver"
	DefaultReceiverPort      = 8080

	// Reserved identity used to ensure the policy initially selects no real Pod.
	InitialIdentityValue = "hydranet-no-pod-selected"

	CoreDNSNamespaceLabel = "k8s:io.kubernetes.pod.namespace"
	CoreDNSAppLabel       = "k8s:k8s-app"
	CoreDNSAppValue       = "kube-dns"
	CoreDNSNamespace      = "kube-system"
)

type Config struct {
	PolicyName        string
	PodIdentityLabel  string
	CoreDNSAppLabel   string
	CoreDNSNamespace  string
	ReceiverNamespace string
	ReceiverService   string
	ReceiverPort      int32

	// ReplacePods takes an isolated Pod out of its ReplicaSet and its Services.
	ReplacePods bool
}

type CiliumIsolator struct {
	client client.Client
	config Config

	startMu  sync.Mutex
	updateMu sync.Mutex

	stateMu sync.RWMutex
	started bool
}

func NewCiliumIsolator(
	kubeClient client.Client,
	config Config,
) (*CiliumIsolator, error) {
	if kubeClient == nil {
		return nil, fmt.Errorf("kubernetes client cannot be nil")
	}

	if config.PolicyName == "" {
		config.PolicyName = DefaultPolicyName
	}
	if config.ReceiverNamespace == "" {
		config.ReceiverNamespace = DefaultReceiverNamespace
	}
	if config.ReceiverService == "" {
		config.ReceiverService = DefaultReceiverService
	}
	if config.ReceiverPort == 0 {
		config.ReceiverPort = DefaultReceiverPort
	}
	if config.ReceiverPort < 1 || config.ReceiverPort > 65535 {
		return nil, fmt.Errorf("receiver port must be between 1 and 65535")
	}

	if config.PodIdentityLabel == "" {
		config.PodIdentityLabel = DefaultPodIdentityLabel
	}

	if config.CoreDNSNamespace == "" {
		config.CoreDNSNamespace = CoreDNSNamespace
	}

	if config.CoreDNSAppLabel == "" {
		config.CoreDNSAppLabel = CoreDNSAppLabel
	}
	return &CiliumIsolator{
		client: kubeClient,
		config: config,
	}, nil
}

// Returns the key of the cluster-scoped CCNP.
// A CCNP has no namespace.
func (c *CiliumIsolator) policyKey() types.NamespacedName {
	return types.NamespacedName{
		Name: c.config.PolicyName,
	}
}

func metav1TypeMeta() metav1.TypeMeta {
	return metav1.TypeMeta{
		APIVersion: ciliumv2.SchemeGroupVersion.String(),
		Kind:       ciliumv2.CCNPKindDefinition,
	}
}

func metav1ObjectMeta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: name,
	}
}

// Constructs the complete Hydranet CCNP.
// The initial selector matches no real Pod. Isolate() adds compromised
// Pod identities to this selector without recreating the policy.
//
// We here redirect all kind of intra cluster traffic apart from DNS to
// HydraNet deception engine through Envoy.
// External connectivity, including external DNS, remains allowed.
func (c *CiliumIsolator) newCiliumPolicy() *ciliumv2.CiliumClusterwideNetworkPolicy {
	// TODO: i) Currentlty we only support TCP in for decption while UDP requests apart from
	// DNS are blocked. We would want to support that as well in future.
	// ii) Cilium does not support DNS detection over port ranges it considers the default port 53
	// for both TCP and UDP requests. So a DNS request made over other ports (also includes DoT, DoH and DoQ)
	// are still redirected to HydraNet deception engine.
	// So we must handle it there and redirect to k8s DNS server.
	return &ciliumv2.CiliumClusterwideNetworkPolicy{
		TypeMeta:   metav1TypeMeta(),
		ObjectMeta: metav1ObjectMeta(c.config.PolicyName),
		Spec: &policyapi.Rule{
			Description: "Redirect compromised Pod cluster-bound TCP traffic to Hydranet",

			EndpointSelector: policyapi.NewESFromMatchRequirements(
				nil,
				[]slimmetav1.LabelSelectorRequirement{
					{
						Key:      c.config.PodIdentityLabel,
						Operator: slimmetav1.LabelSelectorOpIn,
						Values:   []string{InitialIdentityValue},
					},
				},
			),

			Egress: []policyapi.EgressRule{
				{
					// Rule 1: Redirect cluster-bound TCP traffic.
					// TCP/53 is excluded.
					EgressCommonRule: policyapi.EgressCommonRule{
						ToEntities: policyapi.EntitySlice{
							policyapi.EntityCluster,
						},
					},
					ToPorts: policyapi.PortRules{
						{
							Ports: []policyapi.PortProtocol{
								{
									Port:     "1",
									EndPort:  52,
									Protocol: policyapi.ProtoTCP,
								},
								{
									Port:     "54",
									EndPort:  65535,
									Protocol: policyapi.ProtoTCP,
								},
							},
							Listener: &policyapi.Listener{
								EnvoyConfig: &policyapi.EnvoyConfig{
									Kind: "CiliumClusterwideEnvoyConfig",
									Name: DefaultEnvoyConfigName,
								},
								Name:     DefaultEnvoyListenerName,
								Priority: 1,
							},
						},
					},
				},

				{
					// Rule 2: Allow DNS traffic directly to CoreDNS.
					EgressCommonRule: policyapi.EgressCommonRule{
						ToEndpoints: []policyapi.EndpointSelector{
							policyapi.NewESFromMatchRequirements(
								nil,
								[]slimmetav1.LabelSelectorRequirement{
									{
										Key:      CoreDNSNamespaceLabel,
										Operator: slimmetav1.LabelSelectorOpIn,
										Values:   []string{CoreDNSNamespace},
									},
									{
										Key:      CoreDNSAppLabel,
										Operator: slimmetav1.LabelSelectorOpIn,
										Values:   []string{CoreDNSAppValue},
									},
								},
							),
						},
					},
					ToPorts: policyapi.PortRules{
						{
							Ports: []policyapi.PortProtocol{
								{
									Port:     "53",
									Protocol: policyapi.ProtoUDP,
								},
								{
									Port:     "53",
									Protocol: policyapi.ProtoTCP,
								},
							},
						},
					},
				},

				{
					// Rule 3: Preserve external connectivity.
					EgressCommonRule: policyapi.EgressCommonRule{
						ToEntities: policyapi.EntitySlice{
							policyapi.EntityWorld,
						},
					},
				},
			},
		},
	}
}

// Ensures the CCNP exists and is valid.
// If not present creates a new one.
// We are not blocking here and keeping lifecycle cancellation clean up
// in a seperate go routine so that we get inidication that CCNP has been created sucessfully.
func (c *CiliumIsolator) Start(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("context cannot be nil")
	}

	c.startMu.Lock()

	c.stateMu.RLock()
	started := c.started
	c.stateMu.RUnlock()

	if started {
		c.startMu.Unlock()
		return fmt.Errorf("cilium isolator is already started")
	}

	if err := ctx.Err(); err != nil {
		c.startMu.Unlock()
		return err
	}

	if err := c.ensurePolicy(ctx); err != nil {
		c.startMu.Unlock()
		return fmt.Errorf("initialize Cilium CCNP: %w", err)
	}

	if err := ctx.Err(); err != nil {
		c.startMu.Unlock()
		return err
	}

	if err := c.LabelExistingPods(ctx); err != nil {
		c.startMu.Unlock()
		return err
	}
	envoyConfig := EnvoyConfig{
		ReceiverNamespace: c.config.ReceiverNamespace,
		ReceiverService:   c.config.ReceiverService,
		ReceiverPort:      c.config.ReceiverPort,
	}
	envoyListener, err := NewCiliumEnvoyConfigManager(c.client, envoyConfig)
	if err != nil {
		c.startMu.Unlock()
		return err
	}
	if err := envoyListener.Ensure(ctx); err != nil {
		c.startMu.Unlock()
		return err
	}
	config := AdmissionWebhookConfig{
		Address:  ":9443",
		CertFile: "/etc/hydranet/tls/tls.crt",
		KeyFile:  "/etc/hydranet/tls/tls.key",
	}
	admissionWebhook, err := NewAdmissionWebhook(config, c, ctx)
	if err != nil {
		c.startMu.Unlock()
		return err
	}
	err = admissionWebhook.Start(ctx)
	if err != nil {
		c.startMu.Unlock()
		return err
	}
	c.stateMu.Lock()
	c.started = true
	c.stateMu.Unlock()
	c.startMu.Unlock()

	// Keeping life cycle management in a go routine.
	go func() {
		<-ctx.Done()

		c.updateMu.Lock()

		c.stateMu.Lock()
		c.started = false
		c.stateMu.Unlock()

		c.updateMu.Unlock()
	}()

	return nil
}

// Creates the CCNP if it does not exist.
// It never overwrites an existing policy.
func (c *CiliumIsolator) ensurePolicy(ctx context.Context) error {
	policy := &ciliumv2.CiliumClusterwideNetworkPolicy{}

	err := c.client.Get(ctx, c.policyKey(), policy)

	if err == nil {
		if err := c.validatePolicy(policy); err != nil {
			return fmt.Errorf("existing CCNP is invalid: %w", err)
		}

		return nil
	}

	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("fetch CCNP: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	policy = c.newCiliumPolicy()

	if err := c.client.Create(ctx, policy); err != nil {
		// Another instance may have created it between Get and Create since it is a daemonset deployment.
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create CCNP: %w", err)
		}
	}

	// Verify the policy persisted with the expected structure.
	policy = &ciliumv2.CiliumClusterwideNetworkPolicy{}

	if err := c.client.Get(ctx, c.policyKey(), policy); err != nil {
		return fmt.Errorf("fetch created CCNP: %w", err)
	}

	if err := c.validatePolicy(policy); err != nil {
		return fmt.Errorf("validate created CCNP: %w", err)
	}

	return nil
}

// Checks the complete typed CCNP specification.
// Only the dynamic identity values are normalized before comparison.
// All other policy fields must match the expected Hydranet policy.
func (c *CiliumIsolator) validatePolicy(
	policy *ciliumv2.CiliumClusterwideNetworkPolicy,
) error {
	if policy == nil {
		return fmt.Errorf("policy cannot be nil")
	}

	if policy.Spec == nil {
		return fmt.Errorf("policy spec is missing")
	}

	if len(policy.Specs) != 0 {
		return fmt.Errorf("policy must use spec, not specs")
	}

	if _, err := c.identityExpression(policy); err != nil {
		return err
	}

	if _, err := c.identityValues(policy); err != nil {
		return err
	}

	actualCopy := policy.DeepCopy()

	// Normalize ONLY the dynamic identity values.
	if err := c.setIdentityValues(
		actualCopy,
		[]string{InitialIdentityValue},
	); err != nil {
		return fmt.Errorf(
			"normalize existing identity selector: %w",
			err,
		)
	}

	expected := c.newCiliumPolicy()

	// Compare the complete API representation.
	actualJSON, err := json.Marshal(actualCopy.Spec)
	if err != nil {
		return fmt.Errorf("serialize existing CCNP spec: %w", err)
	}
	expectedJSON, err := json.Marshal(expected.Spec)
	if err != nil {
		return fmt.Errorf("serialize expected CCNP spec: %w", err)
	}
	if !bytes.Equal(actualJSON, expectedJSON) {
		return fmt.Errorf(
			"policy spec does not match expected Hydranet policy",
		)
	}

	return nil
}

// Isolate adds the Pod's preassigned identity to the CCNP selector.
//
// The update is idempotent and uses optimistic locking to protect
// against concurrent writers.
func (c *CiliumIsolator) Isolate(
	ctx context.Context,
	pod *corev1.Pod,
) error {
	if ctx == nil {
		return fmt.Errorf("context cannot be nil")
	}

	if pod == nil {
		return fmt.Errorf("pod cannot be nil")
	}

	if pod.UID == "" {
		return fmt.Errorf("pod UID cannot be empty")
	}

	podID, exists := pod.Labels[c.config.PodIdentityLabel]

	if !exists || podID == "" {
		return fmt.Errorf(
			"pod %s/%s is missing required identity label %q",
			pod.Namespace,
			pod.Name,
			c.config.PodIdentityLabel,
		)
	}

	if podID == InitialIdentityValue {
		return fmt.Errorf(
			"pod %s/%s uses the reserved Hydranet identity value",
			pod.Namespace,
			pod.Name,
		)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	c.updateMu.Lock()
	defer c.updateMu.Unlock()

	c.stateMu.RLock()
	started := c.started
	c.stateMu.RUnlock()

	if !started {
		return fmt.Errorf("cilium isolator has not been started")
	}
	// Preventing the lost update problem here.
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}

		policy := &ciliumv2.CiliumClusterwideNetworkPolicy{}

		if err := c.client.Get(ctx, c.policyKey(), policy); err != nil {
			return fmt.Errorf("fetch CCNP: %w", err)
		}

		base := policy.DeepCopy()

		values, err := c.identityValues(policy)
		if err != nil {
			return err
		}

		// Idempotency: do not add the same identity twice.
		for _, value := range values {
			if value == podID {
				return nil
			}
		}

		values = append(values, podID)
		sort.Strings(values)

		if err := c.setIdentityValues(policy, values); err != nil {
			return err
		}

		// Optimistic locking protects against concurrent writers,
		// including other Hydranet instances.
		patch := client.MergeFromWithOptions(
			base,
			client.MergeFromWithOptimisticLock{},
		)

		return c.client.Patch(ctx, policy, patch)
	})

	if err != nil {
		return fmt.Errorf(
			"isolate pod %s/%s (UID %s): %w",
			pod.Namespace,
			pod.Name,
			pod.UID,
			err,
		)
	}

	if c.config.ReplacePods {
		go c.releaseLater(context.WithoutCancel(ctx), pod)
	}

	return nil
}

// Locates the Hydranet identity selector.
// It detects duplicate identity expressions rather than modifying
// an arbitrary one.
func (c *CiliumIsolator) identityExpression(
	policy *ciliumv2.CiliumClusterwideNetworkPolicy,
) (*slimmetav1.LabelSelectorRequirement, error) {

	selector := policy.Spec.EndpointSelector.LabelSelector

	if selector == nil {
		return nil, fmt.Errorf("endpoint selector is missing")
	}

	var identity *slimmetav1.LabelSelectorRequirement

	for i := range selector.MatchExpressions {
		expression := &selector.MatchExpressions[i]

		if expression.Key != c.config.PodIdentityLabel {
			continue
		}

		if identity != nil {
			return nil, fmt.Errorf(
				"duplicate Hydranet identity selectors found",
			)
		}

		if expression.Operator != slimmetav1.LabelSelectorOpIn {
			return nil, fmt.Errorf(
				"identity selector must use In, got %q",
				expression.Operator,
			)
		}

		identity = expression
	}

	if identity == nil {
		return nil, fmt.Errorf(
			"identity selector %q not found",
			c.config.PodIdentityLabel,
		)
	}

	return identity, nil
}

// Returns the current Hydranet identity selector values.
func (c *CiliumIsolator) identityValues(
	policy *ciliumv2.CiliumClusterwideNetworkPolicy,
) ([]string, error) {
	expression, err := c.identityExpression(policy)
	if err != nil {
		return nil, err
	}

	// We always initilaize it with `InitialIdentityValue` so
	// there will always be atleast 1 value if the CCNP was created
	// by Hydranet.
	if len(expression.Values) == 0 {
		return nil, fmt.Errorf(
			"identity selector values cannot be empty",
		)
	}

	values := make([]string, len(expression.Values))
	copy(values, expression.Values)

	for _, value := range values {
		if value == "" {
			return nil, fmt.Errorf(
				"identity selector contains an empty value",
			)
		}
	}

	return values, nil
}

// Updates only the Hydranet identity selector.
// Other endpoint selector requirements and egress rules are preserved.
func (c *CiliumIsolator) setIdentityValues(
	policy *ciliumv2.CiliumClusterwideNetworkPolicy,
	values []string,
) error {
	expression, err := c.identityExpression(policy)
	if err != nil {
		return err
	}

	if len(values) == 0 {
		return fmt.Errorf("identity selector values cannot be empty")
	}

	for _, value := range values {
		if value == "" {
			return fmt.Errorf(
				"identity selector cannot contain an empty value",
			)
		}
	}

	expression.Values = append([]string(nil), values...)

	return nil
}

func (c *CiliumIsolator) LabelExistingPods(ctx context.Context) error {

	if err := ctx.Err(); err != nil {
		return err
	}

	pods := &corev1.PodList{}
	// Expecting NodeName to be injected via k8s downward API.
	nodeName := os.Getenv("NODENAME")

	err := c.client.List(
		ctx,
		pods,
		client.MatchingFields{"spec.nodeName": nodeName},
	)
	if err != nil {
		return fmt.Errorf(
			"failed to list Pods on node %q: %w",
			nodeName,
			err,
		)
	}

	for i := range pods.Items {
		if err := ctx.Err(); err != nil {
			return err
		}

		pod := &pods.Items[i]

		if err := c.ensureIdentity(ctx, pod); err != nil {
			return fmt.Errorf(
				"failed to label Pod %s/%s: %w",
				pod.Namespace,
				pod.Name,
				err,
			)
		}
	}

	return nil
}

func (c *CiliumIsolator) ensureIdentity(
	ctx context.Context,
	pod *corev1.Pod,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &corev1.Pod{}

		err := c.client.Get(
			ctx,
			types.NamespacedName{
				Namespace: pod.Namespace,
				Name:      pod.Name,
			},
			latest,
		)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}

		if latest.Labels != nil {
			if value, exists := latest.Labels[c.config.PodIdentityLabel]; exists {
				if value != "" {
					log.Printf("Pod: %v already has an identity label value", pod.Name)
					return nil
				}
				if value == InitialIdentityValue {
					return fmt.Errorf("pod: %v has DefaultPodIdentityLabel", pod.Name)
				}
				return nil
			}
		}

		identity, err := uuid.NewUUID()
		if err != nil {
			return fmt.Errorf("failed to generate Pod identity: %w", err)
		}

		base := latest.DeepCopy()

		if latest.Labels == nil {
			latest.Labels = make(map[string]string)
		}

		latest.Labels[c.config.PodIdentityLabel] = identity.String()

		return c.client.Patch(
			ctx,
			latest,
			client.MergeFromWithOptions(
				base,
				client.MergeFromWithOptimisticLock{},
			),
		)
	})
}
