package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/weather"
)

func putWeather(t *testing.T, s *importSide, w *models.Workout, source string, start, end weather.Conditions) {
	t.Helper()
	require.NoError(t, s.q.UpsertWorkoutWeather(t.Context(), &db.UpsertWorkoutWeatherParams{
		WorkoutID: w.ID, Source: source, UserID: s.user.ID, FetchedAt: w.EndTime, AskedStart: w.StartTime, AskedEnd: w.EndTime,
		StartTemperatureC: start.TemperatureC, StartWindSpeedMps: start.WindSpeedMPS, StartWindDirectionDeg: start.WindDirectionDeg,
		EndTemperatureC: end.TemperatureC, EndWindSpeedMps: end.WindSpeedMPS, EndWindDirectionDeg: end.WindDirectionDeg,
	}))
}

func TestWeatherSummaries(t *testing.T) {
	alice := newImportSide(t, "alice@example.com")
	first := alice.upload(t, testsupport.EncodeFIT(t, day1, importSplits), day1)
	second := alice.upload(t, testsupport.EncodeFIT(t, day1.AddDate(0, 0, 1), importSplits), day1)
	calm := alice.upload(t, testsupport.EncodeFITHeading(t, day1.AddDate(0, 0, 2), importSplits, 180), day1)
	bare := alice.upload(t, testsupport.EncodeFITHeading(t, day1.AddDate(0, 0, 3), importSplits, 90), day1)

	// The forecast is worse than ERA5, so ERA5's reading is the one summarised.
	putWeather(t, alice, first, weather.SourceDefault, weather.Conditions{TemperatureC: 30, WindSpeedMPS: 9, WindDirectionDeg: 180}, weather.Conditions{TemperatureC: 30, WindSpeedMPS: 9, WindDirectionDeg: 180})
	putWeather(t, alice, first, weather.SourceERA5, weather.Conditions{TemperatureC: 10, WindSpeedMPS: 2, WindDirectionDeg: 350}, weather.Conditions{TemperatureC: 14, WindSpeedMPS: 4, WindDirectionDeg: 10})
	putWeather(t, alice, second, weather.SourceDefault, weather.Conditions{TemperatureC: -2, WindSpeedMPS: 3, WindDirectionDeg: 90}, weather.Conditions{TemperatureC: 0, WindSpeedMPS: 3, WindDirectionDeg: 90})
	// Equal winds from opposite sides cancel: no direction.
	putWeather(t, alice, calm, weather.SourceERA5, weather.Conditions{TemperatureC: 20, WindSpeedMPS: 2, WindDirectionDeg: 0}, weather.Conditions{TemperatureC: 20, WindSpeedMPS: 2, WindDirectionDeg: 180})

	listed, err := alice.m.Workouts(t.Context(), models.WorkoutQuery{}, alice.user)
	require.NoError(t, err)
	require.Len(t, listed, 4)
	summaries, err := alice.m.WeatherSummaries(t.Context(), listed, alice.user)
	require.NoError(t, err)
	require.Len(t, summaries, 3)
	assert.Nil(t, summaries[bare.ID], "no reading, no summary")

	got := summaries[first.ID]
	require.NotNil(t, got)
	assert.InDelta(t, 12, got.TemperatureC, 1e-9, "ERA5 beats the forecast")
	assert.InDelta(t, 3, got.WindSpeedMPS, 1e-9)
	require.NotNil(t, got.WindDirectionDeg)
	// 2 m/s from 350° and 4 m/s from 10° average to a little east of north, not to the south.
	assert.InDelta(t, 3.36, *got.WindDirectionDeg, 0.01)

	got = summaries[second.ID]
	require.NotNil(t, got)
	assert.InDelta(t, -1, got.TemperatureC, 1e-9, "the forecast, with nothing better")
	require.NotNil(t, got.WindDirectionDeg)
	assert.InDelta(t, 90, *got.WindDirectionDeg, 1e-9)

	got = summaries[calm.ID]
	require.NotNil(t, got)
	assert.InDelta(t, 2, got.WindSpeedMPS, 1e-9)
	assert.Nil(t, got.WindDirectionDeg)

	// A page summarises only its own workouts.
	page, err := alice.m.Workouts(t.Context(), models.WorkoutQuery{Limit: 1, Offset: 2}, alice.user)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, second.ID, page[0].ID)
	summaries, err = alice.m.WeatherSummaries(t.Context(), page, alice.user)
	require.NoError(t, err)
	assert.Len(t, summaries, 1)
	assert.NotNil(t, summaries[second.ID])

	summaries, err = alice.m.WeatherSummaries(t.Context(), nil, alice.user)
	require.NoError(t, err)
	assert.Empty(t, summaries)

	// Another user's list never picks up alice's readings, even given her workouts.
	bob := createUser(t, alice.m, "bob@example.com")
	summaries, err = alice.m.WeatherSummaries(t.Context(), listed, bob)
	require.NoError(t, err)
	assert.Empty(t, summaries)
}
