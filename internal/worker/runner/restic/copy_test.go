package restic

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

const (
	testSourcePassword = "source-repo-password"
	testSourceSecret   = "source-remote-secret-key"
)

// nasRemote is the remote of a copy's source, with a secret of its own.
func nasRemote() *syncrv1.RemoteDefinition {
	return &syncrv1.RemoteDefinition{
		Alias: "nas", BackendType: "sftp",
		Options: map[string]string{"host": "nas.example", "user": "backup"},
		Secrets: map[string]string{"pass": testSourceSecret},
	}
}

// sourceRepo is a copy's source on remote nas.
func sourceRepo() *syncrv1.ResticRepository {
	return &syncrv1.ResticRepository{Location: &syncrv1.Location{Remote: "nas", Path: "/srv/restic"}, Password: testSourcePassword}
}

// copySpec copies from sourceRepo into remoteRepo; mutate changes the
// operation.
func copySpec(mutate ...func(*syncrv1.ResticCopy)) *syncrv1.JobSpec {
	op := &syncrv1.ResticCopy{Repository: remoteRepo(), FromRepository: sourceRepo()}
	for _, m := range mutate {
		m(op)
	}
	return specWith([]*syncrv1.RemoteDefinition{s3Remote(), nasRemote()}, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: op}
	})
}

// Short and full IDs of testdata/copy_src.out, the source of the recorded
// copies: the older snapshot (/srv/docs/report.pdf, tag daily) first. Its
// copies are in copy_dst.out (and the first one's also in copy_dst_one.out),
// and their copies in a third repository in copy_chained_dst.out.
const (
	srcDocs   = "f69a9dd38f40588c26f9aef62b58ce5a15b0f5f2d85c332dcb58678a5799f7b7"
	srcPhotos = "bb236842ecd46930a138d9cae242b99b24e728af0645c9b8a9bc48bdfd503b0a"
)

// emptyListing is "restic snapshots --json" of a repository without
// snapshots (testdata/snapshots_empty.out).
var emptyListing = []string{"[]"}

// copyScript answers the restic commands of a copy: "snapshots" with src
// for the source (its password), with before for the destination until
// restic copy ran and with after since, and "copy" with copied.
func copyScript(src, before, after []string, copied reply) *scriptSupervisor {
	ran := false
	return &scriptSupervisor{handle: func(c call) reply {
		switch c.verb {
		case "snapshots":
			switch {
			case c.env["RESTIC_PASSWORD"] == testSourcePassword:
				return reply{stdout: src}
			case ran:
				return reply{stdout: after}
			}
			return reply{stdout: before}
		case "copy":
			ran = true
			return copied
		}
		return reply{exit: 1, stderr: []string{"unexpected " + c.verb}}
	}}
}

// runCopy runs spec with sup as the supervisor.
func runCopy(t *testing.T, sup *scriptSupervisor, spec *syncrv1.JobSpec) (runner.Result, error) {
	t.Helper()
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, _, err := te.run(spec)
	return res, err
}

// pairsOf returns the pairs of short IDs (source, copy) of out.
func pairsOf(out *syncrv1.ResticCopyOutput) [][2]string {
	var pairs [][2]string
	for _, c := range out.GetCopied() {
		pairs = append(pairs, [2]string{c.GetSourceSnapshotId(), c.GetSnapshotId()})
	}
	return pairs
}

// wantCopy fails t unless out copied and skipped as many snapshots as
// given, with the pairs given.
func wantCopy(t *testing.T, out *syncrv1.ResticCopyOutput, copied, skipped int32, pairs ...[2]string) {
	t.Helper()
	if out == nil {
		t.Fatal("no copy output")
	}
	if out.GetCopiedCount() != copied || out.GetSkippedCount() != skipped || !slices.Equal(pairsOf(out), pairs) {
		t.Errorf("output = %d copied %v, %d skipped; want %d copied %v, %d skipped",
			out.GetCopiedCount(), pairsOf(out), out.GetSkippedCount(), copied, pairs, skipped)
	}
}

// TestCopyArgs: restic copy gets the destination as --repo, the source as
// --from-repo after the verb, the filters, the snapshot IDs after "--",
// both passwords and both remotes. The listings that count what it did
// take no lock and get one repository each, with its own password: the
// source with the copy's filters or IDs, the destination with its filters
// only, before and after the copy.
func TestCopyArgs(t *testing.T) {
	t.Parallel()
	filters := []string{"--tag=daily", "--tag=photos", "--host=nas-01", "--path=/srv/photos", `--path=C:\Users\ada`}
	sourceGlobals := append([]string{"--repo=rclone:nas:/srv/restic"}, remoteGlobals(true)[1:]...)
	sup := copyScript(emptyListing, emptyListing, emptyListing, reply{})
	res, err := runCopy(t, sup, copySpec(func(op *syncrv1.ResticCopy) {
		op.Tags, op.Host, op.Paths = []string{"daily", "photos"}, "nas-01", []string{"/srv/photos", `C:\Users\ada`}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sup.verbs(), []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}; !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	wantArgs := [][]string{
		append(append(slices.Clone(sourceGlobals), "--no-lock", "snapshots"), filters...),
		append(append(remoteGlobals(true), "--no-lock", "snapshots"), filters...),
		append(append(remoteGlobals(true), "copy", "--from-repo=rclone:nas:/srv/restic"), filters...),
		append(append(remoteGlobals(true), "--no-lock", "snapshots"), filters...),
	}
	for i, c := range sup.calls {
		if !slices.Equal(c.args, wantArgs[i]) {
			t.Errorf("%s args =\n%q\nwant\n%q", c.verb, c.args, wantArgs[i])
		}
		if c.env["RCLONE_CONFIG_BK_SECRET_ACCESS_KEY"] != testSecret || c.env["RCLONE_CONFIG_NAS_PASS"] != testSourceSecret {
			t.Errorf("%s env = %v", c.verb, c.env)
		}
		if c.env["TMPDIR"] != sup.calls[0].env["TMPDIR"] {
			t.Errorf("%s has its own scratch directory %s", c.verb, c.env["TMPDIR"])
		}
	}
	if env := sup.calls[2].env; env["RESTIC_PASSWORD"] != testPassword || env["RESTIC_FROM_PASSWORD"] != testSourcePassword {
		t.Errorf("copy env = %v", env)
	}
	for _, i := range []int{0, 1, 3} {
		want := testPassword
		if i == 0 {
			want = testSourcePassword
		}
		if env := sup.calls[i].env; env["RESTIC_PASSWORD"] != want || env["RESTIC_FROM_PASSWORD"] != "" {
			t.Errorf("listing %d env = %v", i, env)
		}
	}
	wantCopy(t, res.Output.GetResticCopy(), 0, 0)

	// Chosen snapshots: after "--", without filters; the destination is
	// listed whole.
	sup = copyScript(emptyListing, emptyListing, emptyListing, reply{})
	if _, err := runCopy(t, sup, copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{testSnapID1} })); err != nil {
		t.Fatal(err)
	}
	wantArgs = [][]string{
		append(slices.Clone(sourceGlobals), "--no-lock", "snapshots", "--", testSnapID1),
		append(remoteGlobals(true), "--no-lock", "snapshots"),
		append(remoteGlobals(true), "copy", "--from-repo=rclone:nas:/srv/restic", "--", testSnapID1),
		append(remoteGlobals(true), "--no-lock", "snapshots"),
	}
	if len(sup.calls) != len(wantArgs) {
		t.Fatalf("calls of chosen snapshots = %q, want %d", sup.verbs(), len(wantArgs))
	}
	for i, c := range sup.calls {
		if !slices.Equal(c.args, wantArgs[i]) {
			t.Errorf("%s args of chosen snapshots =\n%q\nwant\n%q", c.verb, c.args, wantArgs[i])
		}
	}

	// Without filters: every snapshot, no "--".
	sup = copyScript(emptyListing, emptyListing, emptyListing, reply{})
	if _, err := runCopy(t, sup, copySpec()); err != nil {
		t.Fatal(err)
	}
	if len(sup.calls) != 4 || sup.calls[2].verb != "copy" {
		t.Fatalf("calls without filters = %q", sup.verbs())
	}
	if got := sup.calls[2].args; slices.Contains(got, "--") || got[len(got)-1] != "--from-repo=rclone:nas:/srv/restic" {
		t.Errorf("args without filters = %q", got)
	}
}

