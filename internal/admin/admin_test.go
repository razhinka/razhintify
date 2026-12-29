package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/store"
)

type mockResolver struct {
	searchFn func(ctx context.Context, query string) ([]domain.AudioCandidate, error)
	fetchFn  func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error)
}

func (m *mockResolver) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	if m.searchFn != nil {
		return m.searchFn(ctx, query)
	}
	return nil, nil
}

func (m *mockResolver) FetchOriginal(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
	if m.fetchFn != nil {
		return m.fetchFn(ctx, cand, destDir)
	}
	return "", "", nil
}

func newTestServer(t *testing.T, res domain.MediaResolver) (*Server, *store.SQLiteRepository) {
	t.Helper()
	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	tmp := t.TempDir()
	srv, err := NewServer(Config{
		AudioDir:        filepath.Join(tmp, "audio"),
		CoversDir:       filepath.Join(tmp, "covers"),
		TempDir:         filepath.Join(tmp, "tmp"),
		DownloadTimeout: 10 * time.Second,
	}, repo, res, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, repo
}

func newMultipartRequest(t *testing.T, method, target, fieldName, filename string, fileContent []byte, fields map[string]string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile(fieldName, filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(fileContent); err != nil {
		t.Fatalf("fw.Write: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("mw.Close: %v", err)
	}

	req := httptest.NewRequest(method, target, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestIndexAndCORS(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET /: unexpected Content-Type %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "Web Library Studio") {
		t.Fatalf("GET /: expected studio HTML content")
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected CORS header")
	}

	optReq := httptest.NewRequest(http.MethodOptions, "/api/tracks", nil)
	optRec := httptest.NewRecorder()
	srv.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS: status=%d, want 204", optRec.Code)
	}
}

func TestImportFileAndListSearch(t *testing.T) {
	srv, repo := newTestServer(t, nil)

	// Reject unsupported extension.
	badReq := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "notes.txt", []byte("plain text"), nil)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid ext status=%d, want 400", badRec.Code)
	}

	// Valid FLAC import.
	audioBytes := []byte("fLaC-mock-audio-payload")
	req := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "midnight_drive.flac", audioBytes, map[string]string{
		"title":        "Midnight Drive",
		"artist":       "Synthwave Hero",
		"album":        "Neon Nights",
		"track_number": "3",
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/file: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var created domain.Track
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal track: %v", err)
	}
	if created.Title != "Midnight Drive" || created.Artist != "Synthwave Hero" || created.Album != "Neon Nights" {
		t.Fatalf("unexpected track metadata: %+v", created)
	}
	if created.TrackNumber != 3 || created.FileExt != domain.ExtFLAC || created.SourceType != domain.SourceManual {
		t.Fatalf("unexpected track fields: %+v", created)
	}
	if created.FileSizeBytes != int64(len(audioBytes)) {
		t.Fatalf("FileSizeBytes=%d, want %d", created.FileSizeBytes, len(audioBytes))
	}

	destPath := filepath.Join(srv.cfg.AudioDir, created.ID+".flac")
	diskBytes, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("read stored audio: %v", err)
	}
	if !bytes.Equal(diskBytes, audioBytes) {
		t.Fatalf("disk audio mismatch")
	}

	cacheEntry, err := repo.GetLocalCache(context.Background(), created.ID)
	if err != nil || cacheEntry == nil {
		t.Fatalf("GetLocalCache: entry=%v err=%v", cacheEntry, err)
	}
	if !cacheEntry.IsPinned || cacheEntry.LocalPath != destPath {
		t.Fatalf("unexpected cache entry: %+v", cacheEntry)
	}

	// List + search filter.
	listReq := httptest.NewRequest(http.MethodGet, "/api/tracks?q=neon", nil)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/tracks: status=%d", listRec.Code)
	}
	var listResp struct {
		Tracks []domain.Track `json:"tracks"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listResp.Tracks) != 1 || listResp.Tracks[0].ID != created.ID {
		t.Fatalf("unexpected search result: %+v", listResp.Tracks)
	}

	emptyReq := httptest.NewRequest(http.MethodGet, "/api/tracks?q=nonexistent", nil)
	emptyRec := httptest.NewRecorder()
	srv.ServeHTTP(emptyRec, emptyReq)
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal empty list: %v", err)
	}
	if len(listResp.Tracks) != 0 {
		t.Fatalf("expected 0 tracks for non-matching query, got %d", len(listResp.Tracks))
	}
}

func buildInMemoryZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip Create(%s): %v", name, err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatalf("zip Write(%s): %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip Close: %v", err)
	}
	return buf.Bytes()
}

func TestImportZip(t *testing.T) {
	srv, repo := newTestServer(t, nil)

	zipData := buildInMemoryZip(t, map[string][]byte{
		"01 Opening.flac": []byte("flac-track-1"),
		"02 Finale.mp3":   []byte("mp3-track-2"),
		"readme.txt":      []byte("ignore me"),
	})

	req := newMultipartRequest(t, http.MethodPost, "/api/import/zip", "file", "Greatest Hits.zip", zipData, map[string]string{
		"artist": "The Testers",
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/zip: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Album  string         `json:"album"`
		Tracks []domain.Track `json:"tracks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal zip resp: %v", err)
	}
	if resp.Album != "Greatest Hits" {
		t.Fatalf("album=%q, want 'Greatest Hits'", resp.Album)
	}
	if len(resp.Tracks) != 2 {
		t.Fatalf("imported %d tracks, want 2", len(resp.Tracks))
	}
	if resp.Tracks[0].TrackNumber != 1 || resp.Tracks[0].Title != "Opening" || resp.Tracks[0].FileExt != domain.ExtFLAC {
		t.Fatalf("unexpected track[0]: %+v", resp.Tracks[0])
	}
	if resp.Tracks[1].TrackNumber != 2 || resp.Tracks[1].Title != "Finale" || resp.Tracks[1].FileExt != domain.ExtMP3 {
		t.Fatalf("unexpected track[1]: %+v", resp.Tracks[1])
	}
	for _, tr := range resp.Tracks {
		if tr.Album != "Greatest Hits" || tr.Artist != "The Testers" || tr.SourceType != domain.SourceManual {
			t.Fatalf("unexpected track metadata: %+v", tr)
		}
		ce, err := repo.GetLocalCache(context.Background(), tr.ID)
		if err != nil || ce == nil || !ce.IsPinned {
			t.Fatalf("expected pinned cache entry for %s: %+v err=%v", tr.ID, ce, err)
		}
	}

	// Guard against zip-slip.
	evilZip := buildInMemoryZip(t, map[string][]byte{
		"../../evil.mp3": []byte("nope"),
	})
	evilReq := newMultipartRequest(t, http.MethodPost, "/api/import/zip", "file", "evil.zip", evilZip, nil)
	evilRec := httptest.NewRecorder()
	srv.ServeHTTP(evilRec, evilReq)
	if evilRec.Code != http.StatusBadRequest {
		t.Fatalf("zip-slip status=%d, want 400", evilRec.Code)
	}
}

func TestImportURL(t *testing.T) {
	var seenProvider domain.SourceType
	var seenURL string
	res := &mockResolver{
		fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			seenProvider = cand.Provider
			seenURL = cand.WebpageURL
			p := filepath.Join(destDir, "downloaded.opus")
			if err := os.WriteFile(p, []byte("opus-stream-bytes"), 0o644); err != nil {
				return "", "", err
			}
			return p, domain.ExtOPUS, nil
		},
	}

	srv, repo := newTestServer(t, res)

	cases := []struct {
		url      string
		expected domain.SourceType
	}{
		{"https://soundcloud.com/artist/track", domain.SourceSoundCloud},
		{"https://rus.hitmotop.com/song/123", domain.SourceHitmos},
		{"https://www.deezer.com/track/456", domain.SourceDeezer},
		{"https://example.org/watch?v=1", domain.SourceYouTube},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", domain.SourceYouTube},
	}

	for i, tc := range cases {
		payload, _ := json.Marshal(map[string]string{
			"url":    tc.url,
			"title":  "Song " + string(rune('A'+i)),
			"artist": "URL Artist",
			"album":  "Web Imports",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/import/url", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/import/url (%s): status=%d body=%s", tc.url, rec.Code, rec.Body.String())
		}
		if seenProvider != tc.expected || seenURL != tc.url {
			t.Fatalf("provider=%q want %q, url=%q", seenProvider, tc.expected, seenURL)
		}

		var tr domain.Track
		if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if tr.SourceType != tc.expected || tr.FileExt != domain.ExtOPUS {
			t.Fatalf("unexpected imported track: %+v", tr)
		}
		audioPath := filepath.Join(srv.cfg.AudioDir, tr.ID+".opus")
		if _, err := os.Stat(audioPath); err != nil {
			t.Fatalf("expected file at %s: %v", audioPath, err)
		}
		ce, err := repo.GetLocalCache(context.Background(), tr.ID)
		if err != nil || ce == nil || !ce.IsPinned {
			t.Fatalf("expected pinned cache entry: %+v err=%v", ce, err)
		}
	}
}

