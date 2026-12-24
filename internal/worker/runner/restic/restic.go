package restic

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

// Supervisor runs a child process. *proc.Supervisor implements it.
type Supervisor interface {
	Run(ctx context.Context, spec proc.Spec) (proc.Result, error)
}

// RemoteEnv turns the remotes of a job into the environment variables that
// define them for rclone (RCLONE_CONFIG_<ALIAS>_*). The implementation lives
// in internal/worker/rcloneenv; this package accepts only RCLONE_CONFIG_*
// names from it, so it can never override restic's own variables.
type RemoteEnv interface {
	Env(remotes []*syncrv1.RemoteDefinition) (map[string]string, error)
}

// PathPolicy enforces the worker's admin-configured local_roots. Resolve
// checks where path leads through symbolic links and returns it cleaned, as
// written, so that restic records the paths people chose, or an error if it
// is not allowed. It is applied to backup sources (one that is itself a link
// is backed up as the folder it leads to, engine.followLink), local
// repositories and restore targets. WriteAreas checks a folder restic (or the rclone it
// starts) writes into, a repository, for links that lead where jobs may
// not write, and visits each folder the tool can reach there. The
// implementation lives in internal/worker/localfs.
type PathPolicy interface {
	Resolve(path string) (string, error)
	WriteAreas(ctx context.Context, dir string, visit func(folder string) error) error
	HoldsFile(ctx context.Context, path string) (bool, error)
}

// LocalPather is what a RemoteEnv also implements when remotes can have
// local folders (*rcloneenv.Builder: a union's local upstreams). LocalPaths
// returns the local folders that remote alias of remotes uses at path. A
// repository there is checked for links like a local one.
type LocalPather interface {
	LocalPaths(remotes []*syncrv1.RemoteDefinition, alias, path string) ([]string, error)
}

// Config holds the dependencies of the restic runners.
type Config struct {
	// ResticPath and RclonePath are the pinned binaries.
	ResticPath string
	RclonePath string

	// Supervisor runs the restic child processes.
	Supervisor Supervisor
	// Remotes defines the job's remotes for rclone.
	Remotes RemoteEnv
	// Paths enforces local_roots.
	Paths PathPolicy

	// ScratchRoot is the directory under which each job gets a private
	// scratch directory (mode 0700), used as the child's temp directory and
	// removed when the job ends. ScratchRoot itself is the children's
	// working directory, so a process that outlives its job cannot keep the
	// job's directory busy (Windows refuses to remove a directory that is a
	// process's working directory).
	ScratchRoot string

	// CacheDir is the worker-controlled restic cache directory
	// (RESTIC_CACHE_DIR). Empty disables the cache (--no-cache), so restic
	// never writes to the worker user's own cache.
	CacheDir string

	// Reserved are the folders and files the worker keeps for its own use
	// (localfs.Policy.Reserved), which the path policy refuses: its data
	// directory with the folder of backups of remotes, its tools directory,
	// its config and TLS files. A backup of a folder that holds one leaves
	// it out, and a restore into one keeps out of it or is refused
	// (plan.go). Marked are those of them that hold a marker file named by
	// the value: a backup leaves them out with --exclude-if-present, which
	// matches every spelling of the folder; the others with --exclude
	// patterns, except on Windows, where such a backup is refused.
	Reserved []string
	Marked   map[string]string

	// Claims records the local folders the worker's running jobs use
	// (localfs.Claims). One value must be shared by every runner of the
	// worker; nil gives these runners their own.
	Claims *localfs.Claims

	// RemoteSources runs backups of a folder of a remote
	// (ResticBackup.remote_source, remote_source.go). The zero value makes
	// every such backup fail with TOOL_UNAVAILABLE.
	RemoteSources RemoteSources

	// Logger receives diagnostics (never secrets). Nil discards them.
	Logger *slog.Logger

	// whoami returns the host name and user name the worker's restic
	// writes into its locks (localIdentity; tests replace it).
	whoami func() (host, user string)
	// now is the clock that bounds a copy's listings after its job was
	// stopped (time.Now; tests replace it).
	now func() time.Time
}

