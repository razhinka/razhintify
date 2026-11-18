package subsonic

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"razhintify/internal/domain"
)

const (
	// SubsonicProtocolVersion is the Subsonic REST protocol version emulated.
	SubsonicProtocolVersion = "1.16.1"
	// ServerType is the server identifier returned in responses.
	ServerType = "razhintify"
	// DefaultServerVersion is the default version of razhintify subsonic server.
	DefaultServerVersion = "1.0.0"
)

// DriveStreamer allows streaming an audio track directly from Google Drive.
type DriveStreamer interface {
	StreamTrack(ctx context.Context, gdriveFileID string, w http.ResponseWriter, r *http.Request) error
}

// DriveStreamFunc is an adapter to allow the use of ordinary functions as DriveStreamer.
type DriveStreamFunc func(ctx context.Context, gdriveFileID string, w http.ResponseWriter, r *http.Request) error

// StreamTrack calls f(ctx, gdriveFileID, w, r).
func (f DriveStreamFunc) StreamTrack(ctx context.Context, gdriveFileID string, w http.ResponseWriter, r *http.Request) error {
	return f(ctx, gdriveFileID, w, r)
}

// Config holds configuration parameters for the Subsonic server.
type Config struct {
	AudioDir        string
	QueueDir        string
	DefaultDeviceID string
	Manifest        *domain.CatalogManifest
	DailyMix        *domain.DailyMix
	DriveStreamer   DriveStreamer
	DisableQueue    bool
	ServerVersion   string
	Store           domain.StorageRepository
	Catalog         domain.CatalogProvider
	Resolver        domain.UncensoredResolver
	Embedder        domain.VectorEmbedder
}

type Server struct {
	mu              sync.RWMutex
	manifest        *domain.CatalogManifest
	dailyMix        *domain.DailyMix
	tracks          map[string]domain.Track
	playlists       map[string]domain.Playlist
	audioDir        string
	queueDir        string
	defaultDeviceID string
	queueEnabled    bool
	driveStreamer   DriveStreamer
	queueMu         sync.Mutex
	serverVersion   string
	store           domain.StorageRepository
	catalog         domain.CatalogProvider
	resolver        domain.UncensoredResolver
	embedder        domain.VectorEmbedder
}

// NewServer creates a new Subsonic API server instance.
func NewServer(cfg Config) *Server {
	srvVer := cfg.ServerVersion
	if srvVer == "" {
		srvVer = DefaultServerVersion
	}
	devID := cfg.DefaultDeviceID
	if devID == "" {
		devID = "desktop"
	}

	s := &Server{
		audioDir:        cfg.AudioDir,
		queueDir:        cfg.QueueDir,
		defaultDeviceID: sanitizeDeviceID(devID),
		queueEnabled:    !cfg.DisableQueue,
		driveStreamer:   cfg.DriveStreamer,
		serverVersion:   srvVer,
		tracks:          make(map[string]domain.Track),
		playlists:       make(map[string]domain.Playlist),
		// new deps
		store:    cfg.Store,
		catalog:  cfg.Catalog,
		resolver: cfg.Resolver,
		embedder: cfg.Embedder,
	}

	if cfg.Manifest != nil {
		s.SetManifest(cfg.Manifest)
	}
	if cfg.DailyMix != nil {
		s.SetDailyMix(cfg.DailyMix)
	}

	return s
}

// SetManifest updates the cached CatalogManifest and rebuilds internal track and playlist lookup maps.
func (s *Server) SetManifest(manifest *domain.CatalogManifest) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.manifest = manifest
	s.tracks = make(map[string]domain.Track, len(manifest.Tracks))
	for _, t := range manifest.Tracks {
		s.tracks[t.ID] = t
	}
	s.playlists = make(map[string]domain.Playlist, len(manifest.Playlists))
	for _, pl := range manifest.Playlists {
		s.playlists[pl.ID] = pl
	}
}

// SetDailyMix updates the cached DailyMix recommendation playlist.
func (s *Server) SetDailyMix(mix *domain.DailyMix) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.dailyMix = mix
}