func TestPatchCoverHotSwapRenameAndDelete(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	ctx := context.Background()

	// 1. Seed a track via file upload (.mp3).
	mp3Data := []byte("mp3-initial-audio")
	impReq := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "demo.mp3", mp3Data, map[string]string{
		"title":        "Demo Song",
		"artist":       "Original Artist",
		"album":        "Rough Mixes",
		"track_number": "1",
	})
	impRec := httptest.NewRecorder()
	srv.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusCreated {
		t.Fatalf("seed import: status=%d body=%s", impRec.Code, impRec.Body.String())
	}
	var track domain.Track
	if err := json.Unmarshal(impRec.Body.Bytes(), &track); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	origAddedAt := track.AddedAt

	// 2. PATCH partial update (set title, track_number, is_starred=true, cover_url; keep artist & album).
	patchBody := `{"title":"Demo Song (Remastered)","track_number":7,"is_starred":true,"cover_url":"https://img.example/cover.png"}`
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/tracks/"+track.ID, strings.NewReader(patchBody))
	patchRec := httptest.NewRecorder()
	srv.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH track: status=%d body=%s", patchRec.Code, patchRec.Body.String())
	}
	var patched domain.Track
	if err := json.Unmarshal(patchRec.Body.Bytes(), &patched); err != nil {
		t.Fatalf("unmarshal patched: %v", err)
	}
	if patched.Title != "Demo Song (Remastered)" || patched.TrackNumber != 7 || !patched.IsStarred || patched.CoverURL != "https://img.example/cover.png" {
		t.Fatalf("unexpected patched fields: %+v", patched)
	}
	if patched.Artist != "Original Artist" || patched.Album != "Rough Mixes" {
		t.Fatalf("unspecified fields changed unexpectedly: %+v", patched)
	}

	// Also verify unstar via PATCH works.
	unstarReq := httptest.NewRequest(http.MethodPatch, "/api/tracks/"+track.ID, strings.NewReader(`{"is_starred":false}`))
	unstarRec := httptest.NewRecorder()
	srv.ServeHTTP(unstarRec, unstarReq)
	if unstarRec.Code != http.StatusOK {
		t.Fatalf("PATCH unstar: status=%d", unstarRec.Code)
	}
	reStarReq := httptest.NewRequest(http.MethodPatch, "/api/tracks/"+track.ID, strings.NewReader(`{"is_starred":true}`))
	reStarRec := httptest.NewRecorder()
	srv.ServeHTTP(reStarRec, reStarReq)
	if reStarRec.Code != http.StatusOK {
		t.Fatalf("PATCH restar: status=%d", reStarRec.Code)
	}

	// 3. Cover upload: reject invalid HTML, accept valid PNG.
	htmlCoverReq := newMultipartRequest(t, http.MethodPost, "/api/tracks/"+track.ID+"/cover", "file", "bad.png", []byte("<html>not an image</html>"), nil)
	htmlCoverRec := httptest.NewRecorder()
	srv.ServeHTTP(htmlCoverRec, htmlCoverReq)
	if htmlCoverRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cover status=%d, want 400", htmlCoverRec.Code)
	}

	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	pngCoverReq := newMultipartRequest(t, http.MethodPost, "/api/tracks/"+track.ID+"/cover", "file", "cover.png", pngBytes, nil)
	pngCoverRec := httptest.NewRecorder()
	srv.ServeHTTP(pngCoverRec, pngCoverReq)
	if pngCoverRec.Code != http.StatusOK {
		t.Fatalf("valid cover status=%d body=%s", pngCoverRec.Code, pngCoverRec.Body.String())
	}
	coverPath := filepath.Join(srv.cfg.CoversDir, track.ID+".img")
	gotCover, err := os.ReadFile(coverPath)
	if err != nil || !bytes.Equal(gotCover, pngBytes) {
		t.Fatalf("stored cover mismatch: err=%v", err)
	}

	// Verify GET /api/tracks/{id}/cover serves it.
	getCovReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+track.ID+"/cover", nil)
	getCovRec := httptest.NewRecorder()
	srv.ServeHTTP(getCovRec, getCovReq)
	if getCovRec.Code != http.StatusOK || !bytes.Equal(getCovRec.Body.Bytes(), pngBytes) {
		t.Fatalf("GET cover: status=%d len=%d", getCovRec.Code, getCovRec.Body.Len())
	}

	// 4. Hot-Swap audio (.mp3 -> .flac).
	flacBytes := []byte("fLaC-lossless-master-replacement-audio")
	swapReq := newMultipartRequest(t, http.MethodPost, "/api/tracks/"+track.ID+"/audio", "file", "master.flac", flacBytes, nil)
	swapRec := httptest.NewRecorder()
	srv.ServeHTTP(swapRec, swapReq)
	if swapRec.Code != http.StatusOK {
		t.Fatalf("POST /api/tracks/{id}/audio: status=%d body=%s", swapRec.Code, swapRec.Body.String())
	}
	var swapped domain.Track
	if err := json.Unmarshal(swapRec.Body.Bytes(), &swapped); err != nil {
		t.Fatalf("unmarshal swapped: %v", err)
	}
	if swapped.ID != track.ID || !swapped.IsStarred || !swapped.AddedAt.Equal(origAddedAt) {
		t.Fatalf("hot-swap broke identity/starred/addedAt: got=%+v origAdded=%v", swapped, origAddedAt)
	}
	if swapped.FileExt != domain.ExtFLAC || swapped.MimeType != "audio/flac" || swapped.FileSizeBytes != int64(len(flacBytes)) {
		t.Fatalf("hot-swap failed to update format/size: %+v", swapped)
	}
	if swapped.GDriveFileID != "" {
		t.Fatalf("expected GDriveFileID cleared on hot-swap, got %q", swapped.GDriveFileID)
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.AudioDir, track.ID+".mp3")); !os.IsNotExist(err) {
		t.Fatalf("expected old .mp3 file to be removed")
	}
	newAudioPath := filepath.Join(srv.cfg.AudioDir, track.ID+".flac")
	if gotAudio, err := os.ReadFile(newAudioPath); err != nil || !bytes.Equal(gotAudio, flacBytes) {
		t.Fatalf("expected new .flac file on disk: err=%v", err)
	}
	ce, err := repo.GetLocalCache(ctx, track.ID)
	if err != nil || ce == nil || ce.LocalPath != newAudioPath || ce.SizeBytes != int64(len(flacBytes)) {
		t.Fatalf("expected updated local_cache entry: %+v err=%v", ce, err)
	}

	// 5. Rename album.
	renamePayload := `{"old_album":"Rough Mixes","new_album":"Studio Master","artist":"Master Artist"}`
	renameReq := httptest.NewRequest(http.MethodPost, "/api/albums/rename", strings.NewReader(renamePayload))
	renameRec := httptest.NewRecorder()
	srv.ServeHTTP(renameRec, renameReq)
	if renameRec.Code != http.StatusOK {
		t.Fatalf("POST /api/albums/rename: status=%d body=%s", renameRec.Code, renameRec.Body.String())
	}
	var renameResp struct {
		Updated int `json:"updated"`
	}
	_ = json.Unmarshal(renameRec.Body.Bytes(), &renameResp)
	if renameResp.Updated != 1 {
		t.Fatalf("rename updated=%d, want 1", renameResp.Updated)
	}
	storedTrack, err := repo.GetTrackByID(ctx, track.ID)
	if err != nil || storedTrack.Album != "Studio Master" || storedTrack.Artist != "Master Artist" {
		t.Fatalf("album rename did not persist: %+v err=%v", storedTrack, err)
	}

	// 6. Delete track removes disk files and DB record.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/tracks/"+track.ID, nil)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE track: status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if _, err := os.Stat(newAudioPath); !os.IsNotExist(err) {
		t.Fatalf("expected audio file removed on delete")
	}
	if _, err := os.Stat(coverPath); !os.IsNotExist(err) {
		t.Fatalf("expected cover file removed on delete")
	}
	if _, err := repo.GetTrackByID(ctx, track.ID); !errors.Is(err, domain.ErrTrackNotFound) {
		t.Fatalf("expected ErrTrackNotFound after delete, got %v", err)
	}
	if ceAfter, err := repo.GetLocalCache(ctx, track.ID); err != nil || ceAfter != nil {
		t.Fatalf("expected local_cache entry removed on delete, got %+v err=%v", ceAfter, err)
	}
}

