# Install the main instance on OpenShift

This installs the proxy on the cluster, in front of the cluster's own Quay,
with `deploy/cluster/` (Kustomize). Written for OpenShift 4.20.

> **Status.** These manifests render with Kustomize and pass the checks in CI,
> and the same image has run as the backup instance against Quay 3.12 with
> cluster nodes pulling through it. The cluster deployment itself, the sync
> CronJob and the monitoring objects have not yet been run on a live cluster.
> Go step by step and check each result.

```mermaid
flowchart LR
    s1["1 Images"] --> s2["2 Quay orgs<br/>and logins"] --> s3["3 Deploy"] --> s4["4 Verify"]
    s4 --> s5["5 Pull secret"] --> s6["6 IDMS"] --> s7["7 Sync job"] --> s8["8 Monitoring"]
```

## Before you start

| You need | Why |
|---|---|
| A registry that does **not** depend on the cluster registry, to hold the proxy image (for example the mirror registry) | The proxy must start even when the registry it fronts is down |
| One Quay org per version you serve, on the cluster registry | These are what the virtual repo resolves to |
| A Quay login that can read every one of those orgs | Nodes use it in the pull secret |
| A host name for the Route, chosen once | It goes into the IDMS; changing it later drains nodes |
| `oc` as cluster admin, `skopeo` | |

## 1. Images

