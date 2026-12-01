package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"razhintify/internal/domain"
)

func TestLoadOAuthConfig_InstalledAndWeb(t *testing.T) {
	dir := t.TempDir()

	installedPath := filepath.Join(dir, "installed.json")
	installedJSON := `{
		"installed": {
			"client_id": "inst-client-id",
			"client_secret": "inst-secret",
			"auth_uri": "https://accounts.google.com/o/oauth2/auth",
			"token_uri": "https://oauth2.googleapis.com/token",
			"redirect_uris": ["http://localhost"]
		}
	}`
	if err := os.WriteFile(installedPath, []byte(installedJSON), 0o600); err != nil {
		t.Fatalf("write installed.json: %v", err)
	}

	cfg, err := LoadOAuthConfig(installedPath)
	if err != nil {
		t.Fatalf("LoadOAuthConfig(installed) error = %v", err)
	}
	if cfg.ClientID != "inst-client-id" || cfg.ClientSecret != "inst-secret" {
		t.Fatalf("unexpected client credentials: %+v", cfg)
	}
	if cfg.RedirectURL != "http://localhost" {
		t.Fatalf("unexpected RedirectURL: %q", cfg.RedirectURL)
	}
	if len(cfg.Scopes) != 1 || cfg.Scopes[0] != DriveFileScope {
		t.Fatalf("unexpected Scopes: %v", cfg.Scopes)
	}

	webPath := filepath.Join(dir, "web.json")
	webJSON := `{
		"web": {
			"client_id": "web-client-id",
			"client_secret": "web-secret",
			"redirect_uris": ["http://127.0.0.1:8085/callback"]
		}
	}`
	if err := os.WriteFile(webPath, []byte(webJSON), 0o600); err != nil {
		t.Fatalf("write web.json: %v", err)
	}

	webCfg, err := LoadOAuthConfig(webPath)
	if err != nil {
		t.Fatalf("LoadOAuthConfig(web) error = %v", err)
	}
	if webCfg.ClientID != "web-client-id" || webCfg.ClientSecret != "web-secret" {
		t.Fatalf("unexpected web client credentials: %+v", webCfg)
	}
	if webCfg.RedirectURL != "http://127.0.0.1:8085/callback" {
		t.Fatalf("unexpected web RedirectURL: %q", webCfg.RedirectURL)
	}
	if webCfg.Endpoint.TokenURL == "" || webCfg.Endpoint.AuthURL == "" {
		t.Fatalf("expected default Google endpoints, got %+v", webCfg.Endpoint)
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"other": {}}`), 0o600); err != nil {
		t.Fatalf("write bad.json: %v", err)
	}
	if _, err := LoadOAuthConfig(badPath); err == nil {
		t.Fatal("expected error for missing installed/web section")
	}
}

func TestSaveAndLoadTokenFile(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "nested", "gdrive_token.json")

	expiry := time.Now().Add(time.Hour).UTC().Round(time.Second)
	want := &oauth2.Token{
		AccessToken:  "access-123",
		TokenType:    "Bearer",
		RefreshToken: "refresh-456",
		Expiry:       expiry,
	}

	if err := SaveTokenFile(tokenPath, want); err != nil {
		t.Fatalf("SaveTokenFile error = %v", err)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(tokenPath)
		if err != nil {
			t.Fatalf("stat token file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected 0600 permissions, got %o", perm)
		}
	}

	got, err := LoadTokenFile(tokenPath)
	if err != nil {
		t.Fatalf("LoadTokenFile error = %v", err)
	}
	if got.AccessToken != want.AccessToken || got.RefreshToken != want.RefreshToken || got.TokenType != want.TokenType {
		t.Fatalf("loaded token mismatch: got %+v, want %+v", got, want)
	}
	if !got.Expiry.Equal(want.Expiry) {
		t.Fatalf("loaded expiry = %v, want %v", got.Expiry, want.Expiry)
	}
}

func TestNewAutoSavingTokenSource_PersistsRefresh(t *testing.T) {
	var refreshCalls atomic.Int32
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.FormValue("grant_type") != "refresh_token" {
			http.Error(w, "unexpected grant_type", http.StatusBadRequest)
			return
		}
		refreshCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "refreshed-access-token",
			"refresh_token": "rotated-refresh-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer tokenSrv.Close()

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token.json")

	initial := &oauth2.Token{
		AccessToken:  "expired-access",
		RefreshToken: "initial-refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(-10 * time.Minute),
	}
	if err := SaveTokenFile(tokenPath, initial); err != nil {
		t.Fatalf("SaveTokenFile error = %v", err)
	}

	cfg := &oauth2.Config{
		ClientID:     "cid",
		ClientSecret: "csecret",
		Endpoint: oauth2.Endpoint{
			TokenURL: tokenSrv.URL,
		},
	}

	ts := NewAutoSavingTokenSource(cfg, tokenPath, initial)
	tok, err := ts.Token()
	if err != nil {
		t.Fatalf("ts.Token() error = %v", err)
	}
	if tok.AccessToken != "refreshed-access-token" || tok.RefreshToken != "rotated-refresh-token" {
		t.Fatalf("unexpected refreshed token: %+v", tok)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", refreshCalls.Load())
	}

	persisted, err := LoadTokenFile(tokenPath)
	if err != nil {
		t.Fatalf("LoadTokenFile after refresh error = %v", err)
	}
	if persisted.AccessToken != "refreshed-access-token" || persisted.RefreshToken != "rotated-refresh-token" {
		t.Fatalf("persisted token not updated: %+v", persisted)
	}

	// Second call should reuse valid token without extra refresh.
	tok2, err := ts.Token()
	if err != nil {
		t.Fatalf("second ts.Token() error = %v", err)
	}
	if tok2.AccessToken != "refreshed-access-token" || refreshCalls.Load() != 1 {
		t.Fatalf("expected cached token on second call, calls=%d", refreshCalls.Load())
	}
}

func TestRunInteractiveAuth_And_NewHTTPClientFromFiles(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.FormValue("code") != "auth-code-xyz" {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "interactive-access",
			"refresh_token": "interactive-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer tokenSrv.Close()

	dir := t.TempDir()
	credsPath := filepath.Join(dir, "credentials.json")
	tokenPath := filepath.Join(dir, "token.json")

	credsJSON := fmt.Sprintf(`{
		"installed": {
			"client_id": "test-cid",
			"client_secret": "test-secret",
			"auth_uri": "https://example.invalid/auth",
			"token_uri": %q,
			"redirect_uris": ["http://127.0.0.1"]
		}
	}`, tokenSrv.URL)
	if err := os.WriteFile(credsPath, []byte(credsJSON), 0o600); err != nil {
		t.Fatalf("write credentials.json: %v", err)
	}

	cfg, err := LoadOAuthConfig(credsPath)
	if err != nil {
		t.Fatalf("LoadOAuthConfig error = %v", err)
	}

	// Capture stdout to read the printed authorization URL (including bound port and state).
	origStdout := os.Stdout
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = wPipe
	defer func() { os.Stdout = origStdout }()

	type authResult struct {
		tok *oauth2.Token
		err error
	}
	resCh := make(chan authResult, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		tok, authErr := RunInteractiveAuth(ctx, cfg, tokenPath)
		resCh <- authResult{tok: tok, err: authErr}
	}()

	var outBuf bytes.Buffer
	lineBuf := make([]byte, 4096)
	deadline := time.Now().Add(3 * time.Second)
	var authURL string
	for time.Now().Before(deadline) {
		n, readErr := rPipe.Read(lineBuf)
		if n > 0 {
			outBuf.Write(lineBuf[:n])
			if idx := strings.Index(outBuf.String(), "https://"); idx >= 0 {
				rest := outBuf.String()[idx:]
				if nl := strings.IndexAny(rest, "\r\n"); nl >= 0 {
					authURL = strings.TrimSpace(rest[:nl])
					break
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	_ = wPipe.Close()
	os.Stdout = origStdout

	if authURL == "" {
		t.Fatalf("did not capture auth URL from stdout; captured=%q", outBuf.String())
	}

	parsedAuthURL, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse authURL: %v", err)
	}
	redirectURI := parsedAuthURL.Query().Get("redirect_uri")
	state := parsedAuthURL.Query().Get("state")
	if redirectURI == "" || state == "" {
		t.Fatalf("missing redirect_uri or state in authURL: %s", authURL)
	}
	if cfg.RedirectURL != redirectURI {
		t.Fatalf("expected cfg.RedirectURL to be updated to %q, got %q", redirectURI, cfg.RedirectURL)
	}

	cbURL := fmt.Sprintf("%s?code=auth-code-xyz&state=%s", redirectURI, url.QueryEscape(state))
	cbResp, err := http.Get(cbURL)
	if err != nil {
		t.Fatalf("GET callback %s: %v", cbURL, err)
	}
	_ = cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d, want 200", cbResp.StatusCode)
	}

	res := <-resCh
	if res.err != nil {
		t.Fatalf("RunInteractiveAuth error = %v", res.err)
	}
	if res.tok.AccessToken != "interactive-access" {
		t.Fatalf("unexpected token: %+v", res.tok)
	}

	// Verify NewHTTPClientFromFiles uses the saved token on outgoing requests.
	var seenAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer apiSrv.Close()

	httpCli, err := NewHTTPClientFromFiles(context.Background(), credsPath, tokenPath)
	if err != nil {
		t.Fatalf("NewHTTPClientFromFiles error = %v", err)
	}
	apiResp, err := httpCli.Get(apiSrv.URL)
	if err != nil {
		t.Fatalf("httpCli.Get error = %v", err)
	}
	_ = apiResp.Body.Close()
	if seenAuth != "Bearer interactive-access" {
		t.Fatalf("Authorization header = %q, want %q", seenAuth, "Bearer interactive-access")
	}
}

// mockDriveItem models a file or folder stored in the httptest Drive v3 server.
type mockDriveItem struct {
	ID       string
	Name     string
	MimeType string
	Parents  []string
	Trashed  bool
	Data     []byte
}

type mockDriveServer struct {
	srv *httptest.Server

	mu         sync.Mutex
	nextID     int
	items      map[string]*mockDriveItem
	listCalls  int
	postCalls  int
	patchCalls int
}

func newMockDriveServer(t *testing.T) *mockDriveServer {
	t.Helper()
	m := &mockDriveServer{
		items: make(map[string]*mockDriveItem),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockDriveServer) addItem(name, mimeType string, parents []string, data []byte) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	id := fmt.Sprintf("id-%d", m.nextID)
	m.items[id] = &mockDriveItem{
		ID:       id,
		Name:     name,
		MimeType: mimeType,
		Parents:  append([]string(nil), parents...),
		Data:     append([]byte(nil), data...),
	}
	return id
}

func (m *mockDriveServer) countByParentAndName(parentID, name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, it := range m.items {
		if it.Trashed || it.Name != name {
			continue
		}
		for _, p := range it.Parents {
			if p == parentID {
				count++
			}
		}
	}
	return count
}

func (m *mockDriveServer) getItem(id string) (*mockDriveItem, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok || it.Trashed {
		return nil, false
	}
	cp := *it
	cp.Data = append([]byte(nil), it.Data...)
	return &cp, true
}

var (
	reQueryName     = regexp.MustCompile(`name\s*=\s*'([^']*)'`)
	reQueryMimeType = regexp.MustCompile(`mimeType\s*=\s*'([^']*)'`)
	reQueryParent   = regexp.MustCompile(`'([^']*)'\s+in\s+parents`)
)

