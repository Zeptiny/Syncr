package restic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

// message is the union of the fields of restic's --json messages that this
// package reads. Unknown fields and unknown message types are ignored, so a
// newer restic never breaks a run. The same field names carry different
// meanings in different commands; the session picks by command and
// message_type.
type message struct {
	MessageType string `json:"message_type"`

	// backup and restore status
	TotalFiles int64 `json:"total_files"`
	TotalBytes int64 `json:"total_bytes"`
	// backup status
	FilesDone int64 `json:"files_done"`
	BytesDone int64 `json:"bytes_done"`
	// restore status and summary
	FilesRestored int64 `json:"files_restored"`
	BytesRestored int64 `json:"bytes_restored"`
	FilesSkipped  int64 `json:"files_skipped"`
	BytesSkipped  int64 `json:"bytes_skipped"`
	FilesDeleted  int64 `json:"files_deleted"`

	// backup summary
	FilesNew            int64  `json:"files_new"`
	FilesChanged        int64  `json:"files_changed"`
	FilesUnmodified     int64  `json:"files_unmodified"`
	DirsNew             int64  `json:"dirs_new"`
	DirsChanged         int64  `json:"dirs_changed"`
	DirsUnmodified      int64  `json:"dirs_unmodified"`
	DataAdded           int64  `json:"data_added"`
	DataAddedPacked     int64  `json:"data_added_packed"`
	TotalFilesProcessed int64  `json:"total_files_processed"`
	TotalBytesProcessed int64  `json:"total_bytes_processed"`
	SnapshotID          string `json:"snapshot_id"`
	DryRun              bool   `json:"dry_run"`

	// check summary
	NumErrors          *int64   `json:"num_errors"`
	SuggestRepairIndex bool     `json:"suggest_repair_index"`
	SuggestPrune       bool     `json:"suggest_prune"`
	BrokenPacks        []string `json:"broken_packs"`

	// ls node: {"message_type":"node","name":...,"type":"dir","path":...}
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	Mtime       time.Time `json:"mtime"`
	Permissions string    `json:"permissions"`

	// init
	ID string `json:"id"`

	// tag: {"message_type":"changed","old_snapshot_id":...,"new_snapshot_id":...}
	OldSnapshotID    string `json:"old_snapshot_id"`
	NewSnapshotID    string `json:"new_snapshot_id"`
	ChangedSnapshots *int32 `json:"changed_snapshots"`

	// error: {"message_type":"error","error":{"message":...},"during":...,"item":...}
	Error  *errorBody `json:"error"`
	During string     `json:"during"`
	Item   string     `json:"item"`

	// exit_error: {"message_type":"exit_error","code":12,"message":"Fatal: ..."}
	Code    *int   `json:"code"`
	Message string `json:"message"`
}

type errorBody struct {
	Message string `json:"message"`
}

// session consumes the output of one restic process. Its methods run on the
// goroutine that called proc.Supervisor.Run, so it needs no locking.
type session struct {
	kind  string
	start time.Time
	emit  runner.EmitFunc
	// sc scrubs the text kept for diagnostics and warnings, whole and
	// before it is shortened.
	sc *scrub.Scrubber

	prog runner.Progress

	// summaries seen
	backup      *message
	restore     *message
	check       *message
	checkErrors *int64
	initialized *message

	// tag output: the snapshots restic rewrote, and its summary
	tagChanges []*syncrv1.ResticTagChange
	tagSummary *message

	// forget_snapshots, tag and copy: the snapshot IDs restic did not find
	// (stderr Ignoring "<id>": ...), and, for tag, the snapshots whose
	// tags it could not change, with its reason
	ignored   []string
	tagFailed []string

	// copy output: the first maxCopiedSnapshots snapshots restic saved,
	// how many it saved, and the source snapshots it skipped (copySaved,
	// copySkipped), each pair of a source snapshot and its copy once
	// (copySeen)
	copied      []*syncrv1.ResticCopiedSnapshot
	copiedCount int32
	skipped     int32
	copySeen    map[copyPair]struct{}

	// A prune that stopped at a pack whose size differs from its index
	// entry: restic's line about the pack (packSizeMismatch), and whether
	// it named repair index on a line of its own (repairIndexHint).
	packMismatch string
	repairHint   bool

	// collect keeps standard output as text in raw, up to maxRawBytes.
	collect      bool
	raw          []byte
	rawTruncated bool
	// ls collects the nodes of a listing.
	ls *lsFilter

	// error accounting: distinct failing items (restic reports a file once
	// per phase, e.g. "scan" and "archival"), at most maxErrItems of them;
	// reports of further items are counted in errOverflow without telling
	// them apart, so such an item can count twice. errLines counts reports
	// that name no item.
	errItems    map[string]struct{}
	errOverflow int64
	errLines    int64
	// itemErrors are the first maxItemErrors distinct item errors in order
	// of appearance ("<item>: <message>"), for warnings.
	itemErrors []string

	exit *message // exit_error

	// array holds the last JSON array line (snapshots, forget).
	array          []byte
	arrayTruncated bool

	tail []string // recent non-JSON lines, for diagnostics
	// rcloneErrors are the last maxRcloneErrors distinct errors logged by
	// the rclone process of an "rclone:" repository, for the failure
	// message.
	rcloneErrors []string
}

