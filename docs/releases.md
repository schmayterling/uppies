# Uppies releases

[Nightly and releases](../.github/workflows/nightly.yml) runs on `main` daily at 18:00 UTC (02:00 Manila) or by manual dispatch. Each run pins one commit and produces at most one GitHub release. Pushing a tag does not start a release.

## Version selection

- A new commit since the highest plain `vX.Y.Z` tag earns a beta when both platforms pass. The first version defaults to `1.0.0`. After `v1.2.9`, the scheduled patch is `v1.2.10`. A manual `bump: minor` selects `v1.3.0`.
- An unchanged commit or a completed check failure produces a nightly prerelease. For example, tag `nightly-2026-12-30-abcdef0-12-1` carries version `1.2.10-nightly.20261230.gabcdef0.12.1`. Back up the database before upgrading.
- Manual `version` accepts an unused plain version such as `1.4.0`, including on unchanged commits. A trailing `^` or `force_release: true` forces a beta after completed checks. Forced releases require both verified packages. Failed checks keep the workflow red and appear in the release notes.
- Both architectures run build, vet and uncached race tests with SQLite, Turso SQLite, PostgreSQL 18 and MariaDB 11.4. Missing, skipped or mismatched required results stop publication. `clean: true` bypasses the Go module download cache.

## Assets and recovery

Download the appropriate Linux archive and `SHA256SUMS.txt` from [Releases](https://github.com/schmayterling/uppies/releases). Run `sha256sum --check --ignore-missing SHA256SUMS.txt` before extraction and `./uppies -version` afterward. Each archive contains the binary from that platform's image. The attached `release.json` records the commit, checks, package results and hashes.

Only a complete, verified amd64 and arm64 pair updates `ghcr.io/schmayterling/uppies`. A beta publishes its `vX.Y.Z` image and advances `beta` and `nightly`. An older revision cannot roll back `beta`. A nightly publishes its dated tag and advances `nightly`. The [main container workflow](../.github/workflows/container.yml) owns `latest` and `sha-<commit>`. For rollback, pin the previous verified image digest and restore a compatible database backup if needed.

A partial build publishes only verified downloads. If both builds fail, the release contains `release.json` and its checksum and does not become latest. Neither case moves the image channels. Actions artifacts expire after one day.

Rerun **all jobs** to retry an interrupted beta draft at the same commit and version. A draft targeting another commit stops publication. Check its SHA and assets in [Releases](https://github.com/schmayterling/uppies/releases) before discarding a stale draft or choosing another version. A nightly rerun has a new attempt number and tag, so any previous draft remains separate. Published tags and downloads are immutable. Reruns do not announce them again.

Set the optional Actions secret `DISCORD_WEBHOOK_URL` for a single announcement after publication and channel updates. The workflow disables mentions. Delivery failure leaves the release in place.

Run `go test -count=1 ./scripts/release` and `actionlint .github/workflows/nightly.yml` for focused checks.
