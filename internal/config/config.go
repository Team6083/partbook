// Package config loads and validates the service configuration from
// environment variables. All problems are collected and reported together.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/roles"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"
)

// Defaults.
const (
	DefaultListenAddr        = ":8080"
	DefaultMetricsListenAddr = ":9090"
	DefaultLogLevel          = "info"
	DefaultShutdownTimeout   = 30 * time.Second
	DefaultClockSkew         = 60 * time.Second
	DefaultImportMaxItems    = 1000

	DefaultExternalSourceMaxRecords = 60000

	// MetricsOff disables the ops server when used as METRICS_LISTEN_ADDR.
	MetricsOff = "off"
)

// Config is the validated configuration.
type Config struct {
	ListenAddr        string
	MetricsListenAddr string // MetricsOff disables the ops server
	LogLevel          slog.Level
	ShutdownTimeout   time.Duration

	OIDCIssuer    string
	OIDCAudience  string
	OIDCClockSkew time.Duration

	// AllowedRoles is nil when ALLOWED_ROLES is unset (no restriction).
	AllowedRoles    roles.List
	MaintainerRoles roles.List
	AdminRoles      roles.List

	MongoURI string
	// MongoDatabase is taken from the path of MongoURI.
	MongoDatabase string

	CORSAllowedOrigins []string
	ImportMaxItems     int

	// ExternalSources maps the name of each external source to the URL under
	// which its records' paths can be opened, without a trailing slash, or "".
	// It is nil when EXTERNAL_SOURCES is unset, and so are the two role lists.
	ExternalSources            map[string]string
	ExternalSourcePreviewRoles roles.List
	ExternalSourceApplyRoles   roles.List
	ExternalSourceMaxRecords   int
}

// MetricsEnabled reports whether the ops server should run.
func (c Config) MetricsEnabled() bool { return c.MetricsListenAddr != MetricsOff }

// Lookup returns the value of an environment variable.
type Lookup func(key string) (string, bool)

// Error holds every validation problem found in the environment.
type Error struct {
	Problems []string
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "invalid configuration (%d problem(s)):", len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  - ")
		b.WriteString(p)
	}
	return b.String()
}

type loader struct {
	lookup   Lookup
	problems []string
}

func (l *loader) fail(key, format string, args ...any) {
	l.problems = append(l.problems, key+": "+fmt.Sprintf(format, args...))
}

