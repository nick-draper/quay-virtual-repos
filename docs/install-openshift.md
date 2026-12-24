# Install on OpenShift

This installs the proxy on the cluster, in front of the cluster's own Quay,
with the Kustomize layout in `deploy/cluster/`. Written for OpenShift 4.20.

> **Status.** The proxy has been deployed this way on OpenShift 4.20, in
> front of a Red Hat Quay, with a site overlay on top of `overlays/main`:
> pods behind the Route, a tag list and a large image pulled through it,
> and a worker node pulling with the global pull secret.
> Not yet seen on a live cluster: an alert firing, the autoscaler adding
> pods, and the Perses dashboard.
> Go step by step and check each result.

![Seven install steps](diagrams/install-openshift.svg)

## Before you start

| You need | Why |
|---|---|
| A registry that does **not** depend on the cluster registry, to hold the proxy image (for example a mirror registry) | The proxy must start even when the registry it fronts is down |
| One Quay org per version you serve, on the cluster registry | These are what the virtual repo resolves to |
| A Quay login that can read every one of those orgs | Nodes use it in the pull secret |
| A host name for the Route, chosen once | It goes into the IDMS; changing it later drains nodes |
| `oc` as cluster admin, `skopeo`, `jq` | `jq` is used for the pull secret checks in step 5 |

## 1. Images

