# uppies

Uppies is a self-hosted uptime monitor with **a public status page for each project**. The same monitor can appear on several pages, and the homepage shows uptime and recent incidents across them.

[See it live](https://status.ryana.dev/)

![Uppies homepage with uptime bars for Linkbed, Pawl and Domains](docs/status-page.png)

## Run it

From a checkout, start Uppies with Docker Compose. It keeps the SQLite database in a Docker volume.

```sh
docker compose -f compose.sqlite.yaml up -d
```

To build from source, use Go 1.27.4 or newer.

```sh
go build -o uppies ./cmd/uppies
./uppies -addr 127.0.0.1:8080 -db uppies.db
```

Open [localhost:8080](http://localhost:8080) to create your admin account, then add a monitor and put it on a status page.

For a public install, use an HTTPS reverse proxy that forwards `Host` and `X-Forwarded-Proto`.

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
Every user has a separate **Profile** page for changing their username and
password, linking identities, and deleting their own account. Contact email is
administrator-managed because it is the destination for password-reset links.

Admins can set a user's password directly or email a one-time reset link. Email
resets require SMTP (`-smtp-addr`, `-smtp-from`, and optionally
`UPPIES_SMTP_USERNAME` / `UPPIES_SMTP_PASSWORD`), a contact email on the
account, and `UPPIES_PUBLIC_URL` set to the install's HTTPS origin (HTTP is
allowed for localhost development). Reset links expire after 30 minutes and
can be used once.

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

## License

Uppies is licensed under the [MIT License](LICENSE).
