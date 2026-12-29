package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"razhintify/internal/admin"
	"razhintify/internal/api"
	"razhintify/internal/audiotags"
	"razhintify/internal/domain"
	"razhintify/internal/gdrive"
	"razhintify/internal/resolver"
	"razhintify/internal/store"
	"razhintify/internal/subsonic"
	"razhintify/internal/telegram"
)

const (
	initialSyncDelay   = 3 * time.Second
	coverFetchTimeout  = 20 * time.Second
	maxCoverBytes      = 20 * 1024 * 1024
	httpShutdownTimout = 10 * time.Second
)

var coverHTTPClient = &http.Client{Timeout: coverFetchTimeout}

func main() {
	gdriveAuth := flag.Bool("gdrive-auth", false, "Run interactive Google Drive OAuth2 authorization and exit")
	gdriveSync := flag.Bool("gdrive-sync", true, "Legacy flag: disable Google Drive sync in default mode when set to false")
	gdrivePullAll := flag.Bool("gdrive-pull-all", false, "Download all Google Drive-backed tracks and covers to local disk and exit")
	modSubsonic := flag.Bool("subsonic", false, "Enable Subsonic/OpenSubsonic API server")
	modAPI := flag.Bool("api", false, "Enable Razhintify native REST API v1 server")
	modGDrive := flag.Bool("gdrive", false, "Enable Google Drive cloud storage and background sync")
	modLocalDrive := flag.Bool("local_drive", false, "Use local disk as persistent primary storage (disables LRU cache eviction)")
	modTelegram := flag.Bool("telegram", false, "Enable Telegram import bot")
	modWeb := flag.Bool("web", false, "Enable Web Library Studio UI and REST API")
	dbPath := flag.String("db", "music.db", "Path to SQLite database file")
	subsonicAddr := flag.String("subsonic-addr", ":4040", "Listen address for Subsonic API server")
	apiAddr := flag.String("api-addr", ":4042", "Listen address for Razhintify REST API v1 server")
	apiToken := flag.String("api-token", "", "Optional Bearer/query token for REST API v1 (or set RAZHINTIFY_API_TOKEN)")
	adminAddr := flag.String("admin-addr", ":4041", "Listen address for Web Library Studio server")
	credentialsPath := flag.String("credentials", "credentials.json", "Path to Google OAuth2 credentials JSON")
	tokenPath := flag.String("token", "gdrive_token.json", "Path to Google OAuth2 token JSON")
	cacheDir := flag.String("cache-dir", "cache", "Base directory for audio, cover, and temp caches")
	maxCacheMB := flag.Int64("max-cache-mb", 4096, "Maximum unpinned local cache size in MiB (<= 0 disables eviction)")
	syncInterval := flag.Duration("sync-interval", 2*time.Minute, "Interval between background Google Drive sync cycles")
	tgToken := flag.String("tg-token", "", "Telegram Bot API token (or set TELEGRAM_BOT_TOKEN)")
	tgAllowedUser := flag.Int64("tg-allowed-user", 0, "Optional Telegram user ID allowed to use the bot (or set TELEGRAM_ALLOWED_USER_ID)")
	watchDownloads := flag.String("watch-downloads", "", "Optional folder to watch for new album downloads (e.g. 'auto' for ~/Downloads or full path)")
	flag.Parse()
	loadDotEnv(".env")

	visited := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	modules, profile := ResolveModules(ModuleFlags{
		Subsonic:   *modSubsonic,
		API:        *modAPI,
		GDrive:     *modGDrive,
		LocalDrive: *modLocalDrive,
		Telegram:   *modTelegram,
		Web:        *modWeb,
	}, visited)
	if profile == "default" {
		if (visited["gdrive-sync"] && !*gdriveSync) || strings.EqualFold(strings.TrimSpace(os.Getenv("GDRIVE_SYNC")), "false") {
			modules.GDrive = false
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *gdriveAuth {
		cfg, err := gdrive.LoadOAuthConfig(*credentialsPath)
		if err != nil {
			log.Fatalf("[Daemon] load Google OAuth config: %v", err)
		}
		if _, err := gdrive.RunInteractiveAuth(ctx, cfg, *tokenPath); err != nil {
			log.Fatalf("[Daemon] Google Drive interactive auth failed: %v", err)
		}
		log.Printf("[Daemon] Google Drive token saved to %s", *tokenPath)
		return
	}

	repo, err := store.New(*dbPath)
	if err != nil {
		log.Fatalf("[Daemon] open sqlite store %q: %v", *dbPath, err)
	}
	defer func() {
		if err := repo.DB().Close(); err != nil {
			log.Printf("[Daemon] close sqlite db: %v", err)
		}
	}()

	audioDir := filepath.Join(*cacheDir, "audio")
	coversDir := filepath.Join(*cacheDir, "covers")
	tempDir := filepath.Join(*cacheDir, "tmp")
	maxCacheBytes := *maxCacheMB * 1024 * 1024

	if *gdrivePullAll {
		pullCloud := initCloudSync(ctx, *credentialsPath, *tokenPath)
		if pullCloud == nil {
			log.Fatalf("[Pull] Google Drive client unavailable (check credentials.json / gdrive_token.json)")
		}
		if err := pullAllFromGDrive(ctx, repo, pullCloud, audioDir, coversDir); err != nil {
			log.Fatalf("[Pull] failed: %v", err)
		}
		return
	}

	log.Printf("[Daemon] %s", modules.FormatSummary(profile))
	log.Printf("[Daemon] Storage mode: %s", modules.StorageModeLabel(*maxCacheMB))

	effectiveMaxCacheBytes := int64(0)
	if modules.EvictionEnabled() && *maxCacheMB > 0 {
		effectiveMaxCacheBytes = maxCacheBytes
	}

	var cloud domain.CloudSyncProvider
	if modules.GDrive {
		cloud = initCloudSync(ctx, *credentialsPath, *tokenPath)
	} else {
		log.Printf("[Sync] Google Drive module disabled")
	}

	res := resolver.NewAggregator(
		resolver.NewYouTubeProvider(),
		resolver.NewSoundCloudProvider(),
		resolver.NewHitmosProvider("", nil),
		resolver.NewDeezerProvider(nil),
	)

	var activeModules []Module

	activeModules = append(activeModules, funcModule{
		name: "backfill",
		fn: func(ctx context.Context) error {
			backfillMissingDurations(ctx, repo, audioDir)
			return nil
		},
	})

	if cloud != nil {
		activeModules = append(activeModules, funcModule{
			name: "gdrive-sync",
			fn: func(ctx context.Context) error {
				runSyncWorker(ctx, repo, cloud, audioDir, coversDir, effectiveMaxCacheBytes, *syncInterval)
				return nil
			},
		})
	}

	if modules.Subsonic {
		subsonicSrv, err := subsonic.NewServer(subsonic.Config{
			AudioDir:  audioDir,
			CoversDir: coversDir,
			TempDir:   tempDir,
		}, repo, res, cloud)
		if err != nil {
			log.Fatalf("[Daemon] init Subsonic server: %v", err)
		}
		activeModules = append(activeModules, httpServerModule{
			name: "Subsonic API",
			addr: *subsonicAddr,
			server: &http.Server{
				Addr:              *subsonicAddr,
				Handler:           subsonicSrv,
				ReadHeaderTimeout: 10 * time.Second,
			},
		})
	}

	if modules.API {
		resolvedAPIToken := strings.TrimSpace(*apiToken)
		if resolvedAPIToken == "" {
			resolvedAPIToken = strings.TrimSpace(os.Getenv("RAZHINTIFY_API_TOKEN"))
		}
		apiSrv, err := api.NewServer(api.Config{
			AudioDir:  audioDir,
			CoversDir: coversDir,
			TempDir:   tempDir,
			APIToken:  resolvedAPIToken,
		}, repo, res, cloud)
		if err != nil {
			log.Fatalf("[Daemon] init REST API v1 server: %v", err)
		}
		activeModules = append(activeModules, httpServerModule{
			name: "REST API v1",
			addr: *apiAddr,
			server: &http.Server{
				Addr:              *apiAddr,
				Handler:           apiSrv,
				ReadHeaderTimeout: 10 * time.Second,
			},
		})
	}

	watchDir := strings.TrimSpace(*watchDownloads)
	if watchDir == "" {
		watchDir = strings.TrimSpace(os.Getenv("WATCH_DOWNLOADS_DIR"))
	}
	if strings.EqualFold(watchDir, "auto") {
		if home, hErr := os.UserHomeDir(); hErr == nil {
			watchDir = filepath.Join(home, "Downloads")
		}
	}

	if modules.Web {
		adminSrv, err := admin.NewServer(admin.Config{
			AudioDir:      audioDir,
			CoversDir:     coversDir,
			TempDir:       tempDir,
			MaxCacheBytes: effectiveMaxCacheBytes,
		}, repo, res, cloud)
		if err != nil {
			log.Fatalf("[Daemon] init Admin server: %v", err)
		}
		activeModules = append(activeModules, httpServerModule{
			name: "Web Library Studio",
			addr: *adminAddr,
			server: &http.Server{
				Addr:              *adminAddr,
				Handler:           adminSrv,
				ReadHeaderTimeout: 10 * time.Second,
			},
		})
		if watchDir != "" {
			activeModules = append(activeModules, funcModule{
				name: "downloads-watcher",
				fn: func(ctx context.Context) error {
					adminSrv.StartDownloadsWatcher(ctx, watchDir, 5*time.Second)
					return nil
				},
			})
		}
	} else if watchDir != "" {
		log.Printf("[Watcher] skipped because -web module is disabled")
	}

	if modules.Telegram {
		resolvedTGToken := strings.TrimSpace(*tgToken)
		if resolvedTGToken == "" {
			resolvedTGToken = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
		}
		resolvedTGUser := *tgAllowedUser
		if resolvedTGUser == 0 {
			if raw := strings.TrimSpace(os.Getenv("TELEGRAM_ALLOWED_USER_ID")); raw != "" {
				if parsed, parseErr := strconv.ParseInt(raw, 10, 64); parseErr == nil {
					resolvedTGUser = parsed
				}
			}
		}
		if resolvedTGToken != "" {
			tgBot, tgErr := telegram.New(telegram.Config{
				Token:         resolvedTGToken,
				AllowedUserID: resolvedTGUser,
				AudioDir:      audioDir,
				CoversDir:     coversDir,
				TempDir:       tempDir,
			}, repo)
			if tgErr != nil {
				log.Printf("[Telegram] init failed: %v", tgErr)
			} else {
				activeModules = append(activeModules, funcModule{
					name: "telegram",
					fn: func(ctx context.Context) error {
						tgBot.Run(ctx)
						return nil
					},
				})
			}
		} else {
			log.Printf("[Telegram] enabled but TELEGRAM_BOT_TOKEN/-tg-token is empty")
		}
	}

	if !modules.Subsonic && !modules.API && !modules.Web && !modules.Telegram && cloud == nil {
		log.Printf("[Daemon] warning: no long-running modules active; waiting for shutdown signal")
	}

	runModules(ctx, stop, activeModules)
	log.Printf("[Daemon] shutdown complete")
}

func initCloudSync(ctx context.Context, credentialsPath, tokenPath string) domain.CloudSyncProvider {
	if !regularFileExists(credentialsPath) || !regularFileExists(tokenPath) {
		log.Printf("[Sync] Google Drive sync is disabled (credentials=%q, token=%q missing; run with -gdrive-auth to authorize)", credentialsPath, tokenPath)
		return nil
	}

	httpClient, err := gdrive.NewHTTPClientFromFiles(ctx, credentialsPath, tokenPath)
	if err != nil {
		log.Printf("[Sync] failed to initialize Google Drive OAuth client (%v); falling back to local-only mode", err)
		return nil
	}

	client := gdrive.NewClient(httpClient)
	initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := client.EnsureFolderStructure(initCtx); err != nil {
		log.Printf("[Sync] failed to ensure Google Drive folder structure (%v); falling back to local-only mode", err)
		return nil
	}

	log.Printf("[Sync] Google Drive sync enabled")
	return client
}

func pullAllFromGDrive(ctx context.Context, repo domain.StorageRepository, cloud domain.CloudSyncProvider, audioDir, coversDir string) error {
	if err := os.MkdirAll(audioDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		return err
	}
	tracks, err := repo.ListAllTracks(ctx)
	if err != nil {
		return err
	}

	var audioQueue []domain.Track
	var coverQueue []domain.Track
	for _, tr := range tracks {
		if tr.GDriveFileID != "" {
			ext := tr.FileExt
			if ext == "" {
				ext = domain.ExtMP3
			}
			destPath := filepath.Join(audioDir, tr.ID+"."+string(ext))
			if info, statErr := os.Stat(destPath); statErr != nil || info.IsDir() || info.Size() == 0 {
				audioQueue = append(audioQueue, tr)
			} else {
				_ = repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
					TrackID:        tr.ID,
					LocalPath:      destPath,
					SizeBytes:      info.Size(),
					LastAccessedAt: time.Now().UTC(),
					IsPinned:       true,
				})
			}
		}
		if tr.GDriveCoverID != "" && !hasLocalCover(coversDir, tr.ID) {
			coverQueue = append(coverQueue, tr)
		}
	}

	log.Printf("[Pull] Found %d missing audio tracks and %d missing covers on Google Drive", len(audioQueue), len(coverQueue))
	if len(audioQueue) == 0 && len(coverQueue) == 0 {
		log.Printf("[Pull] Nothing to download; everything is already on local disk.")
		return nil
	}

	var (
		downloadedAudio atomic.Int64
		failedAudio     atomic.Int64
		downloadedCover atomic.Int64
	)

	const workers = 6
	jobs := make(chan domain.Track, len(audioQueue))
	for _, tr := range audioQueue {
		jobs <- tr
	}
	close(jobs)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tr := range jobs {
				if ctx.Err() != nil {
					return
				}
				ext := tr.FileExt
				if ext == "" {
					ext = domain.ExtMP3
				}
				destPath := filepath.Join(audioDir, tr.ID+"."+string(ext))
				tmpPath := destPath + ".tmp"
				_ = os.Remove(tmpPath)

				dlCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				rc, dlErr := cloud.DownloadFile(dlCtx, tr.GDriveFileID)
				if dlErr != nil {
					cancel()
					failedAudio.Add(1)
					log.Printf("[Pull] audio %s (%s - %s) failed: %v", tr.ID, tr.Artist, tr.Title, dlErr)
					continue
				}
				out, createErr := os.Create(tmpPath)
				if createErr != nil {
					_ = rc.Close()
					cancel()
					failedAudio.Add(1)
					continue
				}
				_, copyErr := io.Copy(out, rc)
				_ = out.Close()
				_ = rc.Close()
				cancel()
				if copyErr != nil {
					_ = os.Remove(tmpPath)
					failedAudio.Add(1)
					log.Printf("[Pull] write %s failed: %v", tr.ID, copyErr)
					continue
				}
				if renErr := os.Rename(tmpPath, destPath); renErr != nil {
					_ = os.Remove(tmpPath)
					failedAudio.Add(1)
					continue
				}
				st, stErr := os.Stat(destPath)
				if stErr != nil || st.Size() == 0 {
					failedAudio.Add(1)
					continue
				}
				_ = repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
					TrackID:        tr.ID,
					LocalPath:      destPath,
					SizeBytes:      st.Size(),
					LastAccessedAt: time.Now().UTC(),
					IsPinned:       true,
				})
				if tr.DurationSec == 0 {
					if dur := audiotags.ProbeDurationSec(ctx, destPath); dur > 0 {
						tr.DurationSec = dur
						_ = repo.UpsertTrack(ctx, tr)
					}
				}
				n := downloadedAudio.Add(1)
				if n%25 == 0 || int(n) == len(audioQueue) {
					log.Printf("[Pull] Audio progress: %d / %d (failed=%d)", n, len(audioQueue), failedAudio.Load())
				}
			}
		}()
	}
	wg.Wait()

	for _, tr := range coverQueue {
		if ctx.Err() != nil {
			break
		}
		dlCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		rc, dlErr := cloud.DownloadFile(dlCtx, tr.GDriveCoverID)
		if dlErr != nil {
			cancel()
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, maxCoverBytes))
		_ = rc.Close()
		cancel()
		if readErr == nil && audiotags.IsValidImageHeader(data) {
			destCov := filepath.Join(coversDir, tr.ID+".jpg")
			if os.WriteFile(destCov, data, 0o644) == nil {
				downloadedCover.Add(1)
			}
		}
	}

	log.Printf("[Pull] Complete: audio=%d/%d (failed=%d), covers=%d/%d",
		downloadedAudio.Load(), len(audioQueue), failedAudio.Load(), downloadedCover.Load(), len(coverQueue))
	return nil
}

