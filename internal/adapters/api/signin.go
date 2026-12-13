package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/gen/go/syncr/v1/syncrv1connect"
	"github.com/Zeptiny/Syncr/internal/app/oauth"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// SignInService is the remote sign-in use case (*oauth.Service): signing
// in to an account provider for a backend type whose descriptor declares
// it (backend.OAuther), such as Google Drive.
type SignInService interface {
	// Available reports whether signing in for backend type typ is
	// configured on this controller.
	Available(typ string) bool
	Start(ctx context.Context, actor domain.Actor, typ, scope string) (oauth.Started, error)
	// Complete finishes a sign-in from the provider's redirect; the grant
	// is bound to the user who started it.
	Complete(ctx context.Context, state, code, providerError string) (oauth.Completed, error)
	// CompleteURL finishes one of actor's sign-ins from the redirect URL
	// pasted by the user (when the browser could not reach the controller).
	CompleteURL(ctx context.Context, actor domain.Actor, callbackURL string) (oauth.Completed, error)
}

// SignInCallbackPath is where the account provider sends the browser back
// after a sign-in (the redirect URL registered with the provider is the
// controller's public URL followed by it).
const SignInCallbackPath = "/oauth/callback"

// signInDone is the web UI page the callback redirects to, relative to the
// callback (so /oauth/done, also behind a reverse proxy that mounts the
// controller under a prefix). It reads the outcome from the URL fragment
// (never sent to a server or in a Referer), hands it to the remote form
// that opened the sign-in window and closes.
const signInDone = "done"

// StartRemoteSignIn starts signing in to the account of a backend type
// (Backend.sign_in), returning the URL to open in the browser.
func (h *remoteHandler) StartRemoteSignIn(ctx context.Context, req *connect.Request[syncrv1.StartRemoteSignInRequest]) (*connect.Response[syncrv1.StartRemoteSignInResponse], error) {
	const procedure = syncrv1connect.RemoteServiceStartRemoteSignInProcedure
	if h.signIn == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("signing in is not available on this controller"))
	}
	if req.Msg.GetBackendType() == "" {
		return nil, invalidField("backend_type", "is required")
	}
	actor, _ := ActorFrom(ctx)
	started, err := h.signIn.Start(ctx, actor, req.Msg.GetBackendType(), req.Msg.GetScope())
	if err != nil {
		return nil, h.errs.toConnect(ctx, procedure, "sign-in", err)
	}
	return connect.NewResponse(&syncrv1.StartRemoteSignInResponse{
		AuthorizationUrl: started.URL,
		State:            started.State,
		RedirectUrl:      started.RedirectURL,
	}), nil
}

// CompleteRemoteSignIn finishes one of the caller's sign-ins from the
// redirect URL they pasted, returning the grant to send in RemoteInput.
func (h *remoteHandler) CompleteRemoteSignIn(ctx context.Context, req *connect.Request[syncrv1.CompleteRemoteSignInRequest]) (*connect.Response[syncrv1.CompleteRemoteSignInResponse], error) {
	const procedure = syncrv1connect.RemoteServiceCompleteRemoteSignInProcedure
	if h.signIn == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("signing in is not available on this controller"))
	}
	if req.Msg.GetCallbackUrl() == "" {
		return nil, invalidField("callback_url", "is required")
	}
	actor, _ := ActorFrom(ctx)
	done, err := h.signIn.CompleteURL(ctx, actor, req.Msg.GetCallbackUrl())
	if err != nil {
		return nil, h.errs.toConnect(ctx, procedure, "sign-in", err)
	}
	return connect.NewResponse(&syncrv1.CompleteRemoteSignInResponse{OauthGrant: done.GrantID, State: done.State}), nil
}

// signInCallback serves GET SignInCallbackPath: the account provider's
// redirect after a sign-in. It needs no session (the state names the user
// who started the sign-in, and only that user can redeem the grant) and
// redirects to the web UI's signInDone page with the grant, or the error
// message, in the URL fragment.
func signInCallback(signIn SignInService, errs errorMapper) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The request URL holds the authorization code: never cache it, and
		// keep it out of the Referer of what follows.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		q := r.URL.Query()
		state := q.Get("state")
		frag := url.Values{}
		frag.Set("state", state)
		done, err := signIn.Complete(r.Context(), state, q.Get("code"), q.Get("error"))
		if err != nil {
			msg := "the sign-in failed"
			var cerr *connect.Error
			if errors.As(errs.toConnect(r.Context(), "GET "+SignInCallbackPath, "sign-in", err), &cerr) {
				msg = cerr.Message()
			}
			frag.Set("error", msg)
		} else {
			frag.Set("grant", done.GrantID)
			frag.Set("type", done.Type)
		}
		// A relative Location resolves against the URL the browser used.
		w.Header().Set("Location", signInDone+"#"+frag.Encode())
		w.WriteHeader(http.StatusSeeOther)
	}
}
