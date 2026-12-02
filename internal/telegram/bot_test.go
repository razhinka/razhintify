package telegram

import (
	"bytes"
	"context"
	"encoding/binary"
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
	if tr.FileExt != domain.ExtFLAC || tr.FileSizeBytes != int64(len(fileBody)) || tr.SourceType != domain.SourceTelegram {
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
	if updated.SourceType != domain.SourceTelegram {
		t.Fatalf("expected SourceType=%q, got %q", domain.SourceTelegram, updated.SourceType)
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

	// 4. Cover overwrite: old .jpg cover is removed and replaced by .img when new audio has embedded cover.
	oldCoverJPG := filepath.Join(coversDir, existingID+".jpg")
	if err := os.WriteFile(oldCoverJPG, []byte("old-jpg-cover"), 0o644); err != nil {
		t.Fatalf("write old cover: %v", err)
	}
	newPNGCover := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R',
	}
	filePath = "documents/replacement.mp3"
	fileBody = buildTestMP3WithCover("Deftones", "Be Quiet and Drive", "Around the Fur", "Shoegaze", "1997", newPNGCover)
	bot.HandleUpdate(ctx, Update{
		UpdateID: 4,
		Message: &Message{
			From:    &User{ID: 42},
			Chat:    Chat{ID: 100},
			Caption: existingID,
			Document: &Document{
				FileID:   "f3",
				FileName: "replacement.mp3",
				MimeType: "audio/mpeg",
			},
		},
	})

	if _, err := os.Stat(oldCoverJPG); !os.IsNotExist(err) {
		t.Fatalf("expected old .jpg cover to be removed, stat err=%v", err)
	}
	gotCover, err := os.ReadFile(filepath.Join(coversDir, existingID+".img"))
	if err != nil {
		t.Fatalf("expected new .img cover on disk: %v", err)
	}
	if !bytes.Equal(gotCover, newPNGCover) {
		t.Fatalf("cover bytes mismatch: got %x, want %x", gotCover, newPNGCover)
	}
	replacedWithTags, err := repo.GetTrackByID(ctx, existingID)
	if err != nil {
		t.Fatalf("GetTrackByID after mp3 replace: %v", err)
	}
	if replacedWithTags.SourceType != domain.SourceTelegram {
		t.Fatalf("expected SourceType=%q, got %q", domain.SourceTelegram, replacedWithTags.SourceType)
	}
	if replacedWithTags.Genre != "Shoegaze" || replacedWithTags.Year != 1997 || replacedWithTags.Album != "Around the Fur" {
		t.Fatalf("expected tags propagated on replace, got %+v", replacedWithTags)
	}
}

func buildTestMP3WithCover(artist, title, album, genre, year string, pngCover []byte) []byte {
	textFrame := func(id, val string) []byte {
		body := make([]byte, 1+len(val))
		body[0] = 0x00
		copy(body[1:], val)
		var b bytes.Buffer
		b.WriteString(id)
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], uint32(len(body)))
		b.Write(sz[:])
		b.Write([]byte{0x00, 0x00})
		b.Write(body)
		return b.Bytes()
	}

	var apicBody bytes.Buffer
	apicBody.WriteByte(0x00)
	apicBody.WriteString("image/png")
	apicBody.WriteByte(0x00)
	apicBody.WriteByte(0x03)
	apicBody.WriteByte(0x00)
	apicBody.Write(pngCover)
	var apicFrame bytes.Buffer
	apicFrame.WriteString("APIC")
	var apicSz [4]byte
	binary.BigEndian.PutUint32(apicSz[:], uint32(apicBody.Len()))
	apicFrame.Write(apicSz[:])
	apicFrame.Write([]byte{0x00, 0x00})
	apicFrame.Write(apicBody.Bytes())

	var frames bytes.Buffer
	frames.Write(textFrame("TPE1", artist))
	frames.Write(textFrame("TIT2", title))
	frames.Write(textFrame("TALB", album))
	frames.Write(textFrame("TCON", genre))
	frames.Write(textFrame("TYER", year))
	frames.Write(apicFrame.Bytes())

	n := frames.Len()
	var out bytes.Buffer
	out.WriteString("ID3")
	out.Write([]byte{0x03, 0x00, 0x00})
	out.Write([]byte{
		byte((n >> 21) & 0x7F),
		byte((n >> 14) & 0x7F),
		byte((n >> 7) & 0x7F),
		byte(n & 0x7F),
	})
	out.Write(frames.Bytes())
	out.Write([]byte{0xFF, 0xFB, 0x90, 0x00})
	return out.Bytes()
}