func newSession(kind string, emit runner.EmitFunc, sc *scrub.Scrubber) *session {
	return &session{kind: kind, start: time.Now(), emit: emit, sc: sc, errItems: make(map[string]struct{})}
}

// stdout handles one line of restic's standard output.
func (s *session) stdout(l proc.Line) {
	if s.collect {
		if len(s.raw)+len(l.Data)+1 > maxRawBytes {
			s.rawTruncated = true
		} else {
			s.raw = append(append(s.raw, l.Data...), '\n')
		}
	}
	if s.kind == kindCopy {
		// restic copy writes text there, with the snapshots' paths, hosts
		// and user names as they are: no line of it is read as a JSON
		// message (an exit_error, say), which only standard error carries.
		s.copyLine(l)
		if data := bytes.TrimSpace(l.Data); len(data) > 0 {
			s.keepTail(data)
		}
		return
	}
	s.line(l)
}

// copySaved and copySkipped match the lines in which restic 0.19.1's copy
// (cmd_copy.go, at its default verbosity and with --verbose) says that it
// saved a snapshot in the destination ("snapshot 9e2db05d saved, copied
// from source snapshot b6ed2790", copySaveSnapshot) and that it skipped a
// source snapshot the destination already holds a copy of ("skipping
// source snapshot 6ef101a7, was already copied to snapshot b5762404",
// collectAllSnapshots), see testdata/copy.out and copy_skipped.out. They
// are whole lines on restic's standard output, which copy writes as text
// even with --json. restic prints a snapshot's paths, host and user name
// only in its description ("snapshot <id> of [<paths>] at <time> by
// <user>@<host>", Snapshot.String), which neither matches, but as they are:
// a line break in one (of a snapshot made outside Syncr: the paths of
// Syncr's backups have none) starts a line that may look like these.
// Such a line can change only the counts and pairs this copy reports, of
// the owner's own source; it never reaches the job's status, its exit
// message (stdout), or another job. The IDs are short (ID.Str: 8 hex
// digits).
var (
	copySaved   = regexp.MustCompile(`^snapshot ([0-9a-f]{8,64}) saved, copied from source snapshot ([0-9a-f]{8,64})$`)
	copySkipped = regexp.MustCompile(`^skipping source snapshot ([0-9a-f]{8,64}), was already copied to snapshot ([0-9a-f]{8,64})$`)
)

// maxCopiedSnapshots bounds the snapshot pairs a copy reports; it counts
// them all (copiedCount).
const maxCopiedSnapshots = 1000

// copyPair is a source snapshot and its copy in the destination, as one
// line of restic copy names them: the snapshot it saved, or the one it
// found already there. Both IDs are short.
type copyPair struct{ source, dest string }

// copyLine reads one line of restic copy's standard output: a snapshot it
// saved or skipped. Each pair of a source snapshot and its copy counts
// once, so a line repeated exactly counts once, and two source snapshots
// whose short IDs are the same count twice (their copies differ). A line
// cut short (proc.Line.Truncated) is none of them.
func (s *session) copyLine(l proc.Line) {
	if l.Truncated {
		return
	}
	line := string(bytes.TrimRight(l.Data, " \r"))
	saved := copySaved.FindStringSubmatch(line)
	skipped := copySkipped.FindStringSubmatch(line)
	var pair copyPair
	switch {
	case saved != nil:
		pair = copyPair{source: saved[2], dest: saved[1]}
	case skipped != nil:
		pair = copyPair{source: skipped[1], dest: skipped[2]}
	default:
		return
	}
	if s.copySeen == nil {
		s.copySeen = make(map[copyPair]struct{})
	}
	if _, seen := s.copySeen[pair]; seen {
		return
	}
	s.copySeen[pair] = struct{}{}
	switch {
	case saved != nil:
		if s.copiedCount < math.MaxInt32 {
			s.copiedCount++
		}
		if len(s.copied) < maxCopiedSnapshots {
			s.copied = append(s.copied, &syncrv1.ResticCopiedSnapshot{SourceSnapshotId: pair.source, SnapshotId: pair.dest})
		}
	case s.skipped < math.MaxInt32:
		s.skipped++
	}
}

