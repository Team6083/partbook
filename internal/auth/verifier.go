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
	"runtime/debug"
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
	// wide. It bounds refetches triggered by unknown key ids. Anybody can send
	// such ids and use up the refetch, so a newly rotated key may be learned up
	// to this much late; that is accepted.
	MinJWKSRefetch = time.Minute
	// jwksMaxAge forces a refresh on use when the cache is older than this,
	// so that retired keys eventually disappear.
	jwksMaxAge = time.Hour
	// jwksIdle is the time without any fetch after which a cached key is not
	// trusted before a refresh was tried: without traffic nothing has noticed
	// that a key was withdrawn.
	jwksIdle = 2 * jwksMaxAge
	// retryBackoff spaces out attempts while nothing has been loaded yet
	// (discovery or first JWKS fetch failed).
	retryBackoff = 5 * time.Second
	fetchTimeout = 5 * time.Second
	// rediscoverTimeout bounds what a failed refresh adds to look for a new
	// jwks_uri, as requests may be waiting for it.
	rediscoverTimeout = 3 * time.Second
	maxFetchBytes     = 1 << 20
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
// ErrUpstream. After a successful load, failed refreshes keep the old keys. A
// fetch that fails with a jwks_uri from an earlier discovery, loaded or not,
// also runs discovery again, in case the jwks_uri changed.
//
// Fetches run in their own goroutine, at most one at a time, detached from the
// requests that trigger or await them.
type Verifier struct {
	cfg    VerifierConfig
	parser *jwt.Parser

	mu          sync.Mutex    // guards the fields below; never held during I/O
	inflight    chan struct{} // closed when the running fetch ends; nil if none
	jwksURI     string
	discoveryAt time.Time // last failed discovery attempt
	keys        map[string]*rsa.PublicKey
	loaded      bool
	lastFetch   time.Time // last JWKS fetch attempt (success or failure)
	loadedAt    time.Time // start of the fetch that keys came from
	afterIdle   bool      // the last fetch was the first after jwksIdle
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
// A cached key is returned at once; if the cache is older than jwksMaxAge it is
// also refreshed in the background. Otherwise, and for the first refresh after
// jwksIdle without one, the caller waits for the running fetch, or one it is
// allowed to start, until ctx ends. Giving up that way is ErrUpstream (the
// token has not been judged) and does not stop the fetch.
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
	k, found := v.keys[kid]
	var done <-chan struct{}
	if !found || v.cfg.Now().Sub(v.loadedAt) >= jwksMaxAge {
		done = v.refreshLocked()
	}
	if found && (done == nil || !v.afterIdle) {
		v.mu.Unlock()
		return k, nil
	}
	v.mu.Unlock()

	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: waiting for signing keys: %w", ErrUpstream, ctx.Err())
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.loaded {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, v.lastErr)
	}
	k, found = v.keys[kid]
	if !found {
		return nil, fmt.Errorf("unknown signing key %q", kid)
	}
	return k, nil
}

// refreshLocked returns the running fetch, or starts one if the rate limits
// allow it, as a channel that is closed when the fetch ends. It returns nil if
// there is neither. v.mu must be held.
func (v *Verifier) refreshLocked() <-chan struct{} {
	if v.inflight != nil {
		return v.inflight
	}
	now := v.cfg.Now()
	last, gap := v.lastFetch, MinJWKSRefetch
	switch {
	case v.jwksURI == "": // discovery comes first
		last, gap = v.discoveryAt, retryBackoff
	case !v.loaded:
		gap = retryBackoff
	}
	if !last.IsZero() && now.Sub(last) < gap {
		return nil
	}
	v.afterIdle = v.loaded && now.Sub(v.lastFetch) >= jwksIdle
	if v.jwksURI != "" {
		v.lastFetch = now
	}
	v.inflight = make(chan struct{})
	go v.refresh(v.jwksURI, v.loaded, now, v.inflight)
	return v.inflight
}

