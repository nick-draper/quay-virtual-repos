# Monitoring

- [Call log](#call-log)
- [Metrics](#metrics-admin-port)
- [Alerts](#alerts)
- [Dashboard](#dashboard-perses)
- [Useful queries](#useful-queries)

## Call log

Every call to the registry port writes one JSON line named `request`
(`oc logs deploy/quay-virtual-repos`, or `journalctl -u quay-virtual-repos`
on a podman host):

```json
{"level":"INFO","msg":"request","proxy":"main","kind":"manifest","result":"not_found","status":404,
 "method":"GET","virtual":"redhat-operators","repo":"rhel9/postgresql-15","ref":"sha256:...",
 "tried":1,"bytes":0,"ms":41,"client":"10.128.2.1","agent":"cri-o/1.33"}
```

| Field | Meaning |
|---|---|
| `proxy` | the name of the instance that wrote the line, set with `--instance-name` (default `main`). It only matters when you run more than one |
| `kind` | `manifest`, `blob`, `tags`, `referrers`, `ping`, `other` |
| `result` | `hit`, `not_found`, `auth`, `upstream_error`, `shed`, `read_only`, `bad_request`, `aborted` |
| `org` | the Quay org that served a hit |
| `tried` | how many orgs were asked |
| `bytes`, `ms` | body bytes sent and time to the last byte |

The proxy sees single requests, not whole pulls. An image pull is one or two
manifest requests and then its layers in parallel, so there is no single
pull-time figure. Use manifest latency to judge the lookup, and layer latency
and throughput to judge the transfer.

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
| `quay_virtual_repos_events_total{event}` | `shed`, `token_retry`, `rate_limit_retry` (the registry answered 429 and the proxy asked again) |
| `quay_virtual_repos_config_reload_failures_total`, `..._last_reload_success_timestamp_seconds` | config health |
| `quay_virtual_repos_build_info{version}` | running version |

Scraping needs user workload monitoring on the cluster. The ServiceMonitor
and alert rules are the Kustomize component
`deploy/cluster/components/monitoring/`, which `deploy/cluster/overlays/main`
includes. On a podman host the same metrics are on the admin port (8445 by
default), which listens on the host itself only. Set `ADMIN_LISTEN=:8445` to
let a Prometheus on another host scrape it.

## Alerts

The PrometheusRule in `deploy/cluster/components/monitoring/`:

| Alert | Fires when |
|---|---|
| `QuayVirtualReposNoReadyPods` | no proxy pod is ready |
| `QuayVirtualReposDegraded` | fewer than two proxy pods are ready |
| `QuayVirtualReposUpstreamErrors` | the cluster registry is returning errors to the proxy |
| `QuayVirtualReposServerErrors` | more than 5% of responses are 5xx |
| `QuayVirtualReposSheddingLoad` | the in-flight limit was hit and pulls were refused |
| `QuayVirtualReposConfigRejected` | a config change was rejected (the last good one is still serving) |

## Dashboard (Perses)

`deploy/monitoring/perses/` has a `PersesDatasource` (Thanos Querier) and a
`PersesDashboard` with nine panels: lookups, images not found, outcomes,
manifest and layer p50/p95, throughput, in-flight, errors, hits by org. It needs the Cluster Observability
Operator with Perses enabled. Apply the dashboard variant that matches
`oc api-resources --api-group=perses.dev`. These manifests have not been run on
a cluster yet.

A dashboard of the same shape has loaded on a Cluster Observability Operator
that serves `perses.dev/v1alpha2`. If you change the layout, write
each panel reference as `#/spec/panels/NAME`, as these files do, also in the
v1alpha2 variant where the panels sit under `spec.config`. A reference written
`#/spec/config/panels/NAME` is refused with `is pointing to the void`.

## Useful queries

Which org served pulls in the last week (is an old version still in use?):

```promql
sum by (org) (increase(quay_virtual_repos_upstream_total{virtual="redhat-operators",result="hit"}[7d]))
```

Share of image lookups that no listed org could serve:

```promql
sum(rate(quay_virtual_repos_results_total{kind="manifest",result="not_found"}[1h]))
/
sum(rate(quay_virtual_repos_results_total{kind="manifest"}[1h]))
```

Layer download time, 95th percentile:

```promql
histogram_quantile(0.95, sum by (le, proxy) (rate(quay_virtual_repos_request_duration_seconds_bucket{kind="blob"}[5m])))
```
