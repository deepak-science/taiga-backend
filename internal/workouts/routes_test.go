package workouts

import (
	"cmp"
	"math"
	"slices"
	"testing"
	"time"
)

// xy is a point in meters east and north of 45°N, 93°W.
type xy struct{ x, y float64 }

var (
	// A 1km square run anticlockwise from the south-west corner.
	square = []xy{{0, 0}, {1000, 0}, {1000, 1000}, {0, 1000}, {0, 0}}
	// Out 1.5km east and back.
	outAndBack = []xy{{0, 0}, {1500, 0}, {0, 0}}
)

func reversed(path []xy) []xy {
	out := make([]xy, len(path))
	for i, p := range path {
		out[len(path)-1-i] = p
	}
	return out
}

func shifted(path []xy, dx, dy float64) []xy {
	out := make([]xy, len(path))
	for i, p := range path {
		out[i] = xy{p.x + dx, p.y + dy}
	}
	return out
}

// runAlong records a fix every 10m along the path, with the odometer reading stretch times the distance travelled (GPS rarely agrees with itself on length).
func runAlong(path []xy, stretch float64) *Run {
	const lat0, lon0 = 45.0, -93.0
	mPerDegLat := earthRadiusM * math.Pi / 180
	mPerDegLon := mPerDegLat * math.Cos(lat0*math.Pi/180)
	run := &Run{}
	var travelled float64
	add := func(p xy) {
		run.Records = append(run.Records, &RecordData{
			Distance:          &Distance{travelled * stretch},
			Latitude:          lat0 + p.y/mPerDegLat,
			Longitude:         lon0 + p.x/mPerDegLon,
			DurationFromStart: time.Duration(travelled*0.3) * time.Second,
		})
	}
	add(path[0])
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		leg := math.Hypot(b.x-a.x, b.y-a.y)
		for s := 10.0; s <= leg+1e-9; s += 10 {
			travelled += 10
			add(xy{a.x + (b.x-a.x)*s/leg, a.y + (b.y-a.y)*s/leg})
		}
	}
	return run
}

func TestBuildTrackResamplesByDistance(t *testing.T) {
	track := BuildTrack(runAlong(square, 1))
	if track == nil {
		t.Fatal("no track")
		return
	}
	if math.Abs(track.Meters-4000) > 1e-6 {
		t.Errorf("Meters = %v, want 4000", track.Meters)
	}
	if want := 4000/TrackSpacingMeters + 1; len(track.Points) != want {
		t.Errorf("%d points, want %d", len(track.Points), want)
	}
	if track.Points[0] != track.Points[len(track.Points)-1] {
		t.Errorf("a loop should end where it started: %v vs %v", track.Points[0], track.Points[len(track.Points)-1])
	}
}

func TestBuildTrackNeedsGPS(t *testing.T) {
	run := runFromPaces([]float64{0.3, 0.3}, 1000)
	for _, r := range run.Records {
		r.Latitude, r.Longitude = math.NaN(), math.NaN()
	}
	if track := BuildTrack(run); track != nil {
		t.Errorf("treadmill run got a track: %+v", track)
	}
	if track := BuildTrack(runAlong([]xy{{0, 0}, {100, 0}}, 1)); track != nil {
		t.Error("a 100m track should be too short to match")
	}
}

func TestSameRoute(t *testing.T) {
	base := BuildTrack(runAlong(square, 1))
	tests := []struct {
		name string
		run  *Run
		want bool
	}{
		{"the same loop", runAlong(square, 1), true},
		{"GPS drifting 30m and reading 5% long", runAlong(shifted(square, 30, 0), 1.05), true},
		{"the loop the other way round", runAlong(reversed(square), 1), false},
		{"a parallel loop a block over", runAlong(shifted(square, 120, 0), 1), false},
		{"the loop with a long out-and-back added", runAlong([]xy{{0, 0}, {1000, 0}, {1000, 500}, {1500, 500}, {1000, 500}, {1000, 1000}, {0, 1000}, {0, 0}}, 1), false},
		{"an out-and-back", runAlong(outAndBack, 1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, got := SameRoute(base, BuildTrack(tt.run))
			if got != tt.want {
				t.Errorf("SameRoute = %v (Fréchet %.1fm), want %v", got, d, tt.want)
			}
		})
	}
}