func TestPlaylistsCRUD(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	// Create playlist.
	createReq := httptest.NewRequest(http.MethodPost, "/api/playlists", strings.NewReader(`{
		"name": "Late Night",
		"comment": "Ambient & FLAC",
		"track_ids": ["t1", "t2"]
	}`))
	createRec := httptest.NewRecorder()
	srv.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/playlists: status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var pl domain.Playlist
	if err := json.Unmarshal(createRec.Body.Bytes(), &pl); err != nil {
		t.Fatalf("unmarshal playlist: %v", err)
	}
	if pl.ID == "" || pl.Name != "Late Night" || len(pl.TrackIDs) != 2 {
		t.Fatalf("unexpected playlist: %+v", pl)
	}

	// List playlists.
	listReq := httptest.NewRequest(http.MethodGet, "/api/playlists", nil)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/playlists: status=%d", listRec.Code)
	}
	var listResp struct {
		Playlists []domain.Playlist `json:"playlists"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal playlists: %v", err)
	}
	if len(listResp.Playlists) != 1 || listResp.Playlists[0].ID != pl.ID {
		t.Fatalf("unexpected playlists list: %+v", listResp.Playlists)
	}

	// Update playlist via POST with existing ID.
	updBody, _ := json.Marshal(map[string]any{
		"id":        pl.ID,
		"name":      "Late Night Vol. 2",
		"track_ids": []string{"t1", "t2", "t3"},
	})
	updReq := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewReader(updBody))
	updRec := httptest.NewRecorder()
	srv.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusCreated {
		t.Fatalf("update playlist: status=%d", updRec.Code)
	}

	// Delete playlist.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/playlists/"+pl.ID, nil)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/playlists/%s: status=%d", pl.ID, delRec.Code)
	}

	// Verify empty list.
	listReq2 := httptest.NewRequest(http.MethodGet, "/api/playlists", nil)
	listRec2 := httptest.NewRecorder()
	srv.ServeHTTP(listRec2, listReq2)
	if err := json.Unmarshal(listRec2.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal playlists after delete: %v", err)
	}
	if len(listResp.Playlists) != 0 {
		t.Fatalf("expected 0 playlists after delete, got %d", len(listResp.Playlists))
	}
}

func TestPlaylistCoverAddAndReorder(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	ctx := context.Background()

	// Seed track t1 and its cover so fallback can be verified.
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         "t1",
		Title:      "First",
		Artist:     "Artist",
		FileExt:    domain.ExtMP3,
		MimeType:   "audio/mpeg",
		SourceType: domain.SourceManual,
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}
	fallbackPNG := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x01}
	if err := os.WriteFile(filepath.Join(srv.cfg.CoversDir, "t1.img"), fallbackPNG, 0o644); err != nil {
		t.Fatalf("write t1 cover: %v", err)
	}

	pl := domain.Playlist{
		ID:       "pl_edit_test",
		Name:     "Edit Test",
		TrackIDs: []string{"t1", "t2"},
	}
	if err := repo.UpsertPlaylist(ctx, pl); err != nil {
		t.Fatalf("UpsertPlaylist: %v", err)
	}

	// 1. GET cover without custom playlist cover falls back to first track's cover.
	fbReq := httptest.NewRequest(http.MethodGet, "/api/playlists/"+pl.ID+"/cover", nil)
	fbRec := httptest.NewRecorder()
	srv.ServeHTTP(fbRec, fbReq)
	if fbRec.Code != http.StatusOK || !bytes.Equal(fbRec.Body.Bytes(), fallbackPNG) {
		t.Fatalf("fallback GET cover: status=%d len=%d", fbRec.Code, fbRec.Body.Len())
	}

	// 2. Reject invalid image, accept valid PNG upload.
	badReq := newMultipartRequest(t, http.MethodPost, "/api/playlists/"+pl.ID+"/cover", "file", "bad.html", []byte("<html>no</html>"), nil)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid playlist cover status=%d, want 400", badRec.Code)
	}

	customPNG := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x02}
	upReq := newMultipartRequest(t, http.MethodPost, "/api/playlists/"+pl.ID+"/cover", "file", "cover.png", customPNG, nil)
	upRec := httptest.NewRecorder()
	srv.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("upload playlist cover status=%d body=%s", upRec.Code, upRec.Body.String())
	}

	covReq := httptest.NewRequest(http.MethodGet, "/api/playlists/"+pl.ID+"/cover", nil)
	covRec := httptest.NewRecorder()
	srv.ServeHTTP(covRec, covReq)
	if covRec.Code != http.StatusOK || !bytes.Equal(covRec.Body.Bytes(), customPNG) {
		t.Fatalf("custom GET cover: status=%d len=%d", covRec.Code, covRec.Body.Len())
	}

	// 3. Add tracks (ignores empty and duplicates).
	addReq := httptest.NewRequest(http.MethodPost, "/api/playlists/"+pl.ID+"/tracks", strings.NewReader(`{"track_ids":["", "t2", "t3", "t4", "t3"]}`))
	addRec := httptest.NewRecorder()
	srv.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("POST tracks status=%d body=%s", addRec.Code, addRec.Body.String())
	}
	var added domain.Playlist
	if err := json.Unmarshal(addRec.Body.Bytes(), &added); err != nil {
		t.Fatalf("unmarshal added: %v", err)
	}
	wantAdded := []string{"t1", "t2", "t3", "t4"}
	if len(added.TrackIDs) != len(wantAdded) {
		t.Fatalf("added TrackIDs=%v, want %v", added.TrackIDs, wantAdded)
	}
	for i := range wantAdded {
		if added.TrackIDs[i] != wantAdded[i] {
			t.Fatalf("added TrackIDs=%v, want %v", added.TrackIDs, wantAdded)
		}
	}

	// 4. Reorder tracks.
	reordReq := httptest.NewRequest(http.MethodPost, "/api/playlists/"+pl.ID+"/reorder", strings.NewReader(`{"track_ids":["t4", "t1", "t3"]}`))
	reordRec := httptest.NewRecorder()
	srv.ServeHTTP(reordRec, reordReq)
	if reordRec.Code != http.StatusOK {
		t.Fatalf("POST reorder status=%d body=%s", reordRec.Code, reordRec.Body.String())
	}
	var reordered domain.Playlist
	if err := json.Unmarshal(reordRec.Body.Bytes(), &reordered); err != nil {
		t.Fatalf("unmarshal reordered: %v", err)
	}
	wantReordered := []string{"t4", "t1", "t3"}
	if len(reordered.TrackIDs) != len(wantReordered) {
		t.Fatalf("reordered TrackIDs=%v, want %v", reordered.TrackIDs, wantReordered)
	}
	for i := range wantReordered {
		if reordered.TrackIDs[i] != wantReordered[i] {
			t.Fatalf("reordered TrackIDs=%v, want %v", reordered.TrackIDs, wantReordered)
		}
	}
}

func buildTestMP3WithID3v23(title, artist, album, trackNum, coverMIME string, cover []byte) []byte {
	frame := func(id string, body []byte) []byte {
		var b bytes.Buffer
		b.WriteString(id)
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], uint32(len(body)))
		b.Write(sz[:])
		b.Write([]byte{0x00, 0x00})
		b.Write(body)
		return b.Bytes()
	}
	textFrame := func(id, val string) []byte {
		body := make([]byte, 1+len(val))
		body[0] = 0x00
		copy(body[1:], val)
		return frame(id, body)
	}

	var frames bytes.Buffer
	if title != "" {
		frames.Write(textFrame("TIT2", title))
	}
	if artist != "" {
		frames.Write(textFrame("TPE1", artist))
	}
	if album != "" {
		frames.Write(textFrame("TALB", album))
	}
	if trackNum != "" {
		frames.Write(textFrame("TRCK", trackNum))
	}
	if len(cover) > 0 {
		var apic bytes.Buffer
		apic.WriteByte(0x00)
		apic.WriteString(coverMIME)
		apic.WriteByte(0x00)
		apic.WriteByte(0x03)
		apic.WriteByte(0x00)
		apic.Write(cover)
		frames.Write(frame("APIC", apic.Bytes()))
	}

	n := frames.Len()
	var out bytes.Buffer
	out.WriteString("ID3")
	out.Write([]byte{
		0x03, 0x00, 0x00,
		byte((n >> 21) & 0x7F),
		byte((n >> 14) & 0x7F),
		byte((n >> 7) & 0x7F),
		byte(n & 0x7F),
	})
	out.Write(frames.Bytes())
	out.Write([]byte{0xFF, 0xFB, 0x90, 0x00})
	return out.Bytes()
}

func TestImportFileEmbeddedTagsAndLazyCoverExtraction(t *testing.T) {
	srv, repo := newTestServer(t, nil)

	pngCover := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R',
	}
	mp3Data := buildTestMP3WithID3v23(
		"Midnight Echoes",
		"Velvet Wave",
		"After Hours",
		"5",
		"image/png",
		pngCover,
	)

	// Upload without title/artist/album/track_number form fields.
	req := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "raw_upload_name.mp3", mp3Data, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/file: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var created domain.Track
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal track: %v", err)
	}
	wantID := domain.GenerateTrackID("Velvet Wave", "Midnight Echoes")
	if created.ID != wantID {
		t.Fatalf("ID=%q, want %q", created.ID, wantID)
	}
	if created.Title != "Midnight Echoes" || created.Artist != "Velvet Wave" || created.Album != "After Hours" || created.TrackNumber != 5 {
		t.Fatalf("unexpected extracted metadata: %+v", created)
	}

	// Cover should be extracted on import and served by GET /api/tracks/{id}/cover.
	covReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+created.ID+"/cover", nil)
	covRec := httptest.NewRecorder()
	srv.ServeHTTP(covRec, covReq)
	if covRec.Code != http.StatusOK {
		t.Fatalf("GET cover after import: status=%d, want 200", covRec.Code)
	}
	if ct := covRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("GET cover Content-Type=%q, want image/png", ct)
	}
	if !bytes.Equal(covRec.Body.Bytes(), pngCover) {
		t.Fatalf("GET cover payload mismatch")
	}

	// Remove cover file from disk and verify lazy extraction on GET /api/tracks/{id}/cover.
	coverPath := filepath.Join(srv.cfg.CoversDir, created.ID+".img")
	if err := os.Remove(coverPath); err != nil {
		t.Fatalf("Remove cover: %v", err)
	}

	lazyReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+created.ID+"/cover", nil)
	lazyRec := httptest.NewRecorder()
	srv.ServeHTTP(lazyRec, lazyReq)
	if lazyRec.Code != http.StatusOK {
		t.Fatalf("GET cover (lazy): status=%d, want 200", lazyRec.Code)
	}
	if ct := lazyRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("GET cover (lazy) Content-Type=%q, want image/png", ct)
	}
	if !bytes.Equal(lazyRec.Body.Bytes(), pngCover) {
		t.Fatalf("GET cover (lazy) payload mismatch")
	}
	savedCover, err := os.ReadFile(coverPath)
	if err != nil || !bytes.Equal(savedCover, pngCover) {
		t.Fatalf("expected lazy extraction to persist cover to %s: err=%v", coverPath, err)
	}

	// Also verify fallback to AudioDir/<id>.<ext> when local_cache entry is absent.
	if err := os.Remove(coverPath); err != nil {
		t.Fatalf("Remove cover second time: %v", err)
	}
	if err := repo.DeleteTrack(context.Background(), created.ID); err != nil {
		t.Fatalf("DeleteTrack: %v", err)
	}
	created.AddedAt = time.Now().UTC()
	created.UpdatedAt = created.AddedAt
	if err := repo.UpsertTrack(context.Background(), created); err != nil {
		t.Fatalf("UpsertTrack without cache: %v", err)
	}

	fallbackReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+created.ID+"/cover", nil)
	fallbackRec := httptest.NewRecorder()
	srv.ServeHTTP(fallbackRec, fallbackReq)
	if fallbackRec.Code != http.StatusOK || fallbackRec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(fallbackRec.Body.Bytes(), pngCover) {
		t.Fatalf("GET cover (AudioDir fallback): status=%d ct=%q len=%d", fallbackRec.Code, fallbackRec.Header().Get("Content-Type"), fallbackRec.Body.Len())
	}
}

func TestReorderTracksAndAlbumFilterSorting(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	tracks := []domain.Track{
		{ID: "t-zero", Title: "Bonus Track", Artist: "Artist A", Album: "Album One", TrackNumber: 0, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "t-two", Title: "Alpha Second", Artist: "Artist A", Album: "Album One", TrackNumber: 2, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "t-one", Title: "Zeta First", Artist: "Artist A", Album: "Album One", TrackNumber: 1, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "t-other", Title: "Other Song", Artist: "Artist B", Album: "Album Two", TrackNumber: 1, FileExt: domain.ExtMP3, AddedAt: now, UpdatedAt: now},
	}
	for _, tr := range tracks {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack(%s): %v", tr.ID, err)
		}
	}

	// Verify GET /api/tracks?album=album one (case-insensitive) sorts #1, #2, then #0.
	listReq := httptest.NewRequest(http.MethodGet, "/api/tracks?album=album%20one", nil)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/tracks?album=...: status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Tracks []domain.Track `json:"tracks"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal listResp: %v", err)
	}
	if len(listResp.Tracks) != 3 {
		t.Fatalf("got %d tracks, want 3", len(listResp.Tracks))
	}
	if listResp.Tracks[0].ID != "t-one" || listResp.Tracks[1].ID != "t-two" || listResp.Tracks[2].ID != "t-zero" {
		t.Fatalf("unexpected initial order: %+v", listResp.Tracks)
	}

	// Reorder via POST /api/tracks/reorder.
	reorderBody := `{"track_ids":["t-zero","t-two","t-one"],"start_at":1}`
	reorderReq := httptest.NewRequest(http.MethodPost, "/api/tracks/reorder", strings.NewReader(reorderBody))
	reorderReq.Header.Set("Content-Type", "application/json")
	reorderRec := httptest.NewRecorder()
	srv.ServeHTTP(reorderRec, reorderReq)
	if reorderRec.Code != http.StatusOK {
		t.Fatalf("POST /api/tracks/reorder: status=%d body=%s", reorderRec.Code, reorderRec.Body.String())
	}
	var reorderResp struct {
		Updated int `json:"updated"`
	}
	if err := json.Unmarshal(reorderRec.Body.Bytes(), &reorderResp); err != nil {
		t.Fatalf("unmarshal reorderResp: %v", err)
	}
	if reorderResp.Updated != 3 {
		t.Fatalf("updated=%d, want 3", reorderResp.Updated)
	}

	// Verify GET /api/tracks?album=... returns them in the new order with updated TrackNumbers.
	listReq2 := httptest.NewRequest(http.MethodGet, "/api/tracks?album=Album+One", nil)
	listRec2 := httptest.NewRecorder()
	srv.ServeHTTP(listRec2, listReq2)
	if err := json.Unmarshal(listRec2.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal listResp2: %v", err)
	}
	if listResp.Tracks[0].ID != "t-zero" || listResp.Tracks[0].TrackNumber != 1 ||
		listResp.Tracks[1].ID != "t-two" || listResp.Tracks[1].TrackNumber != 2 ||
		listResp.Tracks[2].ID != "t-one" || listResp.Tracks[2].TrackNumber != 3 {
		t.Fatalf("unexpected reordered tracks: %+v", listResp.Tracks)
	}

	// Unknown track ID returns 404.
	missingReq := httptest.NewRequest(http.MethodPost, "/api/tracks/reorder", strings.NewReader(`{"track_ids":["does-not-exist"]}`))
	missingReq.Header.Set("Content-Type", "application/json")
	missingRec := httptest.NewRecorder()
	srv.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown track, got %d", missingRec.Code)
	}
}

