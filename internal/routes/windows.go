package routes

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"time"
	// The image has no zoneinfo, so ?tz= needs the embedded copy.
	_ "time/tzdata"

	"gitea.deepak.science/deepak/taiga/internal/models"
)

const maxWorkoutPage = 1000

// parseWindow reads ?from= and ?to= as a window of start times, from inclusive and to exclusive.
// Each is RFC3339 (the frontend sends the viewer's local midnight with its offset) or a bare date, taken as UTC midnight.
func parseWindow(q url.Values) (models.Window, error) {
	var w models.Window
	var err error
	if w.From, err = parseBound(q.Get("from")); err != nil {
		return w, fmt.Errorf("from: %w", err)
	}
	if w.To, err = parseBound(q.Get("to")); err != nil {
		return w, fmt.Errorf("to: %w", err)
	}
	if !w.From.IsZero() && !w.To.IsZero() && !w.To.After(w.From) {
		return w, fmt.Errorf("to must be after from")
	}
	return w, nil
}

func parseBound(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("use RFC3339 or YYYY-MM-DD, got %q", raw)
	}
	return t, nil
}

// parseWorkoutQuery adds ?limit= (1 to maxWorkoutPage; absent lists the whole window) and ?offset= to the window.
func parseWorkoutQuery(q url.Values) (models.WorkoutQuery, error) {
	window, err := parseConditionsWindow(q)
	if err != nil {
		return models.WorkoutQuery{}, err
	}
	query := models.WorkoutQuery{Window: window}
	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || limit < 1 || limit > maxWorkoutPage {
			return query, fmt.Errorf("limit must be an integer from 1 to %d", maxWorkoutPage)
		}
		query.Limit = int32(limit)
	}
	if raw := q.Get("offset"); raw != "" {
		offset, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || offset < 0 {
			return query, fmt.Errorf("offset must be a non-negative integer")
		}
		query.Offset = int32(offset)
	}
	return query, nil
}

// parseLocation reads ?tz= as an IANA zone such as America/Chicago, for bucketing by local day; UTC when absent.
func parseLocation(q url.Values) (*time.Location, error) {
	raw := q.Get("tz")
	if raw == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(raw)
	if err != nil || raw == "Local" {
		return nil, fmt.Errorf("tz must be an IANA time zone such as America/Chicago, got %q", raw)
	}
	return loc, nil
}

// maxWeatherBound is the largest magnitude a weather bound may have: past any temperature in °C or wind in m/s a workout was run in, so a larger one is a typo or the wrong units.
const maxWeatherBound = 100

// parseWeatherFilter reads ?min_temperature_c=, ?max_temperature_c=, ?min_wind_speed_mps= and ?max_wind_speed_mps=, in the units the workout list's weather summary gives them, onto the window.
// A minimum is inclusive and a maximum exclusive, as from and to are, so adjacent bands tile; each is optional.
func parseWeatherFilter(q url.Values, window models.Window) (models.Window, error) {
	var f models.WeatherFilter
	bounds := []struct {
		name string
		to   **float64
		min  float64
	}{
		{"min_temperature_c", &f.MinTemperatureC, -maxWeatherBound},
		{"max_temperature_c", &f.MaxTemperatureC, -maxWeatherBound},
		{"min_wind_speed_mps", &f.MinWindSpeedMPS, 0},
		{"max_wind_speed_mps", &f.MaxWindSpeedMPS, 0},
	}
	for _, b := range bounds {
		raw := q.Get(b.name)
		if raw == "" {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || v < b.min || v > maxWeatherBound {
			return window, fmt.Errorf("%s must be a number from %g to %d, got %q", b.name, b.min, maxWeatherBound, raw)
		}
		*b.to = &v
	}
	if f.MinTemperatureC != nil && f.MaxTemperatureC != nil && *f.MaxTemperatureC <= *f.MinTemperatureC {
		return window, fmt.Errorf("max_temperature_c must be above min_temperature_c")
	}
	if f.MinWindSpeedMPS != nil && f.MaxWindSpeedMPS != nil && *f.MaxWindSpeedMPS <= *f.MinWindSpeedMPS {
		return window, fmt.Errorf("max_wind_speed_mps must be above min_wind_speed_mps")
	}
	window.Weather = f
	return window, nil
}

// parseConditionsWindow is parseWindow with the weather filter.
func parseConditionsWindow(q url.Values) (models.Window, error) {
	window, err := parseWindow(q)
	if err != nil {
		return window, err
	}
	return parseWeatherFilter(q, window)
}