func hasLocalCover(coversDir, trackID string) bool {
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp", ".gif"} {
		if regularFileExists(filepath.Join(coversDir, trackID+ext)) {
			return true
		}
	}
	return false
}

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func runSyncWorker(
	ctx context.Context,
	repo domain.StorageRepository,
	cloud domain.CloudSyncProvider,
	audioDir string,
	coversDir string,
	maxCacheBytes int64,
	interval time.Duration,
) {
	if interval <= 0 {
		interval = 2 * time.Minute
	}

	timer := time.NewTimer(initialSyncDelay)
	select {
	case <-ctx.Done():
		timer.Stop()
		return
	case <-timer.C:
	}

	runSyncCycle(ctx, repo, cloud, audioDir, coversDir, maxCacheBytes)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runSyncCycle(ctx, repo, cloud, audioDir, coversDir, maxCacheBytes)
		}
	}
}

func runSyncCycle(
	ctx context.Context,
	repo domain.StorageRepository,
	cloud domain.CloudSyncProvider,
	audioDir string,
	coversDir string,
	maxCacheBytes int64,
) {
	if repo == nil {
		return
	}

	if cloud != nil {
		syncUnsyncedTracks(ctx, repo, cloud, audioDir, coversDir)
		pullMobilePlayEvents(ctx, repo, cloud)
		publishCatalogSnapshot(ctx, repo, cloud, coversDir)
	}

	if maxCacheBytes > 0 {
		evictCache(ctx, repo, cloud != nil, maxCacheBytes)
	}
}

