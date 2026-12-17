# Install the main instance on OpenShift

This installs the proxy on the cluster, in front of the cluster's own Quay,
with the Kustomize layout in `deploy/cluster/`. Written for OpenShift 4.20.

> **Status.** These manifests render with Kustomize and pass the checks in CI,
> and the same image has run as the backup instance against Quay 3.12 with
> cluster nodes pulling through it. The cluster deployment itself and the
> monitoring objects have not yet been run on a live cluster.
> Go step by step and check each result.

![Eight install steps](diagrams/install-openshift.svg)

## Before you start

| You need | Why |
|---|---|
| A registry that does **not** depend on the cluster registry, to hold the proxy image (for example the mirror registry) | The proxy must start even when the registry it fronts is down |
| One Quay org per version you serve, on the cluster registry | These are what the virtual repo resolves to |
| A Quay login that can read every one of those orgs | Nodes use it in the pull secret |
| A host name for the Route, chosen once | It goes into the IDMS; changing it later drains nodes |
| `oc` as cluster admin, `skopeo` | |

## 1. Images

Two images: the proxy and the tools image (skopeo and the smoke test, for
checking a deployment from inside the cluster).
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
`deploy/quay-setup/quay-all-orgs-setup.sh` does the second part for every org through
the Quay API (it needs only bash and curl):

```bash
QUAY=https://quay.apps.example.com TOKEN='an OAuth token' \
  deploy/quay-setup/quay-all-orgs-setup.sh READ_USER WRITE_USER
```

Now **prove the read login against the registry itself**, not the proxy (the
proxy's login check accepts anything):

```bash
podman login quay.apps.example.com -u READ_USER
skopeo inspect docker://quay.apps.example.com/redhat-operators-4.20/SOME/REPO@sha256:DIGEST
```

## 3. Deploy

`deploy/cluster` is a Kustomize layout:

```
deploy/cluster/
  base/                  the proxy, with example values
  components/monitoring/ ServiceMonitor and alert rules (opt-in)
  overlays/main/         proxy + monitoring: your values go here
  overlays/dev/          proxy only, two pods
```

You never edit `base`. Put your values in an overlay: either edit
`overlays/main` in place, or copy that folder into your own repository and
point its `resources:` at a release tag of this one.

| In `deploy/cluster/overlays/main/` | Set |
|---|---|
| `generators/workload/config-map/config.json` | `upstream` (your Quay URL) and the `virtualRepos` map |
| `patches/network/route/route-quay-virtual-repos.yaml` | `spec.host` |
| `kustomization.yaml` | `images:` to where you put the proxy image, exact tag; remove the line under `components:` to leave monitoring out |

Without user workload monitoring, remove `../../components/monitoring`.

Check the config, create the namespace and the pull secret, then apply:

```bash
OVERLAY=deploy/cluster/overlays/main
quay-virtual-repos --check-config --config $OVERLAY/generators/workload/config-map/config.json   # or run it from the image

oc apply -f deploy/cluster/base/resources/cluster/namespace/namespace-quay-virtual-repos.yaml

# pull secret for the proxy's own image
oc create secret docker-registry mirror-registry-pull -n quay-virtual-repos \
  --docker-server=mirror.example.com:8443 \
  --docker-username='REPLACE' --docker-password='REPLACE'

oc kustomize $OVERLAY | less          # read what will be applied
oc apply -k $OVERLAY
oc rollout status -n quay-virtual-repos deployment/quay-virtual-repos
```

What gets created: Namespace, ServiceAccount, ConfigMap (config and trusted
CA bundle), Deployment (3 pods on 3 different nodes), Service, Route,
PodDisruptionBudget, HorizontalPodAutoscaler (3 to 6) and NetworkPolicy, plus
the CronJob, ServiceMonitor and PrometheusRule from the two components.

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

## 7. Backup registry (only with a backup instance)

The backup instance can only serve what the backup registry holds, so the two
registries must carry the same images under the same paths and digests. This
project does not copy images. Use [quay-registry-sync](https://github.com/nick-draper/quay-registry-sync), which runs
as a CronJob beside the proxy and takes its org list from the proxy's config:

```bash
# from a checkout of quay-registry-sync
oc apply -k deploy/cluster/overlays/with-quay-virtual-repos
```

Its own guide covers the logins and the first run.

## 8. Monitoring

The ServiceMonitor and alert rules were created in step 3 by the monitoring
component. They need user workload monitoring. Scraping the backup instance
and the Perses dashboard are optional and applied separately; see
[monitoring](monitoring.md).

## Remove

```bash
oc delete -k deploy/cluster/overlays/main
```

Leave the IDMS in place unless you plan a node drain: deleting it, or removing
lines from it, drains every node. With the proxy gone, nodes simply move on to
the next mirror in each list.
