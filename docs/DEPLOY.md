# Running CalibreFast as a service

This guide covers running CalibreFast on a Linux server with systemd. The service:

- runs the build that `current` points at: [`deploy/update.sh`](../deploy/update.sh) builds each new commit of `master` in its own folder while the server keeps running, so an update costs a restart of a second or two, not the 20–30 seconds of the build;
- with the optional socket unit, keeps the port open while it restarts, so visitors wait a moment instead of getting an error;
- reads its options from a config file, `calibrefast.conf`;
- starts again whenever it stops on its own, including when an admin stops it from the web (**Account menu → Server → Stop server**).

## The config file

Any CalibreFast can read its options from a file instead of the command line:

```bash
cp calibrefast.conf.example calibrefast.conf
./CalibreFast -config calibrefast.conf
```

Each line is `name = value`, with the same names as the [command-line flags](../README.md#getting-started). An on/off flag can be just its name (`allow-writes`). Lines starting with `#` are comments. An option given on the command line as well overrides the file's value. `calibrefast.conf` is in `.gitignore`, so your settings stay out of git and a `git pull` never touches them.

The flags that run a one-off task and exit (`-create-user`, `-admin`, `-empty-recycle-bin`, `-build-thumbnails`, `-restore-backup`), and `-supervise` and `-healthcheck`, only work on the command line. They do read the rest of the options from the file, so `-datadir` and `-basedir` match the server's:

```bash
./CalibreFast -config calibrefast.conf -create-user yourname -admin
```

Secrets (OAuth client secrets, `CF_GOOGLE_BOOKS_KEY`) are environment variables, not options, so they don't show up in process lists. Copy `calibrefast.env.example` to `calibrefast.env` (also ignored by git) and fill in what you use. The systemd unit reads it.

Options can be environment variables too: `CF_` and the option's name in capitals with `_` for `-` (`CF_BASEDIR`, `CF_ALLOW_WRITES=true`). The command line wins over the environment, and the environment over `calibrefast.conf`. So `calibrefast.env` can hold everything, as it does with Docker ([DOCKER.md](DOCKER.md)), but the unit still needs `calibrefast.conf` to exist, even if it's empty. Commands you type yourself don't read `calibrefast.env`: load it first (`set -a; . ./calibrefast.env; set +a`), or they use the default `datadir`. **Put settings in `calibrefast.env` or `calibrefast.conf`, never in the unit file**: copying a newer unit from `deploy/systemd/` replaces it, and anything in it is gone.

## Setting up the systemd service

The steps below install into `/opt/calibrefast`, running as a `calibrefast` user. Change the paths in the unit file if yours differ.

1. **Install Go** (1.27 or newer), for example to `/usr/local/go`. The service builds CalibreFast itself, so Go stays installed.

2. **Create the user and the checkout.** The checkout is used only to run CalibreFast: the update script resets the built files in `static/dist/` before pulling.

   ```bash
   sudo useradd --system --create-home --home-dir /var/lib/calibrefast calibrefast
   sudo git clone https://github.com/iotku/CalibreFast.git /opt/calibrefast
   sudo chown -R calibrefast:calibrefast /opt/calibrefast
   ```

   The `calibrefast` user needs to read (and, with `allow-writes`, write) the Calibre library, and to write `datadir` and `cachedir`.

3. **Write the config** and, if you use them, the secrets:

   ```bash
   cd /opt/calibrefast
   sudo -u calibrefast cp calibrefast.conf.example calibrefast.conf
   sudo -u calibrefast "$EDITOR" calibrefast.conf
   # optional
   sudo -u calibrefast cp calibrefast.env.example calibrefast.env
   sudo -u calibrefast chmod 600 calibrefast.env
   ```

4. **Build once and create the first admin:**

   ```bash
   sudo -u calibrefast PATH=/usr/local/go/bin:$PATH ./deploy/update.sh
   sudo -u calibrefast ./CalibreFast -config calibrefast.conf -create-user yourname -admin
   ```

5. **Install and start the service** and its socket. The socket's `ListenStream` (8080 in the file) is the port from now on; edit it first if yours differs. Without the socket the service works as well, listening on `host` and `port` from `calibrefast.conf` itself.

   ```bash
   sudo cp deploy/systemd/calibrefast.service deploy/systemd/calibrefast.socket /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now calibrefast.socket calibrefast
   ```

   Watch it with `systemctl status calibrefast` and `journalctl -u calibrefast -f`. Once it's ready it logs where it listens: `msg=listening addr=[::]:8080 socket_from="systemd; -host and -port are not used"` with the socket.

### How updates work

Each build gets a folder of its own, so one that fails or is half done never touches the one that runs. [`deploy/update.sh`](../deploy/update.sh) keeps them like this:

```
/opt/calibrefast/                 the git checkout (the "home"): config, data, the script
├── releases/<commit>/            one git worktree per commit, with its binary
├── current -> releases/<commit>  the build the service runs
└── CalibreFast -> current/CalibreFast
```

1. It fetches `origin/$CALIBREFAST_BRANCH` (`master` unless the unit sets otherwise). If `current` is already that commit, it stops there.
2. It checks the commit out in `releases/<commit>/` and runs `go generate ./server` (type-check plus bundles) and `go build -tags sqlite_fts5 -o CalibreFast ./server` there. The running server doesn't notice: its files are in another folder. The binary carries its templates and static files, so a release's checkout is only where it was built.
3. If the build fails, the half-built folder is removed and nothing else changes.
4. If it built, `current` switches to it (atomically), and the home checkout fast-forwards to the same commit. The newest three releases are kept (`CALIBREFAST_KEEP`).

The new build runs once the service restarts. Each release reaches the home's `data/` (and `cache/`, `covers/` if there, and a `pages/` left by an older version, no longer used: remove it yourself once you've upgraded) through links, so relative paths in `calibrefast.conf`, and the default `datadir = data`, mean what they did; absolute paths are clearer.