// get returns the value with surrounding whitespace trimmed; empty is unset.
func (l *loader) get(key string) (string, bool) {
	v, ok := l.lookup(key)
	v = strings.TrimSpace(v)
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

func (l *loader) str(key, def string) string {
	if v, ok := l.get(key); ok {
		return v
	}
	return def
}

func (l *loader) required(key string) (string, bool) {
	v, ok := l.get(key)
	if !ok {
		l.fail(key, "required but not set")
	}
	return v, ok
}

func (l *loader) duration(key string, def time.Duration, allowZero bool) time.Duration {
	v, ok := l.get(key)
	if !ok {
		return def
	}
	d, err := ParseDuration(v)
	switch {
	case err != nil:
		l.fail(key, "%q is not a valid duration (examples: 30s, 5m, 90d)", v)
		return def
	case d < 0 || (d == 0 && !allowZero):
		l.fail(key, "%q must be positive", v)
		return def
	}
	return d
}

func (l *loader) roleList(key string, required bool) roles.List {
	v, ok := l.get(key)
	if !ok {
		if required {
			l.fail(key, "required but not set")
		}
		return nil
	}
	list, err := roles.Parse(v)
	if err != nil {
		l.fail(key, "%v", err)
		return nil
	}
	if len(list) == 0 {
		if required {
			l.fail(key, "must contain at least one role")
		}
		return nil
	}
	return list
}

func (l *loader) positive(key string, def int) int {
	v, ok := l.get(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		l.fail(key, "%q must be an integer > 0", v)
		return def
	}
	return n
}

// externalSources parses a comma separated list of name or name=URL.
func (l *loader) externalSources(key, v string) map[string]string {
	out, before := map[string]string{}, len(l.problems)
	for _, entry := range strings.Split(v, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, raw, hasURL := strings.Cut(entry, "=")
		name, raw = strings.TrimSpace(name), strings.TrimSpace(raw)
		if !external.ValidSourceName(name) {
			l.fail(key, "%q is not a valid source name (at most %d lowercase letters and digits, separated by . _ or -)",
				name, external.MaxSourceLen)
			continue
		}
		if _, dup := out[name]; dup {
			l.fail(key, "source %q is listed twice", name)
			continue
		}
		if hasURL {
			// The URL is shown to users, so it must not carry credentials; the
			// messages do not repeat it for the same reason.
			u, err := url.Parse(raw)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
				strings.ContainsAny(raw, "?#") {
				l.fail(key, "the URL of source %q must be an absolute http(s) URL without user info, query or fragment", name)
			}
		}
		out[name] = strings.TrimRight(raw, "/")
	}
	if len(out) == 0 && len(l.problems) == before {
		l.fail(key, "must name at least one source")
	}
	return out
}

// Load reads and validates the configuration. On failure the returned error
// is a *Error listing every problem.
func Load(lookup Lookup) (Config, error) {
	l := &loader{lookup: lookup}
	var c Config

	c.ListenAddr = l.str("LISTEN_ADDR", DefaultListenAddr)
	l.checkListenAddr("LISTEN_ADDR", c.ListenAddr)

	c.MetricsListenAddr = l.str("METRICS_LISTEN_ADDR", DefaultMetricsListenAddr)
	if c.MetricsListenAddr != MetricsOff {
		l.checkListenAddr("METRICS_LISTEN_ADDR", c.MetricsListenAddr)
	}

	switch lv := l.str("LOG_LEVEL", DefaultLogLevel); lv {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "info":
		c.LogLevel = slog.LevelInfo
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		l.fail("LOG_LEVEL", "%q is not one of debug, info, warn, error", lv)
	}

	c.ShutdownTimeout = l.duration("SHUTDOWN_TIMEOUT", DefaultShutdownTimeout, false)

	if v, ok := l.required("OIDC_ISSUER"); ok {
		c.OIDCIssuer = v
		l.checkURL("OIDC_ISSUER", v)
	}
	c.OIDCAudience, _ = l.required("OIDC_AUDIENCE")
	c.OIDCClockSkew = l.duration("OIDC_CLOCK_SKEW", DefaultClockSkew, true)

	c.AllowedRoles = l.roleList("ALLOWED_ROLES", false)
	c.MaintainerRoles = l.roleList("MAINTAINER_ROLES", true)
	c.AdminRoles = l.roleList("ADMIN_ROLES", true)

	if v, ok := l.required("MONGO_URI"); ok {
		c.MongoURI = v
		cs, err := connstring.Parse(v)
		switch {
		case err != nil:
			l.fail("MONGO_URI", "invalid connection string: %s", redactErr(err, v))
		case cs.Database == "":
			l.fail("MONGO_URI", "must name the database in the URI path, e.g. mongodb://host:27017/partbook")
		default:
			c.MongoDatabase = cs.Database
		}
	}

	if v, ok := l.get("CORS_ALLOWED_ORIGINS"); ok {
		for _, o := range strings.Split(v, ",") {
			o = strings.TrimSpace(o)
			if o == "" {
				continue
			}
			if err := checkOrigin(o); err != nil {
				l.fail("CORS_ALLOWED_ORIGINS", "%q: %v", o, err)
				continue
			}
			c.CORSAllowedOrigins = append(c.CORSAllowedOrigins, o)
		}
	}

	c.ImportMaxItems = l.positive("IMPORT_MAX_ITEMS", DefaultImportMaxItems)

	// The role lists are checked also when there is no source, then dropped.
	sources, enabled := l.get("EXTERNAL_SOURCES")
	preview := l.roleList("EXTERNAL_SOURCE_PREVIEW_ROLES", false)
	apply := l.roleList("EXTERNAL_SOURCE_APPLY_ROLES", enabled)
	if enabled {
		c.ExternalSources = l.externalSources("EXTERNAL_SOURCES", sources)
		c.ExternalSourcePreviewRoles, c.ExternalSourceApplyRoles = preview, apply
	}
	c.ExternalSourceMaxRecords = l.positive("EXTERNAL_SOURCE_MAX_RECORDS", DefaultExternalSourceMaxRecords)

	if len(l.problems) > 0 {
		return Config{}, &Error{Problems: l.problems}
	}
	return c, nil
}

func (l *loader) checkListenAddr(key, v string) {
	_, port, err := net.SplitHostPort(v)
	if err != nil {
		l.fail(key, "%q is not a valid host:port address (example :8080)", v)
		return
	}
	if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		l.fail(key, "%q has an invalid port", v)
	}
}

