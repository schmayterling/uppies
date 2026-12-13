# Repository findings: architecture and OAuth/OIDC/SSO integration

## Executive summary

Uppies is a self-hosted Go uptime monitor and status-page application. Its web UI,
admin routes, authentication handlers, and templates live in `internal/web`;
database access and schema upgrades live in `internal/store`; and `cmd/uppies`
composes the store, monitoring engine, and web server at startup.

There is already a useful authentication foundation: local accounts, hashed
passwords, server-side sessions, an HTTP-only session cookie, and an admin-route
guard. An external identity provider should authenticate a person and then map
that identity to an Uppies user and create the **same kind of Uppies session**.
Provider access tokens or ID tokens should not become the app's session cookie.

The `auth` branch implements OIDC authorization-code sign-in, exact verified
email-domain allowlisting, explicit identity linking/unlinking, and separate
viewer provisioning for eligible new identities. Local accounts are never
auto-linked by matching email.

Google login is normally **OpenID Connect (OIDC) over OAuth 2.0**, not plain
OAuth as an authentication protocol. Support a generic OIDC flow first; Google
can be one configured issuer. "SSO" describes the user experience, not one
protocol: many providers support OIDC, while some organizations require SAML,
which would be a separate integration.

## Current architecture

```text
cmd/uppies
  ├── internal/store       database connections, migrations, users, sessions,
  │                        API tokens, application data
  ├── internal/engine      background monitor/check loop
  │   ├── internal/check   HTTP/TCP/DNS/ping/push checks
  │   ├── internal/health  monitor state transitions
  │   └── internal/alert   email and other alert delivery
  ├── internal/identity    OIDC discovery, code exchange, ID-token validation
  └── internal/web         public/admin HTTP routes, auth, API, templates/assets
```

`cmd/uppies/main.go` opens the selected database, creates the engine and web
server, obtains the HTTP handler, and runs both under a graceful-shutdown
context. It is the natural composition point for startup configuration such as
an OIDC issuer, client ID/secret, and an explicitly configured callback URL.
`README.md` documents the supported database choices and the expected HTTPS
reverse-proxy deployment.

Important locations:

| Area | Files | Current responsibility |
| --- | --- | --- |
| Startup/composition | `cmd/uppies/main.go` | Flags/environment, store, engine, web server, lifecycle |
| Web routing/middleware | `internal/web/server.go` | Route registration, role-aware route wrappers, templates, common security middleware |
| Browser auth/session | `internal/web/auth.go` | Setup, password login, logout, session cookie, role authorization |
| OIDC protocol client | `internal/identity/oidc.go` | Issuer discovery, PKCE authorization URL, token exchange and ID-token validation |
| OIDC web flow | `internal/web/oidc.go` | Start/callback handlers, state cookie, account linking, session handoff |
| User administration | `internal/web/users_acl.go`, `internal/web/password_reset.go` | Role management, profiles, account deletion, and password recovery |
| User/session/identity persistence | `internal/store/users.go`, `internal/store/instance.go`, `internal/store/oidc.go`, `internal/store/password_resets.go` | Local accounts, sessions, roles, OIDC identities, and reset tokens |
| SQLite migrations | `internal/store/store.go` | Ordered embedded migrations; OIDC is step 39, roles and reset tokens step 40 |
| Other database schemas | `internal/store/backend_schema.go`, `internal/store/schema/` | PostgreSQL, MariaDB, Turso, and TursoPG schema version 40 |
| Login UI | `internal/web/templates/login.html`, `setup.html`, `layouts/auth.html` | Password sign-in and first-account setup |
| User UI | `internal/web/templates/users.html`, `profile.html`, `reset_password.html` | Admin user/role list, personal profile, and reset-password flow |
| API auth | `internal/web/api_v1.go`, `api_tokens.go` | Separate bearer-token auth/permissions for API requests |
| Web tests | `internal/web/server_test.go`, `api_v1_test.go` | HTTP integration tests for sessions, admin protection, CSRF/cross-origin, API |
| Store tests | `internal/store/*_test.go` | User/session behavior, migrations, and backend compatibility |

