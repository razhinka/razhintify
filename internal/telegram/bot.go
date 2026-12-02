package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"razhintify/internal/audiotags"
	"razhintify/internal/domain"
)

const (
	defaultAPIBaseURL = "https://api.telegram.org"
	pollTimeoutSec    = 25
	maxDownloadBytes  = 50 * 1024 * 1024
)

// Config configures the Telegram audio-upload/hot-swap bot.
type Config struct {
	Token         string
	AllowedUserID int64
	AudioDir      string
	CoversDir     string
	TempDir       string
	APIBaseURL    string
	HTTPClient    *http.Client
}

// Bot polls Telegram Bot API for audio uploads and either replaces matching
// tracks in the library or adds new tracks.
type Bot struct {
	cfg   Config
	store domain.StorageRepository
	http  *http.Client
}

// Update is a minimal Telegram Bot API update payload.
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

// Message is a minimal Telegram message payload.
type Message struct {
	MessageID int64     `json:"message_id"`
	From      *User     `json:"from"`
	Chat      Chat      `json:"chat"`
	Text      string    `json:"text"`
	Caption   string    `json:"caption"`
	Audio     *Audio    `json:"audio"`
	Document  *Document `json:"document"`
}

// User identifies a Telegram sender.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// Chat identifies a Telegram chat.
type Chat struct {
	ID int64 `json:"id"`
}

// Audio represents a Telegram audio attachment.
type Audio struct {
	FileID    string `json:"file_id"`
	Duration  int    `json:"duration"`
	Performer string `json:"performer"`
	Title     string `json:"title"`
	FileName  string `json:"file_name"`
	MimeType  string `json:"mime_type"`
	FileSize  int64  `json:"file_size"`
}

// Document represents a generic Telegram file attachment.
type Document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
}

type tgFile struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	FilePath string `json:"file_path"`
}

// New creates a configured Telegram Bot.
func New(cfg Config, store domain.StorageRepository) (*Bot, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("telegram bot token is required")
	}
	if store == nil {
		return nil, errors.New("storage repository is required")
	}
	if cfg.AudioDir == "" {
		cfg.AudioDir = filepath.Join("cache", "audio")
	}
	if cfg.CoversDir == "" {
		cfg.CoversDir = filepath.Join("cache", "covers")
	}
	if cfg.TempDir == "" {
		cfg.TempDir = filepath.Join("cache", "tmp")
	}
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = defaultAPIBaseURL
	}
	cfg.APIBaseURL = strings.TrimRight(cfg.APIBaseURL, "/")

	for _, dir := range []string{cfg.AudioDir, cfg.CoversDir, cfg.TempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create dir %s: %w", dir, err)
		}
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}

	return &Bot{
		cfg:   cfg,
		store: store,
		http:  client,
	}, nil
}

// Run starts long-polling Telegram for updates until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) {
	log.Printf("[Telegram] bot started (long polling)")
	var offset int64
	for {
		if ctx.Err() != nil {
			log.Printf("[Telegram] bot stopped")
			return
		}
		updates, err := b.getUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[Telegram] getUpdates error: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			b.HandleUpdate(ctx, upd)
		}
	}
}

// HandleUpdate processes a single Telegram update.
func (b *Bot) HandleUpdate(ctx context.Context, upd Update) {
	msg := upd.Message
	if msg == nil {
		return
	}
	if b.cfg.AllowedUserID != 0 {
		if msg.From == nil || msg.From.ID != b.cfg.AllowedUserID {
			return
		}
	}

	text := strings.TrimSpace(msg.Text)
	if strings.HasPrefix(text, "/start") || strings.HasPrefix(text, "/help") {
		_ = b.sendMessage(ctx, msg.Chat.ID,
			"Кидай аудио или файл (.flac, .mp3, .m4a, .opus, .ogg, .wav).\n"+
				"Если трек уже есть в библиотеке — заменю аудиофайл (сохранив ID, звёзды и плейлисты).\n"+
				"Если трека нет — добавлю как новый.\n\n"+
				"Подпись к файлу (необязательно): «Исполнитель - Название» или ID трека.")
		return
	}

	var fileID, fileName, mimeType, tgArtist, tgTitle string
	switch {
	case msg.Audio != nil:
		fileID = msg.Audio.FileID
		fileName = msg.Audio.FileName
		mimeType = msg.Audio.MimeType
		tgArtist = strings.TrimSpace(msg.Audio.Performer)
		tgTitle = strings.TrimSpace(msg.Audio.Title)
	case msg.Document != nil:
		fileID = msg.Document.FileID
		fileName = msg.Document.FileName
		mimeType = msg.Document.MimeType
	default:
		if text != "" {
			_ = b.sendMessage(ctx, msg.Chat.ID, "Пришли аудиофайл (.flac, .mp3, .m4a, .opus, .ogg, .wav).")
		}
		return
	}

	reply, err := b.processIncomingAudio(ctx, fileID, fileName, mimeType, tgArtist, tgTitle, msg.Caption)
	if err != nil {
		log.Printf("[Telegram] process audio failed: %v", err)
		_ = b.sendMessage(ctx, msg.Chat.ID, "❌ "+err.Error())
		return
	}
	_ = b.sendMessage(ctx, msg.Chat.ID, reply)
}