func TestSameRouteOutAndBackEitherWay(t *testing.T) {
	// Run backwards, an out-and-back retraces the same path, so it's the same route.
	_, ok := SameRoute(BuildTrack(runAlong(outAndBack, 1)), BuildTrack(runAlong(reversed(outAndBack), 1)))
	if !ok {
		t.Error("an out-and-back should match itself reversed")
	}
}

func TestGroupRoutes(t *testing.T) {
	tracks := []*Track{
		BuildTrack(runAlong(square, 1)),
		BuildTrack(runAlong(reversed(square), 1)),
		nil, // treadmill
		BuildTrack(runAlong(shifted(square, 20, 0), 1)),
		BuildTrack(runAlong(outAndBack, 1)),
		BuildTrack(runAlong(shifted(square, 10, 0), 1)),
		BuildTrack(runAlong(reversed(square), 1.02)),
	}
	groups := GroupRoutes(tracks)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2 (anticlockwise, clockwise): %+v", len(groups), groups)
	}
	if got := groups[0].Members; len(got) != 3 || got[0] != 0 || got[1] != 3 || got[2] != 5 {
		t.Errorf("anticlockwise members = %v, want [0 3 5]", got)
	}
	if groups[0].Representative != 5 {
		t.Errorf("representative = %d, want 5, the run between the other two", groups[0].Representative)
	}
	if got := groups[1].Members; len(got) != 2 || got[0] != 1 || got[1] != 6 {
		t.Errorf("clockwise members = %v, want [1 6]", got)
	}
}

func TestSameRouteLoopStartedFurtherRound(t *testing.T) {
	// The same 1km square started 100m along its first side, as when the watch is started a little further round the loop.
	// Every point is on the same path, but the starts are 100m apart, past RouteShapeMeters.
	later := []xy{{100, 0}, {1000, 0}, {1000, 1000}, {0, 1000}, {0, 0}, {100, 0}}
	d, ok := SameRoute(BuildTrack(runAlong(square, 1)), BuildTrack(runAlong(later, 1)))
	if !ok || d > 20 {
		t.Errorf("SameRoute = %v (Fréchet %.1fm), want a match within 20m", ok, d)
	}
	// Trimming the ends mustn't hide a loop run the other way round, started a little further round too.
	if d, ok := SameRoute(BuildTrack(runAlong(square, 1)), BuildTrack(runAlong(reversed(later), 1))); ok {
		t.Errorf("the loop the other way round matched (Fréchet %.1fm)", d)
	}
	// Missing more than RouteEndpointMeters, as when the watch is started a few minutes in, is a different route.
	if d, ok := SameRoute(BuildTrack(runAlong(square, 1)), BuildTrack(runAlong([]xy{{350, 0}, {1000, 0}, {1000, 1000}, {0, 1000}, {0, 0}}, 1))); ok {
		t.Errorf("a loop missing its first 350m matched (Fréchet %.1fm)", d)
	}
}

func TestFrechetGivesUpPastLimit(t *testing.T) {
	a := [][2]float64{{0, 0}, {10, 0}}
	b := [][2]float64{{0, 100}, {10, 100}}
	if d := frechet(a, b, 0, 0, 50); !math.IsInf(d, 1) {
		t.Errorf("frechet = %v, want +Inf past the limit", d)
	}
	if d := frechet(a, b, 0, 0, 200); math.Abs(d-100) > 1e-9 {
		t.Errorf("frechet = %v, want 100", d)
	}
}

func TestFrechetSkipsUpToTheWindowAtEachEnd(t *testing.T) {
	a := [][2]float64{{0, 0}, {10, 0}, {20, 0}, {30, 0}}
	b := [][2]float64{{-200, 0}, {0, 0}, {10, 0}, {20, 0}, {30, 0}, {200, 0}}
	if d := frechet(a, b, 0, 0, math.Inf(1)); math.Abs(d-200) > 1e-9 {
		t.Errorf("frechet with no window = %v, want 200", d)
	}
	if d := frechet(a, b, 1, 1, math.Inf(1)); d != 0 {
		t.Errorf("frechet skipping one point at each end = %v, want 0", d)
	}
}

func TestGroupRoutesMergesARouteSplitByAnOffFirstRun(t *testing.T) {
	// The first run drifted 60m east; later runs scatter around the true loop, each joining whichever first run it's nearer.
	var tracks []*Track
	for _, dx := range []float64{60, -30, 20, -10, 25, -5} {
		tracks = append(tracks, BuildTrack(runAlong(shifted(square, dx, 0), 1)))
	}
	groups := GroupRoutes(tracks)
	if len(groups) != 1 || len(groups[0].Members) != 6 {
		t.Fatalf("got %+v, want one route of all six runs", groups)
	}
}