// New returns one runner per restic job kind, ready for runner.Registry.Register.
func New(cfg Config) ([]runner.Runner, error) {
	e, err := newEngine(cfg)
	if err != nil {
		return nil, err
	}
	kinds := []struct {
		kind string
		plan planFunc
	}{
		{kindInit, planInit},
		{kindBackup, planBackup},
		{kindForget, planForget},
		{kindPrune, planPrune},
		{kindCheck, planCheck},
		{kindRestore, planRestore},
		{kindSnapshots, planSnapshots},
		{kindRepairIndex, planRepairIndex},
		{kindForgetSnapshots, planForgetSnapshots},
		{kindTag, planTag},
	}
	runners := make([]runner.Runner, 0, len(kinds)+3)
	for _, k := range kinds {
		kr := &kindRunner{e: e, kind: k.kind, plan: k.plan}
		if k.kind == kindBackup {
			runners = append(runners, &backupRunner{kindRunner: kr})
			continue
		}
		runners = append(runners, kr)
	}
	runners = append(runners, &deleteRunner{e: e}, &unlockRunner{e: e}, &copyRunner{e: e})
	return runners, nil
}

func newEngine(cfg Config) (*engine, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	rcloneOpts, err := rcloneOptions(cfg.RclonePath, rcloneArgs())
	if err != nil {
		return nil, fmt.Errorf("restic: Config.RclonePath: %w", err)
	}
	if cfg.Claims == nil {
		cfg.Claims = &localfs.Claims{}
	}
	if cfg.whoami == nil {
		cfg.whoami = localIdentity
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	e := &engine{cfg: cfg, goos: runtime.GOOS, log: cfg.Logger, rcloneOpts: rcloneOpts}
	if e.log == nil {
		e.log = slog.New(slog.DiscardHandler)
	}
	return e, nil
}

// localIdentity is the host name and user name restic gives the locks it
// makes on this worker (repository.newLock: os.Hostname, user.Current), "" for
// what it cannot read.
func localIdentity() (host, username string) {
	host, _ = os.Hostname()
	if u, err := user.Current(); err == nil {
		username = u.Username
	}
	return host, username
}

// engine is the state shared by the per-kind runners and the Prober:
// configuration only, so it is safe for concurrent jobs.
type engine struct {
	cfg  Config
	goos string
	log  *slog.Logger
	// rcloneOpts are the restic flags that start rclone (see rcloneOptions).
	rcloneOpts []string
}

// kindRunner is the runner.Runner of one restic job kind.
type kindRunner struct {
	e    *engine
	kind string
	plan planFunc
}

// Kind implements runner.Runner.
func (r *kindRunner) Kind() string { return r.kind }

// Run implements runner.Runner.
func (r *kindRunner) Run(ctx context.Context, job runner.Job, emit runner.EmitFunc) (runner.Result, error) {
	res := runner.Result{ExitCode: -1}
	if job.Spec == nil {
		return res, invalid("job has no spec")
	}
	if !jobIDPattern.MatchString(job.ID) {
		return res, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "invalid job ID %q", job.ID)
	}
	// Every error leaving this method is scrubbed of the job's secrets.
	secrets := secretsOf(job.Spec)
	cmd, err := r.plan(r.e, job.Spec)
	if err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	claim := r.e.cfg.Claims.Take(r.kind)
	defer claim.Release()
	x := execution{
		kind: r.kind, scratch: "restic-" + job.ID, logID: job.ID,
		remotes: job.Spec.GetRemotes(), cmd: cmd, emit: emit, secrets: secrets, claim: claim,
	}
	gone, err := r.e.dropGone(ctx, &x, cmd.repo, namedSnapshots(job.Spec))
	if err != nil {
		return res, err
	}
	res, s, sc, err := r.e.execJob(ctx, x)
	s.gone = gone
	if err == nil && res.Output == nil {
		var out *syncrv1.JobOutput
		if out, err = s.output(job.Spec); err != nil {
			if _, ok := errors.AsType[*runner.Error](err); !ok {
				err = runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "restic %s: %w", cmd.verb, err)
			}
		} else {
			res.Warnings = append(res.Warnings, s.warnings()...)
		}
		res.Output = out
	}
	forget := r.kind == kindForget || r.kind == kindForgetSnapshots
	forgot := forget && (s.prunePlanFailed() || s.removalFailed(res.ExitCode))
	if err != nil && (forgot || len(s.tagChanges) > 0) {
		// The forget removed its snapshots before the prune stopped in its
		// checks, or all but those restic could not remove; or the tag gave
		// some snapshots new IDs before restic met one it could not load:
		// that stands, and the job reports it.
		if out, oerr := s.output(job.Spec); oerr == nil && (!forget || removedAny(out)) {
			res.Output, res.Kept = out, true
			res.Warnings = append(res.Warnings, s.warnings()...)
		}
	}
	if err != nil && !runner.Canceled(err) {
		err = sc.Error(err)
	}
	for i, w := range res.Warnings {
		res.Warnings[i] = sc.String(w)
	}
	res.Warnings = runner.LimitWarnings(res.Warnings)
	return res, err
}