type allUnsyncedLister interface {
	ListUnsyncedTracks(ctx context.Context) ([]domain.Track, error)
}

func syncUnsyncedTracks(
	ctx context.Context,
	repo domain.StorageRepository,
	cloud domain.CloudSyncProvider,
	audioDir string,
	coversDir string,
) {
	var (
		tracks []domain.Track
		err    error
	)
	if lister, ok := repo.(allUnsyncedLister); ok {
		tracks, err = lister.ListUnsyncedTracks(ctx)
	} else {
		tracks, err = repo.ListUnsyncedStarredTracks(ctx)
	}
	if err != nil {
		log.Printf("[Sync] list unsynced tracks: %v", err)
		return
	}

	uploadedTracks := 0
	uploadedCovers := 0
	skippedMissing := 0

	for _, t := range tracks {
		if ctx.Err() != nil {
			return
		}

		localPath, ok := resolveLocalAudioPath(ctx, repo, audioDir, t)
		if !ok {
			skippedMissing++
			continue
		}

		fileID, sizeBytes, err := cloud.UploadTrackAudio(ctx, t.ID, localPath, t.FileExt)
		if err != nil {
			log.Printf("[Sync] upload track audio %s: %v", t.ID, err)
			continue
		}
		uploadedTracks++
		t.GDriveFileID = fileID
		if t.FileSizeBytes == 0 && sizeBytes > 0 {
			t.FileSizeBytes = sizeBytes
		}

		if t.GDriveCoverID == "" {
			if coverID, err := uploadTrackCover(ctx, cloud, coversDir, t); err != nil {
				log.Printf("[Sync] upload cover for track %s: %v", t.ID, err)
			} else if coverID != "" {
				t.GDriveCoverID = coverID
				uploadedCovers++
			}
		}

		t.UpdatedAt = time.Now().UTC()
		if err := repo.UpsertTrack(ctx, t); err != nil {
			log.Printf("[Sync] persist synced track %s: %v", t.ID, err)
		}
	}

	if uploadedTracks > 0 || uploadedCovers > 0 {
		log.Printf("[Sync] uploaded %d tracks, %d covers (skipped %d lazy)", uploadedTracks, uploadedCovers, skippedMissing)
	}
}

