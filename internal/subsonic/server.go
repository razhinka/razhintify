package subsonic

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"razhintify/internal/domain"
)

// Config configures local directories and timeouts for the Subsonic API server.
type Config struct {
	AudioDir        string
	CoversDir       string
	TempDir         string
	DownloadTimeout time.Duration
	HTTPClient      *http.Client
}

type flightCall struct {
	done chan struct{}
	path string
	ext  domain.FileExt
	err  error
}

// Server implements a Subsonic-compatible HTTP API backed by StorageRepository and MediaResolver.
type Server struct {
	cfg      Config
	store    domain.StorageRepository
	resolver domain.MediaResolver
	cloud    domain.CloudSyncProvider
	httpCli  *http.Client

	mu         sync.RWMutex
	candidates map[string]domain.AudioCandidate

	flightMu sync.Mutex
	flights  map[string]*flightCall
}

// NewServer creates a new Subsonic API server and ensures required cache directories exist.
func NewServer(cfg Config, store domain.StorageRepository, resolver domain.MediaResolver, cloud domain.CloudSyncProvider) (*Server, error) {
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
			return nil, fmt.Errorf("subsonic: mkdir %s: %w", dir, err)
		}
	}

	httpCli := cfg.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 20 * time.Second}
	}

	return &Server{
		cfg:        cfg,
		store:      store,
		resolver:   resolver,
		cloud:      cloud,
		httpCli:    httpCli,
		candidates: make(map[string]domain.AudioCandidate),
		flights:    make(map[string]*flightCall),
	}, nil
}

// UpsertCandidate stores a temporary external search candidate keyed by its src_ ID.
func (s *Server) UpsertCandidate(srcID string, cand domain.AudioCandidate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.candidates[srcID] = cand
}

func (s *Server) getCandidate(id string) (domain.AudioCandidate, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cand, ok := s.candidates[id]
	return cand, ok
}

func (s *Server) resolveCanonicalID(id string) string {
	if !strings.HasPrefix(id, "src_") {
		return id
	}
	if cand, ok := s.getCandidate(id); ok {
		return domain.GenerateTrackID(cand.Artist, cand.Title)
	}
	return id
}

// doSingleFlight ensures only one concurrent download/fetch runs per canonical track ID.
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

	s.flightMu.Lock()
	delete(s.flights, key)
	close(call.done)
	s.flightMu.Unlock()

	return call.path, call.ext, call.err
}

// ServeHTTP dispatches Subsonic REST requests under /rest/*.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Range")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if err := r.ParseForm(); err != nil {
		s.writeError(w, r, 10, "invalid request parameters")
		return
	}

	endpoint := strings.TrimPrefix(r.URL.Path, "/rest/")
	endpoint = strings.TrimSuffix(endpoint, ".view")
	endpoint = strings.Trim(endpoint, "/")

	switch endpoint {
	case "getAlbum", "getAlbumList", "getAlbumList2", "getStarred", "getStarred2", "stream", "download", "star", "unstar", "getCoverArt", "search3":
		log.Printf("[Subsonic] %s %s?%s", r.Method, endpoint, r.URL.RawQuery)
	}

	switch endpoint {
	case "ping":
		s.writeOK(w, r, SubsonicResponse{})
	case "getOpenSubsonicExtensions":
		s.writeOK(w, r, SubsonicResponse{OpenSubsonicExtensions: []OpenSubsonicExtension{}})
	case "getLicense":
		s.writeOK(w, r, SubsonicResponse{License: &License{Valid: true}})
	case "getUser":
		s.handleGetUser(w, r)
	case "getMusicFolders":
		s.handleGetMusicFolders(w, r)
	case "getIndexes":
		s.handleGetIndexes(w, r)
	case "getMusicDirectory":
		s.handleGetMusicDirectory(w, r)
	case "getArtists":
		s.handleGetArtists(w, r)
	case "getArtist":
		s.handleGetArtist(w, r)
	case "getAlbum":
		s.handleGetAlbum(w, r)
	case "getAlbumList":
		s.handleGetAlbumList(w, r)
	case "getAlbumList2":
		s.handleGetAlbumList2(w, r)
	case "getSong":
		s.handleGetSong(w, r)
	case "search3":
		s.handleSearch3(w, r)
	case "stream", "download":
		s.handleStream(w, r)
	case "getCoverArt":
		s.handleGetCoverArt(w, r)
	case "star":
		s.handleStar(w, r, true)
	case "unstar":
		s.handleStar(w, r, false)
	case "getStarred":
		s.handleGetStarred(w, r)
	case "getStarred2":
		s.handleGetStarred2(w, r)
	case "getPlaylists":
		s.handleGetPlaylists(w, r)
	case "getPlaylist":
		s.handleGetPlaylist(w, r)
	case "createPlaylist":
		s.handleCreatePlaylist(w, r)
	case "updatePlaylist":
		s.handleUpdatePlaylist(w, r)
	case "deletePlaylist":
		s.handleDeletePlaylist(w, r)
	case "scrobble":
		s.handleScrobble(w, r)
	default:
		s.writeError(w, r, 0, fmt.Sprintf("unsupported endpoint: %s", endpoint))
	}
}

func (s *Server) writeOK(w http.ResponseWriter, r *http.Request, resp SubsonicResponse) {
	resp.Status = "ok"
	resp.Version = apiVersion
	resp.Type = "razhintify"
	resp.ServerVersion = "3.0.0"
	resp.OpenSubsonic = true
	s.writePayload(w, r, resp)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, code int, msg string) {
	resp := SubsonicResponse{
		Status:        "failed",
		Version:       apiVersion,
		Type:          "razhintify",
		ServerVersion: "3.0.0",
		OpenSubsonic:  true,
		Error: &SubsonicError{
			Code:    code,
			Message: msg,
		},
	}
	s.writePayload(w, r, resp)
}

func (s *Server) writePayload(w http.ResponseWriter, r *http.Request, resp SubsonicResponse) {
	format := strings.ToLower(strings.TrimSpace(r.FormValue("f")))
	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(ResponseEnvelope{SubsonicResponse: resp})
	case "jsonp":
		cb := strings.TrimSpace(r.FormValue("callback"))
		if cb == "" {
			cb = "callback"
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		b, err := json.Marshal(ResponseEnvelope{SubsonicResponse: resp})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, "%s(%s);", cb, string(b))
	default:
		// Standard Subsonic defaults to XML when f is omitted or "xml".
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).Encode(resp)
	}
}

func (s *Server) ctx(r *http.Request) context.Context {
	return r.Context()
}
