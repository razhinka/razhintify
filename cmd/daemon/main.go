// cmd/daemon/main.go — точка входа MVP-демона razhintify.
//
// Инициализирует все внутренние сервисы (SQLite, Google Drive, Resolver,
// Embedder, Recommender, Subsonic) и запускает:
//   1. Фоновый воркер (тикер каждые 15 минут) — синхронизация, резолвинг,
//      эмбеддинг, перестройка кластеров, генерация Daily Mix.
//   2. HTTP-сервер Subsonic API на порту :4040.
//
// Остановка — по SIGINT/SIGTERM (Ctrl+C) с graceful shutdown.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"razhintify/internal/embedder"
	"razhintify/internal/gdrive"
	"razhintify/internal/recommender"
	"razhintify/internal/resolver"
	"razhintify/internal/store"
	"razhintify/internal/subsonic"

	"razhintify/internal/domain"
)

// ─── CLI-флаги и значения по умолчанию ─────────────────────────────────────

var (
	flagDBPath   = flag.String("db", "music.db", "Путь к SQLite-базе")
	flagDataDir  = flag.String("data", "data", "Корневая рабочая директория для audio/queue/covers")
	flagAddr     = flag.String("addr", ":4040", "Адрес HTTP-сервера Subsonic")
	flagInterval = flag.Duration("interval", 15*time.Minute, "Интервал фонового воркера")
)

func main() {
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	// ── 1. Рабочие директории ───────────────────────────────────────────
	audioDir := filepath.Join(*flagDataDir, "audio")
	queueDir := filepath.Join(*flagDataDir, "queue")
	workDir := filepath.Join(*flagDataDir, "work") // временные файлы resolver
	for _, d := range []string{audioDir, queueDir, workDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			log.Fatalf("Не удалось создать директорию %s: %v", d, err)
		}
	}

	// ── 2. SQLite (store) ───────────────────────────────────────────────
	db, err := store.New(*flagDBPath)
	if err != nil {
		log.Fatalf("Ошибка инициализации SQLite: %v", err)
	}
	defer db.DB().Close()
	log.Println("✓ SQLite инициализирована:", *flagDBPath)

	// ── 3. Google Drive (gdrive) ────────────────────────────────────────
	//
	// Для MVP используем LocalFS-адаптер, если не задан токен.
	// Если переменная GDRIVE_TOKEN задана — работаем с реальным Drive API.
	driveClient := initDriveClient()
	ctx := context.Background()
	if err := driveClient.EnsureFolderStructure(ctx); err != nil {
		log.Fatalf("Ошибка создания структуры папок Drive: %v", err)
	}
	log.Println("✓ Google Drive клиент инициализирован")

	// ── 4. Resolver (deezer + yt-dlp + hitmos) ──────────────────────────
	ytProvider := resolver.NewYouTubeSourceProvider()
	scProvider := resolver.NewSoundCloudSourceProvider()
	hitmosProvider := resolver.NewHitmosSourceProvider("https://hitmos.com", http.DefaultClient)
	uncensoredResolver := resolver.NewResolver(ytProvider, scProvider, hitmosProvider)

	catalog := resolver.NewDeezerCatalogProvider("https://api.deezer.com", http.DefaultClient)
	log.Println("✓ Resolver инициализирован (Deezer + YouTube + SoundCloud + Hitmos)")

	// ── 5. Embedder ─────────────────────────────────────────────────────
	//
	// SubprocessONNXEmbedder при отсутствии внешней команды/эндпоинта
	// использует встроенный DSP-fallback, поэтому работает из коробки.
	emb := embedder.NewSubprocessONNXEmbedder()
	log.Println("✓ Embedder инициализирован (модель:", emb.ModelVersion(), ")")

	// ── 6. Recommender ──────────────────────────────────────────────────
	recEngine := recommender.NewEngine(db, emb)
	log.Println("✓ Recommender Engine инициализирован")

	// ── 7. Subsonic HTTP-сервер ──────────────────────────────────────────
	subsonicSrv := subsonic.NewServer(subsonic.Config{
		AudioDir:      audioDir,
		QueueDir:      queueDir,
		ServerVersion: "0.1.0-mvp",
	})

	// Загружаем начальный манифест из БД, чтобы Subsonic сразу отдавал треки.
	if err := refreshManifest(ctx, db, subsonicSrv); err != nil {
		log.Printf("⚠ Не удалось загрузить начальный манифест: %v", err)
	}

	httpSrv := &http.Server{
		Addr:         *flagAddr,
		Handler:      subsonicSrv,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 120 * time.Second, // stream.view может быть долгим
		IdleTimeout:  60 * time.Second,
	}

	// ── 8. Graceful shutdown ────────────────────────────────────────────
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	// ── 9. Фоновый воркер (тикер) ───────────────────────────────────────
	go backgroundWorker(rootCtx, backgroundDeps{
		store:    db,
		drive:    driveClient,
		resolver: uncensoredResolver,
		catalog:  catalog,
		embedder: emb,
		engine:   recEngine,
		subsonic: subsonicSrv,
		workDir:  workDir,
		audioDir: audioDir,
		interval: *flagInterval,
	})

	// ── 10. Запуск HTTP-сервера ─────────────────────────────────────────
	go func() {
		log.Printf("🎵 Subsonic API слушает на %s", *flagAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP-сервер упал: %v", err)
		}
	}()

	// Ждём сигнал остановки.
	sig := <-sigCh
	log.Printf("Получен сигнал %v, завершаем…", sig)

	// Отменяем фоновый воркер.
	rootCancel()

	// Даём HTTP-серверу 5 секунд на graceful shutdown.
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		log.Printf("Ошибка при shutdown HTTP: %v", err)
	}

	log.Println("Сервер остановлен. До свидания!")
}

