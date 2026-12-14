package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/app/oauth"
	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/backend/builtin"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/platform/clock"
)

const (
	clientID     = "1234-test.apps.googleusercontent.com"
	clientSecret = "GOCSPX-test-secret"
	redirect     = "https://syncr.example.com/oauth/callback"
)

// fakeExchanger records the codes it is asked for and answers with tok.
type fakeExchanger struct {
	mu       sync.Mutex
	tok      oauth.Token
	err      error
	code     string
	verifier string
	calls    int
	// started and release, when set, hold each exchange until release is
	// closed, after telling started.
	started chan struct{}
	release chan struct{}
}

func (f *fakeExchanger) Exchange(_ context.Context, p oauth.Provider, code, verifier string) (oauth.Token, error) {
	if f.release != nil {
		f.started <- struct{}{}
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.code, f.verifier = code, verifier
	if p.ClientSecret != clientSecret || p.TokenURL != oauth.GoogleTokenURL {
		return oauth.Token{}, errors.New("wrong provider")
	}
	return f.tok, f.err
}

type env struct {
	svc   *oauth.Service
	ex    *fakeExchanger
	clock *clock.Fake
	alice domain.Actor
	bob   domain.Actor
}

func newEnv(t *testing.T, providers ...oauth.Provider) *env {
	t.Helper()
	reg, err := backend.NewRegistry(builtin.Types()...)
	if err != nil {
		t.Fatal(err)
	}
	if providers == nil {
		providers = []oauth.Provider{{ID: backend.ProviderGoogle, ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirect}}
	}
	e := &env{
		ex: &fakeExchanger{tok: oauth.Token{
			AccessToken: "ya29.access", TokenType: "Bearer", RefreshToken: "1//refresh",
			Expiry: time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC), Scopes: []string{"https://www.googleapis.com/auth/drive.file", "openid"},
		}},
		clock: clock.NewFake(time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC)),
		alice: domain.Actor{UserID: domain.NewUserID(), Role: domain.RoleUser},
		bob:   domain.Actor{UserID: domain.NewUserID(), Role: domain.RoleUser},
	}
	e.svc, err = oauth.New(oauth.Deps{Backends: reg, Providers: providers, Exchanger: e.ex, Clock: e.clock}, oauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestStartBuildsAuthorizationURL(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	started, err := e.svc.Start(context.Background(), e.alice, "drive", "")
	if err != nil {
		t.Fatal(err)
	}
	if started.RedirectURL != redirect || len(started.State) != 43 {
		t.Errorf("Started = %+v", started)
	}
	u, err := url.Parse(started.URL)
	if err != nil || !strings.HasPrefix(started.URL, oauth.GoogleAuthURL+"?") {
		t.Fatalf("URL = %q (%v)", started.URL, err)
	}
	q := u.Query()
	for k, want := range map[string]string{
		"client_id": clientID, "redirect_uri": redirect, "response_type": "code", "state": started.State,
		"scope": "https://www.googleapis.com/auth/drive.file", "code_challenge_method": "S256",
		"access_type": "offline", "prompt": "consent",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if q.Has("client_secret") || strings.Contains(started.URL, clientSecret) {
		t.Error("the authorization URL carries the client secret")
	}

	// The code goes to the exchanger with the verifier of the challenge.
	done, err := e.svc.Complete(context.Background(), started.State, "4/code", "")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(e.ex.verifier))
	if e.ex.code != "4/code" || base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") {
		t.Errorf("exchanged code %q with a verifier that does not match the challenge", e.ex.code)
	}
	if done.State != started.State || done.Type != "drive" || done.GrantID == "" {
		t.Errorf("Completed = %+v", done)
	}

	g, err := e.svc.Grant(e.alice.UserID, done.GrantID, "drive")
	if err != nil {
		t.Fatal(err)
	}
	if g.Scope != "drive.file" || g.Secrets["client_id"] != clientID || g.Secrets["client_secret"] != clientSecret {
		t.Errorf("Grant = %+v", g)
	}
	var tok map[string]any
	if err := json.Unmarshal([]byte(g.Secrets["token"]), &tok); err != nil {
		t.Fatal(err)
	}
	if tok["refresh_token"] != "1//refresh" || tok["access_token"] != "ya29.access" || tok["token_type"] != "Bearer" ||
		tok["expiry"] != "2026-12-13T06:00:00Z" {
		t.Errorf("token = %v", tok)
	}
}

func TestStartFullScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	started, err := e.svc.Start(context.Background(), e.alice, "drive", "drive")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	if got := u.Query().Get("scope"); got != "https://www.googleapis.com/auth/drive" {
		t.Errorf("scope = %q", got)
	}
	e.ex.tok.Scopes = []string{"https://www.googleapis.com/auth/drive"}
	done, err := e.svc.Complete(context.Background(), started.State, "c", "")
	if err != nil {
		t.Fatal(err)
	}
	if g, err := e.svc.Grant(e.alice.UserID, done.GrantID, "drive"); err != nil || g.Scope != "drive" {
		t.Errorf("Grant = %+v (%v)", g, err)
	}
}

func TestStartErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.Start(ctx, domain.Actor{}, "drive", ""); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("no user: %v", err)
	}
	if _, err := e.svc.Start(ctx, e.alice, "s3", ""); !errors.Is(err, domain.ErrInvalidArgument) {
		t.Errorf("s3: %v", err)
	}
	if _, err := e.svc.Start(ctx, e.alice, "nope", ""); !errors.Is(err, domain.ErrInvalidArgument) {
		t.Errorf("unknown type: %v", err)
	}
	var verr *domain.ValidationError
	if _, err := e.svc.Start(ctx, e.alice, "drive", "drive.appfolder"); !errors.As(err, &verr) || verr.Fields[0].Field != "options.scope" {
		t.Errorf("unknown scope: %v", err)
	}
	none, err := oauth.New(oauth.Deps{Backends: mustRegistry(t), Exchanger: e.ex, Clock: e.clock}, oauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := none.Start(ctx, e.alice, "drive", ""); !errors.Is(err, oauth.ErrNotConfigured) || !errors.Is(err, domain.ErrFailedPrecondition) {
		t.Errorf("not configured: %v", err)
	}
	if none.Available("drive") || !e.svc.Available("drive") || e.svc.Available("s3") {
		t.Error("Available is wrong")
	}

	// Beyond the cap, the user's oldest sign-in makes room (an abandoned
	// window), and the others stay.
	var states []string
	for range oauth.DefaultMaxPendingPerUser {
		st, err := e.svc.Start(ctx, e.bob, "drive", "")
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, st.State)
		e.clock.Advance(time.Second)
	}
	if _, err := e.svc.Start(ctx, e.bob, "drive", ""); err != nil {
		t.Errorf("one more sign-in: %v", err)
	}
	if _, err := e.svc.Complete(ctx, states[0], "", "access_denied"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("the oldest sign-in is still pending: %v", err)
	}
	if _, err := e.svc.Complete(ctx, states[1], "", "access_denied"); !errors.Is(err, oauth.ErrDenied) {
		t.Errorf("the second oldest sign-in was dropped too: %v", err)
	}
	if _, err := e.svc.Start(ctx, e.alice, "drive", ""); err != nil {
		t.Errorf("another user is limited too: %v", err)
	}
	e.clock.Advance(oauth.DefaultPendingTTL)
	if _, err := e.svc.Start(ctx, e.bob, "drive", ""); err != nil {
		t.Errorf("expired sign-ins still count: %v", err)
	}
}

