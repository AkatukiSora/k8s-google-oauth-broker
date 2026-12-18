package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	stateTTL   = 10 * time.Minute
	tokenKey   = "token.json"
	pendingKey = "pending.json"
)

type Config struct {
	Namespace    string
	SecretName   string
	OAuthConfig  *oauth2.Config
	Scopes       []string
	SecretClient corev1client.SecretInterface
	Now          func() time.Time
	Logger       *slog.Logger
}

type Broker struct {
	namespace  string
	secretName string
	oauth      oauth2.Config
	scopes     []string
	secrets    corev1client.SecretInterface
	now        func() time.Time
	logger     *slog.Logger
	mu         sync.Mutex
}

type pendingAuthorization struct {
	State     string `json:"state"`
	Verifier  string `json:"code_verifier"`
	CreatedAt int64  `json:"created_at"`
}

type storedToken struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	TokenType    string   `json:"token_type"`
	ExpiresAt    int64    `json:"expires_at"`
	Scopes       []string `json:"scopes"`
}

func New(cfg Config) (*Broker, error) {
	if cfg.Namespace == "" || cfg.SecretName == "" {
		return nil, errors.New("namespace and token Secret name are required")
	}
	if cfg.OAuthConfig == nil || cfg.SecretClient == nil || len(cfg.Scopes) == 0 {
		return nil, errors.New("OAuth config, scopes, and Secret client are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	oauthConfig := *cfg.OAuthConfig
	oauthConfig.Scopes = append([]string(nil), cfg.Scopes...)
	return &Broker{
		namespace:  cfg.Namespace,
		secretName: cfg.SecretName,
		oauth:      oauthConfig,
		scopes:     append([]string(nil), cfg.Scopes...),
		secrets:    cfg.SecretClient,
		now:        cfg.Now,
		logger:     cfg.Logger,
	}, nil
}

func (b *Broker) InternalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", b.health)
	mux.HandleFunc("/ready", b.ready)
	mux.HandleFunc("/oauth/start", b.start)
	mux.HandleFunc("/oauth/status", b.status)
	mux.HandleFunc("/oauth/access-token", b.accessToken)
	return b.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !exactPath(r, r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		method, ok := map[string]string{
			"/health": http.MethodGet, "/ready": http.MethodGet, "/oauth/start": http.MethodPost,
			"/oauth/status": http.MethodGet, "/oauth/access-token": http.MethodPost,
		}[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != method {
			w.Header().Set("Allow", method)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func (b *Broker) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/callback", b.callback)
	return b.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !exactPath(r, "/oauth/callback") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			callbackPage(w, http.StatusMethodNotAllowed, "Authorization could not be completed.")
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func exactPath(r *http.Request, path string) bool {
	return r.URL.Path == path && r.URL.EscapedPath() == path
}

func (b *Broker) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		recorder := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		b.logger.Info("http request", "method", r.Method, "path", r.URL.Path, "status", status)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (b *Broker) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (b *Broker) ready(w http.ResponseWriter, r *http.Request) {
	if _, err := b.secrets.Get(r.Context(), b.secretName, metav1.GetOptions{}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "secret_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (b *Broker) start(w http.ResponseWriter, r *http.Request) {
	if !decodeObject(r, &struct{}{}) {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	secret, err := readSecret(r.Context(), b.secrets, b.secretName)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "secret_unavailable")
		return
	}
	stateBytes := make([]byte, 32)
	if _, err := rand.Read(stateBytes); err != nil {
		writeError(w, http.StatusServiceUnavailable, "oauth_unavailable")
		return
	}
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	verifier := oauth2.GenerateVerifier()
	secret.Data = cloneData(secret.Data)
	secret.Data[pendingKey], err = json.Marshal(pendingAuthorization{State: state, Verifier: verifier, CreatedAt: b.now().Unix()})
	if err != nil || updateSecret(r.Context(), b.secrets, secret) != nil {
		writeError(w, http.StatusServiceUnavailable, "secret_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		AuthorizationURL string   `json:"authorization_url"`
		RedirectURI      string   `json:"redirect_uri"`
		Scopes           []string `json:"scopes"`
	}{
		AuthorizationURL: b.oauth.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier), oauth2.ApprovalForce),
		RedirectURI:      b.oauth.RedirectURL,
		Scopes:           append([]string{}, b.scopes...),
	})
}

func (b *Broker) status(w http.ResponseWriter, r *http.Request) {
	secret, err := readSecret(r.Context(), b.secrets, b.secretName)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "secret_unavailable")
		return
	}
	token, authenticated, err := readStoredToken(secret)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "token_unavailable")
		return
	}
	var expiresAt *int64
	var scopes []string
	if authenticated {
		expiresAt = &token.ExpiresAt
		scopes = append([]string{}, token.Scopes...)
	} else {
		scopes = []string{}
	}
	writeJSON(w, http.StatusOK, struct {
		Authenticated bool     `json:"authenticated"`
		ExpiresAt     *int64   `json:"expires_at"`
		Scopes        []string `json:"scopes"`
	}{Authenticated: authenticated, ExpiresAt: expiresAt, Scopes: scopes})
}

