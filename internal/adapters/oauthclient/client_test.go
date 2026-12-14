package oauthclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/adapters/oauthclient"
	"github.com/Zeptiny/Syncr/internal/app/oauth"
)

const (
	code     = "4/0secret-code"
	verifier = "verifier-0123456789-0123456789-0123456789"
	secret   = "GOCSPX-client-secret"
)

var now = time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)

func provider(tokenURL string) oauth.Provider {
	return oauth.Provider{
		ID: "google", TokenURL: tokenURL, ClientID: "123.apps.googleusercontent.com", ClientSecret: secret,
		RedirectURL: "https://syncr.example.com/oauth/callback",
	}
}

// server answers with status and body after checking the request.
func server(t *testing.T, status int, contentType, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("request %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		raw, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			t.Error(err)
		}
		want := url.Values{
			"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
			"client_id": {"123.apps.googleusercontent.com"}, "client_secret": {secret},
			"redirect_uri": {"https://syncr.example.com/oauth/callback"},
		}
		for k, v := range want {
			if form.Get(k) != v[0] {
				t.Errorf("form %s = %q, want %q", k, form.Get(k), v[0])
			}
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func exchange(t *testing.T, srv *httptest.Server) (oauth.Token, error) {
	t.Helper()
	c := oauthclient.New(srv.Client(), func() time.Time { return now })
	return c.Exchange(t.Context(), provider(srv.URL+"/token"), code, verifier)
}

func TestExchange(t *testing.T) {
	t.Parallel()
	for _, expires := range []string{`3599`, `"3599"`} {
		srv := server(t, http.StatusOK, "application/json; charset=utf-8",
			`{"access_token":"ya29.a","expires_in":`+expires+`,"refresh_token":"1//r","scope":"https://www.googleapis.com/auth/drive.file openid","token_type":"Bearer"}`)
		tok, err := exchange(t, srv)
		if err != nil {
			t.Fatal(err)
		}
		if tok.AccessToken != "ya29.a" || tok.RefreshToken != "1//r" || tok.TokenType != "Bearer" ||
			!tok.Expiry.Equal(now.Add(3599*time.Second)) || len(tok.Scopes) != 2 || tok.Scopes[0] != "https://www.googleapis.com/auth/drive.file" {
			t.Errorf("expires_in %s: token = %+v", expires, tok)
		}
	}
}

func TestExchangeWithoutExpiry(t *testing.T) {
	t.Parallel()
	srv := server(t, http.StatusOK, "application/json", `{"access_token":"ya29.a","token_type":"Bearer"}`)
	tok, err := exchange(t, srv)
	// Expired at once, so that rclone refreshes it before using it.
	if err != nil || !tok.Expiry.Equal(now) || tok.RefreshToken != "" || tok.Scopes != nil {
		t.Fatalf("token = %+v, %v (no scope member: Scopes stays nil)", tok, err)
	}
}

func TestExchangeErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, contentType, body string
		status                  int
		want                    string
	}{
		{"invalid grant", "application/json", `{"error":"invalid_grant","error_description":"Bad Request 4/0secret-code"}`, 400, "invalid_grant (HTTP 400)"},
		{"odd error code", "application/json", `{"error":"<script>` + secret + `"}`, 401, "refused the code (HTTP 401)"},
		{"html", "text/html", `<html>` + secret + `</html>`, 502, "answered 502 without a JSON token response"},
		{"bad json", "application/json", `{`, 200, "without a JSON token response"},
		{"no access token", "application/json", `{"token_type":"Bearer"}`, 200, "no access token"},
		{"error with 200", "application/json", `{"error":"invalid_request"}`, 200, "invalid_request (HTTP 200)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := exchange(t, server(t, tc.status, tc.contentType, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			for _, s := range []string{code, verifier, secret} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error %q leaks %q", err, s)
				}
			}
		})
	}
}

func TestExchangeTransport(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	c := oauthclient.New(nil, nil)
	_, err := c.Exchange(t.Context(), provider(srv.URL+"/token?client_secret="+secret), code, verifier)
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "cannot reach") {
		t.Fatalf("closed server: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.Exchange(ctx, provider("https://oauth2.invalid/token"), code, verifier)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

func TestExchangeNoRedirect(t *testing.T) {
	t.Parallel()
	target := server(t, http.StatusOK, "application/json", `{"access_token":"stolen"}`)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	c := oauthclient.New(nil, nil)
	_, err := c.Exchange(t.Context(), provider(redirect.URL), code, verifier)
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("redirect: %v", err)
	}
}
