#!/usr/bin/env python3
"""Normalize benchmark evidence without inferring missing dataplane timestamps."""
import csv, datetime as dt, json, pathlib, re, statistics, collections

ROOT=pathlib.Path(__file__).resolve().parent
RAW=ROOT/'raw'
UTC=dt.timezone.utc

def stamp(value):
    if not value: return None
    try: return dt.datetime.fromisoformat(str(value).replace('Z','+00:00')).astimezone(UTC)
    except (TypeError, ValueError): return None

def rel_ms(start,end):
    a,b=stamp(start),stamp(end)
    return round((b-a).total_seconds()*1000,3) if a and b else None

def percentile(values,p):
    if not values: return None
    vals=sorted(values)
    if len(vals)==1: return vals[0]
    h=(len(vals)-1)*p; lo=int(h); hi=min(lo+1,len(vals)-1); frac=h-lo
    return vals[lo]+(vals[hi]-vals[lo])*frac

def stats(values):
    v=sorted(float(x) for x in values if x is not None)
    if not v: return {'n':0,'min_ms':None,'median_ms':None,'p90_ms':None,'p95_ms':None,'max_ms':None,'mean_ms':None}
    return {'n':len(v),'min_ms':round(v[0],3),'median_ms':round(statistics.median(v),3),
            'p90_ms':round(percentile(v,.90),3),'p95_ms':round(percentile(v,.95),3),
            'max_ms':round(v[-1],3),'mean_ms':round(statistics.fmean(v),3),
            'stdev_ms':round(statistics.stdev(v),3) if len(v)>1 else 0.0}

rows=json.loads((ROOT/'trial-measurements.json').read_text())
rows.sort(key=lambda r:(r.get('scenario',''),int(r.get('trial_no') or 0),r.get('name','')))

# Validate every recorded target UUID against the final policy snapshot, which was
# captured before cleanup. This also detects duplicate selector values.
policy_text=(ROOT/'manifests/final-ccnp.yaml').read_text(errors='replace')
selector_ids=re.findall(r'(?m)^\s+- ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\s*$',policy_text)
selector_counts=collections.Counter(selector_ids)
for r in rows:
    uid=r.get('uuid')
    if uid:
        r['selector_included']=uid in selector_counts
        r['selector_duplicate_count']=selector_counts.get(uid,0)-1

# Use per-node source endpoint monitor streams. The monitor writer timestamps receipt
# on the benchmark host; Cilium's JSON event omits a usable kernel timestamp.
monitor_names=[
 'monitor-server-before-resume.jsonl','monitor-worker-before-resume.jsonl',
 'monitor-server-sequential.jsonl','monitor-worker-sequential.jsonl',
 'monitor-server-after-two-target.jsonl','monitor-worker-after-two-target.jsonl',
 'monitor-server-final-before-e1-replay.jsonl','monitor-worker-final-before-e1-replay.jsonl',
 'monitor-server-e1-replay.jsonl','monitor-worker-e1-replay.jsonl',
 'monitor-server-established-replay.jsonl','monitor-worker-established-replay.jsonl',
]
events_by_node={'server':[],'worker':[]}
seen=set()
for fname in monitor_names:
    f=RAW/fname
    if not f.exists(): continue
    node='worker' if 'worker' in fname else 'server'
    for line in f.open(errors='replace'):
        try: e=json.loads(line)
        except json.JSONDecodeError: continue
        if e.get('observationPoint','').lower()!='to-proxy': continue
        ipv4=e.get('summary',{}).get('ipv4','')
        sm=re.search(r'\bSrcIP=([0-9.]+)',ipv4)
        pm=re.search(r'\bSrcPort=(\d+)',e.get('summary',{}).get('tcp',''))
        t=stamp(e.get('_host_received'))
        if not (sm and pm and t): continue
        item={'time':t,'src_ip':sm.group(1),'src_port':pm.group(1),'node':node,
              'proxy_port':str(e.get('dstID','')),'monitor_file':fname}
        key=(item['time'],item['src_ip'],item['src_port'],node,item['proxy_port'])
        if key in seen: continue
        seen.add(key); events_by_node[node].append(item)
for v in events_by_node.values(): v.sort(key=lambda e:e['time'])

