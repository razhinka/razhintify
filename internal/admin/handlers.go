package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"razhintify/internal/audiotags"
	"razhintify/internal/domain"
	"razhintify/internal/library"
	"razhintify/internal/resolver"
	"razhintify/internal/spotify"
)

const (
	maxUploadBodyBytes  = 512 << 20 // 512 MiB
	maxZipEntryBytes    = 256 << 20 // 256 MiB per extracted audio file
	maxCoverUploadBytes = 20 << 20  // 20 MiB
)

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}

// ── Track Listing & Search ──────────────────────────────────────────────────

func (s *Server) handleListTracks(w http.ResponseWriter, r *http.Request) {
	tracks, err := s.store.ListAllTracks(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	albumFilter := strings.TrimSpace(r.URL.Query().Get("album"))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if albumFilter != "" || q != "" {
		filtered := make([]domain.Track, 0, len(tracks))
		for _, t := range tracks {
			if albumFilter != "" && !strings.EqualFold(t.Album, albumFilter) {
				continue
			}
			if q != "" &&
				!strings.Contains(strings.ToLower(t.Title), q) &&
				!strings.Contains(strings.ToLower(t.Artist), q) &&
				!strings.Contains(strings.ToLower(t.Album), q) {
				continue
			}
			filtered = append(filtered, t)
		}
		tracks = filtered
	}

	sort.SliceStable(tracks, func(i, j int) bool {
		ai := strings.ToLower(tracks[i].Album)
		aj := strings.ToLower(tracks[j].Album)
		if ai != aj {
			return ai < aj
		}
		ni, nj := tracks[i].TrackNumber, tracks[j].TrackNumber
		if ni != nj {
			if ni <= 0 {
				return false
			}
			if nj <= 0 {
				return true
			}
			return ni < nj
		}
		return strings.ToLower(tracks[i].Title) < strings.ToLower(tracks[j].Title)
	})

	if tracks == nil {
		tracks = []domain.Track{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"tracks": tracks})
}

// ── Ingest: URL / File / Zip ────────────────────────────────────────────────

type importURLRequest struct {
	URL    string `json:"url"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
}

type urlInspector interface {
	InspectURL(ctx context.Context, rawURL string) (domain.AudioCandidate, error)
}

func (s *Server) handleImportURL(w http.ResponseWriter, r *http.Request) {
	var req importURLRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		writeJSONError(w, http.StatusBadRequest, "url is required")
		return
	}
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		writeJSONError(w, http.StatusBadRequest, "url must be a valid http or https URL")
		return
	}
	if s.resolver == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "media resolver is not configured")
		return
	}

	dlCtx, cancel := context.WithTimeout(r.Context(), s.cfg.DownloadTimeout)
	defer cancel()

	sourceType := detectSourceType(rawURL)
	title := strings.TrimSpace(req.Title)
	artist := strings.TrimSpace(req.Artist)
	album := strings.TrimSpace(req.Album)
	var durationSec int
	var coverURL string

	if inspector, ok := s.resolver.(urlInspector); ok {
		if meta, inspectErr := inspector.InspectURL(dlCtx, rawURL); inspectErr == nil {
			if title == "" {
				title = strings.TrimSpace(meta.Title)
			}
			if artist == "" {
				artist = strings.TrimSpace(meta.Artist)
			}
			if album == "" {
				album = strings.TrimSpace(meta.Album)
			}
			durationSec = meta.DurationSec
			coverURL = strings.TrimSpace(meta.ThumbnailURL)
			if meta.Provider != "" {
				sourceType = meta.Provider
			}
		}
	}

	if title == "" {
		base := path.Base(parsed.Path)
		stem := strings.TrimSuffix(base, path.Ext(base))
		if stem != "" && stem != "." && stem != "/" && !strings.EqualFold(stem, "watch") {
			title = stem
		} else if vid := strings.TrimSpace(parsed.Query().Get("v")); vid != "" {
			title = "YouTube " + vid
		} else {
			title = "Untitled Track"
		}
	}
	if artist == "" {
		artist = "Unknown Artist"
	}

	cand := domain.AudioCandidate{
		Provider:     sourceType,
		Title:        title,
		Artist:       artist,
		Album:        album,
		DurationSec:  durationSec,
		WebpageURL:   rawURL,
		ThumbnailURL: coverURL,
	}
	fetchedPath, fetchedExt, err := s.resolver.FetchOriginal(dlCtx, cand, s.cfg.TempDir)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "failed to fetch audio from URL: "+err.Error())
		return
	}

	ext := domain.NormalizeExt(string(fetchedExt))
	if ext == "" {
		ext = domain.NormalizeExt(filepath.Ext(fetchedPath))
	}
	if ext == "" {
		ext = domain.ExtM4A
	}
	mimeType := ext.MimeType()
	if ext == "webm" && mimeType == "application/octet-stream" {
		mimeType = "audio/webm"
	}

	trackID := domain.GenerateTrackID(artist, title)
	destPath := filepath.Join(s.cfg.AudioDir, trackID+"."+string(ext))
	if err := moveFile(fetchedPath, destPath); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to store fetched audio: "+err.Error())
		return
	}

	if tags, tagErr := audiotags.ExtractFile(destPath); tagErr == nil && len(tags.Picture) > 0 {
		s.saveExtractedCover(trackID, tags.Picture, false)
	} else if coverURL != "" && !s.hasCoverFile(trackID) {
		s.fetchAndSaveCoverURL(dlCtx, trackID, coverURL)
	}

	info, err := os.Stat(destPath)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to stat stored audio: "+err.Error())
		return
	}

	if durationSec == 0 {
		durationSec = audiotags.ProbeDurationSec(r.Context(), destPath)
	}

	track, err := s.persistTrackAndCache(r.Context(), domain.Track{
		ID:            trackID,
		Title:         title,
		Artist:        artist,
		Album:         album,
		DurationSec:   durationSec,
		FileExt:       ext,
		MimeType:      mimeType,
		FileSizeBytes: info.Size(),
		SourceType:    sourceType,
		SourceURL:     rawURL,
		CoverURL:      coverURL,
	}, destPath, true)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, track)
}

func (s *Server) fetchAndSaveCoverURL(ctx context.Context, trackID, coverURL string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return
	}
	cli := &http.Client{Timeout: 15 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(ct, "image/") {
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverUploadBytes))
	if err != nil || !audiotags.IsValidImageHeader(data) {
		return
	}
	s.saveExtractedCover(trackID, data, false)
}

func (s *Server) handleImportFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "missing audio file field")
		return
	}
	defer file.Close()

	ext, ok := validateAudioExt(header.Filename)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "unsupported audio extension (allowed: .flac, .mp3, .m4a, .opus, .ogg, .wav)")
		return
	}

	var trackNumber int
	hasTrackNumber := false
	if rawNum := strings.TrimSpace(r.FormValue("track_number")); rawNum != "" {
		n, convErr := strconv.Atoi(rawNum)
		if convErr != nil || n < 0 {
			writeJSONError(w, http.StatusBadRequest, "track_number must be a non-negative integer")
			return
		}
		trackNumber = n
		hasTrackNumber = true
	}

	tmpPath, sizeBytes, err := s.saveStreamToTemp(file, ext, maxUploadBodyBytes)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errFileTooLarge) {
			status = http.StatusBadRequest
		}
		writeJSONError(w, status, "failed to save audio file: "+err.Error())
		return
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	tags, _ := audiotags.ExtractFile(tmpPath)

	artist := strings.TrimSpace(r.FormValue("artist"))
	if artist == "" {
		artist = tags.Artist
	}
	if artist == "" {
		artist = "Unknown Artist"
	}

	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = tags.Title
	}
	if title == "" {
		base := filepath.Base(header.Filename)
		stem := strings.TrimSpace(strings.TrimSuffix(base, filepath.Ext(base)))
		title = cleanFilenameTitle(stem, artist)
		if title == "" {
			title = "Untitled Track"
		}
	}

	album := strings.TrimSpace(r.FormValue("album"))
	if album == "" {
		album = tags.Album
	}

	if !hasTrackNumber {
		trackNumber = tags.TrackNumber
	}

	trackID := domain.GenerateTrackID(artist, title)
	destPath := filepath.Join(s.cfg.AudioDir, trackID+"."+string(ext))
	if err := moveFile(tmpPath, destPath); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to save audio file: "+err.Error())
		return
	}
	cleanupTmp = false

	if len(tags.Picture) > 0 {
		s.saveExtractedCover(trackID, tags.Picture, true)
	}

	durationSec := audiotags.ProbeDurationSec(r.Context(), destPath)

	track, err := s.persistTrackAndCache(r.Context(), domain.Track{
		ID:            trackID,
		Title:         title,
		Artist:        artist,
		Album:         album,
		Genre:         tags.Genre,
		Year:          tags.Year,
		TrackNumber:   trackNumber,
		DurationSec:   durationSec,
		FileExt:       ext,
		MimeType:      ext.MimeType(),
		FileSizeBytes: sizeBytes,
		SourceType:    domain.SourceManual,
	}, destPath, true)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, track)
}

func (s *Server) handleImportZip(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "missing zip file field")
		return
	}
	defer file.Close()

	tmpZip, err := os.CreateTemp(s.cfg.TempDir, "import-*.zip")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create temp zip: "+err.Error())
		return
	}
	tmpZipPath := tmpZip.Name()
	defer os.Remove(tmpZipPath)

	zipSize, err := io.Copy(tmpZip, file)
	if closeErr := tmpZip.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to buffer zip file: "+err.Error())
		return
	}

	zf, err := os.Open(tmpZipPath)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to open temp zip: "+err.Error())
		return
	}
	defer zf.Close()

	zr, err := zip.NewReader(zf, zipSize)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid zip archive: "+err.Error())
		return
	}

	formAlbum := strings.TrimSpace(r.FormValue("album"))
	defaultAlbum := formAlbum
	if defaultAlbum == "" {
		base := filepath.Base(header.Filename)
		defaultAlbum = strings.TrimSpace(strings.TrimSuffix(base, filepath.Ext(base)))
		if defaultAlbum == "" {
			defaultAlbum = "Imported Album"
		}
	}
	formArtist := strings.TrimSpace(r.FormValue("artist"))

	type zipAudioEntry struct {
		file *zip.File
		ext  domain.FileExt
	}
	var entries []zipAudioEntry
	for _, f := range zr.File {
		if !isSafeZipPath(f.Name) {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("unsafe path in zip: %q", f.Name))
			return
		}
		if f.FileInfo().IsDir() || shouldIgnoreZipEntry(f.Name) {
			continue
		}
		ext, ok := validateAudioExt(f.Name)
		if !ok {
			continue
		}
		if f.UncompressedSize64 > maxZipEntryBytes {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("zip entry %q exceeds per-file size limit", f.Name))
			return
		}
		entries = append(entries, zipAudioEntry{file: f, ext: ext})
	}

	if len(entries) == 0 {
		writeJSONError(w, http.StatusBadRequest, "no valid audio files found in zip archive")
		return
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].file.Name < entries[j].file.Name
	})

	imported := make([]domain.Track, 0, len(entries))
	for i, entry := range entries {
		rc, err := entry.file.Open()
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("failed to read zip entry %q: %v", entry.file.Name, err))
			return
		}

		tmpPath, sizeBytes, saveErr := s.saveStreamToTemp(rc, entry.ext, maxZipEntryBytes)
		_ = rc.Close()
		if saveErr != nil {
			status := http.StatusInternalServerError
			if errors.Is(saveErr, errFileTooLarge) {
				status = http.StatusBadRequest
			}
			writeJSONError(w, status, fmt.Sprintf("failed to extract %q: %v", entry.file.Name, saveErr))
			return
		}

		tags, _ := audiotags.ExtractFile(tmpPath)

		artist := formArtist
		if artist == "" {
			artist = tags.Artist
		}
		if artist == "" {
			artist = "Unknown Artist"
		}

		title := tags.Title
		if title == "" {
			base := path.Base(strings.ReplaceAll(entry.file.Name, "\\", "/"))
			stem := strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
			title = cleanFilenameTitle(stem, artist)
			if title == "" {
				title = fmt.Sprintf("Track %02d", i+1)
			}
		}

		album := formAlbum
		if album == "" {
			album = tags.Album
		}
		if album == "" {
			album = defaultAlbum
		}

		trackNumber := tags.TrackNumber
		if trackNumber <= 0 {
			trackNumber = i + 1
		}

		trackID := domain.GenerateTrackID(artist, title)
		destPath := filepath.Join(s.cfg.AudioDir, trackID+"."+string(entry.ext))
		if err := moveFile(tmpPath, destPath); err != nil {
			_ = os.Remove(tmpPath)
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("failed to store %q: %v", entry.file.Name, err))
			return
		}

		if len(tags.Picture) > 0 {
			s.saveExtractedCover(trackID, tags.Picture, true)
		}

		durationSec := audiotags.ProbeDurationSec(r.Context(), destPath)

		track, err := s.persistTrackAndCache(r.Context(), domain.Track{
			ID:            trackID,
			Title:         title,
			Artist:        artist,
			Album:         album,
			Genre:         tags.Genre,
			Year:          tags.Year,
			TrackNumber:   trackNumber,
			DurationSec:   durationSec,
			FileExt:       entry.ext,
			MimeType:      entry.ext.MimeType(),
			FileSizeBytes: sizeBytes,
			SourceType:    domain.SourceManual,
		}, destPath, true)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		imported = append(imported, *track)
	}

	respAlbum := defaultAlbum
	if formAlbum == "" && len(imported) > 0 && imported[0].Album != "" {
		respAlbum = imported[0].Album
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"album":  respAlbum,
		"tracks": imported,
	})
}

type importFolderRequest struct {
	Path   string `json:"path"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
	Move   bool   `json:"move"`
}

var reReleaseTag = regexp.MustCompile(`(?i)\s*[\[\(](?:FLAC|MP3|AAC|ALAC|WEB|CD|VINYL|24BIT|16BIT|320|V0|LOSSLESS|RED)[^\]\)]*[\]\)]\s*$`)
var reLeadingBracketDate = regexp.MustCompile(`^\s*\[(\d{4})(?:[.\-]\d{2}[.\-]\d{2})?\]\s*`)
var reTrailingYearParen = regexp.MustCompile(`\s*[\(\[](\d{4})[\)\]]\s*$`)
var reTrailingYearDash = regexp.MustCompile(`\s+-\s+(\d{4})\s*$`)

func cleanFolderAlbumName(name string) string {
	s := strings.TrimSpace(name)
	for {
		cleaned := strings.TrimSpace(reReleaseTag.ReplaceAllString(s, ""))
		if cleaned == s || cleaned == "" {
			break
		}
		s = cleaned
	}
	return s
}

func extractYearAndClean(s string) (string, int) {
	year := 0
	s = cleanFolderAlbumName(s)
	if m := reLeadingBracketDate.FindStringSubmatch(s); len(m) == 2 {
		if y, err := strconv.Atoi(m[1]); err == nil && y >= 1900 && y <= 2100 {
			year = y
		}
		s = strings.TrimSpace(reLeadingBracketDate.ReplaceAllString(s, ""))
	}
	if m := reTrailingYearParen.FindStringSubmatch(s); len(m) == 2 {
		if y, err := strconv.Atoi(m[1]); err == nil && y >= 1900 && y <= 2100 && year == 0 {
			year = y
		}
		s = strings.TrimSpace(reTrailingYearParen.ReplaceAllString(s, ""))
	}
	if m := reTrailingYearDash.FindStringSubmatch(s); len(m) == 2 {
		if y, err := strconv.Atoi(m[1]); err == nil && y >= 1900 && y <= 2100 && year == 0 {
			year = y
		}
		s = strings.TrimSpace(reTrailingYearDash.ReplaceAllString(s, ""))
	}
	return cleanFolderAlbumName(s), year
}

func parseFolderMetadata(dir, rootPath string) (artist, album string, year int) {
	cleaned, yr := extractYearAndClean(filepath.Base(dir))
	year = yr
	album = cleaned

	if idx := strings.Index(cleaned, " - "); idx > 0 {
		left := strings.TrimSpace(cleaned[:idx])
		right := strings.TrimSpace(cleaned[idx+3:])
		if left != "" && right != "" {
			artist = left
			album = right
		}
	}

	if artist == "" && filepath.Clean(dir) != filepath.Clean(rootPath) {
		rootClean, _ := extractYearAndClean(filepath.Base(rootPath))
		if idx := strings.Index(rootClean, " - "); idx > 0 {
			rootClean = strings.TrimSpace(rootClean[:idx])
		}
		if rootClean != "" {
			artist = rootClean
		}
	}
	return artist, album, year
}

func findFolderCover(dir string) []byte {
	searchDirs := []string{dir}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			for _, sub := range []string{"covers", "cover", "artwork", "scans", "scan"} {
				if strings.EqualFold(e.Name(), sub) {
					searchDirs = append(searchDirs, filepath.Join(dir, e.Name()))
					break
				}
			}
		}
	}
	if parent := filepath.Dir(dir); parent != "" && parent != dir {
		searchDirs = append(searchDirs, parent)
	}

	preferred := []string{"cover", "folder", "front", "album", "album_art", "art", "artwork"}
	var preferredPaths []string
	var fallbackPaths []string

	for _, sd := range searchDirs {
		entries, err := os.ReadDir(sd)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			switch ext {
			case ".jpg", ".jpeg", ".png", ".webp", ".gif":
			default:
				continue
			}
			stem := strings.ToLower(strings.TrimSuffix(e.Name(), ext))
			full := filepath.Join(sd, e.Name())
			isPreferred := false
			for _, p := range preferred {
				if stem == p {
					isPreferred = true
					break
				}
			}
			if isPreferred {
				preferredPaths = append(preferredPaths, full)
			} else {
				fallbackPaths = append(fallbackPaths, full)
			}
		}
	}

	for _, p := range append(preferredPaths, fallbackPaths...) {
		info, err := os.Stat(p)
		if err != nil || info.Size() <= 0 || info.Size() > maxCoverUploadBytes {
			continue
		}
		data, err := os.ReadFile(p)
		if err == nil && audiotags.IsValidImageHeader(data) {
			return data
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	if src == dst {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

type pickFolderRequest struct {
	InitialDir string `json:"initialDir"`
}

func (s *Server) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	var req pickFolderRequest
	if r.Body != nil {
		_ = decodeJSON(r, &req)
	}
	picker := s.folderPicker
	if picker == nil {
		picker = pickLocalFolder
	}
	selected, err := picker(r.Context(), strings.TrimSpace(req.InitialDir))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      selected,
		"cancelled": selected == "",
	})
}

