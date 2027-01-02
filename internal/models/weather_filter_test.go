package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/weather"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
)

func ptr(v float64) *float64 { return &v }

func ids(listed []*models.Workout) []int32 {
	out := make([]int32, len(listed))
	for i, w := range listed {
		out[i] = w.ID
	}
	return out
}

func TestWeatherFilter(t *testing.T) {
	ctx := t.Context()
	alice := newImportSide(t, "alice@example.com")
	steady := func(c, wind float64) weather.Conditions {
		return weather.Conditions{TemperatureC: c, WindSpeedMPS: wind, WindDirectionDeg: 180}
	}

	// Four runs of one route, a day apart; the 1k is fastest on the cold day.
	hot := uploadHeading(t, alice.m, alice.repo, alice.user, 1, north, 300)
	cold := uploadHeading(t, alice.m, alice.repo, alice.user, 2, north, 250)
	hotCalm := uploadHeading(t, alice.m, alice.repo, alice.user, 3, north, 280)
	bare := uploadHeading(t, alice.m, alice.repo, alice.user, 4, north, 260)

	// ERA5 outranks the forecast, so the first run is hot though the forecast had it cold.
	putWeather(t, alice, hot, weather.SourceDefault, steady(10, 2), steady(10, 2))
	putWeather(t, alice, hot, weather.SourceERA5, steady(27, 2), steady(29, 2))
	putWeather(t, alice, cold, weather.SourceDefault, steady(4, 6), steady(6, 6))
	putWeather(t, alice, hotCalm, weather.SourceERA5, steady(26, 1), steady(26, 1))
	require.NoError(t, alice.m.DetectRoutes(ctx, alice.user))

	above25 := models.Window{Weather: models.WeatherFilter{MinTemperatureC: ptr(25)}}
	below10 := models.Window{Weather: models.WeatherFilter{MaxTemperatureC: ptr(10)}}

	t.Run("workouts", func(t *testing.T) {
		all, err := alice.m.Workouts(ctx, models.WorkoutQuery{}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{bare.ID, hotCalm.ID, cold.ID, hot.ID}, ids(all), "no filter keeps the one with no weather")

		got, err := alice.m.Workouts(ctx, models.WorkoutQuery{Window: above25}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{hotCalm.ID, hot.ID}, ids(got))

		got, err = alice.m.Workouts(ctx, models.WorkoutQuery{Window: below10}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{cold.ID}, ids(got), "a workout with no weather never passes a filter")

		// The page is cut after filtering.
		got, err = alice.m.Workouts(ctx, models.WorkoutQuery{Window: above25, Limit: 1, Offset: 1}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{hot.ID}, ids(got))
		got, err = alice.m.Workouts(ctx, models.WorkoutQuery{Window: above25, Limit: 5, Offset: 2}, alice.user)
		require.NoError(t, err)
		assert.Empty(t, got)

		// A maximum is exclusive: the first run's 2 m/s wind is not under 2.
		calm := models.Window{Weather: models.WeatherFilter{MinTemperatureC: ptr(25), MaxWindSpeedMPS: ptr(2)}}
		got, err = alice.m.Workouts(ctx, models.WorkoutQuery{Window: calm}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{hotCalm.ID}, ids(got))
		// And a minimum inclusive: 28°C is the first run's mean.
		got, err = alice.m.Workouts(ctx, models.WorkoutQuery{Window: models.Window{Weather: models.WeatherFilter{MinTemperatureC: ptr(28)}}}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{hot.ID}, ids(got))

		// The time window still applies.
		inWindow := above25
		inWindow.From = hotCalm.StartTime.Time
		got, err = alice.m.Workouts(ctx, models.WorkoutQuery{Window: inWindow}, alice.user)
		require.NoError(t, err)
		assert.Equal(t, []int32{hotCalm.ID}, ids(got))
	})

	t.Run("best efforts", func(t *testing.T) {
		got, err := alice.m.BestSegments(ctx, "1k", workouts.SportRunning, 10, above25, alice.user)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, hotCalm.ID, got[0].WorkoutID, "the fastest hot 1k, not the cold one")
		assert.Equal(t, hot.ID, got[1].WorkoutID)

		got, err = alice.m.BestSegments(ctx, "1k", workouts.SportRunning, 1, above25, alice.user)
		require.NoError(t, err)
		require.Len(t, got, 1, "the limit applies after filtering")
		assert.Equal(t, hotCalm.ID, got[0].WorkoutID)

		got, err = alice.m.BestSegments(ctx, "1k", workouts.SportRunning, 10, below10, alice.user)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, cold.ID, got[0].WorkoutID)
	})

	t.Run("routes", func(t *testing.T) {
		routes, err := alice.m.Routes(ctx, models.Window{}, alice.user)
		require.NoError(t, err)
		require.Len(t, routes, 1)
		assert.Equal(t, 4, routes[0].RunCount)

		routes, err = alice.m.Routes(ctx, above25, alice.user)
		require.NoError(t, err)
		require.Len(t, routes, 1)
		r := routes[0]
		assert.Equal(t, 2, r.RunCount)
		require.NotNil(t, r.BestWorkoutID)
		assert.Equal(t, hotCalm.ID, *r.BestWorkoutID)
		assert.Equal(t, hotCalm.StartTime.Time, r.LatestStartTime.Time)

		detail, err := alice.m.Route(ctx, r.ID, below10, alice.user)
		require.NoError(t, err)
		assert.Equal(t, 1, detail.RunCount)
		assert.Equal(t, []int32{cold.ID}, ids(detail.Workouts))
		require.NotNil(t, detail.BestWorkoutID)
		assert.Equal(t, cold.ID, *detail.BestWorkoutID)

		// A route none of whose runs pass is left out, as for a window.
		freezing := models.Window{Weather: models.WeatherFilter{MaxTemperatureC: ptr(-10)}}
		routes, err = alice.m.Routes(ctx, freezing, alice.user)
		require.NoError(t, err)
		assert.Empty(t, routes)
	})

	t.Run("another user", func(t *testing.T) {
		bob := createUser(t, alice.m, "bob@example.com")
		got, err := alice.m.Workouts(ctx, models.WorkoutQuery{Window: above25}, bob)
		require.NoError(t, err)
		assert.Empty(t, got)
		efforts, err := alice.m.BestSegments(ctx, "1k", workouts.SportRunning, 10, above25, bob)
		require.NoError(t, err)
		assert.Empty(t, efforts)
	})
}

func TestWeatherFilterMatches(t *testing.T) {
	assert.True(t, models.WeatherFilter{}.Matches(nil), "no bounds keep a workout with no weather")
	f := models.WeatherFilter{MinTemperatureC: ptr(0), MaxTemperatureC: ptr(10)}
	assert.False(t, f.Matches(nil))
	assert.True(t, f.Matches(&models.WeatherSummary{TemperatureC: 0}))
	assert.False(t, f.Matches(&models.WeatherSummary{TemperatureC: 10}))
	assert.False(t, f.Matches(&models.WeatherSummary{TemperatureC: -0.5}))
}
