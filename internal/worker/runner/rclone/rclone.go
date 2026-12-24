// Package rclone implements the "rclone_transfer" job kind: rclone copy,
// sync and move between two locations, each a remote defined in the job spec
// or a local path inside the worker's local_roots; and the "rclone_bisync"
// job kind (BisyncRunner, bisync.go): a two-way sync of two such locations,
// whose state lives in the worker's two-way sync state store.
//
// The runner never builds a connection string or a free-form flag:
//
//   - remotes reach rclone as RCLONE_CONFIG_* environment variables built by
//     rcloneenv, in a per-job scratch directory with an empty config file,
//     so the host's rclone configuration is never read;
//   - every RcloneTransferOptions field maps to one fixed flag after range
//     checks (see buildArgs); filter rules are passed in a file
//     (withFilters);
//   - a sync whose source holds no file while its destination does is
//     refused before rclone changes anything, and one that meets its
//     delete limit fails with SAFETY_ABORT (syncguard.go);
//   - paths follow "--", remote paths are "<alias>:<path>" with a validated
//     alias, and local paths must pass the local path policy;
//   - a local folder rclone writes into (a destination, a two-way sync's
//     side, a union's local upstream) must hold no link that leads where
//     jobs may not write (localfs.Policy.WriteAreas), and the job records
//     the local folders it uses (localfs.Claims): it fails with TEMPORARY
//     beside a restore into an overlapping folder, and a move with a local
//     source runs beside no other job on its folders;
//   - once a folder is claimed, the path policy must accept it again: until
//     then a restore could have changed where a link on its path leads.
//
// The Prober (probe.go, probe_measure.go) answers the probe operations
// list_remote, about and measure_remote with the same validation,
// environment and isolation: one "rclone lsjson" or "rclone about" process
// per probe, read as it prints (a listing of a crypt remote first checks
// its password, as jobs do: crypt.go).
//
// Jobs and listings on a crypt remote check its password before rclone
// touches anything, by decrypting the first block of one of its files
// (checkCryptPassword); a transfer from a folder of one also looks for the
// folder in its parent's listing (checkCryptSource).
//
// Progress comes from rclone's JSON log (--use-json-log, stats every
// second); unknown keys are ignored. Exit codes map to job error codes, and
// the last error lines are added to failure messages with secret values
// scrubbed.
//
// Allowed dependencies: the standard library, the generated protobuf code,
// internal/worker/proc, internal/worker/runner, internal/worker/runner/scrub,
// internal/worker/runner/tally, internal/worker/runner/rclonetool,
// internal/worker/rcloneenv, internal/worker/localfs and
// internal/worker/bisyncstate.
package rclone

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/rcloneenv"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/rclonetool"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

// Kind is the job kind this runner executes (the JobSpec.operation field).
const Kind = "rclone_transfer"

// Supervisor runs child processes; *proc.Supervisor implements it.
type Supervisor interface {
	Run(ctx context.Context, spec proc.Spec) (proc.Result, error)
}

// EnvBuilder validates remote definitions and builds the child environment
// inside a scratch directory; *rcloneenv.Builder implements it.
type EnvBuilder interface {
	Build(dir string, remotes []*syncrv1.RemoteDefinition) (*rcloneenv.Env, error)
}

// PathPolicy checks local paths against the worker's local_roots and returns
// the path to use, and checks a folder rclone will write into for links
// that lead where jobs may not write, visiting each folder rclone can
// reach there (localfs.Policy.WriteAreas); *localfs.Policy implements it.
type PathPolicy interface {
	Resolve(path string) (string, error)
	WriteAreas(ctx context.Context, dir string, visit func(folder string) error) error
}