# The IP lifetime bound prevents attributing an event from a later Pod after CNI
# reuses the address. start is creation/start metadata from the original Pod record.
starts_by_ip={}
for r in rows:
    t=stamp(r.get('start'))
    if t and r.get('ip'): starts_by_ip.setdefault(r['ip'],[]).append(t)
for v in starts_by_ip.values(): v.sort()

receiver_events=[]
for fname in ('receiver-server.jsonl','receiver-worker.jsonl'):
    f=RAW/fname
    if not f.exists(): continue
    for line in f.open(errors='replace'):
        try: e=json.loads(line)
        except json.JSONDecodeError: continue
        t=stamp(e.get('ts'))
        if e.get('event')=='accept' and t and e.get('id'):
            receiver_events.append({**e,'time':t,'file':fname})
receiver_events.sort(key=lambda e:e['time'])

for r in rows:
    t0=stamp(r.get('t0'))
    r['api_ack_ms_normalized']=rel_ms(r.get('t0'),r.get('t1'))
    r['source_response_ms_normalized']=rel_ms(r.get('t0'),r.get('t7'))
    r['policy_import_ms_normalized']=None
    imports=[]
    by_node=r.get('agent_import_events_by_node') or {}
    for node,values in by_node.items():
        for x in (values or []):
            xt=stamp(x)
            if t0 and xt and xt>=t0: imports.append((xt,node))
    if imports:
        xt,node=min(imports)
        r['policy_import_ms_normalized']=round((xt-t0).total_seconds()*1000,3)
        r['policy_import_node']=node
    else:
        # Use captured Cilium agent import logs for phases without per-row agent data.
        for node in ('server','worker'):
            f=RAW/f'cilium-policy-imports-{node}.log'
            if not f.exists(): continue
            for line in f.open(errors='replace'):
                m=re.search(r'\btime=([^ ]+)',line)
                if not m or 'hydranet-isolation' not in line: continue
                xt=stamp(m.group(1))
                if t0 and xt and xt>=t0 and xt<=t0+dt.timedelta(seconds=120): imports.append((xt,node))
        if imports:
            xt,node=min(imports)
            r['policy_import_ms_normalized']=round((xt-t0).total_seconds()*1000,3)
            r['policy_import_node']=node

    # Prefer a probe source port tied to a redirected response; for the persistent
    # socket scenario, use the first successful fresh attempt after T0.
    port=r.get('first_redirect_source_port')
    if not port:
        samples=[]
        for e in (r.get('probe_events') or []):
            et=stamp(e.get('ts'))
            if t0 and et and et>=t0 and e.get('sport') and str(e.get('response','')).startswith('HYDRANET:'):
                samples.append((et,str(e['sport'])))
        for line in (r.get('persistent_after') or '').splitlines():
            try: e=json.loads(line)
            except json.JSONDecodeError: continue
            et=stamp(e.get('ts'))
            if t0 and et and et>=t0 and e.get('sport') and str(e.get('response','')).startswith('HYDRANET:'):
                samples.append((et,str(e['sport'])))
        if samples: port=min(samples)[1]

    node=r.get('node_key') or ('worker' if 'agent' in str(r.get('node','')) else 'server')
    bound=t0+dt.timedelta(seconds=120) if t0 else None
    later=[x for x in starts_by_ip.get(r.get('ip'),[]) if stamp(r.get('start')) and x>stamp(r.get('start'))]
    if later: bound=min(bound,min(later)) if bound else min(later)
    candidates=[]
    for e in events_by_node.get(node,[]):
        if e['src_ip']!=r.get('ip') or not t0 or e['time']<t0: continue
        if bound and e['time']>=bound: continue
        if port and e['src_port']!=str(port): continue
        candidates.append(e)
    # If the exact-response port is absent from monitor records, retain a separately
    # identified source-IP/lifetime-bounded observation rather than infer T4.
    basis='exact_source_ip_and_port' if port and candidates else None
    if not candidates and port:
        candidates=[e for e in events_by_node.get(node,[]) if e['src_ip']==r.get('ip') and t0 and e['time']>=t0 and (not bound or e['time']<bound)]
        basis='exact_source_ip_with_lifetime_bound' if candidates else None
    elif not port and candidates:
        basis='exact_source_ip_with_lifetime_bound'
    t4=min(candidates,key=lambda e:e['time']) if candidates else None
    r['first_redirection_ms_normalized']=round((t4['time']-t0).total_seconds()*1000,3) if t4 and t0 else None
    r['first_redirection_observed_at']=t4['time'].isoformat().replace('+00:00','Z') if t4 else None
    r['first_redirection_source_port_observed']=t4['src_port'] if t4 else None
    r['first_redirection_basis']=basis or 'not_observed'
    r['t3_bpf_reload_ms']=None
    r['t5_envoy_arrival_ms']=None

    # Receiver accept is a later application-side witness, not an Envoy accept
    # timestamp. Prefer exact payload ID; otherwise use a trial-ID prefix within
    # the bounded lifetime window (the original logs use trial-ID:random-UUID).
    trial=r.get('trial') or ''
    exact_id=r.get('first_redirect_id')
    rec=[]
    for e in receiver_events:
        if not t0 or e['time']<t0 or (bound and e['time']>=bound): continue
        if exact_id and e.get('id')==exact_id: rec.append(e)
        elif not exact_id and trial and str(e.get('id','')).startswith(trial+':'): rec.append(e)
    if rec:
        r['receiver_accept_at']=min(rec,key=lambda e:e['time'])['time'].isoformat().replace('+00:00','Z')
        r['receiver_accept_ms']=round((min(rec,key=lambda e:e['time'])['time']-t0).total_seconds()*1000,3)
        r['receiver_accept_count_trial_window']=len(rec)
        r['receiver_node_first']=min(rec,key=lambda e:e['time']).get('node')
    else:
        r['receiver_accept_at']=None; r['receiver_accept_ms']=None
        r['receiver_accept_count_trial_window']=0; r['receiver_node_first']=None
    r['observed_redirect']=bool(t4)
    r['observed_receiver_delivery']=bool(rec)
    r['api_ack_ms']=r['api_ack_ms_normalized']
    r['policy_import_ms']=r['policy_import_ms_normalized']
    r['bpf_reload_ms']=None
    r['first_redirection_ms']=r['first_redirection_ms_normalized']
    r['envoy_arrival_ms']=None
    r['source_response_ms']=r['source_response_ms_normalized']

