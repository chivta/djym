package server

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gymbro/internal/store"
)

const (
	authCodeTTL     = 10 * time.Minute
	refreshTokenTTL = 90 * 24 * time.Hour

	mcpPath                = "/mcp"
	authServerMetadataPath = "/.well-known/oauth-authorization-server"
	resourceMetadataPath   = "/.well-known/oauth-protected-resource"
	registerPath           = "/oauth/register"
	authorizePath          = "/oauth/authorize"
	tokenPath              = "/oauth/token"

	responseTypeCode     = "code"
	challengeMethodS256  = "S256"
	grantAuthCode        = "authorization_code"
	grantRefreshToken    = "refresh_token"
	tokenTypeBearer      = "Bearer"
	authMethodNone       = "none"
	forwardedProtoHeader = "X-Forwarded-Proto"
	forwardedHostHeader  = "X-Forwarded-Host"
	htmlContentType      = "text/html; charset=utf-8"
	loopbackHostname     = "localhost"
	schemeHTTP           = "http"
	schemeHTTPS          = "https"

	errInvalidRequest         = "invalid_request"
	errInvalidClient          = "invalid_client"
	errInvalidGrant           = "invalid_grant"
	errUnsupportedGrantType   = "unsupported_grant_type"
	errUnsupportedRespType    = "unsupported_response_type"
	errInvalidRedirectURI     = "invalid_redirect_uri"
	errInvalidClientMetadata  = "invalid_client_metadata"
	authorizeWrongPasswordMsg = "Wrong password."
	unnamedClient             = "An unnamed client"

	paramClientID            = "client_id"
	paramRedirectURI         = "redirect_uri"
	paramResponseType        = "response_type"
	paramCodeChallenge       = "code_challenge"
	paramCodeChallengeMethod = "code_challenge_method"
	paramState               = "state"
	paramPassword            = "password"
	paramCode                = "code"
	paramCodeVerifier        = "code_verifier"
	paramGrantType           = "grant_type"
	paramRefreshToken        = "refresh_token"
	paramError               = "error"
)

// codeChallengePattern is an unpadded base64url SHA-256 digest (RFC 7636 S256).
var codeChallengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

var (
	grantTypesSupported    = []string{grantAuthCode, grantRefreshToken}
	responseTypesSupported = []string{responseTypeCode}
)

var authorizePage = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in</title></head>
<body style="font-family: sans-serif; max-width: 20rem; margin: 4rem auto;">
<form method="post" action="{{.Action}}">
<h1>Sign in</h1>
<p>{{.ClientName}} asks for access to your djym data; the sign-in result goes to {{.RedirectHost}}.</p>
{{if .Error}}<p style="color: #b00020">{{.Error}}</p>{{end}}
{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">
{{end}}<input type="password" name="{{.PasswordField}}" placeholder="Password" autofocus required style="width: 100%; padding: 0.5rem; box-sizing: border-box;">
<button type="submit" style="margin-top: 1rem; padding: 0.5rem 1rem;">Continue</button>
</form></body></html>`))

var authorizeErrorPage = template.Must(template.New("authorize-error").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Authorization failed</title></head>
<body style="font-family: sans-serif; max-width: 20rem; margin: 4rem auto;">
<h1>Authorization failed</h1>
<p>{{.}}</p>
</body></html>`))

// Single-user OAuth 2.1 authorization server for MCP clients: dynamic client
// registration, authorization code with S256 PKCE behind the one MCP_PASSWORD,
// and refresh token rotation. The access token is a regular session, so the
// bearer authentication of the API accepts it unchanged.

// baseURL is the public origin the request came in on: Traefik's forwarded
// scheme and host when present, the request's own otherwise.
func baseURL(r *http.Request) string {
	scheme := r.Header.Get(forwardedProtoHeader)
	if scheme == "" {
		scheme = schemeHTTP
		if r.TLS != nil {
			scheme = schemeHTTPS
		}
	}
	host := r.Header.Get(forwardedHostHeader)
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

// mcpChallenge points a client that fails to authenticate at the protected
// resource metadata. The header is set up front because the authentication
// middleware aborts with its 401 before any later code runs.
func mcpChallenge() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("WWW-Authenticate", fmt.Sprintf("Bearer resource_metadata=%q", baseURL(c.Request)+resourceMetadataPath))
	}
}