// TestCopyLocalRepositories: local repositories are resolved and claimed;
// rclone is started only for a repository on a remote.
func TestCopyLocalRepositories(t *testing.T) {
	t.Parallel()
	claims := &localfs.Claims{}
	sup := copyScript(emptyListing, emptyListing, emptyListing, reply{})
	te := newTestEnv(t, func(c *Config) { c.Claims, c.Supervisor = claims, sup })
	src, dst := te.local("nas"), te.local("offsite")
	spec := specWith(nil, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{Repository: localRepo(dst), FromRepository: &syncrv1.ResticRepository{
			Location: &syncrv1.Location{Path: src}, Password: testSourcePassword,
		}}}
	})
	if _, _, err := te.run(spec); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"--repo=" + src, "--json", "--no-lock", "snapshots"},
		{"--repo=" + dst, "--json", "--no-lock", "snapshots"},
		{"--repo=" + dst, "--json", "copy", "--from-repo=" + src},
		{"--repo=" + dst, "--json", "--no-lock", "snapshots"},
	}
	if len(sup.calls) != len(want) {
		t.Fatalf("calls = %q, want %d", sup.verbs(), len(want))
	}
	for i, c := range sup.calls {
		if !slices.Equal(c.args, want[i]) {
			t.Errorf("%s args = %q, want %q", c.verb, c.args, want[i])
		}
	}

	// A source another job holds exclusively (a restore into it) is in use.
	held := claims.Take(kindRestore)
	if err := held.Add(src, true); err != nil {
		t.Fatal(err)
	}
	_, _, err := te.run(spec)
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY)
	if !strings.Contains(err.Error(), "source repository") {
		t.Errorf("error = %v, want it to name the source", err)
	}
	held.Release()

	// A source outside the worker's folders is refused before anything
	// runs.
	n := len(sup.calls)
	spec.GetResticCopy().FromRepository.Location.Path = "/elsewhere/restic"
	_, _, err = te.run(spec)
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED)
	if !strings.Contains(err.Error(), "source repository path") || len(sup.calls) != n {
		t.Errorf("error = %v after %d calls, want it to name the source and no call", err, len(sup.calls)-n)
	}
}

