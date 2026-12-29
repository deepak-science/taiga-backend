package models_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
)

var deviceDay = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

func TestDeviceSignIn(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")
	bob := createUser(t, m, "bob@example.com")

	start, err := m.StartDeviceAuthorization(ctx, "  laptop  ", deviceDay)
	require.NoError(t, err)
	assert.Regexp(t, `^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`, start.UserCode)
	assert.Equal(t, deviceDay.Add(models.DeviceCodeTTL), start.ExpiresAt)

	_, err = m.ExchangeDeviceCode(ctx, start.DeviceCode, deviceDay.Add(time.Second))
	assert.ErrorIs(t, err, models.ErrAuthorizationPending)
	_, err = m.ExchangeDeviceCode(ctx, start.DeviceCode, deviceDay.Add(2*time.Second))
	assert.ErrorIs(t, err, models.ErrSlowDown, "a second after the last poll, with five asked for")
	_, err = m.ExchangeDeviceCode(ctx, start.DeviceCode, deviceDay.Add(5200*time.Millisecond))
	assert.ErrorIs(t, err, models.ErrAuthorizationPending, "a poll a little early of the interval is let through")
	_, err = m.ExchangeDeviceCode(ctx, "not-a-code", deviceDay)
	assert.ErrorIs(t, err, models.ErrInvalidGrant)

	// The approval page looks the code up however it was typed.
	typed := " " + strings.ToLower(strings.ReplaceAll(start.UserCode, "-", " "))
	waiting, err := m.DeviceRequest(ctx, typed, deviceDay.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, "laptop", waiting.ClientName)
	assert.Equal(t, start.UserCode, waiting.UserCode)

	require.NoError(t, m.ApproveDevice(ctx, typed, deviceDay.Add(time.Minute), alice))
	_, err = m.DeviceRequest(ctx, start.UserCode, deviceDay.Add(time.Minute))
	assert.True(t, models.IsNotFound(err), "decided, so no longer waiting")
	err = m.ApproveDevice(ctx, start.UserCode, deviceDay.Add(time.Minute), bob)
	assert.True(t, models.IsNotFound(err), "a code is approved once, by one user")

	grant, err := m.ExchangeDeviceCode(ctx, start.DeviceCode, deviceDay.Add(2*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, alice.ID, grant.User.ID)
	assert.Equal(t, "alice@example.com", grant.User.Email)
	assert.NotEmpty(t, grant.RefreshToken)
	_, err = m.ExchangeDeviceCode(ctx, start.DeviceCode, deviceDay.Add(3*time.Minute))
	assert.ErrorIs(t, err, models.ErrInvalidGrant, "a device code is good for one grant")

	sessions, err := m.CLISessions(ctx, alice)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, "laptop", sessions[0].Name)
	none, err := m.CLISessions(ctx, bob)
	require.NoError(t, err)
	assert.Empty(t, none)

	t.Run("refresh keeps the session alive", func(t *testing.T) {
		later := deviceDay.Add(80 * 24 * time.Hour)
		user, err := m.RefreshCLISession(ctx, grant.RefreshToken, later)
		require.NoError(t, err)
		assert.NotEqual(t, grant.RefreshToken, user.RefreshToken, "rotated")
		assert.Equal(t, sessions[0].ID, user.SessionID)
		assert.Equal(t, alice.ID, user.ID)
		sessions, err := m.CLISessions(ctx, alice)
		require.NoError(t, err)
		assert.True(t, sessions[0].LastUsedAt.Time.Equal(later))

		// Past the first 90 days, but within 90 of that use.
		_, err = m.RefreshCLISession(ctx, user.RefreshToken, later.Add(80*24*time.Hour))
		require.NoError(t, err)
		_, err = m.RefreshCLISession(ctx, "not-a-token", later)
		assert.ErrorIs(t, err, models.ErrInvalidGrant)
	})

	t.Run("revoking", func(t *testing.T) {
		err := m.RevokeCLISession(ctx, sessions[0].ID, bob)
		assert.True(t, models.IsNotFound(err), "not bob's to revoke")
		require.NoError(t, m.RevokeCLISession(ctx, sessions[0].ID, alice))
		_, err = m.RefreshCLISession(ctx, grant.RefreshToken, deviceDay.Add(time.Hour))
		assert.ErrorIs(t, err, models.ErrInvalidGrant)
		err = m.RevokeCLISession(ctx, sessions[0].ID, alice)
		assert.True(t, models.IsNotFound(err))
	})
}