func (m *mockDriveServer) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files":
		m.handleList(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/drive/v3/files":
		m.handleCreateMetadata(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/upload/drive/v3/files":
		m.handleUploadCreate(w, r)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files/"):
		id := strings.TrimPrefix(r.URL.Path, "/upload/drive/v3/files/")
		m.handleUploadPatch(w, r, id)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/drive/v3/files/"):
		id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
		m.handleDownload(w, r, id)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/drive/v3/files/"):
		id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
		m.handleDelete(w, r, id)
	default:
		http.Error(w, fmt.Sprintf("unexpected route %s %s", r.Method, r.URL.Path), http.StatusNotFound)
	}
}

func (m *mockDriveServer) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")

	var wantName, wantMime, wantParent string
	if match := reQueryName.FindStringSubmatch(q); len(match) == 2 {
		wantName = match[1]
	}
	if match := reQueryMimeType.FindStringSubmatch(q); len(match) == 2 {
		wantMime = match[1]
	}
	if match := reQueryParent.FindStringSubmatch(q); len(match) == 2 {
		wantParent = match[1]
	}

	m.mu.Lock()
	m.listCalls++
	var matched []driveFile
	for _, it := range m.items {
		if it.Trashed {
			continue
		}
		if wantName != "" && it.Name != wantName {
			continue
		}
		if wantMime != "" && it.MimeType != wantMime {
			continue
		}
		if wantParent != "" {
			hasParent := false
			for _, p := range it.Parents {
				if p == wantParent {
					hasParent = true
					break
				}
			}
			if !hasParent {
				continue
			}
		}
		matched = append(matched, driveFile{
			ID:       it.ID,
			Name:     it.Name,
			MimeType: it.MimeType,
		})
	}
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(driveFileList{Files: matched})
}

