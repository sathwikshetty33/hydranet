#!/usr/bin/env python3
"""Calculate per-trial T0-T5 values and aggregates from saved source events."""
import csv
import datetime as dt
import json
from pathlib import Path
import re
import statistics
import sys
import yaml

ROOT=Path('benchmark/results/20261208-effective-redirection-latency')

def ts(s):
    return dt.datetime.fromisoformat(s.replace('Z','+00:00'))

def ms(end,start):
    if not end or not start: return None
    return round((ts(end)-ts(start)).total_seconds()*1000,3)

def percentile(values,p):
    a=sorted(values)
    if not a: return None
    pos=(len(a)-1)*p
    lo=int(pos); hi=min(lo+1,len(a)-1)
    return a[lo]+(a[hi]-a[lo])*(pos-lo)

events=[json.loads(x) for x in (ROOT/'isolate-events.jsonl').read_text().splitlines() if x.strip()]
t0s={e['trial']:e for e in events if e.get('event')=='T0'}
t1s={e['trial']:e for e in events if e.get('event')=='T1'}
flows={x['trial']:x for x in [json.loads(l) for l in (ROOT/'trial-flow-results.jsonl').read_text().splitlines() if l.strip()]}
correlations={x['trial']:x for x in json.loads((ROOT/'trial-correlations.json').read_text())}

imports=[]; reloads=[]
logtime=re.compile(r'time=(\d{4}-\d\d-\d\dT[^ ]+)')
for line in (ROOT/'cilium-agent.log').read_text(errors='replace').splitlines():
    m=logtime.search(line)
    if not m: continue
    when=m.group(1)
    if 'msg="Imported CiliumNetworkPolicy"' in line and 'ciliumNetworkPolicyName=hydranet-isolation' in line:
        imports.append(when)
    if 'msg="Reloaded endpoint BPF program"' in line:
        pod=re.search(r'k8sPodName=([^ ]+)',line)
        if pod: reloads.append((when,pod.group(1)))

rows=[]
for i in range(1,21):
    t0=t0s[i]['timestamp']; t1=t1s.get(i,{}).get('timestamp')
    t0dt=ts(t0); next_t0=ts(t0s[i+1]['timestamp']) if i<20 else t0dt+dt.timedelta(seconds=20)
    t2=next((x for x in imports if t0dt <= ts(x) < next_t0),None)
    pod=f"hydranet-effective-redirect/target-{i:02d}"
    t3=next((x for x,p in reloads if p==pod and t0dt <= ts(x) < next_t0),None)
    f=flows.get(i,{})
    t4=f.get('t4')
    c=correlations.get(i,{})
    t5=c.get('t5_receiver_close_timestamp')
    row={
        'trial':i,'pod':f'target-{i:02d}','t0_utc':t0,'t1_utc':t1,'t2_utc':t2,'t3_utc':t3,
        't4_utc':t4,'t5_receiver_confirmation_utc':t5,
        'isolate_api_ack_ms':ms(t1,t0),'cilium_policy_import_ms':ms(t2,t0),
        'endpoint_bpf_reload_ms':ms(t3,t0),'first_redirection_ms':ms(t4,t0),
        'envoy_path_confirmation_ms':ms(t5,t0),
        'envoy_timing_status':c.get('t5_receiver_timestamp_correlation'),
        't4_source_port':c.get('t4_source_port'),'probe_id':c.get('probe_id'),
        'probe_actual_interval_ms':c.get('probe_interval_ms'),
        'probe_payload_sha256':c.get('payload_sha256'),
        'hubble_flow_uuid':f.get('t4_flow',{}).get('flow',{}).get('uuid'),
        'proxy_port':f.get('t4_flow',{}).get('flow',{}).get('proxy_port'),
        'failure_reason':f.get('failure_reason'),
    }
    rows.append(row)

