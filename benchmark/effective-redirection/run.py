#!/usr/bin/env python3
"""Drive 20 production Isolate calls while capturing Hubble/Envoy witnesses."""
import argparse
import asyncio
import datetime as dt
import json
import os
from pathlib import Path
import re
import sys
import time


def now():
    return dt.datetime.now(dt.timezone.utc)


def parse_time(value):
    return dt.datetime.fromisoformat(value.replace("Z", "+00:00"))


async def reader(proc, name, path, queue=None):
    with open(path, "w", buffering=1) as out:
        while True:
            line = await proc.stdout.readline()
            if not line:
                break
            decoded = line.decode(errors="replace").rstrip("\n")
            out.write(decoded + "\n")
            if queue is None:
                continue
            event = None
            try:
                if name == "go":
                    event = json.loads(decoded)
                elif name == "hubble":
                    event = json.loads(decoded)
                    event = ("hubble", event)
            except (ValueError, json.JSONDecodeError):
                pass
            if event is not None:
                await queue.put(event)
    if proc.stderr:
        err = await proc.stderr.read()
        if err:
            Path(str(path) + ".stderr").write_bytes(err)


async def stop_probe(namespace, pod, path):
    proc = await asyncio.create_subprocess_exec(
        "kubectl", "-n", namespace, "exec", pod, "--", "python", "-c",
        "open('/tmp/stop','w').close()",
        stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
    )
    stdout, stderr = await proc.communicate()
    with open(path, "a") as f:
        f.write(json.dumps({"pod": pod, "returncode": proc.returncode,
                            "stdout": stdout.decode(errors="replace"),
                            "stderr": stderr.decode(errors="replace"),
                            "time": now().isoformat()}) + "\n")
    return proc.returncode == 0


