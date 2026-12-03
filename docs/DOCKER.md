# Running CalibreFast in Docker

The repository has a `Dockerfile` and a `compose.yaml`. The image is built on your machine: none is published. It runs the server under `-supervise`, which keeps the port open and starts the server again when it stops, so **Stop server** on the Server page and crashes don't refuse connections. An optional Caddy proxy does the same while the container itself is replaced for an update.

## First run

```bash
git clone https://github.com/iotku/CalibreFast.git
cd CalibreFast
cp calibrefast.env.example calibrefast.env   # options and secrets; see below
chmod 600 calibrefast.env
```

Tell compose where the library is (the folder with `metadata.db`) in a file named `.env` next to `compose.yaml`. Compose reads it by itself, and git ignores it:

```bash
CALIBRE_LIBRARY=/srv/calibre/library
PUID=1000    # the user and group the server runs as: the library's owner
PGID=1000
# CALIBREFAST_PORT=8080
```

Create the first admin, then start:

```bash
docker compose build
docker compose run --rm -it calibrefast -create-user yourname -admin   # asks for a password
docker compose up -d
```

Open `http://localhost:8080`. `docker compose logs -f` shows the server's log.

## Folders

| In the container | What | In `compose.yaml` |
|---|---|---|
| `/library` | the Calibre library | `CALIBRE_LIBRARY`, read-only (`:ro`) |
| `/data` | CalibreFast's own database (accounts, favorites, progress, shelves) and its backups | volume `data` |
| `/cache` | cover thumbnails | volume `cache` |

**Changing the library** (`CF_ALLOW_WRITES=true`): remove `:ro` from the library's line, and make sure `PUID`/`PGID` can write it. The server runs as that user, never as root.

**Backups** go to `/data/backups` by default, which is inside the same volume as the data. A folder on another disk is better: mount one (`- /srv/backups/calibrefast:/backups`) and set `CF_BACKUP_DIR=/backups`.

**A watched folder** for new books: mount it (`- /srv/calibre/incoming:/watch`) and set `CF_WATCH_DIR=/watch` (it needs `CF_ALLOW_WRITES=true`). Docker Desktop and network shares may not report new files: add `CF_WATCH_DIR_FORCE_POLLING=true`.

The named volumes start out owned by user 1000. With another `PUID`, use folders of your own (bind mounts owned by that user) for `/data` and `/cache` instead.

## Configuration

Everything goes in `calibrefast.env`. Every option is `CF_` and its name in capitals with `_` for `-`: `-allow-writes` is `CF_ALLOW_WRITES=true`, and `-public-url` is `CF_PUBLIC_URL=https://…`. `./CalibreFast -help` lists the options, and `calibrefast.env.example` shows the common ones and the secrets (OAuth, Google Books, Hardcover). After changing it, run `docker compose up -d` to restart with the new values.

A `calibrefast.conf` works too: mount it and set `CF_CONFIG` to its path. The environment wins over the file.

## Stopping and restarting

- **Stop server** on the Server page: the server stops cleanly and the supervisor starts it again within a second or two. Connections meanwhile wait.
- `docker compose restart`, `docker compose down`: the container stops, which takes up to two minutes if work is in progress (`stop_grace_period`), and the port is closed until it's back.

## Updating

**Update now** on the Server page doesn't work in a container, because an image can't rebuild itself. Update from the checkout:

```bash
git pull
docker compose build
docker compose up -d
```

The server is down while the new container starts: a few seconds, longer for a big library. With the proxy below, requests wait instead of failing.

## The proxy (optional)

```bash
docker compose --profile proxy up -d
```

This starts [Caddy](https://caddyserver.com/) in front of CalibreFast (`deploy/caddy/Caddyfile`). While the calibrefast container is replaced, Caddy holds requests for up to a minute until the new one answers.

- Set `CALIBREFAST_SITE=books.example.com` in `.env` for HTTPS: Caddy gets a certificate from Let's Encrypt, so the domain must point at this machine and ports 80 and 443 must be reachable. Set `CF_PUBLIC_URL=https://books.example.com` in `calibrefast.env` to match. Without it, Caddy serves plain HTTP on port 80.
- With the proxy, you can remove calibrefast's own `ports:` so that only Caddy is reachable.

**Visitors' addresses.** The limits per address (sign-in attempts, KOReader and OPDS sign-ins) need to tell visitors apart. Behind Caddy, every request comes from Caddy's address, so the server reads the visitor's address from Caddy's `X-Forwarded-For` header (`-trusted-proxies`, README).
- It does that only for Caddy's own address, which `compose.yaml` fixes at `172.31.250.10` on a network of its own (`172.31.250.0/24`). It sets `CF_TRUSTED_PROXIES` to match, in `compose.yaml` itself, where it wins over `calibrefast.env`.
- If that network clashes with one of yours, set `CALIBREFAST_SUBNET` and `CALIBREFAST_PROXY_IP` (an address inside it, other than `.1`) in `.env`.
- Don't trust the whole network: on Docker Desktop, connections to the published port come from inside it too, so anyone could fake the header that way.

Without the proxy, Docker Desktop's port forwarding makes every visitor look like one address, and the limits count them together. On Linux, the server sees visitors' own addresses.

## Running without compose

```bash
docker build -t calibrefast .
docker run -d --name calibrefast -p 8080:8080 --env-file calibrefast.env \
  -v /srv/calibre/library:/library:ro -v calibrefast-data:/data -v calibrefast-cache:/cache \
  --stop-timeout 120 --restart unless-stopped calibrefast
```
