#!/usr/bin/env python3
"""HydraNet multi-node benchmark driver; invokes the production Start/Isolate helper."""
import csv, datetime as dt, json, os, pathlib, random, re, subprocess, sys, threading, time, uuid
import yaml
ROOT=pathlib.Path(__file__).resolve().parent
REPO=ROOT.parents[2]
K=str(REPO/'benchmark/multi-node-isolation/cluster.kubeconfig')
NS='hydranet-envoy-test'; TNS='hydranet-mn-perf'
SERVER='k3d-hydranet-mn-server-0'; WORKER='k3d-hydranet-mn-agent-0'
NODES={'server':SERVER,'worker':WORKER}
BINARY_PATH='/opt/hydranet-multinode-bench/live-start'
records=[]; counter=0

def now(): return dt.datetime.now(dt.timezone.utc)
def iso(t=None): return (t or now()).isoformat(timespec='microseconds').replace('+00:00','Z')
def run(args, check=True, capture=True, timeout=120):
    p=subprocess.run(args, text=True, stdout=subprocess.PIPE if capture else None, stderr=subprocess.STDOUT if capture else None, timeout=timeout)
    if check and p.returncode: raise RuntimeError(f"command rc={p.returncode}: {' '.join(args)}\n{p.stdout[-3000:] if p.stdout else ''}")
    return p

def kub(*args, check=True, timeout=120): return run(['kubectl','--kubeconfig',K,*args],check=check,timeout=timeout)
def save(name, data):
    p=ROOT/'raw'/name; p.parent.mkdir(parents=True,exist_ok=True); p.write_text(data)
def kubjson(*args): return json.loads(kub(*args).stdout)
def mkpod(name,node,labels,container,sa=None):
    obj={'apiVersion':'v1','kind':'Pod','metadata':{'name':name,'namespace':TNS,'labels':labels},'spec':{'nodeName':node,'restartPolicy':'Never','containers':[container]}}
    if sa: obj['spec']['serviceAccountName']=sa
    return obj

def apply_obj(obj, file):
    pathlib.Path(file).write_text(yaml.safe_dump(obj,sort_keys=False))
    kub('apply','-f',str(file))

def wait_phase(name, phase='Succeeded', timeout=90):
    p=kub('-n',TNS,'wait',f'--for=jsonpath={{.status.phase}}={phase}',f'pod/{name}',f'--timeout={timeout}s',check=False,timeout=timeout+10)
    return p.returncode==0

def get_pod(name): return kubjson('-n',TNS,'get','pod',name,'-o','json')
def pod_logs(name): return kub('-n',TNS,'logs',name,'--tail=1000',check=False,timeout=30).stdout or ''
def cep(name): return kubjson('-n',TNS,'get','ciliumendpoint',name,'-o','json',check=False) if False else None

def endpoint_info(name):
    p=kub('-n',TNS,'get','ciliumendpoint',name,'-o','json',check=False)
    if p.returncode:
        for _ in range(30):
            time.sleep(.1); p=kub('-n',TNS,'get','ciliumendpoint',name,'-o','json',check=False)
            if p.returncode==0: break
    if p.returncode: return {'endpoint_id':None,'identity':None}
    c=json.loads(p.stdout); s=c.get('status',{})
    return {'endpoint_id':s.get('id'),'identity':(s.get('identity') or {}).get('id'),'labels':s.get('identity',{}).get('labels',[])}

def cilium_endpoint_cli(node, endpoint_id):
    agent='cilium-2tj8z' if node==WORKER else 'cilium-cvln5'
    p=kub('-n','kube-system','exec',agent,'--','cilium-dbg','endpoint','get',str(endpoint_id),'-o','json',check=False,timeout=10)
    if p.returncode: return None
    try: return json.loads(p.stdout)[0]
    except Exception: return None

def create_source(trial, node_key, dest, mode='fresh', duration=0):
    global counter
    counter += 1
    name=f'src-{counter:03d}-{uuid.uuid4().hex[:5]}'
    podid=str(uuid.uuid4())
    env=[{'name':'DEST','value':dest},{'name':'PORT','value':'8080'},{'name':'TRIAL_ID','value':trial},{'name':'MODE','value':mode},{'name':'DURATION','value':str(duration)},{'name':'INTERVAL','value':'0.25'}]
    obj=mkpod(name,NODES[node_key],{'bench-role':'target','hydranet.io/pod-id':podid,'bench-trial':trial[:63]},
      {'name':'probe','image':'python:3.13-alpine','command':['python','-u','/app/probe.py'],'env':env,'volumeMounts':[{'name':'script','mountPath':'/app','readOnly':True}], 'resources':{'requests':{'cpu':'10m','memory':'16Mi'},'limits':{'cpu':'100m','memory':'48Mi'}}})
    obj['spec']['volumes']=[{'name':'script','configMap':{'name':'bench-probe'}}]
    fn=ROOT/'manifests'/f'{name}.yaml'; apply_obj(obj,fn)
    p=kub('-n',TNS,'wait','--for=condition=Ready',f'pod/{name}','--timeout=90s',check=False,timeout=100)
    if p.returncode: raise RuntimeError(f'source pod not Ready {name}: '+(p.stdout or '')[-1500:])
    pod=get_pod(name); ep=endpoint_info(name)
    if pod['status'].get('containerStatuses',[{}])[0].get('restartCount',0)!=0: raise RuntimeError('target restarted during creation')
    save(f'pods/{name}-before.yaml',yaml.safe_dump(pod,sort_keys=False))
    return {'name':name,'uuid':podid,'node':NODES[node_key],'node_key':node_key,'ip':pod['status']['podIP'],'uid':pod['metadata']['uid'],'endpoint_id':ep['endpoint_id'],'identity':ep['identity'],'dest':dest,'trial':trial,'start':now()}

