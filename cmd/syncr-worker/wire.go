package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/bisyncstate"
	workerconfig "github.com/Zeptiny/Syncr/internal/worker/config"
	"github.com/Zeptiny/Syncr/internal/worker/hooks"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/mount"
	"github.com/Zeptiny/Syncr/internal/worker/paths"
	"github.com/Zeptiny/Syncr/internal/worker/probe"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/rcloneenv"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/rclone"
	"github.com/Zeptiny/Syncr/internal/worker/runner/restic"
	"github.com/Zeptiny/Syncr/internal/worker/sourcestate"
	"github.com/Zeptiny/Syncr/internal/worker/tools"
)

// maxToolLineBytes is the longest line of tool output the supervisor
// delivers whole. restic prints its snapshot list and the forget result as a
// single JSON line that grows with the repository, so the supervisor's 1 MiB
// default is too small for a repository with many snapshots.
const maxToolLineBytes = 32 << 20

// Tool names as pinned in the manifest.
const (
	toolRclone = "rclone"
	toolRestic = "restic"
)

// workerDeps are the process-level inputs of buildWorker that tests replace.
type workerDeps struct {
	// paths locates the default data directory.
	paths paths.Env
	// bundledDir is searched for tools shipped next to the executable; empty
	// disables the bundled provider.
	bundledDir string
	// tools overrides the manifest, the network and the version runner.
	tools toolsOverrides
	// detectMount finds out whether the worker can mount remotes; nil
	// means (*mount.Mounter).Detect.
	detectMount func(ctx context.Context, m *mount.Mounter, opts mount.DetectOptions) (ok bool, reason string)
	// sweepMounts unmounts stale remote mounts at startup before touching
	// the data directory or resolving tools; nil means mount.SweepStale.
	sweepMounts func(ctx context.Context, sup mount.Starter, dir string, log *slog.Logger) ([]string, error)
	// cleanStart, if set, removes what earlier runs left in the data
	// directory (scratch files) and next to the binary, right after the
	// mount sweep; nil cleans nothing (tests).
	cleanStart func(dataDir string, log *slog.Logger)
	// configFile is the config file the worker read, if any. Jobs may not
	// use it (reservedPaths).
	configFile string
}

// worker is the assembled job-execution side of the worker: everything the
// link (startLink) needs to run jobs.
type worker struct {
	// registry holds the runners of every job kind this worker executes.
	registry *runner.Registry
	// tools are the verified rclone and restic binaries, by tool name.
	tools map[string]tools.Resolved
	// supervisor starts all child processes.
	supervisor *proc.Supervisor
	// policy is the local_roots policy shared by the runners.
	policy *localfs.Policy
	// claims records the local folders of the running jobs, shared by the
	// runners (localfs.Claims).
	claims *localfs.Claims
	// probes runs the short operations the controller asks for over the
	// link (folder listings, remote tests, restic's snapshot listings),
	// with the runners' binaries, remote definitions and local_roots.
	probes *probe.Executor
	// hooks are the commands of the configuration that jobs may run
	// around their operation, by name. Never nil; it may be empty.
	hooks *hooks.Set
	// bisync is the state of two-way syncs (<data_dir>/bisync), shared by
	// their runner and the pruner (startBackground).
	bisync *bisyncstate.Store
	// sources keeps the mirrors and mount points of backups of remotes
	// (<data_dir>/sources), shared by the restic runner and the pruner.
	sources *sourcestate.Store
	// mounter mounts remotes for backups and sweeps stale mounts.
	mounter *mount.Mounter
	// remoteSources says how the worker can read a folder of a remote
	// (Hello.remote_sources), and remoteCfg is its configuration.
	remoteSources *syncrv1.RemoteSourceSupport
	remoteCfg     workerconfig.RemoteSourcesConfig
	// dataDir, scratchDir and cacheDir are the directories in use.
	dataDir, scratchDir, cacheDir string
}