// Config holds the runner's dependencies.
type Config struct {
	// Binary is the rclone executable, normally an absolute path resolved by
	// tool provisioning.
	Binary string
	// Supervisor runs rclone.
	Supervisor Supervisor
	// Env builds remotes and isolation variables.
	Env EnvBuilder
	// Paths checks local locations.
	Paths PathPolicy
	// ScratchDir is an absolute directory under which each job gets a
	// private directory (rclone config, cache), removed when the job ends.
	// It is created if missing.
	ScratchDir string
	// Reserved are the folders and files the worker keeps for its own use
	// (localfs.Policy.Reserved), which the path policy refuses: its data
	// directory with the folder of backups of remotes, its tools directory,
	// its config and TLS files. A transfer whose local source or
	// destination holds one gets filter rules that keep rclone out of it on
	// both sides (reservedRules), and a two-way sync side that holds one is
	// refused. Empty: none.
	Reserved []string
	// Claims records the local folders the worker's running jobs use
	// (localfs.Claims). One value must be shared by every runner of the
	// worker; nil gives the runner its own, which sees only its own jobs.
	Claims *localfs.Claims
	// Logger receives operational warnings (never job secrets). Nil
	// discards them.
	Logger *slog.Logger
}

// Runner runs rclone transfers. It holds no per-job state and is safe for
// concurrent use.
type Runner struct {
	cfg Config
	// goos is the worker's operating system (runtime.GOOS); tests set it
	// to check another system's rules.
	goos string
}

var _ runner.Runner = (*Runner)(nil)

// New returns a Runner, or an error if a dependency is missing.
func New(cfg Config) (*Runner, error) {
	var errs []error
	if cfg.Binary == "" {
		errs = append(errs, errors.New("rclone binary path is empty"))
	}
	if cfg.Supervisor == nil {
		errs = append(errs, errors.New("supervisor is nil"))
	}
	if cfg.Env == nil {
		errs = append(errs, errors.New("env builder is nil"))
	}
	if cfg.Paths == nil {
		errs = append(errs, errors.New("path policy is nil"))
	}
	if !filepath.IsAbs(cfg.ScratchDir) {
		errs = append(errs, fmt.Errorf("scratch dir %q is not absolute", cfg.ScratchDir))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("rclone runner: %w", err)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Claims == nil {
		cfg.Claims = &localfs.Claims{}
	}
	return &Runner{cfg: cfg, goos: runtime.GOOS}, nil
}

// Kind implements runner.Runner.
func (*Runner) Kind() string { return Kind }

// Run implements runner.Runner.
func (r *Runner) Run(ctx context.Context, job runner.Job, emit runner.EmitFunc) (runner.Result, error) {
	res := runner.Result{ExitCode: -1}
	transfer := job.Spec.GetRcloneTransfer()
	if transfer == nil {
		return res, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, "job spec is not an rclone transfer")
	}
	if err := ctx.Err(); err != nil {
		return res, fmt.Errorf("rclone: not started: %w", context.Cause(ctx))
	}

	dir, err := r.scratchDir(job.ID)
	if err != nil {
		return res, runner.Fail(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, err)
	}
	defer r.removeScratch(dir)

	env, err := r.cfg.Env.Build(dir, job.Spec.GetRemotes())
	if err != nil {
		code := syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC
		if errors.Is(err, rcloneenv.ErrLocalPath) {
			code = syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED
		}
		return res, runner.Fail(code, err)
	}
	src, err := r.location("source", transfer.GetSource(), env)
	if err != nil {
		return res, err
	}
	dst, err := r.location("destination", transfer.GetDestination(), env)
	if err != nil {
		return res, err
	}
	args, filters, err := buildArgs(transfer.GetMode(), transfer.GetOptions(), src, dst)
	if err != nil {
		return res, runner.Fail(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, err)
	}
	sc := scrub.New(env.Secrets())
	// Encrypted sides: the password first (a wrong one fails whatever the
	// path), then a source folder must be in its parent's listing.
	if err := r.checkCryptPasswords(ctx, dir, env, sc, []string{"source", "destination"},
		[]*syncrv1.Location{transfer.GetSource(), transfer.GetDestination()}); err != nil {
		return res, err
	}
	if err := r.checkCryptSource(ctx, dir, env, sc, transfer.GetSource()); err != nil {
		return res, err
	}

	// A move whose source is local can move whole folders with their
	// links (rclone renames a folder when both sides are on one file
	// system), so it takes both sides exclusively.
	claim := r.cfg.Claims.Take(Kind)
	defer claim.Release()
	move := transfer.GetMode() == syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_MOVE
	srcDirs, dstDirs := localDirs(transfer.GetSource(), src, env), localDirs(transfer.GetDestination(), dst, env)
	exclusive := move && !srcDirs.empty()
	if err := r.claim(ctx, claim, "source", srcDirs, false, exclusive); err != nil {
		return res, err
	}
	if err := r.claim(ctx, claim, "destination", dstDirs, true, exclusive); err != nil {
		return res, err
	}
	// The rules follow the links on the sides' paths, so they are made once
	// the sides are claimed.
	rules, err := r.reservedRules(src, dst)
	if err != nil {
		return res, err
	}
	// The first rule that matches decides, so the user's follow them.
	if args, err = withFilters(dir, args, append(rules, filters...)); err != nil {
		return res, err
	}

	opts := transfer.GetOptions()
	if transfer.GetMode() == syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC && !opts.GetAllowEmptySource() {
		if err := newSideCheck(r, dir, args, opts, env, sc).emptySource(ctx, transfer.GetSource(), src, dst); err != nil {
			return res, err
		}
	}

	t := newTracker(emit, sc)
	limit := deleteLimit{sc: sc}
	t.observe = limit.observe
	pres, err := r.cfg.Supervisor.Run(ctx, proc.Spec{
		Path:   r.cfg.Binary,
		Args:   args,
		Dir:    dir,
		Env:    env.Vars(),
		Stdout: t.line,
		Stderr: t.line,
	})
	res.ExitCode = pres.ExitCode
	res.Stats = t.progress
	res.Stats.Elapsed = max(res.Stats.Elapsed, pres.Duration)
	if _, exited := errors.AsType[*proc.ExitError](err); exited && limit.reached && opts.MaxDelete != nil {
		return res, limit.failure(opts.GetMaxDelete(), res.Stats.Deletes, opts.GetDryRun())
	}
	return res, r.outcome(err, pres, t, args[0])
}