// removedAny reports whether out, a forget's, names a removed snapshot.
func removedAny(out *syncrv1.JobOutput) bool {
	return len(out.GetResticForget().GetRemovedSnapshotIds())+len(out.GetResticForgetSnapshots().GetRemovedSnapshotIds()) > 0
}

// unlockRunner executes restic_unlock: runs restic unlock [--remove-all],
// which says how many locks it removed (removedLocks), then lists the
// locks that remain. Counting the locks before and after instead would
// hide a removal behind a lock another restic took meanwhile.
type unlockRunner struct{ e *engine }

// Kind implements runner.Runner.
func (r *unlockRunner) Kind() string { return kindUnlock }

// Run implements runner.Runner.
func (r *unlockRunner) Run(ctx context.Context, job runner.Job, emit runner.EmitFunc) (runner.Result, error) {
	start := time.Now()
	res := runner.Result{ExitCode: -1}
	if job.Spec == nil {
		return res, invalid("job has no spec")
	}
	if !jobIDPattern.MatchString(job.ID) {
		return res, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "invalid job ID %q", job.ID)
	}
	secrets := secretsOf(job.Spec)
	cmd, err := planUnlock(r.e, job.Spec)
	if err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	if _, _, err := r.e.repository(job.Spec.GetRemotes(), cmd.repo); err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	claim := r.e.cfg.Claims.Take(kindUnlock)
	defer claim.Release()
	scratch, cleanup, err := r.e.scratchDir("restic-"+job.ID, job.ID)
	if err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	defer cleanup()

	runStep := func(c command) (runner.Result, *session, error) {
		stepRes, s, sc, stepErr := r.e.exec(ctx, execution{
			kind: kindUnlock, dir: scratch, logID: job.ID,
			remotes: job.Spec.GetRemotes(), cmd: c, emit: emit, secrets: secrets, claim: claim,
		})
		if stepErr != nil && !runner.Canceled(stepErr) {
			stepErr = sc.Error(stepErr)
		}
		return stepRes, s, stepErr
	}
	unlockRes, sUnlock, err := runStep(cmd)
	if err != nil {
		unlockRes.Stats.Elapsed = time.Since(start)
		return unlockRes, err
	}
	removed := removedLocks(sUnlock.raw)

	afterRes, sAfter, err := runStep(listLocks(cmd.repo))
	if err != nil {
		afterRes.Stats.Elapsed = time.Since(start)
		return afterRes, err
	}
	remaining := len(lockIDs(sAfter.raw))

	res = afterRes
	res.Stats.Elapsed = time.Since(start)
	res.Output = &syncrv1.JobOutput{
		Output: &syncrv1.JobOutput_ResticUnlock{
			ResticUnlock: &syncrv1.ResticUnlockOutput{
				RemovedLocks:   int32(min(max(removed, 0), math.MaxInt32)),
				RemainingLocks: int32(min(remaining, math.MaxInt32)),
			},
		},
	}
	return res, nil
}

