package storetest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// keyedJob returns queued job n of worker w that holds the concurrency
// keys, created (and queued) at created.
func keyedJob(t *testing.T, n int, w domain.WorkerID, created time.Time, keys ...string) jobs.Job {
	j := newJob(t, n, w)
	j.CreatedAt, j.QueuedAt = created, created
	j.ConcurrencyKeys = keys
	return j
}

// setJobStatus moves a stored job to st (finished at finishedAt, if set).
func setJobStatus(t *testing.T, s Store, id domain.JobID, st domain.JobStatus, finishedAt time.Time) {
	t.Helper()
	ctx := context.Background()
	j, err := s.GetJob(ctx, id)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	j.Status, j.FinishedAt = st, finishedAt
	if _, err := s.UpdateJob(ctx, j); err != nil {
		t.Fatalf("UpdateJob: %v", err)
	}
}

// testJobConcurrencyKeys: keys are stored as given and returned by every
// read; a job without keys has none.
func testJobConcurrencyKeys(t *testing.T, s Store) {
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	keyed := keyedJob(t, 1, w.ID, t0(), "restic-repo:a", "restic-repo:b")
	plain := newJob(t, 2, w.ID)
	mustCreateJob(t, s, keyed)
	mustCreateJob(t, s, plain)

	got, err := s.GetJob(ctx, keyed.ID)
	if err != nil || !slices.Equal(got.ConcurrencyKeys, keyed.ConcurrencyKeys) {
		t.Fatalf("GetJob keys = %v, %v", got.ConcurrencyKeys, err)
	}
	if got, err := s.GetJob(ctx, plain.ID); err != nil || len(got.ConcurrencyKeys) != 0 {
		t.Fatalf("a job without keys has %v, %v", got.ConcurrencyKeys, err)
	}
	// An update never changes them.
	got.ConcurrencyKeys = []string{"other"}
	got.Status = domain.JobDispatched
	if stored, err := s.UpdateJob(ctx, got); err != nil || !slices.Equal(stored.ConcurrencyKeys, keyed.ConcurrencyKeys) {
		t.Fatalf("after UpdateJob keys = %v, %v", stored.ConcurrencyKeys, err)
	}
	list, err := s.ListUnfinishedJobs(ctx, w.ID)
	if err != nil || len(list) != 2 || !slices.Equal(list[0].ConcurrencyKeys, keyed.ConcurrencyKeys) {
		t.Fatalf("ListUnfinishedJobs = %+v, %v", list, err)
	}
	// Returned keys do not alias the store.
	list[0].ConcurrencyKeys[0] = "mutated"
	if again, _ := s.GetJob(ctx, keyed.ID); again.ConcurrencyKeys[0] != "restic-repo:a" {
		t.Error("returned keys alias the store")
	}
}

