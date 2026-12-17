<p align="center">
  <img src="web/public/favicon.svg" alt="" width="96" height="96">
</p>

<h1 align="center">slskdpp</h1>

<p align="center">
  <a href="https://github.com/kiesxoxo/slskdpp/actions/workflows/ci.yml"><img src="https://github.com/kiesxoxo/slskdpp/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
</p>

A small, headless [Soulseek](https://www.slsknet.org/) client with a web UI. It
is a single static binary of about 12 MB with the UI built in, and it idles at
around 30 MB of memory while sharing 100,000 files.

It does what you would expect from a Soulseek client, and focuses on four
things:

- **Light.** One static Go binary and SQLite on disk, with no runtime to install.
- **Better search.** Results stream in, grouped into albums across users and
  ranked so free slots, short queues and fast peers come first. You can filter
  by format, bitrate, slots and file count, and download a whole folder in one
  click.
- **Downloads that finish.** The queue survives restarts and partial files
  resume. Failures are retried with backoff. When a user refuses a file or stays
  offline, slskdpp searches for the same file elsewhere, and once it finds one
  file it moves the rest of the folder to the same user.
- **Automation.** There is a REST API with API keys, a wishlist that keeps
  searching and can download the best match, hooks and webhooks that run when
  downloads finish, and an slskd-compatible API so tools like
  [soularr](https://github.com/mrusse/soularr) work unchanged.

> **Status:** young. Every part is covered by tests, including CI runs of two
> full instances talking to each other through a test server, and it has been
> exercised against a simulated network. It has not had much time on the real
> Soulseek network yet, so expect rough edges and please report them.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/search-dark.png">
  <img src="docs/screenshots/search-light.png" alt="Search results grouped into albums, with one album open">
</picture>

## Contents

- [Quick start](#quick-start)
- [Configuration](#configuration)
- [The web UI](#the-web-ui)
- [Automation](#automation)
- [Using it with soularr and other slskd tools](#using-it-with-soularr-and-other-slskd-tools)
- [Networking](#networking)
- [Building from source](#building-from-source)

## Quick start

You need a Soulseek account (any username and password will do: the server
creates the account on first login).

### Docker

Images for amd64 and arm64 are published on GitHub's registry as
`ghcr.io/kiesxoxo/slskdpp`, tagged `latest`, by version (`0.1.0`) and by minor
version (`0.1`).

```bash
docker run -d --name slskdpp \
  -p 5030:5030 -p 2234:2234 \
  -v /srv/slskdpp:/data \
  -v /srv/music:/music:ro \
  -e SLSKDPP_USERNAME=me -e SLSKDPP_PASSWORD=secret \
  -e SLSKDPP_WEB_PASSWORD=changeme \
  ghcr.io/kiesxoxo/slskdpp:latest
```

Open <http://localhost:5030>, log in as `slskdpp` with your web password and add
`/music` under **Shares**. The container runs as UID 65532, so `/srv/slskdpp`
must be writable by it (`sudo chown 65532:65532 /srv/slskdpp`). Downloads land
in `/srv/slskdpp/downloads`.

For a config file, mount it at `/config/slskdpp.yaml`. The default image has no
shell, so [hook commands](#hooks) cannot run in it; webhooks still work. Use
the `-alpine` tags (such as `latest-alpine`) if you need commands.

With Compose:

```yaml
services:
  slskdpp:
    image: ghcr.io/kiesxoxo/slskdpp:latest
    restart: unless-stopped
    ports: ["5030:5030", "2234:2234"]
    volumes:
      - /srv/slskdpp:/data
      - /srv/music:/music:ro
    environment:
      SLSKDPP_USERNAME: me
      SLSKDPP_PASSWORD: secret
      SLSKDPP_WEB_PASSWORD: changeme
```

### Binary

Download the archive for your system from the
[releases page](https://github.com/kiesxoxo/slskdpp/releases) and unpack it. It
holds the binary, this README, an example config and, for Linux, a systemd
unit. Only the Linux builds have been tested so far. You can also
[build it yourself](#building-from-source).

```bash
cp slskdpp.example.yaml slskdpp.yaml   # set soulseek.username and password
```

```bash
./slskdpp -config slskdpp.yaml
```

To check your account before anything else:

```bash
./slskdpp -config slskdpp.yaml -check-login
```

### systemd

[`packaging/slskdpp.service`](packaging/slskdpp.service) is a hardened unit;
the comments at its top show how to install it. It keeps its state and
downloads in `/var/lib/slskdpp` and reads its config from
`/etc/slskdpp/slskdpp.yaml`.

## Configuration

Everything lives in one YAML file. See
[`slskdpp.example.yaml`](slskdpp.example.yaml) for every option with comments.
A missing file is fine, because every setting has a default or an environment
variable:

| Variable | Setting |
|---|---|
| `SLSKDPP_USERNAME`, `SLSKDPP_PASSWORD` | Soulseek account |
| `SLSKDPP_SERVER` | Soulseek server (default `server.slsknet.org:2242`) |
| `SLSKDPP_LISTEN_PORT` | port other users connect to (default 2234) |
| `SLSKDPP_DATA_DIR` | database and state (default `data`) |
| `SLSKDPP_DOWNLOADS_DIR`, `SLSKDPP_INCOMPLETE_DIR` | default `<data>/downloads`, `<data>/incomplete` |
| `SLSKDPP_WEB_LISTEN` | web UI address (default `:5030`) |
| `SLSKDPP_WEB_USERNAME`, `SLSKDPP_WEB_PASSWORD` | web login (default user `slskdpp`) |
| `SLSKDPP_API_KEY` | an API key for scripts |
| `SLSKDPP_WEB_TRUSTED_PROXIES` | reverse proxies, comma-separated; see [Networking](#networking) |
| `SLSKDPP_WEB_URL_BASE` | serve under a path such as `/slskd`; see [Networking](#networking) |
| `SLSKDPP_METRICS_ENABLED`, `SLSKDPP_METRICS_USERNAME`, `SLSKDPP_METRICS_PASSWORD` | Prometheus metrics; see [Metrics](#metrics) |
| `SLSKDPP_LOG_LEVEL` | `debug`, `info`, `warn` or `error` |

If `web.password` is empty, slskdpp makes up a password at startup and prints
it on the console (standard error, which `docker logs` shows), but not in the
log files. Changing the web username or password logs everyone out.

Shares can be listed in the config as `"/path"` or `"Name=/path"` (`Name` is
what other users see), or added and removed on the **Shares** page. Hidden
files are never shared, nor are slskdpp's own database, session key, logs,
partial downloads and config file, even inside a shared folder. Changes on
disk are picked up as they happen.

## The web UI

- **Search.** Results arrive live in a sortable table, grouped into albums
  across users. Each row shows the quality at a glance (such as `FLAC 24/96`
  or `MP3 320`, coloured by tier), track count, size, total length, the best
  user and how many others have it, their upload speed and whether a slot is
  free. Open a row to compare every user's copy, see the tracklist and tick
  the files you want, or download the whole folder in one click. Filter by
  text (`-word` leaves things out), format, quality, free slots, track count
  and user; turn off album grouping to see every user's folder on its own; or
  expand all results at once. Files you already have queued or downloaded are
  marked.
- **Browse.** A user's whole share as a folder tree you can filter, with the
  same file list and selection as search.
- **Downloads.** Progress grouped by folder with time left, place in the
  uploader's queue, retry countdowns, and which source is being tried. Filter
  by active, done or failed; cancel, retry or clear files.
- **Uploads.** Who is downloading from you, the queue in order, and slots in
  use.
- **Wishlist.** Saved searches that keep running; see [below](#wishlist).
- **Shares.** Folders you share, their totals, and rescans.
- **Settings.** API keys, hooks with a test button, and account
  status.

Keyboard shortcuts on the search page: <kbd>/</kbd> focuses the search box,
<kbd>↑</kbd> <kbd>↓</kbd> (or <kbd>j</kbd> <kbd>k</kbd>) move through results,
<kbd>→</kbd> and <kbd>←</kbd> open and close one, and <kbd>d</kbd> downloads
it.

It works on phones too. The theme follows your system, or you can pick light or
dark in the sidebar (under **More** on phones).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/phone-dark.png">
  <img src="docs/screenshots/phone-light.png" alt="Search, an album, downloads and the More menu on a phone">
</picture>

<table>
  <tr>
    <td><picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/downloads-dark.png">
      <img src="docs/screenshots/downloads-light.png" alt="Downloads grouped by folder, with progress and queue places">
    </picture></td>
    <td><picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/browse-dark.png">
      <img src="docs/screenshots/browse-light.png" alt="Browsing a user's share as a folder tree">
    </picture></td>
  </tr>
</table>

## Automation

### API and API keys

Everything the UI does goes through a JSON API under `/api/v1`, with live
updates as server-sent events at `/api/v1/events`. Scripts authenticate with an
API key in an `X-API-Key` header or as `Authorization: Bearer <key>`. Create
keys under **Settings**, where the key is shown once, or set them in
`web.api_keys` or `SLSKDPP_API_KEY`. Keys can do everything except manage other
keys.

```bash
curl -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"query": "aphex twin drukqs"}' http://localhost:5030/api/v1/searches
```

The main endpoints are:

| | |
|---|---|
| `POST /api/v1/searches`, `GET …/{id}/albums` | search, and the deduplicated, ranked albums (filters as query parameters: `formats`, `min_bitrate`, `free_slot_only`, `min_files`, `exclude_users`) |
| `GET /api/v1/users/{user}/browse`, `…/folder?path=` | browse a user, or list one folder |
| `POST /api/v1/downloads/folder` | `{"username", "folder"}`: download a whole folder |
| `POST /api/v1/downloads` | `{"username", "files": [{"path", "size"}]}` |
| `GET /api/v1/downloads`, `POST …/{id}/cancel`, `…/{id}/retry` | the download queue |
| `GET /api/v1/uploads`, `/api/v1/shares`, `/api/v1/wishlist` | the rest of the UI |

### Wishlist

Wishlist entries are searched one at a time, as often as the Soulseek server
allows (it tells clients the interval, usually 12 minutes for accounts without
privileges). Each entry has a query and optional filters. With **download the
best match** on, the first time an album passes the filters slskdpp fetches the
whole folder from the best source and marks the entry done.

### Health and metrics

`GET /health` answers `Healthy`, or `Degraded` while the Soulseek server is
not connected, without a login, as slskd's does. `slskdpp -healthcheck` asks
the running daemon and exits 0 if it answers, which the Docker image uses as
its `HEALTHCHECK` since it has no curl.

### Metrics

With `metrics.enabled`, slskdpp serves Prometheus metrics at `/metrics` (or
`metrics.path`): transfers by state, transfer speeds, the server connection,
share totals and Go runtime figures. With `metrics.username` and
`metrics.password` set they need basic auth; otherwise an API key, which
Prometheus can send as a bearer token:

```yaml
scrape_configs:
  - job_name: slskdpp
    authorization: { credentials: <an slskdpp API key> }
    static_configs: [{ targets: ["slskdpp:5030"] }]
```

### Hooks

When a download finishes, slskdpp can run a command, call a webhook, or both:

```yaml
hooks:
  on_download: ""                                 # after each file
  on_folder: 'beet import -q "$SLSKDPP_PATH"'     # after each folder
  webhook: "https://example.com/slskdpp"          # both, as JSON POSTs
```

Commands run with `sh -c`, one at a time and in order, so a folder's hook
always comes after the hooks for its files. They get these variables:

| Variable | |
|---|---|
| `SLSKDPP_EVENT` | `download.completed` or `folder.completed` |
| `SLSKDPP_PATH` | the local file, or the folder |
| `SLSKDPP_FOLDER` | the local folder |
| `SLSKDPP_USERNAME` | who it came from (comma-separated for folders) |
| `SLSKDPP_REMOTE_PATH` | the file's path on the user's side |
| `SLSKDPP_SIZE` | bytes |
| `SLSKDPP_FILES`, `SLSKDPP_FAILED` | for folders: files completed and failed |

The webhook gets the same fields as JSON (`event`, `path`, `folder`,
`username`, `filename`, `size`, `files`, `failed`, `time`) and is retried a few
times if it fails. **Settings → Send a test event** runs each hook once and
shows you its output.

## Using it with soularr and other slskd tools

slskdpp answers the parts of [slskd](https://github.com/slskd/slskd)'s API that
tools built on it use: searches and their responses; browsing users, their
folders, browse progress, details, online status and address; downloads,
batches and a download's place in the remote queue; uploads; the event log;
your own shares (listing, contents, rescanning); connecting to and
disconnecting from the server; listing (and, if allowed, deleting) what is in
the downloads and incomplete folders; the application state, version, restart
and shutdown; the options (your config shown in slskd's terms, secrets
redacted), reading and rewriting the config file, and moving the listen port;
and recent log records and log files. These live under `/api/v0` with slskd's
field names and states.

As in slskd, deleting files through `/api/v0/files` is off unless
`web.remote_file_management` is `true`, and restarting or shutting down
(`PUT`/`DELETE /api/v0/application`) needs a login, not an API key. Changing
the configuration through `/api/v0/options` is off unless
`web.remote_configuration` is `true`; a rewritten config file applies on the
next restart, while a new listen port (`PATCH /api/v0/options`) applies at
once.

slskdpp also writes its log to daily files in `<data>/logs`, kept for
`log_keep_days` days (7 by default); set `log_files: false` to log to the
console only.

For soularr, set the `[Slskd]` section as you would for slskd:

```ini
[Slskd]
api_key = <an slskdpp API key>
host_url = http://slskdpp:5030
url_base = /
download_dir = /path/to/slskdpp/downloads
```

If slskdpp runs under a path behind a proxy (`web.url_base: /slskd`), set
`url_base = /slskd` to match. `download_dir` must be slskdpp's downloads folder as soularr sees it. Files land
in `<downloads>/<remote folder name>/<file>`, which is where soularr looks.

For the standalone [Lidarr.Plugin.Slskd](https://github.com/allquiet-hub/Lidarr.Plugin.Slskd)
plugin, use a plugin-capable Lidarr build. The following setup was tested
with Lidarr 4.0.0.5294 and plugin 1.1.7.0.

1. Add a dedicated random key to `web.integration_keys` or set
   `SLSKDPP_INTEGRATION_KEY`. These keys allow the slskd search, download,
   user lookup and status operations needed by integrations. They cannot
   administer shares or rewrite configuration.
2. In Lidarr, add Slskd as both an indexer and a download client. Use the
   same host, port (default `5030`), URL base and key in both. Test and
   save each connection.
3. Mount the downloads directory in both containers at the same path or
   configure a remote path mapping in Lidarr. Keep the library separate.
   For cleanup after import, enable `web.remote_file_management` explicitly.
   This allows deletion of downloads, so dedicate the folder to this service.
4. For automatic grabs, enable Slskd in the applicable delay profile under
   **Settings → Profiles → Delay Profiles**. Interactive searches can work
   even when this protocol is disabled.
5. Under **Settings → Media Management**, enable **Rename Tracks** and
   keep the medium number in the multi-disc format, for example
   `{Album Title}/{Medium Format} {medium:00}/{track:00} - {Track Title}`.
   slskdpp preserves disc folders. With renaming off, Lidarr can put two
   tracks named `01.flac` in the same library folder and skip one.

**Repeat grabs after import.** Upstream plugin 1.1.7.0 reuses a download
ID when the same album is grabbed from the same source. Lidarr can then
clear the new files as already imported. The [companion patch](packaging/lidarr/repeat-grab.patch)
keeps the release ID stable for search and blocklisting. It creates a new
download ID per attempt, shared by every disc, and reuses an active attempt.
The plugin chooses this ID before contacting slskdpp, so the fix requires
installing the patched plugin in Lidarr.

Build and test the plugin from the repository root with Docker.

```sh
docker build --output type=local,dest=build/lidarr packaging/lidarr
```

This targets Lidarr 4.0.0.5294 (.NET 10) and pins the plugin source to
[1.1.7.0](https://github.com/allquiet-hub/Lidarr.Plugin.Slskd/commit/5bd351ec1f4c4e739ae3a7724294df2ef6e4b15d).
Stop Lidarr, back up the original DLL outside the plugins directory, replace
`/config/plugins/allquiet-hub/Lidarr.Plugin.Slskd/Lidarr.Plugin.Slskd.dll`
with `build/lidarr/Lidarr.Plugin.Slskd.dll`, then start Lidarr. Adjust
`/config` to your app data path. Plugin updates may replace this local build.

slskdpp advertises slskd 0.26.0 for compatibility with the supported API
subset. Batches can specify nested destinations. The older username-based
enqueue endpoint returns HTTP 409 if the exact target is already taken or
would need renaming. Move the old copy before retrying so an importer cannot
pick up a stale file.

A remote queue that stops acknowledging a request is retried after
`transfers.queue_timeout_minutes` (default 60, set to 0 to disable).
Position updates keep a long queue alive.

For Lidarr's [Tubifarry](https://github.com/TypNull/Tubifarry) plugin, add an
slskd download client pointing at slskdpp with an slskdpp API key. Tubifarry
queues each album as a batch and may name the folder itself (for instance
`Artist - Album` when the remote folder is just `CD1`); those files go straight
into `<downloads>/<that folder>/`. It then reads `/api/v0/events` to find where
each finished file landed.

The event log (`GET /api/v0/events`) records the same events slskd does for
finished downloads, finished folders, finished uploads, and connecting to and
disconnecting from the server. `POST /api/v0/events/{type}` raises a sample
event for testing an integration. The log is kept in the database, trimmed to
the newest 100,000 events. slskdpp has no chat yet, so `PrivateMessageReceived`
and `RoomMessageReceived` only appear when raised as samples.

Tools can authenticate with an API key (`X-API-Key`, or `Authorization: Bearer`
with the key), or log in like slskd: `POST /api/v0/session` with the web
username and password returns a token that lasts 7 days, sent back as
`Authorization: Bearer <token>`. A token has the same rights as logging in to
the web UI. Chat, rooms and telemetry are not implemented.

## Networking

Forward the Soulseek listen port (TCP 2234 by default) to the machine running
slskdpp. Without it, other users can still reach you, but only through
"firewall piercing", and two firewalled users cannot connect at all.

slskdpp joins the distributed search network as a leaf. It receives other
users' searches through a parent and answers them from your shares, but passes
nothing on.

For browser access from outside your network, put the web UI behind a reverse
proxy with HTTPS. Session cookies switch to `Secure` when the proxy sends
`X-Forwarded-Proto: https`. Server-sent events need buffering off; slskdpp
sends `X-Accel-Buffering: no` for nginx.

To serve slskdpp under a path rather than its own host name, set
`web.url_base`, as with slskd's `url_base`. slskdpp then answers under that
path and at the root, so it works whether or not the proxy strips the prefix:

```yaml
web:
  url_base: /slskd
```

```caddy
handle /slskd* {
  reverse_proxy slskdpp:5030
}
```

After 5 failed logins from one address, logins from it are refused for a while.
Behind a proxy every request seems to come from the proxy, so tell slskdpp
which proxies to believe about the real client address. A proxy on the same
machine is trusted already. For one elsewhere, such as in another Docker
container, list it:

```yaml
web:
  trusted_proxies: ["172.16.0.0/12"]   # IPs or CIDR ranges
```

Other users' clients are untrusted too. slskdpp limits incoming peer
connections (1024 in total, 32 per address), drops browse, folder and user info
responses it did not ask for without reading them, and caps how large any
message may be, by type. It decodes only a few large or compressed messages at
a time, and answers only a few requests per user at once. Anyone can connect
claiming any name, so a connection from another user carries nothing we send
them until it comes from the address the server has for them. The upload queue
holds at most `max_queued_per_user` files per user and 10,000 in all.

## Building from source

You need Go 1.26.10 or newer (older Go fetches it automatically) and Node.js 22.

```bash
make build      # web UI (npm) and the static binary in bin/slskdpp
```

```bash
make test       # go test -race ./...
```

```bash
make ui-check   # svelte-check on the UI
```

To work on the UI, run `npm run dev` in `web/` while slskdpp runs on port 5030;
Vite proxies `/api` to it.

`make build-go` builds without rebuilding the UI. Without a built UI the binary
serves a short "UI not built" page, and the API still works.

`slskdpp -version` prints the version the binary was built from.

To release, add a section for the version to [CHANGELOG.md](CHANGELOG.md),
then either push a tag such as `v0.2.0` or run the **Release** workflow from
the Actions tab with that version, which tags the commit for you. The workflow
runs CI, then publishes the binaries, checksums and changelog section as a
GitHub release, and the images on ghcr.io. A tag with a hyphen (`v0.2.0-rc.1`) makes a pre-release and leaves
`latest` alone.

The code is organized as follows:

| | |
|---|---|
| `internal/protocol` | the Soulseek wire format |
| `internal/client` | server session, peer connections, the distributed network |
| `internal/search` | searches, grouping into albums, ranking |
| `internal/transfers` | downloads (queue, resume, retries, other sources) and uploads |
| `internal/shares` | share index (SQLite FTS5), scanning, the share list |
| `internal/audio` | bitrate, length and quality from audio file headers |
| `internal/wishlist`, `internal/hooks` | automation |
| `internal/api` | REST API, events, auth, the slskd-compatible API |
| `internal/app` | wires it all together |
| `web/` | the Svelte UI |
