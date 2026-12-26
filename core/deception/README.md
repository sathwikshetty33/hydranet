# Deception engine

Answers the traffic of isolated Pods with made-up responses, and records what they try.
One listener in every agent imitates all services. The engine never opens a connection,
so a request cannot reach the real service through it.

```
isolated Pod -> Cilium policy -> Envoy -> engine: PROXY v2 header -> profile of the destination -> protocol handler
```

## Switching it on

1. Write the profiles (below) and store them in the cluster. `k8s/deception/profiles.json`
   has some for the lab apps:

   ```bash
   kubectl -n hydranet-system create configmap hydranet-deception-profiles --from-file=k8s/deception/profiles.json
   ```

2. `kubectl -n hydranet-system set env ds/hydranet-agent DECEPTION_ENABLED=true`

The agents read the profiles at start-up; restart them after a change. An agent does not
start with an invalid profile.

| Variable | Default | Meaning |
|---|---|---|
| `DECEPTION_ENABLED` | `false` | |
| `DECEPTION_PROFILES_FILE` | none | in the DaemonSet: `/etc/hydranet/deception/profiles.json` |
| `DECEPTION_ADDR` | `:8080` | listener of the engine |
| `DECEPTION_SERVICE_NAMESPACE`, `_NAME`, `_PORT` | `hydranet-system`, `hydranet-deception`, `8080` | the Service that Envoy sends traffic to |
| `DECEPTION_MAX_CONNECTIONS` | `256` | per agent |
| `DECEPTION_MAX_CONNECTIONS_PER_SOURCE` | `32` | per agent and Pod |
| `DECEPTION_IDLE_TIMEOUT`, `DECEPTION_SESSION_TIMEOUT` | `60s`, `15m` | |

## Profiles

```json
[
  {
    "name": "orders",
    "service": "shop/orders",
    "protocol": "http",
    "settings": {
      "server": "nginx/1.27.0",
      "responses": [
        {"method": "GET", "path": "/health", "body": "ok"},
        {"path": "/api/orders/*", "status": 401, "headers": {"Content-Type": "application/json"}, "body": "{}"}
      ],
      "default": {"status": 404, "body": "not found"}
    }
  },
  {
    "name": "cache",
    "destinations": ["10.52.1.20:6379"],
    "protocol": "redis",
    "settings": {"values": {"session:1": "alice"}, "config": {"maxmemory": "0"}}
  },
  {
    "name": "db",
    "service": "shop/db",
    "port": "sql",
    "protocol": "postgres",
    "settings": {
      "database": "shop",
      "tables": {
        "users": {"columns": ["id int", "email", "created_at timestamp"], "rows": [["1", "ann@example.com", "2026-10-01 08:00:00"]]}
      }
    }
  }
]
```

- **`service`** is a Kubernetes Service as `namespace/name`. The engine follows its Pods, so
  a replaced Pod needs no change. Add `port`, the name of the port, if the Service has several.
- **`destinations`** are fixed addresses. For a Service these are its Pods and their port,
  because Cilium resolves the Service before the redirect.
- **`tls`** makes a service speak TLS: `{"cert_file": "...", "key_file": "..."}`. The DaemonSet
  mounts the Secret `hydranet-deception-tls` at `/etc/hydranet/deception-tls`. Make a
  certificate for the imitation, and do not use the one of the real service.

A destination without a profile is closed and recorded. Use made-up data only. Every field
is explained at the `Settings` type of its handler in `protocol_handlers/`.

| Protocol | Supported | Not supported |
|---|---|---|
| `http` | HTTP/1.x with keep-alive. Matches method and path; a final `*` matches every ending; the query is ignored | HTTP/2 |
| `redis` | RESP2 and RESP3, common string and key commands. Changes last for the session | other data types |
| `postgres`, `mysql` | password login, plain and prepared queries, transactions | writes, joins, grouping |