// registerOAuth mounts the OAuth routes. It runs before authenticate is
// installed: a stale Authorization header must not block the flow.
func (h *handlers) registerOAuth(router *gin.Engine) {
	router.GET(authServerMetadataPath, h.authServerMetadata)
	router.GET(resourceMetadataPath, h.protectedResourceMetadata)
	router.GET(resourceMetadataPath+mcpPath, h.protectedResourceMetadata)
	router.POST(registerPath, h.registerClient)
	router.GET(authorizePath, h.authorizeForm)
	router.POST(authorizePath, h.authorizeSubmit)
	router.POST(tokenPath, h.token)
}

type authServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

func (h *handlers) authServerMetadata(c *gin.Context) {
	base := baseURL(c.Request)
	c.JSON(http.StatusOK, authServerMetadata{
		Issuer:                            base,
		AuthorizationEndpoint:             base + authorizePath,
		TokenEndpoint:                     base + tokenPath,
		RegistrationEndpoint:              base + registerPath,
		ResponseTypesSupported:            responseTypesSupported,
		GrantTypesSupported:               grantTypesSupported,
		CodeChallengeMethodsSupported:     []string{challengeMethodS256},
		TokenEndpointAuthMethodsSupported: []string{authMethodNone},
	})
}

type protectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
}

func (h *handlers) protectedResourceMetadata(c *gin.Context) {
	base := baseURL(c.Request)
	c.JSON(http.StatusOK, protectedResourceMetadata{Resource: base + mcpPath, AuthorizationServers: []string{base}})
}

type oauthErrorResponse struct {
	Error string `json:"error"`
}

func oauthError(c *gin.Context, code string) {
	c.JSON(http.StatusBadRequest, oauthErrorResponse{Error: code})
}

type clientRegistrationRequest struct {
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

type clientRegistrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

// registerClient is RFC 7591 dynamic registration of public clients.
func (h *handlers) registerClient(c *gin.Context) {
	var req clientRegistrationRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		oauthError(c, errInvalidClientMetadata)
		return
	}
	if len(req.RedirectURIs) == 0 {
		oauthError(c, errInvalidRedirectURI)
		return
	}
	for _, uri := range req.RedirectURIs {
		if !validRedirectURI(uri) {
			oauthError(c, errInvalidRedirectURI)
			return
		}
	}

	client, err := h.store.RegisterOAuthClient(c.Request.Context(), req.ClientName, req.RedirectURIs)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusCreated, clientRegistrationResponse{
		ClientID:                client.ID,
		ClientName:              client.Name,
		RedirectURIs:            client.RedirectURIs,
		GrantTypes:              grantTypesSupported,
		ResponseTypes:           responseTypesSupported,
		TokenEndpointAuthMethod: authMethodNone,
	})
}

// validRedirectURI admits https, and http only on a loopback host for native clients.
func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	switch u.Scheme {
	case schemeHTTPS:
		return true
	case schemeHTTP:
		return u.Hostname() == loopbackHostname || net.ParseIP(u.Hostname()).IsLoopback()
	}
	return false
}

type authorizeRequest struct {
	ClientID            string
	RedirectURI         string
	ResponseType        string
	CodeChallenge       string
	CodeChallengeMethod string
	State               string
	Password            string
}

type formField struct {
	Name, Value string
}

func (r authorizeRequest) hiddenFields() []formField {
	return []formField{
		{paramClientID, r.ClientID},
		{paramRedirectURI, r.RedirectURI},
		{paramResponseType, r.ResponseType},
		{paramCodeChallenge, r.CodeChallenge},
		{paramCodeChallengeMethod, r.CodeChallengeMethod},
		{paramState, r.State},
	}
}

