# Configuration

- [The config file](#the-config-file)
- [How names resolve](#how-names-resolve)
- [Flags and environment variables](#flags-and-environment-variables)
- [Logins and permissions](#logins-and-permissions)

## The config file

`config.json` (ConfigMap `quay-virtual-repos-config` on the cluster,
`/etc/quay-virtual-repos/config.json` on a podman host):

| Field | Meaning |
|---|---|
| `upstream` | Registry base URL, `https://host[:port]` |
| `virtualRepos` | Virtual namespace → ordered list of Quay orgs. Longest prefix wins. |
| `streamBlobs` | `true`: proxy streams layers. `false`: relay redirects to external object storage. |
| `allowAnonymous` | Let clients pull without credentials; the proxy then uses `QUAY_VREPOS_QUAY_USERNAME`/`_PASSWORD`. |
| `passThrough` | `true`: a name that matches no virtual repo is fetched from the same path in the registry, so one host name serves virtual repos and plain orgs. Default `false`: such names get 404. See [Plain orgs through the same host](#plain-orgs-through-the-same-host). |

The proxy polls the file every 10 seconds and reloads it when it changes. A
broken file is logged once,
counted in `quay_virtual_repos_config_reload_failures_total`, and ignored: the last
good config keeps serving. Check a file before rolling it out:

```bash
quay-virtual-repos --check-config --config config.json
```

Rules the file must pass (a file that fails is rejected and the last good one
keeps serving):

- `upstream` is `https://host[:port]` with no path, query or login in it.
  (`http://` is accepted for tests.)
- Every org name is a valid Quay organisation name.
- An org is not listed twice in one virtual repo.

Examples are in [`docs/examples/`](examples/).

## How names resolve

The first path segments of the pulled name are matched against the virtual
repo names; the **longest** match wins. The matched part is replaced by each
org in turn, in the order listed.

With this config:

```json
{
  "upstream": "https://quay.apps.example.com",
  "virtualRepos": {
    "redhat-operators": ["redhat-operators-4.21", "redhat-operators-4.20"],
    "redhat-operators/openshift-pipelines": ["pipelines-1-20", "pipelines-1-19"]
  },
  "streamBlobs": true,
  "allowAnonymous": false
}
```

| Pulled through the proxy | Looked up in Quay, in this order |
|---|---|
| `redhat-operators/rhel9/postgresql-15` | `redhat-operators-4.21/rhel9/postgresql-15`, `redhat-operators-4.20/rhel9/postgresql-15` |
| `redhat-operators/openshift-pipelines/controller-rhel9` | `pipelines-1-20/controller-rhel9`, `pipelines-1-19/controller-rhel9` |
| `something-else/app` | 404: no virtual repo matches (with `passThrough: true`: `something-else/app`) |

- **Digests**: the first org that has the digest serves it. The location is
  remembered, so the layers that follow go straight to that org.
- **Tags**: the first org that has the tag wins. List the newest version
  first.
- **Tag list**: merged across all orgs.

### Plain orgs through the same host

With `"passThrough": true`, a name under no virtual repo is looked up at the
same path in the registry, so clients use one host name for everything:

| Pulled through the proxy | Looked up in Quay |
|---|---|
| `redhat-operators/rhel9/postgresql-15` | the virtual repo's orgs, as above |
| `team-ai/models/server` | `team-ai/models/server` |

- Virtual repos always come first. A real org with the same name as a
  virtual repo key is only reachable through that virtual repo.
- The caller's own login is passed on, exactly as for virtual repos, so
  nothing becomes readable that the caller could not already pull from
  Quay. With `allowAnonymous: true` as well, anyone who can reach the proxy
  can pull every org the proxy's own account can read.
- Logs and metrics show these requests with an empty `virtual` label
  (`virtual=""`). The `org` label names the Quay org once Quay has served
  something from it, and is empty for a name Quay did not serve, so a
  made-up name cannot add a metric series.
- A sync tool that takes its orgs from this file (such as quay-registry-sync)
  does not see plain orgs. Add them to its own org list if they must also be
  copied to a second registry, or a backup proxy in front of that registry
  will answer 404 for them.

## Flags and environment variables

Every flag has an environment variable; the flag wins when both are set.

| Flag | Environment | Default | |
|---|---|---|---|
| `--listen` | `QUAY_VREPOS_LISTEN` | `:8080` | registry port (clients) |
| `--admin-listen` | `QUAY_VREPOS_ADMIN_LISTEN` | `:8081` | `/metrics`, `/healthz`, `/readyz`; never put this on a Route |
| `--config` | `QUAY_VREPOS_CONFIG` | `/etc/quay-virtual-repos/config.json` | |
| `--tls-cert`, `--tls-key` | `QUAY_VREPOS_TLS_CERT`, `_TLS_KEY` | none | serve HTTPS directly; a renewed file is picked up within a minute |
| `--ca-file` | `QUAY_VREPOS_CA_FILE` | none | extra CAs for the upstream |
| `--max-in-flight` | `QUAY_VREPOS_MAX_IN_FLIGHT` | `1024` | concurrent registry requests before 503 |
| `--stream-idle-timeout` | `QUAY_VREPOS_STREAM_IDLE_TIMEOUT` | `2m` | |
| `--drain-delay` | `QUAY_VREPOS_DRAIN_DELAY` | `5s` | not-ready time before listeners close on SIGTERM |
| `--shutdown-grace` | `QUAY_VREPOS_SHUTDOWN_GRACE` | `100s` | wait for running downloads on SIGTERM |
| `--instance-name` | `QUAY_VREPOS_INSTANCE_NAME` | `main` | added to every log line and metric as the `proxy` label |
| `--log-level` | `QUAY_VREPOS_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. Every request is one `info` line, so `warn` leaves only problems |
| `--check-config`, `--version` | | | validate files and exit; print version |

`/readyz` asks the upstream registry every time, so "ready" means the registry
answers now.

## Logins and permissions

- The proxy answers the `/v2/` ping with a Basic challenge, so the client
  sends its login on every request. The proxy exchanges that login at the
  registry's token endpoint for a pull token scoped to one repository.
- The ping checks the login with Quay. `podman login` against the proxy
  asks Quay's token endpoint and fails for a wrong username or password. It
  does not check permissions: an account that Quay knows logs in even if it
  cannot read a single org.
- A wrong password is answered with 401 after one request to Quay, and the
  refusal is remembered for 10 seconds. Quay counts failed password logins
  per account and refuses every password login for that account for a time
  that grows with each failure, so an application token or a robot token is
  the better login for a pull secret
  ([the kinds of Quay secret](quay-setup.md#which-quay-secret-goes-where)).
- A pull secret is matched on host and port, so the proxy and the registry
  behind it need separate entries even on the same host.
- The login must be able to read every org listed in `config.json`.
  [Quay team setup](quay-setup.md) explains why and has the script that sets
  it up.
- `allowAnonymous: true` lets clients pull with no login; the proxy then uses
  its own account (`QUAY_VREPOS_QUAY_USERNAME`, `QUAY_VREPOS_QUAY_PASSWORD`).
  Anyone who can reach the proxy can then pull everything that account can
  read. Leave it `false` unless that is what you want.
