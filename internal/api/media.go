package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"razhintify/internal/audiotags"
	"razhintify/internal/domain"
	"razhintify/internal/resolver"
)

const maxCoverBytes = 10 << 20

func (s *Server) handleStreamTrack(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}

	ctx := r.Context()
	track, err := s.store.GetTrackByID(ctx, id)
	if err != nil || track == nil {
		writeJSONError(w, http.StatusNotFound, "track not found")
		return
	}

	localPath, ext, err := s.resolveAudioFile(ctx, *track)
	if err != nil {
		log.Printf("[API Stream] id=%s err=%v", id, err)
		writeJSONError(w, http.StatusNotFound, "stream unavailable: "+err.Error())
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	bitrateRaw := strings.TrimSpace(r.URL.Query().Get("bitrate"))
	if format == "mp3" && (ext != domain.ExtMP3 || bitrateRaw != "") {
		bitrate := 192
		if bitrateRaw != "" {
			if parsed, pErr := strconv.Atoi(bitrateRaw); pErr == nil && parsed > 0 {
				bitrate = parsed
			}
		}
		if bitrate < 64 {
			bitrate = 64
		}
		if bitrate > 320 {
			bitrate = 320
		}
		transcodedPath := filepath.Join(s.cfg.TempDir, "transcode", fmt.Sprintf("%s_%dk.mp3", id, bitrate))
		if info, statErr := os.Stat(transcodedPath); statErr != nil || info.IsDir() || info.Size() == 0 {
			tp, _, tErr := s.doSingleFlight("transcode:"+id+":"+strconv.Itoa(bitrate), func() (string, domain.FileExt, error) {
				if err := audiotags.TranscodeToMP3(context.Background(), localPath, transcodedPath, bitrate); err != nil {
					return "", "", err
				}
				return transcodedPath, domain.ExtMP3, nil
			})
			if tErr != nil {
				log.Printf("[API Transcode] id=%s bitrate=%d err=%v", id, bitrate, tErr)
				writeJSONError(w, http.StatusInternalServerError, "transcode failed: "+tErr.Error())
				return
			}
			localPath = tp
		} else {
			localPath = transcodedPath
		}
		ext = domain.ExtMP3
	}

	if mime := ext.MimeType(); mime != "" && mime != "application/octet-stream" {
		w.Header().Set("Content-Type", mime)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, localPath)
}

func (s *Server) resolveAudioFile(ctx context.Context, t domain.Track) (string, domain.FileExt, error) {
	// 1. Check local cache / AudioDir directly.
	if cached, err := s.store.GetLocalCache(ctx, t.ID); err == nil && cached != nil && cached.LocalPath != "" {
		if info, statErr := os.Stat(cached.LocalPath); statErr == nil && !info.IsDir() && info.Size() > 0 {
			_ = s.store.TouchLocalCache(ctx, t.ID)
			ext := t.FileExt
			if ext == "" {
				ext = domain.NormalizeExt(filepath.Ext(cached.LocalPath))
			}
			return cached.LocalPath, ext, nil
		}
	}
	if ext := domain.NormalizeExt(string(t.FileExt)); ext != "" {
		candidate := filepath.Join(s.cfg.AudioDir, t.ID+"."+string(ext))
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() && info.Size() > 0 {
			_ = s.store.UpsertLocalCache(ctx, domain.LocalCacheEntry{
				TrackID:        t.ID,
				LocalPath:      candidate,
				SizeBytes:      info.Size(),
				LastAccessedAt: time.Now().UTC(),
			})
			return candidate, ext, nil
		}
	}

	// 2. Single-flight download from cloud or resolver.
	return s.doSingleFlight("audio:"+t.ID, func() (string, domain.FileExt, error) {
		dlCtx, cancel := context.WithTimeout(context.Background(), s.cfg.DownloadTimeout)
		defer cancel()

		// Try Google Drive first if backed by cloud.
		if t.GDriveFileID != "" && s.cloud != nil {
			ext := t.FileExt
			if ext == "" {
				ext = domain.ExtMP3
			}
			destPath := filepath.Join(s.cfg.AudioDir, t.ID+"."+string(ext))
			tmpPath := destPath + ".tmp"
			_ = os.Remove(tmpPath)

			rc, dlErr := s.cloud.DownloadFile(dlCtx, t.GDriveFileID)
			if dlErr == nil {
				out, createErr := os.Create(tmpPath)
				if createErr == nil {
					_, copyErr := io.Copy(out, rc)
					_ = out.Close()
					_ = rc.Close()
					if copyErr == nil && os.Rename(tmpPath, destPath) == nil {
						if info, stErr := os.Stat(destPath); stErr == nil && info.Size() > 0 {
							_ = s.store.UpsertLocalCache(dlCtx, domain.LocalCacheEntry{
								TrackID:        t.ID,
								LocalPath:      destPath,
								SizeBytes:      info.Size(),
								LastAccessedAt: time.Now().UTC(),
							})
							return destPath, ext, nil
						}
					} else {
						_ = os.Remove(tmpPath)
					}
				} else {
					_ = rc.Close()
				}
			}
		}

		// Fallback to lazy download via MediaResolver.
		if s.resolver == nil {
			return "", "", errors.New("audio not cached locally and resolver unavailable")
		}
		query := strings.TrimSpace(t.Artist + " " + t.Title)
		cands, err := s.resolver.Search(dlCtx, query)
		if err != nil {
			return "", "", fmt.Errorf("search %q: %w", query, err)
		}
		ranked := resolver.RankCandidates(cands, t)
		if len(ranked) == 0 {
			return "", "", fmt.Errorf("no downloadable candidate for %q", query)
		}

		var fetchedPath string
		var fetchedExt domain.FileExt
		var lastErr error
		for i, cand := range ranked {
			if i >= 5 {
				break
			}
			p, ext, fErr := s.resolver.FetchOriginal(dlCtx, cand, s.cfg.TempDir)
			if fErr == nil {
				fetchedPath = p
				fetchedExt = ext
				lastErr = nil
				break
			}
			lastErr = fErr
		}
		if lastErr != nil || fetchedPath == "" {
			return "", "", fmt.Errorf("fetch failed: %w", lastErr)
		}

		destPath := filepath.Join(s.cfg.AudioDir, t.ID+"."+string(fetchedExt))
		if err := os.Rename(fetchedPath, destPath); err != nil {
			return "", "", err
		}
		info, err := os.Stat(destPath)
		if err != nil {
			return "", "", err
		}

		updated := t
		updated.FileExt = fetchedExt
		updated.MimeType = fetchedExt.MimeType()
		updated.FileSizeBytes = info.Size()
		if updated.DurationSec == 0 {
			updated.DurationSec = audiotags.ProbeDurationSec(dlCtx, destPath)
		}
		_ = s.store.UpsertTrack(dlCtx, updated)
		_ = s.store.UpsertLocalCache(dlCtx, domain.LocalCacheEntry{
			TrackID:        t.ID,
			LocalPath:      destPath,
			SizeBytes:      info.Size(),
			LastAccessedAt: time.Now().UTC(),
		})
		return destPath, fetchedExt, nil
	})
}