func (b *Bot) processIncomingAudio(
	ctx context.Context,
	fileID, fileName, mimeType, tgArtist, tgTitle, caption string,
) (string, error) {
	tf, err := b.getFile(ctx, fileID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "file is too big") {
			return "", errors.New("файл больше 20 МБ (лимит Telegram Bot API). Загрузи его через Web Studio (:4041)")
		}
		return "", fmt.Errorf("не удалось получить файл из Telegram: %w", err)
	}

	ext, ok := resolveAudioExt(fileName, mimeType, tf.FilePath)
	if !ok {
		return "", errors.New("неподдерживаемый формат. Нужен .flac, .mp3, .m4a, .opus, .ogg или .wav")
	}

	tmpPath, sizeBytes, err := b.downloadToTemp(ctx, tf.FilePath, ext)
	if err != nil {
		return "", fmt.Errorf("ошибка скачивания файла: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	tags, _ := audiotags.ExtractFile(tmpPath)
	artist, title, explicitID := resolveArtistTitle(caption, tags, tgArtist, tgTitle, fileName)

	existing, err := b.findMatchingTrack(ctx, explicitID, artist, title)
	if err != nil {
		return "", fmt.Errorf("ошибка поиска в библиотеке: %w", err)
	}

	if existing != nil {
		if err := b.replaceTrackAudio(ctx, existing, tmpPath, ext, sizeBytes, tags); err != nil {
			return "", fmt.Errorf("не удалось заменить трек: %w", err)
		}
		cleanupTmp = false
		return fmt.Sprintf("♻️ Заменён: %s — %s (%s, %s)",
			existing.Artist, existing.Title, strings.ToUpper(string(ext)), formatBytes(sizeBytes)), nil
	}

	created, err := b.addNewTrack(ctx, artist, title, tmpPath, ext, sizeBytes, tags)
	if err != nil {
		return "", fmt.Errorf("не удалось добавить трек: %w", err)
	}
	cleanupTmp = false
	return fmt.Sprintf("✅ Добавлен: %s — %s (%s, %s)",
		created.Artist, created.Title, strings.ToUpper(string(ext)), formatBytes(sizeBytes)), nil
}

func (b *Bot) replaceTrackAudio(
	ctx context.Context,
	track *domain.Track,
	tmpPath string,
	newExt domain.FileExt,
	sizeBytes int64,
	tags audiotags.Tags,
) error {
	oldCache, _ := b.store.GetLocalCache(ctx, track.ID)
	oldExtPath := ""
	if track.FileExt != "" {
		oldExtPath = filepath.Join(b.cfg.AudioDir, track.ID+"."+string(track.FileExt))
	}

	destPath := filepath.Join(b.cfg.AudioDir, track.ID+"."+string(newExt))
	if err := moveFile(tmpPath, destPath); err != nil {
		return err
	}

	if oldExtPath != "" && oldExtPath != destPath {
		_ = os.Remove(oldExtPath)
	}
	if oldCache != nil && oldCache.LocalPath != "" && oldCache.LocalPath != destPath {
		_ = os.Remove(oldCache.LocalPath)
	}

	if len(tags.Picture) > 0 {
		b.saveCover(track.ID, tags.Picture, true)
	}

	now := time.Now().UTC()
	if dur := audiotags.ProbeDurationSec(ctx, destPath); dur > 0 {
		track.DurationSec = dur
	}
	if tags.Genre != "" {
		track.Genre = tags.Genre
	}
	if tags.Year > 0 {
		track.Year = tags.Year
	}
	if track.Album == "" && tags.Album != "" {
		track.Album = tags.Album
	}
	if track.TrackNumber == 0 && tags.TrackNumber > 0 {
		track.TrackNumber = tags.TrackNumber
	}
	track.FileExt = newExt
	track.MimeType = newExt.MimeType()
	track.FileSizeBytes = sizeBytes
	track.SourceType = domain.SourceTelegram
	track.GDriveFileID = ""
	track.UpdatedAt = now

	if err := b.store.UpsertTrack(ctx, *track); err != nil {
		return err
	}

	isPinned := track.IsStarred || track.SourceType == domain.SourceManual
	if oldCache != nil && oldCache.IsPinned {
		isPinned = true
	}
	return b.store.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        track.ID,
		LocalPath:      destPath,
		SizeBytes:      sizeBytes,
		LastAccessedAt: now,
		IsPinned:       isPinned,
	})
}

