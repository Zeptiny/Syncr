// Package oauth implements signing in to an account with OAuth 2.0 for the
// backend types whose credentials come from one (backend.OAuther: Google
// Drive). See docs/adr/0027-oauth-remotes.md.
//
// The controller's administrator creates one OAuth client with the
// provider (a Google Cloud "Web application" client) and configures its ID,
// secret and redirect URL (Provider). A sign-in then goes:
//
//  1. Start: a user asks to sign in for a backend type and scope choice.
//     The service keeps a pending sign-in under a random state, with a
//     PKCE verifier, the user and the type, and returns the provider's
//     authorization URL (offline access, consent asked every time so a
//     refresh token always comes back).
//  2. The user signs in with the provider, which sends the browser to the
//     redirect URL with the state and a code. Complete (the controller's
//     callback page, which needs no session: the state is the user's) or
//     CompleteURL (the user pasted that address, when the redirect URL is
//     not the controller's) trades the code for a token (Exchanger) and
//     turns the pending sign-in into a grant: the secrets of the type's
//     OAuth fields (client ID, client secret, token JSON) and the scope
//     choice, under a random grant ID.
//  3. The user creates or updates the remote with the grant ID; the
//     remotes use cases take the grant (Grant, which only its user can)
//     and store its secrets encrypted with the remote, then Forget it.
//
// Pending sign-ins and grants live in memory only and expire (PendingTTL,
// GrantTTL): a controller restart drops them, and the user signs in again.
// Nothing here is ever logged with a code, a token or a secret.
//
// Allowed dependencies: the standard library, internal/domain and
// internal/backend (the core API).
package oauth

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// Google's OAuth 2.0 endpoints.
//
//nolint:gosec // G101: public endpoints, not credentials
const (
	GoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenURL = "https://oauth2.googleapis.com/token"
)

// Default lifetimes and limits (Config).
const (
	DefaultPendingTTL = 10 * time.Minute
	DefaultGrantTTL   = 30 * time.Minute
	// DefaultMaxPending caps the pending sign-ins of all users; the
	// oldest is dropped beyond it.
	DefaultMaxPending = 1000
	// DefaultMaxPendingPerUser caps one user's pending sign-ins; the
	// user's oldest is dropped beyond it.
	DefaultMaxPendingPerUser = 10
	// DefaultMaxGrantsPerUser caps one user's grants waiting to be stored;
	// a further sign-in drops the user's oldest.
	DefaultMaxGrantsPerUser = 10
)

// Errors, matched with errors.Is. Each also matches a domain sentinel.
var (
	// ErrNotConfigured: the controller has no OAuth client for the type's
	// provider (matches domain.ErrFailedPrecondition).
	ErrNotConfigured = fmt.Errorf("%w: signing in with this account provider is not configured on this controller", domain.ErrFailedPrecondition)
	// ErrUnknownState: the sign-in or grant is unknown, expired, used up or
	// another user's (matches domain.ErrFailedPrecondition, so its message
	// reaches the user).
	ErrUnknownState = fmt.Errorf("%w: this sign-in has expired or was already used: sign in again", domain.ErrFailedPrecondition)
	// ErrDenied: the provider reports that the user did not grant the
	// access (matches domain.ErrFailedPrecondition).
	ErrDenied = fmt.Errorf("%w: the account did not grant access: sign in again and allow it", domain.ErrFailedPrecondition)
)

// Provider is an OAuth client of an account provider, configured by the
// controller's administrator.
type Provider struct {
	// ID is the provider (backend.ProviderGoogle).
	ID string
	// AuthURL and TokenURL are the provider's endpoints; empty means the
	// provider's own (GoogleAuthURL, GoogleTokenURL).
	AuthURL, TokenURL string
	// ClientID and ClientSecret are the OAuth client's.
	ClientID, ClientSecret string
	// RedirectURL is where the provider sends the browser after the
	// sign-in: one of the client's authorized redirect URIs.
	RedirectURL string
}

// Token is what a provider's token endpoint returns for a code.
type Token struct {
	AccessToken  string
	TokenType    string
	RefreshToken string
	Expiry       time.Time
	// Scopes are the scopes granted, when the provider says (Google does):
	// the user may have unticked some on the consent screen.
	Scopes []string
}

// Exchanger trades an authorization code for a token at p.TokenURL, with
// the PKCE verifier. internal/adapters/oauthclient implements it. Its
// errors must never contain the code, the verifier, the client secret or a
// token.
type Exchanger interface {
	Exchange(ctx context.Context, p Provider, code, verifier string) (Token, error)
}

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

