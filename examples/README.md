# Examples

| Path | What it shows |
|---|---|
| [`config/minimal.json`](config/minimal.json) | The smallest config: one virtual repo backed by one Quay org |
| [`config/multi-version.json`](config/multi-version.json) | Two versions behind one virtual repo (newest first), a longer prefix that overrides it for one product, and a second virtual repo |
| [`kustomize-overlay/`](kustomize-overlay/) | Your site's settings on top of `deploy/cluster` without editing it: config, image location, Route host and replica count |
| [`idms/`](idms/) | The smallest mirror list that sends a source through the main instance, then the backup |

Check a config file before you use it:

```bash
quay-virtual-repos --check-config --config examples/config/multi-version.json
```

Render the overlay to see exactly what would be applied:

```bash
kubectl kustomize examples/kustomize-overlay
```

## Try it on a laptop

You can see the proxy work without Quay or a cluster. This runs a plain
registry, pushes two small images into two orgs, and pulls them through the
proxy (it is the project's end-to-end test):

```bash
make e2e
```

To explore by hand, look at `test/e2e/e2e.sh`: it shows the config, the proxy
command line and the `skopeo` commands in order.

How names resolve with `multi-version.json`:

| A node pulls | The proxy looks in |
|---|---|
| `registry.apps.example.com/redhat-operators/rhel9/postgresql-15@sha256:...` | `redhat-operators-4.21/rhel9/postgresql-15`, then `redhat-operators-4.20/rhel9/postgresql-15` |
| `registry.apps.example.com/redhat-operators/openshift-pipelines/pipelines-controller-rhel9@sha256:...` | `pipelines-1-20/pipelines-controller-rhel9`, then `pipelines-1-19/pipelines-controller-rhel9` (longest prefix wins) |
| `registry.apps.example.com/base-images/ubi-minimal:9.9` | `ubi9/ubi-minimal`, then `platform/ubi-minimal` |
