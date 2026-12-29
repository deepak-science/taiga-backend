package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/weather"
)

// isolationMarker is in every name Alice gives her things, so a list that shows Bob any of them says so.
const isolationMarker = "alice-isolation-marker"

// aliceThings is one of everything Alice can own, each with an id of its own.
type aliceThings struct {
	user, file, workout, second, handEntered, route, stretch, job, session, identity, connection int32
	fileHash                                                                                     string
	// fileContent is the bytes of Alice's file, which a leaked download would hold.
	fileContent string
}

// ownProbe is a request for the caller's own things, with no ids in it.
type ownProbe struct {
	path string
	// aliceHas is set where Alice's answer holds one of her markers, so Bob's lacking them means something.
	// Unset on purpose where the answer carries none (no names, hash or email), or her things fall outside the window.
	aliceHas bool
}

// probe is one request Bob makes: a path with Alice's ids in it, or Bob's own path with them in the body.
type probe struct {
	path, body string
	// want is the statuses that keep Alice's things hidden; 404 unless set.
	want []int
	// aliceSees is set where the same request from Alice gets her thing, so the 404 Bob gets isn't one everyone gets.
	aliceSees bool
}

func (c *apiClient) send(method, path, body string) (int, []byte) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.srv.URL+path, strings.NewReader(body))
	require.NoError(c.t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req)
}

func jsonID(t *testing.T, status int, body []byte, want int) int32 {
	t.Helper()
	require.Equal(t, want, status, string(body))
	var out struct {
		ID int32 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(body, &out), string(body))
	return out.ID
}

