package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

// Full snapshot IDs of the maintenance tests.
var (
	day2Snap1 = strings.Repeat("1a", 32)
	day2Snap2 = strings.Repeat("2b", 32)
)

// day2Defs are a definition of each restic maintenance kind on repository
// id, with the title of its job.
func day2Defs(id string) []struct {
	kind, title string
	def         *syncrv1.JobDefinition
} {
	return []struct {
		kind, title string
		def         *syncrv1.JobDefinition
	}{
		{"restic_unlock", "Unlock Photos vault", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticUnlock{
			ResticUnlock: &syncrv1.ResticUnlockDefinition{RepositoryId: id},
		}}},
		{"restic_repair_index", "Repair index of Photos vault (read all packs)", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticRepairIndex{
			ResticRepairIndex: &syncrv1.ResticRepairIndexDefinition{RepositoryId: id, ReadAllPacks: true},
		}}},
		{"restic_forget_snapshots", "Forget 2 snapshots from Photos vault, then prune", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticForgetSnapshots{
			ResticForgetSnapshots: &syncrv1.ResticForgetSnapshotsDefinition{RepositoryId: id, SnapshotIds: []string{day2Snap1, day2Snap2}, Prune: true},
		}}},
		{"restic_tag", "Tag snapshot 1a1a1a1a in Photos vault", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticTag{
			ResticTag: &syncrv1.ResticTagDefinition{RepositoryId: id, SnapshotIds: []string{day2Snap1}, AddTags: []string{"keep"}, RemoveTags: []string{"daily"}},
		}}},
	}
}

// TestRunResticMaintenance: RunJob accepts each restic maintenance kind on a
// worker that reports restic.day2 (and on one that has not reported yet),
// and refuses it on a worker known to lack it, before anything is queued;
// other restic kinds still run there.
func TestRunResticMaintenance(t *testing.T) {
	t.Parallel()
	e := newResticEnv(t)
	repo := e.createRepo("Photos vault")

	for _, d := range day2Defs(repo.GetId()) {
		if _, err := e.runAs(testUser, d.def); err != nil {
			t.Errorf("RunJob(%s) before the worker reported = %v", d.kind, err)
		}
	}

	e.setWorkerHooks(link.Features())
	for _, d := range day2Defs(repo.GetId()) {
		j, err := e.runAs(testUser, d.def)
		if err != nil {
			t.Errorf("RunJob(%s) = %v", d.kind, err)
			continue
		}
		if j.GetKind() != d.kind || j.GetTitle() != d.title || j.GetRepository().GetId() != repo.GetId() || j.GetStatus() != syncrv1.JobStatus_JOB_STATUS_QUEUED {
			t.Errorf("RunJob(%s) = kind %q, title %q, repository %v, status %v", d.kind, j.GetKind(), j.GetTitle(), j.GetRepository(), j.GetStatus())
		}
	}

	e.setWorkerHooks(slices.DeleteFunc(link.Features(), func(f string) bool { return f == link.FeatureResticDay2 }))
	queued, err := e.jsvc.Unfinished(t.Context(), e.worker)
	if err != nil {
		t.Fatal(err)
	}
	outdated := map[string]string{
		"restic_unlock":           `worker "worker" must be upgraded to run unlock jobs`,
		"restic_repair_index":     `worker "worker" must be upgraded to run repair index jobs`,
		"restic_forget_snapshots": `worker "worker" must be upgraded to run forget snapshots jobs`,
		"restic_tag":              `worker "worker" must be upgraded to run tag snapshots jobs`,
	}
	for _, d := range day2Defs(repo.GetId()) {
		_, err := e.runAs(testUser, d.def)
		if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, "worker_id") != outdated[d.kind] {
			t.Errorf("RunJob(%s) on a worker without %s = %v (%v), want %q on worker_id", d.kind, link.FeatureResticDay2, err, violations(t, err), outdated[d.kind])
		}
	}
	if now, _ := e.jsvc.Unfinished(t.Context(), e.worker); len(now) != len(queued) {
		t.Errorf("refused RunJobs queued %d jobs", len(now)-len(queued))
	}
	if _, err := e.runAs(testUser, apiBackupDef(repo.GetId())); err != nil {
		t.Errorf("a backup on a worker without %s = %v", link.FeatureResticDay2, err)
	}
	// A worker without even restic.v2 is refused for the older kinds too.
	e.setWorkerHooks([]string{link.FeatureProbe})
	if _, err := e.runAs(testUser, apiBackupDef(repo.GetId())); violation(err, "worker_id") != `worker "worker" must be upgraded to run backup jobs` {
		t.Errorf("a backup on a worker without %s = %v", link.FeatureResticV2, err)
	}
}