// execution is one restic invocation: a planned command with what it needs
// from its job or probe.
type execution struct {
	// kind selects how the session reads restic's output.
	kind string
	// scratch names the private directory created under ScratchRoot for the
	// invocation and removed after it. dir, if set, is used instead and is
	// left in place (the caller owns it).
	scratch string
	dir     string
	// workdir, if set, is restic's working directory instead of
	// ScratchRoot: the folder a backup of a remote backs up as ".".
	workdir string
	// logID identifies the job or probe in diagnostics.
	logID   string
	remotes []*syncrv1.RemoteDefinition
	cmd     command
	emit    runner.EmitFunc
	secrets []string
	// stdout, if set, reads restic's standard output instead of the
	// session, which still reads standard error (where restic --json
	// writes its errors); with chunks, in pieces as restic writes them
	// rather than lines (proc.Spec.StdoutChunks). grace, if positive,
	// bounds how long restic may take to stop once ctx ends
	// (proc.Spec.GracePeriod). The probes that walk whole trees use them.
	stdout func(proc.Line)
	chunks bool
	grace  time.Duration
	// claim, set for jobs, records the local folders the invocation uses
	// (checkLocal); probes leave it nil.
	claim *localfs.Claim
}

// exec runs a planned command. It returns the session that read restic's
// output and the scrubber for every secret of the run, with which that
// output was scrubbed and with which the caller must scrub what it returns.
// The session is never nil.
func (e *engine) exec(ctx context.Context, x execution) (runner.Result, *session, *scrub.Scrubber, error) {
	res := runner.Result{ExitCode: -1}
	sc := scrub.New(x.secrets)
	emit := x.emit
	if emit == nil {
		emit = func(runner.Progress) {}
	}
	s := newSession(x.kind, emit, sc)
	s.collect = x.cmd.collect
	s.ls = x.cmd.ls
	s.listing = x.cmd.listing
	cmd := x.cmd

	repo, viaRclone, err := e.repository(x.remotes, cmd.repo)
	if err != nil {
		return res, s, sc, err
	}
	var from string
	fromViaRclone := false
	if cmd.fromRepo != nil {
		if from, fromViaRclone, err = e.repositoryAs("source repository", x.remotes, cmd.fromRepo); err != nil {
			return res, s, sc, err
		}
	}
	if err := e.checkLocal(ctx, x, repo, viaRclone, from, fromViaRclone); err != nil {
		return res, s, sc, err
	}
	if err := e.checkEmpty(ctx, cmd, s); err != nil {
		return res, s, sc, err
	}
	env, err := e.baseEnv(x.remotes, cmd.repo.GetPassword(), viaRclone || fromViaRclone)
	if err != nil {
		return res, s, sc, err
	}
	if cmd.fromRepo != nil {
		env["RESTIC_FROM_PASSWORD"] = cmd.fromRepo.GetPassword()
	}
	if obscured := obscuredSecrets(x.remotes, env); len(obscured) > 0 {
		sc = scrub.New(append(slices.Clip(x.secrets), obscured...))
		s.sc = sc
	}

	scratch := x.dir
	if scratch == "" {
		var cleanup func()
		if scratch, cleanup, err = e.scratchDir(x.scratch, x.logID); err != nil {
			return res, s, sc, err
		}
		defer cleanup()
	}
	for _, name := range []string{"TMPDIR", "TEMP", "TMP"} {
		env[name] = scratch
	}

	patterns, err := e.patternFiles(scratch, cmd)
	if err != nil {
		return res, s, sc, err
	}

	argv := []string{"--repo=" + repo}
	if viaRclone || fromViaRclone {
		// restic gives --from-repo the same extended options.
		argv = append(argv, e.rcloneOpts...)
	}
	if !cmd.plain {
		argv = append(argv, "--json")
	}
	if e.cfg.CacheDir == "" || cmd.noCache {
		argv = append(argv, "--no-cache")
	}
	argv = append(argv, cmd.global...)
	argv = append(argv, cmd.verb)
	if from != "" {
		argv = append(argv, "--from-repo="+from)
	}
	argv = append(argv, patterns...)
	argv = append(argv, cmd.args...)

	stdout := s.stdout
	if x.stdout != nil {
		stdout = x.stdout
	}
	workdir := e.cfg.ScratchRoot
	if x.workdir != "" {
		workdir = x.workdir
	}
	pres, err := e.cfg.Supervisor.Run(ctx, proc.Spec{
		Path:         e.cfg.ResticPath,
		Args:         argv,
		Dir:          workdir,
		Env:          env,
		Stdout:       stdout,
		Stderr:       s.stderr,
		StdoutChunks: x.chunks,
		GracePeriod:  x.grace,
	})
	res.ExitCode = pres.ExitCode
	res.Stats = s.stats()

	switch {
	case err == nil:
	case runner.Canceled(err):
		return res, s, sc, err
	default:
		if exitErr, ok := errors.AsType[*proc.ExitError](err); ok {
			res, err := e.exitFailure(res, x.kind, cmd, exitErr.ExitCode, s)
			return res, s, sc, err
		}
		if pres.ExitCode != exitOK || !errors.Is(err, exec.ErrWaitDelay) {
			return res, s, sc, err // *proc.StartError and other collection errors
		}
		// restic succeeded, but a process it started (rclone) kept the
		// output pipes open past the grace period. restic's own output is
		// complete, so the run is judged by it like any other.
		e.log.Warn("restic output not fully collected", "job_id", x.logID, "error", err.Error())
	}
	return res, s, sc, nil
}

