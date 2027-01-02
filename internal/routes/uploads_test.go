package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/routes"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/weather"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
)

func (c *apiClient) post(path string) (int, []byte) {
	req, err := http.NewRequest(http.MethodPost, c.srv.URL+path, nil)
	require.NoError(c.t, err)
	return c.do(req)
}

func (c *apiClient) delete(path string) (int, []byte) {
	req, err := http.NewRequest(http.MethodDelete, c.srv.URL+path, nil)
	require.NoError(c.t, err)
	return c.do(req)
}

// uploadFile posts content to /activity_files and returns the status and the file it describes.
func (c *apiClient) uploadFile(content []byte) (int, models.ActivityFile) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", "upload.fit")
	require.NoError(c.t, err)
	_, err = part.Write(content)
	require.NoError(c.t, err)
	require.NoError(c.t, mw.Close())

	req, err := http.NewRequest(http.MethodPost, c.srv.URL+"/activity_files", &buf)
	require.NoError(c.t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	status, body := c.do(req)
	var af models.ActivityFile
	require.NoError(c.t, json.Unmarshal(body, &af), string(body))
	return status, af
}

func TestUnusableFilesAre422WithAReason(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")

	for name, tc := range map[string]struct {
		content []byte
		reason  string
		code    string
	}{
		"junk":        {[]byte("definitely not a FIT file"), "not a readable activity file", "unreadable"},
		"multi-sport": {testsupport.EncodeMultiSessionFIT(t, routeDay, []testsupport.Split{{Meters: 1000, Seconds: 300}}, 3), "3 sessions", "multi_session"},
	} {
		t.Run(name, func(t *testing.T) {
			status, af := alice.uploadFile(tc.content)
			require.Equal(t, http.StatusCreated, status)

			status, body := alice.post(fmt.Sprintf("/workouts/from-activity-file/%d", af.ID))
			assert.Equal(t, http.StatusUnprocessableEntity, status)
			assert.Contains(t, string(body), tc.reason)

			status, body = alice.get("/activity_files?without_workout=true")
			require.Equal(t, http.StatusOK, status)
			var pending []models.ActivityFile
			require.NoError(t, json.Unmarshal(body, &pending))
			assert.Contains(t, idsOf(pending), af.ID)
			for _, p := range pending {
				if p.ID == af.ID && assert.NotNil(t, p.ParseFailure) {
					assert.Equal(t, tc.code, *p.ParseFailure)
				}
			}

			status, _ = alice.delete(fmt.Sprintf("/activity_files/%d", af.ID))
			assert.Equal(t, http.StatusNoContent, status)
		})
	}
}

func TestWorkoutFromMissingActivityFileIs404(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	bobsFile, _ := bob.uploadWorkout(fourKFIT(t))

	status, _ := alice.post("/workouts/from-activity-file/9999")
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = alice.post(fmt.Sprintf("/workouts/from-activity-file/%d", bobsFile))
	assert.Equal(t, http.StatusNotFound, status, "someone else's file")
}

func TestReuploadReturnsExistingWorkout(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	fit := fourKFIT(t)
	afID, workoutID := alice.uploadWorkout(fit)

	status, af := alice.uploadFile(fit)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, afID, af.ID)

	status, body := alice.post(fmt.Sprintf("/workouts/from-activity-file/%d", af.ID))
	assert.Equal(t, http.StatusOK, status)
	var w models.Workout
	require.NoError(t, json.Unmarshal(body, &w))
	assert.Equal(t, workoutID, w.ID)

	status, body = alice.get("/workouts")
	require.Equal(t, http.StatusOK, status)
	var all []models.Workout
	require.NoError(t, json.Unmarshal(body, &all))
	assert.Len(t, all, 1)
}

func TestDeleteActivityFileWithWorkoutIs409(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	afID, workoutID := alice.uploadWorkout(fourKFIT(t))

	status, body := alice.delete(fmt.Sprintf("/activity_files/%d", afID))
	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, string(body), "delete them first")

	status, _ = alice.delete(fmt.Sprintf("/workouts/%d", workoutID))
	require.Equal(t, http.StatusNoContent, status)
	status, _ = alice.delete(fmt.Sprintf("/activity_files/%d", afID))
	assert.Equal(t, http.StatusNoContent, status)
}