// stderr handles one line of restic's standard error, which also carries
// the standard error of the rclone process restic starts for an "rclone:"
// repository, each line prefixed with "rclone: ".
func (s *session) stderr(l proc.Line) {
	s.rcloneLine(l.Data)
	data := bytes.TrimSpace(l.Data)
	if s.kind == kindForgetSnapshots || s.kind == kindTag || s.kind == kindCopy {
		if m := ignoringSnapshot.FindSubmatch(data); m != nil {
			if id := string(m[1]); !slices.Contains(s.ignored, id) {
				s.ignored = append(s.ignored, id)
			}
		}
	}
	if m := tagFailure.FindSubmatch(data); m != nil && s.kind == kindTag && len(s.tagFailed) < runner.MaxWarnings {
		s.tagFailed = append(s.tagFailed, s.sc.Clip(fmt.Sprintf("restic could not change the tags of snapshot %s: %s", shortSnapshotID(string(m[1])), m[2]), maxTailLineBytes))
	}
	switch {
	case string(data) == repairIndexHint:
		s.repairHint = true
	case s.packMismatch == "" && packSizeMismatch.Match(data):
		s.packMismatch = s.sc.Clip(string(data), maxTailLineBytes)
	}
	s.line(l)
}

// ignoringSnapshot matches restic's warning about a snapshot ID it did not
// find ("Ignoring \"<id>\": ..."); the submatch is the ID as given.
var ignoringSnapshot = regexp.MustCompile(`^Ignoring "([0-9a-f]{4,64})":`)

// tagFailure matches restic 0.19.1's report of a snapshot whose tags tag
// could not change (saving the new snapshot or removing the old one failed;
// restic goes on with the others and exits with 0); the submatches are the
// snapshot's ID and restic's reason.
var tagFailure = regexp.MustCompile(`^unable to modify the tags for snapshot ID "([0-9a-f]{64})", ignoring: (.+)$`)

// rcloneLog matches an rclone log line at level ERROR or CRITICAL as restic
// copies it ("rclone: 2026/11/13 03:02:24 ERROR : <message>"); the
// submatch is the message.
var rcloneLog = regexp.MustCompile(`^rclone: (?:\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d+)? )?(?:ERROR|CRITICAL) ?: (.+)$`)

// rcloneLine keeps an error logged by restic's rclone process. restic
// reports a failure of its rclone backend only by an HTTP status
// ("unexpected HTTP response (500)") or by rclone's exit status ("error
// talking HTTP to rclone: exit status 1"); the reason is in rclone's log,
// e.g. the bucket creation an S3 key may not perform.
func (s *session) rcloneLine(data []byte) {
	data = bytes.TrimSpace(data)
	if !bytes.HasPrefix(data, []byte("rclone: ")) {
		return
	}
	m := rcloneLog.FindSubmatch(data)
	if m == nil {
		return
	}
	line := s.sc.Clip("rclone: "+string(m[1]), maxTailLineBytes)
	if slices.Contains(s.rcloneErrors, line) {
		return // restic retries, and rclone logs each attempt
	}
	if len(s.rcloneErrors) == maxRcloneErrors {
		s.rcloneErrors = slices.Delete(s.rcloneErrors, 0, 1)
	}
	s.rcloneErrors = append(s.rcloneErrors, line)
}

// line handles one line of restic output from either stream.
func (s *session) line(l proc.Line) {
	data := bytes.TrimSpace(l.Data)
	if len(data) == 0 {
		return
	}
	switch data[0] {
	case '{':
		var m message
		if err := json.Unmarshal(data, &m); err != nil {
			s.keepTail(data)
			return
		}
		s.message(&m)
	case '[':
		s.array = append(s.array[:0], data...)
		s.arrayTruncated = l.Truncated
	default:
		s.keepTail(data)
	}
}

func (s *session) keepTail(data []byte) {
	if len(s.tail) == maxTailLines {
		copy(s.tail, s.tail[1:])
		s.tail = s.tail[:maxTailLines-1]
	}
	s.tail = append(s.tail, s.sc.Clip(string(data), maxTailLineBytes))
}

func (s *session) message(m *message) {
	switch m.MessageType {
	case "status":
		s.status(m)
	case "summary":
		s.summary(m)
	case "error":
		s.itemError(m)
	case "exit_error":
		s.exit = m
	case "initialized":
		s.initialized = m
	case "changed":
		if s.kind == kindTag && m.NewSnapshotID != "" {
			s.tagChanges = append(s.tagChanges, &syncrv1.ResticTagChange{OldSnapshotId: m.OldSnapshotID, NewSnapshotId: m.NewSnapshotID})
		}
	case "node":
		if s.ls != nil {
			s.ls.node(m)
		}
	}
}

