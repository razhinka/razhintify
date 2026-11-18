package subsonic

import (
	"encoding/base64"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"razhintify/internal/domain"
)

// ServeHTTP handles Subsonic REST API requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Enable CORS for all responses (needed for Feishin and web clients)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, HEAD")
	w.Header().Set("Access-Control-Allow-Headers", "*")

	// Support CORS preflight
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	_ = r.ParseForm()

	endpoint := parseEndpoint(r.URL.Path)

	switch endpoint {
	case "ping":
		s.handlePing(w, r)
	case "getLicense":
		s.handleGetLicense(w, r)
	case "getUser":
		s.handleGetUser(w, r)
	case "getUsers":
		s.handleGetUsers(w, r)
	case "getOpenSubsonicExtensions":
		s.handleGetOpenSubsonicExtensions(w, r)
	case "getScanStatus":
		s.handleGetScanStatus(w, r)
	case "getGenres":
		s.handleGetGenres(w, r)
	case "getArtists":
		s.handleGetArtists(w, r)
	case "getIndexes":
		s.handleGetIndexes(w, r)
	case "getPlaylists":
		s.handleGetPlaylists(w, r)
	case "getPlaylist":
		s.handleGetPlaylist(w, r)
	case "getRandomSongs":
		s.handleGetRandomSongs(w, r)
	case "search3":
		s.handleSearch3(w, r)
	case "stream":
		s.handleStream(w, r)
	case "scrobble":
		s.handleScrobble(w, r)
	case "star":
		s.handleStar(w, r)
	case "unstar":
		s.handleUnstar(w, r)
	case "getMusicFolders":
		s.handleGetMusicFolders(w, r)
	default:
		s.writeError(w, 0, fmt.Sprintf("unsupported endpoint: %s", endpoint))
	}
}

// parseEndpoint strips prefixes and suffixes (.view) from request paths.
func parseEndpoint(path string) string {
	idx := strings.Index(path, "/rest/")
	if idx != -1 {
		path = path[idx+len("/rest/"):]
	} else {
		path = strings.TrimPrefix(path, "/")
	}
	path = strings.TrimSuffix(path, ".view")
	path = strings.TrimSuffix(path, "/")
	return path
}

// handlePing implements /rest/ping.view.
func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
	})
}

// handleGetLicense implements /rest/getLicense.view.
func (s *Server) handleGetLicense(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		License: &License{
			Valid:          true,
			Email:          "user@razhintify.local",
			LicenseExpires: "2099-12-31T23:59:59Z",
		},
	})
}

// handleGetUser implements /rest/getUser.view.
func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	username := r.FormValue("username")
	if username == "" {
		username = r.FormValue("u")
	}
	if username == "" {
		username = "user"
	}
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		User: &User{
			Username:            username,
			Email:               username + "@razhintify.local",
			ScrobblingEnabled:   true,
			AdminRole:           true,
			SettingsRole:        true,
			DownloadRole:        true,
			UploadRole:          true,
			PlaylistRole:        true,
			CoverArtRole:        true,
			CommentRole:         true,
			PodcastRole:         true,
			StreamRole:          true,
			JukeboxRole:         true,
			ShareRole:           true,
			VideoConversionRole: true,
			Folder:              []int{1},
		},
	})
}

// handleGetUsers implements /rest/getUsers.view.
func (s *Server) handleGetUsers(w http.ResponseWriter, r *http.Request) {
	username := r.FormValue("u")
	if username == "" {
		username = "user"
	}
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		Users: &UsersList{
			User: []User{
				{
					Username:            username,
					Email:               username + "@razhintify.local",
					ScrobblingEnabled:   true,
					AdminRole:           true,
					SettingsRole:        true,
					DownloadRole:        true,
					UploadRole:          true,
					PlaylistRole:        true,
					CoverArtRole:        true,
					CommentRole:         true,
					PodcastRole:         true,
					StreamRole:          true,
					JukeboxRole:         true,
					ShareRole:           true,
					VideoConversionRole: true,
					Folder:              []int{1},
				},
			},
		},
	})
}

