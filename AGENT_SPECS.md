# SPECS FOR FLASH 3.8 WORKER AGENTS (PROJECT: razhintify)

## GLOBAL RULES FOR ALL WORKERS
1. Module name in `go.mod` is `razhintify`. Import domain types strictly as `"razhintify/internal/domain"`.
2. NEVER modify any file inside `internal/domain/` or `CONTRACTS.md`.
3. Write code ONLY inside your assigned `internal/<pkg>` directory.
4. Every worker MUST create unit tests (`_test.go`) in its own package and verify that `go test ./internal/<pkg>/...` passes with zero errors before finishing.
5. Do not use CGO libraries. Use standard library whenever possible.

---

## WORKER 1: `agent-store`
- **Target Directory:** `internal/store`
- **Files to Create:** `sqlite.go`, `migrations.go`, `sqlite_test.go`
- **Interface to Implement:** `domain.StorageRepository`
- **Technical Specification:**
  1. Use pure-Go driver `_ "modernc.org/sqlite"` with `sql.Open("sqlite", dsn)`. Enable WAL mode and foreign keys on init (`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`).
  2. In `migrations.go`, auto-run `CREATE TABLE IF NOT EXISTS` on startup:
     - `tracks` (`id TEXT PRIMARY KEY, title TEXT, artist TEXT, album TEXT, duration_sec INT, is_explicit INT, uncensored_confidence REAL, source_provider TEXT, source_url TEXT, gdrive_file_id TEXT, gdrive_cover_id TEXT, file_size_bytes INT, added_at DATETIME`)
     - `track_embeddings` (`track_id TEXT PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE, embedding BLOB NOT NULL, model_version TEXT NOT NULL`)
     - `play_events` (`event_id TEXT PRIMARY KEY, device_id TEXT, track_id TEXT, event_type TEXT, weight REAL, listened_sec INT, occurred_at INT64`)
     - `taste_clusters` (`cluster_id INT PRIMARY KEY, is_negative INT, centroid BLOB NOT NULL, track_count INT, updated_at DATETIME`)
     - `playlists` (`id TEXT PRIMARY KEY, name TEXT, track_ids_json TEXT, updated_at DATETIME`)
  3. Implement all methods of `domain.StorageRepository`:
     - `ListUnsyncedTracks`: returns tracks where `gdrive_file_id = '' OR gdrive_file_id IS NULL`.
     - `SaveEmbedding` / `GetEmbedding` / `GetAllEmbeddings`: use `emb.ToBytes()` and `domain.EmbeddingFromBytes(blob)`.
     - `InsertPlayEvents`: use `INSERT OR IGNORE INTO play_events` inside a single SQL transaction, counting rows affected via `res.RowsAffected()` to return exact `insertedCount` (idempotent by `event_id`).
     - `GetDislikedTrackIDs`: query distinct `track_id` from `play_events` where `event_type = 'dislike'`.
     - `SaveTasteClusters`: replace all rows inside a transaction.
  4. In `sqlite_test.go`, test all repository methods using an in-memory database (`:memory:`), including embedding round-trip and idempotent `InsertPlayEvents`.

---

