# Security policy

## Supported versions

| Version | Supported |
|---|---|
| 1.x | yes |
| older than 1.0 | no |

## Reporting a vulnerability

Please do not open a public issue for a security problem.

Use GitHub's private reporting instead: on this repository open the
**Security** tab, choose **Advisories**, then **Report a vulnerability**. Only
the maintainers can read the report.

Please include:

- the version (`quay-virtual-repos --version`) and how it is deployed
  (OpenShift or podman host)
- what an attacker can do, and what access they need to do it
- steps to reproduce, with a redacted `config.json` if it matters

You can expect a first answer within seven days. Once a fix is ready it is
released as a new patch version and described in the changelog, with credit
to the reporter unless you ask otherwise.

## What matters most for this project

The proxy sits between cluster nodes and a registry and passes logins
through. We most want to hear about:

- anything that lets a client read an image its own login could not read
  directly from the registry
- anything that sends a client's login to a host other than the configured
  upstream and the token endpoint that upstream names, or a registry token
  to a host other than the upstream
- anything that lets a client write, delete or change content through the proxy
- anything that lets one client's requests exhaust the proxy for everyone
  (beyond the documented in-flight limit)

## Known behaviour that is not a vulnerability

- The `/v2/` ping passes a login to the registry's token endpoint and answers
  401 when the registry refuses it. An accepted login is remembered for up to
  five minutes and a refused one for ten seconds, so a password changed in
  Quay can still pass the ping for a few minutes. The same limits apply to
  pulls.
- The client's login goes to the token endpoint named in the upstream's
  `/v2/` challenge, as with every registry client. For Quay that is Quay
  itself. The proxy refuses a token endpoint that is not http(s) or that
  steps down from https to http.
- The admin port (`/metrics`, `/healthz`, `/readyz`) has no login. Keep it off
  any Route and restrict it with a NetworkPolicy or firewall, as the shipped
  manifests do.

## Verifying a release

Release images are signed with cosign (keyless, GitHub's identity) and carry
an SBOM and build provenance. See [docs/releasing.md](../docs/releasing.md) for
the verify commands.