func (b *Broker) accessToken(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ForceRefresh bool `json:"force_refresh"`
	}
	if !decodeObject(r, &request, "force_refresh") {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	secret, err := readSecret(r.Context(), b.secrets, b.secretName)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "secret_unavailable")
		return
	}
	stored, authenticated, err := readStoredToken(secret)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "token_unavailable")
		return
	}
	if !authenticated || stored.RefreshToken == "" || !containsScopes(b.scopes, strings.Join(stored.Scopes, " ")) {
		writeError(w, http.StatusServiceUnavailable, "not_authenticated")
		return
	}
	current := &oauth2.Token{
		AccessToken: stored.AccessToken, TokenType: stored.TokenType,
		RefreshToken: stored.RefreshToken, Expiry: time.Unix(stored.ExpiresAt, 0),
	}
	if request.ForceRefresh {
		current.Expiry = time.Unix(1, 0)
	}
	httpClient := http.DefaultClient
	if configured, ok := r.Context().Value(oauth2.HTTPClient).(*http.Client); ok && configured != nil {
		httpClient = configured
	}
	client := *httpClient
	baseTransport := client.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	response := &tokenResponseCapture{}
	client.Transport = tokenResponseTransport{base: baseTransport, response: response}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, &client)
	token, err := b.oauth.TokenSource(ctx, current).Token()
	if err != nil {
		status := http.StatusServiceUnavailable
		var retrieveErr *oauth2.RetrieveError
		if response.statusCode >= 200 && response.statusCode < 300 && !errors.As(err, &retrieveErr) {
			status = http.StatusBadGateway
		}
		writeError(w, status, "token_unavailable")
		return
	}
	if response.statusCode >= 200 && response.statusCode < 300 &&
		(token.AccessToken == "" || !token.Expiry.After(b.now()) || !strings.EqualFold(token.TokenType, "Bearer")) {
		writeError(w, http.StatusBadGateway, "token_unavailable")
		return
	}
	if token.AccessToken == "" {
		writeError(w, http.StatusServiceUnavailable, "token_unavailable")
		return
	}
	if token.RefreshToken == "" {
		token.RefreshToken = stored.RefreshToken
	}
	if token.RefreshToken == "" {
		writeError(w, http.StatusServiceUnavailable, "not_authenticated")
		return
	}
	grantedScopes := stored.Scopes
	scopeValue := token.Extra("scope")
	if response.scopePresent || scopeValue != nil {
		responseScopes, ok := scopeValue.(string)
		if !ok || responseScopes == "" {
			writeError(w, http.StatusBadGateway, "token_unavailable")
			return
		}
		if !containsScopes(b.scopes, responseScopes) {
			writeError(w, http.StatusServiceUnavailable, "insufficient_scope")
			return
		}
		grantedScopes = strings.Fields(responseScopes)
	}
	updated := storedToken{
		AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.Type(),
		ExpiresAt: token.Expiry.Unix(), Scopes: grantedScopes,
	}
	if updated.AccessToken != stored.AccessToken || updated.RefreshToken != stored.RefreshToken || updated.TokenType != stored.TokenType || updated.ExpiresAt != stored.ExpiresAt || !equalScopes(updated.Scopes, stored.Scopes) {
		secret.Data = cloneData(secret.Data)
		secret.Data[tokenKey], err = json.Marshal(updated)
		if err != nil || updateSecret(r.Context(), b.secrets, secret) != nil {
			writeError(w, http.StatusServiceUnavailable, "secret_unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, struct {
		AccessToken string   `json:"access_token"`
		TokenType   string   `json:"token_type"`
		ExpiresAt   int64    `json:"expires_at"`
		Scopes      []string `json:"scopes"`
	}{AccessToken: updated.AccessToken, TokenType: updated.TokenType, ExpiresAt: updated.ExpiresAt, Scopes: updated.Scopes})
}

type tokenResponseCapture struct {
	statusCode   int
	scopePresent bool
}

// OAuth2.Token.Extra cannot distinguish an omitted JSON field from null.
type tokenResponseTransport struct {
	base     http.RoundTripper
	response *tokenResponseCapture
}

func (t tokenResponseTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil || response == nil {
		return response, err
	}
	t.response.statusCode = response.StatusCode
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return response, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		_ = response.Body.Close()
		return nil, err
	}
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) == nil {
		_, t.response.scopePresent = fields["scope"]
	}
	return response, nil
}

