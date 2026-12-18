# Contributing

Thanks for helping. Bug reports, documentation fixes and tested changes are
all welcome.

## Before you start

- For a bug, open an issue with the version, how it is deployed, and the
  `request` log lines around the failure (remove host names and logins).
- For a new feature, open an issue first so the design can be agreed before
  you write code. The project is deliberately small.
- Security problems go through [SECURITY.md](SECURITY.md), not public issues.

## Ground rules

These are checked by CI, so a change that breaks one will not merge.

1. **Standard library only.** The Go code imports nothing outside the standard
   library, so it builds in a disconnected environment with no module
   downloads. `make deps-check` enforces it.
2. **Never `latest`.** Every image, tool and action is pinned to an exact
   version or major version. `make manifests` rejects a `latest` tag.
3. **Read-only.** The proxy never writes to a registry.
4. **Manifest file rules.** Each YAML file holds one object, starts with `---`
   and ends with `...`. Under `deploy/cluster` (Kustomize) a file sits at
   `<root>/<section>/<group>/<kind>/<kind>-<name>.yaml`, for example
   `base/resources/network/route/route-quay-virtual-repos.yaml`. Elsewhere a
   file is named `<metadata.name>-<kind>.yaml`.
5. **No site details.** No real host names, org names, accounts or
   credentials. Use `example.com` names like the rest of the repository.
6. **A bug fix comes with a test** that fails without the fix.

## Working on the code

You need Go (the version in `go.mod`), `make`, and for the wider checks
`shellcheck`, `kubectl` or `kustomize`, `skopeo` and docker or podman.

```bash
make help         # list every task
make test         # unit tests with the race detector
make lint         # gofmt, vet, standard-library check, shellcheck, manifests
make e2e          # a real registry + real skopeo through the proxy
make check        # all of the above
make image        # build the proxy image (needs access to the UBI base images)
```

The layout of the code is described in
[docs/development.md](../docs/development.md).

## Pull requests

- Keep a pull request to one change. Small ones are reviewed faster.
- Describe what changed, why, and how you tested it. If part of it could not
  be tested (for example it needs a live cluster), say so plainly.
- Update the docs and `CHANGELOG.md` (under "Unreleased") in the same pull
  request.
- In docs, a command that waits for typed input (a password prompt, a login,
  `oc rsh`) is the last line of its code block. Many terminals hand a pasted
  block to the shell one line at a time, and the prompt would take the next
  line as its answer. By default root's shell on RHEL asks the same way
  for a plain `cp`, `mv` or `rm`: they are aliases for `cp -i`, `mv -i` and
  `rm -i` there. In a step that root may run, write `\cp` (`cp -f` still
  asks), `mv -f` and `rm -f`.
- Commit messages: a short summary line in the imperative ("Add ...",
  "Fix ..."), then a blank line and the reason.

By contributing you agree that your contribution is licensed under the
Apache License 2.0, the licence of this project.