## Existing authentication behavior

- `internal/web/server.go` registers public routes, `/admin/setup`, and
  `/admin/login`; the remaining admin routes are wrapped in `requireAdmin`.
- `internal/web/auth.go` implements first-user setup and username/password
  login. Password hashes are verified before `startSession` creates a random
  session token, stores only its SHA-256 hash, and sets the
  `uppies_session` cookie. The cookie is `HttpOnly`, `SameSite=Lax`, and marked
  `Secure` for TLS or when `X-Forwarded-Proto` is `https`.
- The session token is looked up in the database on each protected request.
  Logout deletes its stored hash. Sessions expire after 30 days.
- Password login is rate-limited in process by client address. The app uses
  `http.CrossOriginProtection` around the handler in `server.go`; unsafe
  cross-origin browser writes are rejected.
- `internal/store/store.go` currently creates `users` with a required,
  unique `username` and required `password_hash`, plus a `sessions` table.
  `internal/store/users.go` contains first-user creation and password login
  lookup; `internal/store/instance.go` contains the broader user-management
  methods.
- `internal/web/templates/login.html` offers local password sign-in and
  conditionally shows SSO when OIDC is configured. The setup page creates the
  initial account only while the user table is empty.
- `internal/web/templates/users.html` is administrator-only. Roles are enforced
  by route middleware; `profile.html` is available to every signed-in role.
- The REST API does **not** accept browser sessions or OIDC tokens. It uses
  `Authorization: Bearer ...`, hashed API tokens, and per-token permissions
  (`internal/web/api_v1.go`, `internal/web/api_tokens.go`). Keep that contract
  separate from interactive login.
- OIDC configuration is supplied with `UPPIES_OIDC_ISSUER`,
  `UPPIES_OIDC_CLIENT_ID`, `UPPIES_OIDC_CLIENT_SECRET`, and
  `UPPIES_OIDC_REDIRECT_URL`. `UPPIES_OIDC_ALLOWED_DOMAINS` optionally overrides
  the instance-stored domain list. Discovery is lazy so an unavailable provider
  does not prevent Uppies or local-password sign-in from starting.
- OIDC uses authorization code + PKCE, a random state cookie and one-time
  database transaction, nonce verification, TLS-only provider endpoints (HTTP
  loopback is allowed for development), a ten-second provider HTTP timeout, and
  ten authorization starts per client address per five minutes.
- Admins configure an exact email-domain allowlist under **Instance**. Empty
  means OIDC linking and sign-in are denied; a configured list requires a
  verified email and exact domain match, with no implicit subdomain matching.
- Existing local users can link an identity from **Profile** after confirming
  their current Uppies password and completing a fresh IdP authentication
  (`prompt=login`, `max_age=0`, and a recent `auth_time` claim). A new verified
  identity at an allowed domain provisions a separate SSO-only viewer account
  named after its email; matching local usernames/emails are not auto-linked.
  Login looks up the `(issuer, subject)` mapping and rechecks the verified email
  domain each time. Only verified email claims are retained for display.

## Access-level control

- The initial setup account is an admin. Existing accounts are migrated with
  the admin role to preserve their current access. New OIDC-only accounts use
  the viewer role.
- Admins can manage accounts, roles, and the whole instance. Editors can
  create, change, and delete monitors. Viewers can read the monitor list only.
  The REST API remains separately authorized by scoped API tokens.
- Users manage their username, password, identity links, and own deletion under
  **Profile**. Contact email is administrator-managed because it is the target
  for password-reset links.
- Reset links are random, hashed at rest, one-time, and expire after 30 minutes.
  They require SMTP plus `UPPIES_PUBLIC_URL`. Admins can also set passwords
  directly; either operation revokes the target user's sessions.

## OIDC implementation and design choices

### 1. Configuration and provider client

`cmd/uppies/main.go` reads OIDC settings from environment and passes a provider
through `web.Options`. The protocol client lives in `internal/identity/oidc.go`;
HTTP flow and Uppies session handling remain in `internal/web/oidc.go`.