func pickLocalFolder(ctx context.Context, initialDir string) (string, error) {
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("native folder picker is only supported on Windows; paste the folder path manually")
	}
	script := `Add-Type -AssemblyName System.Windows.Forms
$owner = New-Object System.Windows.Forms.Form
$owner.TopMost = $true
$dlg = New-Object System.Windows.Forms.FolderBrowserDialog
$dlg.Description = 'Select music folder to import'
$dlg.UseDescriptionForTitle = $true
$dlg.ShowNewFolderButton = $false
if ($env:RAZHINTIFY_INIT_DIR -and (Test-Path -LiteralPath $env:RAZHINTIFY_INIT_DIR)) { $dlg.SelectedPath = $env:RAZHINTIFY_INIT_DIR }
if ($dlg.ShowDialog($owner) -eq [System.Windows.Forms.DialogResult]::OK) { Write-Output $dlg.SelectedPath }
$owner.Dispose()`
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-STA", "-Command", script)
	if initialDir != "" {
		cmd.Env = append(os.Environ(), "RAZHINTIFY_INIT_DIR="+filepath.Clean(initialDir))
	}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("open folder picker: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

var (
	errInvalidFolder = errors.New("path must be an existing directory on disk")
	errNoAudioFiles  = errors.New("no valid audio files found in folder")
)

func (s *Server) handleImportFolder(w http.ResponseWriter, r *http.Request) {
	var req importFolderRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeJSONError(w, http.StatusBadRequest, "path is required")
		return
	}
	imported, err := s.ImportLocalFolder(r.Context(), req.Path, req.Artist, req.Album, req.Move)
	if err != nil {
		if errors.Is(err, errInvalidFolder) || errors.Is(err, errNoAudioFiles) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"imported": len(imported),
		"tracks":   imported,
	})
}

