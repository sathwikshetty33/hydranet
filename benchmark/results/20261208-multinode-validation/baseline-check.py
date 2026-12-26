import socket, json, time
checks = {
 'same-node-pod': ('10.52.0.142',8080),
 'cross-node-pod': ('10.52.1.106',8080),
 'receiver-service': ('hydranet-test-receiver.hydranet-envoy-test.svc.cluster.local',8080),
 'cluster-dns': ('kubernetes.default.svc.cluster.local',443),
 'external-tcp': ('1.1.1.1',443),
}
for name, addr in checks.items():
 ok=0; errors=[]
 for i in range(5):
  try:
   with socket.create_connection(addr,timeout=3) as s:
    if name.startswith('same-node') or name.startswith('cross-node') or name.startswith('receiver'):
     p=f'{name}-{i}\n'.encode(); s.sendall(p); s.settimeout(3); r=s.recv(512)
     if r != p: raise RuntimeError('payload mismatch '+repr(r))
    ok+=1
  except Exception as e: errors.append(type(e).__name__+':'+str(e))
 print(json.dumps({'check':name,'passed':ok,'attempts':5,'errors':errors}),flush=True)
try:
 print(json.dumps({'check':'external-dns','result':socket.getaddrinfo('example.com',443,type=socket.SOCK_STREAM)}),flush=True)
except Exception as e: print(json.dumps({'check':'external-dns','error':repr(e)}),flush=True)
