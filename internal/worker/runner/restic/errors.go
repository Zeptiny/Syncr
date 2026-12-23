package restic

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// Exit codes of restic 0.20 (see "restic help backup", EXIT STATUS, and the
// documentation's "Exit codes" table).
const (
	exitOK            = 0
	exitFatal         = 1   // command failed, e.g. no snapshot created
	exitRuntime       = 2   // Go runtime error
	exitIncomplete    = 3   // backup: some source data could not be read; forget: some snapshots could not be removed
	exitNoRepository  = 10  // repository does not exist
	exitLocked        = 11  // failed to lock the repository
	exitWrongPassword = 12  // wrong password
	exitInterrupted   = 130 // interrupted by SIGINT/SIGTERM
	maxFailureDetail  = 1000
	maxTailLines      = 4
	maxTailLineBytes  = 400
	// maxRcloneErrors bounds the error lines of restic's rclone process that
	// a failure message repeats.
	maxRcloneErrors = 2
	maxItemErrors   = runner.MaxWarnings - 1 // plus the summary warning
	// maxErrItems bounds the failing paths a backup or restore remembers to
	// count each one once; a run over a tree with millions of unreadable
	// files must not keep all their names.
	maxErrItems = 1000
)

// ExitIncomplete is the exit code restic uses for a backup that created a
// snapshot but could not read some source data. A backup runner result with
// this ExitCode succeeded with warnings; Stats.Errors counts the unreadable
// items.
const ExitIncomplete = exitIncomplete

// Sentinel errors classifying restic failures. Use errors.Is on the error
// returned by a runner. The first three also have dedicated wire codes
// (REPOSITORY_NOT_FOUND, REPOSITORY_LOCKED, WRONG_PASSWORD; see jobErrorCode).
var (
	// ErrRepositoryNotFound: the repository does not exist (exit code 10).
	ErrRepositoryNotFound = errors.New("repository does not exist")
	// ErrRepositoryLocked: the repository is locked by another operation
	// (exit code 11). The controller serializes jobs per repository and a
	// job removes stale locks itself (execJob), so this means a client
	// outside Syncr, a lock restic does not call stale yet (another host's,
	// refreshed within 30 minutes), or one another user made on the worker's
	// host, which the worker leaves alone (unverifiable).
	ErrRepositoryLocked = errors.New("repository is locked")
	// ErrWrongPassword: the repository password is wrong (exit code 12).
	ErrWrongPassword = errors.New("wrong repository password")
	// ErrInterrupted: restic was interrupted without the job being cancelled
	// (exit code 130).
	ErrInterrupted = errors.New("restic was interrupted")
)

// ExitError reports that restic exited unsuccessfully. Message is restic's
// own explanation, scrubbed of secrets and truncated.
type ExitError struct {
	// Verb is the restic command that failed ("backup", "check", ...).
	Verb string
	// ExitCode is restic's exit code, or -1 if it was killed by a signal.
	ExitCode int
	// Message is a short, scrubbed explanation from restic.
	Message string
}

