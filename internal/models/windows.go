package models

import (
	"cmp"
	"context"
	"log"
	"math"
	"slices"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
	"github.com/jackc/pgx/v5/pgtype"
)

// Window limits a listing to workouts starting in [From, To); a zero end is open.
// Weather narrows it further by conditions where a listing honours it: Workouts, BestSegments, Routes and Route do; the rest ignore it, and their handlers never set it.
type Window struct {
	From, To time.Time
	Weather  WeatherFilter
}

// Far-off bounds stand in for an open end, so one query serves both; UTC because SQLite compares timestamps as text.
var (
	windowStart = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	windowEnd   = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
)

func (w Window) Contains(t time.Time) bool {
	return (w.From.IsZero() || !t.Before(w.From)) && (w.To.IsZero() || t.Before(w.To))
}

func (w Window) bounds() (from, to pgtype.Timestamptz) {
	f, t := windowStart, windowEnd
	if !w.From.IsZero() {
		f = w.From.UTC()
	}
	if !w.To.IsZero() {
		t = w.To.UTC()
	}
	return pgtype.Timestamptz{Time: f, Valid: true}, pgtype.Timestamptz{Time: t, Valid: true}
}

// WorkoutQuery pages through a window of the workout list, newest first; a zero Limit returns the rest of the window.
type WorkoutQuery struct {
	Window
	Limit, Offset int32
}

func (m *storeModel) Workouts(ctx context.Context, query WorkoutQuery, userToken *tokens.UserToken) ([]*Workout, error) {
	querier, err := m.store.GetQuerier()
	if err != nil {
		log.Printf("could not get a querier: %v", err)
		return nil, err
	}
	from, to := query.bounds()
	limit, offset := query.Limit, query.Offset
	if limit == 0 {
		limit = math.MaxInt32
	}
	keep, err := weatherKeeps(ctx, querier, userToken.ID, query.Window)
	if err != nil {
		return nil, err
	}
	// Filtered by weather, the page is cut in Go from the whole window.
	if keep != nil {
		limit, offset = math.MaxInt32, 0
	}
	workouts, err := querier.ListWorkoutsByUserInWindow(ctx, &db.ListWorkoutsByUserInWindowParams{
		UserID:     userToken.ID,
		WindowFrom: from,
		WindowTo:   to,
		PageLimit:  limit,
		PageOffset: offset,
	})
	if err != nil {
		log.Printf("Could not get workouts: %v", err)
		return nil, err
	}
	if keep == nil {
		return workouts, nil
	}
	kept := make([]*Workout, 0, len(keep))
	for _, w := range workouts {
		if keep[w.ID] {
			kept = append(kept, w)
		}
	}
	return page(kept, query.Limit, query.Offset), nil
}

// page is all's [offset, offset+limit), as OFFSET and LIMIT would give it; a zero limit is the rest.
func page[T any](all []T, limit, offset int32) []T {
	if int(offset) >= len(all) {
		return all[:0]
	}
	all = all[offset:]
	if limit > 0 && int(limit) < len(all) {
		all = all[:limit]
	}
	return all
}

// LongestWorkout is the workout that went farthest, or lasted longest, of one sport's counted workouts in a window.
type LongestWorkout struct {
	WorkoutID     int32     `json:"workout_id"`
	WorkoutName   string    `json:"workout_name"`
	StartTime     time.Time `json:"start_time"`
	DistanceMiles *float64  `json:"distance_miles"`
	TimeSeconds   *float64  `json:"time_seconds"`
}

// SportTotals sums one sport's counted workouts in a window.
type SportTotals struct {
	Sport         string  `json:"sport"`
	Workouts      int64   `json:"workouts"`
	DistanceMiles float64 `json:"distance_miles"`
	TimeSeconds   float64 `json:"time_seconds"`
	// The two can be different workouts; each is null when no workout states that figure.
	LongestByDistance *LongestWorkout `json:"longest_by_distance"`
	LongestByTime     *LongestWorkout `json:"longest_by_time"`
}

