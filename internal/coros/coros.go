// Package coros reads a user's activities from COROS through its MCP server (docs/sources.md): OAuth to sign the user in, then three of the server's tools, one to list activities, one to hand over their FIT files and one for COROS's own figures on each.
package coros

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"gitea.deepak.science/deepak/taiga/internal/metrics"
)

const (
	// Kind names this source in the database and the API.
	Kind = "coros"
	// DefaultEndpoint sends each account on to its region's server.
	DefaultEndpoint = "https://mcp.coros.com/mcp"

	// The server's tools also write to the account (training plans, scheduled workouts); these three reads are the only ones this package may call.
	toolList     = "querySportRecords"
	toolFileURLs = "queryActivityFitFileDownloadUrls"
	toolDetail   = "queryActivitySummary"

	// More than a window should ever hold; a full page means some were left out.
	listLimit = 200
	// The most files the file tool gives for one call; it gives 5 unless asked.
	fileLimit = 10
	// The size an upload may be.
	maxFileBytes = 32 << 20
	timeout      = 30 * time.Second
)

var (
	// ErrAuthorization means COROS no longer honours the connection's tokens; the user has to connect again.
	ErrAuthorization = errors.New("COROS no longer accepts this connection; connect it again")
	// ErrDailyLimit means COROS has handed over all the files it will today.
	ErrDailyLimit = errors.New("COROS's daily limit on FIT files is used up")
	// ErrInProgress means the activity hasn't finished, so it has no file yet.
	ErrInProgress = errors.New("the activity is still in progress")
	// ErrNoDetail means COROS answered that it has no figures to give for an activity, which says nothing about the next one.
	ErrNoDetail = errors.New("COROS couldn't describe the activity")
	// ErrUnexpectedReply means a tool answered in words this package can't read: its replies are prose, so this is what a change of wording looks like.
	ErrUnexpectedReply = errors.New("COROS answered in a form taiga doesn't know how to read")
	// ErrToolMissing means the server's tools/list no longer has one of the three tools taiga calls: COROS renamed or dropped it, and nothing changes until this package is taught its replacement.
	ErrToolMissing = errors.New("COROS no longer offers a tool taiga calls")
	// ErrTooMany means a list came back full, so there may be more than it holds: ask for a shorter window.
	ErrTooMany = errors.New("COROS listed as many activities as it was asked for, so there may be more")
)

// SpentError is a failure after COROS had issued file links, which is when its daily limit counts them.
type SpentError struct {
	Files int
	Err   error
}

func (e *SpentError) Error() string { return e.Err.Error() }
func (e *SpentError) Unwrap() error { return e.Err }

// Service talks to one COROS MCP endpoint on behalf of this deployment.
type Service struct {
	endpoint    string
	redirectURL string
	http        *http.Client

	// The last input schema hash seen for each of the three tools, to log when COROS changes one.
	schemaMu sync.Mutex
	schemas  map[string]string
}

// tools are the three tools taiga calls and what each is for; Open fails without the first two.
var tools = []struct{ name, use string }{
	{toolList, "list activities"},
	{toolFileURLs, "fetch FIT files"},
	{toolDetail, "read COROS's figures"},
}

// New returns a service for the MCP server at endpoint (empty for COROS's own); redirectURL is where COROS sends the browser back after sign-in.
func New(endpoint, redirectURL string) *Service {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	s := &Service{endpoint: endpoint, redirectURL: redirectURL}
	s.http = &http.Client{Timeout: timeout, CheckRedirect: s.checkRedirect, Transport: metrics.Transport("coros", nil)}
	return s
}

const maxRedirects = 10

// checkRedirect holds every hop of a redirect to checkURL: Go replays a POST on a 307 or 308, and these requests carry refresh tokens.
func (s *Service) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	return s.checkURL(req.URL.String())
}

// withinOrigin keeps a signed-in client from following a redirect off the server it signed in to: its transport puts the token on every request, wherever that goes.
func withinOrigin(resource string) func(*http.Request, []*http.Request) error {
	home, err := url.Parse(resource)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		if err != nil || req.URL.Scheme != home.Scheme || req.URL.Host != home.Host {
			return fmt.Errorf("COROS sent a signed-in request on to another address (%s), which isn't followed", req.URL.Host)
		}
		return nil
	}
}

// RedirectURL is the callback registered with COROS.
func (s *Service) RedirectURL() string { return s.redirectURL }

