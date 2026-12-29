package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const SchemaVersion = 3

var ErrTrackNotFound = errors.New("domain: track not found")

// SourceType identifies where a track originated.
type SourceType string

const (
	SourceManual     SourceType = "manual"
	SourceTelegram   SourceType = "telegram"
	SourceYouTube    SourceType = "youtube"
	SourceHitmos     SourceType = "hitmos"
	SourceDeezer     SourceType = "deezer"
	SourceSoundCloud SourceType = "soundcloud"
)

// FileExt represents original audio container formats stored without re-encoding.
type FileExt string

const (
	ExtFLAC FileExt = "flac"
	ExtMP3  FileExt = "mp3"
	ExtM4A  FileExt = "m4a"
	ExtOPUS FileExt = "opus"
	ExtOGG  FileExt = "ogg"
	ExtWAV  FileExt = "wav"
)

// MimeType returns the standard audio MIME type for the given extension.
func (e FileExt) MimeType() string {
	switch strings.ToLower(string(e)) {
	case "flac":
		return "audio/flac"
	case "mp3":
		return "audio/mpeg"
	case "m4a":
		return "audio/mp4"
	case "opus":
		return "audio/opus"
	case "ogg":
		return "audio/ogg"
	case "wav":
		return "audio/wav"
	default:
		return "application/octet-stream"
	}
}

// NormalizeExt normalizes an extension with or without leading dot.
func NormalizeExt(raw string) FileExt {
	ext := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, ".")))
	switch ext {
	case "flac":
		return ExtFLAC
	case "mp3":
		return ExtMP3
	case "m4a", "mp4", "aac":
		return ExtM4A
	case "opus":
		return ExtOPUS
	case "ogg":
		return ExtOGG
	case "wav":
		return ExtWAV
	default:
		return FileExt(ext)
	}
}

// EventType describes user playback and curation actions.
type EventType string

const (
	EventFullListen EventType = "full_listen"
	EventLike       EventType = "like"
	EventEarlySkip  EventType = "early_skip"
	EventDislike    EventType = "dislike"
)

func (e EventType) DefaultWeight() float64 {
	switch e {
	case EventLike:
		return 1.5
	case EventFullListen:
		return 2.0
	case EventEarlySkip:
		return -1.0
	case EventDislike:
		return -5.0
	default:
		return 0
	}
}

// Track is the canonical metadata record in the global library index.
type Track struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Artist        string     `json:"artist"`
	Artists       []string   `json:"artists,omitempty"`
	AlbumArtist   string     `json:"album_artist,omitempty"`
	Album         string     `json:"album,omitempty"`
	Genre         string     `json:"genre,omitempty"`
	Year          int        `json:"year,omitempty"`
	TrackNumber   int        `json:"track_number,omitempty"`
	DurationSec   int        `json:"duration_sec,omitempty"`
	FileExt       FileExt    `json:"file_ext"`
	MimeType      string     `json:"mime_type"`
	FileSizeBytes int64      `json:"file_size_bytes,omitempty"`
	SourceType    SourceType `json:"source_type"`
	SourceURL     string     `json:"source_url,omitempty"`
	CoverURL      string     `json:"cover_url,omitempty"`
	GDriveFileID  string     `json:"gdrive_file_id,omitempty"`
	GDriveCoverID string     `json:"gdrive_cover_id,omitempty"`
	IsStarred bool      `json:"is_starred"`
	StarredAt time.Time `json:"starred_at,omitempty"`
	AddedAt       time.Time  `json:"added_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// LocalCacheEntry represents a file cached on the current device's local disk.
type LocalCacheEntry struct {
	TrackID        string    `json:"track_id"`
	LocalPath      string    `json:"local_path"`
	SizeBytes      int64     `json:"size_bytes"`
	LastAccessedAt time.Time `json:"last_accessed_at"`
	IsPinned       bool      `json:"is_pinned"`
}

// Playlist represents a user-curated ordered list of tracks.
type Playlist struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Comment   string    `json:"comment,omitempty"`
	TrackIDs  []string  `json:"track_ids"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PlayEvent represents a playback event for future recommendation analysis.
type PlayEvent struct {
	EventID     string    `json:"event_id"`
	DeviceID    string    `json:"device_id"`
	TrackID     string    `json:"track_id"`
	EventType   EventType `json:"event_type"`
	Weight      float64   `json:"weight"`
	ListenedSec int       `json:"listened_sec"`
	OccurredAt  time.Time `json:"occurred_at"`
}

// AudioCandidate represents a search result from an external provider before ingest.
type AudioCandidate struct {
	Provider     SourceType `json:"provider"`
	Title        string     `json:"title"`
	Artist       string     `json:"artist"`
	Album        string     `json:"album,omitempty"`
	DurationSec  int        `json:"duration_sec,omitempty"`
	WebpageURL   string     `json:"webpage_url,omitempty"`
	DownloadURL  string     `json:"download_url,omitempty"`
	ThumbnailURL string     `json:"thumbnail_url,omitempty"`
}

// CatalogManifest is published to Google Drive as a portable library snapshot.
type CatalogManifest struct {
	SchemaVersion int        `json:"schema_version"`
	GeneratedAt   time.Time  `json:"generated_at"`
	TotalTracks   int        `json:"total_tracks"`
	Tracks        []Track    `json:"tracks"`
	Playlists     []Playlist `json:"playlists"`
}

// GenerateTrackID produces a deterministic 16-hex ID from artist and title.
func GenerateTrackID(artist, title string) string {
	normArtist := strings.ToLower(strings.TrimSpace(artist))
	normTitle := strings.ToLower(strings.TrimSpace(title))
	sum := sha256.Sum256([]byte(normArtist + "::" + normTitle))
	return hex.EncodeToString(sum[:8])
}
