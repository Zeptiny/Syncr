package jobkind

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

const (
	unlockField          = "definition.restic_unlock"
	repairIndexField     = "definition.restic_repair_index"
	forgetSnapshotsField = "definition.restic_forget_snapshots"
	tagField             = "definition.restic_tag"
	copyField            = "definition.restic_copy"

	// maxSnapshotIDs bounds snapshot_ids on forget_snapshots, tag and copy
	// (a Windows worker's command line holds them).
	maxSnapshotIDs = 100
)

// fullSnapshotIDPattern matches a full restic snapshot ID: 64 lower-case hex
// digits.
var fullSnapshotIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidFullSnapshotID reports whether s is a full snapshot ID of 64 lower-case
// hex digits.
func ValidFullSnapshotID(s string) bool { return fullSnapshotIDPattern.MatchString(s) }

// resticDay2Base provides the worker features required by day-2 restic
// maintenance operations.
type resticDay2Base struct{}

// RequiredFeatures implements Requirer: Milestone 5 restic specs plus day-2
// maintenance commands.
func (resticDay2Base) RequiredFeatures() []string {
	return []string{link.FeatureResticV2, link.FeatureResticDay2}
}

// checkFullSnapshotIDs validates a slice of full 64-hex snapshot IDs for
// uniqueness and format, recording problems under field. When required is true,
// an empty slice is rejected.
func checkFullSnapshotIDs(v *domain.Validation, field string, ids []string, required bool) {
	switch {
	case len(ids) == 0:
		if required {
			v.Add(field, "needs at least one snapshot ID")
		}
		return
	case len(ids) > maxSnapshotIDs:
		v.Add(field, fmt.Sprintf("must have at most %d snapshot IDs", maxSnapshotIDs))
		return
	}
	seen := make(map[string]bool, len(ids))
	for i, id := range ids {
		f := fmt.Sprintf("%s[%d]", field, i)
		switch {
		case !ValidFullSnapshotID(id):
			v.Add(f, "must be a full 64-character lowercase hex snapshot ID")
		case seen[id]:
			v.Add(f, "is listed twice")
		default:
			seen[id] = true
		}
	}
}

// ---------------------------------------------------------------------------
// Unlock
// ---------------------------------------------------------------------------

// ResticUnlock is the "restic_unlock" kind: remove stale (or, with remove_all,
// all) lock files from a restic repository.
type ResticUnlock struct{ resticDay2Base }

var (
	_ Kind          = ResticUnlock{}
	_ Keyed         = ResticUnlock{}
	_ Requirer      = ResticUnlock{}
	_ Unschedulable = ResticUnlock{}
	_ Labeled       = ResticUnlock{}
	_ Summarizer    = ResticUnlock{}
)

// Name implements Kind.
func (ResticUnlock) Name() string { return "restic_unlock" }

// Label implements Labeled.
func (ResticUnlock) Label() string { return "Unlock" }

// Unschedulable implements Unschedulable.
func (ResticUnlock) Unschedulable() string { return "unlocks are run on demand" }

// ConcurrencyKeys implements Keyed: the repository's key.
func (ResticUnlock) ConcurrencyKeys(def *syncrv1.JobDefinition) []string {
	return repositoryKeys(def.GetResticUnlock().GetRepositoryId())
}

// Check implements Kind: the repository ID.
func (ResticUnlock) Check(def *syncrv1.JobDefinition) (Refs, error) {
	op := def.GetResticUnlock()
	var v domain.Validation
	if op == nil {
		v.Add(unlockField, "is required")
		return Refs{}, v.Err()
	}
	refs := Refs{
		RepositoryID: checkRepositoryID(&v, unlockField, op.GetRepositoryId()),
		SearchTerms:  []string{"unlock"},
	}
	if err := v.Err(); err != nil {
		return Refs{}, err
	}
	return refs, nil
}

