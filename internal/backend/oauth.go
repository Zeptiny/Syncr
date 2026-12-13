package backend

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ProviderGoogle is the OAuth provider of Google accounts (OAuth.Provider).
const ProviderGoogle = "google"

// OAuther is implemented by the types whose credentials come from signing
// in to an account with OAuth 2.0 instead of being typed into the form
// (Google Drive). The sign-in itself is internal/app/oauth's: it sends the
// user to the provider with the controller's OAuth client and turns the
// answer into a grant, which the remotes use cases copy into the remote's
// secret fields named here. The form shows those fields only under its
// advanced options: an API client or a user with their own OAuth client
// may type all three instead of signing in (the remotes use cases refuse
// some without the others), and a grant replaces typed values.
type OAuther interface {
	OAuth() OAuth
}

// OAuth describes how a type's credentials come from a sign-in.
type OAuth struct {
	// Provider is the account provider whose OAuth client signs in
	// (ProviderGoogle).
	Provider string
	// ClientIDField, ClientSecretField and TokenField are secret string
	// fields of the type: they get the controller's client ID and secret
	// and the token of the sign-in (JSON, golang.org/x/oauth2's Token
	// form, as rclone stores it).
	ClientIDField, ClientSecretField, TokenField string
	// ScopeField is an enum option field whose choices are the keys of
	// Scopes: the access the sign-in asks for. Changing it needs a new
	// sign-in.
	ScopeField string
	// Scopes are the provider's scopes for each choice of ScopeField.
	Scopes map[string][]string
}

// OAuthOf returns t's OAuth description, if it signs in with OAuth.
func OAuthOf(t Type) (OAuth, bool) {
	o, ok := t.(OAuther)
	if !ok {
		return OAuth{}, false
	}
	return o.OAuth(), true
}

// SecretFields are the secret fields a sign-in sets, in a fixed order.
func (o OAuth) SecretFields() []string {
	return []string{o.ClientIDField, o.ClientSecretField, o.TokenField}
}

// Scope returns the scope choice of options: the value of ScopeField, or
// the field's default in fields when it is empty.
func (o OAuth) Scope(fields []Field, options map[string]string) string {
	if v := options[o.ScopeField]; v != "" {
		return v
	}
	for _, f := range fields {
		if f.Name == o.ScopeField {
			return f.Default
		}
	}
	return ""
}

// checkOAuth checks t's OAuth description against its fields
// (CheckDescriptor).
func checkOAuth(t Type, o OAuth) error {
	fields := map[string]Field{}
	for _, f := range t.Fields() {
		fields[f.Name] = f
	}
	var errs []error
	if o.Provider != ProviderGoogle {
		errs = append(errs, fmt.Errorf("oauth: unknown provider %q", o.Provider))
	}
	seen := map[string]bool{}
	for _, name := range o.SecretFields() {
		f, ok := fields[name]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("oauth: no field %q", name))
			continue
		case seen[name]:
			errs = append(errs, fmt.Errorf("oauth: field %q named twice", name))
		case f.Kind != KindString || !f.Secret || !f.Required || f.Obscure || f.Fixed || f.Advanced:
			errs = append(errs, fmt.Errorf("oauth: field %q must be a required secret string, not obscured, fixed or advanced", name))
		}
		seen[name] = true
	}
	scope, ok := fields[o.ScopeField]
	switch {
	case !ok:
		errs = append(errs, fmt.Errorf("oauth: no scope field %q", o.ScopeField))
	case scope.Kind != KindEnum || scope.Secret || scope.Fixed || scope.Default == "":
		errs = append(errs, fmt.Errorf("oauth: scope field %q must be an enum option with a default, not fixed", o.ScopeField))
	default:
		choices := make([]string, 0, len(scope.Choices))
		for _, c := range scope.Choices {
			choices = append(choices, c.Value)
		}
		if !slices.Equal(slices.Sorted(slices.Values(choices)), slices.Sorted(maps.Keys(o.Scopes))) {
			errs = append(errs, fmt.Errorf("oauth: the choices of %q must be the keys of Scopes", o.ScopeField))
		}
	}
	for choice, scopes := range o.Scopes {
		if len(scopes) == 0 || slices.ContainsFunc(scopes, func(s string) bool { return s == "" || strings.ContainsAny(s, " \t\r\n") }) {
			errs = append(errs, fmt.Errorf("oauth: scope choice %q needs one or more scopes without spaces", choice))
		}
	}
	return errors.Join(errs...)
}
