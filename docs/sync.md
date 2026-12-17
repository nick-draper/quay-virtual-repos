# Registry sync (`quay-virtual-repos-sync`)

```mermaid
flowchart LR
    cfg["proxy config.json<br/>(list of orgs)"] --> job
    job["quay-virtual-repos-sync<br/>compare, then skopeo copy"]
    main[("Main registry<br/>the authority")] -- "read" --> job
    job -- "adds missing tags<br/>same digests" --> backup[("Backup registry")]
    job --> rep["report.json, exit code,<br/>RegistrySyncFailed alert"]
```

Compares two registries and copies what the destination is missing, with
`skopeo copy --all --preserve-digests`, so digests are identical on both and a
node can pull the same image from either. It is in the tools image and runs as
the `quay-virtual-repos-sync` CronJob (`deploy/cluster/components/sync/`).

- **Scope**: every org named in the proxy's `config.json` (`--vrepo-config`),
  plus `--namespaces`. Add a version to the proxy config and the next run
  copies it to the backup.
- **One-way by default**: the cluster registry is the source, the mirror
  registry the destination. Missing tags are copied.
- **Adds only, never replaces.** A tag that exists on both but points at
  different images is logged as a `tag mismatch` warning with both digests and
  left alone; the run then exits 3, so the job shows Failed and the
  `RegistrySyncFailed` alert fires. (`--overwrite-changed` exists for a
  deliberate manual repair; the CronJob does not set it.)
- **Never deletes.** Tags only on the destination are logged as `extra`.
- **`--two-way`**: also copies destination-only images back to the source.
  A tag that differs is a `conflict`: reported, never overwritten.
- **`--mode compare`**: report only. Exit code 2 when the registries differ.
- Exit codes: `0` in sync, `1` run failed, `2` compare found differences,
  `3` sync left differences (failed copies or tag mismatches).
- Tags that are a 64-character hex digest (this project's convention for
  untagged images) are matched by name, with no manifest requests.
- Repository discovery uses the registry catalog (`/v2/_catalog`). If a
  registry does not offer one to the sync user, give `--repos-file`.
- Orgs are not created: create a new version's org on **both** registries.

```bash
# what would be copied, without copying
quay-virtual-repos-sync --mode compare --source https://main --dest https://backup:8443 \
  --vrepo-config config.json --report report.json
```

Credentials come from `SYNC_SOURCE_USERNAME`, `SYNC_SOURCE_PASSWORD`,
`SYNC_DEST_USERNAME`, `SYNC_DEST_PASSWORD`. The source user needs read on
every synced org; the destination user needs write and repository-create.

## Running it on the cluster

The CronJob is the Kustomize component `deploy/cluster/components/sync/`,
which `deploy/cluster/overlays/main` includes. It runs weekly. Run it by hand after each
mirroring session rather than waiting for the schedule:

```bash
oc create job -n quay-virtual-repos --from=cronjob/quay-virtual-repos-sync sync-$(date +%s)
oc logs -n quay-virtual-repos -f job/<the job name>
```

It needs a Secret with a read login for the source and a write login for the
destination:

```bash
oc create secret generic quay-virtual-repos-sync-credentials -n quay-virtual-repos \
  --from-literal=source-username='REPLACE' --from-literal=source-password='REPLACE' \
  --from-literal=dest-username='REPLACE'   --from-literal=dest-password='REPLACE'
```

## Reading the result

| Exit code | Meaning | Job shows |
|---|---|---|
| 0 | registries are in sync | Complete |
| 1 | the run itself failed (login, network, bad flags) | Failed |
| 2 | `--mode compare` found differences | Failed |
| 3 | sync finished but differences remain: failed copies or tag mismatches | Failed |

A `tag mismatch` line names the repository, the tag and both digests. Decide
which side is right, fix it by hand, and run the job again.
