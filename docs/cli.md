# The selfcloud command-line client

`selfcloud` has two kinds of command. The local ones (`selfcloud admin …`) read the data folder directly and need no key;
they are described in the README. The remote ones call a server's HTTP API with a key, and they are described here.

This document covers every remote command. It describes the profiles and the rules of connecting, the output and the
exit codes, and then each command, with a section for every group that names its commands.

In the examples below, `selfcloud.example` stands for your own server's address (`public_url`); the web app's Command line and desktop page shows these commands with that address filled in.

## Install

The server hands out its own client, so a Linux machine can install it in one line, pointing at the server:

```sh
curl -fsSL https://selfcloud.example/install.sh | sh
```

The script checks that the machine is Linux on amd64 or arm64 and has `curl` and `sha256sum`. It downloads the
client for the machine's architecture from the same server, checks it against the server's `SHA256SUMS`, and
installs it in `/usr/local/bin` when run as root, otherwise in `$HOME/.local/bin`. It then runs `selfcloud version`
to show that the client works and prints the sign-in command. If the destination is not on `PATH`, it says how to
add it. A server built for one architecture also offers the other when its `cli.dir` holds that file, as the Docker
image does. The server hashes the files at the first client request and reloads the set when a file changes.
To check a signed release before it is installed, pin the release key (see
[Signed releases](#signed-releases)).

Without the script, the server serves the same files at `/cli/selfcloud_linux_<arch>` and `/cli/SHA256SUMS`. A
release builds them too: they are built for Linux on amd64 and arm64, for now, and no release is published yet;
until there is one, `make release VERSION=<VERSION>` builds the same files. Download the binary for the machine's
architecture and the release's `SHA256SUMS` into one folder, then check and install it:

```sh
sha256sum -c --ignore-missing SHA256SUMS
chmod +x selfcloud_<VERSION>_linux_<arch>
mv selfcloud_<VERSION>_linux_<arch> ~/.local/bin/selfcloud
```

A folder on `PATH` may be a different one. The same binary is the server.

### Updating the client

`selfcloud update` gets this program from the server again. It reads the server's `/cli/SHA256SUMS`, downloads
`/cli/selfcloud_linux_<arch>` for this machine, and compares its SHA-256 with the line the server gives. The server is
the one named by `--url`, or the current profile's. `--insecure-http` and `--insecure-skip-verify` are refused: a
client is only replaced over an https connection whose certificate is checked, and a profile's CA file still applies.
Redirects are not followed, and no key is sent, because `/cli` is public.

When the checksums differ, the new file is written beside this program, its checksum is checked, its permissions are
copied from the old file, and it is run once as `TMP version` to show it works on this machine. Only then is it
renamed over the old file. Any failure before the rename removes the temporary file and leaves the old client byte for
byte. On success the command prints `updated OLD → NEW`. If the directory cannot be written, it does not download
anything and says:

```text
cannot write DIR: run sudo selfcloud update --url 'SERVER', or run curl -fsSL 'SERVER/install.sh' | sh
```

`selfcloud update --check` reads only the checksums. It prints `up to date (VERSION)` and exits 0, or
`an update is available: selfcloud update` and exits 9. `--json` prints `{"update_available": true}` or false.
A program with release keys also reads the release signature and follows the rules of
[Signed releases](#signed-releases).

After a remote command at a terminal, the client checks at most once a day whether the server offers a newer client,
and prints `A newer client is available: selfcloud update` on standard error after the command's own output. It does
this only when both output and error are terminals, the command is a remote one other than `update`, no `--json` was
asked for, the profile's address is https or loopback, and `SELFCLOUD_NO_UPDATE_NOTICE` is not `1`. The check is kept
in `selfcloud/update-check` under the user's cache directory and every error in it is silent.

### Signed releases

An official client is a numbered, signed release. Its `SHA256SUMS` starts with the line
`# selfcloud client release N commit <40 hex>` and lists the two Linux clients; `SHA256SUMS.sig` is its OpenSSH
signature (`ssh-keygen -Y sign -n selfcloud-release`) by the release key. A server whose `cli.dir` holds such a set
serves the four files at `/cli/` as they are, and never its own binary.

A program built with the release keys installs only what one of them signed. Breaking into the server is then not
enough to hand it a new program: that needs the private key, which is never on a server. `selfcloud update` (and
`--check`) reads `/cli/SHA256SUMS.sig` as well, and:

- installs a validly signed release whose number is higher than its own; `--check` says an update is available and
  exits 9;
- says it is up to date when the server offers its own release, the same file;
- keeps itself when the server offers an older release, for example after the server was rolled back, so an old set
  cannot be replayed to go back a version. It says
  `the server offers an older release (N); this program is release M: kept` (`--check`: without `: kept`; `--json`
  adds `"older_release": N`) and exits 0;
- refuses, with exit 5, the same release number with a different file, a set with no signature (`this server's
  client is not signed, and this program installs only signed releases. The server's administrator must serve a
  signed release; this program stays as it is`), and a bad signature, an unknown key or a malformed `SHA256SUMS`,
  with the reason.

There is no switch to skip these checks: it would be the first thing an attacker asks you to type. The daily notice
announces only a newer signed release.

A program without release keys (one built from source, or one installed before signed releases) updates on the
server's checksums as before and reads no signature. `update` then adds one line on standard error:
`this program has no release key: the update is checked against the server's checksums only`. Updating it to a
signed release gives it the keys.

The install script cannot protect a first install by itself, because the same server sends the script and the
files. It can when you bring the public key from somewhere else, such as the project's README, where it is published
with the first release:

```sh
curl -fsSL 'https://selfcloud.example/install.sh' | SELFCLOUD_RELEASE_KEY='ssh-ed25519 AAAA...' sh
```

The script checks the variable first: it must be one `ssh-ed25519` public key line and nothing else, or the script
stops before it downloads anything. It then needs `ssh-keygen` (OpenSSH 8.1 or later), downloads `SHA256SUMS.sig`
and checks it with `ssh-keygen -Y verify`; any failure stops the install. Without the variable it installs as before
and prints `signed release N, not checked: set SELFCLOUD_RELEASE_KEY to check it`, or `unsigned`.
On a first install, `install.sh` has no release number to compare against, so a server can offer an older signed
release even with a pinned key, but `selfcloud update` refuses to go back afterwards.

`selfcloud release verify DIR` checks a downloaded set without a server or a sign-in: `SHA256SUMS`,
`SHA256SUMS.sig` and both clients in `DIR`, with the keys built into the program or `--keys FILE` (one
`ssh-ed25519` key a line). `--number N` also requires release N. It prints `release N commit <40 hex>` and exits 0,
or prints the reason and exits 5.

Every release carries the primary key and an offline backup key and is signed with the primary. A new key comes in a
release signed with an old key that already lists it, so a program that takes that release accepts the next one
signed with the new key. If the primary key is stolen, the thief can sign releases until a program has taken the
next release, signed with the backup, that drops it; a program that missed it must be reinstalled from the install
script with the pinned key.

#### Making a client release

Put the public release keys in `release/keys.pub` before the first release. Before that first release, run
`scripts/client-release.test.sh` once: it builds a release twice with a throwaway key and checks the whole
chain. Push a tag `client-vN` on a commit on `main`, using the next number from 1 to 999999 without leading
zeros. GitHub Actions builds both Linux clients twice, compares the checksums and creates a draft release with
the clients and `SHA256SUMS`.

The signature vouches for code the key holder can rebuild, not for what GitHub built. So before signing, the
key holder builds the same release on their own Linux amd64 computer, from that exact commit:

```sh
git clone https://github.com/shukiv/selfcloud && cd selfcloud
git checkout <commit>
make client-release N=<n> COMMIT=<commit>
```

This needs Node at the version in `web/.node-version` (the build checks it) and Go; Go fetches the exact version
named by the `toolchain` line in `go.mod`. The build also refuses to start unless `HEAD` is `<commit>` and no
tracked file is changed, and when `release/keys.pub` holds no key. Download the draft's `SHA256SUMS` and compare it
with `dist/SHA256SUMS` byte for byte, for example with `cmp`. Its first line names the release number and full
commit. If the two files differ in any way, do not sign. If they are identical, sign on the computer that holds the
private key:

```sh
ssh-keygen -Y sign -f ~/selfcloud-release-1 -n selfcloud-release SHA256SUMS
```

Upload `SHA256SUMS.sig` to the draft and publish it. For a deploy, download all four files into
`release/client-vN/` and run `docker build --build-arg CLIENT_RELEASE=N .`, replacing `N` with the number.
The image build verifies the signature, release number and files. Without `CLIENT_RELEASE` the server serves
its own unsigned build.

## Profiles

A profile is a name for a server address and a key. The profiles file is one JSON document:

```json
{
  "version": 1,
  "current": "home",
  "profiles": {
    "home": { "url": "https://selfcloud.example", "kind": "account", "token": "…" }
  }
}
```

- **Where it is.** `$SELFCLOUD_PROFILES_DIR/profiles.json` when `SELFCLOUD_PROFILES_DIR` is set, otherwise
  `selfcloud/profiles.json` under the user's configuration directory.
- **Permissions.** The directory is created with mode `0700` and the file with mode `0600`. The file is written to a
  temporary file in the same directory (created exclusively, with a random name) and renamed over the old one, so an
  interrupted write leaves the old file whole. A file, or a directory, that any other user can read or enter is refused,
  and the message gives the `chmod` that fixes it. A symbolic link is refused.
- **Which profile is used.** `--profile NAME`, then `SELFCLOUD_PROFILE`, then the current profile (`profile use`). The
  first profile added becomes current. A name given with `--profile` must name a profile. A name from `SELFCLOUD_PROFILE`
  or the current profile that names none is ignored when the command has its address and any key it needs; a one-line
  note on standard error says where it came from, and never repeats the name.
- **Names in messages.** A name that starts with `sc_`, `scd_`, `sct_` or `scl_` is shown as "that name" in error
  messages, even when it is a valid name (for example `sc_ops`), so a key pasted where a name goes is not repeated. Such a
  name still shows in `profile ls` and in the success lines. A value that is not a valid name is shown as "that name" too.
- **A bad address.** A profile whose address is not valid (a user name in it, a scheme other than http or https, a query,
  or no host) makes every `profile` command and every remote command refuse the file, and the message names the profile.
  `profile rm NAME` still works, so the bad profile can be removed.

Commands:

```sh
selfcloud profile add home --url https://selfcloud.example --token-file ./key      # or: pipe the key in
printf '%s\n' "$KEY" | selfcloud profile add ops --url https://selfcloud.example
selfcloud profile use ops
selfcloud profile ls                  # NAME, URL, KIND and CURRENT; never the key
selfcloud profile rm home             # removes the local key only; the server's key is not revoked
```

`profile add` takes the key from `--token-file` or from standard input. It has no flag for the key, so a key never
appears in the command line, in a shell history or in `ps`. It refuses to read a key from a terminal, where what is typed
would be shown. `--ca-file FILE` saves the path of a PEM file of roots with the profile. A plain-http address that is not
loopback needs `--insecure-http` when it is added, and the address is saved; the flag is not saved, so every later use of
that profile needs `--insecure-http` too. `--insecure-skip-verify` is not accepted by `profile add`; see TLS below.

`profile rm` of the current profile leaves no profile current, and says so on stderr.

## The key

| Kind | Prefix | Made by |
|---|---|---|
| `admin` | `sc_admin_` | `selfcloud admin create-key` (local) |
| `account` | `sc_acct_` | `selfcloud admin create-account` (local) |
| `device` | `scd_` | device sign-in, a later slice; the prefix is recognised now |

Any other value is refused. No command in this slice prints a key: `profile add` and `profile ls` show the kind, and a
refusal says what was wrong without repeating the value.

## Where the address and the key come from

Flags win, then the environment, then the profile, then the defaults.

| Setting | Flag | Environment | Profile |
|---|---|---|---|
| Address | `--url` | `SELFCLOUD_URL` | `url` |
| Key | `--token-file FILE` | `SELFCLOUD_TOKEN` | `token` |
| Profile | `--profile NAME` | `SELFCLOUD_PROFILE` | the current profile |
| CA file | `--ca-file FILE` | | `ca_file` |

A profile's key is sent only to that profile's own address. If the address is given another way (`--url` or
`SELFCLOUD_URL` pointing elsewhere), a command that needs a key refuses, and says to pass `--token-file` or set
`SELFCLOUD_TOKEN` for that address. A command that needs no key (such as `info`) sends none when the address is not the
profile's own; when it is, the profile's key is sent with the request, as it is for every command.

A token file must be private (no group or other bits), a regular file, and hold one line.

## Connections, TLS and proxies

- **https only.** Plain http is accepted only for a loopback address (`localhost`, `127.0.0.0/8`, `::1`), or with
  `--insecure-http`, which prints a warning on every use.
- **Certificates are checked.** A certificate that does not verify is refused, and the message says to use `--ca-file`
  for a private root. `--ca-file` adds the roots of a PEM file to the system's.
- **`--insecure-skip-verify`** turns the check off for one command. It prints a warning on every use and is never saved.
- **Proxies.** `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` are honoured. A proxy never changes certificate checking.
- **Redirects are not followed.** The key would go to the new address; a redirect is reported as the error it is, and
  the address should be the final one.
- **Credentials** are sent only as `Authorization: Bearer …`, never in an address, a message or a log line.

## Timeouts and retries

| Flag | Default | Meaning |
|---|---|---|
| `--connect-timeout` | 10s | connecting and the TLS handshake |
| `--header-timeout` | 30s | the wait for the response headers |
| `--timeout` | 2m | the whole request, its body included |

A `429` or `503` answer to a `GET` or `HEAD` is repeated, at most twice. The wait is the server's `Retry-After` (seconds,
or an HTTP date); without a usable one, the client waits one second. A wait longer than 30 seconds is not made: the
command fails at once, and the error says how long the server asked to wait. Other methods (`POST`, `PUT`, `PATCH`,
`DELETE`) are never repeated, so a command cannot send the same change twice.

## Output

- **Default.** A single object is printed as `key=value` lines. A list is a table, with a header row.
- **`--json`.** One JSON document, with the API's own field names. `profile ls --json` is a list of
  `{"name","url","kind","current"}`; it never has a key in it.
- **Text from the server** is shown with control and format characters (including bidi overrides) replaced by spaces, so a
  message cannot make a terminal act or misreport. The left-to-right and right-to-left marks (U+200E, U+200F) are dropped
  instead, so a name does not gain a space, and the zero-width joiners (U+200C, U+200D) pass through, so an emoji sequence
  keeps them. In `--json` every such character is written as its `\uXXXX` escape (a rune above U+FFFF as a surrogate
  pair), which decodes to the same text; a byte that is not valid UTF-8 is written as U+FFFD.
- **Errors** go to standard error. Without `--json`, one line: `selfcloud: <code>: <message>`. With `--json`, the API's
  envelope: `{"error":{"code":"…","message":"…"}}`. The server's error code is cleaned the same way as its message, in
  both modes; a code with a control or format character shows as spaces.

The codes are the API's where the server answered. Otherwise the CLI uses one of: `usage` (a flag or argument is wrong),
`not_found` (no such profile), `unreachable` (no connection), `tls` (a certificate did not verify), `timeout`,
`failed` (anything else), `partial`, or `http_<status>` when the server gave a status without a code.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | done |
| 1 | failed: a connection, a server error (5xx), an I/O or an unexpected error |
| 2 | usage or validation: refused before anything changed (a bad flag, a bad address, a profile file that is not private) |
| 3 | refused by the server: 401, 403, 409, 429, and the other 4xx that are not listed elsewhere |
| 4 | not found: a 404, or a profile name that does not exist |
| 5 | a check failed after a transfer (a checksum did not match); used by the file commands |
| 6 | an upload expired on the server; the file must be sent again from the start; used by the file commands |
| 7 | partial success: some of several targets were done and some failed; used by the commands that take several targets |
| 8 | the file changed on the server after `edit` read it; the edited text is kept in a temporary file and its path is printed |
| 9 | an update is available (`update --check`) |
| 130 | stopped by Ctrl-C or SIGTERM; a transfer keeps what it needs to go on |

`get` exits 5 when the bytes do not match the server's SHA-256; `put` and `upload cancel` exit 6 for an expired upload
(section "Large files"); the commands that take several targets, and `put -r` and `get -r` when some files failed,
exit 7; `edit` exits 8 when the file moved on since it was opened.

## Commands

### Help

`selfcloud help` lists the commands grouped by the credential they need. `selfcloud help COMMAND` shows every form of
one command, and `selfcloud COMMAND -h` shows a command's flags. A mistyped command prints one line and exits 2.

### `info`

```sh
selfcloud info --url https://selfcloud.example
selfcloud info --json            # with a profile: selfcloud info --profile home
```

Prints the server's name, version, public address, whether the web interface is on, the minimum password length, the
size limits, the sharing limit in days, the optional features and the brand name. The route is public, so the call needs
no key; the profile's key is sent only as described under "Where the address and the key come from". `--json` prints the
whole document.

### `api spec`

```sh
selfcloud api spec > openapi.yaml
selfcloud api spec --out openapi.yaml            # refuses to replace a file
selfcloud api spec --out openapi.yaml --overwrite
```

Writes the server's OpenAPI document to standard output, or to a new file. A file is created exclusively, so an existing
file is never replaced without `--overwrite`, and a symbolic link at the name is refused, with or without it. The answer
must be YAML; an HTML page is refused.

### `settings get`, `settings set` and `settings reset`

```sh
selfcloud settings get                         # every setting, then the logo and the icon
selfcloud settings get trash.retention --json
selfcloud settings set trash.retention=48h versions.max_count=20
selfcloud settings reset trash.retention
```

These commands read and change the server's live settings (`GET` and `PATCH /api/v1/settings`). They need an
installation admin key (`sc_admin_...`, from `selfcloud admin create-key` on the server): an account key or a device
token is refused with a 403, and a line after the error names the admin key to use. That line, and the lines that list the
keys or the problems of a refused change, are not printed with `--json`, where stderr stays one JSON line. `settings get` prints a table of `KEY`, `VALUE`,
`SOURCE`, `DEFAULT` and `NOTE` (`locked`, `restart` or both), then a table of the three pictures. With a key it prints
that setting or picture as `key=value` lines (a picture shows `key`, `state`, `type`, `sha256` and `locked`, and `reason` when it has one). A picture the server stored but did not use has the state `unusable`, and its `reason` is one of `row_not_written`, `not_regular_file`, `hash_changed`, `file_missing`, `unreadable` and `invalid_picture`; the table shows it in `NOTE`. `settings logo remove`, `settings icon remove` or `settings app-icon remove` clears it. Durations and sizes are printed as the server writes them, such as `48h0m0s`, so
do not expect a value to come back as it was typed. `--json` prints the server's document.

`settings set KEY=VALUE...` reads the settings first, to learn each key's type, and sends the value in that type's shape:
`true` or `false` for a bool, a whole number for an integer, and the text as it is for a duration, a size or a string,
which the server checks. Everything is judged before anything is sent, so a malformed argument, a key given twice, a
value of the wrong shape, an unknown key or a picture key (use `settings logo set`) exits 2 with nothing changed. A value
may hold `=`, since only the first one splits. The change is all or nothing. A key that the config file or an
environment variable sets is locked: the server refuses it (exit 3) and the command prints `keys: ...`. A value the
server finds invalid exits 2 and each problem is printed. `settings reset KEY...` removes the stored values so the
defaults apply, and prints the same table. A list setting (`ui.scripts`, decision 219) holds a JSON array of strings:
`settings get` prints it as its array and `settings reset` clears it, but `settings set` sends the value as text, which
the server refuses for a list; change the list with `PATCH /api/v1/settings`.

### `settings logo`, `settings icon` and `settings app-icon`

```sh
selfcloud settings logo set logo.svg
selfcloud settings icon set icon.png
selfcloud settings app-icon set app.png
selfcloud settings logo remove
```

`settings logo set FILE`, `settings icon set FILE` and `settings app-icon set FILE` upload a picture as the web interface's
logo, icon or app icon (`PUT /api/v1/settings/brand/logo`, `/icon` and `/app-icon`); `remove` deletes the upload (`DELETE`).
They need an installation admin key. The type comes from the content: a file that starts with the PNG signature is sent as
`image/png`, and otherwise a name ending in `.svg` is sent as `image/svg+xml`. Any other file exits 2 before a request, so a
text file named `x.png` is refused. The app icon is a PNG only: the server refuses an SVG (exit 2). A missing file exits 4; a
directory, no file, two files, or a file over 4 MiB exits 2. The server's own limit is smaller (256 KiB), and its answer for a
file between the two is printed (exit 2), as are its answers for a picture it finds invalid. A picture that the config file
sets is locked (exit 3, `keys: ui.brand.logo`, `ui.brand.icon` or `ui.brand.app_icon`). The app icon draws the installed app's
icons alone, never the favicon. On success the command prints the picture as `key=value` lines (`key`, `state`, `type`,
`sha256`, `locked`, and `reason` for an unusable one); after `remove` the state is `none`, also for an unusable picture.

### `profile add|use|ls|rm`

See Profiles above.

## Sign-in at a terminal

`selfcloud login --url https://selfcloud.example` signs the terminal in as the person who approves it, and saves a
profile with a device token. The command takes no password and sends no credential. It asks the server for a sign-in,
prints the approval page's address and the code on standard error (so `--json` output stays clean), and polls until
someone approves it. The default profile name is `default`; `--profile name` chooses another, and an existing name is
refused (exit 2) until it is removed with `profile rm`. After a sign-in the client prints the next commands to try.

To approve, a person signed in to the web interface opens the approval page, types the code the terminal shows, and
checks the terminal's name and address before pressing "Approve sign-in". The code is never in the page's address.
The terminal's next poll then receives the device token, once. The token starts with `scd_` and is saved in the
profile, with the kind `device`. It is never printed, not on standard output, not on standard error, not in `--json`
output and not in an error.

- The sign-in ends 10 minutes after it starts. An ended sign-in, or one the terminal stops polling, exits 3 and saves
  nothing.
- `--token-file` is refused (exit 2): login reads no key. When `SELFCLOUD_TOKEN` is set, login ignores it and says so
  on standard error in one line that does not show its value.
- A plain `http://` address is refused unless it is a loopback address.

`selfcloud logout --profile name` ends the profile's device token on the server, and then removes the profile. The
request carries only that token, and goes only to the profile's own address; a `--url` that names another address is
refused before any request. A profile that holds an account key or an admin key is not a sign-in, so logout refuses it
before any request, and that key is not revoked. A token the server already refuses is removed from the profile. When
the server cannot be reached, the profile and its token are kept, and `logout` can be run again (exit 1).

`selfcloud whoami --profile name` reads `GET /api/v1/folders` and `GET /api/v1/whoami` with the profile's own token,
sent only to the profile's own address. It prints the name who is signed in (the user's name, or the key's name for an
account or an admin key), the kind, the account's name when there is one, then the profile name, the address and the
number of top-level folders the person can see. With `--json` the server's object is under `whoami`. A server that does
not answer `GET /api/v1/whoami` (404) prints the older lines unchanged and exits 0; any other failure of that request
fails the command as the folder request does. Every name and the address are made safe to print first.

### What a device token is refused

A device token acts as the person who approved it, as a token minted by an account key for a user does, and the refusals
below apply to it. Only the signed-in person's browser session is not refused these.

**401 `unauthenticated`** (the token is not valid). The device was signed out or ran out of time, or its account is
suspended, or its person is disabled or not verified, or a password change or a cut-off ended its sign-in. The CLI
reports this as an authentication failure. A device on a suspended or disabled account gets this 401; it does not get
403.

**403 `forbidden` with `details.reason` `password_change_required`.** The person must change the password first. Every
route answers this until the password is changed, and the change itself ends the device.

**403 `forbidden` with `details.reason` `device_token`.** A route that would mint or change a credential which outlives
the device refuses it, and says so with this reason (decision 125): the office editor, Save As included; creating or
changing a link, a share link or a share credential (`POST /nodes/{nod}/links`, `POST /nodes/{nod}/share-links`,
`PATCH` and `POST .../reset` of a share link, `POST /share/renew`); a sign-in link; a password reset or a verification
mail; a webhook, its change and its secret; starting an import (`POST /api/v1/imports`), resuming one
(`POST /api/v1/imports/{imp}/resume`) or cancelling one (`POST /api/v1/imports/{imp}/cancel`). Use the browser for these.
Pausing an import stays open to a device, since a pause only stops work.

**403 `forbidden` with a message and no reason.** A route that refuses any token acting for a user. The message names
the route's rule, such as "a delegated token cannot list access requests", "a delegated token cannot change permissions"
or "a delegated token has no part in a playlist". The routes are: access requests (list and decide); comments and
activity of people; the directory search; email change (an account key or an installation admin only); folder settings
(`folder settings set`); lock break; media resume; notifications; ownership transfer;
permissions (read and change); playlists; share links (manage); stars and recent items (a read-only token cannot
change them; clearing or removing recent items needs the signed-in user).

Hiding a team space (`folder hide`) and showing it again (`folder show-again`) are not refused to a device token. The list
of hidden spaces (`folder ls --mine --hidden`) is empty for a key or a token: the API answers it only to a person's own
browser session.

**404 `not_found` "no such account" on every route under `/api/v1/accounts/{acc}`** that manages an account: a token never
manages an account, even for an owner. The CLI adds a hint that an account key is needed (see "Folders and groups").

**403 `forbidden` on `POST /api/v1/auth/cli/revoke`** for any credential that is not a device token.

**403 `forbidden` on the settings routes** (`/api/v1/settings` and `/api/v1/settings/brand/...`) for any credential that is
not an installation admin key, a device token included: an installation admin holds no device, so these commands need an
admin key (`selfcloud settings ...`).

The approval step answers its own refusals to the person approving, not to a device: `account_suspended`,
`user_disabled` and `user_not_verified` (403) when the account or person cannot sign in; `password_change_required`
(403) for a person who must change the password; `forbidden` (403) for an installation admin, which holds no device.

## The shell

`selfcloud shell [connection flags]` is a prompt for browsing and moving files. Running `selfcloud` with no arguments
at a terminal opens it; any other time the same command stays batch. The shell takes the connection flags (`--profile`,
`--url`, `--token-file` and the rest), keeps them as given, and puts them first in every one-shot command it runs. A
positional argument is a usage error.

The shell is a thin front end. Every command that already exists as a one-shot command builds that command's words and
calls its function, so its refusals, progress, resume records and exit code are the one-shot command's own. Only
listing, name lookup, `cd`, the local commands and the prompt belong to the shell.

The shell keeps a command's machine output out of the person's way. A successful `mkdir`, `mv`, `cp`, `rename`, or
single-file `get` or `put` prints nothing; `rm` and `rmdir` say `Moved 1 item to the trash.` or
`Moved N items to the trash.`. A failed command prints the one-shot command's own output and keeps its exit code, and
the progress and summary lines stay on standard error. A tree transfer (`get -r`, `put -r`, `mget`, `mput`) drops the
per-item `made`, `sent` and `got` lines and keeps the `renamed`, `skipped` and `failed` lines unchanged. Batch mode is
the same. Inside the shell, messages are printed without the `selfcloud: ` prefix.

The prompt is `drive:/FOLDER/PATH> `, such as `drive:/My files/Docs> `; at a folder's root it is `drive:/My files> `,
with no folder chosen `drive:> `, and when not signed in `drive> `. When the folder plus the path has more than three
names, the folder and the last two stay, with `...` between them: `drive:/My files/.../2025/Trips> `. Every name is
made safe to print first.

A device sign-in starts in that person's own folder, normally `My files`, at its root. An account key starts with no
folder: the shell prints the folders the key reaches and says `Choose one with use NAME or use N.`. A session with no
credential says `Not signed in. Type open ADDRESS to sign in, or help.`.

The opening banner names who is signed in, as `GET /api/v1/whoami` answers it: `HOST, signed in as NAME. Type help for
commands.` for a person, and `HOST, signed in with the account key NAME. Type help for commands.` or `HOST, signed in
with the admin key NAME. Type help for commands.` for a key. A server that answers 404 (an older server) or a request
that fails leaves the older banner, `HOST, signed in (profile NAME). Type help for commands.` or `HOST, signed in. Type
help for commands.`, and the session still starts. Every name and the host are made safe to print first.

A NAME or PATH is relative to the current path, or absolute from the folder's root; `..` is allowed, and the joined
path is cleaned and never goes above `/`. A command that needs a folder and has none says
`choose a folder first: folders, then use NAME`; a command that needs a connection and has none says
`not signed in: open ADDRESS signs in`.

**Shortened commands.** A word that names a command or alias runs it. A start that matches exactly one name runs that
command; one that matches more is refused with `ambiguous command: WORD (could be: A, B)`, and one that matches none
with `no such command: WORD (help lists them)`. `rm` and `rmdir`, and any alias that runs one, run only when typed in
full: a start that would reach one of them is refused with `type rm in full`, `type rmdir in full` or
`type rm or rmdir in full`, so adding a command can never make a script delete something. The typed word is made safe to
print first.

| Shell | What it does |
|---|---|
| `ls [-l] [NAME...]` | lists the current directory, or each NAME that is a directory; a file NAME shows itself. Names are sorted the way the API sorts them, a directory is shown as `NAME/`, and they fill columns that fit the terminal (80 when unknown, one per line in batch). `-l` gives `KIND SIZE MODIFIED NAME`: MODIFIED is the server's RFC 3339 time in local time as `2006-01-02 15:04` (shown unchanged if it does not parse), and SIZE is human (`14 B`, `860.1 MiB`), or `-` for a directory. `dir` is `ls -l`, `pls` is `ls`, and `pdir` is `dir`. |
| `cd PATH`, `cd ..`, `cd /`, `cd -`, `cd` | looks the path up, requires a directory, then moves; `cd -` swaps with the previous path, and `cd` alone goes to the folder's root. |
| `pwd` | prints `/FOLDER/PATH`. |
| `lcd [DIR]`, `lpwd`, `lls [-l] [NAME]` | the same on this computer; `lcd` alone goes home, and `lls` sorts names, marks directories `/`, and adds size and modified time with `-l`. |
| `folders` | the numbered folders the credential reaches: `# NAME KIND ROLE`. |
| `use NAME`, `use N` | chooses that folder at its root. Two folders with the same name are refused: `two folders are named NAME: use N`. |
| `get NAME [LOCAL]`, `get -r NAME [LOCAL_DIR]` | the one-shot `get`. |
| `mget GLOB...` | gets the names in this directory that match each glob; a directory is skipped. |
| `put LOCAL [NAME]`, `put -r LOCAL_DIR` | the one-shot `put`, into the current path. |
| `mput GLOB...` | puts the local files that match each glob, from this computer's current directory. |
| `mkdir [-p] NAME` | the one-shot `mkdir`. |
| `rm [-y] NAME...` | looks every name up first, then asks `Move N item(s) to the trash? [y/N]`; only `y` or `yes` goes on, and anything else prints `Nothing was moved.`. In batch, `-y` is required. |
| `rmdir [-y] NAME...` | looks every name up first and refuses a file with `NAME is not a directory`; then it asks and removes as `rm` does. |
| `mv FROM TO`, `cp FROM TO` | the one-shot `mv` or `cp`: into an existing directory, a rename in place, or a new name in another directory. |
| `rename FROM NEWNAME` | the one-shot `mv` with `--name`; NEWNAME may not hold `/`. |
| `stat NAME` | the one-shot `stat`. |
| `open ADDRESS`, `login ADDRESS` | the one-shot `login`, then the session starts again in the person's own folder. |
| `close`, `logout` | the one-shot `logout`, then the session is signed out. |
| `help [COMMAND]` | the command and alias names in columns, or one command's form. |

`open` refuses to run while `SELFCLOUD_URL` or `SELFCLOUD_TOKEN` is set, and after signing in it switches every later shell command to the new profile.
| `version` | what `selfcloud version` prints. |
| `quit`, `exit`, `bye`, Ctrl-D on an empty line | leave with exit code 0. |

**Quoting.** Words are split on spaces and tabs. `'...'` is literal, `"..."` keeps its spaces and honours `\"` and
`\\`, and outside quotes `\` escapes the next character. `""` is an empty word. There are no variables and no
globbing. An open quote or a trailing `\` is a usage error. A blank line, and a line whose first word starts with `#`,
do nothing.

**Ctrl-C.** Raw mode is on only while a line is read. Before a command runs the terminal is restored, so a transfer
receives Ctrl-C as SIGINT, stops and keeps its resume record. The shell handles SIGINT for its whole life and drains
it, so Ctrl-C during any other command never ends the shell. At the prompt, Ctrl-C clears the line.

**Completion.** At a terminal, Tab completes the word at the cursor. The first word comes from the command and alias
names; later words come from the names a command takes: remote names for `get`, `cd`, `ls`, `dir`, `pls`, `pdir`, `rm`,
`rmdir`, `mv`, `cp`, `rename`, `stat` and `mget`, folder names for `use`, and local names for `put`, `mput`, `lcd` and
`lls`. A word that holds `/` completes inside that directory. Matching is a case-sensitive prefix after the shell's
quoting is undone. One match replaces the word, quoted so the shell reads it back unchanged, with `/` after a directory
and a space after a file; the four marks a name may hold are stripped, since the list and the name lookup read the name
without them. Several matches complete to their longest common start over those stripped names; a second Tab with
nothing new to add writes them, made safe to print, in columns above the prompt. The shell keeps a remote listing for 30
seconds and forgets it after a command that changes files. A name whose stripped form is not safe to print is never put
on the line; it may appear, made safe, in the list only. Completion sends nothing but those listings.

**History.** At a terminal, lines go to `$XDG_STATE_HOME/selfcloud/history`, by default
`~/.local/state/selfcloud/history`. The directory is `0700` and the file `0600`; the last 1,000 lines are loaded, and a
file that grows past that is replaced with the last 1,000. A line is not saved when it is empty, repeats the line
before it, is `open` or `login` after shortening, or is the answer to a yes/no question. `SELFCLOUD_HISTORY=0` keeps
the history in memory for the session only. A file that cannot be read or written prints one line and the shell goes
on. Batch mode keeps no history.

**mget and mput.** `mget GLOB...` gets every name in the current remote directory that matches each glob, with
`path.Match` on the name; `mput GLOB...` puts every local file that matches each glob, with `filepath.Glob` relative to
this computer's current directory. A glob with `/` is a usage error, so a match is in this directory only. A directory
match is skipped with `skipped NAME: a directory; use get -r` (or `put -r`). When a glob matches a symbolic link,
`mput` never follows it and prints `skipped NAME: a symbolic link; put NAME by name to send what it points to`.
A glob that matches nothing is `no match: GLOB`. Every match is tried; the command's exit code is the first failure's,
so batch stops as after any failing command. Ctrl-C stops the whole `mget` or `mput` command and reports how many files
were not started.

**Batch mode.** When standard input or standard output is not a terminal there is no banner and no prompt. Standard
input is read line by line (up to 1 MiB a line), and each command runs in order. The first command whose exit code is
not 0 stops the run, and its code is the shell's; the end of the input exits 0. `put` and `get` get `--quiet`.

**Not in the shell.** `share`, `link`, `access`, `account`, `folder`, `group` and `user` are refused with `CMD is not in
the shell; run selfcloud CMD ...`, and a word starting with `!` says `there is no local shell escape in the shell`.
Sharing and links need an account key, and a share link's secret would land in the terminal's history; run those
one-shot commands directly.

## The full-screen browser

`selfcloud tui [DIR] [connection flags]` opens a full-screen browser with two panes: this computer on one side and the
drive on the other. The local pane starts in DIR, or in the current directory; the drive pane starts in the person's own
folder, usually `My files`, or opens Places when the credential reaches no personal folder. It takes the connection flags
(see "The shell") and signs in like every other command. A second positional argument is refused with
`selfcloud tui takes at most one start directory` (exit 2), and `-h` shows the flags. The program needs a terminal on
both standard input and standard output: without one it prints `selfcloud tui needs a terminal` and exits 2.

The active pane has a mint border and a `▸` before its title; `Tab` switches panes. `Enter` or `→` opens the folder under
the cursor, and `Backspace` or `←` goes to the parent. A folder that has a parent shows `..` as its first row; a
folder's root has none. Folders come before files, and names are sorted without regard to case. Below 80 columns only
the active pane is drawn, and a window smaller than 40 by 10 asks to be made bigger. The mouse wheel scrolls three
rows; a click selects that pane and row, and a double-click opens the folder under it (or `..`).

`F2` or `g` opens Places in the active pane. Places lists `Local: home`, `Local: STARTDIR` for the start directory from
the command line, every drive folder the credential reaches, and then `Shared with me`, `Recent` and `Starred`. The
arrow keys, `PgUp`, `PgDn`, `Home` and `End` choose a place, `Enter` opens it, and `Backspace` or `←` closes the list
without choosing.

The three drive lists show the server's items in the server's order, with no `..` row, titled `DRIVE  Shared with me`,
`DRIVE  Recent` and `DRIVE  Starred`. A list shows at most 500 items; when the server had more, the status line says
`Showing the first 500 items`. A list row has no folder path of its own: `Enter`, `→` or a double-click finds where it
is. A folder row opens that folder; a file row opens its folder with the cursor on the file. When every folder up to
the drive's root is reachable, that folder opens as usual. A folder row whose parent folders are not shared with you
opens by its node id instead: the pane is titled `DRIVE  Shared: NAME/...` for the folders pushed below it, has `..`
as its first row, and lists, makes folders, renames, trashes and copies out by node id. A file row whose parents are
not shared cannot open a folder; the TUI says `The folders above it are not shared with you. F5 copies it to this
computer.`, and `F5` downloads it by its node id. `Backspace` or `←` in a list returns to Places. `Space` and
`Insert` say `Marks work in folders, not in lists`.

`/` asks for words to search for in a dialog titled `Search the drive`; `Enter` searches the drive and shows the
results as a list titled `DRIVE  Search: WORDS`. A search may hold spaces and `/`, but not a control character, and is
at most 256 bytes; an empty search and one that breaks a rule keep the dialog open and say why (`Type words to search
for`, `A search cannot contain control characters`, `A search is at most 256 bytes`).

`Space` or `Insert` marks the item under the cursor, and the same keys unmark it. A mark shows as `✓`, and the pane's
footer counts the marked items and the total size of the marked files. A mark is held by name: listing the pane again
keeps the marks whose names are still there, and opening another folder or starting a copy clears them. The `..` row
cannot be marked or copied.

| Key | What it does |
|---|---|
| `↑`, `↓`, `PgUp`, `PgDn`, `Home`, `End` | move the cursor; in Places, move the highlighted place |
| `Enter`, `→` | open the folder under the cursor (`..` goes up); in a list, open a folder row (by node id when its parents are not reachable), or a file's folder with the cursor on the file; in Places, open the chosen place |
| `/` | search the drive |
| `Backspace`, `←` | go to the parent folder; in a list, return to Places; in Places, close the list |
| `Tab` | switch the active pane |
| `Space`, `Insert` | mark or unmark the item under the cursor (folders, not lists) |
| `F1`, `?` | show help; `Esc`, `F1` or `?` closes it |
| `F2`, `g` | open Places in the active pane |
| `F3` | `View is not available yet` (the key bar draws it greyed) |
| `F4` | `Edit is not available yet` |
| `F5`, `c` | copy the marked items, or the item under the cursor, to the other pane |
| `F6`, `m` | move the marked items, or the item under the cursor, to the other pane |
| `Shift-F6`, `r` | rename one drive item |
| `F7`, `n` | make a new folder in the active pane's place |
| `F8`, `Delete`, `d` | move the marked drive items, or the item under the cursor, to the Trash |
| `F9` | `Menu is not available yet` |
| `F10`, `q` | quit; while a copy runs, this asks first |
| `x` | stop the running copy |
| `Ctrl-R` | list the active pane again |
| `Ctrl-C` | quit; while a copy runs, the first one asks, and a second stops the copy and quits |

The bottom line has ten function-key slots. `F3` View, `F4` Edit and `F9` Menu are drawn greyed and only say they are not
available yet. In a dialog the arrow keys or `Tab` move between the buttons, `Enter` takes the chosen one, and `Esc`
takes the last one, which is Cancel or Keep working. In the name dialog, `Left`, `Right`, `Home`, `End`, `Backspace` and
`Delete` edit the text, `Enter` takes OK, and `Esc` cancels; pasted text loses its line breaks.

**Copy with `F5`.** The items are the marked items of the active pane; when none are marked, the item under the cursor is
used. The copy goes to the place the other pane shows: an upload from this computer to the drive, or a download from the
drive to this computer. A copy between two local folders is refused with `Use your file manager to copy between local
folders`, and a copy between two drive folders with `Copy between drive folders comes in a later version`; F5 makes no
drive-to-drive copy. The source and the destination must both show a loaded folder, or the TUI refuses with
`Choose a folder first`, `Open a folder in the other pane first`, `Wait for this pane to load` or
`Wait for the other pane to load`, and copies nothing.

From a drive list, `F5` first finds the row's folder, saying `Finding where it is…`, and then downloads the row by its
node id rather than by a path, so a row whose parent folders are not reachable still copies. Inside a pane opened by a
folder's node id, `F5` copies the item under the cursor or the marked items out by their node ids. A copy into such a
pane is refused with `Copying into a shared folder opened by itself is not available yet`, whatever the source; a
drive-to-drive copy out of it is refused the same way. Pressing `F5` again on the
same row is left out of the queue, and a rename or Trash of an item a copy uses is refused with `NAME is being copied`,
whichever pane started the copy. If the other pane changes while the folder is found, nothing is queued and the status
line says `The other pane changed: press F5 again`.

Each item becomes one job, and the jobs run one at a time in the order they were added; pressing `F5` again adds to the
queue. An item already queued or running for the same copy to the same place is left out with `Already in the queue:
NAME` or `N items already in the queue`. When a job ends, whether it succeeded or failed, the next one starts. The
status line above the key bar shows the running job's name, destination, progress bar, percentage, bytes, speed, time
left and the number still queued.

Before queueing, the TUI looks for names that are taken at the destination. For an upload it checks the local name on
disk without following a symbolic link; for a download it compares the name with the drive listing the way the server
compares names. If names are taken, a dialog lists them and the choice applies to those items alone. For an upload the
buttons are Replace, Keep both, Skip and Cancel: Replace saves a new version, Keep both lets the server rename the
copies, Skip copies only the items whose names are free, and Cancel copies nothing; the default is Keep both. For a
download the buttons are Replace, Skip and Cancel: Replace overwrites the local copies, Skip copies only the free names,
and Cancel copies nothing; the default is Skip. `Esc` cancels.

`x` stops the running job. Its upload record or part file is kept, so starting the same copy again resumes it; the
status line says `Stopped NAME · Copy it again to resume at N%`, or without the percentage when none is known. The
queue is not cleared: the next job starts after the stop. `x` with nothing running says `No copy is running`.

A finished copy says `Copied NAME → DEST`; a folder says `Copied N files → DEST`, with counts of failed files,
skipped files or changed names added when they apply. A failed job says `Could not copy NAME: ERROR` and the queue goes on. `F10` or
`q` with a copy running asks `Stop the upload and quit?` or `Stop the download and quit?`, offers Stop and quit and Keep
working, and keeps working by default; Stop and quit drops the queue, stops the running job and ends the program after
at most five seconds. `Ctrl-C` with nothing running quits at once; with a copy running it asks the same question, and a
second `Ctrl-C` stops the job and quits.

**Move with `F6`.** A move takes the marked items, or the item under the cursor, of the active pane to the other pane's place.
From the drive to the drive, the server performs the move one item after another and stops at the first error, saying
`Moved N items to FOLDER/` or `Moved N of M: ERROR`. The two panes may not show the same drive folder
(`Choose another folder in the other pane`). A name already taken opens the same dialog as an upload, with Replace
(replace the item there), Keep both (let the server rename the item), Skip and Cancel; the default is Keep both.

From the drive to this computer, each item is queued as a download job with a Trash step, in the copy queue, so `x`
stops it and the next job starts. The job downloads the item by its node id and checks what arrived: every file's
bytes, against the server's SHA-256 when it gives one, and otherwise the size and a hash read back from the disk; a
folder must have every planned file, with no failure and no skip. It then reads the drive item again: a file must still
be the same node under the same name with the same size and time, and a folder's whole tree must be unchanged. Only then
does the drive's item go to the Trash (`Moved NAME to DEST`). If the item changed meanwhile it stays on the drive, and
the message says it changed on the drive during the move and so stays there. If the Trash fails after a checked download
the file is here and also stays on the drive (`Copied NAME to DEST, but it stays on the drive: ERROR`). A stopped or
failed job never moves anything to the Trash. A name already taken locally opens the download conflict dialog, with
Replace, Skip and Cancel as for a copy.

From this computer to the drive is refused with `The TUI does not delete local files: use F5 to copy`, as is a move
between two local folders (`Use your file manager to move between local folders`). In a drive list, `F6` says `Go to
its folder first: press Enter`, because a move needs the item's folder. A move with a pane opened by a folder's node id
on either side is refused with `Moving with a shared folder opened by itself is not available yet`. The TUI never
deletes or renames local files.

**Organising the drive.** `F7` or `n` asks for the name of a new folder in the active pane's place, local or drive.
`Shift-F6` or `r` renames one drive item and starts with its current name in the field. `F8`, `Delete` or `d` asks
`Move NAME to Trash?`, or `Move N items to Trash?`, for the marked drive items or the item under the cursor; Cancel is
the default, and only choosing Move to Trash moves anything.

New folder, rename and Trash refuse a Places list with `Choose a folder first` and a pane that has not loaded with
`Wait for this pane to load`. In a pane opened by a folder's node id, `F7` makes the folder there and rename and Trash
act on the shown node's id. In a drive list, `F7` refuses with `Go to its folder first: press Enter`. Rename and Trash
first find the row's folder, saying `Finding where it is…`, and then open their dialog with the location in its title:
`in FOLDER/PATH` (FOLDER the drive folder's name) when the whole path is reachable, `in a folder shared by OWNER`
or `in a folder shared with you` when it is not. Opening the item's folder first is not needed for either. Rename
and Trash refuse the local pane with
`The TUI does not rename local files` and `The TUI does not delete local files`; they also refuse an item that is
being copied, or that lies inside a folder being
copied, with `NAME is being copied`. Rename refuses more than one marked item with `Rename one item at a time`. A rename
to the same name closes the dialog and does nothing.

A typed name is checked before anything is sent: it may not be empty, must be valid UTF-8, may not be `.` or `..`, may
not hold `/` or `\`, may be at most 255 bytes, and may not hold control characters. A refused name keeps the dialog open
and says why; the drive server checks the name again. On success the pane is listed again with the cursor on the new
name, and a failure is shown (`Could not make the folder NAME/: ERROR`, `Could not rename NAME: ERROR`). Trash moves the
items one after another and stops at the first error (`Moved N of M to Trash: ERROR`); when all go, the marks are
cleared and it says `Moved N items to Trash`.

**Safety.** Every name, message and error drawn on screen goes through the same sanitizer as the rest of the CLI: a
character that is not printable, a format or bidi control, or a byte that is not valid UTF-8 is shown as `?`. The
left-to-right and right-to-left marks are dropped, the zero-width joiners are kept, and a name is shortened to fit its
cells. A terminal escape sequence cannot reach the screen.

## Files

These commands work on the files the signed-in person can reach, with the credential of the profile, `--token-file` or
`SELFCLOUD_TOKEN`. Each one calls the API route that `docs/cli-parity.tsv` names for it, and nothing else, except the
folder walk the server does for a path.

**Naming.** A node is named by its id, `nod_` and 26 characters; `stat` and `ls --json` print it. A folder is named by
its id, `fld_` and 26 characters; a node document's `folder_id` holds it, and `folder ls` lists them (see Folders and groups). A path starts with `/` and is walked by the
server from the folder given with `--folder`; a person's sign-in with no `--folder` reads the path in their own files. Each name in a path is checked before the first request: it may not be
empty, `.` or `..`, hold a `/` or a `\`, a control character, or an invisible character other than the left-to-right
and right-to-left marks and the zero-width joiners (U+200E, U+200F, U+200C, U+200D), start or end with a space, or be
longer than 255 bytes. A refused name costs no request and changes nothing. A name is a name even when it looks like an id or
starts with `-`, because a path always starts with `/`.

| Command | What it does |
|---|---|
| `ls [--folder F] [--all] [PATH \| NODE]` | the children of a path (default `/`, the folder's root), or of a directory node; `--all` follows every page |
| `stat NODE` | one node: id, folder, parent, name, kind, size, MIME type, modified time, role |
| `edit NODE`, `edit --folder F PATH` | opens a small text file in the person's editor (`$VISUAL`, `$EDITOR` or `vi`) and saves the change, only if the server's copy is still the one that was read |
| `mkdir --folder F [--parents] PATH` | a directory; `--parents` makes the missing ones on the way; an existing one is a conflict unless `--parents` |
| `touch --folder F [--parents] PATH` | a new, empty file; a name in use is a conflict. The API cannot change a file's time, so `touch` never changes an existing one |
| `mv NODE DEST [--folder F] [--name N] [--replace --yes]` | moves a node into the directory DEST (a node id, or a path walked in `--folder`), under its own name or `--name` |
| `mv NODE --name N` | renames a node in place |
| `cp NODE DEST [--folder F] [--name N] [--replace --yes]` | copies a node into a directory, as `mv` does |
| `rm NODE... [--yes]` | moves one or more nodes to the Trash |
| `trash ls [--folder F] [--all]` | the trashed nodes, of every folder or of one |
| `trash restore NODE...` | puts trashed nodes back where they were |
| `trash empty [--folder F] [--yes]` | purges the trash for good, of every folder or of one; the command goes on until the API says none is left |
| `trash rm NODE... [--yes]` | purges trashed nodes for good |
| `shortcut add DIR TARGET [--name N]` | a shortcut to TARGET in the directory DIR (both node ids); the target's name unless `--name` |
| `unlock NODE` | breaks the editing lock on a file |

`--json` prints the API's document for `stat`, `mkdir`, `touch`, `mv` and `cp`, and the items of a list for `ls` and
`trash ls`. `rm`, `trash restore`, `trash rm` and `unlock` print one object per target (`target`, `status`, and `error`
when it failed), not the API's document. `trash empty` prints `{"purged": N}`.

**Editing.** `edit` needs a terminal on standard input and standard output, since it hands both to the editor. It reads
the node, refuses a directory or a file over 2 MiB, and then reads the whole text into a private temporary file named
after the node (isolated from the directory, so a name such as `../x` stays there). After the editor exits it compares
the text: an unchanged file is reported and nothing is sent. Text that is not UTF-8, holds a NUL byte, or is over
2 MiB is refused (exit 2) and kept in the temporary file, whose path the error names. A change is sent to the node's
content route with the stored MIME type and `If-Match` set to the etag that was read. A 412 means the file moved on:
the command exits 8 and keeps the edited text, naming its path; any other failed save (a lock, for example) keeps it
too. The temporary file is removed after a save, or after an unchanged edit, and is never left behind otherwise
without its path being printed. Plain output is `size` and `etag`; `--json` prints `{"size":N,"etag":"…"}`.
If the editor exits with an error after changing the text, `edit` keeps the temporary file and prints its path.

A path with no `--folder` is read in the signed-in person's own files when the credential is a person's sign-in (a device
token): the folder `GET /api/v1/folders` lists with kind `personal`. An account key or an admin key still needs
`--folder` for a path, since neither has a person's own files. A node id needs no `--folder`: the node names its own
folder, which `stat` and `ls --json` print as `folder_id`. `mv` and `cp` keep their own rule: they send the folder with
a node-id destination when `--folder` is given, so the server checks the destination against the folder it is in, and a
path destination with no `--folder` is walked in the source node's folder.

**Confirmation.** `rm`, `trash rm`, `trash empty` and `mv` or `cp` with `--replace` ask first. At a terminal the command
shows a phrase and waits for it, then Enter: for one target of `rm` or `trash rm`, the node's name; for several targets,
`yes`; `empty` for `trash empty`; `replace` for `--replace`. The name is read before the question: `rm` reads the node,
and `trash rm` reads the Trash listing, because the node read does not serve a trashed node. A name that the API's name
rules refuse (a control or escape character, an invisible or line-separating character other than the four marks a name
may hold, a path separator, a space at either end, or no name) is never shown: the command exits 2, says to give
`--yes`, and sends nothing, since such a name would reach the terminal inside the question and could not be typed back.
The left-to-right and right-to-left marks and the zero-width joiners are dropped from the phrase, and an answer with or
without them matches, so a marked name is asked for as its plain form. The server refuses to store such names, so
this is a second guard. Without a terminal the command refuses (exit 2) unless `--yes` is given, and reads nothing.

**Several targets.** `rm`, `trash restore`, `trash rm` and `unlock` act on each target in turn, and every target is
checked before the first request. Each result has its own line, or an object in `--json` with `target`, `status` and,
when it failed, the API's `error`. The exit code is 0 when every target is done, 7 when some are done and some are not,
and 1 when none is. With one target the command exits with that target's own code.

**Exit codes.** The table in section "Exit codes" applies: 2 for a usage or confirmation refusal,
3 for a refusal by the server (for example a name in use, or a viewer's delete), 4 for a node or folder that is not there.

**A device sign-in.** No file command is refused by the API's `device_token` reason, which is for the routes that mint a
credential. The one refusal a terminal meets here is `unlock`: the API refuses lock break to every token that acts for a
user, with a message and no reason, and the command adds that a terminal cannot break a lock and the browser can. The
other refusals that apply to a device token are listed in "What a device token is refused".

```
selfcloud ls --folder fld_… /
selfcloud mkdir --folder fld_… --parents /photos/2026
selfcloud mv nod_… /archive --folder fld_…
selfcloud rm nod_… --yes
selfcloud trash ls --all
```

### Mounting the drive

`selfcloud mount [--folder FOLDER] [--cache DIR] [--cache-size SIZE] [--spool-max SIZE] [--read-only] DIR` mounts the reachable spaces as a directory tree. Writes are enabled by default; `--read-only` restores the read-only mount. With no `--folder`, the root shows My files, visible team spaces and, when allowed, Shared with me; a
folder ID makes that space the root. Shortcuts are not shown. Names longer than 255 bytes are shortened at a UTF-8
boundary and given a stable ID suffix. The command runs in the foreground; Ctrl-C or `selfcloud umount DIR` unmounts it.
A folder that does not exist or is not shared with you is refused before mounting.

SIZE takes K, M, G or T, with binary units (so 10G and 10GB both mean 10 GiB). Account and admin keys need
`--folder FOLDER`; a device sign-in can omit it. Free space shows the account's numbers only for an account key; with a
device sign-in it shows a large fixed size.

The block cache defaults to `~/.cache/selfcloud/mount` and 10 GiB per account, so N accounts on one OS user can use up to N times that amount. `--spool-max` limits pending write bytes and defaults to no fixed cap; writes also preserve 1 GiB of free space on the spool filesystem. File data stays in a private identity-specific spool (0700 directory, 0600 files) until the server confirms the upload. `fsync` makes the local spool durable and returns without waiting for an upload; closing the last writer starts a resumable upload after a two-second quiet period. A changed server file is saved as a conflict copy, and pending files are retried on the next mount with the same account. Only one mount per account may use the spool at a time. After unmount, the command keeps sending pending files; a second Ctrl-C stops the drain and leaves the spool for the next mount. Cached blocks are plain copies of file content on the
local disk. The cache directory is private (0700) and block files are private (0600). Metadata calls time out after
30 seconds and reads after 60 seconds; a timeout returns an I/O error to the program using the mount.

Linux and the fuse3 package are required. In Docker, pass `--device /dev/fuse --cap-add SYS_ADMIN`. The mount point
must be an existing empty directory owned by the current user. The mount supports creating files and directories,
writing files, moving files and empty directories to the Trash, and renaming or moving files and directories.

### Mounting at boot with a systemd user service

Sign in once as the user who will run the mount, then create its mount point:

```sh
selfcloud login --url https://selfcloud.example
mkdir -p ~/drive
```

Create `~/.config/systemd/user/selfcloud-drive.service`:

```ini
[Unit]
Description=Selfcloud drive

[Service]
ExecStartPre=-/usr/bin/fusermount3 -uz %h/drive
ExecStart=/usr/local/bin/selfcloud mount %h/drive
Restart=on-failure
RestartPreventExitStatus=2 3 4
RestartSec=10
RestartSteps=5
RestartMaxDelaySec=5min
TimeoutStopSec=10min

[Install]
WantedBy=default.target
```

| Exit code | Meaning |
|---|---|
| 0 | Unmounted normally, including after SIGTERM; files still waiting stay in the spool for the next mount. |
| 1 | Failed for a reason worth retrying, such as an unreachable server, a server 429 or 5xx, or an I/O error. |
| 2 | Usage error, such as a bad flag, malformed folder ID, or unusable mount point. |
| 3 | Refused, such as an HTTP 401 or 403. |
| 4 | Not found, such as a missing profile or folder. |

Use the absolute path where `install.sh` put the client for `ExecStart`; if you installed without root, use
`%h/.local/bin/selfcloud` instead. Add `--folder fld_...` or `--profile NAME` to `ExecStart` when needed. The
pre-start command clears a mount left behind by a crash; its leading `-` tells systemd to ignore a failure when
nothing is mounted. `RestartPreventExitStatus=2 3 4` prevents retries for usage errors, refusals, and missing
profiles or folders. With systemd 254 or newer, the five restart steps grow the delay from 10 seconds to at most
5 minutes. At boot, the first attempts may fail while the network comes up; the unit retries them with growing
delays (exit 1 is retried). On stop, systemd sends SIGTERM; the client unmounts, and files still waiting stay in
the private spool for the next mount with the same account. There is no `ExecStop` command. At shutdown,
Debian 13's user manager has a `TimeoutStopSec` of 120 seconds, so it may stop the mount after about two minutes.

Reload the user service definitions and enable the service:

```sh
systemctl --user daemon-reload
systemctl --user enable --now selfcloud-drive
```

The user service starts at login. To have it start at boot without a login, enable lingering for that user:

```sh
sudo loginctl enable-linger USER
```

See why it stopped or keeps failing with `journalctl --user -u selfcloud-drive`, and stop it with `systemctl --user stop selfcloud-drive`.
`/etc/fstab` is not supported.

## Large files

`put` and `get` move a file of any size the server takes (100 GB by default) in pieces, and go on after a cut
connection from where it stopped. They use the same credential and naming as the file commands.

| Command | What it does |
|---|---|
| `put LOCAL [--folder F] [DIR] [--name N] [--parents] [--replace \| --rename] [--bwlimit RATE]` | sends a local file into the directory DIR (a path walked in `--folder`, default `/`, or a directory's node id), under its own name or `--name`; prints the new file's node |
| `put -r LOCAL_DIR [DIR] [--folder F] [--name N] [--parents] [--replace \| --rename] [-j N] [--checksum] [--verbose \| -v] [--bwlimit RATE]` | sends a whole directory into DIR, making its directories first, with every file and skipping what is already the same |
| `put --resume UPLOAD [--name N] [--replace \| --rename]` | goes on with an upload this client began |
| `get NODE [DEST]`, `get --folder F PATH [DEST]` | reads a file into DEST: a directory, where it takes the server's name, or a new file's path; default the current directory |
| `get -r NODE [LOCAL_DIR]`, `get -r --folder F PATH [LOCAL_DIR] [--checksum] [--verbose \| -v]` | reads a whole directory under LOCAL_DIR, making its directories and skipping what is already the same |
| `get SHARE-LINK [DEST] [--password-stdin]` | reads the file a share link names, with no sign-in |
| `get - [DEST]`, `get --link-file FILE [DEST]` | the same, with the link read from standard input or from a file, so its secret is not in the command line |
| `upload ls` | the uploads this client began and has not finished: their size, the bytes the server had taken when last asked, when they expire, and the local file |
| `upload cancel UPLOAD` | ends an upload; the server drops what it holds |

**Pieces.** `--piece-size` (or `SELFCLOUD_PIECE_SIZE`) sets the size of each piece of `put` and each range of `get`: a
size such as `32MiB` or `100MB`, at least 1 MiB, 64 MiB by default, which fits under a proxy that caps a request at
100 MB. A size above the server's limit (`upload.max_chunk_size`, which `info` prints as `max_chunk_size`) is refused
(exit 2); the default is lowered to it. `--stall-timeout` (default `1m`) ends a piece or a range when no byte has moved
for that long. While the end of a piece is still being sent, a link that stalls ends the piece after the longer of
`--stall-timeout` and `--header-timeout`, counted from the last byte read from the file. Once the piece has been sent
whole, the server (which checks and syncs it) has `--header-timeout` to begin its answer, so for a slow disk raise
`--header-timeout`, not `--stall-timeout`; the answer's first header puts the stall limit back.
`--timeout` does not apply to them, since a large piece on a slow link may take longer than any fixed
limit; it applies to the other requests.

**Upload bandwidth.** `put` and `put -r` take `--bwlimit RATE`, or use `SELFCLOUD_BWLIMIT` when the flag is absent.
The flag wins, including `--bwlimit 0` to disable an environment limit. A plain integer is bytes per second; `K`, `M`
and `G` mean KiB, MiB and GiB, with an optional `/s` (for example `500K`, `2M/s` or `1G`). Zero is unlimited. A
nonzero rate below 32K, a fraction or an invalid value is a usage error (exit 2); the lowest limit is 32K. The limit
is shared across all files and pieces in a recursive upload. Uploads only; `get` is not limited. When set, progress and
the final summary show the limit, and JSON reports include `bwlimit` in bytes per second.

Limited uploads also reduce the piece size to `min(server piece size, max(64 KiB, RATE x 20 seconds / jobs))`. A
single-file `put` uses one job; `put -r` uses its `-j` count because all parallel files share the same limiter. This
keeps pieces under common proxy request limits near 100 seconds. The server's read deadline follows progress: a piece
fails only when 64 KiB do not arrive within `upload.body_timeout` (30 seconds by default), or when it has not ended
by `upload.body_timeout` plus its piece cap at 32 KiB/s. A server with `upload.body_timeout` below about 20 seconds can
still cut a limited upload.

**Repeats.** A piece or a range that fails with a cut connection, a stall, a server error (5xx), a `429`, or a file
another request holds is tried again, after one second, doubling to at most 30 seconds, or after the server's
`Retry-After` when it is 30 seconds or less. `put` first asks the server (`HEAD`) how much it holds and goes on from
there, so no byte the server kept is sent twice, and no piece is sent at an offset the server has not confirmed. After
nine failures in a row with nothing gained (about two minutes of waits), the command stops (exit 1) and keeps what it
has: the error says how to go on.

**Starting an upload.** The server can refuse to start an upload for now, with `429` and `rate_limited` (too many starts
a minute for this caller, with a `Retry-After`) or `too_many_uploads` (this caller already holds its most unfinished
uploads). Neither has written anything, so `put` waits and tries again: the server's `Retry-After` when it is 30 seconds
or less, else one second doubling to at most 30 seconds. A server that does not answer — a dropped connection, or a
`502`, `503` or `504` from a proxy while it restarts — is waited out the same way, within two minutes per file; a
retried start whose answer was lost may leave one unused upload on the server, which expires after a day. The waits are
capped per file at ten minutes for `rate_limited`, 60 seconds for `too_many_uploads` and two minutes for a server that
does not answer; past a cap one file fails with the one-line reason, and the waits do not count against the nine repeats
of a piece. `put -r` stops starting new files when a file hits its cap, lets those already sending finish, counts the
rest as not started in its summary and prints one stop line. For `rate_limited` it is:
selfcloud: the server kept refusing new uploads for 10 minutes; stopped. Run the same command again later to continue.
For `too_many_uploads` it is: selfcloud: too many unfinished uploads on the server; list them with `selfcloud upload ls`,
cancel old ones with `selfcloud upload cancel ID`. The server ends unfinished uploads after a day without activity. For a
server that does not answer it is: selfcloud: the server did not answer for 2 minutes; stopped. Run the same command
again to continue. A `400` at the start is never waited on, and neither is a `500`.

**put.** When `LOCAL` is a symbolic link, `put LOCAL` sends what it points to under the link's name, while `mput` and
`put -r` skip the links they find.
The upload is created with no body, then each piece is sent with the SHA-256 of its bytes
(`Upload-Checksum`). The server drops a piece whose bytes do not match, and `put` sends it again. The local file must
not change during the upload: its size and modification time are checked before each piece and before a resume, and a
changed file stops the upload (exit 1 during it, 2 on a resume) rather than mix two versions. An empty file is complete
when it is created. `--replace` replaces a file of the same name and keeps its old content as a version; `--rename`
takes a free name; without them a name in use is a conflict. When the name is taken by another file while the upload
runs, the bytes stay on the server and the upload waits for a name: `put` exits 3 and says to run
`put --resume UPLOAD` with `--name`, `--rename` or `--replace`, which names it without sending anything again. When a
resume finds the upload finished, the reply to the last piece was lost: the server remembers the file the upload made
for as long as the upload would have lived, whatever the clash rule was (rename included), so the file counts as sent,
named by its id, and a note says so. Nothing is sent again. A server that does not give that answer (an older one) says
the upload is gone, and then a file with the upload's name, size and SHA-256 that is already there counts as sent. A
rename upload, or a resume given `--name`, `--rename` or `--replace`, is not looked up that way, and otherwise the
resume fails as before (exit 4). The lookup asks again after an error that may pass, as the pieces do. When the server still cannot be asked, `put` exits 4, says so, and says to look for the file with `selfcloud ls` before sending it again. Only the upload's id is
taken from the server's `Location`: every request goes to the address the command was given, so the credential never
goes to another host.

**Local names.** When `put` takes the name from the local file (no `--name`), it first replaces or drops the control
characters the server refuses: U+0080 to U+009F become the Windows-1252 character of that byte, while U+0081, U+008D,
U+008F, U+0090 and U+009D are dropped, as is every other control character (U+0000 to U+001F and U+007F). It then removes
the invisible characters the server refuses from it, a format character (Cf) or a line or paragraph separator (Zl, Zp)
other than U+200C to U+200F, and then the spaces at its ends, and says on standard error that it sends the file under the
new name, with the reason for the change. A name that leaves nothing, or one that is still not valid (`.` or `..`, a
separator, or too long), fails before anything is sent. Invalid UTF-8 bytes are left as they are, and the server refuses
them. A name given with `--name` is never changed and is checked as before.

**Records.** Each upload this client began is recorded in a file of its own under `transfers/uploads` in the profiles
directory (`SELFCLOUD_PROFILES_DIR`, or `selfcloud` in the user's configuration directory), so `put --resume` and
`upload ls` find it; a download is recorded under `transfers/downloads` until it is done. A record holds ids, paths,
sizes, times and a download's file version, and no key, link or password. The directories are mode 0700 and the
files 0600; a directory that others may read is refused with the `chmod` to run. A finished, cancelled or expired upload
loses its record. `put --resume` goes on only on the server the upload began on.

**Lifetime.** The server ends an upload a week after its creation however often it is written to
(`upload.max_lifetime`, default `168h`), and one that has received no piece for a day (`upload.expiry`, default `24h`).
A 100 GB file must therefore arrive within a week: about 165 kB/s on average, from start to end, pauses included. If a
saved expiry has passed, the next transfer command forgets the local record before trying it, and `put --resume` says
there is no upload record; start `put` again with the local file. If the server reports expiry before the saved time has
passed, `put` exits 6, names the local file, and says it must be sent again from the start; `upload cancel` of an
expired upload exits 6 too.

The next `put`, `put -r` or `upload ls` forgets a local upload record after its `ExpiresAt` has passed, because the
server has already removed that upload. The next `get`, `get -r`, `zip get`, `put`, `put -r` or `upload ls` removes a
recorded `.part` file when both the record's last-continued time and the regular part file's modification time are more
than 24 hours old. It removes only the exact regular file named by that record, when its size is no larger than the
expected file; a symlink, oversized file, or unrecorded `.part` file is left alone. Each removed file is reported on
standard error, including with `--quiet`; `--json` adds `expired_parts` when at least one file was removed.

**get.** The file is read in ranges into `NAME.part` beside the destination, each range with `If-Range` set to the
file's version (its ETag), and the part file takes the name only when it is complete and checked. When the server gives
the file's SHA-256, the bytes are checked against it; otherwise only the size is checked, and `get` says so. A
mismatch removes the part file and exits 5. After a cut, the next range starts at the part file's size. When the file
changes on the server during the download, the server sends the new version whole instead of a range, and `get` says
so and starts again on it, at most three times; two versions are never mixed. A whole file of the same version in
answer to a range means the server, or a proxy in front of it, ignored the range: `get` says so and stops (exit 1). A
part file that a `get` of the same file left behind is continued by the next one, or started again when the file
changed meanwhile. `get` prints `path`, `size`, `sha256` (of the bytes written) and `checked` (`sha256` or `size`).

**Safe writes.** The name is the server's, so it is checked before anything is written: it must pass the API's name
rules, be one plain name with no separator, not be a device name on any system (`CON`, `PRN`, `AUX`, `NUL`, `CONIN$`,
`CONOUT$`, and `COM` or `LPT` with one digit, in any case and with any extension), leave room for `.part` within 255
bytes, and not start with a dot, so a download never makes a hidden file such as `.bash_profile` unasked. A refused name
exits 2, fetches nothing and writes nothing; the error says to give the destination a name of its own
(`get FILE DIR/NAME`), and a name the person gives may start with a dot. Every write stays inside the destination
directory, and a symbolic link at the file's name or the part file's name is never followed or replaced (exit 2).

The part file is made new, mode 0600 while the bytes arrive, and the finished file takes the mode a new file gets under
the umask, or stays 0600 when the umask cannot be read. An existing part file is continued only when this client began
it for the same file, it belongs to this user, and it has no other name (a hard link); otherwise it is refused (exit 2)
and the error says why, or with `--overwrite` it is removed and a new one made, so its other name keeps its bytes; a
part file the file system will not remove exits 2 and nothing is changed. A part file is never emptied in place. An
existing file at the name is replaced only with `--overwrite`, and only once the new bytes are complete and checked; a
file that appears at the name during the download is kept, and so is the part file. A part file replaced during the
download exits 1 with `part_replaced`, and the file at the name is kept. On a file system without hard links (such as
FAT, exFAT or some network mounts) Linux gives the name with a rename that the kernel refuses when the name is taken
(`renameat2` with `RENAME_NOREPLACE`), so a file that appears at any moment is kept, as it is with a hard link. If that
file system has no such rename either, `get` exits 2, says so, and keeps the part file; it never checks and then renames.
Running the same `get` again with `--overwrite` finishes the kept part file and replaces a regular file at the name,
without fetching the file again while it is unchanged on the server; or the download can go to another file system.
Other platforms take the name by a check and then a rename on such a file system, so a file that appears in that moment
is replaced.

**Share links.** `get 'https://host/s#SECRET'` reads the file a share link names, with no profile and no sign-in: the
link names its own server, so `--url`, `--profile`, `--token-file` and `--folder` are refused with it, and no key of a
profile or of `SELFCLOUD_TOKEN` is sent to that server. Quote the link in a shell. A link on the command line is in the
process list, which other users of the machine can read, and in the shell's history, so to keep the secret out of both,
read the link from standard input with `selfcloud get - [DEST]`, or from a regular file with
`selfcloud get --link-file FILE [DEST]`, where the one argument is then only the destination. The link is the first line
of the input, with the spaces and the line ending around it trimmed, and at most 4096 bytes counted with those spaces (a
longer line is refused, never cut). Standard input must be a pipe or a file, not a terminal, and it cannot also carry
the password, so `get -` and `--password-stdin` are refused together (use `--link-file` with the password on standard
input). `--link-file -` is refused: it takes a file, and `get -` reads standard input. A refusal never repeats the link
or the file's name. The link must be `https` (plain `http` only for a loopback address, or with `--insecure-http`), end
in `/s` and carry its secret after `#`; anything else is refused without a request. A link with a password takes it from
standard input with `--password-stdin`, never from a terminal, where it would be shown as it is typed; without it, the
command exits 3 and says how to give it (after `get -`, the hint names `--link-file`, since standard input holds the
link). The link's credential lasts 15 minutes and is renewed before it ends, so a long download goes on. A link to a
directory, and a link that only takes uploads, are refused (exit 2). The link's secret, the password and the credential
are never printed, logged or written to a record.

```
selfcloud put ./backup.tar --folder fld_… /archive --piece-size 32MiB
selfcloud put --resume upl_…
selfcloud upload ls
selfcloud get nod_… ~/Downloads/
selfcloud get --folder fld_… /archive/backup.tar ./restore.tar
printf '%s\n' "$LINK_PASSWORD" | selfcloud get 'https://drive.example/s#…' --password-stdin
printf '%s\n' "$LINK" | selfcloud get - ~/Downloads/
printf '%s\n' "$LINK_PASSWORD" | selfcloud get --link-file ./link.txt ~/Downloads/ --password-stdin
```

### Whole directories

`put -r` sends a local directory and `get -r` fetches a server directory. The directory's name is the local directory's
name, or `--name` for `put -r`; DIR is where it is put, default the folder's root, and LOCAL_DIR is where it is fetched,
default the current directory. `--folder` names the folder a path is walked in, as it does for one file; a person's
sign-in with no `--folder` uses their own files. `get -r` also takes a directory's node id. `--parents` makes a missing
DIR on the server; without it DIR must exist. `-j N` sends or fetches between 1 and 8 files at once, three by default.

Every directory on the way is made first, empty ones included. Then each file is sent or fetched on its own, with the
same pieces, records and restart rules as one file. A failed piece or range repeats exactly as it does for one file,
including the server's `Retry-After` up to 30 seconds; a file that still fails after five failures in a row, with
nothing gained, is a failed item and the other files go on. Before a file is sent, a file of the same name on the
server that has the same size is hashed and skipped as `same content`; above 256 MiB it is skipped as `same size` unless
`--checksum`. A file of another size, or one whose bytes differ, is other contents: `put -r` fails that file unless
`--replace` or `--rename` is given, and `get -r` fails it unless `--overwrite`. A symbolic link or a shortcut is skipped,
never followed; a directory where a file would go fails that file. `get -r` writes only below LOCAL_DIR through an
`os.Root`, and refuses a symbolic link it meets below it.
`get -r` lists names it cannot write as failed items; when at least one other item was fetched, it exits 7 for a partial result.

**Local names.** Every name `put -r` takes from the local disk first replaces or drops the control characters the server
refuses, as `put` does, then drops the invisible characters the server refuses, a format character or a line or paragraph
separator other than U+200C to U+200F, and then the spaces at its ends; the top directory's name does the same unless
`--name` gives it. Spaces inside the name stay. Each changed name
prints `renamed REL REASON` before its own item line and is listed in the report's `renamed` array. REASON is
`invisible characters removed from the local name`, `spaces removed from the ends of the local name`,
`control characters replaced or removed from the local name`, `invisible and control characters replaced or removed from
the local name`, `control characters replaced or removed and the spaces at its ends removed from the local name`, or
`invisible and control characters replaced or removed and the spaces at its ends removed from the local name`. A name
that leaves nothing, or that is still not valid (`.` or `..`, a separator, or too long), fails that item without being
sent, and a directory so refused is not walked. Two siblings that become one name: the first in the directory's order keeps it, and each
later one fails as a conflict, is not uploaded and is not walked. `--name` is never changed, and a later `get` does not
add the characters back.

By default, `put -r` and `get -r` print only failed items and `renamed REL REASON` notes to standard output; `--verbose`
(or `-v`, which only changes recursive transfers) prints every item line: `made REL/`, `sent REL ID`, `got REL SIZE`, `skipped REL REASON`, and
`failed REL MESSAGE`. The summary goes to standard error, such as
`1,340 files: 1,212 sent, 125 skipped, 3 failed (9.8 GiB in 8:12)` for `put -r`, or `... got ...` for `get -r`; after
it comes one `failed: PATH: REASON` line per failed item. `--quiet` keeps the existing per-item output, summary and failure lines and turns off progress. `--json` prints only the report on standard output, with the arrays `sent`, `got`, `made`,
`renamed`, `skipped` and `failed`. The command exits 0 when every file is sent, got or skipped; 7 when some were and
some failed; when every item failed it exits with their common code if they all have one, else 1; and it exits 130
after Ctrl-C. At
a terminal at least 60 columns by 12 rows, the results stay above a live panel with the active files, totals, counts,
speed and ETA. A `put -r` retry wait appears in the panel and, without a terminal, as a status line. On a smaller terminal the existing one-line progress display is used. Progress is only drawn on a terminal;
piped output has no ANSI control sequences. `--quiet` turns progress off.

### Progress

A transfer shows a line on standard error while it runs:

```
NAME   42%  1.3 GiB / 3.1 GiB   18.4 MiB/s   ETA 1:38
```

The fields are the file's name, the percentage done, the bytes in place and the total, the speed, and the estimated time
left. Sizes use binary units (`KiB`, `MiB`, `GiB`) with one decimal. The speed is a moving average over the last five
seconds, and the estimate follows from it; before a second of samples has passed both show `--` and the estimate
`--:--`. The line redraws at most four times a second. A name that is too long for the terminal is shortened in the
middle with `…`, keeping its start and its extension. A control or format character in a name, an escape byte, an invalid
UTF-8 byte, or a bidi control is shown as `?`.

The line is drawn only when standard error is a terminal, and never with `--json` or `--quiet` (which all the transfer
commands take). Standard output is unchanged in every mode, so a script sees exactly what it saw before. When a
transfer finishes, the line becomes one permanent line, such as `NAME   3.1 GiB in 2:49 (18.6 MiB/s)`. A whole
directory uses a live panel when the terminal is at least 60 columns by 12 rows. The panel lists active files, counts, bytes,
speed and ETA; result lines stay above it. It redraws at most four times a second and switches to the one-line group if the
terminal becomes too small. Below 40 columns the one-line group drops the speed and estimate.

Ctrl-C stops a transfer. `put` keeps the upload's record, and `get`, `version get`, `zip get` and `export` keep the part
file and its record, so running the same command again goes on; the command exits 130. A second Ctrl-C ends the process
at once.

## Folders and groups

A team space is a folder that people share; a group is a set of people that a space can be shared with. These commands
make and change both. They call the routes that `docs/cli-parity.tsv` names for them, and a removal reads the thing's
name once, from the route of `folder show` or `group show`, to ask for it.

**The account.** The commands that manage an account's spaces and groups take `--account acc_...`, or the
`SELFCLOUD_ACCOUNT` variable when the flag is absent. The flag wins. Anything that is not an account id (`acc_` and 26
characters) is refused before a request (exit 2). The account's id is printed by `selfcloud admin create-account`, and
`selfcloud admin accounts`, run on the server, lists every account's id. `folder ls --mine`, `folder settings set`, `folder hide` and `folder show-again` name no account: the
credential's own is used.

**Which credential.** The commands that name an account (`folder create`, `folder ls --account`, `folder show`,
`folder rename`, `folder rm`, every `group` command and `user grants`) need an account key for that account, or an
installation admin key, which manages every account. A device sign-in (`selfcloud login`) cannot manage an account, an
owner's included: the server answers a device token `404 not_found "no such account"` (exit 4) on all of them, and the
command adds the line "this needs an account key; a signed-in device cannot manage an account". Spaces and groups are
managed with a key from a script, or in the web interface by a person. A device sign-in works for `folder ls --mine`,
`folder hide` and `folder show-again`.

**Naming.** A folder is named by its `fld_` id, a group by its `grp_` id and a person by their `usr_` id, as the commands
print them. A name given to `create` or `rename` is checked with the API's name rules before the request: it may not be
empty, `.` or `..`, hold a `/` or a `\`, a control character, or an invisible character other than the left-to-right
and right-to-left marks and the zero-width joiners (U+200E, U+200F, U+200C, U+200D), start or end with a space, or be
longer than 255 bytes. Spaces, Unicode and names that look like ids are names. A name that starts with `-` is given after
`--`, placed right before the name, as in `selfcloud folder create --account acc_... -- -draft` or
`selfcloud group rename --account acc_... grp_... -- -draft`.

| Command | What it does |
|---|---|
| `folder create [--account ACC] [--external-id ID] NAME` | makes a team space; prints it. With `--external-id`, a repeat with the same name and id answers the existing space (exit 0); a name that is taken is a conflict (exit 3) |
| `folder ls [--account ACC [--external-id ID]] [--all]` | the account's team spaces: `ID`, `NAME`, `KIND` |
| `folder ls --mine [--hidden] [--all]` | the folders the credential reaches: `ID`, `NAME`, `KIND`, `ROLE`, `HIDDEN`; `--hidden` asks for only the hidden ones, which the API answers only to a person's own browser session, so it is empty for every key and device token, and `HIDDEN` never prints `true` |
| `folder show [--account ACC] FOLDER` | one space: id, external id, name, kind, root node, its four settings, its file and byte counts, times |
| `folder rename [--account ACC] FOLDER NAME` | a new name |
| `folder rm [--account ACC] FOLDER [--yes]` | removes the space with its files and permissions for good |
| `folder settings set FOLDER [--members-only=B] [--sharing-managers-only=B] [--no-download-for-viewers=B] [--allow-links=B]` | changes the settings given and no other; at least one is required; `B` is `true` or `false`, and a bare flag means `true` |
| `folder hide FOLDER` / `folder show-again FOLDER` | takes a team space off the person's own list, or puts it back; access does not change. Keep the id: `folder ls --mine` no longer shows a hidden space, and the list of hidden ones cannot be read from the command line |
| `group create [--account ACC] [--external-id ID] NAME` | makes a group. With `--external-id`, a repeat with the same name and id answers the existing group (exit 0); a name that is taken is a conflict (exit 3) |
| `group ls [--account ACC] [--all]` | the account's groups: `ID`, `NAME` |
| `group show [--account ACC] GROUP` | one group |
| `group rename [--account ACC] GROUP NAME` | a new name |
| `group rm [--account ACC] GROUP [--yes]` | removes the group, its members and the permissions it holds |
| `group members [--account ACC] GROUP [--all]` | the people in a group: `USER_ID`, `ADDED` |
| `group add-member [--account ACC] GROUP USER` | puts a person in a group; one already there is done |
| `group remove-member [--account ACC] GROUP USER` | takes a person out |
| `user grants [--account ACC] USER` | the team spaces shared with a person: `FOLDER_ID`, `LEVEL`, `GRANTED` |

Plain output is a table for a list and `key=value` lines for one thing. `--json` prints the API's own document, or for a
list the array of its items. A change that answers with no body prints `target=ID` and `status=done` (`group add-member`
and `group remove-member` print `group=`, `user=` and `status=done`). `--all` follows the cursor; without it a note on
standard error says when more exist. Errors go to standard error, as `{"error":{"code":"...","message":"..."}}` with
`--json`.

**Removals ask first.** `folder rm` and `group rm` read the name, and at a terminal ask for it to be typed back and
refuse a different one. With no terminal and no `--yes` they refuse (exit 2) before anything is read or sent. A name
that holds a control character cannot be shown or typed safely, so the command refuses (exit 2) and says to give
`--yes`, which removes by the id. `--yes` skips the question and never skips the checks of the arguments.

**Exit codes.** 0 done; 2 an argument, a name or an account id that is refused locally, or a request the API calls
invalid (a setting on a personal folder, an installation admin as a group member); 3 refused by the server (`forbidden`,
`conflict`, `unauthenticated`); 4 not found (a folder, a group or a user the account does not have). `group add-member`
with an unknown person is exit 4 and the server's message.

**What a device token may do.** `folder hide`, `folder show-again` and `folder ls --mine` work with it. Every command
that names an account is answered "no such account" (404, exit 4), with the hint described under "Which credential"; the
hint is left out under `--json` and is never shown to a key. `folder settings set` is refused to every token, a device
token included, with a plain 403 and the message "a delegated token cannot change a space's settings". The command
reports the server's message and exits 3; for a device token and a 403 that has no `details.reason` (so not a password
that must change) it adds the line "selfcloud: hint: the web interface changes a space's settings" on standard error,
which `--json` leaves out. An account key may change settings, and may not hide a space: only a person's own list can
hide one (403, exit 3).

```
export SELFCLOUD_ACCOUNT=acc_...
selfcloud folder create "Q4 plans"
selfcloud folder ls --all
selfcloud group create Finance
selfcloud group add-member grp_... usr_...
selfcloud user grants usr_...
selfcloud folder settings set fld_... --members-only=true --allow-links=false
selfcloud folder rm fld_... --yes
```

## Sharing

These commands give other people access to files, make share links, and answer requests for access. **They take an account
key** (the account routes also take an admin key). The API's sharing routes refuse any token that acts for a user, which
includes the device token that `login` saves, so a person signed in at a terminal can run only `shared` and
`shared --external` (and sees the API's refusal for the rest, exit 3; for making, changing and resetting a link it is the
reason `device_token`). A route that needs an account (`/accounts/{acc}/...`) answers that token "no such account" (exit 4).
The commands add no rule of their own: what a role may share, the account's switch for links that anyone can open, and a
team space's settings are the server's, and its message comes back as it is.

A person is named by a `usr_` id, a group by a `grp_` id, a link by a `shl_` id, an access request by an `arq_` id, a node
by a `nod_` id and a team folder by a `fld_` id. The commands that act on an account (`--folder`, `link ls --account`,
`link rm --public`) take `--account acc_...`, or `SELFCLOUD_ACCOUNT`; no command returns the account's id, so keep it from
`admin create-account` or `admin accounts`. An id that does not have the right shape is refused before any request (exit 2).

| Command | What it does |
|---|---|
| `share ls NODE` | who holds a role on a node and on the folders above it: subject, kind, role, where it sits, its end, a name |
| `share ls NODE --external` | the addresses of other accounts the node is shared with: address, role, end, when, by whom |
| `share ls --folder F [--account A]` | the grants of a team folder: user, level, when |
| `share grant NODE SUBJECT --role R [--expires T \| --expires-in D] [--message M] [--no-notify]` | gives a user or a group a role: `viewer`, `commenter`, `contributor`, `editor` or `manager` |
| `share grant NODE --external ADDRESS [--expires T \| --expires-in D]` | shares with an email address of another account, as a viewer |
| `share grant --folder F [--account A] USER --level read\|write` | gives a user a level on a team folder (read is viewer, write is editor; members only) |
| `share revoke NODE SUBJECT... [--yes]` | takes roles away (asks first) |
| `share revoke NODE --external ADDRESS [--yes]` | takes an address's access away (asks first) |
| `share revoke --folder F [--account A] USER... [--yes]` | takes a team folder's grants away (asks first) |
| `share transfer-ownership NODE --to USER [--yes]` | gives a file or folder to another active user (asks first) |
| `share no-download NODE on\|off` | turns the node's no-download rule on or off (needs editor) |
| `share editors-can-share NODE on\|off` | lets editors share the node, or not (needs manager) |
| `link ls NODE` | the share links on a node and above it; no secret is shown |
| `link ls --account A [--audience organisation\|anyone] [--kind access\|drop] [--all]` | every live link of an account, with the item's path |
| `link create NODE [--audience organisation\|anyone] [--role R] [--expires T \| --expires-in D] [--password-file FILE\|-]` | a share link; its address is shown once |
| `link create NODE --drop [--title T] [--message M] [--ask-name] [--notify]` | a drop link: anyone with it can send files into the directory |
| `link create NODE --signed [--ttl D] [--inline]` | a short-lived download address of a file, with no sign-in needed to use it; shown once |
| `link update LINK [--audience A] [--role R] [--expires T \| --expires-in D \| --no-expiry] [--password-file FILE\|- \| --no-password] [--title T] [--message M] [--ask-name[=false]] [--notify[=false]]` | changes a link; a field not given keeps its value |
| `link reset LINK` | a new secret; the old address stops working at once for everyone who holds it, and a drop link's unfinished uploads are released; the new address is shown once. It does not ask first |
| `link rm LINK... [--yes]` | removes links (asks first) |
| `link rm --public [--account A] [--yes]` | removes every link of the account that anyone can open (asks first, and says how many live ones; expired ones go too) |
| `access ls NODE` / `access ls --pending [--all]` | the access requests on a node, or the pending ones the caller may decide |
| `access approve REQUEST... [--role R]` | gives the role the person asked for, or `viewer`, `commenter` or `editor` |
| `access deny REQUEST...` | refuses |
| `shared [--recent] [--all]` | what other people shared with the signed-in person: id, kind, role, name, when, place |
| `shared --external` | what other accounts shared with the signed-in person's email address: id, kind, role, name, account, by whom, end (one page) |

**Sharing switches.** `share no-download` and `share editors-can-share` change one switch on a node and send only that
field, so a switch never renames the node. The second argument must be exactly `on` or `off`, and the node must be named by
a `nod_` id; anything else is refused before any request (exit 2). The no-download rule needs editor and
`editors_can_share` needs manager. These two routes do not refuse a device token, so a person signed in with `login` whose
role allows it may use them, unlike the rest of this section. The exit codes are those of the other share commands: 0 done;
2 a usage error or the server's 400; 3 a refusal, including a role that is too low; 4 not found.

```sh
selfcloud share no-download nod_… on
selfcloud share editors-can-share nod_… off
```

A time is RFC 3339 (`2026-12-31T00:00:00Z`); a duration is a Go duration or whole days (`36h`, `30d`). Several targets (revoke,
`link rm`, `access approve` and `deny`) print one row each and exit 7 when only some were done, as the file commands do.
The output of `--json` is the API's own document (a list for a list), except that a link document (`link ls`, `update`, and
the link in `create` and `reset`) keeps only the fields the API names for a link, and create and reset print `{link, url}`.

**External sharing.** `--external` shares a node with an email address of another account, as a viewer and nothing else:
`--role` takes only `viewer` (or is left out), and `--folder`, `--level`, `--message` and `--no-notify` are refused with it
before any request (exit 2). The address is passed as given, never trimmed; an empty address, one longer than 254 bytes,
one without an `@`, or one holding whitespace or a control character is refused before any request (exit 2). On its way to
the server the address is escaped into one path segment, so it can never add a segment or a query. Both accounts need the
external-sharing switch on (`sharing policy set --external-sharing true`); the server refuses otherwise, and its message
comes back as it is. Turning the switch off keeps every grant already made.

The person the address belongs to reads the list with `shared --external`, signed in with `login` (a device token): a
terminal's device token reads the list as a browser session does (decision 203), and the command prints one page;
`--recent` and `--all` are refused with it. A token minted by an account key gets the empty list, and an account key itself
is refused (exit 3), as for any refusal. When the person's email address is not proved, the list is empty and one line on
standard error asks to prove it; proving an address stays in the web interface. Under `--json` the whole answer is printed
unchanged, `items` and `email_proved` together, and the notice is absent. `share ls NODE --external` lists the addresses a
node is shared with, and `share revoke NODE --external ADDRESS` takes one away (asks first; the phrase is the address). A
grant that is not there keeps the server's not-found exit 4.

```sh
selfcloud sharing policy set --external-sharing true
selfcloud share grant nod_… --external guest@other.example --expires-in 30d
selfcloud share ls nod_… --external
selfcloud shared --external
selfcloud share revoke nod_… --external guest@other.example --yes
```

**Links.** A link's audience is `organisation` (members of the account who sign in) unless `--audience anyone` is given. A
link that anyone can open gives the viewer role, needs the node's manager, an end date (30 days by default, 365 at most)
and the account's switch on; the server refuses otherwise. A link never gives manager. A node has one access link and one
drop link: a second is a conflict (exit 3). A drop link takes no role and must end.

**Link secrets and passwords.**

- The address of a share link holds its secret after the `#`. `link create` and `link reset` print it once, as the `url=`
  line (or as `{link, url}` under `--json`), and say on standard error that it cannot be read again.
  The same holds for the address `link create --signed` makes. No other command prints a secret: `link ls` keeps only the
  fields it knows, so even a secret, an address or a hash that a server added is left out.
- A link's password is never taken from the command line, where it would be kept in the shell's history and shown by `ps`.
  `--password-file FILE` reads its first line from a file; `--password-file -` reads it from standard input, which must be a
  pipe or a file, not a terminal. Only one carriage return before the line feed is dropped, and spaces are kept, as in
  `get --password-stdin`, so a password set here opens the link there. The CLI refuses a password outside the
  server's 8 to 256 characters before it sends anything (exit 2). `link update --no-password` removes the password. There is no flag named `--password`.
- An error's message and every stream are scrubbed: the password it read, in each form the output can give it (JSON
  escapes, a space for a tab), in the link's own values and in errors (never in the address line or in a key), and anything shaped like a link's secret (the 43 characters after `/s#`, a signed address's
  token), is replaced by `[hidden]` in what the server answered. A path that only looks like one is left alone. Nothing is
  logged.

```sh
printf '%s\n' "$LINK_PASSWORD" | selfcloud link create nod_… --audience anyone --expires-in 14d --password-file -
selfcloud link ls --account acc_… --audience anyone
selfcloud link rm --public --account acc_… --yes
selfcloud share grant nod_… usr_… --role editor --expires-in 30d --no-notify
selfcloud share grant --folder fld_… --account acc_… usr_… --level read
selfcloud access ls --pending
selfcloud access approve arq_… --role viewer
```

**Destructive commands** (`share revoke`, `share transfer-ownership`, `link rm`, `link rm --public`) ask first. At a terminal
the question names what will happen (the node and the person or address, the links, or how many links the account has that
anyone can open) and the person types the phrase it shows: the subject's id, the address, the node's name, the link's id, or
`yes`. Without a terminal the command refuses with exit 2 unless `--yes` is given; nothing is sent before the answer.

**Exit codes.** 0 done; 2 a usage error, or the server's 400; 3 a refusal by role, policy, a device token (reason
`device_token`: use the browser to make or change a link) or a conflict; 4 not found (a link, a node, a person, an account);
7 some of several targets done.