// Client is this deployment as COROS knows it, with the addresses of the server it's registered at.
type Client struct {
	// Resource is the MCP address to call, which is the region's and not always the one configured.
	Resource      string `json:"resource"`
	Issuer        string `json:"issuer"`
	AuthURL       string `json:"auth_url"`
	TokenURL      string `json:"token_url"`
	RevocationURL string `json:"revocation_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	// Where Register signs up; only Discover sets it.
	RegistrationURL string `json:"-"`
}

// Discover follows the endpoint's metadata to where users sign in, leaving ClientID empty for Register to fill.
func (s *Service) Discover(ctx context.Context) (*Client, error) {
	metadataURL, err := s.resourceMetadataURL(ctx)
	if err != nil {
		return nil, err
	}
	// Not oauthex's fetch: that insists the resource is the address asked, and mcp.coros.com answers for its regional servers.
	var resource struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := s.getJSON(ctx, metadataURL, &resource); err != nil {
		return nil, fmt.Errorf("reading the resource metadata: %w", err)
	}
	if resource.Resource == "" || len(resource.AuthorizationServers) == 0 {
		return nil, errors.New("the resource metadata names no resource or authorization server")
	}
	issuer := resource.AuthorizationServers[0]
	for _, u := range []string{resource.Resource, issuer} {
		if err := s.checkURL(u); err != nil {
			return nil, err
		}
	}
	meta, err := oauthex.GetAuthServerMeta(ctx, strings.TrimSuffix(issuer, "/")+"/.well-known/oauth-authorization-server", issuer, s.http)
	if err != nil {
		return nil, fmt.Errorf("reading the authorization server metadata: %w", err)
	}
	if meta == nil {
		return nil, errors.New("the authorization server publishes no metadata")
	}
	if meta.RegistrationEndpoint == "" {
		return nil, errors.New("the authorization server doesn't register clients")
	}
	client := &Client{
		Resource:      resource.Resource,
		Issuer:        meta.Issuer,
		AuthURL:       meta.AuthorizationEndpoint,
		TokenURL:      meta.TokenEndpoint,
		RevocationURL: meta.RevocationEndpoint,

		RegistrationURL: meta.RegistrationEndpoint,
	}
	return client, s.checkEndpoints(client)
}

// checkEndpoints applies checkURL to every address the metadata gave: each is sent a code, a token or the registration.
func (s *Service) checkEndpoints(c *Client) error {
	for _, u := range []string{c.AuthURL, c.TokenURL, c.RevocationURL, c.RegistrationURL} {
		if u == "" {
			continue
		}
		if err := s.checkURL(u); err != nil {
			return err
		}
	}
	return nil
}

// resourceMetadataURL asks the endpoint without a token, which it answers with where its metadata is.
func (s *Service) resourceMetadataURL(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("reaching the COROS server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if challenges, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate")); err == nil {
		for _, c := range challenges {
			if u := c.Params["resource_metadata"]; u != "" {
				return u, s.checkURL(u)
			}
		}
	}
	// A server that doesn't say gets asked at the well-known place for its path.
	u, err := url.Parse(s.endpoint)
	if err != nil {
		return "", err
	}
	u.Path = "/.well-known/oauth-protected-resource" + u.Path
	return u.String(), nil
}

// checkURL keeps metadata from sending tokens anywhere less protected than the endpoint itself.
func (s *Service) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("the COROS server named an address that isn't one: %w", err)
	}
	if u.Scheme != "https" && !strings.HasPrefix(s.endpoint, "http://") {
		return fmt.Errorf("the COROS server named an address that isn't https (%s)", u.Host)
	}
	return nil
}

func (s *Service) getJSON(ctx context.Context, address string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into)
}

// Register makes this deployment a client of the server Discover found, and fills in the credentials it's given.
func (s *Service) Register(ctx context.Context, c *Client) error {

	resp, err := oauthex.RegisterClient(ctx, c.RegistrationURL, &oauthex.ClientRegistrationMetadata{
		RedirectURIs: []string{s.redirectURL},
		ClientName:   "taiga",
		GrantTypes:   []string{"authorization_code", "refresh_token"},
		// Asked for, since some servers give a client without a secret no refresh token. COROS registers one without regardless, and refreshes it anyway.
		TokenEndpointAuthMethod: "client_secret_basic",
		ResponseTypes:           []string{"code"},
		Scope:                   strings.Join(scopes, " "),
	}, s.http)
	if err != nil {
		return fmt.Errorf("registering with COROS: %w", err)
	}
	c.ClientID, c.ClientSecret = resp.ClientID, resp.ClientSecret
	return nil
}

// offline_access is what gets a refresh token; mcp.tools covers every tool, there being no narrower scope.
var scopes = []string{"mcp.tools", "offline_access"}

func (s *Service) oauth(c *Client) *oauth2.Config {
	style := oauth2.AuthStyleInHeader
	if c.ClientSecret == "" {
		style = oauth2.AuthStyleInParams
	}
	return &oauth2.Config{
		ClientID:     c.ClientID,
		ClientSecret: c.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: c.AuthURL, TokenURL: c.TokenURL, AuthStyle: style},
		RedirectURL:  s.redirectURL,
		Scopes:       scopes,
	}
}

// AuthCodeURL is where to send the browser to sign in; verifier is the PKCE secret Exchange will need.
func (s *Service) AuthCodeURL(c *Client, state, verifier string) string {
	return s.oauth(c).AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("resource", c.Resource))
}

// Exchange turns the code COROS sent back into tokens.
func (s *Service) Exchange(ctx context.Context, c *Client, code, verifier string) (*oauth2.Token, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, s.http)
	token, err := s.oauth(c).Exchange(ctx, code, oauth2.VerifierOption(verifier), oauth2.SetAuthURLParam("resource", c.Resource))
	if err != nil {
		return nil, fmt.Errorf("exchanging the code: %w", err)
	}
	if token.RefreshToken == "" {
		return nil, errors.New("COROS gave no refresh token, so the connection would lapse with its first token")
	}
	return token, nil
}

// Revoke ends the grant at COROS, as far as it can: the refresh token goes, and the access tokens with it if the server works that way.
func (s *Service) Revoke(ctx context.Context, c *Client, token *oauth2.Token) error {
	if c.RevocationURL == "" || token.RefreshToken == "" {
		return nil
	}
	// Checked here too: a registration stored before Discover checked it is still used.
	if err := s.checkURL(c.RevocationURL); err != nil {
		return err
	}
	form := url.Values{"token": {token.RefreshToken}, "token_type_hint": {"refresh_token"}}
	if c.ClientSecret == "" {
		form.Set("client_id", c.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.RevocationURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.ClientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(c.ClientSecret))
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoking at COROS: status %d", resp.StatusCode)
	}
	return nil
}

// Session is one signed-in conversation with the server.
type Session struct {
	mcp     *mcp.ClientSession
	tokens  oauth2.TokenSource
	refused *refusals
	// For the files, which are fetched from links that need no token and must not be sent one.
	plain    *http.Client
	insecure bool
	// An ErrToolMissing when tools/list had no detail tool: Detail returns it rather than call a tool that isn't there.
	detailMissing error
}

// Refresh returns the connection's tokens, new ones if the access token has run out.
// A refresh token works once, so new ones are for saving before anything else is tried with them.
func (s *Service) Refresh(ctx context.Context, c *Client, token *oauth2.Token) (*oauth2.Token, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, s.http)
	fresh, err := oauth2.ReuseTokenSource(token, s.refresher(ctx, c, token)).Token()
	if err != nil {
		return nil, (&refusals{}).authError(fmt.Errorf("refreshing the COROS tokens: %w", err))
	}
	return fresh, nil
}

// refresher asks COROS for new tokens each time it's called, counting each attempt; wrapped in oauth2.ReuseTokenSource, it's called only once the access token has run out.
// It starts from the refresh token alone, so its own first call refreshes rather than handing back the access token it was given.
func (s *Service) refresher(ctx context.Context, c *Client, token *oauth2.Token) oauth2.TokenSource {
	return countedRefresh{s.oauth(c).TokenSource(ctx, &oauth2.Token{RefreshToken: token.RefreshToken})}
}

type countedRefresh struct{ base oauth2.TokenSource }

func (r countedRefresh) Token() (*oauth2.Token, error) {
	t, err := r.base.Token()
	outcome := "refreshed"
	if err != nil {
		outcome = "failed"
	}
	metrics.TokenRefresh(Kind, outcome)
	return t, err
}

// Open signs in to the server with the connection's tokens, refreshing them if they've run out: call Refresh first, since a refresh made here is lost if connecting then fails.
// The tokens may be new afterwards: save what Token returns.
func (s *Service) Open(ctx context.Context, c *Client, token *oauth2.Token) (*Session, error) {
	refreshCtx := context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, s.http)
	source := oauth2.ReuseTokenSource(token, s.refresher(refreshCtx, c, token))
	refused := &refusals{base: &oauth2.Transport{Source: source, Base: s.http.Transport}}
	authed := &http.Client{Timeout: timeout, Transport: refused, CheckRedirect: withinOrigin(c.Resource)}

	client := mcp.NewClient(&mcp.Implementation{Name: "taiga", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   c.Resource,
		HTTPClient: authed,
		// Nothing here listens for what the server might say unasked.
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, refused.authError(fmt.Errorf("connecting to COROS: %w", err))
	}
	missing, err := s.checkTools(ctx, session)
	if err == nil {
		err = errors.Join(missing[toolList], missing[toolFileURLs])
	}
	if err != nil {
		_ = session.Close()
		return nil, refused.authError(err)
	}
	return &Session{mcp: session, tokens: source, refused: refused, plain: s.http, insecure: strings.HasPrefix(s.endpoint, "http://"), detailMissing: missing[toolDetail]}, nil
}

// checkTools reads the server's tools/list and returns, for each of the three tools taiga calls that it no longer has, an ErrToolMissing naming it, so a renamed tool says so before anything is called instead of as an "Unknown tool" partway through.
// Open fails on a missing list or file tool; a missing detail tool costs only COROS's figures, as any failure of that tool does, so Detail returns it.
// Each answer sets taiga_source_tool_available, and an input schema hashing differently from the last one seen logs a line, the record of when COROS changed it.
func (s *Service) checkTools(ctx context.Context, session *mcp.ClientSession) (map[string]error, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	offered := map[string]*mcp.Tool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("listing COROS's tools: %w", err)
		}
		offered[tool.Name] = tool
	}
	missing := map[string]error{}
	for _, t := range tools {
		tool, ok := offered[t.name]
		metrics.SourceToolAvailable(Kind, t.name, ok)
		if !ok {
			missing[t.name] = fmt.Errorf("COROS's tools no longer include %s, which taiga calls to %s: %w", t.name, t.use, ErrToolMissing)
			continue
		}
		s.noteSchema(t.name, tool.InputSchema)
	}
	return missing, nil
}

// noteSchema logs the tool's input schema hash when it's the first seen since the process started, or differs from the last.
func (s *Service) noteSchema(name string, schema any) {
	hash := schemaHash(schema)
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	last, seen := s.schemas[name]
	if seen && last == hash {
		return
	}
	if s.schemas == nil {
		s.schemas = map[string]string{}
	}
	s.schemas[name] = hash
	if seen {
		log.Printf("coros: the input schema of %s changed: hash %s, was %s", name, hash, last)
	} else {
		log.Printf("coros: the input schema of %s hashes to %s", name, hash)
	}
}

// schemaHash is a short SHA-256 of the schema as JSON; encoding/json sorts map keys, so the same schema always hashes the same.
func schemaHash(schema any) string {
	body, err := json.Marshal(schema)
	if err != nil {
		body = fmt.Appendf(nil, "%v", schema)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])[:12]
}

// Token is the connection's tokens as they are now.
func (s *Session) Token() (*oauth2.Token, error) {
	token, err := s.tokens.Token()
	return token, s.refused.authError(err)
}

func (s *Session) Close() { _ = s.mcp.Close() }

// call runs one of the three tools and returns what it said.
func (s *Session) call(ctx context.Context, tool string, args map[string]any) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := s.mcp.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", false, s.refused.authError(fmt.Errorf("calling %s: %w", tool, err))
	}
	var text strings.Builder
	for _, content := range result.Content {
		if t, ok := content.(*mcp.TextContent); ok {
			text.WriteString(t.Text)
		}
	}
	return unquote(text.String()), result.IsError, nil
}

// unquote undoes a reply sent as a JSON string, quotes and escapes included, which is how COROS sends the list (and not the file links).
func unquote(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, `"`) {
		var inner string
		if json.Unmarshal([]byte(trimmed), &inner) == nil {
			return inner
		}
	}
	return text
}

