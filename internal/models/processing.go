package models

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/filerepo"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
	"github.com/jackc/pgx/v5/pgtype"
)

// readRun parses an activity file's stored content, and records why on the file when that can't succeed.
func (m *storeModel) readRun(ctx context.Context, activityFileID int32, userToken *tokens.UserToken, fileRepo filerepo.FileRepo) (*workouts.Run, error) {
	run, err := m.parseFile(ctx, activityFileID, userToken, fileRepo)
	if err != nil {
		m.noteParseFailure(ctx, activityFileID, err, userToken)
	}
	return run, err
}

func (m *storeModel) parseFile(ctx context.Context, activityFileID int32, userToken *tokens.UserToken, fileRepo filerepo.FileRepo) (*workouts.Run, error) {
	content, err := m.GetActivityFileContent(ctx, activityFileID, userToken, fileRepo)
	if err != nil {
		log.Printf("Could not get activity file content: %v", err)
		return nil, err
	}
	defer func() { _ = content.Close() }()

	run, err := workouts.ReadActivityFile(content)
	if err != nil {
		log.Printf("Could not parse activity file: %v", err)
		return nil, err
	}
	return run, nil
}

func (m *storeModel) CreateWorkoutFromActivityFile(ctx context.Context, activityFileID int32, userToken *tokens.UserToken, fileRepo filerepo.FileRepo) (*Workout, bool, error) {
	existing, err := m.GetWorkoutsByActivityFile(ctx, activityFileID, userToken)
	if err != nil {
		return nil, false, err
	}
	if len(existing) > 0 {
		log.Printf("Activity file %d already has workout %d", activityFileID, existing[0].ID)
		return existing[0], false, nil
	}

	run, err := m.readRun(ctx, activityFileID, userToken, fileRepo)
	if err != nil {
		return nil, false, err
	}

	var saved *Workout
	created := true
	err = m.store.InTx(ctx, func(q db.Querier) error {
		// The check above ran outside the transaction, and a sync and an upload can be making the same file's workout at once: under the user's lock, look again.
		if err := q.LockUser(ctx, userToken.ID); err != nil {
			return err
		}
		already, err := q.GetWorkoutsByActivityFile(ctx, &db.GetWorkoutsByActivityFileParams{ActivityFileID: &activityFileID, UserID: userToken.ID})
		if err != nil {
			return err
		}
		if len(already) > 0 {
			saved, created = already[0], false
			return nil
		}
		s := run.Summary
		saved, err = q.CreateWorkout(ctx, &db.CreateWorkoutParams{
			DistanceMiles:    finiteOrNil(s.DistanceMiles),
			TimeSeconds:      finiteOrNil(s.TimeSeconds),
			SpeedMph:         finiteOrNil(s.SpeedMph),
			PaceMinPerMile:   finiteOrNil(s.PaceMinPerMile),
			StartTime:        pgtype.Timestamptz{Time: s.StartTime.UTC(), Valid: true},
			EndTime:          pgtype.Timestamptz{Time: s.EndTime.UTC(), Valid: true},
			ActivityFileID:   &activityFileID,
			UserID:           userToken.ID,
			ProcessorVersion: workouts.ProcessorVersion,
			Sport:            s.Sport,
			SubSport:         s.SubSport,
			ExcludedReason:   s.ExcludedReason,
			Source:           s.Source,
			Name:             s.Name(),
			Place:            s.Place,
			Timezone:         s.Timezone,
			UtcOffsetSeconds: s.UTCOffsetSeconds,
		})
		if err != nil {
			return err
		}
		if err := storeDerived(ctx, q, saved.ID, run, userToken); err != nil {
			return err
		}
		if err := clearParseFailure(ctx, q, activityFileID, userToken); err != nil {
			return err
		}
		saved, err = storeFigures(ctx, q, saved.ID, run, userToken)
		return err
	})
	if err != nil {
		log.Printf("Could not create workout from activity file %d: %v", activityFileID, err)
		return nil, false, err
	}
	return saved, created, nil
}

// Corrections are the user's fixes to what an activity file says; reprocessing applies them over the file, so they survive it.
type Corrections struct {
	// Sport wins over the file's (a FIT name such as "walking"); empty keeps the file's.
	Sport string `json:"sport"`
	// ExcludedReason keeps the workout out of best efforts, routes and stats, e.g. "ran with a friend"; empty counts it, unless processing excluded it.
	ExcludedReason string `json:"excluded_reason"`
	// Name is the user's title for the workout, which wins over the derived name; empty gives the derived one back.
	Name string `json:"name"`
}

// MaxExcludedReasonLength matches the excluded_reason and user_excluded_reason columns.
const MaxExcludedReasonLength = 64

// MaxWorkoutNameLength is a user's title for a workout, as long as a route's or stretch's name.
const MaxWorkoutNameLength = 100

// InvalidCorrectionsError says why corrections can't be kept, in words fit for whoever sent them.
type InvalidCorrectionsError struct{ reason string }

