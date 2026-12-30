package routes

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/audit"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/oidc"
	"gitea.deepak.science/deepak/taiga/internal/ratelimit"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"github.com/go-chi/chi/v5"
)

func newAuthRouter(m models.Model, tok tokens.Toker, o options) http.Handler {
	router := chi.NewRouter()

	router.Get("/providers", getProvidersFunc(o))
	switch {
	case !o.passwordLogin:
		router.Post("/register", passwordLoginOff)
		router.Post("/tokens", passwordLoginOff)
	case o.registrationOpen:
		router.With(audited("register")).Post("/register", postUser(m))
		router.With(limitByIP(o.limits.LoginIP)).Post("/tokens", createTokenFunc(m, tok, o.limits.LoginEmail))
	default:
		router.Post("/register", registrationClosed)
		router.With(limitByIP(o.limits.LoginIP)).Post("/tokens", createTokenFunc(m, tok, o.limits.LoginEmail))
	}

	mountDeviceSignIn(router, m, tok, o)
	router.With(limitByIP(o.limits.OIDCLogin)).Get("/oidc/{provider}/login", oidcLogin(o.oidc))
	router.Get("/oidc/{provider}/callback", oidcCallback(m, tok, o.oidc))
	router.Group(func(r chi.Router) {
		r.Use(tok.Authenticator(m))
		r.Get("/me", getMe(m, o.admins))
		r.Get("/identities", getIdentities(m, o))
		r.Post("/identities/{provider}", linkIdentity(o.oidc))
		r.With(audited("identity_unlink")).Delete("/identities/{identityid}", unlinkIdentity(m, o))
		mountDeviceApproval(r, m)
	})
	return router
}

type providerInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// providersResponse tells the login page what to offer.
type providersResponse struct {
	PasswordLogin    bool           `json:"password_login"`
	RegistrationOpen bool           `json:"registration_open"`
	Providers        []providerInfo `json:"providers"`
	// DeviceLogin says a CLI can sign in through POST /auth/device; absent from backends that predate it.
	DeviceLogin bool `json:"device_login"`
}

func getProvidersFunc(o options) http.HandlerFunc {
	providers := []providerInfo{}
	for _, p := range o.oidc.Providers() {
		providers = append(providers, providerInfo{Name: p.Name, DisplayName: p.DisplayName})
	}
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, providersResponse{
			PasswordLogin:    o.passwordLogin,
			RegistrationOpen: o.passwordLogin && o.registrationOpen,
			Providers:        providers,
			DeviceLogin:      true,
		})
	}
}

func passwordLoginOff(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "password sign-in is off; sign in with a provider", http.StatusForbidden)
}

// oidcLogin sends the browser to the provider to sign in.
func oidcLogin(reg *oidc.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := reg.Provider(chi.URLParam(r, "provider"))
		if !ok {
			notFoundHandler(w, r)
			return
		}
		http.Redirect(w, r, reg.Begin(w, p, 0), http.StatusFound)
	}
}

// signInErrors are safe and useful to show the user as they are; anything else is logged and reported as a plain failure.
var signInErrors = []error{oidc.ErrFlow, models.ErrSignupClosed, models.ErrNoEmail, models.ErrEmailTaken, models.ErrIdentityTaken, models.ErrAccountDisabled}

func signInMessage(p *oidc.Provider, err error) string {
	var pe *oidc.ProviderError
	if errors.As(err, &pe) {
		return pe.Error()
	}
	for _, known := range signInErrors {
		if errors.Is(err, known) {
			return err.Error()
		}
	}
	log.Printf("sign-in with %s failed: %v", p.Name, err)
	return "signing in with " + p.DisplayName + " failed; try again"
}

// signInOutcome is the audit outcome of a failed sign-in or link: a disabled account is denied, an error signInMessage shows the user is a failure, anything else the server's error.
func signInOutcome(err error) string {
	if errors.Is(err, models.ErrAccountDisabled) {
		return audit.Denied
	}
	var pe *oidc.ProviderError
	if errors.As(err, &pe) {
		return audit.Failure
	}
	for _, known := range signInErrors {
		if errors.Is(err, known) {
			return audit.Failure
		}
	}
	return audit.Error
}