// add counts one workout; a tie for longest stays with whichever add saw first.
func (s *SportTotals) add(r *db.ListCountedWorkoutsInWindowRow) {
	s.Workouts++
	distance := countedDistance(r)
	longest := func() *LongestWorkout {
		return &LongestWorkout{WorkoutID: r.ID, WorkoutName: r.Name, StartTime: r.StartTime.Time, DistanceMiles: distance, TimeSeconds: r.TimeSeconds}
	}
	if d := distance; d != nil {
		s.DistanceMiles += *d
		if *d > 0 && (s.LongestByDistance == nil || *d > *s.LongestByDistance.DistanceMiles) {
			s.LongestByDistance = longest()
		}
	}
	if t := r.TimeSeconds; t != nil {
		s.TimeSeconds += *t
		if *t > 0 && (s.LongestByTime == nil || *t > *s.LongestByTime.TimeSeconds) {
			s.LongestByTime = longest()
		}
	}
}

// countedDistance is what a total counts a workout as: its own distance, or for an excluded one the query let in (a jittery run on a route), its route's length.
func countedDistance(r *db.ListCountedWorkoutsInWindowRow) *float64 {
	if r.ExcludedReason != "" {
		return r.JitterRouteMiles
	}
	return r.DistanceMiles
}

// listCounted is every workout a total counts that starts in the window.
func listCounted(ctx context.Context, q db.Querier, window Window, userToken *tokens.UserToken) ([]*db.ListCountedWorkoutsInWindowRow, error) {
	from, to := window.bounds()
	return q.ListCountedWorkoutsInWindow(ctx, &db.ListCountedWorkoutsInWindowParams{UserID: userToken.ID, JitteryReason: workouts.ExcludedJitteryTrack, WindowFrom: from, WindowTo: to})
}

// sumBySport totals rows per sport, most workouts first.
func sumBySport(rows []*db.ListCountedWorkoutsInWindowRow) []*SportTotals {
	sports := []*SportTotals{}
	for _, r := range rows {
		i := slices.IndexFunc(sports, func(s *SportTotals) bool { return s.Sport == r.Sport })
		if i < 0 {
			sports = append(sports, &SportTotals{Sport: r.Sport})
			i = len(sports) - 1
		}
		sports[i].add(r)
	}
	slices.SortFunc(sports, func(a, b *SportTotals) int {
		return cmp.Or(cmp.Compare(b.Workouts, a.Workouts), cmp.Compare(a.Sport, b.Sport))
	})
	return sports
}

type WorkoutTotals struct {
	Sports []*SportTotals `json:"sports"`
	// FirstStartTime is the earliest workout listed in the window, counted or not, so a client can offer the years there are; null when there's none.
	FirstStartTime *time.Time `json:"first_start_time"`
}

func (m *storeModel) WorkoutTotals(ctx context.Context, window Window, userToken *tokens.UserToken) (*WorkoutTotals, error) {
	querier, err := m.store.GetQuerier()
	if err != nil {
		log.Printf("could not get a querier: %v", err)
		return nil, err
	}
	from, to := window.bounds()
	rows, err := listCounted(ctx, querier, window, userToken)
	if err != nil {
		log.Printf("Could not total workouts: %v", err)
		return nil, err
	}
	totals := &WorkoutTotals{Sports: sumBySport(rows)}
	first, err := querier.FirstWorkoutStartInWindow(ctx, &db.FirstWorkoutStartInWindowParams{UserID: userToken.ID, WindowFrom: from, WindowTo: to})
	switch {
	case IsNotFound(err):
	case err != nil:
		log.Printf("Could not find the first workout: %v", err)
		return nil, err
	case first.Valid:
		totals.FirstStartTime = &first.Time
	}
	return totals, nil
}