func (b *Bot) addNewTrack(
	ctx context.Context,
	artist, title, tmpPath string,
	ext domain.FileExt,
	sizeBytes int64,
	tags audiotags.Tags,
) (*domain.Track, error) {
	trackID := domain.GenerateTrackID(artist, title)
	destPath := filepath.Join(b.cfg.AudioDir, trackID+"."+string(ext))
	if err := moveFile(tmpPath, destPath); err != nil {
		return nil, err
	}

	if len(tags.Picture) > 0 {
		b.saveCover(trackID, tags.Picture, true)
	}

	now := time.Now().UTC()
	track := domain.Track{
		ID:            trackID,
		Title:         title,
		Artist:        artist,
		Album:         tags.Album,
		Genre:         tags.Genre,
		Year:          tags.Year,
		TrackNumber:   tags.TrackNumber,
		DurationSec:   audiotags.ProbeDurationSec(ctx, destPath),
		FileExt:       ext,
		MimeType:      ext.MimeType(),
		FileSizeBytes: sizeBytes,
		SourceType:    domain.SourceTelegram,
		AddedAt:       now,
		UpdatedAt:     now,
	}

	if err := b.store.UpsertTrack(ctx, track); err != nil {
		return nil, err
	}
	if err := b.store.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        trackID,
		LocalPath:      destPath,
		SizeBytes:      sizeBytes,
		LastAccessedAt: now,
		IsPinned:       true,
	}); err != nil {
		return nil, err
	}
	return &track, nil
}

func (b *Bot) findMatchingTrack(ctx context.Context, explicitID, artist, title string) (*domain.Track, error) {
	if explicitID != "" {
		t, err := b.store.GetTrackByID(ctx, explicitID)
		if err == nil {
			return t, nil
		}
		if !errors.Is(err, domain.ErrTrackNotFound) {
			return nil, err
		}
	}

	exactID := domain.GenerateTrackID(artist, title)
	t, err := b.store.GetTrackByID(ctx, exactID)
	if err == nil {
		return t, nil
	}
	if !errors.Is(err, domain.ErrTrackNotFound) {
		return nil, err
	}

	wantArtist := normalizeMatchKey(artist)
	wantTitle := normalizeMatchKey(title)
	if wantArtist == "" || wantTitle == "" {
		return nil, nil
	}

	all, err := b.store.ListAllTracks(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if normalizeMatchKey(all[i].Artist) == wantArtist && normalizeMatchKey(all[i].Title) == wantTitle {
			return &all[i], nil
		}
	}
	return nil, nil
}

func resolveArtistTitle(caption string, tags audiotags.Tags, tgArtist, tgTitle, fileName string) (artist, title, explicitID string) {
	capTrim := strings.TrimSpace(caption)
	if isHexTrackID(capTrim) {
		explicitID = strings.ToLower(capTrim)
	} else if capTrim != "" {
		if a, t, ok := splitArtistTitle(capTrim); ok {
			artist, title = a, t
		} else {
			title = capTrim
		}
	}

	if artist == "" {
		artist = strings.TrimSpace(tags.Artist)
	}
	if artist == "" {
		artist = strings.TrimSpace(tgArtist)
	}

	if title == "" {
		title = strings.TrimSpace(tags.Title)
	}
	if title == "" {
		title = strings.TrimSpace(tgTitle)
	}

	if (artist == "" || title == "") && fileName != "" {
		base := filepath.Base(fileName)
		stem := strings.TrimSpace(strings.TrimSuffix(base, filepath.Ext(base)))
		if a, t, ok := splitArtistTitle(stem); ok {
			if artist == "" {
				artist = a
			}
			if title == "" {
				title = t
			}
		} else if title == "" {
			title = stem
		}
	}

	if artist == "" {
		artist = "Unknown Artist"
	}
	if title == "" {
		title = "Untitled Track"
	}
	return artist, title, explicitID
}

