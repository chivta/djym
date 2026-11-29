package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gymbro/internal/apperr"
	"gymbro/internal/store"
	"gymbro/internal/token"
)

const (
	testMCPPassword    = "an-mcp-password-of-at-least-32-characters"
	testOAuthUserID    = 42
	testTelegramUserID = 123456789
	testRedirectURI    = "https://claude.ai/api/mcp/auth_callback"
	testVerifier       = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	formContentType    = "application/x-www-form-urlencoded"
)

type oauthRefresh struct {
	clientID string
	userID   int64
}

type oauthStoreFake struct {
	handlerStore
	clients     map[string]store.OAuthClient
	codes       map[string]store.OAuthGrant
	refresh     map[string]oauthRefresh
	sessions    map[string]int64
	identities  []string
	codesIssued int
}

func newOAuthStoreFake() *oauthStoreFake {
	return &oauthStoreFake{
		clients:  map[string]store.OAuthClient{},
		codes:    map[string]store.OAuthGrant{},
		refresh:  map[string]oauthRefresh{},
		sessions: map[string]int64{},
	}
}

func (f *oauthStoreFake) SessionUser(_ context.Context, tok string) (int64, error) {
	userID, ok := f.sessions[tok]
	if !ok {
		return 0, apperr.ErrUnauthorized
	}
	return userID, nil
}

func (f *oauthStoreFake) ResolveIdentity(_ context.Context, provider, externalID string) (int64, error) {
	f.identities = append(f.identities, provider+":"+externalID)
	return testOAuthUserID, nil
}

func (f *oauthStoreFake) RegisterOAuthClient(_ context.Context, name string, redirectURIs []string) (store.OAuthClient, error) {
	client := store.OAuthClient{ID: token.New(), Name: name, RedirectURIs: redirectURIs}
	f.clients[client.ID] = client
	return client, nil
}

func (f *oauthStoreFake) OAuthClient(_ context.Context, id string) (store.OAuthClient, error) {
	client, ok := f.clients[id]
	if !ok {
		return store.OAuthClient{}, store.ErrOAuthUnknownClient
	}
	return client, nil
}

func (f *oauthStoreFake) CreateOAuthCode(_ context.Context, grant store.OAuthGrant, ttl time.Duration) (string, error) {
	if ttl != authCodeTTL {
		panic("wrong code TTL")
	}
	code := token.New()
	f.codes[code] = grant
	f.codesIssued++
	return code, nil
}

func (f *oauthStoreFake) ConsumeOAuthCode(_ context.Context, code string) (store.OAuthGrant, error) {
	grant, ok := f.codes[code]
	if !ok {
		return store.OAuthGrant{}, store.ErrOAuthInvalidGrant
	}
	delete(f.codes, code)
	return grant, nil
}

func (f *oauthStoreFake) IssueOAuthTokens(_ context.Context, userID int64, clientID string, accessTTL, refreshTTL time.Duration) (store.OAuthTokens, error) {
	if accessTTL != sessionTTL || refreshTTL != refreshTokenTTL {
		panic("wrong token TTLs")
	}
	access, refresh := token.New(), token.New()
	f.sessions[access] = userID
	f.refresh[refresh] = oauthRefresh{clientID: clientID, userID: userID}
	return store.OAuthTokens{Session: store.Session{Token: access, UserID: userID}, RefreshToken: refresh}, nil
}

func (f *oauthStoreFake) RotateOAuthRefreshToken(ctx context.Context, refresh, clientID string, accessTTL, refreshTTL time.Duration) (store.OAuthTokens, error) {
	rec, ok := f.refresh[refresh]
	if !ok || rec.clientID != clientID {
		return store.OAuthTokens{}, store.ErrOAuthInvalidGrant
	}
	delete(f.refresh, refresh)
	return f.IssueOAuthTokens(ctx, rec.userID, clientID, accessTTL, refreshTTL)
}

func oauthRouter(t *testing.T, f *oauthStoreFake) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := &handlers{store: f, mcpPassword: testMCPPassword, allowedTelegramUserID: testTelegramUserID}
	r := gin.New()
	h.registerOAuth(r)
	r.Use(authenticate("bot-secret", f))
	r.GET("/probe", requireSession(true), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"user_id": currentPrincipal(c).userID})
	})
	r.GET("/mcp", mcpChallenge(), requireSession(true), func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func registerTestClient(t *testing.T, r http.Handler, redirectURI string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"client_name": "Claude", "redirect_uris": []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	w := request(r, http.MethodPost, "/oauth/register", string(body), "", "", "", "application/json")
	if w.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", w.Code, w.Body)
	}
	var resp struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ClientID == "" {
		t.Fatalf("register body %s: %v", w.Body, err)
	}
	return resp.ClientID
}

