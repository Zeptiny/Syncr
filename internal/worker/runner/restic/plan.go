package restic

import (
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/link"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/sourcestate"
)

// Job kinds: the names of the JobSpec.operation fields.
const (
	kindInit            = "restic_init"
	kindBackup          = "restic_backup"
	kindForget          = "restic_forget"
	kindPrune           = "restic_prune"
	kindCheck           = "restic_check"
	kindRestore         = "restic_restore"
	kindSnapshots       = "restic_snapshots"
	kindUnlock          = "restic_unlock"
	kindRepairIndex     = "restic_repair_index"
	kindForgetSnapshots = "restic_forget_snapshots"
	kindTag             = "restic_tag"
	kindCopy            = "restic_copy"
	maxSnapshotIDs      = 100
)

// command is a validated restic invocation derived from a JobSpec operation.
type command struct {
	repo *syncrv1.ResticRepository
	// fromRepo, if set, is the second repository of the command, passed as
	// --from-repo (after the verb) with its password in
	// RESTIC_FROM_PASSWORD: a copy's source, or the repository an init
	// copies the chunker parameters of. No other command gets that
	// variable.
	fromRepo *syncrv1.ResticRepository
	// verb is the restic subcommand.
	verb string
	// args are the subcommand's flags and positional arguments. Every flag is
	// in "--name=value" form and positional arguments follow a "--"
	// separator, so no spec value can be parsed as a flag.
	args []string
	// excludes and includes are exclude and include patterns, in the order
	// in which restic applies them: the last match decides, and "!" negates
	// a pattern. They are passed in files (engine.patternFiles).
	excludes, includes []string
	// noCache disables restic's local cache (the command gains nothing from
	// it).
	noCache bool
	// global are global flags placed before the verb (e.g. "--no-lock").
	global []string
	// collect keeps the command's standard output as text (cat config, cat
	// lock, list locks, unlock), which is not line-delimited JSON.
	collect bool
	// plain runs restic without --json: restic unlock reports the locks it
	// removed only in its text output (with --json it prints nothing).
	plain bool
	// ls, if set, collects the nodes of a "restic ls" listing.
	ls *lsFilter
	// listing marks a snapshot listing whose completeness the caller
	// checks: the session keeps restic's report that it could not print
	// all of it (session.unprinted).
	listing bool
	// reads are the local paths a backup reads, and target the local
	// folder a restore writes, if any (engine.checkLocal claims them, then
	// checks them again).
	reads  []localPath
	target *localPath
	// allowEmpty lets a backup run when none of its reads holds a file
	// (engine.checkEmpty).
	allowEmpty bool
}

// localPath is a local path of a command.
type localPath struct {
	// what names it in errors ("backup path").
	what string
	// place is the path the spec names, with where it led when the command
	// was planned: the flags that keep restic out of the worker's own
	// folders follow from that.
	place localfs.Place
	// use is the path restic is given: the place's, or for a backup path
	// that is itself a link where it leads (engine.followLink).
	use string
}

var (
	snapshotIDPattern = regexp.MustCompile(`^[0-9a-f]{4,64}$`)
	keepWithinPattern = regexp.MustCompile(`^([1-9][0-9]*[ymdh])+$`)
	resticIDPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	aliasPattern      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	jobIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

func invalid(format string, args ...any) error {
	return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC, format, args...)
}

// planFunc validates a spec's operation and builds the restic command.
type planFunc func(e *engine, spec *syncrv1.JobSpec) (command, error)

func planInit(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticInit()
	if op == nil {
		return command{}, noOperation(kindInit)
	}
	return command{repo: op.GetRepository(), verb: "init", noCache: true}, nil
}