// TestScheduleResticMaintenance: schedules refuse every restic maintenance
// kind, on creation and on update, for the kind as a whole.
func TestScheduleResticMaintenance(t *testing.T) {
	t.Parallel()
	late := &lateSchedules{}
	re := newResticEnv(t, func(d *Deps) { d.Schedules = late })
	e := lateScheduleEnv(t, re.testEnv, late)
	ctx := t.Context()
	c := e.schedulesFor(testUser)
	repo := re.createRepo("Photos vault")
	in := e.scheduleInput("Nightly backup")
	in.Definition = apiBackupDef(repo.GetId())
	sc := e.createSchedule(testUser, in)

	why := map[string]string{
		"restic_unlock":           "unlocks are run on demand",
		"restic_repair_index":     "index repairs are run on demand",
		"restic_forget_snapshots": "forgetting specific snapshots is run on demand",
		"restic_tag":              "tagging snapshots is run on demand",
	}
	for _, d := range day2Defs(repo.GetId()) {
		in := e.scheduleInput("Maintenance")
		in.Definition = d.def
		_, err := c.CreateSchedule(ctx, connect.NewRequest(&syncrv1.CreateScheduleRequest{Input: in}))
		if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, "definition."+d.kind) != why[d.kind] || len(violations(t, err)) != 1 {
			t.Errorf("CreateSchedule(%s) = %v (%v)", d.kind, err, violations(t, err))
		}
		_, err = c.UpdateSchedule(ctx, connect.NewRequest(&syncrv1.UpdateScheduleRequest{ScheduleId: sc.GetId(), Version: sc.GetVersion(), Input: in}))
		if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, "definition."+d.kind) != why[d.kind] {
			t.Errorf("UpdateSchedule to %s = %v (%v)", d.kind, err, violations(t, err))
		}
	}
	got, err := c.GetSchedule(ctx, connect.NewRequest(&syncrv1.GetScheduleRequest{ScheduleId: sc.GetId()}))
	if err != nil || got.Msg.GetSchedule().GetVersion() != sc.GetVersion() || got.Msg.GetSchedule().GetDefinition().GetResticBackup() == nil {
		t.Errorf("the schedule after refused updates = %v, %v", got, err)
	}
}

// TestResticMaintenanceValidation: the maintenance kinds' definitions are
// checked field by field.
func TestResticMaintenanceValidation(t *testing.T) {
	t.Parallel()
	e := newResticEnv(t)
	repo := e.createRepo("Photos vault")
	e.setWorkerHooks(link.Features())
	forget := func(ids ...string) *syncrv1.JobDefinition {
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticForgetSnapshots{
			ResticForgetSnapshots: &syncrv1.ResticForgetSnapshotsDefinition{RepositoryId: repo.GetId(), SnapshotIds: ids},
		}}
	}
	tag := func(ids, add, remove []string) *syncrv1.JobDefinition {
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticTag{
			ResticTag: &syncrv1.ResticTagDefinition{RepositoryId: repo.GetId(), SnapshotIds: ids, AddTags: add, RemoveTags: remove},
		}}
	}
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("%064x", i+1)
	}
	tests := []struct {
		name         string
		def          *syncrv1.JobDefinition
		field, wants string
	}{
		{"unlock without a repository", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlockDefinition{}}},
			"definition.restic_unlock.repository_id", "is required"},
		{"repair of a malformed repository", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndexDefinition{RepositoryId: "nope"}}},
			"definition.restic_repair_index.repository_id", "is not a valid repository ID"},
		{"forget of no snapshot", forget(), "definition.restic_forget_snapshots.snapshot_ids", "needs at least one snapshot ID"},
		{"forget of a short ID", forget(day2Snap1, "1a2b3c4d"), "definition.restic_forget_snapshots.snapshot_ids[1]", "must be a full 64-character lowercase hex snapshot ID"},
		{"forget of an upper-case ID", forget(strings.ToUpper(day2Snap1)), "definition.restic_forget_snapshots.snapshot_ids[0]", "must be a full 64-character lowercase hex snapshot ID"},
		{"forget of an ID twice", forget(day2Snap1, day2Snap1), "definition.restic_forget_snapshots.snapshot_ids[1]", "is listed twice"},
		{"forget of too many", forget(tooMany...), "definition.restic_forget_snapshots.snapshot_ids", "must have at most 100 snapshot IDs"},
		{"tag of a bad ID", tag([]string{"latest"}, []string{"keep"}, nil), "definition.restic_tag.snapshot_ids[0]", "must be a full 64-character lowercase hex snapshot ID"},
		{"tag of too many", tag(tooMany, []string{"keep"}, nil), "definition.restic_tag.snapshot_ids", "must have at most 100 snapshot IDs"},
		{"tag without tags", tag([]string{day2Snap1}, nil, nil), "definition.restic_tag.add_tags", "needs at least one tag to add or remove"},
		{"tag adding a remote's tag", tag([]string{day2Snap1}, []string{"keep", link.RemoteSourceTagPrefix + "x"}, nil),
			"definition.restic_tag.add_tags[1]", `must not start with "syncr-remote:": Syncr manages remote-source tags`},
		{"tag removing a remote's tag", tag([]string{day2Snap1}, nil, []string{link.RemoteSourceTagPrefix + "x"}),
			"definition.restic_tag.remove_tags[0]", `must not start with "syncr-remote:": Syncr manages remote-source tags`},
		{"tag adding and removing a tag", tag([]string{day2Snap1}, []string{"keep"}, []string{"keep"}),
			"definition.restic_tag.remove_tags[0]", "cannot both add and remove the same tag"},
	}
	before, err := e.jsvc.Unfinished(t.Context(), e.worker)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range tests {
		_, err := e.runAs(testUser, tc.def)
		if codeOf(t, err) != connect.CodeInvalidArgument || violation(err, tc.field) != tc.wants {
			t.Errorf("%s: %v (%v), want %q on %s", tc.name, err, violations(t, err), tc.wants, tc.field)
		}
	}
	if after, _ := e.jsvc.Unfinished(t.Context(), e.worker); len(after) != len(before) {
		t.Errorf("invalid definitions queued %d jobs", len(after)-len(before))
	}
	// Another user's repository is not found, like an unknown one.
	unknown := day2Defs(domain.NewResticRepoID().String())
	for i, d := range day2Defs(repo.GetId()) {
		if _, err := e.runAs(testOther, d.def); codeOf(t, err) != connect.CodeNotFound {
			t.Errorf("RunJob(%s) on another user's repository = %v", d.kind, err)
		}
		if _, err := e.runAs(testUser, unknown[i].def); codeOf(t, err) != connect.CodeNotFound {
			t.Errorf("RunJob(%s) on an unknown repository = %v", d.kind, err)
		}
	}
}
