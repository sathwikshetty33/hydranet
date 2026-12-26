#!/usr/bin/env python3
"""Shows what isolated Pods tried, from the session records of all agents.

    python3 tools/deception_report.py                    # the running agents
    python3 tools/deception_report.py --html report.html
    kubectl logs ... | python3 tools/deception_report.py -  # saved logs

The kubelet keeps only the last log files of a Pod. Save the logs elsewhere to keep more.
"""

import argparse
import collections
import html
import json
import subprocess
import sys

MARK = "deception: {"


def read_logs(source, context):
    if source == "-":
        return sys.stdin
    if source:
        return open(source, encoding="utf-8", errors="replace")
    command = ["kubectl", "-n", "hydranet-system", "logs", "-l", "app.kubernetes.io/name=hydranet-agent",
               "-c", "hydranet", "--tail=-1", "--max-log-requests=100"]
    if context:
        command += ["--context", context]
    return subprocess.run(command, check=True, stdout=subprocess.PIPE, text=True, errors="replace").stdout.splitlines()


def records(lines):
    for line in lines:
        if MARK in line:
            try:
                yield json.loads(line[line.index(MARK) + len(MARK) - 1:])
            except ValueError:
                pass  # a line that was cut off


def by_pod(all_records):
    pods = collections.defaultdict(list)
    for r in sorted(all_records, key=lambda r: r["time"]):
        pods[r.get("pod") or r["source"].rsplit(":", 1)[0]].append(r)
    return pods


def visits(sessions):
    """Connections as [time, times, service, requests]; equal neighbours are counted."""
    out = []
    for r in sessions:
        target = r.get("profile") or r.get("destination") or "-"
        requests = [(clean(e["request"]), clean(e["outcome"])) for e in r.get("exchanges") or []]
        missing = r["requests"] - len(requests)
        if missing > 0:
            requests.append((f"({missing} more requests)", ""))
        if not requests or r["outcome"] != "completed":
            requests.append(("(connection)", r["outcome"]))
        if out and out[-1][2:] == [clean(target), requests]:
            out[-1][1] += 1
        else:
            out.append([r["time"][:19].replace("T", " "), 1, clean(target), requests])
    return out


def clean(text):
    return "".join(c if c.isprintable() else "?" for c in str(text))


def summary(sessions):
    return f"{len(sessions)} connections, {sum(r['requests'] for r in sessions)} requests"


def as_text(pods):
    for pod, sessions in pods.items():
        print(f"\n{clean(pod)}: {summary(sessions)}")
        for time, count, target, requests in visits(sessions):
            print(f"  {time}  {target}" + (f"  ({count} times)" if count > 1 else ""))
            for request, outcome in requests:
                print(f"      {request}" + (f" -> {outcome}" if outcome else ""))


def as_html(pods):
    out = ["<!doctype html><html lang='en'><meta charset='utf-8'><title>Deception report</title><style>"
           "body{font:15px system-ui;margin:2rem auto;max-width:70rem;padding:0 1rem;color-scheme:light dark}"
           "table{border-collapse:collapse;width:100%;margin-bottom:2rem}td,th{text-align:left;padding:.4rem .6rem;"
           "border-bottom:1px solid #8884;vertical-align:top}code{word-break:break-word}</style><h1>Deception report</h1>"]
    for pod, sessions in pods.items():
        out.append(f"<h2>{html.escape(clean(pod))}</h2><p>{summary(sessions)}</p>"
                   "<table><tr><th>First seen<th>Times<th>Imitated service<th>Requests and answers</tr>")
        for time, count, target, requests in visits(sessions):
            lines = "<br>".join(f"<code>{html.escape(q)}</code>" + (f" &rarr; {html.escape(o)}" if o else "") for q, o in requests)
            out.append(f"<tr><td>{time}<td>{count}<td>{html.escape(target)}<td>{lines}</tr>")
        out.append("</table>")
    return "\n".join(out) + "</html>\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("source", nargs="?", help="a log file, or - for standard input")
    parser.add_argument("--context", help="kubectl context")
    parser.add_argument("--html", metavar="FILE", help="write a web page instead of text")
    args = parser.parse_args()
    pods = by_pod(records(read_logs(args.source, args.context)))
    if args.html:
        with open(args.html, "w", encoding="utf-8") as f:
            f.write(as_html(pods))
    elif pods:
        as_text(pods)
    else:
        print("No isolated Pod has connected to an imitated service.")


if __name__ == "__main__":
    main()