func planBackup(e *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticBackup()
	if op == nil {
		return command{}, noOperation(kindBackup)
	}
	if len(op.GetPaths()) == 0 {
		return command{}, invalid("backup needs at least one path")
	}
	var args []string
	tags, err := tagFlags("--tag=", op.GetTags())
	if err != nil {
		return command{}, err
	}
	args = append(args, tags...)
	if h := op.GetHost(); h != "" {
		if err := checkText("host", h); err != nil {
			return command{}, err
		}
		args = append(args, "--host="+h)
	}
	excludes, err := patterns("exclude pattern", op.GetExcludes())
	if err != nil {
		return command{}, err
	}
	if op.GetExcludeCaches() {
		args = append(args, "--exclude-caches")
	}
	if op.GetOneFileSystem() {
		args = append(args, "--one-file-system")
	}
	if op.ExcludeLargerThanBytes != nil {
		n := op.GetExcludeLargerThanBytes()
		if n <= 0 {
			return command{}, invalid("exclude_larger_than_bytes must be positive, got %d", n)
		}
		args = append(args, "--exclude-larger-than="+strconv.FormatInt(n, 10))
	}
	if op.GetDryRun() {
		args = append(args, "--dry-run")
	}
	if op.GetUseFsSnapshot() {
		if e.goos != "windows" {
			return command{}, invalid("use_fs_snapshot (VSS) is only available on Windows workers")
		}
		args = append(args, "--use-fs-snapshot")
	}
	paths := make([]string, 0, len(op.GetPaths()))
	reads := make([]localPath, 0, len(op.GetPaths()))
	for _, p := range op.GetPaths() {
		read, err := e.locate("backup path", p)
		if err != nil {
			return command{}, err
		}
		if read, err = e.followLink(read); err != nil {
			return command{}, err
		}
		reads = append(reads, read)
		if !slices.Contains(paths, read.use) {
			paths = append(paths, read.use)
		}
	}
	// After the user's patterns, which they must win over: restic's last
	// match decides, and a pattern that starts with "!" takes back what an
	// earlier one left out. No pattern takes back --exclude-if-present.
	if e.holdsSources(paths) {
		args = append(args, "--exclude-if-present="+sourcestate.MarkerName)
	}
	flags, keepOut, err := e.backupKeepsOutOfReserved(paths)
	if err != nil {
		return command{}, err
	}
	args = append(args, flags...)
	args = append(args, "--")
	args = append(args, paths...)
	return command{repo: op.GetRepository(), verb: "backup", args: args, excludes: append(excludes, keepOut...), reads: reads, allowEmpty: op.GetAllowEmpty()}, nil
}

// backupKeepsOutOfReserved returns the flags and the exclude patterns that
// keep a backup of paths (local paths, as restic is given them) out of the
// folders and files the worker keeps for its own use (Config.Reserved)
// that one of them holds. The path policy refuses each one and what lies
// inside it, but a backup of a folder that holds one, such as "/" or the
// data directory's parent, would read it: the worker's secret in its config
// file, other users' mirrors, its tools. A marked folder (Config.Marked) is
// left out with --exclude-if-present and its marker, whatever spelling
// reaches it; anything else with an exclude pattern per form of its path as
// restic sees it below each path holding it (localfs.Inside: as written and
// resolved, escaped as a literal; restic leaves out an excluded folder's
// contents too). On Windows, where names that differ in case, short 8.3
// names and trailing dots or spaces reach the same file, no literal
// pattern covers it, so such a backup fails with PATH_NOT_ALLOWED. Paths
// that hold nothing reserved change nothing.
func (e *engine) backupKeepsOutOfReserved(paths []string) (flags, excludes []string, err error) {
	add := func(list *[]string, s string) {
		if !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	for _, reserved := range e.cfg.Reserved {
		for _, p := range paths {
			rels, err := localfs.Inside(p, reserved)
			if err != nil {
				return nil, nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED,
					"backup path %q: cannot tell whether it holds %s, which the worker keeps for its own use: %w", p, reserved, err)
			}
			if len(rels) == 0 {
				continue
			}
			if marker, ok := e.cfg.Marked[reserved]; ok {
				add(&flags, "--exclude-if-present="+marker)
				continue
			}
			if e.goos == "windows" {
				return nil, nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED,
					"backup path %q holds %s, which the worker keeps for its own use, and on Windows a backup cannot be kept out of it exactly "+
						"(names in another case, short names and trailing dots or spaces reach it); back up the folders beside it", p, reserved)
			}
			for _, rel := range rels {
				parts := []string{p}
				for _, alts := range rel {
					parts = append(parts, alts[0])
				}
				add(&excludes, includePattern(filepath.Join(parts...), e.goos))
			}
		}
	}
	return flags, excludes, nil
}