func (c *apiClient) put(path, body string) (int, []byte) {
	req, err := http.NewRequest(http.MethodPut, c.srv.URL+path, strings.NewReader(body))
	require.NoError(c.t, err)
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

func (c *apiClient) postJSON(path, body string) (int, []byte) {
	req, err := http.NewRequest(http.MethodPost, c.srv.URL+path, strings.NewReader(body))
	require.NoError(c.t, err)
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

func TestReprocessRoutes(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	_, workoutID := alice.uploadWorkout(fourKFIT(t))

	status, body := alice.post(fmt.Sprintf("/workouts/%d/reprocess", workoutID))
	require.Equal(t, http.StatusOK, status, string(body))
	var workout models.Workout
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, workouts.ProcessorVersion, workout.ProcessorVersion)

	status, _ = bob.post(fmt.Sprintf("/workouts/%d/reprocess", workoutID))
	assert.Equal(t, http.StatusNotFound, status)

	status, body = alice.post("/workouts/reprocess")
	require.Equal(t, http.StatusAccepted, status, string(body))
	assert.JSONEq(t, `{"enqueued":1}`, string(body))

	status, body = alice.get("/jobs?state=queued")
	require.Equal(t, http.StatusOK, status, string(body))
	var all []models.Job
	require.NoError(t, json.Unmarshal(body, &all))
	var queued []models.Job
	for _, j := range all {
		// Uploading and reprocessing also queued route detection.
		if j.Kind == models.JobProcessWorkout {
			queued = append(queued, j)
		}
	}
	require.Len(t, queued, 1)
	assert.Equal(t, workoutID, *queued[0].WorkoutID)

	status, _ = alice.get(fmt.Sprintf("/jobs/%d", queued[0].ID))
	assert.Equal(t, http.StatusOK, status)
	status, _ = bob.get(fmt.Sprintf("/jobs/%d", queued[0].ID))
	assert.Equal(t, http.StatusNotFound, status)
	status, body = alice.post(fmt.Sprintf("/jobs/%d/retry", queued[0].ID))
	assert.Equal(t, http.StatusConflict, status, "only dead jobs retry")
	assert.Contains(t, string(body), "dead")

	status, body = bob.get("/jobs")
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `[]`, string(body))
	status, _ = alice.get("/jobs?state=bogus")
	assert.Equal(t, http.StatusBadRequest, status)
}

