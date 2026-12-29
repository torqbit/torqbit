# Data directory and sign-in

Without a data directory, Torqbit stores no findings and has no web interface. Set one with `--data-dir`, `TORQBIT_DATA_DIR` or `server.data_dir`. The Helm chart sets it to `/var/lib/torqbit`.

## What is in it

| File | Content |
|---|---|
| `torqbit.db` (and `-wal`, `-shm`) | SQLite database: resources with their tags and costs, findings, daily metric values of the last 30 days, rule switches, and hashes of the admin password, sessions and API tokens |
| `torqbit-demo.db` | The same for `--demo` |
| `admin-password` | Only when Torqbit had to generate the password |

- Credentials of your clouds and other sources are never stored, and neither are prompts.
- The files can be read only by the user who runs Torqbit.
- Use a local disk or a block volume, not NFS, and only one replica.
- **Back up** with Torqbit stopped, by copying the directory. Losing it loses snoozed and muted findings, rule switches and API tokens. The findings themselves come back with the next scan.
- **Upgrades** update the database at startup. An older version refuses to open a newer database.
- **Start over** by stopping Torqbit and deleting the directory.

## The admin password

There is one admin account. Torqbit takes its password, of at least 12 characters, from one of these:

1. `TORQBIT_ADMIN_PASSWORD`
2. the file in `TORQBIT_ADMIN_PASSWORD_FILE` or `server.admin_password_file`
3. otherwise, it generates one in `<data directory>/admin-password` and logs only that path

Setting both 1 and 2 is an error. To change the password, change the source and restart. This signs everyone out; API tokens keep working until you delete them.

A session lasts 12 hours, or until you sign out. After 10 failed attempts a client has to wait, up to 15 minutes. Behind a proxy, all clients count as one.

## API tokens

Create a token on the **API tokens** page. It is shown once and stored as a hash. Scripts send it as a bearer token:

```bash
curl -H "Authorization: Bearer $TORQBIT_TOKEN" http://127.0.0.1:8081/api/v1/findings
```

A token can do everything the admin can, except manage tokens. The API is described in [`api/openapi.yaml`](../api/openapi.yaml).

## Network

| Port | Serves | Sign-in |
|---|---|---|
| 8080 | AI gateway | Team keys |
| 8081 | Web interface and API, on `127.0.0.1` unless `server.listen` says otherwise | Required, except for the health check |
| 9090 | `/metrics`, `/healthz` | None. Metrics contain team and model names, but no resource names |

While the web interface is on, `:9090/torqbit/v1/audit` is off, because it has no sign-in.

Torqbit speaks plain HTTP. To use the web interface from other machines, put a proxy with TLS in front of it. The proxy has to set `X-Forwarded-Proto: https`, so that the session cookie is marked as secure.

## In Kubernetes

```bash
kubectl -n torqbit create secret generic torqbit-admin-password --from-literal=password='<at least 12 characters>'
```

```yaml
ui:
  adminSecret:
    name: torqbit-admin-password
persistence:
  enabled: true
ingress:                      # optional, off by default
  enabled: true
  className: nginx
  host: torqbit.example.com
  tls:
    - secretName: torqbit-tls
      hosts: [torqbit.example.com]
```

- Without `ui.adminSecret.name`, the chart creates a Secret with a random password, and `helm install` prints how to read it. `helm upgrade` keeps it. Tools that only render the chart, such as Argo CD, would create a new password each time, so name your own Secret there.
- Do not put `TORQBIT_ADMIN_PASSWORD` in `existingSecret` as well: two passwords are an error.
- After you change the Secret, restart the pod: `kubectl -n torqbit rollout restart deploy/torqbit`.
- Without `persistence.enabled`, the data is lost when the pod is replaced.
- `ui.enabled: false` turns the web interface and the findings history off. More than one replica needs this.
- An enterprise license, if you have one, goes in a Secret named by `license.secret.name`.
