package restic

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// changingPolicy is a path policy that calls change before it resolves
// path for the second time: what another job can do between a job's first
// check of a path and its claim.
type changingPolicy struct {
	*localfs.Policy
	path   string
	calls  int
	change func()
}

func (p *changingPolicy) Resolve(path string) (string, error) {
	if filepath.Clean(path) == p.path {
		if p.calls++; p.calls == 2 && p.change != nil {
			p.change()
		}
	}
	return p.Policy.Resolve(path)
}

// makeLink creates a link, skipping the test where links need privileges
// (Windows).
func makeLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks: %v", err)
		}
		t.Fatal(err)
	}
}

// newLinkEnv is a test env with a real path policy for its root, which
// holds link, a link to the folder first that is changed to lead to the
// folder then once the runner has checked it.
func newLinkEnv(t *testing.T, first, then string) (te *testEnv, link string) {
	t.Helper()
	policy := &changingPolicy{}
	te = newTestEnv(t, func(c *Config) { c.Paths = policy })
	root, err := filepath.EvalSymlinks(filepath.Dir(te.root))
	if err != nil {
		t.Fatal(err)
	}
	te.root = filepath.Join(root, "roots")
	for _, d := range []string{first, then} {
		if err := os.MkdirAll(te.local(filepath.FromSlash(d)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link = te.local("link")
	makeLink(t, te.local(filepath.FromSlash(first)), link)
	if policy.Policy, err = localfs.NewPolicy([]string{te.root}); err != nil {
		t.Fatal(err)
	}
	policy.path, policy.change = link, func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(te.local(filepath.FromSlash(then)), link); err != nil {
			t.Error(err)
		}
	}
	te.sup.exited(0)
	return te, link
}

// TestClaimedPathsAreCheckedAgain: until a job has claimed its local
// folders, another job can change where a link on their paths leads. Once
// they are claimed, a path that leads out of local_roots fails the job with
// PATH_NOT_ALLOWED, and one that leads to another folder jobs may use with
// TEMPORARY, because the job was planned for the first one. restic does
// not start.
func TestClaimedPathsAreCheckedAgain(t *testing.T) {
	t.Parallel()
	const (
		notAllowed = syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED
		temporary  = syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY
	)
	backup := func(_ *testEnv, link string) *syncrv1.JobSpec {
		return backupSpec(remoteRepo(), &syncrv1.ResticBackup{Paths: []string{filepath.Join(link, "sub")}})
	}
	backupLink := func(_ *testEnv, link string) *syncrv1.JobSpec {
		return backupSpec(remoteRepo(), &syncrv1.ResticBackup{Paths: []string{link}})
	}
	restore := func(te *testEnv, link string) *syncrv1.JobSpec {
		return restoreSpec(te, &syncrv1.ResticRestore{SnapshotId: "latest", Target: link})
	}
	repository := func(te *testEnv, link string) *syncrv1.JobSpec {
		return backupSpec(localRepo(link), &syncrv1.ResticBackup{Paths: []string{te.local("inside")}})
	}
	for _, tt := range []struct {
		name string
		spec func(te *testEnv, link string) *syncrv1.JobSpec
		then string
		want syncrv1.JobErrorCode
	}{
		{"backup, out of the roots", backup, "../outside", notAllowed},
		{"link to back up, out of the roots", backupLink, "../outside", notAllowed},
		{"link to back up, elsewhere", backupLink, "other", temporary},
		{"backup, elsewhere", backup, "other", temporary},
		{"restore, out of the roots", restore, "../outside", notAllowed},
		{"restore, elsewhere", restore, "other", temporary},
		{"local repository, out of the roots", repository, "../outside", notAllowed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			te, link := newLinkEnv(t, "inside", tt.then)
			if policy, ok := te.cfg.Paths.(*changingPolicy); ok && strings.HasPrefix(tt.name, "backup") {
				policy.path = filepath.Join(link, "sub")
			}
			_, _, err := te.run(tt.spec(te, link))
			mustFail(t, err, tt.want)
			if moved := errors.Is(err, localfs.ErrMoved); moved != (tt.want == temporary) || te.sup.called > 0 {
				t.Errorf("error %v, moved %v, restic ran %d times", err, moved, te.sup.called)
			}
		})
	}

	// A repository a probe reads without a lock, which nothing claims.
	te, link := newLinkEnv(t, "inside", "../outside")
	p, err := NewProber(te.cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Snapshots(t.Context(), "probe-1", nil, &syncrv1.ProbeResticSnapshots{Repository: localRepo(link)})
	mustFail(t, err, notAllowed)
	if te.sup.called > 0 {
		t.Error("restic ran")
	}
}

// makeDirLink links to a folder: a symbolic link, on Windows a junction,
// which needs no privileges.
func makeDirLink(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		makeLink(t, target, link)
		return
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

// TestBackupPathThatIsALink: restic saves a path that is itself a link as
// the link alone, so it is given the folder the link leads to instead,
// once. That folder must pass the checks of any path: the worker's own
// folders in it are left out, and another job's restore into it keeps the
// backup waiting. A link before the last component changes nothing.
func TestBackupPathThatIsALink(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, disk := filepath.Join(base, "roots"), filepath.Join(base, "disk")
	for _, d := range []string{root, filepath.Join(disk, "photos", "2026"), filepath.Join(disk, "syncr", "tools"), filepath.Join(base, "outside")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(disk, "photos", "2026", "a.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeDirLink(t, filepath.Join(disk, "photos"), filepath.Join(root, "Photos"))
	makeDirLink(t, filepath.Join(root, "Photos"), filepath.Join(root, "again"))
	makeDirLink(t, disk, filepath.Join(root, "disk"))
	makeDirLink(t, filepath.Join(base, "outside"), filepath.Join(root, "out"))
	policy, err := localfs.NewPolicy([]string{root, disk})
	if err != nil {
		t.Fatal(err)
	}
	claims := &localfs.Claims{}
	te := newTestEnv(t, func(c *Config) {
		c.Paths, c.Claims = policy, claims
		c.Reserved = []string{filepath.Join(disk, "syncr")}
		c.Marked = map[string]string{filepath.Join(disk, "syncr"): ".syncr-data"}
	})
	te.sup.exited(0)
	te.sup.stdout = fixture(t, "backup_summary.out")
	run := func(paths ...string) (args []string, err error) {
		te.sup.called = 0
		_, _, err = te.run(backupSpec(remoteRepo(), &syncrv1.ResticBackup{Paths: paths}))
		if err != nil {
			return nil, err
		}
		i := slices.Index(te.sup.spec.Args, "--")
		return te.sup.spec.Args[i+1:], nil
	}
	photos := filepath.Join(disk, "photos")
	for _, tt := range []struct{ paths, want []string }{
		{[]string{filepath.Join(root, "Photos")}, []string{photos}},
		{[]string{filepath.Join(root, "again"), photos, filepath.Join(root, "Photos")}, []string{photos}},
		{[]string{filepath.Join(root, "Photos", "2026")}, []string{filepath.Join(root, "Photos", "2026")}},
		{[]string{filepath.Join(root, "disk")}, []string{disk}},
	} {
		if got, err := run(tt.paths...); err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("backup of %q: restic got %q, %v; want %q", tt.paths, got, err, tt.want)
		}
	}
	if got := keepOutFlags(te); !slices.Equal(got, []string{"--exclude-if-present=.syncr-data"}) {
		t.Errorf("a link to a folder that holds the data directory: flags %q", got)
	}
	if _, err := run(filepath.Join(root, "out")); runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED || te.sup.called > 0 {
		t.Errorf("a link out of the roots: %v", err)
	}
	restore := claims.Take(kindRestore)
	defer restore.Release()
	if err := restore.Add(filepath.Join(photos, "2026"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := run(filepath.Join(root, "Photos")); runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY || te.sup.called > 0 {
		t.Errorf("beside a restore into the folder: %v", err)
	}
}

// unionRemotes are remotes one of which is a union whose only local
// upstream is up.
type unionRemotes struct {
	fakeRemotes
	up string
}

func (u unionRemotes) LocalPaths(remotes []*syncrv1.RemoteDefinition, alias, path string) ([]string, error) {
	for _, r := range remotes {
		if r.GetAlias() == alias && r.GetBackendType() == "union" {
			return []string{filepath.Join(u.up, filepath.FromSlash(path))}, nil
		}
	}
	return nil, nil
}

// TestUnionPathLeadsOut: the path policy accepts a union's local upstream,
// but a path on the union can go through a link in it. A repository there,
// also one that is only read, and a folder of the union to back up are
// refused when it leads out of local_roots, or to a folder that holds one
// the worker keeps for its own use. A folder to back up is claimed like
// other local folders.
func TestUnionPathLeadsOut(t *testing.T) {
	t.Parallel()
	const notAllowed = syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, outside := filepath.Join(base, "roots"), filepath.Join(base, "outside")
	up, holds := filepath.Join(root, "up"), filepath.Join(root, "holds")
	for _, d := range []string{up, outside, filepath.Join(holds, "syncr"), filepath.Join(root, "shared")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	makeLink(t, outside, filepath.Join(up, "out"))
	makeLink(t, holds, filepath.Join(up, "holds"))
	makeLink(t, filepath.Join(root, "shared"), filepath.Join(up, "shared"))
	policy, err := localfs.NewPolicy([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	union := &syncrv1.RemoteDefinition{Alias: "both", BackendType: "union"}
	claims := &localfs.Claims{}
	configure := func(c *Config) {
		c.Paths, c.Remotes, c.Claims = policy, unionRemotes{up: up}, claims
		c.Reserved = []string{filepath.Join(holds, "syncr")}
	}
	repoAt := func(path string) *syncrv1.ResticRepository {
		return &syncrv1.ResticRepository{Location: &syncrv1.Location{Remote: "both", Path: path}, Password: testPassword}
	}

	for path, allowed := range map[string]bool{"out": false, "out/repo": false, "holds": false, "shared": true} {
		te := newTestEnv(t, configure)
		te.sup.exited(0).stdout = []string{"[]"}
		p, err := NewProber(te.cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Snapshots(t.Context(), "probe-1", []*syncrv1.RemoteDefinition{union}, &syncrv1.ProbeResticSnapshots{Repository: repoAt(path)})
		if allowed != (err == nil) || allowed != (te.sup.called > 0) || !allowed && runner.CodeOf(err) != notAllowed {
			t.Errorf("listing the snapshots of a repository at %s: %v (restic ran %d times)", path, err, te.sup.called)
		}

		e := newRSEnv(t, bothMethods(), configure)
		spec := remoteBackup(func(_ *syncrv1.ResticBackup, src *syncrv1.ResticBackupRemoteSource) {
			src.Remote, src.Path = "both", path
		})
		spec.Remotes = append(spec.Remotes, union)
		_, _, err = e.run(spec)
		if allowed != (err == nil) || allowed != (len(e.sup.commands()) > 0) || !allowed && runner.CodeOf(err) != notAllowed {
			t.Errorf("a backup of %s: %v (ran %q)", path, err, e.sup.commands())
		}
	}

	restore := claims.Take(kindRestore)
	defer restore.Release()
	if err := restore.Add(filepath.Join(root, "shared"), true); err != nil {
		t.Fatal(err)
	}
	e := newRSEnv(t, bothMethods(), configure)
	spec := remoteBackup(func(_ *syncrv1.ResticBackup, src *syncrv1.ResticBackupRemoteSource) {
		src.Remote, src.Path = "both", "shared"
	})
	spec.Remotes = append(spec.Remotes, union)
	_, _, err = e.run(spec)
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY)
	if len(e.sup.commands()) > 0 {
		t.Errorf("beside a restore into the folder: ran %q", e.sup.commands())
	}
}