// TestCopyOutput counts restic 0.19.1's copies from its recorded listings:
// a first copy saves both snapshots of the source, in the order of the
// source's listing (oldest first); a second one skips both (and prints
// nothing without --verbose).
func TestCopyOutput(t *testing.T) {
	t.Parallel()
	src, dst := fixture(t, "copy_src.out"), fixture(t, "copy_dst.out")
	res, err := runCopy(t, copyScript(src, emptyListing, dst, reply{stdout: fixture(t, "copy.out")}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 2, 0, [2]string{"f69a9dd3", "aeac4e3b"}, [2]string{"bb236842", "874543f3"})
	if len(res.Warnings) != 0 || res.Kept {
		t.Errorf("warnings = %q, kept %v", res.Warnings, res.Kept)
	}

	res, err = runCopy(t, copyScript(src, dst, dst, reply{}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 0, 2)
}

// TestCopyIgnoresItsText: restic copy prints a snapshot's paths, host and
// user name as they are, so a snapshot made outside Syncr can print lines
// that look like restic's saved and skipped lines (testdata/copy_injected.out,
// recorded with a host and a file name with line breaks). They change
// nothing: what restic says it saved or skipped is never read.
func TestCopyIgnoresItsText(t *testing.T) {
	t.Parallel()
	res, err := runCopy(t, copyScript(fixture(t, "copy_injected_src.out"), emptyListing, fixture(t, "copy_injected_dst.out"),
		reply{stdout: fixture(t, "copy_injected.out")}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 1, 0, [2]string{"e683a133", "52baffb3"})

	// The text of a copy of both snapshots, while the listings show that
	// the destination held them already.
	src, dst := fixture(t, "copy_src.out"), fixture(t, "copy_dst.out")
	res, err = runCopy(t, copyScript(src, dst, dst, reply{stdout: fixture(t, "copy.out")}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 0, 2)

	// Copies made without a word.
	res, err = runCopy(t, copyScript(src, emptyListing, dst, reply{}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 2, 0, [2]string{"f69a9dd3", "aeac4e3b"}, [2]string{"bb236842", "874543f3"})
}

// TestCopyOfCopies: copies copied on into a third repository record the
// first snapshot's ID as their original, not the ID of the snapshot they
// were copied from (testdata/copy_chained_dst.out); the pairs name the
// snapshots of the source the job copied from.
func TestCopyOfCopies(t *testing.T) {
	t.Parallel()
	src, third := fixture(t, "copy_dst.out"), fixture(t, "copy_chained_dst.out")
	res, err := runCopy(t, copyScript(src, emptyListing, third, reply{stdout: fixture(t, "copy_chained.out")}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 2, 0, [2]string{"aeac4e3b", "6901be37"}, [2]string{"874543f3", "8b4c4452"})

	res, err = runCopy(t, copyScript(src, third, third, reply{}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 0, 2)
}

// TestCopyNewSnapshotIsNoCopy: a snapshot that appears in the destination
// during the copy (a backup into it) is not counted as a copy.
func TestCopyNewSnapshotIsNoCopy(t *testing.T) {
	t.Parallel()
	res, err := runCopy(t, copyScript(fixture(t, "copy_src.out"), emptyListing, fixture(t, "snapshots_summary.out"), reply{}), copySpec())
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 0, 0)
}

// TestCopyMayBeCopy: of the destination's snapshots, the listings keep
// those whose original or ID is the persistent ID of a source snapshot.
func TestCopyMayBeCopy(t *testing.T) {
	t.Parallel()
	l := &copyListings{keys: map[string]struct{}{srcDocs: {}}}
	for _, tc := range []struct {
		sn   listedSnapshot
		want bool
	}{
		{listedSnapshot{ID: srcPhotos, Original: srcDocs}, true},
		{listedSnapshot{ID: srcDocs}, true},
		{listedSnapshot{ID: srcPhotos}, false},
		{listedSnapshot{ID: testSnapID1, Original: srcPhotos}, false},
	} {
		if got := l.mayBeCopy(tc.sn); got != tc.want {
			t.Errorf("mayBeCopy(%+v) = %v, want %v", tc.sn, got, tc.want)
		}
	}
}

// hexID is a snapshot ID of 64 times the hex digit c.
func hexID(c string) string { return strings.Repeat(c, 64) }

// listed is a listed snapshot with ID id and the given original ("" for
// none), with the fields of a backup of two folders; mutate changes it.
func listed(id, original string, mutate ...func(*listedSnapshot)) listedSnapshot {
	sn := listedSnapshot{
		ID: id, Original: original,
		Time: time.Date(2026, 11, 29, 22, 28, 51, 284208365, time.UTC), Tree: hexID("e"),
		Paths: []string{"/srv/docs", "/srv/photos"}, Hostname: "nas-01", Username: "syncr", UID: 1000, GID: 1000,
		Excludes: []string{"*.tmp", "cache"}, Tags: []string{"daily", "photos"},
	}
	for _, m := range mutate {
		m(&sn)
	}
	return sn
}

// TestCopyTally applies restic 0.19.1's rule (cmd_copy.go) to listings: a
// source snapshot is skipped when the destination held a similar snapshot
// filed under its persistent ID (the original, else the ID), and copied
// when the destination gained one whose original is that ID.
func TestCopyTally(t *testing.T) {
	t.Parallel()
	// o is an original snapshot elsewhere.
	a, b, o, x, z, null := hexID("a"), hexID("b"), hexID("f"), hexID("c"), hexID("d"), hexID("0")
	short := func(id string) string { return id[:8] }
	tags := func(tags ...string) func(*listedSnapshot) { return func(sn *listedSnapshot) { sn.Tags = tags } }
	tests := []struct {
		name            string
		src, held, made []listedSnapshot // made: the snapshots the copy added
		copied, skipped int32
		pairs           [][2]string
	}{
		{"a new copy", []listedSnapshot{listed(a, "")}, nil, []listedSnapshot{listed(x, a)}, 1, 0, [][2]string{{short(a), short(x)}}},
		{"a copy held already", []listedSnapshot{listed(a, "")}, []listedSnapshot{listed(x, a)}, nil, 0, 1, nil},
		{"the same snapshot held", []listedSnapshot{listed(a, "")}, []listedSnapshot{listed(a, "")}, nil, 0, 1, nil},
		{"a copy of a copy", []listedSnapshot{listed(a, o)}, nil, []listedSnapshot{listed(x, o)}, 1, 0, [][2]string{{short(a), short(x)}}},
		{"a copy of a copy held already", []listedSnapshot{listed(a, o)}, []listedSnapshot{listed(x, o)}, nil, 0, 1, nil},
		{"the original of a copy held", []listedSnapshot{listed(a, o)}, []listedSnapshot{listed(o, "")}, nil, 0, 1, nil},
		{"a copy held under the source's own ID only", []listedSnapshot{listed(a, o)}, []listedSnapshot{listed(x, a)}, []listedSnapshot{listed(z, o)}, 1, 0,
			[][2]string{{short(a), short(z)}}},
		{"retagged in the destination", []listedSnapshot{listed(a, "")}, []listedSnapshot{listed(x, a, tags("daily"))}, []listedSnapshot{listed(z, a)}, 1, 0,
			[][2]string{{short(a), short(z)}}},
		{"tags in another order", []listedSnapshot{listed(a, "")}, []listedSnapshot{listed(x, a, tags("photos", "daily"))}, nil, 0, 1, nil},
		{"excludes in another order", []listedSnapshot{listed(a, "")},
			[]listedSnapshot{listed(x, a, func(sn *listedSnapshot) { sn.Excludes = []string{"cache", "*.tmp"} })}, []listedSnapshot{listed(z, a)}, 1, 0,
			[][2]string{{short(a), short(z)}}},
		{"the same time in another zone", []listedSnapshot{listed(a, "")},
			[]listedSnapshot{listed(x, a, func(sn *listedSnapshot) { sn.Time = sn.Time.In(time.FixedZone("-03", -3*3600)) })}, nil, 0, 1, nil},
		{"another user ID", []listedSnapshot{listed(a, "")}, []listedSnapshot{listed(x, a, func(sn *listedSnapshot) { sn.UID = 0 })}, nil, 0, 0, nil},
		// restic's direction: every path of the source among the
		// destination's, which has as many.
		{"paths as restic compares them", []listedSnapshot{listed(a, "", func(sn *listedSnapshot) { sn.Paths = []string{"/srv/docs", "/srv/docs"} })},
			[]listedSnapshot{listed(x, a)}, nil, 0, 1, nil},
		// restic files no destination snapshot under a null original, but
		// keeps it in the copy it saves.
		{"a null original", []listedSnapshot{listed(a, null)}, []listedSnapshot{listed(x, null)}, []listedSnapshot{listed(z, null)}, 1, 0,
			[][2]string{{short(a), short(z)}}},
		{"a copy that failed before it saved the second", []listedSnapshot{listed(a, ""), listed(b, "")}, nil, []listedSnapshot{listed(x, a)}, 1, 0,
			[][2]string{{short(a), short(x)}}},
		{"a new snapshot that is no copy of the source", []listedSnapshot{listed(a, "")}, nil, []listedSnapshot{listed(x, a, tags("other"))}, 0, 0, nil},
		{"two source snapshots with one persistent ID", []listedSnapshot{listed(a, o), listed(b, o)}, nil, []listedSnapshot{listed(x, o), listed(z, o)}, 2, 0,
			[][2]string{{short(a), short(x)}, {short(b), short(z)}}},
		{"a source snapshot listed twice", []listedSnapshot{listed(a, ""), listed(a, "")}, nil, []listedSnapshot{listed(x, a)}, 1, 0,
			[][2]string{{short(a), short(x)}}},
		{"two source snapshots with one short ID", []listedSnapshot{listed(a, ""), listed(a[:8]+hexID("b")[8:], "")}, nil,
			[]listedSnapshot{listed(x, a), listed(z, a[:8]+hexID("b")[8:])}, 2, 0, [][2]string{{short(a), short(x)}, {short(a), short(z)}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := copyTally(tc.src, tc.held, append(slices.Clone(tc.held), tc.made...))
			wantCopy(t, out, tc.copied, tc.skipped, tc.pairs...)
		})
	}
}

// TestCopyTallyBound: a copy reports the first maxCopiedSnapshots pairs
// and counts them all.
func TestCopyTallyBound(t *testing.T) {
	t.Parallel()
	var src, saved []listedSnapshot
	for i := range maxCopiedSnapshots + 1 {
		id := fmt.Sprintf("%064x", i+1)
		src = append(src, listed(id, ""))
		saved = append(saved, listed(fmt.Sprintf("%064x", i+1<<20), id))
	}
	out := copyTally(src, nil, saved)
	if out.GetCopiedCount() != maxCopiedSnapshots+1 || len(out.GetCopied()) != maxCopiedSnapshots {
		t.Errorf("%d copied, %d pairs", out.GetCopiedCount(), len(out.GetCopied()))
	}
}

// TestCopyNamedSnapshots: restic copy's own reports of the named
// snapshots it did not find decide: they are warnings, and none found at
// all is NOT_FOUND, whatever the listing of the source saw; the snapshots
// it did not find count neither as copied nor as skipped.
func TestCopyNamedSnapshots(t *testing.T) {
	t.Parallel()
	missing := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	notFound := reply{stderr: fixture(t, "copy_missing.err")}
	// The listing of a missing snapshot, recorded (snapshots_missing.err).
	listedMissing := reply{stdout: emptyListing, stderr: fixture(t, "snapshots_missing.err")}
	sup := copyScript(emptyListing, emptyListing, emptyListing, notFound)
	sup.handle = withSourceListing(sup.handle, listedMissing)
	_, err := runCopy(t, sup, copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{missing} }))
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)

	// One of two is missing: the listing of the source reports it too,
	// as restic does (a full ID it cannot load), and stays complete.
	two := copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{srcDocs, missing} })
	sup = copyScript(nil, emptyListing, fixture(t, "copy_dst_one.out"), notFound)
	sup.handle = withSourceListing(sup.handle, reply{stdout: fixture(t, "copy_src_one.out"), stderr: fixture(t, "snapshots_missing.err")})
	res, err := runCopy(t, sup, two)
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 1, 0, [2]string{"f69a9dd3", "6ca9f10f"})
	if !slices.Equal(res.Warnings, []string{"snapshot " + missing + " was not found and was ignored"}) {
		t.Errorf("warnings = %q", res.Warnings)
	}

	// restic copy did not report missing a snapshot the listing could not
	// load: it may have copied it, and the copy is not counted.
	sup = copyScript(nil, emptyListing, fixture(t, "copy_dst_one.out"), reply{})
	sup.handle = withSourceListing(sup.handle, reply{stdout: fixture(t, "copy_src_one.out"), stderr: fixture(t, "snapshots_missing.err")})
	res, err = runCopy(t, sup, two)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0],
		"restic snapshots could not load the snapshot 01234567 of the source repository, which restic copy did not report missing") {
		t.Errorf("output %v, warnings %q", res.Output, res.Warnings)
	}

	// A snapshot that was not named, left out of the listing, makes it
	// incomplete.
	sup = copyScript(nil, emptyListing, fixture(t, "copy_dst_one.out"), reply{})
	sup.handle = withSourceListing(sup.handle, reply{stdout: fixture(t, "copy_src_one.out"), stderr: fixture(t, "snapshots_unreadable.err")})
	res, err = runCopy(t, sup, two)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "restic snapshots could not load the snapshot 5b7d54a2") {
		t.Errorf("output %v, warnings %q", res.Output, res.Warnings)
	}

	// restic copy did not find a snapshot the listing of the source saw:
	// it copied nothing, so the job is NOT_FOUND.
	ignoredDocs := reply{stderr: []string{`Ignoring "` + srcDocs + `": failed to load snapshot f69a9dd3: unexpected HTTP response (500): 500 Internal Server Error`}}
	_, err = runCopy(t, copyScript(fixture(t, "copy_src_one.out"), fixture(t, "copy_dst_one.out"), fixture(t, "copy_dst_one.out"), ignoredDocs),
		copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{srcDocs} }))
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)

	// Of two, it found one: the other counts neither as skipped (the
	// destination holds a copy of each) nor as copied.
	ignoredPhotos := reply{stderr: []string{`Ignoring "` + srcPhotos + `": failed to load snapshot bb236842: unexpected HTTP response (500): 500 Internal Server Error`}}
	dst := fixture(t, "copy_dst.out")
	res, err = runCopy(t, copyScript(fixture(t, "copy_src.out"), dst, dst, ignoredPhotos),
		copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{srcDocs, srcPhotos} }))
	if err != nil {
		t.Fatal(err)
	}
	wantCopy(t, res.Output.GetResticCopy(), 0, 1)

	// Without a listing of the source, restic's word decides too.
	failing := copyScript(nil, emptyListing, emptyListing, notFound)
	_, err = runCopy(t, failing, copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{missing} }))
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)
}

