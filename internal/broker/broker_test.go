package broker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	testState        = "state-marker"
	testVerifier     = "verifier-marker"
	testCode         = "code-marker"
	testRefreshToken = "refresh-marker"
	testAccessToken  = "access-marker"
	testClientSecret = "client-secret-marker"
)

type testFixture struct {
	broker     *Broker
	client     *fake.Clientset
	now        time.Time
	logs       *bytes.Buffer
	tokenCalls int
}

func newTestFixture(t *testing.T, data map[string][]byte, tokenResponse func(http.ResponseWriter, *http.Request)) *testFixture {
	t.Helper()
	fixture := &testFixture{now: time.Now().UTC().Truncate(time.Second), logs: new(bytes.Buffer)}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "state", Namespace: "example"}, Data: data}
	fixture.client = fake.NewSimpleClientset(secret)
	if tokenResponse == nil {
		tokenResponse = http.NotFoundHandler().ServeHTTP
	}
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			fixture.tokenCalls++
			tokenResponse(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(oauthServer.Close)
	broker, err := New(Config{
		Namespace:  "example",
		SecretName: "state",
		OAuthConfig: &oauth2.Config{
			ClientID:     "client-id-test",
			ClientSecret: testClientSecret,
			RedirectURL:  "https://callback.example.test/oauth/callback",
			Endpoint: oauth2.Endpoint{
				AuthURL:  oauthServer.URL + "/authorize",
				TokenURL: oauthServer.URL + "/token",
			},
		},
		Scopes:       []string{"scope.one", "scope.two"},
		SecretClient: fixture.client.CoreV1().Secrets("example"),
		Now:          func() time.Time { return fixture.now },
		Logger:       slog.New(slog.NewTextHandler(fixture.logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.broker = broker
	return fixture
}

func TestListenerRoutesAreIsolated(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	for _, test := range []struct {
		name    string
		handler http.Handler
		method  string
		path    string
		status  int
	}{
		{name: "public hides status", handler: fixture.broker.PublicHandler(), method: http.MethodGet, path: "/oauth/status", status: http.StatusNotFound},
		{name: "public hides health", handler: fixture.broker.PublicHandler(), method: http.MethodGet, path: "/health", status: http.StatusNotFound},
		{name: "callback trailing slash is not redirected", handler: fixture.broker.PublicHandler(), method: http.MethodGet, path: "/oauth/callback/", status: http.StatusNotFound},
		{name: "callback requires GET", handler: fixture.broker.PublicHandler(), method: http.MethodPost, path: "/oauth/callback", status: http.StatusMethodNotAllowed},
		{name: "internal hides callback", handler: fixture.broker.InternalHandler(), method: http.MethodGet, path: "/oauth/callback", status: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			test.handler.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d", recorder.Code, test.status)
			}
			if recorder.Code >= 300 && recorder.Code < 400 {
				t.Fatalf("unexpected redirect to %q", recorder.Header().Get("Location"))
			}
		})
	}
}

func TestCallbackPersistsTokenDeletesPendingAndRejectsReplay(t *testing.T) {
	var exchangeCount int
	response := func(w http.ResponseWriter, r *http.Request) {
		exchangeCount++
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"refresh-marker","scope":"scope.one scope.two"}`)
	}
	fixture := newTestFixture(t, nil, response)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix())
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one+scope.two", nil)
	first := httptest.NewRecorder()
	fixture.broker.PublicHandler().ServeHTTP(first, request)
	if first.Code != http.StatusOK {
		t.Fatalf("first callback status = %d, want %d: %s", first.Code, http.StatusOK, first.Body.String())
	}
	if first.Header().Get("Cache-Control") != "no-store" || first.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("callback headers do not prevent caching/referrer leakage: %v", first.Header())
	}
	for _, secret := range []string{testCode, testState, testVerifier, testRefreshToken, testAccessToken, testClientSecret} {
		if strings.Contains(first.Body.String(), secret) {
			t.Fatalf("callback response exposed a credential marker")
		}
	}

	stored, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var token struct {
		AccessToken  string   `json:"access_token"`
		RefreshToken string   `json:"refresh_token"`
		Scopes       []string `json:"scopes"`
	}
	if err := json.Unmarshal(stored.Data[tokenKey], &token); err != nil {
		t.Fatalf("decode stored token: %v", err)
	}
	if token.AccessToken != testAccessToken || token.RefreshToken != testRefreshToken {
		t.Fatalf("stored token did not retain the exchanged credentials")
	}
	if _, ok := stored.Data[pendingKey]; ok {
		t.Fatal("pending authorization survived successful callback")
	}

	second := httptest.NewRecorder()
	fixture.broker.PublicHandler().ServeHTTP(second, request)
	if second.Code != http.StatusBadRequest || exchangeCount != 1 {
		t.Fatalf("replay status=%d, exchange calls=%d; want 400 and one exchange", second.Code, exchangeCount)
	}
	for _, secret := range []string{testCode, testState, testVerifier, testRefreshToken, testClientSecret} {
		if strings.Contains(fixture.logs.String(), secret) {
			t.Fatalf("request log exposed a credential marker")
		}
	}
}

func encodeTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func seedPending(t *testing.T, fixture *testFixture, state, verifier string, createdAt int64) {
	t.Helper()
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secret.Data = map[string][]byte{
		pendingKey: encodeTestJSON(t, map[string]any{"state": state, "code_verifier": verifier, "created_at": createdAt}),
	}
	if _, err := fixture.client.CoreV1().Secrets("example").Update(t.Context(), secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestCallbackRejectsMismatchedStateWithoutExchangingCode(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix())
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state=other-state&scope=scope.one+scope.two", nil)
	fixture.broker.PublicHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || fixture.tokenCalls != 0 {
		t.Fatalf("status=%d, token exchanges=%d; want 400 and no exchange", recorder.Code, fixture.tokenCalls)
	}
}

func TestCallbackRejectsExpiredStateWithoutExchangingCode(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix()-601)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one+scope.two", nil)
	fixture.broker.PublicHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || fixture.tokenCalls != 0 {
		t.Fatalf("status=%d, token exchanges=%d; want 400 and no exchange", recorder.Code, fixture.tokenCalls)
	}
}

func TestCallbackRejectsInsufficientRequestedScopes(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix())
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one", nil)
	fixture.broker.PublicHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || fixture.tokenCalls != 0 {
		t.Fatalf("status=%d, token exchanges=%d; want 400 and no exchange", recorder.Code, fixture.tokenCalls)
	}
}

func TestCallbackRejectsInsufficientTokenResponseScopes(t *testing.T) {
	response := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"refresh-marker","scope":"scope.one"}`)
	}
	fixture := newTestFixture(t, nil, response)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix())
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one+scope.two", nil)
	fixture.broker.PublicHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
}

