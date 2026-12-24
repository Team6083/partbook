package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func validEnv() map[string]string {
	return map[string]string{
		"OIDC_ISSUER":      "https://idp.example.com/realms/test",
		"OIDC_AUDIENCE":    "partbook-api",
		"MAINTAINER_ROLES": "partbook-api:maintainer",
		"ADMIN_ROLES":      "partbook-api:admin",
		"MONGO_URI":        "mongodb://user:s3cr3t@mongo:27017/partbook?replicaSet=rs0",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.MetricsListenAddr != ":9090" || c.LogLevel != slog.LevelInfo ||
		c.ShutdownTimeout != 30*time.Second || c.OIDCClockSkew != 60*time.Second ||
		c.ImportMaxItems != 1000 || c.AllowedRoles != nil || c.CORSAllowedOrigins != nil {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.MongoDatabase != "partbook" || !c.MetricsEnabled() {
		t.Fatalf("db=%q metrics=%v", c.MongoDatabase, c.MetricsEnabled())
	}
}

func TestLoadOverrides(t *testing.T) {
	m := validEnv()
	m["LISTEN_ADDR"] = "127.0.0.1:9000"
	m["METRICS_LISTEN_ADDR"] = "off"
	m["LOG_LEVEL"] = "debug"
	m["SHUTDOWN_TIMEOUT"] = "90d"
	m["OIDC_CLOCK_SKEW"] = "0s"
	m["ALLOWED_ROLES"] = " staff , partbook-api:user "
	m["CORS_ALLOWED_ORIGINS"] = "https://a.example.com, http://localhost:5173"
	m["IMPORT_MAX_ITEMS"] = "25"
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.MetricsEnabled() || c.LogLevel != slog.LevelDebug || c.ShutdownTimeout != 90*24*time.Hour ||
		c.OIDCClockSkew != 0 || len(c.AllowedRoles) != 2 || c.ImportMaxItems != 25 ||
		len(c.CORSAllowedOrigins) != 2 || c.ListenAddr != "127.0.0.1:9000" {
		t.Fatalf("unexpected: %+v", c)
	}
}

func TestEmptyIsUnset(t *testing.T) {
	m := validEnv()
	m["LISTEN_ADDR"] = ""
	m["ALLOWED_ROLES"] = "   "
	m["IMPORT_MAX_ITEMS"] = ""
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.AllowedRoles != nil || c.ImportMaxItems != 1000 {
		t.Fatalf("%+v", c)
	}
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"30s", 30 * time.Second, true},
		{"5m", 5 * time.Minute, true},
		{"90d", 90 * 24 * time.Hour, true},
		{"1d", 24 * time.Hour, true},
		{"1d12h", 36 * time.Hour, true},
		{"0d", 0, true},
		{"d", 0, false},
		{"1.5d", 0, false},
		{"-1d", 0, false},
		{"1d-1h", 0, false},
		{"abc", 0, false},
		{"10", 0, false},
	}
	for _, tt := range tests {
		got, err := ParseDuration(tt.in)
		if (err == nil) != tt.ok || (tt.ok && got != tt.want) {
			t.Errorf("ParseDuration(%q) = %v, %v", tt.in, got, err)
		}
	}
}

func TestMultiErrorOutput(t *testing.T) {
	m := map[string]string{
		"LISTEN_ADDR":          "8080",
		"METRICS_LISTEN_ADDR":  "nope:port:x",
		"LOG_LEVEL":            "trace",
		"SHUTDOWN_TIMEOUT":     "soon",
		"OIDC_CLOCK_SKEW":      "-5s",
		"OIDC_ISSUER":          "idp.example.com",
		"MAINTAINER_ROLES":     "client:",
		"MONGO_URI":            "mongodb://user:hunter2@mongo:27017",
		"CORS_ALLOWED_ORIGINS": "https://ok.example.com, https://bad.example.com/path, *",
		"IMPORT_MAX_ITEMS":     "0",
	}
	_, err := Load(env(m))
	if err == nil {
		t.Fatal("expected error")
	}
	ce, ok := err.(*Error)
	if !ok {
		t.Fatalf("type %T", err)
	}
	out := err.Error()
	for _, want := range []string{
		"LISTEN_ADDR", "METRICS_LISTEN_ADDR", "LOG_LEVEL", "SHUTDOWN_TIMEOUT", "OIDC_CLOCK_SKEW",
		"OIDC_ISSUER", "OIDC_AUDIENCE: required", "MAINTAINER_ROLES", "ADMIN_ROLES: required",
		"MONGO_URI: must name the database", "CORS_ALLOWED_ORIGINS", "IMPORT_MAX_ITEMS",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Errorf("password leaked:\n%s", out)
	}
	// two bad CORS origins are reported separately
	n := 0
	for _, p := range ce.Problems {
		if strings.HasPrefix(p, "CORS_ALLOWED_ORIGINS") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("want 2 CORS problems, got %d", n)
	}
	if len(ce.Problems) != 13 {
		t.Errorf("want 13 problems, got %d:\n%s", len(ce.Problems), out)
	}
}

func TestEmptyRoleListsRequired(t *testing.T) {
	m := validEnv()
	m["MAINTAINER_ROLES"] = " , "
	_, err := Load(env(m))
	if err == nil || !strings.Contains(err.Error(), "MAINTAINER_ROLES: must contain at least one role") {
		t.Fatalf("%v", err)
	}
}

func TestMongoURIErrors(t *testing.T) {
	m := validEnv()
	m["MONGO_URI"] = "http://wrong"
	if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "MONGO_URI") {
		t.Fatalf("%v", err)
	}
}

