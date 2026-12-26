#!/usr/bin/env python3
"""Local TCP test client for a Cilium Envoy loopback listener port-forward."""

import argparse
import concurrent.futures
import socket
import sys
import time


def roundtrip(host: str, port: int, payload: bytes, timeout: float = 30.0) -> float:
    started = time.monotonic()
    with socket.create_connection((host, port), timeout=timeout) as sock:
        sock.settimeout(timeout)
        sock.sendall(payload)
        sock.shutdown(socket.SHUT_WR)
        received = bytearray()
        while True:
            chunk = sock.recv(65536)
            if not chunk:
                break
            received.extend(chunk)
    if received != payload:
        raise AssertionError(f"payload mismatch: sent {len(payload)} bytes, received {len(received)}")
    return time.monotonic() - started


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=11304)
    parser.add_argument("--connections", type=int, default=16)
    args = parser.parse_args()

    simple = b"hydranet-ccec-tcp-test\x00\xff\x10"
    print(f"small binary payload: {len(simple)} bytes, {roundtrip(args.host, args.port, simple):.3f}s")

    large = bytes(range(256)) * 16384
    print(f"large binary payload: {len(large)} bytes, {roundtrip(args.host, args.port, large):.3f}s")

    payloads = [bytes([i]) + bytes(range(256)) * (1024 + i) for i in range(args.connections)]
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.connections) as pool:
        durations = list(pool.map(lambda payload: roundtrip(args.host, args.port, payload), payloads))
    print(
        f"concurrent connections: {len(durations)}, payload preservation passed; "
        f"max round-trip {max(durations):.3f}s"
    )
    print("half-close and downstream close propagation: passed")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        raise SystemExit(1)