// status handles the periodic progress messages of backup and restore.
func (s *session) status(m *message) {
	switch s.kind {
	case kindBackup:
		s.setProgress(m.BytesDone, m.TotalBytes, m.FilesDone, m.TotalFiles)
	case kindRestore:
		s.setProgress(m.BytesRestored+m.BytesSkipped, m.TotalBytes, m.FilesRestored+m.FilesSkipped, m.TotalFiles)
	}
}

func (s *session) summary(m *message) {
	switch s.kind {
	case kindBackup:
		s.backup = m
		s.setProgress(m.TotalBytesProcessed, m.TotalBytesProcessed, m.TotalFilesProcessed, m.TotalFilesProcessed)
	case kindRestore:
		s.restore = m
		s.setProgress(m.BytesRestored+m.BytesSkipped, m.TotalBytes, m.FilesRestored+m.FilesSkipped, m.TotalFiles)
	case kindCheck:
		s.check = m
		if m.NumErrors != nil {
			s.checkErrors = m.NumErrors
			s.prog.Errors = max(s.prog.Errors, *m.NumErrors)
			s.publish()
		}
	case kindTag:
		s.tagSummary = m
	}
}

func (s *session) itemError(m *message) {
	if s.kind != kindBackup && s.kind != kindRestore {
		return
	}
	switch _, seen := s.errItems[m.Item]; {
	case m.Item == "":
		s.errLines++
		s.noteItemError("", m)
	case seen:
	case len(s.errItems) < maxErrItems:
		s.errItems[m.Item] = struct{}{}
		s.noteItemError(m.Item, m)
	default:
		s.errOverflow++
	}
	s.prog.Errors = max(s.prog.Errors, s.unreadable())
	s.publish()
}

// noteItemError remembers the first few item errors for warnings. Messages
// usually name the item already; if not, it is prepended.
func (s *session) noteItemError(item string, m *message) {
	if len(s.itemErrors) >= maxItemErrors {
		return
	}
	msg := ""
	if m.Error != nil {
		msg = m.Error.Message
	}
	switch {
	case msg == "":
		msg = item
	case item != "" && !strings.Contains(msg, item):
		msg = item + ": " + msg
	}
	if msg != "" {
		s.itemErrors = append(s.itemErrors, s.sc.Clip(msg, maxTailLineBytes))
	}
}

// unreadable is the number of distinct items restic could not read (an
// estimate beyond maxErrItems failing paths, see errOverflow).
func (s *session) unreadable() int64 {
	return s.errLines + int64(len(s.errItems)) + s.errOverflow
}

// setProgress folds a snapshot into the cumulative progress: counters never
// decrease; totals may grow.
func (s *session) setProgress(bytes, totalBytes, files, totalFiles int64) {
	s.prog.Bytes = max(s.prog.Bytes, bytes)
	s.prog.Files = max(s.prog.Files, files)
	s.prog.TotalBytes = max(s.prog.TotalBytes, totalBytes)
	s.prog.TotalFiles = max(s.prog.TotalFiles, totalFiles)
	s.publish()
}

func (s *session) publish() {
	s.prog.Elapsed = time.Since(s.start)
	s.emit(s.prog)
}

// stats returns the final cumulative counters.
func (s *session) stats() runner.Progress {
	p := s.prog
	p.Elapsed = time.Since(s.start)
	return p
}

// detail is restic's explanation of a failure: its exit_error message
// followed by the errors its rclone process logged, or else the recent
// diagnostic lines (which include rclone's).
func (s *session) detail() string {
	var msg string
	switch {
	case s.exit != nil && s.exit.Message != "":
		msg = s.exit.Message
		if len(s.rcloneErrors) > 0 {
			msg += "; " + joinLines(s.rcloneErrors)
		}
	case len(s.tail) > 0:
		msg = joinLines(s.tail)
	}
	if s.kind == kindCheck && s.checkErrors != nil && *s.checkErrors > 0 {
		prefix := fmt.Sprintf("the check found %d error(s)", *s.checkErrors)
		if msg == "" {
			return prefix
		}
		return prefix + "; " + msg
	}
	return msg
}

// exitMessage is the message of restic's exit_error, or "".
func (s *session) exitMessage() string {
	if s.exit == nil {
		return ""
	}
	return s.exit.Message
}

// indexRepairNeeded reports whether a prune of command verb ("prune", or
// "forget" with --prune) that exited with code 1 stopped because a pack's
// size differs from its index entry, and restic named repair index as the
// fix: its exit_error is exactly indexSizeMismatch, and repairIndexHint
// came on a line of its own (see packSizeMismatch).
func (s *session) indexRepairNeeded(verb string) bool {
	return (verb == "prune" || verb == "forget") && s.repairHint && s.exitMessage() == indexSizeMismatch
}