// testJobBlockers: a keyed job's blocker is the oldest unfinished older
// job sharing one of its keys, by (CreatedAt, ID).
func testJobBlockers(t *testing.T, s Store) {
	ctx := context.Background()
	w1, w2 := newWorker(t, 1), newWorker(t, 2)
	mustCreateWorker(t, s, w1)
	mustCreateWorker(t, s, w2)
	at := t0()

	// IDs are in creation order except job 9, whose ID is the greatest but
	// which was created first: (CreatedAt, ID) decides, not the ID alone.
	first := keyedJob(t, 9, w2.ID, at.Add(-time.Minute), "k1")
	a := keyedJob(t, 1, w1.ID, at, "k1")
	b := keyedJob(t, 2, w2.ID, at, "k1", "k2") // the same instant as a: stored after it
	c := keyedJob(t, 3, w1.ID, at.Add(time.Second), "k2")
	d := keyedJob(t, 4, w1.ID, at.Add(time.Second), "k3")
	plain := newJob(t, 5, w1.ID)
	for _, j := range []jobs.Job{first, a, b, c, d, plain} {
		mustCreateJob(t, s, j)
	}
	all := []domain.JobID{first.ID, a.ID, b.ID, c.ID, d.ID, plain.ID, jobID(t, 77)}

	check := func(what string, want map[domain.JobID]domain.JobID) {
		t.Helper()
		got, err := s.ListJobBlockers(ctx, all)
		if err != nil {
			t.Fatalf("%s: ListJobBlockers: %v", what, err)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("%s: blockers = %v, want %v", what, got, want)
		}
	}
	check("all queued", map[domain.JobID]domain.JobID{a.ID: first.ID, b.ID: first.ID, c.ID: b.ID})

	// Dispatched and running jobs block like queued ones.
	setJobStatus(t, s, first.ID, domain.JobDispatched, time.Time{})
	check("head dispatched", map[domain.JobID]domain.JobID{a.ID: first.ID, b.ID: first.ID, c.ID: b.ID})
	setJobStatus(t, s, first.ID, domain.JobRunning, time.Time{})
	check("head running", map[domain.JobID]domain.JobID{a.ID: first.ID, b.ID: first.ID, c.ID: b.ID})

	// Every terminal status frees the keys.
	setJobStatus(t, s, first.ID, domain.JobSucceeded, at.Add(time.Minute))
	check("head finished", map[domain.JobID]domain.JobID{b.ID: a.ID, c.ID: b.ID})
	setJobStatus(t, s, a.ID, domain.JobCancelled, at.Add(time.Minute))
	check("second cancelled", map[domain.JobID]domain.JobID{c.ID: b.ID})
	setJobStatus(t, s, b.ID, domain.JobFailed, at.Add(time.Minute))
	check("third failed", map[domain.JobID]domain.JobID{})

	// A younger job never blocks an older one.
	late := keyedJob(t, 6, w2.ID, at.Add(time.Hour), "k2", "k3")
	mustCreateJob(t, s, late)
	got, err := s.ListJobBlockers(ctx, []domain.JobID{c.ID, d.ID, late.ID})
	if err != nil || len(got) != 1 || got[late.ID] != c.ID {
		t.Fatalf("with a late job: blockers = %v, %v; want it to wait for the oldest sharer", got, err)
	}
	if got, err := s.ListJobBlockers(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("no ids: %v, %v", got, err)
	}
}

// testJobKeysOrderIsCreationOrder: a job with keys is stored after every
// unfinished job sharing one of them, even when its CreatedAt says it is
// older (the controller's clock moved back), so it never starts beside
// them; other jobs keep their CreatedAt.
func testJobKeysOrderIsCreationOrder(t *testing.T, s Store) {
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	ensureUser(t, s, ownerID(t))
	noon := t0().Add(time.Hour)
	create := func(j jobs.Job, want time.Time) {
		t.Helper()
		got, err := s.CreateJob(ctx, j)
		if err != nil {
			t.Fatalf("CreateJob: %v", err)
		}
		if !got.CreatedAt.Equal(want) || !got.QueuedAt.Equal(j.QueuedAt) {
			t.Errorf("job %s: created %v, queued %v; want %v and %v", j.ID, got.CreatedAt, got.QueuedAt, want, j.QueuedAt)
		}
		if read, err := s.GetJob(ctx, j.ID); err != nil || !read.CreatedAt.Equal(want) {
			t.Errorf("job %s: GetJob: created %v, %v; want %v", j.ID, read.CreatedAt, err, want)
		}
	}

	running := keyedJob(t, 1, w.ID, noon, "k1")
	create(running, noon)
	setJobStatus(t, s, running.ID, domain.JobRunning, time.Time{})

	// Created an hour "before" the running one: stored right after it.
	second := keyedJob(t, 2, w.ID, t0(), "k1", "k2")
	create(second, noon.Add(time.Microsecond))
	// It shares a key with the second only, and is after that.
	third := keyedJob(t, 3, w.ID, t0().Add(time.Minute), "k2")
	create(third, noon.Add(2*time.Microsecond))
	// The same instant as the newest sharer is not after it.
	fourth := keyedJob(t, 4, w.ID, noon.Add(2*time.Microsecond), "k2")
	create(fourth, noon.Add(3*time.Microsecond))
	// A later one, and jobs that share nothing, keep theirs.
	later := keyedJob(t, 5, w.ID, noon.Add(time.Minute), "k1")
	create(later, later.CreatedAt)
	create(keyedJob(t, 6, w.ID, t0(), "k3"), t0())
	create(newJob(t, 7, w.ID), t0())

	got, err := s.ListJobBlockers(ctx, []domain.JobID{running.ID, second.ID, third.ID, fourth.ID, later.ID})
	want := map[domain.JobID]domain.JobID{second.ID: running.ID, third.ID: second.ID, fourth.ID: second.ID, later.ID: running.ID}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("blockers = %v, %v; want %v", got, err, want)
	}

	// Finished jobs hold no keys.
	for _, id := range []domain.JobID{running.ID, second.ID, third.ID, fourth.ID, later.ID} {
		setJobStatus(t, s, id, domain.JobSucceeded, noon.Add(time.Hour))
	}
	create(keyedJob(t, 8, w.ID, t0(), "k1", "k2"), t0())
}

