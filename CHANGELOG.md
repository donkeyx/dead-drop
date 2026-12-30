# Changelog

All notable changes to this project are documented in this file.

## [0.2.0] - 2026-12-31

Security and maintenance release. Tag this as `v0.2.0`: the project is still pre-1.0, so a minor bump is the breaking-change signal.

### Breaking changes

- The runtime image moved from Alpine to distroless static. There is no shell and no BusyBox. Use an ephemeral debug container (`kubectl debug`) instead of `kubectl exec` into the app container.
- Default `docker run` with SQLite still cannot write `/app/data` as uid 10001. Mount a writable volume owned by uid 10001. Helm production uses Postgres and is unaffected.

### Security

- Pin GitHub Actions in CI and Release to commit SHAs, with the version kept in a comment.
- Pin the Go builder and runtime images by digest.
- Replace the Alpine runtime with distroless static. The published image no longer includes BusyBox.
- Update Go modules, including `github.com/jackc/pgx/v5` 5.14.1 and `golang.org/x/crypto` 0.62.0.
- Add `SECURITY.md` with private vulnerability reporting.

### Changed

- Update Playwright and the matching CI and smoke image to 1.66.1.
- Add Renovate configuration for Go, npm, Docker digests, Helm, and GitHub Actions.

## [0.1.13] - 2026-12-15

Previous tagged release. See the GitHub release for that tag.