func readAuthorizeRequest(get func(string) string) authorizeRequest {
	return authorizeRequest{
		ClientID:            get(paramClientID),
		RedirectURI:         get(paramRedirectURI),
		ResponseType:        get(paramResponseType),
		CodeChallenge:       get(paramCodeChallenge),
		CodeChallengeMethod: get(paramCodeChallengeMethod),
		State:               get(paramState),
	}
}

func (h *handlers) authorizeForm(c *gin.Context) {
	req := readAuthorizeRequest(c.Query)
	client, ok := h.checkAuthorizeRequest(c, req)
	if ok {
		renderAuthorizeForm(c, http.StatusOK, client, req, "")
	}
}

func (h *handlers) authorizeSubmit(c *gin.Context) {
	req := readAuthorizeRequest(c.PostForm)
	req.Password = c.PostForm(paramPassword)
	client, ok := h.checkAuthorizeRequest(c, req)
	if !ok {
		return
	}

	if !secretsEqual(req.Password, h.mcpPassword) {
		renderAuthorizeForm(c, http.StatusUnauthorized, client, req, authorizeWrongPasswordMsg)
		return
	}

	ctx := c.Request.Context()
	userID, err := h.store.ResolveIdentity(ctx, telegramProvider, strconv.FormatInt(h.allowedTelegramUserID, 10))
	if err != nil {
		respondWithError(c, err)
		return
	}
	code, err := h.store.CreateOAuthCode(ctx, store.OAuthGrant{
		ClientID:      req.ClientID,
		RedirectURI:   req.RedirectURI,
		CodeChallenge: req.CodeChallenge,
		UserID:        userID,
	}, authCodeTTL)
	if err != nil {
		respondWithError(c, err)
		return
	}
	redirectToClient(c, req, url.Values{paramCode: {code}})
}

// checkAuthorizeRequest answers the request itself when it is invalid and
// otherwise returns the client so the caller may continue. A problem with the client or its
// redirect_uri shows an error page: that address is not trusted to receive
// anything. Any other problem is sent back to the verified redirect_uri.
func (h *handlers) checkAuthorizeRequest(c *gin.Context, req authorizeRequest) (store.OAuthClient, bool) {
	client, err := h.store.OAuthClient(c.Request.Context(), req.ClientID)
	if errors.Is(err, store.ErrOAuthUnknownClient) {
		renderPage(c, http.StatusBadRequest, authorizeErrorPage, "Unknown client.")
		return client, false
	}
	if err != nil {
		respondWithError(c, err)
		return client, false
	}
	if !slices.Contains(client.RedirectURIs, req.RedirectURI) {
		renderPage(c, http.StatusBadRequest, authorizeErrorPage, "The redirect address is not registered for this client.")
		return client, false
	}

	switch {
	case req.ResponseType != responseTypeCode:
		redirectToClient(c, req, url.Values{paramError: {errUnsupportedRespType}})
	case req.CodeChallengeMethod != challengeMethodS256 || !codeChallengePattern.MatchString(req.CodeChallenge):
		redirectToClient(c, req, url.Values{paramError: {errInvalidRequest}})
	default:
		return client, true
	}
	return client, false
}

// redirectToClient sends the browser to the already verified redirect_uri with
// params and the original state.
func redirectToClient(c *gin.Context, req authorizeRequest, params url.Values) {
	target, _ := url.Parse(req.RedirectURI)
	query := target.Query()
	for name, values := range params {
		query[name] = values
	}
	if req.State != "" {
		query.Set(paramState, req.State)
	}
	target.RawQuery = query.Encode()
	c.Redirect(http.StatusFound, target.String())
}

// renderAuthorizeForm names the client and where the code will go, so a
// phishing link registered by someone else is recognizable before signing in.
func renderAuthorizeForm(c *gin.Context, status int, client store.OAuthClient, req authorizeRequest, message string) {
	name := client.Name
	if name == "" {
		name = unnamedClient
	}
	target, _ := url.Parse(req.RedirectURI)
	renderPage(c, status, authorizePage, struct {
		Action        string
		ClientName    string
		RedirectHost  string
		Error         string
		PasswordField string
		Fields        []formField
	}{authorizePath, name, target.Host, message, paramPassword, req.hiddenFields()})
}

