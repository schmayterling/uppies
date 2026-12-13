# RPI Changes: Access-level control continuation

## Metadata

* Task ID: acl-continuation
* Related plan: `PLAN_ACL.md` (`#continuation`)
* Phase details: unavailable; the supplied plan is a concise behavior list without phase markers or a matching details artifact.
* Implementation date: 2026-12-13

## Execution Status

* Status: Partial
* Declared invocation scope: Full `#continuation` section in `PLAN_ACL.md`
* Completed scope markers: role-aware access to overview, monitors, status pages, and alerts.
* All remaining active-plan markers: per-user appearance isolation.
* Status basis: role-aware route and UI changes are complete and the full web package passes; appearance remains.

## Execution Summary

Implement the continuation requirements only. Keep the existing instance-wide branding and public status-page appearance separate from personal admin-interface appearance preferences.

## Approved Scope and First Execution Boundary

* Approved write boundary: role-aware web routes and templates, per-user appearance persistence and UI, focused tests, and this changes record.
* First execution boundary: open overview, monitor, status-page, and alert read routes to the roles named in the plan; preserve editor mutations and prevent viewer mutations.
* Planned validation: focused `internal/web` and `internal/store` tests, then `go test ./...`, `go vet ./...`, and `git diff --check`.
* Current blockers: none.

## Completed Work

### Role-aware overview, monitors, status pages, and alerts

* Related phase or task: `PLAN_ACL.md#continuation`, roles and page access.
* Files: `internal/web/auth.go`, `internal/web/server.go`, `internal/web/admin.go`, `internal/web/alerts.go`, `internal/web/monitors.go`, `internal/web/templates/`, `internal/web/users_acl_test.go`.
* What changed and why: admins and editors can manage monitors, status pages, incidents, maintenance, and alert channels; all roles can read the listed pages and overview. Viewers receive read-only status details, without monitor targets or alert destination secrets, and write controls are hidden.
* Completion evidence: editor and viewer integration coverage verifies page access, editor creation, viewer restrictions, and secret/configuration hiding.
* Validation: `go test ./internal/web -count=1` passed in the Go 1.27.4 container.

## Validation Record

| Check | Scope | Status | Evidence or reason |
|---|---|---|---|
| `go test ./internal/web -count=1` | Role-aware access/UI | Passed | Full `internal/web` package passed in the Go 1.27.4 container. |

## Blockers

None.

## Remaining Work

* Implement and test user-isolated appearance preferences.

## Follow-Up Items

None.

## Return-to-Caller State

* Implementation execution status: Partial.
* Declared scope and markers: full `#continuation`; role-aware access/UI complete, appearance preferences remain.
* Validation coverage: full `internal/web` package passed for role-aware access/UI; full continuation not yet validated.
* Blockers: none.
* Current plan and detail updates: no requirement changes; `PLAN_ACL.md` remains the source scope.
* Follow-up items: none.
* Review readiness or no-handoff reason: not ready; implementation and validation remain.
* Continuation owner: user.
