package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/gen/go/syncr/v1/syncrv1connect"
	"github.com/Zeptiny/Syncr/internal/adapters/memstore"
	"github.com/Zeptiny/Syncr/internal/adapters/secrets"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/schedules"
	"github.com/Zeptiny/Syncr/internal/app/users"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	controllerconfig "github.com/Zeptiny/Syncr/internal/controller/config"
	"github.com/Zeptiny/Syncr/internal/controller/dispatch"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
	"github.com/Zeptiny/Syncr/internal/link"
	"github.com/Zeptiny/Syncr/internal/platform/version"
)

// TestWorkerEligibilityParity proves that the API (RunJob & CreateSchedule),
// the scheduler's worker pick, and the dispatcher's Specs.Build all enforce
// the same unified worker-compatibility matrix (OS, kind features,
// definition features, time limits, jobs.default_max_runtime included,
// hooks, and backend features), each refusing for the reason under test.
func TestWorkerEligibilityParity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	st := memstore.New()
	key, err := secrets.ParseKey(1, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	kr, err := secrets.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := controllerconfig.Default()
	cfg.Dev.MemoryStore = true
	// Every job without a max_runtime of its own gets this limit: the
	// "default time limit" case needs every caller to know it.
	cfg.Jobs.DefaultMaxRuntime = 2 * time.Hour
	cfg.Secrets.Key = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	discard := slog.New(slog.DiscardHandler)
	svc, err := newServices(cfg, st, kr, discard)
	if err != nil {
		t.Fatal(err)
	}

	// Create one admin user and a personal API token to drive the Connect API.
	owner := users.User{
		ID: domain.NewUserID(), Username: "alice", Role: domain.RoleAdmin,
		PasswordHash: "x", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		PasswordChangedAt: time.Now().UTC(), Version: 1,
	}
	if err := st.CreateUser(ctx, owner); err != nil {
		t.Fatal(err)
	}
	actor := domain.Actor{UserID: owner.ID, Role: owner.Role}
	_, rawToken, err := svc.users.CreateAPIToken(ctx, actor, "parity-test", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Create an S3 remote, an encrypted (crypt) remote wrapping it, and a restic repo on S3.
	s3Rem, err := svc.remotes.Create(ctx, actor, remotes.Input{
		Name: "bucket", Type: "s3",
		Options: map[string]string{"bucket": "b", "region": "us-east-1", "access_key_id": "ak"},
		Secrets: map[string]string{"secret_access_key": "sk"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cryptRem, err := svc.remotes.Create(ctx, actor, remotes.Input{
		Name: "vault", Type: "crypt",
		Wrapped: remotes.Wrapped{RemoteID: s3Rem.ID, Path: "enc"},
		Secrets: map[string]string{"password": "test-crypt-password-123"},
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := restic.Repo{
		ID: domain.NewResticRepoID(), OwnerID: owner.ID, Name: "r1",
		RemoteID: s3Rem.ID, Path: "repo", ResticID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Version: 1,
	}
	repo.PasswordEnc, err = kr.Encrypt([]byte("repo-pass"), restic.PasswordAD(repo.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	// A repository on an FTP remote: its definition names the repository,
	// never the remote, yet a worker needs the FTP backend.
	ftpRem, err := svc.remotes.Create(ctx, actor, remotes.Input{
		Name: "old-ftp", Type: "ftp", Options: map[string]string{"host": "ftp.example", "user": "backup"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ftpRepo := restic.Repo{
		ID: domain.NewResticRepoID(), OwnerID: owner.ID, Name: "r-ftp",
		RemoteID: ftpRem.ID, Path: "repo", ResticID: strings.Repeat("b", 64),
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Version: 1,
	}
	if ftpRepo.PasswordEnc, err = kr.Encrypt([]byte("repo-pass"), restic.PasswordAD(ftpRepo.ID)); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo(ctx, ftpRepo); err != nil {
		t.Fatal(err)
	}

	// Register one worker and mount the real API handler.
	wk := workers.Worker{
		ID: domain.NewWorkerID(), Name: "worker-1", Mode: domain.WorkerActive,
		CreatedAt: time.Now().UTC(),
		Link:      workers.Link{Epoch: "e1", LastSeen: time.Now().UTC()},
	}
	if err := st.CreateWorker(ctx, wk); err != nil {
		t.Fatal(err)
	}
	ac, err := newAPIConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h, err := newHandler(ctx, cfg, ac, svc, version.Info{Version: "v2.5.0"}, discard)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	jobClient := syncrv1connect.NewJobServiceClient(srv.Client(), srv.URL)
	schedClient := syncrv1connect.NewScheduleServiceClient(srv.Client(), srv.URL)
	authedJob := func(req *syncrv1.RunJobRequest) (*connect.Response[syncrv1.RunJobResponse], error) {
		r := connect.NewRequest(req)
		r.Header().Set("Authorization", "Bearer "+rawToken)
		return jobClient.RunJob(ctx, r)
	}
	authedSched := func(req *syncrv1.CreateScheduleRequest) (*connect.Response[syncrv1.CreateScheduleResponse], error) {
		r := connect.NewRequest(req)
		r.Header().Set("Authorization", "Bearer "+rawToken)
		return schedClient.CreateSchedule(ctx, r)
	}

	allKinds := []string{"rclone_transfer", "rclone_bisync", "restic_backup", "restic_restore", "restic_copy"}
	drop := func(f string) []string {
		return slices.DeleteFunc(slices.Clone(link.Features()), func(x string) bool { return x == f })
	}
	baseInfo := func() workers.Info {
		return workers.Info{
			Epoch: "e1", Version: "v2.5.0", OS: "windows", JobKinds: allKinds,
			Features: link.Features(), Hooks: []workers.Hook{{Name: "pre-hook"}},
			RemoteSources: workers.RemoteSources{Mirror: true, Mount: true},
			ReportedAt:    time.Now().UTC(),
		}
	}

	cryptCopy := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_RcloneTransfer{RcloneTransfer: &syncrv1.RcloneTransferDefinition{
		Mode:        syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_COPY,
		Source:      &syncrv1.JobLocation{Path: "/data"},
		Destination: &syncrv1.JobLocation{RemoteId: cryptRem.ID.String(), Path: "dst"},
	}}}
	vssBackup := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticBackup{ResticBackup: &syncrv1.ResticBackupDefinition{
		RepositoryId: repo.ID.String(), Paths: []string{`C:\data`}, UseFsSnapshot: true,
	}}}
	timedTransfer := &syncrv1.JobDefinition{
		MaxRuntime: durationpb.New(time.Hour),
		Operation: &syncrv1.JobDefinition_RcloneTransfer{RcloneTransfer: &syncrv1.RcloneTransferDefinition{
			Mode:        syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_COPY,
			Source:      &syncrv1.JobLocation{Path: "/a"},
			Destination: &syncrv1.JobLocation{Path: "/b"},
		}},
	}
	hookedTransfer := &syncrv1.JobDefinition{
		Hooks: &syncrv1.JobHooks{Before: []string{"pre-hook"}},
		Operation: &syncrv1.JobDefinition_RcloneTransfer{RcloneTransfer: &syncrv1.RcloneTransferDefinition{
			Mode:        syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_COPY,
			Source:      &syncrv1.JobLocation{Path: "/a"},
			Destination: &syncrv1.JobLocation{Path: "/b"},
		}},
	}
	restoreInPlace := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticRestore{ResticRestore: &syncrv1.ResticRestoreDefinition{
		RepositoryId: repo.ID.String(), SnapshotId: "latest", Target: "/restore",
		Subfolder: "/data", Paths: []string{"/data/file"},
	}}}

	ftpBackup := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticBackup{ResticBackup: &syncrv1.ResticBackupDefinition{
		RepositoryId: ftpRepo.ID.String(), Paths: []string{`C:\data`},
	}}}
	plainTransfer := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_RcloneTransfer{RcloneTransfer: &syncrv1.RcloneTransferDefinition{
		Mode:        syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_COPY,
		Source:      &syncrv1.JobLocation{Path: "/a"},
		Destination: &syncrv1.JobLocation{Path: "/b"},
	}}}

	// outdated matches ErrWorkerOutdated for the missing feature f, not one
	// of the errors that wrap it for a reason of their own.
	outdated := func(f string) func(error) bool {
		return func(err error) bool {
			return errors.Is(err, dispatch.ErrWorkerOutdated) && !errors.Is(err, dispatch.ErrTimeLimitUnsupported) &&
				!errors.Is(err, dispatch.ErrHooksUnsupported) && strings.Contains(err.Error(), f)
		}
	}
	osField := svc.kinds.RequiredOS(vssBackup).Field

	cases := []struct {
		name       string
		def        *syncrv1.JobDefinition
		mutateInfo func(*workers.Info)
		// runField is the field RunJob refuses; schedField CreateSchedule's
		// ("" for a kind that cannot be scheduled).
		runField, schedField string
		// build matches the dispatcher's refusal; reason is the scheduler's.
		build  func(error) bool
		reason string
	}{
		{
			"wrong OS (VSS on linux)", vssBackup, func(i *workers.Info) { i.OS = "linux" },
			osField, osField,
			func(err error) bool { var e *dispatch.WrongOSError; return errors.As(err, &e) },
			schedules.ReasonInvalidDefinition,
		},
		{
			"missing kind feature (restic.v2)", vssBackup, func(i *workers.Info) { i.Features = drop(link.FeatureResticV2) },
			"worker_id", "target.worker_id", outdated(link.FeatureResticV2), schedules.ReasonWorkerOutdated,
		},
		{
			"missing def feature (restore_subfolder_paths)", restoreInPlace,
			func(i *workers.Info) { i.Features = drop(link.FeatureResticRestoreSubfolderPaths) },
			"worker_id", "", outdated(link.FeatureResticRestoreSubfolderPaths), "",
		},
		{
			"missing time limit feature", timedTransfer, func(i *workers.Info) { i.Features = drop(link.FeatureJobTimeLimit) },
			"worker_id", "target.worker_id",
			func(err error) bool { return errors.Is(err, dispatch.ErrTimeLimitUnsupported) },
			schedules.ReasonWorkerOutdated,
		},
		{
			"missing time limit feature (jobs.default_max_runtime)", plainTransfer,
			func(i *workers.Info) { i.Features = drop(link.FeatureJobTimeLimit) },
			"worker_id", "target.worker_id",
			func(err error) bool { return errors.Is(err, dispatch.ErrTimeLimitUnsupported) },
			schedules.ReasonWorkerOutdated,
		},
		{
			"missing hooks feature", hookedTransfer, func(i *workers.Info) { i.Features = drop(link.FeatureJobHooks) },
			"definition.hooks", "definition.hooks",
			func(err error) bool { return errors.Is(err, dispatch.ErrHooksUnsupported) },
			schedules.ReasonWorkerOutdated,
		},
		{
			"missing hook name", hookedTransfer, func(i *workers.Info) { i.Hooks = nil },
			"definition.hooks.before[0]", "definition.hooks.before[0]",
			func(err error) bool { var e *dispatch.MissingHooksError; return errors.As(err, &e) },
			schedules.ReasonInvalidDefinition,
		},
		{
			"missing backend feature of the repository (ftp)", ftpBackup,
			func(i *workers.Info) { i.Features = drop(link.FeatureRcloneFTP) },
			"worker_id", "target.worker_id",
			func(err error) bool {
				var e *dispatch.RemoteFeatureError
				return errors.As(err, &e) && e.Backend == "ftp"
			},
			schedules.ReasonWorkerOutdated,
		},
		{
			"missing backend feature (crypt)", cryptCopy, func(i *workers.Info) { i.Features = drop(link.FeatureRcloneCrypt) },
			"worker_id", "target.worker_id",
			func(err error) bool {
				var e *dispatch.RemoteFeatureError
				return errors.As(err, &e) && e.Backend == "crypt"
			},
			schedules.ReasonWorkerOutdated,
		},
	}

	// The control: a worker with every capability passes each entry point
	// with each definition, so a refusal below comes from the capability
	// the case takes away, not from the fixture.
	t.Run("compatible worker", func(t *testing.T) {
		info := baseInfo()
		if err := st.SetWorkerInfo(ctx, wk.ID, "e1", info); err != nil {
			t.Fatal(err)
		}
		for i, tc := range cases {
			if _, err := authedJob(&syncrv1.RunJobRequest{WorkerId: wk.ID.String(), Definition: tc.def}); err != nil {
				t.Errorf("%s: api.RunJob = %v, want accepted", tc.name, err)
			}
			rawDef, err := jobkind.Marshal(tc.def)
			if err != nil {
				t.Fatal(err)
			}
			j := jobs.Job{ID: domain.NewJobID(), OwnerID: owner.ID, WorkerID: wk.ID, Kind: jobkind.KindOf(tc.def), Definition: rawDef}
			if _, err := svc.specs.Build(ctx, j, info); err != nil {
				t.Errorf("%s: dispatch.Specs.Build = %v, want a spec", tc.name, err)
			}
			if tc.schedField == "" {
				continue
			}
			if _, err := authedSched(&syncrv1.CreateScheduleRequest{Input: &syncrv1.ScheduleInput{
				Name: fmt.Sprintf("control-%d", i), Cron: "0 * * * *", Timezone: "UTC", Definition: tc.def,
				Target:    &syncrv1.ScheduleTarget{Target: &syncrv1.ScheduleTarget_WorkerId{WorkerId: wk.ID.String()}},
				MissedRun: &syncrv1.MissedRunPolicy{Action: syncrv1.MissedRunAction_MISSED_RUN_ACTION_SKIP},
				Overlap:   syncrv1.OverlapPolicy_OVERLAP_POLICY_SKIP, Enabled: true,
			}}); err != nil {
				t.Errorf("%s: api.CreateSchedule = %v, want accepted", tc.name, err)
			}
		}
	})

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := baseInfo()
			tc.mutateInfo(&info)
			if err := st.SetWorkerInfo(ctx, wk.ID, "e1", info); err != nil {
				t.Fatal(err)
			}

			// 1. API RunJob must refuse, on the field of the reason.
			_, err := authedJob(&syncrv1.RunJobRequest{WorkerId: wk.ID.String(), Definition: tc.def})
			if fields := violations(t, err); fields[tc.runField] == "" {
				t.Errorf("api.RunJob = %v (fields %v), want a refusal on %q", err, fields, tc.runField)
			}

			// 2. API CreateSchedule must refuse (when kind is schedulable).
			if tc.schedField != "" {
				_, err := authedSched(&syncrv1.CreateScheduleRequest{Input: &syncrv1.ScheduleInput{
					Name:       "parity-sched-" + tc.name,
					Cron:       "0 * * * *",
					Timezone:   "UTC",
					Definition: tc.def,
					Target:     &syncrv1.ScheduleTarget{Target: &syncrv1.ScheduleTarget_WorkerId{WorkerId: wk.ID.String()}},
					MissedRun:  &syncrv1.MissedRunPolicy{Action: syncrv1.MissedRunAction_MISSED_RUN_ACTION_SKIP},
					Overlap:    syncrv1.OverlapPolicy_OVERLAP_POLICY_SKIP,
					Enabled:    true,
				}})
				if fields := violations(t, err); fields[tc.schedField] == "" {
					t.Errorf("api.CreateSchedule = %v (fields %v), want a refusal on %q", err, fields, tc.schedField)
				}
			}

			// 3. Dispatcher Specs.Build must refuse.
			rawDef, err := jobkind.Marshal(tc.def)
			if err != nil {
				t.Fatal(err)
			}
			j := jobs.Job{
				ID: domain.NewJobID(), OwnerID: owner.ID, WorkerID: wk.ID,
				Kind: jobkind.KindOf(tc.def), Definition: rawDef,
			}
			if _, err := svc.specs.Build(ctx, j, info); err == nil || !tc.build(err) {
				t.Errorf("dispatch.Specs.Build = %v, want the refusal under test", err)
			}

			// 4. Scheduler must fail the run (never launch a job) on a directly stored schedule.
			if tc.schedField != "" {
				_, refs, err := svc.kinds.Check(tc.def)
				if err != nil {
					t.Fatal(err)
				}
				sc, err := svc.schedules.Create(ctx, actor, schedules.Input{
					Name: "sched-direct-" + string(rune('a'+i)), Cron: "0 * * * *", Timezone: "UTC",
					Kind: jobkind.KindOf(tc.def), Definition: rawDef, RemoteIDs: refs.RemoteIDs,
					RepositoryID: refs.RepositoryID, SourceRepositoryID: refs.SourceRepositoryID,
					Target: schedules.Target{WorkerID: wk.ID},
					Missed: schedules.MissedPolicy{Action: schedules.MissedSkip}, Overlap: schedules.OverlapSkip,
					Enabled: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := svc.schedules.RunNow(ctx, actor, sc.ID); err != nil {
					t.Fatal(err)
				}
				if err := svc.scheduler.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				runs, err := svc.schedules.Runs(ctx, actor, sc.ID, domain.ScheduleRunID{}, 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(runs.Runs) != 1 || runs.Runs[0].Status != schedules.RunFailed || runs.Runs[0].Reason != tc.reason {
					t.Errorf("scheduler run = %+v, want RunFailed (%s)", runs.Runs, tc.reason)
				}
				// The run never launched a job.
				page, err := svc.jobs.List(ctx, actor, jobs.ListFilter{ScheduleID: sc.ID, Limit: 10})
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Jobs) != 0 {
					t.Errorf("scheduler launched %d jobs, want none", len(page.Jobs))
				}
			}
		})
	}
}

// violations returns the field violations of a Connect error's
// ValidationError detail (none for another error).
func violations(t *testing.T, err error) map[string]string {
	t.Helper()
	out := map[string]string{}
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		return out
	}
	for _, d := range cerr.Details() {
		msg, derr := d.Value()
		if derr != nil {
			t.Fatal(derr)
		}
		if v, ok := msg.(*syncrv1.ValidationError); ok {
			for _, fv := range v.GetViolations() {
				out[fv.GetField()] = fv.GetMessage()
			}
		}
	}
	return out
}
