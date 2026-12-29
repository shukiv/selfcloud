<p align="center">
  <img src="docs/brand/selfcloud-logo.svg" alt="SelfCloud" width="420">
</p>

<h3 align="center">Your own drive, on your own server.</h3>

<p align="center">
  A self-hosted drive written in Go, with its own users, a web interface, an HTTP API,<br>
  and resumable uploads for files up to 100 GB.
</p>

<p align="center">
  <a href="https://github.com/shukiv/selfcloud/actions/workflows/ci.yml"><img src="https://github.com/shukiv/selfcloud/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-AGPL--3.0--or--later-053D8E" alt="Licence: AGPL-3.0-or-later"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/shukiv/selfcloud?color=053D8E" alt="Go version"></a>
  <a href="#quick-start"><img src="https://img.shields.io/badge/runs%20in-Docker-053D8E?logo=docker&logoColor=white" alt="Runs in Docker"></a>
</p>

<p align="center">
  <a href="#why-selfcloud">Why</a> •
  <a href="#features">Features</a> •
  <a href="#quick-start">Quick start</a> •
  <a href="#documentation">Documentation</a> •
  <a href="#contributing">Contributing</a> •
  <a href="#licence">Licence</a>
</p>

<p align="center">
  <img src="docs/screenshots/file-list.png" alt="The SelfCloud web interface: a folder of files in list view" width="900">
</p>

> **Status: early development.** SelfCloud is built in slices from the design in [docs/design.md](docs/design.md).
> No release is published yet: build it from source or build the Docker image yourself, as below.

## Why SelfCloud

- **Your server, your users.** SelfCloud keeps its own accounts, users, sign-in and storage, and depends on no other
  system. An account owner creates users, each one verified before they can sign in.
- **Built for very large files.** Uploads go in pieces that resume after a dropped connection, and downloads resume
  too. The piece size is a setting, so uploads work behind a proxy that caps the size of each request.
- **API first.** Any application can manage SelfCloud through its HTTP API: create and verify users, attach folders,
  upload and download. The API is described in [api/openapi.yaml](api/openapi.yaml).
- **One binary, two ways to run.** A Go server with the web interface built in, or headless with the API only. On a
  host or in Docker.

## Features

<table>
  <tr>
    <td width="55%"><img src="docs/screenshots/file-list.png" alt="Files in list view"></td>
    <td>
      <h3>Files and folders</h3>
      <ul>
        <li>List and tile views, folders, drag and drop</li>
        <li>Search names and the text inside files, with filters</li>
        <li>Starred, Recent, Shared with me and Trash</li>
        <li>Old versions, labels and comments</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/folder-upload.png" alt="A folder upload in progress"></td>
    <td>
      <h3>Uploads that resume</h3>
      <ul>
        <li>Upload single files or whole folders</li>
        <li>Pieces resume after a dropped connection</li>
        <li>The command-line client moves very large files the same way</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/share-dialog.png" alt="The share dialog"></td>
    <td>
      <h3>Sharing</h3>
      <ul>
        <li>Share with people and groups, each with a role: Can view, Can comment, Can upload, Can edit or Manager</li>
        <li>Links with an end date and a password</li>
        <li>Request files: a link that only takes uploads</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/team-space.png" alt="Team spaces"></td>
    <td>
      <h3>Team spaces</h3>
      <ul>
        <li>Shared spaces with their own members</li>
        <li>People and groups managed by the account</li>
        <li>An audit log of what changed and who did it</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/media.png" alt="The music player with its queue"></td>
    <td>
      <h3>Music and video</h3>
      <ul>
        <li>A music player with a queue that keeps playing while you browse</li>
        <li>Video that resumes where you stopped</li>
        <li>A Media view of the drive's music and videos</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/image-viewer.png" alt="The picture viewer"></td>
    <td>
      <h3>Pictures and books</h3>
      <ul>
        <li>A picture viewer with zoom, print and full screen</li>
        <li>An ebook reader built in, and an optional OPDS catalog for ebook apps</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/editor.png" alt="A text file in the editor"></td>
    <td>
      <h3>Text and code</h3>
      <ul>
        <li>Text and code files open with colours and line numbers</li>
        <li>Editors change and save them in the browser</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/storage.png" alt="The storage page"></td>
    <td>
      <h3>Storage at a glance</h3>
      <ul>
        <li>What the files, old versions and trash take</li>
        <li>The largest files, by type</li>
        <li>Quotas per account and per user</li>
      </ul>
    </td>
  </tr>
</table>

And more:

- **Command line.** The `selfcloud` client signs in from a terminal, moves files with `put` and `get`, has an
  interactive shell and a full-screen two-pane browser, and mounts the drive as a folder on Linux
  ([docs/cli.md](docs/cli.md)).
- **For other applications.** Account keys, webhooks, sign-in from another application, and embedding the drive in
  another application's page.
- **For administrators.** `selfcloud fsck` checks the data directory, `selfcloud backup` takes an online snapshot, and
  an admin who forgot the password is recovered from the server's own command line.
- **Installable web app.** The web interface installs as an app on a phone or a computer.
- **Read-only WebDAV**, off by default, to show the files as a network drive.

<p align="center">
  <img src="docs/screenshots/ebook-reader.png" alt="The ebook reader" width="49%">
  <img src="docs/screenshots/team-space-members.png" alt="Sharing a team space with its members" width="49%">
</p>

## Quick start

With Docker:

```sh
docker build -t selfcloud .
docker run -p 8080:8080 -v selfcloud-data:/data selfcloud
```

From source (Go 1.26 or newer, and Node 22 for the web interface):

```sh
make build
./bin/selfcloud serve
```