func (l *loader) checkURL(key, v string) {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		l.fail(key, "%q must be an absolute http(s) URL without query or fragment", v)
	}
}

// checkOrigin accepts only scheme://host[:port].
func checkOrigin(o string) error {
	u, err := url.Parse(o)
	if err != nil {
		return errors.New("not a valid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an origin like https://app.example.com (scheme and host)")
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(o, "/") {
		return errors.New("must be a plain origin without userinfo, path, query, fragment or trailing slash")
	}
	return nil
}

// MaskMongoURI replaces the password in a MongoDB connection string, and the
// value of every query option whose name contains "password" (such as
// tlsCertificateKeyFilePassword), with "xxxxx".
func MaskMongoURI(uri string) string {
	return maskURIPassword(maskQueryPasswords(uri))
}

// maskQueryPasswords masks the values of query options whose name contains
// "password" (case-insensitive).
func maskQueryPasswords(uri string) string {
	base, query, ok := strings.Cut(uri, "?")
	if !ok {
		return uri
	}
	opts := strings.Split(query, "&")
	for i, o := range opts {
		k, _, hasVal := strings.Cut(o, "=")
		if hasVal && strings.Contains(strings.ToLower(k), "password") {
			opts[i] = k + "=xxxxx"
		}
	}
	return base + "?" + strings.Join(opts, "&")
}

// maskURIPassword masks the password of the user info, if any.
func maskURIPassword(uri string) string {
	_, rest, ok := strings.Cut(uri, "://")
	if !ok {
		return uri
	}
	authority, _, _ := strings.Cut(rest, "/")
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return uri
	}
	user, _, hasPass := strings.Cut(authority[:at], ":")
	if !hasPass {
		return uri
	}
	scheme := uri[:len(uri)-len(rest)]
	return scheme + user + ":xxxxx@" + rest[at+1:]
}

// redactErr removes the URI password from a parse error message.
func redactErr(err error, uri string) string {
	msg := err.Error()
	_, rest, ok := strings.Cut(uri, "://")
	if !ok {
		return msg
	}
	authority, _, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		if _, pass, ok := strings.Cut(authority[:at], ":"); ok && pass != "" {
			msg = strings.ReplaceAll(msg, pass, "xxxxx")
		}
	}
	return msg
}

// LogValue renders the effective configuration for the startup log line.
func (c Config) LogValue() slog.Value {
	allowed := "no restriction"
	if len(c.AllowedRoles) > 0 {
		allowed = c.AllowedRoles.String()
	}
	origins := "none"
	if len(c.CORSAllowedOrigins) > 0 {
		origins = strings.Join(c.CORSAllowedOrigins, ",")
	}
	var sources []string
	for _, name := range slices.Sorted(maps.Keys(c.ExternalSources)) {
		if u := c.ExternalSources[name]; u != "" {
			name += "=" + u
		}
		sources = append(sources, name)
	}
	orNone := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	return slog.GroupValue(
		slog.String("LISTEN_ADDR", c.ListenAddr),
		slog.String("METRICS_LISTEN_ADDR", c.MetricsListenAddr),
		slog.String("LOG_LEVEL", strings.ToLower(c.LogLevel.String())),
		slog.String("SHUTDOWN_TIMEOUT", c.ShutdownTimeout.String()),
		slog.String("OIDC_ISSUER", c.OIDCIssuer),
		slog.String("OIDC_AUDIENCE", c.OIDCAudience),
		slog.String("OIDC_CLOCK_SKEW", c.OIDCClockSkew.String()),
		slog.String("ALLOWED_ROLES", allowed),
		slog.String("MAINTAINER_ROLES", c.MaintainerRoles.String()),
		slog.String("ADMIN_ROLES", c.AdminRoles.String()),
		slog.String("MONGO_URI", MaskMongoURI(c.MongoURI)),
		slog.String("CORS_ALLOWED_ORIGINS", origins),
		slog.Int("IMPORT_MAX_ITEMS", c.ImportMaxItems),
		slog.String("EXTERNAL_SOURCES", orNone(strings.Join(sources, ","))),
		slog.String("EXTERNAL_SOURCE_PREVIEW_ROLES", orNone(c.ExternalSourcePreviewRoles.String())),
		slog.String("EXTERNAL_SOURCE_APPLY_ROLES", orNone(c.ExternalSourceApplyRoles.String())),
		slog.Int("EXTERNAL_SOURCE_MAX_RECORDS", c.ExternalSourceMaxRecords),
	)
}
