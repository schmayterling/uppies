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

for a public install, use an https reverse proxy that forwards `Host` and `X-Forwarded-Proto`.

[Import from Uptime Kuma](docs/kuma-import.md) · [API reference](API.md) · [Roadmap](ROADMAP.md)

## license

uppies is licensed under the [mit License](LICENSE).
