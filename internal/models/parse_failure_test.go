package models_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/filerepo"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
)

// junkRepo hands back bytes that aren't an activity file, whatever is asked for, as a file that failed to read looks.
type junkRepo struct{ filerepo.FileRepo }

func (junkRepo) Fetch(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader([]byte("not a FIT file"))), nil
}

func parseFailure(t *testing.T, m models.Model, id int32, user *tokens.UserToken) *string {
	t.Helper()
	af, err := m.ActivityFile(t.Context(), id, user)
	require.NoError(t, err)
	return af.ParseFailure
}

func TestParseFailuresAreRecordedAndCounted(t *testing.T) {
	ctx := t.Context()
	m, repo := testsupport.NewModel(t), testsupport.NewFileRepo(t)
	alice := createUser(t, m, "alice@example.com")
	bob := createUser(t, m, "bob@example.com")

	add := func(user *tokens.UserToken, content []byte) int32 {
		af, _, err := m.AddActivityFile(ctx, bytes.NewReader(content), day1, user, repo)
		require.NoError(t, err)
		return af.ID
	}
	junk := add(alice, []byte("definitely not a FIT file with alice's secrets"))
	multi := add(bob, testsupport.EncodeMultiSessionFIT(t, day1, fourK, 3))
	untried := add(alice, testsupport.EncodeFIT(t, day2, fourK))
	uploadWorkout(t, m, repo, bob, day1, fourK)

	for _, f := range []struct {
		id   int32
		user *tokens.UserToken
	}{{junk, alice}, {multi, bob}} {
		_, _, err := m.CreateWorkoutFromActivityFile(ctx, f.id, f.user, repo)
		require.Error(t, err)
	}
	assert.Equal(t, "unreadable", *parseFailure(t, m, junk, alice))
	assert.Equal(t, "multi_session", *parseFailure(t, m, multi, bob))
	assert.Nil(t, parseFailure(t, m, untried, alice))

	state, err := m.DeploymentState(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(3), state.FilesWithoutWorkout)
	assert.Equal(t, map[models.ParseFailure]int64{
		models.ParseUnreadable:   1,
		models.ParseMultiSession: 1,
		models.ParseUnknown:      1,
	}, state.FilesWithoutWorkoutByReason)

	// A transient failure (the file repo is down) says nothing about the file.
	_, _, err = m.CreateWorkoutFromActivityFile(ctx, untried, alice, failingRepo{repo})
	require.Error(t, err)
	assert.Nil(t, parseFailure(t, m, untried, alice))

	// A file that failed and then reads is cleared once its workout is made.
	_, _, err = m.CreateWorkoutFromActivityFile(ctx, untried, alice, junkRepo{repo})
	require.Error(t, err)
	assert.Equal(t, "unreadable", *parseFailure(t, m, untried, alice))
	w, created, err := m.CreateWorkoutFromActivityFile(ctx, untried, alice, repo)
	require.NoError(t, err)
	assert.True(t, created)
	assert.Nil(t, parseFailure(t, m, untried, alice))

	// Reprocessing records a failure too, and a later rebuild clears it.
	_, err = m.ReprocessWorkout(ctx, w.ID, alice, junkRepo{repo})
	require.Error(t, err)
	assert.Equal(t, "unreadable", *parseFailure(t, m, untried, alice))
	_, err = m.ReprocessWorkout(ctx, w.ID, alice, repo)
	require.NoError(t, err)
	assert.Nil(t, parseFailure(t, m, untried, alice))

	state, err = m.DeploymentState(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(2), state.FilesWithoutWorkout)
	assert.Equal(t, map[models.ParseFailure]int64{models.ParseUnreadable: 1, models.ParseMultiSession: 1}, state.FilesWithoutWorkoutByReason)
}

type failingRepo struct{ filerepo.FileRepo }

func (failingRepo) Fetch(context.Context, string) (io.ReadCloser, error) {
	return nil, io.ErrUnexpectedEOF
}