// Build implements Kind.
func (k ResticUnlock) Build(def *syncrv1.JobDefinition, in Resolved) (*syncrv1.JobSpec, error) {
	if _, err := k.Check(def); err != nil {
		return nil, err
	}
	d := def.GetResticUnlock()
	defs, repo, _, err := repositorySpec(k.Name(), d.GetRepositoryId(), in)
	if err != nil {
		return nil, err
	}
	op := &syncrv1.ResticUnlock{Repository: repo, RemoveAll: d.GetRemoveAll()}
	return &syncrv1.JobSpec{Remotes: defs, Operation: &syncrv1.JobSpec_ResticUnlock{ResticUnlock: op}}, nil
}

// Describe implements Kind: "Unlock Photos vault", plus " (remove all locks)".
func (ResticUnlock) Describe(def *syncrv1.JobDefinition, names Names) string {
	op := def.GetResticUnlock()
	out := "Unlock " + repositoryName(op.GetRepositoryId(), names)
	if op.GetRemoveAll() {
		out += " (remove all locks)"
	}
	return out
}

// Summarize implements Summarizer: locks removed and locks remaining.
func (ResticUnlock) Summarize(_ *syncrv1.JobDefinition, out *syncrv1.JobOutput) []Detail {
	o := out.GetResticUnlock()
	if o == nil {
		return nil
	}
	return []Detail{
		{"Removed", countOf(int64(o.GetRemovedLocks()), "lock")},
		{"Remaining", countOf(int64(o.GetRemainingLocks()), "lock")},
	}
}

// ---------------------------------------------------------------------------
// Repair index
// ---------------------------------------------------------------------------

// ResticRepairIndex is the "restic_repair_index" kind: rebuild a repository's
// index from its pack files.
type ResticRepairIndex struct{ resticDay2Base }

var (
	_ Kind          = ResticRepairIndex{}
	_ Keyed         = ResticRepairIndex{}
	_ Requirer      = ResticRepairIndex{}
	_ Unschedulable = ResticRepairIndex{}
	_ Labeled       = ResticRepairIndex{}
	_ Summarizer    = ResticRepairIndex{}
)

// Name implements Kind.
func (ResticRepairIndex) Name() string { return "restic_repair_index" }

// Label implements Labeled.
func (ResticRepairIndex) Label() string { return "Repair index" }

// Unschedulable implements Unschedulable.
func (ResticRepairIndex) Unschedulable() string { return "index repairs are run on demand" }

// ConcurrencyKeys implements Keyed: the repository's key.
func (ResticRepairIndex) ConcurrencyKeys(def *syncrv1.JobDefinition) []string {
	return repositoryKeys(def.GetResticRepairIndex().GetRepositoryId())
}

// Check implements Kind: the repository ID.
func (ResticRepairIndex) Check(def *syncrv1.JobDefinition) (Refs, error) {
	op := def.GetResticRepairIndex()
	var v domain.Validation
	if op == nil {
		v.Add(repairIndexField, "is required")
		return Refs{}, v.Err()
	}
	refs := Refs{
		RepositoryID: checkRepositoryID(&v, repairIndexField, op.GetRepositoryId()),
		SearchTerms:  []string{"repair index"},
	}
	if err := v.Err(); err != nil {
		return Refs{}, err
	}
	return refs, nil
}

// Build implements Kind.
func (k ResticRepairIndex) Build(def *syncrv1.JobDefinition, in Resolved) (*syncrv1.JobSpec, error) {
	if _, err := k.Check(def); err != nil {
		return nil, err
	}
	d := def.GetResticRepairIndex()
	defs, repo, _, err := repositorySpec(k.Name(), d.GetRepositoryId(), in)
	if err != nil {
		return nil, err
	}
	op := &syncrv1.ResticRepairIndex{Repository: repo, ReadAllPacks: d.GetReadAllPacks()}
	return &syncrv1.JobSpec{Remotes: defs, Operation: &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: op}}, nil
}