// holdsSources reports whether one of the resolved paths holds the
// worker's folder of backups of remotes (RemoteSources.Store's root), as
// written or resolved. The path policy refuses that folder and everything
// in it; a backup of a folder that holds it (such as "/") leaves its
// contents out with --exclude-if-present and the marker file the store
// keeps there, so restic neither reads the mirrors, which hold other
// users' remote data, nor walks into a mount point. Nothing changes for a
// backup whose paths do not hold it.
func (e *engine) holdsSources(paths []string) bool {
	store := e.cfg.RemoteSources.Store
	if store == nil {
		return false
	}
	for _, p := range paths {
		if overlap, err := localfs.Overlap(p, store.Root()); err == nil && overlap {
			return true
		}
	}
	return false
}

func planForget(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticForget()
	if op == nil {
		return command{}, noOperation(kindForget)
	}
	pol := op.GetPolicy()
	var args []string
	keep := []struct {
		flag string
		n    int32
	}{
		{"--keep-last=", pol.GetKeepLast()},
		{"--keep-hourly=", pol.GetKeepHourly()},
		{"--keep-daily=", pol.GetKeepDaily()},
		{"--keep-weekly=", pol.GetKeepWeekly()},
		{"--keep-monthly=", pol.GetKeepMonthly()},
		{"--keep-yearly=", pol.GetKeepYearly()},
	}
	rules := 0
	for _, k := range keep {
		switch {
		case k.n < 0:
			return command{}, invalid("retention rule %s must not be negative", strings.TrimSuffix(k.flag, "="))
		case k.n > 0:
			args = append(args, k.flag+strconv.Itoa(int(k.n)))
			rules++
		}
	}
	keepTags, err := tagFlags("--keep-tag=", pol.GetKeepTags())
	if err != nil {
		return command{}, err
	}
	args = append(args, keepTags...)
	rules += len(keepTags)
	if w := pol.GetKeepWithin(); w != "" {
		if !keepWithinPattern.MatchString(w) {
			return command{}, invalid("keep_within must be a duration such as 1y6m or 14d")
		}
		args = append(args, "--keep-within="+w)
		rules++
	}
	if rules == 0 {
		// restic would refuse, but fail before starting a process; a forget
		// without a rule must never be able to delete everything.
		return command{}, invalid("forget needs at least one retention rule")
	}
	filter, err := tagFlags("--tag=", op.GetTags())
	if err != nil {
		return command{}, err
	}
	args = append(args, filter...)
	if h := op.GetHost(); h != "" {
		if err := checkText("host", h); err != nil {
			return command{}, err
		}
		args = append(args, "--host="+h)
	}
	if op.GetPrune() {
		args = append(args, "--prune")
	}
	if op.GetDryRun() {
		args = append(args, "--dry-run")
	}
	return command{repo: op.GetRepository(), verb: "forget", args: args}, nil
}

func planPrune(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticPrune()
	if op == nil {
		return command{}, noOperation(kindPrune)
	}
	var args []string
	if op.GetDryRun() {
		args = append(args, "--dry-run")
	}
	return command{repo: op.GetRepository(), verb: "prune", args: args}, nil
}

func planCheck(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticCheck()
	if op == nil {
		return command{}, noOperation(kindCheck)
	}
	var args []string
	switch pct := op.GetReadDataPercent(); {
	case pct < 0 || pct > 100:
		return command{}, invalid("read_data_percent must be between 0 and 100, got %d", pct)
	case pct > 0:
		args = append(args, "--read-data-subset="+strconv.Itoa(int(pct))+"%")
	}
	return command{repo: op.GetRepository(), verb: "check", args: args}, nil
}