func TestCallbackRejectsMalformedOAuthErrorParameters(t *testing.T) {
	response := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"refresh-marker","scope":"scope.one scope.two"}`)
	}
	fixture := newTestFixture(t, nil, response)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix())
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one+scope.two&error=denied&error=", nil)
	fixture.broker.PublicHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || fixture.tokenCalls != 0 {
		t.Fatalf("status=%d, token exchanges=%d; want 400 and no exchange", recorder.Code, fixture.tokenCalls)
	}
}

func TestCallbackRejectsMissingInitialRefreshToken(t *testing.T) {
	response := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"access-marker","token_type":"Bearer","expires_in":3600,"scope":"scope.one scope.two"}`)
	}
	fixture := newTestFixture(t, nil, response)
	seedPending(t, fixture, testState, testVerifier, fixture.now.Unix())
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one+scope.two", nil)
	fixture.broker.PublicHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(secret.Data[tokenKey]) != 0 || len(secret.Data[pendingKey]) == 0 {
		t.Fatal("invalid token response changed authorization state")
	}
}

func TestReadyAcceptsAnEmptyTokenSecret(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	recorder := httptest.NewRecorder()
	fixture.broker.InternalHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
}

func TestStartCreatesPKCEAuthorizationAndReplacesPendingState(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/oauth/start", strings.NewReader(`{}`))
	fixture.broker.InternalHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	var response struct {
		AuthorizationURL string   `json:"authorization_url"`
		RedirectURI      string   `json:"redirect_uri"`
		Scopes           []string `json:"scopes"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	authorization, err := url.Parse(response.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	query := authorization.Query()
	if query.Get("state") == "" || query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" || query.Get("access_type") != "offline" || query.Get("prompt") != "consent" {
		t.Fatal("authorization URL lacks state, S256 PKCE, offline access, or consent prompt")
	}
	if query.Get("code_verifier") != "" || query.Get("client_secret") != "" || response.RedirectURI != "https://callback.example.test/oauth/callback" {
		t.Fatal("authorization response contains verifier/client secret or wrong redirect URI")
	}
	if len(response.Scopes) != 2 || response.Scopes[0] != "scope.one" || response.Scopes[1] != "scope.two" {
		t.Fatal("authorization response omitted requested scopes")
	}
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(secret.Data) != 1 || len(secret.Data[pendingKey]) == 0 || len(secret.Data[tokenKey]) != 0 {
		t.Fatal("start did not persist only pending authorization data")
	}
	var pending pendingAuthorization
	if err := json.Unmarshal(secret.Data[pendingKey], &pending); err != nil {
		t.Fatal(err)
	}
	if pending.State != query.Get("state") || pending.Verifier == "" || pending.Verifier == query.Get("code_challenge") {
		t.Fatal("pending state did not match OAuth state or retain a distinct verifier")
	}
}

func TestStartReturnsUnavailableOnSecretConflict(t *testing.T) {
	fixture := newTestFixture(t, nil, nil)
	fixture.client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, "state", fmt.Errorf("resource version changed"))
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/oauth/start", strings.NewReader(`{}`))
	fixture.broker.InternalHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable || strings.Contains(recorder.Body.String(), "resource version changed") {
		t.Fatalf("conflict response status=%d or exposed API error", recorder.Code)
	}
}

func seedToken(t *testing.T, fixture *testFixture, token storedToken) {
	t.Helper()
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secret.Data = map[string][]byte{tokenKey: encodeTestJSON(t, token)}
	if _, err := fixture.client.CoreV1().Secrets("example").Update(t.Context(), secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestAccessTokenRejectsRefreshResponseWithInsufficientScopes(t *testing.T) {
	response := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":3600,"scope":"scope.one"}`)
	}
	fixture := newTestFixture(t, nil, response)
	original := storedToken{
		AccessToken: testAccessToken, RefreshToken: testRefreshToken, TokenType: "Bearer",
		ExpiresAt: fixture.now.Unix() - 1, Scopes: []string{"scope.one", "scope.two"},
	}
	seedToken(t, fixture, original)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/oauth/access-token", strings.NewReader(`{"force_refresh":true}`))
	fixture.broker.InternalHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
	if strings.Contains(recorder.Body.String(), testAccessToken) || strings.Contains(recorder.Body.String(), "new-access-marker") {
		t.Fatal("rejected refresh response exposed an access token")
	}
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stored storedToken
	if err := json.Unmarshal(secret.Data[tokenKey], &stored); err != nil {
		t.Fatal(err)
	}
	if stored.AccessToken != original.AccessToken || stored.RefreshToken != original.RefreshToken || stored.TokenType != original.TokenType || stored.ExpiresAt != original.ExpiresAt || !equalScopes(stored.Scopes, original.Scopes) {
		t.Fatal("rejected refresh response changed the stored token")
	}
}