// prunePlanFailed reports whether a prune (restic prune, or forget with
// --prune) stopped in its plan's checks, before it deleted or repacked
// anything: its exit_error is one of the three errors of
// repository.PlanPrune (see packSizeMismatch). A forget reaches the prune
// only after it removed its snapshots.
func (s *session) prunePlanFailed() bool {
	switch s.exitMessage() {
	case indexSizeMismatch, indexIncomplete, packsMissing:
		return true
	}
	return false
}

// indexRepairDetail is the failure message of a prune that needs the index
// repaired: restic's message, the pack it named and the way out.
func (s *session) indexRepairDetail() string {
	msg := s.exitMessage()
	if s.packMismatch != "" {
		msg += " (" + s.packMismatch + ")"
	}
	return msg + "; restic says to repair the index (restic repair index), then prune again"
}

func joinLines(lines []string) string {
	var b bytes.Buffer
	for i, l := range lines {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(l)
	}
	return b.String()
}

// output builds the kind-specific JobOutput after a successful run (exit 0,
// or exit 3 for backup). It returns nil for kinds without output. An error
// means restic's output could not be understood.
func (s *session) output(spec *syncrv1.JobSpec) (*syncrv1.JobOutput, error) {
	switch s.kind {
	case kindBackup:
		return s.backupOutput(spec.GetResticBackup())
	case kindForget:
		return s.forgetOutput()
	case kindSnapshots:
		out, err := s.snapshotsOutput(0)
		if err != nil {
			return nil, err
		}
		return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticSnapshots{ResticSnapshots: out}}, nil
	case kindCheck:
		return s.checkOutput(spec.GetResticCheck()), nil
	case kindRestore:
		return s.restoreOutput(), nil
	case kindRepairIndex:
		return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticRepairIndex{
			ResticRepairIndex: &syncrv1.ResticRepairIndexOutput{
				ReadAllPacks: spec.GetResticRepairIndex().GetReadAllPacks(),
			},
		}}, nil
	case kindForgetSnapshots:
		return s.forgetSnapshotsOutput(spec.GetResticForgetSnapshots())
	case kindTag:
		return s.tagOutput(spec.GetResticTag())
	case kindCopy:
		if ids := spec.GetResticCopy().GetSnapshotIds(); len(ids) > 0 && s.copiedCount == 0 && s.skipped == 0 && s.noneFound(ids) {
			return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND,
				"requested snapshot(s) not found in the source repository: %s", strings.Join(s.ignored, ", "))
		}
		return s.copyOutput(), nil
	}
	return nil, nil
}

// copyOutput is what a copy saved and skipped, as far as restic said.
// Snapshots it did not find among those named are warnings (warnings);
// none found at all is NOT_FOUND (output).
func (s *session) copyOutput() *syncrv1.JobOutput {
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCopy{ResticCopy: &syncrv1.ResticCopyOutput{
		Copied: s.copied, CopiedCount: s.copiedCount, SkippedCount: s.skipped,
	}}}
}

func (s *session) backupOutput(op *syncrv1.ResticBackup) (*syncrv1.JobOutput, error) {
	m := s.backup
	if m == nil {
		return nil, errors.New("restic backup finished without a summary")
	}
	id := m.SnapshotID
	if op.GetDryRun() || m.DryRun {
		id = "" // a dry run creates no snapshot
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticBackup{ResticBackup: &syncrv1.ResticBackupOutput{
		SnapshotId:           id,
		DataAddedBytes:       m.DataAdded,
		FilesNew:             m.FilesNew,
		FilesChanged:         m.FilesChanged,
		FilesUnmodified:      m.FilesUnmodified,
		DirsNew:              m.DirsNew,
		DirsChanged:          m.DirsChanged,
		DirsUnmodified:       m.DirsUnmodified,
		DataAddedPackedBytes: m.DataAddedPacked,
		TotalFilesProcessed:  m.TotalFilesProcessed,
		TotalBytesProcessed:  m.TotalBytesProcessed,
	}}}, nil
}

// checkOutput is the output of a check that ran to completion; nil if
// restic printed no summary.
func (s *session) checkOutput(op *syncrv1.ResticCheck) *syncrv1.JobOutput {
	m := s.check
	if m == nil {
		return nil
	}
	out := &syncrv1.ResticCheckOutput{
		SuggestRepairIndex: m.SuggestRepairIndex,
		SuggestPrune:       m.SuggestPrune,
		BrokenPacks:        m.BrokenPacks,
		ReadDataPercent:    op.GetReadDataPercent(),
	}
	if m.NumErrors != nil {
		out.NumErrors = *m.NumErrors
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCheck{ResticCheck: out}}
}