// AppendPlayEvent records a play event (e.g. full_listen, like, early_skip, dislike)
// in JSONL format to local queue file events_{device_id}.jsonl.
func (s *Server) AppendPlayEvent(event domain.PlayEvent) error {
	if !s.queueEnabled || s.queueDir == "" {
		return nil
	}
	if event.EventID == "" {
		event.EventID = uuid.NewString()
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	if event.Weight == 0 {
		event.Weight = event.EventType.DefaultWeight()
	}

	s.queueMu.Lock()
	defer s.queueMu.Unlock()

	if err := os.MkdirAll(s.queueDir, 0755); err != nil {
		return fmt.Errorf("failed to create queue dir: %w", err)
	}

	devID := sanitizeDeviceID(event.DeviceID)
	if devID == "" {
		devID = s.defaultDeviceID
	}
	event.DeviceID = devID

	filePath := filepath.Join(s.queueDir, fmt.Sprintf("events_%s.jsonl", devID))
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal play event: %w", err)
	}

	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open queue file: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("failed to write play event line: %w", err)
	}
	return nil
}

// ── JSON response types ──────────────────────────────────────────────────────

// ResponseEnvelope is the top-level JSON wrapper returned by all endpoints.
type ResponseEnvelope struct {
	Response SubsonicResponse `json:"subsonic-response"`
}

// SubsonicResponse is the inner response object.
type SubsonicResponse struct {
	Status                 string                  `json:"status"`
	Version                string                  `json:"version"`
	Type                   string                  `json:"type"`
	ServerVersion          string                  `json:"serverVersion,omitempty"`
	OpenSubsonic           bool                    `json:"openSubsonic"`
	Error                  *ErrorResponse          `json:"error,omitempty"`
	License                *License                `json:"license,omitempty"`
	User                   *User                   `json:"user,omitempty"`
	Users                  *UsersList              `json:"users,omitempty"`
	Playlists              *PlaylistsList          `json:"playlists,omitempty"`
	Playlist               *PlaylistDetail         `json:"playlist,omitempty"`
	RandomSongs            *RandomSongs            `json:"randomSongs,omitempty"`
	SearchResult3          *SearchResult3          `json:"searchResult3,omitempty"`
	MusicFolders           *MusicFolders           `json:"musicFolders,omitempty"`
	ScanStatus             *ScanStatus             `json:"scanStatus,omitempty"`
	Genres                 *GenresList             `json:"genres,omitempty"`
	Artists                *ArtistsList            `json:"artists,omitempty"`
	Indexes                *IndexesList            `json:"indexes,omitempty"`
	OpenSubsonicExtensions []OpenSubsonicExtension `json:"openSubsonicExtensions,omitempty"`
}

// User represents a Subsonic user and their permissions/roles.
type User struct {
	Username            string `json:"username"`
	Email               string `json:"email,omitempty"`
	ScrobblingEnabled   bool   `json:"scrobblingEnabled"`
	AdminRole           bool   `json:"adminRole"`
	SettingsRole        bool   `json:"settingsRole"`
	DownloadRole        bool   `json:"downloadRole"`
	UploadRole          bool   `json:"uploadRole"`
	PlaylistRole        bool   `json:"playlistRole"`
	CoverArtRole        bool   `json:"coverArtRole"`
	CommentRole         bool   `json:"commentRole"`
	PodcastRole         bool   `json:"podcastRole"`
	StreamRole          bool   `json:"streamRole"`
	JukeboxRole         bool   `json:"jukeboxRole"`
	ShareRole           bool   `json:"shareRole"`
	VideoConversionRole bool   `json:"videoConversionRole"`
	Folder              []int  `json:"folder,omitempty"`
}

// UsersList wraps a list of users.
type UsersList struct {
	User []User `json:"user"`
}

// ScanStatus represents the media library scan status.
type ScanStatus struct {
	Scanning bool  `json:"scanning"`
	Count    int64 `json:"count"`
}