// oidcCallback finishes a provider sign-in or link and sends the browser back to the frontend: to #/login/callback with a token (in the fragment, which browsers don't send to servers or write to logs) or an error, or to #/account after linking.
func oidcCallback(m models.Model, tok tokens.Toker, reg *oidc.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := reg.Provider(chi.URLParam(r, "provider"))
		if !ok {
			notFoundHandler(w, r)
			return
		}
		back := func(route string, params url.Values) {
			http.Redirect(w, r, reg.FrontendURL("#/"+route+"?"+params.Encode()), http.StatusFound)
		}
		res, err := reg.Finish(r.Context(), w, r, p)
		if err != nil {
			// Whether it was a sign-in or a link is in the flow cookie that didn't check out, so it counts as a sign-in.
			audit.SignIn(r, audit.OIDC, p.Name, signInOutcome(err), 0)
			back("login/callback", url.Values{"error": {signInMessage(p, err)}})
			return
		}
		id := models.Identity(res.Identity)

		if res.LinkUser != 0 {
			link := audit.Event{Event: "identity_link", Provider: p.Name, Outcome: audit.Success, UserID: res.LinkUser}
			if err := m.LinkIdentity(r.Context(), id, &tokens.UserToken{ID: res.LinkUser}); err != nil {
				link.Outcome = signInOutcome(err)
				audit.Log(r, link)
				back("account", url.Values{"error": {signInMessage(p, err)}})
				return
			}
			audit.Log(r, link)
			back("account", url.Values{"linked": {p.Name}})
			return
		}

		user, err := m.SignInWithIdentity(r.Context(), id, models.SignInPolicy{AllowSignup: p.AllowSignup, LinkByVerifiedEmail: p.LinkByVerifiedEmail})
		if err != nil {
			audit.SignIn(r, audit.OIDC, p.Name, signInOutcome(err), 0)
			back("login/callback", url.Values{"error": {signInMessage(p, err)}})
			return
		}
		token, err := browserToken(r.Context(), m, tok, user.ID, user.Email)
		if err != nil {
			audit.SignIn(r, audit.OIDC, p.Name, signInOutcome(err), user.ID)
			back("login/callback", url.Values{"error": {signInMessage(p, err)}})
			return
		}
		noteSeen(r.Context(), m, user.ID)
		audit.SignIn(r, audit.OIDC, p.Name, audit.Success, user.ID)
		back("login/callback", url.Values{"token": {token}})
	}
}

type identityResponse struct {
	ID int32 `json:"id"`
	// The configured provider the identity came from; empty if it's no longer configured.
	Provider    string    `json:"provider"`
	DisplayName string    `json:"display_name"`
	Issuer      string    `json:"issuer"`
	EmailAtLink string    `json:"email_at_link"`
	CreatedAt   time.Time `json:"created_at"`
}

type identitiesResponse struct {
	// Whether the user can sign in with a password: they have one and password login is on.
	Password   bool               `json:"password"`
	Identities []identityResponse `json:"identities"`
}

func getIdentities(m models.Model, o options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			serverError(w, err)
			return
		}
		ids, err := m.Identities(r.Context(), userToken)
		if err != nil {
			serverError(w, err)
			return
		}
		out := identitiesResponse{Password: ids.HasPassword && o.passwordLogin, Identities: []identityResponse{}}
		for _, i := range ids.Identities {
			resp := identityResponse{ID: i.ID, DisplayName: i.Issuer, Issuer: i.Issuer, EmailAtLink: i.EmailAtLink, CreatedAt: i.CreatedAt}
			for _, p := range o.oidc.Providers() {
				if p.Issuer == i.Issuer {
					resp.Provider, resp.DisplayName = p.Name, p.DisplayName
				}
			}
			out.Identities = append(out.Identities, resp)
		}
		writeJSON(w, out)
	}
}

type linkResponse struct {
	URL string `json:"url"`
}