// List returns the activities starting between from and to, oldest first.
// COROS takes whole days in the account's timezone, which isn't known here, so it's asked for a day more at each end and the answer is cut to the window.
func (s *Session) List(ctx context.Context, from, to time.Time) ([]Activity, error) {
	text, failed, err := s.call(ctx, toolList, map[string]any{
		"startDate": from.UTC().AddDate(0, 0, -1).Format("20060102"),
		"endDate":   to.UTC().AddDate(0, 0, 1).Format("20060102"),
		"limit":     listLimit,
	})
	if err != nil {
		return nil, err
	}
	if failed {
		return nil, fmt.Errorf("COROS couldn't list activities: %s", brief(text))
	}
	all, err := parseActivities(text)
	if err != nil {
		return nil, err
	}
	if len(all) >= listLimit {
		return nil, fmt.Errorf("%w (%d)", ErrTooMany, len(all))
	}
	var within []Activity
	for _, a := range all {
		// One that states no start is kept: better dealt with twice than never.
		if a.Start.IsZero() || (!a.Start.Before(from) && !a.Start.After(to)) {
			within = append(within, a)
		}
	}
	return within, nil
}

// Files downloads the activity's FIT files: one, except for an activity recorded in parts.
// Each counts against COROS's daily limit, whether or not it was fetched before.
func (s *Session) Files(ctx context.Context, a Activity) ([][]byte, error) {
	text, failed, err := s.call(ctx, toolFileURLs, map[string]any{"labelId": a.ID, "sportType": a.SportType, "limit": fileLimit})
	if err != nil {
		return nil, err
	}
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "still in progress"):
		return nil, ErrInProgress
	// Only a refusal mentions the limit; a reply with links doesn't.
	case strings.Contains(lower, "limit") && len(fileURLs(text)) == 0:
		return nil, ErrDailyLimit
	case failed:
		return nil, fmt.Errorf("COROS couldn't give the file for activity %s: %s", a.ID, brief(text))
	}
	links := fileURLs(text)
	if len(links) == 0 {
		return nil, fmt.Errorf("%w: no download link for activity %s in %s", ErrUnexpectedReply, a.ID, brief(text))
	}
	// Imported all the same: failing would hold every later activity behind one that can never be had whole.
	if len(links) >= fileLimit {
		log.Printf("coros: activity %s came with %d files, as many as one call gives, so it may have more", a.ID, len(links))
	}
	var files [][]byte
	for _, link := range links {
		content, err := s.download(ctx, link)
		if err != nil {
			return nil, &SpentError{Files: len(links), Err: fmt.Errorf("downloading the file for activity %s: %w", a.ID, err)}
		}
		files = append(files, content)
	}
	return files, nil
}