// ImportLocalFolder recursively scans rootPath for supported audio files and imports them.
func (s *Server) ImportLocalFolder(ctx context.Context, rawPath, artistOverride, albumOverride string, moveFiles bool) ([]domain.Track, error) {
	rootPath := filepath.Clean(strings.TrimSpace(rawPath))
	info, err := os.Stat(rootPath)
	if err != nil || !info.IsDir() {
		return nil, errInvalidFolder
	}

	type folderAudio struct {
		path string
		ext  domain.FileExt
	}
	byDir := make(map[string][]folderAudio)
	var dirs []string

	walkErr := filepath.WalkDir(rootPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		ext, ok := validateAudioExt(d.Name())
		if !ok {
			return nil
		}
		dir := filepath.Dir(p)
		if _, exists := byDir[dir]; !exists {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], folderAudio{path: p, ext: ext})
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("failed to scan folder: %w", walkErr)
	}
	if len(dirs) == 0 {
		return nil, errNoAudioFiles
	}

	sort.Strings(dirs)
	formArtist := strings.TrimSpace(artistOverride)
	formAlbum := strings.TrimSpace(albumOverride)

	imported := make([]domain.Track, 0)
	for _, dir := range dirs {
		files := byDir[dir]
		sort.Slice(files, func(i, j int) bool {
			return files[i].path < files[j].path
		})

		folderCover := findFolderCover(dir)
		defaultArtist, defaultAlbum, defaultYear := parseFolderMetadata(dir, rootPath)
		if formAlbum != "" {
			defaultAlbum = formAlbum
		}

		for i, f := range files {
			tags, _ := audiotags.ExtractFile(f.path)

			artist := formArtist
			if artist == "" {
				artist = tags.Artist
			}
			if artist == "" {
				artist = defaultArtist
			}
			if artist == "" {
				artist = "Unknown Artist"
			}

			album := formAlbum
			if album == "" {
				album = tags.Album
			}
			if album == "" {
				album = defaultAlbum
			}

			title := tags.Title
			if title == "" {
				base := filepath.Base(f.path)
				stem := strings.TrimSpace(strings.TrimSuffix(base, filepath.Ext(base)))
				title = cleanFilenameTitle(stem, artist)
				if title == "" {
					title = "Untitled Track"
				}
			}

			trackNumber := tags.TrackNumber
			if trackNumber <= 0 {
				trackNumber = i + 1
			}

			trackID := domain.GenerateTrackID(artist, title)
			destPath := filepath.Join(s.cfg.AudioDir, trackID+"."+string(f.ext))

			var transferErr error
			if moveFiles {
				transferErr = moveFile(f.path, destPath)
			} else {
				transferErr = copyFile(f.path, destPath)
			}
			if transferErr != nil {
				return nil, fmt.Errorf("failed to import %q: %w", f.path, transferErr)
			}

			if f.ext == domain.ExtM4A && audiotags.IsALAC(ctx, destPath) {
				flacPath := filepath.Join(s.cfg.AudioDir, trackID+".flac")
				if convErr := audiotags.ConvertALACToFLAC(ctx, destPath, flacPath); convErr == nil {
					_ = os.Remove(destPath)
					destPath = flacPath
					f.ext = domain.ExtFLAC
				}
			}

			st, statErr := os.Stat(destPath)
			if statErr != nil {
				return nil, statErr
			}

			if len(tags.Picture) > 0 {
				s.saveExtractedCover(trackID, tags.Picture, true)
			} else if len(folderCover) > 0 {
				s.saveExtractedCover(trackID, folderCover, false)
			}

			durationSec := audiotags.ProbeDurationSec(ctx, destPath)

			year := tags.Year
			if year == 0 {
				year = defaultYear
			}

			track, err := s.persistTrackAndCache(ctx, domain.Track{
				ID:            trackID,
				Title:         title,
				Artist:        artist,
				AlbumArtist:   tags.AlbumArtist,
				Album:         album,
				Genre:         tags.Genre,
				Year:          year,
				TrackNumber:   trackNumber,
				DurationSec:   durationSec,
				FileExt:       f.ext,
				MimeType:      f.ext.MimeType(),
				FileSizeBytes: st.Size(),
				SourceType:    domain.SourceManual,
			}, destPath, true)
			if err != nil {
				return nil, err
			}
			imported = append(imported, *track)
		}
	}

	return imported, nil
}

// ── Track Editing, Cover, Hot-Swap Audio & Deletion ─────────────────────────

type trackMetadataUpdater interface {
	UpdateTrackMetadata(ctx context.Context, track domain.Track) error
}

type patchTrackRequest struct {
	Title       *string   `json:"title"`
	Artist      *string   `json:"artist"`
	AlbumArtist *string   `json:"album_artist"`
	Artists     *[]string `json:"artists"`
	Album       *string   `json:"album"`
	Genre       *string   `json:"genre"`
	Year        *int      `json:"year"`
	TrackNumber *int      `json:"track_number"`
	IsStarred   *bool     `json:"is_starred"`
	CoverURL    *string   `json:"cover_url"`
}

func (s *Server) handlePatchTrack(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}

	track, err := s.store.GetTrackByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrTrackNotFound) {
			writeJSONError(w, http.StatusNotFound, "track not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var req patchTrackRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	if req.Title != nil {
		trimmed := strings.TrimSpace(*req.Title)
		if trimmed == "" {
			writeJSONError(w, http.StatusBadRequest, "title cannot be empty")
			return
		}
		track.Title = trimmed
	}
	if req.Artist != nil {
		trimmed := strings.TrimSpace(*req.Artist)
		if trimmed == "" {
			writeJSONError(w, http.StatusBadRequest, "artist cannot be empty")
			return
		}
		track.Artist = trimmed
	}
	if req.AlbumArtist != nil {
		track.AlbumArtist = strings.TrimSpace(*req.AlbumArtist)
	}
	if req.Artists != nil {
		cleaned := make([]string, 0, len(*req.Artists))
		for _, a := range *req.Artists {
			if t := strings.TrimSpace(a); t != "" {
				cleaned = append(cleaned, t)
			}
		}
		track.Artists = cleaned
	}
	if req.Album != nil {
		track.Album = strings.TrimSpace(*req.Album)
	}
	if req.Genre != nil {
		track.Genre = strings.TrimSpace(*req.Genre)
	}
	if req.Year != nil {
		if *req.Year < 0 {
			writeJSONError(w, http.StatusBadRequest, "year must be non-negative")
			return
		}
		track.Year = *req.Year
	}
	if req.TrackNumber != nil {
		if *req.TrackNumber < 0 {
			writeJSONError(w, http.StatusBadRequest, "track_number must be non-negative")
			return
		}
		track.TrackNumber = *req.TrackNumber
	}
	if req.CoverURL != nil {
		track.CoverURL = strings.TrimSpace(*req.CoverURL)
	}
	track.UpdatedAt = time.Now().UTC()

	if updater, ok := s.store.(trackMetadataUpdater); ok {
		err = updater.UpdateTrackMetadata(r.Context(), *track)
	} else {
		err = s.store.UpsertTrack(r.Context(), *track)
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if req.IsStarred != nil {
		if err := s.store.SetTrackStarred(r.Context(), id, *req.IsStarred); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	updated, err := s.store.GetTrackByID(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleGetTrackCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing track id", http.StatusBadRequest)
		return
	}
	s.serveTrackCover(w, r, id)
}

func (s *Server) serveTrackCover(w http.ResponseWriter, r *http.Request, id string) {
	for _, candidate := range s.coverPathsForID(id) {
		data, err := os.ReadFile(candidate)
		if err != nil || !audiotags.IsValidImageHeader(data) {
			continue
		}
		w.Header().Set("Content-Type", http.DetectContentType(data))
		_, _ = w.Write(data)
		return
	}

	var audioCandidates []string
	if cached, err := s.store.GetLocalCache(r.Context(), id); err == nil && cached != nil && cached.LocalPath != "" {
		audioCandidates = append(audioCandidates, cached.LocalPath)
	}
	if track, err := s.store.GetTrackByID(r.Context(), id); err == nil && track != nil && track.FileExt != "" {
		audioPath := filepath.Join(s.cfg.AudioDir, id+"."+string(track.FileExt))
		if len(audioCandidates) == 0 || audioCandidates[0] != audioPath {
			audioCandidates = append(audioCandidates, audioPath)
		}
	}

	for _, audioPath := range audioCandidates {
		if _, err := os.Stat(audioPath); err != nil {
			continue
		}
		tags, err := audiotags.ExtractFile(audioPath)
		if err != nil || len(tags.Picture) == 0 {
			continue
		}
		s.saveExtractedCover(id, tags.Picture, true)
		w.Header().Set("Content-Type", http.DetectContentType(tags.Picture))
		_, _ = w.Write(tags.Picture)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleUploadTrackCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}

	if _, err := s.store.GetTrackByID(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrTrackNotFound) {
			writeJSONError(w, http.StatusNotFound, "track not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxCoverUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "missing cover file field")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxCoverUploadBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read cover file: "+err.Error())
		return
	}
	if int64(len(data)) > maxCoverUploadBytes {
		writeJSONError(w, http.StatusBadRequest, "cover image exceeds maximum size")
		return
	}
	if !audiotags.IsValidImageHeader(data) {
		writeJSONError(w, http.StatusBadRequest, "invalid image file: expected JPEG, PNG, WebP, or GIF")
		return
	}

	s.removeTrackCoverFiles(id)
	destPath := filepath.Join(s.cfg.CoversDir, id+".img")
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to write cover file: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"track_id": id,
	})
}