func TestMaskMongoURI(t *testing.T) {
	tests := map[string]string{
		"mongodb://user:s3cr3t@mongo:27017/partbook?x=1":                           "mongodb://user:xxxxx@mongo:27017/partbook?x=1",
		"mongodb+srv://u:p%40ss@c.example.net/db":                                  "mongodb+srv://u:xxxxx@c.example.net/db",
		"mongodb://u:pa@ss@h1:1,h2:2/db":                                           "mongodb://u:xxxxx@h1:1,h2:2/db",
		"mongodb://mongo:27017/partbook":                                           "mongodb://mongo:27017/partbook",
		"mongodb://onlyuser@mongo/partbook":                                        "mongodb://onlyuser@mongo/partbook",
		"mongodb://mongo/partbook?authSource=a@b":                                  "mongodb://mongo/partbook?authSource=a@b",
		"mongodb://mongo/db?tls=true&tlsCertificateKeyFilePassword=k3y&w=majority": "mongodb://mongo/db?tls=true&tlsCertificateKeyFilePassword=xxxxx&w=majority",
		"mongodb://u:p@mongo/db?PASSWORDx=1":                                       "mongodb://u:xxxxx@mongo/db?PASSWORDx=xxxxx",
		"mongodb://u:pa?ss@mongo/db":                                               "mongodb://u:xxxxx@mongo/db",
	}
	for in, want := range tests {
		if got := MaskMongoURI(in); got != want {
			t.Errorf("MaskMongoURI(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEffectiveConfigLog(t *testing.T) {
	c, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("config", "config", c)
	line := buf.String()
	if strings.Contains(line, "s3cr3t") {
		t.Fatalf("password leaked: %s", line)
	}
	var rec struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Config["ALLOWED_ROLES"] != "no restriction" {
		t.Errorf("ALLOWED_ROLES = %v", rec.Config["ALLOWED_ROLES"])
	}
	if rec.Config["MONGO_URI"] != "mongodb://user:xxxxx@mongo:27017/partbook?replicaSet=rs0" {
		t.Errorf("MONGO_URI = %v", rec.Config["MONGO_URI"])
	}
}

func TestExternalSources(t *testing.T) {
	m := validEnv()
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.ExternalSources != nil || c.ExternalSourceMaxRecords != 60000 {
		t.Fatalf("defaults: %+v", c)
	}
	// Without a source the feature is off, roles or not.
	m["EXTERNAL_SOURCE_APPLY_ROLES"] = "sync"
	if c, err = Load(env(m)); err != nil || c.ExternalSourceApplyRoles != nil {
		t.Fatalf("roles without sources: %v %+v", err, c.ExternalSourceApplyRoles)
	}

	m["EXTERNAL_SOURCES"] = " repo=https://git.example.com/data/blob/main/ , other,local=http://localhost:8000, "
	m["EXTERNAL_SOURCE_PREVIEW_ROLES"] = "partbook-api:preview"
	m["EXTERNAL_SOURCE_MAX_RECORDS"] = "5"
	if c, err = Load(env(m)); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"repo": "https://git.example.com/data/blob/main", "other": "", "local": "http://localhost:8000"}
	if !maps.Equal(c.ExternalSources, want) || c.ExternalSourceMaxRecords != 5 ||
		c.ExternalSourceApplyRoles.String() != "sync" || c.ExternalSourcePreviewRoles.String() != "partbook-api:preview" {
		t.Fatalf("%+v", c)
	}
	var b bytes.Buffer
	slog.New(slog.NewJSONHandler(&b, nil)).Info("x", "config", c)
	for _, part := range []string{
		`"EXTERNAL_SOURCES":"local=http://localhost:8000,other,repo=https://git.example.com/data/blob/main"`,
		`"EXTERNAL_SOURCE_APPLY_ROLES":"sync"`, `"EXTERNAL_SOURCE_PREVIEW_ROLES":"partbook-api:preview"`,
		`"EXTERNAL_SOURCE_MAX_RECORDS":5`,
	} {
		if !strings.Contains(b.String(), part) {
			t.Errorf("log lacks %s: %s", part, b.String())
		}
	}
}

func TestExternalSourceProblems(t *testing.T) {
	m := validEnv()
	m["EXTERNAL_SOURCES"] = "Bad_,a,a,b=ftp://x.example,c=https://u:hunter2@x.example,d=https://x.example/?q=1," +
		"e=https://x.example/#f,f=," + strings.Repeat("g", 51)
	m["EXTERNAL_SOURCE_PREVIEW_ROLES"] = ":x"
	m["EXTERNAL_SOURCE_MAX_RECORDS"] = "0"
	_, err := Load(env(m))
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatal(err)
	}
	msg := err.Error()
	for _, part := range []string{
		`"Bad_"`, `"a" is listed twice`, `source "b"`, `source "c"`, `source "d"`, `source "e"`, `source "f"`,
		"gggg", "EXTERNAL_SOURCE_APPLY_ROLES: required", "EXTERNAL_SOURCE_PREVIEW_ROLES", "EXTERNAL_SOURCE_MAX_RECORDS",
	} {
		if !strings.Contains(msg, part) {
			t.Errorf("missing %q in:\n%s", part, msg)
		}
	}
	if len(ce.Problems) != 11 || strings.Contains(msg, "hunter2") {
		t.Errorf("%d problems:\n%s", len(ce.Problems), msg)
	}

	for _, v := range []string{",", " , "} {
		m = validEnv()
		m["EXTERNAL_SOURCES"], m["EXTERNAL_SOURCE_APPLY_ROLES"] = v, "sync"
		if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "at least one source") {
			t.Errorf("%q: %v", v, err)
		}
	}
}