// handleGetOpenSubsonicExtensions implements /rest/getOpenSubsonicExtensions.view.
func (s *Server) handleGetOpenSubsonicExtensions(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status:                 "ok",
		OpenSubsonicExtensions: []OpenSubsonicExtension{},
	})
}

// handleGetScanStatus implements /rest/getScanStatus.view.
func (s *Server) handleGetScanStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	count := int64(len(s.tracks))
	s.mu.RUnlock()

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		ScanStatus: &ScanStatus{
			Scanning: false,
			Count:    count,
		},
	})
}

// handleGetGenres implements /rest/getGenres.view.
func (s *Server) handleGetGenres(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		Genres: &GenresList{
			Genre: []Genre{},
		},
	})
}

// handleGetArtists implements /rest/getArtists.view.
func (s *Server) handleGetArtists(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		Artists: &ArtistsList{
			IgnoredArticles: "The El La Los Las Le Les",
			Index:           s.getArtistIndexes(),
		},
	})
}

// handleGetIndexes implements /rest/getIndexes.view.
func (s *Server) handleGetIndexes(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		Indexes: &IndexesList{
			LastModified:    time.Now().UnixMilli(),
			IgnoredArticles: "The El La Los Las Le Les",
			Index:           s.getArtistIndexes(),
		},
	})
}

// getArtistIndexes builds index groups from cached tracks.
func (s *Server) getArtistIndexes() []IndexItem {
	s.mu.RLock()
	defer s.mu.RUnlock()

	artistMap := make(map[string]int)
	for _, t := range s.tracks {
		if t.Artist != "" {
			artistMap[t.Artist]++
		}
	}

	grouped := make(map[string][]ArtistID3)
	for name := range artistMap {
		ch := "#"
		runes := []rune(strings.ToUpper(name))
		if len(runes) > 0 && runes[0] >= 'A' && runes[0] <= 'Z' {
			ch = string(runes[0])
		}
		grouped[ch] = append(grouped[ch], ArtistID3{
			ID:         name,
			Name:       name,
			AlbumCount: 1,
		})
	}

	keys := make([]string, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	indexes := make([]IndexItem, 0, len(keys))
	for _, k := range keys {
		indexes = append(indexes, IndexItem{
			Name:   k,
			Artist: grouped[k],
		})
	}
	return indexes
}

// handleGetPlaylists implements /rest/getPlaylists.view.
// Exposes daily_mix.json as "Daily Mix" plus all playlists from catalog_manifest.json.
func (s *Server) handleGetPlaylists(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	list := make([]PlaylistHeader, 0)

	// Daily Mix playlist
	if s.dailyMix != nil {
		var totalDur int
		for _, entry := range s.dailyMix.Entries {
			if t, ok := s.tracks[entry.TrackID]; ok {
				totalDur += t.DurationSec
			}
		}
		genTime := s.dailyMix.GeneratedAt
		if genTime.IsZero() {
			genTime = time.Now().UTC()
		}
		genTimeStr := genTime.Format(time.RFC3339)
		list = append(list, PlaylistHeader{
			ID:        "daily_mix",
			Name:      "Daily Mix",
			Comment:   "Personalized Daily Recommendation Mix",
			Owner:     "admin",
			Public:    true,
			SongCount: len(s.dailyMix.Entries),
			Duration:  totalDur,
			Created:   genTimeStr,
			Changed:   genTimeStr,
			CoverArt:  "daily_mix",
		})
	} else {
		list = append(list, PlaylistHeader{
			ID:       "daily_mix",
			Name:     "Daily Mix",
			Comment:  "Personalized Daily Recommendation Mix",
			Owner:    "admin",
			Public:   true,
			CoverArt: "daily_mix",
		})
	}

	// Playlists from CatalogManifest
	if s.manifest != nil {
		for _, pl := range s.manifest.Playlists {
			var plDur int
			for _, tid := range pl.TrackIDs {
				if t, ok := s.tracks[tid]; ok {
					plDur += t.DurationSec
				}
			}
			upTime := pl.UpdatedAt
			if upTime.IsZero() {
				upTime = time.Now().UTC()
			}
			upStr := upTime.Format(time.RFC3339)
			list = append(list, PlaylistHeader{
				ID:        pl.ID,
				Name:      pl.Name,
				Owner:     "admin",
				Public:    true,
				SongCount: len(pl.TrackIDs),
				Duration:  plDur,
				Created:   upStr,
				Changed:   upStr,
				CoverArt:  pl.ID,
			})
		}
	}

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		Playlists: &PlaylistsList{
			Playlist: list,
		},
	})
}

