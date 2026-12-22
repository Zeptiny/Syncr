package restic

import (
	"bytes"
	"context"
	"slices"
	"strings"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// Snapshots that are gone. A forget, a tag or a copy of chosen snapshots may
// name one that an earlier job forgot, or gave a new ID. The job skips it
// with a warning, and fails with NOT_FOUND only when none is left.
//
// restic does not do that: it ends with exit code 1 at the first named
// snapshot it cannot load (restic 0.20.0, SnapshotFilter.FindAll; 0.19 went
// on with the others), and a tag has changed the ones before it by then.
// Its message quotes the backend's error, so it does not say in a form the
// worker could rely on that the snapshot is gone rather than unreadable. So
// the worker looks first which of the named snapshots are there
// (lookUpSnapshots), and gives restic only those (dropGone).
//
// A snapshot that is there but that restic cannot read is not skipped: the
// repository is damaged, and the job fails with restic's message.

// snapshotLookup reads the output of lookUpSnapshots: the ID of every
// snapshot file of the repository, one per line. It keeps only which of ids
// (full IDs or prefixes) it saw.
type snapshotLookup struct {
	ids   []string
	there map[string]bool
}

// lookUpSnapshots returns the command that lists repo's snapshot files, and
// the reader of its output. restic lists the files without reading them.
func lookUpSnapshots(repo *syncrv1.ResticRepository, ids []string) (command, *snapshotLookup) {
	cmd := command{repo: repo, verb: "list", global: []string{"--no-lock"}, args: []string{"snapshots"}, noCache: true}
	return cmd, &snapshotLookup{ids: ids, there: make(map[string]bool, len(ids))}
}

func (l *snapshotLookup) line(line proc.Line) {
	file := bytes.TrimSpace(line.Data)
	if !resticIDPattern.Match(file) {
		return
	}
	for _, id := range l.ids {
		if bytes.HasPrefix(file, []byte(id)) {
			l.there[id] = true
		}
	}
}

// gone returns the IDs that no snapshot file has, in the order given.
func (l *snapshotLookup) gone() []string {
	return slices.DeleteFunc(slices.Clone(l.ids), func(id string) bool { return l.there[id] })
}

// namedSnapshots returns the snapshots that the forget, tag or copy of spec
// names; none for any other operation.
func namedSnapshots(spec *syncrv1.JobSpec) []string {
	return slices.Concat(
		spec.GetResticForgetSnapshots().GetSnapshotIds(),
		spec.GetResticTag().GetSnapshotIds(),
		spec.GetResticCopy().GetSnapshotIds(),
	)
}

// dropGone looks up the snapshots ids (full IDs), which x's command names, in
// repo, takes those that are gone out of the command and returns them. It
// fails with NOT_FOUND when all of them are gone, and with ctx's error when
// it ended. When the look-up fails for another reason it changes nothing:
// restic itself then meets that reason, or does without the look-up.
func (e *engine) dropGone(ctx context.Context, x *execution, repo *syncrv1.ResticRepository, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cmd, lookup := lookUpSnapshots(repo, ids)
	list := *x
	list.kind, list.cmd, list.emit, list.stdout = kindUnlock, cmd, nil, lookup.line
	if _, _, sc, err := e.exec(ctx, list); err != nil {
		if runner.Canceled(err) {
			return nil, err
		}
		e.log.Warn("cannot look up the snapshots a restic job names", "job_id", x.logID, "error", sc.Error(err).Error())
		return nil, nil
	}
	gone := lookup.gone()
	if len(gone) == len(ids) {
		where := ""
		if name := repositoryName(*x, repo); name != "" {
			where = " in the " + name
		}
		return gone, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND,
			"requested snapshot(s) not found%s: %s", where, strings.Join(gone, ", "))
	}
	// Flags start with "--", so only a snapshot ID can match.
	x.cmd.args = slices.DeleteFunc(slices.Clone(x.cmd.args), func(arg string) bool { return slices.Contains(gone, arg) })
	return gone, nil
}