def wait_probe(t, predicate, since=0, timeout=12):
    deadline=time.monotonic()+timeout; last=''
    while time.monotonic()<deadline:
        last=pod_logs(t['name'])
        events=[]
        for line in last.splitlines():
            try: events.append(json.loads(line))
            except: pass
        selected=[e for e in events[since:] if predicate(e)]
        if selected: return selected,events
        time.sleep(.12)
    return [],[json.loads(x) for x in last.splitlines() if x.startswith('{')]

def make_helper(t, invoke_node_key, start_at=None):
    name='iso-'+t['name'][4:]
    env=[{'name':'NODENAME','value':'hydranet-bench-no-workload-node'},{'name':'TARGET_NAMESPACE','value':TNS},{'name':'TARGET_POD','value':t['name']}]
    if start_at: env.append({'name':'START_AT','value':start_at})
    obj=mkpod(name,NODES[invoke_node_key],{'bench-role':'isolator','bench-trial':t['trial'][:63]},
      {'name':'isolate','image':'python:3.13-alpine','command':[BINARY_PATH],'env':env,'volumeMounts':[{'name':'binary','mountPath':'/opt/hydranet-multinode-bench','readOnly':True},{'name':'tls','mountPath':'/etc/hydranet/tls','readOnly':True}],'resources':{'requests':{'cpu':'10m','memory':'16Mi'},'limits':{'cpu':'100m','memory':'64Mi'}}},sa='hydranet-bench')
    obj['spec']['volumes']=[{'name':'binary','hostPath':{'path':'/opt/hydranet-multinode-bench','type':'Directory'}},{'name':'tls','secret':{'secretName':'webhook-tls'}}]
    return name,obj

def invoke(t, invoke_node_key, start_at=None):
    name,obj=make_helper(t,invoke_node_key,start_at)
    apply_obj(obj,ROOT/'manifests'/f'{name}.yaml')
    if not wait_phase(name,timeout=120):
        return {'helper':name,'success':False,'log':pod_logs(name)}
    log=pod_logs(name); save(f'isolator/{name}.jsonl',log)
    ev=[]
    for line in log.splitlines():
        try: ev.append(json.loads(line))
        except: pass
    times={e['event']:e.get('time') for e in ev}
    return {'helper':name,'success':'T1' in times,'events':times,'log':log}

def ensure_concurrent_helpers():
    """Keep warm helper Pods so CNI startup does not skew concurrent T0s."""
    for node_key, count in [('server',3),('worker',2)]:
        for i in range(1,count+1):
            name=f'conc-helper-{node_key}-{i}'
            obj=mkpod(name,NODES[node_key],{'bench-role':'concurrency-helper'},
              {'name':'sleep','image':'python:3.13-alpine','command':['python','-c','import time; time.sleep(86400)'],
               'volumeMounts':[{'name':'binary','mountPath':'/opt/hydranet-multinode-bench','readOnly':True},
                               {'name':'tls','mountPath':'/etc/hydranet/tls','readOnly':True}],
               'resources':{'requests':{'cpu':'10m','memory':'16Mi'},'limits':{'cpu':'100m','memory':'64Mi'}}},sa='hydranet-bench')
            obj['spec']['volumes']=[{'name':'binary','hostPath':{'path':BINARY_PATH.rsplit('/',1)[0],'type':'Directory'}},
                                    {'name':'tls','secret':{'secretName':'webhook-tls'}}]
            if kub('-n',TNS,'get','pod',name,check=False).returncode:
                apply_obj(obj,ROOT/'manifests'/f'{name}.yaml')
            p=kub('-n',TNS,'wait','--for=condition=Ready',f'pod/{name}','--timeout=180s',check=False,timeout=190)
            if p.returncode: raise RuntimeError(f'concurrency helper did not become Ready: {name}: {p.stdout}')