func (s *Server) handleHotSwapAudio(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}

	track, err := s.store.GetTrackByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrTrackNotFound) {
			writeJSONError(w, http.StatusNotFound, "track not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "missing audio file field")
		return
	}
	defer file.Close()

	newExt, ok := validateAudioExt(header.Filename)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "unsupported audio extension (allowed: .flac, .mp3, .m4a, .opus, .ogg, .wav)")
		return
	}

	oldCache, _ := s.store.GetLocalCache(r.Context(), id)
	oldExtPath := ""
	if track.FileExt != "" {
		oldExtPath = filepath.Join(s.cfg.AudioDir, id+"."+string(track.FileExt))
	}

	destPath, sizeBytes, err := s.saveStreamToAudioDir(file, id, newExt, maxUploadBodyBytes)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to save replacement audio: "+err.Error())
		return
	}

	// Remove previous audio file if its path differs from the new destination.
	if oldExtPath != "" && oldExtPath != destPath {
		_ = os.Remove(oldExtPath)
	}
	if oldCache != nil && oldCache.LocalPath != "" && oldCache.LocalPath != destPath {
		_ = os.Remove(oldCache.LocalPath)
	}

	if tags, tagErr := audiotags.ExtractFile(destPath); tagErr == nil && len(tags.Picture) > 0 {
		s.saveExtractedCover(id, tags.Picture, false)
	}

	// Keep ID, IsStarred, AddedAt, and metadata intact; clear GDriveFileID on the struct.
	// Note: store.UpsertTrack uses COALESCE(NULLIF(excluded.gdrive_file_id, ''), tracks.gdrive_file_id),
	// so existing SQLite gdrive_file_id remains until overwritten by a future sync upload.
	now := time.Now().UTC()
	if track.DurationSec == 0 {
		track.DurationSec = audiotags.ProbeDurationSec(r.Context(), destPath)
	}
	track.FileExt = newExt
	track.MimeType = newExt.MimeType()
	track.FileSizeBytes = sizeBytes
	track.GDriveFileID = ""
	track.UpdatedAt = now

	if err := s.store.UpsertTrack(r.Context(), *track); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	isPinned := track.IsStarred || track.SourceType == domain.SourceManual
	if oldCache != nil && oldCache.IsPinned {
		isPinned = true
	}
	if err := s.store.UpsertLocalCache(r.Context(), domain.LocalCacheEntry{
		TrackID:        id,
		LocalPath:      destPath,
		SizeBytes:      sizeBytes,
		LastAccessedAt: now,
		IsPinned:       isPinned,
	}); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	updated, err := s.store.GetTrackByID(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Reflect cleared cloud audio reference in the response payload as well.
	updated.GDriveFileID = ""
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteTrack(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing track id")
		return
	}

	track, err := s.store.GetTrackByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrTrackNotFound) {
			writeJSONError(w, http.StatusNotFound, "track not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if cached, cErr := s.store.GetLocalCache(r.Context(), id); cErr == nil && cached != nil && cached.LocalPath != "" {
		_ = os.Remove(cached.LocalPath)
	}
	if track.FileExt != "" {
		_ = os.Remove(filepath.Join(s.cfg.AudioDir, id+"."+string(track.FileExt)))
	}
	s.removeTrackCoverFiles(id)

	if err := s.store.DeleteTrack(r.Context(), id); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "deleted",
		"id":     id,
	})
}

// ── Albums ──────────────────────────────────────────────────────────────────

type starredAlbumItem struct {
	AlbumID    string `json:"album_id"`
	Album      string `json:"album"`
	Artist     string `json:"artist"`
	TrackCount int    `json:"track_count"`
	CoverTrack string `json:"cover_track_id"`
	StarredAt  string `json:"starred_at"`
}

type setAlbumStarRequest struct {
	AlbumID string `json:"album_id"`
	Starred bool   `json:"starred"`
}

func (s *Server) handleListStarredAlbums(w http.ResponseWriter, r *http.Request) {
	starredMap, err := s.store.ListStarredAlbums(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(starredMap) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"albums": []starredAlbumItem{}})
		return
	}

	tracks, err := s.store.ListAllTracks(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var exceptions []string
	if exRepo, ok := s.store.(domain.ArtistExceptionRepository); ok {
		if exList, exErr := exRepo.ListArtistExceptions(r.Context()); exErr == nil {
			exceptions = exList
		}
	}

	libIdx := library.BuildIndex(tracks, exceptions)

	out := make([]starredAlbumItem, 0, len(starredMap))
	for aid, ts := range starredMap {
		item := starredAlbumItem{
			AlbumID:   aid,
			Album:     aid,
			StarredAt: ts.UTC().Format(time.RFC3339),
		}
		if alb, ok := libIdx.AlbumsByID[aid]; ok {
			item.Album = alb.Name
			item.Artist = alb.DisplayArtist
			item.TrackCount = len(alb.Tracks)
			if len(alb.Tracks) > 0 {
				item.CoverTrack = alb.Tracks[0].Track.ID
			}
		}
		out = append(out, item)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].StarredAt > out[j].StarredAt
	})

	writeJSON(w, http.StatusOK, map[string]any{"albums": out})
}

// ── Artist Exceptions ───────────────────────────────────────────────────────

func (s *Server) handleListArtistExceptions(w http.ResponseWriter, r *http.Request) {
	custom := []string{}
	if exRepo, ok := s.store.(domain.ArtistExceptionRepository); ok {
		list, err := exRepo.ListArtistExceptions(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if list != nil {
			custom = list
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"defaults": domain.DefaultArtistExceptions,
		"custom":   custom,
	})
}

func (s *Server) handleAddArtistException(w http.ResponseWriter, r *http.Request) {
	exRepo, ok := s.store.(domain.ArtistExceptionRepository)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "artist exceptions are not supported by this store")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := exRepo.AddArtistException(r.Context(), name); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	custom, err := exRepo.ListArtistExceptions(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if custom == nil {
		custom = []string{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"status": "ok",
		"name":   name,
		"custom": custom,
	})
}

func (s *Server) handleDeleteArtistException(w http.ResponseWriter, r *http.Request) {
	exRepo, ok := s.store.(domain.ArtistExceptionRepository)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "artist exceptions are not supported by this store")
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" && r.Body != nil {
		var req struct {
			Name string `json:"name"`
		}
		if err := decodeJSON(r, &req); err == nil {
			name = strings.TrimSpace(req.Name)
		}
	}
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := exRepo.DeleteArtistException(r.Context(), name); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	custom, err := exRepo.ListArtistExceptions(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if custom == nil {
		custom = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "deleted",
		"name":   name,
		"custom": custom,
	})
}

func (s *Server) handleSetAlbumStarred(w http.ResponseWriter, r *http.Request) {
	var req setAlbumStarRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	albumID := strings.TrimSpace(req.AlbumID)
	if albumID == "" {
		writeJSONError(w, http.StatusBadRequest, "album_id is required")
		return
	}
	if err := s.store.SetAlbumStarred(r.Context(), albumID, req.Starred); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"album_id": albumID,
		"starred":  req.Starred,
	})
}

type renameAlbumRequest struct {
	OldAlbum string `json:"old_album"`
	NewAlbum string `json:"new_album"`
	Artist   string `json:"artist"`
}

func (s *Server) handleRenameAlbum(w http.ResponseWriter, r *http.Request) {
	var req renameAlbumRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	oldAlbum := strings.TrimSpace(req.OldAlbum)
	newAlbum := strings.TrimSpace(req.NewAlbum)
	artist := strings.TrimSpace(req.Artist)
	if oldAlbum == "" || newAlbum == "" {
		writeJSONError(w, http.StatusBadRequest, "old_album and new_album are required")
		return
	}

	tracks, err := s.store.ListAllTracks(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	updated := 0
	now := time.Now().UTC()
	for _, t := range tracks {
		if t.Album != oldAlbum {
			continue
		}
		t.Album = newAlbum
		if artist != "" {
			t.Artist = artist
		}
		t.UpdatedAt = now
		if err := s.store.UpsertTrack(r.Context(), t); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		updated++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"updated":   updated,
		"old_album": oldAlbum,
		"new_album": newAlbum,
	})
}

func readUploadedCoverImage(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCoverUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return nil, false
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "missing cover file field")
		return nil, false
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxCoverUploadBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read cover file: "+err.Error())
		return nil, false
	}
	if int64(len(data)) > maxCoverUploadBytes {
		writeJSONError(w, http.StatusBadRequest, "cover image exceeds maximum size")
		return nil, false
	}
	if !audiotags.IsValidImageHeader(data) {
		writeJSONError(w, http.StatusBadRequest, "invalid image file (expected JPEG, PNG, WebP, or GIF)")
		return nil, false
	}
	return data, true
}

func (s *Server) handleUploadAlbumCover(w http.ResponseWriter, r *http.Request) {
	data, ok := readUploadedCoverImage(w, r)
	if !ok {
		return
	}

	album := strings.TrimSpace(r.FormValue("album"))
	if album == "" {
		writeJSONError(w, http.StatusBadRequest, "album is required")
		return
	}

	tracks, err := s.store.ListAllTracks(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	now := time.Now().UTC()
	updated := 0
	for _, t := range tracks {
		if !strings.EqualFold(t.Album, album) {
			continue
		}
		for _, oldPath := range s.coverPathsForID(t.ID) {
			_ = os.Remove(oldPath)
		}
		coverPath := filepath.Join(s.cfg.CoversDir, t.ID+".img")
		if err := os.WriteFile(coverPath, data, 0o644); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to save cover image: "+err.Error())
			return
		}
		t.UpdatedAt = now
		if err := s.store.UpsertTrack(r.Context(), t); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		updated++
	}

	if updated == 0 {
		writeJSONError(w, http.StatusNotFound, "no tracks found for album")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"album":        album,
		"updated":      updated,
		"content_type": http.DetectContentType(data),
	})
}

type reorderTracksRequest struct {
	TrackIDs []string `json:"track_ids"`
	StartAt  int      `json:"start_at"`
}