// Describe implements Kind: "Repair index of Photos vault", plus " (read all
// packs)".
func (ResticRepairIndex) Describe(def *syncrv1.JobDefinition, names Names) string {
	op := def.GetResticRepairIndex()
	out := "Repair index of " + repositoryName(op.GetRepositoryId(), names)
	if op.GetReadAllPacks() {
		out += " (read all packs)"
	}
	return out
}

// Summarize implements Summarizer: how the index repair ran.
func (ResticRepairIndex) Summarize(_ *syncrv1.JobDefinition, out *syncrv1.JobOutput) []Detail {
	o := out.GetResticRepairIndex()
	if o == nil {
		return nil
	}
	mode := "Standard"
	if o.GetReadAllPacks() {
		mode = "Read all packs"
	}
	return []Detail{{"Mode", mode}}
}

// ---------------------------------------------------------------------------
// Forget snapshots
// ---------------------------------------------------------------------------

// ResticForgetSnapshots is the "restic_forget_snapshots" kind: remove specific
// snapshots by full ID, optionally pruning unreferenced data afterwards.
type ResticForgetSnapshots struct{ resticDay2Base }

var (
	_ Kind          = ResticForgetSnapshots{}
	_ Keyed         = ResticForgetSnapshots{}
	_ Requirer      = ResticForgetSnapshots{}
	_ Unschedulable = ResticForgetSnapshots{}
	_ Labeled       = ResticForgetSnapshots{}
	_ Summarizer    = ResticForgetSnapshots{}
)

// Name implements Kind.
func (ResticForgetSnapshots) Name() string { return "restic_forget_snapshots" }

// Label implements Labeled.
func (ResticForgetSnapshots) Label() string { return "Forget snapshots" }

// Unschedulable implements Unschedulable: its snapshot IDs are for a single
// run, and schedules refuse the kind as a whole.
func (ResticForgetSnapshots) Unschedulable() string {
	return "forgetting specific snapshots is run on demand"
}

// ConcurrencyKeys implements Keyed: the repository's key.
func (ResticForgetSnapshots) ConcurrencyKeys(def *syncrv1.JobDefinition) []string {
	return repositoryKeys(def.GetResticForgetSnapshots().GetRepositoryId())
}

// Check implements Kind: the repository ID and 1 to 100 unique full 64-hex
// lowercase snapshot IDs.
func (ResticForgetSnapshots) Check(def *syncrv1.JobDefinition) (Refs, error) {
	op := def.GetResticForgetSnapshots()
	var v domain.Validation
	if op == nil {
		v.Add(forgetSnapshotsField, "is required")
		return Refs{}, v.Err()
	}
	refs := Refs{RepositoryID: checkRepositoryID(&v, forgetSnapshotsField, op.GetRepositoryId())}
	checkFullSnapshotIDs(&v, forgetSnapshotsField+".snapshot_ids", op.GetSnapshotIds(), true)
	if err := v.Err(); err != nil {
		return Refs{}, err
	}
	refs.SearchTerms = append([]string{"forget snapshots"}, op.GetSnapshotIds()...)
	return refs, nil
}

// Build implements Kind.
func (k ResticForgetSnapshots) Build(def *syncrv1.JobDefinition, in Resolved) (*syncrv1.JobSpec, error) {
	if _, err := k.Check(def); err != nil {
		return nil, err
	}
	d := def.GetResticForgetSnapshots()
	defs, repo, _, err := repositorySpec(k.Name(), d.GetRepositoryId(), in)
	if err != nil {
		return nil, err
	}
	op := &syncrv1.ResticForgetSnapshots{
		Repository:  repo,
		SnapshotIds: slices.Clone(d.GetSnapshotIds()),
		Prune:       d.GetPrune(),
		DryRun:      d.GetDryRun(),
	}
	return &syncrv1.JobSpec{Remotes: defs, Operation: &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: op}}, nil
}