// Config tunes the service; zero fields take the defaults.
type Config struct {
	PendingTTL        time.Duration
	GrantTTL          time.Duration
	MaxPending        int
	MaxPendingPerUser int
	MaxGrantsPerUser  int
}

// Deps are the service's collaborators. Backends, Exchanger and Clock are
// required.
type Deps struct {
	Backends *backend.Registry
	// Providers are the configured OAuth clients, at most one per ID.
	Providers []Provider
	Exchanger Exchanger
	Clock     Clock
	// Random defaults to crypto/rand.Reader.
	Random io.Reader
	// Logger defaults to discarding.
	Logger *slog.Logger
}

// Grant is a finished sign-in, waiting to be stored with a remote.
type Grant struct {
	Owner domain.UserID
	// Type is the backend type it was made for.
	Type string
	// Scope is the scope choice it grants (the value of the type's
	// OAuth.ScopeField).
	Scope string
	// Secrets are the values of the type's OAuth secret fields.
	Secrets map[string]string
	expires time.Time
	// taken: a remote is being stored with it (Take); Release or Forget
	// ends that.
	taken bool
}

type pending struct {
	owner    domain.UserID
	typ      string
	scope    string
	verifier string
	created  time.Time
}

// Service implements the sign-in use cases. It is safe for concurrent use.
type Service struct {
	backends  *backend.Registry
	providers map[string]Provider
	exchanger Exchanger
	clock     Clock
	random    io.Reader
	log       *slog.Logger
	cfg       Config

	mu      sync.Mutex
	pending map[string]pending // by state
	grants  map[string]Grant   // by grant ID
	// exchanging counts the sign-ins whose code is being exchanged, by
	// user and in all: they still count against the pending limits, so
	// finishing a sign-in does not free a slot before the provider answers.
	exchanging    map[domain.UserID]int
	exchangingAll int
}

// New returns a Service.
func New(d Deps, cfg Config) (*Service, error) {
	if d.Backends == nil || d.Exchanger == nil || d.Clock == nil {
		return nil, errors.New("oauth: missing dependency")
	}
	providers := map[string]Provider{}
	for _, p := range d.Providers {
		if p.ID != backend.ProviderGoogle {
			return nil, fmt.Errorf("oauth: unknown provider %q", p.ID)
		}
		if _, dup := providers[p.ID]; dup {
			return nil, fmt.Errorf("oauth: provider %q configured twice", p.ID)
		}
		if p.ClientID == "" || p.ClientSecret == "" || p.RedirectURL == "" {
			return nil, fmt.Errorf("oauth: provider %q needs a client ID, a client secret and a redirect URL", p.ID)
		}
		p.AuthURL = cmp.Or(p.AuthURL, GoogleAuthURL)
		p.TokenURL = cmp.Or(p.TokenURL, GoogleTokenURL)
		providers[p.ID] = p
	}
	cfg.PendingTTL = cmp.Or(cfg.PendingTTL, DefaultPendingTTL)
	cfg.GrantTTL = cmp.Or(cfg.GrantTTL, DefaultGrantTTL)
	cfg.MaxPending = cmp.Or(cfg.MaxPending, DefaultMaxPending)
	cfg.MaxPendingPerUser = cmp.Or(cfg.MaxPendingPerUser, DefaultMaxPendingPerUser)
	cfg.MaxGrantsPerUser = cmp.Or(cfg.MaxGrantsPerUser, DefaultMaxGrantsPerUser)
	random := d.Random
	if random == nil {
		random = rand.Reader
	}
	log := d.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{
		backends: d.Backends, providers: providers, exchanger: d.Exchanger, clock: d.Clock, random: random, log: log, cfg: cfg,
		pending: map[string]pending{}, grants: map[string]Grant{}, exchanging: map[domain.UserID]int{},
	}, nil
}

// Available reports whether remotes of backend type typ can be signed in:
// the type signs in with OAuth and its provider is configured.
func (s *Service) Available(typ string) bool {
	_, _, err := s.lookup(typ)
	return err == nil
}

