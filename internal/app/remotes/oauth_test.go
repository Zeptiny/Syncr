package remotes_test

import (
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"

	"github.com/Zeptiny/Syncr/internal/adapters/idgen"
	"github.com/Zeptiny/Syncr/internal/adapters/memstore"
	"github.com/Zeptiny/Syncr/internal/adapters/secrets"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/users"
	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/backend/builtin"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/platform/clock"
)

// fakeGrants is an OAuthGrants with grants keyed by ID.
type fakeGrants struct {
	mu        sync.Mutex
	grants    map[string]fakeGrant
	forgotten []string
	err       error
}

type fakeGrant struct {
	owner domain.UserID
	typ   string
	taken bool
	remotes.OAuthGrant
}

func (f *fakeGrants) OAuthGrant(owner domain.UserID, id, typ string) (remotes.OAuthGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return remotes.OAuthGrant{}, f.err
	}
	g, ok := f.grants[id]
	if !ok || g.owner != owner || g.typ != typ {
		return remotes.OAuthGrant{}, fmt.Errorf("%w: gone", domain.ErrFailedPrecondition)
	}
	g.Secrets = maps.Clone(g.Secrets)
	return g.OAuthGrant, nil
}

func (f *fakeGrants) TakeOAuthGrant(owner domain.UserID, id, typ string) (remotes.OAuthGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return remotes.OAuthGrant{}, f.err
	}
	g, ok := f.grants[id]
	if !ok || g.owner != owner || g.typ != typ || g.taken {
		return remotes.OAuthGrant{}, fmt.Errorf("%w: gone", domain.ErrFailedPrecondition)
	}
	g.taken = true
	f.grants[id] = g
	g.Secrets = maps.Clone(g.Secrets)
	return g.OAuthGrant, nil
}

func (f *fakeGrants) ReleaseOAuthGrant(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.grants[id]; ok {
		g.taken = false
		f.grants[id] = g
	}
}

func (f *fakeGrants) ForgetOAuthGrant(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.grants, id)
	f.forgotten = append(f.forgotten, id)
}

func (f *fakeGrants) add(id string, owner domain.UserID, scope, refresh string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants[id] = fakeGrant{owner: owner, typ: "drive", OAuthGrant: remotes.OAuthGrant{Scope: scope, Secrets: map[string]string{
		"client_id": "controller-client.apps.googleusercontent.com", "client_secret": "controller-secret",
		"token": `{"access_token":"a","token_type":"Bearer","refresh_token":"` + refresh + `"}`,
	}}}
}

type oauthEnv struct {
	svc    *remotes.Service
	grants *fakeGrants
	alice  domain.Actor
	bob    domain.Actor
}

