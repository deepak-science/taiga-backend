package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
)

type accountState struct {
	ID            int32      `json:"id"`
	DisabledAt    *time.Time `json:"disabled_at"`
	EndedSessions int64      `json:"ended_sessions"`
}

func setDisabled(t *testing.T, admin *apiClient, userID int32, disabled bool) (int, accountState) {
	t.Helper()
	verb := "enable"
	if disabled {
		verb = "disable"
	}
	status, body := admin.post(fmt.Sprintf("/admin/accounts/%d/%s", userID, verb))
	var state accountState
	if status == http.StatusOK {
		require.NoError(t, json.Unmarshal(body, &state), string(body))
	}
	return status, state
}

// noToken are the routes that take no access token, so a disabled account's tokens have nothing to be refused by there.
var noToken = map[string]bool{
	"GET /": true, "GET /ping": true, "GET /health/": true,
	"POST /auth/register": true, "GET /auth/providers": true, "POST /auth/tokens": true,
	"POST /auth/tokens/refresh": true, "POST /auth/tokens/revoke": true,
	"POST /auth/device": true, "POST /auth/device/token": true,
	"GET /auth/oidc/{provider}/login": true, "GET /auth/oidc/{provider}/callback": true,
	"GET /sources/{source}/callback": true,
}

var routeParam = regexp.MustCompile(`\{[^}]+\}`)

func TestDisabledAccountIsRefusedEverywhere(t *testing.T) {
	a := newSourcesAPI(t)
	anon := &apiClient{t: t, srv: a.srv}
	root := a.user("root@example.com")
	_, err := a.m.SetAdmin(t.Context(), "root@example.com", true)
	require.NoError(t, err)
	alice := a.user("alice@example.com")
	bob := a.user("bob@example.com")
	_, workout := alice.uploadWorkout(testsupport.EncodeFIT(t, routeDay, []testsupport.Split{{Meters: 2000, Seconds: 600}}))
	aliceID := meID(t, alice)

	cli := newCLISession(t, alice, anon, "laptop")
	browser := passwordSignIn(t, anon, "alice@example.com")
	// A CLI the user approved before being disabled, that hasn't come for its grant yet.
	pending := startDevice(t, anon, `{"client_name":"desktop"}`)
	status, body := alice.postJSON("/auth/device/approve", fmt.Sprintf(`{"user_code":%q}`, pending.UserCode))
	require.Equal(t, http.StatusNoContent, status, string(body))
	require.True(t, cli.works(t))

	status, state := setDisabled(t, root, aliceID, true)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, aliceID, state.ID)
	require.NotNil(t, state.DisabledAt)
	assert.EqualValues(t, 3, state.EndedSessions, "the test's sign-in, the CLI's and the browser's")
	firstDisabled := *state.DisabledAt

	t.Run("every route that takes a token refuses hers", func(t *testing.T) {
		var walked []string
		require.NoError(t, chi.Walk(a.handler.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			if key := method + " " + route; !noToken[key] {
				walked = append(walked, key)
			}
			return nil
		}))
		sort.Strings(walked)
		require.NotEmpty(t, walked)
		for _, key := range walked {
			method, route, _ := strings.Cut(key, " ")
			path := routeParam.ReplaceAllString(route, "1")
			for name, c := range map[string]*apiClient{"browser": browser, "cli": cli.client, "test sign-in": alice} {
				status, _ := c.send(method, path, "{}")
				assert.Equal(t, http.StatusUnauthorized, status, "%s with her %s token", key, name)
			}
		}
	})

	t.Run("she can't sign in again", func(t *testing.T) {
		status, body := anon.postJSON("/auth/tokens", `{"email":"alice@example.com","password":"password123"}`)
		assert.Equal(t, http.StatusForbidden, status)
		assert.Contains(t, string(body), "disabled")
		status, _ = anon.postJSON("/auth/tokens", `{"email":"alice@example.com","password":"wrong"}`)
		assert.Equal(t, http.StatusUnauthorized, status, "a wrong password learns nothing about the account")

		assert.Equal(t, http.StatusBadRequest, cli.refreshWith(t, anon, cli.refresh))
		status, body = anon.postJSON("/auth/device/token", fmt.Sprintf(`{"device_code":%q}`, pending.DeviceCode))
		assert.Equal(t, "access_denied", oauthErrorOf(t, status, body), "approved before she was disabled, collected after")
	})

	t.Run("others are untouched, and admins see it", func(t *testing.T) {
		status, _ := bob.get("/workouts")
		assert.Equal(t, http.StatusOK, status)
		got := adminAccounts(t, root)
		require.NotNil(t, got["alice@example.com"].DisabledAt)
		assert.Nil(t, got["bob@example.com"].DisabledAt)
		assert.EqualValues(t, 1, got["alice@example.com"].Workouts, "her data is kept")
	})

	t.Run("disabling again keeps when it was first disabled", func(t *testing.T) {
		status, state := setDisabled(t, root, aliceID, true)
		require.Equal(t, http.StatusOK, status)
		require.NotNil(t, state.DisabledAt)
		assert.True(t, firstDisabled.Equal(*state.DisabledAt))
		assert.Zero(t, state.EndedSessions)
	})

	t.Run("enabling her restores sign-in and her data", func(t *testing.T) {
		status, state := setDisabled(t, root, aliceID, false)
		require.Equal(t, http.StatusOK, status)
		assert.Nil(t, state.DisabledAt)
		assert.Nil(t, adminAccounts(t, root)["alice@example.com"].DisabledAt)

		status, _ = browser.get("/workouts")
		assert.Equal(t, http.StatusUnauthorized, status, "the sessions disabling ended stay ended")
		again := passwordSignIn(t, anon, "alice@example.com")
		status, body := again.get(fmt.Sprintf("/workouts/%d", workout))
		assert.Equal(t, http.StatusOK, status, string(body))
		assert.True(t, newCLISession(t, again, anon, "new laptop").works(t))
	})
}

