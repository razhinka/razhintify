package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/store"
)

func TestBot_AddNewAndReplaceExistingTrack(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	repo, err := store.New(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer repo.DB().Close()

	var (
		mu       sync.Mutex
		replies  []string
		fileBody = []byte("fake-audio-payload")
		filePath = "music/track.flac"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"file_id":   r.URL.Query().Get("file_id"),
					"file_size": len(fileBody),
					"file_path": filePath,
				},
			})
		case strings.HasPrefix(r.URL.Path, "/file/bot"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(fileBody)
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			replies = append(replies, body.Text)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	audioDir := filepath.Join(tmpDir, "audio")
	coversDir := filepath.Join(tmpDir, "covers")
	dlTempDir := filepath.Join(tmpDir, "tmp")

	bot, err := New(Config{
		Token:         "test-token",
		AllowedUserID: 42,
		AudioDir:      audioDir,
		CoversDir:     coversDir,
		TempDir:       dlTempDir,
		APIBaseURL:    srv.URL,
		HTTPClient:    srv.Client(),
	}, repo)
	if err != nil {
		t.Fatalf("New bot: %v", err)
	}

	// 1. Unauthorized user is ignored.
	bot.HandleUpdate(ctx, Update{
		UpdateID: 1,
		Message: &Message{
			From: &User{ID: 999},
			Chat: Chat{ID: 100},
			Text: "/start",
		},
	})
	if len(replies) != 0 {
		t.Fatalf("expected 0 replies for unauthorized user, got %v", replies)
	}

	// 2. New track is added when not in library.
	bot.HandleUpdate(ctx, Update{
		UpdateID: 2,
		Message: &Message{
			From: &User{ID: 42},
			Chat: Chat{ID: 100},
			Audio: &Audio{
				FileID:    "f1",
				Performer: "Foo Fighters",
				Title:     "Everlong",
				FileName:  "Foo Fighters - Everlong.flac",
				MimeType:  "audio/flac",
			},
		},
	})

	trackID := domain.GenerateTrackID("Foo Fighters", "Everlong")
	tr, err := repo.GetTrackByID(ctx, trackID)
	if err != nil {
		t.Fatalf("expected new track in store: %v", err)
	}
	if tr.FileExt != domain.ExtFLAC || tr.FileSizeBytes != int64(len(fileBody)) {
		t.Fatalf("unexpected track metadata: %+v", tr)
	}
	if _, err := os.Stat(filepath.Join(audioDir, trackID+".flac")); err != nil {
		t.Fatalf("expected audio file on disk: %v", err)
	}
	if !strings.Contains(replies[len(replies)-1], "Добавлен") {
		t.Fatalf("expected add reply, got %q", replies[len(replies)-1])
	}

	// 3. Existing starred track with old .mp3 is replaced by incoming .wav, preserving ID & IsStarred.
	existingID := domain.GenerateTrackID("Deftones", "Be Quiet and Drive")
	oldMP3Path := filepath.Join(audioDir, existingID+".mp3")
	if err := os.WriteFile(oldMP3Path, []byte("old-bad-mp3"), 0o644); err != nil {
		t.Fatalf("write old mp3: %v", err)
	}
	now := time.Now().UTC()
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:            existingID,
		Title:         "Be Quiet and Drive",
		Artist:        "Deftones",
		IsStarred:     true,
		FileExt:       domain.ExtMP3,
		MimeType:      domain.ExtMP3.MimeType(),
		FileSizeBytes: 11,
		GDriveFileID:  "old-gdrive-id",
		SourceType:    domain.SourceManual,
		AddedAt:       now,
		UpdatedAt:     now,
	}); err != nil {
		t.Fatalf("seed existing track: %v", err)
	}
	if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        existingID,
		LocalPath:      oldMP3Path,
		SizeBytes:      11,
		LastAccessedAt: now,
		IsPinned:       true,
	}); err != nil {
		t.Fatalf("seed local cache: %v", err)
	}

	filePath = "documents/replacement.wav"
	fileBody = []byte("high-quality-wav-replacement-bytes")
	bot.HandleUpdate(ctx, Update{
		UpdateID: 3,
		Message: &Message{
			From:    &User{ID: 42},
			Chat:    Chat{ID: 100},
			Caption: "Deftones - Be Quiet and Drive",
			Document: &Document{
				FileID:   "f2",
				FileName: "replacement.wav",
				MimeType: "audio/wav",
			},
		},
	})

	updated, err := repo.GetTrackByID(ctx, existingID)
	if err != nil {
		t.Fatalf("get replaced track: %v", err)
	}
	if !updated.IsStarred {
		t.Fatalf("expected IsStarred to be preserved")
	}
	if updated.FileExt != domain.ExtWAV || updated.FileSizeBytes != int64(len(fileBody)) {
		t.Fatalf("expected .wav replacement metadata, got %+v", updated)
	}
	if _, err := os.Stat(oldMP3Path); !os.IsNotExist(err) {
		t.Fatalf("expected old .mp3 file to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(audioDir, existingID+".wav")); err != nil {
		t.Fatalf("expected new .wav file on disk: %v", err)
	}
	if !strings.Contains(replies[len(replies)-1], "Заменён") {
		t.Fatalf("expected replace reply, got %q", replies[len(replies)-1])
	}
}