Two images: the proxy and the tools image (skopeo and the smoke test, for
checking a deployment from inside the cluster).
Either build them ([development guide](development.md#build)) or copy a
release from the GitHub container registry:

```bash
VERSION=1.1.0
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
the Quay API (it needs only bash and curl; see the [Quay team setup guide](quay-setup.md)):

```bash
QUAY=https://quay.apps.example.com TOKEN='an OAuth token' \
  deploy/quay-setup/quay-all-orgs-setup.sh READ_USER
```

Now **prove the read login can read an image in the registry itself**. A
login that succeeds only shows that Quay knows the account, so inspect a real
image:

```bash
podman login quay.apps.example.com -u READ_USER
```

Type the password at the prompt. Then:

```bash
skopeo inspect docker://quay.apps.example.com/redhat-operators-4.20/SOME/REPO@sha256:DIGEST
```

A command that asks a question is the last line of its block in these
guides. Some terminals hand a pasted block to the shell one line at a time,
and a waiting prompt then takes the next pasted line as its answer.

With an application token the user name is the literal `$app`: write
`-u '$app'` in single quotes, or `"\$app:$TOKEN"` inside double quotes. On a
Quay that signs users in through OIDC the read account has no password, so
an application token is what goes into the pull secret
([the kinds of Quay secret](quay-setup.md#which-quay-secret-goes-where)).

If `skopeo inspect` answers 502 while a tag list works, Quay itself cannot
serve blobs: see the 502 rows under
[troubleshooting](operations.md#troubleshooting).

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
the ServiceMonitor and PrometheusRule from the monitoring component.

### A name prefix for every object

If your site wants a prefix on the project and on every object name, add one
more overlay on top of `overlays/main` and apply that one instead. Kustomize
renames the objects and most references to them, but not the Service name in
the Route or the names inside the two "pods ready" alert expressions, so
those are patched. This example uses `acme-`; it rendered correctly with
Kustomize 5.7.1.

```yaml
---
# deploy/cluster/overlays/acme/kustomization.yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

namespace: acme-quay-virtual-repos
namePrefix: acme-

resources:
  - ../main

patches:
  # The Route must point at the renamed Service.
  - target:
      kind: Route
      name: quay-virtual-repos-route
    patch: |-
      - op: replace
        path: /spec/to/name
        value: acme-quay-virtual-repos-service
  # The two "pods ready" alerts name the project and the Deployment.
  - target:
      kind: PrometheusRule
      name: quay-virtual-repos-prometheus-rule
    patch: |-
      - op: test
        path: /spec/groups/0/rules/0/alert
        value: QuayVirtualReposNoReadyPods
      - op: replace
        path: /spec/groups/0/rules/0/expr
        value: kube_deployment_status_replicas_ready{namespace="acme-quay-virtual-repos",deployment="acme-quay-virtual-repos"} == 0
      - op: test
        path: /spec/groups/0/rules/1/alert
        value: QuayVirtualReposDegraded
      - op: replace
        path: /spec/groups/0/rules/1/expr
        value: kube_deployment_status_replicas_ready{namespace="acme-quay-virtual-repos",deployment="acme-quay-virtual-repos"} < 2
...
```

Secrets you create by hand, such as `mirror-registry-pull`, are not part of
the overlay, so they keep the names the manifests refer to. To prefix those
too, create them under the new name and patch the reference. Use the new
project and object names in every command of this guide, and read the render
(`oc kustomize deploy/cluster/overlays/acme | less`) before you apply it.
To create the project ahead of the apply, for the pull secret, use
`oc create namespace acme-quay-virtual-repos` in place of the base Namespace
file; the apply then adds its description.

## 4. Verify

```bash
oc get pods -n quay-virtual-repos -o wide          # 3 Running and Ready, on 3 nodes

# 401 with a Basic challenge = the proxy is answering through the Route
curl -sI https://registry.apps.example.com/v2/ | grep -iE '^HTTP|www-authenticate'

# a real lookup through the virtual path (inspect also fetches a blob; a tag list would not)
skopeo inspect --creds 'READ_USER:PASSWORD' \
  docker://registry.apps.example.com/redhat-operators/SOME/REPO@sha256:DIGEST

# a whole image through the proxy, every layer
skopeo copy --src-creds 'READ_USER:PASSWORD' \
  docker://registry.apps.example.com/redhat-operators/SOME/REPO@sha256:DIGEST dir:/tmp/proxy-pull-test \
  && rm -rf /tmp/proxy-pull-test

# one "request" line per call, with "result":"hit" and the org that served it
oc logs -n quay-virtual-repos deploy/quay-virtual-repos --tail=20 | grep '"msg":"request"'
```

Pods that stay not-ready mean `/readyz` cannot reach the registry: check
`upstream` in the config and that the pods trust the registry's certificate.

For a fuller test, run the functional smoke test from the tools pod:

```bash
oc apply -n quay-virtual-repos -f deploy/smoke-test/quay-virtual-repos-tools-pod.yaml
oc rsh -n quay-virtual-repos quay-virtual-repos-tools
```

In the shell that opens, run `vrepo-smoke` (see `test/functional/smoke.sh`)
and then `exit`. Afterwards remove the pod:

```bash
oc delete pod -n quay-virtual-repos quay-virtual-repos-tools
```

## 5. Pull secret

Nodes need a login for the proxy's host. A pull secret entry is matched on
host and port, so the Route host needs its own entry:

```bash
# 5.1 Fetch the current pull secret and keep a copy
#     (\cp: as root on RHEL, plain cp asks before it overwrites a file)
oc get secret/pull-secret -n openshift-config \
  --template='{{index .data ".dockerconfigjson" | base64decode}}' > pull-secret.json
\cp pull-secret.json pull-secret.backup.json

# 5.2 Add the entry (with an application token: --auth-basic="\$app:$TOKEN")
oc registry login --registry=registry.apps.example.com \
  --auth-basic='READ_USER:PASSWORD' --to=pull-secret.json

# 5.3 Check the file before it goes to the cluster
diff <(jq -r '.auths | keys[]' pull-secret.backup.json | sort) \
     <(jq -r '.auths | keys[]' pull-secret.json | sort)          # only "> registry.apps.example.com"
jq -r '.auths["registry.apps.example.com"].auth' pull-secret.json | base64 -d | cut -d: -f1   # the user name
skopeo inspect --authfile pull-secret.json \
  docker://registry.apps.example.com/redhat-operators/SOME/REPO@sha256:DIGEST >/dev/null && echo FILE OK

# 5.4 Load it and wait for every pool to show UPDATED=True
oc set data secret/pull-secret -n openshift-config \
  --from-file=.dockerconfigjson=pull-secret.json
oc get mcp

# 5.5 Pull on a node with the node's own copy of the pull secret
NODE=$(oc get nodes -l node-role.kubernetes.io/worker -o name | head -1)
IMG=registry.apps.example.com/redhat-operators/SOME/REPO:TAG
oc debug $NODE -q -- chroot /host bash -c \
  "grep -c registry.apps.example.com /var/lib/kubelet/config.json; \
   podman pull --authfile /var/lib/kubelet/config.json $IMG && echo NODE PULL OK; podman rmi $IMG >/dev/null"

# 5.6 The two files hold every pull credential of the cluster
rm -f pull-secret.json pull-secret.backup.json
```

The change rolls out to the nodes one at a time without a drain or a reboot
on OpenShift 4.20. Step 5.5 must print a count of 1 or more and
`NODE PULL OK`; it proves the Route certificate, the pull secret entry and
the proxy together, before any IDMS points at the proxy.

## 6. Mirror sets (IDMS and ITMS)

OpenShift has two kinds of mirror set, and the proxy works with both:

| Object | Used for | Creating it on OpenShift 4.20 |
|---|---|---|
| ImageDigestMirrorSet (IDMS) | pulls by digest, which is how operators name their images | does not drain nodes |
| ImageTagMirrorSet (ITMS) | pulls by tag | **drains every node** |

Most sites need only the IDMS for operators. Add an ITMS if something on the
cluster pulls the mirrored images by tag; see [Pulls by tag](#pulls-by-tag).

### Pulls by digest

Edit `deploy/idms/redhat-operators-virtual-repos-image-digest-mirror-set.yaml`:
your Route host name, and one entry per source path your mirrored operators
use. To keep an existing registry as a safety net while you migrate, add it
as a second mirror line under each source.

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

### Pulls by tag

`deploy/idms/example-virtual-repos-image-tag-mirror-set.yaml` is a minimal
ITMS. It names the same virtual path, so it does not change for a new version
either. Two things differ from the IDMS:

- Creating it, or adding a mirror to it later, drains every node. Apply it in
  a maintenance window.
- A tag that exists in more than one org resolves to the first org listed for
  the virtual repo, so the newest version goes first in `config.json`.

## 7. Monitoring

The ServiceMonitor and alert rules were created in step 3 by the monitoring
component. They need user workload monitoring. The Perses dashboard is
optional and applied separately; see
[monitoring](monitoring.md).

## Remove

```bash
oc delete -k deploy/cluster/overlays/main
```

Leave the mirror sets in place unless you plan a node drain: deleting one, or
removing lines from it, drains every node. With the proxy gone, nodes
move on to the next mirror in each list.
