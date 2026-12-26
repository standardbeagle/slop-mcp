//go:build mcp_go_client_oauth

// Package auth handles OAuth authentication for MCP servers.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// tokenHTTPClient bounds token-endpoint requests. Requests carry a context, but
// in serve mode that context is the tool-call context, which may lack a
// deadline; a client timeout guarantees a hung authorization server cannot
// block an auth_mcp call (or a connect-time refresh) indefinitely.
var tokenHTTPClient = &http.Client{Timeout: 30 * time.Second}

// wellKnownURL derives a metadata discovery URL by inserting the given
// well-known path prefix ahead of the base URL's existing path, per the
// "well-known URI" conventions of RFC 9728 (protected resource) and RFC 8414
// (authorization server). For example, a base of "https://host/mcp" with
// prefix "/.well-known/oauth-protected-resource" yields
// "https://host/.well-known/oauth-protected-resource/mcp".
// Query and fragment components of the base URL are dropped: well-known
// metadata URLs are derived from the identifier's authority and path only.
func wellKnownURL(baseURL, wellKnownPath string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	joined := path.Join(wellKnownPath, u.Path)
	// path.Join strips trailing slashes; preserve one if the base path had it.
	if strings.HasSuffix(u.Path, "/") && !strings.HasSuffix(joined, "/") {
		joined += "/"
	}
	u.Path = joined
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), nil
}

// authServerMetaURLs returns candidate metadata discovery URLs for an issuer,
// in priority order:
//  1. RFC 8414 path-insert form for oauth-authorization-server
//  2. path-insert form for openid-configuration
//  3. OIDC Discovery path-appended form (<issuer>/.well-known/openid-configuration),
//     the standard location for path-bearing issuers such as Keycloak realms.
//
// When the issuer has no path, the appended form equals the insert form and is
// deduplicated.
func authServerMetaURLs(issuer string) ([]string, error) {
	var urls []string
	for _, wk := range []string{"/.well-known/oauth-authorization-server", "/.well-known/openid-configuration"} {
		u, err := wellKnownURL(issuer, wk)
		if err != nil {
			return nil, err
		}
		urls = append(urls, u)
	}

	// Path-appended OIDC form.
	u, err := url.Parse(issuer)
	if err != nil {
		return nil, err
	}
	u.Path = path.Join(u.Path, "/.well-known/openid-configuration")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	u.RawFragment = ""
	appended := u.String()

	for _, existing := range urls {
		if existing == appended {
			return urls, nil
		}
	}
	return append(urls, appended), nil
}

// protectedResource returns the server's protected resource metadata (RFC 9728),
// from the well-known URL for its path or else from the one for its origin; the
// MCP specification has clients try both. A server without any follows the first
// version of the specification, in which its origin is the authorization server.
//
// Only a server that says it has no metadata is taken to have none. Any other
// failure ends the login: going on could sign the user in somewhere else than the
// metadata says. problems lists what was not there, for the error of a login that
// fails later.
func (f *OAuthFlow) protectedResource(ctx context.Context) (prm *oauthex.ProtectedResourceMetadata, problems []string, err error) {
	server, err := url.Parse(f.ServerURL)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid server URL: %w", err)
	}
	origin := (&url.URL{Scheme: server.Scheme, Host: server.Host}).String()

	resources := []string{f.ServerURL}
	if f.ServerURL != origin {
		resources = append(resources, origin)
	}
	for _, resource := range resources {
		prmURL, err := wellKnownURL(resource, "/.well-known/oauth-protected-resource")
		if err != nil {
			return nil, nil, fmt.Errorf("invalid server URL: %w", err)
		}
		var answer metadataAnswer
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, prmURL, resource, answer.client())
		if err != nil {
			if answer.isAbsent() {
				problems = append(problems, err.Error())
				continue
			}
			return nil, nil, fmt.Errorf("failed to get protected resource metadata: %s%w", tried(problems), err)
		}
		if len(prm.AuthorizationServers) == 0 {
			return nil, nil, fmt.Errorf("%sno authorization servers found in the metadata at %s", tried(problems), prmURL)
		}
		return prm, problems, nil
	}
	return &oauthex.ProtectedResourceMetadata{
		Resource:             f.ServerURL,
		AuthorizationServers: []string{origin},
	}, problems, nil
}

// tried renders earlier attempts as the start of an error message.
func tried(problems []string) string {
	if len(problems) == 0 {
		return ""
	}
	return strings.Join(problems, "; ") + "; "
}