// withSourceListing answers the listings of the source with r, and every
// other call with handle.
func withSourceListing(handle func(call) reply, r reply) func(call) reply {
	return func(c call) reply {
		if c.verb == "snapshots" && c.env["RESTIC_PASSWORD"] == testSourcePassword {
			return r
		}
		return handle(c)
	}
}

// TestCopyKeepsWhatItSaved: a copy that fails after restic saved snapshots
// reports those the destination gained (they are complete snapshots),
// whatever restic's text says; one that saved nothing keeps nothing.
func TestCopyKeepsWhatItSaved(t *testing.T) {
	t.Parallel()
	failed := reply{exit: exitFatal, stdout: fixture(t, "copy.out"), stderr: []string{`{"message_type":"exit_error","code":1,"message":"Fatal: ReadFull: unexpected EOF"}`}}
	src := fixture(t, "copy_src.out")
	res, err := runCopy(t, copyScript(src, emptyListing, fixture(t, "copy_dst_one.out"), failed), copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if !res.Kept {
		t.Error("not kept")
	}
	wantCopy(t, res.Output.GetResticCopy(), 1, 0, [2]string{"f69a9dd3", "6ca9f10f"})

	// restic decides each skip as it reaches the source snapshot, so the
	// listings cannot tell which skips a failed copy got to: the
	// destination held a copy of the first snapshot, and the copy of the
	// second is kept without a skip.
	held := fixture(t, "copy_dst_one.out")
	after := listingWith(t, [][]string{held, fixture(t, "copy_dst.out")}, "6ca9f10f", "874543f3")
	res, err = runCopy(t, copyScript(src, held, after, failed), copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if !res.Kept {
		t.Error("not kept")
	}
	wantCopy(t, res.Output.GetResticCopy(), 1, 0, [2]string{"bb236842", "874543f3"})

	// Nothing saved: nothing kept.
	res, _ = runCopy(t, copyScript(src, emptyListing, emptyListing, failed), copySpec())
	if res.Kept || res.Output != nil {
		t.Errorf("kept %v, output %v", res.Kept, res.Output)
	}
}

// listingWith returns a "restic snapshots --json" line of the snapshots
// of listings (each the lines of a recorded listing) whose short IDs are
// given, in that order.
func listingWith(t *testing.T, listings [][]string, shortIDs ...string) []string {
	t.Helper()
	var all []json.RawMessage
	for _, l := range listings {
		var entries []json.RawMessage
		if err := json.Unmarshal([]byte(strings.Join(l, "")), &entries); err != nil {
			t.Fatal(err)
		}
		all = append(all, entries...)
	}
	out := []json.RawMessage{}
	for _, short := range shortIDs {
		for _, e := range all {
			var sn struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(e, &sn); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(sn.ID, short) {
				out = append(out, e)
			}
		}
	}
	line, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return []string{string(line)}
}

// TestCopyStoppedKeepsWhatItSaved: after a copy that was stopped, the
// destination is listed with a context of its own, and what the copy saved
// is kept.
func TestCopyStoppedKeepsWhatItSaved(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sup := copyScript(fixture(t, "copy_src.out"), emptyListing, fixture(t, "copy_dst_one.out"), reply{})
	handle := sup.handle
	sup.handle = func(c call) reply {
		r := handle(c)
		if c.verb == "copy" {
			cancel()
			r = reply{err: &proc.CanceledError{Path: fakeResticBin, ExitCode: -1, Cause: context.Canceled}}
		}
		return r
	}
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, err := te.runners[kindCopy].Run(ctx, runnerJob(copySpec()), func(runner.Progress) {})
	if !runner.Canceled(err) {
		t.Fatalf("error = %v, want the copy's cancellation", err)
	}
	if got, want := sup.verbs(), []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}; !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	wantStoppedListing(t, sup.calls[3])
	if !res.Kept {
		t.Error("not kept")
	}
	wantCopy(t, res.Output.GetResticCopy(), 1, 0, [2]string{"f69a9dd3", "6ca9f10f"})
}

// wantStoppedListing fails t unless c, a listing after the job's context
// ended, ran with a live context that ends within stoppedListingDeadline,
// and a grace period of stoppedListingGrace.
func wantStoppedListing(t *testing.T, c call) {
	t.Helper()
	if c.ctxErr != nil {
		t.Errorf("the destination was listed with an ended context: %v", c.ctxErr)
	}
	if left := time.Until(c.deadline); c.deadline.IsZero() || left <= 0 || left > stoppedListingDeadline {
		t.Errorf("the listing's context ends in %v, want within %v", left, stoppedListingDeadline)
	}
	if c.grace != stoppedListingGrace {
		t.Errorf("the listing's grace period = %v, want %v", c.grace, stoppedListingGrace)
	}
}

// TestCopyStoppedDuringTheLastListing: a copy that restic completed
// succeeds, with its counts, when its job is stopped (here cancelled)
// during the listing of the destination after it: the destination is
// listed once more, with a context of its own.
func TestCopyStoppedDuringTheLastListing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sup := copyScript(fixture(t, "copy_src.out"), emptyListing, fixture(t, "copy_dst.out"), reply{})
	handle := sup.handle
	sup.handle = func(c call) reply {
		if c.verb == "snapshots" && len(sup.calls) == 4 {
			cancel()
			return reply{err: &proc.CanceledError{Path: fakeResticBin, ExitCode: -1, Cause: context.Canceled}}
		}
		return handle(c)
	}
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, err := te.runners[kindCopy].Run(ctx, runnerJob(copySpec()), func(runner.Progress) {})
	if err != nil {
		t.Fatalf("error = %v, want the copy's success", err)
	}
	if got, want := sup.verbs(), []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots", "restic snapshots"}; !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	wantStoppedListing(t, sup.calls[4])
	if res.Kept || len(res.Warnings) != 0 {
		t.Errorf("kept %v, warnings %q", res.Kept, res.Warnings)
	}
	wantCopy(t, res.Output.GetResticCopy(), 2, 0, [2]string{"f69a9dd3", "aeac4e3b"}, [2]string{"bb236842", "874543f3"})

	// The second listing fails too: no counts, and a warning.
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	sup = copyScript(fixture(t, "copy_src.out"), emptyListing, fixture(t, "copy_dst.out"), reply{})
	handle = sup.handle
	sup.handle = func(c call) reply {
		switch {
		case c.verb == "snapshots" && len(sup.calls) == 4:
			cancel()
			return reply{err: &proc.CanceledError{Path: fakeResticBin, ExitCode: -1, Cause: context.Canceled}}
		case c.verb == "snapshots" && len(sup.calls) == 5:
			return exitError(exitFatal, "Fatal: unable to open the repository")
		}
		return handle(c)
	}
	te = newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, err = te.runners[kindCopy].Run(ctx, runnerJob(copySpec()), func(runner.Progress) {})
	if err != nil {
		t.Fatalf("error = %v, want the copy's success", err)
	}
	if res.Output != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0],
		"listing the snapshots of the destination repository after the job was stopped failed: restic snapshots: command failed") {
		t.Errorf("output %v, warnings %q", res.Output, res.Warnings)
	}
}

