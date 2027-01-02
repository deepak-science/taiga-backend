package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/weather"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
	"github.com/jackc/pgx/v5/pgtype"
)

const JobFetchWeather = "fetch_weather"

// weatherSweepSize caps the workouts one sweep queues for each source, which paces a backfill to a couple of hundred requests an hour.
const weatherSweepSize = 100

// ErrNoWeather means no source has answered for the workout: it has no track, weather is off, or the fetch is still to come.
var ErrNoWeather = errors.New("workout has no weather")

// WeatherReading is one source's answer for a workout.
type WeatherReading struct {
	Source          string             `json:"source"`
	FetchedAt       time.Time          `json:"fetched_at"`
	Start           weather.Conditions `json:"start"`
	End             weather.Conditions `json:"end"`
	PrecipitationMM float64            `json:"precipitation_mm"`
}

// WorkoutWeather is the reading from the best source the workout has, with every source's under Sources, best first.
type WorkoutWeather struct {
	*WeatherReading
	Sources []*WeatherReading `json:"sources"`
}

// EnqueueWeatherDue queues a fetch for every user's tracked workouts that some source should have by now and doesn't.
// It is the first fetch for a new run, the later look once a slower source has caught up, and the backfill.
func (m *storeModel) EnqueueWeatherDue(ctx context.Context, now time.Time) (int64, error) {
	querier, err := m.store.GetQuerier()
	if err != nil {
		return 0, err
	}
	var queued int64
	for _, source := range weather.Sources {
		n, err := querier.EnqueueWeatherDue(ctx, &db.EnqueueWeatherDueParams{
			RunAt:   timestamptz(now),
			EndedBy: timestamptz(now.Add(-source.MinAge)),
			Source:  source.Name,
			AtMost:  weatherSweepSize,
		})
		if err != nil {
			return queued, err
		}
		queued += n
	}
	return queued, nil
}

func (m *storeModel) EnqueueFetchWeather(ctx context.Context, workoutID int32, now time.Time, userToken *tokens.UserToken) error {
	querier, err := m.store.GetQuerier()
	if err != nil {
		return err
	}
	return querier.EnqueueFetchWeather(ctx, &db.EnqueueFetchWeatherParams{UserID: userToken.ID, WorkoutID: &workoutID, RunAt: timestamptz(now)})
}