// renderPage writes an HTML page that must not be framed or cached.
func renderPage(c *gin.Context, status int, page *template.Template, data any) {
	var body bytes.Buffer
	err := page.Execute(&body, data)
	if err != nil {
		respondWithError(c, fmt.Errorf("render page: %w", err))
		return
	}
	c.Header("X-Frame-Options", "DENY")
	c.Header("Content-Security-Policy", "frame-ancestors 'none'")
	c.Header("Cache-Control", "no-store")
	c.Data(status, htmlContentType, body.Bytes())
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// token is the form-encoded token endpoint (RFC 6749 section 3.2).
func (h *handlers) token(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	switch c.PostForm(paramGrantType) {
	case grantAuthCode:
		h.exchangeCode(c)
	case grantRefreshToken:
		h.exchangeRefreshToken(c)
	case "":
		oauthError(c, errInvalidRequest)
	default:
		oauthError(c, errUnsupportedGrantType)
	}
}

func (h *handlers) exchangeCode(c *gin.Context) {
	clientID, redirectURI := c.PostForm(paramClientID), c.PostForm(paramRedirectURI)
	code, verifier := c.PostForm(paramCode), c.PostForm(paramCodeVerifier)
	if clientID == "" || redirectURI == "" || code == "" || verifier == "" {
		oauthError(c, errInvalidRequest)
		return
	}

	ctx := c.Request.Context()
	if !h.knownClient(c, clientID) {
		return
	}
	// The code is spent even when the checks below fail, so a guess gets one try.
	grant, err := h.store.ConsumeOAuthCode(ctx, code)
	if errors.Is(err, store.ErrOAuthInvalidGrant) {
		oauthError(c, errInvalidGrant)
		return
	}
	if err != nil {
		respondWithError(c, err)
		return
	}
	if grant.ClientID != clientID || grant.RedirectURI != redirectURI || !pkceMatches(verifier, grant.CodeChallenge) {
		oauthError(c, errInvalidGrant)
		return
	}

	tokens, err := h.store.IssueOAuthTokens(ctx, grant.UserID, clientID, sessionTTL, refreshTokenTTL)
	if err != nil {
		respondWithError(c, err)
		return
	}
	respondTokens(c, tokens)
}

func (h *handlers) exchangeRefreshToken(c *gin.Context) {
	clientID, refresh := c.PostForm(paramClientID), c.PostForm(paramRefreshToken)
	if clientID == "" || refresh == "" {
		oauthError(c, errInvalidRequest)
		return
	}
	if !h.knownClient(c, clientID) {
		return
	}

	tokens, err := h.store.RotateOAuthRefreshToken(c.Request.Context(), refresh, clientID, sessionTTL, refreshTokenTTL)
	if errors.Is(err, store.ErrOAuthInvalidGrant) {
		oauthError(c, errInvalidGrant)
		return
	}
	if err != nil {
		respondWithError(c, err)
		return
	}
	respondTokens(c, tokens)
}

// knownClient answers invalid_client itself when clientID is not registered.
func (h *handlers) knownClient(c *gin.Context, clientID string) bool {
	_, err := h.store.OAuthClient(c.Request.Context(), clientID)
	if errors.Is(err, store.ErrOAuthUnknownClient) {
		oauthError(c, errInvalidClient)
		return false
	}
	if err != nil {
		respondWithError(c, err)
		return false
	}
	return true
}

func respondTokens(c *gin.Context, tokens store.OAuthTokens) {
	c.JSON(http.StatusOK, tokenResponse{
		AccessToken:  tokens.Session.Token,
		TokenType:    tokenTypeBearer,
		ExpiresIn:    int(sessionTTL.Seconds()),
		RefreshToken: tokens.RefreshToken,
	})
}

// pkceMatches checks an S256 code_verifier against the stored code_challenge.
func pkceMatches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}
