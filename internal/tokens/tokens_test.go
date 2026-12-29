package tokens_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
)

// What a toker with no tokens.issuer, tokens.audience or auth.public_base_url issues and expects.
const (
	testIssuer   = "taiga"
	testAudience = "taiga"
	testSession  = 3
)

// sessions is a tokens.SessionChecker over a fixed set: session id to whether it's read-only.
type sessions map[int32]bool

func (s sessions) CheckSession(_ context.Context, sid, userID int32) (bool, error) {
	readOnly, ok := s[sid]
	if !ok || userID != 7 {
		return false, tokens.ErrSessionEnded
	}
	return readOnly, nil
}

// live has alice's one session, as goodClaims and alice() name it.
var live = sessions{testSession: false}

func alice() *tokens.UserToken {
	return &tokens.UserToken{ID: 7, Email: "alice@example.com", SessionID: testSession}
}

func noContent(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }

func callWith(handler http.Handler, method, token string) int {
	req := httptest.NewRequest(method, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w.Code
}

func TestIssuerAndAudienceFromConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg      config.Config
		iss, aud string
	}{
		"defaults":        {config.Config{}, "taiga", "taiga"},
		"public base url": {config.Config{Auth: config.AuthConfig{PublicBaseURL: "https://taiga.example.com/"}}, "https://taiga.example.com", "taiga"},
		"set": {config.Config{Auth: config.AuthConfig{PublicBaseURL: "https://taiga.example.com"}, Tokens: config.TokensConfig{Issuer: "me", Audience: "them"}},
			"me", "them"},
		// The environment no longer goes into either.
		"environment": {config.Config{App: config.AppConfig{Environment: "production"}}, "taiga", "taiga"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.Tokens.PrivateKeyPath, cfg.Tokens.PublicKeyPath = writeKeys(t, testKey).PrivateKeyPath, writeKeys(t, testKey).PublicKeyPath
			toker, err := tokens.New(cfg)
			require.NoError(t, err)
			issued, err := toker.EncodeUser(alice())
			require.NoError(t, err)
			claims := jwt.MapClaims{}
			_, _, err = jwt.NewParser().ParseUnverified(issued, claims)
			require.NoError(t, err)
			assert.Equal(t, tc.iss, claims["iss"])
			assert.Equal(t, []any{tc.aud}, claims["aud"])
			assert.Equal(t, float64(testSession), claims["sid"])
		})
	}
}

// Tokens from before item 8 carry taiga-<environment> (or, before M4, trygo-<environment>) and no sid: each is turned away with a 401, never let through or a 500.
func TestOldTokensAreTurnedAway(t *testing.T) {
	toker := newToker(t, testKey)
	with := func(iss, aud string, sid bool) string {
		claims := goodClaims()
		claims["iss"], claims["aud"] = iss, []string{aud}
		if !sid {
			delete(claims, "sid")
		}
		return sign(t, jwt.SigningMethodPS256, testKey, claims)
	}
	handler := toker.Authenticator(live)(http.HandlerFunc(noContent))

	for name, token := range map[string]string{
		"M4's issuer and audience":      with("taiga-test", "taiga-test-users", false),
		"M4's names with a sid":         with("taiga-test", "taiga-test-users", true),
		"before M4":                     with("trygo-test", "trygo-test-users", false),
		"today's names but with no sid": with(testIssuer, testAudience, false),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := toker.DecodeTokenString(token)
			require.Error(t, err)
			assert.Equal(t, http.StatusUnauthorized, callWith(handler, http.MethodGet, token))
		})
	}

	t.Run("a new token", func(t *testing.T) {
		assert.Equal(t, http.StatusNoContent, callWith(handler, http.MethodGet, with(testIssuer, testAudience, true)))
		issued, err := toker.EncodeUser(alice())
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, callWith(handler, http.MethodGet, issued))
	})
}

func TestEncodeNeedsASession(t *testing.T) {
	_, err := newToker(t, testKey).EncodeUser(&tokens.UserToken{ID: 7, Email: "alice@example.com"})
	assert.Error(t, err)
}

func TestSessionIsChecked(t *testing.T) {
	toker := newToker(t, testKey)
	other, err := toker.EncodeUser(&tokens.UserToken{ID: 7, Email: "alice@example.com", SessionID: 4})
	require.NoError(t, err)
	mine, err := toker.EncodeUser(alice())
	require.NoError(t, err)
	handler := toker.Authenticator(live)(http.HandlerFunc(noContent))

	assert.Equal(t, http.StatusNoContent, callWith(handler, http.MethodGet, mine))
	assert.Equal(t, http.StatusUnauthorized, callWith(handler, http.MethodGet, other), "a session that's gone")

	t.Run("someone else's session", func(t *testing.T) {
		bob, err := toker.EncodeUser(&tokens.UserToken{ID: 8, Email: "bob@example.com", SessionID: testSession})
		require.NoError(t, err)
		assert.Equal(t, http.StatusUnauthorized, callWith(handler, http.MethodGet, bob))
	})

	t.Run("a session read-only in the database", func(t *testing.T) {
		readOnly := toker.Authenticator(sessions{testSession: true})(http.HandlerFunc(noContent))
		assert.Equal(t, http.StatusNoContent, callWith(readOnly, http.MethodGet, mine))
		assert.Equal(t, http.StatusForbidden, callWith(readOnly, http.MethodPost, mine))
	})

	t.Run("a lookup that fails", func(t *testing.T) {
		broken := toker.Authenticator(failing{})(http.HandlerFunc(noContent))
		assert.Equal(t, http.StatusInternalServerError, callWith(broken, http.MethodGet, mine))
	})
}

