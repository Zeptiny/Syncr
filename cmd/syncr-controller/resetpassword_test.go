package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/adapters/memstore"
	"github.com/Zeptiny/Syncr/internal/app/users"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/platform/clock"
)

type plainHasher struct{}

func (plainHasher) Hash(_ context.Context, password string) (string, error) {
	return "hash of " + password, nil
}

func (plainHasher) Verify(_ context.Context, password, encoded string) (ok, needsRehash bool, err error) {
	return encoded == "hash of "+password, false, nil
}

func TestResetPasswordNeedsTheDatabase(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"no database":     {nil, nil, "database.url (SYNCR_DATABASE_URL) is not set"},
		"in-memory store": {nil, map[string]string{"SYNCR_DEV_MEMORY_STORE": "true"}, "dev.memory_store is on"},
		"missing config":  {[]string{"-config", "/does/not/exist.yaml"}, nil, "/does/not/exist.yaml"},
	} {
		err := run(t.Context(), append([]string{"reset-password"}, tt.args...), io.Discard, io.Discard, envOf(tt.env), nil)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, tt.want)
		}
	}
	for _, args := range [][]string{{"-bogus"}, {"admin"}} {
		if err := run(t.Context(), append([]string{"reset-password"}, args...), io.Discard, io.Discard, envOf(nil), nil); !errors.Is(err, errUsage) {
			t.Errorf("reset-password %q = %v, want a usage error", args, err)
		}
	}
	var help bytes.Buffer
	if err := run(t.Context(), []string{"-h"}, io.Discard, &help, envOf(nil), nil); err != nil || !strings.Contains(help.String(), "syncr-controller reset-password [flags]") {
		t.Errorf("-h = %v, %q; want it to name reset-password", err, help.String())
	}
}

func TestRecoverUserSaysWhatHappened(t *testing.T) {
	t.Parallel()
	st, now := memstore.New(), time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, u := range []users.User{
		{Username: "ada", Role: domain.RoleAdmin},
		{Username: "bob", Role: domain.RoleUser, DisabledAt: now},
	} {
		u.ID, u.Version, u.PasswordHash, u.CreatedAt, u.UpdatedAt = domain.NewUserID(), 1, "x", now, now
		if err := st.CreateUser(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	r := users.Recovery{Users: st, Sessions: st, Hasher: plainHasher{}, Clock: clock.System{}, Random: rand.Reader}

	var out bytes.Buffer
	if err := recoverUser(t.Context(), r, "", "", &out); err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(out.String(), "New password: ")
	password, _, _ := strings.Cut(rest, "\n")
	ada, err := st.GetUserByUsername(t.Context(), "ada")
	if err != nil || !ok || ada.PasswordHash != "hash of "+password || !strings.Contains(out.String(), `administrator "ada"`) {
		t.Errorf("output %q does not give the stored password (%v)", out.String(), err)
	}

	// A password the operator chose is not printed back.
	out.Reset()
	if err := recoverUser(t.Context(), r, "bob", "chosen by the operator", &out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "chosen by") || !strings.Contains(s, "The account is disabled") {
		t.Errorf("output = %q", s)
	}
}

func TestReadPassword(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"secret words\n": "secret words", "secret\r\nmore\n": "secret", " spaces count ": " spaces count "} {
		if got, err := readPassword(strings.NewReader(in)); err != nil || got != want {
			t.Errorf("readPassword(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "\n"} {
		if _, err := readPassword(strings.NewReader(in)); err == nil {
			t.Errorf("readPassword(%q) succeeded", in)
		}
	}
}