csv_fields=['trial','isolate_api_ack_ms','cilium_policy_import_ms','endpoint_bpf_reload_ms','first_redirection_ms','envoy_path_confirmation_ms']
with (ROOT/'trials.csv').open('w',newline='') as f:
    w=csv.DictWriter(f,fieldnames=csv_fields); w.writeheader()
    for r in rows:
        w.writerow({'trial':r['trial'],'isolate_api_ack_ms':r['isolate_api_ack_ms'],
                    'cilium_policy_import_ms':r['cilium_policy_import_ms'],'endpoint_bpf_reload_ms':r['endpoint_bpf_reload_ms'],
                    'first_redirection_ms':r['first_redirection_ms'],'envoy_path_confirmation_ms':r['envoy_path_confirmation_ms']})
(ROOT/'trial-measurements.json').write_text(json.dumps(rows,indent=2)+'\n')

metrics={
 'Isolate/API acknowledgement': [r['isolate_api_ack_ms'] for r in rows],
 'Cilium policy import': [r['cilium_policy_import_ms'] for r in rows],
 'Endpoint BPF reload': [r['endpoint_bpf_reload_ms'] for r in rows],
 'First dataplane redirection (T4)': [r['first_redirection_ms'] for r in rows],
 'Envoy path confirmation at receiver (T5 witness)': [r['envoy_path_confirmation_ms'] for r in rows],
}
stats={}
for name,values in metrics.items():
    valid=[x for x in values if x is not None]
    stats[name]={'n':len(valid),'min_ms':min(valid) if valid else None,'median_ms':statistics.median(valid) if valid else None,
                 'p90_ms':percentile(valid,.90),'p95_ms':percentile(valid,.95),'max_ms':max(valid) if valid else None,
                 'mean_ms':statistics.fmean(valid) if valid else None}
(ROOT/'aggregate-statistics.json').write_text(json.dumps({'percentile_method':'linear interpolation, Hyndman-Fan type 7','measurements':stats},indent=2)+'\n')

# Verify UUID labels and endpoint identities before/after, plus policy membership.
before_pods=json.loads((ROOT/'pods-before.json').read_text())['items']
after_pods=json.loads((ROOT/'pods-after.json').read_text())['items']
byname=lambda xs:{p['metadata']['name']:p for p in xs}
bp,ap=byname(before_pods),byname(after_pods)
before_ce=yaml.safe_load((ROOT/'ciliumendpoints-before.yaml').read_text())['items']
after_ce=yaml.safe_load((ROOT/'ciliumendpoints-after.yaml').read_text())['items']
bce={e['metadata']['name']:e for e in before_ce}; ace={e['metadata']['name']:e for e in after_ce}
identity_checks=[]
for name in [f'target-{i:02d}' for i in range(1,21)]+['control']:
    label_before=bp[name]['metadata']['labels'].get('hydranet.io/pod-id')
    label_after=ap[name]['metadata']['labels'].get('hydranet.io/pod-id')
    id_before=bce[name]['status']['identity']['id']; id_after=ace[name]['status']['identity']['id']
    identity_checks.append({'pod':name,'uuid_before':label_before,'uuid_after':label_after,'uuid_unchanged':label_before==label_after,
                            'identity_before':id_before,'identity_after':id_after,'identity_unchanged':id_before==id_after})
policy=json.loads((ROOT/'policy-after.json').read_text())
expr=next(x for x in policy['spec']['endpointSelector']['matchExpressions'] if x['key']=='hydranet.io/pod-id')
selected=set(expr['values'])
target_ids={bp[f'target-{i:02d}']['metadata']['labels']['hydranet.io/pod-id'] for i in range(1,21)}
selector_check={'policy_valid':any(c.get('type')=='Valid' and c.get('status')=='True' for c in policy.get('status',{}).get('conditions',[])),
                'selector_operator':expr['operator'],'selector_values':len(selected),'sentinel_present':'hydranet-no-pod-selected' in selected,
                'all_20_target_uuids_present':target_ids.issubset(selected),'control_uuid_absent':bp['control']['metadata']['labels']['hydranet.io/pod-id'] not in selected}