type failing struct{}

func (failing) CheckSession(context.Context, int32, int32) (bool, error) {
	return false, errors.New("database is down")
}

// One keypair for the package: generating RSA keys is the slow part.
var testKey = func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
}()

func writeKeys(t *testing.T, key *rsa.PrivateKey) config.TokensConfig {
	t.Helper()
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	dir := t.TempDir()
	cfg := config.TokensConfig{PrivateKeyPath: filepath.Join(dir, "test.key"), PublicKeyPath: filepath.Join(dir, "test.pem")}
	require.NoError(t, os.WriteFile(cfg.PrivateKeyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600))
	require.NoError(t, os.WriteFile(cfg.PublicKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}), 0o600))
	return cfg
}

func newToker(t *testing.T, key *rsa.PrivateKey) tokens.Toker {
	t.Helper()
	return newTokerAt(t, "", key)
}

// newTokerAt is a toker for the deployment at that public base URL, which is its issuer.
func newTokerAt(t *testing.T, publicBaseURL string, key *rsa.PrivateKey) tokens.Toker {
	t.Helper()
	toker, err := tokens.New(config.Config{Auth: config.AuthConfig{PublicBaseURL: publicBaseURL}, Tokens: writeKeys(t, key)})
	require.NoError(t, err)
	return toker
}

// goodClaims are what the test toker would issue for alice; each case below breaks one thing.
func goodClaims() jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"email": "alice@example.com",
		"id":    7,
		"sid":   testSession,
		"iss":   testIssuer,
		"aud":   []string{testAudience},
		"iat":   now.Unix(),
		"nbf":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}
}

func sign(t *testing.T, method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(method, claims).SignedString(key)
	require.NoError(t, err)
	return signed
}

func TestRoundTrip(t *testing.T) {
	toker := newToker(t, testKey)

	signed, err := toker.EncodeUser(alice())
	require.NoError(t, err)

	user, err := toker.DecodeTokenString(signed)
	require.NoError(t, err)
	assert.Equal(t, alice(), user)

	parsed, _, err := jwt.NewParser().ParseUnverified(signed, jwt.MapClaims{})
	require.NoError(t, err)
	exp, err := parsed.Claims.GetExpirationTime()
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(tokens.Lifetime), exp.Time, time.Minute)
}

func TestForgedClaimsDecode(t *testing.T) {
	// The forging helper has to make tokens the toker takes, or the rejections below prove nothing.
	toker := newToker(t, testKey)
	user, err := toker.DecodeTokenString(sign(t, jwt.SigningMethodPS256, testKey, goodClaims()))
	require.NoError(t, err)
	assert.Equal(t, int32(7), user.ID)
}

func TestDecodeRejects(t *testing.T) {
	toker := newToker(t, testKey)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	with := func(change func(jwt.MapClaims)) jwt.MapClaims {
		claims := goodClaims()
		change(claims)
		return claims
	}

	for name, token := range map[string]string{
		"not a token":                   "definitely.not.ajwt",
		"empty":                         "",
		"another key":                   sign(t, jwt.SigningMethodPS256, otherKey, goodClaims()),
		"RS256":                         sign(t, jwt.SigningMethodRS256, testKey, goodClaims()),
		"HS256 keyed on the public key": sign(t, jwt.SigningMethodHS256, x509.MarshalPKCS1PublicKey(&testKey.PublicKey), goodClaims()),
		"unsigned":                      sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, goodClaims()),
		"expired":                       sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() })),
		"no expiry":                     sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { delete(c, "exp") })),
		"not yet valid":                 sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { c["nbf"] = time.Now().Add(time.Hour).Unix() })),
		"issued in the future":          sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { c["iat"] = time.Now().Add(time.Hour).Unix() })),
		"another issuer":                sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { c["iss"] = "someone-else" })),
		"another audience":              sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { c["aud"] = []string{"someone-else"} })),
		"no email":                      sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { delete(c, "email") })),
		"no session":                    sign(t, jwt.SigningMethodPS256, testKey, with(func(c jwt.MapClaims) { delete(c, "sid") })),
	} {
		t.Run(name, func(t *testing.T) {
			user, err := toker.DecodeTokenString(token)
			assert.Error(t, err)
			assert.Nil(t, user)
		})
	}
}