async def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--namespace", default="hydranet-effective-redirect")
    ap.add_argument("--targets", type=int, default=20)
    ap.add_argument("--envoy-ip", required=True)
    ap.add_argument("--probe-timeout", type=float, default=10.0)
    ap.add_argument("--min-spacing", type=float, default=2.5)
    ap.add_argument("--binary", default="benchmark/results/20261208-effective-redirection-latency/hydranet-isolate")
    ap.add_argument("--results", default="benchmark/results/20261208-effective-redirection-latency")
    args = ap.parse_args()
    outdir = Path(args.results)
    targets = [f"target-{i:02d}" for i in range(1, args.targets + 1)]
    pods_file = outdir / "targets.txt"
    pods_file.write_text("".join(f"{args.namespace}/{pod}\n" for pod in targets))

    started = now().isoformat(timespec="microseconds")
    queue = asyncio.Queue()
    hubble = await asyncio.create_subprocess_exec(
        "kubectl", "-n", "kube-system", "exec", "cilium-k7nzv", "-c", "cilium-agent", "--",
        "hubble", "observe", "--follow", "--from-namespace", args.namespace,
        "--type", "trace:to-proxy", "--verdict", "FORWARDED", "--output", "jsonpb",
        stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
    )
    receiver = await asyncio.create_subprocess_exec(
        "kubectl", "-n", "hydranet-envoy-test", "logs", "-f", "deploy/hydranet-tcp-echo",
        "--timestamps", "--since-time", started,
        stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
    )
    agent = await asyncio.create_subprocess_exec(
        "kubectl", "-n", "kube-system", "logs", "-f", "cilium-k7nzv", "-c", "cilium-agent",
        "--timestamps", "--since-time", started,
        stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
    )
    tasks = [
        asyncio.create_task(reader(hubble, "hubble", outdir / "hubble.jsonl", queue)),
        asyncio.create_task(reader(receiver, "receiver", outdir / "receiver.log", queue)),
        asyncio.create_task(reader(agent, "agent", outdir / "cilium-agent.log")),
    ]
    await asyncio.sleep(1.0)

    env = os.environ.copy()
    env["NODENAME"] = "hydranet-vm"
    runner = await asyncio.create_subprocess_exec(
        args.binary, "-pods-file", str(pods_file), "-spacing", f"{args.min_spacing}s", "-interactive",
        cwd=Path.cwd(), env=env, stdin=asyncio.subprocess.PIPE,
        stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
    )
    go_task = asyncio.create_task(reader(runner, "go", outdir / "isolate-events.jsonl", queue))
    trial_results = []
    next_go_event = None

    async def get_go_event():
        nonlocal next_go_event
        if next_go_event is not None:
            item, next_go_event = next_go_event, None
            return item
        while True:
            item = await queue.get()
            if isinstance(item, dict) and item.get("event") in {"STARTED", "T0", "T1", "ISOLATION_CALLS_COMPLETE", "ISOLATE_ERROR"}:
                return item
            # Data-plane events emitted before the next T0 are retained in the raw file.

    try:
        while True:
            go_event = await get_go_event()
            if go_event.get("event") == "STARTED":
                break
            if go_event.get("event") == "ISOLATE_ERROR":
                raise RuntimeError(go_event.get("error", "Isolate error"))
        for index, pod in enumerate(targets, start=1):
            t0_event = await get_go_event()
            if t0_event.get("event") != "T0" or t0_event.get("pod") != f"{args.namespace}/{pod}":
                raise RuntimeError(f"unexpected Go event before trial {index}: {t0_event}")
            t1_event = await get_go_event()
            if t1_event.get("trial") != index or t1_event.get("event") not in {"T1", "ISOLATE_ERROR"}:
                raise RuntimeError(f"unexpected Go event after trial {index}: {t1_event}")
            t0 = parse_time(t0_event["timestamp"])
            t1 = parse_time(t1_event["timestamp"]) if t1_event["event"] == "T1" else None
            result = {"trial": index, "pod": pod, "t0": t0_event["timestamp"],
                      "t1": t1_event["timestamp"] if t1 else None,
                      "isolate_error": t1_event.get("error"),
                      "t4": None, "t5": None, "t4_flow": None, "t5_receiver": None,
                      "probe_timeout_seconds": args.probe_timeout, "probe_interval_ms": 50,
                      "failure_reason": None}
            if t1 is None:
                result["failure_reason"] = "production Isolate() returned an error"
                await stop_probe(args.namespace, pod, str(outdir / "probe-stops.jsonl"))
                trial_results.append(result)
                with open(outdir / "trial-flow-results.jsonl", "a") as f:
                    f.write(json.dumps(result) + "\n")
                min_next = parse_time(t1_event["timestamp"]) + dt.timedelta(seconds=args.min_spacing)
                delay = (min_next - now()).total_seconds()
                if delay > 0:
                    await asyncio.sleep(delay)
                if index < args.targets:
                    runner.stdin.write(b"next\n")
                    await runner.stdin.drain()
                continue
            t4_deadline = t1 + dt.timedelta(seconds=args.probe_timeout)
            stopped = False
            while now() < t4_deadline and result["t4"] is None:
                remaining = max(0.01, min(0.25, (t4_deadline - now()).total_seconds()))
                try:
                    event = await asyncio.wait_for(queue.get(), timeout=remaining)
                except asyncio.TimeoutError:
                    continue
                if isinstance(event, dict):
                    # Discard unrelated Go lifecycle records; all Hubble records are tuples.
                    continue
                kind, record = event
                if kind == "hubble":
                    f = record.get("flow", {})
                    src = f.get("source", {})
                    tcp = f.get("l4", {}).get("TCP", {})
                    if (src.get("namespace") == args.namespace and src.get("pod_name") == pod
                            and f.get("verdict") == "FORWARDED"
                            and f.get("trace_observation_point") == "TO_PROXY"
                            and tcp.get("flags", {}).get("SYN") is True
                            and f.get("time") and parse_time(f["time"]) >= t0
                            and result["t4"] is None):
                        result["t4"] = f["time"]
                        result["t4_flow"] = record
                        if not stopped:
                            stopped = await stop_probe(args.namespace, pod, str(outdir / "probe-stops.jsonl"))
            if result["t4"] is None:
                result["failure_reason"] = "timeout: no matching Hubble TO_PROXY/FORWARDED SYN within configured window"
                if not stopped:
                    stopped = await stop_probe(args.namespace, pod, str(outdir / "probe-stops.jsonl"))
            result["isolate_api_ms"] = round((t1 - t0).total_seconds() * 1000, 3) if t1 else None
            result["redirection_ms"] = round((parse_time(result["t4"]) - t0).total_seconds() * 1000, 3) if result["t4"] else None
            result["envoy_arrival_ms"] = None  # Filled by hash-correlated receiver evidence after the run.
            trial_results.append(result)
            with open(outdir / "trial-flow-results.jsonl", "a") as f:
                f.write(json.dumps(result) + "\n")
            min_next = t1 + dt.timedelta(seconds=args.min_spacing)
            delay = (min_next - now()).total_seconds()
            if delay > 0:
                await asyncio.sleep(delay)
            if index < args.targets:
                runner.stdin.write(b"next\n")
                await runner.stdin.drain()

        await runner.wait()
        await go_task
    finally:
        for pod in targets + ["control"]:
            await stop_probe(args.namespace, pod, str(outdir / "probe-stops.jsonl"))
        client_dir = outdir / "client-probes"
        client_dir.mkdir(exist_ok=True)
        for pod in targets + ["control"]:
            proc = await asyncio.create_subprocess_exec(
                "kubectl", "-n", args.namespace, "logs", pod,
                stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
            )
            stdout, stderr = await proc.communicate()
            (client_dir / f"{pod}.jsonl").write_bytes(stdout)
            if stderr:
                (client_dir / f"{pod}.stderr").write_bytes(stderr)
        for proc in (hubble, receiver, agent):
            if proc.returncode is None:
                proc.terminate()
        await asyncio.gather(*(p.wait() for p in (hubble, receiver, agent)), return_exceptions=True)
        await asyncio.gather(*tasks, return_exceptions=True)
        if runner.returncode is None:
            runner.terminate()
            await runner.wait()

    (outdir / "trial-flow-results.json").write_text(json.dumps(trial_results, indent=2) + "\n")
    print(json.dumps({"trials": len(trial_results), "successful_t4": sum(x["t4"] is not None for x in trial_results),
                      "successful_t5": sum(x["t5"] is not None for x in trial_results),
                      "agent_log_start": started, "results": str(outdir / "trial-flow-results.json")}, indent=2))
    return 0 if len(trial_results) == args.targets else 1


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