// metadataAnswer keeps what a server answered to a metadata request; the SDK's
// error does not tell "there is none" from other failures.
type metadataAnswer struct {
	status      int
	contentType string
}

func (a *metadataAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	*a = metadataAnswer{}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		a.status, a.contentType = resp.StatusCode, resp.Header.Get("Content-Type")
	}
	return resp, err
}

func (a *metadataAnswer) client() *http.Client {
	return &http.Client{Transport: a, Timeout: tokenHTTPClient.Timeout}
}

// isAbsent reports whether the answer means that there is no metadata: a client
// error other than "ask again later", or the web page that some sites answer
// every unknown path with. 401 and 403 count, as servers that protect every path
// give them for one that does not exist.
func (a *metadataAnswer) isAbsent() bool {
	if a.status == http.StatusTooManyRequests || a.status == http.StatusRequestTimeout {
		return false
	}
	return a.status >= 400 && a.status < 500 ||
		a.status == http.StatusOK && strings.HasPrefix(a.contentType, "text/html")
}

// DiscoverAndAuth discovers OAuth configuration and initiates the auth flow.
func (f *OAuthFlow) DiscoverAndAuth(ctx context.Context) (*AuthResult, error) {
	// Step 1: Find out who authorizes access to the server.
	prm, problems, err := f.protectedResource(ctx)
	if err != nil {
		return nil, err
	}

	// Step 2: Get authorization server metadata.
	// Derive well-known metadata URLs from the issuer (auth server) URL; see
	// authServerMetaURLs for the candidate order. GetAuthServerMeta returns
	// (nil, nil) on a 4xx response, so a nil result means "not found here"
	// rather than a hard error.
	authServerURL := prm.AuthorizationServers[0]
	asmURLs, err := authServerMetaURLs(authServerURL)
	if err != nil {
		return nil, fmt.Errorf("invalid authorization server URL: %w", err)
	}
	var asm *oauthex.AuthServerMeta
	var asmErrs []string
	for _, asmURL := range asmURLs {
		asm, err = oauthex.GetAuthServerMeta(ctx, asmURL, authServerURL, nil)
		if err != nil {
			asmErrs = append(asmErrs, fmt.Sprintf("%s: %v", asmURL, err))
			asm = nil
			continue
		}
		if asm != nil {
			break
		}
		asmErrs = append(asmErrs, fmt.Sprintf("%s: not found", asmURL))
	}
	if asm == nil {
		return nil, fmt.Errorf("failed to get auth server metadata for %s: %s", authServerURL, strings.Join(append(problems, asmErrs...), "; "))
	}

	if asm.RegistrationEndpoint == "" {
		return nil, fmt.Errorf("server does not support dynamic client registration; manual registration required")
	}

	// Step 3: Start local callback server first so the actual redirect URI
	// (with the real bound port) can be used during client registration.
	callbackURL, codeChan, shutdown, err := f.startCallbackServer()
	if err != nil {
		return nil, fmt.Errorf("failed to start callback server: %w", err)
	}
	defer shutdown()

	// Step 4: Dynamic client registration with the actual redirect URI.
	regResp, err := f.registerClient(ctx, asm.RegistrationEndpoint, callbackURL)
	if err != nil {
		return nil, fmt.Errorf("failed to register client: %w", err)
	}
	clientID := regResp.ClientID
	clientSecret := regResp.ClientSecret

	// Step 5: Generate PKCE verifier and challenge
	verifier, challenge, err := generatePKCE()
	if err != nil {
		return nil, fmt.Errorf("failed to generate PKCE: %w", err)
	}

	// Step 6: Build authorization URL
	state, err := generateState()
	if err != nil {
		return nil, err
	}
	authURL, err := buildAuthURL(asm.AuthorizationEndpoint, clientID, callbackURL, prm.Resource, state, challenge, prm.ScopesSupported)
	if err != nil {
		return nil, err
	}

	// Step 7: Open browser
	// The URL is always printed: over SSH or without a desktop the opener starts
	// and then shows nothing, and there is no telling from here.
	// stderr: stdout is reserved for MCP JSON-RPC protocol
	if err := openBrowser(authURL); err != nil {
		fmt.Fprintf(os.Stderr, "Could not open a browser (%v). Open this URL to sign in:\n%s\n", err, authURL)
	} else {
		fmt.Fprintf(os.Stderr, "Opening your browser. If nothing happens, open this URL to sign in:\n%s\n", authURL)
	}

	// Step 8: Wait for callback
	// stderr: stdout is reserved for MCP JSON-RPC protocol
	fmt.Fprintln(os.Stderr, "Waiting for authorization callback...")
	select {
	case code := <-codeChan:
		if code.err != nil {
			return nil, code.err
		}
		if code.state != state {
			return nil, fmt.Errorf("state mismatch")
		}

		// Step 9: Exchange code for token
		token, err := f.exchangeCode(ctx, asm.TokenEndpoint, clientID, clientSecret, code.code, callbackURL, verifier, prm.Resource)
		if err != nil {
			return nil, fmt.Errorf("failed to exchange code: %w", err)
		}

		mcpToken := &MCPToken{
			ServerName:    f.ServerName,
			ServerURL:     f.ServerURL,
			ClientID:      clientID,
			ClientSecret:  clientSecret,
			AccessToken:   token.AccessToken,
			RefreshToken:  token.RefreshToken,
			TokenType:     token.TokenType,
			IssuedAt:      time.Now(),
			ExpiresAt:     token.Expiry,
			TokenEndpoint: asm.TokenEndpoint, // Store for refresh token flow
			Resource:      prm.Resource,
		}

		// Save token
		if err := f.Store.SetToken(mcpToken); err != nil {
			return nil, fmt.Errorf("failed to save token: %w", err)
		}

		return &AuthResult{Token: mcpToken}, nil

	case <-ctx.Done():
		return nil, f.noAnswer(ctx.Err())
	case <-time.After(loginTimeout):
		return nil, f.noAnswer(fmt.Errorf("timed out after %s", loginTimeout))
	}
}

