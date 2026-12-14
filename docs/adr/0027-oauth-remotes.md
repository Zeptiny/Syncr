# ADR 0027: Remotes that sign in to an account (Google Drive)

- Status: proposed
- Date: 2026-12-13

## Context

Google Drive is the storage most people already have, and rclone's `drive`
backend reaches it. Unlike every type so far, it has no password or key to
paste: the user signs in with a Google account in a browser (OAuth 2.0),
and rclone keeps a token (an access token renewed with a refresh token).

What Syncr already had, and what shaped the design:

- **Remotes are typed descriptors** (ADR 0007): a type's fields drive the
  form, the API and validation; secrets are write-only, encrypted per
  remote, and reach rclone only as `RCLONE_CONFIG_<ALIAS>_*` variables on
  the worker that runs the job, behind the worker's allowlist of backends
  and options.
- **Every user may run jobs on every worker** (ADR 0006): a remote must not
  be able to make a worker send credentials, or its own identity, anywhere
  but where its type means to.
- **The controller is self-hosted**, reachable at an address only its
  administrator knows (`http.public_url`), often behind a reverse proxy or
  only on a LAN.
- **One controller runs per database** (ADR 0015), so in-memory state is
  shared by every request.

What Google and rclone 1.75.2 do:

- An OAuth client belongs to a Google Cloud project and lists its exact
  redirect URIs. `https://www.googleapis.com/auth/drive.file` (files the
  app created or the user opened with it) needs no verification;
  `.../auth/drive` is a restricted scope: unverified apps show a warning
  and are capped at 100 users, and verification needs a paid security
  assessment. A client in the *Testing* status gets refresh tokens that
  expire after 7 days. An account keeps at most 100 refresh tokens per
  client.
- rclone's built-in client is rclone's own and its quota is shared by all
  rclone users; it is not Syncr's to use.
- rclone's `drive` backend takes `client_id`, `client_secret`, `token`
  (JSON) and `scope`. With a token, it renews the access token itself and
  tries to save the renewed token into its config file; with the remote in
  environment variables, that save goes into the (empty, per-job) config
  file and is lost, which is harmless: the refresh token does not change.
  Options such as `auth_url`, `token_url`, `client_credentials`,
  `service_account_credentials` and `impersonate` change where and as whom
  it signs in.

## Decision

**Each controller uses an OAuth client of its administrator's own**
(`oauth.google.client_id`, `client_secret`, optional `redirect_url`,
defaulting to `http.public_url` + `/oauth/callback`), like Home Assistant
and other self-hosted apps. Syncr ships no client. The default scope is
`drive.file`, which needs no Google review; `drive` is a choice per
remote.

**A type declares its sign-in, not a new field kind.** A backend type may
implement `backend.OAuther`, returning the provider (`google`), the three
secret fields a sign-in fills, the enum field that picks the scope, and
each scope choice's OAuth scopes. `CheckDescriptor` checks the
declaration (required, non-fixed, non-obscured secret strings; an enum
with a default whose choices are exactly the declared scopes). The
descriptor reaches the UI as `Backend.sign_in`, with whether the
controller has a client for its provider. Every other part of a remote
(validation, encryption, merging on update, specs, the worker) stays as
for any type: a signed-in remote is just a remote whose three secrets
were filled by the controller.

**The sign-in is a use case of its own** (`internal/app/oauth`), with the
token exchange behind a port (`oauth.Exchanger`, implemented by
`internal/adapters/oauthclient`):

1. `StartRemoteSignIn` (a user) creates a pending sign-in: a random state,
   a PKCE verifier (S256), the user, the type and the scope, and returns
   Google's authorization URL (`access_type=offline`, `prompt=consent`, so
   Google always returns a refresh token). Pending sign-ins live in memory
   for 10 minutes, at most 10 per user and 1000 in all (beyond either,
   the oldest pending one is dropped); a sign-in whose code is being
   exchanged still counts until the provider answers, and is never dropped.