// jumpingClock reads base until jump is called, and then a minute later
// at every read: after a stop, no time is ever left.
type jumpingClock struct {
	mu     sync.Mutex
	base   time.Time
	jumped bool
	reads  int
}

func (c *jumpingClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.jumped {
		return c.base
	}
	c.reads++
	return c.base.Add(time.Duration(c.reads) * time.Minute)
}

func (c *jumpingClock) jump() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jumped = true
}

// TestCopyStoppedTooLongAgo: no listing runs after the job's context ended
// once stoppedListingDeadline has passed since: a stopped copy keeps
// nothing, and one that restic completed succeeds without counts.
func TestCopyStoppedTooLongAgo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stop  int // the call that stops the job
		calls []string
	}{
		{"during the copy", 3, []string{"restic snapshots", "restic snapshots", "restic copy"}},
		{"during the last listing", 4, []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			clock := &jumpingClock{base: time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)}
			sup := copyScript(fixture(t, "copy_src.out"), emptyListing, fixture(t, "copy_dst.out"), reply{})
			handle := sup.handle
			sup.handle = func(c call) reply {
				r := handle(c)
				if len(sup.calls) == tc.stop {
					clock.jump()
					cancel()
					r = reply{err: &proc.CanceledError{Path: fakeResticBin, ExitCode: -1, Cause: context.Canceled}}
				}
				return r
			}
			te := newTestEnv(t, func(c *Config) { c.Supervisor, c.now = sup, clock.now })
			res, err := te.runners[kindCopy].Run(ctx, runnerJob(copySpec()), func(runner.Progress) {})
			if got := sup.verbs(); !slices.Equal(got, tc.calls) {
				t.Errorf("calls = %q, want %q", got, tc.calls)
			}
			if res.Kept || res.Output != nil {
				t.Errorf("kept %v, output %v", res.Kept, res.Output)
			}
			if tc.stop == 3 {
				if !runner.Canceled(err) {
					t.Errorf("error = %v, want the copy's cancellation", err)
				}
				return
			}
			if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "the job was stopped too long ago to list the snapshots") {
				t.Errorf("error %v, warnings %q", err, res.Warnings)
			}
		})
	}
}

// TestCopyChangedNothing: a copy that failed while restic opened the
// repositories (exit codes 10, 12; 11 below) saved nothing, so the
// destination is not listed again.
func TestCopyChangedNothing(t *testing.T) {
	t.Parallel()
	for _, code := range []int{exitNoRepository, exitWrongPassword} {
		sup := copyScript(fixture(t, "copy_src.out"), emptyListing, fixture(t, "copy_dst.out"), reply{exit: code})
		res, err := runCopy(t, sup, copySpec())
		if err == nil || res.Kept || res.Output != nil {
			t.Errorf("exit %d: error %v, kept %v, output %v", code, err, res.Kept, res.Output)
		}
		if got, want := sup.verbs(), []string{"restic snapshots", "restic snapshots", "restic copy"}; !slices.Equal(got, want) {
			t.Errorf("exit %d: calls = %q, want %q", code, got, want)
		}
	}
}

