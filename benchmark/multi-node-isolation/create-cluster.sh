#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NAME=hydranet-mn
K3D_VERSION=v5.9.0
K3D_BIN="${K3D_BIN:-/tmp/hydranet-k3d-v5.9.0}"
KUBECONFIG_FILE="$ROOT/cluster.kubeconfig"
mkdir -p "$ROOT/raw"

if ! command -v sudo >/dev/null || ! sudo -n docker info >/dev/null 2>&1; then
  echo "Docker daemon is not available through noninteractive sudo" >&2
  exit 1
fi
if ! command -v helm >/dev/null || ! command -v kubectl >/dev/null; then
  echo "helm and kubectl are required" >&2
  exit 1
fi

available_kb=$(awk '/MemAvailable:/ {print $2}' /proc/meminfo)
free_kb=$(df -Pk "$ROOT" | awk 'NR==2 {print $4}')
if (( available_kb < 3145728 )); then
  echo "Refusing cluster creation: less than 3 GiB RAM is currently available" >&2
  exit 1
fi
if (( free_kb < 4194304 )); then
  echo "Refusing cluster creation: less than 4 GiB disk space is available" >&2
  exit 1
fi
if sudo -n "$K3D_BIN" cluster list 2>/dev/null | awk 'NR>1 {print $1}' | rg -qx "$NAME"; then
  echo "Cluster $NAME already exists; refusing to overwrite it" >&2
  exit 1
fi

date -u +%FT%TZ > "$ROOT/raw/preflight-time.txt"
uname -a > "$ROOT/raw/host-uname.txt"
nproc > "$ROOT/raw/host-cpu-count.txt"
free -h > "$ROOT/raw/host-memory-before.txt"
df -h "$ROOT" > "$ROOT/raw/host-disk-before.txt"
uptime > "$ROOT/raw/host-load-before.txt"
sudo -n docker info > "$ROOT/raw/docker-info-before.txt"
sudo -n docker image ls > "$ROOT/raw/docker-images-before.txt"
sudo -n docker system df > "$ROOT/raw/docker-disk-before.txt"

if [[ ! -x "$K3D_BIN" ]]; then
  curl -fsSL "https://github.com/k3d-io/k3d/releases/download/${K3D_VERSION}/k3d-linux-amd64" -o "$K3D_BIN"
  chmod 755 "$K3D_BIN"
fi
"$K3D_BIN" version | tee "$ROOT/raw/k3d-version.txt"
sha256sum "$K3D_BIN" > "$ROOT/raw/k3d-sha256.txt"

# Dedicated Docker network and cluster CIDRs avoid the existing K3s cluster.
sudo -n "$K3D_BIN" cluster create "$NAME" \
  --servers 1 --agents 1 \
  --image rancher/k3s:v1.37.2-k3s1 \
  --api-port 127.0.0.1:16443 \
  --servers-memory 2200m --agents-memory 1600m \
  --subnet 172.29.0.0/16 \
  --kubeconfig-update-default=false --kubeconfig-switch-context=false \
  --k3s-arg '--flannel-backend=none@server:*' \
  --k3s-arg '--disable=traefik@server:*' \
  --k3s-arg '--disable=servicelb@server:*' \
  --k3s-arg '--disable-network-policy@server:*' \
  --k3s-arg '--disable-kube-proxy@server:*' \
  --k3s-arg '--cluster-cidr=10.52.0.0/16@server:*' \
  --k3s-arg '--service-cidr=10.53.0.0/16@server:*' \
  --k3s-node-label 'hydranet.io/role=control-plane@server:0' \
  --k3s-node-label 'hydranet.io/role=worker@agent:0' \
  --timeout 5m --wait 2>&1 | tee "$ROOT/raw/k3d-create.log"

# Keep credentials and context isolated from ~/.kube/config.
sudo -n "$K3D_BIN" kubeconfig get "$NAME" > "$KUBECONFIG_FILE"
chmod 600 "$KUBECONFIG_FILE"
export KUBECONFIG="$KUBECONFIG_FILE"

CRD_DIR="$ROOT/manifests/cilium-crds"
mkdir -p "$CRD_DIR"
for crd in ciliumclusterwideenvoyconfigs ciliumenvoyconfigs; do
  url="https://raw.githubusercontent.com/cilium/cilium/v1.20.5/pkg/k8s/apis/cilium.io/client/crds/v2/${crd}.yaml"
  curl -fsSL "$url" -o "$CRD_DIR/${crd}.yaml"
done
kubectl apply -f "$CRD_DIR/"
kubectl wait --for=condition=Established --timeout=60s \
  crd/ciliumclusterwideenvoyconfigs.cilium.io crd/ciliumenvoyconfigs.cilium.io

SERVER_IP=$(sudo -n docker inspect "k3d-${NAME}-server-0" --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}')
if [[ -z "$SERVER_IP" ]]; then
  echo "Could not determine the test API server node address" >&2
  exit 1
fi
helm upgrade --install cilium oci://quay.io/cilium/charts/cilium \
  --version 1.20.5 --namespace kube-system \
  --values "$ROOT/cilium-values.yaml" \
  --set "k8sServiceHost=$SERVER_IP" --set k8sServicePort=6443 \
  --wait --timeout 10m 2>&1 | tee "$ROOT/raw/cilium-install.log"

kubectl wait --for=condition=Ready nodes --all --timeout=5m
kubectl -n kube-system rollout status daemonset/cilium --timeout=5m
kubectl -n kube-system rollout status daemonset/cilium-envoy --timeout=5m
kubectl -n kube-system rollout status deployment/cilium-operator --timeout=5m
kubectl apply -f "$ROOT/manifests/coredns-upstream.yaml"
kubectl -n kube-system rollout restart deployment/coredns deployment/metrics-server deployment/local-path-provisioner deployment/hubble-relay
kubectl -n kube-system rollout status deployment/coredns --timeout=3m
kubectl -n kube-system rollout status deployment/metrics-server --timeout=3m
kubectl -n kube-system rollout status deployment/local-path-provisioner --timeout=3m
kubectl -n kube-system rollout status deployment/hubble-relay --timeout=3m
kubectl get nodes -o wide > "$ROOT/raw/nodes-after-create.txt"
kubectl get pods -A -o wide > "$ROOT/raw/pods-after-create.txt"
kubectl -n kube-system exec ds/cilium -- cilium status > "$ROOT/raw/cilium-status-after-create.txt"
kubectl -n kube-system exec ds/cilium -- cilium-dbg status --all-health > "$ROOT/raw/cilium-agent-health-after-create.txt"
free -h > "$ROOT/raw/host-memory-after-create.txt"
df -h "$ROOT" > "$ROOT/raw/host-disk-after-create.txt"
uptime > "$ROOT/raw/host-load-after-create.txt"
echo "Created $NAME; kubeconfig: $KUBECONFIG_FILE; default kubeconfig context was not modified."
