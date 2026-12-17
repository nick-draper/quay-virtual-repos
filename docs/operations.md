# Operations

- [Add or retire a version](#version-lifecycle-example-pipelines-119--120)
- [Change the config](#change-the-config)
- [Things to know](#things-to-know)
- [Troubleshooting](#troubleshooting)
- [Upgrade the proxy](#upgrade-the-proxy)

## Version lifecycle (example: Pipelines 1.19 → 1.20)

```mermaid
flowchart LR
    A["1. Mirror<br/>new org on both registries"] --> B["2. Publish<br/>add org to the front<br/>of both configs"]
    B --> C["3. Sync<br/>run the job by hand"]
    C --> D["4. Upgrade<br/>the operator"]
    D --> E["5. Retire<br/>remove old org<br/>from both configs"]
    E --> F["6. Soak<br/>watch the metric"]
    F --> G["7. Delete<br/>the old org"]
```

| Step | Action | Nodes touched? |
|---|---|---|
| 1. Mirror | Create org `pipelines-1-20` on **both** registries with the read team, then `oc-mirror` 1.20 into the cluster registry | No |
| 2. Publish | Add `"pipelines-1-20"` to the **front** of the list in **both** `config.json` files | No |
| 3. Sync | Run the sync job by hand (the schedule is weekly); check its summary shows `failed: 0` | No |
| 4. Upgrade | CatalogSource → the 1.20 catalog (point it directly at a registry tag), Subscription → `pipelines-1.20`, approve the InstallPlan | No |
| 5. Retire (soft) | Remove `"pipelines-1-19"` from both `config.json` files. Reversible. | No |
| 6. Soak | Restart operator pods, run a PipelineRun, watch the metric below and pull events | No |
| 7. Delete | Delete the org `pipelines-1-19` on both registries | No |

Is 1.19 still in use? Before step 5:

```promql
sum by (org) (increase(quay_virtual_repos_upstream_total{virtual="redhat-operators",result="hit"}[7d]))
```

## Change the config

| Instance | How | Takes effect |
|---|---|---|
| Main | edit the overlay's `config.json` (`deploy/cluster/overlays/main/generators/workload/config-map/config.json`), then `oc apply -k deploy/cluster/overlays/main` | within about two minutes (kubelet refresh plus the 10 second poll); pods do not restart |
| Backup | edit `/etc/quay-virtual-repos/config.json` on the host | within 10 seconds; no restart |

Check the file first: `quay-virtual-repos --check-config --config config.json`.
A file that fails validation is ignored, logged once and counted in
`quay_virtual_repos_config_reload_failures_total`; the
`RegistryProxyConfigRejected` alert fires.

## Things to know

- **`podman login` to the proxy accepts any username and password.** The proxy
  only checks that a login was sent; Quay checks it on the first real pull.
  Prove a login against the registry behind the proxy first, then use the same
  one for the proxy host in the pull secret.
- A pull secret is matched on host and port, so the proxy and the registry
  behind it are separate entries even on the same host.
- The login a node uses must be able to read every org listed in
  `config.json`. Quay answers "not found" for an org the login cannot read,
  so a missing permission looks like a missing image.
  `deploy/quay-setup/quay-all-orgs-setup.sh` creates a `readers` and a `writers` team
  with default permissions in each org through the Quay API.
- All workloads set both the pod-level and the container-level
  `securityContext` (`runAsNonRoot`, `seccompProfile: RuntimeDefault`). On
  OpenShift a pod created directly by a cluster admin can be matched to an SCC
  that fills an empty pod-level seccomp field with `Unconfined`, which then
  violates the baseline Pod Security profile.
- IDMS changes on OpenShift 4.20: adding a source or adding mirrors to a
  source does not drain nodes; removing or changing one does. Choose the
  proxy host names once.

## Troubleshooting

Start with the `request` log lines (see [monitoring](monitoring.md#call-log)):
`oc logs -n quay-virtual-repos deploy/quay-virtual-repos` on the cluster,
`journalctl -u quay-virtual-repos` on the mirror registry host.

| Symptom | Likely cause | What to check |
|---|---|---|
| `manifest unknown` / 404, but the image is in Quay | the login cannot read that org (Quay reports "not found", not "forbidden") | pull the same image straight from the registry with the same login; add the account to the org's read team |
| 404 for everything under a virtual repo | the org is not in `config.json`, or the path after the virtual name does not match the repository path in the org | `--check-config` output; the `tried` field in the log line |
| `podman login` works on the proxy but pulls fail with 401 | the ping accepts any login; the real login is wrong | `podman login` against the registry behind the proxy |
| 401 on every pull from nodes | no pull secret entry for the proxy's host and port | the global pull secret needs an entry for exactly the host:port in the IDMS |
| 502 | the registry is unreachable or erroring | `/readyz` on the admin port; the registry itself |
| 503 with `Retry-After` | in-flight limit reached | `quay_virtual_repos_in_flight_requests`; raise `--max-in-flight` or add pods |
| x509 errors in the proxy log | the proxy does not trust the registry's CA | `--ca-file`, or on the cluster the `trusted-ca-config-map` ConfigMap |
| Nodes report x509 errors for the proxy | the nodes do not trust the Route or host certificate | the certificate must chain to a CA the nodes trust for image pulls |
| Layers fail, manifests work | nodes or proxy cannot reach object storage | keep `streamBlobs: true` so only the proxy needs to reach storage |
| PodSecurity warning about `Unconfined` seccomp | a pod created directly by a cluster admin picked up an SCC default | all shipped workloads set the pod-level `securityContext`; do the same for your own test pods |
| A config change did nothing | the new file failed validation | `quay_virtual_repos_config_reload_failures_total` and the WARN line in the log |

Useful commands:

```bash
# what does the proxy think it is serving?
oc exec -n quay-virtual-repos deploy/quay-virtual-repos -- \
  quay-virtual-repos --check-config --config /etc/quay-virtual-repos/config.json

# pull through the proxy by hand, the way a node would
skopeo inspect --creds 'USER:PASSWORD' \
  docker://registry.apps.example.com/redhat-operators/REPO@sha256:DIGEST

# full functional test of a deployed instance against its real registry
oc apply -n quay-virtual-repos -f deploy/tools/quay-virtual-repos-tools-pod.yaml
oc rsh -n quay-virtual-repos quay-virtual-repos-tools     # then run: vrepo-smoke
```

## Upgrade the proxy

1. Build or pull the new image version and copy it to the registry the
   instances pull from.
2. Main: change `newTag` in the overlay's `kustomization.yaml` and apply. The rollout is one
   pod at a time (`maxUnavailable: 0`), and each pod waits for running
   downloads before it stops.
3. Backup: change `IMAGE` in `/etc/sysconfig/quay-virtual-repos`, pull the
   image, `systemctl restart quay-virtual-repos`. Nodes that were using it
   retry against the main instance.
4. Check `quay_virtual_repos_build_info` shows the new version on both.
