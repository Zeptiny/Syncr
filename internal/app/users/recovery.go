package users

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Zeptiny/Syncr/internal/domain"
)

// Recovery resets a password without signing in, for whoever operates the
// controller: the only administrator who forgot theirs has nobody to ask
// (Service.ResetPassword needs an administrator). Access to the database is
// the authorization, so nothing in the API may offer it. It works beside a
// running controller, which reads the user on every request.
type Recovery struct {
	Users    Repository
	Sessions SessionRepository
	Hasher   PasswordHasher
	Clock    Clock
	Random   io.Reader
}

// ResetPassword sets the password of a user and ends their sessions; their
// API tokens keep working. An empty username means the active administrator
// when there is exactly one. An empty password is replaced by a random one
// of 100 bits. It returns the user and the password that was set.
//
// Errors wrap ErrFailedPrecondition when there is no user yet or several
// administrators to choose from, ErrNotFound for an unknown username, and
// ErrInvalidArgument for a password outside the length limits. They name the
// administrators, never the password.
func (r Recovery) ResetPassword(ctx context.Context, username, password string) (User, string, error) {
	const op = "reset password"
	u, err := r.find(ctx, strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		return User{}, "", fmt.Errorf("%s: %w", op, err)
	}
	if password == "" {
		if password, err = randomCode(r.Random); err != nil {
			return User{}, "", fmt.Errorf("%s: %w", op, err)
		}
	}
	var v domain.Validation
	checkPassword(&v, "password", password)
	if err := v.Err(); err != nil {
		return User{}, "", fmt.Errorf("%s: %w", op, err)
	}
	hash, err := r.Hasher.Hash(ctx, password)
	if err != nil {
		return User{}, "", fmt.Errorf("%s: %w", op, err)
	}
	now := r.Clock.Now()
	stored, err := modify(ctx, r.Users, u.ID, func(u User) (User, error) {
		u.PasswordHash, u.PasswordChangedAt, u.UpdatedAt = hash, now, now
		return u, nil
	})
	if err != nil {
		return User{}, "", fmt.Errorf("%s of user %q: %w", op, u.Username, err)
	}
	if _, err := r.Sessions.DeleteUserSessions(ctx, u.ID, nil); err != nil {
		return User{}, "", fmt.Errorf("%s of user %q: the new password is stored, but the user's sessions could not be ended: %w", op, u.Username, err)
	}
	return stored, password, nil
}

// find returns the user named username, or the only active administrator.
func (r Recovery) find(ctx context.Context, username string) (User, error) {
	if username != "" {
		u, err := r.Users.GetUserByUsername(ctx, username)
		if err == nil || !errors.Is(err, domain.ErrNotFound) {
			return u, err
		}
	}
	all, err := r.Users.ListUsers(ctx)
	if err != nil {
		return User{}, err
	}
	var admins []User
	var names []string
	for _, u := range all {
		if u.Role == domain.RoleAdmin && !u.Disabled() {
			admins, names = append(admins, u), append(names, u.Username)
		}
	}
	known := "the active administrators are: " + cmp.Or(strings.Join(names, ", "), "none")
	switch {
	case len(all) == 0:
		return User{}, fmt.Errorf("%w: there is no user yet: finish the first-run setup in the web UI", domain.ErrFailedPrecondition)
	case username != "":
		return User{}, fmt.Errorf("%w: no user %q; %s", domain.ErrNotFound, username, known)
	case len(admins) != 1:
		return User{}, fmt.Errorf("%w: name the user; %s", domain.ErrFailedPrecondition, known)
	}
	return admins[0], nil
}