// A jittery run is longer than the route and drifts off it, by more than SameRoute allows.
func TestJitterOnRoute(t *testing.T) {
	route := BuildTrack(runAlong(square, 1))
	tests := []struct {
		name string
		run  *Run
		want bool
	}{
		{"20% long", runAlong(square, 1.2), true},
		{"20% long and drifting 100m", runAlong(shifted(square, 100, 0), 1.2), true},
		{"no longer than the route", runAlong(square, 1), false},
		{"twice as long", runAlong(square, 2), false},
		{"20% long, a loop two blocks over", runAlong(shifted(square, 0, 250), 1.2), false},
		{"20% long, the loop the other way round", runAlong(reversed(square), 1.2), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, got := JitterOnRoute(BuildTrack(tt.run), route)
			if got != tt.want {
				t.Errorf("JitterOnRoute = %v (Fréchet %.1fm), want %v", got, d, tt.want)
			}
		})
	}
	if _, ok := SameRoute(route, BuildTrack(runAlong(shifted(square, 100, 0), 1.2))); ok {
		t.Error("the drifting run shouldn't be one of the route's runs")
	}
}

func TestPlaceJittery(t *testing.T) {
	jittery := BuildTrack(runAlong(square, 1.2))
	on := BuildTrack(runAlong(square, 1))
	off := BuildTrack(runAlong(shifted(square, 40, 0), 1))
	route := func(id int32, sport string, runs int, track *Track) RouteTrack {
		return RouteTrack{ID: id, Sport: sport, Runs: runs, Track: track}
	}
	tests := []struct {
		name   string
		routes []RouteTrack
		want   int32 // 0 for none
	}{
		{"only its own sport", []RouteTrack{route(1, "walking", 50, on), route(5, "running", 2, on)}, 5},
		{"none of its sport", []RouteTrack{route(1, "walking", 50, on)}, 0},
		{"closest first, over more runs", []RouteTrack{route(2, "running", 100, off), route(9, "running", 1, on)}, 9},
		{"then more runs, over the older route", []RouteTrack{route(4, "running", 3, on), route(7, "running", 5, on)}, 7},
		{"then the older route", []RouteTrack{route(7, "running", 3, on), route(4, "running", 3, on)}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, routes := range [][]RouteTrack{tt.routes, reversedRoutes(tt.routes)} {
				var got int32
				if k := PlaceJittery(jittery, "running", routes); k >= 0 {
					got = routes[k].ID
				}
				if got != tt.want {
					t.Errorf("placed on %d, want %d (routes %v)", got, tt.want, routes)
				}
			}
		})
	}
}

func reversedRoutes(routes []RouteTrack) []RouteTrack {
	out := slices.Clone(routes)
	slices.Reverse(out)
	return out
}

func TestLinkRoutes(t *testing.T) {
	loop := BuildTrack(runAlong(square, 1))
	route := func(id int32, sport string, path []xy) RouteTrack {
		return RouteTrack{ID: id, Sport: sport, Runs: 2, Track: BuildTrack(runAlong(path, 1))}
	}
	routes := []RouteTrack{
		route(9, "walking", square),
		route(3, "running", square),
		{ID: 4, Sport: "running", Runs: 2, Track: loop},
		route(5, "walking", reversed(square)),
		route(6, "running", shifted(square, 0, 250)),
		route(7, "walking", shifted(square, 0, 250)),
	}
	got := LinkRoutes(routes)
	var ids [][2]int32
	for _, p := range got {
		if routes[p[0]].ID > routes[p[1]].ID {
			t.Errorf("pair %v doesn't put the lower id first", p)
		}
		ids = append(ids, [2]int32{routes[p[0]].ID, routes[p[1]].ID})
	}
	// Two running routes on one loop both link to its walks, and the two routes two blocks over link to each other; the loop walked the other way round links to nothing.
	want := [][2]int32{{3, 9}, {4, 9}, {6, 7}}
	slices.SortFunc(ids, func(a, b [2]int32) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	if !slices.Equal(ids, want) {
		t.Errorf("links %v, want %v", ids, want)
	}
}
