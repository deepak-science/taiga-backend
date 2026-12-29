package tokens

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

// Lifetime is how long a token is good for; a CLI session buys a new one with its refresh token.
const Lifetime = 2 * time.Hour

// ErrSessionEnded is a session that was revoked, lapsed or never was: its tokens are turned away with a 401.
var ErrSessionEnded = errors.New("the session has ended")

// SessionChecker is what the token check asks on every request: whether the token's session is still live.
// It's the model's (one lookup by primary key, models.CheckSession), so revoking a session stops its tokens at once.
type SessionChecker interface {
	// CheckSession returns ErrSessionEnded unless session sid is live and the user's, and says whether its tokens may only read.
	CheckSession(ctx context.Context, sid, userID int32) (readOnly bool, err error)
}

type Toker interface {
	EncodeUser(userToken *UserToken) (string, error)
	// DecodeTokenString checks a token's signature and claims; it doesn't ask whether its session is live, as Authenticator does.
	DecodeTokenString(tokenString string) (*UserToken, error)
	// Authenticator is the middleware for routes that need a token: signature, claims, then the session.
	Authenticator(sessions SessionChecker) func(http.Handler) http.Handler
}

type rsaToker struct {
	publicKey  *rsa.PublicKey
	privateKey *rsa.PrivateKey
	issuer     string
	audience   string
}

// returns a new toker for the given secret key
func New(cfg config.Config) (Toker, error) {
	rawPrivateKey, err := os.ReadFile(cfg.Tokens.PrivateKeyPath)
	if err != nil {
		log.Printf("error reading private key: %v", err)
		return nil, err
	}
	rawPublicKey, err := os.ReadFile(cfg.Tokens.PublicKeyPath)
	if err != nil {
		log.Printf("error reading public key: %v", err)
		return nil, err
	}

	privateKey, err := jwt.ParseRSAPrivateKeyFromPEM(rawPrivateKey)
	if err != nil {
		log.Printf("error parsing private key: %v", err)
		return nil, err
	}

	publicKey, err := jwt.ParseRSAPublicKeyFromPEM(rawPublicKey)
	if err != nil {
		log.Printf("error parsing public key: %v", err)
		return nil, err
	}

	return &rsaToker{
		publicKey:  publicKey,
		privateKey: privateKey,
		issuer:     cfg.TokenIssuer(),
		audience:   cfg.TokenAudience(),
	}, nil
}

type standardClaims struct {
	Email string `json:"email"`
	ID    int32  `json:"id"`
	// SessionID is the cli_sessions row the token was issued for, browser or CLI; the token is good only while it's there.
	SessionID int32 `json:"sid"`
	// ReadOnly marks a token from a read-only CLI session; every other token leaves it out.
	ReadOnly bool `json:"read_only,omitempty"`
	jwt.RegisteredClaims
}

func (tok *rsaToker) EncodeUser(userToken *UserToken) (string, error) {
	if userToken.SessionID == 0 {
		return "", fmt.Errorf("a token for user %d needs a session", userToken.ID)
	}
	claims := standardClaims{
		userToken.Email,
		userToken.ID,
		userToken.SessionID,
		userToken.ReadOnly,
		jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(Lifetime)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()),
			Issuer:    tok.issuer,
			Audience:  []string{tok.audience},
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodPS256, claims)

	signed, err := token.SignedString(tok.privateKey)
	if err != nil {
		log.Printf("error signing a token for user %d: %v", userToken.ID, err)
		return signed, err
	}

	return signed, nil

}

type UserToken struct {
	ID    int32
	Email string
	// SessionID is the session the token belongs to (the sid claim); revoking it ends the token.
	SessionID int32
	// ReadOnly is a token that may only read: Authenticator turns it away from anything but GET, HEAD and OPTIONS.
	ReadOnly bool
}

// readMethods are what a read-only token may send.
var readMethods = map[string]bool{http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true}