// signInCLI runs the whole flow for user and returns the refresh token.
func signInCLI(t *testing.T, m models.Model, user *tokens.UserToken, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	start, err := m.StartDeviceAuthorization(ctx, "box", now)
	require.NoError(t, err)
	require.NoError(t, m.ApproveDevice(ctx, start.UserCode, now, user))
	grant, err := m.ExchangeDeviceCode(ctx, start.DeviceCode, now)
	require.NoError(t, err)
	return grant.RefreshToken
}

func TestDeviceSignInRunsOutOrIsDenied(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")

	late, err := m.StartDeviceAuthorization(ctx, "", deviceDay)
	require.NoError(t, err)
	after := deviceDay.Add(models.DeviceCodeTTL)
	err = m.ApproveDevice(ctx, late.UserCode, after, alice)
	assert.True(t, models.IsNotFound(err), "too late to approve")
	_, err = m.ExchangeDeviceCode(ctx, late.DeviceCode, after)
	assert.ErrorIs(t, err, models.ErrExpiredToken)
	_, err = m.ExchangeDeviceCode(ctx, late.DeviceCode, after.Add(time.Minute))
	assert.ErrorIs(t, err, models.ErrInvalidGrant, "and gone once it's said so")

	turned, err := m.StartDeviceAuthorization(ctx, "", deviceDay)
	require.NoError(t, err)
	require.NoError(t, m.DenyDevice(ctx, turned.UserCode, deviceDay))
	err = m.ApproveDevice(ctx, turned.UserCode, deviceDay, alice)
	assert.True(t, models.IsNotFound(err), "denied is decided")
	_, err = m.ExchangeDeviceCode(ctx, turned.DeviceCode, deviceDay)
	assert.ErrorIs(t, err, models.ErrAccessDenied)

	waiting, err := m.StartDeviceAuthorization(ctx, "", deviceDay)
	require.NoError(t, err)
	req, err := m.DeviceRequest(ctx, waiting.UserCode, deviceDay)
	require.NoError(t, err)
	assert.Equal(t, "taco", req.ClientName, "a CLI that doesn't say what it is")
}

func TestDeviceSignInsWaitingAreCapped(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	for range 100 {
		_, err := m.StartDeviceAuthorization(ctx, "flood", deviceDay)
		require.NoError(t, err)
	}
	_, err := m.StartDeviceAuthorization(ctx, "one more", deviceDay.Add(time.Minute))
	assert.ErrorIs(t, err, models.ErrTooManyDevices)
	_, err = m.StartDeviceAuthorization(ctx, "later", deviceDay.Add(models.DeviceCodeTTL))
	assert.NoError(t, err, "the ones that ran out make room")
}

func TestCLISessionLapsesUnused(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")
	idle := signInCLI(t, m, alice, deviceDay)
	used := signInCLI(t, m, alice, deviceDay)

	refreshed, err := m.RefreshCLISession(ctx, used, deviceDay.Add(60*24*time.Hour))
	require.NoError(t, err)
	used = refreshed.RefreshToken
	lapsed := deviceDay.Add(models.CLISessionTTL)
	_, err = m.RefreshCLISession(ctx, idle, lapsed)
	assert.ErrorIs(t, err, models.ErrInvalidGrant, "refused even before it's pruned")

	require.NoError(t, m.PruneCLIAuth(ctx, lapsed))
	sessions, err := m.CLISessions(ctx, alice)
	require.NoError(t, err)
	require.Len(t, sessions, 1, "only the one in use is left")
	again, err := m.RefreshCLISession(ctx, used, lapsed)
	require.NoError(t, err)
	used = again.RefreshToken

	require.NoError(t, m.RevokeCLISessionByToken(ctx, used))
	_, err = m.RefreshCLISession(ctx, used, lapsed)
	assert.ErrorIs(t, err, models.ErrInvalidGrant)
	assert.NoError(t, m.RevokeCLISessionByToken(ctx, "never-issued"), "already signed out")
}

