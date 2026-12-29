package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/models"
)

// cliSession is a session made on the account page and swapped for its first access token, as a cron job does.
type cliSession struct {
	id      int32
	refresh string
	client  *apiClient
}

func newCLISession(t *testing.T, owner, anon *apiClient, name string) *cliSession {
	t.Helper()
	status, body := owner.postJSON("/auth/sessions", fmt.Sprintf(`{"name":%q}`, name))
	require.Equal(t, http.StatusCreated, status, string(body))
	var made models.CLIToken
	require.NoError(t, json.Unmarshal(body, &made))
	s := &cliSession{id: made.ID, refresh: made.RefreshToken}
	require.Equal(t, http.StatusOK, s.refreshWith(t, anon, made.RefreshToken))
	return s
}

// refreshWith spends a refresh token; on success the session holds what it was given.
func (s *cliSession) refreshWith(t *testing.T, anon *apiClient, refresh string) int {
	t.Helper()
	status, body := anon.postJSON("/auth/tokens/refresh", fmt.Sprintf(`{"refresh_token":%q}`, refresh))
	if status != http.StatusOK {
		return status
	}
	var fresh cliTokens
	require.NoError(t, json.Unmarshal(body, &fresh))
	require.NotEmpty(t, fresh.RefreshToken)
	s.refresh = fresh.RefreshToken
	s.client = &apiClient{t: t, srv: anon.srv, token: fresh.Token}
	return status
}

func (s *cliSession) works(t *testing.T) bool {
	t.Helper()
	status, _ := s.client.get("/workouts")
	return status == http.StatusOK
}

// passwordSignIn is a browser signing in with a password, as the login page does.
func passwordSignIn(t *testing.T, anon *apiClient, email string) *apiClient {
	t.Helper()
	status, body := anon.postJSON("/auth/tokens", fmt.Sprintf(`{"email":%q,"password":"password123"}`, email))
	require.Equal(t, http.StatusOK, status, string(body))
	var made struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(body, &made))
	return &apiClient{t: t, srv: anon.srv, token: made.Token}
}

func TestRevokedSessionsAreRefusedAtOnce(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	anon := &apiClient{t: t, srv: srv}

	laptop := newCLISession(t, alice, anon, "laptop")
	cron := newCLISession(t, alice, anon, "cron")
	bobs := newCLISession(t, bob, anon, "bob's laptop")
	browser := passwordSignIn(t, anon, "alice@example.com")
	other := passwordSignIn(t, anon, "alice@example.com")

	t.Run("a CLI session revoked on the account page", func(t *testing.T) {
		require.True(t, laptop.works(t))
		status, _ := alice.delete(fmt.Sprintf("/auth/sessions/%d", laptop.id))
		require.Equal(t, http.StatusNoContent, status)
		assert.False(t, laptop.works(t), "the access token it holds stops at once, not when it runs out")
		assert.Equal(t, http.StatusBadRequest, laptop.refreshWith(t, anon, laptop.refresh))
		assert.True(t, cron.works(t), "the user's other sessions are untouched")
		assert.True(t, bobs.works(t))
	})

	t.Run("a CLI signing itself out", func(t *testing.T) {
		signedOut := newCLISession(t, alice, anon, "signs out")
		status, _ := anon.postJSON("/auth/tokens/revoke", fmt.Sprintf(`{"refresh_token":%q}`, signedOut.refresh))
		require.Equal(t, http.StatusNoContent, status)
		assert.False(t, signedOut.works(t))
		assert.True(t, cron.works(t))
	})

	t.Run("a browser signing out", func(t *testing.T) {
		status, _ := browser.get("/workouts")
		require.Equal(t, http.StatusOK, status)
		status, _ = browser.delete("/auth/session")
		require.Equal(t, http.StatusNoContent, status)
		status, _ = browser.get("/workouts")
		assert.Equal(t, http.StatusUnauthorized, status)
		status, _ = other.get("/workouts")
		assert.Equal(t, http.StatusOK, status, "another browser's sign-in is a session of its own")
		assert.True(t, cron.works(t))
	})

	t.Run("browser sessions aren't listed", func(t *testing.T) {
		status, body := alice.get("/auth/sessions")
		require.Equal(t, http.StatusOK, status)
		var sessions []models.CLISession
		require.NoError(t, json.Unmarshal(body, &sessions))
		require.Len(t, sessions, 1)
		assert.Equal(t, "cron", sessions[0].Name)
	})

	t.Run("an admin ending every session", func(t *testing.T) {
		ended, err := m.EndSessions(t.Context(), cron.client.userID(t))
		require.NoError(t, err)
		assert.Positive(t, ended)
		assert.False(t, cron.works(t))
		status, _ := other.get("/workouts")
		assert.Equal(t, http.StatusUnauthorized, status, "browsers too, now that they have sessions")
		status, _ = alice.get("/workouts")
		assert.Equal(t, http.StatusUnauthorized, status)
		assert.True(t, bobs.works(t), "another account's sessions are untouched")
	})
}

func TestReusedRefreshTokenEndsTheSession(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	anon := &apiClient{t: t, srv: srv}

	stolen := newCLISession(t, alice, anon, "laptop")
	untouched := newCLISession(t, alice, anon, "cron")
	browser := passwordSignIn(t, anon, "alice@example.com")

	// The thief copied the refresh token; the laptop refreshes first, rotating it.
	copied := stolen.refresh
	require.Equal(t, http.StatusOK, stolen.refreshWith(t, anon, stolen.refresh))
	require.NotEqual(t, copied, stolen.refresh)
	require.True(t, stolen.works(t))

	// The thief's turn: the spent token is refused, and the whole session ends with it.
	status, body := anon.postJSON("/auth/tokens/refresh", fmt.Sprintf(`{"refresh_token":%q}`, copied))
	assert.Equal(t, "invalid_grant", oauthErrorOf(t, status, body))
	assert.False(t, stolen.works(t), "the access token the rotation bought stops too")
	status, body = anon.postJSON("/auth/tokens/refresh", fmt.Sprintf(`{"refresh_token":%q}`, stolen.refresh))
	assert.Equal(t, "invalid_grant", oauthErrorOf(t, status, body), "and so does the newest refresh token")

	t.Run("other sessions are untouched", func(t *testing.T) {
		assert.True(t, untouched.works(t))
		require.Equal(t, http.StatusOK, untouched.refreshWith(t, anon, untouched.refresh))
		assert.True(t, untouched.works(t))
		status, _ := browser.get("/workouts")
		assert.Equal(t, http.StatusOK, status)
	})

	t.Run("each refresh token is good once", func(t *testing.T) {
		s := newCLISession(t, alice, anon, "rotating")
		seen := map[string]bool{}
		for range 3 {
			seen[s.refresh] = true
			require.Equal(t, http.StatusOK, s.refreshWith(t, anon, s.refresh))
			assert.False(t, seen[s.refresh], "a refresh hands out a token never handed out before")
		}
		assert.True(t, s.works(t))
	})

	t.Run("an unknown token ends nothing", func(t *testing.T) {
		status, body := anon.postJSON("/auth/tokens/refresh", `{"refresh_token":"made-up"}`)
		assert.Equal(t, "invalid_grant", oauthErrorOf(t, status, body))
		assert.True(t, untouched.works(t))
	})
}

// userID reads who the client's token is for, through GET /auth/me.
func (c *apiClient) userID(t *testing.T) int32 {
	t.Helper()
	status, body := c.get("/auth/me")
	require.Equal(t, http.StatusOK, status, string(body))
	var me struct {
		ID int32 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(body, &me))
	return me.ID
}
