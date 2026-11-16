package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"time"
)

const (
	// EmbeddingDim задает фиксированную размерность аудио-вектора.
	EmbeddingDim = 512
	// EmbeddingByteSize задает размер BLOB в SQLite (512 * 4 байта).
	EmbeddingByteSize = EmbeddingDim * 4
	// MaxTasteClusters задает максимальное число положительных кластеров вкуса.
	MaxTasteClusters = 5
	// SchemaVersion текущая версия JSON-манифестов в Google Drive.
	SchemaVersion = 1
)

var (
	ErrTrackNotFound      = errors.New("domain: track not found")
	ErrInvalidEmbedding   = errors.New("domain: invalid embedding byte length or NaN values")
	ErrNoUncensoredSource = errors.New("domain: no candidate passed uncensored confidence threshold")
)

// SourceProviderType определяет источник получения аудиофайла.
type SourceProviderType string

const (
	ProviderHitmos     SourceProviderType = "hitmos"
	ProviderSoundCloud SourceProviderType = "soundcloud"
	ProviderYouTube    SourceProviderType = "youtube"
	ProviderLocal      SourceProviderType = "local"
)

// EventType определяет тип реакции пользователя на трек.
type EventType string

const (
	EventFullListen EventType = "full_listen"
	EventLike       EventType = "like"
	EventEarlySkip  EventType = "early_skip"
	EventDislike    EventType = "dislike"
)

// DefaultWeight возвращает базовый вес события согласно контракту.
func (e EventType) DefaultWeight() float64 {
	switch e {
	case EventFullListen:
		return 2.0
	case EventLike:
		return 1.0
	case EventEarlySkip:
		return -1.0
	case EventDislike:
		return -5.0
	default:
		return 0.0
	}
}

// GenerateTrackID создает детерминированный 16-символьный hex ID из артиста и названия.
func GenerateTrackID(artist, title string) string {
	normArtist := strings.ToLower(strings.TrimSpace(artist))
	normTitle := strings.ToLower(strings.TrimSpace(title))
	raw := normArtist + "::" + normTitle
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:])[:16]
}

// Embedding представляет 512-мерный вектор звучания трека.
type Embedding [EmbeddingDim]float32

// Normalize выполняет L2-нормализацию вектора на месте (приводит длину к 1.0).
func (v *Embedding) Normalize() {
	var sumSq float64
	for i := 0; i < EmbeddingDim; i++ {
		val := float64(v[i])
		sumSq += val * val
	}
	norm := math.Sqrt(sumSq)
	if norm < 1e-12 {
		return
	}
	invNorm := float32(1.0 / norm)
	for i := 0; i < EmbeddingDim; i++ {
		v[i] *= invNorm
	}
}

// CosineSimilarity вычисляет косинусное сходство двух L2-нормализованных векторов.
func (v *Embedding) CosineSimilarity(other *Embedding) float32 {
	var dot float32
	for i := 0; i < EmbeddingDim; i++ {
		dot += v[i] * other[i]
	}
	return dot
}

// ToBytes сериализует вектор в LittleEndian BLOB (2048 байт) для хранения в SQLite.
func (v *Embedding) ToBytes() []byte {
	buf := make([]byte, EmbeddingByteSize)
	for i := 0; i < EmbeddingDim; i++ {
		binary.LittleEndian.PutUint32(buf[i*4:(i+1)*4], math.Float32bits(v[i]))
	}
	return buf
}

// EmbeddingFromBytes десериализует 2048-байтный срез из SQLite обратно в Embedding.
func EmbeddingFromBytes(b []byte) (Embedding, error) {
	var v Embedding
	if len(b) != EmbeddingByteSize {
		return v, ErrInvalidEmbedding
	}
	for i := 0; i < EmbeddingDim; i++ {
		bits := binary.LittleEndian.Uint32(b[i*4 : (i+1)*4])
		val := math.Float32frombits(bits)
		if math.IsNaN(float64(val)) || math.IsInf(float64(val), 0) {
			return v, ErrInvalidEmbedding
		}
		v[i] = val
	}
	return v, nil
}