// testJobKeysConcurrentCreate: of jobs created at the same moment with a
// key in common, one is the head from the start and the others wait, also
// for a dispatcher that looks right after each creation: no job may turn
// out later to be older than one that was already let through.
func testJobKeysConcurrentCreate(t *testing.T, s Store) {
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	ensureUser(t, s, ownerID(t))
	const rounds, perRound = 20, 8
	for round := range rounds {
		shared := fmt.Sprintf("k%d", round)
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			heads []domain.JobID
			times []time.Time
		)
		start := make(chan struct{})
		for i := range perRound {
			// A second key in either order, so creations also overlap on two.
			keys := []string{shared, shared + "-other"}
			if i%2 == 1 {
				keys = []string{shared + "-another", shared}
			}
			// Clocks disagree by a few microseconds, in no order.
			j := keyedJob(t, round*perRound+i, w.ID, t0().Add(time.Duration(i*5%perRound)*time.Microsecond), keys...)
			wg.Go(func() {
				<-start
				stored, err := s.CreateJob(ctx, j)
				if err != nil {
					t.Errorf("CreateJob: %v", err)
					return
				}
				blockers, err := s.ListJobBlockers(ctx, []domain.JobID{j.ID})
				if err != nil {
					t.Errorf("ListJobBlockers: %v", err)
				}
				mu.Lock()
				defer mu.Unlock()
				times = append(times, stored.CreatedAt)
				if len(blockers) == 0 {
					heads = append(heads, j.ID)
				}
			})
		}
		close(start)
		wg.Wait()
		if len(heads) != 1 {
			t.Fatalf("round %d: %d jobs with one key could start at once: %v", round, len(heads), heads)
		}
		slices.SortFunc(times, time.Time.Compare)
		if n := len(slices.CompactFunc(times, time.Time.Equal)); n != perRound {
			t.Fatalf("round %d: %d distinct creation times for %d jobs", round, n, perRound)
		}
	}
}

