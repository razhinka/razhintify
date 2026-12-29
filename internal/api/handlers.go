package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"razhintify/internal/domain"
	"razhintify/internal/library"
)

func (s *Server) loadIndex(ctx context.Context) (*library.Index, error) {
	tracks, err := s.store.ListAllTracks(ctx)
	if err != nil {
		return nil, err
	}
	var exceptions []string
	if exRepo, ok := s.store.(domain.ArtistExceptionRepository); ok {
		if exList, exErr := exRepo.ListArtistExceptions(ctx); exErr == nil {
			exceptions = exList
		}
	}
	return library.BuildIndex(tracks, exceptions), nil
}

func (s *Server) isTrackCached(ctx context.Context, t domain.Track) bool {
	if entry, err := s.store.GetLocalCache(ctx, t.ID); err == nil && entry != nil && entry.LocalPath != "" {
		if info, statErr := os.Stat(entry.LocalPath); statErr == nil && !info.IsDir() {
			return true
		}
	}
	ext := domain.NormalizeExt(string(t.FileExt))
	if ext != "" && s.cfg.AudioDir != "" {
		p := filepath.Join(s.cfg.AudioDir, t.ID+"."+string(ext))
		if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func toArtistRefDTOs(refs []library.ArtistRef) []ArtistRefDTO {
	if len(refs) == 0 {
		return []ArtistRefDTO{}
	}
	out := make([]ArtistRefDTO, len(refs))
	for i, r := range refs {
		out[i] = ArtistRefDTO{ID: r.ID, Name: r.Name}
	}
	return out
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (s *Server) toTrackDTO(ctx context.Context, entry library.TrackEntry) TrackDTO {
	t := entry.Track
	mime := t.MimeType
	if mime == "" && t.FileExt != "" {
		mime = t.FileExt.MimeType()
	}
	return TrackDTO{
		ID:            t.ID,
		Title:         t.Title,
		Artist:        t.Artist,
		Artists:       toArtistRefDTOs(entry.TrackArtists),
		AlbumID:       entry.AlbumID,
		Album:         entry.AlbumName,
		AlbumArtist:   entry.DisplayAlbumArtist,
		AlbumArtists:  toArtistRefDTOs(entry.AlbumArtists),
		Genre:         t.Genre,
		Year:          t.Year,
		TrackNumber:   t.TrackNumber,
		DurationSec:   t.DurationSec,
		FileExt:       string(t.FileExt),
		MimeType:      mime,
		FileSizeBytes: t.FileSizeBytes,
		SourceType:    string(t.SourceType),
		IsStarred:     t.IsStarred,
		StarredAt:     formatTime(t.StarredAt),
		AddedAt:       formatTime(t.AddedAt),
		StreamURL:     "/api/v1/tracks/" + t.ID + "/stream",
		CoverURL:      "/api/v1/tracks/" + t.ID + "/cover",
		Cached:        s.isTrackCached(ctx, t),
	}
}

func toAlbumSummaryDTO(alb library.Album, starred map[string]time.Time) AlbumSummaryDTO {
	year := 0
	for _, tr := range alb.Tracks {
		if tr.Track.Year > 0 {
			year = tr.Track.Year
			break
		}
	}
	coverURL := ""
	if alb.CoverTrackID != "" {
		coverURL = "/api/v1/tracks/" + alb.CoverTrackID + "/cover"
	}
	dto := AlbumSummaryDTO{
		ID:            alb.ID,
		Name:          alb.Name,
		DisplayArtist: alb.DisplayArtist,
		ArtistID:      alb.ArtistID,
		Artists:       toArtistRefDTOs(alb.Artists),
		CoverURL:      coverURL,
		TrackCount:    len(alb.Tracks),
		DurationSec:   alb.DurationSec,
		Year:          year,
	}
	if ts, ok := starred[alb.ID]; ok {
		dto.IsStarred = true
		dto.StarredAt = formatTime(ts)
	}
	return dto
}

func toArtistSummaryDTO(a library.Artist, idx *library.Index) ArtistSummaryDTO {
	coverURL := ""
	if a.CoverTrackID != "" {
		coverURL = "/api/v1/tracks/" + a.CoverTrackID + "/cover"
	}
	return ArtistSummaryDTO{
		ID:             a.ID,
		Name:           a.Name,
		CoverURL:       coverURL,
		AlbumCount:     len(idx.ArtistOwnAlbums[a.ID]),
		AppearsOnCount: len(idx.ArtistAppearsOn[a.ID]),
		TrackCount:     len(idx.ArtistTracks[a.ID]),
	}
}

func parsePagination(r *http.Request, defaultLimit, maxLimit int) (offset, limit int) {
	offset = 0
	limit = defaultLimit
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("offset"))); err == nil && v >= 0 {
		offset = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit"))); err == nil && v > 0 {
		limit = v
	}
	if maxLimit > 0 && limit > maxLimit {
		limit = maxLimit
	}
	return offset, limit
}

func pageBounds(total, offset, limit int) (start, end int) {
	if offset >= total {
		return total, total
	}
	end = offset + limit
	if end > total {
		end = total
	}
	return offset, end
}

// ── Health ───────────────────────────────────────────────────────────────────

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": "v1",
	})
}