func TestAccessTokenPersistsRotatedRefreshTokenAndDoesNotLogIt(t *testing.T) {
	response := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"rotated-refresh-marker"}`)
	}
	fixture := newTestFixture(t, nil, response)
	seedToken(t, fixture, storedToken{
		AccessToken: testAccessToken, RefreshToken: testRefreshToken, TokenType: "Bearer",
		ExpiresAt: fixture.now.Unix() - 1, Scopes: []string{"scope.one", "scope.two"},
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/oauth/access-token", strings.NewReader(`{"force_refresh":true}`))
	fixture.broker.InternalHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "new-access-marker") {
		t.Fatalf("access-token response status=%d: %s", recorder.Code, recorder.Body.String())
	}
	for _, secret := range []string{testRefreshToken, "rotated-refresh-marker", testClientSecret, testState, testCode, testVerifier} {
		if strings.Contains(recorder.Body.String(), secret) || strings.Contains(fixture.logs.String(), secret) {
			t.Fatal("access-token response or log exposed a non-access credential")
		}
	}
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var token storedToken
	if err := json.Unmarshal(secret.Data[tokenKey], &token); err != nil {
		t.Fatal(err)
	}
	if token.AccessToken != "new-access-marker" || token.RefreshToken != "rotated-refresh-marker" || token.ExpiresAt <= fixture.now.Unix() {
		t.Fatal("refreshed token was not persisted with the rotated refresh token")
	}
}

func TestAccessTokenKeepsRefreshTokenWhenRefreshResponseOmitsIt(t *testing.T) {
	response := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":3600}`)
	}
	fixture := newTestFixture(t, nil, response)
	seedToken(t, fixture, storedToken{
		AccessToken: testAccessToken, RefreshToken: testRefreshToken, TokenType: "Bearer",
		ExpiresAt: fixture.now.Unix() - 1, Scopes: []string{"scope.one", "scope.two"},
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/oauth/access-token", strings.NewReader(`{}`))
	fixture.broker.InternalHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var token storedToken
	if err := json.Unmarshal(secret.Data[tokenKey], &token); err != nil {
		t.Fatal(err)
	}
	if token.RefreshToken != testRefreshToken {
		t.Fatal("refresh token was lost when Google omitted it from the response")
	}
	if !equalScopes(token.Scopes, []string{"scope.one", "scope.two"}) {
		t.Fatal("granted scopes were lost when Google omitted them from the response")
	}
}

func TestTokenEndpointsRejectMalformedSuccessfulResponsesWithoutChangingState(t *testing.T) {
	responses := []struct {
		name string
		body string
	}{
		{name: "missing expiry", body: `{"access_token":"new-access-marker","token_type":"Bearer","refresh_token":"new-refresh-marker","scope":"scope.one scope.two"}`},
		{name: "expired token", body: `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":-1,"refresh_token":"new-refresh-marker","scope":"scope.one scope.two"}`},
		{name: "non-bearer token", body: `{"access_token":"new-access-marker","token_type":"MAC","expires_in":3600,"refresh_token":"new-refresh-marker","scope":"scope.one scope.two"}`},
		{name: "empty scope", body: `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"new-refresh-marker","scope":""}`},
		{name: "non-string scope", body: `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"new-refresh-marker","scope":7}`},
		{name: "null scope", body: `{"access_token":"new-access-marker","token_type":"Bearer","expires_in":3600,"refresh_token":"new-refresh-marker","scope":null}`},
	}
	for _, response := range responses {
		for _, mode := range []string{"callback", "refresh"} {
			t.Run(response.name+"/"+mode, func(t *testing.T) {
				fixture := newTestFixture(t, nil, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, response.body)
				})
				seedToken(t, fixture, storedToken{
					AccessToken: testAccessToken, RefreshToken: testRefreshToken, TokenType: "Bearer",
					ExpiresAt: fixture.now.Unix() - 1, Scopes: []string{"scope.one", "scope.two"},
				})
				secret, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				secret.Data[pendingKey] = encodeTestJSON(t, pendingAuthorization{
					State: testState, Verifier: testVerifier, CreatedAt: fixture.now.Unix(),
				})
				if _, err := fixture.client.CoreV1().Secrets("example").Update(t.Context(), secret, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				before, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}

				recorder := httptest.NewRecorder()
				if mode == "callback" {
					fixture.broker.PublicHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
						"/oauth/callback?code="+testCode+"&state="+testState+"&scope=scope.one+scope.two", nil))
				} else {
					fixture.broker.InternalHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
						"/oauth/access-token", strings.NewReader(`{}`)))
				}
				if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), "new-access-marker") {
					t.Fatalf("%s response status=%d or exposed token: %s", mode, recorder.Code, recorder.Body.String())
				}
				after, err := fixture.client.CoreV1().Secrets("example").Get(t.Context(), "state", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before.Data[tokenKey], after.Data[tokenKey]) || !bytes.Equal(before.Data[pendingKey], after.Data[pendingKey]) {
					t.Fatalf("%s malformed response changed stored token or pending authorization", mode)
				}
			})
		}
	}
}