func TestStripTitlePrefix(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	tracks := []domain.Track{
		{ID: "bcnr-1", Title: "Black Country, New Road - Intro", Artist: "Black Country, New Road", Album: "Ants From Up There", TrackNumber: 1, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "bcnr-2", Title: "Chaos Space Marine", Artist: "Black Country, New Road", Album: "Ants From Up There", TrackNumber: 2, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "other-1", Title: "Other Artist - Keep Me", Artist: "Other Artist", Album: "Other Album", TrackNumber: 1, FileExt: domain.ExtMP3, AddedAt: now, UpdatedAt: now},
	}
	for _, tr := range tracks {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack(%s): %v", tr.ID, err)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/api/albums/strip-prefix", strings.NewReader(`{"album":"Ants From Up There"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/albums/strip-prefix: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Updated int `json:"updated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal strip-prefix resp: %v", err)
	}
	if resp.Updated != 1 {
		t.Fatalf("updated=%d, want 1", resp.Updated)
	}

	tr1, err := repo.GetTrackByID(ctx, "bcnr-1")
	if err != nil {
		t.Fatalf("GetTrackByID(bcnr-1): %v", err)
	}
	if tr1.Title != "Intro" {
		t.Fatalf("bcnr-1 title=%q, want %q", tr1.Title, "Intro")
	}

	trOther, err := repo.GetTrackByID(ctx, "other-1")
	if err != nil {
		t.Fatalf("GetTrackByID(other-1): %v", err)
	}
	if trOther.Title != "Other Artist - Keep Me" {
		t.Fatalf("other-1 title=%q, want untouched", trOther.Title)
	}

	// Also verify custom prefix stripping.
	reqCustom := httptest.NewRequest(http.MethodPost, "/api/albums/strip-prefix", strings.NewReader(`{"album":"Other Album","prefix":"Other Artist -"}`))
	reqCustom.Header.Set("Content-Type", "application/json")
	recCustom := httptest.NewRecorder()
	srv.ServeHTTP(recCustom, reqCustom)
	if recCustom.Code != http.StatusOK {
		t.Fatalf("custom strip-prefix: status=%d body=%s", recCustom.Code, recCustom.Body.String())
	}
	trOther2, _ := repo.GetTrackByID(ctx, "other-1")
	if trOther2.Title != "Keep Me" {
		t.Fatalf("other-1 after custom prefix=%q, want %q", trOther2.Title, "Keep Me")
	}
}

