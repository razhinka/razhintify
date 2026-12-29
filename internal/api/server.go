package api

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"razhintify/internal/domain"
)

// Config configures local storage paths, optional auth, and timeouts for REST API v1.
type Config struct {
	AudioDir        string
	CoversDir       string
	TempDir         string
	APIToken        string
	DownloadTimeout time.Duration
	HTTPClient      *http.Client
}

type flightCall struct {
	done chan struct{}
	path string
	ext  domain.FileExt
	err  error
}

// Server serves Razhintify's native REST HTTP/JSON API v1.
type Server struct {
	cfg      Config
	store    domain.StorageRepository
	resolver domain.MediaResolver
	cloud    domain.CloudSyncProvider
	httpCli  *http.Client
	mux      *http.ServeMux

	flightMu sync.Mutex
	flights  map[string]*flightCall
}

// NewServer creates a new REST API v1 server and ensures required cache directories exist.
func NewServer(cfg Config, store domain.StorageRepository, resolver domain.MediaResolver, cloud domain.CloudSyncProvider) (*Server, error) {
	if store == nil {
		return nil, fmt.Errorf("api: store repository is required")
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
	for _, dir := range []string{cfg.AudioDir, cfg.CoversDir, cfg.TempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("api: mkdir %s: %w", dir, err)
		}
	}

	httpCli := cfg.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 20 * time.Second}
	}

	s := &Server{
		cfg:      cfg,
		store:    store,
		resolver: resolver,
		cloud:    cloud,
		httpCli:  httpCli,
		mux:      http.NewServeMux(),
		flights:  make(map[string]*flightCall),
	}
	s.registerRoutes()
	return s, nil
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /{$}", s.handlePlayerUI)
	s.mux.HandleFunc("GET /manifest.json", s.handleManifest)
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	s.mux.HandleFunc("GET /api/v1/tracks", s.handleListTracks)
	s.mux.HandleFunc("GET /api/v1/tracks/{id}", s.handleGetTrack)
	s.mux.HandleFunc("POST /api/v1/tracks/{id}/star", s.handleStarTrack(true))
	s.mux.HandleFunc("DELETE /api/v1/tracks/{id}/star", s.handleStarTrack(false))
	s.mux.HandleFunc("GET /api/v1/tracks/{id}/stream", s.handleStreamTrack)
	s.mux.HandleFunc("GET /api/v1/tracks/{id}/cover", s.handleGetTrackCover)

	s.mux.HandleFunc("GET /api/v1/artists", s.handleListArtists)
	s.mux.HandleFunc("GET /api/v1/artists/{id}", s.handleGetArtist)
	s.mux.HandleFunc("GET /api/v1/artists/{id}/tracks", s.handleGetArtistTracks)

	s.mux.HandleFunc("GET /api/v1/albums", s.handleListAlbums)
	s.mux.HandleFunc("GET /api/v1/albums/{id}", s.handleGetAlbum)
	s.mux.HandleFunc("POST /api/v1/albums/{id}/star", s.handleStarAlbum(true))
	s.mux.HandleFunc("DELETE /api/v1/albums/{id}/star", s.handleStarAlbum(false))

	s.mux.HandleFunc("GET /api/v1/playlists", s.handleListPlaylists)
	s.mux.HandleFunc("POST /api/v1/playlists", s.handleUpsertPlaylist)
	s.mux.HandleFunc("GET /api/v1/playlists/{id}", s.handleGetPlaylist)
	s.mux.HandleFunc("DELETE /api/v1/playlists/{id}", s.handleDeletePlaylist)
	s.mux.HandleFunc("POST /api/v1/playlists/{id}/tracks", s.handleAddPlaylistTracks)
	s.mux.HandleFunc("DELETE /api/v1/playlists/{id}/tracks/{trackId}", s.handleRemovePlaylistTrack)
	s.mux.HandleFunc("GET /api/v1/playlists/{id}/cover", s.handleGetPlaylistCover)

	s.mux.HandleFunc("GET /api/v1/search", s.handleSearch)
	s.mux.HandleFunc("POST /api/v1/events", s.handlePostEvent)
}

// ServeHTTP applies CORS headers, optional token auth, and dispatches requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Range")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Accept-Ranges, Content-Length")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if s.cfg.APIToken != "" && r.URL.Path != "/api/v1/health" && r.URL.Path != "/" && r.URL.Path != "/manifest.json" {
		if !s.authorize(r) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}

	s.mux.ServeHTTP(w, r)
}

func (s *Server) authorize(r *http.Request) bool {
	expected := []byte(s.cfg.APIToken)
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		tok := strings.TrimSpace(auth[7:])
		if subtle.ConstantTimeCompare([]byte(tok), expected) == 1 {
			return true
		}
	}
	if qTok := strings.TrimSpace(r.URL.Query().Get("token")); qTok != "" {
		if subtle.ConstantTimeCompare([]byte(qTok), expected) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) doSingleFlight(key string, fn func() (string, domain.FileExt, error)) (string, domain.FileExt, error) {
	s.flightMu.Lock()
	if call, ok := s.flights[key]; ok {
		s.flightMu.Unlock()
		<-call.done
		return call.path, call.ext, call.err
	}
	call := &flightCall{done: make(chan struct{})}
	s.flights[key] = call
	s.flightMu.Unlock()

	call.path, call.ext, call.err = fn()
	close(call.done)

	s.flightMu.Lock()
	delete(s.flights, key)
	s.flightMu.Unlock()
	return call.path, call.ext, call.err
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