func resolveLocalAudioPath(ctx context.Context, repo domain.StorageRepository, audioDir string, t domain.Track) (string, bool) {
	if entry, err := repo.GetLocalCache(ctx, t.ID); err == nil && entry != nil && entry.LocalPath != "" {
		if regularFileExists(entry.LocalPath) {
			return entry.LocalPath, true
		}
	}

	ext := domain.NormalizeExt(string(t.FileExt))
	if ext != "" && audioDir != "" {
		candidate := filepath.Join(audioDir, fmt.Sprintf("%s.%s", t.ID, ext))
		if regularFileExists(candidate) {
			return candidate, true
		}
	}

	return "", false
}

func backfillMissingDurations(ctx context.Context, repo domain.StorageRepository, audioDir string) {
	if repo == nil {
		return
	}

	tracks, err := repo.ListAllTracks(ctx)
	if err != nil {
		log.Printf("[Backfill] list tracks: %v", err)
		return
	}

	updated := 0
	for _, t := range tracks {
		if ctx.Err() != nil {
			return
		}
		if t.DurationSec > 0 {
			continue
		}
		localPath, ok := resolveLocalAudioPath(ctx, repo, audioDir, t)
		if !ok {
			continue
		}
		dur := audiotags.ProbeDurationSec(ctx, localPath)
		if dur <= 0 {
			continue
		}
		t.DurationSec = dur
		t.UpdatedAt = time.Now().UTC()
		if err := repo.UpsertTrack(ctx, t); err != nil {
			log.Printf("[Backfill] update duration for track %s: %v", t.ID, err)
			continue
		}
		updated++
	}

	if updated > 0 {
		log.Printf("[Backfill] populated duration for %d tracks", updated)
	}
}

