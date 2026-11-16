package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"razhintify/internal/domain"
)

// DriveFile represents basic file/folder metadata in Google Drive.
type DriveFile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	MimeType string   `json:"mimeType"`
	Parents  []string `json:"parents,omitempty"`
	Size     int64    `json:"size,string,omitempty"`
}

// DriveAPI abstracts Google Drive REST calls to allow HTTP and LocalFS implementations.
type DriveAPI interface {
	FindFile(ctx context.Context, name string, parentID string) (*DriveFile, error)
	CreateFolder(ctx context.Context, name string, parentID string) (*DriveFile, error)
	UploadFile(ctx context.Context, name string, parentID string, mimeType string, r io.Reader) (*DriveFile, error)
	UpdateFile(ctx context.Context, fileID string, mimeType string, r io.Reader) (*DriveFile, error)
	DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error)
	DeleteFile(ctx context.Context, fileID string) error
	ListFiles(ctx context.Context, query string) ([]DriveFile, error)
}

// HTTPDriveAPI implements DriveAPI against the Google Drive v3 REST API.
type HTTPDriveAPI struct {
	BaseURL       string
	UploadBaseURL string
	HTTPClient    *http.Client
	BearerToken   string
}

// NewHTTPDriveAPI creates a new HTTPDriveAPI.
func NewHTTPDriveAPI(httpClient *http.Client, bearerToken string, baseURL, uploadBaseURL string) *HTTPDriveAPI {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if baseURL == "" {
		baseURL = "https://www.googleapis.com/drive/v3"
	}
	if uploadBaseURL == "" {
		uploadBaseURL = "https://www.googleapis.com/upload/drive/v3"
	}
	return &HTTPDriveAPI{
		BaseURL:       strings.TrimRight(baseURL, "/"),
		UploadBaseURL: strings.TrimRight(uploadBaseURL, "/"),
		HTTPClient:    httpClient,
		BearerToken:   bearerToken,
	}
}

func (h *HTTPDriveAPI) setHeaders(req *http.Request) {
	if h.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+h.BearerToken)
	}
}

