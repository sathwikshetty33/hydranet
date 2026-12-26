import subprocess,time,datetime,json,sys
NS='hydranet-generalized-dns-test'
CIL='cilium-k7nzv'
manifest='tools/envoy-ppv2-experiment/generalized-dns-aware/candidate-a.yaml'
def run(args,timeout=15): return subprocess.run(args,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,timeout=timeout)
def rev():
 x=run(['kubectl','exec','-n','kube-system',CIL,'--','cilium-dbg','endpoint','get','1517','-o','json'])
 try:return json.loads(x.stdout)[0]['status']['policy']['realized']['policy-revision']
 except:return -1
def receiver_has(marker):
 x=run(['kubectl','-n',NS,'logs','deploy/envoy-receiver','--since=10m'])
 return marker.encode().hex() in x.stdout
for n in ['hydranet-generalized-dns-b-general','hydranet-generalized-dns-b-dns','hydranet-generalized-dns-c-dns5353']:
 run(['kubectl','delete','ccnp',n,'--ignore-not-found=true','--wait=true'])
rows=[]
for i in range(1,21):
 run(['kubectl','delete','ccnp','hydranet-generalized-dns-a','--ignore-not-found=true','--wait=true'])
 base=rev(); time.sleep(.2); base=rev(); t0=time.monotonic(); utc=datetime.datetime.now(datetime.timezone.utc).isoformat()
 x=run(['kubectl','apply','-f',manifest]); ack=time.monotonic();
 if x.returncode: print('APPLY_FAIL',i,x.stdout,flush=True); continue
 t_valid=None;t_rev=None
 deadline=time.monotonic()+20
 while time.monotonic()<deadline:
  y=run(['kubectl','get','ccnp','hydranet-generalized-dns-a','-o','json'])
  try:
   obj=json.loads(y.stdout); valid=any(c.get('type')=='Valid' and c.get('status')=='True' for c in obj.get('status',{}).get('conditions',[]))
  except: valid=False
  r=rev()
  if valid and r>base:
   t_valid=time.monotonic();t_rev=r;break
  time.sleep(.1)
 marker=f'LATENCY-TRIAL-{i:02d}'
 t_probe=None;probe_count=0
 while time.monotonic()<deadline and t_valid is not None:
  probe_count+=1
  p=run(['kubectl','exec','-n',NS,'source','--','python3','/test/client.py','tcp','10.42.0.165','8080',marker],timeout=4)
  if receiver_has(marker): t_probe=time.monotonic();break
  time.sleep(.1)
 row={'trial':i,'started_utc':utc,'api_ack_ms':round((ack-t0)*1000,1),'endpoint_policy_revision':t_rev,'endpoint_update_ms':round((t_valid-t0)*1000,1) if t_valid else None,'first_receiver_observation_ms':round((t_probe-t0)*1000,1) if t_probe else None,'probes':probe_count,'probe_output':p.stdout.strip()[-100:] if probe_count else ''}
 print(json.dumps(row),flush=True);rows.append(row)
 run(['kubectl','delete','ccnp','hydranet-generalized-dns-a','--wait=true'])
open('/tmp/hydranet_policy_latency.json','w').write(json.dumps(rows,indent=2))