2. Google redirects the browser to `GET /oauth/callback?state&code`. The
   callback needs no session: the state is unguessable, single use and
   names the user who started it. It exchanges the code (with the
   verifier), checks that a refresh token came back and that the granted
   scopes include the chosen one, and stores a **grant**: the three
   secrets, bound to that user, type and scope, in memory for 30 minutes.
   It redirects to the web UI's `/oauth/done`, with the grant ID or the
   error message in the URL fragment (never sent to a server or in a
   Referer). That page hands it to the form that opened the window (a
   `BroadcastChannel`, which survives Google's cross-origin opener
   policy) and closes.
3. When the browser cannot reach the redirect URL, the user pastes the
   address the window ended on into the form, and `CompleteRemoteSignIn`
   finishes the same way, but only for a sign-in the caller started.
4. `CreateRemote` and `UpdateRemote` take `RemoteInput.oauth_grant`. The
   remotes use case redeems it through a port (`remotes.OAuthGrants`): the
   grant must belong to the caller and the type, and its scope must equal
   the remote's; its secrets replace any typed ones. The grant is used up
   only once the remote is saved, so a failed save can be retried and
   **Test remote** can use it. Changing the scope of a stored remote
   without a new grant is refused ("changing it needs signing in again").

Typed secrets stay accepted: a user may enter a client and a token of
their own (`rclone authorize drive`), for controllers without a client.

**The worker's allowlist knows `drive`** and its reviewed options; it
requires `client_id`, `client_secret` and a token with a non-empty refresh
token, and refuses `auth_url`, `token_url`, `client_credentials`,
`service_account_credentials` and `impersonate`. Workers report the type
as the feature `rclone.backend.drive`; jobs on Drive remotes go only to
workers that have it.

## Consequences

- An administrator must create a Google Cloud project and client once,
  and publish it to production (or every sign-in ends after 7 days). The
  docs walk through it.
- Grants and pending sign-ins are lost when the controller restarts: a
  sign-in in progress must be started again. Nothing stored is affected.
- The client secret is stored, encrypted, in every remote signed in with
  it (rclone needs it on the worker). Replacing the client leaves existing
  remotes on the old one until they sign in again; there is no bulk
  rotation.
- With `drive.file`, Syncr sees only files created through the same Google
  Cloud project's client: moving to another project hides the old files.
- The same pieces serve another provider (OneDrive, Dropbox, Box): a
  provider entry in the sign-in service and the configuration, a type that
  implements `backend.OAuther`, and its worker allowlist entry.
- The account a Drive remote reaches is known only from its secrets, so
  the two-way sync and restic mirror keys include a one-way digest of the
  client ID and refresh token (`jobkind.accountDigest`): signing in to
  another account, or with another client, makes a new pair whose first
  run is a resync, instead of comparing against another account's
  baseline. Google issues a new refresh token on every sign-in, so any
  new sign-in does the same, also to the same account (changing the
  access, reconnecting): the next run resyncs (files deleted on one side
  since the last run come back) and a backup's mirror is downloaded
  again. Keying on a stable account ID instead would need it from Google
  at sign-in.
- The sign-in window's last page (`/oauth/done`) hands the grant to the
  form over a `BroadcastChannel`, which reaches only pages at the same
  origin. The page waits for the form's acknowledgement; without one it
  keeps its address so that the user can paste it into the form (also the
  way when the redirect URI is a `localhost` address that does not load).
- Grants are reserved while a remote is being saved with one, so two
  saves never store one sign-in twice; each user keeps at most 10.
- Not done: the callback does not check that the browser finishing a
  sign-in is the one that started it (for example with a cookie set by
  StartRemoteSignIn). The grant is bound to the user who started the
  sign-in and is only shown in the window's own address, so someone who
  sends another person their sign-in link gains nothing unless that
  person then sends back the address the window ended on.
- Not done: refresh tokens are not revoked when a remote is deleted (the
  user removes the access in their Google account), and no job re-saves a
  renewed token (none is needed while the refresh token is valid).