func planRestore(e *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticRestore()
	if op == nil {
		return command{}, noOperation(kindRestore)
	}
	id := op.GetSnapshotId()
	if id != "latest" && !snapshotIDPattern.MatchString(id) {
		return command{}, invalid("snapshot_id must be \"latest\" or a hexadecimal snapshot ID")
	}
	if op.GetTarget() == "" {
		return command{}, invalid("restore needs a target directory")
	}
	if len(op.GetPaths())+len(op.GetIncludes()) > 0 && len(op.GetExcludes()) > 0 {
		// restic refuses --exclude with --include.
		return command{}, invalid("a restore of selected items or include patterns cannot have exclude patterns")
	}
	into, err := e.locate("restore target", op.GetTarget())
	if err != nil {
		return command{}, err
	}
	target := into.place.Path
	args := []string{"--target=" + target}
	switch op.GetOverwrite() {
	case syncrv1.ResticRestoreOverwrite_RESTIC_RESTORE_OVERWRITE_UNSPECIFIED:
	case syncrv1.ResticRestoreOverwrite_RESTIC_RESTORE_OVERWRITE_ALWAYS:
		args = append(args, "--overwrite=always")
	case syncrv1.ResticRestoreOverwrite_RESTIC_RESTORE_OVERWRITE_IF_CHANGED:
		args = append(args, "--overwrite=if-changed")
	case syncrv1.ResticRestoreOverwrite_RESTIC_RESTORE_OVERWRITE_IF_NEWER:
		args = append(args, "--overwrite=if-newer")
	case syncrv1.ResticRestoreOverwrite_RESTIC_RESTORE_OVERWRITE_NEVER:
		args = append(args, "--overwrite=never")
	default:
		return command{}, invalid("unknown overwrite behavior %d", op.GetOverwrite())
	}
	includes, err := patterns("include pattern", op.GetIncludes())
	if err != nil {
		return command{}, err
	}
	sub := op.GetSubfolder()
	if sub != "" {
		if err := checkTreePath("subfolder", sub); err != nil {
			return command{}, err
		}
	}
	trees := make([]string, 0, len(op.GetPaths()))
	for _, tree := range op.GetPaths() {
		if err := checkTreePath("path", tree); err != nil {
			return command{}, err
		}
		if sub != "" {
			// Selected items of a subfolder (link.FeatureResticRestoreSubfolderPaths):
			// with "<id>:<subfolder>", restic matches includes against paths
			// relative to the subfolder.
			rel, ok := relativeTree(tree, sub)
			if !ok {
				return command{}, invalid("path %q is not inside the subfolder %q", tree, sub)
			}
			tree = rel
		}
		trees = append(trees, tree)
		includes = append(includes, includePattern(tree, e.goos))
	}
	excludes, err := patterns("exclude pattern", op.GetExcludes())
	if err != nil {
		return command{}, err
	}
	// After the user's patterns: a pattern that starts with "!" takes back
	// what an earlier one left out, and the last match decides.
	keepOut, err := e.restoreKeepsOutOfReserved(target, op, trees)
	if err != nil {
		return command{}, err
	}
	excludes = append(excludes, keepOut...)
	if op.GetVerify() {
		args = append(args, "--verify")
	}
	positional := id
	if sub != "" {
		// restic's "snapshotID:subfolder" form restores the folder's
		// contents directly into the target.
		positional = id + ":" + pathpkg.Clean(sub)
	}
	args = append(args, "--", positional)
	return command{repo: op.GetRepository(), verb: "restore", args: args, excludes: excludes, includes: includes, target: &into}, nil
}

// restoreKeepsOutOfReserved keeps a restore into target, a resolved local
// path, out of the folders and files the worker keeps for its own use
// (reservedPaths: its data directory with the folder of backups of
// remotes, its tools directory, its config and TLS files) that target
// holds (the path policy refuses each one and what lies inside it). A
// file at tree path P of what is restored (the snapshot, or the
// subfolder's contents with P relative to it) lands at target/P, so the
// items that would land there are those at "/<its path relative to
// target>" (localfs.Inside: as written and resolved):
//
//   - a restore of everything gets an exclude pattern for each such path,
//     escaped as a literal (restic leaves out an excluded folder's contents
//     too). It must follow the user's own patterns, so that one that starts
//     with "!" cannot take it back;
//   - restic refuses --exclude with --include, so a restore of selected
//     items (trees, relative as restic matches them) is checked instead:
//     it may go on when no item is, holds or lies inside such a path
//     (restic restores only those items and the folders above them);
//     otherwise it fails;
//   - a restore with include patterns cannot be checked, and fails;
//   - so does any such restore on Windows, where names that differ in
//     case, short 8.3 names and trailing dots or spaces open the same
//     folder, which no literal pattern covers.
//
// Failures are PATH_NOT_ALLOWED. A target that holds none of them changes
// nothing.
func (e *engine) restoreKeepsOutOfReserved(target string, op *syncrv1.ResticRestore, trees []string) ([]string, error) {
	var excludes []string
	for _, reserved := range e.reservedPaths() {
		rels, err := localfs.Inside(target, reserved)
		if err != nil {
			return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED,
				"restore target %q: cannot tell whether it holds %s, which the worker keeps for its own use: %w", target, reserved, err)
		}
		if len(rels) == 0 {
			continue
		}
		refuse := func(why string) error {
			return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED,
				"restore target %q holds %s, which the worker keeps for its own use, "+
					"and %s; restore into a folder beside it", target, reserved, why)
		}
		switch {
		case e.goos == "windows":
			return nil, refuse("on Windows a restore cannot be kept out of it exactly (names in another case, short names and trailing dots or spaces reach it)")
		case len(op.GetIncludes()) > 0:
			return nil, refuse("a restore with include patterns cannot be kept out of it")
		}
		for _, rel := range rels {
			names := make([]string, len(rel))
			for i, alts := range rel {
				names[i] = alts[0]
			}
			if len(trees) == 0 {
				if p := includePattern("/"+strings.Join(names, "/"), e.goos); !slices.Contains(excludes, p) {
					excludes = append(excludes, p)
				}
				continue
			}
			for _, tree := range trees {
				if treesNested(tree, names) {
					return nil, refuse(fmt.Sprintf("the selected item %q would be restored into it or over it", tree))
				}
			}
		}
	}
	return excludes, nil
}