// ═════════════════════════════════════════════════════════════════════════════
// Фоновый воркер
// ═════════════════════════════════════════════════════════════════════════════

type backgroundDeps struct {
	store    domain.StorageRepository
	drive    domain.CloudSyncProvider
	resolver domain.UncensoredResolver
	catalog  domain.CatalogProvider
	embedder domain.VectorEmbedder
	engine   domain.RecommendationEngine
	subsonic *subsonic.Server
	workDir  string
	audioDir string
	interval time.Duration
}

// backgroundWorker выполняет полный цикл синхронизации по таймеру.
func backgroundWorker(ctx context.Context, d backgroundDeps) {
	// Первый прогон — сразу после старта.
	runCycle(ctx, d)

	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("Фоновый воркер остановлен")
			return
		case <-ticker.C:
			runCycle(ctx, d)
		}
	}
}

// runCycle — один полный цикл фонового воркера.
func runCycle(ctx context.Context, d backgroundDeps) {
	log.Println("── Начало фонового цикла ──")
	started := time.Now()

	// ── A. Забираем play-events из очереди Drive → БД ───────────────────
	events, err := d.drive.PullAndAckPlayEvents(ctx)
	if err != nil {
		log.Printf("  ✗ PullAndAckPlayEvents: %v", err)
	} else if len(events) > 0 {
		inserted, err := d.store.InsertPlayEvents(ctx, events)
		if err != nil {
			log.Printf("  ✗ InsertPlayEvents: %v", err)
		} else {
			log.Printf("  ✓ Импортировано %d/%d play-событий", inserted, len(events))
		}
	}

	// ── B. Забираем wanted-requests → резолвим → эмбеддим → загружаем ───
	wanted, err := d.drive.PullAndAckWantedRequests(ctx)
	if err != nil {
		log.Printf("  ✗ PullAndAckWantedRequests: %v", err)
	}

	for _, req := range wanted {
		processWantedRequest(ctx, d, req)
	}

	// ── C. Перестраиваем кластеры вкуса ─────────────────────────────────
	clusters, err := d.engine.RebuildTasteClusters(ctx)
	if err != nil {
		log.Printf("  ✗ RebuildTasteClusters: %v", err)
	} else {
		log.Printf("  ✓ Кластеры обновлены: %d шт.", len(clusters))
	}

	// ── D. Генерируем Daily Mix ─────────────────────────────────────────
	dailyMix, err := generateAndPublishDailyMix(ctx, d, clusters)
	if err != nil {
		log.Printf("  ✗ Daily Mix: %v", err)
	} else if dailyMix != nil {
		log.Printf("  ✓ Daily Mix опубликован: %d треков", len(dailyMix.Entries))
	}

	// ── E. Обновляем манифест каталога ───────────────────────────────────
	if err := publishCatalogManifest(ctx, d); err != nil {
		log.Printf("  ✗ CatalogManifest: %v", err)
	} else {
		log.Println("  ✓ CatalogManifest опубликован")
	}

	log.Printf("── Фоновый цикл завершён за %v ──", time.Since(started).Round(time.Millisecond))
}