// loginTimeout is how long a login waits for the user.
const loginTimeout = 5 * time.Minute

// noAnswer is the error of a login that ended without an answer from the
// browser. A client that starts slop-mcp rarely shows its stderr, so the user may
// never have seen the URL; a terminal shows it. The name stays out of the command:
// it can hold anything, and the command is there to be pasted into a shell.
func (f *OAuthFlow) noAnswer(why error) error {
	return fmt.Errorf("no answer from the browser for MCP %q (%w). If none opened, run `slop-mcp mcp auth login NAME` with its name "+
		"in a terminal on this machine, which prints the sign-in URL, and then call the MCP again. "+
		"That command only knows MCPs from a config file: add one that was registered in memory with `slop-mcp mcp add` first", f.ServerName, why)
}

func (f *OAuthFlow) registerClient(ctx context.Context, endpoint, redirectURI string) (*oauthex.ClientRegistrationResponse, error) {
	meta := &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{redirectURI},
		ClientName:              "slop-mcp",
		TokenEndpointAuthMethod: "none", // Public client
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
	}
	return oauthex.RegisterClient(ctx, endpoint, meta, nil)
}

type callbackResult struct {
	code  string
	state string
	err   error
}

func (f *OAuthFlow) startCallbackServer() (string, <-chan callbackResult, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, nil, err
	}

	port := listener.Addr().(*net.TCPAddr).Port
	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	codeChan := make(chan callbackResult, 1)

	server := &http.Server{}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}

		code := r.URL.Query().Get("code")
		state := r.URL.Query().Get("state")
		errParam := r.URL.Query().Get("error")

		var res callbackResult
		if errParam != "" {
			errDesc := r.URL.Query().Get("error_description")
			res = callbackResult{err: fmt.Errorf("%s: %s", errParam, errDesc)}
		} else {
			res = callbackResult{code: code, state: state}
		}

		// Non-blocking send: a second callback (e.g. browser retry/refresh)
		// must not block the handler forever while shutdown waits on it.
		select {
		case codeChan <- res:
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!DOCTYPE html>
<html>
<head><title>Already Processed</title></head>
<body>
<h1>Authorization Already Processed</h1>
<p>This authorization response was already handled. You can close this window.</p>
</body>
</html>`)
			return
		}

		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!DOCTYPE html>
<html>
<head><title>Authorization Complete</title></head>
<body>
<h1>Authorization Complete</h1>
<p>You can close this window and return to the terminal.</p>
<script>window.close();</script>
</body>
</html>`)

		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = server.Shutdown(context.Background())
		}()
	})

	go func() { _ = server.Serve(listener) }()
	shutdown := func() { _ = server.Shutdown(context.Background()) }
	return callbackURL, codeChan, shutdown, nil
}

type tokenEndpointResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func decodeTokenEndpointResponse(resp *http.Response, operation string) (*tokenEndpointResponse, error) {
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(string(body))
		if detail != "" {
			return nil, fmt.Errorf("%s failed with status %d: %s", operation, resp.StatusCode, detail)
		}
		return nil, fmt.Errorf("%s failed with status %d", operation, resp.StatusCode)
	}

	var tokenResp tokenEndpointResponse
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return nil, err
	}
	if tokenResp.Error != "" {
		if tokenResp.ErrorDescription != "" {
			return nil, fmt.Errorf("%s failed: %s: %s", operation, tokenResp.Error, tokenResp.ErrorDescription)
		}
		return nil, fmt.Errorf("%s failed: %s", operation, tokenResp.Error)
	}
	if tokenResp.AccessToken == "" {
		return nil, fmt.Errorf("%s failed: missing access_token in token response", operation)
	}

	return &tokenResp, nil
}

func (f *OAuthFlow) exchangeCode(ctx context.Context, tokenEndpoint, clientID, clientSecret, code, redirectURI, verifier, resource string) (*oauth2.Token, error) {
	data := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", tokenEndpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	if clientSecret != "" {
		req.SetBasicAuth(clientID, clientSecret)
	}

	resp, err := tokenHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}

	tokenResp, err := decodeTokenEndpointResponse(resp, "token exchange")
	if err != nil {
		return nil, err
	}

	token := &oauth2.Token{
		AccessToken:  tokenResp.AccessToken,
		TokenType:    tokenResp.TokenType,
		RefreshToken: tokenResp.RefreshToken,
	}
	if tokenResp.ExpiresIn > 0 {
		token.Expiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)
	}
	return token, nil
}

func generatePKCE() (verifier, challenge string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)

	h := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(h[:])
	return verifier, challenge, nil
}

func generateState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// Fail fast like generatePKCE: a time-based fallback is predictable and
		// would defeat the CSRF protection the state parameter exists for.
		return "", fmt.Errorf("failed to generate state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func buildAuthURL(endpoint, clientID, redirectURI, resource, state, challenge string, scopes []string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid authorization endpoint: %w", err)
	}
	v := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {resource},
	}
	if len(scopes) > 0 {
		v.Set("scope", strings.Join(scopes, " "))
	}
	// The endpoint may have a query of its own, which must be kept as it is
	// (RFC 6749, section 3.1).
	if u.RawQuery != "" {
		u.RawQuery += "&"
	}
	u.RawQuery += v.Encode()
	return u.String(), nil
}

func openBrowser(url string) error {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
		args = []string{url}
	case "linux":
		cmd = "xdg-open"
		args = []string{url}
	case "windows":
		cmd = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", url}
	default:
		return fmt.Errorf("unsupported platform")
	}

	opener := exec.Command(cmd, args...)
	if err := opener.Start(); err != nil {
		return err
	}
	go func() { _ = opener.Wait() }() // or it stays behind as a zombie
	return nil
}

// RefreshToken refreshes an expired token.
func RefreshToken(ctx context.Context, token *MCPToken, tokenEndpoint string) (*MCPToken, error) {
	if token.RefreshToken == "" {
		return nil, fmt.Errorf("no refresh token available")
	}

	data := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token.RefreshToken},
		"client_id":     {token.ClientID},
		"resource":      {token.resource()},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", tokenEndpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	if token.ClientSecret != "" {
		req.SetBasicAuth(token.ClientID, token.ClientSecret)
	}

	resp, err := tokenHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}

	tokenResp, err := decodeTokenEndpointResponse(resp, "token refresh")
	if err != nil {
		return nil, err
	}

	newToken := &MCPToken{
		ServerName:    token.ServerName,
		ServerURL:     token.ServerURL,
		ClientID:      token.ClientID,
		ClientSecret:  token.ClientSecret,
		AccessToken:   tokenResp.AccessToken,
		TokenType:     tokenResp.TokenType,
		IssuedAt:      time.Now(),
		Scope:         token.Scope,         // Preserve scope unless the response narrows it
		TokenEndpoint: token.TokenEndpoint, // Preserve token endpoint
		Resource:      token.Resource,
	}
	if tokenResp.Scope != "" {
		newToken.Scope = tokenResp.Scope
	}
	// No expires_in means no known expiry: leave ExpiresAt as the zero time,
	// which IsExpired treats as "never expires" (matches exchangeCode).
	if tokenResp.ExpiresIn > 0 {
		newToken.ExpiresAt = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)
	}
	if tokenResp.RefreshToken != "" {
		newToken.RefreshToken = tokenResp.RefreshToken
	} else {
		newToken.RefreshToken = token.RefreshToken
	}
	return newToken, nil
}