func (tok *rsaToker) DecodeTokenString(tokenString string) (*UserToken, error) {

	token, err := jwt.ParseWithClaims(tokenString, &standardClaims{}, func(token *jwt.Token) (any, error) {
		return tok.publicKey, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodPS256.Alg()}),
		jwt.WithAudience(tok.audience),
		jwt.WithIssuer(tok.issuer),
		jwt.WithExpirationRequired(), // Requires and validates 'exp' claim
		jwt.WithIssuedAt(),           // Enables 'iat' claim validation
		jwt.WithTimeFunc(time.Now),   // Consistent time source for all validations
	)
	if err != nil {
		return nil, err
	}

	if !token.Valid {
		return nil, fmt.Errorf("token is not valid")
	}

	claims, ok := token.Claims.(*standardClaims)
	if !ok {
		return nil, fmt.Errorf("failed to parse claims")
	}

	// Business logic validation (not handled by jwt.With* methods)
	if claims.Email == "" {
		return nil, fmt.Errorf("email claim is required")
	}
	// Tokens from before sessions were checked have none, and can't be revoked: they're turned away like expired ones.
	if claims.SessionID == 0 {
		return nil, fmt.Errorf("sid claim is required")
	}

	return &UserToken{
		ID:        claims.ID,
		Email:     claims.Email,
		SessionID: claims.SessionID,
		ReadOnly:  claims.ReadOnly,
	}, nil
}

func tokenFromHeader(r *http.Request) string {
	bearer := r.Header.Get("Authorization")
	if len(bearer) > 7 && strings.ToUpper(bearer[0:6]) == "BEARER" {
		return bearer[7:]
	}
	return ""
}

func unauthorized(w http.ResponseWriter, r *http.Request) {
	code := http.StatusUnauthorized
	http.Error(w, http.StatusText(code), code)
}

type contextKey struct {
	name string
}

var userTokenCtxKey = &contextKey{"UserToken"}

func (tok *rsaToker) Authenticator(sessions SessionChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenString := tokenFromHeader(r)
			if tokenString == "" {
				slog.Debug("request without a bearer token")
				unauthorized(w, r)
				return
			}

			userToken, err := tok.DecodeTokenString(tokenString)
			if err != nil {
				slog.Debug("request with a token that didn't verify", "error", err)
				unauthorized(w, r)
				return
			}
			readOnly, err := sessions.CheckSession(r.Context(), userToken.SessionID, userToken.ID)
			if errors.Is(err, ErrSessionEnded) {
				slog.Debug("request with a token whose session has ended", "user_id", userToken.ID, "session_id", userToken.SessionID)
				unauthorized(w, r)
				return
			}
			if err != nil {
				slog.Error("checking a token's session", "user_id", userToken.ID, "error", err)
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
			// Either the claim or the session row makes the token read-only.
			userToken.ReadOnly = userToken.ReadOnly || readOnly
			if userToken.ReadOnly && !readMethods[r.Method] {
				slog.Debug("read-only token turned away", "user_id", userToken.ID, "method", r.Method)
				http.Error(w, "this token is read-only", http.StatusForbidden)
				return
			}

			// map our verified fields to our context for later.
			// Only the user id and the token's kind are logged, and at debug: never the email, the claims, the token or the path (the request log has the route).
			slog.Debug("authenticated request", "user_id", userToken.ID, "token_kind", "access")
			// this is the only place we should drop this boy on the context, because it's the only place it's authenticated
			// we can enforce this to some degree with a non-exported type
			ctx := context.WithValue(r.Context(), userTokenCtxKey, userToken)

			// authenticated
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func UserTokenFromContext(ctx context.Context) (*UserToken, error) {
	token, ok := ctx.Value(userTokenCtxKey).(*UserToken)
	if !ok {
		return nil, fmt.Errorf("could not extract token from context")
	}
	return token, nil
}
