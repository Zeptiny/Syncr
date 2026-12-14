package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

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
		return nil, signInError(ctx, h.errs, procedure, err)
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
			frag.Set("error", signInError(r.Context(), errs, "GET "+SignInCallbackPath, err).Message())
		} else {
			frag.Set("grant", done.GrantID)
			frag.Set("type", done.Type)
		}
		// A relative Location resolves against the URL the browser used.
		w.Header().Set("Location", signInDone+"#"+frag.Encode())
		w.WriteHeader(http.StatusSeeOther)
	}
}

// signInError is toConnect for a failed sign-in, whose message the user
// reads on its own (the sign-in window, the form): for the codes whose
// message is the error's, it keeps only signInMessage, without the
// operation and the error category before it.
func signInError(ctx context.Context, errs errorMapper, procedure string, err error) *connect.Error {
	var cerr *connect.Error
	if !errors.As(errs.toConnect(ctx, procedure, "sign-in", err), &cerr) {
		return connect.NewError(connect.CodeInternal, errors.New("the sign-in failed"))
	}
	switch cerr.Code() {
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition, connect.CodeUnavailable:
		clean := connect.NewError(cerr.Code(), errors.New(signInMessage(err)))
		for _, d := range cerr.Details() {
			clean.AddDetail(d)
		}
		return clean
	}
	return cerr
}

// signInMessage is err's message for the user, as a sentence: a
// validation error's field messages, or the text after the domain error
// it wraps ("complete sign-in: failed precondition: the account did not
// grant access…" becomes "The account did not grant access…").
func signInMessage(err error) string {
	msg := err.Error()
	var verr *domain.ValidationError
	if errors.As(err, &verr) {
		parts := make([]string, 0, len(verr.Fields))
		for _, f := range verr.Fields {
			m := f.Message
			if f.Field == "callback_url" {
				m = "this " + m
			}
			parts = append(parts, m)
		}
		msg = strings.Join(parts, "; ")
	} else {
		for _, sentinel := range []error{domain.ErrFailedPrecondition, domain.ErrUnavailable, domain.ErrInvalidArgument} {
			if prefix := sentinel.Error() + ": "; errors.Is(err, sentinel) {
				if i := strings.Index(msg, prefix); i >= 0 {
					msg = msg[i+len(prefix):]
					break
				}
			}
		}
	}
	if msg == "" {
		return "The sign-in failed."
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}
