# RPI Changes: Access-level control continuation

## Metadata

* Task ID: acl-continuation
* Related plan: `PLAN_ACL.md` (`#continuation`)
* Phase details: unavailable; the supplied plan is a concise behavior list without phase markers or a matching details artifact.
* Implementation date: 2026-12-13

## Execution Status

* Status: Complete
* Declared invocation scope: Full `#continuation` section in `PLAN_ACL.md`
* Completed scope markers: role-aware access to overview, monitors, status pages, alerts, and per-account appearance.
* All remaining active-plan markers: none.
* Status basis: all continuation requirements are implemented and validated; no unmerged paths remain.

## Execution Summary

Implement the continuation requirements only. Keep personal admin-interface appearance preferences separate from instance-wide sign-in and public-page settings.

## User Decisions and Requirements

* Personal theme and accent are stored directly on each user account and saved through an authenticated endpoint; do not add a separate preferences table or credential.
* Sign-in and public-page appearance remain instance-wide and administrator-managed.

## Approved Scope and First Execution Boundary

* Approved write boundary: role-aware web routes and templates, per-user appearance persistence and UI, focused tests, and this changes record.
* First execution boundary: completed role-aware access; per-account theme and accent persistence are implemented.
* Planned validation: focused `internal/web` and `internal/store` tests, then `go test ./...`, `go vet ./...`, and `git diff --check`.
* Current blockers: none.

## Completed Work

### Role-aware overview, monitors, status pages, and alerts

* Related phase or task: `PLAN_ACL.md#continuation`, roles and page access.
* Files: `internal/web/auth.go`, `internal/web/server.go`, `internal/web/admin.go`, `internal/web/alerts.go`, `internal/web/monitors.go`, `internal/web/templates/`, `internal/web/users_acl_test.go`.
* What changed and why: admins and editors can manage monitors, status pages, incidents, maintenance, and alert channels; all roles can read the listed pages and overview. Viewers receive read-only status details, without monitor targets or alert destination secrets, and write controls are hidden.
* Completion evidence: editor and viewer integration coverage verifies page access, editor creation, viewer restrictions, and secret/configuration hiding.
* Validation: `go test ./internal/web -count=1` passed in the Go 1.27.4 container.

### Per-account theme and accent preferences

* Related phase or task: `PLAN_ACL.md#continuation`, user-specific appearance.
* Files: `internal/store/instance.go`, `internal/store/store.go`, `internal/store/backend_schema.go`, `internal/store/schema/`, `internal/web/instance.go`, `internal/web/server.go`, `internal/web/templates/appearance.html`, `internal/store/*test.go`, `internal/web/*test.go`, `README.md`.
* What changed and why: added per-user theme and accent columns and an authenticated `/admin/appearance/preferences` endpoint; the account's CSS is private and varies by session cookie. Existing users inherit their previous install-wide theme and accent. Instance sign-in appearance and public-page settings stay admin-managed.
* Completion evidence: store migration and account-isolation tests; web tests verify editor/viewer settings and distinct CSS per account.
* Validation: `go test ./internal/store ./internal/web -count=1` passed in the Go 1.27.4 container.

## Validation Record

| Check | Scope | Status | Evidence or reason |
|---|---|---|---|
| `go test ./internal/web -count=1` | Role-aware access/UI | Passed | Full `internal/web` package passed in the Go 1.27.4 container. |
| `go test ./internal/store ./internal/web -count=1` | User-specific appearance | Passed | Store migrations and web account-isolation tests passed in the Go 1.27.4 container. |
| `go test ./... -count=1` | Full continuation | Passed | Full suite passed on rerun; an earlier run hit a transient alert-order assertion in `internal/engine`, and the isolated test and full rerun both passed. |
| `go vet ./...` | Full repository | Passed | No vet findings. |
| Compose config checks | Full repository | Passed | `compose.yaml` and `compose.sqlite.yaml` validated. |
| `git diff --check` | Changed files | Passed | No whitespace errors. |
| Unmerged-path check | Merge state | Passed | `git diff --name-only --diff-filter=U` returned no paths. |

## Blockers

None.

## Remaining Work

None.

## Follow-Up Items

None.

## Return-to-Caller State

* Implementation execution status: Complete.
* Declared scope and markers: full `#continuation`; all listed behavior implemented.
* Validation coverage: full Go tests, vet, Compose config, and diff checks passed.
* Blockers: none.
* Current plan and detail updates: no requirement changes; `PLAN_ACL.md` remains the source scope.
* Follow-up items: none.
* Review readiness or no-handoff reason: implementation is ready for review; no review handoff was requested.
* Continuation owner: user.
