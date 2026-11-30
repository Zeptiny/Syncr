//go:build integration

package system

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
)

// TestSystemResticCopy copies the snapshots of one repository in a MinIO
// bucket into another through the API, the dispatcher and the worker: the
// destination is created with the source's chunker parameters, the copy
// names both repositories and reports what it saved, a second copy skips
// everything, and neither password shows up anywhere.
func TestSystemResticCopy(t *testing.T) {
	t.Parallel()
	e := newResticEnv(t, false)
	c, w := e.c, e.w
	endpoint := startMinIO(t)
	minio := c.createRemote(&syncrv1.RemoteInput{
		Name: "MinIO", BackendType: "s3",
		Options: map[string]string{
			"provider": "Minio", "endpoint": endpoint, "region": "us-east-1",
			"access_key_id": minioUser, "bucket": "syncr-e2e-copy", "force_path_style": "true",
		},
		Secrets: map[string]string{"secret_access_key": minioPassword},
	})
	const initMode = syncrv1.RepositoryCreateMode_REPOSITORY_CREATE_MODE_INIT
	srcPassword := resticPassword + "-source"
	src, err := e.create("NAS", minio, "restic/nas", srcPassword, initMode)
	if err != nil {
		t.Fatalf("CreateRepository(NAS): %v", err)
	}
	resp, err := e.restic.CreateRepository(t.Context(), connect.NewRequest(&syncrv1.CreateRepositoryRequest{Input: &syncrv1.RepositoryInput{
		Name: "Offsite", RemoteId: minio, Path: "restic/offsite", Password: resticPassword, Mode: initMode, WorkerId: w.id,
		CopyChunkerParamsFromRepositoryId: src.GetId(),
	}}))
	if err != nil {
		t.Fatalf("CreateRepository(Offsite, with the chunker parameters of NAS): %v", err)
	}
	e.note(resp.Msg)
	dst := resp.Msg.GetRepository()

	data := filepath.Join(w.root, "copy-src")
	write(t, filepath.Join(data, "a.txt"), "first")
	e.run(backupJob(src.GetId(), []string{data}, nil, []string{"daily"}))
	write(t, filepath.Join(data, "b.txt"), "second")
	e.run(backupJob(src.GetId(), []string{data}, nil, []string{"weekly"}))

	copyDef := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{ResticCopy: &syncrv1.ResticCopyDefinition{
		SourceRepositoryId: src.GetId(), DestinationRepositoryId: dst.GetId(),
	}}}
	j := e.run(copyDef)
	out := j.GetOutput().GetResticCopy()
	if out.GetCopiedCount() != 2 || out.GetSkippedCount() != 0 || len(out.GetCopied()) != 2 ||
		j.GetTitle() != "Copy snapshots from NAS to Offsite" || j.GetSourceRepository().GetName() != "NAS" || j.GetRepository().GetName() != "Offsite" {
		t.Errorf("copy = %q, source %v, repository %v, output %v", j.GetTitle(), j.GetSourceRepository(), j.GetRepository(), out)
	}
	copies := e.snapshots(dst.GetId()).GetSnapshots()
	if len(copies) != 2 {
		t.Fatalf("%d snapshots in the destination, want 2", len(copies))
	}
	for _, p := range out.GetCopied() {
		if !slices.ContainsFunc(copies, func(s *syncrv1.ResticSnapshot) bool { return strings.HasPrefix(s.GetId(), p.GetSnapshotId()) }) {
			t.Errorf("copied %v, which the destination does not list", p)
		}
	}

	again := e.run(copyDef).GetOutput().GetResticCopy()
	if again.GetCopiedCount() != 0 || again.GetSkippedCount() != 2 {
		t.Errorf("copy again = %v, want everything skipped", again)
	}
	daily := e.run(&syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{ResticCopy: &syncrv1.ResticCopyDefinition{
		SourceRepositoryId: src.GetId(), DestinationRepositoryId: dst.GetId(), Tags: []string{"daily"},
	}}}).GetOutput().GetResticCopy()
	if daily.GetCopiedCount() != 0 || daily.GetSkippedCount() != 1 {
		t.Errorf("copy of the daily snapshots = %v, want one skipped", daily)
	}
	e.noPasswordAnywhere()
}