// ── Tracks ───────────────────────────────────────────────────────────────────

func (s *Server) handleListTracks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	starredOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("starred")), "true")
	artistID := strings.TrimSpace(r.URL.Query().Get("artist_id"))
	albumID := strings.TrimSpace(r.URL.Query().Get("album_id"))
	genre := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("genre")))
	sortBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))
	offset, limit := parsePagination(r, 50, 500)

	var entries []library.TrackEntry
	if artistID != "" {
		entries = append([]library.TrackEntry(nil), idx.ArtistTracks[artistID]...)
	} else {
		entries = make([]library.TrackEntry, 0, len(idx.TracksByID))
		for _, e := range idx.TracksByID {
			entries = append(entries, e)
		}
	}

	filtered := make([]library.TrackEntry, 0, len(entries))
	for _, e := range entries {
		t := e.Track
		if starredOnly && !t.IsStarred {
			continue
		}
		if albumID != "" && e.AlbumID != albumID {
			continue
		}
		if genre != "" && !strings.Contains(strings.ToLower(t.Genre), genre) {
			continue
		}
		if q != "" {
			matched := strings.Contains(strings.ToLower(t.Title), q) ||
				strings.Contains(strings.ToLower(t.Artist), q) ||
				strings.Contains(strings.ToLower(e.AlbumName), q) ||
				strings.Contains(strings.ToLower(e.DisplayAlbumArtist), q)
			if !matched {
				continue
			}
		}
		filtered = append(filtered, e)
	}

	sort.Slice(filtered, func(i, j int) bool {
		switch sortBy {
		case "title":
			return strings.ToLower(filtered[i].Track.Title) < strings.ToLower(filtered[j].Track.Title)
		case "artist":
			return strings.ToLower(filtered[i].Track.Artist) < strings.ToLower(filtered[j].Track.Artist)
		case "album":
			return strings.ToLower(filtered[i].AlbumName) < strings.ToLower(filtered[j].AlbumName)
		case "year":
			return filtered[i].Track.Year > filtered[j].Track.Year
		default: // "added"
			return filtered[i].Track.AddedAt.After(filtered[j].Track.AddedAt)
		}
	})

	start, end := pageBounds(len(filtered), offset, limit)
	items := make([]TrackDTO, 0, end-start)
	for _, e := range filtered[start:end] {
		items = append(items, s.toTrackDTO(ctx, e))
	}
	writeJSON(w, http.StatusOK, PaginatedResponse[TrackDTO]{
		Items:  items,
		Total:  len(filtered),
		Offset: offset,
		Limit:  limit,
	})
}

func (s *Server) handleGetTrack(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}
	idx, err := s.loadIndex(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	entry, ok := idx.TracksByID[id]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "track not found")
		return
	}
	writeJSON(w, http.StatusOK, s.toTrackDTO(r.Context(), entry))
}

func (s *Server) handleStarTrack(starred bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "missing track id")
			return
		}
		if err := s.store.SetTrackStarred(r.Context(), id, starred); err != nil {
			if errors.Is(err, domain.ErrTrackNotFound) {
				writeJSONError(w, http.StatusNotFound, "track not found")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "is_starred": starred})
	}
}

// ── Artists ──────────────────────────────────────────────────────────────────