// handleGetPlaylist implements /rest/getPlaylist.view.
func (s *Server) handleGetPlaylist(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	if id == "" {
		s.writeError(w, 10, "Required parameter is missing: id")
		return
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// Daily Mix check
	if id == "daily_mix" || id == "Daily Mix" || id == "daily-mix" {
		entries := make([]ChildSong, 0)
		var totalDur int
		if s.dailyMix != nil {
			for _, entry := range s.dailyMix.Entries {
				if t, ok := s.tracks[entry.TrackID]; ok {
					song := trackToChildSong(t)
					song.Track = entry.Position
					entries = append(entries, song)
					totalDur += t.DurationSec
				} else {
					entries = append(entries, ChildSong{
						ID:          entry.TrackID,
						Title:       entry.TrackID,
						Track:       entry.Position,
						ContentType: "audio/opus",
						Suffix:      "opus",
						BitRate:     160,
						Path:        entry.TrackID + ".opus",
						Type:        "music",
					})
				}
			}
		}
		genTimeStr := ""
		if s.dailyMix != nil && !s.dailyMix.GeneratedAt.IsZero() {
			genTimeStr = s.dailyMix.GeneratedAt.Format(time.RFC3339)
		}
		detail := &PlaylistDetail{
			ID:        "daily_mix",
			Name:      "Daily Mix",
			Comment:   "Personalized Daily Recommendation Mix",
			Owner:     "admin",
			Public:    true,
			SongCount: len(entries),
			Duration:  totalDur,
			Created:   genTimeStr,
			Changed:   genTimeStr,
			CoverArt:  "daily_mix",
			Entry:     entries,
		}
		s.writeJSON(w, SubsonicResponse{
			Status:   "ok",
			Playlist: detail,
		})
		return
	}

	// Check manifest playlists
	pl, found := s.playlists[id]
	if !found {
		s.writeError(w, 70, fmt.Sprintf("Playlist not found: %s", id))
		return
	}

	entries := make([]ChildSong, 0, len(pl.TrackIDs))
	var totalDur int
	for i, tid := range pl.TrackIDs {
		if t, ok := s.tracks[tid]; ok {
			song := trackToChildSong(t)
			song.Track = i + 1
			entries = append(entries, song)
			totalDur += t.DurationSec
		}
	}

	upStr := ""
	if !pl.UpdatedAt.IsZero() {
		upStr = pl.UpdatedAt.Format(time.RFC3339)
	}

	detail := &PlaylistDetail{
		ID:        pl.ID,
		Name:      pl.Name,
		Owner:     "admin",
		Public:    true,
		SongCount: len(entries),
		Duration:  totalDur,
		Created:   upStr,
		Changed:   upStr,
		CoverArt:  pl.ID,
		Entry:     entries,
	}

	s.writeJSON(w, SubsonicResponse{
		Status:   "ok",
		Playlist: detail,
	})
}

// handleGetRandomSongs implements /rest/getRandomSongs.view.
func (s *Server) handleGetRandomSongs(w http.ResponseWriter, r *http.Request) {
	size := 10
	if sVal := r.FormValue("size"); sVal != "" {
		if n, err := strconv.Atoi(sVal); err == nil && n > 0 {
			size = n
		}
	}
	if size > 500 {
		size = 500
	}

	s.mu.RLock()
	allTracks := make([]domain.Track, 0, len(s.tracks))
	for _, t := range s.tracks {
		allTracks = append(allTracks, t)
	}
	s.mu.RUnlock()

	if len(allTracks) == 0 {
		s.writeJSON(w, SubsonicResponse{
			Status: "ok",
			RandomSongs: &RandomSongs{
				Song: make([]ChildSong, 0),
			},
		})
		return
	}

	rGen := rand.New(rand.NewSource(time.Now().UnixNano()))
	rGen.Shuffle(len(allTracks), func(i, j int) {
		allTracks[i], allTracks[j] = allTracks[j], allTracks[i]
	})

	if size > len(allTracks) {
		size = len(allTracks)
	}
	selected := allTracks[:size]

	songs := make([]ChildSong, 0, len(selected))
	for _, t := range selected {
		songs = append(songs, trackToChildSong(t))
	}

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		RandomSongs: &RandomSongs{
			Song: songs,
		},
	})
}

