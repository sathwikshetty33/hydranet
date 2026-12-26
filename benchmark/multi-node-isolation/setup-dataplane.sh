#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$ROOT/../.." && pwd)"
export KUBECONFIG="$ROOT/cluster.kubeconfig"

kubectl apply -f "$ROOT/manifests/cilium-crds/"
kubectl wait --for=condition=Established --timeout=60s \
  crd/ciliumclusterwideenvoyconfigs.cilium.io crd/ciliumenvoyconfigs.cilium.io

kubectl apply -f "$ROOT/manifests/coredns-upstream.yaml"

kubectl apply -f "$REPO/tools/envoy-ppv2-experiment/shared-ccec/receiver.yaml"
kubectl patch deployment hydranet-tcp-echo -n hydranet-envoy-test \
  --type=strategic --patch-file "$ROOT/manifests/receiver-placement-patch.yaml"
kubectl -n hydranet-envoy-test delete pod -l app=hydranet-tcp-echo --grace-period=0 --force --wait=true || true
kubectl -n hydranet-envoy-test scale deployment/hydranet-tcp-echo --replicas=2
kubectl -n hydranet-envoy-test rollout status deployment/hydranet-tcp-echo --timeout=3m

kubectl apply -f "$REPO/tools/envoy-ppv2-experiment/shared-ccec/ccec.json"
kubectl wait --for=jsonpath='{.status.conditions[?(@.type=="Valid")].status}'=True \
  ccec/hydranet-envoy --timeout=2m

kubectl get nodes -o wide > "$ROOT/raw/nodes-after-dataplane.txt"
kubectl get pods -A -o wide > "$ROOT/raw/pods-after-dataplane.txt"
kubectl -n hydranet-envoy-test get service,endpointslice -o yaml > "$ROOT/raw/receiver-service-endpoints.yaml"
kubectl get ccec hydranet-envoy -o yaml > "$ROOT/raw/ccec-applied.yaml"
for agent in $(kubectl -n kube-system get pods -l k8s-app=cilium -o name); do
  name=${agent#pod/}
  kubectl -n kube-system exec "$name" -- cilium-dbg envoy admin listeners > "$ROOT/raw/envoy-listeners-${name}.txt"
  kubectl -n kube-system exec "$name" -- cilium status --verbose > "$ROOT/raw/cilium-status-${name}.txt"
done