func (s *Server) handleListArtists(w http.ResponseWriter, r *http.Request) {
	idx, err := s.loadIndex(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	offset, limit := parsePagination(r, 100, 500)

	filtered := make([]library.Artist, 0, len(idx.Artists))
	for _, a := range idx.Artists {
		if q != "" && !strings.Contains(strings.ToLower(a.Name), q) {
			continue
		}
		filtered = append(filtered, a)
	}

	start, end := pageBounds(len(filtered), offset, limit)
	items := make([]ArtistSummaryDTO, 0, end-start)
	for _, a := range filtered[start:end] {
		items = append(items, toArtistSummaryDTO(a, idx))
	}
	writeJSON(w, http.StatusOK, PaginatedResponse[ArtistSummaryDTO]{
		Items:  items,
		Total:  len(filtered),
		Offset: offset,
		Limit:  limit,
	})
}

func (s *Server) handleGetArtist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing artist id")
		return
	}
	ctx := r.Context()
	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a, ok := idx.ArtistsByID[id]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "artist not found")
		return
	}
	starred, _ := s.store.ListStarredAlbums(ctx)

	own := make([]AlbumSummaryDTO, 0, len(idx.ArtistOwnAlbums[id]))
	for _, alb := range idx.ArtistOwnAlbums[id] {
		own = append(own, toAlbumSummaryDTO(alb, starred))
	}
	appears := make([]AlbumSummaryDTO, 0, len(idx.ArtistAppearsOn[id]))
	for _, alb := range idx.ArtistAppearsOn[id] {
		appears = append(appears, toAlbumSummaryDTO(alb, starred))
	}
	favTracks := make([]TrackDTO, 0)
	for _, entry := range idx.ArtistTracks[id] {
		if entry.Track.IsStarred {
			favTracks = append(favTracks, s.toTrackDTO(ctx, entry))
		}
	}

	writeJSON(w, http.StatusOK, ArtistDetailDTO{
		ArtistSummaryDTO: toArtistSummaryDTO(a, idx),
		Albums:           own,
		AppearsOn:        appears,
		FavoriteTracks:   favTracks,
	})
}

func (s *Server) handleGetArtistTracks(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing artist id")
		return
	}
	ctx := r.Context()
	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, ok := idx.ArtistsByID[id]; !ok {
		writeJSONError(w, http.StatusNotFound, "artist not found")
		return
	}
	starredOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("starred")), "true")
	offset, limit := parsePagination(r, 100, 500)

	all := idx.ArtistTracks[id]
	filtered := make([]library.TrackEntry, 0, len(all))
	for _, e := range all {
		if starredOnly && !e.Track.IsStarred {
			continue
		}
		filtered = append(filtered, e)
	}
	start, end := pageBounds(len(filtered), offset, limit)
	items := make([]TrackDTO, 0, end-start)
	for _, e := range filtered[start:end] {
		items = append(items, s.toTrackDTO(ctx, e))
	}
	writeJSON(w, http.StatusOK, PaginatedResponse[TrackDTO]{
		Items:  items,
		Total:  len(filtered),
		Offset: offset,
		Limit:  limit,
	})
}

// ── Albums ───────────────────────────────────────────────────────────────────

func (s *Server) handleListAlbums(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	starred, _ := s.store.ListStarredAlbums(ctx)

	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	starredOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("starred")), "true")
	artistID := strings.TrimSpace(r.URL.Query().Get("artist_id"))
	sortBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))
	offset, limit := parsePagination(r, 50, 500)

	var source []library.Album
	if artistID != "" {
		source = append([]library.Album(nil), idx.ArtistOwnAlbums[artistID]...)
	} else {
		source = idx.Albums
	}

	filtered := make([]AlbumSummaryDTO, 0, len(source))
	for _, alb := range source {
		if starredOnly {
			if _, ok := starred[alb.ID]; !ok {
				continue
			}
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(alb.Name), q) &&
			!strings.Contains(strings.ToLower(alb.DisplayArtist), q) {
			continue
		}
		filtered = append(filtered, toAlbumSummaryDTO(alb, starred))
	}

	sort.Slice(filtered, func(i, j int) bool {
		switch sortBy {
		case "artist":
			return strings.ToLower(filtered[i].DisplayArtist) < strings.ToLower(filtered[j].DisplayArtist)
		case "year":
			return filtered[i].Year > filtered[j].Year
		case "starred":
			return filtered[i].StarredAt > filtered[j].StarredAt
		default: // "name"
			return strings.ToLower(filtered[i].Name) < strings.ToLower(filtered[j].Name)
		}
	})

	start, end := pageBounds(len(filtered), offset, limit)
	writeJSON(w, http.StatusOK, PaginatedResponse[AlbumSummaryDTO]{
		Items:  filtered[start:end],
		Total:  len(filtered),
		Offset: offset,
		Limit:  limit,
	})
}

