package gdrive

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

const (
	defaultBaseURL        = "https://www.googleapis.com"
	defaultRootFolderName = "razhintify"
	folderMimeType        = "application/vnd.google-apps.folder"
	manifestFileName      = "catalog_manifest.json"
)

// Option configures a Google Drive Client.
type Option func(*Client)

// WithBaseURL overrides the Google Drive API base URL (useful for httptest.Server).
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithRootFolderName overrides the top-level Drive folder name (default "razhintify").
func WithRootFolderName(name string) Option {
	return func(c *Client) {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			c.rootFolderName = trimmed
		}
	}
}

type folderIDs struct {
	root   string
	audio  string
	covers string
	state  string
	queue  string
}

// Client implements domain.CloudSyncProvider against the Google Drive v3 REST API.
type Client struct {
	httpClient     *http.Client
	baseURL        string
	rootFolderName string

	mu      sync.Mutex
	folders folderIDs
}

var _ domain.CloudSyncProvider = (*Client)(nil)

// NewClient constructs a Google Drive CloudSyncProvider client.
func NewClient(httpClient *http.Client, opts ...Option) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	c := &Client{
		httpClient:     httpClient,
		baseURL:        defaultBaseURL,
		rootFolderName: defaultRootFolderName,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

type driveFile struct {
	ID       string   `json:"id,omitempty"`
	Name     string   `json:"name,omitempty"`
	MimeType string   `json:"mimeType,omitempty"`
	Parents  []string `json:"parents,omitempty"`
}

type driveFileList struct {
	NextPageToken string      `json:"nextPageToken,omitempty"`
	Files         []driveFile `json:"files"`
}

// EnsureFolderStructure finds or creates the razhintify root folder and its
// audio, covers, state, and queue subfolders in Google Drive.
func (c *Client) EnsureFolderStructure(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.folders.root != "" &&
		c.folders.audio != "" &&
		c.folders.covers != "" &&
		c.folders.state != "" &&
		c.folders.queue != "" {
		return nil
	}

	if c.folders.root == "" {
		rootID, err := c.findOrCreateFolder(ctx, c.rootFolderName, "")
		if err != nil {
			return fmt.Errorf("gdrive: ensure root folder %q: %w", c.rootFolderName, err)
		}
		c.folders.root = rootID
	}

	subfolders := []struct {
		name string
		dst  *string
	}{
		{"audio", &c.folders.audio},
		{"covers", &c.folders.covers},
		{"state", &c.folders.state},
		{"queue", &c.folders.queue},
	}

	for _, sf := range subfolders {
		if *sf.dst != "" {
			continue
		}
		id, err := c.findOrCreateFolder(ctx, sf.name, c.folders.root)
		if err != nil {
			return fmt.Errorf("gdrive: ensure subfolder %q: %w", sf.name, err)
		}
		*sf.dst = id
	}

	return nil
}

// UploadTrackAudio uploads {trackID}.{ext} from localPath into the audio folder,
// updating any existing file with the same name.
func (c *Client) UploadTrackAudio(ctx context.Context, trackID string, localPath string, ext domain.FileExt) (string, int64, error) {
	if strings.TrimSpace(trackID) == "" {
		return "", 0, errors.New("gdrive: trackID cannot be empty")
	}
	if strings.TrimSpace(localPath) == "" {
		return "", 0, errors.New("gdrive: localPath cannot be empty")
	}

	normExt := domain.NormalizeExt(string(ext))
	if normExt == "" {
		normExt = domain.NormalizeExt(filepath.Ext(localPath))
	}
	if normExt == "" {
		return "", 0, fmt.Errorf("gdrive: cannot determine audio extension for %s", localPath)
	}

	f, err := os.Open(localPath)
	if err != nil {
		return "", 0, fmt.Errorf("gdrive: open audio file %s: %w", localPath, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("gdrive: stat audio file %s: %w", localPath, err)
	}
	if info.IsDir() {
		return "", 0, fmt.Errorf("gdrive: audio path %s is a directory", localPath)
	}
	sizeBytes := info.Size()

	if err := c.EnsureFolderStructure(ctx); err != nil {
		return "", 0, err
	}
	audioFolderID := c.getFolderIDs().audio

	fileName := fmt.Sprintf("%s.%s", trackID, normExt)
	fileID, err := c.upsertMultipartFile(ctx, audioFolderID, fileName, normExt.MimeType(), f)
	if err != nil {
		return "", 0, fmt.Errorf("gdrive: upload track audio %s: %w", fileName, err)
	}
	return fileID, sizeBytes, nil
}

// UploadCoverImage uploads {trackID}.jpg into the covers folder, updating any
// existing cover with the same name.
func (c *Client) UploadCoverImage(ctx context.Context, trackID string, r io.Reader) (string, error) {
	if strings.TrimSpace(trackID) == "" {
		return "", errors.New("gdrive: trackID cannot be empty")
	}
	if r == nil {
		return "", errors.New("gdrive: cover reader cannot be nil")
	}

	if err := c.EnsureFolderStructure(ctx); err != nil {
		return "", err
	}
	coversFolderID := c.getFolderIDs().covers

	fileName := fmt.Sprintf("%s.jpg", trackID)
	coverID, err := c.upsertMultipartFile(ctx, coversFolderID, fileName, "image/jpeg", r)
	if err != nil {
		return "", fmt.Errorf("gdrive: upload cover image %s: %w", fileName, err)
	}
	return coverID, nil
}

// DownloadFile downloads a file's raw contents from Google Drive by fileID.
func (c *Client) DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error) {
	if strings.TrimSpace(fileID) == "" {
		return nil, errors.New("gdrive: fileID cannot be empty")
	}

	endpoint := fmt.Sprintf("%s/drive/v3/files/%s?alt=media", c.baseURL, url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("gdrive: build download request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gdrive: download file %s: %w", fileID, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errMsg := readErrorBody(resp.Body)
		_ = resp.Body.Close()
		return nil, fmt.Errorf("gdrive: download file %s: status %d: %s", fileID, resp.StatusCode, errMsg)
	}
	return resp.Body, nil
}

// PublishCatalogManifest marshals manifest as JSON and upserts catalog_manifest.json
// inside the state folder.
func (c *Client) PublishCatalogManifest(ctx context.Context, manifest domain.CatalogManifest) error {
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("gdrive: marshal catalog manifest: %w", err)
	}

	if err := c.EnsureFolderStructure(ctx); err != nil {
		return err
	}
	stateFolderID := c.getFolderIDs().state

	if _, err := c.upsertMultipartFile(ctx, stateFolderID, manifestFileName, "application/json", bytes.NewReader(payload)); err != nil {
		return fmt.Errorf("gdrive: publish catalog manifest: %w", err)
	}
	return nil
}

// PullAndAckPlayEvents lists events_*.jsonl files in the queue folder, parses
// valid PlayEvent JSON lines (skipping malformed lines), and deletes processed files.
func (c *Client) PullAndAckPlayEvents(ctx context.Context) ([]domain.PlayEvent, error) {
	if err := c.EnsureFolderStructure(ctx); err != nil {
		return nil, err
	}
	queueFolderID := c.getFolderIDs().queue

	query := fmt.Sprintf("'%s' in parents and trashed = false", escapeDriveQuery(queueFolderID))
	files, err := c.listFiles(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("gdrive: list queue files: %w", err)
	}

	var events []domain.PlayEvent
	for _, f := range files {
		if !strings.HasPrefix(f.Name, "events_") || !strings.HasSuffix(f.Name, ".jsonl") {
			continue
		}

		fileEvents, err := c.readPlayEventsFile(ctx, f.ID)
		if err != nil {
			return nil, fmt.Errorf("gdrive: read queue file %s (%s): %w", f.Name, f.ID, err)
		}
		events = append(events, fileEvents...)

		if err := c.deleteFile(ctx, f.ID); err != nil {
			return nil, fmt.Errorf("gdrive: ack queue file %s (%s): %w", f.Name, f.ID, err)
		}
	}

	return events, nil
}

func (c *Client) getFolderIDs() folderIDs {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.folders
}

func (c *Client) findOrCreateFolder(ctx context.Context, name, parentID string) (string, error) {
	var query string
	if parentID == "" {
		query = fmt.Sprintf(
			"name = '%s' and mimeType = '%s' and 'root' in parents and trashed = false",
			escapeDriveQuery(name), folderMimeType,
		)
	} else {
		query = fmt.Sprintf(
			"name = '%s' and mimeType = '%s' and '%s' in parents and trashed = false",
			escapeDriveQuery(name), folderMimeType, escapeDriveQuery(parentID),
		)
	}

	files, err := c.listFiles(ctx, query)
	if err != nil {
		return "", err
	}
	if len(files) > 0 && files[0].ID != "" {
		return files[0].ID, nil
	}

	meta := driveFile{
		Name:     name,
		MimeType: folderMimeType,
	}
	if parentID != "" {
		meta.Parents = []string{parentID}
	}

	body, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}

	endpoint := c.baseURL + "/drive/v3/files?fields=id,name"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("create folder status %d: %s", resp.StatusCode, readErrorBody(resp.Body))
	}

	var created driveFile
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return "", fmt.Errorf("decode created folder: %w", err)
	}
	if created.ID == "" {
		return "", errors.New("created folder response missing id")
	}
	return created.ID, nil
}