// reservedPaths returns Config.Reserved and, when it is not among them,
// the folder of backups of remotes (RemoteSources.Store's root).
func (e *engine) reservedPaths() []string {
	out := slices.Clone(e.cfg.Reserved)
	if store := e.cfg.RemoteSources.Store; store != nil && !slices.Contains(out, store.Root()) {
		out = append(out, store.Root())
	}
	return out
}

// treesNested reports whether the snapshot tree path tree and the path of
// names (relative to the same root) are the same item or one lies inside
// the other.
func treesNested(tree string, names []string) bool {
	var parts []string
	for p := range strings.SplitSeq(pathpkg.Clean(tree), "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	n := min(len(parts), len(names))
	return slices.Equal(parts[:n], names[:n])
}

// checkTreePath checks a snapshot tree path: absolute with forward slashes,
// no ".." segment and no control characters.
func checkTreePath(what, tree string) error {
	if !strings.HasPrefix(tree, "/") {
		return invalid("%s %q must be a snapshot path starting with /", what, tree)
	}
	for _, r := range tree {
		if unicode.IsControl(r) {
			return invalid("%s contains a control character", what)
		}
	}
	for seg := range strings.SplitSeq(tree, "/") {
		if seg == ".." {
			return invalid("%s %q must not contain a .. segment", what, tree)
		}
	}
	return nil
}

// relativeTree returns the snapshot tree path p relative to the folder sub,
// as an absolute path ("/srv/photos/a" in "/srv" is "/photos/a"), and
// whether p lies strictly inside sub.
func relativeTree(p, sub string) (string, bool) {
	p, sub = pathpkg.Clean(p), pathpkg.Clean(sub)
	if sub == "/" {
		return p, p != "/"
	}
	rest, ok := strings.CutPrefix(p, sub+"/")
	if !ok || rest == "" {
		return "", false
	}
	return "/" + rest, true
}

// includePattern turns a literal snapshot tree path into a restore
// include pattern that matches exactly that item (and, for a folder, its
// contents): glob metacharacters are escaped with bracket classes. Tree
// paths always use forward slashes, which is also what restic matches
// include patterns against on Windows; elsewhere a backslash is an ordinary
// file name character that the pattern syntax would read as an escape.
func includePattern(tree, goos string) string {
	tree = pathpkg.Clean(tree)
	var b strings.Builder
	for _, r := range tree {
		switch r {
		case '*':
			b.WriteString("[*]")
		case '?':
			b.WriteString("[?]")
		case '[':
			b.WriteString("[[]")
		case '\\':
			if goos == "windows" {
				b.WriteRune(r)
			} else {
				b.WriteString(`[\\]`)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func planSnapshots(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticSnapshots()
	if op == nil {
		return command{}, noOperation(kindSnapshots)
	}
	// Separate --tag flags match snapshots that have any of the tags.
	args, err := tagFlags("--tag=", op.GetTags())
	if err != nil {
		return command{}, err
	}
	if h := op.GetHost(); h != "" {
		if err := checkText("host", h); err != nil {
			return command{}, err
		}
		args = append(args, "--host="+h)
	}
	return command{repo: op.GetRepository(), verb: "snapshots", args: args}, nil
}

func planUnlock(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticUnlock()
	if op == nil {
		return command{}, noOperation(kindUnlock)
	}
	var args []string
	if op.GetRemoveAll() {
		args = []string{"--remove-all"}
	}
	return command{repo: op.GetRepository(), verb: "unlock", args: args, noCache: true, collect: true, plain: true}, nil
}

func planRepairIndex(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticRepairIndex()
	if op == nil {
		return command{}, noOperation(kindRepairIndex)
	}
	args := []string{"index"}
	if op.GetReadAllPacks() {
		args = append(args, "--read-all-packs")
	}
	return command{repo: op.GetRepository(), verb: "repair", args: args}, nil
}

func planForgetSnapshots(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticForgetSnapshots()
	if op == nil {
		return command{}, noOperation(kindForgetSnapshots)
	}
	ids := op.GetSnapshotIds()
	if err := checkSnapshotIDList(ids, true); err != nil {
		return command{}, err
	}
	var args []string
	if op.GetPrune() {
		args = append(args, "--prune")
	}
	if op.GetDryRun() {
		args = append(args, "--dry-run")
	}
	args = append(args, "--")
	args = append(args, ids...)
	return command{repo: op.GetRepository(), verb: "forget", args: args}, nil
}

func planTag(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticTag()
	if op == nil {
		return command{}, noOperation(kindTag)
	}
	ids := op.GetSnapshotIds()
	if err := checkSnapshotIDList(ids, true); err != nil {
		return command{}, err
	}
	addTags, removeTags := op.GetAddTags(), op.GetRemoveTags()
	if len(addTags) == 0 && len(removeTags) == 0 {
		return command{}, invalid("tag needs at least one tag to add or remove")
	}
	if err := checkReservedTags("add_tags", addTags); err != nil {
		return command{}, err
	}
	if err := checkReservedTags("remove_tags", removeTags); err != nil {
		return command{}, err
	}
	removeSet := make(map[string]bool, len(removeTags))
	for _, t := range removeTags {
		removeSet[t] = true
	}
	for _, t := range addTags {
		if removeSet[t] {
			return command{}, invalid("tag %q cannot be both added and removed", t)
		}
	}
	addFlags, err := tagFlags("--add=", addTags)
	if err != nil {
		return command{}, err
	}
	rmFlags, err := tagFlags("--remove=", removeTags)
	if err != nil {
		return command{}, err
	}
	args := make([]string, 0, len(addFlags)+len(rmFlags)+1+len(ids))
	args = append(args, addFlags...)
	args = append(args, rmFlags...)
	args = append(args, "--")
	args = append(args, ids...)
	return command{repo: op.GetRepository(), verb: "tag", args: args}, nil
}

// planCopy builds restic copy: the destination as --repo, the source as
// --from-repo, and the filters or the snapshot IDs, never both (restic
// copies named snapshots whatever the filters say, but looks for their
// copies only among the destination's snapshots the filters select). The
// filter flags come first and the IDs after "--", so the snapshot
// listings that count what the copy did (copy.go) select the same
// snapshots with the same arguments (copyFilters). It runs without
// --verbose: its text is not read (copyRunner).
func planCopy(_ *engine, spec *syncrv1.JobSpec) (command, error) {
	op := spec.GetResticCopy()
	if op == nil {
		return command{}, noOperation(kindCopy)
	}
	if op.GetFromRepository() == nil {
		return command{}, invalid("copy needs a source repository")
	}
	ids := op.GetSnapshotIds()
	if err := checkSnapshotIDList(ids, false); err != nil {
		return command{}, err
	}
	if len(ids) > 0 && (len(op.GetTags()) > 0 || op.GetHost() != "" || len(op.GetPaths()) > 0) {
		return command{}, invalid("copy names snapshots and filters: the filters must be empty")
	}
	args, err := tagFlags("--tag=", op.GetTags())
	if err != nil {
		return command{}, err
	}
	if h := op.GetHost(); h != "" {
		if err := checkText("host", h); err != nil {
			return command{}, err
		}
		args = append(args, "--host="+h)
	}
	if len(op.GetPaths()) > maxSnapshotPaths {
		return command{}, invalid("copy names at most %d paths", maxSnapshotPaths)
	}
	for _, p := range op.GetPaths() {
		if err := checkText("path", p); err != nil {
			return command{}, err
		}
		args = append(args, "--path="+p)
	}
	if len(ids) > 0 {
		args = append(args, "--")
		args = append(args, ids...)
	}
	return command{repo: op.GetRepository(), fromRepo: op.GetFromRepository(), verb: "copy", args: args}, nil
}

// maxSnapshotPaths bounds a copy's --path filter (the controller allows as
// many as a backup has paths).
const maxSnapshotPaths = 100

// checkSnapshotIDList checks the snapshot_ids of forget_snapshots, tag
// (required: at least one) and copy: at most maxSnapshotIDs distinct full
// (64-character) snapshot IDs.
func checkSnapshotIDList(ids []string, required bool) error {
	if required && len(ids) == 0 {
		return invalid("needs at least one snapshot_id")
	}
	if len(ids) > maxSnapshotIDs {
		return invalid("names at most %d snapshot_ids", maxSnapshotIDs)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !resticIDPattern.MatchString(id) {
			return invalid("snapshot_ids must be 64-character hexadecimal snapshot IDs")
		}
		if seen[id] {
			return invalid("duplicate snapshot_id %q", id)
		}
		seen[id] = true
	}
	return nil
}

func checkReservedTags(field string, tags []string) error {
	for _, t := range tags {
		if strings.HasPrefix(t, link.RemoteSourceTagPrefix) {
			return invalid("%s must not use reserved prefix %q", field, link.RemoteSourceTagPrefix)
		}
	}
	return nil
}

func noOperation(kind string) error {
	return invalid("job spec has no %s operation", kind)
}

// tagFlags returns one prefix+tag flag per tag. restic splits a tag value at
// commas (meaning "all of"), so tags containing one are rejected.
func tagFlags(prefix string, tags []string) ([]string, error) {
	flags := make([]string, 0, len(tags))
	for _, t := range tags {
		if err := checkText("tag", t); err != nil {
			return nil, err
		}
		if strings.Contains(t, ",") {
			return nil, invalid("tag %q must not contain a comma", t)
		}
		flags = append(flags, prefix+t)
	}
	return flags, nil
}

// patterns checks exclude or include patterns (what names one) and returns
// a copy of them.
func patterns(what string, pats []string) ([]string, error) {
	for _, p := range pats {
		if err := checkPattern(what, p); err != nil {
			return nil, err
		}
	}
	return slices.Clone(pats), nil
}

// checkPattern checks an exclude or include pattern (what names it).
func checkPattern(what, p string) error {
	if err := checkText(what, p); err != nil {
		return err
	}
	if !validPattern(p) {
		return invalid("%s %q is not valid (a [ without its ], an empty [], or a backslash with nothing after it?)", what, p)
	}
	return nil
}

// validPattern reports whether restic can apply an exclude or include
// pattern to every name. restic's own check (0.20.0, filter.ValidatePatterns)
// matches each part of a pattern with itself, which misses an error behind a
// "*" when the text before it does not match: "[w]*[" passes. Such a pattern
// fails for the names that reach the error, and then no pattern at all
// applies to them, also not those that keep restic out of the worker's own
// folders. Without a "*", filepath.Match reads a part to its end.
func validPattern(pattern string) bool {
	clean := filepath.Clean(strings.TrimPrefix(pattern, "!"))
	for part := range strings.SplitSeq(filepath.ToSlash(clean), "/") {
		if _, err := filepath.Match(strings.ReplaceAll(part, "*", "?"), ""); err != nil {
			return false
		}
	}
	return true
}

// checkText rejects empty values and control characters (which includes NUL
// and newlines) in values that are passed as flag values or as lines of a
// pattern file.
func checkText(what, s string) error {
	if s == "" {
		return invalid("%s must not be empty", what)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return invalid("%s contains a control character", what)
		}
	}
	return nil
}

// resolve passes a local path through the path policy and checks the result
// is usable as a path argument.
func (e *engine) resolve(what, path string) (string, error) {
	if path == "" {
		return "", invalid("%s must not be empty", what)
	}
	resolved, err := e.cfg.Paths.Resolve(path)
	if err != nil {
		return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "%s %q: %w", what, path, err)
	}
	if !filepath.IsAbs(resolved) {
		return "", runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED,
			"%s %q: path policy returned a non-absolute path", what, path)
	}
	return resolved, nil
}

// locate is resolve for a path the command is planned with: it adds where
// the path leads now, which recheck compares once the path is claimed.
func (e *engine) locate(what, path string) (localPath, error) {
	accepted, err := e.resolve(what, path)
	if err != nil {
		return localPath{}, err
	}
	place, err := localfs.Locate(accepted)
	if err != nil {
		return localPath{}, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "%s %q: %w", what, path, err)
	}
	return localPath{what: what, place: place, use: place.Path}, nil
}

// followLink returns the backup path p with the location it leads to as
// the path to use when p itself, its last component, is a symbolic link or
// a junction. restic saves such a path as the link and nothing of what it
// leads to (links before the last component it goes through), so a backup
// of it would succeed without the data. The location must be allowed like
// any path.
func (e *engine) followLink(p localPath) (localPath, error) {
	if !localfs.IsLink(p.place.Path) {
		return p, nil
	}
	target, err := e.resolve(p.what, p.place.Target)
	if err != nil {
		return localPath{}, err
	}
	p.use = target
	return p, nil
}

// recheck checks a claimed path again. Until it was claimed, another job (a
// restore, a move) could change where the links on it lead: the path policy
// must still accept it (PATH_NOT_ALLOWED), and it must lead where it did
// when the command was planned (TEMPORARY: the next run plans anew).
func (e *engine) recheck(p localPath) error {
	if _, err := e.resolve(p.what, p.place.Path); err != nil {
		return err
	}
	err := p.place.Check()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, localfs.ErrMoved):
		return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY, "%s: %w; run it again", p.what, err)
	}
	return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "%s: %w", p.what, err)
}