func newOAuthEnv(t *testing.T, withGrants bool) *oauthEnv {
	t.Helper()
	key := secrets.Key{ID: 1, Bytes: make([]byte, secrets.KeySize)}
	if _, err := crand.Read(key.Bytes); err != nil {
		t.Fatal(err)
	}
	ring, err := secrets.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := backend.NewRegistry(builtin.Types()...)
	if err != nil {
		t.Fatal(err)
	}
	store := memstore.New()
	ids := &idgen.Sequential{}
	e := &oauthEnv{grants: &fakeGrants{grants: map[string]fakeGrant{}}}
	for i, a := range []*domain.Actor{&e.alice, &e.bob} {
		*a = domain.Actor{UserID: ids.NewUserID(), Role: domain.RoleUser}
		u := users.User{ID: a.UserID, Username: []string{"alice", "bob"}[i], Role: domain.RoleUser, PasswordHash: "x",
			CreatedAt: t0, UpdatedAt: t0, PasswordChangedAt: t0, Version: 1}
		if err := store.CreateUser(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	deps := remotes.Deps{Remotes: store, Cipher: ring, Clock: clock.NewFake(t0), IDs: ids, Backends: reg}
	if withGrants {
		deps.OAuth = e.grants
	}
	e.svc, err = remotes.New(deps, remotes.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// fieldMessages returns the field errors of err by path.
func fieldMessages(t *testing.T, err error) map[string]string {
	t.Helper()
	var verr *domain.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("error %v is not a *domain.ValidationError", err)
	}
	out := map[string]string{}
	for _, f := range verr.Fields {
		out[f.Field] = f.Message
	}
	return out
}

// token returns the stored token of remote id of owner.
func (e *oauthEnv) token(t *testing.T, owner domain.UserID, id domain.RemoteID) string {
	t.Helper()
	rs, err := e.svc.Resolve(context.Background(), owner, []domain.RemoteID{id})
	if err != nil {
		t.Fatal(err)
	}
	return rs[id].Rclone.Secrets["token"]
}

func TestCreateWithOAuthGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newOAuthEnv(t, true)
	e.grants.add("g1", e.alice.UserID, "drive.file", "r1")

	in := remotes.Input{Name: "Drive", Type: "drive", Options: map[string]string{"path": "Backups"}, OAuthGrant: "g1"}
	if _, err := e.svc.Create(ctx, e.bob, in); fieldMessages(t, err)["oauth_grant"] == "" {
		t.Errorf("bob used alice's grant: %v", err)
	}
	r, err := e.svc.Create(ctx, e.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"client_id", "client_secret", "token"}; fmt.Sprint(r.SecretKeys) != fmt.Sprint(want) {
		t.Errorf("SecretKeys = %v, want %v", r.SecretKeys, want)
	}
	if got := e.token(t, e.alice.UserID, r.ID); got != `{"access_token":"a","token_type":"Bearer","refresh_token":"r1"}` {
		t.Errorf("token = %q", got)
	}
	if fmt.Sprint(e.grants.forgotten) != "[g1]" {
		t.Errorf("forgotten = %v, want the used grant", e.grants.forgotten)
	}
	if _, err := e.svc.Create(ctx, e.alice, remotes.Input{Name: "Again", Type: "drive", OAuthGrant: "g1"}); fieldMessages(t, err)["oauth_grant"] == "" {
		t.Errorf("a used grant was accepted: %v", err)
	}
}

func TestCreateOAuthErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newOAuthEnv(t, true)
	e.grants.add("g1", e.alice.UserID, "drive.file", "r1")

	// No grant and nothing typed.
	_, err := e.svc.Create(ctx, e.alice, remotes.Input{Name: "Drive", Type: "drive"})
	if msg := fieldMessages(t, err)["oauth_grant"]; msg != "sign in to the account first" {
		t.Errorf("no grant: %q (%v)", msg, err)
	}
	// The scope option differs from the grant's.
	_, err = e.svc.Create(ctx, e.alice, remotes.Input{Name: "Drive", Type: "drive", Options: map[string]string{"scope": "drive"}, OAuthGrant: "g1"})
	if fieldMessages(t, err)["options.scope"] == "" {
		t.Errorf("scope mismatch: %v", err)
	}
	// A grant for a type that does not sign in.
	in := s3Input("S3")
	in.OAuthGrant = "g1"
	if _, err := e.svc.Create(ctx, e.alice, in); fieldMessages(t, err)["oauth_grant"] == "" {
		t.Errorf("s3 with a grant: %v", err)
	}
	if len(e.grants.forgotten) != 0 {
		t.Errorf("a refused create forgot grants %v", e.grants.forgotten)
	}
	// Typed credentials: an API client's own OAuth client.
	typed := remotes.Input{Name: "Own client", Type: "drive", Secrets: map[string]string{
		"client_id": "own.apps.googleusercontent.com", "client_secret": "own-secret", "token": `{"refresh_token":"own"}`,
	}}
	if _, err := e.svc.Create(ctx, e.alice, typed); err != nil {
		t.Errorf("typed credentials: %v", err)
	}
	// A grant overrides typed values.
	typed.Name, typed.OAuthGrant = "Overridden", "g1"
	r, err := e.svc.Create(ctx, e.alice, typed)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.token(t, e.alice.UserID, r.ID); got != `{"access_token":"a","token_type":"Bearer","refresh_token":"r1"}` {
		t.Errorf("token = %q, want the grant's", got)
	}

	// The grants port fails.
	e.grants.err = errors.New("boom")
	if _, err := e.svc.Create(ctx, e.alice, remotes.Input{Name: "Boom", Type: "drive", OAuthGrant: "g2"}); err == nil || errors.Is(err, domain.ErrInvalidArgument) {
		t.Errorf("port failure: %v", err)
	}

	// No grants port.
	none := newOAuthEnv(t, false)
	_, err = none.svc.Create(ctx, none.alice, remotes.Input{Name: "Drive", Type: "drive", OAuthGrant: "g1"})
	if msg := fieldMessages(t, err)["oauth_grant"]; msg != "signing in is not available on this controller" {
		t.Errorf("no port: %q (%v)", msg, err)
	}
}

func TestUpdateWithOAuthGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newOAuthEnv(t, true)
	e.grants.add("g1", e.alice.UserID, "drive.file", "r1")
	r, err := e.svc.Create(ctx, e.alice, remotes.Input{Name: "Drive", Type: "drive", OAuthGrant: "g1"})
	if err != nil {
		t.Fatal(err)
	}

	// Renaming keeps the credentials.
	r, err = e.svc.Update(ctx, e.alice, r.ID, r.Version, remotes.Input{Name: "My Drive", Type: "drive"})
	if err != nil {
		t.Fatal(err)
	}
	// Changing the scope needs a new sign-in.
	_, err = e.svc.Update(ctx, e.alice, r.ID, r.Version, remotes.Input{Name: "My Drive", Options: map[string]string{"scope": "drive"}})
	if msg := fieldMessages(t, err)["options.scope"]; msg != "changing it needs signing in again" {
		t.Errorf("scope change: %q (%v)", msg, err)
	}
	// Reconnecting with the full scope.
	e.grants.add("g2", e.alice.UserID, "drive", "r2")
	r, err = e.svc.Update(ctx, e.alice, r.ID, r.Version, remotes.Input{Name: "My Drive", Options: map[string]string{"scope": "drive"}, OAuthGrant: "g2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.token(t, e.alice.UserID, r.ID); got != `{"access_token":"a","token_type":"Bearer","refresh_token":"r2"}` {
		t.Errorf("token = %q, want the new grant's", got)
	}
	if r.Options["scope"] != "drive" {
		t.Errorf("options = %v", r.Options)
	}
	// The OAuth secrets are required: they cannot be cleared.
	_, err = e.svc.Update(ctx, e.alice, r.ID, r.Version, remotes.Input{Name: "My Drive", Options: map[string]string{"scope": "drive"},
		ClearSecrets: []string{"token"}})
	if fieldMessages(t, err)["clear_secrets[0]"] == "" {
		t.Errorf("clear token: %v", err)
	}
}

func TestDraftWithOAuthGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newOAuthEnv(t, true)
	e.grants.add("g1", e.alice.UserID, "drive.file", "r1")
	out, id, err := e.svc.Draft(ctx, e.alice, domain.RemoteID{}, remotes.Input{Type: "drive", OAuthGrant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	if out[id].Rclone.Secrets["client_id"] != "controller-client.apps.googleusercontent.com" {
		t.Errorf("draft secrets = %v", out[id].Rclone.Secrets)
	}
	if len(e.grants.forgotten) != 0 {
		t.Errorf("a draft forgot grants %v; the remote is not stored yet", e.grants.forgotten)
	}
	if _, _, err := e.svc.Draft(ctx, e.alice, domain.RemoteID{}, remotes.Input{Type: "drive"}); fieldMessages(t, err)["oauth_grant"] == "" {
		t.Errorf("draft without a grant: %v", err)
	}
}

// TestOAuthTypedCredentialsGoTogether: without a grant, typing some of
// the client ID, secret and token needs the others (a token refreshes only
// with its own client), on create and on update.
func TestOAuthTypedCredentialsGoTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newOAuthEnv(t, true)
	e.grants.add("g1", e.alice.UserID, "drive.file", "r1")
	r, err := e.svc.Create(ctx, e.alice, remotes.Input{Name: "Drive", Type: "drive", OAuthGrant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	ownToken := `{"access_token":"a","token_type":"Bearer","refresh_token":"own"}`
	_, err = e.svc.Update(ctx, e.alice, r.ID, r.Version, remotes.Input{Name: "Drive", Secrets: map[string]string{"token": ownToken}})
	msgs := fieldMessages(t, err)
	if msgs["secrets.client_id"] == "" || msgs["secrets.client_secret"] == "" || msgs["secrets.token"] != "" {
		t.Errorf("token alone on update: %v", msgs)
	}
	_, err = e.svc.Create(ctx, e.alice, remotes.Input{Name: "Own", Type: "drive", Secrets: map[string]string{"client_id": "own.apps.googleusercontent.com"}})
	msgs = fieldMessages(t, err)
	if msgs["secrets.client_secret"] == "" || msgs["secrets.token"] == "" || msgs["oauth_grant"] != "" {
		t.Errorf("client ID alone on create: %v", msgs)
	}
	if _, err := e.svc.Update(ctx, e.alice, r.ID, r.Version, remotes.Input{Name: "Drive", Secrets: map[string]string{
		"client_id": "own.apps.googleusercontent.com", "client_secret": "own-secret", "token": ownToken,
	}}); err != nil {
		t.Errorf("all three on update: %v", err)
	}
}

// TestOAuthGrantIsTakenWhileSaving: a grant being saved with one remote
// cannot be saved with another until that save fails and releases it.
func TestOAuthGrantIsTakenWhileSaving(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newOAuthEnv(t, true)
	e.grants.add("g1", e.alice.UserID, "drive.file", "r1")
	// A save that fails validation gives the grant back.
	_, err := e.svc.Create(ctx, e.alice, remotes.Input{Name: "", Type: "drive", OAuthGrant: "g1"})
	if fieldMessages(t, err)["name"] == "" {
		t.Fatalf("no name: %v", err)
	}
	if g := e.grants.grants["g1"]; g.taken {
		t.Fatal("a failed save kept the grant taken")
	}
	// A grant taken by a save under way is refused to another.
	if _, err := e.grants.TakeOAuthGrant(e.alice.UserID, "g1", "drive"); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Create(ctx, e.alice, remotes.Input{Name: "Second", Type: "drive", OAuthGrant: "g1"})
	if fieldMessages(t, err)["oauth_grant"] == "" {
		t.Errorf("taken grant: %v", err)
	}
	// The other save's release does not free a grant it never took.
	if g := e.grants.grants["g1"]; !g.taken {
		t.Error("a refused save released a grant another save holds")
	}
}