func TestDisablingGuardRails(t *testing.T) {
	srv, m, toker := newAdminAPI(t)
	anon := &apiClient{t: t, srv: srv}
	root := newUserClient(t, srv, m, toker, "root@example.com")
	second := newUserClient(t, srv, m, toker, "second@example.com")
	for _, email := range []string{"root@example.com", "second@example.com"} {
		_, err := m.SetAdmin(t.Context(), email, true)
		require.NoError(t, err)
	}
	alice := newUserClient(t, srv, m, toker, "alice@example.com")
	rootID, secondID, aliceID := meID(t, root), meID(t, second), meID(t, alice)

	t.Run("not your own account", func(t *testing.T) {
		status, body := root.post(fmt.Sprintf("/admin/accounts/%d/disable", rootID))
		assert.Equal(t, http.StatusConflict, status)
		assert.Contains(t, string(body), "your own account")
		assert.True(t, me(t, root), "still signed in, still an admin")
	})

	t.Run("an unknown account", func(t *testing.T) {
		status, _ := setDisabled(t, root, 9999, true)
		assert.Equal(t, http.StatusNotFound, status)
		status, _ = setDisabled(t, root, 9999, false)
		assert.Equal(t, http.StatusNotFound, status)
	})

	t.Run("not for anyone without the role", func(t *testing.T) {
		status, _ := setDisabled(t, alice, secondID, true)
		assert.Equal(t, http.StatusNotFound, status)
		status, _ = setDisabled(t, anon, aliceID, true)
		assert.Equal(t, http.StatusUnauthorized, status)
	})

	t.Run("another admin, while one stays", func(t *testing.T) {
		status, _ := setDisabled(t, root, secondID, true)
		require.Equal(t, http.StatusOK, status)
		status, _ = second.post(fmt.Sprintf("/admin/accounts/%d/disable", rootID))
		assert.Equal(t, http.StatusUnauthorized, status, "a disabled admin's token is refused like anyone's")
		status, _ = setDisabled(t, root, secondID, false)
		require.Equal(t, http.StatusOK, status)
	})

	t.Run("never the last enabled admin", func(t *testing.T) {
		// Through the API the caller is always another enabled admin, so this is cmd/admin's case, which acts for no account.
		_, err := m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, secondID, true, time.Now())
		require.NoError(t, err)
		_, err = m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, rootID, true, time.Now())
		assert.ErrorIs(t, err, models.ErrLastAdmin)
		assert.True(t, me(t, root))
		_, err = m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, aliceID, true, time.Now())
		assert.NoError(t, err, "anyone else can still be disabled")
	})
}

func TestDisabledAccountCantSignInThroughAProvider(t *testing.T) {
	a := newOIDCAPI(t, true, nil)
	user := a.signedIn(ada)
	_, err := a.m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, user.ID, true, time.Now())
	require.NoError(t, err)
	assert.Contains(t, a.signInError(ada), "disabled")

	_, err = a.m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, user.ID, false, time.Now())
	require.NoError(t, err)
	assert.Equal(t, user.ID, a.signedIn(ada).ID)
}

func TestAProviderLinkFinishedAfterTheDisableIsRefused(t *testing.T) {
	a := newOIDCAPI(t, true, nil)
	grace := a.passwordUser("grace@example.com")

	// Started while grace was signed in, finished at the provider after an admin disabled her.
	a.idp.SignInAs(ada)
	browser := a.browser("")
	status, body := a.call(browser, grace, http.MethodPost, "/auth/identities/fake")
	require.Equal(t, http.StatusOK, status, string(body))
	var started struct{ URL string }
	require.NoError(t, json.Unmarshal(body, &started))
	_, err := a.m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, grace.ID, true, time.Now())
	require.NoError(t, err)
	resp, err := browser.Get(started.URL)
	require.NoError(t, err)
	l := a.land(resp)
	assert.Equal(t, "/account", l.route)
	assert.Equal(t, models.ErrAccountDisabled.Error(), l.params.Get("error"))
	assert.Empty(t, l.params.Get("linked"))

	_, err = a.m.SetAccountDisabled(t.Context(), models.NewAdmins(nil), 0, grace.ID, false, time.Now())
	require.NoError(t, err)
	_, ids := a.identities(grace)
	assert.Empty(t, ids, "nothing was linked")
	assert.Equal(t, "/account", a.link(grace, ada).route)
	_, ids = a.identities(grace)
	assert.Len(t, ids, 1, "linking works again once she's enabled")
}
