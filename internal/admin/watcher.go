package admin

import (
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type folderSnapshot struct {
	audioCount int
	totalBytes int64
	hasPartial bool
}

// DownloadsWatcher watches a directory (e.g. Downloads) for newly created
// subfolders containing audio tracks and auto-imports them once downloads settle.
type DownloadsWatcher struct {
	server   *Server
	watchDir string
	seen     map[string]bool
	pending  map[string]folderSnapshot
}

// NewDownloadsWatcher initializes a watcher and marks all existing subfolders as already seen
// so only folders created after startup are imported.
func NewDownloadsWatcher(server *Server, watchDir string) *DownloadsWatcher {
	w := &DownloadsWatcher{
		server:   server,
		watchDir: filepath.Clean(strings.TrimSpace(watchDir)),
		seen:     make(map[string]bool),
		pending:  make(map[string]folderSnapshot),
	}
	if entries, err := os.ReadDir(w.watchDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				w.seen[filepath.Join(w.watchDir, e.Name())] = true
			}
		}
	}
	return w
}

// StartDownloadsWatcher runs a polling loop every interval until ctx is canceled.
func (s *Server) StartDownloadsWatcher(ctx context.Context, watchDir string, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	w := NewDownloadsWatcher(s, watchDir)
	log.Printf("[Watcher] Watching %q for new album folders (existing=%d ignored)", w.watchDir, len(w.seen))

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.ScanOnce(ctx)
		}
	}
}

// ScanOnce checks for new subdirectories in watchDir and imports them once stable.
func (w *DownloadsWatcher) ScanOnce(ctx context.Context) {
	entries, err := os.ReadDir(w.watchDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		if !e.IsDir() {
			continue
		}
		dirPath := filepath.Join(w.watchDir, e.Name())
		if w.seen[dirPath] {
			continue
		}

		snap := inspectFolderSnapshot(dirPath)
		if snap.hasPartial || snap.audioCount == 0 {
			delete(w.pending, dirPath)
			continue
		}

		prev, ok := w.pending[dirPath]
		if !ok || prev.audioCount != snap.audioCount || prev.totalBytes != snap.totalBytes {
			// Wait one more tick to ensure torrent/file copy has finished writing.
			w.pending[dirPath] = snap
			continue
		}

		delete(w.pending, dirPath)
		tracks, impErr := w.server.ImportLocalFolder(ctx, dirPath, "", "", false)
		if impErr != nil {
			log.Printf("[Watcher] Auto-import %q failed: %v", dirPath, impErr)
			continue
		}
		w.seen[dirPath] = true
		log.Printf("[Watcher] Auto-imported %d tracks from %q", len(tracks), dirPath)
	}
}

func inspectFolderSnapshot(root string) folderSnapshot {
	var snap folderSnapshot
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		for _, suffix := range []string{".!qb", ".part", ".crdownload", ".tmp", ".aria2", ".utpart"} {
			if strings.HasSuffix(lower, suffix) {
				snap.hasPartial = true
				return nil
			}
		}
		if _, ok := validateAudioExt(d.Name()); ok {
			if info, statErr := d.Info(); statErr == nil {
				if info.Size() == 0 || hasZeroHeader(p) {
					snap.hasPartial = true
					return nil
				}
				snap.audioCount++
				snap.totalBytes += info.Size()
			}
		}
		return nil
	})
	return snap
}

func hasZeroHeader(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	var buf [16]byte
	n, err := f.Read(buf[:])
	if err != nil || n == 0 {
		return true
	}
	for i := 0; i < n; i++ {
		if buf[i] != 0 {
			return false
		}
	}
	return true
}
