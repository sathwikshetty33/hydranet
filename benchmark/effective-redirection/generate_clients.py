#!/usr/bin/env python3
"""Generate a reproducible namespace, probe ConfigMap, 20 targets and control."""
import argparse
import json
import uuid
from pathlib import Path

parser = argparse.ArgumentParser()
parser.add_argument("--namespace", default="hydranet-effective-redirect")
parser.add_argument("--targets", type=int, default=20)
parser.add_argument("--interval-ms", type=int, default=250)
parser.add_argument("--probe", default="benchmark/effective-redirection/probe.py")
parser.add_argument("--output", default="benchmark/results/20261208-effective-redirection-latency/client-manifest.json")
args = parser.parse_args()
probe = Path(args.probe).read_text()

items = [{
    "apiVersion": "v1", "kind": "Namespace",
    "metadata": {"name": args.namespace, "labels": {"hydranet.io/benchmark": "effective-redirect-20261208"}},
}]
items.append({
    "apiVersion": "v1", "kind": "ConfigMap",
    "metadata": {"name": "tcp-probe", "namespace": args.namespace},
    "data": {"probe.py": probe},
})
for i in range(1, args.targets + 2):
    is_control = i == args.targets + 1
    name = "control" if is_control else f"target-{i:02d}"
    uid = str(uuid.uuid4())
    items.append({
        "apiVersion": "v1", "kind": "Pod",
        "metadata": {
            "name": name, "namespace": args.namespace,
            "labels": {
                "app": "hydranet-effective-redirect-probe",
                "hydranet.io/pod-id": uid,
                "hydranet.io/benchmark-role": "control" if is_control else "target",
            },
            "annotations": {"hydranet.io/benchmark-trial": "control" if is_control else str(i)},
        },
        "spec": {
            "automountServiceAccountToken": False,
            "containers": [{
                "name": "probe", "image": "python:3.13-alpine", "imagePullPolicy": "IfNotPresent",
                "command": ["python", "-u", "/probe.py"],
                "env": [
                    {"name": "POD_NAME", "value": name},
                    {"name": "TARGET_HOST", "value": "hydranet-test-receiver.hydranet-envoy-test.svc"},
                    {"name": "TARGET_PORT", "value": "8080"},
                    {"name": "INTERVAL_MS", "value": str(args.interval_ms)},
                    {"name": "TIMEOUT_SECONDS", "value": "1.0"},
                ],
                "resources": {"requests": {"cpu": "5m", "memory": "24Mi"}, "limits": {"cpu": "100m", "memory": "48Mi"}},
                "volumeMounts": [{"name": "probe", "mountPath": "/probe.py", "subPath": "probe.py", "readOnly": True}],
            }],
            "volumes": [{"name": "probe", "configMap": {"name": "tcp-probe"}}],
        },
    })

out = Path(args.output)
out.parent.mkdir(parents=True, exist_ok=True)
out.write_text(json.dumps({"apiVersion": "v1", "kind": "List", "items": items}, indent=2) + "\n")
print(out)
