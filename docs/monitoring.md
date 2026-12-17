# Monitoring

- [Call log](#call-log)
- [Metrics](#metrics-admin-port)
- [Alerts](#alerts)
- [Dashboard](#dashboard-perses)
- [Useful queries](#useful-queries)

## Call log

Every call to the registry port writes one JSON line named `request`
(`oc logs deploy/quay-virtual-repos`, or `journalctl -u quay-virtual-repos`
on the mirror registry host):

```json
{"level":"INFO","msg":"request","proxy":"main","kind":"manifest","result":"not_found","status":404,
 "method":"GET","virtual":"redhat-operators","repo":"rhel9/postgresql-15","ref":"sha256:...",
 "tried":1,"bytes":0,"ms":41,"client":"10.128.2.1","agent":"cri-o/1.33"}
```

| Field | Meaning |
|---|---|
| `proxy` | which instance wrote the line: `main` (registry.apps, first IDMS mirror) or `backup` (mirror registry host, second IDMS mirror). Set with `--instance-name` |
| `kind` | `manifest`, `blob`, `tags`, `ping`, `other` |
| `result` | `hit`, `not_found`, `auth`, `upstream_error`, `shed`, `read_only`, `bad_request`, `aborted` |
| `org` | the Quay org that served a hit |
| `tried` | how many orgs were asked |
| `bytes`, `ms` | body bytes sent and time to the last byte |

A fallback shows as a `not_found` or `upstream_error` manifest line on `main`
followed by a `hit` for the same `repo` and `ref` on `backup`. When the main
instance is unreachable there is no line on `main` at all; any manifest line
on `backup` means a node fell back.

The proxy sees single requests, not whole pulls. An image pull is one or two
manifest requests and then its layers in parallel, so "pull time" is read as
manifest time (health of the lookup) and layer time and throughput (transfer).

## Metrics (admin port)

Every series carries `proxy="<instance name>"`.


| Metric | Use |
|---|---|
| `quay_virtual_repos_results_total{virtual,kind,result}` | outcome of every client call: hit, not_found, auth, upstream_error, shed, read_only, bad_request, aborted |
| `quay_virtual_repos_upstream_total{virtual,org,kind,result}` | which org served each pull; `result` is hit, miss, auth_denied or error |
| `quay_virtual_repos_requests_total{kind,code}` | client responses by status |
| `quay_virtual_repos_request_duration_seconds{kind}` | histogram, including streamed layers |
| `quay_virtual_repos_in_flight_requests`, `quay_virtual_repos_response_bytes_total` | load |
| `quay_virtual_repos_aborted_total{kind}` | responses cut off mid-body |
| `quay_virtual_repos_events_total{event}` | `shed`, `token_retry` |
| `quay_virtual_repos_config_reload_failures_total`, `..._last_reload_success_timestamp_seconds` | config health |
| `quay_virtual_repos_build_info{version}` | running version |

Scraping needs user workload monitoring on the cluster. The ServiceMonitor
and alert rules for the main instance are the Kustomize component
`deploy/cluster/components/monitoring/`, which `deploy/cluster/overlays/main`
includes. To see the backup instance on the
same dashboard, apply `deploy/monitoring/backup/` after putting the mirror
registry host's IP address into the Endpoints file.

## Alerts

The PrometheusRule in `deploy/cluster/components/monitoring/`:

| Alert | Fires when |
|---|---|
| `RegistryProxyNoReadyPods` | no proxy pod is ready |
| `RegistryProxyDegraded` | fewer than two proxy pods are ready |
| `RegistryProxyUpstreamErrors` | the cluster registry is returning errors to the proxy |
| `RegistryProxyServerErrors` | more than 5% of responses are 5xx |
| `RegistryProxySheddingLoad` | the in-flight limit was hit and pulls were refused |
| `RegistryProxyConfigRejected` | a config change was rejected (the last good one is still serving) |
| `RegistrySyncFailed` | a sync run failed, including a tag mismatch |
| `RegistrySyncStale` | no successful sync for 8 days |

## Dashboard (Perses)

`deploy/monitoring/perses/` has a `PersesDatasource` (Thanos Querier) and a
`PersesDashboard` with eleven panels: lookups by mirror, fallback share, images
the main registry did not have, lookups that fell through to the third mirror, outcomes, manifest and layer p50/p95,
throughput, in-flight, errors, hits by org. It needs the Cluster Observability
Operator with Perses enabled. Apply the dashboard variant that matches
`oc api-resources --api-group=perses.dev`. The backup only appears on it once
`deploy/monitoring/backup/` is applied. These manifests have not been run on
a cluster yet.

## Useful queries

Which org served pulls in the last week (is an old version still in use?):

```promql
sum by (org) (increase(quay_virtual_repos_upstream_total{virtual="redhat-operators",result="hit"}[7d]))
```

Share of image lookups served by the backup instance (how often nodes fall
back):

```promql
sum(rate(quay_virtual_repos_results_total{proxy="backup",kind="manifest",result="hit"}[1h]))
/
sum(rate(quay_virtual_repos_results_total{kind="manifest",result="hit"}[1h]))
```

Layer download time, 95th percentile:

```promql
histogram_quantile(0.95, sum by (le, proxy) (rate(quay_virtual_repos_request_duration_seconds_bucket{kind="blob"}[5m])))
```
