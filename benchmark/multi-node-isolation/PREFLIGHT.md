# Multi-node isolation benchmark: infrastructure preflight

Date: 2026-12-08 UTC

## Decision

The VM can host a small, separate two-node logical cluster with explicit resource monitoring. It cannot host independent physical nodes, and a third node is not justified by the current two-core budget. This environment is therefore planned as one k3d control-plane container and one worker container on the existing VM. The original K3s cluster and default kubeconfig context remain untouched. A container-based result represents cross-node Kubernetes/Cilium behavior over the VM's Docker bridge and tunnel; it does not represent independent-machine network latency or failure domains.

The available budget is narrow: 2 vCPUs, 7.7 GiB RAM (about 4.8 GiB available at inspection), and 5.8 GiB free on the 29 GiB root filesystem. The existing cluster remains running and includes K3s, Cilium, Envoy, Tetragon, cert-manager, HydraNet, and the echo receiver. Docker has 3.8 GiB of images and 1.17 GiB in two stopped containers; these existing objects will not be deleted. Docker daemon access is available to this user only through `sudo -n docker`. The Docker CLI is installed, while `k3d`, `kind`, and `cilium` CLIs are absent; Helm and kubectl are installed. No cloud resources or VM resizing are planned.

Because K3s and Cilium consume CPU and memory already, the test cluster and benchmark must be monitored. Stop and remove only the new test cluster if host memory or disk becomes unsafe; preserve the original single-node cluster and all pre-existing Docker containers/images.

## Existing cluster snapshot

- Kubernetes: v1.37.2+k3s1; Cilium: 1.20.5.
- One Ready node: `hydranet-vm`.
- Kube-proxy replacement: enabled; routing status: native; CNI device mode: veth; Hubble enabled; Envoy external to Cilium agent.
- Cilium status reports 1/1 reachable node, 60/60 healthy controllers, and zero active redirects at preflight.
- `kubectl top` is unavailable (metrics API unavailable). Host process RSS and `free`/`df` snapshots are recorded by the provisioning preflight script when run.
- The existing default kubectl context is `default`; the new cluster uses a separate kubeconfig file under this directory and must not switch the context.

## Version selection

The test cluster uses the exact previous benchmark version, K3s v1.37.2+k3s1 and Cilium 1.20.5, to reduce version-related differences. K3s v1.37.2+k3s1 remains available in the official release notes: https://docs.k3s.io/release-notes/v1.37.X. k3d v5.9.0 is pinned for the Docker-based cluster manager. The new topology is still not directly comparable to a physically distributed cluster.

## Network plan

The test cluster has separate Pod and Service CIDRs (`10.52.0.0/16` and `10.53.0.0/16`) to avoid the existing cluster's `10.42.0.0/16` Pod range. Cilium is configured as the sole Pod CNI with VXLAN tunneling and kube-proxy replacement. K3s Flannel, Traefik, ServiceLB, and kube-proxy are disabled in the test cluster only. These settings do not apply to or alter the original cluster.

## Commands

`create-cluster.sh` creates the cluster with kubeconfig switching disabled, installs Cilium, and waits for both nodes and agents. `delete-cluster.sh` removes only the named k3d cluster. Inspect the generated `cluster-create.log`, cluster config, Helm values, node snapshots, and agent status after provisioning.

No workloads or policies are created in the original cluster as part of this experiment.