// checkLocal checks the local folders of an invocation and records them in
// its claim (a job's; probes have none). Each folder is claimed first and
// then checked against the path policy again, although the command was
// planned with an accepted path: until it is claimed, a restore or a move
// could change where the links on its path lead.
//
//   - a repository restic may write (every command without --no-lock), a
//     local one or a union's local upstreams, is checked for links that
//     lead where jobs may not write (PathPolicy.WriteAreas), and each
//     folder restic or rclone can reach there is claimed, before it is
//     checked; the links in a repository read with --no-lock are not
//     looked at. A union's upstreams joined with the repository's path on
//     it must not hold what the worker keeps for its own use
//     (checkUnionDir);
//   - so is a copy's source (from, fromViaRclone): restic only reads its
//     snapshots, but writes its lock file into it, as a check or a restore
//     does into their repository. The repository an init copies the
//     chunker parameters of is opened without a lock, like one read with
//     --no-lock;
//   - a backup's paths are claimed;
//   - a restore's target is claimed exclusively: restic recreates the
//     snapshot's links there, so no other job may use an overlapping
//     folder meanwhile. It is not checked for links: restic replaces a
//     link it finds where it restores an item, and never writes through
//     one.
//
// Errors: TEMPORARY when another job uses an overlapping folder, or changed
// where a path leads (recheck), PATH_NOT_ALLOWED when a folder may not be
// used, written or checked, ctx's when it ended.
func (e *engine) checkLocal(ctx context.Context, x execution, repo string, viaRclone bool, from string, fromViaRclone bool) error {
	add := func(exclusive bool) func(string) error {
		return func(folder string) error {
			if x.claim == nil {
				return nil
			}
			return x.claim.Add(folder, exclusive)
		}
	}
	fail := func(what string, err error) error {
		switch {
		case errors.Is(err, localfs.ErrInUse):
			return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY, "%s: %w", what, err)
		case ctx.Err() != nil:
			return fmt.Errorf("restic: not started: %w", context.Cause(ctx))
		}
		return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "%s: %w", what, err)
	}
	cmd := x.cmd
	readOnly := slices.Contains(cmd.global, "--no-lock")
	checkRepo := func(what string, r *syncrv1.ResticRepository, value string, viaRclone, readOnly bool) error {
		dirs := []string{value}
		if viaRclone {
			loc := r.GetLocation()
			var err error
			if dirs, err = e.unionDirs(x.remotes, loc.GetRemote(), loc.GetPath()); err != nil {
				return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, "%s remote: %w", what, err)
			}
		}
		for _, dir := range dirs {
			err := add(false)(dir)
			if err == nil && viaRclone {
				err = e.checkUnionDir(dir)
			} else if err == nil {
				_, err = e.cfg.Paths.Resolve(dir)
			}
			if err == nil && !readOnly {
				err = e.cfg.Paths.WriteAreas(ctx, dir, add(false))
			}
			if err != nil {
				return fail(what, err)
			}
		}
		return nil
	}
	if err := checkRepo("repository", cmd.repo, repo, viaRclone, readOnly); err != nil {
		return err
	}
	if cmd.fromRepo != nil {
		if err := checkRepo("source repository", cmd.fromRepo, from, fromViaRclone, readOnly || cmd.verb == "init"); err != nil {
			return err
		}
	}
	for _, p := range cmd.reads {
		if err := add(false)(p.use); err != nil {
			return fail(p.what, err)
		}
		if err := e.recheck(p); err != nil {
			return err
		}
	}
	if cmd.target != nil {
		if err := add(true)(cmd.target.use); err != nil {
			return fail(cmd.target.what, err)
		}
		return e.recheck(*cmd.target)
	}
	return nil
}