func (s *Server) handleGetAlbum(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing album id")
		return
	}
	ctx := r.Context()
	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	alb, ok := idx.AlbumsByID[id]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "album not found")
		return
	}
	starred, _ := s.store.ListStarredAlbums(ctx)

	tracks := make([]TrackDTO, 0, len(alb.Tracks))
	for _, entry := range alb.Tracks {
		tracks = append(tracks, s.toTrackDTO(ctx, entry))
	}
	writeJSON(w, http.StatusOK, AlbumDetailDTO{
		AlbumSummaryDTO: toAlbumSummaryDTO(alb, starred),
		Tracks:          tracks,
	})
}

func (s *Server) handleStarAlbum(starred bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "missing album id")
			return
		}
		if err := s.store.SetAlbumStarred(r.Context(), id, starred); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "is_starred": starred})
	}
}

// ── Playlists ────────────────────────────────────────────────────────────────

func (s *Server) findPlaylist(ctx context.Context, id string) (*domain.Playlist, error) {
	playlists, err := s.store.ListPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	for i := range playlists {
		if playlists[i].ID == id {
			return &playlists[i], nil
		}
	}
	return nil, nil
}

func (s *Server) handleListPlaylists(w http.ResponseWriter, r *http.Request) {
	playlists, err := s.store.ListPlaylists(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]PlaylistSummaryDTO, 0, len(playlists))
	for _, pl := range playlists {
		items = append(items, PlaylistSummaryDTO{
			ID:         pl.ID,
			Name:       pl.Name,
			Comment:    pl.Comment,
			TrackCount: len(pl.TrackIDs),
			CoverURL:   "/api/v1/playlists/" + pl.ID + "/cover",
			UpdatedAt:  formatTime(pl.UpdatedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetPlaylist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	ctx := r.Context()
	pl, err := s.findPlaylist(ctx, id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pl == nil {
		writeJSONError(w, http.StatusNotFound, "playlist not found")
		return
	}
	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tracks := make([]TrackDTO, 0, len(pl.TrackIDs))
	for _, tid := range pl.TrackIDs {
		if entry, ok := idx.TracksByID[tid]; ok {
			tracks = append(tracks, s.toTrackDTO(ctx, entry))
		}
	}
	writeJSON(w, http.StatusOK, PlaylistDetailDTO{
		PlaylistSummaryDTO: PlaylistSummaryDTO{
			ID:         pl.ID,
			Name:       pl.Name,
			Comment:    pl.Comment,
			TrackCount: len(tracks),
			CoverURL:   "/api/v1/playlists/" + pl.ID + "/cover",
			UpdatedAt:  formatTime(pl.UpdatedAt),
		},
		Tracks: tracks,
	})
}

func (s *Server) handleUpsertPlaylist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		Comment  string   `json:"comment"`
		TrackIDs []string `json:"track_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "name is required")
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		id = "pl_" + uuid.NewString()[:12]
	}
	pl := domain.Playlist{
		ID:        id,
		Name:      name,
		Comment:   strings.TrimSpace(body.Comment),
		TrackIDs:  body.TrackIDs,
		UpdatedAt: time.Now().UTC(),
	}
	if pl.TrackIDs == nil {
		pl.TrackIDs = []string{}
	}
	if err := s.store.UpsertPlaylist(r.Context(), pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, PlaylistSummaryDTO{
		ID:         pl.ID,
		Name:       pl.Name,
		Comment:    pl.Comment,
		TrackCount: len(pl.TrackIDs),
		CoverURL:   "/api/v1/playlists/" + pl.ID + "/cover",
		UpdatedAt:  formatTime(pl.UpdatedAt),
	})
}

func (s *Server) handleDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing playlist id")
		return
	}
	if err := s.store.DeletePlaylist(r.Context(), id); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleAddPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	ctx := r.Context()
	pl, err := s.findPlaylist(ctx, id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pl == nil {
		writeJSONError(w, http.StatusNotFound, "playlist not found")
		return
	}
	var body struct {
		TrackIDs []string `json:"track_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	pl.TrackIDs = append(pl.TrackIDs, body.TrackIDs...)
	pl.UpdatedAt = time.Now().UTC()
	if err := s.store.UpsertPlaylist(ctx, *pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": pl.ID, "track_count": len(pl.TrackIDs)})
}

func (s *Server) handleRemovePlaylistTrack(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	trackID := strings.TrimSpace(r.PathValue("trackId"))
	ctx := r.Context()
	pl, err := s.findPlaylist(ctx, id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pl == nil {
		writeJSONError(w, http.StatusNotFound, "playlist not found")
		return
	}
	next := make([]string, 0, len(pl.TrackIDs))
	for _, tid := range pl.TrackIDs {
		if tid != trackID {
			next = append(next, tid)
		}
	}
	pl.TrackIDs = next
	pl.UpdatedAt = time.Now().UTC()
	if err := s.store.UpsertPlaylist(ctx, *pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": pl.ID, "track_count": len(pl.TrackIDs)})
}

// ── Search ───────────────────────────────────────────────────────────────────

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	qLower := strings.ToLower(q)
	limit := 20
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit"))); err == nil && v > 0 && v <= 100 {
		limit = v
	}

	idx, err := s.loadIndex(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	starred, _ := s.store.ListStarredAlbums(ctx)

	artists := make([]ArtistSummaryDTO, 0)
	for _, a := range idx.Artists {
		if qLower == "" || strings.Contains(strings.ToLower(a.Name), qLower) {
			artists = append(artists, toArtistSummaryDTO(a, idx))
			if len(artists) >= limit {
				break
			}
		}
	}

	albums := make([]AlbumSummaryDTO, 0)
	for _, alb := range idx.Albums {
		if qLower == "" ||
			strings.Contains(strings.ToLower(alb.Name), qLower) ||
			strings.Contains(strings.ToLower(alb.DisplayArtist), qLower) {
			albums = append(albums, toAlbumSummaryDTO(alb, starred))
			if len(albums) >= limit {
				break
			}
		}
	}

	tracks := make([]TrackDTO, 0)
	for _, e := range idx.TracksByID {
		t := e.Track
		if qLower == "" ||
			strings.Contains(strings.ToLower(t.Title), qLower) ||
			strings.Contains(strings.ToLower(t.Artist), qLower) ||
			strings.Contains(strings.ToLower(e.AlbumName), qLower) {
			tracks = append(tracks, s.toTrackDTO(ctx, e))
			if len(tracks) >= limit {
				break
			}
		}
	}

	writeJSON(w, http.StatusOK, SearchResponse{
		Query:   q,
		Artists: artists,
		Albums:  albums,
		Tracks:  tracks,
	})
}

// ── Events ───────────────────────────────────────────────────────────────────

func (s *Server) handlePostEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TrackID     string  `json:"track_id"`
		EventType   string  `json:"event_type"`
		Weight      float64 `json:"weight"`
		ListenedSec int     `json:"listened_sec"`
		DeviceID    string  `json:"device_id"`
		Timestamp   int64   `json:"timestamp"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	trackID := strings.TrimSpace(body.TrackID)
	if trackID == "" {
		writeJSONError(w, http.StatusBadRequest, "track_id is required")
		return
	}
	evType := domain.EventType(strings.TrimSpace(body.EventType))
	switch evType {
	case domain.EventFullListen, domain.EventLike, domain.EventEarlySkip, domain.EventDislike:
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid event_type")
		return
	}
	weight := body.Weight
	if weight == 0 {
		weight = evType.DefaultWeight()
	}
	occurredAt := time.Now().UTC()
	if body.Timestamp > 0 {
		occurredAt = time.Unix(body.Timestamp, 0).UTC()
	}
	ev := domain.PlayEvent{
		EventID:     uuid.NewString(),
		TrackID:     trackID,
		EventType:   evType,
		Weight:      weight,
		ListenedSec: body.ListenedSec,
		OccurredAt:  occurredAt,
		DeviceID:    strings.TrimSpace(body.DeviceID),
	}
	inserted, err := s.store.InsertPlayEvents(r.Context(), []domain.PlayEvent{ev})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"event_id": ev.EventID, "inserted": inserted})
}
