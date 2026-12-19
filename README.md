# uppies

uppies is a self-hosted uptime monitor with **a public status page for each project**. the same monitor can appear on several pages, and the homepage shows uptime and recent incidents across them.

[see it live](https://status.ryana.dev/) • [try the demo](https://tryuppies.ryana.dev/) • [user guide](https://uppies.ryana.dev/docs/) • [api reference](https://uppies.ryana.dev/api/) •  [join the discord](https://discord.gg/k2fbt8aCc2)

![Uppies homepage with uptime bars for Linkbed, Pawl and Domains](docs/status-page.png)

## features
- monitor websites, dns, mail servers, databases and [docker or podman containers](#container-monitors)
- catch missed jobs and certificates about to expire
- send alerts to discord, slack, email* (requires setup) or a webhook
- send a heartbeat to another monitor to check on uppies itself
- give each project its own domain and branding
- 88x31 badges for your monitors/status pages
- very customizable!!
- granular as much as you want it to be
- clean ui (i am still working on it)
- fast
- uppies

## run it!

```sh
git clone https://github.com/schmayterling/uppies.git
cd uppies
docker compose -f compose.sqlite.yaml up -d
```

to build from source, use go 1.27.4 or newer.

```sh
go build -o uppies ./cmd/uppies
./uppies -addr 127.0.0.1:8080 -db uppies.db
```

open [localhost:8080](http://localhost:8080) to create your admin account, then add a monitor and put it on a status page.

for a public install, use an https reverse proxy that forwards `Host` and `X-Forwarded-Proto`, and set `UPPIES_TRUSTED_PROXIES` to the proxy's IP or CIDR (for example `172.18.0.1` or `172.18.0.0/16` in compose). Forwarded headers are honored only from trusted proxies; without this setting cookies are not marked `Secure` behind a proxy.

On a fresh install anyone who can reach the setup page can claim the first admin account, so complete setup immediately — and for any install exposed beyond loopback before setup, set `UPPIES_SETUP_TOKEN` to a random ≥32-byte value first; the setup form then requires that code (remove the variable afterwards).

## Optional OpenID Connect sign-in

Uppies can use an OpenID Connect provider for browser sign-in. Set all four
environment variables to enable it:

```sh
UPPIES_OIDC_ISSUER=https://accounts.google.com
UPPIES_OIDC_CLIENT_ID=...
UPPIES_OIDC_CLIENT_SECRET=...
UPPIES_OIDC_REDIRECT_URL=https://status.example.com/auth/oidc/callback
UPPIES_OIDC_ALLOWED_DOMAINS=example.com,ops.example.net
```

Register the exact redirect URL with the provider. The redirect URL must use
HTTPS, except for localhost development. For Google, register a web OAuth
client and use `https://accounts.google.com` as the issuer. The issuer is
discovered from OIDC metadata on the first sign-in attempt, so a temporary
provider outage does not prevent Uppies or local-password sign-in from starting.

Local username/password sign-in remains available. Configure one or more exact
email domains under **Instance → OIDC sign-in**. Only verified email addresses
at those domains can sign in; an empty list blocks SSO. Existing local users
can explicitly link an identity from **Profile** after confirming their
current Uppies password and signing in again at the identity provider. A new
SSO identity at an allowed domain creates a separate SSO-only **viewer**
account named after its email; it is not automatically linked to a local
account with the same email.

The initial setup account is an administrator. Admins can add and manage
accounts with the **admin**, **editor**, or **viewer** role. Editors can manage
monitors, status pages, incidents, maintenance windows, and alert channels.
Viewers can read the overview, monitors, status pages, and alerts, but cannot
make changes; monitor targets and alert destinations are hidden from viewers.
Each signed-in user can choose a personal admin-page theme and accent under
**Appearance**; the session-authenticated `POST /admin/appearance/preferences`
updates only that account. Sign-in and public-page settings remain
administrator-managed.
All pre-existing accounts are migrated as admins to preserve their current access.
User and API-token IDs are sequential integers used only in admin-only URLs (`/admin/users/{id}`, `/admin/api-tokens/{id}`). They never appear in API responses or public links, and access never depends on their secrecy — every such route requires an admin session. Predictable IDs are accepted (AUTH-25); revisit if IDs are ever exposed outside the admin UI.
Every user has a separate **Profile** page for changing their username and
password, linking identities, and deleting their own account. Contact email is
administrator-managed because it is the destination for password-reset links.

Admins can set a user's password directly or email a one-time reset link. Email
resets require SMTP (`-smtp-addr`, `-smtp-from`, and optionally
`UPPIES_SMTP_USERNAME` / `UPPIES_SMTP_PASSWORD`), a contact email on the
account, and `UPPIES_PUBLIC_URL` set to the install's HTTPS origin (HTTP is
allowed for localhost development). Reset links expire after 30 minutes and
can be used once. Changing an account's contact email address follows a
two-address confirmation when mail is configured: the new address must
confirm via an emailed link (valid 24 hours, single use) before it becomes
live, and the previous address is notified of the request and of the
change. Without mail configuration, admins set the address directly as
before.

**Profile** also lists your signed-in sessions (device IP and browser,
sign-in and last-active times) with per-session revoke and a
sign-out-everywhere-else action; sessions idle out after 24 hours even
though they can live 30 days in total. SSO-only accounts re-authenticate
with their identity provider to unlink an identity or perform
admin/token actions that would otherwise ask for a local password.

`UPPIES_OIDC_ALLOWED_DOMAINS` can set the same comma-separated or newline-
separated list through the environment. A non-empty environment value
overrides the **Instance** setting; if it is unset or empty, the saved setting
is used.

If you forget a password, `reset-password` prints a new one and signs the account out everywhere. Point it at the server's database, and add `-db-backend` if the server uses one.

```sh
docker compose -f compose.sqlite.yaml exec uppies /uppies reset-password -db /data/uppies.db <username>
./uppies reset-password -db uppies.db <username>
```

[API reference](API.md) · [Roadmap](ROADMAP.md)

## Two-factor authentication (optional, recommended)

Set `UPPIES_MFA_ENCRYPTION_KEY` to a base64-encoded 32-byte key to enable
TOTP two-factor sign-in:

```sh
UPPIES_MFA_ENCRYPTION_KEY=$(head -c 32 /dev/urandom | base64)
```

TOTP secrets are encrypted with this key at rest (AES-256-GCM, one per
account). **Back the key up somewhere safe and treat it like a master
password:** without it, enrolled accounts cannot complete sign-in (the
server fails closed rather than falling back to password-only), and
rotating to a new key requires resetting each enrolled account first.
Accounts re-enroll from **Profile**; enrollment shows recovery codes
once, so save them. When a key is configured, **admin accounts must
enroll** — sign-in diverts them to enrollment and the admin interface
stays locked until they finish. SSO-only accounts are exempt (their
identity provider owns second-factor assurance) but password accounts
that linked an identity are challenged too. If someone loses their
authenticator, reset enrollment from the host (also signs the account
out everywhere; its password is unchanged):

```sh
docker compose -f compose.sqlite.yaml exec uppies /uppies reset-mfa <username>
```

## container monitors

set one environment variable per engine on the uppies server, then restart it. use the socket path as seen by uppies. for [podman](https://docs.podman.io/en/latest/markdown/podman-system-service.1.html), enable `podman.socket` and use its docker-compatible api.

```sh
export UPPIES_CONTAINER_HOST_LOCAL=unix:///var/run/docker.sock
export UPPIES_CONTAINER_HOST_ROOTLESS=unix:///run/user/1000/podman/podman.sock
export UPPIES_CONTAINER_HOST_REMOTE=https://inspect.example.com
```

for compose, mount an existing inspection proxy socket and set `INSPECT_GID` to its numeric group id. the image runs as a non-root user. merge this override with your existing compose file.

```yaml
services:
  uppies:
    environment:
      UPPIES_CONTAINER_HOST_LOCAL: unix:///run/inspect.sock
    volumes:
      - /run/inspect.sock:/run/inspect.sock:ro
    group_add:
      - "${INSPECT_GID:?set the socket group ID}"
```

choose **docker or podman container**. target `local/web`, `rootless/worker` or `remote/<container-id>`. the host alias starts with a lowercase letter and can contain lowercase letters, digits and underscores. use a name to follow a container across replacements.

**engine access is privileged.** prefer a proxy restricted to `GET /v1.44/containers/{id}/json` for approved containers. a read-only socket mount still allows api writes. anyone who can create monitors can check containers on configured hosts. [protect the daemon](https://docs.docker.com/engine/security/protect-access/) and keep plaintext `tcp://host:port` or `http://` behind a trusted local proxy. https uses system trust roots. client certificates are unsupported.

## license

uppies is licensed under the [mit License](LICENSE).