// checkEmpty refuses (SOURCE_EMPTY) a backup of worker paths none of which
// holds anything but folders, unless the job allows it: a drive that is
// not mounted leaves an empty mount point, restic saves it without an
// error, and a few such snapshots push the real ones out of retention.
// When only some of the paths are empty, the backup runs and s names them
// in its warnings. A path that does not exist holds no file either (an
// unplugged drive can take its mount point along): beside an empty one it
// does not make the backup worth a snapshot. When every path is missing,
// restic refuses by itself, and what cannot be read may hold files and is
// restic's to report. It looks at the claimed paths, before restic starts,
// and stops at the first file of each.
func (e *engine) checkEmpty(ctx context.Context, cmd command, s *session) error {
	if cmd.allowEmpty || len(cmd.reads) == 0 {
		return nil
	}
	var empty, missing []string
	files := false
	for _, p := range cmd.reads {
		holds, err := e.cfg.Paths.HoldsFile(ctx, p.use)
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("restic: not started: %w", context.Cause(ctx))
		case errors.Is(err, fs.ErrNotExist):
			if !slices.Contains(missing, p.use) {
				missing = append(missing, p.use)
			}
		case err != nil || holds:
			files = true
		case !slices.Contains(empty, p.use):
			empty = append(empty, p.use)
		}
	}
	if files || len(empty) == 0 {
		s.emptyPaths, s.expectFiles = empty, true
		return nil
	}
	what := fmt.Sprintf("%q holds no file, at any depth", empty[0])
	if len(empty) > 1 {
		what = fmt.Sprintf("%q and %d more hold no file, at any depth", empty[0], len(empty)-1)
	}
	switch n := len(missing); {
	case n == 1:
		what += fmt.Sprintf(", and %q does not exist", missing[0])
	case n > 1:
		what += fmt.Sprintf(", and %q and %d more do not exist", missing[0], n-1)
	}
	return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY,
		"nothing to back up: %s, so no snapshot was made (empty snapshots would push real ones out of retention). "+
			"Check that the drive is mounted and the path is right; if the folder may be empty, allow it in the backup's options", what)
}

// unionDirs returns the local folders that the remote alias of remotes uses
// at path: a union's local upstreams, joined with path (LocalPather); none
// for other remotes.
func (e *engine) unionDirs(remotes []*syncrv1.RemoteDefinition, alias, path string) ([]string, error) {
	lp, ok := e.cfg.Remotes.(LocalPather)
	if !ok {
		return nil, nil
	}
	return lp.LocalPaths(remotes, alias, path)
}

// checkUnionDir checks a union's local upstream joined with a path on the
// union. The path policy accepted only the upstream, and the path can go
// through a link in it: the folder it leads to must be allowed too, and
// must not hold what the worker keeps for its own use, which no filter
// keeps rclone out of there.
func (e *engine) checkUnionDir(dir string) error {
	if _, err := e.cfg.Paths.Resolve(dir); err != nil {
		return err
	}
	held, err := localfs.Holds(dir, e.reservedPaths())
	if err == nil && held != "" {
		err = fmt.Errorf("%s holds %s, which the worker keeps for its own use", dir, held)
	}
	return err
}