def invoke_concurrent(t, index, start_at):
    node_key='server' if index%2==0 else 'worker'
    name=f'conc-helper-{node_key}-{index//2+1}'
    args=['kubectl','--kubeconfig',K,'-n',TNS,'exec',name,'--','env',
          'NODENAME=hydranet-bench-no-workload-node',f'TARGET_NAMESPACE={TNS}',f'TARGET_POD={t["name"]}',
          f'START_AT={start_at}',BINARY_PATH]
    p=run(args,check=False,timeout=150)
    log=p.stdout or ''
    save(f'isolator/{name}-{t["trial"]}.jsonl',log)
    ev=[]
    for line in log.splitlines():
        try: ev.append(json.loads(line))
        except: pass
    times={e['event']:e.get('time') for e in ev}
    return {'helper':name,'success':p.returncode==0 and 'T1' in times,'events':times,'log':log,
            **({'error':log[-1000:]} if p.returncode else {})}

def agent_event_time(start, source_node):
    # Cilium emits timestamps on policy import; fetch only agent log records within this trial window.
    agent='cilium-2tj8z' if source_node==WORKER else 'cilium-cvln5'
    p=kub('-n','kube-system','logs',agent,'--since-time='+start,check=False,timeout=15)
    lines=(p.stdout or '').splitlines()
    matches=[]
    for line in lines:
        if 'Imported CiliumNetworkPolicy' in line and 'hydranet-isolation' in line:
            m=re.search(r'time=(\S+)',line)
            if m: matches.append(m.group(1))
    return matches

def agent_imports_on_both_nodes(start):
    out={}
    for key,agent in [('worker','cilium-2tj8z'),('server','cilium-cvln5')]:
        p=kub('-n','kube-system','logs',agent,'--since-time='+start,check=False,timeout=20)
        out[key]=[re.search(r'time=(\S+)',line).group(1) for line in (p.stdout or '').splitlines()
                  if 'Imported CiliumNetworkPolicy' in line and 'hydranet-isolation' in line and re.search(r'time=(\S+)',line)]
    return out

def probe_connectivity(t):
    dns=kubjson('-n','kube-system','get','svc','kube-dns','-o','json')['spec']['clusterIP']
    code='''import socket,struct,json
def enc(n): return b''.join(bytes([len(x)])+x.encode() for x in n.split('.'))+b'\\0'
q=struct.pack('!HHHHHH',0x5137,0x100,1,0,0,0)+enc('example.com')+struct.pack('!HH',1,1); o={}
for proto in ('udp','tcp'):
 try:
  s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM if proto=='udp' else socket.SOCK_STREAM); s.settimeout(2)
  if proto=='udp': s.sendto(q,('@DNS@',53)); d=s.recv(4096)
  else:
   s.connect(('@DNS@',53)); s.sendall(struct.pack('!H',len(q))+q); n=struct.unpack('!H',s.recv(2))[0]; d=b''
   while len(d)<n: d+=s.recv(n-len(d))
  o[proto+'_rcode']=d[3]&15; o[proto+'_answers']=struct.unpack('!H',d[6:8])[0]
 except Exception as e: o[proto+'_error']=repr(e)
try: o['external_dns']=socket.gethostbyname('example.com')
except Exception as e: o['external_dns_error']=repr(e)
try: s=socket.create_connection(('1.1.1.1',443),2); o['external_tcp']='connected'; s.close()
except Exception as e: o['external_tcp_error']=repr(e)
try: s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM); s.settimeout(.6); s.sendto(b'non-dns-udp',('10.52.1.10',8081)); o['internal_udp']=s.recv(128).decode()
except Exception as e: o['internal_udp_observation']=repr(e)
print(json.dumps(o))'''.replace('@DNS@',dns)
    p=kub('-n',TNS,'exec',t['name'],'--','python','-c',code,check=False,timeout=12)
    try: value=json.loads((p.stdout or '').splitlines()[-1])
    except Exception: value={'error':p.stdout or 'no output'}
    save(f'connectivity/{t["trial"]}.json',json.dumps(value,indent=2)+'\n')
    return value

def first_proxy_event(t, sport, timeout=3):
    # Monitor collector stores host receive times plus JSON event; exact kernel event timestamp is unavailable in this Cilium CLI output.
    for node in (t['node_key'],):
        p=ROOT/'raw'/f'monitor-{node}.jsonl'
        if not p.exists(): continue
        for line in p.read_text(errors='replace').splitlines():
            try: e=json.loads(line)
            except: continue
            if e.get('observationPoint','').lower()!='to-proxy': continue
            if str(sport) in json.dumps(e.get('summary',{})) or str(sport) in json.dumps(e.get('l4',{})):
                return e.get('_host_received')
    return None

def current_probe_events(t):
    out=[]
    for line in pod_logs(t['name']).splitlines():
        try: out.append(json.loads(line))
        except: pass
    return out