// repository returns the value of --repo for loc and whether it is served
// by rclone.
func (e *engine) repository(remotes []*syncrv1.RemoteDefinition, repo *syncrv1.ResticRepository) (value string, viaRclone bool, err error) {
	return e.repositoryAs("repository", remotes, repo)
}

// repositoryAs is repository for the repository what names in errors
// ("source repository" for --from-repo).
func (e *engine) repositoryAs(what string, remotes []*syncrv1.RemoteDefinition, repo *syncrv1.ResticRepository) (value string, viaRclone bool, err error) {
	if repo == nil || repo.GetLocation() == nil {
		return "", false, invalid("%s location is missing", what)
	}
	if repo.GetPassword() == "" {
		return "", false, invalid("%s password is missing", what)
	}
	loc := repo.GetLocation()
	if loc.GetRemote() == "" {
		path, err := e.resolve(what+" path", loc.GetPath())
		if err != nil {
			return "", false, err
		}
		return path, false, nil
	}
	alias := loc.GetRemote()
	if !aliasPattern.MatchString(alias) {
		return "", false, invalid("invalid remote alias %q", alias)
	}
	if !hasRemote(remotes, alias) {
		return "", false, invalid("%s remote %q is not defined in the job", what, alias)
	}
	if err := checkRemotePath(what, loc.GetPath()); err != nil {
		return "", false, err
	}
	return "rclone:" + alias + ":" + loc.GetPath(), true, nil
}

func hasRemote(remotes []*syncrv1.RemoteDefinition, alias string) bool {
	for _, r := range remotes {
		if r.GetAlias() == alias {
			return true
		}
	}
	return false
}

// checkRemotePath rejects paths that cannot be part of a repository string.
func checkRemotePath(what, path string) error {
	for _, r := range path {
		if unicode.IsControl(r) {
			return invalid("%s path contains a control character", what)
		}
	}
	return nil
}

func (c Config) validate() error {
	var errs []error
	for _, f := range []struct{ name, val string }{
		{"ResticPath", c.ResticPath},
		{"RclonePath", c.RclonePath},
		{"ScratchRoot", c.ScratchRoot},
	} {
		if f.val == "" {
			errs = append(errs, fmt.Errorf("restic: Config.%s is required", f.name))
		}
	}
	if c.Supervisor == nil {
		errs = append(errs, errors.New("restic: Config.Supervisor is required"))
	}
	if c.Remotes == nil {
		errs = append(errs, errors.New("restic: Config.Remotes is required"))
	}
	if c.Paths == nil {
		errs = append(errs, errors.New("restic: Config.Paths is required"))
	}
	return errors.Join(errs...)
}