func (s *Server) handleReorderTracks(w http.ResponseWriter, r *http.Request) {
	var req reorderTracksRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	if len(req.TrackIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "track_ids is required")
		return
	}

	startAt := req.StartAt
	if startAt <= 0 {
		startAt = 1
	}

	tracks := make([]domain.Track, 0, len(req.TrackIDs))
	for _, rawID := range req.TrackIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "track_ids cannot contain empty values")
			return
		}
		t, err := s.store.GetTrackByID(r.Context(), id)
		if err != nil {
			if errors.Is(err, domain.ErrTrackNotFound) {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("track %q not found", id))
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		tracks = append(tracks, *t)
	}

	now := time.Now().UTC()
	updated := 0
	for i, t := range tracks {
		t.TrackNumber = startAt + i
		t.UpdatedAt = now
		if err := s.store.UpsertTrack(r.Context(), t); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		updated++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"updated": updated,
	})
}

func (s *Server) handleDiscoverAlbums(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSONError(w, http.StatusBadRequest, "q parameter is required")
		return
	}
	results, err := resolver.DiscoverAlbums(r.Context(), nil, q, 12)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"albums": results})
}

func (s *Server) handleDiscoverAlbumDetails(w http.ResponseWriter, r *http.Request) {
	provider := strings.TrimSpace(r.PathValue("provider"))
	id := strings.TrimSpace(r.PathValue("id"))
	if provider == "" || id == "" {
		writeJSONError(w, http.StatusBadRequest, "provider and id are required")
		return
	}
	details, err := resolver.FetchAlbumDetails(r.Context(), nil, provider, id)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, details)
}

type importCatalogAlbumRequest struct {
	Album    string                `json:"album"`
	Artist   string                `json:"artist"`
	Year     int                   `json:"year"`
	Genre    string                `json:"genre"`
	CoverURL string                `json:"cover_url"`
	Download bool                  `json:"download"`
	Tracks   []resolver.AlbumTrack `json:"tracks"`
}

func (s *Server) handleImportCatalogAlbum(w http.ResponseWriter, r *http.Request) {
	var req importCatalogAlbumRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	albumName := strings.TrimSpace(req.Album)
	defaultArtist := strings.TrimSpace(req.Artist)
	if albumName == "" || len(req.Tracks) == 0 {
		writeJSONError(w, http.StatusBadRequest, "album and tracks are required")
		return
	}

	coverURL := strings.TrimSpace(req.CoverURL)
	now := time.Now().UTC()
	imported := make([]domain.Track, 0, len(req.Tracks))
	for i, tr := range req.Tracks {
		title := strings.TrimSpace(tr.Title)
		if title == "" {
			continue
		}
		artist := strings.TrimSpace(tr.Artist)
		if artist == "" {
			artist = defaultArtist
		}
		if artist == "" {
			artist = "Unknown Artist"
		}
		pos := tr.TrackNumber
		if pos <= 0 {
			pos = i + 1
		}
		tid := domain.GenerateTrackID(artist, title)
		if coverURL != "" && !s.hasCoverFile(tid) {
			s.fetchAndSaveCoverURL(r.Context(), tid, coverURL)
		}

		// Preserve existing local audio metadata if track is already cached.
		existing, err := s.store.GetTrackByID(r.Context(), tid)
		track := domain.Track{
			ID:          tid,
			Title:       title,
			Artist:      artist,
			Album:       albumName,
			Genre:       strings.TrimSpace(req.Genre),
			Year:        req.Year,
			TrackNumber: pos,
			DurationSec: tr.DurationSec,
			SourceType:  domain.SourceDeezer,
			AddedAt:     now,
			UpdatedAt:   now,
		}
		if err == nil && existing != nil {
			track.FileExt = existing.FileExt
			track.MimeType = existing.MimeType
			track.FileSizeBytes = existing.FileSizeBytes
			track.GDriveFileID = existing.GDriveFileID
			track.IsStarred = existing.IsStarred
			if existing.SourceType != "" {
				track.SourceType = existing.SourceType
			}
			if existing.DurationSec > 0 {
				track.DurationSec = existing.DurationSec
			}
			if !existing.AddedAt.IsZero() {
				track.AddedAt = existing.AddedAt
			}
		}

		if err := s.store.UpsertTrack(r.Context(), track); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		imported = append(imported, track)
	}

	hydrationStarted := false
	if req.Download && s.resolver != nil && len(imported) > 0 {
		s.hydrateMu.Lock()
		if !s.hydrate.running {
			pending, pErr := s.collectHydrationTracks(r.Context(), "", albumName, 0)
			if pErr == nil && len(pending) > 0 {
				hCtx, cancel := context.WithCancel(context.Background())
				s.hydrate = hydrateState{
					running: true,
					total:   len(pending),
					cancel:  cancel,
				}
				go s.runHydration(hCtx, cancel, pending)
				hydrationStarted = true
			}
		}
		s.hydrateMu.Unlock()
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"imported":          len(imported),
		"album":             albumName,
		"tracks":            imported,
		"hydration_started": hydrationStarted,
	})
}

func (s *Server) handleInspectYouTubeAlbum(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	info, err := resolver.InspectYouTubeAlbum(r.Context(), req.URL)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

type importYouTubeAlbumRequest struct {
	URL      string                    `json:"url"`
	Album    string                    `json:"album"`
	Artist   string                    `json:"artist"`
	Year     int                       `json:"year"`
	Genre    string                    `json:"genre"`
	CoverURL string                    `json:"cover_url"`
	Tracks   []resolver.YouTubeChapter `json:"tracks"`
}

func (s *Server) handleImportYouTubeAlbum(w http.ResponseWriter, r *http.Request) {
	var req importYouTubeAlbumRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	rawURL := strings.TrimSpace(req.URL)
	albumName := strings.TrimSpace(req.Album)
	artistName := strings.TrimSpace(req.Artist)
	if rawURL == "" || albumName == "" || len(req.Tracks) == 0 {
		writeJSONError(w, http.StatusBadRequest, "url, album, and tracks are required")
		return
	}
	if artistName == "" {
		artistName = "Unknown Artist"
	}

	splitDir, err := os.MkdirTemp(s.cfg.TempDir, "yt-album-*")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = os.RemoveAll(splitDir) }()

	splitFiles, ext, err := resolver.DownloadAndSplitYouTubeAlbum(r.Context(), rawURL, splitDir, splitDir, req.Tracks)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	coverURL := strings.TrimSpace(req.CoverURL)
	imported := make([]domain.Track, 0, len(splitFiles))
	for i, srcPath := range splitFiles {
		ch := req.Tracks[i]
		title := strings.TrimSpace(ch.Title)
		if title == "" {
			title = fmt.Sprintf("Track %d", i+1)
		}
		pos := ch.TrackNumber
		if pos <= 0 {
			pos = i + 1
		}
		tid := domain.GenerateTrackID(artistName, title)
		destPath := filepath.Join(s.cfg.AudioDir, tid+"."+string(ext))
		if err := moveFile(srcPath, destPath); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		st, statErr := os.Stat(destPath)
		if statErr != nil {
			writeJSONError(w, http.StatusInternalServerError, statErr.Error())
			return
		}
		if coverURL != "" && !s.hasCoverFile(tid) {
			s.fetchAndSaveCoverURL(r.Context(), tid, coverURL)
		}
		dur := ch.DurationSec
		if dur <= 0 {
			dur = audiotags.ProbeDurationSec(r.Context(), destPath)
		}
		tr, err := s.persistTrackAndCache(r.Context(), domain.Track{
			ID:            tid,
			Title:         title,
			Artist:        artistName,
			Album:         albumName,
			Genre:         strings.TrimSpace(req.Genre),
			Year:          req.Year,
			TrackNumber:   pos,
			DurationSec:   dur,
			FileExt:       ext,
			MimeType:      ext.MimeType(),
			FileSizeBytes: st.Size(),
			SourceType:    domain.SourceYouTube,
		}, destPath, false)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		imported = append(imported, *tr)
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"imported": len(imported),
		"album":    albumName,
		"tracks":   imported,
	})
}

type stripTitlePrefixRequest struct {
	Album  string `json:"album"`
	Prefix string `json:"prefix"`
}

func (s *Server) handleStripTitlePrefix(w http.ResponseWriter, r *http.Request) {
	var req stripTitlePrefixRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	albumFilter := strings.TrimSpace(req.Album)
	customPrefix := strings.TrimSpace(req.Prefix)

	tracks, err := s.store.ListAllTracks(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	updated := 0
	now := time.Now().UTC()
	for _, t := range tracks {
		if albumFilter != "" && !strings.EqualFold(t.Album, albumFilter) {
			continue
		}

		newTitle := strings.TrimSpace(t.Title)
		if customPrefix != "" {
			if len(newTitle) > len(customPrefix) && strings.EqualFold(newTitle[:len(customPrefix)], customPrefix) {
				newTitle = strings.TrimSpace(newTitle[len(customPrefix):])
			}
		} else if t.Artist != "" && !strings.EqualFold(t.Artist, "Unknown Artist") {
			newTitle = stripArtistDashPrefix(newTitle, t.Artist)
		}

		if newTitle == "" || newTitle == t.Title {
			continue
		}

		t.Title = newTitle
		t.UpdatedAt = now
		if err := s.store.UpsertTrack(r.Context(), t); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		updated++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"updated": updated,
	})
}

// ── Playlists ───────────────────────────────────────────────────────────────

type upsertPlaylistRequest struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Comment  string   `json:"comment"`
	TrackIDs []string `json:"track_ids"`
}

func (s *Server) handleListPlaylists(w http.ResponseWriter, r *http.Request) {
	pls, err := s.store.ListPlaylists(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pls == nil {
		pls = []domain.Playlist{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlists": pls})
}

func (s *Server) handleUpsertPlaylist(w http.ResponseWriter, r *http.Request) {
	var req upsertPlaylistRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "playlist name is required")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = "pl_" + uuid.NewString()[:8]
	}
	trackIDs := req.TrackIDs
	if trackIDs == nil {
		trackIDs = []string{}
	}

	pl := domain.Playlist{
		ID:        id,
		Name:      name,
		Comment:   strings.TrimSpace(req.Comment),
		TrackIDs:  trackIDs,
		UpdatedAt: time.Now().UTC(),
	}
	if err := s.store.UpsertPlaylist(r.Context(), pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, pl)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "deleted",
		"id":     id,
	})
}