func (c *Client) findFileInFolder(ctx context.Context, parentID, fileName string) (string, error) {
	query := fmt.Sprintf(
		"name = '%s' and '%s' in parents and trashed = false",
		escapeDriveQuery(fileName), escapeDriveQuery(parentID),
	)
	files, err := c.listFiles(ctx, query)
	if err != nil {
		return "", err
	}
	if len(files) > 0 {
		return files[0].ID, nil
	}
	return "", nil
}

func (c *Client) listFiles(ctx context.Context, query string) ([]driveFile, error) {
	var all []driveFile
	pageToken := ""

	for {
		params := url.Values{}
		params.Set("q", query)
		params.Set("fields", "nextPageToken,files(id,name,mimeType)")
		params.Set("spaces", "drive")
		params.Set("pageSize", "100")
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}

		endpoint := fmt.Sprintf("%s/drive/v3/files?%s", c.baseURL, params.Encode())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			errMsg := readErrorBody(resp.Body)
			_ = resp.Body.Close()
			return nil, fmt.Errorf("list files status %d: %s", resp.StatusCode, errMsg)
		}

		var page driveFileList
		err = json.NewDecoder(resp.Body).Decode(&page)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("decode file list: %w", err)
		}

		all = append(all, page.Files...)
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}

	return all, nil
}