func uploadTrackCover(ctx context.Context, cloud domain.CloudSyncProvider, coversDir string, t domain.Track) (string, error) {
	if coversDir != "" {
		for _, ext := range []string{".img", ".jpg", ".jpeg", ".png", ".webp"} {
			p := filepath.Join(coversDir, t.ID+ext)
			if !regularFileExists(p) {
				continue
			}
			f, err := os.Open(p)
			if err != nil {
				return "", fmt.Errorf("open local cover %s: %w", p, err)
			}
			coverID, uploadErr := cloud.UploadCoverImage(ctx, t.ID, f)
			_ = f.Close()
			return coverID, uploadErr
		}
	}

	coverURL := strings.TrimSpace(t.CoverURL)
	if coverURL == "" {
		return "", nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return "", fmt.Errorf("build cover request: %w", err)
	}
	resp, err := coverHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch cover URL: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("cover URL returned status %d", resp.StatusCode)
	}

	contentType := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if !strings.HasPrefix(contentType, "image/") {
		return "", fmt.Errorf("cover URL returned non-image Content-Type %q", contentType)
	}

	return cloud.UploadCoverImage(ctx, t.ID, io.LimitReader(resp.Body, maxCoverBytes))
}

func pullMobilePlayEvents(ctx context.Context, repo domain.StorageRepository, cloud domain.CloudSyncProvider) {
	events, err := cloud.PullAndAckPlayEvents(ctx)
	if err != nil {
		log.Printf("[Sync] pull mobile play events: %v", err)
		return
	}
	if len(events) == 0 {
		return
	}
	inserted, err := repo.InsertPlayEvents(ctx, events)
	if err != nil {
		log.Printf("[Sync] insert mobile play events: %v", err)
		return
	}
	log.Printf("[Sync] ingested %d/%d mobile play events", inserted, len(events))
}