func (e *InvalidCorrectionsError) Error() string { return e.reason }

// Normalized is the corrections trimmed, or an *InvalidCorrectionsError for a sport FIT doesn't name or a reason or title too long.
// PUT /workouts/{id}/corrections and an import both go through it, so an archive can't put in what the endpoint would refuse.
func (c Corrections) Normalized() (Corrections, error) {
	c.Sport = strings.TrimSpace(c.Sport)
	c.ExcludedReason = strings.TrimSpace(c.ExcludedReason)
	c.Name = strings.TrimSpace(c.Name)
	if c.Sport != "" && !workouts.KnownSport(c.Sport) {
		return c, &InvalidCorrectionsError{fmt.Sprintf("unknown sport %q: use a FIT sport name such as running, walking or cycling", c.Sport)}
	}
	if utf8.RuneCountInString(c.ExcludedReason) > MaxExcludedReasonLength {
		return c, &InvalidCorrectionsError{fmt.Sprintf("excluded_reason must be at most %d characters", MaxExcludedReasonLength)}
	}
	if utf8.RuneCountInString(c.Name) > MaxWorkoutNameLength {
		return c, &InvalidCorrectionsError{fmt.Sprintf("name must be at most %d characters", MaxWorkoutNameLength)}
	}
	return c, nil
}

func correctionsOf(w *Workout) Corrections {
	return Corrections{Sport: w.SportOverride, ExcludedReason: w.UserExcludedReason, Name: w.NameOverride}
}

// name is the user's title if they gave one, else the name derived from the corrected summary.
func (c Corrections) name(s *workouts.RunSummary) string {
	if c.Name != "" {
		return c.Name
	}
	return s.Name()
}

// apply leaves the file's sub-sport alone, so a treadmill session corrected to a walk is still indoors.
func (c Corrections) apply(s *workouts.RunSummary) {
	if c.Sport != "" {
		s.Sport = c.Sport
	}
	// Processing's reason says the data can't be trusted, which is the more useful thing to show.
	if s.ExcludedReason == "" {
		s.ExcludedReason = c.ExcludedReason
	}
}

// ReprocessWorkout rebuilds everything derived from the workout's activity file (summary, segments) with its corrections applied, and stamps the current ProcessorVersion.
func (m *storeModel) ReprocessWorkout(ctx context.Context, workoutID int32, userToken *tokens.UserToken, fileRepo filerepo.FileRepo) (*Workout, error) {
	workout, err := m.Workout(ctx, workoutID, userToken)
	if err != nil {
		return nil, err
	}
	return m.rebuild(ctx, workout, correctionsOf(workout), userToken, fileRepo)
}

// CorrectWorkout replaces the workout's corrections and reprocesses it with them in the same transaction.
func (m *storeModel) CorrectWorkout(ctx context.Context, workoutID int32, corrections Corrections, userToken *tokens.UserToken, fileRepo filerepo.FileRepo) (*Workout, error) {
	workout, err := m.Workout(ctx, workoutID, userToken)
	if err != nil {
		return nil, err
	}
	return m.rebuild(ctx, workout, corrections, userToken, fileRepo)
}

func (m *storeModel) rebuild(ctx context.Context, workout *Workout, corrections Corrections, userToken *tokens.UserToken, fileRepo filerepo.FileRepo) (*Workout, error) {
	if workout.ActivityFileID == nil {
		return nil, ErrNoActivityFile
	}
	run, err := m.readRun(ctx, *workout.ActivityFileID, userToken, fileRepo)
	if err != nil {
		return nil, err
	}
	corrections.apply(&run.Summary)
	// Being a copy outranks any other reason: it says why there are two, and that the other one counts.
	if workout.DuplicateOf != nil {
		original, err := m.Workout(ctx, *workout.DuplicateOf, userToken)
		switch {
		case err == nil:
			run.Summary.ExcludedReason = duplicateReason(original.Source)
		case !IsNotFound(err):
			return nil, err
		}
		// A deleted original counts this one again; duplicate detection clears the mark.
	}

	var updated *Workout
	err = m.store.InTx(ctx, func(q db.Querier) error {
		s := run.Summary
		updated, err = q.UpdateWorkoutDerived(ctx, &db.UpdateWorkoutDerivedParams{
			ID:                 workout.ID,
			UserID:             userToken.ID,
			DistanceMiles:      finiteOrNil(s.DistanceMiles),
			TimeSeconds:        finiteOrNil(s.TimeSeconds),
			SpeedMph:           finiteOrNil(s.SpeedMph),
			PaceMinPerMile:     finiteOrNil(s.PaceMinPerMile),
			StartTime:          pgtype.Timestamptz{Time: s.StartTime.UTC(), Valid: true},
			EndTime:            pgtype.Timestamptz{Time: s.EndTime.UTC(), Valid: true},
			ProcessorVersion:   workouts.ProcessorVersion,
			Sport:              s.Sport,
			SubSport:           s.SubSport,
			ExcludedReason:     s.ExcludedReason,
			Source:             s.Source,
			SportOverride:      corrections.Sport,
			UserExcludedReason: corrections.ExcludedReason,
			NameOverride:       corrections.Name,
			// Named after the corrections, so a run corrected to a walk is called one, and the user's title wins over both.
			Name:             corrections.name(&s),
			Place:            s.Place,
			Timezone:         s.Timezone,
			UtcOffsetSeconds: s.UTCOffsetSeconds,
		})
		if err != nil {
			return err
		}
		// Weather was asked for the span the workout had; for another span it's the wrong hours, and dropping it has the next sweep ask again.
		if !sameSecond(workout.StartTime, updated.StartTime) || !sameSecond(workout.EndTime, updated.EndTime) {
			if err := q.DeleteWorkoutWeather(ctx, &db.DeleteWorkoutWeatherParams{WorkoutID: workout.ID, UserID: userToken.ID}); err != nil {
				return err
			}
		}
		if err := storeDerived(ctx, q, workout.ID, run, userToken); err != nil {
			return err
		}
		if err := clearParseFailure(ctx, q, *workout.ActivityFileID, userToken); err != nil {
			return err
		}
		updated, err = storeFigures(ctx, q, workout.ID, run, userToken)
		return err
	})
	if err != nil {
		log.Printf("Could not reprocess workout %d: %v", workout.ID, err)
		return nil, err
	}
	return updated, nil
}