Open `http://localhost:8080/` for the web interface, or `curl localhost:8080/api/v1/info` for the API. Then follow
[First steps](#first-steps) to make an admin key, an account and its key.

## Documentation

- [docs/design.md](docs/design.md): the design, and every decision behind it.
- [api/openapi.yaml](api/openapi.yaml): the HTTP API, listing only what works today. The file lists (recent,
  starred, shared, trash, folder listings, the largest files and search) take `type` (a file group, `folder` or
  `shortcut`) and a `modified_after` / `modified_before` range.
- [docs/cli.md](docs/cli.md): the command-line client.
- In this file: [Build and run](#build-and-run), [First steps](#first-steps), [Backing up](#backing-up),
  [Remote client](#remote-client), [Mount as a drive](#mount-as-a-drive),
  [Embedding](#embedding-selfcloud-in-another-application), [Configuration](#configuration) and
  [Off by default](#off-by-default).

## Contributing

Bug reports and pull requests are welcome on GitHub. Before a pull request, run `go test ./...` and, in `web/`,
`npm run check`; see [Development](#development). Larger changes start from [docs/design.md](docs/design.md): read the
part your change touches first.

## Build and run

Go 1.26 or newer, and Node 22 for the web interface. The web interface is TypeScript, React 18.3 with
Ant Design 5.29, built with Vite and React Router 7 (`web/`):

```sh
make build            # builds the web interface (web/dist), then the binary that embeds it
./bin/selfcloud serve
```

Open `http://localhost:8080/` for the web interface, or `curl localhost:8080/api/v1/info` for the API.
A checkout with no Node can still build the Go binary: the web interface then shows a page saying it is
not built, because the committed placeholder is what gets embedded.

`make release VERSION=1.2.3` builds both Linux binaries (amd64 and arm64) into `dist/`, with
`dist/SHA256SUMS`; builds are Linux only for now.

The build also writes compressed copies (`.br` and `.gz`) beside each compressible file under `assets/`, and
the server sends the copy a browser asks for. A proxy in front of the server must honour `Vary: Accept-Encoding`,
or pass the app's assets through without caching them: a cache that ignores `Vary` could serve the brotli copy
to a client that takes only gzip.

Developing the web interface:

```sh
make web              # build web/dist only
cd web && npm run dev # Vite on :5173, forwarding /api and /brand to a server on :8080
```

Start the server (`./bin/selfcloud serve`) first. Set `SELFCLOUD_API` to point the dev server
somewhere else. `npm run check` runs the TypeScript compiler, the source checks, the licence and key
checks and the unit tests; `make e2e` builds the binary and runs the browser smoke test. It needs
Chrome or Chromium, found on `PATH` or named by `SELFCLOUD_E2E_BROWSER`.

Or with Docker:

```sh
docker build -t selfcloud .
docker run -p 8080:8080 -v selfcloud-data:/data selfcloud
```

Then `curl localhost:8080/api/v1/info`.

## First steps

An installation admin key manages accounts. Make one on the server (it is printed once):

```sh
./bin/selfcloud admin create-key -name ops
# in Docker: docker exec <container> selfcloud admin create-key -name ops
```

For automated deployments, write a key from `selfcloud admin generate-key` into a secret file
and point `admin_key_file` at it; the server adds it on start.

With the admin key, create an account and an account key for the application that will use it:

```sh
curl -H "Authorization: Bearer $ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"name":"Example","external_id":"customer-42","quota_bytes":53687091200}' \
  localhost:8080/api/v1/accounts
curl -H "Authorization: Bearer $ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"name":"backend"}' localhost:8080/api/v1/accounts/$ACCOUNT_ID/keys
```

`selfcloud admin create-account -name Example` does both in one step.

### Recovering an admin who forgot the password

The `admin` commands work on the data folder, so they need no key, no mail and no running browser
session. With the server running or stopped, an admin who forgot the password can get a new one:

```sh
selfcloud admin users -admins                        # find the admin's ID
selfcloud admin reset-password -user usr_... -link-file reset-link.txt
```

Open the link in a browser and choose a new password. The link works once and expires after
`users.reset_ttl`. The file is created new with mode 0600, and the command refuses to overwrite it.
On a server console with no browser, the temporary method prints a generated password once, and the
admin must change it at the next sign-in:

```sh
selfcloud admin reset-password -user admin@example.com -method temporary -yes
```

`-ttl` sets how long a link works instead of `users.reset_ttl`, from 5m to 168h (link method only).
`-enable` makes a disabled user active again, and only for a user who verified once; a user who
never verified needs `admin verify -enable` first, which sets it back to pending.

The other recovery commands are `selfcloud admin verify -user ID|EMAIL` (a fresh verification link
for a pending user, with the same `-ttl`), `enable`, `disable` and `end-sessions`. `disable` refuses
the last active installation admin and the last active owner of an account, with no override flag.
`disable` and `end-sessions` ask for `-yes` when stdin is not a terminal.

Exit codes: 0 when done; 1 for a refused or failed action, such as a pending or disabled user without
its flag, or a last admin or owner; 2 for bad usage, a missing `-yes`, an email that several users
have (the command lists their IDs), or a password that fails the rules. `selfcloud admin help` lists
the flags. In Docker, prefix each command with `docker exec <container>`.

### Listing accounts and the audit log

`selfcloud admin accounts` lists the accounts, oldest first: id, name, status, external ID, created, users,
used bytes and quota bytes. It filters by `-status active|suspended`, by `-name` (a part of the name, case and
accents ignored) and by `-external-id` (exact). `selfcloud admin audit` lists the audit entries of every account
and of the installation, newest first, with `-account ID`, `-user ID|EMAIL` (the actor or the target),
`-action PREFIX`, `-since RFC3339|DURATION` and `-limit N` (100 by default, 1 to 10000). Both print a tab-separated
table with a header line, need no key, and write no audit row. Exit 2 is a usage error.

`create-account` refuses a name or an external ID with a control character or invalid UTF-8 (exit 2), and `accounts`
and `audit` write each text field with its control characters escaped (`\t`, `\n`, `\r`, `\\`, `\xNN`), so a record is
always one line.

`docs/cli-parity.tsv` pairs each route, each request function of `web/src/lib` and each admin command with its CLI
command or a reason. The Go tests check that every route the server mounts has a route row and each route row names a
mounted route, that a row with no command has a reason, and that the admin commands match their rows. The web test
(`web/src/lib/cliParity.test.ts`) checks that every `/api/v1` path in `web/src` has a route row, that every exported
request function of `web/src/lib` has an `fn` row and every `fn` row names one, that the table has five fields per
line with no repeated key and LF line ends, and that no file outside `web/src/lib` makes a request or builds an
`/api/v1` path, except as an `href` or `src` address. A new route or request function adds its row in the same commit.
The web rule reads the syntax tree and the names in it: a request made under another name, or through a dynamic
property, is not seen. An object member that only names a request function by identifier (`export default { go: g }`,
`{ go: g }`, an alias) is not seen either: it is a reference, not a call, and no code in `web/src/lib` has one today. A URL that `web/src/lib` builds for a link or an image (an `href` or a `src`, such as a content
or thumbnail address) is not counted: the code makes no request for it, and the browser makes the request when the
link is followed or the element loads.

## Checking the data directory

`selfcloud fsck` compares the files under the data directory with the database. It changes no blob, row or derived file, except that `--repair` renames orphan blobs into quarantine; it can run
beside a running server. It renews its read transaction every 500 judgments and reads the row lists a page at a time,
so no single read holds back the server's checkpoints for the whole tree (decision 100). The longest hold measured on
100,000 empty files on a warm cache was 0.26 s. A cold disk or large directories can make a batch longer, and the
integrity check is one read that grows with the database (decision 100). It reports blob files that no row names, rows whose file is missing or the wrong size,
and SQLite's integrity check. Exit status 0 means clean, 1 means findings, 2 means it could not run.

```sh
./bin/selfcloud fsck               # text summary
./bin/selfcloud fsck --json        # one JSON document
./bin/selfcloud fsck --repair      # moves orphan blobs to quarantine/<UTC date>; deletes nothing
# in Docker: docker exec <container> selfcloud fsck
```

`--verify-content` also hashes every file, which reads all the contents and is slow. `--min-age 1h` (the
default) leaves alone files written less than that long ago. How to put a quarantined blob back is in
decision 100 of `docs/design.md`. Files in quarantine are outside the server's deletion guarantees: they stay until an
operator empties the folder. On a network file system, run the check where the clocks agree with the file server, since
a clock difference larger than `--min-age` can make a fresh blob look old (decision 100).

## Backing up

`selfcloud backup --to DIR` writes an online snapshot of the metadata database while the server keeps running, and
`selfcloud backup --check FILE` verifies a snapshot. `--check` needs no configuration file, so a snapshot can be
checked on any machine with the binary. The snapshot is taken with SQLite's `VACUUM INTO` from a read-only
connection, so the live database is never written. It is one file, `selfcloud-<UTC stamp>.db`, mode 0600,
written under a temporary name and published only after it passes `integrity_check`, `foreign_key_check` and the
schema-version check. An existing file is never overwritten. Exit status 0 means good, 1 means the copy failed its
check (or the checked file has problems, each listed), 2 means the command could not run.

```sh
./bin/selfcloud backup --to /backups          # snapshot the database into /backups
./bin/selfcloud backup --to /backups --json   # one JSON document: path, bytes, sha256, schema version, duration
./bin/selfcloud backup --check /backups/selfcloud-20261114T020000Z.db
# in Docker, with /backups a mounted volume:
docker compose exec <service> selfcloud backup --to /backups
```

The snapshot holds the database only. Copy `blobs/`, `keys/` and `brand/` (the uploaded logo and icon; the database
records only their names) with other tools (rsync, restic, ...) **after** the snapshot: committed blobs never change,
and a deleted blob stays on disk for `blobs.delete_grace` (default 7 days, to be set longer than the gap between
backups), so every blob the snapshot refers to is still there while the copy runs (design section 12). Uploads in
progress are not backed up. `--check` opens the file read-only and immutable, with the app's `selfcloud_name`
collation registered, and writes nothing beside it; a plain SQLite copy cannot be checked outside Selfcloud without
that collation.

To restore: stop the server; remove `<store.path>-wal` and `<store.path>-shm` if present (a stale log left from the
old database would be applied to the snapshot by SQLite and corrupt it); put the snapshot at `store.path` (the
database file in the data directory); restore `blobs/`, `keys/` and `brand/` beside it; start the server; then run
`selfcloud fsck` — it reports missing blobs and, with `--repair`, moves orphans into quarantine.

## Remote client

`selfcloud info`, `selfcloud api spec` and `selfcloud profile add|use|ls|rm` call a server's API. Profiles keep a
server's address and key in a private file. `selfcloud login` signs a terminal in as a person who approves it in the
browser, with no password, and `logout` and `whoami` end and check that sign-in. `selfcloud put` and `get` move very
large files in checked pieces that resume after a cut connection, and `get` also reads a share link with no sign-in.
See [docs/cli.md](docs/cli.md).

Releases are built for Linux on amd64 and arm64, for now. No release is published yet; until there is one, `make
release VERSION=<VERSION>` builds the same files. Download the binary for the machine's architecture and the
release's `SHA256SUMS` into one folder, then check and install it:

```sh
sha256sum -c --ignore-missing SHA256SUMS
chmod +x selfcloud_<VERSION>_linux_<arch>
mv selfcloud_<VERSION>_linux_<arch> ~/.local/bin/selfcloud
```

A folder on `PATH` may be a different one. The same binary is the server (`selfcloud serve`), so server and client are
one download.

The Docker image holds the same binary. Give the client its address and key in `SELFCLOUD_URL` and
`SELFCLOUD_TOKEN`; the flags, then the environment, then the profile order, and the rule that a key is sent only to its
own address, are in "Where the address and the key come from" in [docs/cli.md](docs/cli.md):

```sh
docker run --rm -e SELFCLOUD_URL=https://selfcloud.example -e SELFCLOUD_TOKEN="$KEY" selfcloud:<VERSION> info
```

The image has no persistent home, so a profile written with `profile add` does not survive `--rm`; the environment
variables are the way to give a container its address and key.

## Mount as a drive

With `dav.enabled` on, SelfCloud serves a read-only WebDAV mount at `/dav/`, so a computer can show an account's files
as a network drive. It lists folders and reads files; it never writes, renames or deletes, and a write method is
refused with `405` (decision 236).

With `opds.enabled` on, ebook apps can browse the same spaces through the read-only OPDS 1.2 catalog at `/opds/`
(decision 276). It lists EPUB, MOBI, AZW3, FB2, CBZ and PDF files, with search and Recently added when search is on.
Sign in with an app password or a delegated/device token; app password creation is available when either `dav.enabled`
or `opds.enabled` is on. OPDS does not write files or sync reading progress.

Sign in with an **app password**, made in the web interface on the person's own session. The secret is shown once,
when it is made, and only its hash is kept, as an API key's is. A person holds at most 20; revoking one deletes it and
stops it at once, and listing and revoking keep working even with the mount turned off, so a leaked password can
always be ended. An app password also stops working when the person's password is changed or reset, their sessions
and tokens are revoked, the person is disabled, or an administrator runs `admin end-sessions`. The mount takes the
person's email as the Basic user name and the app password as the Basic password, over HTTPS or from the same machine;
the person's real password is never accepted here. A delegated or device token works as a Bearer token too.

The mount shows the person's My files, the team spaces they reach, and a "Shared with me" folder of the items shared
with them that they actually reach; shortcuts are left out. Spaces whose names match ignoring case are told apart by
a " (2)" suffix. A listing one level deep answers at most 10,000 children; a folder with more is refused with `403`,
so open a narrower folder. A file read counts as a view, as it does in the web interface. Failed sign-ins are bounded
per address and per app password (an anonymous probe is not charged), and reads are rate limited per user.

## Embedding Selfcloud in another application

A host application can show an account's drive inside its own page, in an `<iframe>`, or open it in a new tab.
SelfCloud keeps its own users and sign-in: the host vouches for its user with a one-time sign-in link, and the
browser gets a session of its own.

1. **Name the host's origin.** Per account, with the account's key, the owner's session or an installation admin's
   key or session; a signed-in device's token cannot:
   `selfcloud embed set --account acc_… https://app.example.com`, or
   `PUT /api/v1/accounts/{acc}/embed` with `{"origins": ["https://app.example.com"]}`. For the whole installation,
   `embed.origins` in the config. The two lists are unioned; each holds at most ten origins. An origin is a scheme
   and host with an optional port: `https` for any host, `http` only for `localhost` and `127.0.0.1`.
2. **Make a sign-in link for the user.** The host's server makes the user if needed (verified, with a folder), then
   asks `POST /api/v1/accounts/{acc}/users/{usr}/sign-in-links` with `"mode": "frame"` (or `"tab"`), using the
   account's own key — an admin key, a session and a delegated token are refused. The answer is a single-use `url`,
   short-lived (60 seconds by default). A frame link needs the account to have allowed origins and an `https`
   `public_url`; otherwise the request is refused.
3. **Open the link.** In frame mode, put the URL in an `<iframe>`; in tab mode, open it in a new tab. The token sits
   in the URL's fragment, so it never reaches a server log. Redeeming a frame link starts a frame session whose
   cookie is partitioned: it is kept only inside that host's frame, never sent as a top-level cookie.

Serve SelfCloud on a subdomain of the host's site (for example `drive.example.com` for a host on
`app.example.com`): the two are then the same site, and every browser keeps the frame's cookie. A browser that
blocks third-party cookies may refuse a frame session even so; the host should offer the tab mode then.

The framed pages send no messages to the parent page yet; a later web slice adds them.

## Configuration

Defaults, then an optional YAML file (`-config FILE` or `$SELFCLOUD_CONFIG`), then environment
variables. Each setting's variable is `SELFCLOUD_` plus its YAML path in upper case:
`upload.max_chunk_size` is `SELFCLOUD_UPLOAD_MAX_CHUNK_SIZE`. See
[internal/config/config.go](internal/config/config.go) for every setting.

| Setting | Default | |
|---|---|---|
| `listen` | `:8080` | Address to listen on. |
| `public_url` | `http://localhost:8080` | Address clients reach the server at. |
| `data_dir` | `data` | Database and file contents. Use a local disk, not a network share. |
| `cli.dir` | empty | Folder holding the other Linux architecture's `selfcloud_linux_<arch>` client, offered for download beside the running binary. The Docker image sets it. It is read at the first client request, so changing it needs a restart. |
| `desktop.dir` | empty | Folder holding a signed desktop release's `SHA256SUMS` and `SHA256SUMS.sig`, served at `/desktop/SHA256SUMS` and `/desktop/SHA256SUMS.sig`. The Docker image sets it from `DESKTOP_RELEASE`. Only these two files are hosted, never a package. Changing it needs a restart. |
| `desktop.download_url` | empty | Where the desktop app's "available" notice links, as an `https` URL. Empty means the app uses the release page. An admin may change it while the server runs. |
| `trusted_proxies` | none | Proxies whose `client_ip_header` is believed. |
| `webhooks.allow_networks` | none | Networks a webhook may reach although the deny table refuses them (for example a Docker network a same-host application runs on). Webhooks refuse loopback, private, link-local and other reserved addresses otherwise. |
| `webhooks.allow_http` | `false` | Admit `http://` webhook URLs. For development only. |
| `album_covers.enabled` | `false` | Find album covers online for audio files with artist and album tags. Off by default: while it is on, the server tells MusicBrainz and the Cover Art Archive which artists and albums are in the drive. An admin may change it while the server runs. |
| `album_covers.musicbrainz_url` | `https://musicbrainz.org` | MusicBrainz base URL for the release-group search. File or environment only. |
| `album_covers.cover_art_url` | `https://coverartarchive.org` | Cover Art Archive base URL for the front image. File or environment only. |
| `album_covers.allow_http` | `false` | Admit `http://` service URLs and redirects. For development with a local fake only. |
| `album_covers.allow_networks` | none | Networks a cover lookup may reach although the deny table refuses them, such as a local fake in a test. Covers refuse loopback, private, link-local and other reserved addresses otherwise. |
| `media.chromecast` | `false` | Offer Chromecast in desktop Chrome and Edge. With this on, the browser loads Google's Cast script from Google's servers in an isolated frame. The TV's Google receiver app gets a time-limited, read-only link to each file and fetches it directly from this server. Links last two hours or the duration plus one hour, whichever is longer, up to `links.max_ttl` and the remaining credential life. An admin may change this while the server runs. |
| `browser_decoder.enabled` | `true` | Play a video the browser cannot (an old AVI, WMV or MPEG file, say) with WebAssembly decoders inside a sandboxed frame in the browser; nothing is converted on the server. Turning it off makes the player's files answer 404 at once. An admin may change it while the server runs. |
| `client_ip_header` | `X-Forwarded-For` | Or a single-address header such as `CF-Connecting-IP`. |
| `upload.max_file_size` | `100GiB` | Largest file. |
| `upload.max_chunk_size` | `64MiB` | Largest upload request. Keep it at or under `90MiB` behind a proxy that caps requests at 100 MB. |
| `upload.max_lifetime` | `168h` | Longest life of an upload from its creation, however often it is written to. |
| `upload.max_reserved_per_account` | `1TiB` | Bytes an account with no quota may hold in unfinished uploads. |
| `copy.max_nodes` | `50000` | Most nodes one folder copy may make; a larger copy is refused with `too_large`. A copy above 10,000 nodes runs as a background job, in phases: each batch is one write, and the publish is one write that grows with the copy (design section 8). |
| `derived.max_bytes` | `10GiB` | Budget for the thumbnails of all accounts together; the least recently used go first. |
| `derived.video_thumbnails` | `true` | On Linux servers with ffmpeg, create previews for videos and WebP images, and HEIC images when ffmpeg has HEVC, in a sandboxed ffmpeg child. An admin may change it while the server runs. |
| `zip.max_entries` | `100000` | Most nodes one zip may read and hold, across all its roots; nodes left out for access count too. A larger walk is refused with `too_large`. |
| `zip.max_bytes` | `10GiB` | Most bytes of files one zip may hold, counted on the tree as it was read. |
| `zip.max_disk` | `30GiB` | Disk for all stored zips together, ready and unfinished; a zip that would pass it is refused before it writes. The server's disk rule also counts a pending zip's reservation, so an upload or import can be refused while a zip reserves the disk, and a zip start can be refused while uploads hold it. |
| `zip.max_disk_per_account` | `10GiB` | One account's share of `zip.max_disk`; refused with `storage_full` when its zips would pass it. |
| `bundle.max_disk` | `30GiB` | Disk for all bundles together (zips made from items in the drive), ready and unfinished. A bundle that would pass it is refused before it writes. Separate from `zip.max_disk`, since bundles do not expire. |
| `bundle.max_disk_per_account` | `10GiB` | One account's share of `bundle.max_disk`. Must be at most `bundle.max_disk`. |
| `zip.ttl` | `24h` | How long a finished zip is kept after it is made. |
| `imports.enabled` | `true` | Turns background imports on. Off, no import can be started and the source list is empty. |
| `imports.max_concurrent_jobs` | `2` | Import jobs that run at once across the installation, each in a worker of its own (1 to 32). |
| `imports.job_retention_days` | `30` | How long a finished import's record (its state and item rows) is kept. The files it imported stay. |
| `imports.max_unfinished_per_user` | `3` | Most imports one user may have queued, running or paused at once (1 to 100). A paused import holds its archive. |
| `imports.paused_expiry_days` | `14` | How long an import may stay paused. Then it is cancelled, and what it staged and its archive are removed. |
| `imports.max_archive_uploads_per_user` | `3` | Most unclaimed import archives one user may hold at once (1 to 100). Each one holds its declared size against the quota. |
| `imports.unclaimed_expiry_hours` | `24` | How long an uploaded archive may wait unclaimed before it expires and its reservation is released. At least 1. |
| `imports.archive.enabled` | `true` | Turns the archive source (an uploaded zip or tar) on. An account's owner may turn it off for one account. |
| `imports.archive.max_entries` | `50000` | Most entries (files and folders) one archive may hold. Refused from the headers before anything is written. |
| `imports.archive.max_depth` | `32` | Deepest folder nesting an archive entry may have. |
| `imports.archive.max_ratio` | `100` | Most a file may expand: uncompressed over compressed size, per zip entry, and over the whole stream for a tar.gz. |
| `imports.archive.max_total_bytes` | `100GiB` | Most uncompressed bytes all the files of one archive may hold. Each file is also held to `upload.max_file_size`. |
| `imports.archive.max_path_bytes` | `64MiB` | Most bytes the full paths of one archive's entries may hold, summed over the entries. It bounds the memory a scan keeps for the names that clash. |
| `derived.convert_workers` | `2` | Document conversions (previews and exports) that run through Collabora at once. Needs `office.enabled`. |
| `derived.convert_queue` | `32` | Document conversions that may wait, over all accounts. A request past it is refused with a retry-later. |
| `derived.convert_account_queue` | `8` | Places of the conversion queue one account may hold, so one account cannot fill it. At most `derived.convert_queue`. |
| `derived.max_convert_bytes` | `500MiB` | The largest file one conversion may return. A larger answer fails the conversion. |
| `zip.max_per_principal` | `2` | Unfinished zips one caller may have at once. Counts only zips a signed-in caller made. |
| `zip.max_per_account` | `4` | Unfinished zips an account may have at once. Counts only zips a signed-in caller made. |
| `zip.max_unfinished` | `8` | Unfinished zips the installation may have at once; each holds its file and its plan in memory. Counts only zips a signed-in caller made. |
| `zip.visitor_max_per_account` | `3` | Zips made by visitors of an account's anyone links that are pending, or ready and not expired. Kept apart from the signed-in caps, so anonymous load never refuses a member's zip (decision 192). |
| `zip.visitor_max_bytes` | `10GiB` | Most bytes of files one visitor's zip may hold; a larger zip is refused as `zip.max_bytes` refuses. A visitor zip is also held to half the zip disk. |
| `search.enabled` | `true` | Turns the search route on. Off, `/api/v1/search` answers `not_found`; the index is still kept, so turning it on again needs no backfill. |
| `search.max_query_bytes` | `200` | Longest `q`, in bytes (1 to 1000). |
| `search.max_terms` | `8` | Most terms one `q` may have (1 to 16). A term is at least 2 characters and at most 64 bytes. |
| `search.timeout` | `2s` | Longest one search may take; past it the answer is `unavailable`. A file the caller cannot read never changes the answer, but it does take time: a very large number of them can make a search answer `unavailable` where none would be (decision 46, timing residue). |
| `search.rate_per_minute` | `60` | Searches one caller may start a minute. |
| `write.one_request` | `300` (fixed) | One-request writes (a file sent in one request, replaced or new, and a WOPI save) one caller may start a minute, large or small. Not a setting: a caller who writes more than 300 files a minute, as a bulk script may, is refused with `429` until the minute passes (sec1, decision 84). |
| `write.one_request_large` | `60` (fixed) | The one-request writes among those above that are large (over 1 MiB) or have no declared length. A large write takes this limit as well as `write.one_request`; both are per caller. Fixed, as upload.create's limit is (sec1, decision 84). |
| `search.fulltext_max_bytes` | `50MiB` | Largest file whose text is read, plain or converted. Larger files get no content search. |
| `search.text_max_bytes` | `1MiB` | Text kept for each file; a longer text is cut at a character boundary and marked truncated. At least 1 KiB. |
| `search.office_text` | `false` | **Off by default.** Whether office documents and PDF files are sent to Collabora to get their text. Word-processing documents (`.docx`, `.odt`, `.doc`) give their text. Spreadsheets, presentations and PDF files are sent too, but Collabora refuses to turn them into text, so they have no content search, and each costs one refused conversion (decision 46). Off, no document is sent to the converter and document files have no content search (names still search). Turning `office.enabled` on for previews does not turn this on. |
| `search.max_text_per_account` | `64MiB` | Extracted text one account may hold, in bytes of text (about 3 times that on disk for high-entropy words, decision 46). A file over the cap is skipped with its reason; the owner sees the count on the usage page. `0` means no cap. Must be `0` or at least `search.text_max_bytes`. Not charged to quota. |
| `search.max_text_total` | `1GiB` | Extracted text the whole installation may hold. `0` means no cap. Must be `0` or at least `search.max_text_per_account`. |

Content search keeps the words of each file in the database. Deleting the text overwrites the freed pages of the database file (`PRAGMA secure_delete`, always on), and the full-text tables use FTS5's `secure-delete` option, also always on. The write-ahead log holds deleted words until a checkpoint: the sweep runs one every hour (`wal_checkpoint(TRUNCATE)`), so deleted words leave the database and its log within about an hour of the deletion. A checkpoint that a reader blocks is retried the next hour. The cost of FTS5's secure-delete is in decision 46. A `VACUUM INTO` copy carries only the text still held. Not closed, and outside SelfCloud: backups and file-system snapshots made before a deletion keep the words, as they keep the file; the file system may keep the bytes of an unlinked blob until its blocks are reused (a blob file is removed by the sweep, not overwritten); SSD wear levelling and the operating system's page cache.
| `office.enabled` | `false` | Turns on the office editor (the page in the interface and the WOPI host for Collabora). Needs `office.discovery_url`. Off, every `/wopi` route and the editor answer not found. |
| `office.discovery_url` | (none) | Collabora's WOPI discovery address, https, ending in `/hosting/discovery`. SelfCloud fetches it, and only it, for office editing. Its host is where the browser loads the editor from, so the browser must reach it. |
| `office.wopi_url` | (none) | The address Collabora uses to call SelfCloud, with no path, when it differs from `public_url` (a proxy in front, for example). SelfCloud checks Collabora's signatures on the URL built from it, so it must be the address Collabora really calls. |
| `office.lock_minutes` | `30` | How long an editor's lock lasts without a refresh, at most 30 (the WOPI limit). A crashed editor frees its file after this. |
| `office.token_minutes` | `600` | How long an editor's access token lives, at most a day. It never outlives the token that opened the editor. |
| `office.max_file_bytes` | `50MiB` | The largest office file that may be opened in the editor, and the largest one a save may write. |
| `upload.max_disk_share_percent` | `50` | Most of the usable disk space one account's unfinished writes may hold: its uploads, and its stored zips, bundles and imports as well. Set `100` for a single tenant. |
| `tokens.max_ttl` | `1h` | Longest lifetime of a delegated token. A longer `ttl` is refused. |
| `admin.tenant_access` | `false` | **Off by default.** When on, an installation admin may get into a tenant user's account three ways: a one-time reset link, a password the admin types (the user must change it at the next sign-in), and sign-in as the user for one hour. Turning it on means the people who run this installation can read and act as any user of any tenant. Each of these is recorded in the tenant's audit log under the admin's name. Off, the admin cannot use these three ways. Off does not stop an admin reaching a tenant's files, since an admin can create an account key, and that is audited too. The email reset stays available either way. |
| `sharing.max_expiry` | `8760h` | Longest a permission may run from the moment it is set (its `expires_at`). `0` means no cap. |
| `trash.retention` | `720h` | How long a deleted item waits in the trash before the sweep purges it. Must be positive. |
| `audit.retention_days` | `365` | How many days an audit entry is kept, installation-wide entries included. The sweep deletes older entries for good, in batches of 1,000 writes, at most 200,000 an hour. Pruning also runs once at each start. `0` keeps every entry for ever. `1` is accepted and deletes everything older than a day. Must not be negative. A change needs a restart. Pruning trusts the system clock: a clock set forward deletes the entries that are then past the period. Retention is a deletion: an operator with legal retention duties must set the period the law requires. The name of a deleted account stays in its installation-level record for the period (for ever with `0`), and it may be personal data, so an operator erasing a tenant for privacy should know that. A request in flight while its account is being deleted can answer 500 rather than leave an orphan entry. |
| `changes.retention` | `720h` | How long a row of the changes journal is kept (slice cf1, decision 235). The sweep removes older rows in batches of 5,000 writes, at most 1,000,000 an hour, raising the mark a cursor below which is refused with `gone` (`details.reason` `reset`); rows whose account is gone are removed too, without touching the mark. Must be at least `1h`; a change needs a restart. Pruning trusts the system clock. |
| `changes.max_waiters` | `1000` | The most changes long polls the server holds at once across all callers. A wait beyond it answers at once with `Retry-After: 5`. `0` answers every wait at once. A caller holds at most four waits of its own regardless, counted against the end user behind a delegated token. Must not be negative. |
| `versions.max_count` | `100` | Most versions a file keeps that are not kept forever; the oldest go first. `0` means no count limit. |
| `versions.max_age` | `720h` | How long a version that is not kept forever is kept after its content was replaced. `0` means no age limit. |
| `sessions.device_cookie_lifetime` | `4320h` (180 days) | How long the device cookie lasts. A successful sign-in or password reset sets it, and a sign-in from a device that carries it is not refused by the email's cap on failed sign-ins (`login.failed`: 30 an hour, all addresses together). The cookie is HMAC-signed, `__Host-` and Secure over https, HttpOnly, SameSite=Lax. A device whose cookie has had 10 failed sign-ins in an hour stops being trusted for it. Must be positive. |
| `users.device_confirm_ttl` | `15m` | How long the link that confirms a new browser works. The link is mailed when the email's cap on failed sign-ins is spent, the browser holds no device cookie, and the password is right (sec2, decision 86). At most `30m`. Must be positive. |
| `users.device_confirm_url_template` | `{public_url}/confirm-device#token={token}` | The address of that link, with `{public_url}` and `{token}` filled in. The token must sit in the fragment, after `#`. |
| `rate_limit.capped_per_email_per_hour` | `10` | How many password checks one email gets an hour from one client address, while its cap on failed sign-ins is spent (sec2, decision 86, per address). Past it no password is checked and no confirmation mail is sent; the answer is the same. Must be at least 1. |
| `rate_limit.capped_email_per_hour` | `100` | The ceiling on those password checks for one email from all addresses together, an hour (sec2, decision 86). An attacker with many addresses can spend it and block the real user's confirmation mail for the hour; the device cookie still works. Past it the same answer, with no check and no mail. Must be at least 1. |
| `download.timeout` | `30s` | The base time a download may take to be read. Before each 8 MiB segment of a download the write deadline is moved to now plus this plus the segment's bytes divided by `download.min_rate` (sec1, decision 84). There is no cap on a download's total time; a dropped download resumes with `Range`. Must be positive. |
| `download.min_rate` | `64KiB` | The slowest rate, in bytes a second, at which a reader is expected to take a download. A reader that stops is cut off within about `download.timeout` plus one segment's size over this rate. Must be positive. |
| `sessions.admin_idle_timeout` | `12h` | How long an installation admin's session may go unused before it ends. The shorter of this and the user's idle timeout applies. Must be positive (sec1, decision 84). |
| `sessions.admin_max_age` | `168h` (7 days) | The most an installation admin's session lasts from sign-in, however busy. The shorter of this and `sessions.max_age` applies. Must be positive (sec1, decision 84). |
| `versions.max_kept` | `200` | Most versions of one file that may be kept forever. Marking another is refused with a conflict. Must be positive. |
| `sessions.short_idle_timeout` | unset (the shorter of `12h` and `sessions.idle_timeout`) | How long a session the browser did not keep ("Keep me signed in" unticked on the sign-in page, or `remember: false` in the API) may go unused before the server ends it. Unset, it is the shorter of 12 hours and `sessions.idle_timeout`, so an installation with a short idle timeout starts without it. An explicit value must be more than `0` and not more than `sessions.idle_timeout`; a negative value is refused. The session's cookie has no Max-Age, so a browser that closes drops it, but a browser that restores its last session may keep it, and the server then ends the session after this long unused. An unticked session used at least every 12 hours still ends at `sessions.max_age` (30 days by default) at the latest. A kept session lasts `sessions.idle_timeout` unused and `sessions.max_age` in all. |
| `cors.allowed_origins` | none | Origins whose pages may call the API, as exact origins such as `https://app.example.com`. Empty turns CORS off. |
| `metrics_listen` | none | Serve `/metrics` on a separate address. |
| `metrics_on_main` | `false` | Serve `/metrics` on the main listener too. Off by default: `/metrics` shows storage totals, route counts and the webhook queue to anyone who can reach the listener (sec1, decision 84). Ignored when `metrics_listen` is set, which serves it on its own address. |
| `admin_key_file` | none | File holding an admin key to add on start. |
| `ui.enabled` | `true` | Serve the web interface at `/`. With `false`, the API alone runs; `/` is the JSON 404. |
| `dav.enabled` | `false` | **Off by default.** Turns on the read-only WebDAV mount at `/dav/` (decision 236). Off, `/dav/` answers `not_found`; app password creation is still available when `opds.enabled` is on, and listing and revoking keep working. |
| `opds.enabled` | `false` | **Off by default.** Turns on the read-only OPDS 1.2 catalog at `/opds/` for ebook apps (decision 276). App password creation is available when this or `dav.enabled` is on. |
| `media.library_scan` | `true` | Reads audio tags when uploads finish and when someone browses the music library. An admin can turn this off while the server runs. Stored tags remain visible and opening a song can still read its tags (decision 284). |
| `offline.enabled` | `false` | **Off by default.** Lets people keep audio, video, PDFs and ebooks on their device in the installed web app, to use without a connection; copies are deleted at sign-out (decision 280). `/api/v1/info` lists `offline` and carries `offline_max_days` while it is on. An admin may change it while the server runs. |
| `offline.max_days` | `30` | Days, 1 to 365, a copy kept offline lasts without a check with the server; the web app deletes a copy not checked for longer. It checks its copies with `GET /api/v1/nodes/check`, which answers whether or not `offline.enabled` is on. |
| `ui.brand.name` | `SelfCloud` | The installation's name, in the web interface, the page titles, the installed app and `brand.name` in `/api/v1/info`. Up to 64 characters. With no logo, from `logo_file` or an upload, the web interface shows the SelfCloud artwork labelled with this name; set a logo to replace the artwork. |
| `ui.brand.accent` | `#053D8E` | Primary colour, as `#rrggbb`. The web interface derives its accent family from it. |
| `ui.brand.palette.light` / `.dark` | none | Colour tokens of each theme (`accent`, `accent_fill`, `accent_fill_hover`, `accent_fill_active`, `accent_text`, `accent_soft`, `accent_border`), each `#rrggbb`. Unset tokens keep the default. |
| `ui.brand.sidebar` | none | Sidebar colours (`bg`, `text`, `caption`, `active`, `on_active`), each `#rrggbb`. Unset ones keep the default. |
| `ui.brand.logo_file` | none | A PNG or SVG logo, at most 256 KiB, read at start and served at `/brand/logo`. It is also the favicon when no `icon_file` is set, and the app icons when neither `app_icon_file` nor a PNG `icon_file` is set (a PNG of at most 2048 pixels a side, for the icons). Installation-wide only. Without it, an installation admin may upload a logo while the server runs (`PUT /api/v1/settings/brand/logo`, the same checks, and a PNG of at most 4096 pixels a side and 4194304 in all); setting it locks the upload. A file logo over that size still works, with a warning at start. |
| `ui.brand.icon_file` | none | A square PNG of 512 to 2048 pixels a side, or an SVG, at most 256 KiB, read at start. It is the favicon, and the app icons when no `app_icon_file` is set, and nothing else. An SVG is the tab's icon as it is, so it needs a `viewBox`, or a tab shows it blank; the app icons then come from a PNG logo, or show the SelfCloud mark. Installation-wide only. Without it, an installation admin may upload an icon while the server runs (`PUT /api/v1/settings/brand/icon`, the same checks); setting it locks the upload. |
| `ui.brand.app_icon_file` | none | A square PNG of 512 to 2048 pixels a side, at most 256 KiB, read at start. It is the app icons alone, never the favicon, which keeps `icon_file`'s rule. Installation-wide only. Without it, an installation admin may upload an app icon while the server runs (`PUT /api/v1/settings/brand/app-icon`, the same checks, a PNG only); setting it locks the upload. |
| `ui.scripts` | none | The installation's page scripts: each entry is added to every app page as `<script src="ENTRY" defer referrerpolicy="no-referrer"></script>` before `</body>`, and the page policy's `script-src` gains the origin of each URL entry. At most 10 entries, each 1 to 2048 bytes, no exact duplicate: an https URL with a host (no userinfo, no fragment; a path and a query are allowed), an http URL on `127.0.0.1`, `[::1]` or `localhost`, or a same-origin absolute path (one leading slash, no `..` segment). **A listed script runs with the full power of the page**: it sees what the signed-in person sees and can act as them, so list only scripts you trust as much as the server itself. Without it set here, an installation admin may change the list while the server runs (`PATCH /api/v1/settings`, a JSON array of strings; `[]` clears it), and the change shows at the next page load; setting it here locks that. |
| `log.level`, `log.format` | `info`, `json` | |

## Sign-in from another application

An installation whose users come from another application can send a browser with no session to that
application's sign-in page instead of Selfcloud's own form, and turn password sign-in off for users who
are not installation admins. Three settings, in the config file or the admin Settings:

| Setting | Default | |
|---|---|---|
| `users.external_sign_in_url` | empty (off) | The outside sign-in page. An absolute `https` URL (`http` only for `localhost` or `127.0.0.1`), no user info, no fragment, at most 2048 bytes. May carry the placeholder `{next}` once. While it is set, `GET /login` answers `302` to it with `{next}` replaced by the URL-escaped `next` query path when that is a path on this site, else `/`, and `Cache-Control: no-store`. |
| `users.external_signed_out_url` | empty | Where the outside application sends a browser that signed out. The same URL rules, with no placeholder. |
| `users.password_sign_in` | `true` | `false` refuses password sign-in for every account that is not an installation admin's, with the same answer as a wrong password, and sends such an account no reset mail. Installation admins always keep password sign-in. Sign-in links work either way. |

The flow: the outside application checks its own session; for a signed-in user it asks Selfcloud for a
sign-in link with `next` (the account's own key, `POST /api/v1/accounts/{acc}/users/{usr}/sign-in-links`)
and sends the browser to that link. One link per visit: each link works once and expires after
`users.sign_in_link_ttl`. A browser with no session lands on `/login` and is redirected to the outside
sign-in page, which signs its user in and starts the flow again. `/api/v1/info` names the three settings
under `sign_in`.

Installation admins keep their way in: `/login?password` (any value) serves Selfcloud's own form even
while the outside page is set, and their password sign-in is never refused.

## Office editing and conversion (Collabora Online)

`office.enabled` turns on the office editor and the document previews and exports. Both use a Collabora Online server, which
SelfCloud reaches at `office.discovery_url` (an https address ending in `/hosting/discovery`). Settings the operator must
make, found by running against Collabora Online 26.04.5.2:

- **Two directions.** The browser must reach Collabora (it loads the editor's page from the discovery address), and
  Collabora must reach SelfCloud (at `office.wopi_url`, or `public_url`). The checks of these two directions were run
  against a fake Collabora only, not a live one, so how a live Collabora reports either failure is not known here.
- **The page's security headers.** SelfCloud's content security policy allows the discovery address's origin, and nothing
  else, in `frame-src` and `form-action`, so the editor's frame and its form post are allowed. Nothing else of Collabora's
  is allowed; a Collabora on another host than the discovery address cannot open a file, since each editor address must be
  on the discovery host.
- **A WOPI proof key.** Collabora must have one at `/etc/coolwsd/proof_key`. Collabora starts without it and logs
  `Could not open proof RSA key`. Without it the discovery document has no `proof-key`, and SelfCloud refuses it, so
  every office route answers `unavailable`. Create it with Collabora's own tool (`coolconfig generate-proof-key`) or
  with `openssl genrsa`, and mount it.
- **`server_name` must match the discovery address.** Set Collabora's `server_name` to the host and port of
  `office.discovery_url` (for example `office.example.com:9980`). Collabora writes that host into every editor and
  discovery address. With a bare host, the discovery's addresses lack the port, SelfCloud keeps none of them, and every
  preview and export answers `unsupported_media_type`.
- **Trust.** Collabora's certificate must be trusted by SelfCloud, as `office.discovery_url` must be https. In a
  container, mount the CA and set `SSL_CERT_FILE` to it.
- **Allowed hosts.** Conversion takes requests only from the addresses in Collabora's `net.post_allow` list. The shipped
  list covers `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` and loopback, so a Docker or LAN address is allowed. Any other
  address needs an entry.
- **Time.** Collabora's `limit_convert_secs` (100 s by default) and SelfCloud's `derived.timeout` (60 s) both limit a
  conversion. On the test host (arm64), a 167-page document took about 5 s; a 834-page document (40,000 paragraphs) took
  about 56 s and passed the 60 s limit, so a preview or export of such a document is a counted time-out. Raise
  `derived.timeout` for large documents, or keep the documents small.

- **Logs.** When an upload fails, Collabora's log holds the full storage URI with the access token in it. That is Collabora's log, not SelfCloud's: keep it private. SelfCloud's own log holds no token. A refused editor call names its reason, node and session, and never the token.
- **Editor tokens.** An editor's token lives `office.token_minutes` (600 by default, and at most a day). It never outlives the token that opened the editor. An editor ends with the browser session that opened it. Its file's lock is freed by the next sweep (every five minutes) once no editor on that file is live (decision 106).

A conversion is refused when Collabora cannot save the document as the format asked (a spreadsheet asked for as a text
document, for example). A stopped Collabora is an outage: SelfCloud answers `unavailable` with `Retry-After` and tries
again. Collabora converts unknown content as text rather than refusing it, so a corrupt file yields a PDF of its bytes.

**Templates.** The New menu makes blank Word, Excel and PowerPoint files (and the OpenDocument kinds), and From a template makes a file from a built-in starter or from the account's templates folder (decision 108). Some built-in templates come from LibreOffice: 16 presentations under Creative Commons CC0, and two letters under MPL-2.0 (converted to .docx). Each file's source path, licence and origin are listed in [CREDITS.md](CREDITS.md). The MPL-2.0 text is in `internal/templates/licenses/MPL-2.0.txt`.

## Text and code files

The web interface shows text and code files read-only in its viewer, with colours, line numbers and Find (CodeMirror,
loaded the first time a text file is shown). A double click, Enter or Preview opens it. Which files open there, in this
order (decision 115):

1. An office document (a Word, Excel, PowerPoint or OpenDocument type) goes to the office viewer and editor, as before.
2. A picture, SVG included, opens in the picture viewer.
3. A file whose name is in the code list opens as code, whatever type it is stored with, once the check below finds text:
   `js` `mjs` `cjs` `jsx` `ts` `tsx` `json` `jsonc` `md` `markdown` `html` `htm` `xml` `svg` `css` `py` `go` `rb` `php`
   `java` `c` `h` `cc` `cpp` `cxx` `hpp` `rs` `sh` `bash` `sql` `yml` `yaml` `toml` `ini` `conf` `cfg` `env` `properties`
   `txt` `csv` `tsv` `log`, and the names `Dockerfile` and `Makefile`.
4. Any other file stored as text (`text/*`, or JSON, XML, JavaScript, YAML, TOML, shell, SQL or PHP) opens as code, after
   the same check.
5. Any other file stored as `application/octet-stream` opens as plain text when the check finds text.
6. Anything else keeps its viewer (PDF, video, audio), or shows its card with Download.

The check reads the first 8 KiB: a NUL byte means binary, and a UTF-16 byte order mark means the file is not UTF-8 text.
The viewer reads the first 1 MiB and says so when the file is larger. A file that is not valid UTF-8
still opens, read-only, with a notice that it is not UTF-8 text and a Download button. A line longer than 2,000 characters turns line
wrapping off, and the code area scrolls sideways. Markdown, CSV and logs show as text, without colours. A browser that sends
a CSV file as `application/vnd.ms-excel` stores it with that office type, so it opens in the office editor (rule 1).
Editing text in the browser: an editor sees a pencil in the preview of a text or code file, and the editor opens full page
(decision 124). Ctrl or Cmd+S, or the Save icon, saves; a save is refused, and the page says so, when the file changed on the
server. The conflict dialog, keep as a copy, the unsaved-changes guard and JSON lint are not built yet. The server keeps its own
copy of the code list (`internal/api/textnames.go`): a `PUT` of content to a file it names must be UTF-8 text (decision 113).

## Off by default

- **Links that anyone can open, and drop folders.** An account turns them on with its own public-link setting; it starts off.
- **The office editor.** `office.enabled` is `false`.
- **The WebDAV mount.** `dav.enabled` is `false`, so `/dav/` answers `not_found` until it is turned on; app password creation is available if `opds.enabled` is on, and listing and revoking keep working.
- **The OPDS catalog.** `opds.enabled` is `false`, so `/opds/` answers `not_found` until it is turned on.
- **Keeping files offline.** `offline.enabled` is `false`, so the installed web app offers no offline copies until it is turned on.
- **Per-user limits.** No account has a default limit for each user (`user_quota_bytes` is `0`), so a user has none
  until the owner or the account key sets one.
- **Webhooks.** No account has an endpoint until one is created for it.

## Installing the web app

The web interface can be installed as an app on a phone or a computer. Installing and the service worker need a secure
address: HTTPS, or `localhost`. On a plain `http://` address the app works, but it cannot be installed, and the fast
start and the offline page are off.

With the web interface on, the server serves these paths, each named for the installation's own name and colour:

- `/manifest.webmanifest`, the app manifest;
- `/brand/icon-192.png`, `/brand/icon-512.png`, `/brand/icon-512-maskable.png` and `/brand/apple-touch-icon.png`, the icons: the
  `app_icon_file` (or an uploaded app icon) when it is set, else the `icon_file` (or an uploaded icon) when it is a PNG, else a PNG
  `logo_file` (or uploaded logo), else the SelfCloud mark on the accent. The favicon keeps the `icon_file`'s rule and never uses the
  app icon;
- `/sw.js`, the service worker, which keeps the app's own files for a fast start and shows `/offline.html` when the
  network is gone. It never keeps API answers, file content, links or share pages.

Headless mode serves none of these. On an iPhone or an iPad, Safari has no install prompt: open the app in Safari, tap
Share, then Add to Home Screen.

## Development

```sh
make check   # gofmt, go vet, tests with the race detector
make web     # the web interface build (Node 22)
make e2e     # the browser smoke test (needs Chrome or Chromium)
cd web && npm run check   # TypeScript, source checks, licence and key checks, unit tests
```

The race run of `internal/api` takes many minutes, so a `go test -race` of that package needs `-timeout 40m`; the default limit of 10 minutes stops it.

CI runs `npm run check` and `npm run build` in `web/`, then the Go checks. A second job, `e2e`, runs the browser checks with Google Chrome through `scripts/ci-e2e.sh`, and keeps their output when it fails.

The upload benchmark pushes 1 GiB through the resumable-upload routes in 64 MiB pieces and reports
MB/s. It writes about 1 GiB to a temporary directory, so point `TMPDIR` at a disk with room:

```sh
TMPDIR=/path/with/space go test ./internal/api -run '^$' -bench BenchmarkUpload -benchtime 1x
```

## Dependency licences

Code that reaches the browser (the runtime packages of the web interface, which go into `web/dist/`)
must be MIT, ISC, BSD or OFL. Build-time packages may also be Apache-2.0, MPL-2.0, MIT-0, CC0-1.0 or
BlueOak-1.0.0 (test-runner packages only; none of them reaches the browser). `npm run check` in `web/`
enforces this by reading each package's licence from `node_modules`.

The in-browser decoder under `web/public/player/lm-1.4.0/` is not an npm dependency, and the rule above does not cover
it. It is a vendored build of libmedia 1.4.0 and FFmpeg's decoders, which Selfcloud builds itself from pinned sources.
The FFmpeg decoders and resampler are GPL-3.0-or-later (FFmpeg built with `--enable-gpl --enable-version3`). The
time-stretch filter is SoundTouch (LGPL-2.1-or-later) with libmedia's C++ code (LGPL-3.0-or-later). The player's
JavaScript is LGPL-3.0-or-later and bundles assjs 0.1.4 (MIT). It is served only to the sandboxed player frame, as
separate, unmodified files. Its `SOURCES.md` gives the source commits and the rebuild steps.

## Brand

The SelfCloud mark and wordmark in `docs/brand/` (and the copies the server serves) use the glyph outlines of the Nunito ExtraBold
typeface, under the SIL Open Font License 1.1 (copyright "Copyright 2014 The Nunito Project Authors
(https://github.com/googlefonts/nunito)", as the font's own notice gives it). The artwork is SelfCloud's own.

## Licence

SelfCloud is free software under the GNU Affero General Public License, version 3 or (at your
option) any later version. See [LICENSE](LICENSE). If you run a modified version as a network
service, you must offer its source to the people who use it.
