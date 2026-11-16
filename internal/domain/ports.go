package domain

import (
	"context"
	"io"
)

// ============================================================================
// AGENT 1: internal/store (SQLite Storage & State Repository)
// ============================================================================

type StorageRepository interface {
	// Треки
	UpsertTrack(ctx context.Context, track Track) error
	GetTrackByID(ctx context.Context, trackID string) (*Track, error)
	ListAllTracks(ctx context.Context) ([]Track, error)
	ListUnsyncedTracks(ctx context.Context) ([]Track, error)

	// Эмбеддинги
	SaveEmbedding(ctx context.Context, trackID string, emb Embedding, modelVersion string) error
	GetEmbedding(ctx context.Context, trackID string) (*Embedding, error)
	GetAllEmbeddings(ctx context.Context) (map[string]Embedding, error)

	// События прослушивания (идемпотентная вставка по EventID)
	InsertPlayEvents(ctx context.Context, events []PlayEvent) (insertedCount int, err error)
	ListPlayEventsSince(ctx context.Context, sinceUnix int64) ([]PlayEvent, error)
	GetDislikedTrackIDs(ctx context.Context) (map[string]struct{}, error)

	// Кластеры вкуса
	SaveTasteClusters(ctx context.Context, clusters []TasteCluster) error
	GetTasteClusters(ctx context.Context) ([]TasteCluster, error)

	// Плейлисты
	UpsertPlaylist(ctx context.Context, pl Playlist) error
	ListPlaylists(ctx context.Context) ([]Playlist, error)
}

// ============================================================================
// AGENT 2: internal/resolver (Catalog Metadata & Uncensored Audio Resolution)
// ============================================================================

// CatalogProvider отвечает за чистые метаданные, обложки, 30с превью и внешние списки похожих треков.
type CatalogProvider interface {
	SearchMetadata(ctx context.Context, query string, limit int) ([]CatalogMetadata, error)
	GetSimilarCandidates(ctx context.Context, artist, title string, limit int) ([]CatalogMetadata, error)
	GetArtistTopTracks(ctx context.Context, artist string, limit int) ([]CatalogMetadata, error)
}

// AudioSourceProvider реализуется отдельно для каждого источника (Hitmos, SoundCloud, YouTube).
type AudioSourceProvider interface {
	Name() SourceProviderType
	SearchAudioCandidates(ctx context.Context, meta CatalogMetadata) ([]AudioCandidate, error)
	DownloadAudio(ctx context.Context, candidate AudioCandidate, destPath string) error
}

// UncensoredResolver агрегирует провайдеры, считает uncensored_confidence и отдает готовый .opus файл.
type UncensoredResolver interface {
	ResolveAndTranscode(ctx context.Context, meta CatalogMetadata, workDir string) (opusFilePath string, bestCandidate AudioCandidate, err error)
}

// ============================================================================
// AGENT 3: internal/embedder (Audio Spectrogram & ONNX 512-d Inference)
// ============================================================================

type VectorEmbedder interface {
	// ModelVersion возвращает идентификатор нейросети (например, "clap-laion-512-v1").
	ModelVersion() string
	// EmbedAudioFile извлекает 512-мерный L2-нормализованный вектор из локального файла или 30с превью.
	EmbedAudioFile(ctx context.Context, audioPath string) (Embedding, error)
	// EmbedPreviewURL скачивает 30-секундное превью в память/tmp и возвращает вектор без сохранения трека.
	EmbedPreviewURL(ctx context.Context, previewURL string) (Embedding, error)
}

// ============================================================================
// AGENT 4: internal/recommender (Multi-Cluster Taste Profile & Daily Mix)
// ============================================================================

type DailyMixConfig struct {
	TotalTracks      int     // По умолчанию 50
	FamiliarRatio    float64 // По умолчанию 0.40 (40% знакомых, 60% новых)
	HalfLifeDays     float64 // Период полураспада веса старых событий (например, 45 дней)
	MaxConsecutiveBy int     // Максимум треков одного артиста в окрестности (по умолчанию 1)
}

type RecommendationEngine interface {
	// RebuildTasteClusters пересчитывает до 5 положительных центроидов (K-Means) и 1 негативный анти-кластер.
	RebuildTasteClusters(ctx context.Context) ([]TasteCluster, error)
	// ScoreCandidate оценивает трек по косинусному сходству с лучшим кластером за вычетом штрафа анти-кластера.
	ScoreCandidate(ctx context.Context, emb Embedding, clusters []TasteCluster) (bestClusterID int, score float32)
	// GenerateDailyMix формирует сбалансированный плейлист и сортирует его по плавности переходов.
	GenerateDailyMix(ctx context.Context, cfg DailyMixConfig, candidates []CatalogMetadata) (*DailyMix, []CatalogMetadata, error)
}

// ============================================================================
// AGENT 5: internal/gdrive (Google Drive API v3 Synchronization & Queue Broker)
// ============================================================================

type CloudSyncProvider interface {
	// EnsureFolderStructure проверяет или создает /music_service/{audio,covers,state,queue}.
	EnsureFolderStructure(ctx context.Context) error

	// Загрузка медиафайлов
	UploadTrackAudio(ctx context.Context, trackID string, localOpusPath string) (gdriveFileID string, sizeBytes int64, err error)
	UploadCoverImage(ctx context.Context, trackID string, imageReader io.Reader) (gdriveCoverID string, err error)

	// Публикация состояния
	PublishCatalogManifest(ctx context.Context, manifest CatalogManifest) error
	PublishDailyMix(ctx context.Context, mix DailyMix) error

	// Чтение и очистка асинхронных очередей от мобильных клиентов
	PullAndAckPlayEvents(ctx context.Context) ([]PlayEvent, error)
	PullAndAckWantedRequests(ctx context.Context) ([]WantedRequest, error)
}