// buildWorker wires the worker from cfg: it resolves the pinned tools,
// builds the local_roots policy and the process supervisor, and registers
// the rclone runners (transfers and two-way syncs) and the restic runners,
// and builds the probe executor
// over the same tools and the configured hooks over the same supervisor. It
// creates the data, scratch and
// cache directories. Every failure is returned with an explanation an
// operator can act on; nothing is started.
func buildWorker(ctx context.Context, cfg workerconfig.Config, deps workerDeps, log *slog.Logger) (*worker, error) {
	dataDir, err := resolveDataDir(cfg, deps.paths)
	if err != nil {
		return nil, err
	}
	w := &worker{
		dataDir:    dataDir,
		scratchDir: paths.ScratchDir(dataDir),
		cacheDir:   paths.CacheDir(dataDir),
		supervisor: proc.New(proc.Options{MaxLineBytes: maxToolLineBytes, InterruptHelper: interruptHelper(log), Logger: log}),
	}
	// Sweep stale remote mounts before touching anything else under dataDir
	// or resolving tools (ADR 0020): stat on a hung FUSE mount blocks.
	if w.sources, err = sourcestate.New(sourcestate.Config{Root: paths.SourcesDir(w.dataDir)}); err != nil {
		return nil, fmt.Errorf("set up the folder of backups of remotes: %w", err)
	}
	mlog := log.With("component", "mount")
	sweep := deps.sweepMounts
	if sweep == nil {
		sweep = mount.SweepStale
	}
	swept, sweepErr := sweep(ctx, w.supervisor, w.sources.MountsDir(), mlog)
	if len(swept) > 0 {
		mlog.Warn("unmounted remotes that an earlier worker process left mounted", "mount_points", swept)
	}
	if sweepErr != nil {
		mlog.Warn("could not unmount every remote an earlier worker process left mounted; the next mount there tries again", "error", sweepErr.Error())
	}
	if deps.cleanStart != nil {
		deps.cleanStart(w.dataDir, log)
	}

	resticCache := filepath.Join(w.cacheDir, "restic")
	for _, dir := range []string{w.scratchDir, resticCache} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create worker directory %s: %w (set data_dir or SYNCR_DATA_DIR to a directory this user can write)", dir, err)
		}
	}
	toolsDir := cfg.Tools.Dir
	if toolsDir == "" {
		toolsDir = paths.ToolsDir(dataDir)
	}
	log.Info("worker directories", "data_dir", dataDir, "scratch_dir", w.scratchDir, "cache_dir", w.cacheDir, "tools_dir", toolsDir)

	w.policy, err = localfs.NewPolicy(cfg.LocalRoots)
	if err != nil {
		return nil, fmt.Errorf("local_roots: %w", err)
	}
	// The worker's own folders and files are no job's, probe's or folder
	// listing's business, even inside local_roots: the data directory holds
	// other users' mirrors and the state of their two-way syncs, the tools
	// directory the binaries the worker runs, and the config and TLS files
	// the worker's secret and key.
	if err := writeDataMarker(dataDir); err != nil {
		return nil, err
	}
	if w.policy, err = w.policy.Reserve(reservedPaths(cfg, dataDir, toolsDir, deps.configFile)...); err != nil {
		return nil, fmt.Errorf("local_roots: %w", err)
	}
	w.claims = &localfs.Claims{}
	if roots := w.policy.Roots(); len(roots) == 0 {
		log.Warn("no local_roots configured: jobs cannot read or write local paths; " +
			"set local_roots (SYNCR_LOCAL_ROOTS) to the directories jobs may use")
	} else {
		log.Info("local roots", "roots", roots, "reserved", w.policy.Reserved())
		for _, root := range roots {
			for _, r := range w.policy.Reserved() {
				if overlap, err := localfs.Overlap(root, r); err == nil && overlap && len(insideOf(root, r)) == 0 {
					log.Warn("a local root is, or lies inside, a folder the worker keeps for its own use; jobs cannot use it",
						"root", root, "reserved", r)
				}
			}
		}
	}

	w.tools, err = resolveTools(ctx, cfg, deps, w.supervisor, toolsDir, log)
	if err != nil {
		return nil, err
	}

	if err := setupRemoteSources(ctx, w, cfg.RemoteSources, deps, log); err != nil {
		return nil, err
	}

	w.registry = runner.NewRegistry()
	if err := registerRunners(w, resticCache, log); err != nil {
		return nil, err
	}
	if w.hooks, err = buildHooks(cfg.Hooks, w.supervisor, log); err != nil {
		return nil, err
	}
	return w, nil
}

