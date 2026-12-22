package api

import (
	"context"
	crand "crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/gen/go/syncr/v1/syncrv1connect"
	"github.com/Zeptiny/Syncr/internal/adapters/idgen"
	"github.com/Zeptiny/Syncr/internal/adapters/memstore"
	"github.com/Zeptiny/Syncr/internal/adapters/secrets"
	"github.com/Zeptiny/Syncr/internal/app/oauth"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/users"
	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/backend/builtin"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/platform/clock"
)

const (
	signInClientSecret = "GOCSPX-api-test"
	signInRedirect     = "https://syncr.example.com/oauth/callback"
)

// signInExchanger answers every code with a token for the drive.file
// scope.
type signInExchanger struct {
	mu    sync.Mutex
	calls int
}

func (x *signInExchanger) Exchange(_ context.Context, p oauth.Provider, code, verifier string) (oauth.Token, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.calls++
	if p.ClientSecret != signInClientSecret || code == "" || verifier == "" {
		return oauth.Token{}, errors.New("bad exchange")
	}
	return oauth.Token{
		AccessToken: "ya29.api", TokenType: "Bearer", RefreshToken: "1//api-refresh",
		Expiry: time.Date(2026, 12, 13, 7, 0, 0, 0, time.UTC), Scopes: []string{"https://www.googleapis.com/auth/drive.file"},
	}, nil
}

// testGrants adapts *oauth.Service to remotes.OAuthGrants, as the
// composition root does.
type testGrants struct{ svc *oauth.Service }

func (g testGrants) OAuthGrant(owner domain.UserID, id, typ string) (remotes.OAuthGrant, error) {
	gr, err := g.svc.Grant(owner, id, typ)
	if err != nil {
		return remotes.OAuthGrant{}, err
	}
	return remotes.OAuthGrant{Scope: gr.Scope, Secrets: gr.Secrets}, nil
}

func (g testGrants) TakeOAuthGrant(owner domain.UserID, id, typ string) (remotes.OAuthGrant, error) {
	gr, err := g.svc.Take(owner, id, typ)
	if err != nil {
		return remotes.OAuthGrant{}, err
	}
	return remotes.OAuthGrant{Scope: gr.Scope, Secrets: gr.Secrets}, nil
}

func (g testGrants) ReleaseOAuthGrant(id string) { g.svc.Release(id) }

func (g testGrants) ForgetOAuthGrant(id string) { g.svc.Forget(id) }

type signInEnv struct {
	*testEnv
	remotes *remotes.Service
	oauth   *oauth.Service
	ex      *signInExchanger
}