// Describe implements Kind: "Forget snapshot 1a2b3c4d from Photos vault" or
// "Forget 3 snapshots from Photos vault".
func (ResticForgetSnapshots) Describe(def *syncrv1.JobDefinition, names Names) string {
	op := def.GetResticForgetSnapshots()
	repo := repositoryName(op.GetRepositoryId(), names)
	ids := op.GetSnapshotIds()
	var out string
	if len(ids) == 1 {
		out = "Forget snapshot " + shortID(ids[0]) + " from " + repo
	} else {
		out = fmt.Sprintf("Forget %d snapshots from %s", len(ids), repo)
	}
	if op.GetPrune() {
		out += ", then prune"
	}
	if op.GetDryRun() {
		out += " (dry run)"
	}
	return out
}

// Summarize implements Summarizer: the snapshots removed (or that would be) and
// kept.
func (ResticForgetSnapshots) Summarize(def *syncrv1.JobDefinition, out *syncrv1.JobOutput) []Detail {
	return summarizeForget(def.GetResticForgetSnapshots().GetDryRun(), out.GetResticForgetSnapshots())
}

// ---------------------------------------------------------------------------
// Tag
// ---------------------------------------------------------------------------

// ResticTag is the "restic_tag" kind: add and/or remove tags on specific
// snapshots.
type ResticTag struct{ resticDay2Base }

var (
	_ Kind          = ResticTag{}
	_ Keyed         = ResticTag{}
	_ Requirer      = ResticTag{}
	_ Unschedulable = ResticTag{}
	_ Labeled       = ResticTag{}
	_ Summarizer    = ResticTag{}
)

// Name implements Kind.
func (ResticTag) Name() string { return "restic_tag" }

// Label implements Labeled.
func (ResticTag) Label() string { return "Tag snapshots" }

// Unschedulable implements Unschedulable.
func (ResticTag) Unschedulable() string { return "tagging snapshots is run on demand" }

// ConcurrencyKeys implements Keyed: the repository's key.
func (ResticTag) ConcurrencyKeys(def *syncrv1.JobDefinition) []string {
	return repositoryKeys(def.GetResticTag().GetRepositoryId())
}

// Check implements Kind: the repository ID, 1 to 100 unique full 64-hex
// lowercase snapshot IDs, at least one add or remove tag, disjoint tag lists,
// and no tag starting with link.RemoteSourceTagPrefix.
func (ResticTag) Check(def *syncrv1.JobDefinition) (Refs, error) {
	op := def.GetResticTag()
	var v domain.Validation
	if op == nil {
		v.Add(tagField, "is required")
		return Refs{}, v.Err()
	}
	refs := Refs{RepositoryID: checkRepositoryID(&v, tagField, op.GetRepositoryId())}
	checkFullSnapshotIDs(&v, tagField+".snapshot_ids", op.GetSnapshotIds(), true)
	add, remove := op.GetAddTags(), op.GetRemoveTags()
	if len(add) == 0 && len(remove) == 0 {
		v.Add(tagField+".add_tags", "needs at least one tag to add or remove")
	}
	checkTags(&v, tagField+".add_tags", add)
	checkTags(&v, tagField+".remove_tags", remove)
	addSet := make(map[string]bool, len(add))
	for i, t := range add {
		addSet[t] = true
		if strings.HasPrefix(t, link.RemoteSourceTagPrefix) {
			v.Add(fmt.Sprintf("%s.add_tags[%d]", tagField, i), fmt.Sprintf("must not start with %q: Syncr manages remote-source tags", link.RemoteSourceTagPrefix))
		}
	}
	for i, t := range remove {
		switch {
		case strings.HasPrefix(t, link.RemoteSourceTagPrefix):
			v.Add(fmt.Sprintf("%s.remove_tags[%d]", tagField, i), fmt.Sprintf("must not start with %q: Syncr manages remote-source tags", link.RemoteSourceTagPrefix))
		case addSet[t]:
			v.Add(fmt.Sprintf("%s.remove_tags[%d]", tagField, i), "cannot both add and remove the same tag")
		}
	}
	if err := v.Err(); err != nil {
		return Refs{}, err
	}
	refs.SearchTerms = append(refs.SearchTerms, "tag")
	refs.SearchTerms = append(refs.SearchTerms, op.GetSnapshotIds()...)
	refs.SearchTerms = append(refs.SearchTerms, add...)
	refs.SearchTerms = append(refs.SearchTerms, remove...)
	return refs, nil
}