// Genre represents a single musical genre.
type Genre struct {
	Value      string `json:"value"`
	SongCount  int    `json:"songCount"`
	AlbumCount int    `json:"albumCount"`
}

// GenresList wraps a list of genres.
type GenresList struct {
	Genre []Genre `json:"genre"`
}

// ArtistID3 represents an artist in ID3 views.
type ArtistID3 struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CoverArt   string `json:"coverArt,omitempty"`
	AlbumCount int    `json:"albumCount"`
}

// IndexItem groups artists under an index header (e.g. 'A', 'B', '#').
type IndexItem struct {
	Name   string      `json:"name"`
	Artist []ArtistID3 `json:"artist"`
}

// ArtistsList wraps an indexed artist directory.
type ArtistsList struct {
	IgnoredArticles string      `json:"ignoredArticles"`
	Index           []IndexItem `json:"index"`
}

// IndexesList wraps library indexes.
type IndexesList struct {
	LastModified    int64       `json:"lastModified"`
	IgnoredArticles string      `json:"ignoredArticles"`
	Index           []IndexItem `json:"index"`
}

// OpenSubsonicExtension describes an OpenSubsonic API extension.
type OpenSubsonicExtension struct {
	Name     string `json:"name"`
	Versions []int  `json:"versions"`
}

// ErrorResponse represents a Subsonic API error.
type ErrorResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// License is the license object returned by getLicense.
type License struct {
	Valid          bool   `json:"valid"`
	Email          string `json:"email"`
	LicenseExpires string `json:"licenseExpires"`
}

// PlaylistsList contains a list of playlist headers.
type PlaylistsList struct {
	Playlist []PlaylistHeader `json:"playlist"`
}

// PlaylistHeader is a summary of a playlist (no track entries).
type PlaylistHeader struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Comment   string `json:"comment,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Public    bool   `json:"public"`
	SongCount int    `json:"songCount"`
	Duration  int    `json:"duration"`
	Created   string `json:"created,omitempty"`
	Changed   string `json:"changed,omitempty"`
	CoverArt  string `json:"coverArt,omitempty"`
}

// PlaylistDetail is a full playlist including track entries.
type PlaylistDetail struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Comment   string      `json:"comment,omitempty"`
	Owner     string      `json:"owner,omitempty"`
	Public    bool        `json:"public"`
	SongCount int         `json:"songCount"`
	Duration  int         `json:"duration"`
	Created   string      `json:"created,omitempty"`
	Changed   string      `json:"changed,omitempty"`
	CoverArt  string      `json:"coverArt,omitempty"`
	Entry     []ChildSong `json:"entry"`
}

// ChildSong represents a single track in Subsonic API format.
type ChildSong struct {
	ID          string `json:"id"`
	Parent      string `json:"parent,omitempty"`
	IsDir       bool   `json:"isDir"`
	Title       string `json:"title"`
	Album       string `json:"album,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Track       int    `json:"track,omitempty"`
	CoverArt    string `json:"coverArt,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Suffix      string `json:"suffix,omitempty"`
	Duration    int    `json:"duration,omitempty"`
	BitRate     int    `json:"bitRate,omitempty"`
	Path        string `json:"path,omitempty"`
	Created     string `json:"created,omitempty"`
	Type        string `json:"type,omitempty"`
	IsVideo     bool   `json:"isVideo,omitempty"`
}

// RandomSongs wraps a list of random songs.
type RandomSongs struct {
	Song []ChildSong `json:"song"`
}

// SearchResult3 holds search results.
type SearchResult3 struct {
	Artist []Artist    `json:"artist"`
	Album  []Album     `json:"album"`
	Song   []ChildSong `json:"song"`
}

// Artist is a minimal artist object.
type Artist struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Album is a minimal album object.
type Album struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// MusicFolders wraps a list of music folders.
type MusicFolders struct {
	MusicFolder []MusicFolder `json:"musicFolder"`
}

// MusicFolder represents a single music library folder.
type MusicFolder struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// ── Helper methods ───────────────────────────────────────────────────────────

// writeJSON serialises resp into a Subsonic ResponseEnvelope and writes JSON.
func (s *Server) writeJSON(w http.ResponseWriter, resp SubsonicResponse) {
	resp.Version = SubsonicProtocolVersion
	resp.Type = ServerType
	resp.ServerVersion = s.serverVersion
	resp.OpenSubsonic = true
	env := ResponseEnvelope{Response: resp}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(env)
}

// writeError writes a failed Subsonic response with the given error code and message.
func (s *Server) writeError(w http.ResponseWriter, code int, msg string) {
	s.writeJSON(w, SubsonicResponse{
		Status: "failed",
		Error:  &ErrorResponse{Code: code, Message: msg},
	})
}

// getDeviceID extracts a sanitised device ID from the request's "c" (client) parameter.
func (s *Server) getDeviceID(r *http.Request) string {
	c := r.FormValue("c")
	if c == "" {
		return s.defaultDeviceID
	}
	return sanitizeDeviceID(c)
}

// sanitizeDeviceID replaces characters that are unsafe for filenames.
var reUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_\-]`)

