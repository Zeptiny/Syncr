package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/Zeptiny/Syncr/internal/platform/redact"
)

// OAuthCallbackPath is the controller's sign-in callback, the path of the
// default oauth.google.redirect_url (the API adapter serves it).
const OAuthCallbackPath = "/oauth/callback"

// OAuth configures the OAuth clients users sign in with to connect remotes
// whose backend needs an account sign-in (Google Drive). Each client is the
// administrator's own, created in the provider's console (see
// docs/remotes.md); without one, signing in for those remotes is
// unavailable (a remote can still be created with a token from
// `rclone authorize`).
type OAuth struct {
	Google GoogleOAuth `yaml:"google"`
}

// GoogleOAuth is a Google Cloud OAuth client of the "Web application" type.
type GoogleOAuth struct {
	// ClientID is the client's ID ("....apps.googleusercontent.com").
	ClientID string `yaml:"client_id" env:"SYNCR_OAUTH_GOOGLE_CLIENT_ID"`
	// ClientSecret is the client's secret. Set both or neither.
	ClientSecret redact.Secret `yaml:"client_secret" env:"SYNCR_OAUTH_GOOGLE_CLIENT_SECRET"`
	// RedirectURL is the authorized redirect URI registered with the
	// client. Defaults to http.public_url followed by /oauth/callback; one
	// of the two is required with a client.
	RedirectURL string `yaml:"redirect_url" env:"SYNCR_OAUTH_GOOGLE_REDIRECT_URL"`
}

// Configured reports whether a client is set.
func (g GoogleOAuth) Configured() bool { return g.ClientID != "" || !g.ClientSecret.IsZero() }

// EffectiveRedirectURL returns RedirectURL, or the callback under publicURL
// (http.public_url); empty when neither is set.
func (g GoogleOAuth) EffectiveRedirectURL(publicURL string) string {
	if g.RedirectURL != "" {
		return g.RedirectURL
	}
	if publicURL == "" {
		return ""
	}
	return strings.TrimRight(publicURL, "/") + OAuthCallbackPath
}

func (o OAuth) validate(publicURL string) error {
	g := o.Google
	if !g.Configured() {
		if g.RedirectURL != "" {
			return errors.New("oauth.google.redirect_url needs oauth.google.client_id and oauth.google.client_secret")
		}
		return nil
	}
	var errs []error
	if strings.TrimSpace(g.ClientID) == "" || strings.TrimSpace(g.ClientSecret.Reveal()) == "" {
		errs = append(errs, errors.New("oauth.google.client_id and oauth.google.client_secret must be set together"))
	}
	if strings.ContainsFunc(g.ClientID, isSpaceOrControl) || strings.ContainsFunc(g.ClientSecret.Reveal(), isSpaceOrControl) {
		errs = append(errs, errors.New("oauth.google.client_id and oauth.google.client_secret must not contain spaces or control characters"))
	}
	redirect := g.EffectiveRedirectURL(publicURL)
	switch {
	case redirect == "":
		errs = append(errs, errors.New("oauth.google needs http.public_url or oauth.google.redirect_url (the redirect URI registered with the client)"))
	case g.RedirectURL != "":
		if err := validateRedirectURL(redirect); err != nil {
			errs = append(errs, fmt.Errorf("oauth.google.redirect_url: %w", err))
		}
	default:
		// http.public_url is validated on its own; only its path matters here.
		if err := validateRedirectURL(redirect); err != nil {
			errs = append(errs, fmt.Errorf("oauth.google: the redirect URL from http.public_url: %w", err))
		}
	}
	return errors.Join(errs...)
}

// validateRedirectURL accepts an absolute http(s) URL whose path is the
// controller's callback: Google sends the code there, and the controller
// serves the callback only at OAuthCallbackPath (a reverse proxy may mount
// the controller under a prefix).
func validateRedirectURL(raw string) error {
	if err := validateHTTPURL(raw); err != nil {
		return err
	}
	u, _ := url.Parse(raw)
	if !strings.HasSuffix(u.Path, OAuthCallbackPath) {
		return fmt.Errorf("%q must end with %s", raw, OAuthCallbackPath)
	}
	return nil
}

func isSpaceOrControl(r rune) bool { return r <= ' ' || r == 0x7f }