// lookup returns the type's OAuth description and its provider's client.
func (s *Service) lookup(typ string) (backend.OAuth, Provider, error) {
	t, ok := s.backends.Get(typ)
	if !ok {
		return backend.OAuth{}, Provider{}, fmt.Errorf("%w: backend type %q is not known", domain.ErrInvalidArgument, typ)
	}
	o, ok := backend.OAuthOf(t)
	if !ok {
		return backend.OAuth{}, Provider{}, fmt.Errorf("%w: backend type %q does not sign in to an account", domain.ErrInvalidArgument, typ)
	}
	p, ok := s.providers[o.Provider]
	if !ok {
		return backend.OAuth{}, Provider{}, ErrNotConfigured
	}
	return o, p, nil
}

// Started is the result of Start.
type Started struct {
	// URL is the provider's authorization URL to open.
	URL string
	// State identifies the sign-in; the browser comes back with it.
	State string
	// RedirectURL is where the provider sends the browser afterwards.
	RedirectURL string
}

// Start begins a sign-in of actor for a remote of backend type typ with
// scope choice scope (empty for the type's default). Errors:
// domain.ErrPermissionDenied for an actor without a user account,
// ErrInvalidArgument for a type that does not sign in or an unknown
// scope, and ErrNotConfigured. Beyond MaxPendingPerUser, actor's oldest
// pending sign-in is dropped (an abandoned window, a blocked popup);
// domain.ErrRateLimited only while sign-ins whose code is being exchanged
// fill a limit on their own.
func (s *Service) Start(_ context.Context, actor domain.Actor, typ, scope string) (Started, error) {
	if actor.UserID.IsZero() {
		return Started{}, fmt.Errorf("start sign-in: %w: remotes belong to a user account", domain.ErrPermissionDenied)
	}
	o, p, err := s.lookup(typ)
	if err != nil {
		return Started{}, fmt.Errorf("start sign-in: %w", err)
	}
	t, _ := s.backends.Get(typ)
	scope = o.Scope(t.Fields(), map[string]string{o.ScopeField: scope})
	scopes, ok := o.Scopes[scope]
	if !ok {
		var v domain.Validation
		v.Add("options."+o.ScopeField, "is not a known choice")
		return Started{}, fmt.Errorf("start sign-in: %w", v.Err())
	}
	state, err := s.randomString()
	if err != nil {
		return Started{}, fmt.Errorf("start sign-in: %w", err)
	}
	verifier, err := s.randomString()
	if err != nil {
		return Started{}, fmt.Errorf("start sign-in: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	s.sweep(now)
	// Sign-ins whose code is being exchanged count but cannot be dropped:
	// they end within the exchange's timeout.
	mine := s.exchanging[actor.UserID]
	if mine >= s.cfg.MaxPendingPerUser || s.exchangingAll >= s.cfg.MaxPending {
		return Started{}, fmt.Errorf("start sign-in: %w: too many sign-ins under way; finish one or wait a few minutes", domain.ErrRateLimited)
	}
	for _, pd := range s.pending {
		if pd.owner == actor.UserID {
			mine++
		}
	}
	for ; mine >= s.cfg.MaxPendingPerUser; mine-- {
		s.dropOldestPending(actor.UserID)
	}
	for len(s.pending) > 0 && len(s.pending)+s.exchangingAll >= s.cfg.MaxPending {
		s.dropOldestPending(domain.UserID{})
	}
	s.pending[state] = pending{owner: actor.UserID, typ: typ, scope: scope, verifier: verifier, created: now}

	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {p.ClientID},
		"redirect_uri":          {p.RedirectURL},
		"response_type":         {"code"},
		"scope":                 {strings.Join(scopes, " ")},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"access_type":           {"offline"},
		"prompt":                {"consent"},
	}
	return Started{URL: p.AuthURL + "?" + q.Encode(), State: state, RedirectURL: p.RedirectURL}, nil
}

// Completed is the result of Complete and CompleteURL.
type Completed struct {
	// GrantID names the grant, for remotes.Input.OAuthGrant.
	GrantID string
	// State is the sign-in's state, so the page that started it can tell
	// its own sign-in.
	State string
	// Type is the backend type it was made for.
	Type string
}

// Complete finishes the sign-in of state with the provider's answer: its
// code, or its error code (providerError, e.g. "access_denied"). It needs
// no actor: the state is bound to the user who started the sign-in, and the
// grant is theirs alone. The pending sign-in is used up whatever the
// outcome. Errors: ErrUnknownState, ErrDenied, a *domain.ValidationError
// when the account granted less than the scope asked for, and the
// Exchanger's errors (wrapped as domain.ErrUnavailable).
func (s *Service) Complete(ctx context.Context, state, code, providerError string) (Completed, error) {
	return s.complete(ctx, domain.UserID{}, state, code, providerError)
}

// CompleteURL finishes a sign-in of actor from the address the provider
// sent the browser to (callbackURL, pasted by the user when the redirect
// URL is not the controller's): its state and code or error. The state
// must be actor's. Errors as for Complete, and a *domain.ValidationError on
// "callback_url" for an address that is not a sign-in's answer.
func (s *Service) CompleteURL(ctx context.Context, actor domain.Actor, callbackURL string) (Completed, error) {
	if actor.UserID.IsZero() {
		return Completed{}, fmt.Errorf("complete sign-in: %w: remotes belong to a user account", domain.ErrPermissionDenied)
	}
	u, err := url.Parse(strings.TrimSpace(callbackURL))
	q := url.Values{}
	if err == nil {
		q = u.Query()
	}
	if err != nil || q.Get("state") == "" || (q.Get("code") == "" && q.Get("error") == "") {
		var v domain.Validation
		v.Add("callback_url", "is not the address the sign-in ended on: copy the whole address from the browser")
		return Completed{}, fmt.Errorf("complete sign-in: %w", v.Err())
	}
	return s.complete(ctx, actor.UserID, q.Get("state"), q.Get("code"), q.Get("error"))
}

// complete finishes the sign-in of state, which must be owner's unless
// owner is zero.
func (s *Service) complete(ctx context.Context, owner domain.UserID, state, code, providerError string) (Completed, error) {
	s.mu.Lock()
	now := s.clock.Now()
	s.sweep(now)
	pd, ok := s.pending[state]
	exchange := false
	if ok && (owner.IsZero() || pd.owner == owner) {
		delete(s.pending, state)
		// The pending slot passes to the exchange in the same critical
		// section, so that Start cannot reuse it before the provider
		// answers.
		if exchange = providerError == "" && code != ""; exchange {
			s.exchanging[pd.owner]++
			s.exchangingAll++
		}
	} else {
		ok = false
	}
	s.mu.Unlock()
	if exchange {
		defer s.endExchange(pd.owner)
	}
	if !ok || state == "" {
		return Completed{}, fmt.Errorf("complete sign-in: %w", ErrUnknownState)
	}
	done := Completed{State: state, Type: pd.typ}
	if providerError != "" || code == "" {
		s.log.InfoContext(ctx, "sign-in not granted", "backend_type", pd.typ, "user_id", pd.owner.String(), "provider_error", safeCode(providerError))
		return done, fmt.Errorf("complete sign-in: %w", ErrDenied)
	}
	o, p, err := s.lookup(pd.typ)
	if err != nil {
		return done, fmt.Errorf("complete sign-in: %w", err)
	}
	tok, err := s.exchanger.Exchange(ctx, p, code, pd.verifier)
	if err != nil {
		return done, fmt.Errorf("complete sign-in: %w: %w", domain.ErrUnavailable, err)
	}
	var v domain.Validation
	if tok.RefreshToken == "" {
		v.Add("oauth", "the account sent no refresh token: remove Syncr's access in the account's security settings and sign in again")
	}
	if tok.Scopes != nil {
		for _, want := range o.Scopes[pd.scope] {
			if !slices.Contains(tok.Scopes, want) {
				v.Add("oauth", "the account did not grant all of the access asked for: sign in again and allow every permission")
				break
			}
		}
	}
	if err := v.Err(); err != nil {
		return done, fmt.Errorf("complete sign-in: %w", err)
	}
	tokJSON, err := tokenJSON(tok)
	if err != nil {
		return done, fmt.Errorf("complete sign-in: %w", err)
	}
	id, err := s.randomString()
	if err != nil {
		return done, fmt.Errorf("complete sign-in: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropGrantsOver(pd.owner, s.cfg.MaxGrantsPerUser-1)
	s.grants[id] = Grant{
		Owner: pd.owner, Type: pd.typ, Scope: pd.scope,
		Secrets: map[string]string{o.ClientIDField: p.ClientID, o.ClientSecretField: p.ClientSecret, o.TokenField: tokJSON},
		expires: s.clock.Now().Add(s.cfg.GrantTTL),
	}
	s.log.InfoContext(ctx, "account signed in", "backend_type", pd.typ, "user_id", pd.owner.String())
	done.GrantID = id
	return done, nil
}

// Grant returns grant id of owner for backend type typ, leaving it in
// place (Forget drops it). ErrUnknownState if it is unknown, expired,
// another user's or for another type.
func (s *Service) Grant(owner domain.UserID, id, typ string) (Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(s.clock.Now())
	g, ok := s.grants[id]
	if !ok || id == "" || g.Owner != owner || g.Type != typ {
		return Grant{}, ErrUnknownState
	}
	g.Secrets = maps.Clone(g.Secrets)
	return g, nil
}

// Take is Grant for storing a remote with the grant: it also marks the
// grant taken, so that a second Take (another remote saved at the same
// time) gets ErrUnknownState until Release. Forget it once stored.
func (s *Service) Take(owner domain.UserID, id, typ string) (Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(s.clock.Now())
	g, ok := s.grants[id]
	if !ok || id == "" || g.Owner != owner || g.Type != typ || g.taken {
		return Grant{}, ErrUnknownState
	}
	g.taken = true
	s.grants[id] = g
	g.Secrets = maps.Clone(g.Secrets)
	return g, nil
}

// Release gives back grant id after Take when the remote was not stored.
// It does nothing for an unknown grant.
func (s *Service) Release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g, ok := s.grants[id]; ok {
		g.taken = false
		s.grants[id] = g
	}
}

// Forget drops grant id (once a remote stored it).
func (s *Service) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.grants, id)
}