// restoreOutput is restic's restore summary; nil if it printed none.
func (s *session) restoreOutput() *syncrv1.JobOutput {
	m := s.restore
	if m == nil {
		return nil
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticRestore{ResticRestore: &syncrv1.ResticRestoreOutput{
		TotalFiles:    m.TotalFiles,
		FilesRestored: m.FilesRestored,
		FilesSkipped:  m.FilesSkipped,
		FilesDeleted:  m.FilesDeleted,
		TotalBytes:    m.TotalBytes,
		BytesRestored: m.BytesRestored,
		BytesSkipped:  m.BytesSkipped,
	}}}
}

// forgetGroup is the part of a "restic forget --json" group that is read.
type forgetGroup struct {
	Remove []struct {
		ID string `json:"id"`
	} `json:"remove"`
	// Keep is counted only; its elements are whole snapshots.
	Keep []json.RawMessage `json:"keep"`
}

func (s *session) forgetOutput() (*syncrv1.JobOutput, error) {
	if s.array == nil {
		return nil, errors.New("restic forget produced no result")
	}
	out, err := s.decodeForgetGroups()
	if err != nil {
		return nil, err
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticForget{ResticForget: out}}, nil
}

func (s *session) decodeForgetGroups() (*syncrv1.ResticForgetOutput, error) {
	out := &syncrv1.ResticForgetOutput{}
	// A listing cut at the supervisor's line limit still yields the groups
	// that fit; the snapshots were removed either way.
	_, err := decodeArray(s.array, func(g forgetGroup) {
		out.KeptCount += int32(min(len(g.Keep), math.MaxInt32-int(out.KeptCount))) //nolint:gosec // bounded by min
		for _, r := range g.Remove {
			if r.ID != "" {
				out.RemovedSnapshotIds = append(out.RemovedSnapshotIds, r.ID)
			}
		}
	})
	if err != nil && !s.arrayTruncated {
		return nil, fmt.Errorf("parse restic forget result: %w", err)
	}
	return out, nil
}

func (s *session) forgetSnapshotsOutput(op *syncrv1.ResticForgetSnapshots) (*syncrv1.JobOutput, error) {
	out := &syncrv1.ResticForgetOutput{}
	if s.array != nil {
		var err error
		out, err = s.decodeForgetGroups()
		if err != nil {
			return nil, err
		}
	} else {
		for _, req := range op.GetSnapshotIds() {
			if !isIgnored(req, s.ignored) {
				out.RemovedSnapshotIds = append(out.RemovedSnapshotIds, req)
			}
		}
	}
	if len(out.RemovedSnapshotIds) == 0 && len(s.ignored) > 0 {
		return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND,
			"requested snapshot(s) not found: %s", strings.Join(s.ignored, ", "))
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticForgetSnapshots{ResticForgetSnapshots: out}}, nil
}

// tagOutput is the result of a tag of op's snapshots: how many changed and
// the new ID of each. It fails with NOT_FOUND when restic found none of
// them, and with EXECUTION_FAILED when it changed none because it could
// not change the tags of those it tried (tagFailed); the snapshots it did
// not find or could not change are warnings otherwise (warnings).
func (s *session) tagOutput(op *syncrv1.ResticTag) (*syncrv1.JobOutput, error) {
	missing := s.noneFound(op.GetSnapshotIds())
	if s.tagSummary == nil && len(s.tagChanges) == 0 {
		if missing {
			return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND,
				"requested snapshot(s) not found: %s", strings.Join(s.ignored, ", "))
		}
		return nil, errors.New("restic tag finished without a summary")
	}
	var changed int32
	if s.tagSummary != nil && s.tagSummary.ChangedSnapshots != nil {
		changed = *s.tagSummary.ChangedSnapshots
	} else {
		changed = int32(min(len(s.tagChanges), math.MaxInt32))
	}
	switch {
	case changed > 0:
	case missing:
		return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND,
			"requested snapshot(s) not found: %s", strings.Join(s.ignored, ", "))
	case len(s.tagFailed) > 0:
		msg := s.tagFailed[0]
		if n := len(s.tagFailed) - 1; n > 0 {
			msg += fmt.Sprintf(" (and %d more)", n)
		}
		return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, "%s", msg)
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticTag{
		ResticTag: &syncrv1.ResticTagOutput{
			ChangedSnapshots: changed,
			Changes:          s.tagChanges,
		},
	}}, nil
}

// noneFound reports whether restic found none of the snapshots ids names:
// it ignored each of them.
func (s *session) noneFound(ids []string) bool {
	if len(s.ignored) == 0 {
		return false
	}
	for _, id := range ids {
		if !isIgnored(id, s.ignored) {
			return false
		}
	}
	return true
}