// TestCopyUncounted: when a listing fails, the copy still runs; one that
// succeeds reports no counts and a warning that says why (scrubbed of
// secrets), and the listings after the first that failed do not run.
func TestCopyUncounted(t *testing.T) {
	t.Parallel()
	src, dst := fixture(t, "copy_src.out"), fixture(t, "copy_dst.out")
	leaky := exitError(exitFatal, "Fatal: unable to open repository with "+testPassword+" "+testSourceSecret)
	for _, tc := range []struct {
		name   string
		handle func(c call, ran bool) (reply, bool)
		calls  []string
		why    string
	}{
		{"the source", func(c call, _ bool) (reply, bool) {
			return leaky, c.env["RESTIC_PASSWORD"] == testSourcePassword
		}, []string{"restic snapshots", "restic copy"}, "listing the snapshots of the source repository failed: restic snapshots: command failed (exit code 1): Fatal: unable to open repository with"},
		{"the destination before", func(c call, ran bool) (reply, bool) {
			return leaky, c.env["RESTIC_PASSWORD"] == testPassword && !ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy"}, "listing the snapshots of the destination repository before the copy failed"},
		{"the destination after", func(_ call, ran bool) (reply, bool) {
			return leaky, ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}, "listing the snapshots of the destination repository after the copy failed"},
		{"a listing cut short", func(_ call, ran bool) (reply, bool) {
			return reply{stdout: []string{`[{"id":"` + srcDocs + `"`}}, ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}, "after the copy failed: parse restic snapshots result"},
		{"no listing", func(_ call, ran bool) (reply, bool) {
			return reply{}, ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}, "after the copy failed: restic snapshots printed no listing"},
		// restic snapshots exits 0 when it leaves a snapshot out
		// (testdata/snapshots_unreadable.err: a snapshot file it cannot
		// read), or stops listing.
		{"a snapshot of the source left out", func(c call, _ bool) (reply, bool) {
			return reply{stdout: src, stderr: fixture(t, "snapshots_unreadable.err")}, c.env["RESTIC_PASSWORD"] == testSourcePassword
		}, []string{"restic snapshots", "restic copy"}, "listing the snapshots of the source repository failed: restic snapshots could not load the snapshot 5b7d54a2"},
		{"a snapshot of the destination left out", func(c call, ran bool) (reply, bool) {
			return reply{stdout: emptyListing, stderr: fixture(t, "snapshots_unreadable.err")}, c.env["RESTIC_PASSWORD"] == testPassword && !ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy"}, "before the copy failed: restic snapshots could not load the snapshot 5b7d54a2"},
		{"a listing restic stopped", func(_ call, ran bool) (reply, bool) {
			return reply{stdout: dst, stderr: []string{"could not load snapshots: List(<snapshot>) returned error: context deadline exceeded"}}, ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"},
			"after the copy failed: restic snapshots could not list every snapshot: could not load snapshots: List(<snapshot>)"},
		{"a snapshot without an ID", func(_ call, ran bool) (reply, bool) {
			return reply{stdout: []string{`[{"id":"c5bca504","original":"` + srcDocs + `"}]`}}, ran
		}, []string{"restic snapshots", "restic snapshots", "restic copy", "restic snapshots"}, "after the copy failed: restic snapshots listed a snapshot without a valid ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			script := copyScript(src, emptyListing, dst, reply{})
			ran := false
			sup := &scriptSupervisor{handle: func(c call) reply {
				if c.verb == "snapshots" {
					if r, ok := tc.handle(c, ran); ok {
						return r
					}
				}
				ran = ran || c.verb == "copy"
				return script.handle(c)
			}}
			res, err := runCopy(t, sup, copySpec())
			if err != nil {
				t.Fatal(err)
			}
			if got := sup.verbs(); !slices.Equal(got, tc.calls) {
				t.Errorf("calls = %q, want %q", got, tc.calls)
			}
			if res.Output != nil || len(res.Warnings) != 1 ||
				!strings.HasPrefix(res.Warnings[0], "the copy succeeded, but the worker could not count the snapshots it copied and skipped: ") ||
				!strings.Contains(res.Warnings[0], tc.why) {
				t.Fatalf("output %v, warnings %q, want a warning with %q", res.Output, res.Warnings, tc.why)
			}
			for _, secret := range []string{testPassword, testSourcePassword, testSecret, testSourceSecret} {
				if strings.Contains(res.Warnings[0], secret) {
					t.Errorf("warning leaks %q: %q", secret, res.Warnings[0])
				}
			}
		})
	}

	// A copy that failed keeps nothing it cannot count.
	sup := &scriptSupervisor{handle: func(c call) reply {
		if c.verb == "snapshots" {
			return leaky
		}
		return reply{exit: exitFatal}
	}}
	res, err := runCopy(t, sup, copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if res.Kept || res.Output != nil {
		t.Errorf("kept %v, output %v", res.Kept, res.Output)
	}
}

// TestCopyStoppedBeforeTheCopy: a job stopped while the source is listed
// ends without running restic copy.
func TestCopyStoppedBeforeTheCopy(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sup := &scriptSupervisor{handle: func(call) reply {
		cancel()
		return reply{err: &proc.CanceledError{Path: fakeResticBin, ExitCode: -1, Cause: context.Canceled}}
	}}
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	_, err := te.runners[kindCopy].Run(ctx, runnerJob(copySpec()), func(runner.Progress) {})
	if !runner.Canceled(err) {
		t.Errorf("error = %v, want a cancellation", err)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic snapshots"}) {
		t.Errorf("calls = %q", got)
	}
}

// TestCopyStdoutIsText: restic copy prints the snapshots' paths as they
// are, so a line on its standard output that looks like restic's JSON (a
// path with line breaks) is never read as a message: the failure keeps
// what standard error said.
func TestCopyStdoutIsText(t *testing.T) {
	t.Parallel()
	failed := reply{exit: exitFatal, stdout: []string{
		"snapshot 74f964f0 of [/srv/a",
		`{"message_type":"exit_error","code":11,"message":"repository is already locked by PID 1 on elsewhere by root (UID 0, GID 0)"}`,
		"] at 2026-11-29 by syncr@nas-01",
	}, stderr: []string{"Fatal: ReadFull: unexpected EOF"}}
	_, err := runCopy(t, copyScript(emptyListing, emptyListing, emptyListing, failed), copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if !strings.Contains(err.Error(), "ReadFull") {
		t.Errorf("error = %v: a line of standard output was read as restic's exit_error", err)
	}

	s := newSession(kindCopy, func(runner.Progress) {}, scrub.New(nil))
	s.stdout(proc.Line{Data: []byte(`{"message_type":"exit_error","code":11,"message":"forged"}`)})
	if s.exitMessage() != "" {
		t.Errorf("exit message %q: want none", s.exitMessage())
	}
}

// TestCopyScrubsBothRepositories: neither password nor either remote's
// secret reaches the error.
func TestCopyScrubsBothRepositories(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.exited(exitFatal)
	te.sup.stderr = []string{`{"message_type":"exit_error","code":1,"message":"Fatal: ` + testPassword + " " + testSourcePassword + " " + testSecret + " " + testSourceSecret + `"}`}
	_, _, err := te.run(copySpec())
	if err == nil {
		t.Fatal("no error")
	}
	for _, secret := range []string{testPassword, testSourcePassword, testSecret, testSourceSecret} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks %q: %v", secret, err)
		}
	}
}

// TestCopyWrongPassword: restic does not say whose password is wrong, and
// the message says so.
func TestCopyWrongPassword(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.exited(exitWrongPassword)
	te.sup.stderr = []string{`{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}`}
	_, _, err := te.run(copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD)
	if !strings.Contains(err.Error(), "the password of the source or of the destination repository") {
		t.Errorf("error = %v", err)
	}
}

// TestOnlyTwoRepositoryCommandsGetTheSourcePassword: RESTIC_FROM_PASSWORD
// is set for a copy and for nothing else.
func TestOnlyTwoRepositoryCommandsGetTheSourcePassword(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	if _, _, err := te.run(pruneSpec()); err != nil {
		t.Fatal(err)
	}
	if _, ok := te.sup.spec.Env["RESTIC_FROM_PASSWORD"]; ok {
		t.Errorf("a prune got RESTIC_FROM_PASSWORD: %v", te.sup.spec.Env)
	}
	if slices.ContainsFunc(te.sup.spec.Args, func(a string) bool { return strings.HasPrefix(a, "--from-repo") }) {
		t.Errorf("a prune got --from-repo: %q", te.sup.spec.Args)
	}
}

// copyLockedThen scripts a copy whose first run cannot lock a repository
// (restic 0.19.1's exit_error of testdata/lock_live.err, storage ID
// 8c598602), whose repositories list locks as lists says (by password:
// testSourcePassword or testPassword), each a lock of the worker's own
// host and user (testdata/cat_lock.out) unless held says otherwise (by
// lock ID), whose unlocks answer unlock, and whose second copy answers
// again. The source lists the snapshots of testdata/copy_src.out, and the
// destination none before the second copy and those of copy_dst.out
// after it.
func copyLockedThen(t *testing.T, lists map[string][]string, held map[string][]string, unlock, again reply) *scriptSupervisor {
	t.Helper()
	locked := reply{exit: exitLocked, stderr: fixture(t, "lock_live.err")}
	mine := fixture(t, "cat_lock.out")
	src, dst := fixture(t, "copy_src.out"), fixture(t, "copy_dst.out")
	copies := 0
	return &scriptSupervisor{handle: func(c call) reply {
		switch c.verb {
		case "snapshots":
			switch {
			case c.env["RESTIC_PASSWORD"] == testSourcePassword:
				return reply{stdout: src}
			case copies == 2:
				return reply{stdout: dst}
			}
			return reply{stdout: emptyListing}
		case "list":
			return reply{stdout: lists[c.env["RESTIC_PASSWORD"]]}
		case "cat":
			if lock, ok := held[c.args[len(c.args)-1]]; ok {
				return reply{stdout: lock}
			}
			return reply{stdout: mine}
		case "unlock":
			return unlock
		case "copy":
			if copies++; copies == 1 {
				return locked
			}
			return again
		}
		return reply{exit: 1, stderr: []string{"unexpected " + c.verb}}
	}}
}

const heldLock = "8c598602aa4cb0b3cc4f2046f8e6d90bd6a8c6ea7c7bdbc41b58d7d4c7ad2e0f"

// TestCopyStaleLock: a copy that meets a lock finds the repository that
// holds it, reads every lock of that one and unlocks only it (with its own
// password, no second repository) and, as unlock removed a lock, runs once
// more with a warning.
func TestCopyStaleLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		lists    map[string][]string
		password string // of the repository unlocked
		repo     string
	}{
		{"in the source", map[string][]string{testSourcePassword: {heldLock}}, testSourcePassword, "--repo=rclone:nas:/srv/restic"},
		{"in the destination", map[string][]string{testPassword: {heldLock}}, testPassword, "--repo=rclone:bk:bucket/repo one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := copyLockedThen(t, tc.lists, nil, reply{stdout: fixture(t, "unlock.out")}, reply{stdout: fixture(t, "copy.out")})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			res, _, err := te.run(copySpec())
			if err != nil {
				t.Fatal(err)
			}
			// The listings of both repositories come first. Then
			// lockedRepository lists the locks of the source, and of the
			// destination when the source does not hold the lock; the
			// check lists and reads the locks of the one that does. The
			// destination is listed again after the second copy only.
			wantVerbs := []string{"restic snapshots", "restic snapshots", "restic copy", "restic list", "restic list", "restic cat", "restic unlock", "restic copy", "restic snapshots"}
			if tc.password == testPassword {
				wantVerbs = []string{"restic snapshots", "restic snapshots", "restic copy", "restic list", "restic list", "restic list", "restic cat", "restic unlock", "restic copy", "restic snapshots"}
			}
			if got := sup.verbs(); !slices.Equal(got, wantVerbs) {
				t.Fatalf("calls = %q, want %q", got, wantVerbs)
			}
			n := len(sup.calls)
			for _, c := range []call{sup.calls[n-5], sup.calls[n-4], sup.calls[n-3]} { // list, cat, unlock
				if c.env["RESTIC_PASSWORD"] != tc.password || !slices.Contains(c.args, tc.repo) ||
					slices.Contains(c.args, "--remove-all") || slices.ContainsFunc(c.args, func(a string) bool { return strings.HasPrefix(a, "--from-repo") }) {
					t.Errorf("%s = %q, env %v", c.verb, c.args, c.env)
				}
				if _, ok := c.env["RESTIC_FROM_PASSWORD"]; ok {
					t.Errorf("the %s got RESTIC_FROM_PASSWORD", c.verb)
				}
			}
			if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "removed 1 stale lock") {
				t.Errorf("warnings = %q", res.Warnings)
			}
			// The listing of the destination before the first copy holds
			// for the second: the first changed nothing.
			wantCopy(t, res.Output.GetResticCopy(), 2, 0, [2]string{"f69a9dd3", "aeac4e3b"}, [2]string{"bb236842", "874543f3"})
		})
	}
}

