package subsonic

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
}

// Server implements http.Handler emulating Subsonic REST API.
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

// AppendWantedRequest appends a download request for an uncensored track to wanted_{device_id}.jsonl.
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

	s.queueMu.Lock()
	defer s.queueMu.Unlock()

	if err := os.MkdirAll(s.queueDir, 0755); err != nil {
		return fmt.Errorf("failed to create queue dir: %w", err)
	}

	devID := sanitizeDeviceID(req.DeviceID)
	if devID == "" {
		devID = s.defaultDeviceID
	}
	req.DeviceID = devID

	filePath := filepath.Join(s.queueDir, fmt.Sprintf("wanted_%s.jsonl", devID))
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal wanted request: %w", err)
	}

	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open wanted file: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("failed to write wanted request line: %w", err)
	}
	return nil
}

// ReadQueuedPlayEvents reads all events from events_{device_id}.jsonl.
func (s *Server) ReadQueuedPlayEvents(deviceID string) ([]domain.PlayEvent, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()

	devID := sanitizeDeviceID(deviceID)
	if devID == "" {
		devID = s.defaultDeviceID
	}
	filePath := filepath.Join(s.queueDir, fmt.Sprintf("events_%s.jsonl", devID))
	f, err := os.Open(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var events []domain.PlayEvent
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev domain.PlayEvent
		if err := json.Unmarshal([]byte(line), &ev); err == nil {
			events = append(events, ev)
		}
	}
	return events, scanner.Err()
}

// ReadQueuedWantedRequests reads all wanted requests from wanted_{device_id}.jsonl.
func (s *Server) ReadQueuedWantedRequests(deviceID string) ([]domain.WantedRequest, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()

	devID := sanitizeDeviceID(deviceID)
	if devID == "" {
		devID = s.defaultDeviceID
	}
	filePath := filepath.Join(s.queueDir, fmt.Sprintf("wanted_%s.jsonl", devID))
	f, err := os.Open(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var requests []domain.WantedRequest
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req domain.WantedRequest
		if err := json.Unmarshal([]byte(line), &req); err == nil {
			requests = append(requests, req)
		}
	}
	return requests, scanner.Err()
}

// getDeviceID extracts the device ID from the request or falls back to server default.
func (s *Server) getDeviceID(r *http.Request) string {
	if d := r.FormValue("device_id"); d != "" {
		return sanitizeDeviceID(d)
	}
	if d := r.FormValue("deviceId"); d != "" {
		return sanitizeDeviceID(d)
	}
	if c := r.FormValue("c"); c != "" {
		return sanitizeDeviceID(c)
	}
	return s.defaultDeviceID
}

// sanitizeDeviceID cleans a device ID string to be safe for filenames.
func sanitizeDeviceID(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return ""
	}
	var sb strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			sb.WriteRune(r)
		} else {
			sb.WriteRune('_')
		}
	}
	return sb.String()
}

// trackToChildSong converts a domain.Track to a Subsonic ChildSong DTO.
func trackToChildSong(t domain.Track) ChildSong {
	cover := t.GDriveCoverID
	if cover == "" {
		cover = t.ID
	}
	addedStr := ""
	if !t.AddedAt.IsZero() {
		addedStr = t.AddedAt.Format(time.RFC3339)
	}
	return ChildSong{
		ID:          t.ID,
		Parent:      t.Album,
		IsDir:       false,
		Title:       t.Title,
		Album:       t.Album,
		Artist:      t.Artist,
		CoverArt:    cover,
		Size:        t.FileSizeBytes,
		ContentType: "audio/opus",
		Suffix:      "opus",
		Duration:    t.DurationSec,
		BitRate:     160,
		Path:        t.ID + ".opus",
		Created:     addedStr,
		Type:        "music",
		IsVideo:     false,
	}
}

// Subsonic JSON Envelope Types

// ResponseEnvelope represents the root JSON object returned by Subsonic API.
type ResponseEnvelope struct {
	Response SubsonicResponse `json:"subsonic-response"`
}

