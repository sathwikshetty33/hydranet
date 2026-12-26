import datetime
import json
import os
import socket
import time
import uuid

POD = os.environ["POD_NAME"]
DEST = os.environ["TARGET_HOST"]
PORT = int(os.environ.get("TARGET_PORT", "8080"))
INTERVAL = int(os.environ.get("INTERVAL_MS", "50")) / 1000.0
TIMEOUT = float(os.environ.get("TIMEOUT_SECONDS", "0.3"))
seq = 0
previous = None

def utc_now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="microseconds")

paused_reported = False
while True:
    if os.path.exists("/tmp/stop"):
        if not paused_reported:
            print(json.dumps({"pod": POD, "event": "paused", "time_utc": utc_now()}), flush=True)
            paused_reported = True
        time.sleep(1)
        continue
    cycle = time.monotonic()
    started = utc_now()
    interval_ms = None if previous is None else round((cycle - previous) * 1000, 3)
    previous = cycle
    seq += 1
    probe_id = f"{POD}-{seq}-{uuid.uuid4()}"
    source_port = None
    result = "error"
    error = None
    connect_ms = None
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.settimeout(TIMEOUT)
            begin = time.monotonic()
            sock.connect((DEST, PORT))
            connect_ms = round((time.monotonic() - begin) * 1000, 3)
            source_port = sock.getsockname()[1]
            payload = (probe_id + "\n").encode()
            sock.sendall(payload)
            response = sock.recv(512)
            result = "echo" if response == payload else "response_mismatch"
    except Exception as exc:
        error = repr(exc)
    print(json.dumps({
        "pod": POD,
        "probe_id": probe_id,
        "seq": seq,
        "start_utc": started,
        "source_port": source_port,
        "destination": DEST,
        "destination_port": PORT,
        "configured_interval_ms": INTERVAL * 1000,
        "actual_interval_ms": interval_ms,
        "connect_ms": connect_ms,
        "result": result,
        "error": error,
    }), flush=True)
    remaining = INTERVAL - (time.monotonic() - cycle)
    if remaining > 0:
        time.sleep(remaining)