**Not here.** The no-download flag belongs to a node and to a team folder's settings, not to a link or a grant, so no flag of
these commands sets it. On a node it is set with `share no-download` (above); on a team folder, with
`folder settings set --no-download-for-viewers`.
## Webhooks, imports and jobs

**Which credential reaches what.** The webhook routes are under `/api/v1/accounts/{acc}`, so an account key reaches them
and a device token does not. The reads, `rm`, `test` and `retry` answer a device token "no such account" (404, exit 4);
`add`, `update` and `rotate-secret` refuse it first, with 403 and the reason `device_token` (exit 3), whose message says to
use the browser, which is no help here: only the account key manages webhooks, and the browser's session is refused too.
Either way, in plain output the command adds the line `hint: this needs an account key; a signed-in device cannot manage
an account`. The import routes belong to a
signed-in person, so they are the other way round: an account key or an admin key is refused with 403 ("imports are for a
signed-in user"), exit 3, and plain output adds `hint: imports belong to a signed-in person; an account key or an admin
key cannot use them`. No hint is printed under `--json`.

| Command | Credential | Refused to |
|---|---|---|
| `webhook ls`, `show`, `deliveries` | an account key (an owner's browser session reads them too) | a device token (404); an admin key |
| `webhook add`, `update`, `rotate-secret` | an account key | a device token (403, reason `device_token`); everything else (403 `forbidden`, "only the account key manages webhooks") |
| `webhook rm`, `test`, `retry` | an account key | a device token (404); everything else (403 `forbidden`, "only the account key manages webhooks") |
| `import sources`, `show`, `items`, `pause` | a device token (the person who started the import) | an account key and an admin key (403) |
| `import archive set` | an account key, or an admin key | a device token (404) |
| `job show` | an account key or an admin key for the job's account; a device token for a job its own sign-in queued | a job of another account (404) |

All of these take `--json`, the global flags of every remote command, and, for an account route, `--account acc_...`
(or `SELFCLOUD_ACCOUNT`), which is checked before any request.

### Webhooks

```sh
selfcloud webhook add --account acc_… --endpoint https://hooks.example.test/in --event file.created,file.deleted
selfcloud webhook ls --account acc_…
selfcloud webhook show --account acc_… whk_…
selfcloud webhook update --account acc_… whk_… --state paused
selfcloud webhook rotate-secret --account acc_… whk_…
selfcloud webhook test --account acc_… whk_…
selfcloud webhook deliveries --account acc_… whk_… --all
selfcloud webhook retry --account acc_… whk_… dlv_…
selfcloud webhook rm --account acc_… whk_…
```

- `--endpoint` is the address events are sent to. (`--url` is the server's address, as in every remote command.) The client
  checks the form only: an absolute `http` or `https` address, ASCII with no spaces, at most 2048 characters, with a
  host and no user name or password. An address with `user:password@` is refused before any request, and the refusal never
  repeats the address. Which hosts a webhook may reach (no loopback or private address unless the operator allows it, and
  `https` unless the operator allows `http`) is the server's decision, and its refusal is shown as it comes (exit 2).
- `--event` names an event type; repeat it or separate types with commas. The types are `comment.created`,
  `comment.deleted`, `comment.reopened`, `comment.resolved`, `comment.updated`, `file.created`, `file.deleted`,
  `file.moved`, `file.restored`, `file.updated`, `import.cancelled`, `import.completed`, `import.failed`,
  `import.started`, `quota.exceeded`, `quota.warning`, `upload.completed`, `user.created`, `user.verified` and
  `webhook.test`. A type that is not in the list is refused before any request.
- `update` sends only the flags that are given: `--endpoint`, `--event` (replaces the list), `--description` (an empty one
  clears it) and `--state active|paused`. A webhook the server disabled leaves that state only with a new `--endpoint`
  or after its secret is rotated (409, exit 3). A webhook is held (`key_revoked_at` shows when, and
  it is paused) after a key that registered it, set its `--endpoint` or rotated its secret was revoked. The hold
  clears only when the key that last set the URL and the key that last set the secret are both usable: a `--state` is
  refused (409, exit 3) until `rotate-secret` and `update --endpoint <same URL>` (the same URL counts, and does not reset
  a disabled webhook) have both been run with a usable key; `--endpoint` and `--state` can go together after the rotation.
  The 409 says which is left, the URL or the secret or both. This is a change for embedding applications.
- `rm` and `rotate-secret` ask first. At a terminal the person types the webhook's id; with `--yes` the question is skipped;
  with no terminal and no `--yes` the command refuses before any request (exit 2). A webhook has no name, so the id is the
  phrase. Removing a webhook removes its delivery log. After a rotation the secret it replaces keeps signing for a grace
  period, which `previous_secret_until` shows, so a receiver can switch without a gap; only one old secret is kept.
- `test` queues a `webhook.test` event for an active webhook and prints its `event_id`. `deliveries` lists the log, newest
  first (`--all` follows every page). `retry` queues one failed delivery again; a delivery that is not failed, a disabled
  webhook and a full queue are conflicts (exit 3).

**Webhook secrets.** The signing secret is shown once: by `add` and by `rotate-secret`, as `secret=whsec_…` (and as a
`secret` field under `--json`), with a note on standard error that it cannot be read again. No other command prints a
secret. `ls`, `show`, `update`, `test`, `deliveries` and `retry` print only the fields of their own view, so a secret, a
signature, a header or an event body that a server sent beyond those fields is not shown, plain or `--json`. The delivery
log holds the event's id and type, the attempts, the last status code and a fixed error word, and no signature or body. No
error repeats the text of an answer or an address. A receiver checks a delivery with the `Selfcloud-Signature` header:
`t=<unix seconds>,v1=<hex>[,v1=<hex>]`. To check one, take the secret's text after `whsec_` and decode it from unpadded
base64url: the 32 bytes that come out are the HMAC key (the whole `whsec_…` string is not). Compute HMAC-SHA-256 with
that key over the text `<t>.<body>`, where `<t>` is the number from the header, in decimal, and `<body>` is the request
body exactly as received, and compare its lowercase hex with each `v1` value. While a rotated secret's grace period lasts
the header carries two `v1` values, one for each secret that is signing; accept the delivery if either one matches. A
receiver should also refuse a `t` that is far from its own clock. Keep the secret in the receiver's own configuration, and
never in an address or an argument list. After a rotation the command prints on standard error that the old secret keeps
signing until `previous_secret_until`, and that a second rotation ends that at once.

### Imports

```sh
selfcloud import sources
selfcloud import show imp_…
selfcloud import items imp_… --all
selfcloud import pause imp_…
selfcloud import archive set --account acc_… on
```

Starting, resuming and cancelling an import happen in the browser: a device token is refused all three (decision 125) and
the import routes refuse keys. `import items` pages by sequence number: `--after SEQ` starts after an item, `--limit N`
(1 to 500, default 100) sizes a page, and `--all` follows the pages. The server's `next` is the last item's number on every
page that has an item, so a page shorter than the limit is the last one; only a full page prints the note that more may
exist, with the `--after` number to read on from. `import archive set on|off` turns the archive source on or off for
an account.

### Jobs

`selfcloud job show job_…` prints a job's kind, target, status (`queued`, `running`, `succeeded` or `failed`), the error
fields of a failed job, and its times. `--wait` polls until the job has succeeded or failed, waiting half a second at
first and doubling to at most five seconds between polls, and prints the last state; a job that failed exits 1 with the
error name `job_failed`, and `--wait-timeout DURATION` (default 30m; only with `--wait`) ends a wait that does not finish
with the error name `timeout`, which names the job: it goes on running. Without `--wait`, a failed job is data, and the
exit code is 0.

## Zips

A zip is made by the server, as a job, from one or more nodes, and kept for a while for the person who asked for it. Zips
use the same credential and naming as the file commands.

| Command | What it does |
|---|---|
| `zip create NODE... [--wait] [--wait-timeout D]` | zips nodes, each an id or, with `--folder F`, a path; prints `zip=ID` |
| `zip get ZIP [DEST] [--overwrite] [--piece-size S]` | downloads a ready zip as `get` downloads a file |
| `zip rm ZIP... [--yes]` | removes zips now, rather than at their expiry; asks first |

`zip create` prints the zip's id at once. With `--wait` it follows the zip until it is ready, and prints `zip`, `state`,
`size` and `skipped`, the number of items the server left out. It asks for the zip's first byte at once, then again after half a
second, and then at growing waits of at most five seconds. The body is never read, so a proxy that drops the `Range` header costs
only the headers, and a whole answer is taken as ready. `--wait-timeout` (default `30m`) ends the wait with exit 1 and `timeout`; the server goes on
making the zip, so `zip get` works later. `--timeout` stays the limit of one request. A zip that failed, or was removed or
expired, is answered by the server as a zip that does not exist, so the wait reports `zip_failed` (exit 1) and cannot say which.
`--json` prints the API's document, with `state`, `size` and `skipped` added under `--wait`.

`zip get` resumes after a cut like `get`: ranges with `If-Range`, `NAME.zip.part` with a record, the SHA-256 checked (the zip's
ETag is its SHA-256), and no overwrite without `--overwrite`. The name is the server's: the node's name and `.zip` for one
node, `download.zip` for several. A zip still being made is refused (exit 1, `zip_not_ready`). After a download, a note says how many items
were left out. A server that answers the range with the whole zip is named, and `zip get` stops (exit 1). A shortcut is not zipped (exit 2), a node whose download is turned off for the person is refused (exit 3), and
so is a person with too many unfinished zips (exit 3). `zip rm` of a zip still being made is refused (exit 3).

A playlist cannot be managed from the command line: the server refuses every key and token for it, so it stays in the browser.

```
ZIP=$(selfcloud zip create nod_… nod_… --wait | sed -n 's/^zip=//p')
selfcloud zip get "$ZIP" ~/Downloads/
selfcloud zip rm "$ZIP" --yes
selfcloud zip create --folder fld_… /reports /photos --wait --json
```

## Account keys and the quota warning

**Which credential reaches what.** The key routes and the quota-warning routes are under `/api/v1/accounts/{acc}`. A key
is an installation admin's to make, list and revoke, and every key route refuses an account key or a device token with 403;
in plain output the command adds `selfcloud: hint: this needs an installation admin key`, which `--json` does not print.
The quota warning is the account's own setting, so an account key reads and changes it; an installation admin key reaches
it too, and a device token is refused.

| Command | Credential | What it does |
|---|---|---|
| `account key create --account ACC [--expires TIME] NAME` | an installation admin key | makes a key and prints it once |
| `account key ls --account ACC` | an installation admin key | lists an account's keys |
| `account key revoke --account ACC KEY [--yes]` | an installation admin key | revokes a key now; also ends the web sessions and unspent sign-in links the key started, and holds its webhooks |
| `account quota-warning show --account ACC` | an account key or an admin key | prints the warning level |
| `account quota-warning set --account ACC PERCENT` | an account key or an admin key | sets it |
| `account quota-warning clear --account ACC` | an account key or an admin key | sets it back to the default |

```sh
selfcloud account key create --account acc_… --expires 2030-01-01T00:00:00Z backups
selfcloud account key ls --account acc_…
selfcloud account key revoke --account acc_… key_…
selfcloud account quota-warning show --account acc_…
selfcloud account quota-warning set --account acc_… 90
selfcloud account quota-warning clear --account acc_…
```

- `account key create` takes one name. `--expires` is an RFC 3339 time in the future; a time that has passed is refused
  before any request. The secret is shown once, as `key=…`, with a note on standard error that it cannot be read again. No
  other command prints it: `ls` shows an id, a name, a prefix, when the key was made, when it expires, when it was revoked
  and when it was last used, and nothing else.
- `account key revoke` asks first. At a terminal the person types the key's id; with `--yes` the question is skipped; with
  no terminal and no `--yes` the command refuses before any request (exit 2). Revoking a key stops every program that uses
  it at once.
- The quota warning is the share of the quota at which the server sends `quota.warning`; `quota.exceeded` is at 100.
  `set` takes one whole number from 1 to 99, and `clear` goes back to the server's default. Both print the level the
  server answered, as `percent=N`, and `--json` prints `{"percent": N}`.
- The local `selfcloud admin create-key`, `list-keys` and `revoke-key` work on a host with no running server, against its
  data folder. These commands work over the API, on any host that can reach the server.
- Exit codes: 0 when the command is done; 2 for a usage error before any request (a bad `--account`, a blank name, an
  `--expires` that is not RFC 3339 or not in the future, a percent outside 1 to 99, or `revoke` with no terminal and no
  `--yes`); 3 when the server refuses (403, 409); 4 when the account or key is not found; 1 when an answer is not the
  document the command expects.

## Accounts

`account create`, `ls`, `update` and `rm` need an installation admin key. `show`, `usage`, `audit` and `audit export` take
a key that manages the account: an account key for that account, or an installation admin key. A device token is refused.
A 403 from one of the four admin commands adds a plain-output hint that names the installation admin key; a device token's
404 on an account route adds the hint that the command needs an account key.

| Command | What it does |
|---|---|
| `account create [--external-id ID] [--quota SIZE] [--owner-email EMAIL --owner-verification email\|link\|none [--owner-name NAME] [--owner-locale TAG]] NAME` | makes an account, and with the owner flags its first owner; prints it |
| `account ls [--all] [--status active\|suspended] [--external-id ID] [--search TEXT]` | lists accounts, oldest first |
| `account show [--account ACC]` | prints one account |
| `account update [--account ACC] [--name NAME] [--external-id ID] [--quota SIZE] [--status active\|suspended] [--yes]` | changes only what is given |
| `account rm [--account ACC] [--yes]` | removes an account and everything in it, in the background; asks first |
| `account usage [--account ACC]` | prints an account's usage and limits |
| `account audit [--account ACC] [--all] [--action ACTION] [--actor ID] [--since TIME] [--until TIME]` | prints the audit log, newest first |
| `account audit export [--account ACC] [--since TIME] [--until TIME] [--action ACTION] [--actor ID] [-o FILE] [--force]` | streams the audit log as CSV, to standard output or a file |

`create` and `ls` name no account. Every other command takes `--account acc_...`, or `SELFCLOUD_ACCOUNT` when the flag is
absent; a value that is not an account id is refused before any request (exit 2). `create` trims the one name and sends
only the flags given. The owner flags belong together: `--owner-email` and `--owner-verification` are required, while
`--owner-name` and `--owner-locale` are optional. Verification is `email`, `link` or `none`. A link and its expiry are
printed only when they are made, with a note on standard error that the link is shown only now. An account created again
with an `--external-id` that exists is answered 200, changed not at all, and the command says so.

`--json` prints an allow-listed account object: `id`, `external_id`, `name`, `status`, `quota_bytes`, `used_bytes`,
`used_files`, `created_at`, `updated_at` and, when one was made, `owner` with its `verification`. Every other `--json`
answer comes from its own allow list too: the same account object where one is printed, the twelve usage fields as an
object, the job's `job_id` and `status`, and audit entries with the plain fields (`id`, `time`, `actor`, `action`,
`target`, `outcome`, `ip`, `user_agent`); their `details` is left out, a free-form map that cannot be allow-listed. A
token, a secret, or a field the API adds beyond that list is never printed, in either output.

`ls` prints `ID NAME STATUS QUOTA USED FILES CREATED` in the store's order, `created_at` then `id`, so oldest first;
`--status` takes `active` or `suspended`, `--external-id` selects one
external id, and `--search` matches the name or external id. `--all` follows every page, otherwise a note says more exist.
`usage` prints `quota_bytes`, `used_bytes`, `reserved_bytes`, `available_bytes`, `files`, `folders`, `used_files`,
`users_active`, `users_pending`, `search_text_bytes`, `search_text_cap` and `search_text_skipped` as `key=value` lines; a
null quota or available count prints empty. `audit` prints `TIME ACTOR ACTION TARGET OUTCOME IP`, with the actor as
`kind:id`; `--action` and `--actor` filter it, and `--all` follows every page.

`audit` and `audit export` take `--since` and `--until`: a TIME is RFC 3339 (`2026-11-01T00:00:00Z`) or a date
(`2026-11-01`), which means midnight UTC. A value that is neither is refused before any request (exit 2), naming the flag;
with both given, `--until` must be after `--since`. The window selects entries at or after `--since` and before `--until`,
and is sent as RFC 3339 UTC.

`audit export` streams the same log as the CSV the API writes (a UTF-8 BOM, CRLF line ends, newest first), byte for byte
to standard output, or with `-o FILE` to a file. The body is read as it arrives, with no overall timeout; it ends when no
byte has moved for a minute. With `-o`, the bytes land in a temporary file in FILE's directory (mode 0600), which is
synced and renamed over FILE, so a failure leaves FILE as it was and removes the temporary file. An existing FILE is
refused before any request (exit 2) unless `--force` replaces it; a name that is not a regular file is refused even with
`--force`. A body that ends early is a failure (exit 1) with a plain message on standard error, and no file is left. A 429
(an export of the account is already running) prints the server's message and a note with the wait in seconds, exits 3,
and is not retried. `--json` is refused (exit 2): the export is CSV, not a document. `--action` and `--actor` filter it as
they filter `audit`, and are at most 100 characters. The export itself is audited as `audit.exported`.

`update` sends only the fields given. `--external-id ""` clears it, `--quota 0` removes the limit, and `--status active`
does not ask. Suspending asks first, as does `rm`; without a terminal and without `--yes` the command refuses before any
request (exit 2). At a terminal the person types the account's name. `rm` answers with a job, prints `job_id` and `status`,
and notes on standard error to follow it with `selfcloud job show JOB_ID`.

```sh
selfcloud account create --external-id crm-3 --quota 10GiB "Sales"
selfcloud account create --owner-email owner@example.com --owner-verification link "Sales"
selfcloud account ls --status active
selfcloud account update --account acc_… --quota 20GiB
selfcloud account usage --account acc_…
selfcloud account audit --account acc_… --action file.read
selfcloud account audit --account acc_… --since 2026-11-01 --until 2026-11-08
selfcloud account audit export --account acc_… --since 2026-11-01 -o audit.csv
selfcloud account rm --account acc_… --yes
```

## Installation admins

An installation admin manages the server: the settings, accounts and other admins. These commands run against a server
and need an installation admin key (`sc_admin_…`, from `selfcloud admin create-key` on the server). An account key or a
device token is refused (403, exit 3), and plain output adds `hint: this needs an installation admin key`; no hint is
printed under `--json`. The other `selfcloud admin` commands work on the local data folder and are not described here.

| Command | What it does |
|---|---|
| `admin ls [--all]` | lists the installation admins, each `usr_…` id, email, name, status, verification time and last sign-in time |
| `admin add --verification email\|link [--name NAME] EMAIL` | makes a pending installation admin and shows how it verifies |
| `admin rm USER [--yes]` | removes an installation admin; asks first |

`admin ls` prints `ID`, `EMAIL`, `NAME`, `STATUS`, `VERIFIED`, `LAST SIGN-IN` and `CREATED`. One page is read unless
`--all` follows the cursor; a note on standard error says when another page exists. `--json` prints only those fields,
even when the server answers with more.

`admin add` sends one email address and the verification method. With `email` the server sends a code, and the output
has `sent=true|false`; with `link` it answers a sign-in link, and the output has `link` and `link_expires_at`. The link
holds a secret and is shown only in that output: a note on standard error reminds you to give it to the new admin, and
the token in the server's answer is never printed. `--name` sets the display name; without it, the field is not sent.
The email address is checked by the server, and the new admin stays pending until it verifies. `--json` prints `id`,
`email`, `display_name`, `status` and a `verification` object with `method`, `url`, `expires_at` and `sent` (each
verification fills the fields that apply, and the token is absent).

`admin rm` takes a `usr_` id. Without `--yes` it asks you to type the id first, and with no terminal it refuses before
anything is sent. A removal the server refuses because it would leave no way in (for example, the last active admin) is
reported with the server's message (409, exit 3).

```sh
selfcloud admin ls --all
selfcloud admin add --verification link --name "Ann" ann@example.com
selfcloud admin rm usr_… --yes
```

Exit codes are the usual ones: 0 done, 1 failed, 2 usage or a bad id, 3 refused (401, 403, 409 or 429), 4 not found.

## People

The people commands list, add, change and remove an account's people. They take `--account acc_...`, or the
`SELFCLOUD_ACCOUNT` variable when the flag is absent, and a person is named by their `usr_` id, as the commands print it.
They need an account key for that account, or an installation admin key; a device sign-in (`selfcloud login`) cannot
manage an account, an owner's included, and the server answers it `404 not_found "no such account"` (exit 4).

| Command | What it does |
|---|---|
| `user add [--account ACC] --verification email\|link\|none [--name NAME] [--locale TAG] [--role ROLE] [--external-id ID] EMAIL` | adds a person. `email` mails them a sign-in link, `link` prints one once, `none` makes them active at once. With `--external-id`, a repeat with the same id and fields answers the existing person (exit 0) and changes nothing |
| `user ls [--account ACC] [--all] [--email EMAIL] [--external-id ID]` | the account's people: `ID`, `EMAIL`, `NAME`, `ROLE`, `STATUS`, `VERIFIED` |
| `user show [--account ACC] USER` | one person: id, external id, email, display name, locale, role, status, verification time, quota and the limit that applies, times, a pending email and the last sign-in |
| `user update [--account ACC] USER [--name NAME] [--locale TAG] [--role ROLE] [--external-id ID] [--status active\|disabled] [--quota SIZE\|default] [--email EMAIL --verification email\|link] [--yes]` | changes only what the flags give; `--external-id ""` clears it, `--quota default` uses the account's default and `0` lifts the limit |
| `user rm [--account ACC] USER [--transfer-to USER2 \| --delete-files] [--yes]` | removes a person; `--transfer-to` gives their My files to another person and requires an account-key profile, or `--delete-files` removes them |

**A sign-in link is shown once.** `user add --verification link`, and an email change that answers with a link, print
`link=` and `link_expires_at=` in the answer, and the note "the sign-in link is shown only now; give it to the person"
on standard error. The API does not keep the link to show again. The `token` that the response also carries is never
printed, in plain output or under `--json`.

**Changing an email.** `--email` and `--verification` are given together; a new address stays pending until the person
follows the mail or the link, and the answer prints the verification the same way as `user add`.

**Disabling asks first.** `user update --status disabled` reads the person's id, and at a terminal asks for it to be
typed back; with no terminal and no `--yes` it refuses (exit 2) before anything is sent. `user rm` asks the same way.
`--yes` skips the question and never skips the checks of the arguments.

Plain output is a table for a list and `key=value` lines for one person; `--json` prints the person's fields (never a
secret) and, for a list, their array. A removal prints `target=ID` and `status=done`. Errors go to standard error.

**Exit codes.** 0 done; 2 an argument refused locally (no `--verification`, a bad method or quota, `--email` without
`--verification`, `--transfer-to` with `--delete-files` or naming the same person); 3 refused by the server; 4 not found.
The server refuses removing the last active owner, removing yourself, and removing a person whose My files is not empty
without `--transfer-to` or `--delete-files`, all with a conflict (exit 3); for a conflict the command adds the line
"selfcloud: hint: use --delete-files from a signed-in owner session, or --transfer-to USER with an account-key profile"
on standard error, which `--json` leaves out.

```
export SELFCLOUD_ACCOUNT=acc_...
selfcloud user add --verification email --name "Ann Lee" ann@example.test
selfcloud user ls --all
selfcloud user update usr_... --quota 10GiB
# Use an account-key profile for --transfer-to.
selfcloud user rm usr_... --transfer-to usr_... --yes

## Sign-in links and resets

These commands manage one person's way back into an account. They take `--account ACC`, or `SELFCLOUD_ACCOUNT`, like
the other account commands, and the server's rules are the ones that decide who may ask for what.

| Command | What it does |
|---|---|
| `user verify USER --method email\|link\|none` | sends a pending person their invitation again, or verifies them outright |
| `user reset-password USER --method email\|link` | starts a password reset; the person chooses the new password |
| `user sign-in-link USER [--next PATH]` | makes a one-time link that signs the person in |
| `user sessions end USER [--ref REF]` | ends the person's web sessions: a sign-in link's, or all of them |
| `user revoke-tokens USER [--yes]` | ends every sign-in of the person on every device; asks first |

`--method` is required and is checked before any request (exit 2). `email` needs mail to be configured on the server,
and the server refuses it with a 400 if it is not. A `link` is handed to the caller exactly once: it is written to
standard output, and a note on standard error says to give it to the person. The token the server mints for the link is
never printed, plain or under `--json`. `none` verifies the person at once and only an API key may ask for it. An
installation admin's key may not make a link to a person who already exists, since that key reaches every account; the
server answers 403 and the command prints its message, so use `email`. A reset needs a person who is verified and not
disabled, and the server answers 409 otherwise.

A sign-in link needs the account's own key: an installation admin's key and a device token are refused with 403.
`--next` is the path opened after sign-in, such as `/files/report`; the server checks it and refuses anything that is
not a path on the site. The link is short-lived and single-use.

`user sessions end` also needs the account's own key, and ends the web sessions the person holds (decision 211). A
sign-in link may name the session it starts (`session_ref` in the API) and say when it must end (`session_expires_at`);
the redeemed session carries both. With `--ref REF` the command ends only the sessions of that ref; with no ref, or an
empty one, it ends all the person's own web sessions, a password sign-in included. `--ref` is checked before any request
(exit 2): 1 to 128 letters, digits, `-` or `_`. An impersonation of the person is the admin's, not the person's, and
stays. No token is touched, so the person's device and application tokens keep working. The command also deletes every
app password of the person, whether it ends all the sessions or only one ref: an app password records no session, and
one made from a stolen browser session must not outlive the end of that session. It still never asks: it deletes no
files, and an embedding application's logout must be able to run it without a terminal. The answer counts both:
`ended N session(s), deleted M app password(s)`, or `{ended, app_passwords_deleted}` under `--json`. A second call with
nothing left answers `ended 0 session(s), deleted 0 app password(s)`.

`user revoke-tokens` asks first, as the other destructive commands do. At a terminal the person types the user's id;
without a terminal it refuses (exit 2) unless `--yes` is given. The answer is the server's cut-off: every token and
editing session of that person issued before it no longer works. The account's other people and its keys are not
affected.

Plain output uses `verification=METHOD`, then `sent=true` or `false` for mail, or `link=URL` and `link_expires_at=TIME`
for a link. A sign-in link prints `link=URL` and `expires_at=TIME`; a revoke prints `tokens_not_before=TIME`; ending
sessions prints `ended N session(s), deleted M app password(s)`. Under
`--json` a verification is `{method, url, expires_at, sent}`, with empty fields left out, a sign-in link is
`{url, expires_at}`, a revoke is `{tokens_not_before}`, and ending sessions is `{ended, app_passwords_deleted}`. The server's own refusals keep their messages: a missing
person is exit 4, and a refused method or a conflict is exit 3.

```
selfcloud user verify --account acc_… usr_… --method email
LINK=$(selfcloud user reset-password --account acc_… usr_… --method link | sed -n 's/^link=//p')
selfcloud user sign-in-link --account acc_… usr_… --next /files/report
selfcloud user sessions end --account acc_… usr_… --ref app-one
selfcloud user revoke-tokens --account acc_… usr_… --yes
```

## Storage

These commands read and change an account's default storage limit and show its usage and largest files. They need
`--account acc_…` (or `SELFCLOUD_ACCOUNT`), which is checked before any request. An account key may use all of them. An
installation admin key may use `storage policy show`, `storage policy set` and `storage usage`, with no folder or file
names, but `storage largest` refuses it (403). A device token cannot manage an account. (An owner's browser session may
read usage and list the largest files.)

| Command | What it does |
|---|---|
| `storage policy show [--account ACC]` | prints the account's default limit for each user |
| `storage policy set [--account ACC] --user-quota SIZE` | sets that default; `0` is no limit |
| `storage usage [--account ACC] [--users-limit N] [--all]` | prints the account's usage, its folders and its users' totals |
| `storage largest [--account ACC] [--folder FOLDER] [--all]` | prints the largest files the credential may see |

```sh
selfcloud storage policy show --account acc_…
selfcloud storage policy set --account acc_… --user-quota 10GiB
selfcloud storage usage --account acc_… --all
selfcloud storage usage --account acc_… --users-limit 100 --json
selfcloud storage largest --account acc_… --folder fld_…
```

`storage policy show` prints `user_quota_bytes=N`. `storage policy set` takes a number of bytes or a size such as
`10GiB`; `0` means no limit, and a negative or unknown size is refused before any request (exit 2). The value applies to
users who do not have their own limit. `--json` prints the API's `{"user_quota_bytes":N}` document.

`storage usage` prints five `key=value` lines for the account (`used_bytes`, `reserved_bytes`, `quota_bytes`,
`available_bytes`, `user_quota_bytes`; a missing limit is empty), then a table of folders with `FOLDER`, `NAME`, `KIND`,
`USED`, `FILES` and `RESERVED`. When users are returned it prints a second table with `PERSON`, `EMAIL`, `NAME`, `STATUS`,
`USED`, `RESERVED`, `QUOTA` and `EFFECTIVE QUOTA`; there is no blank line between a table and the one before it.
`--users-limit N` sizes a page of users from 1 to 200 (the server's default is 50), and `--all` follows
`users_next_cursor`. Without `--all`, a page with more users prints on standard error
`selfcloud: more users exist; --all prints every page`. `--json` prints `account`, `folders` and `users`, with the API's
field names and every user page read with `--all`; it does not print a cursor.

`storage largest` prints a table with `NODE`, `NAME`, `SIZE`, `VERSIONS`, `FOLDER` and `PARENT`. `--folder FOLDER` limits
the list to one folder, named by its `fld_…` id, which is checked before any request; without it, the account's list is
read. The server answers 20 files to a page by default, and a page with more prints the usual `--all` note. `--all`
follows `next_cursor`. `--json` prints one view per file with every field the API sends, including `folder_id`,
`folder_name`, `mime_type`, `in_trash` and `modified_at`; a field the API does not send is not printed.

A bad account or folder id, a size the server cannot use, a users limit outside 1 to 200, or an extra argument exits 2
before a request. A refusal from the server keeps its code: for example a 403 exits 3 and a 404 exits 4.

## Label fields and the sharing policy

An account's label fields are the fields the web interface offers on a file; the sharing policy is the account's
switches for public links, comments, who viewed and external sharing. Defining a field and changing the policy are the
account owner's or its account key's work: a signed-in device cannot do either, and an installation admin key does not
reach an account's labels. The values on files have their own commands, in Labels on files below.

| Command | What it does |
|---|---|
| `label field add [--account ACC] --type TYPE [--restricted] [--choice NAME]... NAME` | defines a field (`TYPE`: `text`, `number`, `date`, `user` or `choice`); prints `id`, `name`, `type`, `restricted` and each `choice` |
| `label field update [--account ACC] FIELD [--name NAME] [--type TYPE] [--restricted true\|false] [--add-choice NAME]... [--rename-choice ID=NAME]... [--archive-choice ID]... [--restore-choice ID]...` | changes only what is given |
| `label field rm [--account ACC] FIELD [--yes]` | removes a field and every value it holds on files; asks first |
| `label field ls [--json]` | prints `ID`, `NAME`, `TYPE`, `RESTRICTED`, `CHOICES` and `VALUES`; the values count comes only with an account key; a signed-in device's token does not get it |
| `sharing policy show [--account ACC]` | prints `public_links`, `anyone_links`, `comments`, `who_viewed` and `external_sharing` |
| `sharing policy set [--account ACC] [--public-links true\|false] [--comments true\|false] [--who-viewed true\|false] [--external-sharing true\|false] [--yes]` | changes only the switches given |

A choice is added, renamed, archived or restored by its id: `label field update` lists the field's choices on the server
so that an archive or a restore can send the choice's name, which the update route requires. A field's type cannot change
once a file holds a value of it; the server refuses that, and a name another field of the account has. Archiving a choice
keeps the values that use it, and `label field rm` does not. A choice id in the table is the one to give an update.

`sharing policy set --public-links false` asks first, because every anyone link of the account stops working at once; the
person types the account's id, or gives `--yes`. The other switches ask nothing: `--external-sharing` turns sharing with
other accounts' email addresses on or off (see External sharing above), and turning it off keeps every grant already made.
`anyone_links` counts the account's anyone links, and the server decides whether a switch can change: for example, turning
public links on may be refused. `--json` prints the field or the policy, with only the keys named in the table.

```sh
selfcloud label field add --type choice --choice High --choice Low Priority
selfcloud label field update lbf_… --archive-choice lbc_…
selfcloud label field update lbf_… --restricted true --add-choice Later
selfcloud label field rm lbf_… --yes
selfcloud sharing policy show
selfcloud sharing policy set --comments false --who-viewed true
selfcloud sharing policy set --external-sharing true
```

## Embed sites

An account's embed sites are the host origins that may show the account's pages in a frame: a host application names
its origin, and Selfcloud then lets a frame session of the account be framed by it. The installation's own list
(`embed.origins` in the config) and the account's list are unioned. Reading and replacing the account's list are the
account owner's or its account key's work, or an installation admin's (its admin key or a signed-in admin's session);
a signed-in device's token cannot do either.

| Command | What it does |
|---|---|
| `embed show [--account ACC]` | prints one origin per line, or `no sites may embed this account` when the list is empty |
| `embed set [--account ACC] ORIGIN...` | replaces the list with the origins given |
| `embed set [--account ACC] --clear [--yes]` | empties the list; asks first |

`embed set` sends the origins in the order given, duplicates included; the server checks each one, normalises it
(lower-cased host, no default port), drops duplicates and sorts the list, and the command prints the result as
`embed show` does. At most ten origins. An origin that is empty, longer than 2048 bytes, or holds whitespace or a
control character is refused before any request (exit 2); the rest of the check is the server's — a scheme and host
with an optional port, at most 255 bytes, `https` for any host or `http` on `localhost` and `127.0.0.1` — and its
refusal comes back with its exit code (`invalid_request`, exit 2). `--json` prints the server's document as it came.

`embed set --clear` asks first, because every frame of the account stops working at once; the person types the
account's id, or gives `--yes`. Without a terminal and without `--yes` it refuses (exit 2) before any request.
No origins may be given with `--clear`, and neither origins nor `--clear` is a usage error.

```sh
selfcloud embed show
selfcloud embed set https://app.example.com http://localhost:5173
selfcloud embed set --clear --yes
```

## Stars and recent

Stars and the recent list belong to a person, so these commands take a signed-in device's token and an account key is
refused. A node is named by its id.

| Command | What it does |
|---|---|
| `star NODE...` | stars each node |
| `unstar NODE...` | removes the star from each node |
| `starred [--all] [--type TYPE] [--modified-after TIME] [--modified-before TIME]` | the person's starred nodes, newest star first |
| `recent [--all] [--type TYPE] [--modified-after TIME] [--modified-before TIME]` | the nodes the person viewed or edited last, newest first |

`star` and `unstar` make one request per node and print a row for each, as `rm` does for several targets. `--json` prints
the rows as JSON. A star that the server would make more than 5000 stops with the server's message; the other nodes are
still tried. `starred` prints `ID`, `KIND`, `SIZE`, `STARRED` and `NAME`, where `STARRED` is the star's time; `recent`
prints `ID`, `KIND`, `SIZE`, `LAST` and `NAME`, where `LAST` is the later of the last view and the last edit. Each list
prints one page unless `--all` is given, and says on standard error that more items exist. `--json` prints the items as
the API wrote them. `--type` keeps one kind: `folder`, `shortcut`, or a file group such as `wordprocessing`,
`spreadsheet`, `presentation`, `drawing`, `pdf`, `image`, `video`, `audio` or `archive`; the two time flags keep items
modified at or after and before an RFC 3339 time, such as `2026-11-01T00:00:00Z`; a time that is not RFC 3339, or is
before 1970, is refused before any request.

Exit codes follow the errors: 2 for a usage error, 3 when the server refuses (a star beyond the limit, or an account key),
4 for an unknown node, and 7 when `star` or `unstar` changed some nodes and not others.

```
selfcloud star nod_… nod_…
selfcloud starred --type image --modified-after 2026-11-01T00:00:00Z
selfcloud recent --all --json
selfcloud unstar nod_…
```

The server lets only a browser session clear the recent list or read notifications, so neither is a command here.

## Changes

`changes` reports what changed in a space, or the whole account, since a cursor (decision 235). It takes an account key,
or a signed-in person's token for a space they reach; an installation admin and a link visitor are refused.

| Command | What it does |
|---|---|
| `changes [--space FOLDER] [--cursor TOKEN] [--limit N] [--follow]` | the changes since a cursor, oldest first; `--follow` keeps reading until interrupted |

Without `--cursor` the command first asks the server for a starting cursor at the feed's head, then reads one page after
it. `--space FOLDER` (a `fld_` id) reads that space's feed and needs reach on the folder's root; without it the command
reads the account's whole feed, which only a bare account key may read (a person's token or a delegated token is refused
without a space). `--limit` is the most changes one page carries, 1 to 1000, default 200.