**Databases.** The handlers answer `SELECT` on one table from `tables`: columns, `*`,
`count(*)`, `LIMIT`, and conditions of the form `column = value` joined by `AND`. Other
conditions are ignored, so all rows are returned, and `ORDER BY` keeps the order of the profile.
The usual questions about the server also work, such as `\dt`, `SHOW TABLES` and `version()`.
Everything else is refused, as for a user that can only read. `queries` holds answers to exact
queries that need more. Column types are `text` (default), `int`, `numeric`, `timestamp` and
`bool`; an empty value is NULL, except in text.

## What is recorded

One line of JSON in the agent's log per connection:

```json
{"time":"...","pod":"shop/api-7d9f","source":"10.52.0.236:34838","destination":"10.52.1.132:5432","profile":"db","protocol":"postgres","outcome":"completed","duration_ms":4,"requests":2,"exchanges":[{"request":"login user=app database=app","outcome":"accepted"},{"request":"select id, name from users","outcome":"ok"}]}
```

Outcomes: `completed`, `timeout`, `unknown_destination`, `bad_metadata`, `over_limit`,
`handler_error`, `handler_panic`. Passwords, header and body contents, query parameter
values, Redis values and SQL string literals are left out. The first 50 requests of a
connection are kept, 200 bytes each.

`python3 tools/deception_report.py` collects the records of all agents and lists them by Pod;
`--html report.html` writes a web page. The kubelet keeps only the last log files, so send the
logs to your log store to keep more.

## The metadata from Envoy

Envoy sends a PROXY protocol v2 header ahead of the application's bytes, with the address
of the isolated Pod and the address it wanted to reach. Whoever can send such a header can
claim any address, so the engine only accepts it from Envoy. Envoy connects from the
internal Cilium address of each node (`CiliumInternalIP`). These addresses are part of the
Pod range, so trusting the Pod range would trust every Pod. The agent reads them from the
`CiliumNode` objects, and again when a new node appears.

## Adding a protocol

Write a package with `New(settings) (StreamHandler, error)` and add it to `protocols` in
`profiles.go`. The engine sets the deadlines and limits the connections, closes them, and
survives a panic. The handler limits what it reads and stores, and calls
`session.Observed` for every request, without secrets.

## Checked on a cluster

Kubernetes 1.34 and Cilium 1.20.5, on 2026-12-26.

**From detection to deception**, on one node with Tetragon 1.8.0 and the detector of #2 in
enforce mode. Public test tools (Atomic Red Team, Falco event-generator) ran in the backend of
the lab shop, while a probe in the same Pod read a product from the database twice a second.

- The first test, a shell that reads `/etc/passwd`, led to isolation. The probe got the
  made-up product 0.75 s after the test started. The start of the test setup had already
  raised the severity of the Pod, so this says little about the time in general.
- Afterwards the Pod got made-up answers from the database and the frontend, and DNS and
  internet access kept working. A Service without a profile was closed.
- The database Pod was replaced and got a new address. The isolated Pod got made-up answers
  again after about a second, and the worker, which was not isolated, the real ones.
- The agent used 41 MB, and no password was in its log.

**The engine alone**, on two nodes with an earlier version:

- Two isolated Pods, one per node, got only made-up answers. Other Pods reached the real service.
- A forged header was refused from a normal Pod. From an isolated Pod it went through
  Envoy, so the engine closed it as an unknown destination.
- Of 300 connections opened at once by one Pod, 64 were served (32 per agent). The other
  isolated Pod was still answered.
- An Envoy config from before the engine was upgraded in place.

**Clients** that worked against the engine directly: curl, redis-cli, redis-py, psql, psycopg 3,
asyncpg, mysql 9, PyMySQL, MySQL Connector and SQLAlchemy. The lab shop's backend ran on the
made-up PostgreSQL, and WordPress 6.8 showed its login page from the made-up MariaDB.

## Known limits

- TCP only. Port 53 is not redirected.
- The answers are fixed and writes are refused, so a careful attacker can notice them.
- The agents read the profiles and certificates only when they start.