// reservedPaths returns what the worker keeps for its own use, which no
// job, probe or folder listing may use even inside local_roots
// (localfs.Policy.Reserve): the data directory (with the folder of backups
// of remotes, the state of two-way syncs, the scratch space, the restic
// cache, the logs and, by default, the tools, the TLS files and, on
// Windows and in the image, the config file), and the tools directory,
// the config file and the TLS files where they lie outside it. A path
// that is not absolute is made so; one that cannot be is left out.
func reservedPaths(cfg workerconfig.Config, dataDir, toolsDir, configFile string) []string {
	out := []string{dataDir}
	for _, p := range []string{toolsDir, configFile, cfg.Link.TLSCertFile, cfg.Link.TLSKeyFile, cfg.Link.ControllerCAFile} {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(out, func(o string) bool { return o == abs || len(insideOf(o, abs)) > 0 }) {
			continue
		}
		out = append(out, abs)
	}
	return out
}

// insideOf returns how outer holds inner (localfs.Inside), or nil when it
// does not or they cannot be compared.
func insideOf(outer, inner string) []localfs.RelPath {
	rels, err := localfs.Inside(outer, inner)
	if err != nil {
		return nil
	}
	return rels
}

// writeDataMarker writes the marker file (paths.DataMarkerName) into the
// data directory if it is missing: a backup of a folder that holds the
// data directory leaves it out with --exclude-if-present, whatever
// spelling of the path reaches it.
func writeDataMarker(dataDir string) error {
	marker := filepath.Join(dataDir, paths.DataMarkerName)
	if _, err := os.Lstat(marker); err == nil {
		return nil
	}
	if err := os.WriteFile(marker, []byte(dataMarkerText), 0o600); err != nil {
		return fmt.Errorf("write %s: %w (set data_dir or SYNCR_DATA_DIR to a directory this user can write)", marker, err)
	}
	return nil
}

// dataMarkerText is the content of the data directory's marker file, for
// whoever finds it.
const dataMarkerText = "This folder is the data directory of a Syncr worker. Backups made by the worker leave it out.\n"

// mirrorOffReason is the reason when the configuration turns mirrors off.
const mirrorOffReason = "remote_sources.mirror is off in worker.yaml"

