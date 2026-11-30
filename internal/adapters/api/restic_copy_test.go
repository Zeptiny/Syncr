package api

import (
	"fmt"
	"slices"
	"testing"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

// apiCopyDef copies from repository src into dst.
func apiCopyDef(src, dst string, mutate ...func(*syncrv1.ResticCopyDefinition)) *syncrv1.JobDefinition {
	d := &syncrv1.ResticCopyDefinition{SourceRepositoryId: src, DestinationRepositoryId: dst}
	for _, m := range mutate {
		m(d)
	}
	return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{ResticCopy: d}}
}

// TestRunResticCopy: RunJob queues a copy between two of the caller's
// repositories; the job names both, and the repository filter finds it by
// either. Its fields, both repositories' owner and state and the worker's
// features are checked before anything is queued.
func TestRunResticCopy(t *testing.T) {
	t.Parallel()
	e := newResticEnv(t)
	ctx := t.Context()
	dst, src := e.createRepo("Offsite"), e.createRepo("NAS local")
	e.setWorkerHooks(link.Features())

	j, err := e.runAs(testUser, apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) { d.Tags = []string{"daily"} }))
	if err != nil {
		t.Fatal(err)
	}
	if j.GetKind() != "restic_copy" || j.GetTitle() != "Copy snapshots from NAS local to Offsite" ||
		j.GetRepository().GetId() != dst.GetId() || j.GetRepository().GetName() != "Offsite" ||
		j.GetSourceRepository().GetId() != src.GetId() || j.GetSourceRepository().GetName() != "NAS local" {
		t.Errorf("RunJob = kind %q, title %q, repository %v, source %v", j.GetKind(), j.GetTitle(), j.GetRepository(), j.GetSourceRepository())
	}
	c := e.jobsFor(testUser)
	got, err := c.GetJob(ctx, connect.NewRequest(&syncrv1.GetJobRequest{JobId: j.GetId()}))
	if err != nil || got.Msg.GetJob().GetSourceRepository().GetName() != "NAS local" {
		t.Errorf("GetJob = %v, %v", got, err)
	}
	for _, id := range []string{src.GetId(), dst.GetId()} {
		list, err := c.ListJobs(ctx, connect.NewRequest(&syncrv1.ListJobsRequest{RepositoryId: id}))
		if err != nil || len(list.Msg.GetJobs()) != 1 || list.Msg.GetJobs()[0].GetId() != j.GetId() {
			t.Errorf("ListJobs(repository %s) = %v, %v", id, list, err)
		}
	}

	queued, err := e.jsvc.Unfinished(ctx, e.worker)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		def          *syncrv1.JobDefinition
		field, wants string
	}{
		{"into its source", apiCopyDef(src.GetId(), src.GetId()), "definition.restic_copy.destination_repository_id", "must be another repository than the source"},
		{"without a source", apiCopyDef("", dst.GetId()), "definition.restic_copy.source_repository_id", "is required"},
		{"a short snapshot ID", apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{"1a2b3c4d"} }),
			"definition.restic_copy.snapshot_ids[0]", "must be a full 64-character lowercase hex snapshot ID"},
		{"a tag with a comma", apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) { d.Tags = []string{"a,b"} }),
			"definition.restic_copy.tags[0]", "must not contain a comma"},
		{"snapshot IDs with a filter", apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) {
			d.SnapshotIds, d.Tags = []string{day2Snap1}, []string{"daily"}
		}), "definition.restic_copy.tags", "must be empty when snapshot_ids name the snapshots to copy"},
	} {
		_, err := e.runAs(testUser, tc.def)
		if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, tc.field) != tc.wants {
			t.Errorf("%s: %v (%v), want %q on %s", tc.name, err, violations(t, err), tc.wants, tc.field)
		}
	}
	// Snapshot IDs are fine for a single run.
	if _, err := e.runAs(testUser, apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{day2Snap1} })); err != nil {
		t.Errorf("RunJob(snapshot IDs) = %v", err)
	}
	// Another user's repository, as either, is not found, admins
	// included; so is an unknown one.
	other := e.createRepoOf(testOther, "Theirs")
	for _, def := range []*syncrv1.JobDefinition{
		apiCopyDef(other.GetId(), dst.GetId()), apiCopyDef(src.GetId(), other.GetId()), apiCopyDef(domain.NewResticRepoID().String(), dst.GetId()),
	} {
		if _, err := e.runAs(testUser, def); codeOf(t, err) != connect.CodeNotFound {
			t.Errorf("RunJob(%v) = %v, want not found", def, err)
		}
	}
	if _, err := e.runAs(testAdmin, apiCopyDef(src.GetId(), dst.GetId())); codeOf(t, err) != connect.CodeNotFound {
		t.Errorf("RunJob(an admin, another user's repositories) = %v", err)
	}
	// A worker without restic.copy is refused.
	e.setWorkerHooks(slices.DeleteFunc(link.Features(), func(f string) bool { return f == link.FeatureResticCopy }))
	if _, err := e.runAs(testUser, apiCopyDef(src.GetId(), dst.GetId())); violation(err, "worker_id") != `worker "worker" must be upgraded to run copy snapshots jobs` {
		t.Errorf("RunJob on a worker without %s = %v", link.FeatureResticCopy, err)
	}
	if now, _ := e.jsvc.Unfinished(ctx, e.worker); len(now) != len(queued)+1 {
		t.Errorf("refused RunJobs queued %d jobs", len(now)-len(queued)-1)
	}

	// A copy holds the source's key too: a later job on the source (a
	// prune, the deletion of its data) waits for it.
	e.setWorkerHooks(link.Features())
	if b, err := e.runAs(testUser, apiBackupDef(src.GetId())); err != nil || b.GetWaitingForJobId() != j.GetId() {
		t.Errorf("a backup of the source = %v, %v; want it waiting for the copy %s", b, err, j.GetId())
	}
	// No copy reads or writes a repository whose data is being deleted.
	if _, err := e.resticFor(testUser).DeleteRepository(ctx, connect.NewRequest(&syncrv1.DeleteRepositoryRequest{
		RepositoryId: src.GetId(), DeleteData: true, ConfirmName: src.GetName(),
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runAs(testUser, apiCopyDef(src.GetId(), dst.GetId())); codeOf(t, err) != connect.CodeFailedPrecondition {
		t.Errorf("RunJob from a deleting source = %v", err)
	}
	if _, err := e.runAs(testUser, apiCopyDef(dst.GetId(), src.GetId())); codeOf(t, err) != connect.CodeFailedPrecondition {
		t.Errorf("RunJob into a deleting repository = %v", err)
	}
}

// TestScheduleResticCopy: a copy can be scheduled, without snapshot IDs;
// the schedule names both repositories, the repository filter and count
// find it by either, and deleting the source's data pauses it.
func TestScheduleResticCopy(t *testing.T) {
	t.Parallel()
	late := &lateSchedules{}
	re := newResticEnv(t, func(d *Deps) { d.Schedules = late })
	e := lateScheduleEnv(t, re.testEnv, late)
	ctx := t.Context()
	c := e.schedulesFor(testUser)
	dst, src := re.createRepo("Offsite"), re.createRepo("NAS local")

	in := e.scheduleInput("Nightly copy")
	in.Definition = apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) { d.Tags = []string{"daily"} })
	sc := e.createSchedule(testUser, in)
	if sc.GetRepository().GetName() != "Offsite" || sc.GetSourceRepository().GetId() != src.GetId() || sc.GetSourceRepository().GetName() != "NAS local" {
		t.Errorf("schedule repositories = %v, %v", sc.GetRepository(), sc.GetSourceRepository())
	}
	for _, id := range []string{src.GetId(), dst.GetId()} {
		list, err := c.ListSchedules(ctx, connect.NewRequest(&syncrv1.ListSchedulesRequest{RepositoryId: id}))
		if err != nil || len(list.Msg.GetSchedules()) != 1 || list.Msg.GetSchedules()[0].GetId() != sc.GetId() {
			t.Errorf("ListSchedules(repository %s) = %v, %v", id, list, err)
		}
		r, err := re.resticFor(testUser).GetRepository(ctx, connect.NewRequest(&syncrv1.GetRepositoryRequest{RepositoryId: id}))
		if err != nil || r.Msg.GetRepository().GetStats().GetScheduleCount() != 1 {
			t.Errorf("GetRepository(%s) schedule count = %v, %v", id, r, err)
		}
	}

	once := e.scheduleInput("Once")
	once.Definition = apiCopyDef(src.GetId(), dst.GetId(), func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{day2Snap1} })
	_, err := c.CreateSchedule(ctx, connect.NewRequest(&syncrv1.CreateScheduleRequest{Input: once}))
	if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, "definition.restic_copy.snapshot_ids") != "can only be set for a single run" {
		t.Errorf("CreateSchedule(snapshot IDs) = %v (%v)", err, violations(t, err))
	}
	theirs := re.createRepoOf(testOther, "Theirs")
	foreign := e.scheduleInput("Foreign")
	foreign.Definition = apiCopyDef(theirs.GetId(), dst.GetId())
	if _, err := c.CreateSchedule(ctx, connect.NewRequest(&syncrv1.CreateScheduleRequest{Input: foreign})); codeOf(t, err) != connect.CodeNotFound {
		t.Errorf("CreateSchedule(another user's source) = %v", err)
	}
	// An update to another source.
	third := re.createRepo("Third")
	in.Definition = apiCopyDef(third.GetId(), dst.GetId())
	upd, err := c.UpdateSchedule(ctx, connect.NewRequest(&syncrv1.UpdateScheduleRequest{ScheduleId: sc.GetId(), Version: sc.GetVersion(), Input: in}))
	if err != nil || upd.Msg.GetSchedule().GetSourceRepository().GetName() != "Third" {
		t.Fatalf("UpdateSchedule = %v, %v", upd, err)
	}

	if _, err := re.resticFor(testUser).DeleteRepository(ctx, connect.NewRequest(&syncrv1.DeleteRepositoryRequest{
		RepositoryId: third.GetId(), DeleteData: true, ConfirmName: third.GetName(),
	})); err != nil {
		t.Fatal(err)
	}
	got, err := c.GetSchedule(ctx, connect.NewRequest(&syncrv1.GetScheduleRequest{ScheduleId: sc.GetId()}))
	if err != nil || got.Msg.GetSchedule().GetEnabled() || got.Msg.GetSchedule().GetPausedReason() != "repository_deleting" {
		t.Errorf("the copy schedule after its source's deletion = %v, %v", got, err)
	}
	in.Enabled = true
	if _, err := c.UpdateSchedule(ctx, connect.NewRequest(&syncrv1.UpdateScheduleRequest{
		ScheduleId: sc.GetId(), Version: got.Msg.GetSchedule().GetVersion(), Input: in,
	})); codeOf(t, err) != connect.CodeFailedPrecondition {
		t.Errorf("UpdateSchedule on a deleting source = %v", err)
	}
}