func (b *Broker) callback(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	state, ok := singleQuery(query, "state")
	if !ok {
		callbackPage(w, http.StatusBadRequest, "Authorization could not be completed.")
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	secret, err := readSecret(r.Context(), b.secrets, b.secretName)
	if err != nil {
		callbackPage(w, http.StatusServiceUnavailable, "Authorization is temporarily unavailable.")
		return
	}
	pending, ok, err := readPending(secret)
	if err != nil {
		callbackPage(w, http.StatusServiceUnavailable, "Authorization is temporarily unavailable.")
		return
	}
	now := b.now().Unix()
	if !ok || pending.State == "" || pending.Verifier == "" || subtle.ConstantTimeCompare([]byte(pending.State), []byte(state)) != 1 || pending.CreatedAt > now || now-pending.CreatedAt > int64(stateTTL.Seconds()) {
		callbackPage(w, http.StatusBadRequest, "Authorization could not be completed.")
		return
	}
	if _, exists := query["error"]; exists {
		callbackPage(w, http.StatusBadRequest, "Authorization was not approved.")
		return
	}
	code, ok := singleQuery(query, "code")
	callbackScopes, scopesOK := singleQuery(query, "scope")
	if !ok || code == "" || !scopesOK || !containsScopes(b.scopes, callbackScopes) {
		callbackPage(w, http.StatusBadRequest, "Authorization could not be completed.")
		return
	}
	token, err := b.oauth.Exchange(r.Context(), code, oauth2.VerifierOption(pending.Verifier))
	if err != nil {
		callbackPage(w, http.StatusBadGateway, "Authorization could not be completed.")
		return
	}
	responseScopes, ok := token.Extra("scope").(string)
	if token.AccessToken == "" || token.RefreshToken == "" || !token.Expiry.After(b.now()) || !strings.EqualFold(token.TokenType, "Bearer") || !ok || !containsScopes(b.scopes, responseScopes) {
		callbackPage(w, http.StatusBadGateway, "Authorization could not be completed.")
		return
	}
	grantedScopes := strings.Fields(responseScopes)
	secret.Data = cloneData(secret.Data)
	secret.Data[tokenKey], err = json.Marshal(storedToken{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		TokenType:    token.Type(),
		ExpiresAt:    token.Expiry.Unix(),
		Scopes:       grantedScopes,
	})
	if err != nil {
		callbackPage(w, http.StatusServiceUnavailable, "Authorization is temporarily unavailable.")
		return
	}
	delete(secret.Data, pendingKey)
	if err := updateSecret(r.Context(), b.secrets, secret); err != nil {
		callbackPage(w, http.StatusServiceUnavailable, "Authorization is temporarily unavailable.")
		return
	}
	callbackPage(w, http.StatusOK, "Authorization is complete. You may close this window.")
}

func readPending(secret *corev1.Secret) (pendingAuthorization, bool, error) {
	data, ok := secret.Data[pendingKey]
	if !ok {
		return pendingAuthorization{}, false, nil
	}
	var pending pendingAuthorization
	if err := json.Unmarshal(data, &pending); err != nil {
		return pendingAuthorization{}, false, err
	}
	return pending, true, nil
}

func readStoredToken(secret *corev1.Secret) (storedToken, bool, error) {
	data, ok := secret.Data[tokenKey]
	if !ok {
		return storedToken{}, false, nil
	}
	var token storedToken
	if err := json.Unmarshal(data, &token); err != nil {
		return storedToken{}, false, err
	}
	if token.AccessToken == "" || token.RefreshToken == "" || token.ExpiresAt == 0 || len(token.Scopes) == 0 {
		return storedToken{}, false, errors.New("stored token is incomplete")
	}
	return token, true, nil
}

func decodeObject(r *http.Request, target any, allowedFields ...string) bool {
	const maxRequestBytes = 4096
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil || len(body) > maxRequestBytes {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return false
	}
	allowed := make(map[string]struct{}, len(allowedFields))
	for _, field := range allowedFields {
		allowed[field] = struct{}{}
	}
	for field := range fields {
		if _, ok := allowed[field]; !ok {
			return false
		}
	}
	return json.Unmarshal(body, target) == nil
}

func cloneData(data map[string][]byte) map[string][]byte {
	copy := make(map[string][]byte, len(data)+1)
	for key, value := range data {
		copy[key] = append([]byte(nil), value...)
	}
	return copy
}

func equalScopes(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func singleQuery(query map[string][]string, key string) (string, bool) {
	values, ok := query[key]
	if !ok || len(values) != 1 {
		return "", false
	}
	return values[0], true
}

func containsScopes(required []string, granted string) bool {
	available := make(map[string]struct{}, len(required))
	for _, scope := range strings.Fields(granted) {
		available[scope] = struct{}{}
	}
	for _, scope := range required {
		if _, ok := available[scope]; !ok {
			return false
		}
	}
	return true
}

func callbackPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<!doctype html><html><body><p>%s</p></body></html>", message)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func readSecret(ctx context.Context, client corev1client.SecretInterface, name string) (*corev1.Secret, error) {
	return client.Get(ctx, name, metav1.GetOptions{})
}

func updateSecret(ctx context.Context, client corev1client.SecretInterface, secret *corev1.Secret) error {
	_, err := client.Update(ctx, secret, metav1.UpdateOptions{})
	return err
}
