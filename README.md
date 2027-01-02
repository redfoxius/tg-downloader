# tg-downloader (`tgarchive`)

A local tool for building an offline archive of Telegram channels (workshops, courses): posts, videos/files/photos and the comment thread under every post. The result is a static HTML site that opens from `file://` with no internet and no external CDNs.

It works as a **user client** (not a bot) over MTProto ([`gotd/td`](https://github.com/gotd/td)). It is meant for personal use of content you have legal access to.

## How it works

```
browser ──> tgarchive serve (127.0.0.1) ──> Telegram
                 │
                 ├─ data/archive.db            SQLite: posts, comments, authors, media queue
                 └─ data/<channel>/media/…     downloaded files
                    data/<channel>/site/…      generated offline site
```

1. **Log in** in the web UI (QR code or phone + code).
2. **Read** a channel right in the app: its feed, each post with its comment thread, videos and photos. Pages show what is cached at once and refresh from Telegram when it is reachable; offline they show the cache.
3. Or open **Archive settings**, set what to archive (date range, comments, file types) and press **Archive**.
4. One job does everything: posts → comments → media files → offline site (the last step can be switched off). Run it again any time: it is incremental, finished files are skipped and interrupted ones continue.
5. **Open site** on the settings page opens the result (it is also a plain folder you can open from disk).

## Requirements

- Go 1.25+ (no CGO: SQLite is pure Go, `modernc.org/sqlite`).
- Your own `api_id` and `api_hash`.

### Getting `api_id` / `api_hash`

MTProto itself requires them (QR login only replaces the phone number and code, not these).

1. Open <https://my.telegram.org> and sign in with your phone number.
2. **API development tools** → create an application (name and description are arbitrary).
3. Copy `App api_id` and `App api_hash`.

Do not use someone else's public `api_id`: FLOOD_WAIT limits are shared with everyone on it, and the risk of restrictions on your account is higher.

## Running

```sh
go build -o tgarchive ./cmd/tgarchive
./tgarchive serve                 # QR login, http://127.0.0.1:8181/
./tgarchive serve --login phone   # login with phone number and code
```

Open `http://127.0.0.1:8181/`. If `api_id`/`api_hash` are not set anywhere yet, the first screen asks for them and saves them to the config.

| Flag | Default | Description |
|------|---------|-------------|
| `--login qr\|phone` | `qr` | Login method. |
| `--config <path>` | see below | Config file. |
| `--addr host:port` | `127.0.0.1:8181` | Web UI address. |

Ctrl+C stops the server; a download in progress is left resumable.

### Login

- **QR**: in Telegram on your phone go to *Settings → Devices → Link Desktop Device* and scan the code on the page. If the account has 2FA, a password field appears.
- **Phone**: enter the number, then the code from Telegram (and the 2FA password if needed).
- **The session is stored** in `session.json` next to the config and reused: if it is still valid, login is skipped. If it has expired, the login screen is shown.
- **Log out** (main page) ends the session on Telegram's side, deletes `session.json` and returns to the login screen so another account can sign in. The archive (`archive.db`, media) is not touched; for a different account it is better to use a different `data_dir`.

## Configuration

A YAML file; the default path is `os.UserConfigDir()/tgarchive/config.yaml` (Linux: `~/.config/tgarchive/`, macOS: `~/Library/Application Support/tgarchive/`). Environment variables override the file.

```yaml
api_id: 123456            # or env TG_API_ID
api_hash: "0123abcd…"     # or env TG_API_HASH
session_path: ""          # defaults to session.json next to the config
data_dir: data            # archive and media (relative to the working directory)
addr: 127.0.0.1:8181
rate_limit: 5             # Telegram API requests per second
allowed_hosts: []         # extra host names to answer to, see "Remote access"
```

## Remote access over Tailscale

Keep `addr` on loopback and let `tailscale serve` proxy to it (HTTPS, tailnet only). Add the machine's name to the config and restart:

```yaml
allowed_hosts: [my-box.my-tailnet.ts.net]   # names only, no port
```

```sh
tailscale serve --bg --https=8181 http://127.0.0.1:8181
```

The UI has no password of its own: anyone who can reach that port in your tailnet controls the logged-in Telegram session. Never use `tailscale funnel` for it.

## Reading and the cache

- The feed loads 20 posts at a time; **Older posts** goes further back. Album parts are shown together.
- A file is fetched from Telegram the first time it is opened, in 1 MB pieces and only the pieces that are needed, so a video starts and can be rewound or skipped ahead before it is fully downloaded. Pieces are kept in `data/<channel>/cache/`; once a file is complete it is reused by the Archive job and the offline site, and opens without Telegram.
- Protected posts and comments are shown too, the way Telegram asks clients to: their text is kept only encrypted (AES-256-GCM, key `cache.key` next to the session) so it can be read offline in the app, and their videos, photos and files are streamed from Telegram and never written to disk (recent pieces stay in memory, up to 128 MB). They never reach the archive or the offline site. Logging out deletes the key and the encrypted copies.

### Managing the cache

Every channel keeps its own cache in `data/<channel>/cache/`. **Cache** on the channel page shows what it holds (opened files, files still loading, encrypted text of protected posts) and lets you:

- set a **limit in MB** for that channel (0 = none); over the limit the files used longest ago are removed first, files used in the last two minutes are kept, and archived files in `media/` are never touched;
- **clear cached files** or **clear protected text**; both load again from Telegram on the next online view.

**Cache** on the main page lists all channels with their sizes.

## Channel settings

Set on the channel's **Archive settings** page, saved automatically when you press **Archive**.

| Setting | Effect |
|---------|--------|
| Last N days / Since date | Depth: only newer posts are synced (the later of the two limits wins). 0 / empty = everything. |
| Save comments | Whether to fetch comment threads. |
| Download videos / documents / photos | Which file types to download. |
| Document extensions | Allowed document extensions (`pdf,zip`), empty = any. Videos and photos are not filtered by extension. |
| Max file size, MB | Size limit, 0 = unlimited. |
| Parallel downloads | Number of simultaneous downloads (1–16). |
| Build the site when archiving finishes | Generate the offline site as the last step of the job. |
| Show comments / videos / documents / photos (site) | What the generated site shows, independent of what was downloaded. The site covers the same date range as the sync. |

Filters are applied during sync and again right before downloading. Widening the depth triggers a rescan back to the new cutoff; narrowing it does not.

## What lives where

```
data/archive.db                           SQLite (WAL), one database for all channels
data/<username|channel-<id>>/media/       post-<id>-<mediaId>-<name>, comment-…
data/<…>/cache/                           files opened in the reader (complete files and partial .part/.chunks)
data/<…>/site/index.html                  offline site (+ posts/<id>.html, style.css)
```

The site references `../../media/…`, so keep the channel folder together: you can copy it as a whole (USB drive, another computer) and open `site/index.html` with a double click.

## Reliability and limits

- **FLOOD_WAIT** is handled by the `floodwait` middleware from `gotd/contrib`, plus a rate limit on API calls. File chunk downloads (`upload.getFile`) are excluded from the rate limit, otherwise they would be capped at ~5 MB/s across all files.
- **Resuming:** files are written to `<name>.part`; once complete, they are `fsync`ed and renamed. An interrupted or aborted job leaves only a `.part` that continues from a 1 MB boundary next time. Already downloaded files are skipped (by presence and size). Files that failed are retried on the next run.
- A stale `file_reference` is refreshed before each file and, if needed, in the middle of a long download.
- One job runs at a time; it can be stopped with **Cancel**.

## Content protection (noforwards)

Telegram lets an owner turn off saving on three levels: the channel, its linked discussion group, and a single message. Protected content is never written to the archive:

- A protected post (because of the channel or the post itself) is kept only as an anchor for its comments: id, date and comment count, without text or files. On the site it shows as *Post #N (protected)* with its comments, and only if it has comments.
- Reading protected content in the app is separate from archiving: see *Reading and the cache*.
- Comments are saved when the discussion group allows saving; protected comments are skipped. The job log shows the counts.

Archives made before this change are not touched; delete `data/<channel>/` and the channel's rows yourself if they hold protected content.

## Security

- The web UI listens on **loopback only** and rejects requests with a different `Host`/`Origin` (protection against DNS rebinding and CSRF), apart from names listed in `allowed_hosts`. Do not expose it to the network directly; see [Remote access](#remote-access-over-tailscale).
- `session.json` gives full access to the account and `config.yaml` contains `api_hash`. Both are created with `0600` permissions; do not commit them (`.gitignore` covers them along with `data/`).
- Post and comment text is HTML-escaped; links are limited to `http(s)`, `mailto` and `tg`.

## Known limitations

- Edits and deletions of posts/comments after a sync are not tracked (only new comments are added; a changed comment count triggers fetching the new ones).
- Polls, stickers and other posts without text or files are skipped.
- Comments written on behalf of a channel are stored without an author.
- Telegram CDN redirects for files are not supported (rare; the file is marked as failed).
- The export shows only downloaded files; a file still in the queue does not appear on the site.
- Dates on the site use the time zone of the machine that ran the export.

## Development

```sh
go vet ./... && go test ./...
```

```
cmd/tgarchive/        entry point (serve), dependency wiring
internal/config/      YAML + env
internal/telegram/    gotd client: login, dialogs, posts, comments, files
internal/storage/     SQLite: migrations (embedded), repository, channel settings
internal/syncer/      posts and comments: incremental sync, depth, filters, content protection
internal/downloader/  worker pool, .part files, resume, progress
internal/reader/      in-app client: read-through refresh, chunked media cache with HTTP ranges, in-memory stream for protected files
internal/seal/        AES-GCM key and sealing for the protected-content cache
internal/export/      HTML site, entities → HTML, comment tree
internal/web/         local UI and job runner
```

Tests cover storage, syncer, downloader (with a fake Telegram), export and the web handlers. Real Telegram interaction (login, `getHistory`/`getReplies`, `upload.getFile`) can only be verified with a live run.

## License

[MIT](LICENSE): free to use, modify and redistribute. This tool is for archiving content you have legal access to; you are responsible for how you use it.