// sameSecond compares stored times no finer than the databases agree on.
func sameSecond(a, b pgtype.Timestamptz) bool {
	return a.Valid == b.Valid && a.Time.Truncate(time.Second).Equal(b.Time.Truncate(time.Second))
}

// storeDerived replaces everything computed from the run's records (segments, series, track, stretch efforts); replacing the whole segment set drops distances and durations no longer standard.
func storeDerived(ctx context.Context, q db.Querier, workoutID int32, run *workouts.Run, userToken *tokens.UserToken) error {
	if err := q.DeleteSegmentsByWorkout(ctx, &db.DeleteSegmentsByWorkoutParams{WorkoutID: workoutID, UserID: userToken.ID}); err != nil {
		return err
	}
	if err := addSegments(ctx, q, workoutID, run, userToken); err != nil {
		return err
	}
	built := workouts.BuildSeries(run, workouts.MaxSeriesPoints)
	series, err := json.Marshal(built)
	if err != nil {
		return fmt.Errorf("encoding series for workout %d: %w", workoutID, err)
	}
	if err := q.UpsertWorkoutSeries(ctx, &db.UpsertWorkoutSeriesParams{WorkoutID: workoutID, UserID: userToken.ID, Series: series}); err != nil {
		return err
	}
	if err := storeTrack(ctx, q, workoutID, run, userToken); err != nil {
		return err
	}
	return storeStretchEfforts(ctx, q, workoutID, run, built, userToken)
}

// WorkoutSeries returns the stored series JSON; ErrNoSeries for a workout with nothing recorded (hand-entered, or not yet reprocessed).
func (m *storeModel) WorkoutSeries(ctx context.Context, workoutID int32, userToken *tokens.UserToken) ([]byte, error) {
	if _, err := m.Workout(ctx, workoutID, userToken); err != nil {
		return nil, err
	}
	querier, err := m.store.GetQuerier()
	if err != nil {
		return nil, err
	}
	series, err := querier.GetWorkoutSeries(ctx, &db.GetWorkoutSeriesParams{WorkoutID: workoutID, UserID: userToken.ID})
	if IsNotFound(err) {
		return nil, ErrNoSeries
	}
	return series, err
}

// addSegments stores best efforts for outdoor runs and walks, less any faster than the sport allows; anything else keeps none, so neither a ride nor a treadmill run tops a running leaderboard.
func addSegments(ctx context.Context, q db.Querier, workoutID int32, run *workouts.Run, userToken *tokens.UserToken) error {
	if !run.Summary.Scored() {
		return nil
	}
	segments := workouts.Plausible(run.Summary.Sport, append(workouts.FastestSegments(run, workouts.StandardDistances), workouts.FarthestEfforts(run, workouts.StandardDurations)...))
	for _, seg := range segments {
		_, err := q.CreateWorkoutSegment(ctx, &db.CreateWorkoutSegmentParams{
			WorkoutID:          workoutID,
			UserID:             userToken.ID,
			Name:               seg.Name,
			Kind:               seg.Kind,
			DistanceMeters:     seg.Distance.Meters,
			DurationSeconds:    seg.Duration.Seconds(),
			StartOffsetSeconds: seg.StartOffset().Seconds(),
			EndOffsetSeconds:   seg.EndOffset().Seconds(),
		})
		if err != nil {
			log.Printf("Could not create %s segment for workout %d: %v", seg.Name, workoutID, err)
			return err
		}
	}
	return nil
}

// Missing FIT fields decode as NaN and zero distance yields an infinite pace; neither survives JSON encoding, so store them as NULL.
func finiteOrNil(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}