// outcome maps the supervisor's result to the runner's error.
func (r *Runner) outcome(err error, pres proc.Result, t *tracker, cmd string) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*proc.CanceledError](err); ok {
		return err
	}
	if _, ok := errors.AsType[*proc.StartError](err); ok {
		return runner.Fail(syncrv1.JobErrorCode_JOB_ERROR_CODE_TOOL_UNAVAILABLE, fmt.Errorf("cannot start rclone: %w", err))
	}
	if _, ok := errors.AsType[*proc.ExitError](err); !ok {
		if pres.ExitCode == 0 {
			// rclone succeeded, but a grandchild kept its output open past
			// the grace period. The transfer is complete.
			r.cfg.Logger.Warn("rclone output not fully collected", "error", err.Error())
			return nil
		}
		return runner.Fail(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, err)
	}

	if rclonetool.ClassifyExit(pres.ExitCode).Success {
		return nil
	}
	return rclonetool.Failure(cmd, pres.ExitCode, t.diagnostics(), err)
}

// location validates loc and returns its rclone path.
func (r *Runner) location(role string, loc *syncrv1.Location, env *rcloneenv.Env) (string, error) {
	if loc == nil {
		return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, "%s is missing", role)
	}
	path := loc.GetPath()
	if strings.ContainsRune(path, 0) {
		return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, "%s path contains a NUL byte", role)
	}
	alias := loc.GetRemote()
	if alias == "" {
		resolved, err := r.cfg.Paths.Resolve(path)
		if err != nil {
			return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "%s: %w", role, err)
		}
		if strings.HasPrefix(resolved, "-") || !filepath.IsAbs(resolved) {
			// The policy returns absolute paths; never let anything else
			// through, as rclone would parse "name:" as a remote.
			return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "%s: path policy returned a non-absolute path", role)
		}
		return resolved, nil
	}
	if _, ok := env.BackendType(alias); !ok {
		return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, "%s remote %q is not defined in the job", role, alias)
	}
	return rcloneenv.RemotePath(alias, path), nil
}