func TestFileBackedWorkoutsAreNotEditable(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	_, workoutID := alice.uploadWorkout(fourKFIT(t))

	status, body := alice.put(fmt.Sprintf("/workouts/%d", workoutID), `{"distance_miles": 3}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, string(body), "reprocess")

	status, body = alice.post(fmt.Sprintf("/workouts/%d/reprocess", workoutID))
	require.Equal(t, http.StatusOK, status, string(body))
}

func TestUploadsAreCapped(t *testing.T) {
	newCapped := func(t *testing.T, opts ...routes.Option) *apiClient {
		m, repo, toker := testsupport.NewModel(t), testsupport.NewFileRepo(t), testsupport.NewToker(t)
		srv := httptest.NewServer(routes.New(m, toker, repo, opts...))
		t.Cleanup(srv.Close)
		return newUserClient(t, srv, m, toker, "alice@example.com")
	}
	upload := func(c *apiClient, content []byte) (int, []byte) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, err := mw.CreateFormFile("file", "upload.fit")
		require.NoError(t, err)
		_, err = part.Write(content)
		require.NoError(t, err)
		require.NoError(t, mw.Close())
		req, err := http.NewRequest(http.MethodPost, c.srv.URL+"/activity_files", &buf)
		require.NoError(t, err)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		return c.do(req)
	}

	t.Run("default", func(t *testing.T) {
		alice := newCapped(t)
		status, body := upload(alice, make([]byte, config.DefaultMaxUploadBytes+1))
		assert.Equal(t, http.StatusRequestEntityTooLarge, status)
		assert.Contains(t, string(body), "at most 33554432 bytes")

		status, _ = upload(alice, fourKFIT(t))
		assert.Equal(t, http.StatusCreated, status, "a real file still goes in")
	})

	t.Run("configured", func(t *testing.T) {
		alice := newCapped(t, routes.WithMaxUploadBytes(4096))
		status, body := upload(alice, make([]byte, 4096))
		assert.Equal(t, http.StatusRequestEntityTooLarge, status, "the form around the file counts too")
		assert.Contains(t, string(body), "at most 4096 bytes")

		status, af := alice.uploadFile([]byte("a file well under the cap"))
		assert.Equal(t, http.StatusCreated, status)
		assert.NotZero(t, af.ID)
	})
}

func idsOf(files []models.ActivityFile) []int32 {
	ids := make([]int32, 0, len(files))
	for _, f := range files {
		ids = append(ids, f.ID)
	}
	return ids
}

func TestWorkoutSeries(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	_, workoutID := alice.uploadWorkout(fourKFIT(t))

	status, body := alice.get(fmt.Sprintf("/workouts/%d/series", workoutID))
	require.Equal(t, http.StatusOK, status, string(body))
	var series struct {
		TimeSeconds    []float64  `json:"time_s"`
		DistanceMeters []float64  `json:"distance_m"`
		HeartRate      []float64  `json:"heart_rate"`
		AltitudeMeters []float64  `json:"altitude_m"`
		Latitude       []*float64 `json:"lat"`
		Longitude      []*float64 `json:"lon"`
		SpeedMPS       []*float64 `json:"speed_mps"`
	}
	require.NoError(t, json.Unmarshal(body, &series))
	require.Len(t, series.TimeSeconds, 401, "a record every 10m over 4km, plus the start")
	assert.Equal(t, 4000.0, series.DistanceMeters[400])
	assert.Equal(t, 1100.0, series.TimeSeconds[400])
	assert.Equal(t, float64(testsupport.RecordHeartRate), series.HeartRate[200])
	assert.InDelta(t, testsupport.RecordAltitude(4000), series.AltitudeMeters[400], 0.2)
	require.NotNil(t, series.Latitude[0])
	assert.InDelta(t, testsupport.StartLatitude, *series.Latitude[0], 1e-5)
	assert.Nil(t, series.SpeedMPS, "the synthetic file records no speed, so the column is omitted")

	status, _ = bob.get(fmt.Sprintf("/workouts/%d/series", workoutID))
	assert.Equal(t, http.StatusNotFound, status)

	manual, err := m.AddWorkout(t.Context(), &models.Workout{}, &tokens.UserToken{ID: 1})
	require.NoError(t, err)
	status, body = alice.get(fmt.Sprintf("/workouts/%d/series", manual.ID))
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, string(body), "entered by hand")
}

func TestEndomondoUploads(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	splits := []testsupport.Split{{Meters: 2000, Seconds: 1200}}

	_, walkID := alice.uploadWorkout(testsupport.NewEndomondo(routeDay, splits, "WALKING").Encode(t))
	status, body := alice.get(fmt.Sprintf("/workouts/%d", walkID))
	require.Equal(t, http.StatusOK, status, string(body))
	var walk models.Workout
	require.NoError(t, json.Unmarshal(body, &walk))
	assert.Equal(t, "walking", walk.Sport)
	assert.Empty(t, walk.ExcludedReason)
	assert.Equal(t, "Endomondo", walk.Source)
	status, body = alice.get(fmt.Sprintf("/workouts/%d/segments", walkID))
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), `"name":"1k"`)
	status, _ = alice.get(fmt.Sprintf("/workouts/%d/series", walkID))
	assert.Equal(t, http.StatusOK, status)

	manual := testsupport.NewEndomondo(routeDay.AddDate(0, 0, 1), splits, "WALKING")
	manual.Source, manual.Points = "INPUT_MANUAL", nil
	_, manualID := alice.uploadWorkout(manual.Encode(t))
	status, body = alice.get(fmt.Sprintf("/workouts/%d", manualID))
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), `"excluded_reason":"hand-entered"`)
	status, body = alice.get(fmt.Sprintf("/workouts/%d/segments", manualID))
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `[]`, string(body))

	status, body = alice.get("/segments/1k/best?sport=walking")
	require.Equal(t, http.StatusOK, status)
	var best []models.SegmentEffort
	require.NoError(t, json.Unmarshal(body, &best))
	require.Len(t, best, 1, "the hand-entered walk doesn't count")
	assert.Equal(t, walkID, best[0].WorkoutID)
}

func TestGoogleFitUploads(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	splits := []testsupport.Split{{Meters: 2000, Seconds: 600}}

	_, runID := alice.uploadWorkout(testsupport.NewTCX(routeDay, splits, "Running").Encode(t))
	status, body := alice.get(fmt.Sprintf("/workouts/%d", runID))
	require.Equal(t, http.StatusOK, status, string(body))
	var run models.Workout
	require.NoError(t, json.Unmarshal(body, &run))
	assert.Equal(t, "running", run.Sport)
	assert.Equal(t, "Google Fit", run.Source)
	assert.Empty(t, run.ExcludedReason)

	_, mixedID := alice.uploadWorkout(testsupport.NewTCX(routeDay.AddDate(0, 0, 1), splits, "Walking", "Running").Encode(t))
	status, body = alice.get(fmt.Sprintf("/workouts/%d", mixedID))
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), `"excluded_reason":"mixed sports"`)

	status, body = alice.get("/segments/1k/best")
	require.Equal(t, http.StatusOK, status)
	var best []models.SegmentEffort
	require.NoError(t, json.Unmarshal(body, &best))
	require.Len(t, best, 1, "the mixed session doesn't count")
	assert.Equal(t, runID, best[0].WorkoutID)
}

func TestWorkoutCorrections(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	_, workoutID := alice.uploadWorkout(fourKFIT(t))
	path := fmt.Sprintf("/workouts/%d/corrections", workoutID)

	status, body := alice.put(path, `{"sport": " hiking ", "excluded_reason": "watch left running in the car"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var workout models.Workout
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, "hiking", workout.Sport)
	assert.Equal(t, "hiking", workout.SportOverride)
	assert.Equal(t, "watch left running in the car", workout.ExcludedReason)

	status, body = alice.post(fmt.Sprintf("/workouts/%d/reprocess", workoutID))
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, "hiking", workout.Sport, "corrections survive reprocessing")

	status, body = alice.put(path, `{}`)
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, "running", workout.Sport)
	assert.Empty(t, workout.ExcludedReason)
	derived := workout.Name

	status, body = alice.put(path, `{"name": "  Turkey trot "}`)
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, "Turkey trot", workout.Name, "trimmed")
	assert.Equal(t, "Turkey trot", workout.NameOverride)
	status, body = alice.post(fmt.Sprintf("/workouts/%d/reprocess", workoutID))
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, "Turkey trot", workout.Name, "the title survives reprocessing")
	status, body = alice.get(fmt.Sprintf("/workouts/%d", workoutID))
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, "Turkey trot", workout.Name)
	status, body = alice.put(path, `{"name": " "}`)
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	assert.Equal(t, derived, workout.Name, "a blank title clears it")
	assert.Empty(t, workout.NameOverride)

	status, body = alice.put(path, `{"sport": "jogging"}`)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, string(body), "jogging")
	status, _ = alice.put(path, fmt.Sprintf(`{"excluded_reason": %q}`, strings.Repeat("x", 65)))
	assert.Equal(t, http.StatusBadRequest, status)
	status, _ = alice.put(path, fmt.Sprintf(`{"name": %q}`, strings.Repeat("x", 101)))
	assert.Equal(t, http.StatusBadRequest, status)
	status, _ = alice.put(path, `{"distance_miles": 3}`)
	assert.Equal(t, http.StatusBadRequest, status)
	status, _ = bob.put(path, `{"sport": "walking"}`)
	assert.Equal(t, http.StatusNotFound, status)

	status, body = alice.postJSON("/workouts", `{"distance_miles": 3}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	require.NoError(t, json.Unmarshal(body, &workout))
	status, _ = alice.put(fmt.Sprintf("/workouts/%d/corrections", workout.ID), `{"sport": "walking"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a hand-entered workout is edited directly")
}

func TestWorkoutWeather(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	_, workoutID := alice.uploadWorkout(fourKFIT(t))
	path := fmt.Sprintf("/workouts/%d/weather", workoutID)

	status, body := alice.get(path)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, string(body), "no weather")

	fake := testsupport.NewFakeWeather(t)
	workout, err := m.Workout(t.Context(), workoutID, &tokens.UserToken{ID: 1})
	require.NoError(t, err)
	fetched := workout.EndTime.Time.Add(30 * 24 * time.Hour)
	require.NoError(t, m.FetchWeather(t.Context(), workoutID, weather.NewOpenMeteo(fake.URL()), fetched, &tokens.UserToken{ID: 1}))

	status, body = alice.get(path)
	require.Equal(t, http.StatusOK, status, string(body))
	var found struct {
		Source    string    `json:"source"`
		FetchedAt time.Time `json:"fetched_at"`
		Start     struct {
			TemperatureC *float64 `json:"temperature_c"`
			DewPointC    *float64 `json:"dew_point_c"`
			HumidityPct  *float64 `json:"humidity_pct"`
			WindSpeedMPS *float64 `json:"wind_speed_mps"`
			WindFrom     *float64 `json:"wind_direction_deg"`
			CloudCover   *float64 `json:"cloud_cover_pct"`
		} `json:"start"`
		End struct {
			TemperatureC *float64 `json:"temperature_c"`
		} `json:"end"`
		PrecipitationMM *float64 `json:"precipitation_mm"`
		Sources         []struct {
			Source string `json:"source"`
		} `json:"sources"`
	}
	require.NoError(t, json.Unmarshal(body, &found))
	assert.Equal(t, weather.SourceERA5, found.Source)
	assert.True(t, found.FetchedAt.Equal(fetched))
	for name, v := range map[string]*float64{
		"temperature": found.Start.TemperatureC, "dew point": found.Start.DewPointC, "humidity": found.Start.HumidityPct,
		"wind speed": found.Start.WindSpeedMPS, "wind direction": found.Start.WindFrom, "cloud cover": found.Start.CloudCover,
		"end temperature": found.End.TemperatureC, "precipitation": found.PrecipitationMM,
	} {
		assert.NotNil(t, v, name)
	}
	require.Len(t, found.Sources, 2)
	assert.Equal(t, weather.SourceERA5, found.Sources[0].Source, "best first")
	assert.Equal(t, weather.SourceDefault, found.Sources[1].Source)

	// The list carries ERA5's start-and-end mean, so a weather column needs no request per row.
	status, body = alice.get("/workouts")
	require.Equal(t, http.StatusOK, status, string(body))
	var listed []struct {
		ID      int32 `json:"id"`
		Weather *struct {
			TemperatureC     *float64 `json:"temperature_c"`
			WindSpeedMPS     *float64 `json:"wind_speed_mps"`
			WindDirectionDeg *float64 `json:"wind_direction_deg"`
		} `json:"weather"`
	}
	require.NoError(t, json.Unmarshal(body, &listed))
	require.Len(t, listed, 1)
	require.NotNil(t, listed[0].Weather)
	require.NotNil(t, listed[0].Weather.TemperatureC)
	assert.InDelta(t, (*found.Start.TemperatureC+*found.End.TemperatureC)/2, *listed[0].Weather.TemperatureC, 1e-9)
	assert.NotNil(t, listed[0].Weather.WindSpeedMPS)
	assert.Contains(t, string(body), `"wind_direction_deg"`)

	// The list, best efforts and routes filter on that same summary, in its units.
	mean := *listed[0].Weather.TemperatureC
	above := strconv.FormatFloat(mean-1, 'f', -1, 64)
	for path, want := range map[string]int{
		"/workouts?min_temperature_c=" + above:         1,
		"/workouts?max_temperature_c=" + above:         0,
		"/segments/1k/best?min_temperature_c=" + above: 1,
		"/segments/1k/best?max_temperature_c=" + above: 0,
	} {
		status, body := alice.get(path)
		require.Equal(t, http.StatusOK, status, string(body))
		var got []json.RawMessage
		require.NoError(t, json.Unmarshal(body, &got))
		assert.Len(t, got, want, path)
	}
	// Bob has no weather, so his filtered list is empty whatever alice's is.
	status, body = bob.get("/workouts?min_temperature_c=" + above)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `[]`, string(body))

	status, _ = bob.get(path)
	assert.Equal(t, http.StatusNotFound, status)

	require.NoError(t, m.DeleteWorkout(t.Context(), workoutID, &tokens.UserToken{ID: 1}))
	status, _ = alice.get(path)
	assert.Equal(t, http.StatusNotFound, status)
}

