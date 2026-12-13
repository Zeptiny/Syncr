package config

import (
	"strings"
	"testing"
)

func TestOAuthValidate(t *testing.T) {
	t.Parallel()
	const id, secret = "123.apps.googleusercontent.com", "GOCSPX-secret"
	cases := []struct {
		name      string
		publicURL string
		google    GoogleOAuth
		want      string // "" is valid
		redirect  string
	}{
		{name: "unset"},
		{name: "public url", publicURL: "https://syncr.example.com/", google: GoogleOAuth{ClientID: id, ClientSecret: secret},
			redirect: "https://syncr.example.com/oauth/callback"},
		{name: "prefix", publicURL: "https://example.com/syncr", google: GoogleOAuth{ClientID: id, ClientSecret: secret},
			redirect: "https://example.com/syncr/oauth/callback"},
		{name: "explicit", google: GoogleOAuth{ClientID: id, ClientSecret: secret, RedirectURL: "http://localhost:8080/oauth/callback"},
			redirect: "http://localhost:8080/oauth/callback"},
		{name: "no redirect", google: GoogleOAuth{ClientID: id, ClientSecret: secret}, want: "needs http.public_url"},
		{name: "id only", publicURL: "https://s.example", google: GoogleOAuth{ClientID: id}, want: "must be set together"},
		{name: "secret only", publicURL: "https://s.example", google: GoogleOAuth{ClientSecret: secret}, want: "must be set together"},
		{name: "space", publicURL: "https://s.example", google: GoogleOAuth{ClientID: id + " ", ClientSecret: secret}, want: "spaces"},
		{name: "wrong path", google: GoogleOAuth{ClientID: id, ClientSecret: secret, RedirectURL: "https://s.example/callback"}, want: "must end with /oauth/callback"},
		{name: "query", google: GoogleOAuth{ClientID: id, ClientSecret: secret, RedirectURL: "https://s.example/oauth/callback?x=1"}, want: "query"},
		{name: "redirect only", google: GoogleOAuth{RedirectURL: "https://s.example/oauth/callback"}, want: "needs oauth.google.client_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := Default()
			c.HTTP.PublicURL = tc.publicURL
			c.OAuth.Google = tc.google
			err := c.Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Validate() = %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("Validate() = %v, want %q", err, tc.want)
			}
			if got := tc.google.EffectiveRedirectURL(tc.publicURL); tc.redirect != "" && got != tc.redirect {
				t.Errorf("EffectiveRedirectURL = %q, want %q", got, tc.redirect)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("error leaks the secret: %v", err)
			}
		})
	}
}