func (c *Client) upsertMultipartFile(ctx context.Context, parentID, fileName, mimeType string, r io.Reader) (string, error) {
	existingID, err := c.findFileInFolder(ctx, parentID, fileName)
	if err != nil {
		return "", fmt.Errorf("lookup existing file: %w", err)
	}

	meta := driveFile{
		Name:     fileName,
		MimeType: mimeType,
	}
	method := http.MethodPost
	endpoint := fmt.Sprintf("%s/upload/drive/v3/files?uploadType=multipart&fields=id,name", c.baseURL)
	if existingID != "" {
		method = http.MethodPatch
		endpoint = fmt.Sprintf("%s/upload/drive/v3/files/%s?uploadType=multipart&fields=id,name", c.baseURL, url.PathEscape(existingID))
	} else {
		meta.Parents = []string{parentID}
	}

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := "multipart/related; boundary=" + mw.Boundary()

	errCh := make(chan error, 1)
	go func() {
		var writeErr error
		defer func() {
			if closeErr := mw.Close(); closeErr != nil && writeErr == nil {
				writeErr = closeErr
			}
			if writeErr != nil {
				_ = pw.CloseWithError(writeErr)
			} else {
				_ = pw.Close()
			}
			errCh <- writeErr
		}()

		metaHeader := make(textproto.MIMEHeader)
		metaHeader.Set("Content-Type", "application/json; charset=UTF-8")
		metaPart, err := mw.CreatePart(metaHeader)
		if err != nil {
			writeErr = err
			return
		}
		if err := json.NewEncoder(metaPart).Encode(meta); err != nil {
			writeErr = err
			return
		}

		dataHeader := make(textproto.MIMEHeader)
		dataHeader.Set("Content-Type", mimeType)
		dataPart, err := mw.CreatePart(dataHeader)
		if err != nil {
			writeErr = err
			return
		}
		if _, err := io.Copy(dataPart, r); err != nil {
			writeErr = err
			return
		}
	}()

	req, err := http.NewRequestWithContext(ctx, method, endpoint, pr)
	if err != nil {
		_ = pr.Close()
		<-errCh
		return "", err
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		_ = pr.Close()
		<-errCh
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if writeErr := <-errCh; writeErr != nil {
		return "", fmt.Errorf("stream multipart body: %w", writeErr)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("upload status %d: %s", resp.StatusCode, readErrorBody(resp.Body))
	}

	var uploaded driveFile
	if err := json.NewDecoder(resp.Body).Decode(&uploaded); err != nil {
		return "", fmt.Errorf("decode upload response: %w", err)
	}
	if uploaded.ID == "" {
		return "", errors.New("upload response missing file id")
	}
	return uploaded.ID, nil
}

func (c *Client) readPlayEventsFile(ctx context.Context, fileID string) ([]domain.PlayEvent, error) {
	rc, err := c.DownloadFile(ctx, fileID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var events []domain.PlayEvent
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev domain.PlayEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func (c *Client) deleteFile(ctx context.Context, fileID string) error {
	endpoint := fmt.Sprintf("%s/drive/v3/files/%s", c.baseURL, url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("delete file status %d: %s", resp.StatusCode, readErrorBody(resp.Body))
	}
	return nil
}

func escapeDriveQuery(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `'`, `\'`)
	return v
}

func readErrorBody(r io.Reader) string {
	b, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
