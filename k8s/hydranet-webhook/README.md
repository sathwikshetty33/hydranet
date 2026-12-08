<h1 align="center">HydraNet</h1>

<p align="center">
  Active Kubernetes Defence through Behavioural Monitoring and Deception
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Language-Go-00ADD8?logo=go&logoColor=white" alt="Go">
  <img src="https://img.shields.io/badge/Kubernetes-326CE5?logo=kubernetes&logoColor=white" alt="Kubernetes">
  <img src="https://img.shields.io/badge/Networking-Cilium-F8C517?logo=cilium&logoColor=black" alt="Cilium">
  <img src="https://img.shields.io/badge/Status-Experimental-orange" alt="Experimental">
</p>

<p align="center">
  <a href="#overview">Overview</a> •
  <a href="#features">Features</a> •
  <a href="#architecture">Architecture</a> •
  <a href="#getting-started">Getting Started</a> •
  <a href="#benchmarks">Benchmarks</a> •
  <a href="#contributing">Contributing</a>
</p>

---

## Overview

HydraNet is an active defence framework for Kubernetes that brings together runtime behavioural monitoring, dynamic network isolation and service deception.

Instead of simply terminating a compromised workload or blocking its network access, HydraNet aims to redirect lateral network traffic into a controlled deception environment while preserving selected network functionality.

This allows suspicious workloads to remain observable without exposing legitimate internal services to further lateral movement.

HydraNet is built in Go and designed to run as a distributed, lightweight Kubernetes-native security framework.

> [!NOTE]
> HydraNet is under active development and is currently intended for security research and experimental Kubernetes environments.

## Features

- **Runtime monitoring:** Collect workload security telemetry through Tetragon.
- **Dynamic isolation:** Isolate individual Pods without restarting or recreating them.
- **Transparent redirection:** Redirect supported internal TCP traffic through Cilium and Envoy.
- **Identity-preserving enforcement:** Avoid Cilium security identity changes when isolating workloads.
- **Automatic workload identification:** Assign Pod identities through a mutating admission webhook.
- **Distributed deployment:** Run HydraNet agents across Kubernetes nodes using a DaemonSet.
- **Shared policy management:** Manage isolated workloads through a single cluster-wide network policy.
- **Service deception:** Emulate internal services through a shared, extensible deception engine.

## Architecture

HydraNet separates behavioural monitoring, network enforcement and deception into independent components.

```mermaid
flowchart TD
    A[Kubernetes Workload] --> B[Tetragon]
    B --> C[Behavioural Monitor]
    C --> D[Threat Detection]
    D --> E[HydraNet Isolator]
    E --> F[Cilium Network Policy]
    F --> G[Envoy]
    G --> H[Deception Engine]
    H --> I[Synthetic Response]
```

The diagram represents HydraNet's intended end-to-end architecture.

### Behavioural monitoring

HydraNet uses runtime telemetry from Tetragon to observe workload behaviour and provide the information needed to identify suspicious activity.

### Isolation

Each managed Pod is assigned a unique identity through the `hydranet.io/pod-id` label.

When a workload is selected for isolation, HydraNet updates the endpoint selector of a persistent Cilium network policy. This avoids creating individual policies or modifying workload labels during isolation.

### Traffic redirection

Cilium redirects supported cluster-bound TCP traffic from isolated workloads through a shared Envoy listener.

External connectivity and ordinary Kubernetes DNS resolution are preserved.

### Deception

The deception engine is designed to emulate multiple internal services through a shared listener and protocol-specific handlers.

Rather than deploying a separate honeypot for every service, HydraNet uses service profiles to determine how redirected requests should be handled.

## Technology stack

| Component | Technology |
| --- | --- |
| Core implementation | Go |
| Container orchestration | Kubernetes |
| Runtime monitoring | Tetragon |
| Network enforcement | Cilium |
| Traffic proxying | Envoy |
| Certificate management | cert-manager |

## Getting started

### Prerequisites

Before deploying HydraNet, ensure your cluster has the following components installed:

- [Kubernetes](https://kubernetes.io/)
- [Cilium](https://cilium.io/) with Envoy support
- [Tetragon](https://tetragon.io/)
- [cert-manager](https://cert-manager.io/)
- [kubectl](https://kubernetes.io/docs/reference/kubectl/)

HydraNet also requires access to the Tetragon Unix socket on each participating node:

```text
/var/run/tetragon/tetragon.sock
```

### Installation

> [!IMPORTANT]
> Use a disposable Kubernetes cluster for your first deployment. HydraNet manages cluster-wide network policies and admission resources. Startup reconciliation can also modify labels on existing Pods, including system workloads.

Run the following commands from the repository root.

#### 1. Configure Envoy

HydraNet requires a compatible `CiliumClusterwideEnvoyConfig` with the following names:

| Resource | Name |
| --- | --- |
| CCEC | `hydranet-envoy` |
| Listener | `hydranet-redirect` |

Leave the listener address unspecified so that Cilium can allocate its proxy port dynamically.

Configure a reachable upstream receiver before testing traffic redirection.

#### 2. Create the namespace and permissions

```bash
kubectl apply -f k8s/hydranet-webhook/00-namespace-rbac.yaml
```

#### 3. Configure TLS certificates

```bash
kubectl apply -f k8s/hydranet-webhook/01-certificate-issuer.yaml
```

Wait for certificate issuance:

```bash
kubectl wait -n hydranet-system \
  --for=condition=Ready \
  certificate/hydranet-webhook-ca \
  --timeout=180s

kubectl wait -n hydranet-system \
  --for=condition=Ready \
  issuer/hydranet-webhook-ca \
  --timeout=60s

kubectl wait -n hydranet-system \
  --for=condition=Ready \
  certificate/hydranet-webhook-cert \
  --timeout=180s
```

#### 4. Deploy HydraNet

The supplied DaemonSet references the following container image:

```text
ghcr.io/sathwikshetty33/hydranet:latest
```

For reproducible deployments, use a reviewed immutable image tag or digest.

```bash
kubectl apply -f k8s/hydranet-webhook/02-daemonset-service.yaml
```

Wait for the agents to become ready:

```bash
kubectl rollout status ds/hydranet-agent \
  -n hydranet-system \
  --timeout=180s
```

Confirm that the webhook Service has ready endpoints:

```bash
kubectl get endpointslice \
  -n hydranet-system \
  -l kubernetes.io/service-name=hydranet-webhook
```

#### 5. Enable the admission webhook

```bash
kubectl apply -f k8s/hydranet-webhook/03-mutating-webhook.yaml
```

Verify that the webhook has been registered:

```bash
kubectl get mutatingwebhookconfiguration \
  hydranet-pod-identity -o yaml
```

Confirm that `clientConfig.caBundle` has been populated by cert-manager before creating new workloads.

## Usage

### Verify the deployment

```bash
kubectl get pods -n hydranet-system -o wide
```

### Create a test workload

```bash
kubectl create namespace hydranet-test

kubectl run test-client \
  -n hydranet-test \
  --image=busybox:1.36 \
  --restart=Never \
  -- sleep 3600
```

### Inspect the workload identity

```bash
kubectl get pod test-client \
  -n hydranet-test \
  -o jsonpath='{.metadata.labels.hydranet\.io/pod-id}'
```

The output should contain the UUID assigned to the Pod by HydraNet.

### Inspect the Cilium endpoint

```bash
kubectl get ciliumendpoint test-client \
  -n hydranet-test -o yaml
```

### Inspect the isolation policy

```bash
kubectl get ciliumclusterwidenetworkpolicy \
  hydranet-isolation -o yaml
```

The policy maintains the identities of workloads selected for isolation.

Use the repository's benchmark harnesses to invoke the isolation methods and verify traffic redirection.

## Configuration

| Parameter | Default |
| --- | --- |
| Namespace | `hydranet-system` |
| DaemonSet | `hydranet-agent` |
| ServiceAccount | `hydranet-agent` |
| Webhook Service | `hydranet-webhook` |
| Webhook port | `9443` |
| Pod identity label | `hydranet.io/pod-id` |
| Isolation policy | `hydranet-isolation` |
| Envoy configuration | `hydranet-envoy` |
| Envoy listener | `hydranet-redirect` |
| TLS certificate | `/etc/hydranet/tls/tls.crt` |
| TLS private key | `/etc/hydranet/tls/tls.key` |

### Namespace exclusions

The supplied admission webhook excludes the following namespaces:

```text
kube-system
kube-public
kube-node-lease
cilium-secrets
hydranet-system
hydranet-demo
cert-manager
```

These exclusions can be modified through the webhook's `namespaceSelector`.

They currently apply only to admission requests, not startup reconciliation.

## Benchmarks

HydraNet's Cilium isolator was evaluated through 20 sequential isolation trials using actual dataplane redirection events.

| Metric | Median | P95 |
| --- | ---: | ---: |
| Isolation API acknowledgement | 33.34 ms | 50.93 ms |
| Cilium policy import | 37.17 ms | 63.87 ms |
| Endpoint BPF reload | 757.23 ms | 1129.78 ms |
| **First observed redirection** | **869.99 ms** | **1287.55 ms** |

The benchmark was conducted without changing cluster-wide Cilium identity timers or restarting the target workloads.

Measurements represent the time from invoking the isolation method to the first observed redirected packet. They do not include threat detection or deception response latency.

For detailed methodology, individual measurements and experimental evidence, see the [benchmark results](../../benchmark/results/).

## Deployment manifests

```text
k8s/hydranet-webhook/
├── 00-namespace-rbac.yaml
├── 01-certificate-issuer.yaml
├── 02-daemonset-service.yaml
├── 03-mutating-webhook.yaml
└── README.md
```

| Manifest | Purpose |
| --- | --- |
| `00-namespace-rbac.yaml` | Namespace and access permissions |
| `01-certificate-issuer.yaml` | Webhook certificate management |
| `02-daemonset-service.yaml` | Agent deployment and webhook Service |
| `03-mutating-webhook.yaml` | Admission webhook registration |

## Known limitations

HydraNet is experimental software. The following limitations should be considered before deployment:

- Startup reconciliation labels existing node-local Pods, including infrastructure workloads.
- The sample `EXCLUDED_NAMESPACES` environment variable is not currently consumed by the application.
- Admission uses `failurePolicy: Fail`. An unavailable webhook can prevent matching Pods from being created.
- Existing non-empty workload identities are preserved. Identity ownership and uniqueness require further hardening.
- Runtime telemetry is not yet connected to automatic isolation.
- The Envoy configuration manager requires an update to support the address-free listener configuration used in the successful benchmark.
- Multi-node operation and complete deception engine integration require further validation.

## Troubleshooting

<details>
<summary><b>HydraNet agents are not ready</b></summary>

Inspect the deployment and application logs:

```bash
kubectl describe ds hydranet-agent -n hydranet-system

kubectl get pods -n hydranet-system

kubectl logs -n hydranet-system <pod-name>
```

Check container image availability, mounted certificates, Tetragon socket access and Kubernetes API permissions.

</details>

<details>
<summary><b>Webhook certificates are unavailable</b></summary>

```bash
kubectl get certificates,issuers,secrets \
  -n hydranet-system
```

Ensure that cert-manager and its CA injector are running correctly.

</details>

<details>
<summary><b>Pod creation fails</b></summary>

```bash
kubectl get endpointslice -n hydranet-system

kubectl get mutatingwebhookconfiguration \
  hydranet-pod-identity -o yaml
```

Verify that the webhook Service has ready endpoints and that its CA bundle has been populated.

</details>

<details>
<summary><b>Pods are not receiving identities</b></summary>

Check the webhook namespace selector and confirm that the Pod was created after the admission webhook was registered.

Inspect the HydraNet agent logs for admission errors.

</details>

<details>
<summary><b>Traffic is not being redirected</b></summary>

Verify that:

- The Pod identity is present in the isolation policy selector.
- Cilium has realized the updated endpoint policy.
- The CCEC and listener names match the isolator configuration.
- The listener does not specify an explicit address.
- Cilium has allocated a proxy port.
- The upstream receiver is reachable.

Use Hubble and Cilium agent logs to inspect the actual traffic path.

</details>

## Uninstallation

> [!WARNING]
> Always remove the admission webhook before removing its backing Service. Leaving a fail-closed webhook registered without a functioning endpoint can prevent Pod creation.

```bash
kubectl delete mutatingwebhookconfiguration hydranet-pod-identity

kubectl delete -f k8s/hydranet-webhook/02-daemonset-service.yaml

kubectl delete -f k8s/hydranet-webhook/01-certificate-issuer.yaml
```

If the isolation policy is not shared with another HydraNet deployment, remove it:

```bash
kubectl delete ciliumclusterwidenetworkpolicy \
  hydranet-isolation --ignore-not-found
```

Remove the namespace and permissions when they are no longer required:

```bash
kubectl delete -f k8s/hydranet-webhook/00-namespace-rbac.yaml
```

Previously assigned Pod identity labels are not automatically removed during uninstallation.

## Roadmap

- [x] Cilium-based workload isolation
- [x] Persistent cluster-wide isolation policy
- [x] Automatic Pod identity assignment
- [x] Identity-preserving isolation
- [x] Shared Envoy traffic redirection
- [x] Single-node redirection benchmarks
- [ ] Complete detection-to-isolation integration
- [ ] Multi-node validation
- [ ] Concurrent isolation benchmarks
- [ ] Protocol-aware deception engine
- [ ] Automatic service discovery
- [ ] Dynamic service profile generation
- [ ] Additional protocol handlers
- [ ] Alternative network enforcement backends
- [ ] Production deployment hardening

## Contributing

Contributions are welcome.

Whether you are interested in Kubernetes networking, eBPF, runtime security, deception systems or performance engineering, there are several areas where you can contribute.

1. Fork the repository.
2. Create a feature branch.
3. Implement and test your changes.
4. Open a pull request describing your contribution.

For larger architectural changes, open an issue first to discuss the proposed approach.

## Security

HydraNet is intended for authorized defensive security research and workload protection.

Only deploy HydraNet in environments where you have permission to perform runtime monitoring, network enforcement and deception.

---

<p align="center">
  Built for Kubernetes. Designed for active defence.
</p>