func (h *HTTPDriveAPI) ListFiles(ctx context.Context, query string) ([]DriveFile, error) {
	u, err := url.Parse(h.BaseURL + "/files")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("fields", "files(id, name, mimeType, parents, size)")
	q.Set("pageSize", "100")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	h.setHeaders(req)

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("drive list files failed (status %d): %s", resp.StatusCode, string(body))
	}

	var res struct {
		Files []DriveFile `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	return res.Files, nil
}

func (h *HTTPDriveAPI) FindFile(ctx context.Context, name string, parentID string) (*DriveFile, error) {
	var queryParts []string
	queryParts = append(queryParts, fmt.Sprintf("name = '%s'", strings.ReplaceAll(name, "'", "\\'")))
	queryParts = append(queryParts, "trashed = false")
	if parentID != "" {
		queryParts = append(queryParts, fmt.Sprintf("'%s' in parents", parentID))
	}
	q := strings.Join(queryParts, " and ")

	files, err := h.ListFiles(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, nil
	}
	return &files[0], nil
}

func (h *HTTPDriveAPI) CreateFolder(ctx context.Context, name string, parentID string) (*DriveFile, error) {
	meta := DriveFile{
		Name:     name,
		MimeType: "application/vnd.google-apps.folder",
	}
	if parentID != "" {
		meta.Parents = []string{parentID}
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}

	u := h.BaseURL + "/files?fields=id,name,mimeType,parents"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	h.setHeaders(req)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("drive create folder failed (status %d): %s", resp.StatusCode, string(respBody))
	}

	var created DriveFile
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return nil, err
	}
	return &created, nil
}

func (h *HTTPDriveAPI) UploadFile(ctx context.Context, name string, parentID string, mimeType string, r io.Reader) (*DriveFile, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	// Part 1: Metadata
	metaHeader := make(textproto.MIMEHeader)
	metaHeader.Set("Content-Type", "application/json; charset=UTF-8")
	metaPart, err := writer.CreatePart(metaHeader)
	if err != nil {
		return nil, err
	}

	meta := map[string]interface{}{
		"name": name,
	}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	if err := json.NewEncoder(metaPart).Encode(meta); err != nil {
		return nil, err
	}

	// Part 2: Media
	mediaHeader := make(textproto.MIMEHeader)
	mediaHeader.Set("Content-Type", mimeType)
	mediaPart, err := writer.CreatePart(mediaHeader)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(mediaPart, r); err != nil {
		return nil, err
	}

	if err := writer.Close(); err != nil {
		return nil, err
	}

	u := h.UploadBaseURL + "/files?uploadType=multipart&fields=id,name,mimeType,parents,size"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, &body)
	if err != nil {
		return nil, err
	}
	h.setHeaders(req)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("drive upload file failed (status %d): %s", resp.StatusCode, string(respBody))
	}

	var uploaded DriveFile
	if err := json.NewDecoder(resp.Body).Decode(&uploaded); err != nil {
		return nil, err
	}
	return &uploaded, nil
}

func (h *HTTPDriveAPI) UpdateFile(ctx context.Context, fileID string, mimeType string, r io.Reader) (*DriveFile, error) {
	u := fmt.Sprintf("%s/files/%s?uploadType=media&fields=id,name,mimeType,parents,size", h.UploadBaseURL, url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, r)
	if err != nil {
		return nil, err
	}
	h.setHeaders(req)
	req.Header.Set("Content-Type", mimeType)

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("drive update file failed (status %d): %s", resp.StatusCode, string(respBody))
	}

	var updated DriveFile
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		return nil, err
	}
	return &updated, nil
}

func (h *HTTPDriveAPI) DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error) {
	u := fmt.Sprintf("%s/files/%s?alt=media", h.BaseURL, url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	h.setHeaders(req)

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("drive download file failed (status %d): %s", resp.StatusCode, string(respBody))
	}

	return resp.Body, nil
}

func (h *HTTPDriveAPI) DeleteFile(ctx context.Context, fileID string) error {
	u := fmt.Sprintf("%s/files/%s", h.BaseURL, url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	h.setHeaders(req)

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("drive delete file failed (status %d): %s", resp.StatusCode, string(respBody))
	}
	return nil
}

// LocalFSDriveAPI implements DriveAPI backed by a local filesystem folder.
type LocalFSDriveAPI struct {
	mu      sync.RWMutex
	RootDir string
	files   map[string]localEntry // id -> entry
	nextID  int
}

type localEntry struct {
	ID       string
	Name     string
	ParentID string
	MimeType string
	RelPath  string
	Size     int64
}

// NewLocalFSDriveAPI creates a DriveAPI backed by local directory rootDir.
func NewLocalFSDriveAPI(rootDir string) (*LocalFSDriveAPI, error) {
	if err := os.MkdirAll(rootDir, 0755); err != nil {
		return nil, err
	}
	api := &LocalFSDriveAPI{
		RootDir: rootDir,
		files:   make(map[string]localEntry),
		nextID:  1,
	}
	// root folder entry
	api.files["root"] = localEntry{
		ID:       "root",
		Name:     "root",
		MimeType: "application/vnd.google-apps.folder",
		RelPath:  "",
	}
	return api, nil
}

func (l *LocalFSDriveAPI) FindFile(ctx context.Context, name string, parentID string) (*DriveFile, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	for _, e := range l.files {
		if (parentID == "" || e.ParentID == parentID) && e.Name == name {
			return &DriveFile{
				ID:       e.ID,
				Name:     e.Name,
				MimeType: e.MimeType,
				Parents:  []string{e.ParentID},
				Size:     e.Size,
			}, nil
		}
	}
	return nil, nil
}

func (l *LocalFSDriveAPI) CreateFolder(ctx context.Context, name string, parentID string) (*DriveFile, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	parentPath := ""
	if parentID != "" && parentID != "root" {
		p, ok := l.files[parentID]
		if !ok {
			return nil, fmt.Errorf("parent folder %s not found", parentID)
		}
		parentPath = p.RelPath
	}

	rel := filepath.Join(parentPath, name)
	abs := filepath.Join(l.RootDir, rel)
	if err := os.MkdirAll(abs, 0755); err != nil {
		return nil, err
	}

	id := fmt.Sprintf("folder_%d", l.nextID)
	l.nextID++

	entry := localEntry{
		ID:       id,
		Name:     name,
		ParentID: parentID,
		MimeType: "application/vnd.google-apps.folder",
		RelPath:  rel,
	}
	l.files[id] = entry

	return &DriveFile{
		ID:       id,
		Name:     name,
		MimeType: entry.MimeType,
		Parents:  []string{parentID},
	}, nil
}

func (l *LocalFSDriveAPI) UploadFile(ctx context.Context, name string, parentID string, mimeType string, r io.Reader) (*DriveFile, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	parentPath := ""
	if parentID != "" && parentID != "root" {
		p, ok := l.files[parentID]
		if !ok {
			return nil, fmt.Errorf("parent folder %s not found", parentID)
		}
		parentPath = p.RelPath
	}

	rel := filepath.Join(parentPath, name)
	abs := filepath.Join(l.RootDir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		return nil, err
	}

	f, err := os.Create(abs)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, r)
	_ = f.Close()
	if err != nil {
		return nil, err
	}

	id := fmt.Sprintf("file_%d", l.nextID)
	l.nextID++

	entry := localEntry{
		ID:       id,
		Name:     name,
		ParentID: parentID,
		MimeType: mimeType,
		RelPath:  rel,
		Size:     n,
	}
	l.files[id] = entry

	return &DriveFile{
		ID:       id,
		Name:     name,
		MimeType: mimeType,
		Parents:  []string{parentID},
		Size:     n,
	}, nil
}

func (l *LocalFSDriveAPI) UpdateFile(ctx context.Context, fileID string, mimeType string, r io.Reader) (*DriveFile, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.files[fileID]
	if !ok {
		return nil, fmt.Errorf("file %s not found", fileID)
	}

	abs := filepath.Join(l.RootDir, entry.RelPath)
	f, err := os.Create(abs)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, r)
	_ = f.Close()
	if err != nil {
		return nil, err
	}

	entry.Size = n
	if mimeType != "" {
		entry.MimeType = mimeType
	}
	l.files[fileID] = entry

	return &DriveFile{
		ID:       entry.ID,
		Name:     entry.Name,
		MimeType: entry.MimeType,
		Parents:  []string{entry.ParentID},
		Size:     entry.Size,
	}, nil
}

func (l *LocalFSDriveAPI) DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	entry, ok := l.files[fileID]
	if !ok {
		return nil, fmt.Errorf("file %s not found", fileID)
	}
	abs := filepath.Join(l.RootDir, entry.RelPath)
	return os.Open(abs)
}

func (l *LocalFSDriveAPI) DeleteFile(ctx context.Context, fileID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.files[fileID]
	if !ok {
		return fmt.Errorf("file %s not found", fileID)
	}
	abs := filepath.Join(l.RootDir, entry.RelPath)
	_ = os.Remove(abs)
	delete(l.files, fileID)
	return nil
}

func (l *LocalFSDriveAPI) ListFiles(ctx context.Context, query string) ([]DriveFile, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	// Parse simple query predicates: 'parentID' in parents, trashed = false, etc.
	var parentFilter string
	if idx := strings.Index(query, "' in parents"); idx != -1 {
		start := strings.LastIndex(query[:idx], "'")
		if start != -1 {
			parentFilter = query[start+1 : idx]
		}
	}

	var results []DriveFile
	for _, e := range l.files {
		if e.ID == "root" {
			continue
		}
		if parentFilter != "" && e.ParentID != parentFilter {
			continue
		}
		results = append(results, DriveFile{
			ID:       e.ID,
			Name:     e.Name,
			MimeType: e.MimeType,
			Parents:  []string{e.ParentID},
			Size:     e.Size,
		})
	}
	return results, nil
}

// Client implements domain.CloudSyncProvider.
type Client struct {
	api DriveAPI

	mu        sync.RWMutex
	rootID    string
	audioID   string
	coversID  string
	stateID   string
	queueID   string
	foldersOK bool
}

// Ensure Client implements domain.CloudSyncProvider at compile time.
var _ domain.CloudSyncProvider = (*Client)(nil)

// NewClient creates a new Client with a given DriveAPI.
func NewClient(api DriveAPI) *Client {
	return &Client{
		api: api,
	}
}

// EnsureFolderStructure verifies or creates /music_service and {audio, covers, state, queue} subfolders.
func (c *Client) EnsureFolderStructure(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.foldersOK {
		return nil
	}

	// 1. Root /music_service
	root, err := c.api.FindFile(ctx, "music_service", "")
	if err != nil {
		return fmt.Errorf("failed to check root folder: %w", err)
	}
	if root == nil {
		root, err = c.api.CreateFolder(ctx, "music_service", "")
		if err != nil {
			return fmt.Errorf("failed to create music_service folder: %w", err)
		}
	}
	c.rootID = root.ID

	// 2. Subfolders
	subfolders := []struct {
		name string
		id   *string
	}{
		{"audio", &c.audioID},
		{"covers", &c.coversID},
		{"state", &c.stateID},
		{"queue", &c.queueID},
	}

	for _, sf := range subfolders {
		f, err := c.api.FindFile(ctx, sf.name, c.rootID)
		if err != nil {
			return fmt.Errorf("failed to check folder %s: %w", sf.name, err)
		}
		if f == nil {
			f, err = c.api.CreateFolder(ctx, sf.name, c.rootID)
			if err != nil {
				return fmt.Errorf("failed to create folder %s: %w", sf.name, err)
			}
		}
		*sf.id = f.ID
	}

	c.foldersOK = true
	return nil
}

func (c *Client) getFolderID(ctx context.Context, folder string) (string, error) {
	if err := c.EnsureFolderStructure(ctx); err != nil {
		return "", err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()

	switch folder {
	case "audio":
		return c.audioID, nil
	case "covers":
		return c.coversID, nil
	case "state":
		return c.stateID, nil
	case "queue":
		return c.queueID, nil
	default:
		return "", fmt.Errorf("unknown folder: %s", folder)
	}
}

// UploadTrackAudio uploads a local .opus file to /music_service/audio/{track_id}.opus.
func (c *Client) UploadTrackAudio(ctx context.Context, trackID string, localOpusPath string) (string, int64, error) {
	folderID, err := c.getFolderID(ctx, "audio")
	if err != nil {
		return "", 0, err
	}

	f, err := os.Open(localOpusPath)
	if err != nil {
		return "", 0, fmt.Errorf("failed to open opus file: %w", err)
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	sizeBytes := stat.Size()

	fileName := trackID + ".opus"
	// Check if file already exists in audio folder
	existing, err := c.api.FindFile(ctx, fileName, folderID)
	if err != nil {
		return "", 0, err
	}

	var uploaded *DriveFile
	if existing != nil {
		uploaded, err = c.api.UpdateFile(ctx, existing.ID, "audio/ogg", f)
		if err != nil {
			return "", 0, fmt.Errorf("failed to update audio file: %w", err)
		}
	} else {
		uploaded, err = c.api.UploadFile(ctx, fileName, folderID, "audio/ogg", f)
		if err != nil {
			return "", 0, fmt.Errorf("failed to upload audio file: %w", err)
		}
	}

	if uploaded.Size > 0 {
		sizeBytes = uploaded.Size
	}
	return uploaded.ID, sizeBytes, nil
}

// UploadCoverImage uploads a cover image to /music_service/covers/{track_id}.jpg.
func (c *Client) UploadCoverImage(ctx context.Context, trackID string, imageReader io.Reader) (string, error) {
	folderID, err := c.getFolderID(ctx, "covers")
	if err != nil {
		return "", err
	}

	fileName := trackID + ".jpg"
	existing, err := c.api.FindFile(ctx, fileName, folderID)
	if err != nil {
		return "", err
	}

	var uploaded *DriveFile
	if existing != nil {
		uploaded, err = c.api.UpdateFile(ctx, existing.ID, "image/jpeg", imageReader)
		if err != nil {
			return "", fmt.Errorf("failed to update cover image: %w", err)
		}
	} else {
		uploaded, err = c.api.UploadFile(ctx, fileName, folderID, "image/jpeg", imageReader)
		if err != nil {
			return "", fmt.Errorf("failed to upload cover image: %w", err)
		}
	}

	return uploaded.ID, nil
}

// PublishCatalogManifest marshals CatalogManifest to indented JSON and publishes to /music_service/state/catalog_manifest.json.
func (c *Client) PublishCatalogManifest(ctx context.Context, manifest domain.CatalogManifest) error {
	folderID, err := c.getFolderID(ctx, "state")
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal catalog manifest: %w", err)
	}

	fileName := "catalog_manifest.json"
	existing, err := c.api.FindFile(ctx, fileName, folderID)
	if err != nil {
		return err
	}

	if existing != nil {
		_, err = c.api.UpdateFile(ctx, existing.ID, "application/json", bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("failed to update catalog manifest: %w", err)
		}
	} else {
		_, err = c.api.UploadFile(ctx, fileName, folderID, "application/json", bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("failed to upload catalog manifest: %w", err)
		}
	}

	return nil
}

// PublishDailyMix marshals DailyMix to indented JSON and publishes to /music_service/state/daily_mix.json.
func (c *Client) PublishDailyMix(ctx context.Context, mix domain.DailyMix) error {
	folderID, err := c.getFolderID(ctx, "state")
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(mix, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal daily mix: %w", err)
	}

	fileName := "daily_mix.json"
	existing, err := c.api.FindFile(ctx, fileName, folderID)
	if err != nil {
		return err
	}

	if existing != nil {
		_, err = c.api.UpdateFile(ctx, existing.ID, "application/json", bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("failed to update daily mix: %w", err)
		}
	} else {
		_, err = c.api.UploadFile(ctx, fileName, folderID, "application/json", bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("failed to upload daily mix: %w", err)
		}
	}

	return nil
}