def finish_identity(t):
    p=kub('-n',TNS,'get','pod',t['name'],'-o','yaml',check=False)
    if p.returncode==0: save(f'pods/{t["name"]}-after.yaml',p.stdout)
    ep=endpoint_info(t['name'])
    t['identity_after']=ep['identity']; t['endpoint_after']=ep['endpoint_id']
    try:
        pod=json.loads(kub('-n',TNS,'get','pod',t['name'],'-o','json').stdout)
        t['restarts']=pod['status'].get('containerStatuses',[{}])[0].get('restartCount',0)
    except: t['restarts']=None

def run_one(scenario, trial_no, node_key, destination, intended_node, invoke_node=None, service_mode='direct'):
    tid=f'{scenario}-{trial_no:02d}-{uuid.uuid4().hex[:8]}'
    t=create_source(tid,node_key,destination)
    events,_=wait_probe(t,lambda e:e.get('result')=='echo' and (e.get('response') or '').startswith('REAL:'),timeout=15)
    t['prebaseline']=bool(events); t['baseline_event']=events[0] if events else None
    base=endpoint_info(t['name']); t['endpoint_id']=base.get('endpoint_id'); t['identity']=base.get('identity')
    # The endpoint CLI adds significant per-trial overhead and has no BPF-completion timestamp.
    old_build=None
    t0=now()
    iso=invoke(t,invoke_node or node_key)
    t.update({'scenario':scenario,'trial_no':trial_no,'invoke_node':NODES[invoke_node or node_key],'t0':iso_fn(t0),'isolate':iso,'api_ack':iso.get('events',{}).get('T1'),'t1':iso.get('events',{}).get('T1')})
    if iso.get('events',{}).get('T0'): t['t0']=iso['events']['T0']
    # Wait until ten successful redirected responses or a bounded 10 s post-enforcement window.
    deadline=time.monotonic()+12; red=[]; all_events=[]
    while time.monotonic()<deadline:
        all_events=current_probe_events(t)
        red=[e for e in all_events if e.get('result')=='echo' and (e.get('response') or '').startswith('HYDRANET:')]
        if len(red)>=10: break
        time.sleep(.15)
    t['post_redirected_successes']=len(red)
    t['first_redirect_response']=red[0] if red else None
    t['probe_events']=all_events
    if red:
        t['t7']=red[0].get('completed',red[0].get('ts')); t['first_redirect_source_port']=red[0].get('sport'); t['first_redirect_id']=red[0].get('id')
        # Receiver's own timestamp for exact payload ID and source port.
        recs=[]
        for rn in ('receiver-server','receiver-worker'):
            text=kub('-n',NS,'logs',rn,check=False).stdout or ''
            for ln in text.splitlines():
                try: x=json.loads(ln)
                except: continue
                if x.get('id')==t['first_redirect_id']: recs.append(x)
        t['receiver_first']=recs[0] if recs else None
        t['receiver_deliveries']=[x for x in recs]
    t['agent_import_events_by_node']=agent_imports_on_both_nodes(t['t0']) if t.get('t0') else {}
    t['agent_import_events']=t['agent_import_events_by_node'].get(t['node_key'],[])
    import_times=[v[0] for v in t['agent_import_events_by_node'].values() if v]
    t['inter_node_import_skew_ms']=abs(rel_ms(import_times[0],import_times[1])) if len(import_times)>=2 else None
    # Poll target endpoint once effective response arrived; record realized revision/build, never infer T4 from it.
    endpoint=None
    t['t4']=None
    if t.get('first_redirect_source_port'):
        for key in (t['node_key'],):
            mf=ROOT/'raw'/f'monitor-{key}.jsonl'
            if mf.exists():
                matches=[]
                for line in mf.read_text(errors='replace').splitlines():
                    try: ev=json.loads(line)
                    except: continue
                    if ev.get('observationPoint','').lower()!='to-proxy': continue
                    summary=ev.get('summary',{}); l4=summary.get('l4',{}); l3=summary.get('l3',{})
                    ipv4=summary.get('ipv4','')
                    if str(l4.get('src',l4.get('source','')))==str(t['first_redirect_source_port']) and (t['ip'] in str(ipv4) or t['ip'] in str(l3)):
                        matches.append(ev.get('_host_received'))
                if matches: t['t4']=matches[0]
    t['t4_ms']=rel_ms(t.get('t0'),t.get('t4'))
    t['t7_ms']=rel_ms(t.get('t0'),t.get('t7'))
    t['t3_observed']=None # exact BPF reload completion timestamp is unavailable
    t['endpoint_policy_build']=None
    t['old_policy_build']=old_build
    t['api_ack_ms']=rel_ms(t.get('t0'),t.get('t1'))
    t['policy_import_ms']=rel_ms(t.get('t0'),(t.get('agent_import_events') or [None])[0])
    t['bpf_reload_ms']=None
    t['first_redirection_ms']=t['t4_ms']; t['receiver_response_ms']=t['t7_ms']
    t['receiver_node']=(t.get('receiver_first') or {}).get('node'); t['security_identity']=t.get('identity')
    t['destination_node']=intended_node
    if scenario in ('A-same-node','B-cross-node') and trial_no in (1,11) and t['first_redirect_response']:
        t['connectivity_checks']=probe_connectivity(t)
    finish_identity(t)
    t['identity_unchanged']=t.get('identity')==t.get('identity_after')
    try:
        postpod=json.loads(kub('-n',TNS,'get','pod',t['name'],'-o','json').stdout)
        t['uid_after']=postpod['metadata']['uid']
        t['uuid_after']=postpod.get('metadata',{}).get('labels',{}).get('hydranet.io/pod-id')
        t['uuid_unchanged']=t['uuid_after']==t['uuid'] and t['uid_after']==t['uid']
    except Exception:
        t['uid_after']=None; t['uuid_after']=None; t['uuid_unchanged']=False
    t['transition_failures']=sum(1 for e in all_events if e.get('ts') and t.get('t0') and e['ts']>=t['t0'] and e.get('result')!='echo')
    t['result']='success' if t['first_redirect_response'] else ('isolate_failed' if not iso.get('success') else 'no_redirect_response')
    # Capture latest endpoint and CCNP snapshots.
    cnp=kub('get','ccnp','hydranet-isolation','-o','yaml',check=False)
    if cnp.returncode==0:
        save('policy-snapshots/'+tid+'.yaml',cnp.stdout)
        try:
            pol=yaml.safe_load(cnp.stdout)
            vals=next((x['values'] for x in pol['spec']['endpointSelector']['matchExpressions'] if x['key']=='hydranet.io/pod-id'),[])
            t['selector_included']=t['uuid'] in vals
            t['selector_duplicate_count']=len(vals)-len(set(vals))
        except Exception:
            t['selector_included']=False
    records.append(t); flush_outputs()
    # Delete workload and helper after saving logs/snapshots. Selector UUID intentionally remains in persistent CCNP.
    kub('-n',TNS,'delete','pod',t['name'],'--wait=false',check=False)
    if iso.get('helper'): kub('-n',TNS,'delete','pod',iso['helper'],'--wait=false',check=False)
    time.sleep(1.0)
    return t

