package domain

import (
	"context"
	"io"
	"time"
)

// StorageRepository defines persistence for the global catalog, device cache, playlists, and play events.
type StorageRepository interface {
	UpsertTrack(ctx context.Context, track Track) error
	GetTrackByID(ctx context.Context, trackID string) (*Track, error)
	ListAllTracks(ctx context.Context) ([]Track, error)
	ListUnsyncedStarredTracks(ctx context.Context) ([]Track, error)
	DeleteTrack(ctx context.Context, trackID string) error

	SetTrackStarred(ctx context.Context, trackID string, starred bool) error
	ListStarredTracks(ctx context.Context) ([]Track, error)
	SetAlbumStarred(ctx context.Context, albumID string, starred bool) error
	ListStarredAlbums(ctx context.Context) (map[string]time.Time, error)

	UpsertLocalCache(ctx context.Context, entry LocalCacheEntry) error
	TouchLocalCache(ctx context.Context, trackID string) error
	GetLocalCache(ctx context.Context, trackID string) (*LocalCacheEntry, error)
	EvictLRUCache(ctx context.Context, maxBytes int64) (removedPaths []string, err error)

	UpsertPlaylist(ctx context.Context, playlist Playlist) error
	ListPlaylists(ctx context.Context) ([]Playlist, error)
	DeletePlaylist(ctx context.Context, playlistID string) error

	InsertPlayEvents(ctx context.Context, events []PlayEvent) (int, error)
	ListPlayEventsSince(ctx context.Context, sinceUnix int64) ([]PlayEvent, error)
}

// ArtistExceptionRepository manages user-defined protected artist names that must not be split.
type ArtistExceptionRepository interface {
	ListArtistExceptions(ctx context.Context) ([]string, error)
	AddArtistException(ctx context.Context, name string) error
	DeleteArtistException(ctx context.Context, name string) error
}

// MediaResolver searches external sources and fetches original audio without re-encoding.
type MediaResolver interface {
	Search(ctx context.Context, query string) ([]AudioCandidate, error)
	FetchOriginal(ctx context.Context, cand AudioCandidate, destDir string) (filePath string, ext FileExt, err error)
}

// CloudSyncProvider synchronizes library artifacts and queues with remote storage (e.g. Google Drive).
type CloudSyncProvider interface {
	EnsureFolderStructure(ctx context.Context) error
	UploadTrackAudio(ctx context.Context, trackID string, localPath string, ext FileExt) (fileID string, sizeBytes int64, err error)
	UploadCoverImage(ctx context.Context, trackID string, r io.Reader) (coverID string, err error)
	DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error)
	PublishCatalogManifest(ctx context.Context, manifest CatalogManifest) error
	PullAndAckPlayEvents(ctx context.Context) ([]PlayEvent, error)
}