// warnings are the snapshots of a forget_snapshots, tag or copy that
// restic did not find, and those whose tags it could not change.
func (s *session) warnings() []string {
	if len(s.ignored)+len(s.tagFailed) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.ignored)+len(s.tagFailed))
	for _, id := range s.ignored {
		out = append(out, fmt.Sprintf("snapshot %s was not found and was ignored", id))
	}
	return append(out, s.tagFailed...)
}

func isIgnored(req string, ignored []string) bool {
	for _, ig := range ignored {
		if req == ig || strings.HasPrefix(req, ig) {
			return true
		}
	}
	return false
}

// snapshotJSON is the part of a "restic snapshots --json" entry that is read.
type snapshotJSON struct {
	ID             string       `json:"id"`
	Time           time.Time    `json:"time"`
	Hostname       string       `json:"hostname"`
	Username       string       `json:"username"`
	Parent         string       `json:"parent"`
	ProgramVersion string       `json:"program_version"`
	Paths          []string     `json:"paths"`
	Tags           []string     `json:"tags"`
	Summary        *summaryJSON `json:"summary"`
}

// summaryJSON is the backup summary restic 0.17 and later store in a
// snapshot.
type summaryJSON struct {
	BackupStart         time.Time `json:"backup_start"`
	BackupEnd           time.Time `json:"backup_end"`
	FilesNew            int64     `json:"files_new"`
	FilesChanged        int64     `json:"files_changed"`
	FilesUnmodified     int64     `json:"files_unmodified"`
	DirsNew             int64     `json:"dirs_new"`
	DirsChanged         int64     `json:"dirs_changed"`
	DirsUnmodified      int64     `json:"dirs_unmodified"`
	DataBlobs           int64     `json:"data_blobs"`
	TreeBlobs           int64     `json:"tree_blobs"`
	DataAdded           int64     `json:"data_added"`
	DataAddedPacked     int64     `json:"data_added_packed"`
	TotalFilesProcessed int64     `json:"total_files_processed"`
	TotalBytesProcessed int64     `json:"total_bytes_processed"`
}

func (sn snapshotJSON) proto() *syncrv1.ResticSnapshot {
	out := &syncrv1.ResticSnapshot{
		Id:             sn.ID,
		Time:           timestamppb.New(sn.Time),
		Host:           sn.Hostname,
		Paths:          sn.Paths,
		Tags:           sn.Tags,
		Parent:         sn.Parent,
		Username:       sn.Username,
		ProgramVersion: strings.TrimPrefix(sn.ProgramVersion, "restic "),
	}
	if m := sn.Summary; m != nil {
		out.Summary = &syncrv1.ResticSnapshotSummary{
			FilesNew: m.FilesNew, FilesChanged: m.FilesChanged, FilesUnmodified: m.FilesUnmodified,
			DirsNew: m.DirsNew, DirsChanged: m.DirsChanged, DirsUnmodified: m.DirsUnmodified,
			DataBlobs: m.DataBlobs, TreeBlobs: m.TreeBlobs,
			DataAddedBytes: m.DataAdded, DataAddedPackedBytes: m.DataAddedPacked,
			TotalFilesProcessed: m.TotalFilesProcessed, TotalBytesProcessed: m.TotalBytesProcessed,
		}
		if !m.BackupStart.IsZero() {
			out.Summary.BackupStart = timestamppb.New(m.BackupStart)
		}
		if !m.BackupEnd.IsZero() {
			out.Summary.BackupEnd = timestamppb.New(m.BackupEnd)
		}
	}
	return out
}

// snapshotsOutput parses the listing, in restic's order (oldest first). A
// positive limit keeps only the newest limit snapshots and reports whether
// older ones were dropped.
func (s *session) snapshotsOutput(limit int) (*syncrv1.ResticSnapshotsOutput, error) {
	if s.array == nil {
		return nil, errors.New("restic snapshots produced no result")
	}
	if s.arrayTruncated {
		return nil, errors.New("snapshot listing exceeds the supervisor's line limit; raise proc.Options.MaxLineBytes")
	}
	out := &syncrv1.ResticSnapshotsOutput{}
	_, err := decodeArray(s.array, func(sn snapshotJSON) {
		out.Snapshots = append(out.Snapshots, sn.proto())
	})
	if err != nil {
		return nil, fmt.Errorf("parse restic snapshots result: %w", err)
	}
	if limit > 0 && len(out.Snapshots) > limit {
		slices.SortStableFunc(out.Snapshots, func(a, b *syncrv1.ResticSnapshot) int {
			return a.GetTime().AsTime().Compare(b.GetTime().AsTime())
		})
		out.Snapshots = slices.Clone(out.Snapshots[len(out.Snapshots)-limit:])
		out.Truncated = true
	}
	return out, nil
}