// download fetches a file link. The link works for anyone who has it, so it's kept out of every error and log.
func (s *Session) download(ctx context.Context, link string) ([]byte, error) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && !s.insecure) {
		return nil, errors.New("the link isn't an https address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errors.New("the link isn't an address")
	}
	resp, err := s.plain.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	content, err := io.ReadAll(io.LimitReader(resp.Body, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxFileBytes {
		return nil, errors.New("the file is larger than an upload may be")
	}
	return content, nil
}

// brief is a reply cut short enough to put in an error, and quoted: the admin's views (models.redacted) drop quoted spans, so whatever COROS said about an account never reaches them.
func brief(text string) string {
	text = strings.ToValidUTF8(strings.Join(strings.Fields(linkPattern.ReplaceAllString(text, "[link]")), " "), "?")
	if len(text) > 200 {
		// Not through the middle of a character: PostgreSQL turns away text that isn't UTF-8, and this is stored as the sync's error.
		cut := 200
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "…"
	}
	return strconv.Quote(text)
}

// refusals notes when the server answers 401, which the MCP client reports only as text.
type refusals struct {
	base http.RoundTripper
	seen atomic.Bool
}

func (r *refusals) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		r.seen.Store(true)
	}
	return resp, err
}

// authError marks err as ErrAuthorization when the grant is gone (a refresh the server won't honour, or a token it refused), as opposed to COROS being unreachable.
func (r *refusals) authError(err error) error {
	if err == nil {
		return nil
	}
	var retrieve *oauth2.RetrieveError
	if errors.As(err, &retrieve) && (retrieve.ErrorCode == "invalid_grant" || retrieve.ErrorCode == "invalid_client") {
		return fmt.Errorf("%w (%s)", ErrAuthorization, retrieve.ErrorCode)
	}
	if r.seen.Load() {
		return fmt.Errorf("%w (the server refused its token)", ErrAuthorization)
	}
	return err
}