// Error implements error. The text is shown to users.
func (e *ExitError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "restic %s: %s", e.Verb, headline(e.Verb, e.ExitCode))
	if e.ExitCode >= 0 {
		fmt.Fprintf(&b, " (exit code %d)", e.ExitCode)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

// Unwrap returns the sentinel for the exit code (ErrRepositoryNotFound,
// ErrRepositoryLocked, ErrWrongPassword, ErrInterrupted), or nil.
func (e *ExitError) Unwrap() error {
	switch e.ExitCode {
	case exitNoRepository:
		return ErrRepositoryNotFound
	case exitLocked:
		return ErrRepositoryLocked
	case exitWrongPassword:
		return ErrWrongPassword
	case exitInterrupted:
		return ErrInterrupted
	}
	return nil
}

// headline describes an exit code of the restic command verb in one phrase.
func headline(verb string, code int) string {
	switch code {
	case exitFatal:
		return "command failed"
	case exitRuntime:
		return "internal error in restic"
	case exitIncomplete:
		// What 3 means depends on the command; other commands do not use it.
		switch verb {
		case "backup":
			return "some source data could not be read"
		case "forget":
			return "some snapshots could not be removed"
		}
	case exitNoRepository:
		return "repository does not exist"
	case exitLocked:
		return "repository is locked by another operation"
	case exitWrongPassword:
		return "wrong repository password"
	case exitInterrupted:
		return "interrupted"
	case -1:
		return "terminated by a signal"
	}
	return "command failed"
}

// jobErrorCode maps a restic failure to the wire error code: the dedicated
// repository codes for exit codes 10, 11 and 12, EXECUTION_FAILED otherwise.
func jobErrorCode(e *ExitError) syncrv1.JobErrorCode {
	switch e.ExitCode {
	case exitNoRepository:
		return syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_NOT_FOUND
	case exitLocked:
		return syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED
	case exitWrongPassword:
		return syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD
	}
	return syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED
}

// secretsOf lists the secret values of a job spec: the repository password
// (both of a copy's) and the secret options of every remote.
func secretsOf(spec *syncrv1.JobSpec) []string {
	var out []string
	for _, repo := range []interface{ GetPassword() string }{
		spec.GetResticInit().GetRepository(),
		spec.GetResticBackup().GetRepository(),
		spec.GetResticForget().GetRepository(),
		spec.GetResticPrune().GetRepository(),
		spec.GetResticCheck().GetRepository(),
		spec.GetResticRestore().GetRepository(),
		spec.GetResticSnapshots().GetRepository(),
		spec.GetResticDeleteData().GetRepository(),
		spec.GetResticUnlock().GetRepository(),
		spec.GetResticRepairIndex().GetRepository(),
		spec.GetResticForgetSnapshots().GetRepository(),
		spec.GetResticTag().GetRepository(),
		spec.GetResticCopy().GetRepository(),
		spec.GetResticCopy().GetFromRepository(),
	} {
		out = append(out, repo.GetPassword())
	}
	return append(out, remoteSecrets(spec.GetRemotes())...)
}

// remoteSecrets lists the secret options of remotes.
func remoteSecrets(remotes []*syncrv1.RemoteDefinition) []string {
	var out []string
	for _, r := range remotes {
		for _, v := range r.GetSecrets() {
			out = append(out, v)
		}
	}
	return out
}

// obscuredSecrets returns the values that env, built by RemoteEnv, gives the
// secrets listed in obscure_keys: rclone's obscured form of a secret is
// randomized, so it cannot be derived from the spec, and rclone may print
// it. The variable names follow rcloneenv.EnvName.
func obscuredSecrets(remotes []*syncrv1.RemoteDefinition, env map[string]string) []string {
	var out []string
	for _, r := range remotes {
		for _, key := range r.GetObscureKeys() {
			name := "RCLONE_CONFIG_" + strings.ToUpper(r.GetAlias()+"_"+strings.ReplaceAll(key, "-", "_"))
			if v := env[name]; v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

// failure builds the runner error for a restic exit. A plain failure (exit
// code 1) whose message names a known condition gets that condition's code:
// ALREADY_EXISTS for an init over an existing repository, NOT_FOUND for a
// snapshot or snapshot path that does not exist (or, for diff, a folder
// that is a file).
func failure(verb string, code int, message string) error {
	e := &ExitError{Verb: verb, ExitCode: code, Message: message}
	wire := jobErrorCode(e)
	if code == exitFatal {
		switch {
		case verb == "init" && strings.Contains(message, "config file already exists"):
			wire = syncrv1.JobErrorCode_JOB_ERROR_CODE_ALREADY_EXISTS
		case (verb == "ls" || verb == "restore" || verb == "diff") &&
			(strings.Contains(message, "no matching ID found") || notFoundPath.MatchString(message)),
			verb == "diff" && notAFolder.MatchString(message):
			wire = syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND
		}
	}
	return runner.Fail(wire, e)
}

// lockHeldBy, lockCreated and lockStorage match the lines of restic
// 0.20's report of the lock that kept it from locking the repository
// (lockHandle.String inside its alreadyLockedError, which the exit_error
// of exit code 11 carries, see testdata/lock_live.err and
// lock_exclusive.err): whether that lock is exclusive, its process, host
// and user; when it was created and how long before; its storage ID.
var (
	lockHeldBy  = regexp.MustCompile(`^(?:unable to create lock in backend: )?repository is already locked (exclusively )?by PID (\d+) on (\S*) by (.*) \(UID \d+, GID \d+\)$`)
	lockCreated = regexp.MustCompile(`^lock was created at (\d{4}-\d\d-\d\d \d\d:\d\d:\d\d) \((.+) ago\)$`)
	lockStorage = regexp.MustCompile(`^storage ID ([0-9a-f]+)$`)
)

// lockInfo is restic's report of the lock that kept it from locking the
// repository (parseLock).
type lockInfo struct {
	exclusive bool
	pid       string
	// host and user are the host name and user name of the restic that
	// made the lock, as its os.Hostname and user.Current gave them.
	host, user string
	// created is the lock's time as its file records it, in the time zone
	// of the machine that made it, and age how long before restic read it
	// (both "" if restic did not say).
	created, age string
	storage      string
}

// parseLock reads restic's report of the lock that kept it from locking
// the repository (the exit_error message of exit code 11). It reports
// false when the message is not in that form.
func parseLock(message string) (lockInfo, bool) {
	var held, created, storage []string
	for line := range strings.SplitSeq(message, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case held == nil:
			held = lockHeldBy.FindStringSubmatch(line)
		case created == nil && lockCreated.MatchString(line):
			created = lockCreated.FindStringSubmatch(line)
		case storage == nil && lockStorage.MatchString(line):
			storage = lockStorage.FindStringSubmatch(line)
		}
	}
	if held == nil {
		return lockInfo{}, false
	}
	l := lockInfo{exclusive: held[1] != "", pid: held[2], host: held[3], user: strings.TrimSpace(held[4])}
	if created != nil {
		l.created, l.age = created[1], created[2]
	}
	if storage != nil {
		l.storage = storage[1]
	}
	return l, true
}

// lockHolder turns restic's report of the lock that kept it from locking
// the repository (the exit_error message of exit code 11) into one line,
// e.g. "exclusive lock held by PID 4242 on nas-01 (user root), created
// 2026-11-22 00:45:07 (2m5s ago), storage ID db1319a1". The time is the
// lock file's, in the time zone of the machine that made the lock (restic
// prints it as the file records it). It reports false when the message is
// not in that form.
func lockHolder(message string) (string, bool) {
	l, ok := parseLock(message)
	if !ok {
		return "", false
	}
	var b strings.Builder
	if l.exclusive {
		b.WriteString("exclusive ")
	}
	fmt.Fprintf(&b, "lock held by PID %s", l.pid)
	if l.host != "" {
		fmt.Fprintf(&b, " on %s", l.host)
	}
	if l.user != "" {
		fmt.Fprintf(&b, " (user %s)", l.user)
	}
	if l.created != "" {
		fmt.Fprintf(&b, ", created %s (%s)", l.created, lockAge(l.age))
	}
	if l.storage != "" {
		fmt.Fprintf(&b, ", storage ID %s", l.storage)
	}
	return b.String(), true
}

// lockAge shortens restic's age of a lock (a Go duration such as
// "1.714543161s") to whole seconds, or whole minutes past an hour.
func lockAge(age string) string {
	d, err := time.ParseDuration(age)
	switch {
	case err != nil:
		return age + " ago"
	case d < time.Second:
		return "just now"
	case d >= time.Hour:
		return strings.TrimSuffix(d.Round(time.Minute).String(), "0s") + " ago"
	}
	return d.Round(time.Second).String() + " ago"
}

// A prune (restic prune, or forget with --prune) checks the repository in
// its plan before it deletes or repacks anything (repository.PlanPrune in
// restic 0.20.0), and stops with one of three fatal errors: a pack file
// the repository needs has another size than its index gives
// (ErrSizeNotMatching, indexSizeMismatch), data the snapshots use is in no
// pack of the index (ErrIndexIncomplete, indexIncomplete), or pack files
// the index lists are missing (ErrPacksMissing, packsMissing). For the
// first it prints packSizeMismatch, then the line repairIndexHint, see
// testdata/prune_size_mismatch.err. Only that failure, with the hint on a
// line of its own, is INDEX_REPAIR_NEEDED.
//
// The plan also fails, with the cause after the message, when it cannot
// load a snapshot that remains (cannotLoadSnapshot) or the data one uses
// (cannotFindBlobs), both cmd_prune.go's getUsedBlobs, or list the pack
// files (cannotListPacks).
//
// A forget with --prune reaches the plan only after it removed every
// snapshot it names (a removal that fails ends it first, and so does a
// snapshot it cannot load while it selects them, with "failed to load
// snapshot" and no "Fatal: "), so any of these means its forget is done
// (session.prunePlanFailed).
var packSizeMismatch = regexp.MustCompile(`^pack [0-9a-f]+: calculated size \d+ does not match real size \d+$`)

const (
	repairIndexHint   = "Run 'restic repair index'"
	indexSizeMismatch = "Fatal: pack size does not match calculated size from index"
	indexIncomplete   = "Fatal: index is not complete"
	packsMissing      = "Fatal: packs from index missing in repo"

	cannotLoadSnapshot = "Fatal: failed loading snapshot: "
	cannotFindBlobs    = "Fatal: failed finding blobs: "
	cannotListPacks    = "Fatal: failed to list pack files: "
)

// stackFrame matches the second line of a frame of a Go stack trace, the
// file and line of a function named on the line before it.
var stackFrame = regexp.MustCompile(`^\t\S.*\.(?:go|s):\d+$`)

// withoutStack removes the frames of Go stack traces from message, an
// exit_error's: restic (0.20.0, cmd/restic/main.go) prints an error that is
// not a fatal one with "%+v", which adds the stack where it was made (see
// testdata/forget_remove_failed.err) and, for a wrapped error, one after
// each part of the message.
func withoutStack(message string) string {
	if !strings.Contains(message, "\n\t") {
		return message
	}
	var out []string
	for line := range strings.SplitSeq(message, "\n") {
		if !stackFrame.MatchString(line) {
			out = append(out, line)
			continue
		}
		if n := len(out) - 1; n > 0 && !strings.ContainsAny(out[n], " \t") {
			out = out[:n] // the frame's function
		}
	}
	return strings.Join(out, "\n")
}

// notFoundPath matches restic's message for a missing snapshot subfolder
// ("path nope: not found").
var notFoundPath = regexp.MustCompile(`^(Fatal: )?path .*: not found$`)

// notAFolder matches restic diff's message for a snapshot subfolder that is
// a file ("path srv/a.txt: not a directory").
var notAFolder = regexp.MustCompile(`^(Fatal: )?path .*: not a directory$`)