def iso_fn(t): return t.isoformat(timespec='microseconds').replace('+00:00','Z')

def flush_outputs():
    (ROOT/'trial-measurements.json').write_text(json.dumps(records,indent=2,default=str)+'\n')
    keys=['scenario','trial','trial_no','source_node','destination_node','invoke_node','api_ack_ms','policy_import_ms','bpf_reload_ms','first_redirection_ms','receiver_response_ms','result','prebaseline','post_redirected_successes','identity_unchanged','uuid_unchanged','endpoint_id','security_identity','receiver_node','t4','t7','selector_included','selector_duplicate_count']
    with (ROOT/'trials.csv').open('w',newline='') as f:
        w=csv.DictWriter(f,fieldnames=keys); w.writeheader()
        for r in records: w.writerow({k:r.get(k) for k in keys})

def rel_ms(a,b):
    if not a or not b: return None
    try: return round((dt.datetime.fromisoformat(b.replace('Z','+00:00'))-dt.datetime.fromisoformat(a.replace('Z','+00:00'))).total_seconds()*1000,3)
    except: return None

def start_monitors():
    # Start monitor processes in local threads, timestamping receipt. Keep bounded raw evidence.
    procs=[]; stop=threading.Event()
    for key,agent in [('worker','cilium-2tj8z'),('server','cilium-cvln5')]:
        f=(ROOT/'raw'/f'monitor-{key}.jsonl').open('w',buffering=1)
        p=subprocess.Popen(['kubectl','--kubeconfig',K,'-n','kube-system','exec',agent,'--','cilium-dbg','monitor','-j','-t','trace'],stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,text=True,bufsize=1)
        def reader(proc,fh):
            for line in proc.stdout:
                try:
                    e=json.loads(line)
                    if e.get('observationPoint','').lower()!='to-proxy': continue
                    e['_host_received']=iso(now()); fh.write(json.dumps(e,separators=(',',':'))+'\n')
                except: fh.write(json.dumps({'_host_received':iso(now()),'_raw':line.rstrip()})+'\n')
        th=threading.Thread(target=reader,args=(p,f),daemon=True); th.start(); procs.append((p,th,f))
    time.sleep(2)
    return procs

def stop_monitors(procs):
    for p,th,f in procs:
        p.terminate()
        try:p.wait(timeout=3)
        except:p.kill()
        f.close()