func mustRegistry(t *testing.T) *backend.Registry {
	t.Helper()
	reg, err := backend.NewRegistry(builtin.Types()...)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestNewRefusesBadProviders(t *testing.T) {
	t.Parallel()
	for name, p := range map[string][]oauth.Provider{
		"unknown":     {{ID: "github", ClientID: "i", ClientSecret: "s", RedirectURL: redirect}},
		"no secret":   {{ID: backend.ProviderGoogle, ClientID: "i", RedirectURL: redirect}},
		"no redirect": {{ID: backend.ProviderGoogle, ClientID: "i", ClientSecret: "s"}},
		"twice": {
			{ID: backend.ProviderGoogle, ClientID: "i", ClientSecret: "s", RedirectURL: redirect},
			{ID: backend.ProviderGoogle, ClientID: "i", ClientSecret: "s", RedirectURL: redirect},
		},
	} {
		if _, err := oauth.New(oauth.Deps{Backends: mustRegistry(t), Providers: p, Exchanger: &fakeExchanger{}, Clock: clock.System{}}, oauth.Config{}); err == nil {
			t.Errorf("%s: New = nil error", name)
		}
	}
}

func TestCompleteErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := func(e *env) string {
		t.Helper()
		s, err := e.svc.Start(ctx, e.alice, "drive", "")
		if err != nil {
			t.Fatal(err)
		}
		return s.State
	}

	e := newEnv(t)
	if _, err := e.svc.Complete(ctx, "not-a-state", "c", ""); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("unknown state: %v", err)
	}
	state := start(e)
	if _, err := e.svc.Complete(ctx, state, "", "access_denied"); !errors.Is(err, oauth.ErrDenied) {
		t.Errorf("denied: %v", err)
	}
	if _, err := e.svc.Complete(ctx, state, "c", ""); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("a state is used once, even when denied: %v", err)
	}
	if e.ex.calls != 0 {
		t.Errorf("exchanged %d codes for a denied sign-in", e.ex.calls)
	}

	state = start(e)
	e.clock.Advance(oauth.DefaultPendingTTL)
	if _, err := e.svc.Complete(ctx, state, "c", ""); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("expired: %v", err)
	}

	e = newEnv(t)
	e.ex.err = errors.New("google refused the code")
	if _, err := e.svc.Complete(ctx, start(e), "c", ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Errorf("exchange failed: %v", err)
	}

	var verr *domain.ValidationError
	e = newEnv(t)
	e.ex.tok.RefreshToken = ""
	if _, err := e.svc.Complete(ctx, start(e), "c", ""); !errors.As(err, &verr) || !strings.Contains(err.Error(), "refresh token") {
		t.Errorf("no refresh token: %v", err)
	}
	e = newEnv(t)
	e.ex.tok.Scopes = []string{"openid"}
	if _, err := e.svc.Complete(ctx, start(e), "c", ""); !errors.As(err, &verr) || !strings.Contains(err.Error(), "did not grant") {
		t.Errorf("scope unticked: %v", err)
	}
	e = newEnv(t)
	e.ex.tok.Scopes = nil // the provider did not say: accepted
	if _, err := e.svc.Complete(ctx, start(e), "c", ""); err != nil {
		t.Errorf("no scopes reported: %v", err)
	}
}

func TestCompleteURL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	started, err := e.svc.Start(ctx, e.alice, "drive", "")
	if err != nil {
		t.Fatal(err)
	}
	pasted := "http://localhost:53682/?state=" + started.State + "&code=4%2Fcode&scope=x"
	var verr *domain.ValidationError
	for _, bad := range []string{"", "not a url %%", "http://localhost/?code=c", "http://localhost/?state=" + started.State} {
		if _, err := e.svc.CompleteURL(ctx, e.alice, bad); !errors.As(err, &verr) || verr.Fields[0].Field != "callback_url" {
			t.Errorf("CompleteURL(%q) = %v", bad, err)
		}
	}
	if _, err := e.svc.CompleteURL(ctx, e.bob, pasted); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("another user's sign-in: %v", err)
	}
	done, err := e.svc.CompleteURL(ctx, e.alice, "  "+pasted+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if e.ex.code != "4/code" || done.GrantID == "" {
		t.Errorf("code %q, Completed %+v", e.ex.code, done)
	}
}

func TestGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	started, err := e.svc.Start(ctx, e.alice, "drive", "")
	if err != nil {
		t.Fatal(err)
	}
	done, err := e.svc.Complete(ctx, started.State, "c", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Grant(e.bob.UserID, done.GrantID, "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("another user's grant: %v", err)
	}
	if _, err := e.svc.Grant(e.alice.UserID, done.GrantID, "gcs"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("another type: %v", err)
	}
	g, err := e.svc.Grant(e.alice.UserID, done.GrantID, "drive")
	if err != nil {
		t.Fatal(err)
	}
	g.Secrets["token"] = "changed"
	if again, _ := e.svc.Grant(e.alice.UserID, done.GrantID, "drive"); again.Secrets["token"] == "changed" {
		t.Error("Grant returns secrets that alias the stored ones")
	}
	e.svc.Forget(done.GrantID)
	if _, err := e.svc.Grant(e.alice.UserID, done.GrantID, "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("forgotten: %v", err)
	}

	started, _ = e.svc.Start(ctx, e.alice, "drive", "")
	done, _ = e.svc.Complete(ctx, started.State, "c", "")
	e.clock.Advance(oauth.DefaultGrantTTL)
	if _, err := e.svc.Grant(e.alice.UserID, done.GrantID, "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("expired grant: %v", err)
	}
}