Each change prints `ID`, `STATE` and `NAME`: `STATE` is `removed` when the node is gone, trashed, below a trashed folder,
or has left the space (then there is no name), `relist` when a restore brought a folder back whose children's own rows did
not change, and `changed` otherwise. The page ends with a `cursor TOKEN` line; pass it back as `--cursor` to read on.
A complete page's cursor moves to the journal's head, so a client that keeps polling a quiet space follows the head and
is reset only if it stops polling for longer than the retention; with rows remaining the cursor names the last row read.
`--json` prints the API's own document (`changes`, `cursor`, `has_more`) instead.

`--follow` keeps reading, long-polling with a 25-second wait for each next change, and prints every page as it lands,
until interrupted (Ctrl-C). An empty page that comes back well before the wait backs off by the server's `Retry-After`
(or 5 seconds) before polling again, so a server that answers at once is not polled in a tight loop. A cursor the server
can no longer serve (one that fell below the prune mark, one above the journal's head, or one it cannot open) is refused
with `gone`: the command prints the server's message plainly, in plain and `--json` output alike, and exits 1, so the
client starts again with a fresh cursor.

Exit codes follow the errors: 2 for a usage error (a bad limit, a malformed space, a stray argument), 3 when the server
refuses, 4 for an unknown space, and 1 for a `gone` cursor.

```
selfcloud changes --space fld_…
selfcloud changes --space fld_… --cursor c1_… --limit 50
selfcloud changes --follow
selfcloud changes --json
```

## Comments and activity

A node is named by its id. Comments and the activity trail belong to the account's people: `comment ls` and `activity`
take a signed-in device's token or an account key, and `comment add` writes as a person, so it refuses an account key.
An installation admin is refused on all three.

| Command | What it does |
|---|---|
| `comment ls NODE [--all] [--replies CMT]` | the node's top-level comments, newest first; with `--replies`, one top-level comment's replies, oldest first |
| `comment add NODE (--text TEXT \| --text-file FILE) [--reply-to CMT]` | comment on a node, or reply to a top-level comment; `FILE` may be `-` for standard input |
| `activity NODE [--all] [--kind KIND]` | the node's audit trail, newest first; `KIND` is `content`, `comment`, `access` or `label` |

`comment ls` prints `ID`, `AUTHOR`, `CREATED`, `REPLIES`, `RESOLVED` and `TEXT`. `TEXT` is the first line, cut at 80
characters with `…` when the comment is longer or has more lines; a deleted comment shows `(deleted)`, a removed author
`(gone)`, and `REPLIES` ends in `+` while more replies exist. Replies are listed with `--replies`, not as extra rows.
`comment add` prints `id`, `parent_id`, `created_at`, `author_name` and `body`. The text is taken as given and is refused
before any request when it is empty or only white space; the server then refuses one over 2000 characters or 50 lines,
and `--reply-to` must name a top-level comment. `activity` prints `TIME`, `ACTOR`, `ACTION` and `DETAILS`; `DETAILS` is
`key=value` pairs for the fields the API documents for that action, such as `role`, `subject_name` or `field_name`.

Each list prints one page unless `--all` is given, and says on standard error that more items exist. `--json` prints the
entries as JSON with the documented fields only, so a field a newer server adds is not passed through by an older
client.

Exit codes follow the errors: 2 for a usage error or a bad id, 3 when the server refuses (comments turned off, an
account key for `comment add`, an admin key, or a rate limit), and 4 for an unknown node or comment.

```
selfcloud comment ls nod_…
selfcloud comment ls nod_… --replies cmt_… --all
selfcloud comment add nod_… --text "Looks good to me"
selfcloud comment add nod_… --reply-to cmt_… --text-file notes.txt
selfcloud activity nod_… --kind label --all --json
```

Editing, deleting or resolving a comment, and searching for people to name in one, are the browser's: the server refuses
every token on those routes.

## Search, people and tags

`search` finds nodes by name, or by their text with `--in content`. A query is optional when a filter is given. Filters are
`--kind` (`file`, `dir` or `shortcut`), `--type` (a file group, `folder` or `shortcut`), `--ext` (repeatable, or joined with
commas), `--modified-after` and `--modified-before` (RFC 3339 times), `--created-after` and `--created-before` (RFC 3339
times, the item's created time), `--size-min` and `--size-max` (sizes with units such as `64MiB`), `--label FIELD:VALUE`
(up to four), `--scope NODE` (one directory and what is below it), `--starred` (the signed-in person's starred items) and
`--shared` (the items shared with the signed-in person, by the Shared with me page's rules). `--newest` reads the results
newest first by created time; it takes no query, and needs a filter beside it. `--starred` and `--shared` need a signed-in
person: an account key is refused. `--limit` is 1 to 50 and `--all` follows the cursor.

| Command | What it does |
|---|---|
| `search [QUERY] [flags]` | finds nodes by name or content |
| `people find [QUERY] [--kind user\|group\|all]` | finds the account's people and groups |
| `tag ls NODE...` | reads an audio file's title, artist, album and duration |

`search` prints `ID`, `KIND`, `SIZE`, `MODIFIED`, `PLACE` and `NAME`, and adds `MATCH` for a content search. A snippet is
shown as one safe line, at most 80 characters. `--json` prints the items as the API wrote them. Without `--all`, a note on
standard error says that more items exist.

`people find` needs an account key; a signed-in device's token is refused and the command says so. Its table is `ID`, `KIND`,
`NAME` and `EMAIL`; `--json` prints `items` and `more`. More than 20 matches are not shown, and a note says to narrow the
query.

`tag ls` answers the tags of one audio file, or of up to 100 in one batch. A read the server has not made yet is `pending`;
the command asks again, honouring `Retry-After` up to five seconds, and stops asking after six tries. A node that is not an
audio file is named on standard error and left out; the exit is 4 when none answered, and 7 when only some did. The table is
`NODE`, `STATE`, `TITLE`, `ARTIST`, `ALBUM` and `DURATION`, with the duration as `m:ss`. `--json` is an object keyed by node
id.

Exit codes follow the errors: 2 for a usage error, 3 when the server refuses a credential, 4 when a node has no tags, and 7
when only some nodes did.

```
selfcloud search invoice --type pdf --modified-after 2026-11-01T00:00:00Z
selfcloud search "quarterly report" --in content --all
selfcloud search --label lbf_…:open --scope nod_…
selfcloud search --newest --type image
selfcloud search --starred --created-after 2026-11-01T00:00:00Z
selfcloud search --shared
selfcloud people find ada --kind user
selfcloud tag ls nod_… nod_…

## Labels on files

A label field's value on a file is read, set and cleared by the `label` commands; the fields themselves are defined by
`label field` above. A file is named by its `nod_…` id and a field by its `lbf_…` id, both checked before any request.
These routes need a credential that manages the file: an account key or a signed-in person's token.

| Command | What it does |
|---|---|
| `label show NODE [--json]` | prints `FIELD`, `NAME`, `TYPE` and `VALUE` for every field the caller may see; `--json` prints only `field_id`, `name`, `type`, `restricted` and `value` |
| `label set NODE FIELD VALUE` | sets one value in the shape the field's type takes; prints `field` and `value` |
| `label clear NODE FIELD [--yes]` | removes the value; asks first, by the field's id, or takes `--yes` |

`label set` reads the file's labels first to learn the field's type, so the value is sent in the shape the API expects:
a text value is at most 500 characters and cannot be empty, a number is finite, a date is `YYYY-MM-DD`, a user is a
`usr_…` id, and a choice is sent as it was typed. A value the command cannot send exits 2; a field the file does not
show the caller exits 4 before the change. A restricted field's refusal exits 3 and says that only a manager of the item
may set it. `label clear` succeeds when the field had no value, and prints `cleared` and the field's id. `label show`
writes a number without a trailing zero, a person or choice as `Name (id)`, and an archived choice with `[archived]`;
the value is empty when the field is unset.

```sh
selfcloud label show nod_…
selfcloud label set nod_… lbf_… high
selfcloud label set nod_… lbf_… 2026-11-03
selfcloud label clear nod_… lbf_… --yes
selfcloud label field ls --json
```

## Documents and templates

A document is made in a directory, named by its `nod_` id, either from a type or from a template. A template is a
built-in one, named `builtin:NAME`, or a file in the account's templates folder. The templates folder belongs to the
account, and only a manager of the account may read or change which folder it is.

| Command | What it does |
|---|---|
| `doc new DIR (--type TYPE \| --template TEMPLATE) [--name NAME]` | a new document in a directory, from a type or a template |
| `template ls --kind KIND [--limit N] [--all]` | the built-in and account templates of a kind |
| `template folder show [--account ACC]` | the folder whose files the account may use as templates |
| `template folder set DIR [--account ACC]` | make that folder the templates folder |
| `template folder set --clear [--account ACC]` | keep no templates folder |

`doc new` sends one of `--type` and `--template`, never both and never neither. A type is `docx`, `xlsx`, `pptx`, `odt`,
`ods`, `odp`, `odg` or `txt`; a template is `builtin:NAME` or a template file's `nod_` id. `--name` is checked with the
API's name rules before the request. The command prints the new document as `stat` does, and `--json` prints the API's
document. Office editing may be off on a server: then every office type and every template is refused, while `--type txt`
still works. A 404 on an office type, in plain output only, adds the hint that office may be off and that `txt` needs no
office.

`template ls` needs `--kind` (`document`, `spreadsheet` or `presentation`). `--limit` is a page size from 1 to 100 and is
sent only when given. Without `--all` it prints one page and, when the server has more, says so on standard error;
`--all` follows the cursor to the end. The plain table is `ID`, `KIND`, `SOURCE`, `CATEGORY` and `NAME`, where `SOURCE` is
`builtin` or `account`; `--json` prints the known template fields only, so a field the server adds is not shown.

`template folder` names the account with `--account acc_...`, or with the `SELFCLOUD_ACCOUNT` variable, and needs an
account key; a device token is answered as if the account were not there, and, in plain output only, a hint says that
managing an account needs an account key. `show` prints `node_id=...`, or an empty value when there is none; `set` takes
one directory's `nod_` id, and `--clear` sends a null folder. `--json` prints `{"node_id": ...}` and nothing else the
server sends.

Exit codes follow the errors: 2 for a usage error, 3 when the server refuses, and 4 for an unknown node or account, for
office being off, or for a templates folder that the server cannot see.

```
selfcloud doc new nod_… --type txt --name notes.txt
selfcloud doc new nod_… --template builtin:letter --name Letter
selfcloud template ls --kind document --all
selfcloud template folder show
selfcloud template folder set nod_…
selfcloud template folder set --clear
```

The thumbnail of a built-in template is only a picture in the web interface; `template ls` lists the templates, and the
picture is not a command.

## Versions

A file keeps the contents it has lost as versions. The API lists the current content as `current` and the older ones,
newest replaced first. A version is named by its id, `ver_` and 26 characters; `version ls` prints it. `current` is not a
version: the current content is read with `get`. These commands use the credential of the profile, `--token-file` or
`SELFCLOUD_TOKEN`; both a device token and an account key reach them.

| Command | What it does |
|---|---|
| `version ls NODE [--json]` | a file's versions, the current content first |
| `version get NODE VER [DEST] [transfer flags]` | downloads one version, with `get`'s resumable transfer |
| `version label NODE VER [--label TEXT] [--keep\|--no-keep]` | sets or removes a version's label, and whether the file keeps it for good |
| `version restore NODE VER` | makes a version the file's current content; the content it replaces becomes a version |
| `version rm NODE VER [--yes]` | removes one version from the server (asks first) |

`version ls` prints `ID`, `SIZE`, `CREATED`, `REPLACED`, `LABEL` and `KEEP`. `REPLACED` is empty for the current content,
`LABEL` is empty when the version has none, and `KEEP` is `yes` when the server keeps the version past the file's
version limit. `--json` prints the API's items as it wrote them.

`version get` takes `get`'s transfer flags (`--piece-size`, `--stall-timeout` and the rest) and `--overwrite`, and
follows `get`'s rules for the destination, the `.part` file and its record, the resume with `If-Range`, and the SHA-256
check. With no `DEST` the name is the file's current name, written in the working directory or the directory named. A
version that the list does not hold is exit 4, and nothing is downloaded.

`version label` sends only what was given. `--label ""` removes the label; a label is at most 100 characters, counted as
characters rather than bytes. No `--label`, `--keep` or `--no-keep` is a usage error, and so are `--keep` and `--no-keep`
together. The command prints the version as key=value lines, or the API's document under `--json`.

`version restore` does not ask, since the content it replaces is kept as a version. The command reads the file's current
ETag and sends it with the request, so a file that changed since it was read is refused with the server's message (exit
3) instead of losing a change. A locked file and a full quota are refused the same way.

`version rm` asks first, by the version's id. Without a terminal it refuses (exit 2) unless `--yes` is given, and sends
nothing. It prints `deleted=VER`, or `{"deleted": "VER"}` under `--json`.

Exit codes follow the errors: 2 for a usage or confirmation refusal, 3 when the server refuses (too many kept versions,
a changed or locked file, no permission to download), and 4 for a file or version that is not there.

```
selfcloud version ls nod_…
selfcloud version get nod_… ver_… --overwrite
selfcloud version label nod_… ver_… --label before-edit --keep
selfcloud version label nod_… ver_… --label ""
selfcloud version restore nod_… ver_…
selfcloud version rm nod_… ver_… --yes
```

## Thumbnails and exports

These commands read the existing derived-file routes; they need a node id and follow the server while it works.

| Command | What it does |
|---|---|
| `thumbnail NODE DEST [--size N] [--wait-timeout DURATION] [--force]` | writes the node's thumbnail |
| `export NODE --format FORMAT [DEST] [--wait-timeout DURATION] [--force] [--piece-size S] [--stall-timeout D]` | converts a file and downloads the result |

A thumbnail is a JPEG. `--size` asks for a preview whose longest side is that many pixels; without it the server's
smallest size is used. The server may answer at once, after a wait, or with a signed link. A signed link is refused:
the command line does not follow the web interface's expiring addresses (exit 1). While the server is still making the
thumbnail, the command waits as the server's `Retry-After` asks, at most 30 seconds at a time, for `--wait-timeout`
(one minute by default). At that limit it exits 1 with `the thumbnail is not ready yet`; the server goes on making it.
A signed link made by the web interface or an embed stops working when its maker signs out, loses access or has its
credential revoked; a lasting embed should use a share link.
If `DEST` is a directory the image is written as `thumbnail.jpg` there. An existing file is kept unless `--force` is
given. `-` writes the JPEG itself to standard output, with `saved` and `size` on standard error. A thumbnail body
larger than 16 MiB is refused (exit 1, `the server's thumbnail is larger than 16 MiB; it was not saved`); a file is
not kept, and `-` writes at most the 16 MiB limit.

`export` converts a word-processing, spreadsheet, presentation, drawing or PDF file to one of `docx`, `odp`, `ods`,
`odt`, `pdf`, `pptx` or `xlsx`. The format is checked before any request. The server is asked once; the command then
follows the conversion with a one-byte ranged request, waiting as the server's `Retry-After` asks, at most 30 seconds
at a time, for `--wait-timeout` (ten minutes by default). That timeout covers only the wait: the download runs with
no deadline and its own stall limit. It takes `get`'s `--piece-size` and `--stall-timeout`, so a proxy that caps a
request can be worked with. A conversion the server cannot make (415 with `failed`) exits
1 with the server's message; a format the node cannot be converted to (415 with `not_convertible`) is a usage error
(exit 2). A file changed or removed while the conversion runs exits 1 with an explanation and nothing is written.

The download uses the same safe writes, part file, resume and version checks as `get`. `DEST` may be a file or a
directory; without it, the server's `Content-Disposition` name is used, or `NODE.FORMAT` when the server sends none.
An existing file is kept unless `--force` is given. The result is printed as `saved` and `size`; `--json` prints
`{"saved":"…","size":N}`.

```
selfcloud thumbnail nod_… preview.jpg --size 512
selfcloud thumbnail nod_… ~/Pictures/ --wait-timeout 5m
selfcloud thumbnail nod_… - > preview.jpg
selfcloud export nod_… --format pdf report.pdf --piece-size 8MiB
selfcloud export nod_… --format docx ~/Documents/ --json
```

Exit codes follow the errors: 2 for a usage error, 3 when the server refuses, 4 for an unknown node, and 1 when a
wait ends, a thumbnail is over 16 MiB, or a conversion fails. A proxy that ignores the range request is an error, not a reason to download the
whole file twice.

## Docker

The image holds the same binary. A remote command in a container needs the profiles file mounted; the directory must be
private on the host.

```sh
mkdir -m 700 profiles
printf '%s\n' "$KEY" | docker run --rm -i --user "$(id -u):$(id -g)" -e SELFCLOUD_PROFILES_DIR=/profiles -v "$PWD/profiles:/profiles" <image> selfcloud profile add home --url https://selfcloud.example
docker run --rm --user "$(id -u):$(id -g)" -e SELFCLOUD_PROFILES_DIR=/profiles -v "$PWD/profiles:/profiles" <image> selfcloud info --profile home
```

The container runs as the host user, so the mounted directory and its file keep the private modes the CLI requires. This
example was written but not run against an image.

A local command runs in the running server's container, against its data folder, with no key:

```sh
docker exec <container> selfcloud admin reset-password -user EMAIL -method link -link-file /tmp/link
```

## Build and platforms

The client is part of the same binary as the server, uses only the Go standard library, and builds wherever the server
does. It is tested on Linux.