// ═════════════════════════════════════════════════════════════════════════════
// Обработка WantedRequest
// ═════════════════════════════════════════════════════════════════════════════

func processWantedRequest(ctx context.Context, d backgroundDeps, req domain.WantedRequest) {
	trackID := domain.GenerateTrackID(req.Artist, req.Title)
	log.Printf("  → Wanted: %s — %s (id=%s)", req.Artist, req.Title, trackID)

	// Проверяем, нет ли уже этого трека в БД.
	if existing, err := d.store.GetTrackByID(ctx, trackID); err == nil && existing.GDriveFileID != "" {
		log.Printf("    ⏭ Трек уже существует и загружен в Drive")
		return
	}

	// 1. Ищем метаданные в каталоге.
	metas, err := d.catalog.SearchMetadata(ctx, req.Artist+" "+req.Title, 5)
	if err != nil || len(metas) == 0 {
		log.Printf("    ✗ Не найдены метаданные в каталоге: %v", err)
		return
	}
	meta := metas[0] // берём лучший результат

	// 2. Резолвим и транскодируем.
	opusPath, bestCand, err := d.resolver.ResolveAndTranscode(ctx, meta, d.workDir)
	if err != nil {
		log.Printf("    ✗ ResolveAndTranscode: %v", err)
		return
	}
	log.Printf("    ✓ Скачан и перекодирован: %s (provider=%s, confidence=%.2f)",
		filepath.Base(opusPath), bestCand.Provider, bestCand.UncensoredConfidence)

	// 3. Генерируем эмбеддинг.
	embedding, err := d.embedder.EmbedAudioFile(ctx, opusPath)
	if err != nil {
		log.Printf("    ✗ EmbedAudioFile: %v", err)
		return
	}

	// 4. Сохраняем трек в БД.
	track := domain.Track{
		ID:                   trackID,
		Title:                meta.Title,
		Artist:               meta.Artist,
		Album:                meta.Album,
		DurationSec:          meta.DurationSec,
		IsExplicit:           meta.IsExplicit,
		UncensoredConfidence: bestCand.UncensoredConfidence,
		SourceProvider:       bestCand.Provider,
		SourceURL:            bestCand.WebpageURL,
		AddedAt:              time.Now().UTC(),
	}

	if err := d.store.UpsertTrack(ctx, track); err != nil {
		log.Printf("    ✗ UpsertTrack: %v", err)
		return
	}
	if err := d.store.SaveEmbedding(ctx, trackID, embedding, d.embedder.ModelVersion()); err != nil {
		log.Printf("    ✗ SaveEmbedding: %v", err)
		return
	}

	// 5. Копируем opus в audioDir для локального стриминга.
	destPath := filepath.Join(d.audioDir, trackID+".opus")
	if err := copyFile(opusPath, destPath); err != nil {
		log.Printf("    ✗ Копирование в audioDir: %v", err)
	}

	// 6. Загружаем в Google Drive.
	gdriveFileID, sizeBytes, err := d.drive.UploadTrackAudio(ctx, trackID, opusPath)
	if err != nil {
		log.Printf("    ✗ UploadTrackAudio: %v", err)
		return
	}

	// 7. Обновляем трек в БД с данными Drive.
	track.GDriveFileID = gdriveFileID
	track.FileSizeBytes = sizeBytes
	if err := d.store.UpsertTrack(ctx, track); err != nil {
		log.Printf("    ✗ UpsertTrack (update drive): %v", err)
		return
	}

	log.Printf("    ✓ Загружен в Drive: file_id=%s, size=%d bytes", gdriveFileID, sizeBytes)

	// 8. Удаляем временный файл.
	_ = os.Remove(opusPath)
}

// ═════════════════════════════════════════════════════════════════════════════
// Daily Mix & Manifest
// ═════════════════════════════════════════════════════════════════════════════