// sweep drops expired sign-ins and grants. The caller holds s.mu.
func (s *Service) sweep(now time.Time) {
	for k, pd := range s.pending {
		if now.Sub(pd.created) >= s.cfg.PendingTTL {
			delete(s.pending, k)
		}
	}
	for k, g := range s.grants {
		if !now.Before(g.expires) {
			delete(s.grants, k)
		}
	}
}

// dropGrantsOver drops owner's oldest grants until at most keep are left,
// leaving taken ones. The caller holds s.mu.
func (s *Service) dropGrantsOver(owner domain.UserID, keep int) {
	for {
		var oldest string
		var at time.Time
		n := 0
		for k, g := range s.grants {
			if g.Owner != owner {
				continue
			}
			n++
			if !g.taken && (oldest == "" || g.expires.Before(at)) {
				oldest, at = k, g.expires
			}
		}
		if n <= keep || oldest == "" {
			return
		}
		delete(s.grants, oldest)
	}
}

// endExchange gives back an exchange slot of owner that complete took.
func (s *Service) endExchange(owner domain.UserID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exchanging[owner]--; s.exchanging[owner] == 0 {
		delete(s.exchanging, owner)
	}
	s.exchangingAll--
}

// dropOldestPending drops the oldest pending sign-in of owner, or of
// anyone when owner is zero. The caller holds s.mu.
func (s *Service) dropOldestPending(owner domain.UserID) {
	var oldest string
	var at time.Time
	for k, pd := range s.pending {
		if !owner.IsZero() && pd.owner != owner {
			continue
		}
		if oldest == "" || pd.created.Before(at) {
			oldest, at = k, pd.created
		}
	}
	delete(s.pending, oldest)
}