func authorizeParams(clientID, redirectURI string) url.Values {
	return url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"code_challenge":        {pkceChallenge(testVerifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz"},
	}
}

func authorizeCode(t *testing.T, r http.Handler, clientID, redirectURI string) string {
	t.Helper()
	form := authorizeParams(clientID, redirectURI)
	form.Set("password", testMCPPassword)
	w := request(r, http.MethodPost, "/oauth/authorize", form.Encode(), "", "", "", formContentType)
	if w.Code != http.StatusFound {
		t.Fatalf("authorize = %d %s", w.Code, w.Body)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatalf("location %q: %v", w.Header().Get("Location"), err)
	}
	return loc.Query().Get("code")
}

func tokenRequest(r http.Handler, form url.Values) *httptest.ResponseRecorder {
	return request(r, http.MethodPost, "/oauth/token", form.Encode(), "", "", "", formContentType)
}

type oauthTokenBody struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
}

func decodeToken(t *testing.T, w *httptest.ResponseRecorder) oauthTokenBody {
	t.Helper()
	var resp oauthTokenBody
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("token body %q: %v", w.Body, err)
	}
	return resp
}

func codeForm(clientID, redirectURI, code, verifier string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code":          {code},
		"code_verifier": {verifier},
	}
}

func TestOAuthFlow(t *testing.T) {
	f := newOAuthStoreFake()
	r := oauthRouter(t, f)
	clientID := registerTestClient(t, r, testRedirectURI)

	query := authorizeParams(clientID, testRedirectURI).Encode()
	w := request(r, http.MethodGet, "/oauth/authorize?"+query, "", "Bearer stale", "", "", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `type="password"`) || !strings.Contains(w.Body.String(), `name="code_challenge"`) {
		t.Fatalf("form = %d %s", w.Code, w.Body)
	}

	wrong := authorizeParams(clientID, testRedirectURI)
	wrong.Set("password", "not-the-password")
	w = request(r, http.MethodPost, "/oauth/authorize", wrong.Encode(), "", "", "", formContentType)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Wrong password") || w.Header().Get("Location") != "" {
		t.Fatalf("wrong password = %d %s", w.Code, w.Body)
	}
	if f.codesIssued != 0 || len(f.identities) != 0 {
		t.Fatalf("wrong password issued a code: %d codes, identities %v", f.codesIssued, f.identities)
	}

	good := authorizeParams(clientID, testRedirectURI)
	good.Set("password", testMCPPassword)
	w = request(r, http.MethodPost, "/oauth/authorize", good.Encode(), "", "", "", formContentType)
	loc, err := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusFound || err != nil || loc.Scheme+"://"+loc.Host+loc.Path != testRedirectURI || loc.Query().Get("state") != "xyz" {
		t.Fatalf("redirect = %d %q", w.Code, w.Header().Get("Location"))
	}
	if want := "telegram:" + strconv.Itoa(testTelegramUserID); len(f.identities) != 1 || f.identities[0] != want {
		t.Fatalf("identities = %v, want [%s]", f.identities, want)
	}
	code := loc.Query().Get("code")

	w = tokenRequest(r, codeForm(clientID, testRedirectURI, code, testVerifier))
	issued := decodeToken(t, w)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || issued.TokenType != "Bearer" ||
		issued.ExpiresIn != int(sessionTTL.Seconds()) || issued.AccessToken == "" || issued.RefreshToken == "" {
		t.Fatalf("token = %d %s", w.Code, w.Body)
	}

	w = request(r, http.MethodGet, "/probe", "", "Bearer "+issued.AccessToken, "", "", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"user_id":`+strconv.Itoa(testOAuthUserID)) {
		t.Fatalf("probe = %d %s", w.Code, w.Body)
	}

	refreshForm := url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {issued.RefreshToken}}
	w = tokenRequest(r, refreshForm)
	rotated := decodeToken(t, w)
	if w.Code != http.StatusOK || rotated.AccessToken == "" || rotated.AccessToken == issued.AccessToken || rotated.RefreshToken == issued.RefreshToken {
		t.Fatalf("refresh = %d %s", w.Code, w.Body)
	}
	w = request(r, http.MethodGet, "/probe", "", "Bearer "+rotated.AccessToken, "", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("rotated probe = %d %s", w.Code, w.Body)
	}

	w = tokenRequest(r, refreshForm)
	if w.Code != http.StatusBadRequest || decodeToken(t, w).Error != "invalid_grant" {
		t.Fatalf("old refresh token = %d %s", w.Code, w.Body)
	}
}

func TestOAuthRejects(t *testing.T) {
	f := newOAuthStoreFake()
	r := oauthRouter(t, f)
	clientID := registerTestClient(t, r, testRedirectURI)

	tests := []struct {
		name string
		form func(code string) url.Values
		want string
	}{
		{"bad verifier", func(code string) url.Values {
			return codeForm(clientID, testRedirectURI, code, strings.Repeat("a", len(testVerifier)))
		}, "invalid_grant"},
		{"mismatched redirect_uri", func(code string) url.Values {
			return codeForm(clientID, "https://evil.example/callback", code, testVerifier)
		}, "invalid_grant"},
		{"unknown client", func(code string) url.Values {
			return codeForm("nope", testRedirectURI, code, testVerifier)
		}, "invalid_client"},
		{"unknown code", func(string) url.Values {
			return codeForm(clientID, testRedirectURI, "nope", testVerifier)
		}, "invalid_grant"},
		{"missing verifier", func(code string) url.Values {
			form := codeForm(clientID, testRedirectURI, code, testVerifier)
			form.Del("code_verifier")
			return form
		}, "invalid_request"},
		{"unsupported grant", func(string) url.Values {
			return url.Values{"grant_type": {"password"}, "client_id": {clientID}}
		}, "unsupported_grant_type"},
		{"unknown refresh token", func(string) url.Values {
			return url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {"nope"}}
		}, "invalid_grant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := tokenRequest(r, tt.form(authorizeCode(t, r, clientID, testRedirectURI)))
			if w.Code != http.StatusBadRequest || decodeToken(t, w).Error != tt.want {
				t.Fatalf("got %d %s, want 400 %s", w.Code, w.Body, tt.want)
			}
		})
	}

	t.Run("reused code", func(t *testing.T) {
		code := authorizeCode(t, r, clientID, testRedirectURI)
		w := tokenRequest(r, codeForm(clientID, testRedirectURI, code, testVerifier))
		if w.Code != http.StatusOK {
			t.Fatalf("first exchange = %d %s", w.Code, w.Body)
		}
		w = tokenRequest(r, codeForm(clientID, testRedirectURI, code, testVerifier))
		if w.Code != http.StatusBadRequest || decodeToken(t, w).Error != "invalid_grant" {
			t.Fatalf("second exchange = %d %s", w.Code, w.Body)
		}
	})

	t.Run("authorize problems with the client never redirect", func(t *testing.T) {
		for name, params := range map[string]url.Values{
			"unknown client":      authorizeParams("nope", testRedirectURI),
			"unregistered uri":    authorizeParams(clientID, "https://evil.example/callback"),
			"uri prefix of valid": authorizeParams(clientID, testRedirectURI+"/x"),
		} {
			w := request(r, http.MethodGet, "/oauth/authorize?"+params.Encode(), "", "", "", "", "")
			if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
				t.Fatalf("%s: %d location %q", name, w.Code, w.Header().Get("Location"))
			}
		}
	})

	t.Run("authorize problems after the redirect_uri is trusted redirect with an error", func(t *testing.T) {
		params := authorizeParams(clientID, testRedirectURI)
		params.Set("code_challenge_method", "plain")
		w := request(r, http.MethodGet, "/oauth/authorize?"+params.Encode(), "", "", "", "", "")
		loc, err := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusFound || err != nil || loc.Query().Get("error") != "invalid_request" || loc.Query().Get("state") != "xyz" {
			t.Fatalf("got %d %q", w.Code, w.Header().Get("Location"))
		}
	})

	t.Run("registration rejects unsafe redirect uris", func(t *testing.T) {
		for _, uri := range []string{"http://example.com/cb", "javascript:alert(1)", "https://claude.ai/cb#frag", "/relative"} {
			body := `{"redirect_uris":["` + uri + `"]}`
			w := request(r, http.MethodPost, "/oauth/register", body, "", "", "", "application/json")
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_redirect_uri") {
				t.Fatalf("%s: %d %s", uri, w.Code, w.Body)
			}
		}
		w := request(r, http.MethodPost, "/oauth/register", `{"redirect_uris":["http://localhost:6274/callback","http://127.0.0.1/cb"]}`, "", "", "", "application/json")
		if w.Code != http.StatusCreated {
			t.Fatalf("loopback: %d %s", w.Code, w.Body)
		}
	})
}

func TestOAuthMetadata(t *testing.T) {
	r := oauthRouter(t, newOAuthStoreFake())
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "gymbro.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var meta map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil || meta["issuer"] != "https://gymbro.example" ||
		meta["token_endpoint"] != "https://gymbro.example/oauth/token" || meta["registration_endpoint"] != "https://gymbro.example/oauth/register" {
		t.Fatalf("metadata = %d %s", w.Code, w.Body)
	}

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "gymbro.example")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var resource struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		err := json.Unmarshal(w.Body.Bytes(), &resource)
		if err != nil || resource.Resource != "https://gymbro.example/mcp" || len(resource.AuthorizationServers) != 1 || resource.AuthorizationServers[0] != "https://gymbro.example" {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body)
		}
	}
}

func TestMCPChallenge(t *testing.T) {
	r := oauthRouter(t, newOAuthStoreFake())
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "gymbro.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	want := `Bearer resource_metadata="https://gymbro.example/.well-known/oauth-protected-resource"`
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != want {
		t.Fatalf("got %d %q, want 401 %q", w.Code, w.Header().Get("WWW-Authenticate"), want)
	}
}
