package gdrive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// DriveFileScope grants per-file access to files created or opened by razhintify.
const DriveFileScope = "https://www.googleapis.com/auth/drive.file"

const defaultRedirectURL = "http://127.0.0.1:8085/callback"

type googleCredentialBlock struct {
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	RedirectURIs []string `json:"redirect_uris"`
	AuthURI      string   `json:"auth_uri"`
	TokenURI     string   `json:"token_uri"`
}

type googleCredentialsFile struct {
	Installed *googleCredentialBlock `json:"installed"`
	Web       *googleCredentialBlock `json:"web"`
}

// LoadOAuthConfig parses a Google OAuth2 credentials.json file (supporting both
// "installed" and "web" sections) and configures it for DriveFileScope.
func LoadOAuthConfig(credentialsPath string) (*oauth2.Config, error) {
	raw, err := os.ReadFile(credentialsPath)
	if err != nil {
		return nil, fmt.Errorf("gdrive: read credentials %s: %w", credentialsPath, err)
	}

	var parsed googleCredentialsFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("gdrive: parse credentials %s: %w", credentialsPath, err)
	}

	var block *googleCredentialBlock
	switch {
	case parsed.Installed != nil:
		block = parsed.Installed
	case parsed.Web != nil:
		block = parsed.Web
	default:
		return nil, errors.New("gdrive: credentials file missing \"installed\" or \"web\" section")
	}

	if strings.TrimSpace(block.ClientID) == "" {
		return nil, errors.New("gdrive: credentials missing client_id")
	}

	endpoint := google.Endpoint
	if strings.TrimSpace(block.AuthURI) != "" {
		endpoint.AuthURL = block.AuthURI
	}
	if strings.TrimSpace(block.TokenURI) != "" {
		endpoint.TokenURL = block.TokenURI
	}

	redirectURL := ""
	for _, u := range block.RedirectURIs {
		if strings.TrimSpace(u) != "" {
			redirectURL = u
			break
		}
	}

	return &oauth2.Config{
		ClientID:     block.ClientID,
		ClientSecret: block.ClientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{DriveFileScope},
		Endpoint:     endpoint,
	}, nil
}

// LoadTokenFile reads and parses a persisted OAuth2 token JSON file.
func LoadTokenFile(tokenPath string) (*oauth2.Token, error) {
	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		return nil, fmt.Errorf("gdrive: read token %s: %w", tokenPath, err)
	}

	var tok oauth2.Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, fmt.Errorf("gdrive: parse token %s: %w", tokenPath, err)
	}
	if tok.AccessToken == "" && tok.RefreshToken == "" {
		return nil, fmt.Errorf("gdrive: token file %s contains empty token", tokenPath)
	}
	return &tok, nil
}