func sanitizeDeviceID(id string) string {
	return reUnsafe.ReplaceAllString(id, "_")
}

// trackToChildSong converts a domain.Track to Subsonic ChildSong format.
func trackToChildSong(t domain.Track) ChildSong {
	created := ""
	if !t.AddedAt.IsZero() {
		created = t.AddedAt.Format(time.RFC3339)
	}
	return ChildSong{
		ID:          t.ID,
		IsDir:       false,
		Title:       t.Title,
		Album:       t.Album,
		Artist:      t.Artist,
		CoverArt:    t.GDriveCoverID,
		Size:        t.FileSizeBytes,
		ContentType: "audio/opus",
		Suffix:      "opus",
		Duration:    t.DurationSec,
		BitRate:     160,
		Path:        t.ID + ".opus",
		Created:     created,
		Type:        "music",
	}
}

// copyFile copies src to dst, creating dst if it does not exist.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// AppendWantedRequest writes a WantedRequest to wanted_{deviceID}.jsonl.
func (s *Server) AppendWantedRequest(req domain.WantedRequest) error {
	if !s.queueEnabled || s.queueDir == "" {
		return nil
	}
	if req.RequestID == "" {
		req.RequestID = uuid.NewString()
	}
	if req.RequestedAt.IsZero() {
		req.RequestedAt = time.Now().UTC()
	}
	devID := sanitizeDeviceID(req.DeviceID)
	if devID == "" {
		devID = s.defaultDeviceID
	}
	req.DeviceID = devID

	s.queueMu.Lock()
	defer s.queueMu.Unlock()

	if err := os.MkdirAll(s.queueDir, 0755); err != nil {
		return fmt.Errorf("failed to create queue dir: %w", err)
	}
	filePath := filepath.Join(s.queueDir, fmt.Sprintf("wanted_%s.jsonl", devID))
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal wanted request: %w", err)
	}
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open wanted queue file: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("failed to write wanted request: %w", err)
	}
	return nil
}

// ReadQueuedWantedRequests reads all wanted requests for a device from the queue file.
func (s *Server) ReadQueuedWantedRequests(deviceID string) ([]domain.WantedRequest, error) {
	devID := sanitizeDeviceID(deviceID)
	filePath := filepath.Join(s.queueDir, fmt.Sprintf("wanted_%s.jsonl", devID))
	f, err := os.Open(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var out []domain.WantedRequest
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req domain.WantedRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		out = append(out, req)
	}
	return out, sc.Err()
}

// ReadQueuedPlayEvents reads all play events for a device from the queue file.
func (s *Server) ReadQueuedPlayEvents(deviceID string) ([]domain.PlayEvent, error) {
	devID := sanitizeDeviceID(deviceID)
	filePath := filepath.Join(s.queueDir, fmt.Sprintf("events_%s.jsonl", devID))
	f, err := os.Open(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var out []domain.PlayEvent
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev domain.PlayEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, sc.Err()
}