# Start skew for concurrent batches is included in each normalized row.
grouped={}
for r in rows:
    if r.get('scenario') in ('D-concurrent-2','E-concurrent-5'):
        grouped.setdefault((r['scenario'],r.get('trial_no')),[]).append(r)
for rs in grouped.values():
    tt=[stamp(x.get('t0')) for x in rs if stamp(x.get('t0'))]
    skew=round((max(tt)-min(tt)).total_seconds()*1000,3) if len(tt)>1 else None
    for r in rs: r['batch_t0_skew_ms']=skew

# Write validated normalized data and a readable CSV. Preserve the harness output unchanged.
json_out=ROOT/'validated-results.json'
json_out.write_text(json.dumps(rows,indent=2,ensure_ascii=False)+'\n')
fields=['scenario','trial_no','trial','name','ip','node','node_key','destination_node','dest','t0','t1','api_ack_ms','policy_import_ms',
        'policy_import_node','t3_bpf_reload_ms','first_redirection_ms','first_redirection_observed_at',
        'first_redirection_source_port_observed','first_redirection_basis','t5_envoy_arrival_ms',
        'receiver_accept_ms','receiver_accept_at','receiver_accept_count_trial_window','receiver_node_first',
        'source_response_ms','post_redirected_successes','observed_redirect','observed_receiver_delivery','result','batch_t0_skew_ms',
        'identity','identity_after','identity_unchanged','uuid','uuid_after','uuid_unchanged',
        'selector_included','selector_duplicate_count','persistent_baseline','persistent_terminated']
with (ROOT/'validated-trials.csv').open('w',newline='') as f:
    w=csv.DictWriter(f,fieldnames=fields,extrasaction='ignore'); w.writeheader(); w.writerows(rows)