// linkIdentity starts a flow that links the provider's identity to the signed-in user; the frontend sends the browser to the returned URL.
// It can't redirect itself: a fetch carrying the bearer token doesn't navigate.
func linkIdentity(reg *oidc.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			serverError(w, err)
			return
		}
		p, ok := reg.Provider(chi.URLParam(r, "provider"))
		if !ok {
			notFoundHandler(w, r)
			return
		}
		writeJSON(w, linkResponse{URL: reg.Begin(w, p, userToken.ID)})
	}
}

func unlinkIdentity(m models.Model, o options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userToken, err := tokens.UserTokenFromContext(r.Context())
		if err != nil {
			serverError(w, err)
			return
		}
		id, err := strconv.ParseInt(chi.URLParam(r, "identityid"), 10, 32)
		if err != nil {
			badRequestError(w, err)
			return
		}
		var issuers []string
		for _, p := range o.oidc.Providers() {
			issuers = append(issuers, p.Issuer)
		}
		err = m.UnlinkIdentity(r.Context(), int32(id), o.passwordLogin, issuers, userToken)
		switch {
		case models.IsNotFound(err):
			notFoundHandler(w, r)
		case errors.Is(err, models.ErrLastSignIn):
			conflictError(w, err)
		case err != nil:
			serverError(w, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

func accountDisabled(w http.ResponseWriter) {
	http.Error(w, "this account is disabled; ask an admin", http.StatusForbidden)
}

func registrationClosed(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "registration is closed; ask an admin for an account", http.StatusForbidden)
}

// type createUserResponse struct {
// 	Email string `json:"email"`
// }

func postUser(m models.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// golang we always need this
		ctx := r.Context()

		// limit body size
		r.Body = http.MaxBytesReader(w, r.Body, 1024)

		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var req models.CreateUserRequest
		err := dec.Decode(&req)
		if err != nil {
			badRequestError(w, err)
			return
		}

		createUserResponse, err := m.CreateUser(ctx, &req)
		if err != nil {
			log.Printf("error creating a user: %v", err)
			serverError(w, err)
			return
		}
		audit.Note(ctx, func(e *audit.Event) { e.UserID = createUserResponse.Id })

		w.WriteHeader(http.StatusCreated)
		w.Header().Add("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(createUserResponse); err != nil {
			serverError(w, err)
		}
	}
}

type loginCreds struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}
type createdToken struct {
	Token string `json:"token"`
}

func createTokenFunc(m models.Model, tok tokens.Toker, byEmail *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {

		ctx := r.Context()

		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var creds loginCreds
		err := dec.Decode(&creds)
		if err != nil {
			badRequestError(w, err)
			return
		}
		err = dec.Decode(&struct{}{})
		if err != io.EOF {
			badRequestError(w, err)
			return
		}

		// After the IP's bucket (the route's middleware), so guessing one account's password from many addresses is slow too.
		if !allowEmail(w, byEmail, creds.Email) {
			return
		}

		user, err := m.VerifyUserByEmailPassword(ctx, creds.Email, creds.Password)
		if errors.Is(err, models.ErrInvalidLogin) {
			// No user id: the account the email names, if any, isn't said, and the email never goes in the log.
			audit.SignIn(r, audit.Password, "", audit.Failure, 0)
			unauthorizedHandler(w, r)
			return
		}
		if err != nil {
			audit.SignIn(r, audit.Password, "", audit.Error, 0)
			serverError(w, err)
			return
		}
		token, err := browserToken(ctx, m, tok, user.ID, user.Email)
		if errors.Is(err, models.ErrAccountDisabled) {
			// Only after the password checked out, so the answer says nothing about an account to someone without it.
			audit.SignIn(r, audit.Password, "", audit.Denied, user.ID)
			accountDisabled(w)
			return
		}
		if err != nil {
			audit.SignIn(r, audit.Password, "", audit.Error, user.ID)
			log.Printf("Failed to encode user: %v", err)
			serverError(w, err)
			return
		}

		noteSeen(ctx, m, user.ID)
		audit.SignIn(r, audit.Password, "", audit.Success, user.ID)
		w.Header().Add("Content-Type", "application/json")

		response := &createdToken{Token: token}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			serverError(w, err)
			return
		}
	}
}