func TestCreateCLIToken(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")
	bob := createUser(t, m, "bob@example.com")

	for _, name := range []string{"", "   ", strings.Repeat("x", 65)} {
		_, err := m.CreateCLIToken(ctx, name, false, deviceDay, alice)
		assert.ErrorIs(t, err, models.ErrTokenName, "%q", name)
	}

	made, err := m.CreateCLIToken(ctx, "  nightly backup  ", true, deviceDay, alice)
	require.NoError(t, err)
	assert.Equal(t, "nightly backup", made.Name)
	assert.True(t, made.ReadOnly)
	assert.NotEmpty(t, made.RefreshToken)
	assert.True(t, made.ExpiresAt.Time.Equal(deviceDay.Add(models.CLISessionTTL)))

	writer, err := m.CreateCLIToken(ctx, "uploader", false, deviceDay, alice)
	require.NoError(t, err)

	sessions, err := m.CLISessions(ctx, alice)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	none, err := m.CLISessions(ctx, bob)
	require.NoError(t, err)
	assert.Empty(t, none)

	refreshed, err := m.RefreshCLISession(ctx, made.RefreshToken, deviceDay.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, alice.ID, refreshed.ID)
	assert.True(t, refreshed.ReadOnly, "a read-only session's access tokens stay read-only")
	refreshed, err = m.RefreshCLISession(ctx, writer.RefreshToken, deviceDay.Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, refreshed.ReadOnly)

	assert.True(t, models.IsNotFound(m.RevokeCLISession(ctx, made.ID, bob)), "not bob's to revoke")
	require.NoError(t, m.RevokeCLISession(ctx, made.ID, alice))
	_, err = m.RefreshCLISession(ctx, made.RefreshToken, deviceDay.Add(2*time.Hour))
	assert.ErrorIs(t, err, models.ErrInvalidGrant)
}

func TestReusedRefreshTokenEndsOnlyItsSession(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")
	stolen := signInCLI(t, m, alice, deviceDay)
	other := signInCLI(t, m, alice, deviceDay)
	browser, err := m.StartBrowserSession(ctx, alice.ID, time.Now())
	require.NoError(t, err)

	rotated, err := m.RefreshCLISession(ctx, stolen, deviceDay.Add(time.Hour))
	require.NoError(t, err)
	_, err = m.CheckSession(ctx, rotated.SessionID, alice.ID)
	require.NoError(t, err)

	_, err = m.RefreshCLISession(ctx, stolen, deviceDay.Add(2*time.Hour))
	assert.ErrorIs(t, err, models.ErrInvalidGrant)
	_, err = m.CheckSession(ctx, rotated.SessionID, alice.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded, "the reuse ended the session, ending reads with it")
	_, err = m.RefreshCLISession(ctx, rotated.RefreshToken, deviceDay.Add(2*time.Hour))
	assert.ErrorIs(t, err, models.ErrInvalidGrant, "the newest token too")

	_, err = m.RefreshCLISession(ctx, other, deviceDay.Add(2*time.Hour))
	assert.NoError(t, err, "another session is untouched")
	_, err = m.CheckSession(ctx, browser, alice.ID)
	assert.NoError(t, err)
}

func TestBrowserSessions(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")
	bob := createUser(t, m, "bob@example.com")
	sid, err := m.StartBrowserSession(ctx, alice.ID, time.Now())
	require.NoError(t, err)

	readOnly, err := m.CheckSession(ctx, sid, alice.ID)
	require.NoError(t, err)
	assert.False(t, readOnly)
	_, err = m.CheckSession(ctx, sid, bob.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded, "a sid is good only for its own user")
	_, err = m.CheckSession(ctx, sid+100, alice.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded)

	listed, err := m.CLISessions(ctx, alice)
	require.NoError(t, err)
	assert.Empty(t, listed, "browser sessions aren't listed")

	// It lasts as long as its token, then pruning takes it.
	old, err := m.StartBrowserSession(ctx, alice.ID, time.Now().Add(-tokens.Lifetime-time.Minute))
	require.NoError(t, err)
	_, err = m.CheckSession(ctx, old, alice.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded)
	require.NoError(t, m.PruneCLIAuth(ctx, time.Now()))
	_, err = m.CheckSession(ctx, sid, alice.ID)
	assert.NoError(t, err)

	ended, err := m.EndSessions(ctx, alice.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), ended)
	_, err = m.CheckSession(ctx, sid, alice.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded)
}

// sessionOf is the id of the user's one CLI session.
func sessionOf(t *testing.T, m models.Model, user *tokens.UserToken) int32 {
	t.Helper()
	sessions, err := m.CLISessions(context.Background(), user)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	return sessions[0].ID
}