// Build implements Kind.
func (k ResticTag) Build(def *syncrv1.JobDefinition, in Resolved) (*syncrv1.JobSpec, error) {
	if _, err := k.Check(def); err != nil {
		return nil, err
	}
	d := def.GetResticTag()
	defs, repo, _, err := repositorySpec(k.Name(), d.GetRepositoryId(), in)
	if err != nil {
		return nil, err
	}
	op := &syncrv1.ResticTag{
		Repository:  repo,
		SnapshotIds: slices.Clone(d.GetSnapshotIds()),
		AddTags:     slices.Clone(d.GetAddTags()),
		RemoveTags:  slices.Clone(d.GetRemoveTags()),
	}
	return &syncrv1.JobSpec{Remotes: defs, Operation: &syncrv1.JobSpec_ResticTag{ResticTag: op}}, nil
}

// Describe implements Kind: "Tag snapshot 1a2b3c4d in Photos vault" or "Tag 3
// snapshots in Photos vault".
func (ResticTag) Describe(def *syncrv1.JobDefinition, names Names) string {
	op := def.GetResticTag()
	repo := repositoryName(op.GetRepositoryId(), names)
	ids := op.GetSnapshotIds()
	if len(ids) == 1 {
		return "Tag snapshot " + shortID(ids[0]) + " in " + repo
	}
	return fmt.Sprintf("Tag %d snapshots in %s", len(ids), repo)
}

// Summarize implements Summarizer: how many snapshots changed and, for one,
// its old and new ID ("New ID: c2a38b54 → 6ef101a7"): restic writes a
// changed snapshot under a new ID.
func (ResticTag) Summarize(_ *syncrv1.JobDefinition, out *syncrv1.JobOutput) []Detail {
	o := out.GetResticTag()
	if o == nil {
		return nil
	}
	ds := []Detail{{"Changed", countOf(int64(o.GetChangedSnapshots()), "snapshot")}}
	switch cs := o.GetChanges(); {
	case len(cs) == 1:
		ds = append(ds, Detail{"New ID", shortID(cs[0].GetOldSnapshotId()) + " → " + shortID(cs[0].GetNewSnapshotId())})
	case len(cs) > 1:
		ds = append(ds, Detail{"New IDs", countOf(int64(len(cs)), "snapshot")})
	}
	return ds
}

// ---------------------------------------------------------------------------
// Copy
// ---------------------------------------------------------------------------

// ResticCopy is the "restic_copy" kind: copy snapshots from one of the
// owner's repositories (the source, Refs.SourceRepositoryID) into another
// (the destination, Refs.RepositoryID), restic copy --from-repo. restic
// skips a snapshot the destination already holds a copy of, so a schedule
// copies only what is new; specific snapshot IDs are one-shot.
type ResticCopy struct{}

var (
	_ Kind       = ResticCopy{}
	_ Keyed      = ResticCopy{}
	_ Requirer   = ResticCopy{}
	_ OneShot    = ResticCopy{}
	_ Labeled    = ResticCopy{}
	_ Summarizer = ResticCopy{}
)

// Name implements Kind.
func (ResticCopy) Name() string { return "restic_copy" }

// Label implements Labeled.
func (ResticCopy) Label() string { return "Copy snapshots" }