// SubsonicResponse represents the "subsonic-response" object.
type SubsonicResponse struct {
	Status        string          `json:"status"`
	Version       string          `json:"version"`
	Type          string          `json:"type,omitempty"`
	ServerVersion string          `json:"serverVersion,omitempty"`
	OpenSubsonic  bool            `json:"openSubsonic,omitempty"`
	Error         *SubsonicError  `json:"error,omitempty"`
	License       *License        `json:"license,omitempty"`
	Playlists     *PlaylistsList  `json:"playlists,omitempty"`
	Playlist      *PlaylistDetail `json:"playlist,omitempty"`
	RandomSongs   *RandomSongs    `json:"randomSongs,omitempty"`
	SearchResult3 *SearchResult3  `json:"searchResult3,omitempty"`
	MusicFolders  *MusicFolders   `json:"musicFolders,omitempty"`
}

// SubsonicError holds error details for failed responses.
type SubsonicError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// License holds license response info.
type License struct {
	Valid          bool   `json:"valid"`
	Email          string `json:"email,omitempty"`
	LicenseExpires string `json:"licenseExpires,omitempty"`
}

// PlaylistsList contains a list of playlist summaries.
type PlaylistsList struct {
	Playlist []PlaylistHeader `json:"playlist"`
}

// PlaylistHeader summarizes a playlist in getPlaylists.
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

// PlaylistDetail contains full playlist details with track entries.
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

// ChildSong represents a song in Subsonic responses.
type ChildSong struct {
	ID          string `json:"id"`
	Parent      string `json:"parent,omitempty"`
	IsDir       bool   `json:"isDir"`
	Title       string `json:"title"`
	Album       string `json:"album,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Track       int    `json:"track,omitempty"`
	Year        int    `json:"year,omitempty"`
	Genre       string `json:"genre,omitempty"`
	CoverArt    string `json:"coverArt,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Suffix      string `json:"suffix,omitempty"`
	Duration    int    `json:"duration"`
	BitRate     int    `json:"bitRate,omitempty"`
	Path        string `json:"path,omitempty"`
	PlayCount   int64  `json:"playCount,omitempty"`
	Created     string `json:"created,omitempty"`
	Starred     string `json:"starred,omitempty"`
	Type        string `json:"type,omitempty"`
	IsVideo     bool   `json:"isVideo"`
}

// RandomSongs holds the response for getRandomSongs.
type RandomSongs struct {
	Song []ChildSong `json:"song"`
}

// SearchResult3 holds the response for search3.
type SearchResult3 struct {
	Song   []ChildSong `json:"song"`
	Artist []Artist    `json:"artist,omitempty"`
	Album  []Album     `json:"album,omitempty"`
}

// Artist represents artist in search3 response.
type Artist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CoverArt  string `json:"coverArt,omitempty"`
	AlbumCount int   `json:"albumCount,omitempty"`
}

// Album represents album in search3 response.
type Album struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Artist    string `json:"artist,omitempty"`
	ArtistID  string `json:"artistId,omitempty"`
	CoverArt  string `json:"coverArt,omitempty"`
	SongCount int    `json:"songCount,omitempty"`
	Duration  int    `json:"duration,omitempty"`
	Created   string `json:"created,omitempty"`
}

// MusicFolders represents music folders list.
type MusicFolders struct {
	MusicFolder []MusicFolder `json:"musicFolder"`
}

// MusicFolder represents a single music folder.
type MusicFolder struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// writeJSON writes the Subsonic JSON envelope response to w.
func (s *Server) writeJSON(w http.ResponseWriter, resp SubsonicResponse) {
	if resp.Version == "" {
		resp.Version = SubsonicProtocolVersion
	}
	if resp.Type == "" {
		resp.Type = ServerType
	}
	if resp.ServerVersion == "" {
		resp.ServerVersion = s.serverVersion
	}
	resp.OpenSubsonic = true

	wrapper := ResponseEnvelope{
		Response: resp,
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_ = json.NewEncoder(w).Encode(wrapper)
}

// writeError writes a Subsonic error response in JSON format.
func (s *Server) writeError(w http.ResponseWriter, code int, message string) {
	s.writeJSON(w, SubsonicResponse{
		Status: "failed",
		Error: &SubsonicError{
			Code:    code,
			Message: message,
		},
	})
}
