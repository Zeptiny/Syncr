package backend_test

import (
	"strings"
	"testing"

	"github.com/Zeptiny/Syncr/internal/backend"
)

// oauthType is a stub that signs in with OAuth.
type oauthType struct {
	stubType
	oauth backend.OAuth
}

func (o oauthType) OAuth() backend.OAuth { return o.oauth }

func oauthStub(edit func(*backend.OAuth, []backend.Field)) oauthType {
	fields := []backend.Field{
		{Name: "client_id", Label: "Client ID", Kind: backend.KindString, Secret: true, Required: true},
		{Name: "client_secret", Label: "Client secret", Kind: backend.KindString, Secret: true, Required: true},
		{Name: "token", Label: "Token", Kind: backend.KindString, Secret: true, Required: true},
		{Name: "scope", Label: "Scope", Kind: backend.KindEnum, Default: "a",
			Choices: []backend.Choice{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}},
	}
	o := backend.OAuth{
		Provider: backend.ProviderGoogle, ClientIDField: "client_id", ClientSecretField: "client_secret", TokenField: "token",
		ScopeField: "scope", Scopes: map[string][]string{"a": {"https://a"}, "b": {"https://b"}},
	}
	if edit != nil {
		edit(&o, fields)
	}
	return oauthType{stubType: stub("oauthstub", "OAuth stub", fields...), oauth: o}
}

func TestCheckDescriptorOAuth(t *testing.T) {
	t.Parallel()
	if err := backend.CheckDescriptor(oauthStub(nil)); err != nil {
		t.Fatalf("CheckDescriptor = %v, want nil", err)
	}
	for name, tc := range map[string]struct {
		edit func(*backend.OAuth, []backend.Field)
		want string
	}{
		"unknown provider":      {func(o *backend.OAuth, _ []backend.Field) { o.Provider = "other" }, "unknown provider"},
		"missing field":         {func(o *backend.OAuth, _ []backend.Field) { o.TokenField = "nope" }, `no field "nope"`},
		"field named twice":     {func(o *backend.OAuth, _ []backend.Field) { o.TokenField = "client_id" }, "named twice"},
		"not secret":            {func(_ *backend.OAuth, f []backend.Field) { f[2].Secret = false }, "required secret string"},
		"not required":          {func(_ *backend.OAuth, f []backend.Field) { f[0].Required = false }, "required secret string"},
		"obscured":              {func(_ *backend.OAuth, f []backend.Field) { f[1].Obscure = true }, "required secret string"},
		"no scope field":        {func(o *backend.OAuth, _ []backend.Field) { o.ScopeField = "nope" }, "no scope field"},
		"scope is no enum":      {func(o *backend.OAuth, _ []backend.Field) { o.ScopeField = "token" }, "must be an enum option"},
		"scope without default": {func(_ *backend.OAuth, f []backend.Field) { f[3].Default = "" }, "with a default"},
		"choices differ":        {func(o *backend.OAuth, _ []backend.Field) { delete(o.Scopes, "b") }, "keys of Scopes"},
		"empty scopes":          {func(o *backend.OAuth, _ []backend.Field) { o.Scopes["a"] = nil }, "one or more scopes"},
		"scope with a space":    {func(o *backend.OAuth, _ []backend.Field) { o.Scopes["a"] = []string{"x y"} }, "one or more scopes"},
	} {
		err := backend.CheckDescriptor(oauthStub(tc.edit))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: CheckDescriptor = %v, want an error containing %q", name, err, tc.want)
		}
	}
}

func TestOAuthScope(t *testing.T) {
	t.Parallel()
	typ := oauthStub(nil)
	o, ok := backend.OAuthOf(typ)
	if !ok {
		t.Fatal("OAuthOf = false")
	}
	if got := o.Scope(typ.Fields(), map[string]string{}); got != "a" {
		t.Errorf("Scope = %q, want the default", got)
	}
	if got := o.Scope(typ.Fields(), map[string]string{"scope": "b"}); got != "b" {
		t.Errorf("Scope = %q, want b", got)
	}
	if _, ok := backend.OAuthOf(stub("plain", "Plain")); ok {
		t.Error("OAuthOf(plain) = true")
	}
}
