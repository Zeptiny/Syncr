package users_test

import (
	"crypto/rand"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/app/users"
	"github.com/Zeptiny/Syncr/internal/domain"
)

func (e *env) recovery() users.Recovery {
	return users.Recovery{Users: e.store, Sessions: e.store, Hasher: e.hasher, Clock: e.clock, Random: rand.Reader}
}

// TestRecoverTheOnlyAdministrator: without a name or a password, the only
// administrator gets a random password that signs in, the old one stops
// working and their sessions end; nobody else's do.
func TestRecoverTheOnlyAdministrator(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.addUser("ada", domain.RoleAdmin)
	e.addUser("bob", domain.RoleUser)
	adas, bobs := e.login("ada"), e.login("bob")

	e.clock.Advance(time.Hour)
	u, password, err := e.recovery().ResetPassword(e.ctx(), "", "")
	if err != nil || u.ID != admin.ID {
		t.Fatalf("ResetPassword = (%+v, %v), want ada", u, err)
	}
	if !regexp.MustCompile(`^([A-Z2-7]{5}-){3}[A-Z2-7]{5}$`).MatchString(password) {
		t.Errorf("password %q is not four groups of five characters", password)
	}
	login := func(password string) error {
		_, _, err := e.svc.Login(e.ctx(), users.LoginParams{Username: "ada", Password: password, ClientIP: testIP, UserAgent: testAgent})
		return err
	}
	if err := login(password); err != nil {
		t.Errorf("the new password does not sign in: %v", err)
	}
	wantErr(t, "the old password", login(goodPass), domain.ErrUnauthenticated)
	if e.sessionValid(adas) {
		t.Error("a session from before the reset is still valid")
	}
	if !e.sessionValid(bobs) {
		t.Error("another user's session ended")
	}
	if got := e.get(admin.ID); !got.PasswordChangedAt.Equal(e.clock.Now()) {
		t.Errorf("stored user = %+v", got)
	}
}

func TestRecoverANamedUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.addUser("ada", domain.RoleAdmin)
	e.addUser("eve", domain.RoleAdmin)
	bob := e.addUser("bob", domain.RoleUser)

	if u, set, err := e.recovery().ResetPassword(e.ctx(), " Bob ", otherPass); err != nil || u.ID != bob.ID || set != otherPass {
		t.Errorf("ResetPassword(bob) = (%+v, %v)", u, err)
	}
	if ok, _, err := e.hasher.Verify(e.ctx(), otherPass, e.get(bob.ID).PasswordHash); err != nil || !ok {
		t.Errorf("the chosen password is not stored: %v, %v", ok, err)
	}

	before := e.get(bob.ID)
	_, _, err := e.recovery().ResetPassword(e.ctx(), "bob", "too short")
	wantFields(t, "a short password", err, "password")
	if strings.Contains(err.Error(), "too short") {
		t.Errorf("the error names the password: %v", err)
	}
	if after := e.get(bob.ID); after.Version != before.Version {
		t.Error("a refused password changed the user")
	}

	// It cannot guess between two administrators, and names them.
	for name, want := range map[string]error{"": domain.ErrFailedPrecondition, "nobody": domain.ErrNotFound} {
		_, _, err := e.recovery().ResetPassword(e.ctx(), name, "")
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "the active administrators are: ada, eve") {
			t.Errorf("ResetPassword(%q) = %v, want %v and the administrators' names", name, err, want)
		}
	}
}

func TestRecoverWithoutUsers(t *testing.T) {
	t.Parallel()
	_, _, err := newEnv(t).recovery().ResetPassword(t.Context(), "", "")
	if !errors.Is(err, domain.ErrFailedPrecondition) || !strings.Contains(err.Error(), "finish the first-run setup") {
		t.Errorf("ResetPassword without users = %v", err)
	}
}