// Two refreshes racing with one token: one wins, and the other's use of it, the second, ends the session.
// SQLite runs them one at a time, so the loser finds the token spent; PostgreSQL lets them overlap, and the loser's rotation matches no row.
func TestRefreshesRacingWithOneTokenEndTheSession(t *testing.T) {
	ctx := context.Background()
	m := testsupport.NewModel(t)
	alice := createUser(t, m, "alice@example.com")
	refresh := signInCLI(t, m, alice, deviceDay)
	sid := sessionOf(t, m, alice)
	other := signInCLI(t, m, createUser(t, m, "bob@example.com"), deviceDay)

	const racers = 8
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		results = make([]*models.RefreshedSession, racers)
		errs    = make([]error, racers)
	)
	for i := range racers {
		wg.Go(func() {
			<-start
			results[i], errs[i] = m.RefreshCLISession(ctx, refresh, deviceDay.Add(time.Hour))
		})
	}
	close(start)
	wg.Wait()

	var won *models.RefreshedSession
	for i, err := range errs {
		if err == nil {
			assert.Nil(t, won, "only one refresh may win")
			won = results[i]
			continue
		}
		assert.True(t, errors.Is(err, models.ErrInvalidGrant), "racer %d: %v", i, err)
	}
	require.NotNil(t, won, "one refresh wins")

	_, err := m.CheckSession(ctx, sid, alice.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded, "the losers ended the session")
	_, err = m.RefreshCLISession(ctx, won.RefreshToken, deviceDay.Add(2*time.Hour))
	assert.ErrorIs(t, err, models.ErrInvalidGrant, "the winner's new token went with it")
	_, err = m.RefreshCLISession(ctx, other, deviceDay.Add(2*time.Hour))
	assert.NoError(t, err, "another user's session is untouched")
}

// spentKept says whether a spent refresh token's hash is still kept.
func spentKept(t *testing.T, q interface {
	GetRotatedCliToken(context.Context, string) (*db.CliSessionRotatedToken, error)
}, refresh string) bool {
	t.Helper()
	sum := sha256.Sum256([]byte(refresh))
	_, err := q.GetRotatedCliToken(context.Background(), hex.EncodeToString(sum[:]))
	if models.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

func TestPruningSpentRefreshTokens(t *testing.T) {
	ctx := context.Background()
	s := testsupport.NewStore(t)
	m := models.NewFromStore(s)
	q, err := s.GetQuerier()
	require.NoError(t, err)

	t.Run("a session that's gone takes its spent tokens", func(t *testing.T) {
		alice := createUser(t, m, "alice@example.com")
		spent := signInCLI(t, m, alice, deviceDay)
		_, err := m.RefreshCLISession(ctx, spent, deviceDay.Add(time.Hour))
		require.NoError(t, err)
		require.True(t, spentKept(t, q, spent))

		require.NoError(t, m.RevokeCLISession(ctx, sessionOf(t, m, alice), alice))
		require.NoError(t, m.PruneCLIAuth(ctx, deviceDay.Add(2*time.Hour)))
		assert.False(t, spentKept(t, q, spent), "SQLite has no cascade, so pruning is what drops it")
	})

	t.Run("spent tokens are kept for the session's lifetime, then dropped", func(t *testing.T) {
		bob := createUser(t, m, "bob@example.com")
		old := signInCLI(t, m, bob, deviceDay)
		first, err := m.RefreshCLISession(ctx, old, deviceDay)
		require.NoError(t, err)
		young := first.RefreshToken
		second, err := m.RefreshCLISession(ctx, young, deviceDay.Add(24*time.Hour))
		require.NoError(t, err)

		// The session is still live (its last refresh was a day later), but old was spent a whole lifetime ago.
		require.NoError(t, m.PruneCLIAuth(ctx, deviceDay.Add(models.CLISessionTTL)))
		assert.False(t, spentKept(t, q, old))
		assert.True(t, spentKept(t, q, young))
		sid := sessionOf(t, m, bob)

		// A pruned token is only unknown now: it ends nothing.
		_, err = m.RefreshCLISession(ctx, old, deviceDay.Add(models.CLISessionTTL))
		assert.ErrorIs(t, err, models.ErrInvalidGrant)
		_, err = m.CheckSession(ctx, sid, bob.ID)
		require.NoError(t, err, "the session outlives the pruned token's reuse")

		// A kept one still ends its session when it's used again.
		_, err = m.RefreshCLISession(ctx, young, deviceDay.Add(models.CLISessionTTL))
		assert.ErrorIs(t, err, models.ErrInvalidGrant)
		_, err = m.CheckSession(ctx, sid, bob.ID)
		assert.ErrorIs(t, err, tokens.ErrSessionEnded)
		_, err = m.RefreshCLISession(ctx, second.RefreshToken, deviceDay.Add(models.CLISessionTTL))
		assert.ErrorIs(t, err, models.ErrInvalidGrant)
	})
}