def setup_controls():
    script='''import socket,time,json,datetime\nnode=""\nwhile 1:\n t=datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds"); out={}\n try:\n  s=socket.create_connection(("bench-backend.hydranet-envoy-test.svc.cluster.local",8080),1); s.sendall(b"control\\n"); out["tcp"] = s.makefile("rb").readline().decode().strip(); s.close()\n except Exception as e: out["tcp_error"]=repr(e)\n try: out["dns"] = socket.gethostbyname("example.com")\n except Exception as e: out["dns_error"]=repr(e)\n try:\n  s=socket.create_connection(("1.1.1.1",443),1); out["external_tcp"]="connected"; s.close()\n except Exception as e: out["external_tcp_error"]=repr(e)\n print(json.dumps({"ts":t,**out}),flush=True); time.sleep(5)\n'''
    cm={'apiVersion':'v1','kind':'ConfigMap','metadata':{'name':'bench-control','namespace':TNS},'data':{'control.py':script}}
    apply_obj(cm,ROOT/'manifests'/'control-configmap.yaml')
    for key,node in NODES.items():
        obj=mkpod('control-'+key,node,{'bench-role':'control'}, {'name':'control','image':'python:3.13-alpine','command':['python','-u','/app/control.py'],'volumeMounts':[{'name':'script','mountPath':'/app','readOnly':True}],'resources':{'requests':{'cpu':'5m','memory':'12Mi'},'limits':{'cpu':'50m','memory':'32Mi'}}})
        obj['spec'].pop('restartPolicy',None); obj['spec']['volumes']=[{'name':'script','configMap':{'name':'bench-control'}}]
        apply_obj(obj,ROOT/'manifests'/f'control-{key}.yaml')
    kub('-n',TNS,'wait','--for=condition=Ready','pod/control-server','pod/control-worker','--timeout=90s',timeout=100)

def sample_resources(tag):
    out=[]
    for cmd in [['free','-b'],['df','-B1','/'],['cat','/proc/loadavg'],['kubectl','--kubeconfig',K,'top','nodes'],['kubectl','--kubeconfig',K,'top','pods','-A']]:
        p=run(cmd,check=False,timeout=30); out.append('$ '+' '.join(cmd)+'\n'+(p.stdout or '')+'\n')
    (ROOT/'raw'/f'resources-{tag}.txt').write_text('\n'.join(out))

def run_sequential_scenarios():
    # A: same-node direct Pod IP; 10 per node.
    ips={'server':'10.52.1.10','worker':'10.52.0.179'}
    for key in ('server','worker'):
        for i in range(1,11):
            trial=i+(0 if key=='server' else 10)
            if any(r.get('scenario')=='A-same-node' and r.get('trial_no')==trial for r in records): continue
            print(f'A {key} {i}/10',flush=True); sample_resources(f'A-{key}-{i:02d}-pre') if i==1 else None
            run_one('A-same-node',trial,key,ips[key],NODES[key])
    # B: source server->worker 10, then worker->server 10, direct Pod IP.
    for src,dst in [('server','worker'),('worker','server')]:
        for i in range(1,11):
            trial=i+(0 if src=='server' else 10)
            if any(r.get('scenario')=='B-cross-node' and r.get('trial_no')==trial for r in records): continue
            print(f'B {src}->{dst} {i}/10',flush=True)
            run_one('B-cross-node',trial,src,ips[dst],NODES[dst])
    # C: service IP/DNS, distributed destinations and remote-only selectors.
    svc=kubjson('-n',NS,'get','svc','bench-backend','-o','json')['spec']['clusterIP']
    service_types=[('C-service-clusterip-distributed',svc,None),('C-service-dns-distributed','bench-backend.hydranet-envoy-test.svc.cluster.local',None),('C-service-clusterip-remote',None,'remote'),('C-service-dns-remote',None,'remote')]
    for scen,dest,remote in service_types:
        for i in range(1,6):
            if any(r.get('scenario')==scen and r.get('trial_no')==i for r in records): continue
            src='server' if i%2 else 'worker'; dst='worker' if src=='server' else 'server'
            if remote:
                sel={'bench-role':'backend','bench-node':dst}
                kub('-n',NS,'patch','svc','bench-backend-remote','--type=merge','-p',json.dumps({'spec':{'selector':sel}}))
                kub('-n',NS,'get','endpoints','bench-backend-remote','-o','yaml')
                dest='bench-backend-remote.'+NS+'.svc.cluster.local' if 'dns' in scen else kubjson('-n',NS,'get','svc','bench-backend-remote','-o','json')['spec']['clusterIP']
            print(f'{scen} {i}/5',flush=True)
            run_one(scen,i,src,dest or '',NODES[dst])

