package models_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
)

func TestTheTokenCheckReadsTheFlag(t *testing.T) {
	s := testsupport.NewStore(t)
	m := models.NewFromStore(s)
	q, err := s.GetQuerier()
	require.NoError(t, err)
	alice := createUser(t, m, "alice@example.com")
	now := time.Now()

	_, err = m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, alice.ID, true, now)
	require.NoError(t, err)
	_, err = m.StartBrowserSession(t.Context(), alice.ID, now)
	assert.ErrorIs(t, err, models.ErrAccountDisabled, "no sign-in starts a session for her")
	_, err = m.CreateCLIToken(t.Context(), "cron", false, now, alice)
	assert.ErrorIs(t, err, models.ErrAccountDisabled)

	// A sign-in that raced the disable: its session was made after disabling deleted hers.
	raced, err := q.CreateCliSession(t.Context(), &db.CreateCliSessionParams{
		UserID: alice.ID, Name: "browser", TokenHash: "raced", Kind: "browser",
		CreatedAt: pgtimestamptz(now), ExpiresAt: pgtimestamptz(now.Add(time.Hour)),
	})
	require.NoError(t, err)
	_, err = m.CheckSession(t.Context(), raced.ID, alice.ID)
	assert.ErrorIs(t, err, tokens.ErrSessionEnded)

	_, err = m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, alice.ID, false, now)
	require.NoError(t, err)
	_, err = m.CheckSession(t.Context(), raced.ID, alice.ID)
	assert.NoError(t, err, "enabling her again lets a session that still exists work")
}

func TestDisablingAdmins(t *testing.T) {
	m := testsupport.NewModel(t)
	root := createUser(t, m, "root@example.com")
	_, err := m.SetAdmin(t.Context(), "root@example.com", true)
	require.NoError(t, err)
	// Listed in auth.admins, with an email an admin vouched for.
	listed, err := m.CreateUser(t.Context(), &models.CreateUserRequest{Email: "ops@example.com", DisplayName: "ops", Password: "password123", EmailVerified: true})
	require.NoError(t, err)
	admins := models.NewAdmins([]string{"ops@example.com"})
	now := time.Now()

	t.Run("an admin auth.admins lists counts", func(t *testing.T) {
		_, err := m.SetAccountDisabled(t.Context(), admins, 0, root.ID, true, now)
		require.NoError(t, err, "ops is still an enabled admin")
		_, err = m.SetAccountDisabled(t.Context(), admins, 0, listed.Id, true, now)
		assert.ErrorIs(t, err, models.ErrLastAdmin)
		_, err = m.SetAccountDisabled(t.Context(), admins, 0, root.ID, false, now)
		require.NoError(t, err)
	})

	t.Run("an admin disabled while their request waited", func(t *testing.T) {
		alice := createUser(t, m, "alice@example.com")
		_, err := m.SetAccountDisabled(t.Context(), admins, listed.Id, root.ID, true, now)
		require.NoError(t, err)
		// Root's request had passed the token check before ops's disable committed.
		_, err = m.SetAccountDisabled(t.Context(), admins, root.ID, alice.ID, true, now)
		assert.ErrorIs(t, err, models.ErrAccountDisabled)
		_, err = m.SetAccountDisabled(t.Context(), admins, root.ID, listed.Id, true, now)
		assert.ErrorIs(t, err, models.ErrAccountDisabled, "so two admins can't disable each other")
	})

	t.Run("not your own", func(t *testing.T) {
		_, err := m.SetAccountDisabled(t.Context(), admins, listed.Id, listed.Id, true, now)
		assert.ErrorIs(t, err, models.ErrDisableSelf)
	})
}

func pgtimestamptz(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}
