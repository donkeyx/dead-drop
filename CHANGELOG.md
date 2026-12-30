# Changelog

All notable changes to this project are documented in this file.

## [0.1.14] - unreleased

Security and maintenance release.

### Security

- Pin GitHub Actions in CI and Release to commit SHAs, with the version kept in a comment.
- Pin the Go builder and runtime images by digest.
- Replace the Alpine runtime with distroless static. The published image no longer includes BusyBox.
- Update Go modules, including `github.com/jackc/pgx/v5` 5.14.1 and `golang.org/x/crypto` 0.62.0.
- Add `SECURITY.md` with private vulnerability reporting.

### Changed

- Update Playwright and the matching CI and smoke image to 1.66.1.
- Add Renovate configuration for Go, npm, Docker digests, Helm, and GitHub Actions.

### Compatibility

- The runtime image has no shell. Use logs and the HTTP probes; `kubectl exec` into the container will not work.
- Default `docker run` with SQLite still cannot write `/app/data` as uid 10001. This matches the previous Alpine image. Helm production uses Postgres and is unaffected.

## [0.1.13] - 2026-12-15

Previous tagged release. See the GitHub release for that tag.
