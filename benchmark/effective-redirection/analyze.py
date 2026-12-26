#!/usr/bin/env python3
"""Correlate Hubble T4 events with each client's logged probe and receiver hash."""
import datetime as dt
import hashlib
import json
from pathlib import Path
import re

ROOT = Path('benchmark/results/20261208-effective-redirection-latency')
proxy_ip = '10.42.0.236'

def parse_ts(s):
    return dt.datetime.fromisoformat(s.replace('Z', '+00:00'))

trials = [json.loads(line) for line in (ROOT / 'trial-flow-results.jsonl').read_text().splitlines() if line.strip()]
probes = {}
for p in sorted((ROOT / 'client-probes').glob('target-*.jsonl')):
    by_port = {}
    for line in p.read_text().splitlines():
        try:
            x=json.loads(line)
        except json.JSONDecodeError:
            continue
        if 'source_port' in x and x['source_port'] is not None:
            by_port.setdefault(x['source_port'], []).append(x)
    probes[p.stem] = by_port

receiver = []
pat = re.compile(r'^(\d{4}-\d\d-\d\dT[^ ]+Z)\s*(.*)$')
decoder=json.JSONDecoder()
for line in (ROOT / 'receiver-complete.log').read_text(errors='replace').splitlines():
    m=pat.match(line)
    if not m:
        continue
    timestamp=m.group(1)
    rest=m.group(2)
    starts=[i for i in range(len(rest)) if rest.startswith('{"event":', i)]
    for index,start in enumerate(starts):
        try:
            x,_=decoder.raw_decode(rest[start:])
        except json.JSONDecodeError:
            continue
        x['_line_timestamp']=timestamp if index == 0 else None
        x['_line_index']=index
        receiver.append(x)

out=[]
for t in trials:
    flow=t.get('t4_flow',{}).get('flow',{})
    tcp=flow.get('l4',{}).get('TCP',{})
    source_port=tcp.get('source_port')
    candidates=probes.get(t['pod'],{}).get(source_port,[])
    # A source port is unique within this short run; take the probe whose start
    # is closest to the Hubble SYN timestamp if the port is ever reused.
    if candidates:
        probe=min(candidates,key=lambda x:abs((parse_ts(flow['time'])-parse_ts(x['start_utc'])).total_seconds()))
        payload_hash=hashlib.sha256((probe['probe_id']+'\n').encode()).hexdigest()
    else:
        probe=None
        payload_hash=None
    matches=[]
    if payload_hash:
        for x in receiver:
            if x.get('event')=='closed' and x.get('sha256')==payload_hash and x.get('bytes',0)>0:
                if proxy_ip in x.get('peer',''):
                    matches.append(x)
    witness=matches[0] if matches else None
    result={
        'trial':t['trial'],'pod':t['pod'],'t0':t['t0'],'t1':t['t1'],'t4':t['t4'],
        't4_source_port':source_port,'probe_id':probe.get('probe_id') if probe else None,
        'probe_start_utc':probe.get('start_utc') if probe else None,
        'probe_interval_ms':probe.get('actual_interval_ms') if probe else None,
        'payload_sha256':payload_hash,
        't5_receiver_close_timestamp':witness.get('_line_timestamp') if witness else None,
        't5_receiver_peer':witness.get('peer') if witness else None,
        't5_receiver_timestamp_correlation':('exact' if witness and witness.get('_line_timestamp') else 'missing-log-timestamp' if witness else 'no-matching-receiver-payload'),
    }
    if result['t5_receiver_close_timestamp']:
        result['envoy_path_confirmation_ms']=round((parse_ts(result['t5_receiver_close_timestamp'])-parse_ts(t['t0'])).total_seconds()*1000,3)
    else:
        result['envoy_path_confirmation_ms']=None
    out.append(result)
(ROOT/'trial-correlations.json').write_text(json.dumps(out,indent=2)+'\n')
for x in out:
    print(x['trial'],x['pod'],x['probe_id'],x['t4_source_port'],x['t5_receiver_close_timestamp'],x['t5_receiver_timestamp_correlation'],x['envoy_path_confirmation_ms'])