// giveAlice makes Alice one of everything, through the API where it can, and checks she can see each.
func giveAlice(t *testing.T, a *sourcesAPI, alice *apiClient) aliceThings {
	var th aliceThings
	th.user = meID(t, alice)
	user := &tokens.UserToken{ID: th.user}

	a.fake.Add(a.run(1, 2*time.Hour))
	a.connect(alice)
	a.sync()
	synced := a.workouts(alice)
	require.Len(t, synced, 1)
	th.workout = synced[0].ID
	require.NotNil(t, synced[0].ActivityFileID)
	th.file = *synced[0].ActivityFileID
	th.connection = a.sources(alice).Connections[0].ID
	status, _ := alice.corosFigures(th.workout)
	require.Equal(t, http.StatusOK, status, "the sync kept COROS's figures")

	status, body := alice.get(fmt.Sprintf("/activity_files/%d", th.file))
	require.Equal(t, http.StatusOK, status, string(body))
	var af models.ActivityFile
	require.NoError(t, json.Unmarshal(body, &af))
	require.NotNil(t, af.FileRepoHash)
	th.fileHash = *af.FileRepoHash
	status, body = alice.get(fmt.Sprintf("/activity_files/%d/download", th.file))
	require.Equal(t, http.StatusOK, status)
	require.NotEmpty(t, body)
	th.fileContent = string(body)

	// The same run again, so the two make a route.
	_, th.second = alice.uploadWorkout(testsupport.EncodeFIT(t, routeDay.AddDate(0, 0, 5), []testsupport.Split{{Meters: 1000, Seconds: 320}}))
	for _, id := range []int32{th.workout, th.second} {
		status, body := alice.put(fmt.Sprintf("/workouts/%d/corrections", id), `{"name":"`+isolationMarker+` run"}`)
		require.Equal(t, http.StatusOK, status, string(body))
	}
	require.NoError(t, a.m.DetectRoutes(t.Context(), user))
	status, body = alice.get(fmt.Sprintf("/workouts/%d/route", th.workout))
	th.route = jsonID(t, status, body, http.StatusOK)
	status, body = alice.put(fmt.Sprintf("/routes/%d", th.route), `{"name":"`+isolationMarker+` route"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	status, body = alice.put(fmt.Sprintf("/workouts/%d/route/override", th.second), fmt.Sprintf(`{"route_id":%d}`, th.route))
	require.Equal(t, http.StatusOK, status, string(body))

	status, body = alice.postJSON("/stretches", fmt.Sprintf(`{"name":"%s stretch","workout_id":%d,"start_m":200,"end_m":800}`, isolationMarker, th.workout))
	th.stretch = jsonID(t, status, body, http.StatusCreated)

	status, body = alice.postJSON("/workouts", `{"distance_miles": 3, "time_seconds": 1800, "start_time": "2026-10-30T07:00:00Z"}`)
	th.handEntered = jsonID(t, status, body, http.StatusCreated)

	fake := testsupport.NewFakeWeather(t)
	w, err := a.m.Workout(t.Context(), th.workout, user)
	require.NoError(t, err)
	require.NoError(t, a.m.FetchWeather(t.Context(), th.workout, weather.NewOpenMeteo(fake.URL()), w.EndTime.Time.Add(30*24*time.Hour), user))

	status, body = alice.postJSON("/auth/sessions", `{"name":"`+isolationMarker+` token"}`)
	th.session = jsonID(t, status, body, http.StatusCreated)

	require.NoError(t, a.m.LinkIdentity(t.Context(), models.Identity{Issuer: "https://idp.example.com", Subject: isolationMarker, Email: "alice@example.com"}, user))
	ids, err := a.m.Identities(t.Context(), user)
	require.NoError(t, err)
	require.Len(t, ids.Identities, 1)
	th.identity = ids.Identities[0].ID

	status, body = alice.post("/workouts/reprocess")
	require.Equal(t, http.StatusAccepted, status, string(body))
	status, body = alice.get("/jobs")
	require.Equal(t, http.StatusOK, status, string(body))
	var jobs []models.Job
	require.NoError(t, json.Unmarshal(body, &jobs))
	require.NotEmpty(t, jobs)
	th.job = jobs[0].ID
	return th
}

// TestEveryRouteKeepsUsersApart calls every route the API mounts as Bob, with Alice's ids, and expects 404.
// A route nobody has classified below fails it, so a new route can't skip the check.
func TestEveryRouteKeepsUsersApart(t *testing.T) {
	a := newSourcesAPI(t)
	alice, bob := a.user("alice@example.com"), a.user("bob@example.com")
	th := giveAlice(t, a, alice)

	// Bob has things of his own, for the requests that name Alice's in the body.
	bobRun := testsupport.EncodeFIT(t, routeDay.AddDate(-1, 0, 0), []testsupport.Split{{Meters: 1000, Seconds: 300}})
	_, bobWorkout := bob.uploadWorkout(bobRun)
	bob.uploadWorkout(testsupport.EncodeFIT(t, routeDay.AddDate(-1, 0, 1), []testsupport.Split{{Meters: 1000, Seconds: 310}}))
	require.NoError(t, a.m.DetectRoutes(t.Context(), &tokens.UserToken{ID: meID(t, bob)}))
	status, body := bob.get(fmt.Sprintf("/workouts/%d/route", bobWorkout))
	bobRoute := jsonID(t, status, body, http.StatusOK)

	w, f, r, s := th.workout, th.file, th.route, th.stretch
	// Unknown ids in a body are a 422 by design ("422 for an unknown route"), as Bob's own unknown ids are.
	unknownInBody := []int{http.StatusNotFound, http.StatusUnprocessableEntity}

	// Routes taking an id of Alice's, in the path or the body.
	scoped := map[string][]probe{
		"GET /activity_files/{activityfileid}":          {{path: fmt.Sprintf("/activity_files/%d", f), aliceSees: true}},
		"PUT /activity_files/{activityfileid}":          {{path: fmt.Sprintf("/activity_files/%d", f), body: `{"timestamp":"2026-01-01T00:00:00Z"}`}},
		"DELETE /activity_files/{activityfileid}":       {{path: fmt.Sprintf("/activity_files/%d", f)}},
		"GET /activity_files/{activityfileid}/download": {{path: fmt.Sprintf("/activity_files/%d/download", f), aliceSees: true}},

		"POST /workouts/from-activity-file/{activityfileid}": {{path: fmt.Sprintf("/workouts/from-activity-file/%d", f)}},
		"GET /workouts/compare":                              {{path: fmt.Sprintf("/workouts/compare?ids=%d,%d", w, th.second), aliceSees: true}, {path: fmt.Sprintf("/workouts/compare?ids=%d,%d", bobWorkout, w)}},
		"GET /workouts/{workoutid}":                          {{path: fmt.Sprintf("/workouts/%d", w), aliceSees: true}, {path: fmt.Sprintf("/workouts/%d", th.handEntered), aliceSees: true}},
		"PUT /workouts/{workoutid}":                          {{path: fmt.Sprintf("/workouts/%d", th.handEntered), body: `{"distance_miles": 4, "time_seconds": 1800}`}, {path: fmt.Sprintf("/workouts/%d", w), body: `{"distance_miles": 4}`}},
		"DELETE /workouts/{workoutid}":                       {{path: fmt.Sprintf("/workouts/%d", w)}, {path: fmt.Sprintf("/workouts/%d", th.handEntered)}},
		"GET /workouts/{workoutid}/coros":                    {{path: fmt.Sprintf("/workouts/%d/coros", w), aliceSees: true}},
		"PUT /workouts/{workoutid}/corrections":              {{path: fmt.Sprintf("/workouts/%d/corrections", w), body: `{"sport":"walking"}`}},
		"GET /workouts/{workoutid}/laps":                     {{path: fmt.Sprintf("/workouts/%d/laps", w), aliceSees: true}},
		"POST /workouts/{workoutid}/reprocess":               {{path: fmt.Sprintf("/workouts/%d/reprocess", w)}},
		"GET /workouts/{workoutid}/route":                    {{path: fmt.Sprintf("/workouts/%d/route", w), aliceSees: true}},
		"GET /workouts/{workoutid}/route/override":           {{path: fmt.Sprintf("/workouts/%d/route/override", th.second), aliceSees: true}},
		"PUT /workouts/{workoutid}/route/override": {
			{path: fmt.Sprintf("/workouts/%d/route/override", w), body: `{"route_id":null}`},
			{path: fmt.Sprintf("/workouts/%d/route/override", w), body: fmt.Sprintf(`{"route_id":%d}`, bobRoute)},
			{path: fmt.Sprintf("/workouts/%d/route/override", bobWorkout), body: fmt.Sprintf(`{"route_id":%d}`, r), want: unknownInBody},
		},
		"DELETE /workouts/{workoutid}/route/override": {{path: fmt.Sprintf("/workouts/%d/route/override", th.second)}},
		"GET /workouts/{workoutid}/segments":          {{path: fmt.Sprintf("/workouts/%d/segments", w), aliceSees: true}},
		"GET /workouts/{workoutid}/series":            {{path: fmt.Sprintf("/workouts/%d/series", w), aliceSees: true}},
		"GET /workouts/{workoutid}/stretches":         {{path: fmt.Sprintf("/workouts/%d/stretches", w), aliceSees: true}},
		"GET /workouts/{workoutid}/weather":           {{path: fmt.Sprintf("/workouts/%d/weather", w), aliceSees: true}},

		"GET /routes/{routeid}":           {{path: fmt.Sprintf("/routes/%d", r), aliceSees: true}},
		"PUT /routes/{routeid}":           {{path: fmt.Sprintf("/routes/%d", r), body: `{"name":"bob's now"}`}},
		"DELETE /routes/{routeid}/merges": {{path: fmt.Sprintf("/routes/%d/merges", r)}},
		"GET /routes/{routeid}/stretches": {{path: fmt.Sprintf("/routes/%d/stretches", r), aliceSees: true}},
		"POST /routes/{routeid}/merge": {
			{path: fmt.Sprintf("/routes/%d/merge", r), body: fmt.Sprintf(`{"route_id":%d}`, bobRoute)},
			{path: fmt.Sprintf("/routes/%d/merge", bobRoute), body: fmt.Sprintf(`{"route_id":%d}`, r), want: unknownInBody},
		},

		"POST /stretches/":              {{path: "/stretches", body: fmt.Sprintf(`{"name":"bob's","workout_id":%d,"start_m":200,"end_m":800}`, w), want: unknownInBody}},
		"GET /stretches/{stretchid}":    {{path: fmt.Sprintf("/stretches/%d", s), aliceSees: true}},
		"PUT /stretches/{stretchid}":    {{path: fmt.Sprintf("/stretches/%d", s), body: `{"name":"bob's now"}`}},
		"DELETE /stretches/{stretchid}": {{path: fmt.Sprintf("/stretches/%d", s)}},

		"GET /jobs/{jobid}":        {{path: fmt.Sprintf("/jobs/%d", th.job), aliceSees: true}},
		"POST /jobs/{jobid}/retry": {{path: fmt.Sprintf("/jobs/%d/retry", th.job)}},

		"DELETE /auth/sessions/{sessionid}":    {{path: fmt.Sprintf("/auth/sessions/%d", th.session)}},
		"DELETE /auth/identities/{identityid}": {{path: fmt.Sprintf("/auth/identities/%d", th.identity)}},

		"DELETE /sources/{source}":    {{path: fmt.Sprintf("/sources/%d", th.connection)}},
		"POST /sources/{source}/sync": {{path: fmt.Sprintf("/sources/%d/sync", th.connection)}},

		// Bob isn't an admin, so all of /admin is a 404 to him, Alice's ids or not.
		"GET /admin/accounts":                      {{path: "/admin/accounts"}},
		"POST /admin/accounts":                     {{path: "/admin/accounts", body: `{"email":"mallory@example.com","password":"password123"}`}},
		"DELETE /admin/accounts/{userid}/sessions": {{path: fmt.Sprintf("/admin/accounts/%d/sessions", th.user)}},
		"POST /admin/accounts/{userid}/disable":    {{path: fmt.Sprintf("/admin/accounts/%d/disable", th.user)}},
		"POST /admin/accounts/{userid}/enable":     {{path: fmt.Sprintf("/admin/accounts/%d/enable", th.user)}},
		"GET /admin/deployment":                    {{path: "/admin/deployment"}},
		"GET /admin/jobs":                          {{path: fmt.Sprintf("/admin/jobs?user_id=%d", th.user)}},
		"DELETE /admin/jobs/{jobid}":               {{path: fmt.Sprintf("/admin/jobs/%d", th.job)}},
		"POST /admin/jobs/{jobid}/retry":           {{path: fmt.Sprintf("/admin/jobs/%d/retry", th.job)}},
		"POST /admin/reprocess":                    {{path: "/admin/reprocess", body: fmt.Sprintf(`{"user_id":%d}`, th.user)}},
		"GET /admin/sources":                       {{path: "/admin/sources"}},
	}

	// Routes that read the caller's own things and take no ids: Bob gets his own, and nothing of Alice's may be in it.
	own := map[string][]ownProbe{
		// Alice's files all have workouts, so the second lists none of hers.
		"GET /activity_files/": {{path: "/activity_files", aliceHas: true}, {path: "/activity_files?without_workout=true"}},
		"GET /workouts/":       {{path: "/workouts", aliceHas: true}, {path: "/workouts?from=2026-01-01", aliceHas: true}},
		// Totals name a workout only as longest_by_distance and longest_by_time.
		"GET /workouts/totals": {{path: "/workouts/totals", aliceHas: true}},
		"GET /workouts/totals/{every}": {
			{path: "/workouts/totals/week?from=2026-10-01&to=2026-12-01", aliceHas: true},
			{path: "/workouts/totals/month?from=2026-01-01&to=2027-01-01", aliceHas: true},
			{path: "/workouts/totals/year?from=2025-01-01&to=2027-01-01", aliceHas: true},
		},
		// The standard segments are everyone's.
		"GET /segments/":             {{path: "/segments"}},
		"GET /segments/yearly-bests": {{path: "/segments/yearly-bests", aliceHas: true}},
		// Her runs are a kilometre in about five minutes, so they have no 30-minute effort.
		"GET /segments/{name}/best": {{path: "/segments/1k/best", aliceHas: true}, {path: "/segments/30min/best"}},
		// A job carries kinds, states and ids, none of them a marker.
		"GET /jobs/":      {{path: "/jobs"}},
		"GET /routes/":    {{path: "/routes", aliceHas: true}},
		"GET /stretches/": {{path: "/stretches", aliceHas: true}},
		// A connection carries COROS's name, not Alice's.
		"GET /sources":         {{path: "/sources"}},
		"GET /auth/me":         {{path: "/auth/me", aliceHas: true}},
		"GET /auth/sessions":   {{path: "/auth/sessions", aliceHas: true}},
		"GET /auth/identities": {{path: "/auth/identities", aliceHas: true}},
		// The tar names her file files/<sha256>.
		"GET /export": {{path: "/export", aliceHas: true}},
	}

	// Routes deliberately left out, and why. A route is only added here by someone who has read its handler.
	exempt := map[string]string{
		"GET /":        "public greeting",
		"GET /ping":    "public",
		"GET /health/": "public, the database's health",

		"POST /auth/register":                "public, makes an account",
		"GET /auth/providers":                "public, what the login page offers",
		"POST /auth/tokens":                  "public, a password sign-in",
		"POST /auth/tokens/refresh":          "public; the refresh token is the credential",
		"POST /auth/tokens/revoke":           "public; the refresh token is the credential",
		"POST /auth/device":                  "public, a CLI asking to sign in",
		"POST /auth/device/token":            "public; the device code is the credential",
		"GET /auth/device/{usercode}":        "the user code belongs to a waiting CLI, not an account: whoever holds it may approve it as themselves",
		"POST /auth/device/approve":          "signs the waiting CLI in as the caller; the code is the CLI's, not an account's",
		"POST /auth/device/deny":             "turns a waiting CLI away; the code is the CLI's, not an account's",
		"GET /auth/oidc/{provider}/login":    "public, a redirect to the provider",
		"GET /auth/oidc/{provider}/callback": "public; the signed flow cookie and the provider's ID token are the credentials",
		"POST /auth/identities/{provider}":   "starts linking a provider to the caller's own account; takes a provider name, no id",
		"POST /auth/sessions":                "makes the caller's own token; takes no id",
		"DELETE /auth/session":               "ends the session the caller's own token belongs to; takes no id",

		"GET /sources/{source}/callback": "no token; the encrypted flow cookie names the account",
		"POST /sources/{source}":         "starts connecting the caller's own account; takes a kind, no id",

		"POST /activity_files/":    "stores the caller's own upload; takes no id",
		"POST /workouts/":          "makes the caller's own hand-entered workout; takes no id",
		"POST /workouts/reprocess": "queues the caller's own workouts; takes no id",
		"POST /import":             "reads an archive into the caller's own account; whoever holds an archive may import it",
	}

	walked := map[string]bool{}
	require.NoError(t, chi.Walk(a.handler.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		walked[method+" "+route] = true
		return nil
	}))
	require.NotEmpty(t, walked)
	for key := range walked {
		_, inScoped := scoped[key]
		_, inOwn := own[key]
		_, inExempt := exempt[key]
		n := 0
		for _, in := range []bool{inScoped, inOwn, inExempt} {
			if in {
				n++
			}
		}
		assert.Equal(t, 1, n, "%s is mounted: classify it once in TestEveryRouteKeepsUsersApart (scoped, own or exempt)", key)
	}
	for _, table := range []map[string]bool{keys(scoped), keys(own), keys(exempt)} {
		for key := range table {
			assert.True(t, walked[key], "%s is classified but not mounted", key)
		}
	}

	// Everything of Alice's that can be told apart in an answer, by name, so a failure doesn't print a FIT file.
	markers := map[string]string{
		"her names":         isolationMarker,
		"her file's hash":   th.fileHash,
		"her file's bytes":  th.fileContent,
		"her email address": "alice@example.com",
	}
	found := func(body []byte) []string {
		var out []string
		for _, name := range sortedKeys(markers) {
			if strings.Contains(string(body), markers[name]) {
				out = append(out, name)
			}
		}
		return out
	}

	for _, key := range sortedKeys(scoped) {
		method, _, _ := strings.Cut(key, " ")
		for _, p := range scoped[key] {
			if p.aliceSees {
				status, body := alice.send(method, p.path, p.body)
				require.Equal(t, http.StatusOK, status, "%s %s is Alice's: %s", method, p.path, body)
			}
			want := p.want
			if want == nil {
				want = []int{http.StatusNotFound}
			}
			status, body := bob.send(method, p.path, p.body)
			assert.Contains(t, want, status, "%s %s as Bob, with a body of %q", method, p.path, p.body)
			assert.Empty(t, found(body), "%s %s as Bob shows Alice's", method, p.path)
		}
	}

	for _, key := range sortedKeys(own) {
		method, _, _ := strings.Cut(key, " ")
		for _, p := range own[key] {
			status, body := bob.send(method, p.path, "")
			require.Equal(t, http.StatusOK, status, "%s %s as Bob: %s", method, p.path, body)
			assert.Empty(t, found(body), "%s %s as Bob shows Alice's", method, p.path)
			// And the check can see Alice's when it's there.
			status, body = alice.send(method, p.path, "")
			require.Equal(t, http.StatusOK, status, "%s %s as Alice: %s", method, p.path, body)
			if p.aliceHas {
				assert.NotEmpty(t, found(body), "%s %s as Alice shows none of her markers, so Bob's answer proves nothing", method, p.path)
			}
		}
	}

	t.Run("Alice still has everything", func(t *testing.T) {
		for _, path := range []string{
			fmt.Sprintf("/activity_files/%d", f),
			fmt.Sprintf("/workouts/%d", w),
			fmt.Sprintf("/workouts/%d", th.handEntered),
			fmt.Sprintf("/workouts/%d/route/override", th.second),
			fmt.Sprintf("/routes/%d", r),
			fmt.Sprintf("/stretches/%d", s),
			fmt.Sprintf("/jobs/%d", th.job),
		} {
			status, body := alice.get(path)
			assert.Equal(t, http.StatusOK, status, "%s: %s", path, body)
			assert.NotContains(t, string(body), "bob's now", path)
			assert.NotContains(t, string(body), `"walking"`, path)
		}
		ids, err := a.m.Identities(t.Context(), &tokens.UserToken{ID: th.user})
		require.NoError(t, err)
		assert.Len(t, ids.Identities, 1)
		status, body := alice.get("/auth/sessions")
		require.Equal(t, http.StatusOK, status)
		assert.Contains(t, string(body), isolationMarker+" token")
		connections := a.sources(alice).Connections
		require.Len(t, connections, 1)
		assert.Equal(t, th.connection, connections[0].ID)
	})
}

func keys[V any](m map[string]V) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