func (s *Server) findPlaylistByID(ctx context.Context, id string) (*domain.Playlist, error) {
	pls, err := s.store.ListPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	for i := range pls {
		if pls[i].ID == id {
			pl := pls[i]
			return &pl, nil
		}
	}
	return nil, nil
}

func (s *Server) handleGetPlaylistCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing playlist id", http.StatusBadRequest)
		return
	}

	for _, candidate := range s.coverPathsForID(id) {
		data, err := os.ReadFile(candidate)
		if err != nil || !audiotags.IsValidImageHeader(data) {
			continue
		}
		w.Header().Set("Content-Type", http.DetectContentType(data))
		_, _ = w.Write(data)
		return
	}

	pl, err := s.findPlaylistByID(r.Context(), id)
	if err != nil || pl == nil || len(pl.TrackIDs) == 0 {
		http.NotFound(w, r)
		return
	}
	firstTrackID := strings.TrimSpace(pl.TrackIDs[0])
	if firstTrackID == "" {
		http.NotFound(w, r)
		return
	}
	s.serveTrackCover(w, r, firstTrackID)
}

func (s *Server) handleUploadPlaylistCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing playlist id")
		return
	}

	pl, err := s.findPlaylistByID(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pl == nil {
		writeJSONError(w, http.StatusNotFound, "playlist not found")
		return
	}

	data, ok := readUploadedCoverImage(w, r)
	if !ok {
		return
	}

	s.removeTrackCoverFiles(id)
	if err := os.MkdirAll(s.cfg.CoversDir, 0o755); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to prepare covers dir: "+err.Error())
		return
	}
	destPath := filepath.Join(s.cfg.CoversDir, id+".img")
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to write cover file: "+err.Error())
		return
	}

	pl.UpdatedAt = time.Now().UTC()
	if err := s.store.UpsertPlaylist(r.Context(), *pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":           id,
		"content_type": http.DetectContentType(data),
	})
}

type playlistTracksRequest struct {
	TrackIDs []string `json:"track_ids"`
}

func (s *Server) handleAddPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing playlist id")
		return
	}

	var req playlistTracksRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	pl, err := s.findPlaylistByID(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pl == nil {
		writeJSONError(w, http.StatusNotFound, "playlist not found")
		return
	}

	seen := make(map[string]struct{}, len(pl.TrackIDs))
	for _, tid := range pl.TrackIDs {
		seen[tid] = struct{}{}
	}
	for _, rawID := range req.TrackIDs {
		tid := strings.TrimSpace(rawID)
		if tid == "" {
			continue
		}
		if _, exists := seen[tid]; exists {
			continue
		}
		seen[tid] = struct{}{}
		pl.TrackIDs = append(pl.TrackIDs, tid)
	}
	pl.UpdatedAt = time.Now().UTC()

	if err := s.store.UpsertPlaylist(r.Context(), *pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, *pl)
}

func (s *Server) handleReorderPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing playlist id")
		return
	}

	var req playlistTracksRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	pl, err := s.findPlaylistByID(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pl == nil {
		writeJSONError(w, http.StatusNotFound, "playlist not found")
		return
	}

	next := make([]string, 0, len(req.TrackIDs))
	for _, rawID := range req.TrackIDs {
		if tid := strings.TrimSpace(rawID); tid != "" {
			next = append(next, tid)
		}
	}
	pl.TrackIDs = next
	pl.UpdatedAt = time.Now().UTC()

	if err := s.store.UpsertPlaylist(r.Context(), *pl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, *pl)
}

// ── Unified Search, Virtual Tracks & Spotify Lazy Import ───────────────────

const maxSpotifyImportBytes = 64 << 20 // 64 MiB

func (s *Server) handleImportSpotify(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSpotifyImportBytes+1024*1024)
	if err := r.ParseMultipartForm(maxSpotifyImportBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to parse multipart form: "+err.Error())
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "file is required: "+err.Error())
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxSpotifyImportBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read uploaded file: "+err.Error())
		return
	}
	if int64(len(data)) > maxSpotifyImportBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "uploaded file exceeds 64 MiB limit")
		return
	}

	playlistFilter := strings.TrimSpace(r.FormValue("playlist_filter"))
	starAllRaw := strings.ToLower(strings.TrimSpace(r.FormValue("star_all")))
	starAll := starAllRaw == "true" || starAllRaw == "1" || starAllRaw == "on"

	var tracks []domain.Track
	var playlists []domain.Playlist

	ext := strings.ToLower(filepath.Ext(header.Filename))
	switch ext {
	case ".csv":
		playlistName := strings.TrimSpace(strings.TrimSuffix(filepath.Base(header.Filename), filepath.Ext(header.Filename)))
		if playlistFilter != "" && !strings.EqualFold(playlistName, playlistFilter) {
			writeJSON(w, http.StatusCreated, map[string]any{
				"tracks_imported":    0,
				"playlists_imported": 0,
				"playlists":          []domain.Playlist{},
			})
			return
		}
		normName := strings.ToLower(strings.ReplaceAll(playlistName, "_", " "))
		isLikedSongs := normName == "liked songs"
		var pl *domain.Playlist
		tracks, pl, err = spotify.ParseExportifyCSV(bytes.NewReader(data), playlistName, starAll || isLikedSongs)
		if err == nil && pl != nil {
			playlists = append(playlists, *pl)
		}

	case ".json":
		var probe map[string]json.RawMessage
		if jsonErr := json.Unmarshal(data, &probe); jsonErr != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON file: "+jsonErr.Error())
			return
		}
		if _, ok := probe["tracks"]; ok {
			tracks, err = spotify.ParseSpotifyLibraryJSON(bytes.NewReader(data))
		} else if _, ok := probe["playlists"]; ok {
			tracks, playlists, err = spotify.ParseSpotifyPlaylistsJSON(bytes.NewReader(data), playlistFilter)
			if err == nil && starAll {
				for i := range tracks {
					tracks[i].IsStarred = true
				}
			}
		} else {
			writeJSONError(w, http.StatusBadRequest, "unrecognized Spotify JSON format (expected 'tracks' or 'playlists' key)")
			return
		}

	case ".zip":
		tracks, playlists, err = spotify.ParseSpotifyZip(bytes.NewReader(data), int64(len(data)), playlistFilter, starAll)

	default:
		writeJSONError(w, http.StatusBadRequest, "unsupported file extension; expected .csv, .json, or .zip")
		return
	}

	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to parse spotify export: "+err.Error())
		return
	}

	ctx := r.Context()
	for _, t := range tracks {
		if err := s.store.UpsertTrack(ctx, t); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to save track: "+err.Error())
			return
		}
	}
	for _, pl := range playlists {
		if err := s.store.UpsertPlaylist(ctx, pl); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to save playlist: "+err.Error())
			return
		}
	}

	if playlists == nil {
		playlists = []domain.Playlist{}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"tracks_imported":    len(tracks),
		"playlists_imported": len(playlists),
		"playlists":          playlists,
	})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	qLower := strings.ToLower(q)

	localMatches := []domain.Track{}
	externalCandidates := []domain.AudioCandidate{}

	if q != "" {
		allTracks, err := s.store.ListAllTracks(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, t := range allTracks {
			if strings.Contains(strings.ToLower(t.Title), qLower) ||
				strings.Contains(strings.ToLower(t.Artist), qLower) ||
				strings.Contains(strings.ToLower(t.Album), qLower) {
				localMatches = append(localMatches, t)
			}
		}

		if s.resolver != nil {
			cands, err := s.resolver.Search(r.Context(), q)
			if err == nil && cands != nil {
				externalCandidates = cands
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"local":    localMatches,
		"external": externalCandidates,
	})
}

type addVirtualRequest struct {
	Candidate domain.AudioCandidate `json:"candidate"`
	Download  bool                  `json:"download"`
	Star      bool                  `json:"star"`
}

func (s *Server) handleAddVirtual(w http.ResponseWriter, r *http.Request) {
	var req addVirtualRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	cand := req.Candidate
	title := strings.TrimSpace(cand.Title)
	if title == "" {
		writeJSONError(w, http.StatusBadRequest, "candidate title is required")
		return
	}
	artist := strings.TrimSpace(cand.Artist)
	if artist == "" {
		artist = "Unknown Artist"
	}
	album := strings.TrimSpace(cand.Album)
	trackID := domain.GenerateTrackID(artist, title)

	sourceType := cand.Provider
	if sourceType == "" {
		sourceType = domain.SourceManual
	}
	sourceURL := firstNonEmpty(cand.WebpageURL, cand.DownloadURL)
	coverURL := strings.TrimSpace(cand.ThumbnailURL)

	if !req.Download {
		now := time.Now().UTC()
		track := domain.Track{
			ID:            trackID,
			Title:         title,
			Artist:        artist,
			Album:         album,
			DurationSec:   cand.DurationSec,
			FileExt:       "",
			MimeType:      "",
			FileSizeBytes: 0,
			SourceType:    sourceType,
			SourceURL:     sourceURL,
			CoverURL:      coverURL,
			IsStarred:     req.Star,
			AddedAt:       now,
			UpdatedAt:     now,
		}
		if err := s.store.UpsertTrack(r.Context(), track); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		saved, err := s.store.GetTrackByID(r.Context(), trackID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, saved)
		return
	}

	if s.resolver == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "media resolver is not configured")
		return
	}

	dlCtx, cancel := context.WithTimeout(r.Context(), s.cfg.DownloadTimeout)
	defer cancel()

	cand.Title = title
	cand.Artist = artist
	cand.Album = album
	cand.Provider = sourceType

	fetchedPath, fetchedExt, err := s.resolver.FetchOriginal(dlCtx, cand, s.cfg.TempDir)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "failed to fetch audio: "+err.Error())
		return
	}

	ext := domain.NormalizeExt(string(fetchedExt))
	if ext == "" {
		ext = domain.NormalizeExt(filepath.Ext(fetchedPath))
	}
	if ext == "" {
		ext = domain.ExtM4A
	}
	mimeType := ext.MimeType()
	if ext == "webm" && mimeType == "application/octet-stream" {
		mimeType = "audio/webm"
	}

	destPath := filepath.Join(s.cfg.AudioDir, trackID+"."+string(ext))
	if err := moveFile(fetchedPath, destPath); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to store fetched audio: "+err.Error())
		return
	}

	if tags, tagErr := audiotags.ExtractFile(destPath); tagErr == nil && len(tags.Picture) > 0 {
		s.saveExtractedCover(trackID, tags.Picture, false)
	} else if coverURL != "" && !s.hasCoverFile(trackID) {
		s.fetchAndSaveCoverURL(dlCtx, trackID, coverURL)
	}

	info, err := os.Stat(destPath)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to stat stored audio: "+err.Error())
		return
	}

	durationSec := cand.DurationSec
	if durationSec == 0 {
		durationSec = audiotags.ProbeDurationSec(r.Context(), destPath)
	}

	track, err := s.persistTrackAndCache(r.Context(), domain.Track{
		ID:            trackID,
		Title:         title,
		Artist:        artist,
		Album:         album,
		DurationSec:   durationSec,
		FileExt:       ext,
		MimeType:      mimeType,
		FileSizeBytes: info.Size(),
		SourceType:    sourceType,
		SourceURL:     sourceURL,
		CoverURL:      coverURL,
		IsStarred:     req.Star,
	}, destPath, false)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, track)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// ── Shared Helpers ──────────────────────────────────────────────────────────

