package admin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadsWatcher_IgnoresExistingAndImportsSettledNewFolder(t *testing.T) {
	srv, repo := newTestServer(t, nil)
	watchDir := t.TempDir()

	// Pre-existing folder before watcher starts must be ignored.
	oldDir := filepath.Join(watchDir, "Old Album")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "01 - Old.mp3"), []byte("old-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	watcher := NewDownloadsWatcher(srv, watchDir)
	ctx := context.Background()

	// New folder with a partial torrent file (.!qB) must wait.
	newDir := filepath.Join(watchDir, "New Album")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "01 - New.mp3"), []byte("new-audio-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	partialPath := filepath.Join(newDir, "02 - Downloading.mp3.!qB")
	if err := os.WriteFile(partialPath, []byte("part"), 0o644); err != nil {
		t.Fatal(err)
	}

	watcher.ScanOnce(ctx)
	tracks, _ := repo.ListAllTracks(ctx)
	if len(tracks) != 0 {
		t.Fatalf("expected 0 tracks while .!qB file exists, got %d", len(tracks))
	}

	// Remove partial file; first scan records snapshot, second scan confirms stability and imports.
	_ = os.Remove(partialPath)
	watcher.ScanOnce(ctx)
	tracks, _ = repo.ListAllTracks(ctx)
	if len(tracks) != 0 {
		t.Fatalf("expected 0 tracks on first stable scan (waiting for confirmation), got %d", len(tracks))
	}

	watcher.ScanOnce(ctx)
	tracks, _ = repo.ListAllTracks(ctx)
	if len(tracks) != 1 || tracks[0].Album != "New Album" || tracks[0].Title != "New" {
		t.Fatalf("expected 1 imported track from New Album, got %+v", tracks)
	}

	// Subsequent scan must not re-import.
	watcher.ScanOnce(ctx)
	tracks, _ = repo.ListAllTracks(ctx)
	if len(tracks) != 1 {
		t.Fatalf("expected 1 track after repeat scan, got %d", len(tracks))
	}
}