// RequiredFeatures implements Requirer: the Milestone 5 restic specs and
// restic copy.
func (ResticCopy) RequiredFeatures() []string {
	return []string{link.FeatureResticV2, link.FeatureResticCopy}
}

// OneShotFields implements OneShot: snapshot IDs name what to copy once; a
// schedule copies what its filters select.
func (ResticCopy) OneShotFields(def *syncrv1.JobDefinition) []domain.FieldError {
	if len(def.GetResticCopy().GetSnapshotIds()) > 0 {
		return []domain.FieldError{{Field: copyField + ".snapshot_ids", Message: oneShotMessage}}
	}
	return nil
}

// ConcurrencyKeys implements Keyed: the keys of both repositories, so that
// a copy runs neither beside another job on the destination nor beside one
// that changes the source (a prune, a forget, the deletion of its data).
func (ResticCopy) ConcurrencyKeys(def *syncrv1.JobDefinition) []string {
	op := def.GetResticCopy()
	return append(repositoryKeys(op.GetDestinationRepositoryId()), repositoryKeys(op.GetSourceRepositoryId())...)
}

// Check implements Kind: the two repository IDs, which must differ, at most
// 100 unique full 64-hex lowercase snapshot IDs, or the tag, host and path
// filters. Snapshot IDs come without filters: restic copies the snapshots
// it names whatever the filters say, but looks for the copies made before
// only among the destination's snapshots that the filters select, so it
// would copy some again.
func (ResticCopy) Check(def *syncrv1.JobDefinition) (Refs, error) {
	op := def.GetResticCopy()
	var v domain.Validation
	if op == nil {
		v.Add(copyField, "is required")
		return Refs{}, v.Err()
	}
	src := checkRepositoryIDField(&v, copyField+".source_repository_id", op.GetSourceRepositoryId())
	dst := checkRepositoryIDField(&v, copyField+".destination_repository_id", op.GetDestinationRepositoryId())
	if !src.IsZero() && src == dst {
		v.Add(copyField+".destination_repository_id", "must be another repository than the source")
	}
	checkFullSnapshotIDs(&v, copyField+".snapshot_ids", op.GetSnapshotIds(), false)
	if len(op.GetSnapshotIds()) > 0 {
		const withIDs = "must be empty when snapshot_ids name the snapshots to copy"
		if len(op.GetTags()) > 0 {
			v.Add(copyField+".tags", withIDs)
		}
		if op.GetHost() != "" {
			v.Add(copyField+".host", withIDs)
		}
		if len(op.GetPaths()) > 0 {
			v.Add(copyField+".paths", withIDs)
		}
	}
	checkTags(&v, copyField+".tags", op.GetTags())
	checkHost(&v, copyField+".host", op.GetHost())
	checkSnapshotPaths(&v, copyField+".paths", op.GetPaths())
	if err := v.Err(); err != nil {
		return Refs{}, err
	}
	terms := append([]string{"copy"}, op.GetSnapshotIds()...)
	terms = append(terms, op.GetTags()...)
	if h := op.GetHost(); h != "" {
		terms = append(terms, h)
	}
	terms = append(terms, op.GetPaths()...)
	return Refs{RepositoryID: dst, SourceRepositoryID: src, SearchTerms: terms}, nil
}

// checkSnapshotPaths checks the --path filter of a copy: the paths as the
// snapshots list them (a Windows snapshot's are Windows paths), so they are
// only checked for what restic cannot take.
func checkSnapshotPaths(v *domain.Validation, field string, paths []string) {
	if len(paths) > maxBackupPaths {
		v.Add(field, fmt.Sprintf("must have at most %d paths", maxBackupPaths))
		return
	}
	for i, p := range paths {
		f := fmt.Sprintf("%s[%d]", field, i)
		switch {
		case p == "":
			v.Add(f, "must not be empty")
		case len(p) > maxLocalPathBytes:
			v.Add(f, fmt.Sprintf("must be at most %d bytes", maxLocalPathBytes))
		case !utf8.ValidString(p):
			v.Add(f, "is not valid UTF-8")
		case hasControl(p):
			v.Add(f, "must not contain control characters")
		}
	}
}

