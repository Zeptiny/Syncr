// Package oauthclient is the controller's outbound OAuth 2.0 adapter: it
// trades an authorization code for a token at an account provider's token
// endpoint (RFC 6749 section 4.1.3, with the PKCE verifier of RFC 7636),
// implementing oauth.Exchanger.
//
// Its errors never contain the code, the verifier, the client secret or a
// token: only the provider's error code (such as invalid_grant), the HTTP
// status, or the kind of transport failure.
//
// Allowed dependencies: the standard library and internal/app/oauth. It must
// not import other adapters.
package oauthclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Zeptiny/Syncr/internal/app/oauth"
)

// DefaultTimeout bounds one exchange.
const DefaultTimeout = 30 * time.Second

// maxResponseBytes caps the token response read (a token response is a few
// kilobytes).
const maxResponseBytes = 1 << 20

// errorCode is the form of a provider's error code worth repeating
// (RFC 6749 section 5.2 limits it to printable ASCII; this is stricter).
var errorCode = regexp.MustCompile(`^[a-z0-9_.\-]{1,64}$`)

// Client is an oauth.Exchanger over HTTP.
type Client struct {
	http *http.Client
	now  func() time.Time
}

var _ oauth.Exchanger = (*Client)(nil)

// New returns a client sending through hc; nil uses a client with
// DefaultTimeout that follows no redirects. now defaults to time.Now.
func New(hc *http.Client, now func() time.Time) *Client {
	if hc == nil {
		hc = &http.Client{
			Timeout: DefaultTimeout,
			// A token endpoint answers directly; a redirect would resend
			// neither the method nor the body as the RFC means.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if now == nil {
		now = time.Now
	}
	return &Client{http: hc, now: now}
}

// tokenResponse is a token endpoint's answer, successful or not.
type tokenResponse struct {
	AccessToken  string          `json:"access_token"`
	TokenType    string          `json:"token_type"`
	RefreshToken string          `json:"refresh_token"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
	Scope        string          `json:"scope"`
	Error        string          `json:"error"`
}

// Exchange trades code for a token at p.TokenURL, authenticating with the
// client ID and secret in the request body (client_secret_post, which
// Google accepts).
func (c *Client) Exchange(ctx context.Context, p oauth.Provider, code, verifier string) (oauth.Token, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.RedirectURL},
		"client_id":     {p.ClientID},
		"client_secret": {p.ClientSecret},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauth.Token{}, errors.New("cannot build the token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	start := c.now()
	resp, err := c.http.Do(req)
	if err != nil {
		return oauth.Token{}, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return oauth.Token{}, errors.New("cannot read the token response")
	}
	if len(body) > maxResponseBytes {
		return oauth.Token{}, errors.New("the token response is too large")
	}
	var tr tokenResponse
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "application/json" || json.Unmarshal(body, &tr) != nil {
		return oauth.Token{}, fmt.Errorf("the token endpoint answered %d without a JSON token response", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || tr.Error != "" {
		if errorCode.MatchString(tr.Error) {
			return oauth.Token{}, fmt.Errorf("the token endpoint refused the code: %s (HTTP %d)", tr.Error, resp.StatusCode)
		}
		return oauth.Token{}, fmt.Errorf("the token endpoint refused the code (HTTP %d)", resp.StatusCode)
	}
	if tr.AccessToken == "" {
		return oauth.Token{}, errors.New("the token response has no access token")
	}
	tok := oauth.Token{
		AccessToken:  tr.AccessToken,
		TokenType:    tr.TokenType,
		RefreshToken: tr.RefreshToken,
	}
	if tr.Scope != "" {
		tok.Scopes = strings.Fields(tr.Scope)
	}
	// Without a usable expires_in the access token counts as expired at
	// once: a token without an expiry is never refreshed (rclone, like
	// golang.org/x/oauth2, takes it as valid forever).
	tok.Expiry = start.UTC()
	if secs, ok := expiresIn(tr.ExpiresIn); ok && secs > 0 {
		tok.Expiry = start.Add(time.Duration(secs) * time.Second).UTC()
	}
	return tok, nil
}

// expiresIn parses expires_in, a number of seconds (some providers send it
// as a string).
func expiresIn(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, false
		}
		n = json.Number(s)
	}
	v, err := n.Int64()
	if err != nil || v > int64(365*24*time.Hour/time.Second) {
		return 0, false
	}
	return v, true
}

// transportError describes a failed request without its URL's query or the
// request body (url.Error carries only the URL, which holds no secret here,
// but the message stays generic all the same).
func transportError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("the token endpoint did not answer in time")
	}
	return errors.New("cannot reach the token endpoint")
}