var errFileTooLarge = errors.New("file exceeds maximum allowed size")

func (s *Server) persistTrackAndCache(ctx context.Context, track domain.Track, localPath string, pinned bool) (*domain.Track, error) {
	now := time.Now().UTC()
	if track.AddedAt.IsZero() {
		track.AddedAt = now
	}
	track.UpdatedAt = now
	if track.MimeType == "" {
		track.MimeType = track.FileExt.MimeType()
	}

	if err := s.store.UpsertTrack(ctx, track); err != nil {
		return nil, err
	}
	if err := s.store.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        track.ID,
		LocalPath:      localPath,
		SizeBytes:      track.FileSizeBytes,
		LastAccessedAt: now,
		IsPinned:       pinned,
	}); err != nil {
		return nil, err
	}
	return s.store.GetTrackByID(ctx, track.ID)
}

func (s *Server) saveStreamToTemp(r io.Reader, ext domain.FileExt, maxBytes int64) (string, int64, error) {
	tmpFile, err := os.CreateTemp(s.cfg.TempDir, "audio-*."+string(ext))
	if err != nil {
		return "", 0, err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	n, err := io.Copy(tmpFile, io.LimitReader(r, maxBytes+1))
	if closeErr := tmpFile.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return "", 0, err
	}
	if n > maxBytes {
		return "", 0, errFileTooLarge
	}
	cleanupTmp = false
	return tmpPath, n, nil
}

func (s *Server) saveStreamToAudioDir(r io.Reader, trackID string, ext domain.FileExt, maxBytes int64) (string, int64, error) {
	tmpPath, n, err := s.saveStreamToTemp(r, ext, maxBytes)
	if err != nil {
		return "", 0, err
	}
	destPath := filepath.Join(s.cfg.AudioDir, trackID+"."+string(ext))
	if err := moveFile(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", 0, err
	}
	return destPath, n, nil
}