// newSignInEnv serves the remote, backend and sign-in services; with
// configured false no OAuth client is set up.
func newSignInEnv(t *testing.T, configured bool) *signInEnv {
	t.Helper()
	reg, err := backend.NewRegistry(builtin.Types()...)
	if err != nil {
		t.Fatal(err)
	}
	key := secrets.Key{ID: 1, Bytes: make([]byte, secrets.KeySize)}
	if _, err := crand.Read(key.Bytes); err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	store := memstore.New()
	now := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	for _, a := range []domain.Actor{testAdmin, testUser, testOther} {
		u := users.User{ID: a.UserID, Username: "u" + a.UserID.String()[30:], Role: a.Role, PasswordHash: "x",
			CreatedAt: now, UpdatedAt: now, PasswordChangedAt: now, Version: 1}
		if err := store.CreateUser(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	clk := clock.NewFake(now)
	var providers []oauth.Provider
	if configured {
		providers = []oauth.Provider{{
			ID: backend.ProviderGoogle, ClientID: "123-api.apps.googleusercontent.com",
			ClientSecret: signInClientSecret, RedirectURL: signInRedirect,
		}}
	}
	ex := &signInExchanger{}
	osvc, err := oauth.New(oauth.Deps{Backends: reg, Providers: providers, Exchanger: ex, Clock: clk}, oauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rsvc, err := remotes.New(remotes.Deps{
		Remotes: store, Cipher: cipher, Clock: clk, IDs: &idgen.Sequential{}, Backends: reg,
		OAuth: testGrants{osvc}, Logger: newTestLogger(&logBuffer{}),
	}, remotes.Config{})
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(d *Deps) { d.Remotes, d.Backends, d.SignIn = rsvc, reg, osvc })
	return &signInEnv{testEnv: e, remotes: rsvc, oauth: osvc, ex: ex}
}

func (e *signInEnv) remotesFor(a domain.Actor) syncrv1connect.RemoteServiceClient {
	return syncrv1connect.NewRemoteServiceClient(e.clientWith(testActorHeader, actorHeader(a, "session")), e.srv.URL)
}

// callback requests the sign-in callback without a session and returns the
// fragment of the page it redirects to.
func (e *signInEnv) callback(t *testing.T, query url.Values) url.Values {
	t.Helper()
	client := &http.Client{
		Transport:     e.srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+SignInCallbackPath+"?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback status = %d, want 303", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != signInDone || loc.RawQuery != "" || loc.Host != "" {
		t.Fatalf("callback redirects to %q, want %s#...", loc, signInDone)
	}
	if got := resp.Request.URL.ResolveReference(loc).Path; got != "/oauth/done" {
		t.Errorf("the redirect resolves to %q, want /oauth/done", got)
	}
	frag, err := url.ParseQuery(loc.Fragment)
	if err != nil {
		t.Fatal(err)
	}
	return frag
}

func (e *signInEnv) start(t *testing.T, a domain.Actor) *syncrv1.StartRemoteSignInResponse {
	t.Helper()
	resp, err := e.remotesFor(a).StartRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.StartRemoteSignInRequest{BackendType: "drive", Scope: "drive.file"}))
	if err != nil {
		t.Fatal(err)
	}
	return resp.Msg
}

func TestBackendSignIn(t *testing.T) {
	for _, configured := range []bool{true, false} {
		e := newSignInEnv(t, configured)
		client := syncrv1connect.NewBackendServiceClient(e.clientWith(testActorHeader, actorHeader(testUser, "session")), e.srv.URL)
		resp, err := client.ListBackends(t.Context(), connect.NewRequest(&syncrv1.ListBackendsRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range resp.Msg.GetBackends() {
			s := b.GetSignIn()
			if b.GetId() != "drive" {
				if s != nil {
					t.Errorf("%s has sign_in %v", b.GetId(), s)
				}
				continue
			}
			if s.GetProvider() != "google" || s.GetScopeField() != "scope" || s.GetAvailable() != configured ||
				strings.Join(s.GetSecretFields(), ",") != "client_id,client_secret,token" {
				t.Errorf("configured=%v: drive sign_in = %v", configured, s)
			}
		}
	}
}

func TestRemoteSignInCallback(t *testing.T) {
	e := newSignInEnv(t, true)
	started := e.start(t, testUser)
	if started.GetRedirectUrl() != signInRedirect || started.GetState() == "" {
		t.Fatalf("start = %v", started)
	}
	auth, err := url.Parse(started.GetAuthorizationUrl())
	if err != nil || auth.Host != "accounts.google.com" || auth.Query().Get("state") != started.GetState() {
		t.Fatalf("authorization_url = %q", started.GetAuthorizationUrl())
	}

	frag := e.callback(t, url.Values{"state": {started.GetState()}, "code": {"4/code"}})
	if frag.Get("error") != "" || frag.Get("grant") == "" || frag.Get("state") != started.GetState() || frag.Get("type") != "drive" {
		t.Fatalf("callback fragment = %v", frag)
	}

	// Another user cannot use the grant.
	input := &syncrv1.RemoteInput{Name: "Drive", BackendType: "drive", OauthGrant: frag.Get("grant"), Options: map[string]string{"scope": "drive.file"}}
	_, err = e.remotesFor(testOther).CreateRemote(t.Context(), connect.NewRequest(&syncrv1.CreateRemoteRequest{Input: input}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("other user's create: %v, want InvalidArgument", err)
	}

	resp, err := e.remotesFor(testUser).CreateRemote(t.Context(), connect.NewRequest(&syncrv1.CreateRemoteRequest{Input: input}))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(resp.Msg.GetRemote().GetSecretsSet(), ","); got != "client_id,client_secret,token" {
		t.Errorf("secrets_set = %q", got)
	}
	// The grant is used up.
	input.Name = "Drive 2"
	if _, err := e.remotesFor(testUser).CreateRemote(t.Context(), connect.NewRequest(&syncrv1.CreateRemoteRequest{Input: input})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("second use of the grant: %v, want InvalidArgument", err)
	}

	// The state is single use.
	frag = e.callback(t, url.Values{"state": {started.GetState()}, "code": {"4/code"}})
	if !strings.Contains(frag.Get("error"), "expired or was already used") || frag.Get("grant") != "" {
		t.Fatalf("replayed callback fragment = %v", frag)
	}
}

func TestRemoteSignInCallbackErrors(t *testing.T) {
	e := newSignInEnv(t, true)
	frag := e.callback(t, url.Values{"state": {"nope"}, "code": {"4/code"}})
	if !strings.Contains(frag.Get("error"), "expired or was already used") {
		t.Errorf("unknown state: %v", frag)
	}
	started := e.start(t, testUser)
	frag = e.callback(t, url.Values{"state": {started.GetState()}, "error": {"access_denied"}})
	// The user reads the message alone: no operation or error category.
	if got := frag.Get("error"); got != "The account did not grant access: sign in again and allow it" {
		t.Errorf("denied: %q", got)
	}
	if e.ex.calls != 0 {
		t.Errorf("exchanger called %d times, want 0", e.ex.calls)
	}
}

func TestCompleteRemoteSignIn(t *testing.T) {
	e := newSignInEnv(t, true)
	started := e.start(t, testUser)
	pasted := signInRedirect + "?" + url.Values{"state": {started.GetState()}, "code": {"4/pasted"}}.Encode()

	// Only the user who started it may finish it.
	_, err := e.remotesFor(testOther).CompleteRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.CompleteRemoteSignInRequest{CallbackUrl: pasted}))
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeFailedPrecondition ||
		cerr.Message() != "This sign-in has expired or was already used: sign in again" {
		t.Fatalf("other user's complete: %v, want FailedPrecondition with the message alone", err)
	}
	_, err = e.remotesFor(testUser).CompleteRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.CompleteRemoteSignInRequest{CallbackUrl: signInRedirect}))
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeInvalidArgument ||
		!strings.HasPrefix(cerr.Message(), "This is not the address the sign-in ended on") {
		t.Fatalf("an address without a state: %v", err)
	}
	resp, err := e.remotesFor(testUser).CompleteRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.CompleteRemoteSignInRequest{CallbackUrl: pasted}))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Msg.GetOauthGrant() == "" || resp.Msg.GetState() != started.GetState() {
		t.Fatalf("complete = %v", resp.Msg)
	}
	_, err = e.remotesFor(testUser).CompleteRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.CompleteRemoteSignInRequest{}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("empty callback_url: %v, want InvalidArgument", err)
	}
}

func TestRemoteSignInNotConfigured(t *testing.T) {
	e := newSignInEnv(t, false)
	_, err := e.remotesFor(testUser).StartRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.StartRemoteSignInRequest{BackendType: "drive"}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("start without a client: %v, want FailedPrecondition", err)
	}
	_, err = e.remotesFor(testUser).StartRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.StartRemoteSignInRequest{}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("start without a type: %v, want InvalidArgument", err)
	}
}

func TestRemoteSignInNeedsCaller(t *testing.T) {
	e := newSignInEnv(t, true)
	client := syncrv1connect.NewRemoteServiceClient(e.srv.Client(), e.srv.URL)
	_, err := client.StartRemoteSignIn(t.Context(), connect.NewRequest(&syncrv1.StartRemoteSignInRequest{BackendType: "drive"}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("anonymous start: %v, want Unauthenticated", err)
	}
}
