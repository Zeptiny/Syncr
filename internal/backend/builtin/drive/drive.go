// Package drive is the backend descriptor of Google Drive (rclone backend
// "drive"), signed in with a Google account through the controller's own
// OAuth client (backend.OAuther; see docs/adr/0027-oauth-remotes.md).
//
// The client ID, the client secret and the token are secret fields that
// the sign-in sets (internal/app/oauth); someone with their own OAuth
// client may type all three instead (the form keeps them under its
// advanced options). They are required because rclone
// without them signs in with its own shared client, interactively, which a
// worker cannot do; the worker refuses such a remote too. The token must
// hold a refresh token: the access token in it expires within an hour, and
// rclone gets a new one from Google with the refresh token when a job
// starts.
//
// The scope is "drive.file" by default: Syncr sees only the files and
// folders it created (or the user opened with it), which Google lets an
// unverified OAuth client ask for. "drive" sees every file, which needs
// Google's verification of a client that more than 100 people use.
package drive

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/Zeptiny/Syncr/internal/backend"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// Type is the Google Drive backend type.
type Type struct{}

var (
	_ backend.Exampler        = Type{}
	_ backend.InvalidExampler = Type{}
	_ backend.OAuther         = Type{}
)

// Field names.
const (
	clientIDField     = "client_id"
	clientSecretField = "client_secret"
	tokenField        = "token"
	scopeField        = "scope"
)

// Scope choices (the rclone scope names).
const (
	ScopeFile = "drive.file"
	ScopeFull = "drive"
)

// ID implements backend.Type.
func (Type) ID() string { return "drive" }

// Label implements backend.Type.
func (Type) Label() string { return "Google Drive" }

// Description implements backend.Type.
func (Type) Description() string {
	return "A Google Drive, signed in with a Google account."
}

// Fields implements backend.Type.
func (Type) Fields() []backend.Field {
	return []backend.Field{
		{Name: clientIDField, Label: "OAuth client ID", Kind: backend.KindString, Secret: true, Required: true,
			Help: "Set when you sign in (the controller's OAuth client). To use your own client instead, enter its ID here."},
		{Name: clientSecretField, Label: "OAuth client secret", Kind: backend.KindString, Secret: true, Required: true,
			Help: "Set when you sign in. With your own client, enter its secret here."},
		{Name: tokenField, Label: "OAuth token (JSON)", Kind: backend.KindString, Secret: true, Required: true,
			Help: "Set when you sign in with the Google account whose Drive this remote uses. With your own client, " +
				`paste the token that "rclone authorize drive <client ID> <client secret>" prints (the JSON object).`},
		{Name: scopeField, Label: "Access", Kind: backend.KindEnum, Default: ScopeFile,
			Help: "What Syncr may see in the Drive. Changing it needs signing in again.",
			Choices: []backend.Choice{
				{Value: ScopeFile, Label: "Only the files and folders Syncr creates (recommended)"},
				{Value: ScopeFull, Label: "Every file in the Drive"},
			}},
		{Name: "path", Label: "Folder", Kind: backend.KindString, Rclone: backend.NotRclone, Placeholder: "Backups/syncr",
			Help: "A folder of My Drive (or of the shared drive below) that every path of this remote is under. " +
				"Leave empty for the top of the Drive."},
		{Name: "root_folder_id", Label: "Root folder ID", Kind: backend.KindString, Advanced: true,
			Help: "The ID of a folder to use as the top instead (the last part of its address in Drive). With the recommended " +
				"access, only a folder Syncr created can be used."},
		{Name: "team_drive", Label: "Shared drive ID", Kind: backend.KindString, Advanced: true,
			Help: "The ID of a shared drive to use instead of My Drive."},
		{Name: "use_trash", Label: "Move deleted files to the trash", Kind: backend.KindBool, Default: "true", Advanced: true,
			Help: "On: files deleted by a sync or a prune go to the Drive's trash. Off: they are deleted for good."},
		{Name: "skip_gdocs", Label: "Skip Google Docs", Kind: backend.KindBool, Default: "false", Advanced: true,
			Help: "Leave Google Docs, Sheets and Slides out of listings and copies. Off: they are copied as Office files."},
	}
}

// OAuth implements backend.OAuther.
func (Type) OAuth() backend.OAuth {
	return backend.OAuth{
		Provider:          backend.ProviderGoogle,
		ClientIDField:     clientIDField,
		ClientSecretField: clientSecretField,
		TokenField:        tokenField,
		ScopeField:        scopeField,
		Scopes: map[string][]string{
			ScopeFile: {"https://www.googleapis.com/auth/drive.file"},
			ScopeFull: {"https://www.googleapis.com/auth/drive"},
		},
	}
}

// Capabilities implements backend.Type: Drive keeps MD5 checksums of
// uploaded files, and is no object store (folders are real).
func (Type) Capabilities() backend.Capabilities {
	return backend.Capabilities{UnionMember: true, ResticRepository: true}
}

// Validate implements backend.Type: the field checks, a token that holds a
// refresh token (checkToken) and a well-formed folder path. No message
// contains any part of a secret.
func (t Type) Validate(cfg backend.Config) error {
	var v domain.Validation
	v.AddAll("", backend.CheckFields(t.Fields(), cfg))
	if tok := cfg.Secrets[tokenField]; tok != "" {
		if msg := checkToken(tok); msg != "" {
			v.Add("secrets."+tokenField, msg)
		}
	}
	if _, err := backend.JoinRemote(cfg.Options["path"], ""); err != nil {
		v.Add("options.path", err.Error())
	}
	return v.Err()
}

