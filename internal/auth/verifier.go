package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/team6083/partbook/internal/roles"
)

// AllowedAlgs are the signature algorithms accepted for access tokens. They
// are never taken from the token header. "none" and HS* must never appear
// here. Extending to other asymmetric algorithms also requires teaching
// parseJWK about the corresponding key type.
var AllowedAlgs = []string{"RS256"}

const (
	// MinJWKSRefetch is the minimum time between two JWKS fetches, process
	// wide. It bounds refetches triggered by unknown key ids.
	MinJWKSRefetch = time.Minute
	// jwksMaxAge forces a refresh on use when the cache is older than this,
	// so that retired keys eventually disappear.
	jwksMaxAge = time.Hour
	// retryBackoff spaces out attempts while nothing has been loaded yet
	// (discovery or first JWKS fetch failed).
	retryBackoff  = 5 * time.Second
	fetchTimeout  = 5 * time.Second
	maxFetchBytes = 1 << 20
)

// ErrInvalidToken means the token is missing, malformed or fails validation
// (401 unauthenticated).
var ErrInvalidToken = errors.New("invalid token")

// ErrUpstream means the identity provider could not be reached or returned
// something unusable (503 upstream_unavailable).
var ErrUpstream = errors.New("identity provider unavailable")

var errNoUsableKeys = errors.New("jwks: no usable signing keys")

// TokenVerifier turns a raw bearer token into a Principal.
type TokenVerifier interface {
	Verify(ctx context.Context, rawToken string) (*Principal, error)
}

// VerifierConfig configures a Verifier.
type VerifierConfig struct {
	Issuer   string
	Audience string
	// ClockSkew is the leeway applied to exp and nbf.
	ClockSkew time.Duration

	HTTPClient *http.Client     // default: client with a 5s timeout
	Now        func() time.Time // default: time.Now
	Logger     *slog.Logger     // default: slog.Default()
}

// Verifier validates access tokens against an OIDC issuer. Discovery and the
// JWKS fetch are lazy: nothing touches the network until the first token is
// verified, so the service starts even when the IdP is down; requests made
// while it is unreachable (or its JWKS has no usable signing key) fail with
// ErrUpstream. After a successful load, failed refreshes keep the old keys.
type Verifier struct {
	cfg    VerifierConfig
	parser *jwt.Parser

	mu          sync.Mutex
	jwksURI     string
	discoveryAt time.Time // last failed discovery attempt
	keys        map[string]*rsa.PublicKey
	loaded      bool
	lastFetch   time.Time // last JWKS fetch attempt (success or failure)
	lastErr     error
}

// NewVerifier creates a Verifier. It performs no network I/O.
func NewVerifier(cfg VerifierConfig) *Verifier {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: fetchTimeout}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	v := &Verifier{cfg: cfg}
	v.parser = jwt.NewParser(
		jwt.WithValidMethods(AllowedAlgs),
		jwt.WithIssuer(cfg.Issuer),
		jwt.WithAudience(cfg.Audience),
		jwt.WithLeeway(cfg.ClockSkew),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(cfg.Now),
	)
	return v
}