func (s *Server) readCachedCover(id string) ([]byte, bool) {
	for _, ext := range []string{".img", ".jpg", ".jpeg", ".png", ".webp", ".gif"} {
		p := filepath.Join(s.cfg.CoversDir, id+ext)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if !audiotags.IsValidImageHeader(data) {
			_ = os.Remove(p)
			continue
		}
		return data, true
	}
	return nil, false
}

func (s *Server) handleGetTrackCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}

	if data, ok := s.readCachedCover(id); ok {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", http.DetectContentType(data))
		_, _ = w.Write(data)
		return
	}

	ctx := r.Context()
	track, err := s.store.GetTrackByID(ctx, id)
	if err != nil || track == nil {
		writeJSONError(w, http.StatusNotFound, "cover not found")
		return
	}

	if coverURL := strings.TrimSpace(track.CoverURL); coverURL != "" {
		if req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil); reqErr == nil {
			if resp, doErr := s.httpCli.Do(req); doErr == nil {
				data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes))
				_ = resp.Body.Close()
				if readErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 && audiotags.IsValidImageHeader(data) {
					_ = os.WriteFile(filepath.Join(s.cfg.CoversDir, id+".img"), data, 0o644)
					w.Header().Set("Content-Type", http.DetectContentType(data))
					_, _ = w.Write(data)
					return
				}
			}
		}
	}

	if track.GDriveCoverID != "" && s.cloud != nil {
		if rc, dlErr := s.cloud.DownloadFile(ctx, track.GDriveCoverID); dlErr == nil {
			data, readErr := io.ReadAll(io.LimitReader(rc, maxCoverBytes))
			_ = rc.Close()
			if readErr == nil && audiotags.IsValidImageHeader(data) {
				_ = os.WriteFile(filepath.Join(s.cfg.CoversDir, id+".img"), data, 0o644)
				w.Header().Set("Content-Type", http.DetectContentType(data))
				_, _ = w.Write(data)
				return
			}
		}
	}

	if ext := domain.NormalizeExt(string(track.FileExt)); ext != "" {
		audioPath := filepath.Join(s.cfg.AudioDir, id+"."+string(ext))
		if tags, tagErr := audiotags.ExtractFile(audioPath); tagErr == nil && len(tags.Picture) > 0 {
			_ = os.WriteFile(filepath.Join(s.cfg.CoversDir, id+".img"), tags.Picture, 0o644)
			w.Header().Set("Content-Type", http.DetectContentType(tags.Picture))
			_, _ = w.Write(tags.Picture)
			return
		}
	}

	writeJSONError(w, http.StatusNotFound, "cover not found")
}

func (s *Server) handleGetPlaylistCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing playlist id")
		return
	}
	if data, ok := s.readCachedCover(id); ok {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", http.DetectContentType(data))
		_, _ = w.Write(data)
		return
	}

	pl, err := s.findPlaylist(r.Context(), id)
	if err != nil || pl == nil || len(pl.TrackIDs) == 0 {
		writeJSONError(w, http.StatusNotFound, "cover not found")
		return
	}
	for _, tid := range pl.TrackIDs {
		if data, ok := s.readCachedCover(tid); ok {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", http.DetectContentType(data))
			_, _ = w.Write(data)
			return
		}
	}
	writeJSONError(w, http.StatusNotFound, "cover not found")
}
