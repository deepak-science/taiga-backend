package models

import (
	"context"
	"log"
	"math"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
)

type WorkoutSegment = db.WorkoutSegment

// SegmentEffort is a segment plus when its workout started, for leaderboards.
type SegmentEffort = db.ListBestSegmentsByNameRow

// WorkoutComparison is a workout with its segments keyed by distance name, so efforts line up across workouts.
type WorkoutComparison struct {
	Workout  *Workout                   `json:"workout"`
	Segments map[string]*WorkoutSegment `json:"segments"`
}

// WorkoutSegments errors if the workout doesn't belong to the user, so callers can tell "no such workout" from "no segments".
func (m *storeModel) WorkoutSegments(ctx context.Context, workoutID int32, userToken *tokens.UserToken) ([]*WorkoutSegment, error) {
	if _, err := m.Workout(ctx, workoutID, userToken); err != nil {
		return nil, err
	}
	querier, err := m.store.GetQuerier()
	if err != nil {
		log.Printf("could not get a querier: %v", err)
		return nil, err
	}
	segments, err := querier.ListSegmentsByWorkout(ctx, &db.ListSegmentsByWorkoutParams{
		WorkoutID: workoutID,
		UserID:    userToken.ID,
	})
	if err != nil {
		log.Printf("Could not list segments for workout %d: %v", workoutID, err)
		return nil, err
	}
	return segments, nil
}

func (m *storeModel) BestSegments(ctx context.Context, name, sport string, limit int32, window Window, userToken *tokens.UserToken) ([]*SegmentEffort, error) {
	querier, err := m.store.GetQuerier()
	if err != nil {
		log.Printf("could not get a querier: %v", err)
		return nil, err
	}
	from, to := window.bounds()
	keep, err := weatherKeeps(ctx, querier, userToken.ID, window)
	if err != nil {
		return nil, err
	}
	asked := limit
	// Filtered by weather, the best of the whole window are read and the top cut in Go.
	if keep != nil {
		asked = math.MaxInt32
	}
	efforts, err := querier.ListBestSegmentsByName(ctx, &db.ListBestSegmentsByNameParams{
		WindowFrom: from,
		WindowTo:   to,
		UserID:     userToken.ID,
		Name:       name,
		PageLimit:  asked,
		Sport:      sport,
	})
	if err != nil {
		log.Printf("Could not list best %s segments: %v", name, err)
		return nil, err
	}
	if keep == nil {
		return efforts, nil
	}
	kept := make([]*SegmentEffort, 0, limit)
	for _, e := range efforts {
		if keep[e.WorkoutID] {
			kept = append(kept, e)
		}
	}
	return page(kept, limit, 0), nil
}

func (m *storeModel) CompareWorkouts(ctx context.Context, workoutIDs []int32, userToken *tokens.UserToken) ([]*WorkoutComparison, error) {
	comparisons := make([]*WorkoutComparison, 0, len(workoutIDs))
	for _, id := range workoutIDs {
		workout, err := m.Workout(ctx, id, userToken)
		if err != nil {
			return nil, err
		}
		segments, err := m.WorkoutSegments(ctx, id, userToken)
		if err != nil {
			return nil, err
		}
		byName := make(map[string]*WorkoutSegment, len(segments))
		for _, s := range segments {
			byName[s.Name] = s
		}
		comparisons = append(comparisons, &WorkoutComparison{Workout: workout, Segments: byName})
	}
	return comparisons, nil
}