func TestCleanFilenameTitleAndImportFallback(t *testing.T) {
	cases := []struct {
		stem   string
		artist string
		want   string
	}{
		{"01 - Intro", "Unknown Artist", "Intro"},
		{"01. Intro", "", "Intro"},
		{"1 Intro", "Some Artist", "Intro"},
		{"Black Country, New Road - Intro", "Black Country, New Road", "Intro"},
		{"01 - black country, new road — Concorde", "Black Country, New Road", "Concorde"},
		{"Unknown Artist - Keep Prefix", "Unknown Artist", "Unknown Artist - Keep Prefix"},
		{"01", "Artist", "01"},
	}
	for _, tc := range cases {
		if got := cleanFilenameTitle(tc.stem, tc.artist); got != tc.want {
			t.Errorf("cleanFilenameTitle(%q, %q) = %q, want %q", tc.stem, tc.artist, got, tc.want)
		}
	}

	srv, _ := newTestServer(t, nil)

	// Single file import without ID3 title.
	req := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "01 - Black Country, New Road - Intro.flac", []byte("fLaC-mock"), map[string]string{
		"artist": "Black Country, New Road",
		"album":  "Ants From Up There",
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/file: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created domain.Track
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if created.Title != "Intro" {
		t.Fatalf("imported file title=%q, want %q", created.Title, "Intro")
	}

	// Zip import without ID3 titles.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, data := range map[string]string{
		"01 - Velvet Wave - Sunrise.flac": "fLaC-1",
		"02. Sunset.flac":                 "fLaC-2",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip.Create: %v", err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatalf("zip.Write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}

	zipReq := newMultipartRequest(t, http.MethodPost, "/api/import/zip", "file", "velvet.zip", zipBuf.Bytes(), map[string]string{
		"artist": "Velvet Wave",
		"album":  "Golden Hour",
	})
	zipRec := httptest.NewRecorder()
	srv.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/zip: status=%d body=%s", zipRec.Code, zipRec.Body.String())
	}
	var zipResp struct {
		Tracks []domain.Track `json:"tracks"`
	}
	if err := json.Unmarshal(zipRec.Body.Bytes(), &zipResp); err != nil {
		t.Fatalf("unmarshal zipResp: %v", err)
	}
	if len(zipResp.Tracks) != 2 {
		t.Fatalf("zip imported %d tracks, want 2", len(zipResp.Tracks))
	}
	if zipResp.Tracks[0].Title != "Sunrise" || zipResp.Tracks[1].Title != "Sunset" {
		t.Fatalf("unexpected zip titles: %q, %q", zipResp.Tracks[0].Title, zipResp.Tracks[1].Title)
	}
}

func TestUploadAlbumCover(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	for _, tr := range []domain.Track{
		{ID: "cc-1", Title: "Untrust Us", Artist: "Crystal Castles", Album: "Crystal Castles", TrackNumber: 1, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "cc-2", Title: "Alice Practice", Artist: "Crystal Castles", Album: "Crystal Castles", TrackNumber: 2, FileExt: domain.ExtFLAC, AddedAt: now, UpdatedAt: now},
		{ID: "other-1", Title: "Other", Artist: "Other", Album: "Other Album", TrackNumber: 1, FileExt: domain.ExtMP3, AddedAt: now, UpdatedAt: now},
	} {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack(%s): %v", tr.ID, err)
		}
	}

	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	req := newMultipartRequest(t, http.MethodPost, "/api/albums/cover", "file", "cover.png", pngBytes, map[string]string{
		"album": "crystal castles",
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/albums/cover: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Updated int `json:"updated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal resp: %v", err)
	}
	if resp.Updated != 2 {
		t.Fatalf("updated=%d, want 2", resp.Updated)
	}

	for _, id := range []string{"cc-1", "cc-2"} {
		coverReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+id+"/cover", nil)
		coverRec := httptest.NewRecorder()
		srv.ServeHTTP(coverRec, coverReq)
		if coverRec.Code != http.StatusOK || coverRec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("GET /api/tracks/%s/cover: status=%d ct=%q", id, coverRec.Code, coverRec.Header().Get("Content-Type"))
		}
	}

	// Unrelated album must not get the cover.
	otherReq := httptest.NewRequest(http.MethodGet, "/api/tracks/other-1/cover", nil)
	otherRec := httptest.NewRecorder()
	srv.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for other-1 cover, got %d", otherRec.Code)
	}

	// Invalid image payload must be rejected.
	badReq := newMultipartRequest(t, http.MethodPost, "/api/albums/cover", "file", "bad.html", []byte("<html>nope</html>"), map[string]string{
		"album": "Crystal Castles",
	})
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid image, got %d", badRec.Code)
	}
}

type mockInspectingResolver struct {
	mockResolver
	inspectFn func(ctx context.Context, rawURL string) (domain.AudioCandidate, error)
}

func (m *mockInspectingResolver) InspectURL(ctx context.Context, rawURL string) (domain.AudioCandidate, error) {
	if m.inspectFn != nil {
		return m.inspectFn(ctx, rawURL)
	}
	return domain.AudioCandidate{}, nil
}

func TestImportURL_AutoInspectMetadataAndCover(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer imgSrv.Close()

	res := &mockInspectingResolver{
		mockResolver: mockResolver{
			fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
				p := filepath.Join(destDir, "yt_track.webm")
				if err := os.WriteFile(p, []byte("webm-audio"), 0o644); err != nil {
					return "", "", err
				}
				return p, domain.FileExt("webm"), nil
			},
		},
		inspectFn: func(ctx context.Context, rawURL string) (domain.AudioCandidate, error) {
			return domain.AudioCandidate{
				Provider:     domain.SourceYouTube,
				Title:        "Rare Unreleased Song",
				Artist:       "Underground Artist",
				Album:        "Bootleg Tape",
				DurationSec:  195,
				WebpageURL:   rawURL,
				ThumbnailURL: imgSrv.URL + "/thumb.png",
			}, nil
		},
	}

	srv, _ := newTestServer(t, res)
	req := httptest.NewRequest(http.MethodPost, "/api/import/url", strings.NewReader(`{"url":"https://www.youtube.com/watch?v=8Ft8OLulKoo"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/url: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var track domain.Track
	if err := json.Unmarshal(rec.Body.Bytes(), &track); err != nil {
		t.Fatalf("unmarshal track: %v", err)
	}
	if track.Title != "Rare Unreleased Song" || track.Artist != "Underground Artist" || track.Album != "Bootleg Tape" {
		t.Fatalf("unexpected inspected metadata: %+v", track)
	}
	if track.DurationSec != 195 || track.MimeType != "audio/webm" {
		t.Fatalf("unexpected duration/mime: dur=%d mime=%q", track.DurationSec, track.MimeType)
	}

	coverReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+track.ID+"/cover", nil)
	coverRec := httptest.NewRecorder()
	srv.ServeHTTP(coverRec, coverReq)
	if coverRec.Code != http.StatusOK || coverRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET /api/tracks/%s/cover: status=%d ct=%q", track.ID, coverRec.Code, coverRec.Header().Get("Content-Type"))
	}
}