// handleSearch3 implements /rest/search3.view.
// If query is not found locally and queue is enabled, enqueues domain.WantedRequest.
// Falls back to external catalog search if no local results found.
func (s *Server) handleSearch3(w http.ResponseWriter, r *http.Request) {
	queryRaw := strings.TrimSpace(r.FormValue("query"))
	query := strings.ToLower(queryRaw)

	songCount := 20
	if sc := r.FormValue("songCount"); sc != "" {
		if n, err := strconv.Atoi(sc); err == nil && n > 0 {
			songCount = n
		}
	}
	songOffset := 0
	if so := r.FormValue("songOffset"); so != "" {
		if n, err := strconv.Atoi(so); err == nil && n >= 0 {
			songOffset = n
		}
	}

	var matchedTracks []domain.Track
	if query != "" {
		s.mu.RLock()
		for _, t := range s.tracks {
			titleLower := strings.ToLower(t.Title)
			artistLower := strings.ToLower(t.Artist)
			albumLower := strings.ToLower(t.Album)
			combo1 := artistLower + " - " + titleLower
			combo2 := artistLower + " " + titleLower

			if strings.Contains(titleLower, query) ||
				strings.Contains(artistLower, query) ||
				strings.Contains(albumLower, query) ||
				strings.Contains(combo1, query) ||
				strings.Contains(combo2, query) {
				matchedTracks = append(matchedTracks, t)
			}
		}
		s.mu.RUnlock()
	}

	// If query was not found locally, enqueue domain.WantedRequest
	if len(matchedTracks) == 0 && query != "" && s.queueEnabled {
		var artist, title string
		if strings.Contains(queryRaw, " - ") {
			parts := strings.SplitN(queryRaw, " - ", 2)
			artist = strings.TrimSpace(parts[0])
			title = strings.TrimSpace(parts[1])
		} else if strings.Contains(queryRaw, "::") {
			parts := strings.SplitN(queryRaw, "::", 2)
			artist = strings.TrimSpace(parts[0])
			title = strings.TrimSpace(parts[1])
		} else {
			title = queryRaw
		}

		wantedReq := domain.WantedRequest{
			RequestID:         uuid.NewString(),
			DeviceID:          s.getDeviceID(r),
			Artist:            artist,
			Title:             title,
			RequireUncensored: true,
			RequestedAt:       time.Now().UTC(),
		}
		_ = s.AppendWantedRequest(wantedReq)
	}

	// If no local matches, fallback to external catalog search
	if len(matchedTracks) == 0 && query != "" && s.catalog != nil {
		externals, err := s.catalog.SearchMetadata(r.Context(), queryRaw, 15)
		if err != nil {
			log.Printf("catalog search error: %v", err)
		} else {
			for _, meta := range externals {
				extID := "ext_" + base64.URLEncoding.EncodeToString([]byte(meta.Artist+"::"+meta.Title))
				extTrack := domain.Track{
					ID:          extID,
					Title:       meta.Title,
					Artist:      meta.Artist,
					Album:       meta.Album,
					DurationSec: meta.DurationSec,
				}
				matchedTracks = append(matchedTracks, extTrack)
				// Cache in tracks map for streaming lookup
				s.mu.Lock()
				s.tracks[extID] = extTrack
				s.mu.Unlock()
			}
		}
	}

	paged := make([]ChildSong, 0)
	if songOffset < len(matchedTracks) {
		end := songOffset + songCount
		if end > len(matchedTracks) {
			end = len(matchedTracks)
		}
		for _, t := range matchedTracks[songOffset:end] {
			paged = append(paged, trackToChildSong(t))
		}
	}

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		SearchResult3: &SearchResult3{
			Song:   paged,
			Artist: make([]Artist, 0),
			Album:  make([]Album, 0),
		},
	})
}