Two images: the proxy and the tools image (sync job, skopeo, smoke test).
Either build them ([development guide](development.md#build)) or copy a
release from the GitHub container registry, once a release has been tagged:

```bash
VERSION=1.0.0
TARGET=mirror.example.com:8443/platform
skopeo copy --all --preserve-digests \
  docker://ghcr.io/nick-draper/quay-virtual-repos:$VERSION       docker://$TARGET/quay-virtual-repos:$VERSION
skopeo copy --all --preserve-digests \
  docker://ghcr.io/nick-draper/quay-virtual-repos-tools:$VERSION docker://$TARGET/quay-virtual-repos-tools:$VERSION
```

For a disconnected site, `skopeo copy` to an `oci-archive:` file on a
connected host, carry the files across with their `sha256sum`, and copy them
into your registry from there.

## 2. Quay orgs and logins

Create the orgs, then give one account read access to all of them.
`scripts/quay-all-orgs-setup.sh` does the second part for every org through
the Quay API (it needs only bash and curl):

```bash
QUAY=https://quay.apps.example.com TOKEN='an OAuth token' \
  scripts/quay-all-orgs-setup.sh READ_USER WRITE_USER
```

Now **prove the read login against the registry itself**, not the proxy (the
proxy's login check accepts anything):

```bash
podman login quay.apps.example.com -u READ_USER
skopeo inspect docker://quay.apps.example.com/redhat-operators-4.20/SOME/REPO@sha256:DIGEST
```

## 3. Deploy

Set your values. Either edit the three files below, or leave `deploy/` alone
and use an overlay like [`examples/kustomize-overlay`](../examples/kustomize-overlay/).

| File | Set |
|---|---|
| `deploy/cluster/config.json` | `upstream` (your Quay URL) and the `virtualRepos` map |
| `deploy/cluster/quay-virtual-repos-route.yaml` | `spec.host` |
| `deploy/cluster/kustomization.yaml` | `images:` to where you put the proxy image, exact tag |

Check the config, create the namespace and the pull secret for the proxy's
own image, then apply:

```bash
quay-virtual-repos --check-config --config deploy/cluster/config.json   # or run it from the image

oc apply -f deploy/cluster/quay-virtual-repos-namespace.yaml
oc create secret docker-registry mirror-registry-pull -n quay-virtual-repos \
  --docker-server=mirror.example.com:8443 \
  --docker-username='REPLACE' --docker-password='REPLACE'

oc kustomize deploy/cluster | less          # read what will be applied
oc apply -k deploy/cluster
oc rollout status -n quay-virtual-repos deployment/quay-virtual-repos
```

What gets created: Namespace, ServiceAccount, ConfigMap (config and trusted
CA bundle), Deployment (3 pods on 3 different nodes), Service, Route,
PodDisruptionBudget, HorizontalPodAutoscaler (3 to 6) and NetworkPolicy.

## 4. Verify

```bash
oc get pods -n quay-virtual-repos -o wide          # 3 Running and Ready, on 3 nodes

# 401 with a Basic challenge = the proxy is answering through the Route
curl -sI https://registry.apps.example.com/v2/ | grep -iE '^HTTP|www-authenticate'

# a real lookup through the virtual path
skopeo inspect --creds 'READ_USER:PASSWORD' \
  docker://registry.apps.example.com/redhat-operators/SOME/REPO@sha256:DIGEST

# one "request" line per call, with "result":"hit" and the org that served it
oc logs -n quay-virtual-repos deploy/quay-virtual-repos --tail=20 | grep '"msg":"request"'
```

Pods that stay not-ready mean `/readyz` cannot reach the registry: check
`upstream` in the config and that the pods trust the registry's certificate.

For a fuller test, run the functional smoke test from the tools pod:

```bash
oc apply -n quay-virtual-repos -f deploy/tools/quay-virtual-repos-tools-pod.yaml
oc rsh -n quay-virtual-repos quay-virtual-repos-tools      # then: vrepo-smoke (see test/functional/smoke.sh)
oc delete pod -n quay-virtual-repos quay-virtual-repos-tools
```

## 5. Pull secret

Nodes need a login for the proxy's host. A pull secret entry is matched on
host and port, so the Route host needs its own entry (and so does the backup
instance, `mirror.example.com:8444`, if you run one):

```bash
oc get secret/pull-secret -n openshift-config \
  --template='{{index .data ".dockerconfigjson" | base64decode}}' > pull-secret.json
oc registry login --registry=registry.apps.example.com \
  --auth-basic='READ_USER:PASSWORD' --to=pull-secret.json
oc set data secret/pull-secret -n openshift-config \
  --from-file=.dockerconfigjson=pull-secret.json
```

Keep a copy of the original file first. The change rolls out to the nodes
without a reboot.

## 6. IDMS

Edit `deploy/idms/redhat-operators-virtual-repos-image-digest-mirror-set.yaml`:
your two host names, one entry per source path your mirrored operators use,
and delete the third line of each source if you have no existing registry to
keep as a safety net.

Read this before applying:

- Creating an IDMS, or **adding** mirrors to an existing source, does not
  drain nodes on OpenShift 4.20 (each node reloads CRI-O, one at a time).
- **Removing or changing** a mirror or a source, or deleting an IDMS, drains
  every node.
- If another IDMS already lists the same source, the mirror lists are merged
  and the order across objects is not yours to choose. To control the order,
  add the proxy lines to that existing object instead of creating a second.
- The mirror paths must name the virtual repo, never a real org.

```bash
oc apply -f deploy/idms/redhat-operators-virtual-repos-image-digest-mirror-set.yaml
oc get mcp -w                # wait for UPDATED=True on every pool
```

Then pull an image by its source name on a node, or start a pod that uses
one, and look for the `request` line in the proxy log.

## 7. Sync job (only with a backup registry)

```bash
oc create secret generic quay-virtual-repos-sync-credentials -n quay-virtual-repos \
  --from-literal=source-username='REPLACE' --from-literal=source-password='REPLACE' \
  --from-literal=dest-username='REPLACE'   --from-literal=dest-password='REPLACE'
```

Set `SYNC_SOURCE`, `SYNC_DEST` and the image location in `deploy/sync/`, then:

```bash
oc apply -k deploy/sync
oc create job -n quay-virtual-repos --from=cronjob/quay-virtual-repos-sync sync-first
oc logs -n quay-virtual-repos -f job/sync-first
```

Details and exit codes: [sync](sync.md).

## 8. Monitoring

Needs user workload monitoring.

```bash
oc apply -f deploy/monitoring/quay-virtual-repos-service-monitor.yaml
oc apply -f deploy/monitoring/quay-virtual-repos-prometheus-rule.yaml
```

Backup instance scrape and the Perses dashboard are optional; see
[monitoring](monitoring.md).

## Remove

```bash
oc delete -k deploy/sync
oc delete -k deploy/cluster
```

Leave the IDMS in place unless you plan a node drain: deleting it, or removing
lines from it, drains every node. With the proxy gone, nodes simply move on to
the next mirror in each list.