// Track описывает сохраненный в системе трек и его привязку к Google Drive.
type Track struct {
	ID                   string             `json:"id"`
	Title                string             `json:"title"`
	Artist               string             `json:"artist"`
	Album                string             `json:"album,omitempty"`
	DurationSec          int                `json:"duration_sec"`
	IsExplicit           bool               `json:"is_explicit"`
	UncensoredConfidence float64            `json:"uncensored_confidence"`
	SourceProvider       SourceProviderType `json:"source_provider"`
	SourceURL            string             `json:"source_url,omitempty"`
	GDriveFileID         string             `json:"gdrive_file_id"`
	GDriveCoverID        string             `json:"gdrive_cover_id,omitempty"`
	FileSizeBytes        int64              `json:"file_size_bytes,omitempty"`
	AddedAt              time.Time          `json:"added_at"`
}

// CatalogMetadata описывает эталонные метаданные трека из внешнего каталога (Deezer/iTunes/Last.fm).
type CatalogMetadata struct {
	ExternalID  string
	Title       string
	Artist      string
	Album       string
	DurationSec int
	IsExplicit  bool
	CoverURL    string
	PreviewURL  string // Ссылка на 30-секундное превью для расчета эмбеддинга без полного скачивания
	ReleaseDate time.Time
}

// AudioCandidate описывает найденный вариант аудиофайла в источнике до скачивания.
type AudioCandidate struct {
	Provider             SourceProviderType
	Title                string
	Artist               string
	DownloadURL          string
	WebpageURL           string
	DurationSec          int
	UploadedAt           *time.Time // Критично для проверки дампа до весны 2026 года
	HasExplicitMarker    bool
	HasUncensoredKeyword bool
	HasCensoredKeyword   bool
	UncensoredConfidence float64
}

// PlayEvent представляет запись о действии пользователя в плеере.
type PlayEvent struct {
	EventID     string    `json:"event_id"`
	DeviceID    string    `json:"device_id"`
	TrackID     string    `json:"track_id"`
	EventType   EventType `json:"event_type"`
	Weight      float64   `json:"weight"`
	ListenedSec int       `json:"listened_sec"`
	OccurredAt  time.Time `json:"occurred_at"`
}

// TasteCluster представляет один из центроидов вкуса пользователя (или анти-кластер дизлайков).
type TasteCluster struct {
	ClusterID  int       `json:"cluster_id"`
	IsNegative bool      `json:"is_negative"`
	Centroid   Embedding `json:"-"`
	TrackCount int       `json:"track_count"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Playlist описывает пользовательский или системный плейлист.
type Playlist struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	TrackIDs  []string  `json:"track_ids"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CatalogManifest — структура файла state/catalog_manifest.json на Google Drive.
type CatalogManifest struct {
	SchemaVersion int        `json:"schema_version"`
	GeneratedAt   time.Time  `json:"generated_at"`
	TotalTracks   int        `json:"total_tracks"`
	Tracks        []Track    `json:"tracks"`
	Playlists     []Playlist `json:"playlists"`
}

// DailyMixEntry — элемент сгенерированного плейлиста рекомендаций.
type DailyMixEntry struct {
	Position         int     `json:"position"`
	TrackID          string  `json:"track_id"`
	GDriveFileID     string  `json:"gdrive_file_id"`
	MatchedClusterID int     `json:"matched_cluster_id"`
	SimilarityScore  float32 `json:"similarity_score"`
	IsDiscovery      bool    `json:"is_discovery"`
	Reason           string  `json:"reason"`
}

// DailyMix — структура файла state/daily_mix.json на Google Drive.
type DailyMix struct {
	SchemaVersion int             `json:"schema_version"`
	MixID         string          `json:"mix_id"`
	GeneratedAt   time.Time       `json:"generated_at"`
	FamiliarRatio float64         `json:"familiar_ratio"`
	Entries       []DailyMixEntry `json:"entries"`
}

// WantedRequest — запрос с телефона на поиск и загрузку трека в облако.
type WantedRequest struct {
	RequestID         string    `json:"request_id"`
	DeviceID          string    `json:"device_id"`
	Artist            string    `json:"artist"`
	Title             string    `json:"title"`
	Album             string    `json:"album,omitempty"`
	RequireUncensored bool      `json:"require_uncensored"`
	RequestedAt       time.Time `json:"requested_at"`
}
