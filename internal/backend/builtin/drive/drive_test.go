package drive_test

import (
	"strings"
	"testing"

	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/backend/backendtest"
	"github.com/Zeptiny/Syncr/internal/backend/builtin/drive"
)

var _ backendtest.SentinelSecreter = drive.Type{}

func TestContract(t *testing.T) {
	t.Parallel()
	backendtest.Run(t, drive.Type{})
}

func TestCapabilities(t *testing.T) {
	t.Parallel()
	want := backend.Capabilities{UnionMember: true, ResticRepository: true}
	if got := (drive.Type{}).Capabilities(); got != want {
		t.Errorf("Capabilities = %+v, want %+v", got, want)
	}
}

func secrets(tok string) map[string]string {
	return map[string]string{
		"client_id":     "1234-secret-client.apps.googleusercontent.com",
		"client_secret": "GOCSPX-secret-client-secret",
		"token":         tok,
	}
}

func TestOAuth(t *testing.T) {
	t.Parallel()
	o, ok := backend.OAuthOf(drive.Type{})
	if !ok {
		t.Fatal("drive does not sign in with OAuth")
	}
	if o.Provider != backend.ProviderGoogle {
		t.Errorf("Provider = %q", o.Provider)
	}
	fields := (drive.Type{}).Fields()
	if got := o.Scope(fields, nil); got != drive.ScopeFile {
		t.Errorf("default scope = %q, want %q", got, drive.ScopeFile)
	}
	if got := o.Scope(fields, map[string]string{"scope": drive.ScopeFull}); got != drive.ScopeFull {
		t.Errorf("scope = %q, want %q", got, drive.ScopeFull)
	}
	if got := o.Scopes[drive.ScopeFile]; len(got) != 1 || got[0] != "https://www.googleapis.com/auth/drive.file" {
		t.Errorf("drive.file scopes = %q", got)
	}
}

func TestValidateTokenNamesNoSecret(t *testing.T) {
	t.Parallel()
	const refresh = "1//0secret-refresh-token-material"
	for name, tok := range map[string]string{
		"not JSON":         refresh,
		"no refresh token": `{"access_token":"ya29.secret-access-token-material"}`,
		"repeated":         `{"refresh_token":"` + refresh + `","REFRESH_TOKEN":"` + refresh + `"}`,
		"trailing data":    `{"refresh_token":"` + refresh + `"} x`,
	} {
		err := drive.Type{}.Validate(backend.Config{Secrets: secrets(tok)})
		if err == nil {
			t.Errorf("%s: Validate = nil, want an error", name)
			continue
		}
		for _, part := range []string{refresh, "ya29.secret-access-token-material", "secret-client"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("%s: the error %q contains a secret", name, err)
			}
		}
	}
}

func TestToRclone(t *testing.T) {
	t.Parallel()
	tok := `{ "refresh_token": "1//r",  "access_token": "a" } `
	cfg := backend.Config{Options: map[string]string{"path": "/Backups/syncr/"}, Secrets: secrets(tok)}
	if err := (drive.Type{}).Validate(cfg); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	r, err := drive.Type{}.ToRclone(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Backend != "drive" || r.Root != "Backups/syncr" {
		t.Errorf("Backend, Root = %q, %q", r.Backend, r.Root)
	}
	if got, want := r.Secrets["token"], `{"refresh_token":"1//r","access_token":"a"}`; got != want {
		t.Errorf("token = %q, want %q", got, want)
	}
	if _, ok := r.Options["path"]; ok {
		t.Errorf("path is passed to rclone: %v", r.Options)
	}
	if got := r.Secrets["client_id"]; got != secrets("")["client_id"] {
		t.Errorf("client_id = %q", got)
	}
}