func generateAndPublishDailyMix(
	ctx context.Context, d backgroundDeps, clusters []domain.TasteCluster,
) (*domain.DailyMix, error) {
	if len(clusters) == 0 {
		return nil, nil // холодный старт — нет смысла генерировать микс
	}

	// Собираем кандидатов: локальная библиотека + похожие из каталога.
	tracks, err := d.store.ListAllTracks(ctx)
	if err != nil {
		return nil, err
	}

	// Конвертируем треки библиотеки в CatalogMetadata для GenerateDailyMix.
	var candidates []domain.CatalogMetadata
	for _, t := range tracks {
		candidates = append(candidates, domain.CatalogMetadata{
			ExternalID:  t.ID,
			Title:       t.Title,
			Artist:      t.Artist,
			Album:       t.Album,
			DurationSec: t.DurationSec,
			IsExplicit:  t.IsExplicit,
		})
	}

	cfg := domain.DailyMixConfig{
		TotalTracks:      50,
		FamiliarRatio:    0.40,
		HalfLifeDays:     45,
		MaxConsecutiveBy: 1,
	}

	mix, _, err := d.engine.GenerateDailyMix(ctx, cfg, candidates)
	if err != nil {
		return nil, err
	}
	if mix == nil {
		return nil, nil
	}

	// Публикуем в Drive.
	if err := d.drive.PublishDailyMix(ctx, *mix); err != nil {
		return mix, err
	}

	// Обновляем Subsonic-сервер.
	d.subsonic.SetDailyMix(mix)

	return mix, nil
}

func publishCatalogManifest(ctx context.Context, d backgroundDeps) error {
	tracks, err := d.store.ListAllTracks(ctx)
	if err != nil {
		return err
	}
	playlists, err := d.store.ListPlaylists(ctx)
	if err != nil {
		return err
	}

	manifest := domain.CatalogManifest{
		SchemaVersion: domain.SchemaVersion,
		GeneratedAt:   time.Now().UTC(),
		TotalTracks:   len(tracks),
		Tracks:        tracks,
		Playlists:     playlists,
	}

	if err := d.drive.PublishCatalogManifest(ctx, manifest); err != nil {
		return err
	}

	// Обновляем кеш Subsonic-сервера.
	d.subsonic.SetManifest(&manifest)

	return nil
}

// refreshManifest загружает текущие треки и плейлисты из БД в Subsonic-сервер.
func refreshManifest(ctx context.Context, db domain.StorageRepository, srv *subsonic.Server) error {
	tracks, err := db.ListAllTracks(ctx)
	if err != nil {
		return err
	}
	playlists, err := db.ListPlaylists(ctx)
	if err != nil {
		return err
	}
	manifest := &domain.CatalogManifest{
		SchemaVersion: domain.SchemaVersion,
		GeneratedAt:   time.Now().UTC(),
		TotalTracks:   len(tracks),
		Tracks:        tracks,
		Playlists:     playlists,
	}
	srv.SetManifest(manifest)
	return nil
}

// ═════════════════════════════════════════════════════════════════════════════
// Хелперы
// ═════════════════════════════════════════════════════════════════════════════

// initDriveClient создаёт gdrive.Client: реальный (HTTP) если есть токен,
// иначе — локальный файловый адаптер для MVP-тестирования.
func initDriveClient() *gdrive.Client {
	token := os.Getenv("GDRIVE_TOKEN")
	if token != "" {
		api := gdrive.NewHTTPDriveAPI(
			http.DefaultClient,
			token,
			"https://www.googleapis.com/drive/v3/files",
			"https://www.googleapis.com/upload/drive/v3/files",
		)
		log.Println("  → Drive: HTTP API (Bearer token из $GDRIVE_TOKEN)")
		return gdrive.NewClient(api)
	}

	// Фоллбэк на локальную ФС — для разработки без Google-аккаунта.
	localRoot := filepath.Join(*flagDataDir, "gdrive_local")
	api, err := gdrive.NewLocalFSDriveAPI(localRoot)
	if err != nil {
		log.Fatalf("Не удалось создать LocalFS Drive API: %v", err)
	}
	log.Printf("  → Drive: LocalFS адаптер (%s)", localRoot)
	return gdrive.NewClient(api)
}

// copyFile копирует файл src → dst.
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0644)
}
