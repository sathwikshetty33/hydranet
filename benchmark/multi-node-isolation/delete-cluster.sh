#!/usr/bin/env bash
set -euo pipefail

NAME=hydranet-mn
K3D_BIN="${K3D_BIN:-/tmp/hydranet-k3d-v5.9.0}"
if [[ ! -x "$K3D_BIN" ]]; then
  echo "k3d v5.9.0 not found at $K3D_BIN; run create-cluster.sh first" >&2
  exit 1
fi
sudo -n "$K3D_BIN" cluster delete "$NAME"
