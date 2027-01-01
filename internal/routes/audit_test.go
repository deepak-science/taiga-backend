package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/audit"
	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/metrics"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
)

// authAttempts reads taiga_auth_attempts_total for one method and outcome.
func authAttempts(t *testing.T, method, outcome string) float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != "taiga_auth_attempts_total" {
			continue
		}
		for _, s := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range s.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["method"] == method && labels["outcome"] == outcome {
				return s.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// assertNoSecrets checks that nothing the clients sent or were given that could identify or sign someone in reached the log.
func assertNoSecrets(t *testing.T, logs *testsupport.Logs, secrets ...string) {
	t.Helper()
	out := logs.String()
	for _, s := range secrets {
		require.NotEmpty(t, s, "a secret to look for")
		assert.NotContains(t, out, s)
	}
}

// assertLine checks what every audit line has: the request's method, its route pattern and the client IP.
func assertLine(t *testing.T, e audit.Event, httpMethod, route string) {
	t.Helper()
	assert.Equal(t, httpMethod, e.HTTPMethod)
	assert.Equal(t, route, e.Route)
	assert.NotEmpty(t, e.ClientIP)
}

func TestAuditPasswordSignIn(t *testing.T) {
	srv, m, toker := newAdminAPI(t)
	root := newUserClient(t, srv, m, toker, "root@example.com")
	_, err := m.SetAdmin(t.Context(), "root@example.com", true)
	require.NoError(t, err)
	anon := &apiClient{t: t, srv: srv}
	logs := testsupport.CaptureLogs(t)
	trail := testsupport.CaptureAudit(t)
	failures, successes, denials := authAttempts(t, audit.Password, audit.Failure), authAttempts(t, audit.Password, audit.Success), authAttempts(t, audit.Password, audit.Denied)

	status, body := anon.postJSON("/auth/register", `{"email":"new@example.com","display_name":"New Person","password":"password123"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	status, _ = anon.postJSON("/auth/tokens", `{"email":"new@example.com","password":"wrong-guess"}`)
	require.Equal(t, http.StatusUnauthorized, status)
	status, _ = anon.postJSON("/auth/tokens", `{"email":"nobody@example.com","password":"wrong-guess"}`)
	require.Equal(t, http.StatusUnauthorized, status)
	signedIn := passwordSignIn(t, anon, "new@example.com")
	id := signedIn.userID(t)
	status, _ = setDisabled(t, root, id, true)
	require.Equal(t, http.StatusOK, status)
	status, _ = anon.postJSON("/auth/tokens", `{"email":"new@example.com","password":"password123"}`)
	require.Equal(t, http.StatusForbidden, status)

	reg := trail.Find(t, "register")
	require.Len(t, reg, 1)
	assert.Equal(t, audit.Success, reg[0].Outcome)
	assert.Equal(t, id, reg[0].UserID)
	assertLine(t, reg[0], http.MethodPost, "/auth/register")

	signIns := trail.Find(t, "sign_in")
	require.Len(t, signIns, 4)
	var outcomes []string
	for _, e := range signIns {
		assertLine(t, e, http.MethodPost, "/auth/tokens")
		assert.Equal(t, audit.Password, e.Method)
		outcomes = append(outcomes, e.Outcome)
	}
	assert.Equal(t, []string{audit.Failure, audit.Failure, audit.Success, audit.Denied}, outcomes)
	assert.Zero(t, signIns[0].UserID, "a wrong password doesn't say whose account the email is")
	assert.Zero(t, signIns[1].UserID)
	assert.Equal(t, id, signIns[2].UserID)
	assert.Equal(t, id, signIns[3].UserID, "a disabled account's password checked out")

	disable := trail.Find(t, "account_disable")
	require.Len(t, disable, 1)
	assert.Equal(t, id, disable[0].TargetUserID)
	assert.Equal(t, root.userID(t), disable[0].UserID)

	assert.Equal(t, failures+2, authAttempts(t, audit.Password, audit.Failure))
	assert.Equal(t, successes+1, authAttempts(t, audit.Password, audit.Success))
	assert.Equal(t, denials+1, authAttempts(t, audit.Password, audit.Denied))

	assertNoSecrets(t, logs, "new@example.com", "nobody@example.com", "New Person", "password123", "wrong-guess", signedIn.token, root.token)
}

func TestAuditDeviceSignInAndSessions(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	aliceID := alice.userID(t)
	cli := &apiClient{t: t, srv: srv}
	logs := testsupport.CaptureLogs(t)
	trail := testsupport.CaptureAudit(t)
	refreshFailures := authAttempts(t, audit.Refresh, audit.Failure)

	// Denied, then approved; a poll that's still waiting writes nothing.
	denied := startDevice(t, cli, `{"client_name":"laptop"}`)
	status, body := alice.postJSON("/auth/device/deny", fmt.Sprintf(`{"user_code":%q}`, denied.UserCode))
	require.Equal(t, http.StatusNoContent, status, string(body))
	status, body = cli.postJSON("/auth/device/token", fmt.Sprintf(`{"device_code":%q}`, denied.DeviceCode))
	assert.Equal(t, "access_denied", oauthErrorOf(t, status, body))

	waiting := startDevice(t, cli, `{}`)
	status, body = cli.postJSON("/auth/device/token", fmt.Sprintf(`{"device_code":%q}`, waiting.DeviceCode))
	assert.Equal(t, "authorization_pending", oauthErrorOf(t, status, body))
	start := startDevice(t, cli, `{"client_name":"laptop"}`)
	status, body = alice.postJSON("/auth/device/approve", fmt.Sprintf(`{"user_code":%q}`, start.UserCode))
	require.Equal(t, http.StatusNoContent, status, string(body))
	status, body = cli.postJSON("/auth/device/token", fmt.Sprintf(`{"device_code":%q}`, start.DeviceCode))
	require.Equal(t, http.StatusOK, status, string(body))
	var granted cliTokens
	require.NoError(t, json.Unmarshal(body, &granted))

	// A refresh, then the spent token again, which ends the session.
	status, body = cli.postJSON("/auth/tokens/refresh", fmt.Sprintf(`{"refresh_token":%q}`, granted.RefreshToken))
	require.Equal(t, http.StatusOK, status, string(body))
	var refreshed cliTokens
	require.NoError(t, json.Unmarshal(body, &refreshed))
	status, body = cli.postJSON("/auth/tokens/refresh", fmt.Sprintf(`{"refresh_token":%q}`, granted.RefreshToken))
	assert.Equal(t, "invalid_grant", oauthErrorOf(t, status, body))

	// A session made on the account page, revoked there; a CLI signing out with its refresh token; a browser signing out.
	made := newCLISession(t, alice, cli, "nightly export")
	status, body = alice.delete(fmt.Sprintf("/auth/sessions/%d", made.id))
	require.Equal(t, http.StatusNoContent, status, string(body))
	other := newCLISession(t, alice, cli, "other")
	status, body = cli.postJSON("/auth/tokens/revoke", fmt.Sprintf(`{"refresh_token":%q}`, other.refresh))
	require.Equal(t, http.StatusNoContent, status, string(body))
	status, body = alice.delete("/auth/session")
	require.Equal(t, http.StatusNoContent, status, string(body))

	var deviceOutcomes []string
	var refreshOutcomes []string
	for _, e := range trail.Find(t, "sign_in") {
		switch e.Method {
		case audit.Device:
			assertLine(t, e, http.MethodPost, "/auth/device/token")
			deviceOutcomes = append(deviceOutcomes, e.Outcome)
			if e.Outcome == audit.Success {
				assert.Equal(t, aliceID, e.UserID)
			}
		case audit.Refresh:
			assertLine(t, e, http.MethodPost, "/auth/tokens/refresh")
			refreshOutcomes = append(refreshOutcomes, e.Outcome)
		default:
			t.Errorf("unexpected sign-in %+v", e)
		}
	}
	assert.Equal(t, []string{audit.Denied, audit.Success}, deviceOutcomes, "the pending poll writes nothing")
	// Two successes from newCLISession's first refreshes besides the device session's.
	assert.Equal(t, []string{audit.Success, audit.Failure, audit.Success, audit.Success}, refreshOutcomes)
	assert.Equal(t, refreshFailures+1, authAttempts(t, audit.Refresh, audit.Failure))

	for _, name := range []string{"device_deny", "device_approve"} {
		got := trail.Find(t, name)
		require.Len(t, got, 1, name)
		assert.Equal(t, aliceID, got[0].UserID)
		assert.Equal(t, audit.Success, got[0].Outcome)
	}

	creates := trail.Find(t, "session_create")
	require.Len(t, creates, 2)
	assert.Equal(t, made.id, creates[0].SessionID)
	assert.Equal(t, other.id, creates[1].SessionID)
	assertLine(t, creates[0], http.MethodPost, "/auth/sessions")

	revokes := trail.Find(t, "session_revoke")
	require.Len(t, revokes, 1)
	assert.Equal(t, made.id, revokes[0].SessionID)
	assert.Equal(t, aliceID, revokes[0].UserID)
	assertLine(t, revokes[0], http.MethodDelete, "/auth/sessions/{sessionid}")

	outs := trail.Find(t, "sign_out")
	require.Len(t, outs, 2)
	assertLine(t, outs[0], http.MethodPost, "/auth/tokens/revoke")
	assert.Zero(t, outs[0].UserID, "a refresh token alone names no one")
	assertLine(t, outs[1], http.MethodDelete, "/auth/session")
	assert.Equal(t, aliceID, outs[1].UserID)
	assert.NotZero(t, outs[1].SessionID)

	assertNoSecrets(t, logs, "alice@example.com", "laptop", "nightly export",
		denied.DeviceCode, denied.UserCode, waiting.DeviceCode, waiting.UserCode, start.DeviceCode, start.UserCode,
		granted.Token, granted.RefreshToken, refreshed.Token, refreshed.RefreshToken,
		made.refresh, other.refresh, alice.token)
}

func TestAuditOIDC(t *testing.T) {
	a := newOIDCAPI(t, true, func(p *config.OIDCProvider) { p.AllowSignup = new(bool) })
	logs := testsupport.CaptureLogs(t)
	trail := testsupport.CaptureAudit(t)
	grace := a.passwordUser("grace@example.com")

	l := a.link(grace, ada)
	require.Equal(t, "fake", l.params.Get("linked"), l.params.Encode())
	landed := a.signIn(ada)
	token := landed.params.Get("token")
	require.NotEmpty(t, token)
	assert.Equal(t, models.ErrSignupClosed.Error(), a.signInError(testsupport.IDClaims{Subject: "stranger", Email: "stranger@example.com"}))
	_, ids := a.identities(grace)
	require.Len(t, ids, 1)
	status, body := a.call(http.DefaultClient, grace, http.MethodDelete, fmt.Sprintf("/auth/identities/%d", ids[0].ID))
	require.Equal(t, http.StatusNoContent, status, string(body))

	links := trail.Find(t, "identity_link")
	require.Len(t, links, 1)
	assert.Equal(t, grace.ID, links[0].UserID)
	assert.Equal(t, "fake", links[0].Provider)
	assert.Equal(t, audit.Success, links[0].Outcome)
	assertLine(t, links[0], http.MethodGet, "/auth/oidc/{provider}/callback")

	signIns := trail.Find(t, "sign_in")
	require.Len(t, signIns, 2)
	assert.Equal(t, audit.Event{Event: "sign_in", Method: audit.OIDC, Provider: "fake", Outcome: audit.Success, UserID: grace.ID, HTTPMethod: http.MethodGet, Route: "/auth/oidc/{provider}/callback", ClientIP: signIns[0].ClientIP}, signIns[0])
	assert.Equal(t, audit.Failure, signIns[1].Outcome, "signup closed")
	assert.Zero(t, signIns[1].UserID)

	unlinks := trail.Find(t, "identity_unlink")
	require.Len(t, unlinks, 1)
	assert.Equal(t, grace.ID, unlinks[0].UserID)
	assertLine(t, unlinks[0], http.MethodDelete, "/auth/identities/{identityid}")

	// The callback's URL carries the provider's code and state; neither is logged, nor the token it hands back.
	assertNoSecrets(t, logs, "grace@example.com", "ada@example.com", "stranger@example.com", token, "code=", "state=")
}

func TestAuditExportAndImport(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	logs := testsupport.CaptureLogs(t)
	trail := testsupport.CaptureAudit(t)

	_, files := alice.export("?fetched=false")
	require.NotNil(t, files)
	status, _ := alice.importArchive([]byte("not a tar"))
	require.Equal(t, http.StatusUnprocessableEntity, status)

	exports := trail.Find(t, "export")
	require.Len(t, exports, 1)
	assert.Equal(t, audit.Success, exports[0].Outcome)
	assert.Equal(t, alice.userID(t), exports[0].UserID)
	assert.Equal(t, http.StatusOK, exports[0].Status)
	assertLine(t, exports[0], http.MethodGet, "/export")

	imports := trail.Find(t, "import")
	require.Len(t, imports, 1)
	assert.Equal(t, audit.Failure, imports[0].Outcome)
	assert.Equal(t, http.StatusUnprocessableEntity, imports[0].Status)
	assertLine(t, imports[0], http.MethodPost, "/import")

	assertNoSecrets(t, logs, "alice@example.com", "fetched", alice.token)
}

func TestAuditAdminCalls(t *testing.T) {
	srv, m, toker := newAdminAPI(t)
	root := newUserClient(t, srv, m, toker, "root@example.com")
	_, err := m.SetAdmin(t.Context(), "root@example.com", true)
	require.NoError(t, err)
	rootID := root.userID(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	aliceID := alice.userID(t)
	logs := testsupport.CaptureLogs(t)
	trail := testsupport.CaptureAudit(t)

	status, body := root.get("/admin/jobs?state=dead&kind=detect_routes")
	require.Equal(t, http.StatusOK, status, string(body))
	status, _ = alice.get("/admin/deployment")
	require.Equal(t, http.StatusNotFound, status)
	status, body = root.postJSON("/admin/accounts", `{"email":"carol@example.com","password":"carol-password"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	var carol struct {
		ID int32 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(body, &carol))
	status, _ = root.delete(fmt.Sprintf("/admin/accounts/%d/sessions", aliceID))
	require.Equal(t, http.StatusOK, status)
	status, _ = setDisabled(t, root, rootID, true)
	require.Equal(t, http.StatusConflict, status)
	status, _ = setDisabled(t, root, carol.ID, true)
	require.Equal(t, http.StatusOK, status)
	status, _ = setDisabled(t, root, carol.ID, false)
	require.Equal(t, http.StatusOK, status)

	events := trail.Events(t)
	require.Len(t, events, 7, "%+v", events)
	at := func(i int) audit.Event { e := events[i]; e.ClientIP = ""; return e }
	assert.Equal(t, audit.Event{Event: "admin", Outcome: audit.Success, UserID: rootID, HTTPMethod: http.MethodGet, Route: "/admin/jobs", Status: http.StatusOK}, at(0))
	assert.Equal(t, audit.Event{Event: "admin", Outcome: audit.Denied, UserID: aliceID, HTTPMethod: http.MethodGet, Route: "/admin/*", Status: http.StatusNotFound}, at(1), "a non-admin is turned away before the sub-router matches")
	assert.Equal(t, audit.Event{Event: "account_create", Outcome: audit.Success, UserID: rootID, TargetUserID: carol.ID, HTTPMethod: http.MethodPost, Route: "/admin/accounts", Status: http.StatusCreated}, at(2))
	assert.Equal(t, audit.Event{Event: "sessions_end", Outcome: audit.Success, UserID: rootID, TargetUserID: aliceID, HTTPMethod: http.MethodDelete, Route: "/admin/accounts/{userid}/sessions", Status: http.StatusOK}, at(3))
	assert.Equal(t, audit.Event{Event: "account_disable", Outcome: audit.Failure, UserID: rootID, TargetUserID: rootID, HTTPMethod: http.MethodPost, Route: "/admin/accounts/{userid}/disable", Status: http.StatusConflict}, at(4))
	assert.Equal(t, audit.Event{Event: "account_disable", Outcome: audit.Success, UserID: rootID, TargetUserID: carol.ID, HTTPMethod: http.MethodPost, Route: "/admin/accounts/{userid}/disable", Status: http.StatusOK}, at(5))
	assert.Equal(t, audit.Event{Event: "account_enable", Outcome: audit.Success, UserID: rootID, TargetUserID: carol.ID, HTTPMethod: http.MethodPost, Route: "/admin/accounts/{userid}/enable", Status: http.StatusOK}, at(6))
	for _, e := range events {
		assert.NotEmpty(t, e.ClientIP)
	}

	out := logs.String()
	assert.NotContains(t, out, "admin: user", "the gate's old line is gone")
	for _, line := range trail.Lines() {
		assert.True(t, strings.HasPrefix(line, `audit: {"event":`), line)
	}
	assertNoSecrets(t, logs, "root@example.com", "alice@example.com", "carol@example.com", "carol-password", "dead", "detect_routes", "state=", root.token, alice.token)
}