func TestImportLocalFolder_TorrentStructureAndCover(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	srcRoot := t.TempDir()

	albumADir := filepath.Join(srcRoot, "1999 - Album A [FLAC]")
	albumBDir := filepath.Join(srcRoot, "2001 - Album B (WEB)")
	scansDir := filepath.Join(albumBDir, "Scans")
	for _, d := range []string{albumADir, scansDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", d, err)
		}
	}

	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	if err := os.WriteFile(filepath.Join(albumADir, "cover.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write cover.png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scansDir, "front.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write front.png: %v", err)
	}

	trackFiles := []string{
		filepath.Join(albumADir, "01. Intro.flac"),
		filepath.Join(albumADir, "02 - Main Song.flac"),
		filepath.Join(albumBDir, "01. Finale.mp3"),
	}
	for _, p := range trackFiles {
		if err := os.WriteFile(p, []byte("mock-audio-"+filepath.Base(p)), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"path":   srcRoot,
		"artist": "Test Band",
		"move":   false,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/import/folder", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/folder: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Imported int            `json:"imported"`
		Tracks   []domain.Track `json:"tracks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal resp: %v", err)
	}
	if resp.Imported != 3 || len(resp.Tracks) != 3 {
		t.Fatalf("imported=%d tracks=%d, want 3", resp.Imported, len(resp.Tracks))
	}

	// Verify original files remain intact when move=false.
	for _, p := range trackFiles {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected source file %s to remain when move=false: %v", p, err)
		}
	}

	// Verify release tags stripped from folder-derived album names and cover auto-picked.
	for _, tr := range resp.Tracks {
		if strings.Contains(tr.Album, "[FLAC]") || strings.Contains(tr.Album, "(WEB)") {
			t.Fatalf("expected release tags stripped from album name, got %q", tr.Album)
		}
		cReq := httptest.NewRequest(http.MethodGet, "/api/tracks/"+tr.ID+"/cover", nil)
		cRec := httptest.NewRecorder()
		srv.ServeHTTP(cRec, cReq)
		if cRec.Code != http.StatusOK || cRec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("expected folder cover for %s (%s): status=%d ct=%q", tr.Title, tr.ID, cRec.Code, cRec.Header().Get("Content-Type"))
		}
	}

	// Non-existent folder returns 400.
	badReq := httptest.NewRequest(http.MethodPost, "/api/import/folder", strings.NewReader(`{"path":"/does/not/exist/at/all"}`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing folder, got %d", badRec.Code)
	}
}

func TestImportFile_PopulatesDuration(t *testing.T) {
	srv, repo := newTestServer(t, nil)

	// 1. Valid minimal FLAC: 44100 Hz, 441000 samples -> 10 seconds
	var flacBuf bytes.Buffer
	flacBuf.WriteString("fLaC")
	flacBuf.Write([]byte{0x80, 0x00, 0x00, 34})
	var streamInfo [34]byte
	packed := (uint64(44100) << 44) | (uint64(1) << 41) | (uint64(15) << 36) | uint64(441000)
	binary.BigEndian.PutUint64(streamInfo[10:18], packed)
	flacBuf.Write(streamInfo[:])

	flacReq := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "duration_test.flac", flacBuf.Bytes(), map[string]string{
		"title":  "FLAC Duration",
		"artist": "Probe Artist",
	})
	flacRec := httptest.NewRecorder()
	srv.ServeHTTP(flacRec, flacReq)
	if flacRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/file (flac): status=%d body=%s", flacRec.Code, flacRec.Body.String())
	}
	var flacTrack domain.Track
	if err := json.Unmarshal(flacRec.Body.Bytes(), &flacTrack); err != nil {
		t.Fatalf("unmarshal flac track: %v", err)
	}
	if flacTrack.DurationSec != 10 {
		t.Fatalf("flac DurationSec=%d, want 10", flacTrack.DurationSec)
	}
	storedFLAC, err := repo.GetTrackByID(context.Background(), flacTrack.ID)
	if err != nil || storedFLAC.DurationSec != 10 {
		t.Fatalf("stored flac DurationSec=%v err=%v, want 10", storedFLAC, err)
	}

	// 2. Valid minimal WAV: byteRate 176400, dataSize 882000 -> 5 seconds
	var wavBuf bytes.Buffer
	wavBuf.WriteString("RIFF")
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint32(36+882000))
	wavBuf.WriteString("WAVE")
	wavBuf.WriteString("fmt ")
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint32(44100))
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint32(176400))
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint16(4))
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint16(16))
	wavBuf.WriteString("data")
	_ = binary.Write(&wavBuf, binary.LittleEndian, uint32(882000))

	wavReq := newMultipartRequest(t, http.MethodPost, "/api/import/file", "file", "duration_test.wav", wavBuf.Bytes(), map[string]string{
		"title":  "WAV Duration",
		"artist": "Probe Artist",
	})
	wavRec := httptest.NewRecorder()
	srv.ServeHTTP(wavRec, wavReq)
	if wavRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/file (wav): status=%d body=%s", wavRec.Code, wavRec.Body.String())
	}
	var wavTrack domain.Track
	if err := json.Unmarshal(wavRec.Body.Bytes(), &wavTrack); err != nil {
		t.Fatalf("unmarshal wav track: %v", err)
	}
	if wavTrack.DurationSec != 5 {
		t.Fatalf("wav DurationSec=%d, want 5", wavTrack.DurationSec)
	}
}

func TestImportSpotifyCSVAndZipFilter(t *testing.T) {
	ctx := context.Background()
	csvThink := "Track URI,Track Name,Artist Name(s),Album Name,Duration (ms)\n" +
		"spotify:track:111,Think Track 1,Artist A,Album A,180000\n" +
		"spotify:track:222,Think Track 2,Artist B,Album B,210000\n"
	csvOther := "Track URI,Track Name,Artist Name(s),Album Name,Duration (ms)\n" +
		"spotify:track:333,Other Track,Artist C,Album C,150000\n"

	// 1. Direct Exportify CSV import with playlist_filter: "думайте".
	srv1, repo1 := newTestServer(t, nil)
	csvReq := newMultipartRequest(t, http.MethodPost, "/api/import/spotify", "file", "думайте.csv", []byte(csvThink), map[string]string{
		"playlist_filter": "думайте",
	})
	csvRec := httptest.NewRecorder()
	srv1.ServeHTTP(csvRec, csvReq)
	if csvRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/spotify (csv): status=%d body=%s", csvRec.Code, csvRec.Body.String())
	}

	var csvResp struct {
		TracksImported    int               `json:"tracks_imported"`
		PlaylistsImported int               `json:"playlists_imported"`
		Playlists         []domain.Playlist `json:"playlists"`
	}
	if err := json.Unmarshal(csvRec.Body.Bytes(), &csvResp); err != nil {
		t.Fatalf("unmarshal csv response: %v", err)
	}
	if csvResp.TracksImported != 2 || csvResp.PlaylistsImported != 1 {
		t.Fatalf("unexpected csv counts: %+v", csvResp)
	}

	tracks1, err := repo1.ListAllTracks(ctx)
	if err != nil || len(tracks1) != 2 {
		t.Fatalf("ListAllTracks(csv): len=%d err=%v", len(tracks1), err)
	}
	for _, tr := range tracks1 {
		if tr.FileSizeBytes != 0 || tr.FileExt != "" {
			t.Fatalf("expected virtual track with 0 bytes, got %+v", tr)
		}
		if lc, err := repo1.GetLocalCache(ctx, tr.ID); err != nil || lc != nil {
			t.Fatalf("expected nil local_cache for %s, got lc=%+v err=%v", tr.ID, lc, err)
		}
	}
	pls1, err := repo1.ListPlaylists(ctx)
	if err != nil || len(pls1) != 1 || pls1[0].Name != "думайте" {
		t.Fatalf("ListPlaylists(csv): %+v err=%v", pls1, err)
	}

	// 2. Zip import with playlist_filter: "думайте" (excludes other.csv).
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, content := range map[string]string{
		"думайте.csv": csvThink,
		"other.csv":   csvOther,
	} {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}

	srv2, repo2 := newTestServer(t, nil)
	zipReq := newMultipartRequest(t, http.MethodPost, "/api/import/spotify", "file", "export.zip", zipBuf.Bytes(), map[string]string{
		"playlist_filter": "думайте",
	})
	zipRec := httptest.NewRecorder()
	srv2.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/import/spotify (zip): status=%d body=%s", zipRec.Code, zipRec.Body.String())
	}

	var zipResp struct {
		TracksImported    int               `json:"tracks_imported"`
		PlaylistsImported int               `json:"playlists_imported"`
		Playlists         []domain.Playlist `json:"playlists"`
	}
	if err := json.Unmarshal(zipRec.Body.Bytes(), &zipResp); err != nil {
		t.Fatalf("unmarshal zip response: %v", err)
	}
	if zipResp.TracksImported != 2 || zipResp.PlaylistsImported != 1 {
		t.Fatalf("unexpected zip counts: %+v", zipResp)
	}

	tracks2, err := repo2.ListAllTracks(ctx)
	if err != nil || len(tracks2) != 2 {
		t.Fatalf("ListAllTracks(zip): len=%d err=%v", len(tracks2), err)
	}
	for _, tr := range tracks2 {
		if lc, err := repo2.GetLocalCache(ctx, tr.ID); err != nil || lc != nil {
			t.Fatalf("expected 0 entries in local_cache for %s, got lc=%+v err=%v", tr.ID, lc, err)
		}
	}
	pls2, err := repo2.ListPlaylists(ctx)
	if err != nil || len(pls2) != 1 || pls2[0].Name != "думайте" {
		t.Fatalf("ListPlaylists(zip): %+v err=%v", pls2, err)
	}
}

func TestSearchAndAddVirtual(t *testing.T) {
	ctx := context.Background()
	res := &mockResolver{
		searchFn: func(_ context.Context, query string) ([]domain.AudioCandidate, error) {
			return []domain.AudioCandidate{
				{
					Provider:    domain.SourceYouTube,
					Title:       "External Hit (" + query + ")",
					Artist:      "Ext Artist",
					Album:       "Ext Album",
					DurationSec: 195,
					WebpageURL:  "https://youtube.com/watch?v=abc123",
				},
			}, nil
		},
		fetchFn: func(_ context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			p := filepath.Join(destDir, "fetched.mp3")
			if err := os.WriteFile(p, []byte("ID3-mock-audio-data"), 0o644); err != nil {
				return "", "", err
			}
			return p, domain.ExtMP3, nil
		},
	}

	srv, repo := newTestServer(t, res)
	localID := domain.GenerateTrackID("Local Artist", "Local Resonance")
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         localID,
		Title:      "Local Resonance",
		Artist:     "Local Artist",
		SourceType: domain.SourceManual,
		AddedAt:    time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	// 1. GET /api/search?q=Resonance
	searchReq := httptest.NewRequest(http.MethodGet, "/api/search?q=Resonance", nil)
	searchRec := httptest.NewRecorder()
	srv.ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("GET /api/search: status=%d body=%s", searchRec.Code, searchRec.Body.String())
	}

	var searchResp struct {
		Local    []domain.Track          `json:"local"`
		External []domain.AudioCandidate `json:"external"`
	}
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchResp); err != nil {
		t.Fatalf("unmarshal search response: %v", err)
	}
	if len(searchResp.Local) != 1 || searchResp.Local[0].ID != localID {
		t.Fatalf("unexpected local search results: %+v", searchResp.Local)
	}
	if len(searchResp.External) != 1 || searchResp.External[0].Provider != domain.SourceYouTube {
		t.Fatalf("unexpected external search results: %+v", searchResp.External)
	}

	// 2. POST /api/library/add-virtual with download=false -> 0 MB, no local_cache.
	virtBody, _ := json.Marshal(map[string]any{
		"candidate": searchResp.External[0],
		"download":  false,
		"star":      true,
	})
	virtReq := httptest.NewRequest(http.MethodPost, "/api/library/add-virtual", bytes.NewReader(virtBody))
	virtReq.Header.Set("Content-Type", "application/json")
	virtRec := httptest.NewRecorder()
	srv.ServeHTTP(virtRec, virtReq)
	if virtRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/library/add-virtual (virtual): status=%d body=%s", virtRec.Code, virtRec.Body.String())
	}

	var virtTrack domain.Track
	if err := json.Unmarshal(virtRec.Body.Bytes(), &virtTrack); err != nil {
		t.Fatalf("unmarshal virtual track: %v", err)
	}
	if virtTrack.FileSizeBytes != 0 || virtTrack.FileExt != "" || !virtTrack.IsStarred {
		t.Fatalf("expected virtual starred 0-byte track, got %+v", virtTrack)
	}
	if lc, err := repo.GetLocalCache(ctx, virtTrack.ID); err != nil || lc != nil {
		t.Fatalf("expected GetLocalCache == nil, got lc=%+v err=%v", lc, err)
	}

	// 3. POST /api/library/add-virtual with download=true -> cached with IsPinned=false.
	dlBody, _ := json.Marshal(map[string]any{
		"candidate": domain.AudioCandidate{
			Provider:    domain.SourceYouTube,
			Title:       "Downloaded Track",
			Artist:      "DL Artist",
			DurationSec: 120,
			WebpageURL:  "https://youtube.com/watch?v=dl123",
		},
		"download": true,
		"star":     false,
	})
	dlReq := httptest.NewRequest(http.MethodPost, "/api/library/add-virtual", bytes.NewReader(dlBody))
	dlReq.Header.Set("Content-Type", "application/json")
	dlRec := httptest.NewRecorder()
	srv.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/library/add-virtual (download): status=%d body=%s", dlRec.Code, dlRec.Body.String())
	}
	var dlTrack domain.Track
	if err := json.Unmarshal(dlRec.Body.Bytes(), &dlTrack); err != nil {
		t.Fatalf("unmarshal downloaded track: %v", err)
	}
	if dlTrack.FileSizeBytes == 0 || dlTrack.FileExt != domain.ExtMP3 {
		t.Fatalf("expected downloaded mp3 track, got %+v", dlTrack)
	}
	if lc, err := repo.GetLocalCache(ctx, dlTrack.ID); err != nil || lc == nil || lc.IsPinned {
		t.Fatalf("expected unpinned local_cache entry, got lc=%+v err=%v", lc, err)
	}
}

type mockCloudSync struct {
	uploadedAudio map[string]string
	uploadedCover map[string]string
}

func (m *mockCloudSync) EnsureFolderStructure(ctx context.Context) error { return nil }
func (m *mockCloudSync) UploadTrackAudio(ctx context.Context, trackID string, localPath string, ext domain.FileExt) (string, int64, error) {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return "", 0, err
	}
	if m.uploadedAudio == nil {
		m.uploadedAudio = make(map[string]string)
	}
	id := "gdrive-audio-" + trackID
	m.uploadedAudio[trackID] = id
	return id, int64(len(data)), nil
}
func (m *mockCloudSync) UploadCoverImage(ctx context.Context, trackID string, r io.Reader) (string, error) {
	if m.uploadedCover == nil {
		m.uploadedCover = make(map[string]string)
	}
	id := "gdrive-cover-" + trackID
	m.uploadedCover[trackID] = id
	return id, nil
}
func (m *mockCloudSync) DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}
func (m *mockCloudSync) PublishCatalogManifest(ctx context.Context, manifest domain.CatalogManifest) error {
	return nil
}
func (m *mockCloudSync) PullAndAckPlayEvents(ctx context.Context) ([]domain.PlayEvent, error) {
	return nil, nil
}

func TestHydratePlaylist_DownloadsUploadsAndEvictsLRU(t *testing.T) {
	ctx := context.Background()
	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	tmp := t.TempDir()
	audioDir := filepath.Join(tmp, "audio")
	coversDir := filepath.Join(tmp, "covers")
	tempDir := filepath.Join(tmp, "tmp")

	// Seed an older cloud-backed cached track that should be evicted when MaxCacheBytes is exceeded.
	oldTrackID := domain.GenerateTrackID("Old Artist", "Old Song")
	oldPath := filepath.Join(audioDir, oldTrackID+".mp3")
	if err := os.MkdirAll(audioDir, 0o755); err != nil {
		t.Fatalf("mkdir audioDir: %v", err)
	}
	if err := os.WriteFile(oldPath, bytes.Repeat([]byte("A"), 200), 0o644); err != nil {
		t.Fatalf("write old audio: %v", err)
	}
	oldTime := time.Now().UTC().Add(-2 * time.Hour)
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:            oldTrackID,
		Title:         "Old Song",
		Artist:        "Old Artist",
		DurationSec:   180,
		FileExt:       domain.ExtMP3,
		MimeType:      "audio/mpeg",
		FileSizeBytes: 200,
		SourceType:    domain.SourceYouTube,
		GDriveFileID:  "gdrive-old-track",
		AddedAt:       oldTime,
		UpdatedAt:     oldTime,
	}); err != nil {
		t.Fatalf("UpsertTrack(old): %v", err)
	}
	if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        oldTrackID,
		LocalPath:      oldPath,
		SizeBytes:      200,
		LastAccessedAt: oldTime,
		IsPinned:       false,
	}); err != nil {
		t.Fatalf("UpsertLocalCache(old): %v", err)
	}

	// Seed 2 virtual tracks in a playlist.
	t1 := domain.Track{
		ID:          domain.GenerateTrackID("Daft Punk", "Instant Crush"),
		Title:       "Instant Crush",
		Artist:      "Daft Punk",
		DurationSec: 337,
		SourceType:  domain.SourceManual,
		AddedAt:     time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	t2 := domain.Track{
		ID:          domain.GenerateTrackID("Justice", "Genesis"),
		Title:       "Genesis",
		Artist:      "Justice",
		DurationSec: 234,
		SourceType:  domain.SourceManual,
		AddedAt:     time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	for _, tr := range []domain.Track{t1, t2} {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack(%s): %v", tr.ID, err)
		}
	}
	if err := repo.UpsertPlaylist(ctx, domain.Playlist{
		ID:       "pl-hydrate",
		Name:     "Hydrate Me",
		TrackIDs: []string{t1.ID, t2.ID},
	}); err != nil {
		t.Fatalf("UpsertPlaylist: %v", err)
	}

	var fetchedURLs []string
	res := &mockResolver{
		searchFn: func(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
			if strings.Contains(query, "Instant Crush") {
				return []domain.AudioCandidate{
					{
						Provider:    domain.SourceYouTube,
						Title:       "Instant Crush (Live Cover)",
						Artist:      "Random Cover Band",
						DurationSec: 336,
						WebpageURL:  "https://example.com/trap-live-cover",
					},
					{
						Provider:    domain.SourceYouTube,
						Title:       "Instant Crush",
						Artist:      "Daft Punk",
						DurationSec: 337,
						WebpageURL:  "https://example.com/clean-instant-crush",
					},
				}, nil
			}
			return []domain.AudioCandidate{
				{
					Provider:    domain.SourceYouTube,
					Title:       "Genesis",
					Artist:      "Justice",
					DurationSec: 234,
					WebpageURL:  "https://example.com/clean-genesis",
				},
			}, nil
		},
		fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			fetchedURLs = append(fetchedURLs, cand.WebpageURL)
			f, err := os.CreateTemp(destDir, "fetched-*.mp3")
			if err != nil {
				return "", "", err
			}
			_, _ = f.Write(bytes.Repeat([]byte("B"), 150))
			_ = f.Close()
			return f.Name(), domain.ExtMP3, nil
		},
	}
	cloud := &mockCloudSync{}

	srv, err := NewServer(Config{
		AudioDir:        audioDir,
		CoversDir:       coversDir,
		TempDir:         tempDir,
		DownloadTimeout: 10 * time.Second,
		MaxCacheBytes:   350, // Old(200) + T1(150) = 350; adding T2(150) -> 500 > 350 -> evicts Old(200)
		HydrateDelay:    1 * time.Millisecond,
	}, repo, res, cloud)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	reqBody, _ := json.Marshal(map[string]string{"playlist_id": "pl-hydrate"})
	startReq := httptest.NewRequest(http.MethodPost, "/api/hydrate", bytes.NewReader(reqBody))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	srv.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/hydrate: status=%d body=%s", startRec.Code, startRec.Body.String())
	}

	var status hydrateStatusResponse
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		stReq := httptest.NewRequest(http.MethodGet, "/api/hydrate/status", nil)
		stRec := httptest.NewRecorder()
		srv.ServeHTTP(stRec, stReq)
		if stRec.Code != http.StatusOK {
			t.Fatalf("GET /api/hydrate/status: status=%d body=%s", stRec.Code, stRec.Body.String())
		}
		if err := json.Unmarshal(stRec.Body.Bytes(), &status); err != nil {
			t.Fatalf("unmarshal status: %v", err)
		}
		if !status.Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if status.Running {
		t.Fatalf("hydration did not finish before deadline: %+v", status)
	}
	if status.Total != 2 || status.Done != 2 || status.Succeeded != 2 || status.Failed != 0 {
		t.Fatalf("unexpected hydration status: %+v", status)
	}

	// Verify trap candidate was skipped in favor of the clean candidate.
	if len(fetchedURLs) != 2 || fetchedURLs[0] != "https://example.com/clean-instant-crush" {
		t.Fatalf("expected clean candidate to be fetched first, got %v", fetchedURLs)
	}

	// Verify GDriveFileID was persisted for both hydrated tracks.
	for _, tid := range []string{t1.ID, t2.ID} {
		got, err := repo.GetTrackByID(ctx, tid)
		if err != nil {
			t.Fatalf("GetTrackByID(%s): %v", tid, err)
		}
		if got.GDriveFileID != "gdrive-audio-"+tid {
			t.Fatalf("track %s GDriveFileID = %q, want %q", tid, got.GDriveFileID, "gdrive-audio-"+tid)
		}
		if got.FileSizeBytes != 150 {
			t.Fatalf("track %s FileSizeBytes = %d, want 150", tid, got.FileSizeBytes)
		}
	}

	// Verify old cloud-backed cache entry and file were evicted by LRU.
	if lc, err := repo.GetLocalCache(ctx, oldTrackID); err != nil || lc != nil {
		t.Fatalf("expected old track to be evicted from local_cache, got lc=%+v err=%v", lc, err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected old audio file %s to be deleted, stat err=%v", oldPath, err)
	}
}

func TestPickFolder_ReturnsSelectedAndCancelled(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	var seenInit string
	srv.folderPicker = func(ctx context.Context, initialDir string) (string, error) {
		seenInit = initialDir
		return `C:\Users\Razhinka\Downloads\Slipknot`, nil
	}

	req := httptest.NewRequest(http.MethodPost, "/api/fs/pick-folder", strings.NewReader(`{"initialDir":"C:\\Users\\Razhinka\\Downloads"}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/fs/pick-folder status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenInit != `C:\Users\Razhinka\Downloads` {
		t.Fatalf("initialDir = %q", seenInit)
	}
	var payload struct {
		Path      string `json:"path"`
		Cancelled bool   `json:"cancelled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Path != `C:\Users\Razhinka\Downloads\Slipknot` || payload.Cancelled {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	// Cancel returns empty path and cancelled=true.
	srv.folderPicker = func(ctx context.Context, initialDir string) (string, error) {
		return "", nil
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/fs/pick-folder", strings.NewReader(`{}`))
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /api/fs/pick-folder cancel status=%d", rec2.Code)
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode cancel response: %v", err)
	}
	if payload.Path != "" || !payload.Cancelled {
		t.Fatalf("expected cancelled=true empty path, got %+v", payload)
	}
}

func TestImportCatalogAlbumAndHydrateByAlbumOrMinTracks(t *testing.T) {
	srv, repo := newTestServer(t, &mockResolver{
		searchFn: func(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
			return []domain.AudioCandidate{{
				Provider:    domain.SourceYouTube,
				Title:       query,
				Artist:      "Tester",
				DownloadURL: "https://example.com/audio.mp3",
			}}, nil
		},
		fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			p := filepath.Join(destDir, "dl.mp3")
			if err := os.WriteFile(p, []byte("mp3bytes"), 0o644); err != nil {
				return "", "", err
			}
			return p, domain.ExtMP3, nil
		},
	})

	ctx := context.Background()
	// 1. Import a 2-track album via /api/albums/import-catalog (lazy, no download yet).
	body := `{
		"album": "Full Album",
		"artist": "Main Artist",
		"year": 2024,
		"genre": "Hip-Hop",
		"download": false,
		"tracks": [
			{"track_number": 1, "title": "Track One", "artist": "Main Artist", "duration_sec": 120},
			{"track_number": 2, "title": "Track Two", "artist": "Main Artist, Guest", "duration_sec": 150}
		]
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/albums/import-catalog", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/albums/import-catalog status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Add a 1-track stub album that should be excluded when min_tracks=2.
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:     "stub1",
		Title:  "Lonely Track",
		Artist: "Other",
		Album:  "Stub Album",
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	pendingAlbum, err := srv.collectHydrationTracks(ctx, "", "Full Album", 0)
	if err != nil || len(pendingAlbum) != 2 {
		t.Fatalf("collectHydrationTracks(album) = %d err=%v, want 2", len(pendingAlbum), err)
	}
	if pendingAlbum[0].Year != 2024 || pendingAlbum[0].Genre != "Hip-Hop" {
		t.Fatalf("expected year=2024 genre=Hip-Hop, got %+v", pendingAlbum[0])
	}

	pendingMin, err := srv.collectHydrationTracks(ctx, "", "", 2)
	if err != nil || len(pendingMin) != 2 {
		t.Fatalf("collectHydrationTracks(min_tracks=2) = %d err=%v, want 2", len(pendingMin), err)
	}
}

func TestPatchTrackAlbumArtistAndArtists(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	ctx := context.Background()

	track := domain.Track{
		ID:         "t_meta_1",
		Title:      "Test Track",
		Artist:     "Primary, Guest",
		Album:      "Test Album",
		FileExt:    domain.ExtMP3,
		MimeType:   "audio/mpeg",
		SourceType: domain.SourceManual,
	}
	if err := repo.UpsertTrack(ctx, track); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	// Set album_artist and artists.
	body := `{"album_artist":"Primary","artists":["Primary","Guest"]}`
	req := httptest.NewRequest(http.MethodPatch, "/api/tracks/"+track.ID, strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH set: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var updated domain.Track
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal updated: %v", err)
	}
	if updated.AlbumArtist != "Primary" {
		t.Fatalf("AlbumArtist=%q, want Primary", updated.AlbumArtist)
	}
	if len(updated.Artists) != 2 || updated.Artists[0] != "Primary" || updated.Artists[1] != "Guest" {
		t.Fatalf("Artists=%v, want [Primary Guest]", updated.Artists)
	}

	// Clear album_artist and artists.
	clearBody := `{"album_artist":"","artists":[]}`
	clearReq := httptest.NewRequest(http.MethodPatch, "/api/tracks/"+track.ID, strings.NewReader(clearBody))
	clearRec := httptest.NewRecorder()
	srv.ServeHTTP(clearRec, clearReq)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("PATCH clear: status=%d body=%s", clearRec.Code, clearRec.Body.String())
	}
	var cleared domain.Track
	if err := json.Unmarshal(clearRec.Body.Bytes(), &cleared); err != nil {
		t.Fatalf("unmarshal cleared: %v", err)
	}
	if cleared.AlbumArtist != "" {
		t.Fatalf("expected cleared AlbumArtist, got %q", cleared.AlbumArtist)
	}
	if len(cleared.Artists) != 0 {
		t.Fatalf("expected cleared Artists, got %v", cleared.Artists)
	}
}

func TestArtistExceptionsCRUD(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	// GET initially returns defaults and empty custom list.
	getReq := httptest.NewRequest(http.MethodGet, "/api/artist-exceptions", nil)
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/artist-exceptions: status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var listResp struct {
		Defaults []string `json:"defaults"`
		Custom   []string `json:"custom"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal get resp: %v", err)
	}
	if len(listResp.Defaults) == 0 {
		t.Fatalf("expected non-empty defaults")
	}

	// POST adds a custom exception.
	postReq := httptest.NewRequest(http.MethodPost, "/api/artist-exceptions", strings.NewReader(`{"name":"Foo, Bar & Baz"}`))
	postRec := httptest.NewRecorder()
	srv.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/artist-exceptions: status=%d body=%s", postRec.Code, postRec.Body.String())
	}

	// Verify it appears in GET.
	getRec2 := httptest.NewRecorder()
	srv.ServeHTTP(getRec2, httptest.NewRequest(http.MethodGet, "/api/artist-exceptions", nil))
	if err := json.Unmarshal(getRec2.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal get2: %v", err)
	}
	found := false
	for _, n := range listResp.Custom {
		if n == "Foo, Bar & Baz" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected 'Foo, Bar & Baz' in custom list: %v", listResp.Custom)
	}

	// DELETE via query parameter removes it.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/artist-exceptions?name=Foo%2C+Bar+%26+Baz", nil)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/artist-exceptions: status=%d body=%s", delRec.Code, delRec.Body.String())
	}

	// Verify removed.
	getRec3 := httptest.NewRecorder()
	srv.ServeHTTP(getRec3, httptest.NewRequest(http.MethodGet, "/api/artist-exceptions", nil))
	if err := json.Unmarshal(getRec3.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal get3: %v", err)
	}
	for _, n := range listResp.Custom {
		if n == "Foo, Bar & Baz" {
			t.Fatalf("expected 'Foo, Bar & Baz' deleted, still in %v", listResp.Custom)
		}
	}
}