func publishCatalogSnapshot(ctx context.Context, repo domain.StorageRepository, cloud domain.CloudSyncProvider, coversDir string) {
	tracks, err := repo.ListAllTracks(ctx)
	if err != nil {
		log.Printf("[Sync] list tracks for manifest: %v", err)
		return
	}
	playlists, err := repo.ListPlaylists(ctx)
	if err != nil {
		log.Printf("[Sync] list playlists for manifest: %v", err)
		return
	}

	if coversDir != "" {
		for _, pl := range playlists {
			for _, ext := range []string{".img", ".jpg", ".jpeg", ".png", ".webp"} {
				p := filepath.Join(coversDir, pl.ID+ext)
				if !regularFileExists(p) {
					continue
				}
				f, openErr := os.Open(p)
				if openErr != nil {
					log.Printf("[Sync] open playlist cover %s: %v", p, openErr)
					break
				}
				if _, uploadErr := cloud.UploadCoverImage(ctx, pl.ID, f); uploadErr != nil {
					log.Printf("[Sync] upload playlist cover %s: %v", pl.ID, uploadErr)
				}
				_ = f.Close()
				break
			}
		}
	}

	manifest := domain.CatalogManifest{
		SchemaVersion: domain.SchemaVersion,
		GeneratedAt:   time.Now().UTC(),
		TotalTracks:   len(tracks),
		Tracks:        tracks,
		Playlists:     playlists,
	}
	if err := cloud.PublishCatalogManifest(ctx, manifest); err != nil {
		log.Printf("[Sync] publish catalog manifest: %v", err)
	}
}

type cloudBackedLRUEvictor interface {
	EvictCloudBackedLRUCache(ctx context.Context, maxBytes int64) ([]string, error)
}

func evictCache(ctx context.Context, repo domain.StorageRepository, cloudEnabled bool, maxCacheBytes int64) {
	var (
		removed []string
		err     error
	)
	if cloudEnabled {
		if evictor, ok := repo.(cloudBackedLRUEvictor); ok {
			removed, err = evictor.EvictCloudBackedLRUCache(ctx, maxCacheBytes)
		} else {
			removed, err = repo.EvictLRUCache(ctx, maxCacheBytes)
		}
	} else {
		removed, err = repo.EvictLRUCache(ctx, maxCacheBytes)
	}
	if err != nil {
		log.Printf("[Cache] LRU eviction failed: %v", err)
		return
	}
	for _, p := range removed {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("[Cache] remove evicted file %s: %v", p, err)
		}
	}
	if len(removed) > 0 {
		log.Printf("[Cache] LRU evicted %d cached audio files (limit=%d MiB)", len(removed), maxCacheBytes/(1024*1024))
	}
}

// loadDotEnv reads KEY=VALUE pairs from path and sets unset environment variables.
func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key != "" && os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
}
