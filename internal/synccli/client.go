package synccli

// The connection to a partbook server, configured by the environment only, so
// that secrets never show up in command lines.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	envURL          = "PARTBOOK_URL"
	envToken        = "PARTBOOK_TOKEN"
	envIssuer       = "OIDC_ISSUER"
	envClientID     = "OIDC_CLIENT_ID"
	envClientSecret = "OIDC_CLIENT_SECRET"

	// requestTimeout covers an ordinary request, stateTimeout a preview or
	// apply of a large state.
	requestTimeout = 2 * time.Minute
	stateTimeout   = 10 * time.Minute
	maxBody        = 64 << 20
)

type client struct {
	base  string // PARTBOOK_URL + /api/v1
	http  *http.Client
	out   *redactor
	token string
	// The client-credentials grant; empty when PARTBOOK_TOKEN is used.
	issuer, id, secret string
	expires            time.Time
}

// newClient reads the configuration and reports all its problems together.
func newClient(getenv func(string) (string, bool), out *redactor) (*client, error) {
	env := func(name string) string {
		v, _ := getenv(name)
		return strings.TrimSpace(v)
	}
	var problems []string
	c := &client{
		out: out, token: env(envToken), issuer: env(envIssuer), id: env(envClientID), secret: env(envClientSecret),
		// A redirect is never followed: it could take the token or the
		// client secret elsewhere, and turns a PUT into a GET.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	out.hide(c.token, c.secret)

	checkURL := func(name, v string) {
		u, err := url.Parse(v)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			problems = append(problems, name+" must be an http or https URL without user, query or fragment")
		}
	}
	if v := env(envURL); v == "" {
		problems = append(problems, envURL+" is not set")
	} else {
		checkURL(envURL, v)
		c.base = strings.TrimRight(v, "/") + "/api/v1"
	}
	oidc := []struct{ name, value string }{{envIssuer, c.issuer}, {envClientID, c.id}, {envClientSecret, c.secret}}
	anyOIDC := c.issuer != "" || c.id != "" || c.secret != ""
	switch {
	case c.token != "" && anyOIDC:
		problems = append(problems, "set either "+envToken+" or the "+envIssuer+", "+envClientID+" and "+envClientSecret+", not both")
	case c.token == "" && !anyOIDC:
		problems = append(problems, "no credentials: set "+envToken+", or "+envIssuer+", "+envClientID+" and "+envClientSecret)
	case anyOIDC:
		for _, v := range oidc {
			if v.value == "" {
				problems = append(problems, v.name+" is not set")
			}
		}
		if c.issuer != "" {
			checkURL(envIssuer, c.issuer)
		}
	}
	if strings.ContainsAny(c.token, " \t\r\n") {
		problems = append(problems, envToken+" must not contain spaces or line breaks")
	}
	if len(problems) > 0 {
		return nil, errors.New("configuration:\n  " + strings.Join(problems, "\n  "))
	}
	return c, nil
}

// apiError is an error answer of the server in the standard form.
type apiError struct {
	Status  int
	Code    string                     `json:"code"`
	Message string                     `json:"message"`
	Details map[string]json.RawMessage `json:"details"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s: %s (HTTP %d)", e.Code, e.Message, e.Status)
}

// call sends one request, never twice, and decodes a 200 answer into out.
// An error answer of the server is an *apiError.
func (c *client) call(ctx context.Context, timeout time.Duration, method, path string, body []byte, header map[string]string, out any) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, data, err := c.send(req)
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(data, out); err != nil {
			return unexpected(res, data)
		}
		return nil
	}
	var e struct {
		Error *apiError `json:"error"`
	}
	if json.Unmarshal(data, &e) != nil || e.Error == nil || e.Error.Code == "" {
		return unexpected(res, data)
	}
	e.Error.Status = res.StatusCode
	return e.Error
}

func (c *client) send(req *http.Request) (*http.Response, []byte, error) {
	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		to := "another address"
		if u, err := res.Location(); err == nil {
			to = u.Scheme + "://" + u.Host + u.Path
		}
		return nil, nil, fmt.Errorf("%s answered with a redirect to %s, which is not followed; configure the right URL",
			req.URL.Host, to)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read the answer of %s: %w", req.URL.Host, err)
	}
	if len(data) > maxBody {
		return nil, nil, fmt.Errorf("the answer of %s is too large", req.URL.Host)
	}
	return res, data, nil
}

// unexpected describes an answer that is not partbook's, typically a proxy's.
func unexpected(res *http.Response, data []byte) error {
	text := []rune(strings.Join(strings.Fields(string(data)), " "))
	if len(text) > 200 {
		text = append(text[:200], '…')
	}
	return fmt.Errorf("unexpected answer: HTTP %d, content type %q, not from the API (a proxy, or a wrong URL?): %s",
		res.StatusCode, res.Header.Get("Content-Type"), clean(string(text)))
}

// accessToken is PARTBOOK_TOKEN, or a token of the client-credentials grant,
// renewed shortly before it expires.
func (c *client) accessToken(ctx context.Context) (string, error) {
	if c.issuer == "" || c.token != "" && (c.expires.IsZero() || time.Now().Before(c.expires)) {
		return c.token, nil
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var doc struct {
		Issuer        string   `json:"issuer"`
		TokenEndpoint string   `json:"token_endpoint"`
		AuthMethods   []string `json:"token_endpoint_auth_methods_supported"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(c.issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return "", err
	}
	res, data, err := c.send(req)
	if err != nil {
		return "", fmt.Errorf("OpenID discovery: %w", err)
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(data, &doc) != nil {
		return "", fmt.Errorf("OpenID discovery: HTTP %d without a discovery document; check %s", res.StatusCode, envIssuer)
	}
	if doc.Issuer != c.issuer {
		return "", fmt.Errorf("OpenID discovery: the issuer is %q, not %s %q", doc.Issuer, envIssuer, c.issuer)
	}
	endpoint, err := url.Parse(doc.TokenEndpoint)
	if err != nil || endpoint.Host == "" || endpoint.Scheme != "https" && (endpoint.Scheme != "http" || strings.HasPrefix(c.issuer, "https:")) {
		return "", errors.New("OpenID discovery: no usable token_endpoint")
	}

	// client_secret_basic is the default of the specification.
	post := !slices.Contains(doc.AuthMethods, "client_secret_basic") && slices.Contains(doc.AuthMethods, "client_secret_post")
	form := url.Values{"grant_type": {"client_credentials"}}
	if post {
		form.Set("client_id", c.id)
		form.Set("client_secret", c.secret)
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, doc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !post {
		req.SetBasicAuth(url.QueryEscape(c.id), url.QueryEscape(c.secret))
		c.out.hide(url.QueryEscape(c.secret), strings.TrimPrefix(req.Header.Get("Authorization"), "Basic "))
	}
	res, data, err = c.send(req)
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(data, &tok) != nil || res.StatusCode != http.StatusOK || tok.AccessToken == "" {
		return "", fmt.Errorf("token request: HTTP %d %s %s", res.StatusCode, clean(tok.Error), clean(tok.Description))
	}
	c.token, c.expires = tok.AccessToken, time.Time{}
	if tok.ExpiresIn > 0 {
		life := time.Duration(tok.ExpiresIn) * time.Second
		c.expires = time.Now().Add(life - min(life/2, 30*time.Second))
	}
	c.out.hide(c.token)
	return c.token, nil
}