The unit also runs the script as `ExecStartPre`, with a leading `-` so a failed update (no network, a build error) never keeps CalibreFast down. After an update it finds nothing to do. After **Stop server**, it still pulls and builds then, while the server is down (the slow way, as before).

The first start downloads Go modules and the TypeScript tools, which can take a few minutes (`TimeoutStartSec=15min`). Later builds reuse Go's caches and take seconds to half a minute.

### Stopping, restarting, updating

| You want to… | Do |
|---|---|
| Update to the latest `master` | **Update now** on the Server page, or `sudo -u calibrefast /opt/calibrefast/deploy/update.sh && sudo systemctl restart calibrefast` (builds first: down for a second or two) |
| Update, the slow way | `sudo systemctl restart calibrefast`, or **Stop server** on the Server page (builds while it's down) |
| Go back to the previous build | `sudo -u calibrefast ln -sfn releases/<commit> /opt/calibrefast/current`, then restart (`ls -t releases` lists them, newest first). It stays on that build until a newer commit lands |
| Stop it (it stays stopped) | `sudo systemctl stop calibrefast calibrefast.socket` (the socket alone would start it again on the next visit) |
| Change an option | Edit `calibrefast.conf`, then restart |
| Change the port or addresses | Edit `ListenStream` (one line for each address, e.g. `127.0.0.1:8080`) in `calibrefast.socket` (`systemctl edit --full calibrefast.socket`), then `systemctl restart calibrefast.socket calibrefast` |
| Run another branch | `Environment=CALIBREFAST_BRANCH=…` in the unit (`systemctl edit calibrefast`), then update |

Either way of stopping is clean: CalibreFast stops taking new connections and gives requests in progress (a download, an upload) up to 30 seconds to finish. A connection still open then is cut, and the visitor gets an error (an upload that hadn't finished arriving saves nothing). The handler behind it may be partway through saving, so CalibreFast waits up to 15 more seconds for it to finish before it closes its databases, then exits. On `systemctl stop`, systemd sends `SIGTERM` and waits up to `TimeoutStopSec`, 2 minutes, which covers the longest clean stop.

A stop is usually instant: it only takes long while something is in progress. Restarting during a big upload makes visitors wait (with the socket) or get errors (without it) for up to those 30 seconds.

With `calibrefast.socket`, "stops taking new connections" only means the old process stops accepting them: the port stays open, connections wait in its queue, and the new process answers them once it's up. A restart then shows as a short pause, not an error page. Without the socket, connections are refused from the moment the old process starts stopping until the new one listens.

### Moving from the old layout

Before releases, the service built in the checkout itself and ran `/opt/calibrefast/CalibreFast`. To move:

```bash
cd /opt/calibrefast
sudo -u calibrefast git pull --ff-only
sudo -u calibrefast PATH=/usr/local/go/bin:$PATH ./deploy/update.sh
sudo cp deploy/systemd/calibrefast.service deploy/systemd/calibrefast.socket /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now calibrefast.socket
sudo systemctl restart calibrefast
```

Merge any changes you made to the old unit (paths, user, `CALIBREFAST_BRANCH`) into the new one, and set the socket's port to yours. The old binary is kept as `CalibreFast.old`; delete it once the new one runs. Until the unit is replaced, the old one keeps working: `CalibreFast` in the checkout is now a link to `current`'s binary, and the checkout is kept at the same commit.

### Once, after the Go code moved to `server/`

The server's Go files used to be at the repository root, and the update script from before the move builds `.`. That build fails on newer commits: the server stays on the release it was running, and the checkout stays at the old script. Bring the checkout up to date once by hand, and from then on updates work as before:

```bash
sudo -u calibrefast git -C /opt/calibrefast pull --ff-only
sudo -u calibrefast /opt/calibrefast/deploy/update.sh && sudo systemctl restart calibrefast
```

## Updating and stopping from the web

Admins have **Server** in the account menu (`/admin/server`). The page shows the version that's running and since when, and has **Update now** and **Stop server** buttons. Only admins can open the page or call them (`POST /api/admin/server/update`, `POST /api/admin/server/stop`): editors and users get a 404, as for any admin page, and visitors are asked to sign in.

**Update now** runs `deploy/update.sh` while the server keeps serving, and shows its output as it goes (it's in the journal too, as `update: output` lines). If the build fails, nothing changes and the page says so. If it built something other than what's running, the server stops cleanly and systemd starts it on the new build; the page reloads once the new build answers. If the latest is what's running already, nothing restarts. It's offered only when systemd started the server and `deploy/update.sh` is beside it.

The **Health** card on the same page says how the server is doing, refreshed with the rest of the page every 5 seconds: how many books the catalog holds and when it was last read whole (from the snapshot, a full read, or read again after Calibre changed `metadata.db`) and how long that took; how long cover thumbnails take to make (the median and the slowest 5% of the last 256) and how many wait in the idle-time backlog; the newest backup and its check; whether changes Calibre makes to `metadata.db` are being followed; the memory Go holds against its limit (`GOMEMLIMIT`, or the one set from a container's), and the number of goroutines. A line that needs an admin (the library watch stopped, a backup that couldn't be made) is in bold. A script can get the same as JSON from `GET /api/admin/health` (admins only, with a signed-in admin's session).

The page says whether systemd started the server:

- **Started by systemd:** after **Stop server**, the page waits for the server to come back up (pulled and rebuilt) and reloads.
- **Started with `-supervise`:** the server starts again, on the same binary, and connections wait meanwhile.
- **Anything else:** stopping really stops it. Nothing starts it again until someone does so on the server, and the page warns about this before stopping.

## The log

The server logs to standard error (the journal, under systemd) as `key=value` text:

```
time=2026-12-18T18:08:59.813-08:00 level=INFO msg="blocked cross-origin" method=POST path=/api/admin/server/stop origin=https://evil.example sec_fetch_site=cross-site request_id=waazbcqb
```

`-log-json` (or `log-json` in the config file) writes one JSON object per line instead, for a log collector; durations are then in nanoseconds. Every response carries an `X-Request-Id` header, and every line logged while answering that request ends with the same `request_id`, so a slow request (`msg="slow request"`, logged past 500 ms with its stages) can be followed through the log: `journalctl -u calibrefast | grep request_id=waazbcqb`. Values from books and requests are attributes, quoted when they hold spaces or newlines, so they can't forge a line. Failed sign-ins are logged with the visitor's address (`journalctl -u calibrefast | grep -E 'sign-in failed|too many sign-in|wrong current password'`; behind a proxy, set `-trusted-proxies` or it's the proxy's). Passwords, session tokens, sync keys, one-time links and OAuth codes are never logged (`TestNoSecretsInLogCalls`).

## Backups and restoring

The server backs itself up (`server/backup.go`), into `-backup-dir` (default `backups` in `-datadir`; another disk is better):

- **The app database** (`calibrefast.db`: accounts, reading, bookmarks, highlights, shelves, which exist nowhere else), daily, as `app-YYYYMMDD-HHMMSS.db`.
- **Calibre's `metadata.db`**, weekly, as `library-YYYYMMDD-HHMMSS.db`, and only if it changed since the last one. Calibre's own backups still matter: this is the database, not the books.

The newest 7 of each are kept (`-backup-keep`); `-backups=false` turns them off. Times are UTC. Each is a whole SQLite database made while the server runs (`VACUUM INTO`). An admin can make one now, or download one, under **Backups** on the Server page.

Each new backup is then **checked**: opened read-only for SQLite's `PRAGMA quick_check`, and for an app backup, its `secrets.key` copy (below) must be there and match. The result is in the backup's `.json` (`"check"`), and the Server page shows it beside each one: **OK**, **Failed** with the error, or **Not checked** (made before checks, or still being checked). A failure is logged (`backup: CHECK FAILED`, with the backup's name and the error) and every admin gets a notification. When the copy itself is damaged, the live database it came from (`metadata.db` or `calibrefast.db`) is checked as well, and the error says which: "only this copy is damaged" (make another backup), or "the live … is damaged too". `VACUUM INTO` copies indexes as they are, so a damaged live file damages every backup until it is repaired. For an index fault (`wrong # of entries in index …`, `row … missing from index …`): stop the server and Calibre, copy the file aside, run `sqlite3 metadata.db "PRAGMA integrity_check"`, and if only indexes are named, `sqlite3 metadata.db "REINDEX; PRAGMA quick_check"`. A `UNIQUE` index won't rebuild while two rows clash; merge those first. Damage beyond indexes means restoring a backup that passed its check. Keep one writer per `metadata.db`: Calibre and CalibreFast writing to it at once over a network share, where file locks aren't reliable, is the usual cause. Pruning never removes the newest backup that passed its check, even when the newer ones all failed. The Storage card says how big `-backup-dir` and the Recycling Bin are, measured in the background when the page is open and the last figure is over 10 minutes old, and warns past 20 GB of backups (`-backup-dir-warn-gb`) or 50 GB in the bin (`-recycle-bin-warn-gb`; `0` turns a warning off).

`secrets.key` (the key users' Hardcover sign-ins are encrypted with) is never put in `-backup-dir` or a download: with the database it opens every linked sign-in ([SECURITY.md](SECURITY.md#where-data-is-stored)). It never changes, so only one copy is kept per key, in `secrets.key.d/` beside it in `-datadir`. Each app backup's `.json` says which key it was made with (`"key"`, the start of its SHA-256); without it, users only link Hardcover again.

**Restoring** (`-restore-backup`): stop the server (and Calibre, for `metadata.db`). Under systemd, stop the socket too, or the restore's own check starts the server again: `sudo systemctl stop calibrefast calibrefast.socket`. Run the restore as the server's user (`sudo -u calibrefast …`), or the server can't open the restored files. Then, with the same options as the server (`-config`, or `-datadir`, `-backup-dir` and `-basedir`):

```bash
./CalibreFast -config calibrefast.conf -restore-backup list
./CalibreFast -config calibrefast.conf -restore-backup app-20261218-030000.db
```

`list` shows each backup with its check. Given a name from that list, it:

1. refuses if a server answers on `-host` and `-port` or holds `calibrefast.db` open, or if `metadata.db` is locked (Calibre in the middle of something; close it anyway, since it can't be detected while idle);
2. checks the backup again (`quick_check`, and an app backup's key copy) and refuses one that fails;
3. copies it beside the file it replaces (`calibrefast.db` in `-datadir`, or `metadata.db` in `-basedir`) and checks the copy;
4. renames the current file, and its `-wal`, `-shm` and `-journal` if they're there, to `<file>.before-restore-<UTC time>`: **nothing is deleted**;
5. puts the copy in place: `calibrefast.db` mode `0600`, `metadata.db` with the mode the old one had;
6. for an app backup, puts back the `secrets.key` it was made with from `secrets.key.d/`, renaming the current one aside the same way, unless it's the same key;
7. prints each file it moved and wrote.

Then start the server. An older app database is brought up to date as it starts. After restoring `metadata.db`, books added since the backup are still in their folders; Calibre's **Library maintenance → Restore database** can find them. Remove the `.before-restore-` files yourself once you're happy.

By hand, it's the same: with the server stopped, rename `calibrefast.db` (and any `calibrefast.db-wal`, `-shm`) aside, copy the backup in as `calibrefast.db` (mode `0600`), and if `secrets.key` is gone or differs from the backup's key, copy `secrets.key.d/secrets-<key>.key` to `secrets.key`. For `metadata.db`, the same in the library, with Calibre closed.

## Moving accounts between servers

Users can export their account and import it on another CalibreFast server ([FEATURES.md](FEATURES.md#moving-an-account-to-another-server)). The options, in `calibrefast.conf` (or `CF_…` in `calibrefast.env`):

| Option | Default | What |
|---|---|---|
| `account-export` | on | Users can download their own data (Account → **Export your data**), and a deleted account gets a link to export it. Off: the routes are 404s and the pages say the server doesn't allow it. |
| `account-import` | on | Users can bring their data from another server (`/account/move`). Off: as above. |
| `account-import-part-mb` | `95` | The largest part one import request may send, in MB (1,000,000 bytes). A bigger one gets 413. Keep it under your proxy's upload limit. |
| `account-import-max-mb` | `250` | How much one user's imports may store in all, in MB, counting what was actually written. For the account's lifetime: deleting doesn't give it back; an admin can reset a user's count. Must be above 0. |
| `account-import-max-placeholders` | `20000` | The most books not in this library (placeholders of their own) one user may have from imports. |
| `account-delete-grace` | `168h` | How long an account its owner deleted stays, locked, before it's purged. Until then an admin can restore it and its owner can export it with the link they were given. `0` deletes it at once, with nothing to restore or export. |

**Leave export and import on.** Without export, your users can't take their reading, highlights and notes anywhere else: they're locked in to your server. Without import, nobody can bring theirs. If it's the cost that worries you (disk, CPU), lower `account-import-max-mb` or `account-import-max-placeholders` instead; exports are already limited to one at a time and 6 an hour per user, imports to one at a time per user and one on the whole server (others wait their turn), 30 an hour and 30 previews an hour. An import writes a part in batches of about 200 books, so the server keeps answering everyone else while it runs; a part that fails partway may be partly stored, and the user completes it by sending it again (at no extra allowance).

**Behind Cloudflare** (or another proxy with a body limit): Cloudflare's free plan refuses a request body over 100 MB, and paid plans have limits of their own. Exports come in parts of 50 MB at most, so each part goes through in one request (the part size isn't a user choice; `?part_mb=` on `/account/export` still sets it). On the receiving server, set `account-import-part-mb` to the proxy's limit or less (e.g. `account-import-part-mb = 95` behind Cloudflare's free plan; lower for nginx's `client_max_body_size` if you set one smaller). Book uploads (`/upload`, adding formats to a book, and adding files to a placeholder) automatically batch multi-file uploads and split large files into 20 MB chunks (`upload-chunk-mb`, `1`–`95`), so they fit under Cloudflare's 100 MB cap by default; lower `upload-chunk-mb` if a proxy has a smaller limit. Downloads aren't limited this way, only uploads.

## Without systemd

The update script and the config file work anywhere:

```bash
./deploy/update.sh && ./CalibreFast -config calibrefast.conf
```

(`./CalibreFast` is a link to `current/CalibreFast`, and the checkout is kept at the commit it was built from.) Any supervisor that restarts a process when it exits (launchd, runit, s6, supervisord, a container's restart policy) can take systemd's place. Have it run the line above, so that it restarts on exit status 0 too.

Without one, `./CalibreFast -supervise -config calibrefast.conf` keeps the port open and starts the server again when it stops, after **Stop server** or a crash (it gives up after five failures in a row). It runs the same binary again, so **Update now** isn't offered: run `deploy/update.sh`, then stop and start it.

## Problems in the library

**`series_index … isn't a number; read as 1` in the log.** Calibre stores a book's number in its series as a number, but other tools (and uploads to CalibreFast before this was fixed) could leave text such as `two` in `books.series_index`. CalibreFast reads such a book as number 1 in its series and logs it each time it reads the library: the first 20 books by id and title, then how many more. It never changes `metadata.db` to fix them. To list them all, stop anything writing to the library and run:

```bash
sqlite3 metadata.db "SELECT id, title, series_index FROM books WHERE typeof(series_index) NOT IN ('real','integer') OR abs(series_index) = 9e999"
```

Then set each book's number in Calibre or in CalibreFast's editor (saving it writes a proper number).