// handleStream implements /rest/stream.view.
// Streams .opus file from local cache directory or proxies from Google Drive.
// If the id starts with "ext_", resolves the track on-the-fly.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	if id == "" {
		s.writeError(w, 10, "Required parameter is missing: id")
		return
	}

	// Check if it's an external track ID (live search result)
	if strings.HasPrefix(id, "ext_") {
		enc := strings.TrimPrefix(id, "ext_")
		decoded, err := base64.URLEncoding.DecodeString(enc)
		if err != nil {
			log.Printf("failed to decode ext id: %v", err)
			s.writeError(w, 0, "Invalid external track id")
			return
		}
		parts := strings.SplitN(string(decoded), "::", 2)
		if len(parts) != 2 {
			log.Printf("invalid external id format: %s", decoded)
			s.writeError(w, 0, "Invalid external track id format")
			return
		}
		artist, title := parts[0], parts[1]

		meta := domain.CatalogMetadata{Artist: artist, Title: title, IsExplicit: true}

		// Resolve and transcode to .opus in a work dir
		workDir := filepath.Join(s.audioDir, "..", "work")
		if err := os.MkdirAll(workDir, 0755); err != nil {
			log.Printf("cannot create work dir: %v", err)
			s.writeError(w, 0, "Server error")
			return
		}
		opusPath, _, err := s.resolver.ResolveAndTranscode(r.Context(), meta, workDir)
		if err != nil {
			log.Printf("ResolveAndTranscode error: %v", err)
			s.writeError(w, 0, "Could not resolve track")
			return
		}

		// Embed and store asynchronously (don't block streaming)
		embedding, embedErr := s.embedder.EmbedAudioFile(r.Context(), opusPath)
		if embedErr != nil {
			log.Printf("EmbedAudioFile error: %v", embedErr)
		}

		trackID := domain.GenerateTrackID(artist, title)
		track := domain.Track{
			ID:          trackID,
			Title:       title,
			Artist:      artist,
			Album:       "",
			DurationSec: meta.DurationSec,
			IsExplicit:  meta.IsExplicit,
			AddedAt:     time.Now().UTC(),
		}
		if err := s.store.UpsertTrack(r.Context(), track); err != nil {
			log.Printf("UpsertTrack error: %v", err)
		}
		if embedErr == nil {
			if err := s.store.SaveEmbedding(r.Context(), trackID, embedding, s.embedder.ModelVersion()); err != nil {
				log.Printf("SaveEmbedding error: %v", err)
			}
		}

		// Copy opus to audioDir for future streaming
		destPath := filepath.Join(s.audioDir, trackID+".opus")
		if err := copyFile(opusPath, destPath); err != nil {
			log.Printf("copy to audioDir failed: %v", err)
		}

		// Serve the file directly
		w.Header().Set("Content-Type", "audio/opus")
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeFile(w, r, destPath)
		return
	}

	// Try local file first
	if s.audioDir != "" {
		localPath := filepath.Join(s.audioDir, id+".opus")
		if fi, err := os.Stat(localPath); err == nil && !fi.IsDir() {
			w.Header().Set("Content-Type", "audio/opus")
			w.Header().Set("Accept-Ranges", "bytes")
			http.ServeFile(w, r, localPath)
			return
		}
	}

	// Fallback to Drive streaming
	s.mu.RLock()
	t, ok := s.tracks[id]
	s.mu.RUnlock()

	var driveID string
	if ok && t.GDriveFileID != "" {
		driveID = t.GDriveFileID
	} else {
		driveID = id
	}

	if s.driveStreamer != nil {
		if err := s.driveStreamer.StreamTrack(r.Context(), driveID, w, r); err == nil {
			return
		}
	}

	http.Error(w, "track not found locally or in cloud", http.StatusNotFound)
}