## WORKER 2: `agent-resolver`
- **Target Directory:** `internal/resolver`
- **Files to Create:** `deezer_catalog.go`, `sources.go`, `scoring.go`, `resolver.go`, `resolver_test.go`
- **Interfaces to Implement:** `domain.CatalogProvider`, `domain.AudioSourceProvider`, `domain.UncensoredResolver`
- **Technical Specification:**
  1. `deezer_catalog.go`: Implement `domain.CatalogProvider` using public keyless Deezer API (`https://api.deezer.com/search?q=...&limit=...`). Map JSON fields (`title`, `artist.name`, `album.title`, `duration`, `explicit_lyrics`, `album.cover_xl`, `preview`) to `domain.CatalogMetadata`.
  2. `scoring.go`: Implement pure function `ScoreCandidate(meta domain.CatalogMetadata, cand domain.AudioCandidate) float64`:
     - Base score: `0.30`
     - If `cand.UploadedAt != nil` and before `2026-03-01T00:00:00Z`: `+0.35`
     - If `cand.HasUncensoredKeyword` or `cand.HasExplicitMarker` (or title contains `uncensored`, `без цензуры`, `explicit`, `original`, `dirty`): `+0.25`
     - Duration delta `abs(meta.DurationSec - cand.DurationSec)`: if `<= 3` sec add `+0.20`; if `> 12` sec subtract `-0.50`.
     - If `cand.HasCensoredKeyword` (or title contains `clean`, `radio edit`, `censored`, `mute`, `edited`): `-0.80`.
     - Clamp result to `[0.0, 1.0]`.
  3. `sources.go`:
     - Implement `YTDLPSourceProvider` (`domain.ProviderYouTube` / `domain.ProviderSoundCloud`) executing `yt-dlp --dump-json` for search (`ytsearch5:...`) and `yt-dlp -x` for download. Parse `upload_date` (`YYYYMMDD`) into `UploadedAt`.
     - Implement `HitmosSourceProvider` (`domain.ProviderHitmos`) with configurable base URL and regex date extraction from audio path URLs if present.
  4. `resolver.go`: Implement `UncensoredResolver.ResolveAndTranscode`:
     - Query registered `AudioSourceProvider` list, score all candidates via `ScoreCandidate`, pick highest scoring candidate with score `>= 0.50` (otherwise return `domain.ErrNoUncensoredSource`).
     - Download raw file to `workDir`, then run `exec.CommandContext` with `ffmpeg -nostdin -y -i <raw> -map 0:a:0 -c:a libopus -b:a 160k -vbr on -compression_level 10 <workDir>/<track_id>.opus`.
  5. `resolver_test.go`: Test `ScoreCandidate` across pre-2026, clean, explicit, and mismatched-duration cases, and test `ResolveAndTranscode` with mock source providers.

---

## WORKER 3: `agent-embedder`
- **Target Directory:** `internal/embedder`
- **Files to Create:** `embedder.go`, `embedder_test.go`
- **Interface to Implement:** `domain.VectorEmbedder`
- **Technical Specification:**
  1. Implement two backends satisfying `domain.VectorEmbedder`:
     - `SubprocessONNXEmbedder`: downloads 30s preview via `http.Client` to a temp file (`EmbedPreviewURL`) and invokes a configurable local command/endpoint or PCM spectral feature extractor producing a 512-float32 vector, always calling `emb.Normalize()` before returning.
     - `DeterministicAudioEmbedder` (fallback & local DSP extractor): reads audio bytes/chunks, computes 512-bin energy/spectral distribution across windows, populates `domain.Embedding`, and calls `emb.Normalize()`.
  2. Validate that no NaN/Inf values exist and L2 norm is `1.0` (`±1e-5`).
  3. Write unit tests in `embedder_test.go` verifying normalization, `EmbedAudioFile`, and `EmbedPreviewURL` using `httptest.Server`.

---

## WORKER 4: `agent-recommender`
- **Target Directory:** `internal/recommender`
- **Files to Create:** `kmeans.go`, `engine.go`, `recommender_test.go`
- **Interface to Implement:** `domain.RecommendationEngine`
- **Technical Specification:**
  1. Constructor `NewEngine(store domain.StorageRepository, embedder domain.VectorEmbedder)`.
  2. `RebuildTasteClusters(ctx)`:
     - Fetch play events and all embeddings from `store`.
     - Apply exponential time decay to positive event weights: `decayedWeight = event.Weight * math.Pow(0.5, daysSinceEvent / halfLifeDays)` (default `halfLifeDays = 45`).
     - Apply diminishing returns for repeated plays of the same track (`1 / sqrt(playCount)`).
     - Separate tracks with net positive score vs disliked tracks (`event_type == 'dislike'`).
     - Run weighted K-Means (`k = up to 5`, max 30 iterations, K-Means++ initialization) on positive track embeddings to produce up to `domain.MaxTasteClusters` positive `domain.TasteCluster` centroids (`IsNegative: false`). Normalize every centroid.
     - If disliked tracks exist, compute normalized mean centroid as 1 negative cluster (`ClusterID: 99, IsNegative: true`).
     - Save clusters via `store.SaveTasteClusters`.
  3. `ScoreCandidate(ctx, emb, clusters)`:
     - Find `maxPos = max(emb.CosineSimilarity(&c.Centroid))` across positive clusters (`!c.IsNegative`).
     - For negative cluster (`c.IsNegative`), if `negSim := emb.CosineSimilarity(&c.Centroid); negSim > 0.70`, subtract penalty `0.5 * negSim`.
     - Return `bestClusterID` and final `score`.
  4. `GenerateDailyMix(ctx, cfg, candidates)`:
     - Filter out disliked tracks and recently played tracks (last 24h).
     - Select `int(cfg.TotalTracks * cfg.FamiliarRatio)` familiar tracks from library and remaining `60%` from new external `candidates`.
     - Order the final playlist using a greedy Traveling Salesman traversal maximizing cosine similarity between adjacent tracks (`track[i]` to `track[i+1]`), enforcing constraint: no same artist within `cfg.MaxConsecutiveBy` consecutive positions.
  5. `recommender_test.go`: Test K-Means separation on synthetic orthogonal embeddings (e.g. Funk vs Rock vs Hip-Hop clusters), negative cluster penalty, and greedy smooth transition ordering.