// exitFailure maps a non-zero restic exit to the job outcome of cmd. A
// backup that exits with 3 created a snapshot and so counts as succeeded
// with warnings.
func (e *engine) exitFailure(res runner.Result, kind string, cmd command, code int, s *session) (runner.Result, error) {
	verb := cmd.verb
	if kind == kindBackup && code == exitIncomplete && s.backup != nil {
		out, err := s.backupOutput(nil)
		if err == nil {
			res.Output = out
			// The unreadable items were reported as errors; make sure the
			// warning is visible even if restic did not list them.
			res.Stats.Errors = max(res.Stats.Errors, 1)
			res.Warnings = incompleteWarnings(s)
			return res, nil
		}
	}
	// detail is scrubbed whole before it is shortened.
	detail := s.detail()
	switch {
	case code == exitLocked:
		// Who holds the lock, in one line.
		if holder, ok := lockHolder(s.exitMessage()); ok {
			detail = holder
		}
	case code == exitFatal && s.indexRepairNeeded(verb):
		e := &ExitError{Verb: verb, ExitCode: code, Message: s.sc.Clip(s.indexRepairDetail(), maxFailureDetail)}
		return res, runner.Fail(syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED, e)
	case code == exitWrongPassword && cmd.fromRepo != nil && verb == "init":
		// The new repository has no key yet: only the other one's password
		// can be wrong.
		detail += "; it is the password of the repository whose chunker parameters are copied"
	case code == exitWrongPassword && cmd.fromRepo != nil:
		// restic opens the source first, but says the same of either.
		detail += "; it is the password of the source or of the destination repository (restic does not say which)"
	}
	return res, failure(verb, code, s.sc.Clip(detail, maxFailureDetail))
}

// incompleteWarnings describes a backup that exited with code 3: how many
// items could not be read, then the first few reasons restic gave.
func incompleteWarnings(s *session) []string {
	n := max(s.unreadable(), 1)
	noun := "items"
	if n == 1 {
		noun = "item"
	}
	warnings := []string{fmt.Sprintf("%d %s could not be read; the snapshot is incomplete", n, noun)}
	warnings = append(warnings, s.emptyPathWarnings()...)
	return append(warnings, s.itemErrors...)
}

// baseEnv builds the child's variables: the job's remotes (RCLONE_CONFIG_*
// only), the repository password and the restic tuning variables.
func (e *engine) baseEnv(remotes []*syncrv1.RemoteDefinition, password string, viaRclone bool) (map[string]string, error) {
	env := map[string]string{
		"RESTIC_PASSWORD": password,
		// One status line per second, matching the controller's sampling.
		"RESTIC_PROGRESS_FPS": "1",
	}
	if e.cfg.CacheDir != "" {
		env["RESTIC_CACHE_DIR"] = e.cfg.CacheDir
	}
	if !viaRclone {
		return env, nil
	}
	remote, err := e.cfg.Remotes.Env(remotes)
	if err != nil {
		return nil, invalid("define remotes: %w", err)
	}
	for k, v := range remote {
		if !strings.HasPrefix(strings.ToUpper(k), "RCLONE_CONFIG_") {
			return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL,
				"remote environment variable %q is not an RCLONE_CONFIG_ variable", k)
		}
		env[k] = v
	}
	return env, nil
}

// scratchDir creates the private directory name under ScratchRoot and
// returns it with a function that removes it.
//
// The directory is restic's temporary directory, and so also that of the
// rclone process restic starts for an rclone: repository; their working
// directory is ScratchRoot. Should a process of the job outlive it (the
// supervisor stops the whole tree, but on Windows only where it could set
// up a Job Object), it may still hold files of the directory open when the
// job ends (or when a job with the same ID starts): proc.RemoveAll retries
// until it lets go.
func (e *engine) scratchDir(name, logID string) (string, func(), error) {
	root := e.cfg.ScratchRoot
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "create scratch root: %w", err)
	}
	dir := filepath.Join(root, name)
	if err := proc.RemoveAll(dir); err != nil { // left over from a crashed worker or a lingering rclone
		return "", nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "clear scratch directory: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "create scratch directory: %w", err)
	}
	cleanup := func() {
		if err := proc.RemoveAll(dir); err != nil {
			e.log.Warn("cannot remove scratch directory", "job_id", logID, "dir", dir, "error", err.Error())
		}
	}
	return dir, cleanup, nil
}