// SaveTokenFile atomically writes an OAuth2 token JSON file with 0600 permissions.
func SaveTokenFile(tokenPath string, tok *oauth2.Token) error {
	if tok == nil {
		return errors.New("gdrive: cannot save nil token")
	}
	if strings.TrimSpace(tokenPath) == "" {
		return errors.New("gdrive: token path cannot be empty")
	}

	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return fmt.Errorf("gdrive: marshal token: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(tokenPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("gdrive: create token dir %s: %w", dir, err)
		}
	}

	tmp, err := os.CreateTemp(dir, ".gdrive-token-*.tmp")
	if err != nil {
		return fmt.Errorf("gdrive: create temp token file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("gdrive: chmod temp token file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("gdrive: write temp token file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("gdrive: close temp token file: %w", err)
	}

	if err := os.Rename(tmpName, tokenPath); err != nil {
		return fmt.Errorf("gdrive: rename token file: %w", err)
	}
	cleanup = false
	_ = os.Chmod(tokenPath, 0o600)
	return nil
}

type autoSavingTokenSource struct {
	mu          sync.Mutex
	base        oauth2.TokenSource
	tokenPath   string
	lastAccess  string
	lastRefresh string
}

// NewAutoSavingTokenSource wraps cfg.TokenSource and persists refreshed tokens to
// tokenPath whenever AccessToken or RefreshToken changes.
func NewAutoSavingTokenSource(cfg *oauth2.Config, tokenPath string, initial *oauth2.Token) oauth2.TokenSource {
	var base oauth2.TokenSource
	if cfg != nil {
		base = cfg.TokenSource(context.Background(), initial)
	} else {
		base = errorTokenSource{err: errors.New("gdrive: nil oauth2 config")}
	}

	src := &autoSavingTokenSource{
		base:      base,
		tokenPath: tokenPath,
	}
	if initial != nil {
		src.lastAccess = initial.AccessToken
		src.lastRefresh = initial.RefreshToken
	}
	return src
}

func (s *autoSavingTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tok, err := s.base.Token()
	if err != nil {
		return nil, err
	}

	if tok.AccessToken != s.lastAccess || tok.RefreshToken != s.lastRefresh {
		if strings.TrimSpace(s.tokenPath) != "" {
			if err := SaveTokenFile(s.tokenPath, tok); err != nil {
				return nil, fmt.Errorf("gdrive: persist refreshed token: %w", err)
			}
		}
		s.lastAccess = tok.AccessToken
		s.lastRefresh = tok.RefreshToken
	}

	return tok, nil
}

type errorTokenSource struct {
	err error
}

func (e errorTokenSource) Token() (*oauth2.Token, error) {
	return nil, e.err
}

// RunInteractiveAuth starts a local HTTP callback server, prints the Google OAuth2
// authorization URL with offline access and approval prompt, waits for the callback
// code, exchanges it for a token, and saves the token to tokenPath.
func RunInteractiveAuth(ctx context.Context, cfg *oauth2.Config, tokenPath string) (*oauth2.Token, error) {
	if cfg == nil {
		return nil, errors.New("gdrive: nil oauth2 config")
	}

	if strings.TrimSpace(cfg.RedirectURL) == "" {
		cfg.RedirectURL = defaultRedirectURL
	}

	u, err := url.Parse(cfg.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("gdrive: invalid redirect URL %q: %w", cfg.RedirectURL, err)
	}

	host := u.Hostname()
	if host == "" {
		host = "127.0.0.1"
	}
	rawPort := u.Port()
	listenPort := rawPort
	if listenPort == "" {
		listenPort = "0"
	}
	callbackPath := u.Path
	if callbackPath == "" {
		callbackPath = "/"
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(host, listenPort))
	if err != nil {
		return nil, fmt.Errorf("gdrive: listen callback server: %w", err)
	}
	defer func() { _ = ln.Close() }()

	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && (rawPort == "" || rawPort == "0") {
		if u.Scheme == "" {
			u.Scheme = "http"
		}
		u.Host = net.JoinHostPort(host, strconv.Itoa(tcpAddr.Port))
		cfg.RedirectURL = u.String()
	}

	state, err := generateOAuthState()
	if err != nil {
		return nil, err
	}

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	var once sync.Once

	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		if callbackPath == "/" && r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if oauthErr := q.Get("error"); oauthErr != "" {
			http.Error(w, "OAuth authorization error: "+oauthErr, http.StatusBadRequest)
			once.Do(func() {
				errCh <- fmt.Errorf("gdrive: oauth callback error: %s", oauthErr)
			})
			return
		}
		if q.Get("state") != state {
			http.Error(w, "invalid oauth state", http.StatusBadRequest)
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "missing authorization code", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body><h3>Authorization successful.</h3><p>You may close this window.</p></body></html>"))
		once.Do(func() {
			codeCh <- code
		})
	})

	srv := &http.Server{Handler: mux}
	serveErrCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	authURL := cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	fmt.Printf("Open the following URL in your browser to authorize Google Drive:\n%s\n", authURL)

	var code string
	select {
	case code = <-codeCh:
	case cbErr := <-errCh:
		return nil, cbErr
	case srvErr := <-serveErrCh:
		return nil, fmt.Errorf("gdrive: callback server failed: %w", srvErr)
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	tok, err := cfg.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("gdrive: exchange authorization code: %w", err)
	}

	if err := SaveTokenFile(tokenPath, tok); err != nil {
		return nil, err
	}
	return tok, nil
}

// NewHTTPClientFromFiles wires LoadOAuthConfig, LoadTokenFile, NewAutoSavingTokenSource,
// and oauth2.NewClient into an authenticated *http.Client that persists refreshed tokens.
func NewHTTPClientFromFiles(ctx context.Context, credentialsPath, tokenPath string) (*http.Client, error) {
	cfg, err := LoadOAuthConfig(credentialsPath)
	if err != nil {
		return nil, err
	}
	tok, err := LoadTokenFile(tokenPath)
	if err != nil {
		return nil, err
	}
	ts := NewAutoSavingTokenSource(cfg, tokenPath, tok)
	return oauth2.NewClient(ctx, ts), nil
}

func generateOAuthState() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("gdrive: generate oauth state: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}
