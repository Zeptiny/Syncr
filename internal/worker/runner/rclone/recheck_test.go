package rclone

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/bisyncstate"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/rcloneenv"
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
		if p.calls++; p.calls == 2 {
			p.change()
		}
	}
	return p.Policy.Resolve(path)
}

// linkFixture is a fixture whose local root holds link, a link to the
// folder first that is changed to lead to the folder then once the runner
// has checked it.
func linkFixture(t *testing.T, first, then string) (f *fixture, link string) {
	t.Helper()
	f = newFixture(t, &fakeSupervisor{})
	link = filepath.Join(f.data, "link")
	at := func(name string) string { return filepath.Join(f.data, filepath.FromSlash(name)) }
	for _, d := range []string{at(first), at(then)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	symlinkOrSkip(t, at(first), link)
	policy, ok := f.runner.cfg.Paths.(*localfs.Policy)
	if !ok {
		t.Fatalf("paths = %T", f.runner.cfg.Paths)
	}
	f.runner.cfg.Paths = &changingPolicy{Policy: policy, path: link, change: func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(at(then), link); err != nil {
			t.Error(err)
		}
	}}
	return f, link
}

// TestTransferChecksClaimedPaths: until a transfer has claimed its local
// folders, another job can change where a link on their paths leads. Once
// they are claimed, the path policy must accept them again, and the rules
// that keep rclone out of the worker's own folders are made from where they
// lead then.
func TestTransferChecksClaimedPaths(t *testing.T) {
	t.Parallel()
	remote := &syncrv1.Location{Remote: "box", Path: "x"}
	for name, job := range map[string]func(link string) runner.Job{
		"source": func(link string) runner.Job {
			return transferJob(&syncrv1.Location{Path: link}, remote, sftpRemote("box", "pw"))
		},
		"destination": func(link string) runner.Job {
			return transferJob(remote, &syncrv1.Location{Path: link}, sftpRemote("box", "pw"))
		},
	} {
		f, link := linkFixture(t, "inside", "../outside")
		_, err := f.runner.Run(t.Context(), job(link), nil)
		if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED || !errors.Is(err, localfs.ErrNotAllowed) || f.sup.called {
			t.Errorf("%s: Run() = %v (rclone started %v)", name, err, f.sup.called)
		}
	}

	f, link := linkFixture(t, "inside", "holds")
	f.runner.cfg.Reserved = []string{filepath.Join(f.data, "holds", "syncr")}
	f.runner.goos = "linux"
	if _, err := f.runner.Run(t.Context(), transferJob(&syncrv1.Location{Path: link}, remote, sftpRemote("box", "pw")), nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.sup.spec.Args, "--filter=- /syncr/**") {
		t.Errorf("args = %q, want the rule that keeps rclone out of the reserved folder", f.sup.spec.Args)
	}
}

// TestDestinationClaimsItsPath: a destination is claimed as written too,
// not only where it leads, so a transfer never runs beside a restore that
// could change a link on its path.
func TestDestinationClaimsItsPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeSupervisor{})
	claims := &localfs.Claims{}
	f.runner.cfg.Claims = claims
	target, other := filepath.Join(f.data, "target"), filepath.Join(f.data, "other")
	for _, d := range []string{target, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	symlinkOrSkip(t, other, filepath.Join(target, "link"))
	restore := claims.Take("restic_restore")
	defer restore.Release()
	if err := restore.Add(target, true); err != nil {
		t.Fatal(err)
	}
	_, err := f.runner.Run(t.Context(), transferJob(&syncrv1.Location{Remote: "box", Path: "x"},
		&syncrv1.Location{Path: filepath.Join(target, "link", "sub")}, sftpRemote("box", "pw")), nil)
	if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY || !errors.Is(err, localfs.ErrInUse) || f.sup.called {
		t.Errorf("Run() = %v (rclone started %v)", err, f.sup.called)
	}
}

// TestBisyncChecksClaimedPaths: the same for a two-way sync, whose sides
// may not hold the worker's state of two-way syncs either.
func TestBisyncChecksClaimedPaths(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]string{"outside the roots": "../outside", "holds the state": "holds"} {
		f, link := linkFixture(t, "inside", then)
		states, err := bisyncstate.New(bisyncstate.Config{Root: filepath.Join(f.data, "holds", "bisync")})
		if err != nil {
			t.Fatal(err)
		}
		b, err := NewBisync(f.runner.cfg, states)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Run(t.Context(), runner.Job{ID: "job-1", Spec: &syncrv1.JobSpec{
			Remotes: []*syncrv1.RemoteDefinition{sftpRemote("box", "pw")},
			Operation: &syncrv1.JobSpec_RcloneBisync{RcloneBisync: &syncrv1.RcloneBisync{
				Path1: &syncrv1.Location{Path: link}, Path2: &syncrv1.Location{Remote: "box", Path: "x"}, StateKey: testStateKey,
			}},
		}}, nil)
		if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED || f.sup.called {
			t.Errorf("%s: Run() = %v (rclone started %v)", name, err, f.sup.called)
		}
	}
}

// TestUnionPathLeadsOut: the path policy accepts a union's local upstream,
// but a path on the union can go through a link in it. A transfer from or
// to such a path and a listing of it are refused when it leads out of
// local_roots, or to a folder that holds one the worker keeps for its own
// use.
func TestUnionPathLeadsOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeSupervisor{})
	upstream, other := filepath.Join(f.data, "up"), filepath.Join(f.data, "other")
	outside, holds := filepath.Join(filepath.Dir(f.data), "outside"), filepath.Join(f.data, "holds")
	for _, d := range []string{upstream, other, outside, filepath.Join(holds, "syncr"), filepath.Join(f.data, "shared")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	symlinkOrSkip(t, outside, filepath.Join(upstream, "out"))
	symlinkOrSkip(t, holds, filepath.Join(upstream, "holds"))
	symlinkOrSkip(t, filepath.Join(f.data, "shared"), filepath.Join(upstream, "shared"))
	f.runner.cfg.Reserved = []string{filepath.Join(holds, "syncr")}
	prober := &Prober{r: f.runner}
	remotes := []*syncrv1.RemoteDefinition{localUnion("both", upstream, other), sftpRemote("box", "pw")}
	remote := &syncrv1.Location{Remote: "box", Path: "x"}
	for _, tt := range []struct {
		path    string
		allowed bool
	}{{"out", false}, {"out/etc", false}, {"holds", false}, {"shared", true}, {"new", true}} {
		at := &syncrv1.Location{Remote: "both", Path: tt.path}
		for name, run := range map[string]func() error{
			"source": func() error {
				_, err := f.runner.Run(t.Context(), transferJob(at, remote, remotes...), nil)
				return err
			},
			"destination": func() error {
				_, err := f.runner.Run(t.Context(), transferJob(remote, at, remotes...), nil)
				return err
			},
			"listing": func() error {
				_, err := prober.List(t.Context(), "probe-1", remotes, &syncrv1.ProbeListRemote{Location: at})
				return err
			},
		} {
			f.sup.called = false
			err := run()
			if tt.allowed {
				if err != nil || !f.sup.called {
					t.Errorf("%s %s: %v", name, tt.path, err)
				}
				continue
			}
			if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED || f.sup.called {
				t.Errorf("%s %s: %v (rclone started %v)", name, tt.path, err, f.sup.called)
			}
		}
	}
	if _, err := rcloneenv.NewBuilder(f.runner.cfg.Paths).Remotes(remotes); err != nil {
		t.Errorf("the union itself: %v", err)
	}
}