// TestCopyLockNotStale: the message names the repository that holds the
// lock, or both when neither lists it (both are then checked and
// unlocked).
func TestCopyLockNotStale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lists   map[string][]string
		where   string
		unlocks int
	}{
		{"in the destination", map[string][]string{testPassword: {heldLock}}, "destination repository: lock held by PID 2567758", 1},
		{"in the source", map[string][]string{testSourcePassword: {heldLock}}, "source repository: lock held by PID 2567758", 1},
		{"gone meanwhile", nil, "source or destination repository: lock held by PID 2567758", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := copyLockedThen(t, tc.lists, nil, reply{}, reply{})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			_, _, err := te.run(copySpec())
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
			if want := "(exit code 11): " + tc.where; !strings.Contains(err.Error(), want) || !strings.HasSuffix(err.Error(), "it is not stale, so the worker left it in place") {
				t.Errorf("error = %q, want %q", err, want)
			}
			unlocks := 0
			for _, v := range sup.verbs() {
				if v == "restic unlock" {
					unlocks++
				}
				if v == "restic copy" && unlocks > 0 {
					t.Error("restic copy ran again")
				}
			}
			if unlocks != tc.unlocks {
				t.Errorf("calls = %q, want %d unlocks", sup.verbs(), tc.unlocks)
			}
		})
	}
}