func TestTokensDoNotCrossEnvironments(t *testing.T) {
	// Same key, as when one keypair is reused: the issuer, from auth.public_base_url, is what keeps a staging token out of production.
	staging := newTokerAt(t, "https://taiga-dev.example.com", testKey)
	production := newTokerAt(t, "https://taiga.example.com", testKey)

	signed, err := staging.EncodeUser(alice())
	require.NoError(t, err)

	_, err = staging.DecodeTokenString(signed)
	require.NoError(t, err)
	_, err = production.DecodeTokenString(signed)
	assert.Error(t, err)
}

func TestNewNeedsBothKeys(t *testing.T) {
	good := writeKeys(t, testKey)
	junk := filepath.Join(t.TempDir(), "junk.pem")
	require.NoError(t, os.WriteFile(junk, []byte("not a key"), 0o600))

	for name, cfg := range map[string]config.TokensConfig{
		"missing private key":    {PrivateKeyPath: filepath.Join(t.TempDir(), "absent"), PublicKeyPath: good.PublicKeyPath},
		"missing public key":     {PrivateKeyPath: good.PrivateKeyPath, PublicKeyPath: filepath.Join(t.TempDir(), "absent")},
		"unreadable private key": {PrivateKeyPath: junk, PublicKeyPath: good.PublicKeyPath},
		"unreadable public key":  {PrivateKeyPath: good.PrivateKeyPath, PublicKeyPath: junk},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tokens.New(config.Config{Tokens: cfg})
			assert.Error(t, err)
		})
	}
}

func TestAuthenticator(t *testing.T) {
	toker := newToker(t, testKey)
	signed, err := toker.EncodeUser(alice())
	require.NoError(t, err)

	var seen *tokens.UserToken
	handler := toker.Authenticator(live)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := tokens.UserTokenFromContext(r.Context())
		require.NoError(t, err)
		seen = user
		w.WriteHeader(http.StatusNoContent)
	}))

	for name, tc := range map[string]struct {
		header string
		status int
	}{
		"bearer":                           {"Bearer " + signed, http.StatusNoContent},
		"lowercase scheme":                 {"bearer " + signed, http.StatusNoContent},
		"no header":                        {"", http.StatusUnauthorized},
		"scheme alone":                     {"Bearer ", http.StatusUnauthorized},
		"another scheme":                   {"Basic " + signed, http.StatusUnauthorized},
		"bare token":                       {signed, http.StatusUnauthorized},
		"not a token":                      {"Bearer nope", http.StatusUnauthorized},
		"claims without the standard ones": {"Bearer " + sign(t, jwt.SigningMethodPS256, testKey, jwt.MapClaims{"email": "alice@example.com", "id": 7}), http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			seen = nil
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			assert.Equal(t, tc.status, w.Code)
			if tc.status == http.StatusNoContent {
				assert.Equal(t, alice(), seen)
			} else {
				assert.Nil(t, seen, "the handler behind the middleware never ran")
			}
		})
	}
}

func TestUserTokenFromContextWithoutOne(t *testing.T) {
	_, err := tokens.UserTokenFromContext(httptest.NewRequest(http.MethodGet, "/", nil).Context())
	assert.Error(t, err)
}

func TestRequestLogsLeaveOutTheEmailAndClaims(t *testing.T) {
	logs := testsupport.CaptureLogs(t)
	toker := newToker(t, testKey)
	signed, err := toker.EncodeUser(alice())
	require.NoError(t, err)

	handler := toker.Authenticator(live)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := tokens.UserTokenFromContext(r.Context())
		require.NoError(t, err)
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, header := range []string{"Bearer " + signed, "Bearer " + sign(t, jwt.SigningMethodPS256, testKey, jwt.MapClaims{"email": "alice@example.com", "id": 7}), ""} {
		req := httptest.NewRequest(http.MethodGet, "/workouts", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}

	out := logs.String()
	assert.Contains(t, out, "user_id=7", "the debug line still says who")
	assert.Contains(t, out, "token_kind=access")
	parts := strings.Split(signed, ".")
	for _, secret := range append([]string{"alice@example.com", "alice", testIssuer, testAudience, signed}, parts...) {
		assert.NotContains(t, out, secret)
	}
}

func TestReadOnlyTokenOnlyReads(t *testing.T) {
	toker := newToker(t, testKey)
	readOnly, err := toker.EncodeUser(&tokens.UserToken{ID: 7, Email: "alice@example.com", SessionID: testSession, ReadOnly: true})
	require.NoError(t, err)
	decoded, err := toker.DecodeTokenString(readOnly)
	require.NoError(t, err)
	assert.True(t, decoded.ReadOnly)
	plain, err := toker.EncodeUser(alice())
	require.NoError(t, err)

	handler := toker.Authenticator(live)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		for token, want := range map[string]int{plain: http.StatusNoContent, readOnly: http.StatusForbidden} {
			if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
				want = http.StatusNoContent
			}
			req := httptest.NewRequest(method, "/workouts", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			assert.Equal(t, want, w.Code, "%s, read-only %t", method, token == readOnly)
		}
	}
}
