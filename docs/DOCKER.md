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

Without `CALIBRE_LIBRARY`, compose uses `./library`. If that folder doesn't exist Docker makes an empty one, and the server stops with `metadata.db not found`, over and over.

**Changing the library** (`CF_ALLOW_WRITES=true`): remove `:ro` from the library's line, and make sure `PUID`/`PGID` can write it. The server runs as that user, never as root.

**Backups** go to `/data/backups` by default, which is inside the same volume as the data. A folder on another disk is better: mount one (`- /srv/backups/calibrefast:/backups`) and set `CF_BACKUP_DIR=/backups`.

**A watched folder** for new books: mount it (`- /srv/calibre/incoming:/watch`) and set `CF_WATCH_DIR=/watch` (it needs `CF_ALLOW_WRITES=true`). Docker Desktop and network shares may not report new files: add `CF_WATCH_DIR_FORCE_POLLING=true`. Changes Calibre makes to `metadata.db` can be missed the same way: `CF_WATCH_LIBRARY_POLL=1m` looks for them every minute.

The named volumes start out owned by user 1000. With another `PUID`, use folders of your own (bind mounts owned by that user) for `/data` and `/cache` instead.

## Configuration

Everything goes in `calibrefast.env`. Every option is `CF_` and its name in capitals with `_` for `-`: `-allow-writes` is `CF_ALLOW_WRITES=true`, and `-public-url` is `CF_PUBLIC_URL=https://…`. `./CalibreFast -help` lists the options, and `calibrefast.env.example` shows the common ones and the secrets (OAuth, Google Books, Hardcover). After changing it, run `docker compose up -d` to restart with the new values.

A `calibrefast.conf` works too: mount it and set `CF_CONFIG` to its path. The environment wins over the file. Leave `CF_PORT`, `CF_BASEDIR`, `CF_DATADIR` and `CF_CACHEDIR` as the image sets them, since compose.yaml's ports and folders match them; `CALIBREFAST_PORT` in `.env` changes the port on the host. Leave `CF_HOST` unset too: inside the container it means the container's own addresses. To listen on one address of the host, put it in compose.yaml's `ports:` (`"127.0.0.1:8080:8080"`).

### Moving accounts

Users can export their account and import it on another server. It's on by default; the options are `CF_ACCOUNT_EXPORT`, `CF_ACCOUNT_IMPORT`, `CF_ACCOUNT_IMPORT_PART_MB` (95), `CF_ACCOUNT_IMPORT_MAX_MB` (250), `CF_ACCOUNT_IMPORT_MAX_PLACEHOLDERS` (20000) and `CF_ACCOUNT_DELETE_GRACE` (`168h`), described in [DEPLOY.md](DEPLOY.md#moving-accounts-between-servers).

- **Don't turn export or import off** (`CF_ACCOUNT_EXPORT=false`): users would be locked in to your server, unable to take their reading elsewhere. Lower `CF_ACCOUNT_IMPORT_MAX_MB` or `CF_ACCOUNT_IMPORT_MAX_PLACEHOLDERS` if the cost is the worry.
- **Behind Cloudflare's free plan**, uploads over 100 MB are refused. Exports come in parts of at most 50 MB, so the default `CF_ACCOUNT_IMPORT_PART_MB=95` fits; a proxy that takes less than 50 MB needs `CF_ACCOUNT_IMPORT_PART_MB` set to its limit, and exports made with `?part_mb=` smaller. Book uploads automatically batch multi-file uploads and split large files into 20 MB chunks (`CF_UPLOAD_CHUNK_MB`, `1`–`95`), so they fit under Cloudflare's 100 MB cap by default; lower `CF_UPLOAD_CHUNK_MB` if a proxy takes less.

### Memory

A memory limit on the container (`mem_limit: 2g` in compose.yaml, or `--memory 2g`) is fine for any library: large books are read in pieces, and opening a PDF in the reader never loads it whole on the server. The exceptions, each only for as long as the work takes:

- **A PDF in the import queue** is loaded whole to look for its cover. PDFs over 64 MB are skipped, and get their cover on the review page, in the browser.
- **A Kindle book** being converted for the reader holds its decompressed text, at most 128 MB. The file itself is read in pieces, and one book is converted at a time.
- **A CBR comic** can need up to 256 MB to unpack.

The server sets Go's own memory limit to 90% of the container's; set `GOMEMLIMIT` (e.g. `GOMEMLIMIT=1500MiB`) in calibrefast.env to choose another.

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

By default the server sees every request as coming from the proxy's address, so limits per address (sign-in attempts, KOReader and OPDS sign-ins) apply to everyone behind it together. Set `CF_TRUSTED_PROXIES` to the compose network's range (`docker network inspect` shows it, e.g. `172.18.0.0/16`) and they count visitors' own addresses. Do this only with calibrefast's own `ports:` removed: someone who reaches the server without the proxy could otherwise claim any address. Docker Desktop's port forwarding makes every request come from one address too, even without the proxy. On Linux without the proxy, the server sees visitors' own addresses.

## Running without compose

```bash
docker build -t calibrefast .
docker run -d --name calibrefast -p 8080:8080 --env-file calibrefast.env \
  -v /srv/calibre/library:/library:ro -v calibrefast-data:/data -v calibrefast-cache:/cache \
  --stop-timeout 120 --restart unless-stopped calibrefast
```