// Build implements Kind: both repositories in one spec, the destination as
// repository and the source as from_repository, on remotes with aliases
// that do not clash. Two records of one restic repository (the same
// restic ID) are refused: restic would copy a repository into itself.
func (k ResticCopy) Build(def *syncrv1.JobDefinition, in Resolved) (*syncrv1.JobSpec, error) {
	if _, err := k.Check(def); err != nil {
		return nil, err
	}
	d := def.GetResticCopy()
	dst, err := resolveRepository(k.Name(), d.GetDestinationRepositoryId(), in)
	if err != nil {
		return nil, err
	}
	src, err := resolveRepository(k.Name(), d.GetSourceRepositoryId(), in)
	if err != nil {
		return nil, err
	}
	if dst.ResticID != "" && dst.ResticID == src.ResticID {
		return nil, fmt.Errorf("build %s: %w", k.Name(),
			invalid(copyField+".destination_repository_id", "is the same restic repository as the source (it has the same repository ID)"))
	}
	defs, repos, err := LocateRepositories([]Repository{dst, src}, in.Remotes)
	if err != nil {
		return nil, fmt.Errorf("build %s: %w", k.Name(), err)
	}
	op := &syncrv1.ResticCopy{
		Repository:     repos[0],
		FromRepository: repos[1],
		SnapshotIds:    slices.Clone(d.GetSnapshotIds()),
		Tags:           slices.Clone(d.GetTags()),
		Host:           d.GetHost(),
		Paths:          slices.Clone(d.GetPaths()),
	}
	return &syncrv1.JobSpec{Remotes: defs, Operation: &syncrv1.JobSpec_ResticCopy{ResticCopy: op}}, nil
}

// Describe implements Kind: "Copy snapshots from NAS to Offsite", or with
// snapshot IDs "Copy snapshot 1a2b3c4d from NAS to Offsite" and "Copy 3
// snapshots from NAS to Offsite".
func (ResticCopy) Describe(def *syncrv1.JobDefinition, names Names) string {
	op := def.GetResticCopy()
	what := "snapshots"
	switch ids := op.GetSnapshotIds(); len(ids) {
	case 0:
	case 1:
		what = "snapshot " + shortID(ids[0])
	default:
		what = fmt.Sprintf("%d snapshots", len(ids))
	}
	return "Copy " + what + " from " + repositoryName(op.GetSourceRepositoryId(), names) +
		" to " + repositoryName(op.GetDestinationRepositoryId(), names)
}

// Summarize implements Summarizer: how many snapshots were copied and, if
// any, skipped and, for one copied, its source and new IDs ("Snapshot:
// 1a2b3c4d → 5e6f7a8b"). A failed copy's output never counts skips (the
// worker cannot tell which restic reached), so none is not shown.
func (ResticCopy) Summarize(_ *syncrv1.JobDefinition, out *syncrv1.JobOutput) []Detail {
	o := out.GetResticCopy()
	if o == nil {
		return nil
	}
	copied := max(int64(o.GetCopiedCount()), int64(len(o.GetCopied())))
	ds := []Detail{{"Copied", countOf(copied, "snapshot")}}
	if o.GetSkippedCount() > 0 {
		ds = append(ds, Detail{"Skipped", countOf(int64(o.GetSkippedCount()), "snapshot")})
	}
	if cs := o.GetCopied(); copied == 1 && len(cs) == 1 {
		ds = append(ds, Detail{"Snapshot", shortID(cs[0].GetSourceSnapshotId()) + " → " + shortID(cs[0].GetSnapshotId())})
	}
	return ds
}