scenario_summary={}
for scenario in sorted(set(r.get('scenario') for r in rows)):
    rs=[r for r in rows if r.get('scenario')==scenario]
    scenario_summary[scenario]={
      'n':len(rs),'isolate_api_ack_successes':sum(bool((r.get('isolate') or {}).get('success')) for r in rs),
      'observed_t4_count':sum(bool(r.get('observed_redirect')) for r in rs),
      'receiver_accept_count':sum(bool(r.get('observed_receiver_delivery')) for r in rs),
      'probe_hydranet_response_count':sum(int(r.get('post_redirected_successes') or 0)>0 for r in rs),
      'identity_unchanged':sum(r.get('identity_unchanged') is True for r in rs),
      'uuid_unchanged':sum(r.get('uuid_unchanged') is True for r in rs),
      'api_ack':stats([r.get('api_ack_ms') for r in rs]),
      'policy_import':stats([r.get('policy_import_ms') for r in rs]),
      'first_redirection_T4':stats([r.get('first_redirection_ms') for r in rs]),
      'receiver_accept_witness':stats([r.get('receiver_accept_ms') for r in rs]),
      'source_response_T7':stats([r.get('source_response_ms') for r in rs]),
      'batch_T0_skew':stats([r.get('batch_t0_skew_ms') for r in rs]),
    }
batch_groups={}
for r in rows:
    if r.get('scenario') in ('D-concurrent-2','E-concurrent-5'):
        batch_groups.setdefault((r['scenario'],r.get('trial_no')),[]).append(r)
batch_rows=[]
for (scenario,batch_no),rs in sorted(batch_groups.items()):
    starts=[stamp(r.get('t0')) for r in rs if stamp(r.get('t0'))]
    t1s=[stamp(r.get('t1')) for r in rs if stamp(r.get('t1'))]
    t6s=[stamp(r.get('receiver_accept_at')) for r in rs if stamp(r.get('receiver_accept_at'))]
    origin=min(starts) if starts else None
    batch_rows.append({
      'scenario':scenario,'batch':batch_no,'targets':len(rs),
      'isolate_successes':sum(bool((r.get('isolate') or {}).get('success')) for r in rs),
      't0_skew_ms':round((max(starts)-min(starts)).total_seconds()*1000,3) if len(starts)>1 else None,
      'all_isolate_completion_ms':round((max(t1s)-origin).total_seconds()*1000,3) if origin and len(t1s)==len(rs) else None,
      'receiver_accept_count':len(t6s),
      'all_receiver_accept_completion_ms':round((max(t6s)-origin).total_seconds()*1000,3) if origin and len(t6s)==len(rs) else None,
      't4_batch_completion_ms':None,
    })
summary={'trial_count':len(rows),'scenario_summary':scenario_summary,
 'identity_unchanged_count':sum(r.get('identity_unchanged') is True for r in rows),
 'uuid_unchanged_count':sum(r.get('uuid_unchanged') is True for r in rows),
 'final_policy_selector_values':len(selector_ids),
 'final_policy_unique_selector_values':len(selector_counts),
 'final_policy_duplicate_selector_values':sum(n-1 for n in selector_counts.values()),
 'all_measured_trial_uuids_in_final_selector':all(r.get('uuid') in selector_counts for r in rows if r.get('uuid')),
 'bpf_reload_sample_count':0,'envoy_arrival_sample_count':0,
 'concurrent_batches':batch_rows,
 'concurrent_batch_aggregate':{
   scenario:{
     'batch_count':sum(b['scenario']==scenario for b in batch_rows),
     't0_skew_ms':stats([b['t0_skew_ms'] for b in batch_rows if b['scenario']==scenario]),
     'all_isolate_completion_from_first_t0_ms':stats([b['all_isolate_completion_ms'] for b in batch_rows if b['scenario']==scenario]),
     'all_receiver_accept_completion_from_first_t0_ms':stats([b['all_receiver_accept_completion_ms'] for b in batch_rows if b['scenario']==scenario]),
   } for scenario in ('D-concurrent-2','E-concurrent-5')
 },
 'method_notes':[
  'T4 is the first Cilium monitor to-proxy event received by the benchmark host, relative to helper T0. The monitor event has no usable kernel timestamp; this is an observation-time measurement.',
  'Where a redirected probe response supplied a source port, matching uses exact source IP and port. Otherwise, source-IP matches are bounded by the next recorded Pod start reusing that IP, with a 120-second maximum.',
  'Concurrent policy import events are shared CCNP imports and cannot be attributed uniquely to each individual target update.',
  'T3 endpoint BPF reload completion and T5 Envoy listener acceptance were not directly observable. Receiver application accept is reported separately and does not substitute for either timestamp.',
 ]}
(ROOT/'aggregate-statistics.json').write_text(json.dumps(summary,indent=2)+'\n')
print(json.dumps({'trial_count':len(rows),'scenario_summary':scenario_summary},indent=2))