// sideDirs are the local folders of one side of a job.
type sideDirs struct {
	// local is the path of a local location, "" for one on a remote.
	local string
	// union are the local upstreams of a union (rcloneenv.Env.LocalPaths),
	// joined with the location's path on it.
	union []string
}

func (d sideDirs) empty() bool { return d.local == "" && len(d.union) == 0 }

// localDirs returns the local folders of a validated location whose rclone
// path is path.
func localDirs(loc *syncrv1.Location, path string, env *rcloneenv.Env) sideDirs {
	if loc.GetRemote() == "" {
		return sideDirs{local: path}
	}
	return sideDirs{union: env.LocalPaths(loc.GetRemote(), loc.GetPath())}
}

// claim adds the local folders dirs of one side (role) to the job's claim,
// exclusively or not, and checks each once it is claimed (allowed): until
// then another job could change where the links on its path lead. A side
// rclone writes (writes) is then checked for links in it
// (PathPolicy.WriteAreas), and every folder those links lead to is claimed
// too, before it is checked. Errors: TEMPORARY when another job uses an
// overlapping folder, PATH_NOT_ALLOWED when a folder may not be used,
// written or checked, ctx's when it ended.
func (r *Runner) claim(ctx context.Context, claim *localfs.Claim, role string, dirs sideDirs, writes, exclusive bool) error {
	add := func(folder string) error { return claim.Add(folder, exclusive) }
	all := dirs.union
	if dirs.local != "" {
		all = []string{dirs.local}
	}
	for _, dir := range all {
		err := add(dir)
		if err == nil {
			err = r.allowed(dir, dirs.local == "")
		}
		if err == nil && writes {
			err = r.cfg.Paths.WriteAreas(ctx, dir, add)
		}
		switch {
		case err == nil:
		case errors.Is(err, localfs.ErrInUse):
			return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY, "%s: %w", role, err)
		case ctx.Err() != nil:
			return fmt.Errorf("rclone: not started: %w", context.Cause(ctx))
		default:
			return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "%s: %w", role, err)
		}
	}
	return nil
}

// allowed checks a local folder rclone uses against the path policy. The
// policy accepted a union's upstreams without the path a location adds to
// them, which can go through a link, so such a folder (union) must not hold
// what the worker keeps for its own use either: filters cannot keep rclone
// out of it there (rcloneenv.ReservedHolder refuses such an upstream).
func (r *Runner) allowed(dir string, union bool) error {
	if _, err := r.cfg.Paths.Resolve(dir); err != nil || !union {
		return err
	}
	held, err := localfs.Holds(dir, r.cfg.Reserved)
	if err == nil && held != "" {
		err = fmt.Errorf("%s holds %s, which the worker keeps for its own use", dir, held)
	}
	return err
}

// scratchDir creates the job's private directory under cfg.ScratchDir.
func (r *Runner) scratchDir(jobID string) (string, error) {
	if err := os.MkdirAll(r.cfg.ScratchDir, 0o700); err != nil {
		return "", fmt.Errorf("create scratch root: %w", err)
	}
	dir, err := os.MkdirTemp(r.cfg.ScratchDir, "rclone-"+safeName(jobID)+"-*")
	if err != nil {
		return "", fmt.Errorf("create job scratch dir: %w", err)
	}
	return dir, nil
}

// removeScratch removes the job's scratch directory. On Windows a handle
// that outlives rclone (an antivirus scan of a file it wrote) can delay this;
// proc.RemoveAll retries until it is released.
func (r *Runner) removeScratch(dir string) {
	if err := proc.RemoveAll(dir); err != nil {
		r.cfg.Logger.Warn("cannot remove job scratch dir", "dir", dir, "error", err.Error())
	}
}

// safeName keeps the characters of a job ID that are safe in a file name
// on every platform, at most 36 of them.
func safeName(id string) string {
	var b strings.Builder
	for _, c := range id {
		if b.Len() == 36 {
			break
		}
		if c == '-' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteRune(c)
		}
	}
	return b.String()
}
