package admin

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"razhintify/internal/domain"
)

const defaultHydrateDelay = 1 * time.Second

// Config configures local storage paths and timeouts for the Web Library Studio server.
type Config struct {
	AudioDir        string
	CoversDir       string
	TempDir         string
	DownloadTimeout time.Duration
	MaxCacheBytes   int64
	HydrateDelay    time.Duration
}

// Server serves the Web Library Studio UI and REST API on :4041.
type Server struct {
	cfg          Config
	store        domain.StorageRepository
	resolver     domain.MediaResolver
	cloud        domain.CloudSyncProvider
	mux          *http.ServeMux
	hydrateMu    sync.Mutex
	hydrate      hydrateState
	folderPicker func(ctx context.Context, initialDir string) (string, error)
}

// NewServer creates a new Web Library Studio server and ensures required directories exist.
func NewServer(cfg Config, store domain.StorageRepository, resolver domain.MediaResolver, cloud domain.CloudSyncProvider) (*Server, error) {
	if store == nil {
		return nil, fmt.Errorf("admin: store repository is required")
	}
	if cfg.AudioDir == "" {
		cfg.AudioDir = filepath.Join("cache", "audio")
	}
	if cfg.CoversDir == "" {
		cfg.CoversDir = filepath.Join("cache", "covers")
	}
	if cfg.TempDir == "" {
		cfg.TempDir = filepath.Join("cache", "tmp")
	}
	if cfg.DownloadTimeout <= 0 {
		cfg.DownloadTimeout = 90 * time.Second
	}
	if cfg.HydrateDelay <= 0 {
		cfg.HydrateDelay = defaultHydrateDelay
	}

	for _, dir := range []string{cfg.AudioDir, cfg.CoversDir, cfg.TempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("admin: mkdir %s: %w", dir, err)
		}
	}

	s := &Server{
		cfg:          cfg,
		store:        store,
		resolver:     resolver,
		cloud:        cloud,
		mux:          http.NewServeMux(),
		folderPicker: pickLocalFolder,
	}
	s.registerRoutes()
	return s, nil
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.HandleFunc("GET /api/tracks", s.handleListTracks)
	s.mux.HandleFunc("GET /api/search", s.handleSearch)
	s.mux.HandleFunc("POST /api/library/add-virtual", s.handleAddVirtual)
	s.mux.HandleFunc("POST /api/import/url", s.handleImportURL)
	s.mux.HandleFunc("POST /api/import/file", s.handleImportFile)
	s.mux.HandleFunc("POST /api/import/zip", s.handleImportZip)
	s.mux.HandleFunc("POST /api/import/folder", s.handleImportFolder)
	s.mux.HandleFunc("POST /api/fs/pick-folder", s.handlePickFolder)
	s.mux.HandleFunc("POST /api/import/spotify", s.handleImportSpotify)
	s.mux.HandleFunc("PATCH /api/tracks/{id}", s.handlePatchTrack)
	s.mux.HandleFunc("POST /api/tracks/reorder", s.handleReorderTracks)
	s.mux.HandleFunc("GET /api/tracks/{id}/cover", s.handleGetTrackCover)
	s.mux.HandleFunc("POST /api/tracks/{id}/cover", s.handleUploadTrackCover)
	s.mux.HandleFunc("POST /api/tracks/{id}/audio", s.handleHotSwapAudio)
	s.mux.HandleFunc("DELETE /api/tracks/{id}", s.handleDeleteTrack)
	s.mux.HandleFunc("GET /api/albums/starred", s.handleListStarredAlbums)
	s.mux.HandleFunc("POST /api/albums/star", s.handleSetAlbumStarred)
	s.mux.HandleFunc("POST /api/albums/rename", s.handleRenameAlbum)
	s.mux.HandleFunc("POST /api/albums/cover", s.handleUploadAlbumCover)
	s.mux.HandleFunc("POST /api/albums/strip-prefix", s.handleStripTitlePrefix)
	s.mux.HandleFunc("GET /api/albums/discover", s.handleDiscoverAlbums)
	s.mux.HandleFunc("GET /api/albums/discover/{provider}/{id}", s.handleDiscoverAlbumDetails)
	s.mux.HandleFunc("POST /api/albums/import-catalog", s.handleImportCatalogAlbum)
	s.mux.HandleFunc("POST /api/albums/inspect-youtube", s.handleInspectYouTubeAlbum)
	s.mux.HandleFunc("POST /api/albums/import-youtube", s.handleImportYouTubeAlbum)
	s.mux.HandleFunc("GET /api/playlists", s.handleListPlaylists)
	s.mux.HandleFunc("POST /api/playlists", s.handleUpsertPlaylist)
	s.mux.HandleFunc("DELETE /api/playlists/{id}", s.handleDeletePlaylist)
	s.mux.HandleFunc("GET /api/playlists/{id}/cover", s.handleGetPlaylistCover)
	s.mux.HandleFunc("POST /api/playlists/{id}/cover", s.handleUploadPlaylistCover)
	s.mux.HandleFunc("POST /api/playlists/{id}/tracks", s.handleAddPlaylistTracks)
	s.mux.HandleFunc("POST /api/playlists/{id}/reorder", s.handleReorderPlaylistTracks)
	s.mux.HandleFunc("POST /api/hydrate", s.handleStartHydrate)
	s.mux.HandleFunc("GET /api/hydrate/status", s.handleHydrateStatus)
	s.mux.HandleFunc("POST /api/hydrate/cancel", s.handleCancelHydrate)
	s.mux.HandleFunc("GET /api/artist-exceptions", s.handleListArtistExceptions)
	s.mux.HandleFunc("POST /api/artist-exceptions", s.handleAddArtistException)
	s.mux.HandleFunc("DELETE /api/artist-exceptions", s.handleDeleteArtistException)
}

// ServeHTTP applies CORS headers and dispatches requests through the Go 1.22+ ServeMux.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	s.mux.ServeHTTP(w, r)
}
