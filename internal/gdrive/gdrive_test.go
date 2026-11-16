package gdrive_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/gdrive"
)

// mockDriveServer handles simulated Google Drive v3 REST requests.
type mockDriveServer struct {
	mu          sync.Mutex
	files       map[string]gdrive.DriveFile
	data        map[string][]byte
	nextID      int
	failNextReq bool
}

func newMockDriveServer() *mockDriveServer {
	return &mockDriveServer{
		files:  make(map[string]gdrive.DriveFile),
		data:   make(map[string][]byte),
		nextID: 100,
	}
}

func (m *mockDriveServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.failNextReq {
		m.failNextReq = false
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	path := r.URL.Path

	// DELETE /files/{id}
	if r.Method == http.MethodDelete && strings.HasPrefix(path, "/files/") {
		id := strings.TrimPrefix(path, "/files/")
		if _, ok := m.files[id]; !ok {
			http.NotFound(w, r)
			return
		}
		delete(m.files, id)
		delete(m.data, id)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// GET /files/{id}?alt=media
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/files/") && r.URL.Query().Get("alt") == "media" {
		id := strings.TrimPrefix(path, "/files/")
		content, ok := m.data[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
		return
	}

	// PATCH /files/{id}?uploadType=media
	if r.Method == http.MethodPatch && strings.HasPrefix(path, "/files/") {
		id := strings.TrimPrefix(path, "/files/")
		f, ok := m.files[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		m.data[id] = body
		f.Size = int64(len(body))
		m.files[id] = f

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f)
		return
	}

	// POST /files?uploadType=multipart
	if r.Method == http.MethodPost && path == "/files" && r.URL.Query().Get("uploadType") == "multipart" {
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
			http.Error(w, "invalid multipart", http.StatusBadRequest)
			return
		}

		mr := multipart.NewReader(r.Body, params["boundary"])
		var meta gdrive.DriveFile
		var fileContent []byte

		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			contentType := part.Header.Get("Content-Type")
			if strings.Contains(contentType, "application/json") && meta.Name == "" {
				_ = json.NewDecoder(part).Decode(&meta)
			} else {
				fileContent, _ = io.ReadAll(part)
			}
		}

		id := string(rune('a'+m.nextID%26)) + string(rune('0'+m.nextID/26)) + "_file"
		m.nextID++
		meta.ID = id
		meta.Size = int64(len(fileContent))
		m.files[id] = meta
		m.data[id] = fileContent

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(meta)
		return
	}

	// POST /files (Create Folder)
	if r.Method == http.MethodPost && path == "/files" {
		var meta gdrive.DriveFile
		_ = json.NewDecoder(r.Body).Decode(&meta)

		id := string(rune('a'+m.nextID%26)) + string(rune('0'+m.nextID/26)) + "_dir"
		m.nextID++
		meta.ID = id
		m.files[id] = meta

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(meta)
		return
	}

	// GET /files?q=...
	if r.Method == http.MethodGet && path == "/files" {
		q := r.URL.Query().Get("q")
		var matched []gdrive.DriveFile

		for _, f := range m.files {
			if strings.Contains(q, "name = '") {
				start := strings.Index(q, "name = '") + len("name = '")
				end := strings.Index(q[start:], "'")
				name := q[start : start+end]
				if f.Name != name {
					continue
				}
			}
			if strings.Contains(q, "' in parents") {
				idx := strings.Index(q, "' in parents")
				start := strings.LastIndex(q[:idx], "'")
				parent := q[start+1 : idx]
				hasParent := false
				for _, p := range f.Parents {
					if p == parent {
						hasParent = true
						break
					}
				}
				if !hasParent {
					continue
				}
			}
			matched = append(matched, f)
		}

		res := struct {
			Files []gdrive.DriveFile `json:"files"`
		}{
			Files: matched,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
		return
	}

	http.NotFound(w, r)
}

func TestDriveHTTPClient_FolderStructureAndPublish(t *testing.T) {
	mock := newMockDriveServer()
	ts := httptest.NewServer(mock)
	defer ts.Close()

	api := gdrive.NewHTTPDriveAPI(ts.Client(), "mock-token", ts.URL, ts.URL)
	client := gdrive.NewClient(api)
	ctx := context.Background()

	// 1. EnsureFolderStructure
	err := client.EnsureFolderStructure(ctx)
	if err != nil {
		t.Fatalf("EnsureFolderStructure failed: %v", err)
	}

	// Run twice to test in-memory caching
	err = client.EnsureFolderStructure(ctx)
	if err != nil {
		t.Fatalf("Second EnsureFolderStructure failed: %v", err)
	}

	// 2. PublishCatalogManifest
	manifest := domain.CatalogManifest{
		SchemaVersion: 1,
		GeneratedAt:   time.Now().UTC(),
		TotalTracks:   1,
		Tracks: []domain.Track{
			{
				ID:                   "a1b2c3d4e5f60718",
				Title:                "Test Title",
				Artist:               "Test Artist",
				DurationSec:          210,
				IsExplicit:           true,
				UncensoredConfidence: 0.95,
				SourceProvider:       domain.ProviderHitmos,
				GDriveFileID:         "mock_opus_id",
				AddedAt:              time.Now().UTC(),
			},
		},
		Playlists: []domain.Playlist{
			{
				ID:        "pl_fav",
				Name:      "Favorites",
				TrackIDs:  []string{"a1b2c3d4e5f60718"},
				UpdatedAt: time.Now().UTC(),
			},
		},
	}

	if err := client.PublishCatalogManifest(ctx, manifest); err != nil {
		t.Fatalf("PublishCatalogManifest failed: %v", err)
	}

	// Update existing manifest
	manifest.TotalTracks = 2
	if err := client.PublishCatalogManifest(ctx, manifest); err != nil {
		t.Fatalf("PublishCatalogManifest update failed: %v", err)
	}

	// 3. PublishDailyMix
	mix := domain.DailyMix{
		SchemaVersion: 1,
		MixID:         "mix_2026_11_16",
		GeneratedAt:   time.Now().UTC(),
		FamiliarRatio: 0.40,
		Entries: []domain.DailyMixEntry{
			{
				Position:         1,
				TrackID:          "a1b2c3d4e5f60718",
				GDriveFileID:     "mock_opus_id",
				MatchedClusterID: 1,
				SimilarityScore:  0.92,
				IsDiscovery:      false,
				Reason:           "favorite",
			},
		},
	}

	if err := client.PublishDailyMix(ctx, mix); err != nil {
		t.Fatalf("PublishDailyMix failed: %v", err)
	}

	// Update existing daily mix
	mix.Entries[0].SimilarityScore = 0.99
	if err := client.PublishDailyMix(ctx, mix); err != nil {
		t.Fatalf("PublishDailyMix update failed: %v", err)
	}

	// 4. Upload Cover Image (upload + update)
	coverData := []byte("fake-jpeg-data")
	coverID, err := client.UploadCoverImage(ctx, "a1b2c3d4e5f60718", bytes.NewReader(coverData))
	if err != nil {
		t.Fatalf("UploadCoverImage failed: %v", err)
	}
	if coverID == "" {
		t.Errorf("expected non-empty coverID")
	}

	coverID2, err := client.UploadCoverImage(ctx, "a1b2c3d4e5f60718", bytes.NewReader([]byte("new-jpeg-data")))
	if err != nil || coverID2 != coverID {
		t.Fatalf("UploadCoverImage update failed: %v, id=%s", err, coverID2)
	}

	// 5. Upload Track Audio (upload + update)
	tmpFile := filepath.Join(t.TempDir(), "test.opus")
	if err := os.WriteFile(tmpFile, []byte("fake-opus-binary-content"), 0644); err != nil {
		t.Fatalf("failed to write tmp opus: %v", err)
	}
	audioID, size, err := client.UploadTrackAudio(ctx, "a1b2c3d4e5f60718", tmpFile)
	if err != nil {
		t.Fatalf("UploadTrackAudio failed: %v", err)
	}
	if audioID == "" || size <= 0 {
		t.Errorf("expected valid audioID and positive size, got id=%s, size=%d", audioID, size)
	}

	// Update audio
	audioID2, size2, err := client.UploadTrackAudio(ctx, "a1b2c3d4e5f60718", tmpFile)
	if err != nil || audioID2 != audioID || size2 != size {
		t.Fatalf("UploadTrackAudio update failed: %v, id=%s", err, audioID2)
	}

	// Non-existent audio file
	_, _, err = client.UploadTrackAudio(ctx, "nonexistent", filepath.Join(t.TempDir(), "none.opus"))
	if err == nil {
		t.Errorf("expected error for non-existent file")
	}
}

func TestDriveHTTPClient_QueueParsingAndAck(t *testing.T) {
	mock := newMockDriveServer()
	ts := httptest.NewServer(mock)
	defer ts.Close()

	api := gdrive.NewHTTPDriveAPI(ts.Client(), "mock-token", ts.URL, ts.URL)
	client := gdrive.NewClient(api)
	ctx := context.Background()

	if err := client.EnsureFolderStructure(ctx); err != nil {
		t.Fatalf("EnsureFolderStructure failed: %v", err)
	}

	// Find queue folder ID
	queueFolder, err := api.FindFile(ctx, "queue", "")
	if err != nil || queueFolder == nil {
		t.Fatalf("failed to find queue folder: %v", err)
	}

	// Upload events_device1.jsonl with 2 valid lines and 1 malformed line
	eventsContent := strings.Join([]string{
		`{"event_id":"ev-1","device_id":"d1","track_id":"t1","event_type":"full_listen","listened_sec":200,"occurred_at":"2026-11-16T00:00:00Z"}`,
		`{broken json line}`,
		`{"event_id":"ev-2","device_id":"d1","track_id":"t2","event_type":"like","weight":1.5,"listened_sec":150,"occurred_at":"2026-11-16T01:00:00Z"}`,
	}, "\n")
	_, err = api.UploadFile(ctx, "events_pixel8.jsonl", queueFolder.ID, "application/jsonl", strings.NewReader(eventsContent))
	if err != nil {
		t.Fatalf("failed to upload mock events file: %v", err)
	}

	// Upload wanted_device1.jsonl with 1 valid request and 1 malformed line
	wantedContent := strings.Join([]string{
		`{"request_id":"req-1","device_id":"d1","artist":"MF DOOM","title":"Coffin Nails","require_uncensored":true,"requested_at":"2026-11-16T02:00:00Z"}`,
		`{"request_id":""}`, // Missing request_id
		`malformed data`,
	}, "\n")
	_, err = api.UploadFile(ctx, "wanted_pixel8.jsonl", queueFolder.ID, "application/jsonl", strings.NewReader(wantedContent))
	if err != nil {
		t.Fatalf("failed to upload mock wanted file: %v", err)
	}

	// Pull and Ack Events
	events, err := client.PullAndAckPlayEvents(ctx)
	if err != nil {
		t.Fatalf("PullAndAckPlayEvents failed: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 valid events, got %d", len(events))
	}
	if events[0].EventID != "ev-1" || events[0].Weight != 2.0 {
		t.Errorf("unexpected event 0: %+v", events[0])
	}
	if events[1].EventID != "ev-2" || events[1].Weight != 1.5 {
		t.Errorf("unexpected event 1: %+v", events[1])
	}

	// Pull and Ack Wanted
	wanted, err := client.PullAndAckWantedRequests(ctx)
	if err != nil {
		t.Fatalf("PullAndAckWantedRequests failed: %v", err)
	}
	if len(wanted) != 1 {
		t.Fatalf("expected 1 valid wanted request, got %d", len(wanted))
	}
	if wanted[0].RequestID != "req-1" || wanted[0].Artist != "MF DOOM" {
		t.Errorf("unexpected wanted req: %+v", wanted[0])
	}

	// Verify that queue files were deleted
	remainingFiles, err := api.ListFiles(ctx, "'"+queueFolder.ID+"' in parents and trashed = false")
	if err != nil {
		t.Fatalf("failed to list files: %v", err)
	}
	if len(remainingFiles) != 0 {
		t.Errorf("expected queue folder to be empty after ack, got %d files", len(remainingFiles))
	}
}

func TestLocalFSDriveAPI(t *testing.T) {
	tmpDir := t.TempDir()
	api, err := gdrive.NewLocalFSDriveAPI(tmpDir)
	if err != nil {
		t.Fatalf("NewLocalFSDriveAPI failed: %v", err)
	}

	client := gdrive.NewClient(api)
	ctx := context.Background()

	// Ensure structure
	if err := client.EnsureFolderStructure(ctx); err != nil {
		t.Fatalf("EnsureFolderStructure failed: %v", err)
	}

	// Manifest
	manifest := domain.CatalogManifest{
		SchemaVersion: 1,
		GeneratedAt:   time.Now().UTC(),
		TotalTracks:   0,
	}
	if err := client.PublishCatalogManifest(ctx, manifest); err != nil {
		t.Fatalf("PublishCatalogManifest failed: %v", err)
	}
	// Update existing manifest
	manifest.TotalTracks = 5
	if err := client.PublishCatalogManifest(ctx, manifest); err != nil {
		t.Fatalf("PublishCatalogManifest update failed: %v", err)
	}

	// Daily Mix
	mix := domain.DailyMix{
		SchemaVersion: 1,
		MixID:         "mix_local",
		GeneratedAt:   time.Now().UTC(),
	}
	if err := client.PublishDailyMix(ctx, mix); err != nil {
		t.Fatalf("PublishDailyMix failed: %v", err)
	}
	// Update existing daily mix
	mix.MixID = "mix_local_v2"
	if err := client.PublishDailyMix(ctx, mix); err != nil {
		t.Fatalf("PublishDailyMix update failed: %v", err)
	}

	// Upload Cover (and update)
	coverID, err := client.UploadCoverImage(ctx, "track_123", strings.NewReader("fake-cover"))
	if err != nil || coverID == "" {
		t.Fatalf("UploadCoverImage failed: %v", err)
	}
	coverID2, err := client.UploadCoverImage(ctx, "track_123", strings.NewReader("fake-cover-v2"))
	if err != nil || coverID2 != coverID {
		t.Fatalf("UploadCoverImage update failed: %v", err)
	}

	// Upload Audio (and update)
	audioPath := filepath.Join(tmpDir, "sample.opus")
	if err := os.WriteFile(audioPath, []byte("opus-bits"), 0644); err != nil {
		t.Fatalf("failed to write audio: %v", err)
	}
	audioID, size, err := client.UploadTrackAudio(ctx, "track_123", audioPath)
	if err != nil || audioID == "" || size != int64(len("opus-bits")) {
		t.Fatalf("UploadTrackAudio failed: %v, size: %d", err, size)
	}
	audioID2, size2, err := client.UploadTrackAudio(ctx, "track_123", audioPath)
	if err != nil || audioID2 != audioID || size2 != size {
		t.Fatalf("UploadTrackAudio update failed: %v", err)
	}

	// Queue parsing with LocalFS
	queueFile, err := api.FindFile(ctx, "queue", "")
	if err != nil || queueFile == nil {
		t.Fatalf("queue folder not found")
	}
	_, err = api.UploadFile(ctx, "events_local.jsonl", queueFile.ID, "application/jsonl", strings.NewReader(
		`{"event_id":"ev-loc","device_id":"local","track_id":"t1","event_type":"like","occurred_at":"2026-11-16T00:00:00Z"}`+"\n",
	))
	if err != nil {
		t.Fatalf("failed to upload queue file: %v", err)
	}

	events, err := client.PullAndAckPlayEvents(ctx)
	if err != nil {
		t.Fatalf("PullAndAckPlayEvents failed: %v", err)
	}
	if len(events) != 1 || events[0].EventID != "ev-loc" {
		t.Fatalf("expected 1 event, got %+v", events)
	}

	// Wanted queue with LocalFS
	_, err = api.UploadFile(ctx, "wanted_local.jsonl", queueFile.ID, "application/jsonl", strings.NewReader(
		`{"request_id":"w-loc","device_id":"local","artist":"Artist","title":"Title","requested_at":"2026-11-16T00:00:00Z"}`+"\n",
	))
	if err != nil {
		t.Fatalf("failed to upload wanted file: %v", err)
	}
	wanted, err := client.PullAndAckWantedRequests(ctx)
	if err != nil {
		t.Fatalf("PullAndAckWantedRequests failed: %v", err)
	}
	if len(wanted) != 1 || wanted[0].RequestID != "w-loc" {
		t.Fatalf("expected 1 wanted request, got %+v", wanted)
	}
}

func TestHTTPDriveAPI_ErrorHandling(t *testing.T) {
	mock := newMockDriveServer()
	ts := httptest.NewServer(mock)
	defer ts.Close()

	api := gdrive.NewHTTPDriveAPI(nil, "", "", "")
	if api.HTTPClient == nil || api.BaseURL == "" || api.UploadBaseURL == "" {
		t.Errorf("NewHTTPDriveAPI defaults failed")
	}

	api = gdrive.NewHTTPDriveAPI(ts.Client(), "bearer-token", ts.URL, ts.URL)
	ctx := context.Background()

	// 404 Download
	_, err := api.DownloadFile(ctx, "nonexistent-id")
	if err == nil {
		t.Errorf("expected error downloading non-existent file")
	}

	// 404 Delete
	err = api.DeleteFile(ctx, "nonexistent-id")
	if err == nil {
		t.Errorf("expected error deleting non-existent file")
	}

	// Server failure on list
	mock.mu.Lock()
	mock.failNextReq = true
	mock.mu.Unlock()
	_, err = api.ListFiles(ctx, "name = 'test'")
	if err == nil {
		t.Errorf("expected error on server failure")
	}

	// Server failure on create folder
	mock.mu.Lock()
	mock.failNextReq = true
	mock.mu.Unlock()
	_, err = api.CreateFolder(ctx, "test-fail", "")
	if err == nil {
		t.Errorf("expected error on server failure")
	}

	// Server failure on upload
	mock.mu.Lock()
	mock.failNextReq = true
	mock.mu.Unlock()
	_, err = api.UploadFile(ctx, "test-file", "", "text/plain", strings.NewReader("hello"))
	if err == nil {
		t.Errorf("expected error on server failure")
	}

	// Server failure on update
	mock.mu.Lock()
	mock.failNextReq = true
	mock.mu.Unlock()
	_, err = api.UpdateFile(ctx, "some-id", "text/plain", strings.NewReader("hello"))
	if err == nil {
		t.Errorf("expected error on server failure")
	}
}