// refresh runs one fetch (discovery first if jwksURI is empty), records the
// outcome and closes done. When it cannot get keys from the jwksURI it was given
// it also tries the one that discovery gives now. It is only started by
// refreshLocked.
func (v *Verifier) refresh(jwksURI string, loaded bool, started time.Time, done chan struct{}) {
	defer func() {
		v.mu.Lock()
		v.inflight = nil
		v.mu.Unlock()
		close(done)
	}()
	// No request's context: a client going away must not abort a fetch that
	// others need and that has already counted against the rate limit.
	// getJSON sets the timeout.
	ctx := context.Background()

	discovered := jwksURI == "" // in this run, so asking again is no use
	if discovered {
		uri, err := v.discover(ctx)
		if err != nil {
			v.cfg.Logger.Error("oidc discovery failed", "issuer", v.cfg.Issuer, "error", err.Error())
			v.mu.Lock()
			defer v.mu.Unlock()
			// The backoff counts from the end: a timeout takes as long as it.
			v.discoveryAt, v.lastErr = v.cfg.Now(), err
			return
		}
		jwksURI = uri
		v.mu.Lock()
		v.jwksURI, v.lastFetch = uri, v.cfg.Now()
		v.mu.Unlock()
	}

	keys, err := v.usableKeys(ctx, jwksURI)
	if err != nil && !discovered {
		ctx, cancel := context.WithTimeout(ctx, rediscoverTimeout)
		defer cancel()
		if uri, derr := v.discover(ctx); derr != nil {
			v.cfg.Logger.Warn("oidc rediscovery failed", "issuer", v.cfg.Issuer, "error", derr.Error())
		} else if uri != jwksURI {
			// The new URI replaces the old one only once it gives keys: the
			// old one may just have failed for a moment.
			if moved, merr := v.usableKeys(ctx, uri); merr != nil {
				v.cfg.Logger.Warn("the jwks_uri changed, but the new one gives no keys", "jwks_uri", uri, "error", merr.Error())
			} else {
				keys, err, jwksURI = moved, nil, uri
			}
		}
	}

	v.mu.Lock()
	switch {
	case err == nil:
		v.jwksURI = jwksURI
		v.keys, v.loaded, v.loadedAt, v.lastErr = keys, true, started, nil
	case !loaded:
		v.lastFetch, v.lastErr = v.cfg.Now(), err // from the end, as above
	}
	v.mu.Unlock()
	// Otherwise the old keys keep serving. The empty-set case was already
	// logged at ERROR above.
	if err != nil && loaded && !errors.Is(err, errNoUsableKeys) {
		v.cfg.Logger.Warn("jwks refresh failed", "error", err.Error())
	}
}

// usableKeys is fetchJWKS with a set without any usable key as an error.
func (v *Verifier) usableKeys(ctx context.Context, uri string) (map[string]*rsa.PublicKey, error) {
	keys, received, err := v.fetchJWKS(ctx, uri)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		v.cfg.Logger.Error("jwks has no usable signing keys",
			"jwks_uri", uri, "keys_received", received, "keys_ignored", received)
		return nil, errNoUsableKeys
	}
	return keys, nil
}

// recoverFetch, deferred, turns a panic in a fetch into an ordinary failure.
// Fetches run outside any request, where a panic would end the process.
func (v *Verifier) recoverFetch(err *error) {
	if r := recover(); r != nil {
		v.cfg.Logger.Error("identity provider fetch panicked", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		*err = fmt.Errorf("fetch panicked: %v", r)
	}
}

func (v *Verifier) discover(ctx context.Context) (_ string, err error) {
	defer v.recoverFetch(&err)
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
func (v *Verifier) fetchJWKS(ctx context.Context, uri string) (_ map[string]*rsa.PublicKey, _ int, err error) {
	defer v.recoverFetch(&err)
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := v.getJSON(ctx, uri, &set); err != nil {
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