# Parse the Cilium endpoint table to verify actual egress enforcement state.
egress_by_uuid={}
row_re=re.compile(r'^\s*(\d+)\s+(Enabled|Disabled)\s+(Enabled|Disabled)\s+(\d+)\s+')
current=None
for line in (ROOT/'endpoints-after.txt').read_text().splitlines():
    m=row_re.match(line)
    if m:
        current={'endpoint_id':int(m.group(1)),'ingress':m.group(2),'egress':m.group(3),'identity':int(m.group(4))}
    if current:
        label=re.search(r'k8s:hydranet\.io/pod-id=([^ ]+)',line)
        if label:
            egress_by_uuid[label.group(1)]=current.copy()
target_enforcement={bp[f'target-{i:02d}']['metadata']['labels']['hydranet.io/pod-id']:egress_by_uuid.get(bp[f'target-{i:02d}']['metadata']['labels']['hydranet.io/pod-id']) for i in range(1,21)}
control_uuid=bp['control']['metadata']['labels']['hydranet.io/pod-id']
enforcement_check={'target_count':len(target_enforcement),'all_targets_egress_enabled':all(x and x['egress']=='Enabled' for x in target_enforcement.values()),
                   'control_egress_state':egress_by_uuid.get(control_uuid),'control_egress_disabled':bool(egress_by_uuid.get(control_uuid) and egress_by_uuid[control_uuid]['egress']=='Disabled')}
verification={'identities':identity_checks,'all_labels_unchanged':all(x['uuid_unchanged'] for x in identity_checks),
              'all_endpoint_identities_unchanged':all(x['identity_unchanged'] for x in identity_checks),'policy_selector':selector_check,
              'endpoint_enforcement':enforcement_check}
(ROOT/'validation.json').write_text(json.dumps(verification,indent=2)+'\n')

# Probe distributions and echo result counts.
probe_rows=[]
for p in sorted((ROOT/'client-probes').glob('*.jsonl')):
    for line in p.read_text().splitlines():
        try: x=json.loads(line)
        except json.JSONDecodeError: continue
        if 'result' in x: probe_rows.append(x)
intervals=[x['actual_interval_ms'] for x in probe_rows if x.get('actual_interval_ms') is not None]
run_start=ts(t0s[1]['timestamp']); run_end=ts(t1s[20]['timestamp'])
run_probes=[x for x in probe_rows if run_start <= ts(x['start_utc']) <= run_end]
control_run=[x for x in run_probes if x['pod']=='control']
probe_summary={'configured_interval_ms':250,'probe_count':len(probe_rows),'echo_count':sum(x['result']=='echo' for x in probe_rows),
               'in_run_probe_count':len(run_probes),'in_run_echo_count':sum(x['result']=='echo' for x in run_probes),
               'control_in_run_probes':len(control_run),'control_in_run_echoes':sum(x['result']=='echo' for x in control_run),
               'control_in_run_errors':sum(x['result']!='echo' for x in control_run),
               'error_count':sum(x['result']!='echo' for x in probe_rows),'actual_interval_min_ms':min(intervals) if intervals else None,
               'actual_interval_median_ms':statistics.median(intervals) if intervals else None,'actual_interval_p90_ms':percentile(intervals,.90),
               'actual_interval_max_ms':max(intervals) if intervals else None}
(ROOT/'probe-summary.json').write_text(json.dumps(probe_summary,indent=2)+'\n')
print(json.dumps({'stats':stats,'selector':selector_check,'all_labels_unchanged':verification['all_labels_unchanged'],
                  'all_endpoint_identities_unchanged':verification['all_endpoint_identities_unchanged'],'probe_summary':probe_summary},indent=2))