// TestCopyLockOfAnotherLocalUser: the guard of the other runners applies
// to the repository the worker would unlock, and to both when it cannot
// tell which holds the lock; the message still names the repository.
func TestCopyLockOfAnotherLocalUser(t *testing.T) {
	t.Parallel()
	const otherLock = "abababababababababababababababababababababababababababababababab"
	ada := lockJSON(t, "worker-01", "ada", time.Now())
	tests := []struct {
		name  string
		lists map[string][]string
		held  map[string][]string
		// calls before the unlock, and note what the message adds
		// ("" when the worker unlocks).
		calls []string
		note  string
	}{
		{"the reported lock, in the source", map[string][]string{testSourcePassword: {heldLock}}, map[string][]string{heldLock: ada},
			[]string{"restic snapshots", "restic snapshots", "restic copy", "restic list", "restic list", "restic cat"},
			"source repository: lock held by PID 2567758 on worker-01 (user syncr), created 2026-11-22 00:45:02 (just now), storage ID 8c598602; " +
				"lock 8c598602 of the source repository was made on this worker's machine by user ada less than 30 minutes ago, " +
				"and the worker cannot check that user's restic process, so the worker left the locks in place"},
		// The reported lock is gone, so the worker checks both
		// repositories: the source holds another local user's lock.
		{"another lock, when the worker cannot tell", map[string][]string{testSourcePassword: {otherLock}}, map[string][]string{otherLock: ada},
			[]string{"restic snapshots", "restic snapshots", "restic copy", "restic list", "restic list", "restic list", "restic cat"},
			"source or destination repository: lock held by PID 2567758 on worker-01 (user syncr), created 2026-11-22 00:45:02 (just now), storage ID 8c598602; " +
				"lock abababab of the source repository was made on this worker's machine by user ada less than 30 minutes ago"},
		{"in the destination, when the worker cannot tell", map[string][]string{testPassword: {otherLock}}, map[string][]string{otherLock: ada},
			[]string{"restic snapshots", "restic snapshots", "restic copy", "restic list", "restic list", "restic list", "restic list", "restic cat"},
			"lock abababab of the destination repository was made on this worker's machine by user ada less than 30 minutes ago"},
		// The worker unlocks only the source, so a lock of another user in
		// the destination does not matter.
		{"in the other repository", map[string][]string{testSourcePassword: {heldLock}, testPassword: {otherLock}}, map[string][]string{otherLock: ada},
			[]string{"restic snapshots", "restic snapshots", "restic copy", "restic list", "restic list", "restic cat", "restic unlock"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := copyLockedThen(t, tc.lists, tc.held, reply{}, reply{})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			_, _, err := te.run(copySpec())
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
			if got := sup.verbs(); !slices.Equal(got, tc.calls) {
				t.Errorf("calls = %q, want %q", got, tc.calls)
			}
			want := tc.note
			if want == "" {
				want = "it is not stale, so the worker left it in place"
			}
			if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

// TestCopyLockedAgain: a second run that meets a lock names its repository
// too.
func TestCopyLockedAgain(t *testing.T) {
	t.Parallel()
	again := reply{exit: exitLocked, stderr: fixture(t, "lock_live.err")}
	sup := copyLockedThen(t, map[string][]string{testSourcePassword: {heldLock}}, nil, reply{stdout: fixture(t, "unlock.out")}, again)
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, _, err := te.run(copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
	if !strings.Contains(err.Error(), "(exit code 11): source repository: lock held by") || len(res.Warnings) != 1 {
		t.Errorf("error = %q, warnings %q", err, res.Warnings)
	}
}

// TestProberInitCopiesChunkerParameters: an init with a repository to copy
// the chunker parameters of passes it as --from-repo with
// --copy-chunker-params and its password in RESTIC_FROM_PASSWORD; the
// config read that follows gets neither, and errors name no password.
func TestProberInitCopiesChunkerParameters(t *testing.T) {
	t.Parallel()
	p, sup, _ := newTestProber(t, func(c call) reply {
		if c.verb == "init" {
			return reply{stdout: fixture(t, "init.out")}
		}
		return reply{stdout: fixture(t, "cat_config.out")}
	})
	remotes := []*syncrv1.RemoteDefinition{s3Remote(), nasRemote()}
	if _, err := p.Init(t.Context(), testProbeID, remotes, &syncrv1.ProbeResticInit{Repository: remoteRepo(), FromRepository: sourceRepo()}); err != nil {
		t.Fatal(err)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic init", "restic cat"}) {
		t.Fatalf("calls = %q", got)
	}
	init, cat := sup.calls[0], sup.calls[1]
	if want := append(remoteGlobals(false), "init", "--from-repo=rclone:nas:/srv/restic", "--copy-chunker-params"); !slices.Equal(init.args, want) {
		t.Errorf("init args = %q\nwant %q", init.args, want)
	}
	if init.env["RESTIC_FROM_PASSWORD"] != testSourcePassword || init.env["RESTIC_PASSWORD"] != testPassword {
		t.Errorf("init env = %v", init.env)
	}
	if _, ok := cat.env["RESTIC_FROM_PASSWORD"]; ok || slices.ContainsFunc(cat.args, func(a string) bool { return strings.HasPrefix(a, "--from-repo") }) {
		t.Errorf("cat = %q, env %v", cat.args, cat.env)
	}

	failing, _, _ := newTestProber(t, func(call) reply {
		return exitError(12, "Fatal: wrong password or no key found for "+testSourcePassword+" "+testSourceSecret)
	})
	_, err := failing.Init(t.Context(), testProbeID, remotes, &syncrv1.ProbeResticInit{Repository: remoteRepo(), FromRepository: sourceRepo()})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD)
	if strings.Contains(err.Error(), testSourcePassword) || strings.Contains(err.Error(), testSourceSecret) ||
		!strings.Contains(err.Error(), "whose chunker parameters are copied") {
		t.Errorf("error = %v", err)
	}
}

// TestListingReport: a snapshot listing keeps restic's reports of the
// snapshots it left out (each ID once, at most maxLeftOut) and its first
// report that it could not list them all; other sessions keep none.
func TestListingReport(t *testing.T) {
	t.Parallel()
	s := newSession(kindUnlock, func(runner.Progress) {}, scrub.New(nil))
	s.listing = true
	for _, l := range append(fixture(t, "snapshots_missing.err"),
		`Ignoring "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": again`,
		"rclone: 2026/12/13 03:02:24 ERROR : snapshots: list failed",
		`Ignoring "filters": explicit snapshot ids are given`,
		"error printing snapshots: write /dev/stdout: broken pipe",
	) {
		s.stderr(proc.Line{Data: []byte(l)})
	}
	if !slices.Equal(s.leftOut, []string{"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}) ||
		s.unlisted != `Ignoring "filters": explicit snapshot ids are given` || s.leftOutOver {
		t.Errorf("left out %q (more: %v), unlisted %q", s.leftOut, s.leftOutOver, s.unlisted)
	}

	s = newSession(kindUnlock, func(runner.Progress) {}, scrub.New(nil))
	s.listing = true
	for i := range maxLeftOut + 1 {
		s.stderr(proc.Line{Data: fmt.Appendf(nil, `Ignoring "%064x": failed to load snapshot`, i)})
	}
	if len(s.leftOut) != maxLeftOut || !s.leftOutOver {
		t.Errorf("%d left out (more: %v), want %d and more", len(s.leftOut), s.leftOutOver, maxLeftOut)
	}

	s = newSession(kindUnlock, func(runner.Progress) {}, scrub.New(nil))
	s.stderr(proc.Line{Data: []byte("could not load snapshots: boom")})
	if s.unlisted != "" || len(s.leftOut) != 0 {
		t.Errorf("a session that is no listing kept %q, %q", s.unlisted, s.leftOut)
	}
}