def run_concurrent(size,batches):
    if size==5: ensure_concurrent_helpers()
    for b in range(1,batches+1):
        scenario_name=f'D-concurrent-{size}' if size==2 else f'E-concurrent-{size}'
        if sum(1 for r in records if r.get('scenario')==scenario_name and r.get('trial_no')==b)>=size: continue
        print(f'concurrent-{size} batch {b}/{batches}',flush=True)
        ts=[]
        for j in range(size):
            node='server' if j%2==0 else 'worker'
            t=create_source(f'conc{size}-{b:02d}-{j+1}',node,'bench-backend.hydranet-envoy-test.svc.cluster.local')
            base,_=wait_probe(t,lambda e:e.get('result')=='echo' and (e.get('response') or '').startswith('REAL:'),timeout=12)
            t['prebaseline']=bool(base); t['scenario']=f'D-concurrent-{size}' if size==2 else f'E-concurrent-{size}'; t['trial_no']=b; t['start_time']=now(); ts.append(t)
        barrier=iso(now()+dt.timedelta(seconds=12 if size==5 else 5))
        # Same barrier time; one independent client Pod per request, distributed among both nodes.
        results=[None]*size; threads=[]
        def go(i): results[i]=(invoke_concurrent(ts[i],i,barrier) if size==5 else invoke(ts[i], 'server' if i%2==0 else 'worker',barrier))
        for i in range(size):
            th=threading.Thread(target=go,args=(i,)); th.start(); threads.append(th)
        for th in threads: th.join()
        for t,isores in zip(ts,results):
            t.update({'invoke_node':SERVER if t['node_key']=='server' else WORKER,'isolate':isores,'t0':isores.get('events',{}).get('T0'),'t1':isores.get('events',{}).get('T1'),'api_ack':isores.get('events',{}).get('T1')})
            deadline=time.monotonic()+12
            while time.monotonic()<deadline:
                t['probe_events']=current_probe_events(t); red=[e for e in t['probe_events'] if e.get('result')=='echo' and (e.get('response') or '').startswith('HYDRANET:')]
                if len(red)>=10: break
                time.sleep(.15)
            t['post_redirected_successes']=len(red); t['first_redirect_response']=red[0] if red else None
            if red:
                t['first_redirect_id']=red[0].get('id'); t['t7']=red[0].get('completed',red[0].get('ts')); t['first_redirect_source_port']=red[0].get('sport')
            t['agent_import_events_by_node']=agent_imports_on_both_nodes(t['t0']) if t.get('t0') else {}
            t['agent_import_events']=t['agent_import_events_by_node'].get(t['node_key'],[])
            finish_identity(t); t['identity_unchanged']=t.get('identity')==t.get('identity_after')
            t['api_ack_ms']=rel_ms(t.get('t0'),t.get('t1'))
            t['policy_import_ms']=rel_ms(t.get('t0'),(t.get('agent_import_events') or [None])[0])
            t['bpf_reload_ms']=None
            t['t4']=None
            if red:
                mf=ROOT/'raw'/f'monitor-{t["node_key"]}.jsonl'
                for line in mf.read_text(errors='replace').splitlines() if mf.exists() else []:
                    try: ev=json.loads(line)
                    except: continue
                    sm=ev.get('summary',{}); l4=sm.get('l4',{}); ip=sm.get('ipv4','')
                    if ev.get('observationPoint','').lower()=='to-proxy' and str(l4.get('src',''))==str(t.get('first_redirect_source_port')) and t['ip'] in str(ip):
                        t['t4']=ev.get('_host_received'); break
            t['first_redirection_ms']=rel_ms(t.get('t0'),t.get('t4'))
            t['receiver_response_ms']=rel_ms(t.get('t0'),t.get('t7'))
            try:
                pp=json.loads(kub('-n',TNS,'get','pod',t['name'],'-o','json').stdout)
                t['uuid_after']=pp['metadata'].get('labels',{}).get('hydranet.io/pod-id'); t['uid_after']=pp['metadata']['uid']
                t['uuid_unchanged']=t['uuid_after']==t['uuid'] and t['uid_after']==t['uid']
            except: t['uuid_unchanged']=False
            t['result']='success' if red else ('isolate_failed' if not isores.get('success') else 'no_redirect_response')
        # Validate all selector values and preserve one snapshot per batch.
        policy=kubjson('get','ccnp','hydranet-isolation','-o','json')
        vals=[]
        for req in policy['spec']['endpointSelector']['matchExpressions']:
            if req['key']=='hydranet.io/pod-id': vals=req['values']
        wanted=[t['uuid'] for t in ts]
        batch={'batch':b,'size':size,'barrier':barrier,'targets':[{'pod':t['name'],'uuid':t['uuid'],'identity':t['identity'],'success':t['result']} for t in ts],'all_uuids_in_selector':all(x in vals for x in wanted),'selector_duplicate_count':len(vals)-len(set(vals)),'resource_version':policy['metadata']['resourceVersion'],'selector_count':len(vals),'individual_isolate':results}
        (ROOT/'raw'/f'concurrent-{size}-batch-{b:02d}.json').write_text(json.dumps(batch,indent=2)+'\n')
        for t,ires in zip(ts,results):
            t['selector_included']=t['uuid'] in vals; t['result']='success' if t['post_redirected_successes']>=1 and t['selector_included'] else 'failed'
            t['selector_duplicate_count']=len(vals)-len(set(vals))
            ccnp=kub('get','ccnp','hydranet-isolation','-o','yaml',check=False)
            if ccnp.returncode==0: save('policy-snapshots/'+t['trial']+'.yaml',ccnp.stdout)
            records.append(t)
            kub('-n',TNS,'delete','pod',t['name'],'--wait=false',check=False)
            if size!=5: kub('-n',TNS,'delete','pod',ires.get('helper','missing'),'--wait=false',check=False)
        flush_outputs(); time.sleep(2)