// TestTakeGrant: a taken grant is refused to a second Take until Release,
// stays readable with Grant, and Forget drops it.
func TestTakeGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	started, _ := e.svc.Start(ctx, e.alice, "drive", "")
	done, err := e.svc.Complete(ctx, started.State, "c", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Take(e.bob.UserID, done.GrantID, "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("another user's grant: %v", err)
	}
	if _, err := e.svc.Take(e.alice.UserID, done.GrantID, "drive"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Take(e.alice.UserID, done.GrantID, "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("taken twice: %v", err)
	}
	if _, err := e.svc.Grant(e.alice.UserID, done.GrantID, "drive"); err != nil {
		t.Errorf("a taken grant is still readable: %v", err)
	}
	e.svc.Release(done.GrantID)
	if _, err := e.svc.Take(e.alice.UserID, done.GrantID, "drive"); err != nil {
		t.Errorf("after release: %v", err)
	}
	e.svc.Forget(done.GrantID)
	e.svc.Release(done.GrantID) // nothing to give back
	if _, err := e.svc.Take(e.alice.UserID, done.GrantID, "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("forgotten: %v", err)
	}
}

// TestGrantsPerUserAreCapped: past DefaultMaxGrantsPerUser a new sign-in
// drops the user's oldest grant, never another user's.
func TestGrantsPerUserAreCapped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	signIn := func(a domain.Actor) string {
		t.Helper()
		started, err := e.svc.Start(ctx, a, "drive", "")
		if err != nil {
			t.Fatal(err)
		}
		done, err := e.svc.Complete(ctx, started.State, "c", "")
		if err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(time.Second)
		return done.GrantID
	}
	bobs := signIn(e.bob)
	var ids []string
	for range oauth.DefaultMaxGrantsPerUser + 1 {
		ids = append(ids, signIn(e.alice))
	}
	if _, err := e.svc.Grant(e.alice.UserID, ids[0], "drive"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("the oldest grant was kept: %v", err)
	}
	for _, id := range ids[1:] {
		if _, err := e.svc.Grant(e.alice.UserID, id, "drive"); err != nil {
			t.Errorf("grant dropped: %v", err)
		}
	}
	if _, err := e.svc.Grant(e.bob.UserID, bobs, "drive"); err != nil {
		t.Errorf("another user's grant was dropped: %v", err)
	}
}

func TestExchangesCountAsSignInsUnderWay(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.ex.started = make(chan struct{})
	e.ex.release = make(chan struct{})
	var wg sync.WaitGroup
	for range oauth.DefaultMaxPendingPerUser {
		st, err := e.svc.Start(ctx, e.bob, "drive", "")
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() { _, _ = e.svc.Complete(ctx, st.State, "any-code", "") })
		<-e.ex.started
	}
	// Every pending sign-in is used up, but its code is still being
	// exchanged: Bob cannot start more until the provider answers.
	if _, err := e.svc.Start(ctx, e.bob, "drive", ""); !errors.Is(err, domain.ErrRateLimited) {
		t.Errorf("start during exchanges: %v", err)
	}
	if _, err := e.svc.Start(ctx, e.alice, "drive", ""); err != nil {
		t.Errorf("another user is limited too: %v", err)
	}
	close(e.ex.release)
	wg.Wait()
	if _, err := e.svc.Start(ctx, e.bob, "drive", ""); err != nil {
		t.Errorf("start after exchanges: %v", err)
	}
}

// TestGlobalLimitCountsExchanges: a sign-in whose code is being exchanged
// counts against MaxPending, so a new sign-in makes room by dropping the
// oldest pending one, never the exchange.
func TestGlobalLimitCountsExchanges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	reg, err := backend.NewRegistry(builtin.Types()...)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := oauth.New(oauth.Deps{
		Backends: reg, Exchanger: e.ex, Clock: e.clock,
		Providers: []oauth.Provider{{ID: backend.ProviderGoogle, ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirect}},
	}, oauth.Config{MaxPending: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e.ex.started = make(chan struct{})
	e.ex.release = make(chan struct{})
	exchanging, err := svc.Start(ctx, e.alice, "drive", "")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = svc.Complete(ctx, exchanging.State, "any-code", "") })
	<-e.ex.started
	older, err := svc.Start(ctx, e.bob, "drive", "")
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Second)
	if _, err := svc.Start(ctx, e.bob, "drive", ""); err != nil {
		t.Fatal(err)
	}
	// One exchange and one pending sign-in fill MaxPending: the older
	// pending one made room.
	if _, err := svc.Complete(ctx, older.State, "", "access_denied"); !errors.Is(err, oauth.ErrUnknownState) {
		t.Errorf("the older pending sign-in is still there: %v", err)
	}
	close(e.ex.release)
	wg.Wait()
}
