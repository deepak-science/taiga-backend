package tokens

import (
	"context"
	"crypto/rsa"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"github.com/golang-jwt/jwt/v5"

	// "net/http"
	"time"
)

// Lifetime is how long a token is good for; a CLI session buys a new one with its refresh token.
const Lifetime = 2 * time.Hour

type Toker interface {
	EncodeUser(userToken *UserToken) (string, error)
	DecodeTokenString(tokenString string) (*UserToken, error)
	Authenticator(http.Handler) http.Handler
}

type rsaToker struct {
	publicKey  *rsa.PublicKey
	privateKey *rsa.PrivateKey
	issuer     string
	audience   string
}

// Issuer is the issuer a toker in that environment signs with and expects.
// It was trygo-<environment> until M4's rename, so a token from before it fails the check and gets a 401.
func Issuer(environment string) string {
	if environment == "" {
		return "taiga-app"
	}
	return "taiga-" + environment
}

// Audience is the audience a toker in that environment signs with and expects.
func Audience(environment string) string {
	if environment == "" {
		return "taiga-users"
	}
	return "taiga-" + environment + "-users"
}

// returns a new toker for the given secret key
func New(cfg config.Config) (Toker, error) {
	issuer, audience := Issuer(cfg.App.Environment), Audience(cfg.App.Environment)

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
		issuer:     issuer,
		audience:   audience,
	}, nil
}

type standardClaims struct {
	Email string `json:"email"`
	ID    int32  `json:"id"`
	// ReadOnly marks a token from a read-only CLI session; every other token leaves it out.
	ReadOnly bool `json:"read_only,omitempty"`
	jwt.RegisteredClaims
}

func (tok *rsaToker) EncodeUser(userToken *UserToken) (string, error) {
	claims := standardClaims{
		userToken.Email,
		userToken.ID,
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

	return &UserToken{
		ID:       claims.ID,
		Email:    claims.Email,
		ReadOnly: claims.ReadOnly,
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

func (tok *rsaToker) Authenticator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenString := tokenFromHeader(r)
		if tokenString == "" {
			slog.Debug("request without a bearer token", "path", r.URL.Path)
			unauthorized(w, r)
			return
		}

		userToken, err := tok.DecodeTokenString(tokenString)
		if err != nil {
			slog.Debug("request with a token that didn't verify", "path", r.URL.Path, "error", err)
			unauthorized(w, r)
			return
		}
		if userToken.ReadOnly && !readMethods[r.Method] {
			slog.Debug("read-only token turned away", "user_id", userToken.ID, "method", r.Method, "path", r.URL.Path)
			http.Error(w, "this token is read-only", http.StatusForbidden)
			return
		}

		// map our verified fields to our context for later.
		// Only the user id and the token's kind are logged, and at debug: never the email, the claims or the token.
		slog.Debug("authenticated request", "user_id", userToken.ID, "token_kind", "access")
		// this is the only place we should drop this boy on the context, because it's the only place it's authenticated
		// we can enforce this to some degree with a non-exported type
		ctx := context.WithValue(r.Context(), userTokenCtxKey, userToken)

		// authenticated
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func UserTokenFromContext(ctx context.Context) (*UserToken, error) {
	token, ok := ctx.Value(userTokenCtxKey).(*UserToken)
	if !ok {
		return nil, fmt.Errorf("could not extract token from context")
	}
	return token, nil
}