// handleScrobble implements /rest/scrobble.view.
// Appends domain.PlayEvent (full_listen or early_skip) to events_{device_id}.jsonl.
func (s *Server) handleScrobble(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	if id == "" {
		s.writeError(w, 10, "Required parameter is missing: id")
		return
	}

	var evType domain.EventType
	if et := r.FormValue("event_type"); et != "" {
		evType = domain.EventType(et)
	} else if r.FormValue("skip") == "true" || r.FormValue("early_skip") == "true" {
		evType = domain.EventEarlySkip
	} else if r.FormValue("dislike") == "true" {
		evType = domain.EventDislike
	} else if r.FormValue("like") == "true" {
		evType = domain.EventLike
	} else {
		evType = domain.EventFullListen
	}

	listenedSec := 0
	if lsVal := r.FormValue("listened_sec"); lsVal != "" {
		if n, err := strconv.Atoi(lsVal); err == nil {
			listenedSec = n
		}
	}
	if listenedSec == 0 && evType == domain.EventFullListen {
		s.mu.RLock()
		if t, ok := s.tracks[id]; ok {
			listenedSec = t.DurationSec
		}
		s.mu.RUnlock()
	}

	occurredAt := time.Now().UTC()
	if tVal := r.FormValue("time"); tVal != "" {
		if ms, err := strconv.ParseInt(tVal, 10, 64); err == nil {
			if ms > 1e12 {
				occurredAt = time.UnixMilli(ms).UTC()
			} else {
				occurredAt = time.Unix(ms, 0).UTC()
			}
		}
	}

	ev := domain.PlayEvent{
		EventID:     uuid.NewString(),
		DeviceID:    s.getDeviceID(r),
		TrackID:     id,
		EventType:   evType,
		Weight:      evType.DefaultWeight(),
		ListenedSec: listenedSec,
		OccurredAt:  occurredAt,
	}

	_ = s.AppendPlayEvent(ev)

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
	})
}

// handleStar implements /rest/star.view.
// Appends like play events to events_{device_id}.jsonl.
func (s *Server) handleStar(w http.ResponseWriter, r *http.Request) {
	ids := r.Form["id"]
	if len(ids) == 0 && r.FormValue("id") != "" {
		ids = []string{r.FormValue("id")}
	}
	if len(ids) == 0 {
		s.writeError(w, 10, "Required parameter is missing: id")
		return
	}

	devID := s.getDeviceID(r)
	now := time.Now().UTC()

	for _, id := range ids {
		ev := domain.PlayEvent{
			EventID:    uuid.NewString(),
			DeviceID:   devID,
			TrackID:    id,
			EventType:  domain.EventLike,
			Weight:     domain.EventLike.DefaultWeight(),
			OccurredAt: now,
		}
		_ = s.AppendPlayEvent(ev)
	}

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
	})
}

// handleUnstar implements /rest/unstar.view.
// Appends dislike play events to events_{device_id}.jsonl.
func (s *Server) handleUnstar(w http.ResponseWriter, r *http.Request) {
	ids := r.Form["id"]
	if len(ids) == 0 && r.FormValue("id") != "" {
		ids = []string{r.FormValue("id")}
	}
	if len(ids) == 0 {
		s.writeError(w, 10, "Required parameter is missing: id")
		return
	}

	devID := s.getDeviceID(r)
	now := time.Now().UTC()
	evType := domain.EventDislike
	if et := r.FormValue("event_type"); et != "" {
		evType = domain.EventType(et)
	}

	for _, id := range ids {
		ev := domain.PlayEvent{
			EventID:    uuid.NewString(),
			DeviceID:   devID,
			TrackID:    id,
			EventType:  evType,
			Weight:     evType.DefaultWeight(),
			OccurredAt: now,
		}
		_ = s.AppendPlayEvent(ev)
	}

	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
	})
}

// handleGetMusicFolders implements /rest/getMusicFolders.view.
func (s *Server) handleGetMusicFolders(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, SubsonicResponse{
		Status: "ok",
		MusicFolders: &MusicFolders{
			MusicFolder: []MusicFolder{
				{ID: 1, Name: "Music"},
			},
		},
	})
}