// maxRawBytes bounds the standard output kept by a collecting command.
const maxRawBytes = 64 << 10

// lsFilter collects the direct children of dir from a "restic ls" listing,
// which also lists dir itself.
type lsFilter struct {
	dir string // cleaned tree path
	max int
	// found reports that dir itself was listed (the root never is).
	found     bool
	entries   []*syncrv1.ProbeEntry
	truncated bool
}

func (f *lsFilter) node(m *message) {
	p := pathpkg.Clean(m.Path)
	if p == f.dir {
		f.found = true
		return
	}
	if pathpkg.Dir(p) != f.dir {
		return
	}
	if len(f.entries) >= f.max {
		f.truncated = true
		return
	}
	e := &syncrv1.ProbeEntry{
		Name: runner.ValidText(m.Name),
		Path: runner.ValidText(p),
		Mode: m.Permissions,
	}
	switch m.Type {
	case "file":
		e.Type = syncrv1.ProbeEntryType_PROBE_ENTRY_TYPE_FILE
		e.Size = m.Size
	case "dir":
		e.Type = syncrv1.ProbeEntryType_PROBE_ENTRY_TYPE_DIR
	case "symlink":
		e.Type = syncrv1.ProbeEntryType_PROBE_ENTRY_TYPE_SYMLINK
	default:
		e.Type = syncrv1.ProbeEntryType_PROBE_ENTRY_TYPE_OTHER
	}
	if !m.Mtime.IsZero() {
		e.ModTime = timestamppb.New(m.Mtime)
	}
	f.entries = append(f.entries, e)
}

// sorted returns the entries, directories first, then by name.
func (f *lsFilter) sorted() []*syncrv1.ProbeEntry {
	slices.SortStableFunc(f.entries, func(a, b *syncrv1.ProbeEntry) int {
		ad, bd := a.GetType() == syncrv1.ProbeEntryType_PROBE_ENTRY_TYPE_DIR, b.GetType() == syncrv1.ProbeEntryType_PROBE_ENTRY_TYPE_DIR
		if ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		return strings.Compare(a.GetName(), b.GetName())
	})
	return f.entries
}

// repositoryConfig parses the collected output of "restic cat config".
func (s *session) repositoryConfig() (*syncrv1.ResticRepositoryConfig, error) {
	var cfg struct {
		Version int32  `json:"version"`
		ID      string `json:"id"`
	}
	if s.rawTruncated {
		return nil, errors.New("the repository config is too large")
	}
	if err := json.Unmarshal(bytes.TrimSpace(s.raw), &cfg); err != nil {
		return nil, fmt.Errorf("parse the repository config: %w", err)
	}
	if !resticIDPattern.MatchString(cfg.ID) {
		return nil, errors.New("the repository config has no valid ID")
	}
	return &syncrv1.ResticRepositoryConfig{Id: cfg.ID, Version: cfg.Version}, nil
}

// statsOutput parses the collected output of "restic --no-lock stats --mode=raw-data --json".
func (s *session) statsOutput() (*syncrv1.ResticStatsOutput, error) {
	if s.rawTruncated {
		return nil, errors.New("the repository stats output is too large")
	}
	raw := bytes.TrimSpace(s.raw)
	if len(raw) == 0 {
		return nil, errors.New("restic stats produced no result")
	}
	var st struct {
		TotalSize              *int64  `json:"total_size"`
		TotalUncompressedSize  int64   `json:"total_uncompressed_size"`
		CompressionRatio       float64 `json:"compression_ratio"`
		CompressionSpaceSaving float64 `json:"compression_space_saving"`
		TotalBlobCount         int64   `json:"total_blob_count"`
		SnapshotsCount         int32   `json:"snapshots_count"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("parse restic stats result: %w", err)
	}
	if st.TotalSize == nil {
		return nil, errors.New("restic stats result has no total_size")
	}
	return &syncrv1.ResticStatsOutput{
		TotalSizeBytes:         *st.TotalSize,
		TotalUncompressedBytes: st.TotalUncompressedSize,
		CompressionRatio:       st.CompressionRatio,
		CompressionSpaceSaving: st.CompressionSpaceSaving,
		TotalBlobCount:         st.TotalBlobCount,
		SnapshotsCount:         st.SnapshotsCount,
	}, nil
}

// decodeArray streams the elements of a JSON array into fn, one at a time, so
// elements before a truncation point are still delivered. It returns the
// number of elements decoded.
func decodeArray[T any](data []byte, fn func(T)) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return 0, errors.New("not a JSON array")
	}
	n := 0
	for dec.More() {
		var v T
		if err := dec.Decode(&v); err != nil {
			return n, err
		}
		fn(v)
		n++
	}
	if _, err := dec.Token(); err != nil { // closing ']'
		return n, err
	}
	return n, nil
}