// setupRemoteSources finishes setting up backups of a folder of a remote
// once tools are resolved: it builds the mounter over the pinned rclone,
// ensures the mounts folder and its .syncr-sources marker exist (stale
// mounts were already swept before touching the data directory), and probes
// whether this machine can mount (static checks and, with mount: auto, a
// trial mount) so Hello reports it.
func setupRemoteSources(ctx context.Context, w *worker, cfg workerconfig.RemoteSourcesConfig, deps workerDeps, log *slog.Logger) error {
	var err error
	w.remoteCfg = cfg
	mlog := log.With("component", "mount")
	if w.mounter, err = mount.New(mount.Config{Rclone: w.tools[toolRclone].Path, Supervisor: w.supervisor, Logger: mlog}); err != nil {
		return fmt.Errorf("set up mounting: %w", err)
	}
	// The folder exists from now on (the trial mounts in it), with the
	// marker file that keeps backups and copies of a folder holding it out
	// of it.
	if perr := w.sources.Prepare(w.sources.MountsDir()); perr != nil {
		return fmt.Errorf("prepare the folder of backups of remotes: %w (set data_dir or SYNCR_DATA_DIR to a directory this user can write)", perr)
	}

	detect := deps.detectMount
	if detect == nil {
		detect = func(ctx context.Context, m *mount.Mounter, opts mount.DetectOptions) (bool, string) {
			return m.Detect(ctx, opts)
		}
	}
	ok, reason := detect(ctx, w.mounter, mount.DetectOptions{
		Off:        cfg.Mount == workerconfig.MountOff,
		Trial:      cfg.Mount == workerconfig.MountAuto,
		MountsDir:  w.sources.MountsDir(),
		ScratchDir: filepath.Join(w.scratchDir, "mount"),
	})
	w.remoteSources = &syncrv1.RemoteSourceSupport{Mirror: cfg.Mirror, Mount: ok, MountReason: mount.Reason(reason)}
	if !cfg.Mirror {
		w.remoteSources.MirrorReason = mirrorOffReason
	}
	if ok {
		w.remoteSources.MountReason = ""
	}
	log.Info("backups of remotes", "mirror", cfg.Mirror, "mount", ok, "mount_reason", w.remoteSources.GetMountReason(),
		"sources_dir", w.sources.Root())
	return nil
}

// resticMounter adapts *mount.Mounter to the restic runner's port.
type resticMounter struct{ m *mount.Mounter }

// Mount implements restic.Mounter.
func (a resticMounter) Mount(ctx context.Context, req mount.Request) (restic.Mounted, error) {
	mt, err := a.m.Mount(ctx, req)
	if err != nil {
		return nil, err
	}
	return mt, nil
}

// interruptHelper returns the program that interrupts a child on Windows:
// the worker itself (main calls proc.InterruptMain).
func interruptHelper(log *slog.Logger) string {
	self, err := os.Executable()
	if err != nil {
		log.Warn("cannot find the worker's own executable; a mount is stopped by killing rclone on Windows", "error", err.Error())
		return ""
	}
	return self
}

// buildHooks returns the hooks of the configuration over the supervisor
// that runs the tools, so they get the same minimal environment, the same
// stop and the same end as the worker's other children. It logs their
// names, and a warning for each whose program cannot be found now: such a
// hook fails the jobs that name it, which is easier to fix before the first
// backup needs it.
func buildHooks(configured map[string]workerconfig.HookConfig, sup *proc.Supervisor, log *slog.Logger) (*hooks.Set, error) {
	defs := make([]hooks.Definition, 0, len(configured))
	for _, name := range slices.Sorted(maps.Keys(configured)) {
		h := configured[name]
		defs = append(defs, hooks.Definition{
			Name: name, Description: h.Description, Command: h.Command, Timeout: h.EffectiveTimeout(), Env: h.Env,
		})
	}
	set, err := hooks.New(hooks.Config{Definitions: defs, Supervisor: sup})
	if err != nil {
		return nil, fmt.Errorf("hooks: %w", err)
	}
	if len(defs) == 0 {
		return set, nil
	}
	log.Info("hooks", "hooks", set.Names())
	unusable := set.Unusable()
	for _, name := range slices.Sorted(maps.Keys(unusable)) {
		log.Warn("the program of a hook was not found: jobs that name the hook will fail until it is there",
			"hook", name, "program", configured[name].Command[0], "error", unusable[name].Error())
	}
	return set, nil
}

// resolveDataDir returns cfg.DataDir or the platform default.
func resolveDataDir(cfg workerconfig.Config, env paths.Env) (string, error) {
	if cfg.DataDir != "" {
		return cfg.DataDir, nil
	}
	dir, err := paths.DataDir(paths.DefaultMode(env), env)
	if err != nil {
		return "", fmt.Errorf("find the worker data directory: %w (set data_dir or SYNCR_DATA_DIR)", err)
	}
	return dir, nil
}

