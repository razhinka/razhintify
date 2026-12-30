# razhintify

A personal self-hosted music service written in Go.

It stores catalog metadata in SQLite and audio/cover files in Google Drive (with a local LRU cache) or on local disk. Built as a personal alternative to rising music streaming subscription prices.

## Components

- **Subsonic / OpenSubsonic API (`:4040`)** — compatibility layer for clients like Feishin, Symfonium, etc.
- **Native REST API v1 + minimal Web Player (`:4042`)** — JSON API with HTTP `Range` streaming, optional MP3 transcoding, separate artist roles (`albums`, `appears_on`, `favorite_tracks`), playback events, and a barebones HTML player.
- **Web Library Studio (`:4041`)** — web admin UI for editing metadata, multi-artist tags, covers, playlists, imports, album discovery, and bulk hydration.
- **Telegram bot** — long-polling bot for importing audio files into the library.
- **Google Drive sync / local storage** — background sync of audio, covers, playlist covers, catalog manifest, and mobile play events, or persistent local-only disk storage.

## Running a Release

Download the binary for your platform from the [Releases](https://github.com/razhinka/razhintify/releases) page:

- Windows: `razhintify-windows-amd64.exe`
- Linux: `razhintify-linux-amd64`

Optional runtime dependencies on `PATH`:

- `ffmpeg` / `ffprobe` — duration probing, lossless ALAC → FLAC conversion, and on-demand MP3 transcoding (`?format=mp3&bitrate=192`).
- `yt-dlp` — downloading audio from YouTube / SoundCloud / URLs.

### Quick Start Examples

Default profile (starts `subsonic`, `api`, `gdrive`, `telegram`, `web` with local LRU cache):

```sh
./razhintify-windows-amd64.exe
```

Local-only mode with native REST API and Web Player (no Google Drive, no Subsonic, no cache eviction):

```sh
./razhintify-windows-amd64.exe -api -local_drive
```

Subsonic + Web Library Studio on local disk:

```sh
./razhintify-windows-amd64.exe -subsonic -web -local_drive
```

Hybrid mode (persistent local disk + background Google Drive backup) with native API and Telegram bot:

```sh
./razhintify-windows-amd64.exe -gdrive -local_drive -api -telegram
```

On Linux, make the binary executable first:

```sh
chmod +x razhintify-linux-amd64
./razhintify-linux-amd64 -api -local_drive
```

## Module Flags

If **no** module flags are passed, the **default** profile is used: `subsonic`, `api`, `gdrive`, `telegram`, `web` enabled (`local_drive` disabled).

If **one or more** module flags are passed, **only** the explicitly enabled modules run.

| Flag | Description |
| --- | --- |
| `-subsonic` | Enable Subsonic / OpenSubsonic API server (default `:4040`) |
| `-api` | Enable native REST API v1 and minimal Web Player (default `:4042`) |
| `-web` | Enable Web Library Studio UI and admin API (default `:4041`) |
| `-telegram` | Enable Telegram import bot |
| `-gdrive` | Enable Google Drive cloud storage and background sync |
| `-local_drive` | Use local disk as persistent primary storage (disables LRU cache eviction) |

### Storage Modes

| Flags | Behavior |
| --- | --- |
| `-gdrive` (or default) | Google Drive as primary storage + local LRU cache limited by `-max-cache-mb` |
| `-local_drive` | Local disk only, Google Drive disabled, LRU eviction disabled |
| `-gdrive -local_drive` | Hybrid: files kept permanently on local disk (no LRU eviction) + synced to Google Drive in background |
| Neither set | Local disk fallback, Google Drive disabled, LRU eviction disabled |

## Other Flags

| Flag | Default | Description |
| --- | --- | --- |
| `-db` | `music.db` | Path to SQLite database file |
| `-cache-dir` | `cache` | Base directory for `audio/`, `covers/`, and `tmp/` |
| `-max-cache-mb` | `4096` | Max unpinned local cache size in MiB (`<= 0` disables eviction) |
| `-sync-interval` | `2m` | Interval between Google Drive sync cycles |
| `-subsonic-addr` | `:4040` | Listen address for Subsonic API |
| `-admin-addr` | `:4041` | Listen address for Web Library Studio |
| `-api-addr` | `:4042` | Listen address for native REST API v1 / Web Player |
| `-api-token` | `""` | Optional Bearer/query token for REST API v1 |
| `-credentials` | `credentials.json` | Path to Google OAuth2 credentials JSON |
| `-token` | `gdrive_token.json` | Path to Google OAuth2 token JSON |
| `-gdrive-auth` | `false` | Run interactive Google Drive OAuth2 setup and exit |
| `-gdrive-pull-all` | `false` | Download all Google Drive-backed tracks and covers to local disk and exit |
| `-tg-token` | `""` | Telegram Bot API token |
| `-tg-allowed-user` | `0` | Optional Telegram user ID allowed to use the bot |
| `-watch-downloads` | `""` | Folder to watch for new album downloads (`auto` uses `~/Downloads`) |

## Environment Variables (`.env`)

The daemon loads unset variables from `.env` in the working directory:

- `TELEGRAM_BOT_TOKEN` — Telegram Bot API token
- `TELEGRAM_ALLOWED_USER_ID` — optional allowed Telegram user ID
- `RAZHINTIFY_API_TOKEN` — optional token for REST API v1 (`Authorization: Bearer <token>` or `?token=<token>`)
- `GDRIVE_SYNC` — set to `false` to disable Google Drive in the default profile
- `WATCH_DOWNLOADS_DIR` — folder path (or `auto`) for the downloads watcher

## Google Drive Setup

1. Place your Google OAuth2 desktop app file at `credentials.json` next to the binary (or pass `-credentials`).
2. Run once to authorize and save `gdrive_token.json`:

```sh
./razhintify-windows-amd64.exe -gdrive-auth
```

3. Start the daemon normally (or with `-gdrive`).

## Build from Source

Requires Go 1.27+:

```sh
go build -o daemon ./cmd/daemon
```