func TestAnActivityFileCannotBePointedAtOtherContent(t *testing.T) {
	srv, m, toker := newAPI(t)
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	bob := newUserClient(t, srv, m, toker, "bob@example.com")
	status, af := alice.uploadFile(fourKFIT(t))
	require.Equal(t, http.StatusCreated, status)
	_, bobs := bob.uploadFile([]byte("bob's file, whose hash alice has come by"))
	require.NotNil(t, bobs.FileRepoHash)

	// A real hash of someone else's content, and things that aren't hashes at all: the field isn't one a request can set.
	for _, hash := range []string{*bobs.FileRepoHash, "../../../../etc/passwd", "ab", ""} {
		status, _ := alice.put(fmt.Sprintf("/activity_files/%d", af.ID), fmt.Sprintf(`{"file_repo_hash": %q}`, hash))
		assert.Equal(t, http.StatusBadRequest, status, hash)
	}
	status, body := alice.get(fmt.Sprintf("/activity_files/%d/download", af.ID))
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, fourKFIT(t), body)

	// The timestamp still can be, and the content stays put.
	status, body = alice.put(fmt.Sprintf("/activity_files/%d", af.ID), `{"timestamp": "2026-11-01T07:00:00Z"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var updated models.ActivityFile
	require.NoError(t, json.Unmarshal(body, &updated))
	assert.Equal(t, af.FileRepoHash, updated.FileRepoHash)
	assert.True(t, updated.Timestamp.Time.Equal(routeDay))
}