func splitArtistTitle(s string) (string, string, bool) {
	parts := strings.SplitN(s, " - ", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	a := strings.TrimSpace(parts[0])
	t := strings.TrimSpace(parts[1])
	if a == "" || t == "" {
		return "", "", false
	}
	return a, t, true
}

func isHexTrackID(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func normalizeMatchKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "ё", "е")
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevSpace = false
		} else if unicode.IsSpace(r) && !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func resolveAudioExt(fileName, mimeType, filePath string) (domain.FileExt, bool) {
	for _, candidate := range []string{fileName, filePath} {
		if ext, ok := extFromFilename(candidate); ok {
			return ext, true
		}
	}
	switch strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0])) {
	case "audio/flac", "audio/x-flac":
		return domain.ExtFLAC, true
	case "audio/mpeg", "audio/mp3":
		return domain.ExtMP3, true
	case "audio/mp4", "audio/m4a", "audio/x-m4a", "audio/aac":
		return domain.ExtM4A, true
	case "audio/opus":
		return domain.ExtOPUS, true
	case "audio/ogg":
		return domain.ExtOGG, true
	case "audio/wav", "audio/x-wav", "audio/wave":
		return domain.ExtWAV, true
	default:
		return "", false
	}
}

func extFromFilename(name string) (domain.FileExt, bool) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(strings.TrimSpace(name)), "."))
	switch domain.FileExt(ext) {
	case domain.ExtFLAC, domain.ExtMP3, domain.ExtM4A, domain.ExtOPUS, domain.ExtOGG, domain.ExtWAV:
		return domain.FileExt(ext), true
	default:
		return "", false
	}
}

func (b *Bot) getUpdates(ctx context.Context, offset int64) ([]Update, error) {
	endpoint := fmt.Sprintf("%s/bot%s/getUpdates?timeout=%d&offset=%d",
		b.cfg.APIBaseURL, b.cfg.Token, pollTimeoutSec, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, err
	}
	if !apiResp.OK {
		return nil, fmt.Errorf("telegram API error %d: %s", apiResp.ErrorCode, apiResp.Description)
	}
	var updates []Update
	if err := json.Unmarshal(apiResp.Result, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

func (b *Bot) getFile(ctx context.Context, fileID string) (*tgFile, error) {
	endpoint := fmt.Sprintf("%s/bot%s/getFile?file_id=%s",
		b.cfg.APIBaseURL, b.cfg.Token, url.QueryEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, err
	}
	if !apiResp.OK {
		return nil, fmt.Errorf("telegram API error %d: %s", apiResp.ErrorCode, apiResp.Description)
	}
	var tf tgFile
	if err := json.Unmarshal(apiResp.Result, &tf); err != nil {
		return nil, err
	}
	if tf.FilePath == "" {
		return nil, errors.New("empty file_path in getFile response")
	}
	return &tf, nil
}

func (b *Bot) downloadToTemp(ctx context.Context, filePath string, ext domain.FileExt) (string, int64, error) {
	endpoint := fmt.Sprintf("%s/file/bot%s/%s",
		b.cfg.APIBaseURL, b.cfg.Token, strings.TrimLeft(filePath, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", 0, err
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("download HTTP %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp(b.cfg.TempDir, "tg-*."+string(ext))
	if err != nil {
		return "", 0, err
	}
	tmpPath := tmpFile.Name()

	n, copyErr := io.Copy(tmpFile, io.LimitReader(resp.Body, maxDownloadBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", 0, closeErr
	}
	if n > maxDownloadBytes {
		_ = os.Remove(tmpPath)
		return "", 0, errors.New("file exceeds 50 MB limit")
	}
	return tmpPath, n, nil
}

func (b *Bot) sendMessage(ctx context.Context, chatID int64, text string) error {
	payload, err := json.Marshal(map[string]any{
		"chat_id": chatID,
		"text":    text,
	})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", b.cfg.APIBaseURL, b.cfg.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sendMessage HTTP %d", resp.StatusCode)
	}
	return nil
}

func (b *Bot) saveCover(trackID string, data []byte, overwrite bool) {
	if !audiotags.IsValidImageHeader(data) {
		return
	}
	dest := filepath.Join(b.cfg.CoversDir, trackID+".img")
	coverExts := []string{".img", ".jpg", ".jpeg", ".png", ".webp"}
	if !overwrite {
		for _, ext := range coverExts {
			if _, err := os.Stat(filepath.Join(b.cfg.CoversDir, trackID+ext)); err == nil {
				return
			}
		}
	} else {
		for _, ext := range coverExts {
			_ = os.Remove(filepath.Join(b.cfg.CoversDir, trackID+ext))
		}
	}
	_ = os.WriteFile(dest, data, 0o644)
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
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
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	_ = in.Close()
	_ = os.Remove(src)
	return nil
}

func formatBytes(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	kb := float64(n) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.1f KB", kb)
	}
	return fmt.Sprintf("%.1f MB", kb/1024)
}
