package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/typedef"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/coros"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
)

// old is a run from before the connection: the file as the user would have uploaded it, and COROS's activity for it, starting at the same second.
func (a *sourcesAPI) old(n int, ago time.Duration) (file []byte, activity testsupport.FakeActivity) {
	start := a.now.Add(-ago).Truncate(time.Second)
	file = testsupport.EncodeFITDevice(a.t, start, []testsupport.Split{{Meters: 1000, Seconds: 300}}, typedef.ManufacturerCoros, 0, "COROS PACE 3")
	return file, testsupport.FakeActivity{ID: fmt.Sprintf("47000000000000%04d", n), SportType: 100, Start: start, End: start.Add(5 * time.Minute), File: file}
}

func (a *sourcesAPI) lists() int {
	_, lists, _, _, _ := a.fake.Counts()
	return lists
}

func TestRunsFromBeforeTheConnectionGetCOROSFigures(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	const day = 24 * time.Hour
	lastYear, lastYearActivity := a.old(1, 400*day)
	twoYears, twoYearsActivity := a.old(2, 800*day)
	// One COROS no longer has, and one another watch recorded at the very second of a COROS activity.
	gone, _ := a.old(3, 600*day)
	_, elsewhere := a.old(4, 500*day)
	garmin := testsupport.EncodeFITDevice(t, elsewhere.Start, []testsupport.Split{{Meters: 1000, Seconds: 300}}, typedef.ManufacturerGarmin, 0, "")
	a.fake.Add(lastYearActivity, twoYearsActivity, elsewhere)

	_, lastYearID := alice.uploadWorkout(lastYear)
	_, twoYearsID := alice.uploadWorkout(twoYears)
	_, goneID := alice.uploadWorkout(gone)
	_, garminID := alice.uploadWorkout(garmin)

	a.connect(alice)
	a.sync()

	for _, id := range []int32{lastYearID, twoYearsID} {
		status, figures := alice.corosFigures(id)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, 120.0, figures["training_load"])
	}
	for name, id := range map[string]int32{"the one COROS doesn't list": goneID, "another watch's": garminID} {
		status, _ := alice.corosFigures(id)
		assert.Equal(t, http.StatusNotFound, status, name)
	}
	assert.Zero(t, a.fileRequests(), "the files were already here")
	assert.Len(t, a.workouts(alice), 4)
	conn := a.sources(alice).Connections[0]
	assert.Empty(t, conn.LastError)
	assert.Equal(t, int64(2), conn.Activities)

	// Nothing is left to look for, so the next sync lists the new and no history.
	lists := a.lists()
	a.syncAgain(alice)
	assert.Equal(t, lists+1, a.lists())
}

func TestARunUploadedAfterTheWalkBackIsStillFound(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	const day = 24 * time.Hour
	first, firstActivity := a.old(1, 300*day)
	// Between two that were already looked for.
	later, laterActivity := a.old(2, 200*day)
	a.fake.Add(firstActivity, laterActivity)
	alice.uploadWorkout(first)
	recent, _ := a.old(3, 100*day)
	alice.uploadWorkout(recent)
	a.connect(alice)
	a.sync()

	_, laterID := alice.uploadWorkout(later)
	status, _ := alice.corosFigures(laterID)
	require.Equal(t, http.StatusNotFound, status)
	a.syncAgain(alice)
	status, _ = alice.corosFigures(laterID)
	assert.Equal(t, http.StatusOK, status)
}

func TestTheWalkBackGoesAFewMonthsASync(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	// Each in a month of its own, and more of them than one sync lists.
	const runs = 15
	ids := make([]int32, runs)
	for n := range runs {
		file, activity := a.old(n, time.Duration(n+1)*40*24*time.Hour)
		a.fake.Add(activity)
		_, ids[n] = alice.uploadWorkout(file)
	}
	have := func() (n int, oldest bool) {
		for i, id := range ids {
			if status, _ := alice.corosFigures(id); status == http.StatusOK {
				n++
				oldest = oldest || i == runs-1
			}
		}
		return n, oldest
	}

	a.connect(alice)
	a.sync()
	n, oldest := have()
	assert.Equal(t, 12, n)
	assert.False(t, oldest, "newest first")

	a.syncAgain(alice)
	n, _ = have()
	assert.Equal(t, runs, n)
}

// history is a source with nothing new, answering lists of its history (windows ending before the last week) with answer.
func (a *sourcesAPI) history(answer func(from, to time.Time) ([]coros.Activity, error)) *stubSource {
	return &stubSource{list: func(from, to time.Time) ([]coros.Activity, error) {
		if to.After(a.now.Add(-30 * 24 * time.Hour)) {
			return nil, nil
		}
		return answer(from, to)
	}}
}

func TestARunUploadedWhileCOROSAnswersIsNotTakenAsLookedFor(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	const day = 24 * time.Hour
	older, _ := a.old(1, 300*day)
	newer, newerActivity := a.old(2, 200*day)
	alice.uploadWorkout(older)
	a.connect(alice)
	conn, user := a.connection(alice)

	// The newer run arrives while COROS is listing the month up to the older one.
	var newerID int32
	_, err := a.m.SyncSource(t.Context(), conn, a.history(func(from, to time.Time) ([]coros.Activity, error) {
		if newerID == 0 {
			_, newerID = alice.uploadWorkout(newer)
			return nil, nil
		}
		if newerActivity.Start.Before(from) || newerActivity.Start.After(to) {
			return nil, nil
		}
		return []coros.Activity{{ID: newerActivity.ID, SportType: 100, Start: newerActivity.Start}}, nil
	}), a.repo, a.now, user)
	require.NoError(t, err)
	require.NotZero(t, newerID)

	status, _ := alice.corosFigures(newerID)
	assert.Equal(t, http.StatusOK, status, "its own month was still to be listed")
}