// resolveTools finds and verifies rclone and restic, logging where each came
// from and any candidate that was found but rejected. It reports every
// missing tool at once.
func resolveTools(ctx context.Context, cfg workerconfig.Config, deps workerDeps, sup *proc.Supervisor, toolsDir string, log *slog.Logger) (map[string]tools.Resolved, error) {
	var versionRunner tools.Runner = sup
	if deps.tools.runner != nil {
		versionRunner = deps.tools.runner
	}
	manifest := deps.tools.pinned()
	resolver, err := tools.New(tools.Config{
		Manifest: manifest,
		Configured: map[string]string{
			toolRclone: cfg.Tools.RclonePath,
			toolRestic: cfg.Tools.ResticPath,
		},
		BundledDir: deps.bundledDir,
		ToolsDir:   toolsDir,
		Download:   cfg.Tools.Download,
		Runner:     versionRunner,
		HTTPClient: deps.tools.httpClient,
		BaseURL:    deps.tools.baseURL,
	})
	if err != nil {
		return nil, fmt.Errorf("set up tool provisioning: %w", err)
	}

	resolved := make(map[string]tools.Resolved, 2)
	var failures []error
	for _, tool := range []string{toolRclone, toolRestic} {
		res, err := resolver.Resolve(ctx, tool)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			failures = append(failures, fmt.Errorf("%s: %w", tool, err))
			continue
		}
		for _, rej := range res.Rejected {
			log.Warn("tool candidate rejected", "tool", tool, "source", string(rej.Source), "error", rej.Err.Error())
		}
		log.Info("tool resolved", "tool", tool, "version", res.Version, "source", string(res.Source), "path", res.Path)
		resolved[tool] = res
	}
	if len(failures) > 0 {
		return nil, &toolsUnavailableError{
			err:      errors.Join(failures...),
			manifest: manifest,
			toolsDir: toolsDir,
			download: cfg.Tools.Download,
		}
	}
	return resolved, nil
}

// toolsUnavailableError explains how to provide the missing tools.
type toolsUnavailableError struct {
	err      error
	manifest tools.Manifest
	toolsDir string
	download bool
}

func (e *toolsUnavailableError) Error() string {
	var pins []string
	for _, s := range e.manifest.Tools {
		pins = append(pins, s.Name+" "+s.Version)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "required tools are not available (this release pins %s):\n", strings.Join(pins, ", "))
	for line := range strings.SplitSeq(e.err.Error(), "\n") {
		b.WriteString("  " + line + "\n")
	}
	b.WriteString("fix this in one of these ways:\n")
	fmt.Fprintf(&b, "  - install the pinned tools: %s tools fetch --dir %s\n", name, e.toolsDir)
	if !e.download {
		b.WriteString("  - or let the worker download them at startup: tools.download: true (SYNCR_TOOLS_DOWNLOAD=true)\n")
	}
	b.WriteString("  - or point tools.rclone_path / tools.restic_path (SYNCR_RCLONE_PATH / SYNCR_RESTIC_PATH) at binaries of the pinned versions\n")
	b.WriteString("run '" + name + " tools status' to see what each source offers")
	return b.String()
}

func (e *toolsUnavailableError) Unwrap() error { return e.err }

// The builder gives the restic runner the local folders of unions.
var _ restic.LocalPather = (*rcloneenv.Builder)(nil)

