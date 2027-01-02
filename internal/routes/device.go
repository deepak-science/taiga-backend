package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/audit"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"github.com/go-chi/chi/v5"
)

// Signing in from a CLI (docs/roadmap-archive.md, M14): the CLI starts a sign-in and polls, a signed-in user approves its code from the frontend's #/device page, and the session it gets is kept alive with a refresh token.

// mountDeviceSignIn adds the endpoints a CLI calls with no token yet.
func mountDeviceSignIn(router chi.Router, m models.Model, tok tokens.Toker, o options) {
	router.With(limitByIP(o.limits.Device)).Post("/device", startDevice(m, o))
	router.With(limitByIP(o.limits.DeviceToken)).Post("/device/token", pollDevice(m, tok))
	router.With(limitByIP(o.limits.Refresh)).Post("/tokens/refresh", refreshToken(m, tok))
	router.With(audited("sign_out")).Post("/tokens/revoke", revokeToken(m))
}

// mountDeviceApproval adds the endpoints the signed-in user's browser calls.
func mountDeviceApproval(router chi.Router, m models.Model) {
	router.Get("/device/{usercode}", getDeviceRequest(m))
	router.With(audited("device_approve")).Post("/device/approve", decideDevice(m, true))
	router.With(audited("device_deny")).Post("/device/deny", decideDevice(m, false))
	router.Get("/sessions", getSessions(m))
	router.With(audited("session_create")).Post("/sessions", postSession(m))
	router.With(audited("session_revoke")).Delete("/sessions/{sessionid}", deleteSession(m))
	router.With(audited("sign_out")).Delete("/session", signOut(m))
}

// decodeSmall reads a small JSON body; these endpoints take a field or two.
func decodeSmall(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		badRequestError(w, err)
		return false
	}
	return true
}

// writeSecretJSON is writeJSON for a response carrying a token, which nothing should keep a copy of.
func writeSecretJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, v)
}

// oauthError answers as OAuth's token endpoints do, so a client can switch on the code: {"error": "authorization_pending"}.
func oauthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

type startDeviceRequest struct {
	// ClientName says what's asking, e.g. the machine's hostname; the approval page shows it.
	ClientName string `json:"client_name"`
}

type startDeviceResponse struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	// Where the user approves it; the complete one carries the code, and still asks before approving.
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

func startDevice(m models.Model, o options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req startDeviceRequest
		// A CLI may send no body at all.
		if r.ContentLength != 0 && !decodeSmall(w, r, &req) {
			return
		}
		start, err := m.StartDeviceAuthorization(r.Context(), req.ClientName, time.Now())
		if errors.Is(err, models.ErrTooManyDevices) {
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		writeSecretJSON(w, startDeviceResponse{
			DeviceCode:              start.DeviceCode,
			UserCode:                start.UserCode,
			VerificationURI:         o.oidc.FrontendURL("#/device"),
			VerificationURIComplete: o.oidc.FrontendURL("#/device?" + url.Values{"code": {start.UserCode}}.Encode()),
			ExpiresIn:               int(models.DeviceCodeTTL.Seconds()),
			Interval:                int(models.DevicePollInterval.Seconds()),
		})
	}
}

type pollDeviceRequest struct {
	DeviceCode string `json:"device_code"`
}

// cliTokens is what a CLI signs in with: the access token every request carries, and for a new session the refresh token that buys the next one.
type cliTokens struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
}

// deviceErrors are the answers a poll gives until there's a grant.
var deviceErrors = []error{models.ErrAuthorizationPending, models.ErrSlowDown, models.ErrExpiredToken, models.ErrAccessDenied, models.ErrInvalidGrant}

func pollDevice(m models.Model, tok tokens.Toker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req pollDeviceRequest
		if !decodeSmall(w, r, &req) {
			return
		}
		grant, err := m.ExchangeDeviceCode(r.Context(), req.DeviceCode, time.Now())
		for _, known := range deviceErrors {
			if errors.Is(err, known) {
				auditDevicePoll(r, known)
				oauthError(w, known.Error())
				return
			}
		}
		if err != nil {
			audit.SignIn(r, audit.Device, "", audit.Error, 0)
			serverError(w, err)
			return
		}
		token, err := tok.EncodeUser(&tokens.UserToken{ID: grant.User.ID, Email: grant.User.Email, SessionID: grant.SessionID})
		if err != nil {
			audit.SignIn(r, audit.Device, "", audit.Error, grant.User.ID)
			serverError(w, err)
			return
		}
		noteSeen(r.Context(), m, grant.User.ID)
		audit.SignIn(r, audit.Device, "", audit.Success, grant.User.ID)
		writeSecretJSON(w, cliTokens{Token: token, RefreshToken: grant.RefreshToken, ExpiresIn: int(tokens.Lifetime.Seconds())})
	}
}

// auditDevicePoll logs a poll that ended the sign-in: turned away (by the user, or a disabled account) or with a code that's spent or run out.
// A poll still waiting is no attempt yet, and a CLI makes one every few seconds, so it writes nothing.
func auditDevicePoll(r *http.Request, err error) {
	switch err {
	case models.ErrAuthorizationPending, models.ErrSlowDown:
	case models.ErrAccessDenied:
		audit.SignIn(r, audit.Device, "", audit.Denied, 0)
	default:
		audit.SignIn(r, audit.Device, "", audit.Failure, 0)
	}
}

type refreshTokenRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func refreshToken(m models.Model, tok tokens.Toker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req refreshTokenRequest
		if !decodeSmall(w, r, &req) {
			return
		}
		user, err := m.RefreshCLISession(r.Context(), req.RefreshToken, time.Now())
		if errors.Is(err, models.ErrInvalidGrant) {
			audit.SignIn(r, audit.Refresh, "", audit.Failure, 0)
			oauthError(w, models.ErrInvalidGrant.Error())
			return
		}
		if err != nil {
			audit.SignIn(r, audit.Refresh, "", audit.Error, 0)
			serverError(w, err)
			return
		}
		token, err := tok.EncodeUser(&tokens.UserToken{ID: user.ID, Email: user.Email, SessionID: user.SessionID, ReadOnly: user.ReadOnly})
		if err != nil {
			audit.SignIn(r, audit.Refresh, "", audit.Error, user.ID)
			serverError(w, err)
			return
		}
		noteSeen(r.Context(), m, user.ID)
		audit.SignIn(r, audit.Refresh, "", audit.Success, user.ID)
		writeSecretJSON(w, cliTokens{Token: token, RefreshToken: user.RefreshToken, ExpiresIn: int(tokens.Lifetime.Seconds())})
	}
}

// revokeToken is a CLI signing out: holding the refresh token is all it takes, and an unknown one is already signed out.
func revokeToken(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req refreshTokenRequest
		if !decodeSmall(w, r, &req) {
			return
		}
		if err := m.RevokeCLISessionByToken(r.Context(), req.RefreshToken); err != nil {
			serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func getDeviceRequest(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := tokens.UserTokenFromContext(r.Context()); err != nil {
			unauthorizedHandler(w, r)
			return
		}
		req, err := m.DeviceRequest(r.Context(), chi.URLParam(r, "usercode"), time.Now())
		if models.IsNotFound(err) {
			notFoundHandler(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, req)
	}
}

type decideDeviceRequest struct {
	UserCode string `json:"user_code"`
}

// decideDevice approves the waiting CLI as the signed-in user, or turns it away; 404 once the code is decided or has run out.
func decideDevice(m models.Model, approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			unauthorizedHandler(w, r)
			return
		}
		var req decideDeviceRequest
		if !decodeSmall(w, r, &req) {
			return
		}
		if approve {
			err = m.ApproveDevice(r.Context(), req.UserCode, time.Now(), userToken)
		} else {
			err = m.DenyDevice(r.Context(), req.UserCode, time.Now())
		}
		if models.IsNotFound(err) {
			notFoundHandler(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func getSessions(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			unauthorizedHandler(w, r)
			return
		}
		sessions, err := m.CLISessions(r.Context(), userToken)
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, sessions)
	}
}

type postSessionRequest struct {
	Name string `json:"name"`
	// ReadOnly is true unless the request says false: a token that can write is the exception the user asks for.
	ReadOnly *bool `json:"read_only"`
}

// postSession makes a token on the account page: a session with no device flow, for a cron job on a box with no one to approve a code.
// Its refresh token is in the answer and nowhere else.
func postSession(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			unauthorizedHandler(w, r)
			return
		}
		var req postSessionRequest
		if !decodeSmall(w, r, &req) {
			return
		}
		readOnly := req.ReadOnly == nil || *req.ReadOnly
		made, err := m.CreateCLIToken(r.Context(), req.Name, readOnly, time.Now(), userToken)
		if errors.Is(err, models.ErrTokenName) {
			badRequestError(w, err)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		audit.Note(r.Context(), func(e *audit.Event) { e.SessionID = made.ID })
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, made)
	}
}

func deleteSession(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			unauthorizedHandler(w, r)
			return
		}
		id, err := strconv.ParseInt(chi.URLParam(r, "sessionid"), 10, 32)
		if err != nil {
			notFoundHandler(w, r)
			return
		}
		audit.Note(r.Context(), func(e *audit.Event) { e.SessionID = int32(id) })
		err = m.RevokeCLISession(r.Context(), int32(id), userToken)
		if models.IsNotFound(err) {
			notFoundHandler(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// browserToken signs a browser in: a session of its own, so the token has a sid that signing out or an admin can revoke.
func browserToken(ctx context.Context, m models.Model, tok tokens.Toker, userID int32, email string) (string, error) {
	sid, err := m.StartBrowserSession(ctx, userID, time.Now())
	if err != nil {
		return "", err
	}
	return tok.EncodeUser(&tokens.UserToken{ID: userID, Email: email, SessionID: sid})
}

// signOut ends the session the request's token belongs to, so that token stops working at once; a browser's sign-out button.
func signOut(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			unauthorizedHandler(w, r)
			return
		}
		audit.Note(r.Context(), func(e *audit.Event) { e.SessionID = userToken.SessionID })
		if err := m.RevokeCLISession(r.Context(), userToken.SessionID, userToken); err != nil && !models.IsNotFound(err) {
			serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