// FetchWeather asks each source the workout is old enough for and has no reading from, or one for a span it no longer has.
// A source with nothing yet is skipped without error; the next sweep asks again.
func (m *storeModel) FetchWeather(ctx context.Context, workoutID int32, provider weather.Provider, now time.Time, userToken *tokens.UserToken) error {
	workout, err := m.Workout(ctx, workoutID, userToken)
	if err != nil {
		return err
	}
	querier, err := m.store.GetQuerier()
	if err != nil {
		return err
	}
	raw, err := querier.GetWorkoutTrack(ctx, &db.GetWorkoutTrackParams{WorkoutID: workoutID, UserID: userToken.ID})
	if IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var track workouts.Track
	if err := json.Unmarshal(raw, &track); err != nil {
		return fmt.Errorf("decoding track of workout %d: %w", workoutID, err)
	}
	if len(track.Points) == 0 || !workout.StartTime.Valid || !workout.EndTime.Valid {
		return nil
	}
	lat, lon := weather.Round(track.Points[0][0], track.Points[0][1])
	start, end := workout.StartTime.Time, workout.EndTime.Time

	rows, err := querier.ListWorkoutWeather(ctx, &db.ListWorkoutWeatherParams{WorkoutID: workoutID, UserID: userToken.ID})
	if err != nil {
		return err
	}
	current := map[string]bool{}
	for _, row := range rows {
		current[row.Source] = row.AskedStart.Time.Equal(start) && row.AskedEnd.Time.Equal(end) && row.Latitude == lat && row.Longitude == lon
	}
	for _, source := range weather.Sources {
		if current[source.Name] || now.Sub(end) < source.MinAge {
			continue
		}
		reading, err := provider.Lookup(ctx, source.Name, lat, lon, start, end)
		if errors.Is(err, weather.ErrNotYet) {
			continue
		}
		if err != nil {
			return fmt.Errorf("weather for workout %d from %s: %w", workoutID, source.Name, err)
		}
		row := &db.UpsertWorkoutWeatherParams{
			WorkoutID:             workoutID,
			Source:                source.Name,
			UserID:                userToken.ID,
			FetchedAt:             timestamptz(now),
			Latitude:              lat,
			Longitude:             lon,
			AskedStart:            timestamptz(start),
			AskedEnd:              timestamptz(end),
			StartTemperatureC:     reading.Start.TemperatureC,
			StartDewPointC:        reading.Start.DewPointC,
			StartHumidityPct:      reading.Start.HumidityPct,
			StartWindSpeedMps:     reading.Start.WindSpeedMPS,
			StartWindDirectionDeg: reading.Start.WindDirectionDeg,
			StartCloudCoverPct:    reading.Start.CloudCoverPct,
			EndTemperatureC:       reading.End.TemperatureC,
			EndDewPointC:          reading.End.DewPointC,
			EndHumidityPct:        reading.End.HumidityPct,
			EndWindSpeedMps:       reading.End.WindSpeedMPS,
			EndWindDirectionDeg:   reading.End.WindDirectionDeg,
			EndCloudCoverPct:      reading.End.CloudCoverPct,
			PrecipitationMm:       reading.PrecipitationMM,
		}
		// The lookup ran outside any transaction; the workout may have been deleted or reprocessed to another span meanwhile, and its reading would be an orphan or a wrong one.
		err = m.store.InTx(ctx, func(q db.Querier) error {
			found, err := q.GetWorkout(ctx, &db.GetWorkoutParams{ID: workoutID, UserID: userToken.ID})
			if IsNotFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if !found.StartTime.Time.Equal(start) || !found.EndTime.Time.Equal(end) {
				return nil
			}
			return q.UpsertWorkoutWeather(ctx, row)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// WorkoutWeather returns the workout's weather; ErrNoWeather when no source has answered for it.
func (m *storeModel) WorkoutWeather(ctx context.Context, workoutID int32, userToken *tokens.UserToken) (*WorkoutWeather, error) {
	if _, err := m.Workout(ctx, workoutID, userToken); err != nil {
		return nil, err
	}
	querier, err := m.store.GetQuerier()
	if err != nil {
		return nil, err
	}
	rows, err := querier.ListWorkoutWeather(ctx, &db.ListWorkoutWeatherParams{WorkoutID: workoutID, UserID: userToken.ID})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNoWeather
	}
	readings := make([]*WeatherReading, len(rows))
	for i, row := range rows {
		readings[i] = &WeatherReading{
			Source:    row.Source,
			FetchedAt: row.FetchedAt.Time,
			Start: weather.Conditions{
				TemperatureC:     row.StartTemperatureC,
				DewPointC:        row.StartDewPointC,
				HumidityPct:      row.StartHumidityPct,
				WindSpeedMPS:     row.StartWindSpeedMps,
				WindDirectionDeg: row.StartWindDirectionDeg,
				CloudCoverPct:    row.StartCloudCoverPct,
			},
			End: weather.Conditions{
				TemperatureC:     row.EndTemperatureC,
				DewPointC:        row.EndDewPointC,
				HumidityPct:      row.EndHumidityPct,
				WindSpeedMPS:     row.EndWindSpeedMps,
				WindDirectionDeg: row.EndWindDirectionDeg,
				CloudCoverPct:    row.EndCloudCoverPct,
			},
			PrecipitationMM: row.PrecipitationMm,
		}
	}
	sort.SliceStable(readings, func(i, j int) bool {
		return weather.Rank(readings[i].Source) < weather.Rank(readings[j].Source)
	})
	return &WorkoutWeather{WeatherReading: readings[0], Sources: readings}, nil
}

// WeatherSummary is the weather a workout list shows beside each workout: the best source's reading, the mean of its start and end.
type WeatherSummary struct {
	TemperatureC float64 `json:"temperature_c"`
	WindSpeedMPS float64 `json:"wind_speed_mps"`
	// WindDirectionDeg is where the wind came from, clockwise from north, as the mean of the two wind vectors; nil when they cancel, as in calm air.
	WindDirectionDeg *float64 `json:"wind_direction_deg"`
}

// WeatherSummaries gives the summary for each of the listed workouts that some source has answered for, keyed by workout id, in one query whatever the list's length.
func (m *storeModel) WeatherSummaries(ctx context.Context, listed []*Workout, userToken *tokens.UserToken) (map[int32]*WeatherSummary, error) {
	wanted := map[int32]bool{}
	var from, to time.Time
	for _, w := range listed {
		if !w.StartTime.Valid {
			continue
		}
		wanted[w.ID] = true
		start := w.StartTime.Time.UTC()
		if from.IsZero() || start.Before(from) {
			from = start
		}
		if to.IsZero() || start.After(to) {
			to = start
		}
	}
	summaries := map[int32]*WeatherSummary{}
	if len(wanted) == 0 {
		return summaries, nil
	}
	querier, err := m.store.GetQuerier()
	if err != nil {
		return nil, err
	}
	all, err := bestSummaries(ctx, querier, userToken.ID, timestamptz(from), timestamptz(to))
	if err != nil {
		return nil, err
	}
	for id, s := range all {
		if wanted[id] {
			summaries[id] = s
		}
	}
	return summaries, nil
}

// bestSummaries summarises the best source's reading for each of the user's workouts starting in [from, to], keyed by workout id.
func bestSummaries(ctx context.Context, q db.Querier, userID int32, from, to pgtype.Timestamptz) (map[int32]*WeatherSummary, error) {
	rows, err := q.ListWorkoutWeatherInWindow(ctx, &db.ListWorkoutWeatherInWindowParams{
		UserID:     userID,
		WindowFrom: from,
		WindowTo:   to,
	})
	if err != nil {
		return nil, err
	}
	best := map[int32]*db.ListWorkoutWeatherInWindowRow{}
	for _, row := range rows {
		if held, ok := best[row.WorkoutID]; !ok || weather.Rank(row.Source) < weather.Rank(held.Source) {
			best[row.WorkoutID] = row
		}
	}
	summaries := make(map[int32]*WeatherSummary, len(best))
	for id, row := range best {
		summaries[id] = summarizeWeather(
			weather.Conditions{TemperatureC: row.StartTemperatureC, WindSpeedMPS: row.StartWindSpeedMps, WindDirectionDeg: row.StartWindDirectionDeg},
			weather.Conditions{TemperatureC: row.EndTemperatureC, WindSpeedMPS: row.EndWindSpeedMps, WindDirectionDeg: row.EndWindDirectionDeg},
		)
	}
	return summaries, nil
}

// WeatherFilter keeps the workouts whose weather, as the list's summary gives it (WeatherSummary), is in range: each bound is optional, a minimum inclusive and a maximum exclusive, like a Window's ends, so bands tile.
// A workout no source has answered for never passes a filter that sets a bound.
type WeatherFilter struct {
	MinTemperatureC, MaxTemperatureC *float64
	MinWindSpeedMPS, MaxWindSpeedMPS *float64
}

// IsZero is whether the filter sets no bound, and so keeps everything.
func (f WeatherFilter) IsZero() bool {
	return f == WeatherFilter{}
}

// Matches is whether a workout with this summary passes; nil, no weather, passes only a filter with no bounds.
func (f WeatherFilter) Matches(s *WeatherSummary) bool {
	if f.IsZero() {
		return true
	}
	if s == nil {
		return false
	}
	return inRange(s.TemperatureC, f.MinTemperatureC, f.MaxTemperatureC) && inRange(s.WindSpeedMPS, f.MinWindSpeedMPS, f.MaxWindSpeedMPS)
}

func inRange(v float64, lo, hi *float64) bool {
	return (lo == nil || v >= *lo) && (hi == nil || v < *hi)
}

// weatherKeeps gives the ids of the window's workouts that pass its weather filter, or nil, keeping everything, when it sets none.
// The filter is applied in Go, over one read of the window's readings, so the best source is picked by weather.Rank in one place.
func weatherKeeps(ctx context.Context, q db.Querier, userID int32, window Window) (map[int32]bool, error) {
	if window.Weather.IsZero() {
		return nil, nil
	}
	from, to := window.bounds()
	summaries, err := bestSummaries(ctx, q, userID, from, to)
	if err != nil {
		return nil, err
	}
	keep := map[int32]bool{}
	for id, s := range summaries {
		if window.Weather.Matches(s) {
			keep[id] = true
		}
	}
	return keep, nil
}

// calmWind is the mean wind, in m/s, below which its direction says nothing.
const calmWind = 0.05

// summarizeWeather takes the mean of the start and end: temperature and wind speed plainly, the direction as the mean of the two wind vectors, so north-northeast and north-northwest give north and not south.
func summarizeWeather(start, end weather.Conditions) *WeatherSummary {
	s := &WeatherSummary{
		TemperatureC: (start.TemperatureC + end.TemperatureC) / 2,
		WindSpeedMPS: (start.WindSpeedMPS + end.WindSpeedMPS) / 2,
	}
	var north, east float64
	for _, c := range []weather.Conditions{start, end} {
		rad := c.WindDirectionDeg * math.Pi / 180
		north += c.WindSpeedMPS * math.Cos(rad) / 2
		east += c.WindSpeedMPS * math.Sin(rad) / 2
	}
	if math.Hypot(north, east) >= calmWind {
		deg := math.Mod(math.Atan2(east, north)*180/math.Pi+360, 360)
		s.WindDirectionDeg = &deg
	}
	return s
}
