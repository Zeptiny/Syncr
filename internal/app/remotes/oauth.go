package remotes

import (
	"errors"
	"maps"

	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// Field errors of signing in (Input.OAuthGrant).
const (
	// notOAuthMessage: a grant for a type that does not sign in.
	notOAuthMessage = "is only used by remotes that sign in to an account"
	// signInMessage: a new remote of a type that signs in, without a
	// grant or typed credentials.
	signInMessage = "sign in to the account first"
	// grantGoneMessage: an unknown, expired, used or foreign grant.
	grantGoneMessage = "the sign-in has expired or was already used: sign in again"
	// noGrantsMessage: the service has no OAuthGrants.
	noGrantsMessage = "signing in is not available on this controller"
	// scopeGrantMessage: the scope option differs from the grant's.
	scopeGrantMessage = "differs from the access granted when signing in: sign in again"
	// scopeChangeMessage: the scope option changed without a new
	// sign-in.
	scopeChangeMessage = "changing it needs signing in again"
	// mixedClientMessage: some but not all of an OAuth client's ID,
	// secret and token were typed.
	mixedClientMessage = "is needed with the other OAuth credentials you entered (the client ID, secret and token come from one client)"
)

// applyOAuth applies in.OAuthGrant for a remote of typ of owner (problems
// are added to v), with stored the stored options of the remote being
// updated (nil for a new one): for a type that signs in (backend.OAuther),
// the grant's secrets replace those of the type's OAuth secret fields in
// in.Secrets (a copy), and its scope must be the scope option's. A new
// remote needs a grant unless every OAuth secret is typed (an API client's
// own OAuth client); an update without a grant or a newly typed token
// keeps the stored scope. It returns the grant's ID when one was applied,
// to forget once stored. With take it reserves the grant
// (TakeOAuthGrant): the caller releases it (releaseGrant) unless stored.
// Without a grant, typing any of the OAuth secrets needs all of them
// (one client's ID, secret and token), also on an update: a token only
// refreshes with the client it came from. Only the grants port's unexpected
// errors are returned.
func (s *Service) applyOAuth(v *domain.Validation, owner domain.UserID, typ backend.Type, in *Input, stored map[string]string, take bool) (string, error) {
	o, ok := backend.OAuthOf(typ)
	if !ok {
		if in.OAuthGrant != "" {
			v.Add("oauth_grant", notOAuthMessage)
		}
		return "", nil
	}
	fields := typ.Fields()
	scope := o.Scope(fields, in.Options)
	if in.OAuthGrant == "" {
		typed := in.Secrets[o.TokenField] != ""
		client := in.Secrets[o.ClientIDField] != "" || in.Secrets[o.ClientSecretField] != ""
		switch {
		case stored == nil && !typed && !client:
			v.Add("oauth_grant", signInMessage)
		case stored != nil && !typed && scope != o.Scope(fields, stored):
			v.Add("options."+o.ScopeField, scopeChangeMessage)
		}
		// A token refreshes only with the client it came from, so the
		// three are typed together.
		if typed || client {
			for _, name := range o.SecretFields() {
				if in.Secrets[name] == "" {
					v.Add("secrets."+name, mixedClientMessage)
				}
			}
		}
		return "", nil
	}
	if s.oauth == nil {
		v.Add("oauth_grant", noGrantsMessage)
		return "", nil
	}
	get := s.oauth.OAuthGrant
	if take {
		get = s.oauth.TakeOAuthGrant
	}
	g, err := get(owner, in.OAuthGrant, typ.ID())
	switch {
	case errors.Is(err, domain.ErrFailedPrecondition), errors.Is(err, domain.ErrNotFound):
		v.Add("oauth_grant", grantGoneMessage)
		return "", nil
	case err != nil:
		return "", err
	}
	if g.Scope != scope {
		v.Add("options."+o.ScopeField, scopeGrantMessage)
	}
	secrets := maps.Clone(in.Secrets)
	if secrets == nil {
		secrets = map[string]string{}
	}
	for _, name := range o.SecretFields() {
		secrets[name] = g.Secrets[name]
	}
	in.Secrets = secrets
	return in.OAuthGrant, nil
}

// releaseGrant gives back grant id (when not empty) after applyOAuth took
// it; after forgetGrant it does nothing.
func (s *Service) releaseGrant(id string) {
	if id != "" && s.oauth != nil {
		s.oauth.ReleaseOAuthGrant(id)
	}
}

// forgetGrant drops grant id (when not empty) after a remote stored it.
func (s *Service) forgetGrant(id string) {
	if id != "" && s.oauth != nil {
		s.oauth.ForgetOAuthGrant(id)
	}
}
