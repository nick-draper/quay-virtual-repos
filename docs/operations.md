# Operations

- [Add or retire a version](#add-or-retire-a-version)
- [Change the config](#change-the-config)
- [Things to know](#things-to-know)
- [Troubleshooting](#troubleshooting)
- [Upgrade the proxy](#upgrade-the-proxy)

## Add or retire a version

The example moves OpenShift Pipelines from 1.19 to 1.20.

![Six steps to add a version and retire the old one](diagrams/version-lifecycle.svg)

| Step | Action | Nodes touched? |
|---|---|---|
| 1. Mirror | Create org `pipelines-1-20` with the read team, then `oc-mirror` 1.20 into it | No |
| 2. Publish | Add `"pipelines-1-20"` to the **front** of the list in `config.json` | No |
| 3. Upgrade | CatalogSource → the 1.20 catalog (point it directly at a registry tag), Subscription → `pipelines-1.20`, approve the InstallPlan | No |
| 4. Retire (soft) | Remove `"pipelines-1-19"` from `config.json`. Reversible. | No |
| 5. Soak | Restart operator pods, run a PipelineRun, watch the metric below and pull events | No |
| 6. Delete | Delete the org `pipelines-1-19` | No |

Before step 4, check whether 1.19 is still being pulled:

```promql
sum by (org) (increase(quay_virtual_repos_upstream_total{virtual="redhat-operators",result="hit"}[7d]))
```

## Change the config

| Where it runs | How | Takes effect |
|---|---|---|
| OpenShift | edit the overlay's `config.json` (`deploy/cluster/overlays/main/generators/workload/config-map/config.json`), then `oc apply -k deploy/cluster/overlays/main` | within about two minutes (kubelet refresh plus the 10 second poll); pods do not restart |
| Podman host | edit `/etc/quay-virtual-repos/config.json` on the host | within 10 seconds; no restart |

Check the file first: `quay-virtual-repos --check-config --config config.json`.
A file that fails validation is ignored, logged once and counted in
`quay_virtual_repos_config_reload_failures_total`; the
`QuayVirtualReposConfigRejected` alert fires.

## Things to know

- `podman login` to the proxy is checked by Quay. A wrong username or
  password fails. A login that succeeds shows that Quay knows the account,
  not that the account can read the orgs. Use the same login for the proxy
  host in the pull secret.
- A pull secret is matched on host and port, so the proxy and the registry
  behind it are separate entries even on the same host.
- The login a node uses must be able to read every org listed in
  `config.json`. Quay answers "not found" for an org the login cannot read,
  so a missing permission looks like a missing image.
  `deploy/quay-setup/quay-all-orgs-setup.sh` creates a `readers` team
  with a default read permission in each org through the Quay API
  ([guide](quay-setup.md)).
- A tag list proves the login and the lookup, and nothing more. Layers take
  another path through Quay, to its object storage. Test a new deployment
  with `skopeo inspect` or a whole pull, which fetch blobs, before you call
  it working.
- An application token is a good login for the pull secret: it keeps working
  when the account's password changes and can be revoked by itself. Its user
  name is the literal `$app`. On a Quay that signs users in through OIDC it
  is the only choice besides a robot account, and an org's robot account can
  read that org only. [Which Quay secret goes where](quay-setup.md#which-quay-secret-goes-where)
  lists the kinds.
- All workloads set both the pod-level and the container-level
  `securityContext` (`runAsNonRoot`, `seccompProfile: RuntimeDefault`). On
  OpenShift a pod created directly by a cluster admin can be matched to an SCC
  that fills an empty pod-level seccomp field with `Unconfined`, which then
  violates the baseline Pod Security profile.
- IDMS changes on OpenShift 4.20: adding a source or adding mirrors to a
  source does not drain nodes; removing or changing one does. An ITMS (pulls
  by tag) drains nodes on every change, creating it included. Choose the
  proxy host names once.

## Troubleshooting

Start with the `request` log lines (see [monitoring](monitoring.md#call-log)):
`oc logs -n quay-virtual-repos deploy/quay-virtual-repos` on the cluster,
`journalctl -u quay-virtual-repos` on a podman host.

| Symptom | Likely cause | What to check |
|---|---|---|
| `manifest unknown` / 404, but the image is in Quay and `podman login` works | the login is valid but cannot read that org (Quay reports "not found", not "forbidden") | pull the same image straight from the registry with the same login; add the account to the org's read team |
| 404 for everything under a virtual repo | the org is not in `config.json`, or the path after the virtual name does not match the repository path in the org | `--check-config` output; the `tried` field in the log line |
| `podman login` on the proxy answers 502 | the proxy could not reach Quay to check the login | `/readyz` on the admin port; the registry itself |
| 401 on every pull from nodes | no pull secret entry for the proxy's host and port | the global pull secret needs an entry for exactly the host:port in the IDMS |
| 502 | the registry is unreachable or erroring | `/readyz` on the admin port; the registry itself |
| 503 with `Retry-After` | in-flight limit reached | `quay_virtual_repos_in_flight_requests`; raise `--max-in-flight` or add pods |
| x509 errors in the proxy log | the proxy does not trust the registry's CA | `--ca-file`, or on the cluster the `trusted-ca-config-map` ConfigMap |
| Nodes report x509 errors for the proxy | the nodes do not trust the Route or host certificate | the certificate must chain to a CA the nodes trust for image pulls |
| Layers fail, manifests work | nodes or proxy cannot reach object storage | keep `streamBlobs: true` so only the proxy needs to reach storage |
| Every layer answers 502, also when pulled straight from Quay, while tag lists and pushes work. The proxy logs `status 502 following redirect` | Quay serves storage through its own nginx (`FEATURE_PROXY_STORAGE: true`) and that nginx cannot resolve the storage host name. nginx does not use the pod's DNS search domains, so a short service name such as `s3.openshift-storage.svc` fails | the Quay app pod log shows `could not be resolved`; set the storage `hostname` in Quay's config to the full name (`s3.openshift-storage.svc.cluster.local`), after checking that the storage certificate covers it |
| 502 on a tag list or a pull, and the proxy logs `token request: unexpected status 429` | most often the password sent is wrong. After a failed login with an account name and password, a Quay that keeps its own passwords (`AUTHENTICATION_TYPE: Database`) answers 429 to every login for that account for a short time: half a second after one failure, about doubling with each further failure in a row. The proxy asks for one token per org, so the first org answers 401 and the others 429, and version 1.0.0 reports that as 502 instead of a login error. Version 1.1.0 and later ask Quay once and answer 401. Seen once on a live system, where the times in the log and Quay's source pointed to a wrong password on that request; the 429 answer itself was not read. The other causes: the right password sent while another client's failed login still blocks the account, and `FEATURE_RATE_LIMITS`, with which Quay limits how fast one login may ask for tokens. Version 1.1.0 and later wait and ask again in both cases, so there the 502 means Quay kept refusing for several seconds or asked for a wait of more than three | check the login straight at the registry first: `podman login quay.apps.example.com -u USER`. A good password login clears the block. Logins with an application token (`$app`) or a robot token are not counted and not blocked, so use one of those in pull secrets and for service accounts. To see which 429 it is: `curl -si -u USER 'https://quay.apps.example.com/v2/auth?service=quay.apps.example.com'`. By Quay's source (3.12) the block answers with the text `Too many login attempts` and a `Retry-After` header, and the rate limit with an nginx error page |
| `container has runAsNonRoot and image will run as root` on your own test pod | the image runs as root and the SCC that matched the pod assigns no user ID | set `runAsUser` to a non-zero ID in the pod-level `securityContext` |
| PodSecurity warning about `Unconfined` seccomp | a pod created directly by a cluster admin picked up an SCC default | all shipped workloads set the pod-level `securityContext`; do the same for your own test pods |
| A config change did nothing | the new file failed validation | `quay_virtual_repos_config_reload_failures_total` and the ERROR line in the log (`config reload failed`). A file that cannot be read is reported the same way |

Useful commands:

```bash
# what does the proxy think it is serving?
oc exec -n quay-virtual-repos deploy/quay-virtual-repos -- \
  quay-virtual-repos --check-config --config /etc/quay-virtual-repos/config.json

# pull through the proxy by hand, the way a node would
skopeo inspect --creds 'USER:PASSWORD' \
  docker://registry.apps.example.com/redhat-operators/REPO@sha256:DIGEST

# pull on a node, with the node's own pull secret (the first line must print 1 or more)
NODE=$(oc get nodes -l node-role.kubernetes.io/worker -o name | head -1)
IMG=registry.apps.example.com/redhat-operators/SOME/REPO:TAG
oc debug $NODE -q -- chroot /host bash -c \
  "grep -c registry.apps.example.com /var/lib/kubelet/config.json; \
   podman pull --authfile /var/lib/kubelet/config.json $IMG && echo NODE PULL OK; podman rmi $IMG >/dev/null"
```

The full functional test of a deployed instance against its real registry
runs in the tools pod. The `oc rsh` line opens a shell there, so it ends the
block. Run `vrepo-smoke` in that shell, then `exit`:

```bash
oc apply -n quay-virtual-repos -f deploy/smoke-test/quay-virtual-repos-tools-pod.yaml
oc rsh -n quay-virtual-repos quay-virtual-repos-tools
```

## Upgrade the proxy

1. Build or pull the new image version and copy it to the registry the
   proxy is pulled from.
2. On OpenShift: change `newTag` in the overlay's `kustomization.yaml` and apply. The rollout is one
   pod at a time (`maxUnavailable: 0`), and each pod waits for running
   downloads before it stops.
3. On a podman host: change `IMAGE` in `/etc/sysconfig/quay-virtual-repos`,
   pull the image, `systemctl restart quay-virtual-repos`. Pulls in flight
   are retried by the node.
4. Check `quay_virtual_repos_build_info` shows the new version.