def run_established():
    for i in range(1,6):
        if any(r.get('scenario')=='F-established-connection' and r.get('trial_no')==i for r in records): continue
        print(f'established {i}/5',flush=True)
        tid=f'F-established-{i:02d}-{uuid.uuid4().hex[:6]}'
        t=create_source(tid,'worker' if i%2 else 'server','bench-backend.hydranet-envoy-test.svc.cluster.local',mode='established',duration=0)
        # Keep the single connection open, establish bidirectional response before policy update.
        deadline=time.monotonic()+15; ready=False
        while time.monotonic()<deadline:
            log=pod_logs(t['name'])
            if '"event": "persistent"' in log or '"event":"persistent"' in log: ready=True; break
            time.sleep(.15)
        t['persistent_baseline']=ready
        # The target's probe keeps one socket open and also creates a fresh TCP connection once per second.
        # Both flows use the same target Pod identity so Isolate() affects them together.
        iso=invoke(t,t['node_key']); t.update({'scenario':'F-established-connection','trial_no':i,'t0':iso.get('events',{}).get('T0'),'t1':iso.get('events',{}).get('T1'),'isolate':iso})
        time.sleep(4); t['persistent_after']=pod_logs(t['name'])
        t['persistent_continued']=t['persistent_after'].count('"event": "persistent"')>t['persistent_baseline']
        finish_identity(t)
        try:
            after=json.loads(kub('-n',TNS,'get','pod',t['name'],'-o','json').stdout)
            t['uuid_after']=after['metadata'].get('labels',{}).get('hydranet.io/pod-id')
            t['uid_after']=after['metadata']['uid']
            t['uuid_unchanged']=t['uuid_after']==t['uuid'] and t['uid_after']==t['uid']
        except Exception: t['uuid_unchanged']=False
        t['identity_unchanged']=t.get('identity')==t.get('identity_after')
        t['persistent_terminated']='persistent_error' in t['persistent_after']
        records.append(t); flush_outputs()
        save(f'probes/{t["name"]}.jsonl',t['persistent_after'])
        kub('-n',TNS,'delete','pod',t['name'],'--wait=false',check=False); kub('-n',TNS,'delete','pod',iso.get('helper','missing'),'--wait=false',check=False)

def main():
    existing=ROOT/'trial-measurements.json'
    if existing.exists():
        try: records.extend(json.loads(existing.read_text()))
        except Exception: pass
    sample_resources('idle-baseline')
    setup_controls()
    monitors=start_monitors()
    try:
        run_sequential_scenarios()
        sample_resources('after-sequential')
        run_concurrent(2,10); sample_resources('after-concurrent-2')
        run_concurrent(5,10); sample_resources('after-concurrent-5')
        # Remote invocation, target node is opposite invocation node.
        for src,invoke_node in [('worker','server'),('server','worker')]:
            dst='worker' if src=='server' else 'server'
            for i in range(1,6):
                trial=i+(0 if invoke_node=='server' else 5)
                if any(r.get('scenario')=='G-remote-invocation' and r.get('trial_no')==trial for r in records): continue
                print(f'remote invocation {invoke_node}->{src} {i}/5',flush=True)
                run_one('G-remote-invocation',trial,src, '10.52.0.179' if dst=='worker' else '10.52.1.10',NODES[dst],invoke_node=invoke_node)
        sample_resources('after-remote-invocation')
        run_established()
        sample_resources('post-benchmark-idle')
    finally: stop_monitors(monitors)
    flush_outputs()
    save('control-server.jsonl',kub('-n',TNS,'logs','control-server',check=False).stdout or '')
    save('control-worker.jsonl',kub('-n',TNS,'logs','control-worker',check=False).stdout or '')
    save('receiver-server.jsonl',kub('-n',NS,'logs','receiver-server',check=False).stdout or '')
    save('receiver-worker.jsonl',kub('-n',NS,'logs','receiver-worker',check=False).stdout or '')

if __name__=='__main__':
    try: main()
    except Exception as e:
        print(f'BENCHMARK_FATAL: {e}',file=sys.stderr,flush=True); raise