func TestTimeRunningOutInTheWalkBackDoesNotFailTheSync(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	file, _ := a.old(1, 300*24*time.Hour)
	alice.uploadWorkout(file)
	a.connect(alice)
	conn, user := a.connection(alice)

	ctx, cancel := context.WithCancel(t.Context())
	_, err := a.m.SyncSource(ctx, conn, a.history(func(time.Time, time.Time) ([]coros.Activity, error) {
		cancel()
		return nil, nil
	}), a.repo, a.now, user)
	require.NoError(t, err, "a failed job would stop the hourly syncs")
	assert.Contains(t, a.sources(alice).Connections[0].LastError, "couldn't be searched")
}

func TestListsCutShortCountTowardsASyncsShare(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	for n := range 3 {
		file, _ := a.old(n, time.Duration(n+2)*100*24*time.Hour)
		alice.uploadWorkout(file)
	}
	a.connect(alice)
	conn, user := a.connection(alice)

	// Every month is too full to list, down to the day.
	lists := 0
	_, err := a.m.SyncSource(t.Context(), conn, a.history(func(time.Time, time.Time) ([]coros.Activity, error) {
		lists++
		return nil, coros.ErrTooMany
	}), a.repo, a.now, user)
	require.NoError(t, err)
	assert.Equal(t, 12, lists)
}

// A COROS file with no product name is called "Coros", which a case-sensitive match (PostgreSQL's LIKE) would skip.
func TestAnOldRunFromACOROSFileWithNoProductNameIsFound(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	_, activity := a.old(1, 100*24*time.Hour)
	file := testsupport.EncodeFITDevice(t, activity.Start, []testsupport.Split{{Meters: 1000, Seconds: 300}}, typedef.ManufacturerCoros, 0, "")
	activity.File = file
	a.fake.Add(activity)
	_, id := alice.uploadWorkout(file)

	a.connect(alice)
	a.sync()

	status, _ := alice.corosFigures(id)
	assert.Equal(t, http.StatusOK, status)
}

func TestASyncDisabledAfterItsLastFileAsksNoHistoryOrFigures(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	a.connect(alice)
	a.sync()
	// A run uploaded by hand, which the history search would list COROS's month for.
	old, _ := a.old(1, 300*24*time.Hour)
	alice.uploadWorkout(old)
	conn, user := a.connection(alice)

	fresh := a.run(2, time.Hour)
	disabled, listsAfter, detailsAfter := false, 0, 0
	src := &stubSource{
		list: func(from, to time.Time) ([]coros.Activity, error) {
			if disabled {
				listsAfter++
			}
			return []coros.Activity{{ID: fresh.ID, SportType: 100, Start: fresh.Start}}, nil
		},
		files: func(coros.Activity) ([][]byte, error) {
			// The admin disables the account while the last file comes in.
			setDisabledAt(t, a.m, user, true, a.now)
			disabled = true
			return [][]byte{fresh.File}, nil
		},
		detail: func(context.Context, coros.Activity) (*coros.Detail, error) {
			if disabled {
				detailsAfter++
			}
			return &coros.Detail{Reply: "Activity Details"}, nil
		},
	}
	res, err := a.m.SyncSource(t.Context(), conn, src, testsupport.NewFileRepo(t), a.now, user)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Imported, "the file already fetched is kept")
	assert.Zero(t, listsAfter, "no history is listed after the disable")
	assert.Zero(t, detailsAfter, "no figures are asked for after the disable")
	assert.Zero(t, res.Matched)
	assert.Zero(t, res.Detailed)

	// Once enabled, the next sync asks for both.
	setDisabledAt(t, a.m, user, false, a.now)
	disabled = true
	_, err = a.m.SyncSource(t.Context(), conn, src, testsupport.NewFileRepo(t), a.now, user)
	require.NoError(t, err)
	assert.Positive(t, listsAfter, "COROS is listed again")
	assert.Positive(t, detailsAfter, "the figures are asked for")
}

func TestASyncWhoseTimeRunsOutAtTheHistorysDisabledCheckFinishes(t *testing.T) {
	a := newSourcesAPI(t)
	alice := a.user("alice@example.com")
	a.connect(alice)
	a.sync()
	old, _ := a.old(1, 300*24*time.Hour)
	alice.uploadWorkout(old)
	conn, user := a.connection(alice)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	historyLists := 0
	src := &stubSource{
		list: func(from, to time.Time) ([]coros.Activity, error) {
			if to.After(a.now.Add(-24 * time.Hour)) {
				return nil, nil
			}
			// The history's month is too full for one list, and the sync's time runs out as COROS says so:
			// the next thing it does is ask whether the account is disabled.
			historyLists++
			cancel()
			return nil, coros.ErrTooMany
		},
		files: func(coros.Activity) ([][]byte, error) { return nil, nil },
	}
	res, err := a.m.SyncSource(ctx, conn, src, testsupport.NewFileRepo(t), a.now, user)
	require.NoError(t, err, "running out of time in the history search doesn't fail the sync, which would retry and could go dead")
	assert.Equal(t, 1, historyLists, "nothing is listed once the time is gone")
	assert.Contains(t, res.MatchProblem, context.Canceled.Error())
	_, err = a.m.SourceConnectionByKind(t.Context(), coros.Kind, user)
	require.NoError(t, err)
	assert.Contains(t, a.sources(alice).Connections[0].LastError, "history", "the connection says why")
}