---

## WORKER 5: `agent-gdrive`
- **Target Directory:** `internal/gdrive`
- **Files to Create:** `client.go`, `queue.go`, `gdrive_test.go`
- **Interface to Implement:** `domain.CloudSyncProvider`
- **Technical Specification:**
  1. Design `Client` around an abstract HTTP/Drive transport interface (`DriveAPI`) with a concrete implementation for Google Drive REST API v3 (`https://www.googleapis.com/drive/v3/files` and `https://www.googleapis.com/upload/drive/v3/files?uploadType=multipart`) using an `http.Client` (OAuth2 Bearer token ready) AND a local filesystem/mock adapter for zero-credential local testing.
  2. `EnsureFolderStructure`: ensures `/music_service` and subfolders `audio`, `covers`, `state`, `queue` exist and caches their folder IDs in memory.
  3. `PublishCatalogManifest` & `PublishDailyMix`: marshal structs to indented JSON and create/update `state/catalog_manifest.json` and `state/daily_mix.json`.
  4. `PullAndAckPlayEvents` & `PullAndAckWantedRequests`:
     - List files in `queue/` matching `events_*.jsonl` or `wanted_*.jsonl`.
     - Download each file, parse line-by-line via `bufio.Scanner` and `json.Unmarshal` (skipping malformed lines without failing the batch).
     - Delete processed queue file from Drive only after successful parsing.
  5. `gdrive_test.go`: Test JSONL queue parsing, manifest publishing, and folder creation against an `httptest.Server` mocking Drive v3 endpoints.

---

## WORKER 6: `agent-subsonic`
- **Target Directory:** `internal/subsonic`
- **Files to Create:** `server.go`, `handlers.go`, `subsonic_test.go`
- **Technical Specification:**
  1. Implement an HTTP handler (`http.Handler`) emulating the Subsonic REST API (JSON format `f=json`, API version `1.16.1`) so Android player **Tempus** and desktop players work seamlessly.
  2. Support endpoints:
     - `/rest/ping.view` and `/rest/getLicense.view`
     - `/rest/getPlaylists.view` and `/rest/getPlaylist.view` (exposes `daily_mix.json` as playlist `"Daily Mix"` plus all playlists from `catalog_manifest.json`)
     - `/rest/getRandomSongs.view` and `/rest/search3.view` (searches tracks in cached `CatalogManifest`; if a searched query is not found locally and `queueWriter` is enabled, can enqueue a `domain.WantedRequest`)
     - `/rest/stream.view`: streams `.opus` file from local cache directory or proxies from Google Drive `gdrive_file_id`
     - `/rest/scrobble.view` and `/rest/star.view` / `/rest/unstar.view`: appends `domain.PlayEvent` (`full_listen`, `like`, `early_skip`) in JSONL format to local `events_{device_id}.jsonl` queue file.
  3. `subsonic_test.go`: Test `/rest/ping.view`, `/rest/getPlaylists.view`, and `/rest/scrobble.view` verifying Subsonic JSON envelope (`"subsonic-response": {"status": "ok", ...}`) and JSONL event recording.