// TestCreateRepositoryCopyingChunkerParameters: CreateRepository passes
// the repository to copy the chunker parameters of to the service (which
// gives the worker its location and password).
func TestCreateRepositoryCopyingChunkerParameters(t *testing.T) {
	t.Parallel()
	e := newResticEnv(t)
	ctx := t.Context()
	src := e.createRepo("NAS local")
	c := e.resticFor(testUser)

	e.prober.setResticID(strings64("9"))
	in := e.input("Offsite", "restic/offsite")
	in.CopyChunkerParamsFromRepositoryId = src.GetId()
	resp, err := c.CreateRepository(ctx, connect.NewRequest(&syncrv1.CreateRepositoryRequest{Input: in}))
	if err != nil {
		t.Fatal(err)
	}
	noPassword(t, "CreateRepository", resp.Msg)
	e.prober.mu.Lock()
	last := e.prober.targets[len(e.prober.targets)-1]
	e.prober.mu.Unlock()
	if last.From == nil || last.From.RepositoryID.String() != src.GetId() || last.From.Password != repoPassword {
		t.Errorf("the init target = %+v", last)
	}

	for _, tc := range []struct {
		name         string
		mutate       func(*syncrv1.RepositoryInput)
		field, wants string
	}{
		{"a malformed ID", func(in *syncrv1.RepositoryInput) { in.CopyChunkerParamsFromRepositoryId = "nope" },
			"copy_chunker_params_from_repository_id", "is not a valid repository ID"},
		{"connect", func(in *syncrv1.RepositoryInput) {
			in.Mode = syncrv1.RepositoryCreateMode_REPOSITORY_CREATE_MODE_CONNECT
		}, "copy_chunker_params_from_repository_id", "can only be set when a new repository is initialized"},
		{"an unknown repository", func(in *syncrv1.RepositoryInput) {
			in.CopyChunkerParamsFromRepositoryId = domain.NewResticRepoID().String()
		},
			"copy_chunker_params_from_repository_id", "is not one of your repositories"},
	} {
		in := e.input("Refused", "restic/refused")
		in.CopyChunkerParamsFromRepositoryId = src.GetId()
		tc.mutate(in)
		_, err := c.CreateRepository(ctx, connect.NewRequest(&syncrv1.CreateRepositoryRequest{Input: in}))
		if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, tc.field) != tc.wants {
			t.Errorf("%s: %v (%v)", tc.name, err, violations(t, err))
		}
	}
}

// createRepoOf creates a repository of a on a new remote of a.
func (e *resticEnv) createRepoOf(a domain.Actor, name string) *syncrv1.Repository {
	e.t.Helper()
	remote := e.addRemote(a, name+" bucket", "s3")
	e.prober.setResticID(fmt.Sprintf("%064x", len(name)*7919+int(name[0])))
	in := e.input(name, "restic/"+name)
	in.RemoteId = remote.String()
	resp, err := e.resticFor(a).CreateRepository(e.t.Context(), connect.NewRequest(&syncrv1.CreateRepositoryRequest{Input: in}))
	if err != nil {
		e.t.Fatalf("CreateRepository(%s): %v", name, err)
	}
	return resp.Msg.GetRepository()
}

func strings64(digit string) string {
	out := ""
	for range 64 {
		out += digit
	}
	return out
}
