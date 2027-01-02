# Changelog

All notable changes to this project are documented in this file.

## [0.3.2] - 2027-01-02

Search and ai crawler basics, a short faq, and the footer no longer shows the rc suffix.

### Added

- Title, meta description, canonical, og and twitter card tags, and an og image.
- The app serves /robots.txt (public pages open to search, ai search and ai training crawlers, /s/ and /api/ disallowed), /sitemap.xml, /llms.txt and the indexnow key file.
- Short faq under the form, with faqpage json-ld.

### Changed

- Drop pages and the download api send noindex.

### Fixed

- Footer showed the rc version on promoted releases, because promote retags the rc build without rebuilding. The shown version drops the -rc.N suffix.

## [0.3.1] - 2027-01-02

Smaller memory limit for the server pods, plus GOMEMLIMIT.

### Changed

- Memory limit down from 512Mi to 128Mi. The pods use around 9-13Mi.
- The chart sets `GOMEMLIMIT` to about 90% of the memory limit (115MiB), so Go collects before the kernel OOM kills the pod.
- The pdb uses `maxUnavailable: 1` instead of `minAvailable: 1`. Same thing with 2 replicas.

## [0.3.0] - 2027-01-02

Versioned postgres migrations, plus a chart fix so expire pods stop getting traffic.

### Added

- `dead-drop migrate` and embedded, forward-only sql migrations recorded in `deaddrop.schema_migrations`. 000001 is the same ddl the old code ran, so an existing db just gets baselined.
- The helm chart runs `dead-drop migrate` as a pre-install/pre-upgrade hook Job (`migrate.enabled`, on by default). In the cluster serve and expire set `DEADDROP_AUTO_MIGRATE=false`, and `/readyz` fails while the schema is behind what the build needs. Local dev and tests still migrate on start.
- If you deploy with plain manifests instead of the chart, run `dead-drop migrate` before rolling the new version.

### Fixed

- Expire cronjob pods matched the service and pdb selectors, so a running expire pod could get traffic. They no longer carry the instance label.
- Pods no longer mount the service account token, and the root filesystem is read-only.

### Changed

- Releases go through an rc tag and the Promote workflow now.

## [0.2.1] - 2026-12-31

Docs and packaging tidy up, no code changes.

### Changed

- README now covers the CLI flags, server config (`DEADDROP_*` vars) and HTTP endpoints, plus a note on the distroless image and uid 10001.
- Docker Hub short description is now set from the release workflow so it stays in sync.
- Docker Hub README step won't fail the release if Hub has a hiccup.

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