// testJobQueuedIsKeyAware: the dispatch-timeout candidates leave out a
// keyed job behind an older sharer that is unfinished or ended at or after
// the cutoff, by the controller's clock (EndedAt).
func testJobQueuedIsKeyAware(t *testing.T, s Store) {
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	at := t0()
	cutoff := at.Add(10 * time.Minute)

	head := keyedJob(t, 1, w.ID, at, "k1")
	waiter := keyedJob(t, 2, w.ID, at.Add(time.Second), "k1")
	otherKey := keyedJob(t, 3, w.ID, at.Add(2*time.Second), "k2")
	plain := newJob(t, 4, w.ID)
	plain.CreatedAt, plain.QueuedAt = at.Add(3*time.Second), at.Add(3*time.Second)
	young := keyedJob(t, 5, w.ID, cutoff.Add(time.Minute), "k2") // queued after the cutoff
	for _, j := range []jobs.Job{head, waiter, otherKey, plain, young} {
		mustCreateJob(t, s, j)
	}

	check := func(what string, want ...domain.JobID) {
		t.Helper()
		got, err := s.ListQueuedJobs(ctx, cutoff, -1)
		if err != nil {
			t.Fatalf("%s: ListQueuedJobs: %v", what, err)
		}
		if ids := jobIDs(got); !slices.Equal(ids, want) {
			t.Fatalf("%s: candidates = %v, want %v", what, ids, want)
		}
	}
	check("head queued", head.ID, otherKey.ID, plain.ID)

	setJobStatus(t, s, head.ID, domain.JobRunning, time.Time{})
	check("head running", otherKey.ID, plain.ID)

	// The head ended after the cutoff: the waiter became the head too
	// recently. The worker's clock (FinishedAt) decides nothing, whether it
	// is slow, fast, or right and the result came late.
	setJobStatus(t, s, head.ID, domain.JobSucceeded, cutoff.Add(-time.Second))
	setJobEnd(t, s, head.ID, cutoff.Add(-time.Hour), cutoff.Add(time.Second))
	check("head ended after the cutoff", otherKey.ID, plain.ID)
	// Exactly at the cutoff still counts as too recent.
	setJobEnd(t, s, head.ID, cutoff.Add(-time.Hour), cutoff)
	check("head ended at the cutoff", otherKey.ID, plain.ID)
	// Before the cutoff: the waiter has been the head for the full time.
	setJobEnd(t, s, head.ID, cutoff.Add(time.Hour), cutoff.Add(-time.Second))
	check("head ended before the cutoff", waiter.ID, otherKey.ID, plain.ID)

	// A job that ended before EndedAt was recorded only has FinishedAt.
	setJobEnd(t, s, head.ID, cutoff.Add(time.Second), time.Time{})
	check("old head finished after the cutoff", otherKey.ID, plain.ID)
	setJobEnd(t, s, head.ID, cutoff, time.Time{})
	check("old head finished at the cutoff", otherKey.ID, plain.ID)
	setJobEnd(t, s, head.ID, cutoff.Add(-time.Second), time.Time{})
	check("old head finished before the cutoff", waiter.ID, otherKey.ID, plain.ID)

	if got, err := s.ListQueuedJobs(ctx, cutoff, 2); err != nil || !slices.Equal(jobIDs(got), []domain.JobID{waiter.ID, otherKey.ID}) {
		t.Fatalf("limit 2: %v, %v", jobIDs(got), err)
	}
}

// setJobEnd rewrites a finished job's FinishedAt and EndedAt.
func setJobEnd(t *testing.T, s Store, id domain.JobID, finished, ended time.Time) {
	t.Helper()
	ctx := context.Background()
	j, err := s.GetJob(ctx, id)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	j.FinishedAt, j.EndedAt = finished, ended
	if _, err := s.UpdateJob(ctx, j); err != nil {
		t.Fatalf("UpdateJob: %v", err)
	}
}

// testJobWorkersWaitingOnKeys: the workers of the queued jobs that share a
// key, each once, by ID.
func testJobWorkersWaitingOnKeys(t *testing.T, s Store) {
	ctx := context.Background()
	w1, w2, w3 := newWorker(t, 1), newWorker(t, 2), newWorker(t, 3)
	mustCreateWorker(t, s, w1)
	mustCreateWorker(t, s, w2)
	mustCreateWorker(t, s, w3)
	at := t0()
	running := keyedJob(t, 1, w3.ID, at, "k1")
	for _, j := range []jobs.Job{
		running,
		keyedJob(t, 2, w2.ID, at, "k1"),
		keyedJob(t, 3, w2.ID, at, "k1", "k2"),
		keyedJob(t, 4, w1.ID, at, "k2"),
		keyedJob(t, 5, w1.ID, at, "k3"),
		newJob(t, 6, w3.ID),
	} {
		mustCreateJob(t, s, j)
	}
	setJobStatus(t, s, running.ID, domain.JobRunning, time.Time{})

	for _, tt := range []struct {
		keys []string
		want []domain.WorkerID
	}{
		{[]string{"k1"}, []domain.WorkerID{w2.ID}}, // not w3: its job runs
		{[]string{"k2"}, []domain.WorkerID{w1.ID, w2.ID}},
		{[]string{"k1", "k2", "k3"}, []domain.WorkerID{w1.ID, w2.ID}},
		{[]string{"k3"}, []domain.WorkerID{w1.ID}},
		{[]string{"unknown"}, nil},
		{nil, nil},
	} {
		got, err := s.ListWorkersWaitingOnKeys(ctx, tt.keys)
		if err != nil {
			t.Fatalf("ListWorkersWaitingOnKeys(%v): %v", tt.keys, err)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("ListWorkersWaitingOnKeys(%v) = %v, want %v", tt.keys, got, tt.want)
		}
	}
}