// registerRunners builds the rclone runners (transfers, and two-way syncs
// over the state store in <data_dir>/bisync, w.bisync) and the restic
// runners and registers them, and builds the probe executor (w.probes)
// from the same configurations. The rcloneenv builder is both engines'
// remote definition port and the localfs policy their path port, so every
// remote and every local path a job or a probe names is validated by the
// same code; the runners share one record of the local folders that
// running jobs use (w.claims).
func registerRunners(w *worker, resticCache string, log *slog.Logger) error {
	remotes := rcloneenv.NewBuilder(w.policy)
	rcloneBin, resticBin := w.tools[toolRclone].Path, w.tools[toolRestic].Path

	rcloneCfg := rclone.Config{
		Binary:     rcloneBin,
		Supervisor: w.supervisor,
		Env:        remotes,
		Paths:      w.policy,
		ScratchDir: filepath.Join(w.scratchDir, "rclone"),
		Reserved:   w.policy.Reserved(),
		Claims:     w.claims,
		Logger:     log,
	}
	rcloneRunner, err := rclone.New(rcloneCfg)
	if err != nil {
		return fmt.Errorf("set up the rclone runner: %w", err)
	}
	w.bisync, err = bisyncstate.New(bisyncstate.Config{Root: paths.BisyncDir(w.dataDir)})
	if err != nil {
		return fmt.Errorf("set up the two-way sync state: %w", err)
	}
	bisyncRunner, err := rclone.NewBisync(rcloneCfg, w.bisync)
	if err != nil {
		return fmt.Errorf("set up the two-way sync runner: %w", err)
	}
	resticCfg := restic.Config{
		ResticPath:  resticBin,
		RclonePath:  rcloneBin,
		Supervisor:  w.supervisor,
		Remotes:     remotes,
		Paths:       w.policy,
		ScratchRoot: filepath.Join(w.scratchDir, "restic"),
		CacheDir:    resticCache,
		Reserved:    w.policy.Reserved(),
		Marked:      map[string]string{w.dataDir: paths.DataMarkerName},
		Claims:      w.claims,
		RemoteSources: restic.RemoteSources{
			Store:        w.sources,
			Mounter:      resticMounter{m: w.mounter},
			Support:      w.remoteSources,
			MountTimeout: w.remoteCfg.MountTimeout,
		},
		Logger: log,
	}
	resticRunners, err := restic.New(resticCfg)
	if err != nil {
		return fmt.Errorf("set up the restic runners: %w", err)
	}
	if err := w.registry.Register(append([]runner.Runner{rcloneRunner, bisyncRunner}, resticRunners...)...); err != nil {
		return fmt.Errorf("register runners: %w", err)
	}

	rcloneProber, err := rclone.NewProber(rcloneCfg)
	if err != nil {
		return fmt.Errorf("set up the rclone probes: %w", err)
	}
	resticProber, err := restic.NewProber(resticCfg)
	if err != nil {
		return fmt.Errorf("set up the restic probes: %w", err)
	}
	w.probes, err = probe.New(probe.Config{
		Restic: resticProber, Rclone: rcloneProber, Local: w.policy,
		Logger: log.With("component", "probe"),
	})
	if err != nil {
		return fmt.Errorf("set up the probes: %w", err)
	}
	return nil
}

// startBackground starts the worker's housekeeping beside the link: it
// removes the state of two-way syncs that have not run for
// bisyncstate.Retention and the mirrors of backups of remotes that have
// not run for remote_sources.mirror_retention, once now (before the link
// starts, so before any job) and then every bisyncstate.PruneInterval and
// sourcestate.PruneInterval in the background. The returned stop function
// ends the background work and waits until it has; `run` calls it before
// it releases the data directory. It also stops when ctx ends.
func (w *worker) startBackground(ctx context.Context, log *slog.Logger) (stop func()) {
	blog, mlog := log.With("component", "bisync"), log.With("component", "sources")
	retention := w.remoteCfg.MirrorRetention
	w.bisync.PruneStale(ctx, blog)
	w.sources.PruneStale(ctx, retention, mlog)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { w.bisync.RunPruner(ctx, bisyncstate.PruneInterval, blog) })
	wg.Go(func() { w.sources.RunPruner(ctx, sourcestate.PruneInterval, retention, mlog) })
	return func() {
		cancel()
		wg.Wait()
	}
}
