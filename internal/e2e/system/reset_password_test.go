//go:build integration

package system

import (
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/gen/go/syncr/v1/syncrv1connect"
)

// TestResetPasswordBesideTheController: the only administrator forgot the
// password. "syncr-controller reset-password", with the running
// controller's own configuration, prints a new one that signs in at once;
// the old password and the open session stop working.
func TestResetPasswordBesideTheController(t *testing.T) {
	requirements(t)
	bin, _ := binaries(t)
	c := newController(t, bin)
	auth := syncrv1connect.NewAuthServiceClient(http.DefaultClient, c.base)
	login := func(password string) error {
		req := connect.NewRequest(&syncrv1.LoginRequest{Username: "admin", Password: password})
		req.Header().Set(csrfHeader, "1")
		_, err := auth.Login(t.Context(), req)
		return err
	}

	cmd := exec.CommandContext(t.Context(), bin, "reset-password")
	cmd.Env = c.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reset-password: %v\n%s", err, out)
	}
	_, rest, ok := strings.Cut(string(out), "New password: ")
	password, _, _ := strings.Cut(rest, "\n")
	if !ok || !strings.Contains(string(out), `administrator "admin"`) {
		t.Fatalf("output = %q", out)
	}
	if err := login(password); err != nil {
		t.Errorf("the new password does not sign in: %v", err)
	}
	if err := login("e2e-admin-password"); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("the old password = %v, want Unauthenticated", err)
	}
	if _, err := syncrv1connect.NewAuthServiceClient(c.session, c.base).ListAPITokens(t.Context(), connect.NewRequest(&syncrv1.ListAPITokensRequest{})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("the session from before the reset = %v, want Unauthenticated", err)
	}
	if c.proc.exited() {
		t.Error("the controller stopped")
	}
}
