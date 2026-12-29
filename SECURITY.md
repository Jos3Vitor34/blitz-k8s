# Security Policy

## Supported versions

Only the latest release gets security fixes.

## Reporting a vulnerability

Please do not open a public issue. Report it privately through
[GitHub private vulnerability reporting](https://github.com/Jos3Vitor34/blitz-k8s/security/advisories/new),
with the affected version, the steps to reproduce it and the impact you expect.
This is a personal project with a single maintainer, so replies are best effort.

## Scope

`blitz-engine` is a demonstration service meant to run inside a cluster. By
design, it has **no authentication, TLS or rate limiting**, and `chaos_ms` lets a
caller hold a request open for up to 5 seconds. Put a gateway that provides those
controls in front of it before exposing it to the internet. Reports about these
missing controls are out of scope; reports about bypassing the existing ones
(request limits, input validation, container and network restrictions) are in
scope.

## What the project does

- **No secrets:** the service needs no credentials, database or cloud account,
  and the workflows use only the short-lived `GITHUB_TOKEN`.
- **Container:** static binary on a Distroless base, non-root (`UID 65532`),
  read-only root filesystem, all capabilities dropped, `RuntimeDefault` seccomp.
- **Kubernetes:** no service account token in the pods and a `NetworkPolicy` that
  allows only ingress on TCP `8080`.
- **Supply chain:** GitHub Actions pinned by commit SHA, base images pinned by
  digest, an SBOM attestation on released images, and weekly Dependabot updates.
- **Scans:** `govulncheck` and CodeQL on every pull request, on `main` and weekly.