type accessClaims struct {
	jwt.RegisteredClaims
	Typ               string `json:"typ"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
	Email             string `json:"email"`
	RealmAccess       struct {
		Roles []string `json:"roles"`
	} `json:"realm_access"`
	ResourceAccess map[string]struct {
		Roles []string `json:"roles"`
	} `json:"resource_access"`
}

// Verify validates rawToken and returns the caller. Errors wrap
// ErrInvalidToken or ErrUpstream.
func (v *Verifier) Verify(ctx context.Context, rawToken string) (*Principal, error) {
	var claims accessClaims
	tok, err := v.parser.ParseWithClaims(rawToken, &claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("token has no kid")
		}
		return v.key(ctx, kid)
	})
	if err != nil {
		if errors.Is(err, ErrUpstream) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if !tok.Valid {
		return nil, fmt.Errorf("%w: token not valid", ErrInvalidToken)
	}
	if claims.Subject == "" {
		return nil, fmt.Errorf("%w: missing sub", ErrInvalidToken)
	}
	// The payload claim typ distinguishes access tokens from ID, Refresh and
	// Offline tokens (the JWT header typ is irrelevant).
	if claims.Typ != "Bearer" {
		return nil, fmt.Errorf("%w: token type %q is not Bearer", ErrInvalidToken, claims.Typ)
	}

	p := &Principal{Sub: claims.Subject, Name: claims.Name, Email: claims.Email}
	if p.Name == "" {
		p.Name = claims.PreferredUsername
	}
	if p.Name == "" {
		p.Name = claims.Subject
	}
	p.Roles = roles.Held{Realm: claims.RealmAccess.Roles, Client: map[string][]string{}}
	for client, access := range claims.ResourceAccess {
		p.Roles.Client[client] = access.Roles
	}
	return p, nil
}

// key returns the signing key for kid, refetching the JWKS at most once per
// MinJWKSRefetch (every retryBackoff while nothing is loaded).
//
// Failure handling: once a usable key set is cached, later refetch failures
// (network, HTTP status, bad JSON) are logged at WARN and the old cache keeps
// serving. A fetch that succeeds but contains no usable signing key at all
// (every key filtered out) is an IdP misconfiguration: it is logged at ERROR,
// never replaces a non-empty cache, and with nothing cached yet fails with
// ErrUpstream (503), not ErrInvalidToken. An unknown kid while usable keys
// exist is a plain invalid token (401).
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if err := v.discoverLocked(ctx); err != nil {
		return nil, err
	}

	now := v.cfg.Now()
	k, found := v.keys[kid]
	stale := v.loaded && now.Sub(v.lastFetch) >= jwksMaxAge
	if v.loaded && found && !stale {
		return k, nil
	}

	gap := MinJWKSRefetch
	if !v.loaded {
		gap = retryBackoff
	}
	if v.lastFetch.IsZero() || now.Sub(v.lastFetch) >= gap {
		v.lastFetch = now
		keys, received, err := v.fetchJWKS(ctx)
		if err == nil && len(keys) == 0 {
			v.cfg.Logger.Error("jwks has no usable signing keys",
				"jwks_uri", v.jwksURI, "keys_received", received, "keys_ignored", received-len(keys))
			err = errNoUsableKeys
		}
		switch {
		case err == nil:
			v.keys, v.loaded, v.lastErr = keys, true, nil
		case !v.loaded:
			v.lastErr = err
			return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
		default:
			// Keep serving from the old keys. The empty-set case was
			// already logged at ERROR above.
			if !errors.Is(err, errNoUsableKeys) {
				v.cfg.Logger.Warn("jwks refresh failed", "error", err.Error())
			}
		}
		k, found = v.keys[kid]
	} else if !v.loaded {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, v.lastErr)
	}
	if !found {
		return nil, fmt.Errorf("unknown signing key %q", kid)
	}
	return k, nil
}

func (v *Verifier) discoverLocked(ctx context.Context) error {
	if v.jwksURI != "" {
		return nil
	}
	now := v.cfg.Now()
	if !v.discoveryAt.IsZero() && now.Sub(v.discoveryAt) < retryBackoff {
		return fmt.Errorf("%w: %v", ErrUpstream, v.lastErr)
	}
	uri, err := v.discover(ctx)
	if err != nil {
		v.discoveryAt, v.lastErr = now, err
		v.cfg.Logger.Error("oidc discovery failed", "issuer", v.cfg.Issuer, "error", err.Error())
		return fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	v.jwksURI = uri
	return nil
}

func (v *Verifier) discover(ctx context.Context) (string, error) {
	u := strings.TrimSuffix(v.cfg.Issuer, "/") + "/.well-known/openid-configuration"
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := v.getJSON(ctx, u, &doc); err != nil {
		return "", fmt.Errorf("discovery: %w", err)
	}
	if doc.Issuer != v.cfg.Issuer {
		return "", fmt.Errorf("discovery: issuer %q does not match configured OIDC_ISSUER", doc.Issuer)
	}
	if !strings.HasPrefix(doc.JWKSURI, "https://") && !strings.HasPrefix(doc.JWKSURI, "http://") {
		return "", errors.New("discovery: jwks_uri missing or not an http(s) URL")
	}
	return doc.JWKSURI, nil
}

type jwk struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// fetchJWKS returns the usable signing keys by kid and the number of keys the
// endpoint returned. The map may be empty; the caller decides what that means.
func (v *Verifier) fetchJWKS(ctx context.Context) (map[string]*rsa.PublicKey, int, error) {
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := v.getJSON(ctx, v.jwksURI, &set); err != nil {
		return nil, 0, fmt.Errorf("jwks: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		// Only signature keys: use=sig or no use at all.
		if k.Kid == "" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		// A JWK that names an algorithm must name an allowed one.
		if k.Alg != "" && !contains(AllowedAlgs, k.Alg) {
			continue
		}
		pub, err := parseRSA(k)
		if err != nil {
			v.cfg.Logger.Warn("ignoring unusable jwk", "kid", k.Kid, "error", err.Error())
			continue
		}
		keys[k.Kid] = pub
	}
	return keys, len(set.Keys), nil
}

func parseRSA(k jwk) (*rsa.PublicKey, error) {
	if k.Kty != "RSA" {
		return nil, fmt.Errorf("unsupported kty %q", k.Kty)
	}
	nb, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, fmt.Errorf("bad modulus: %w", err)
	}
	eb, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, fmt.Errorf("bad exponent: %w", err)
	}
	e := new(big.Int).SetBytes(eb)
	if !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 {
		return nil, errors.New("unsupported exponent")
	}
	n := new(big.Int).SetBytes(nb)
	if n.BitLen() < 2048 {
		return nil, errors.New("RSA key shorter than 2048 bits")
	}
	return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
}

func (v *Verifier) getJSON(ctx context.Context, url string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxFetchBytes)).Decode(out)
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