func (m *mockDriveServer) handleCreateMetadata(w http.ResponseWriter, r *http.Request) {
	var req driveFile
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	parents := req.Parents
	if len(parents) == 0 {
		parents = []string{"root"}
	}
	id := m.addItem(req.Name, req.MimeType, parents, nil)

	m.mu.Lock()
	m.postCalls++
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(driveFile{ID: id, Name: req.Name, MimeType: req.MimeType})
}

func parseMultipartRelated(r *http.Request) (driveFile, string, []byte, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return driveFile{}, "", nil, err
	}
	if mediaType != "multipart/related" {
		return driveFile{}, "", nil, fmt.Errorf("expected multipart/related, got %q", mediaType)
	}
	mr := multipart.NewReader(r.Body, params["boundary"])

	part1, err := mr.NextPart()
	if err != nil {
		return driveFile{}, "", nil, fmt.Errorf("read metadata part: %w", err)
	}
	var meta driveFile
	if err := json.NewDecoder(part1).Decode(&meta); err != nil {
		return driveFile{}, "", nil, fmt.Errorf("decode metadata part: %w", err)
	}
	_ = part1.Close()

	part2, err := mr.NextPart()
	if err != nil {
		return driveFile{}, "", nil, fmt.Errorf("read media part: %w", err)
	}
	data, err := io.ReadAll(part2)
	partMime := part2.Header.Get("Content-Type")
	_ = part2.Close()
	if err != nil {
		return driveFile{}, "", nil, fmt.Errorf("read media bytes: %w", err)
	}
	return meta, partMime, data, nil
}