// token holds the members of a token that Validate checks, decoded with
// encoding/json as rclone decodes them.
type token struct {
	AccessToken  *string `json:"access_token"`
	RefreshToken *string `json:"refresh_token"`
	// The other members of golang.org/x/oauth2's Token, which rclone
	// decodes whole: one of another type would fail there.
	TokenType string    `json:"token_type"`
	Expiry    time.Time `json:"expiry"`
	ExpiresIn int64     `json:"expires_in"`
}

// checkToken returns why tok is not a token rclone can use without asking
// anyone, or "": it must be one JSON object without repeated member names
// (compared as encoding/json matches them, see foldName), whose
// refresh_token is a non-empty string and whose access_token, if any, is a
// string. The message never contains any part of the token.
func checkToken(tok string) string {
	const notToken = "is not a token from signing in: sign in again" //nolint:gosec // G101: a message, no credential
	names, ok := objectNames(tok)
	if !ok {
		return notToken
	}
	seen := map[string]bool{}
	for _, n := range names {
		f := foldName(n)
		if seen[f] {
			return notToken
		}
		seen[f] = true
	}
	var k token
	if err := json.Unmarshal([]byte(tok), &k); err != nil {
		return notToken
	}
	if k.RefreshToken == nil || *k.RefreshToken == "" {
		return "holds no refresh token: sign in again"
	}
	return ""
}

// foldName returns a key such that foldName(a) == foldName(b) exactly when
// strings.EqualFold(a, b) (see the gcs descriptor, which checks its keys
// the same way).
func foldName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				r = next
				break
			}
			r = next
		}
		b.WriteRune(r)
	}
	return b.String()
}

// objectNames returns the member names of the JSON object s, which must be
// exactly one valid JSON object; ok is false otherwise.
func objectNames(s string) (names []string, ok bool) {
	if !json.Valid([]byte(s)) {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(s))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		name, isName := t.(string)
		if !isName {
			return nil, false
		}
		names = append(names, name)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, false
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return names, true
}

// ToRclone implements backend.Type: Backend "drive", the folder as the
// Root, and the token compacted onto one line (json.Compact). A token that
// is not JSON (never stored: Validate refuses it) is an error that names no
// part of it.
func (t Type) ToRclone(cfg backend.Config) (backend.Rclone, error) {
	r := backend.MapFields(t.Fields(), cfg)
	r.Backend = "drive"
	r.Root = strings.Trim(cfg.Options["path"], "/")
	if tok, ok := r.Secrets[tokenField]; ok {
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(tok)); err != nil {
			return backend.Rclone{}, errors.New("drive: the token is not JSON")
		}
		r.Secrets[tokenField] = buf.String()
	}
	return r, nil
}

// exampleToken is a token for the examples and tests, with refresh as its
// refresh token. It is made up: no such grant exists.
func exampleToken(refresh string) string {
	return `{"access_token":"ya29.example-access-token","token_type":"Bearer","refresh_token":"` + refresh +
		`","expiry":"2026-01-01T00:00:00Z"}`
}

// SentinelSecret implements backendtest.SentinelSecreter: the contract
// suite's sentinel as the refresh token of a valid, compact token, so that
// Validate accepts it and ToRclone passes it on unchanged.
func (Type) SentinelSecret(name, sentinel string) (string, bool) {
	if name != tokenField {
		return "", false
	}
	return exampleToken(sentinel), true
}

// exampleSecrets are the secrets of a sign-in, made up.
//
//nolint:gosec // G101: made-up examples, no credential
func exampleSecrets() map[string]string {
	return map[string]string{
		clientIDField:     "000000000000-example.apps.googleusercontent.com",
		clientSecretField: "GOCSPX-example-client-secret",
		tokenField:        exampleToken("1//example-refresh-token"),
	}
}

// Examples implements backend.Exampler: the top of My Drive with the
// recommended access, and a folder of a shared drive with every other
// field set.
func (Type) Examples() []backend.Config {
	return []backend.Config{
		{Options: map[string]string{}, Secrets: exampleSecrets()},
		{
			Options: map[string]string{
				scopeField: ScopeFull, "path": "Backups/syncr", "root_folder_id": "0AExampleRootFolderId",
				"team_drive": "0AExampleSharedDriveId", "use_trash": "false", "skip_gdocs": "true",
			},
			Secrets: exampleSecrets(),
		},
	}
}

// InvalidExamples implements backend.InvalidExampler: tokens that rclone
// could not use without asking, and a path that leaves the Drive.
func (Type) InvalidExamples() []backend.InvalidExample {
	cfg := func(tok string) backend.Config {
		s := exampleSecrets()
		s[tokenField] = tok
		return backend.Config{Options: map[string]string{}, Secrets: s}
	}
	const field = "secrets." + tokenField
	good := exampleToken("1//example-refresh-token")
	return []backend.InvalidExample{
		{Name: "not JSON", Config: cfg("1//refresh-token-not-json"), Field: field},
		{Name: "a JSON array", Config: cfg("[" + good + "]"), Field: field},
		{Name: "two objects", Config: cfg(good + good), Field: field},
		{Name: "no refresh token", Config: cfg(`{"access_token":"ya29.only-an-access-token","token_type":"Bearer"}`), Field: field},
		{Name: "an empty refresh token", Config: cfg(exampleToken("")), Field: field},
		{Name: "a refresh token that is no string", Config: cfg(`{"refresh_token":42}`), Field: field},
		{Name: "an expiry that is no time", Config: cfg(`{"refresh_token":"1//r","expiry":42}`), Field: field},
		{Name: "a second refresh token", Config: cfg(strings.TrimSuffix(good, "}") + `,"Refresh_Token":"other-refresh-token"}`), Field: field},
		{Name: "a path that leaves the Drive", Config: backend.Config{
			Options: map[string]string{"path": "../elsewhere"}, Secrets: exampleSecrets(),
		}, Field: "options.path"},
	}
}