// randomString returns 32 random bytes, base64url-encoded (43 characters):
// a state, a grant ID or a PKCE verifier (RFC 7636 allows 43 to 128
// characters of this alphabet).
func (s *Service) randomString() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(s.random, b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// tokenJSON is tok in the JSON form of golang.org/x/oauth2's Token, which
// rclone stores and reads.
func tokenJSON(tok Token) (string, error) {
	type oauth2Token struct {
		AccessToken  string    `json:"access_token"`
		TokenType    string    `json:"token_type,omitempty"`
		RefreshToken string    `json:"refresh_token,omitempty"`
		Expiry       time.Time `json:"expiry,omitzero"`
	}
	// Encoding the token is the point: it is stored encrypted as a secret.
	b, err := json.Marshal(oauth2Token{ //nolint:gosec // G117: the token goes to the secret store
		AccessToken: tok.AccessToken, TokenType: tok.TokenType, RefreshToken: tok.RefreshToken, Expiry: tok.Expiry.UTC(),
	})
	if err != nil {
		return "", fmt.Errorf("encode the token: %w", err)
	}
	return string(b), nil
}

// safeCode returns a provider's error code for a log line, if it is a
// short code of the OAuth 2.0 error alphabet; anything else is replaced.
func safeCode(code string) string {
	if len(code) > 64 {
		return "(invalid)"
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.' {
			return "(invalid)"
		}
	}
	return code
}