func (m *mockDriveServer) handleUploadCreate(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("uploadType") != "multipart" {
		http.Error(w, "missing uploadType=multipart", http.StatusBadRequest)
		return
	}
	meta, partMime, data, err := parseMultipartRelated(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	mimeType := meta.MimeType
	if mimeType == "" {
		mimeType = partMime
	}
	id := m.addItem(meta.Name, mimeType, meta.Parents, data)

	m.mu.Lock()
	m.postCalls++
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(driveFile{ID: id, Name: meta.Name, MimeType: mimeType})
}

func (m *mockDriveServer) handleUploadPatch(w http.ResponseWriter, r *http.Request, id string) {
	if r.URL.Query().Get("uploadType") != "multipart" {
		http.Error(w, "missing uploadType=multipart", http.StatusBadRequest)
		return
	}
	meta, partMime, data, err := parseMultipartRelated(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(meta.Parents) > 0 {
		http.Error(w, "parents must not be set on PATCH", http.StatusBadRequest)
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok || it.Trashed {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	if meta.Name != "" {
		it.Name = meta.Name
	}
	if meta.MimeType != "" {
		it.MimeType = meta.MimeType
	} else if partMime != "" {
		it.MimeType = partMime
	}
	it.Data = data
	m.patchCalls++

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(driveFile{ID: it.ID, Name: it.Name, MimeType: it.MimeType})
}

func (m *mockDriveServer) handleDownload(w http.ResponseWriter, r *http.Request, id string) {
	if r.URL.Query().Get("alt") != "media" {
		http.Error(w, "expected alt=media", http.StatusBadRequest)
		return
	}
	it, ok := m.getItem(id)
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", it.MimeType)
	_, _ = w.Write(it.Data)
}

func (m *mockDriveServer) handleDelete(w http.ResponseWriter, _ *http.Request, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[id]; !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	delete(m.items, id)
	w.WriteHeader(http.StatusNoContent)
}

func TestClient_EnsureFolderStructure(t *testing.T) {
	mock := newMockDriveServer(t)
	ctx := context.Background()

	c1 := NewClient(mock.srv.Client(), WithBaseURL(mock.srv.URL))
	if err := c1.EnsureFolderStructure(ctx); err != nil {
		t.Fatalf("c1.EnsureFolderStructure error = %v", err)
	}

	ids := c1.getFolderIDs()
	if ids.root == "" || ids.audio == "" || ids.covers == "" || ids.state == "" || ids.queue == "" {
		t.Fatalf("expected all folder IDs populated, got %+v", ids)
	}

	mock.mu.Lock()
	callsAfterFirst := mock.listCalls + mock.postCalls
	mock.mu.Unlock()

	// Second call on same client must be a no-op (cached under mutex).
	if err := c1.EnsureFolderStructure(ctx); err != nil {
		t.Fatalf("second c1.EnsureFolderStructure error = %v", err)
	}
	mock.mu.Lock()
	callsAfterSecond := mock.listCalls + mock.postCalls
	mock.mu.Unlock()
	if callsAfterSecond != callsAfterFirst {
		t.Fatalf("expected cached folder IDs on second call, extra calls = %d", callsAfterSecond-callsAfterFirst)
	}

	// Fresh client should discover existing folders without creating duplicates.
	c2 := NewClient(mock.srv.Client(), WithBaseURL(mock.srv.URL))
	if err := c2.EnsureFolderStructure(ctx); err != nil {
		t.Fatalf("c2.EnsureFolderStructure error = %v", err)
	}
	if c2.getFolderIDs() != ids {
		t.Fatalf("c2 folder IDs = %+v, want %+v", c2.getFolderIDs(), ids)
	}
}

func TestClient_UploadTrackAudio_FormatsAndUpsert(t *testing.T) {
	mock := newMockDriveServer(t)
	ctx := context.Background()
	cli := NewClient(mock.srv.Client(), WithBaseURL(mock.srv.URL), WithRootFolderName("razhintify-test"))

	dir := t.TempDir()
	flacPath := filepath.Join(dir, "song.flac")
	flacPayload := []byte("fLaC-original-lossless-bytes-v1")
	if err := os.WriteFile(flacPath, flacPayload, 0o600); err != nil {
		t.Fatalf("write flac: %v", err)
	}

	fileID, sizeBytes, err := cli.UploadTrackAudio(ctx, "track001", flacPath, domain.ExtFLAC)
	if err != nil {
		t.Fatalf("UploadTrackAudio(flac) error = %v", err)
	}
	if sizeBytes != int64(len(flacPayload)) {
		t.Fatalf("sizeBytes = %d, want %d", sizeBytes, len(flacPayload))
	}
	stored, ok := mock.getItem(fileID)
	if !ok {
		t.Fatalf("uploaded flac %s not found in mock Drive", fileID)
	}
	if stored.Name != "track001.flac" || stored.MimeType != "audio/flac" {
		t.Fatalf("unexpected stored metadata: name=%q mime=%q", stored.Name, stored.MimeType)
	}
	if !bytes.Equal(stored.Data, flacPayload) {
		t.Fatalf("stored flac data mismatch")
	}

	// Upsert same track with new FLAC bytes -> must PATCH existing fileID.
	flacV2 := []byte("fLaC-replaced-studio-master-v2")
	if err := os.WriteFile(flacPath, flacV2, 0o600); err != nil {
		t.Fatalf("rewrite flac: %v", err)
	}
	fileID2, sizeBytes2, err := cli.UploadTrackAudio(ctx, "track001", flacPath, domain.ExtFLAC)
	if err != nil {
		t.Fatalf("UploadTrackAudio(flac upsert) error = %v", err)
	}
	if fileID2 != fileID {
		t.Fatalf("expected upsert to reuse fileID %q, got %q", fileID, fileID2)
	}
	if sizeBytes2 != int64(len(flacV2)) {
		t.Fatalf("sizeBytes2 = %d, want %d", sizeBytes2, len(flacV2))
	}
	stored2, _ := mock.getItem(fileID2)
	if !bytes.Equal(stored2.Data, flacV2) {
		t.Fatalf("upserted flac bytes mismatch")
	}
	if cnt := mock.countByParentAndName(cli.getFolderIDs().audio, "track001.flac"); cnt != 1 {
		t.Fatalf("expected 1 file named track001.flac, got %d", cnt)
	}

	// Upload MP3 track without re-encoding.
	mp3Path := filepath.Join(dir, "song.mp3")
	mp3Payload := []byte("ID3-mp3-frame-bytes")
	if err := os.WriteFile(mp3Path, mp3Payload, 0o600); err != nil {
		t.Fatalf("write mp3: %v", err)
	}
	mp3ID, mp3Size, err := cli.UploadTrackAudio(ctx, "track002", mp3Path, domain.ExtMP3)
	if err != nil {
		t.Fatalf("UploadTrackAudio(mp3) error = %v", err)
	}
	if mp3Size != int64(len(mp3Payload)) {
		t.Fatalf("mp3Size = %d, want %d", mp3Size, len(mp3Payload))
	}
	storedMP3, _ := mock.getItem(mp3ID)
	if storedMP3.Name != "track002.mp3" || storedMP3.MimeType != "audio/mpeg" {
		t.Fatalf("unexpected mp3 metadata: name=%q mime=%q", storedMP3.Name, storedMP3.MimeType)
	}
}

func TestClient_UploadCoverImage_And_DownloadFile(t *testing.T) {
	mock := newMockDriveServer(t)
	ctx := context.Background()
	cli := NewClient(mock.srv.Client(), WithBaseURL(mock.srv.URL))

	coverV1 := []byte("\xff\xd8\xff\xe0cover-v1")
	coverID, err := cli.UploadCoverImage(ctx, "track001", bytes.NewReader(coverV1))
	if err != nil {
		t.Fatalf("UploadCoverImage v1 error = %v", err)
	}

	coverV2 := []byte("\xff\xd8\xff\xe0cover-v2-updated")
	coverID2, err := cli.UploadCoverImage(ctx, "track001", bytes.NewReader(coverV2))
	if err != nil {
		t.Fatalf("UploadCoverImage v2 error = %v", err)
	}
	if coverID2 != coverID {
		t.Fatalf("expected cover upsert to keep id %q, got %q", coverID, coverID2)
	}

	rc, err := cli.DownloadFile(ctx, coverID2)
	if err != nil {
		t.Fatalf("DownloadFile error = %v", err)
	}
	downloaded, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read DownloadFile body: %v", err)
	}
	if !bytes.Equal(downloaded, coverV2) {
		t.Fatalf("downloaded cover = %q, want %q", downloaded, coverV2)
	}

	if _, err := cli.DownloadFile(ctx, "non-existent-id"); err == nil {
		t.Fatal("expected error downloading non-existent file")
	}
}

func TestClient_PublishCatalogManifest(t *testing.T) {
	mock := newMockDriveServer(t)
	ctx := context.Background()
	cli := NewClient(mock.srv.Client(), WithBaseURL(mock.srv.URL))

	now := time.Now().UTC().Round(time.Second)
	manifest1 := domain.CatalogManifest{
		SchemaVersion: domain.SchemaVersion,
		GeneratedAt:   now,
		TotalTracks:   1,
		Tracks: []domain.Track{
			{
				ID:         "track001",
				Title:      "Echoes",
				Artist:     "Artist",
				FileExt:    domain.ExtFLAC,
				MimeType:   domain.ExtFLAC.MimeType(),
				SourceType: domain.SourceManual,
				AddedAt:    now,
				UpdatedAt:  now,
			},
		},
		Playlists: []domain.Playlist{
			{
				ID:        "pl-1",
				Name:      "Favorites",
				TrackIDs:  []string{"track001"},
				UpdatedAt: now,
			},
		},
	}

	if err := cli.PublishCatalogManifest(ctx, manifest1); err != nil {
		t.Fatalf("PublishCatalogManifest(1) error = %v", err)
	}

	manifest2 := manifest1
	manifest2.TotalTracks = 2
	manifest2.Tracks = append(manifest2.Tracks, domain.Track{
		ID:         "track002",
		Title:      "Horizon",
		Artist:     "Artist",
		FileExt:    domain.ExtMP3,
		MimeType:   domain.ExtMP3.MimeType(),
		SourceType: domain.SourceYouTube,
		AddedAt:    now,
		UpdatedAt:  now,
	})

	if err := cli.PublishCatalogManifest(ctx, manifest2); err != nil {
		t.Fatalf("PublishCatalogManifest(2) error = %v", err)
	}

	stateFolderID := cli.getFolderIDs().state
	if cnt := mock.countByParentAndName(stateFolderID, manifestFileName); cnt != 1 {
		t.Fatalf("expected 1 manifest file in state folder, got %d", cnt)
	}

	var manifestID string
	mock.mu.Lock()
	for _, it := range mock.items {
		if it.Name == manifestFileName {
			manifestID = it.ID
			break
		}
	}
	mock.mu.Unlock()

	rc, err := cli.DownloadFile(ctx, manifestID)
	if err != nil {
		t.Fatalf("DownloadFile(manifest) error = %v", err)
	}
	defer func() { _ = rc.Close() }()

	var decoded domain.CatalogManifest
	if err := json.NewDecoder(rc).Decode(&decoded); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if decoded.TotalTracks != 2 || len(decoded.Tracks) != 2 || len(decoded.Playlists) != 1 {
		t.Fatalf("unexpected decoded manifest: %+v", decoded)
	}
}

func TestClient_PullAndAckPlayEvents(t *testing.T) {
	mock := newMockDriveServer(t)
	ctx := context.Background()
	cli := NewClient(mock.srv.Client(), WithBaseURL(mock.srv.URL))

	if err := cli.EnsureFolderStructure(ctx); err != nil {
		t.Fatalf("EnsureFolderStructure error = %v", err)
	}
	queueFolderID := cli.getFolderIDs().queue

	t1 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ev1 := domain.PlayEvent{
		EventID:     "ev-1",
		DeviceID:    "phone-a",
		TrackID:     "track001",
		EventType:   domain.EventFullListen,
		Weight:      domain.EventFullListen.DefaultWeight(),
		ListenedSec: 210,
		OccurredAt:  t1,
	}
	ev2 := domain.PlayEvent{
		EventID:     "ev-2",
		DeviceID:    "phone-a",
		TrackID:     "track002",
		EventType:   domain.EventLike,
		Weight:      domain.EventLike.DefaultWeight(),
		ListenedSec: 45,
		OccurredAt:  t1.Add(time.Minute),
	}
	ev3 := domain.PlayEvent{
		EventID:     "ev-3",
		DeviceID:    "phone-b",
		TrackID:     "track003",
		EventType:   domain.EventEarlySkip,
		Weight:      domain.EventEarlySkip.DefaultWeight(),
		ListenedSec: 8,
		OccurredAt:  t1.Add(2 * time.Minute),
	}

	b1, _ := json.Marshal(ev1)
	b2, _ := json.Marshal(ev2)
	b3, _ := json.Marshal(ev3)

	jsonl1 := strings.Join([]string{
		string(b1),
		"",
		"{this-is-malformed-json",
		string(b2),
	}, "\n") + "\n"

	evFile1ID := mock.addItem("events_phone-a.jsonl", "application/x-ndjson", []string{queueFolderID}, []byte(jsonl1))
	evFile2ID := mock.addItem("events_phone-b.jsonl", "application/x-ndjson", []string{queueFolderID}, append(b3, '\n'))
	wantedFileID := mock.addItem("wanted_phone-a.jsonl", "application/x-ndjson", []string{queueFolderID}, []byte(`{"query":"test"}`+"\n"))

	got, err := cli.PullAndAckPlayEvents(ctx)
	if err != nil {
		t.Fatalf("PullAndAckPlayEvents error = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d events, want 3: %+v", len(got), got)
	}

	seenIDs := map[string]bool{}
	for _, ev := range got {
		seenIDs[ev.EventID] = true
	}
	for _, wantID := range []string{"ev-1", "ev-2", "ev-3"} {
		if !seenIDs[wantID] {
			t.Fatalf("missing event %s in %+v", wantID, got)
		}
	}

	if _, ok := mock.getItem(evFile1ID); ok {
		t.Fatalf("expected %s to be deleted after ack", evFile1ID)
	}
	if _, ok := mock.getItem(evFile2ID); ok {
		t.Fatalf("expected %s to be deleted after ack", evFile2ID)
	}
	if _, ok := mock.getItem(wantedFileID); !ok {
		t.Fatalf("expected non-events file %s to remain untouched", wantedFileID)
	}

	// Subsequent pull should return no events.
	got2, err := cli.PullAndAckPlayEvents(ctx)
	if err != nil {
		t.Fatalf("second PullAndAckPlayEvents error = %v", err)
	}
	if len(got2) != 0 {
		t.Fatalf("expected 0 events on second pull, got %d", len(got2))
	}
}