Configuration uses `UPPIES_OIDC_ISSUER`, `UPPIES_OIDC_CLIENT_ID`,
`UPPIES_OIDC_CLIENT_SECRET`, and `UPPIES_OIDC_REDIRECT_URL`. Secrets stay out of
`instance_settings`; the callback URL is fixed and is not constructed from the
request `Host`. Compose forwards these optional environment variables.

Provider discovery is lazy, so an unavailable identity provider does not block
local-password sign-in or application startup. Discovery, token exchange, and
JWKS requests use a ten-second HTTP timeout. Provider endpoints must use HTTPS;
HTTP is allowed only for a loopback issuer in local development.

### 2. Authorization and callback routes

`internal/web/server.go` registers:

- `POST /auth/oidc/start` — create a short-lived login transaction and redirect
  to the provider. It is a POST so cross-origin protections cover initiation.
- `POST /admin/auth/oidc/link` — start an identity-link flow for the current
  signed-in account after password confirmation and request fresh IdP auth.
- `GET /auth/oidc/callback` — validate the response, map the external identity
  to the linking user or provision an allowlisted SSO-only viewer, then start
  the normal Uppies session.
- `POST /admin/auth/oidc/unlink` — remove an identity owned by the current
  account.

The authorization-code flow uses random `state`, PKCE, and an OIDC `nonce`.
State is bound to the initiating browser with an HTTP-only `SameSite=Lax` cookie
and to a one-time transaction stored by hash in the database. Transactions
expire after ten minutes. The OIDC client validates ID-token signature, issuer,
audience, expiry, and nonce. The top-level GET callback fits the existing
`SameSite=Lax` session cookie.

Identity linking is only available to an authenticated user and is protected
by the existing cross-origin middleware. The callback never links by matching
email; the initiated transaction carries the account ID to link. Linking
requires the current Uppies password and a fresh provider authentication. The
client requests `prompt=login` and `max_age=0` and requires a recent
`auth_time` claim, which proves recent authentication but not password entry.

### 3. Sessions and login UI

After a validated OIDC identity resolves to a local `userID`,
`internal/web/oidc.go` calls `startSession` from `internal/web/auth.go`. Role
middleware preserves session hashing, expiry, cookie attributes, and logout.
Admin-only routes are reserved for admins, monitor writes are available to
admins and editors, and viewers have read-only access to the monitor list.

`internal/web/templates/login.html` shows an SSO form only when configured.
Local password login remains available as a recovery path. API bearer-token
authentication remains separate and unchanged.

### 4. Identity persistence and enrollment

`internal/store/oidc.go` maps the exact `(issuer, subject)` pair to a local user
and stores a verified email only for display. It does not persist provider
tokens. A user can link at most one identity per issuer.

OIDC sign-in rechecks the verified email domain each time. New eligible
identities create a separate SSO-only viewer account whose username is based on
the verified email; there is no account merge or automatic linking by email.
Existing local accounts link from **Profile** after confirming their current
password and freshly authenticating at the provider.

OIDC persistence is schema step 39 for SQLite and backend schema version 39 for
PostgreSQL, MariaDB, Turso SQLite, and TursoPG. Steps/versions 27–38 are kept
for upstream monitor, status-page, and maintenance changes. Existing auth-branch
databases at the former versions 27–28 are detected and advanced through those
upstream migrations before reaching the new OIDC migration. Step/version 40
adds roles, administrator-managed contact email, and password-reset tokens.

## Validation and open questions

- `internal/identity/oidc_test.go` uses a local mock issuer to cover discovery,
  PKCE, code exchange, signature/audience/nonce validation, and TLS policy.
  `internal/web/oidc_test.go` covers login/link/unlink, replay protection,
  provisioning, local redirects, and a `rapid` property test.
- `internal/store/oidc_test.go` covers account mapping, uniqueness, one-time
  transaction consumption, expiry, and migration preservation.
- This supports one configured OIDC provider. Multiple providers, SAML, and
  group-to-role claims are not implemented. SAML is a distinct protocol and
  should not be implied by Google/OIDC login.