func (s *Server) hasCoverFile(id string) bool {
	for _, p := range s.coverPathsForID(id) {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func (s *Server) saveExtractedCover(id string, data []byte, overwrite bool) {
	if len(data) == 0 || !audiotags.IsValidImageHeader(data) {
		return
	}
	if !overwrite && s.hasCoverFile(id) {
		return
	}
	_ = os.WriteFile(filepath.Join(s.cfg.CoversDir, id+".img"), data, 0o644)
}

func (s *Server) coverPathsForID(id string) []string {
	exts := []string{".img", ".jpg", ".jpeg", ".png", ".webp", ".gif"}
	paths := make([]string, 0, len(exts))
	for _, ext := range exts {
		paths = append(paths, filepath.Join(s.cfg.CoversDir, id+ext))
	}
	return paths
}

func (s *Server) removeTrackCoverFiles(id string) {
	for _, p := range s.coverPathsForID(id) {
		_ = os.Remove(p)
	}
}

var reLeadingTrackNum = regexp.MustCompile(`^\s*\d{1,2}\s*(?:[-–—.]\s*|\s+)`)

// cleanFilenameTitle strips leading track numbers (e.g. "01 - ", "01. ", "1 ")
// and known "<artist> - " / "<artist> — " prefixes from filename-derived titles.
func cleanFilenameTitle(stem, artist string) string {
	s := strings.TrimSpace(stem)
	if s == "" {
		return ""
	}

	stripTrackNum := func(in string) string {
		if loc := reLeadingTrackNum.FindStringIndex(in); loc != nil {
			if rest := strings.TrimSpace(in[loc[1]:]); rest != "" {
				return rest
			}
		}
		return in
	}

	s = stripTrackNum(s)
	if artistTrimmed := strings.TrimSpace(artist); artistTrimmed != "" && !strings.EqualFold(artistTrimmed, "Unknown Artist") {
		if stripped := stripArtistDashPrefix(s, artistTrimmed); stripped != "" && stripped != s {
			s = stripTrackNum(stripped)
		}
	}
	return strings.TrimSpace(s)
}

func stripArtistDashPrefix(title, artist string) string {
	t := strings.TrimSpace(title)
	a := strings.TrimSpace(artist)
	if t == "" || a == "" || len(t) <= len(a) || !strings.EqualFold(t[:len(a)], a) {
		return t
	}
	rest := strings.TrimLeft(t[len(a):], " \t")
	for _, dash := range []string{"-", "—", "–"} {
		if strings.HasPrefix(rest, dash) {
			if candidate := strings.TrimSpace(strings.TrimPrefix(rest, dash)); candidate != "" {
				return candidate
			}
			break
		}
	}
	return t
}

func detectSourceType(rawURL string) domain.SourceType {
	lower := strings.ToLower(rawURL)
	if parsed, err := url.Parse(lower); err == nil {
		host := parsed.Hostname()
		switch {
		case strings.Contains(host, "youtube.com"), strings.Contains(host, "youtu.be"):
			return domain.SourceYouTube
		case strings.Contains(host, "soundcloud.com"), strings.Contains(host, "sndcdn.com"):
			return domain.SourceSoundCloud
		case strings.Contains(host, "hitmos"), strings.Contains(host, "hitmo"):
			return domain.SourceHitmos
		case strings.Contains(host, "deezer.com"):
			return domain.SourceDeezer
		}
	}
	return domain.SourceYouTube
}

func validateAudioExt(filename string) (domain.FileExt, bool) {
	rawExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	switch rawExt {
	case "flac", "mp3", "m4a", "opus", "ogg", "wav":
		return domain.NormalizeExt(rawExt), true
	default:
		return "", false
	}
}

func isSafeZipPath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") || filepath.IsAbs(name) {
		return false
	}
	slashed := strings.ReplaceAll(name, "\\", "/")
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func shouldIgnoreZipEntry(name string) bool {
	slashed := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(slashed, "__MACOSX/") {
		return true
	}
	base := path.Base(slashed)
	return base == ".DS_Store" || strings.HasPrefix(base, "._")
}

func moveFile(src, dst string) error {
	if src == dst {
		return nil
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		_ = in.Close()
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = in.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = in.Close()
		_ = os.Remove(dst)
		return err
	}
	_ = in.Close()
	_ = os.Remove(src)
	return nil
}

// ── Background Hydration ────────────────────────────────────────────────────

var errPlaylistNotFound = errors.New("playlist not found")

type hydrateState struct {
	running      bool
	total        int
	done         int
	succeeded    int
	failed       int
	currentTrack string
	lastError    string
	cancel       context.CancelFunc
}

type hydrateStatusResponse struct {
	Running      bool   `json:"running"`
	Total        int    `json:"total"`
	Done         int    `json:"done"`
	Succeeded    int    `json:"succeeded"`
	Failed       int    `json:"failed"`
	CurrentTrack string `json:"current_track"`
	LastError    string `json:"last_error"`
}

func (s *Server) hydrateStatusLocked() hydrateStatusResponse {
	return hydrateStatusResponse{
		Running:      s.hydrate.running,
		Total:        s.hydrate.total,
		Done:         s.hydrate.done,
		Succeeded:    s.hydrate.succeeded,
		Failed:       s.hydrate.failed,
		CurrentTrack: s.hydrate.currentTrack,
		LastError:    s.hydrate.lastError,
	}
}

func (s *Server) handleStartHydrate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PlaylistID string `json:"playlist_id"`
		Album      string `json:"album"`
		MinTracks  int    `json:"min_tracks"`
	}
	if r.Body != nil {
		if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
			return
		}
	}
	if s.resolver == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "media resolver is not configured")
		return
	}

	s.hydrateMu.Lock()
	if s.hydrate.running {
		status := s.hydrateStatusLocked()
		s.hydrateMu.Unlock()
		writeJSON(w, http.StatusConflict, status)
		return
	}
	s.hydrateMu.Unlock()

	pending, err := s.collectHydrationTracks(r.Context(), strings.TrimSpace(req.PlaylistID), strings.TrimSpace(req.Album), req.MinTracks)
	if err != nil {
		if errors.Is(err, errPlaylistNotFound) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.hydrateMu.Lock()
	if s.hydrate.running {
		status := s.hydrateStatusLocked()
		s.hydrateMu.Unlock()
		writeJSON(w, http.StatusConflict, status)
		return
	}
	if len(pending) == 0 {
		s.hydrate = hydrateState{}
		status := s.hydrateStatusLocked()
		s.hydrateMu.Unlock()
		writeJSON(w, http.StatusAccepted, status)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.hydrate = hydrateState{
		running: true,
		total:   len(pending),
		cancel:  cancel,
	}
	status := s.hydrateStatusLocked()
	s.hydrateMu.Unlock()

	go s.runHydration(ctx, cancel, pending)
	writeJSON(w, http.StatusAccepted, status)
}

func (s *Server) handleHydrateStatus(w http.ResponseWriter, r *http.Request) {
	s.hydrateMu.Lock()
	status := s.hydrateStatusLocked()
	s.hydrateMu.Unlock()
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleCancelHydrate(w http.ResponseWriter, r *http.Request) {
	s.hydrateMu.Lock()
	if s.hydrate.cancel != nil {
		s.hydrate.cancel()
	}
	status := s.hydrateStatusLocked()
	s.hydrateMu.Unlock()
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) collectHydrationTracks(ctx context.Context, playlistID, albumFilter string, minTracks int) ([]domain.Track, error) {
	var candidates []domain.Track
	if playlistID != "" {
		playlists, err := s.store.ListPlaylists(ctx)
		if err != nil {
			return nil, err
		}
		var target *domain.Playlist
		for i := range playlists {
			if playlists[i].ID == playlistID {
				target = &playlists[i]
				break
			}
		}
		if target == nil {
			return nil, errPlaylistNotFound
		}
		seen := make(map[string]struct{}, len(target.TrackIDs))
		for _, tid := range target.TrackIDs {
			if _, ok := seen[tid]; ok {
				continue
			}
			seen[tid] = struct{}{}
			t, err := s.store.GetTrackByID(ctx, tid)
			if err != nil {
				if errors.Is(err, domain.ErrTrackNotFound) {
					continue
				}
				return nil, err
			}
			candidates = append(candidates, *t)
		}
	} else {
		all, err := s.store.ListAllTracks(ctx)
		if err != nil {
			return nil, err
		}
		if albumFilter != "" {
			for _, t := range all {
				if strings.EqualFold(strings.TrimSpace(t.Album), albumFilter) {
					candidates = append(candidates, t)
				}
			}
		} else if minTracks > 0 {
			albumCounts := make(map[string]int)
			for _, t := range all {
				key := strings.ToLower(strings.TrimSpace(t.Album))
				if key != "" {
					albumCounts[key]++
				}
			}
			for _, t := range all {
				key := strings.ToLower(strings.TrimSpace(t.Album))
				if key != "" && albumCounts[key] >= minTracks {
					candidates = append(candidates, t)
				}
			}
		} else {
			candidates = all
		}
	}

	var pending []domain.Track
	for _, t := range candidates {
		if t.GDriveFileID != "" {
			continue
		}
		if t.FileSizeBytes == 0 || !s.hasLocalAudioFile(ctx, t) {
			pending = append(pending, t)
		}
	}
	return pending, nil
}

func (s *Server) hasLocalAudioFile(ctx context.Context, t domain.Track) bool {
	if cached, err := s.store.GetLocalCache(ctx, t.ID); err == nil && cached != nil && cached.LocalPath != "" {
		if info, statErr := os.Stat(cached.LocalPath); statErr == nil && !info.IsDir() {
			return true
		}
	}
	if ext := domain.NormalizeExt(string(t.FileExt)); ext != "" {
		p := filepath.Join(s.cfg.AudioDir, t.ID+"."+string(ext))
		if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func (s *Server) runHydration(ctx context.Context, cancel context.CancelFunc, tracks []domain.Track) {
	defer func() {
		cancel()
		s.hydrateMu.Lock()
		s.hydrate.running = false
		s.hydrate.currentTrack = ""
		s.hydrate.cancel = nil
		s.hydrateMu.Unlock()
	}()

	for i, t := range tracks {
		if i > 0 && s.cfg.HydrateDelay > 0 {
			timer := time.NewTimer(s.cfg.HydrateDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			return
		}

		label := strings.TrimSpace(t.Artist + " - " + t.Title)
		if t.Artist == "" {
			label = t.Title
		}
		s.hydrateMu.Lock()
		s.hydrate.currentTrack = label
		s.hydrateMu.Unlock()

		err := s.hydrateSingleTrack(ctx, t)
		if ctx.Err() != nil {
			return
		}

		s.hydrateMu.Lock()
		s.hydrate.done++
		if err != nil {
			s.hydrate.failed++
			s.hydrate.lastError = err.Error()
			log.Printf("[Hydrate] track %s (%s) failed: %v", t.ID, label, err)
		} else {
			s.hydrate.succeeded++
		}
		s.hydrateMu.Unlock()
	}
}

func (s *Server) hydrateSingleTrack(ctx context.Context, t domain.Track) error {
	dlCtx, dlCancel := context.WithTimeout(ctx, s.cfg.DownloadTimeout)
	defer dlCancel()

	query := strings.TrimSpace(t.Artist + " " + t.Title)
	cands, err := s.resolver.Search(dlCtx, query)
	if err != nil {
		return fmt.Errorf("search %q: %w", query, err)
	}
	ranked := resolver.RankCandidates(cands, t)
	if len(ranked) == 0 {
		return fmt.Errorf("no downloadable audio candidate for %q", query)
	}

	var (
		best         domain.AudioCandidate
		fetchedPath  string
		fetchedExt   domain.FileExt
		lastFetch    error
		hitmosFailed bool
	)
	attempts := 0
	for _, cand := range ranked {
		if cand.Provider == domain.SourceHitmos && hitmosFailed {
			continue
		}
		if attempts >= 6 {
			break
		}
		attempts++
		p, ext, fErr := s.resolver.FetchOriginal(dlCtx, cand, s.cfg.TempDir)
		if fErr == nil {
			best = cand
			fetchedPath = p
			fetchedExt = ext
			lastFetch = nil
			break
		}
		if cand.Provider == domain.SourceHitmos && strings.Contains(fErr.Error(), "403") {
			hitmosFailed = true
		}
		lastFetch = fErr
	}
	if lastFetch != nil {
		return fmt.Errorf("fetch %q: %w", query, lastFetch)
	}

	ext := domain.NormalizeExt(string(fetchedExt))
	if ext == "" {
		ext = domain.NormalizeExt(filepath.Ext(fetchedPath))
	}
	if ext == "" {
		ext = domain.ExtM4A
	}
	mimeType := ext.MimeType()
	if ext == "webm" && mimeType == "application/octet-stream" {
		mimeType = "audio/webm"
	}

	destPath := filepath.Join(s.cfg.AudioDir, t.ID+"."+string(ext))
	if err := moveFile(fetchedPath, destPath); err != nil {
		_ = os.Remove(fetchedPath)
		return fmt.Errorf("store audio %s: %w", t.ID, err)
	}

	info, err := os.Stat(destPath)
	if err != nil {
		return fmt.Errorf("stat audio %s: %w", t.ID, err)
	}

	if tags, tagErr := audiotags.ExtractFile(destPath); tagErr == nil && len(tags.Picture) > 0 {
		s.saveExtractedCover(t.ID, tags.Picture, false)
	} else if !s.hasCoverFile(t.ID) {
		coverURL := strings.TrimSpace(t.CoverURL)
		if coverURL == "" {
			coverURL = strings.TrimSpace(best.ThumbnailURL)
		}
		if coverURL != "" {
			s.fetchAndSaveCoverURL(dlCtx, t.ID, coverURL)
			if t.CoverURL == "" {
				t.CoverURL = coverURL
			}
		}
	}

	if t.DurationSec <= 0 {
		if dur := audiotags.ProbeDurationSec(dlCtx, destPath); dur > 0 {
			t.DurationSec = dur
		} else if best.DurationSec > 0 {
			t.DurationSec = best.DurationSec
		}
	}

	t.FileExt = ext
	t.MimeType = mimeType
	t.FileSizeBytes = info.Size()
	if best.Provider != "" {
		t.SourceType = best.Provider
	}
	if t.SourceURL == "" {
		if best.WebpageURL != "" {
			t.SourceURL = best.WebpageURL
		} else if best.DownloadURL != "" {
			t.SourceURL = best.DownloadURL
		}
	}

	persisted, err := s.persistTrackAndCache(ctx, t, destPath, false)
	if err != nil {
		return fmt.Errorf("persist %s: %w", t.ID, err)
	}
	t = *persisted

	if s.cloud != nil {
		fileID, sizeBytes, err := s.cloud.UploadTrackAudio(ctx, t.ID, destPath, t.FileExt)
		if err != nil {
			return fmt.Errorf("upload audio %s: %w", t.ID, err)
		}
		t.GDriveFileID = fileID
		if t.FileSizeBytes == 0 && sizeBytes > 0 {
			t.FileSizeBytes = sizeBytes
		}
		if t.GDriveCoverID == "" {
			for _, p := range s.coverPathsForID(t.ID) {
				if st, statErr := os.Stat(p); statErr != nil || st.IsDir() {
					continue
				}
				if f, openErr := os.Open(p); openErr == nil {
					if coverID, uploadErr := s.cloud.UploadCoverImage(ctx, t.ID, f); uploadErr == nil && coverID != "" {
						t.GDriveCoverID = coverID
					}
					_ = f.Close()
				}
				break
			}
		}
		t.UpdatedAt = time.Now().UTC()
		if err := s.store.UpsertTrack(ctx, t); err != nil {
			return fmt.Errorf("persist cloud ids %s: %w", t.ID, err)
		}
		if s.cfg.MaxCacheBytes > 0 {
			s.evictHydrationCache(ctx)
		}
	}

	return nil
}

type cloudBackedLRUEvictor interface {
	EvictCloudBackedLRUCache(ctx context.Context, maxBytes int64) ([]string, error)
}

func (s *Server) evictHydrationCache(ctx context.Context) {
	var (
		removed []string
		err     error
	)
	if evictor, ok := s.store.(cloudBackedLRUEvictor); ok {
		removed, err = evictor.EvictCloudBackedLRUCache(ctx, s.cfg.MaxCacheBytes)
	} else {
		removed, err = s.store.EvictLRUCache(ctx, s.cfg.MaxCacheBytes)
	}
	if err != nil {
		return
	}
	for _, p := range removed {
		_ = os.Remove(p)
	}
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
