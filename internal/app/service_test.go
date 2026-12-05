package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/game/zzz/collect"
	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/platform/platformfake"
	"github.com/LoTwT/youkai/internal/record"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

// slowPace keeps a session open for the whole test; every test that uses
// it stops the session before it ends on its own.
const slowPace = time.Hour

type displayPositionController struct {
	*gatedController
	sink func(int)
}

func (c *displayPositionController) SetPositionSink(sink func(int)) {
	c.sink = sink
	// A producer can report before scan.Start returns and a.kernel commits.
	sink(1)
}

func TestDisplayPositionEarlyValueAndLateSessionIsolation(t *testing.T) {
	controller := &displayPositionController{gatedController: newGatedController()}
	svc, _ := newTestService(t, newTestPaths(t), staticSource{spec: specOf(controller)}, func() (Recognizer, error) { return newFakeRecognizer(), nil })
	if _, err := svc.Start(StartRequest{ID: "position-first"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, "capturing", func() bool { return svc.Snapshot().Scan.Phase == scan.PhaseCapturing })
	if got := svc.Snapshot().DisplayPosition; got != 1 {
		t.Fatalf("early position lost: %d", got)
	}
	oldSink := controller.sink
	oldSink(0)
	if svc.Snapshot().DisplayPosition != 0 {
		t.Fatal("switching did not become unknown")
	}
	oldSink(4)
	if svc.Snapshot().DisplayPosition != 4 {
		t.Fatal("verified position not relayed")
	}
	svc.Stop()
	waitNotBusy(t, svc)
	oldSink(6)
	if svc.Snapshot().DisplayPosition != 0 {
		t.Fatal("ended session displayed a position")
	}
	if _, err := svc.Start(StartRequest{ID: "position-second"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, "second capture", func() bool { return svc.Snapshot().Scan.Phase == scan.PhaseCapturing })
	defer func() { svc.Stop(); waitNotBusy(t, svc) }()
	oldSink(6)
	if svc.Snapshot().DisplayPosition != 1 {
		t.Fatal("old session polluted the new position")
	}
	controller.sink(3)
	if svc.Snapshot().DisplayPosition != 3 {
		t.Fatal("current session's position was rejected")
	}
	controller.sink(7)
	if svc.Snapshot().DisplayPosition != 3 {
		t.Fatal("invalid display position was accepted")
	}
}

func TestStartReplayBusyAndFreeSlot(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 2, slowPace)
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	first, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("start r1: %v", err)
	}
	if first.SessionID == "" || first.Busy || first.Replayed {
		t.Fatalf("first start = %+v, want a fresh accepted session", first)
	}

	// The same request again: its session, still active, marked busy.
	replay, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("replay r1: %v", err)
	}
	if replay.SessionID != first.SessionID || !replay.Replayed || !replay.Busy {
		t.Fatalf("replay = %+v, want %s replayed busy", replay, first.SessionID)
	}

	// A different request while the slot is occupied: the active session
	// and a busy marker, not an error.
	rival, err := svc.Start(StartRequest{ID: "r2"})
	if err != nil {
		t.Fatalf("start r2 while busy: %v", err)
	}
	if rival.SessionID != first.SessionID || rival.Replayed || !rival.Busy {
		t.Fatalf("busy start = %+v, want %s busy", rival, first.SessionID)
	}

	svc.Stop()
	snap := waitNotBusy(t, svc)
	if snap.Scan.End != scan.EndCancelled {
		t.Fatalf("end = %s, want cancelled", snap.Scan.End)
	}
	if snap.Scan.InputPermitted {
		t.Fatalf("input still permitted after a stop; stop never reopens")
	}

	// After the wrap-up, the same request returns the ended session —
	// a stop never turns a replay into a new start.
	afterStop, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("replay r1 after stop: %v", err)
	}
	if afterStop.SessionID != first.SessionID || !afterStop.Replayed || afterStop.Busy {
		t.Fatalf("replay after stop = %+v, want %s replayed and free", afterStop, first.SessionID)
	}
	records, err := svc.ListRecords()
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records after replay = %+v, want the one stopped session", records)
	}

	// The freed slot accepts a different request and starts a new one.
	next, err := svc.Start(StartRequest{ID: "r2"})
	if err != nil {
		t.Fatalf("start r2 after wrap: %v", err)
	}
	if next.SessionID == first.SessionID || next.Busy || next.Replayed {
		t.Fatalf("start r2 after wrap = %+v, want a fresh session", next)
	}
	svc.Stop()
	waitNotBusy(t, svc)
}

func TestStartInvalidRequests(t *testing.T) {
	paths := newTestPaths(t)
	// No source wired: the M1 production state.
	svc, _ := newTestService(t, paths, nil, func() (Recognizer, error) { return newFakeRecognizer(), nil })
	if _, err := svc.Start(StartRequest{ID: "r1"}); err == nil || !strings.Contains(err.Error(), "no scan source") {
		t.Fatalf("start without a source: err = %v, want the no-source refusal", err)
	}
	if _, err := svc.Start(StartRequest{}); err == nil || !strings.Contains(err.Error(), "request id is empty") {
		t.Fatalf("start without a request id: err = %v, want the empty-id refusal", err)
	}

	// A broken spec is refused before anything is persisted.
	brokenSpec := specOf(newGatedController())
	brokenSpec.Scope = nil
	broken := staticSource{spec: brokenSpec}
	svc2, _ := newTestService(t, newTestPaths(t), broken, func() (Recognizer, error) { return newFakeRecognizer(), nil })
	if _, err := svc2.Start(StartRequest{ID: "r1"}); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("start with a broken spec: err = %v, want the spec refusal", err)
	}
	snap := svc2.Snapshot()
	if snap.SessionID != "" {
		t.Fatalf("refused start left session %s in the slot", snap.SessionID)
	}
	if records, err := svc2.ListRecords(); err != nil || len(records) != 0 {
		t.Fatalf("refused start persisted %v (err %v), want nothing", records, err)
	}
}

// TestQuitDuringFirstModelLoadDiscardsCreatedRecord covers the refusal
// after the record directory already exists: the model load holds the
// start in its preparation window, Quit begins, and the commit then
// refuses the session. The just-created record has no checkpoint, so it
// must be removed instead of appearing in history as unrecoverable.
func TestQuitDuringFirstModelLoadDiscardsCreatedRecord(t *testing.T) {
	paths := newTestPaths(t)
	loading := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	svc, _ := newTestService(t, paths, staticSource{spec: specOf(newGatedController())}, func() (Recognizer, error) {
		once.Do(func() { close(loading) })
		<-release
		return newFakeRecognizer(), nil
	}, func() error { return nil })

	started := make(chan error, 1)
	go func() {
		_, err := svc.Start(StartRequest{ID: "r1"})
		started <- err
	}()
	<-loading
	sessionID := svc.Snapshot().SessionID
	if sessionID == "" {
		t.Fatal("the preparing start has no session id")
	}

	quit := make(chan error, 1)
	go func() { quit <- svc.Quit() }()
	waitFor(t, 10*time.Second, "the service to begin quitting", func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.quitting
	})
	close(release)

	if err := <-started; err == nil || !strings.Contains(err.Error(), "quitting") {
		t.Fatalf("start during quit: err = %v, want the quitting refusal", err)
	}
	if err := <-quit; err != nil {
		t.Fatalf("Quit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Data, "sessions", string(sessionID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused session directory survived: stat err = %v", err)
	}
	if records, err := svc.ListRecords(); err != nil || len(records) != 0 {
		t.Fatalf("records after the refused start = %+v err %v, want none", records, err)
	}
}

// TestStartShowsPreparingWhileRecognizerLoads pins the placeholder
// semantics: acceptance occupies the slot at once and the snapshot shows
// preparing while the slow recognizer factory has not returned yet.
func TestStartShowsPreparingWhileRecognizerLoads(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 1, 0)
	loaded := make(chan struct{})
	var once sync.Once
	var loads atomic.Int32
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) {
		loads.Add(1)
		<-loaded // stand in for the model load
		return newFakeRecognizer(), nil
	})
	if got := loads.Load(); got != 0 {
		t.Fatalf("recognizer factory ran at construction: %d calls", got)
	}

	started := make(chan StartOutcome, 1)
	go func() {
		out, err := svc.Start(StartRequest{ID: "r1"})
		if err != nil {
			t.Errorf("start: %v", err)
		}
		started <- out
	}()
	waitFor(t, 10*time.Second, "the accepted placeholder", func() bool {
		return svc.Snapshot().SessionID != ""
	})
	snap := svc.Snapshot()
	if snap.Busy != true || snap.Scan.Phase != scan.PhasePreparing || snap.Scan.SessionID == "" {
		t.Fatalf("snapshot while preparing = %+v, want busy preparing with the session id", snap)
	}
	// A second request meets the occupied slot.
	rival, err := svc.Start(StartRequest{ID: "r2"})
	if err != nil || !rival.Busy {
		t.Fatalf("start while preparing = %+v err %v, want busy", rival, err)
	}
	once.Do(func() { close(loaded) })
	out := <-started
	if out.SessionID != snap.SessionID {
		t.Fatalf("committed session = %s, want the placeholder %s", out.SessionID, snap.SessionID)
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("recognizer factory calls after the first start = %d, want 1", got)
	}
	waitNotBusy(t, svc)
	// The process-lifetime recognizer is reused, not recreated per session.
	if _, err := svc.Start(StartRequest{ID: "r3"}); err != nil {
		t.Fatalf("second start: %v", err)
	}
	waitNotBusy(t, svc)
	if got := loads.Load(); got != 1 {
		t.Fatalf("recognizer factory calls after the second start = %d, want 1", got)
	}
}

// TestDelivererBatchesAndSavesFinalCheckpoint drives 42 observations
// through the service: batches of 16 produce mid-session generations and
// the wrap-up writes the final one with the termination.
func TestDelivererBatchesAndSavesFinalCheckpoint(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 42, 0)
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	out, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitNotBusy(t, svc)
	if snap.Scan.End != scan.EndCompleted || snap.Scan.Counts.Captured != 42 || snap.Scan.Counts.Produced != 42 {
		t.Fatalf("snapshot = end %s counts %+v, want completed with 42 produced", snap.Scan.End, snap.Scan.Counts)
	}
	if snap.SavedCount != 42 {
		t.Fatalf("saved count = %d, want 42", snap.SavedCount)
	}

	records, err := svc.ListRecords()
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	if len(records) != 1 || records[0].ID != string(out.SessionID) {
		t.Fatalf("records = %+v, want %s", records, out.SessionID)
	}
	// 42 items at batch size 16, two counted changes each (admission and
	// terminal update): 84 changes batch into 5 mid-session generations,
	// plus the final one — the batching is visible in the revision.
	if want := int64(6); records[0].LatestRevision != want {
		t.Fatalf("latest revision = %d, want %d (five batches plus the final save)", records[0].LatestRevision, want)
	}

	rec, err := svc.LoadRecord(string(out.SessionID))
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	sh := rec.Checkpoint.Session
	if len(rec.Checkpoint.Items) != 42 || sh.CapturedCount != 42 {
		t.Fatalf("record has %d items and captured count %d, want 42", len(rec.Checkpoint.Items), sh.CapturedCount)
	}
	if sh.Termination == nil || sh.Termination.Kind != record.TerminationCompleted ||
		sh.Termination.Code != scan.CodeVerifiedEnd || sh.Termination.Phase != record.PhaseCapturing {
		t.Fatalf("termination = %+v, want completed/verifiedEnd/capturing", sh.Termination)
	}
	if sh.EndedAt == nil {
		t.Fatalf("record has no end time")
	}
	for i, item := range rec.Checkpoint.Items {
		if item.Sequence != int64(i+1) || item.Status != record.StatusProduced {
			t.Fatalf("item %d = seq %d status %s, want %d produced", i, item.Sequence, item.Status, i+1)
		}
		if len(item.EvidenceIDs) != 1 || item.EvidenceIDs[0] != evidenceID(scan.Seq(i+1), 0) {
			t.Fatalf("item %d evidence = %v, want its one line crop", i, item.EvidenceIDs)
		}
		if len(item.Observed) == 0 || len(item.Data) == 0 {
			t.Fatalf("item %d has no observed or data payload", i)
		}
	}
}

// TestSaveFailureStopsCollectionAndFinalRetryReconciles injects one
// failing save (the first batch): the kernel stops collection with a
// storage fault, the wrap-up retries, and the final checkpoint accounts
// for every admitted sequence.
func TestSaveFailureStopsCollectionAndFinalRetryReconciles(t *testing.T) {
	paths := newTestPaths(t)
	// The paced source keeps the session capturing while recognition
	// keeps up, so the injected save fault cuts the scan instead of
	// landing in the drain.
	source := devFixtureSource(t, 42, 5*time.Millisecond)
	store := newFlakyStore(t, paths.Data)
	store.failOn = func(call int) bool { return call == 1 }
	svc := newServiceWithStore(t, paths, store, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitNotBusy(t, svc)
	if snap.Scan.End != scan.EndFailed {
		t.Fatalf("end = %s, want failed after the storage fault", snap.Scan.End)
	}
	if !hasFaultCode(snap.Scan, scan.CodeStorageFailure) {
		t.Fatalf("faults = %+v, want a storage failure recorded", snap.Scan.Faults)
	}
	// Every admitted sequence is accounted for: the saved items equal
	// the kernel's captured count.
	records, err := svc.ListRecords()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v err %v, want the one session", records, err)
	}
	rec, err := svc.LoadRecord(records[0].ID)
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if len(rec.Checkpoint.Items) != snap.Scan.Counts.Captured {
		t.Fatalf("record has %d items, kernel captured %d; the reconciliation broke",
			len(rec.Checkpoint.Items), snap.Scan.Counts.Captured)
	}
	if rec.Checkpoint.Session.Termination == nil ||
		rec.Checkpoint.Session.Termination.Kind != record.TerminationFailed ||
		rec.Checkpoint.Session.Termination.Code != scan.CodeStorageFailure {
		t.Fatalf("termination = %+v, want failed/storageFailure", rec.Checkpoint.Session.Termination)
	}
}

// scopeSaveTraversal reports an observed scope after its precheck and
// records whether Collect ran; its Collect would dispatch input, so a
// Prepare fault must leave both counters zero.
type scopeSaveTraversal struct {
	scope    json.RawMessage
	collect  int
	dispatch int
}

func (t *scopeSaveTraversal) Precheck(context.Context, platform.Session) error { return nil }

func (t *scopeSaveTraversal) Collect(ctx context.Context, sess platform.Session, h *scan.ControllerHandle) error {
	t.collect++
	sess.Dispatch(platform.InputOp{Kind: platform.InputClick, Geometry: 1})
	t.dispatch++
	return nil
}

func (t *scopeSaveTraversal) ObservedScope() json.RawMessage { return t.scope }

// TestFirstScopeSaveFailureFailsPrepareAndFinalRetryPersists injects a
// failure of the very first checkpoint — the observed-scope save after the
// traversal precheck. The session must report storageFailure in the
// preparing phase, never open input, and the wrap-up's retry must still
// persist the observed range and the termination.
func TestFirstScopeSaveFailureFailsPrepareAndFinalRetryPersists(t *testing.T) {
	paths := newTestPaths(t)
	trav := &scopeSaveTraversal{scope: json.RawMessage(`{"kind":"zzzInventory","page":"warehouse","coverage":"unknown"}`)}
	sess := platformfake.NewSession()
	port := &platformfake.Port{NewSession: func() *platformfake.Session { return sess }}
	ctrl := &collect.Controller{
		Port: port, Target: platform.TargetSpec{BundleID: "com.example.game"},
		Hotkey:    platform.HotkeySpec{Key: platform.KeyS},
		Traversal: func() collect.Traversal { return trav },
	}
	store := newFlakyStore(t, paths.Data)
	store.failOn = func(call int) bool { return call == 1 }
	svc := newServiceWithStore(t, paths, store, staticSource{spec: specOf(ctrl)},
		func() (Recognizer, error) { return newFakeRecognizer(), nil })

	out, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitNotBusy(t, svc)
	if snap.Scan.End != scan.EndFailed {
		t.Fatalf("end = %s, want failed after the first checkpoint failure", snap.Scan.End)
	}
	if snap.Scan.Trigger == nil || snap.Scan.Trigger.Code != scan.CodeStorageFailure ||
		snap.Scan.Trigger.Phase != scan.PhasePreparing {
		t.Fatalf("trigger = %+v, want storageFailure in preparing", snap.Scan.Trigger)
	}
	if trav.collect != 0 || trav.dispatch != 0 {
		t.Fatalf("collect ran %d times with %d dispatches; input must never open", trav.collect, trav.dispatch)
	}
	if ops := sess.DispatchedOps(); len(ops) != 0 {
		t.Fatalf("the first checkpoint failure dispatched input: %+v", ops)
	}
	// The wrap-up retried the failed save (the second call succeeds): the
	// observed range and the storage termination are durable.
	rec, err := svc.LoadRecord(string(out.SessionID))
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if !jsonEq(rec.Checkpoint.Session.ObservedScope, trav.scope) {
		t.Fatalf("observed scope = %s, want %s", rec.Checkpoint.Session.ObservedScope, trav.scope)
	}
	term := rec.Checkpoint.Session.Termination
	if term == nil || term.Kind != record.TerminationFailed || term.Code != scan.CodeStorageFailure ||
		term.Phase != record.PhasePreparing {
		t.Fatalf("termination = %+v, want failed/storageFailure/preparing", term)
	}
	if rec.Checkpoint.Session.EndedAt == nil {
		t.Fatal("the final retry did not persist the end time")
	}
}

// TestSaveFailureVisibleRetryableKeepsPreviousGeneration fails every
// save after the first batch: the failure is visible in the snapshot,
// the previous generation stands, the slot stays occupied, and a retry
// after healing persists everything.
func TestSaveFailureVisibleRetryableKeepsPreviousGeneration(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 42, 5*time.Millisecond)
	store := newFlakyStore(t, paths.Data)
	store.failOn = func(call int) bool { return call >= 2 }
	svc := newServiceWithStore(t, paths, store, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	// The wrap-up's final save failed: the session ended, but the slot
	// stays occupied and the failure is visible.
	waitFor(t, 30*time.Second, "the ended session with its failed save", func() bool {
		snap := svc.Snapshot()
		return snap.Scan.Phase == scan.PhaseEnded && snap.Busy && snap.SavePending && snap.SaveError != ""
	})
	snap := svc.Snapshot()
	if snap.Scan.End != scan.EndFailed {
		t.Fatalf("end = %s, want failed (the storage fault cut the scan)", snap.Scan.End)
	}
	// The previous valid generation is the last durable state: the items
	// of the first batch — admitted ones in their then-current states —
	// without a termination.
	records, err := svc.ListRecords()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v err %v", records, err)
	}
	rec, err := svc.LoadRecord(records[0].ID)
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if len(rec.Checkpoint.Items) == 0 || len(rec.Checkpoint.Items) >= 42 {
		t.Fatalf("durable state = %d items, want a partial batch", len(rec.Checkpoint.Items))
	}
	if rec.Checkpoint.Session.Termination != nil {
		t.Fatalf("durable termination = %+v, want none", rec.Checkpoint.Session.Termination)
	}
	if len(rec.Checkpoint.Items) != int(rec.Checkpoint.Session.CapturedCount) {
		t.Fatalf("durable captured count %d over %d items; admissions and items must agree",
			rec.Checkpoint.Session.CapturedCount, len(rec.Checkpoint.Items))
	}
	for i, item := range rec.Checkpoint.Items {
		if item.Sequence != int64(i+1) {
			t.Fatalf("durable item %d has sequence %d; sequences must stay 1..n", i, item.Sequence)
		}
		// Recovery turned whatever the crash view left queued or running
		// into interrupted unprocessed; nothing stays mid-flight.
		switch item.Status {
		case record.StatusProduced, record.StatusFailed, record.StatusUnprocessed:
		default:
			t.Fatalf("recovered item %d is %s, want a recovered terminal view", i, item.Status)
		}
	}
	// A new start is refused while the result is unsaved.
	if rival, err := svc.Start(StartRequest{ID: "r2"}); err != nil || !rival.Busy {
		t.Fatalf("start while a save is pending = %+v err %v, want busy", rival, err)
	}

	store.heal()
	if err := svc.RetrySave(); err != nil {
		t.Fatalf("RetrySave: %v", err)
	}
	snap = waitNotBusy(t, svc)
	if snap.SavePending || snap.SaveError != "" || snap.SavedCount != snap.Scan.Counts.Captured {
		t.Fatalf("after retry = %+v, want everything saved and the slot free", snap)
	}
	rec, err = svc.LoadRecord(records[0].ID)
	if err != nil {
		t.Fatalf("LoadRecord after retry: %v", err)
	}
	if len(rec.Checkpoint.Items) != snap.Scan.Counts.Captured || rec.Checkpoint.Session.Termination == nil {
		t.Fatalf("record after retry = %d items termination %+v, want everything with the termination",
			len(rec.Checkpoint.Items), rec.Checkpoint.Session.Termination)
	}
	// With nothing pending, a retry is a no-op and a new start works.
	if err := svc.RetrySave(); err != nil {
		t.Fatalf("idle RetrySave: %v", err)
	}
	if next, err := svc.Start(StartRequest{ID: "r2"}); err != nil || next.Busy {
		t.Fatalf("start after retry = %+v err %v, want a fresh session", next, err)
	}
	svc.Stop()
	waitNotBusy(t, svc)
}

// TestFinalSaveFailuresCountPerWrapUp pins R-09's second notification
// edge: the same wrap-up's first failed save counts 1, its next failed
// retry counts 2, and a successful retry stops the count without erasing
// it.
func TestFinalSaveFailuresCountPerWrapUp(t *testing.T) {
	paths := newTestPaths(t)
	// One observation keeps every batch save away: the wrap-up's final
	// generation is the first and only save attempt.
	source := devFixtureSource(t, 1, 0)
	store := newFlakyStore(t, paths.Data)
	store.failOn = func(int) bool { return true }
	svc := newServiceWithStore(t, paths, store, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 30*time.Second, "the wrap-up's first failed save", func() bool {
		return svc.Snapshot().FinalSaveFailures == 1
	})
	if snap := svc.Snapshot(); snap.SaveError == "" || !snap.SavePending {
		t.Fatalf("snapshot after the failed final save = error %q pending %v, want both visible",
			snap.SaveError, snap.SavePending)
	}
	if err := svc.RetrySave(); err == nil {
		t.Fatal("RetrySave while every save fails = nil, want the failure")
	}
	if snap := svc.Snapshot(); snap.FinalSaveFailures != 2 {
		t.Fatalf("failures after the failed retry = %d, want 2", snap.FinalSaveFailures)
	}
	store.heal()
	if err := svc.RetrySave(); err != nil {
		t.Fatalf("RetrySave after healing: %v", err)
	}
	snap := waitNotBusy(t, svc)
	if snap.SaveError != "" || snap.FinalSaveFailures != 2 {
		t.Fatalf("after the successful retry = save error %q failures %d, want no error and the history 2",
			snap.SaveError, snap.FinalSaveFailures)
	}
}

// TestFinalSaveFailuresIgnoreRetriesBeforeTheSeal pins M-1: a retry the
// user triggers while the session still runs (after a batch save failed)
// is a running-session attempt, not a wrap-up one. Only the failed final
// save counts 1.
func TestFinalSaveFailuresIgnoreRetriesBeforeTheSeal(t *testing.T) {
	store := newFlakyStore(t, t.TempDir())
	store.failOn = func(int) bool { return true }
	const id = "pre-seal-retry"
	if err := store.CreateRecord(id); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	deliverer := newRecordDeliverer(store, record.SessionShell{
		SessionID: id,
		Game:      "zzz",
		Entity:    "driveDisc",
		Client:    record.ClientMacOSCloud,
		Locale:    "zh-CN",
		Scope:     json.RawMessage(`{"kind":"pre-seal-retry"}`),
		StartedAt: nowUTC(),
		Coverage:  record.Coverage{Status: record.CoverageUnknown},
	}, nil)
	// The batch size is reached on the last admission, so the first
	// save fails while the kernel would still be capturing.
	for i := 0; i < checkpointBatchSize; i++ {
		err := deliverer.Admitted(scan.Seq(i+1), "observation")
		if want := i == checkpointBatchSize-1; (err != nil) != want {
			t.Fatalf("admission %d error = %v, want the batched save failure only on the last", i+1, err)
		}
	}
	if st := deliverer.status(); st.err == nil || st.finalFailures != 0 {
		t.Fatalf("status before the seal = %+v, want the running-session failure and no wrap-up count", st)
	}
	// A retry during the running session fails again and must not count.
	if err := deliverer.retry(); err == nil {
		t.Fatal("retry before the seal = nil, want the failure")
	}
	if st := deliverer.status(); st.finalFailures != 0 {
		t.Fatalf("wrap-up failures after a pre-seal retry = %d, want 0", st.finalFailures)
	}
	// The sealed session's final save is the first wrap-up attempt.
	if err := deliverer.finish(scan.Snapshot{End: scan.EndCompleted}); err == nil {
		t.Fatal("finish = nil, want the refusal for the non-terminal items")
	}
	if st := deliverer.status(); st.finalFailures != 1 {
		t.Fatalf("wrap-up failures after the failed final save = %d, want 1", st.finalFailures)
	}
}

// TestStartBlockedOnlyReportsSaveRetryAfterTheWrapUpFails pins L-1: a
// batch save failure while the session still runs leaves the reason at
// occupied; only the wrap-up's recorded final failure reports saveRetry.
func TestStartBlockedOnlyReportsSaveRetryAfterTheWrapUpFails(t *testing.T) {
	store := newFlakyStore(t, t.TempDir())
	store.failOn = func(int) bool { return true }
	const id = "pre-wrap-up-failure"
	if err := store.CreateRecord(id); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	deliverer := newRecordDeliverer(store, record.SessionShell{
		SessionID: id,
		Game:      "zzz",
		Entity:    "driveDisc",
		Client:    record.ClientMacOSCloud,
		Locale:    "zh-CN",
		Scope:     json.RawMessage(`{"kind":"pre-wrap-up-failure"}`),
		StartedAt: nowUTC(),
		Coverage:  record.Coverage{Status: record.CoverageUnknown},
	}, nil)
	for i := 0; i < checkpointBatchSize; i++ {
		err := deliverer.Admitted(scan.Seq(i+1), "observation")
		if i < checkpointBatchSize-1 && err != nil {
			t.Fatalf("admission %d: %v", i+1, err)
		}
	}
	svc := &Service{active: &activeSession{id: scan.ID(id), deliverer: deliverer}}
	if got := svc.Snapshot().StartBlocked; got != StartBlockedOccupied {
		t.Fatalf("StartBlocked before the wrap-up failure = %q, want %q", got, StartBlockedOccupied)
	}
	// What wrapUp records after its failed final save is the retry
	// reason; the wrap-up also counts the attempt.
	err := deliverer.finish(scan.Snapshot{End: scan.EndCompleted})
	if err == nil {
		t.Fatal("finish = nil, want the refusal for the non-terminal items")
	}
	svc.mu.Lock()
	svc.active.saveErr = err
	svc.mu.Unlock()
	snap := svc.Snapshot()
	if snap.StartBlocked != StartBlockedSaveRetry {
		t.Fatalf("StartBlocked after the wrap-up failure = %q, want %q", snap.StartBlocked, StartBlockedSaveRetry)
	}
	if snap.FinalSaveFailures != 1 {
		t.Fatalf("wrap-up failures = %d, want 1", snap.FinalSaveFailures)
	}
}

// TestBeginUpdateInstallRefusedDuringFinalSave holds the wrap-up at its
// final checkpoint: the session still occupies the slot while the save
// runs, so the install must wait for that save exactly as it waits for a
// running scan.
func TestBeginUpdateInstallRefusedDuringFinalSave(t *testing.T) {
	paths := newTestPaths(t)
	gate := newAdmitThenGateController()
	store := newGatedSaveStore(t, paths.Data)
	t.Cleanup(store.releaseSave)
	svc := newServiceWithStore(t, paths, store, staticSource{spec: specOf(gate)},
		func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 30*time.Second, "the admitted observation", func() bool {
		return svc.Snapshot().Scan.Counts.Captured == 1
	})
	close(gate.gate)
	select {
	case <-store.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the final save did not start")
	}
	if err := svc.BeginUpdateInstall(); err == nil {
		t.Fatal("the install began while the final save was running")
	}
	store.releaseSave()
	waitNotBusy(t, svc)
	if err := svc.BeginUpdateInstall(); err != nil {
		t.Fatalf("begin the install after the final save: %v", err)
	}
	svc.EndUpdateInstall()
}

// gatedSaveStore blocks the first checkpoint save, so a test can hold a
// session in its finalization at the save. It releases exactly once, and
// the cleanup release keeps an early failure from hanging the test.
type gatedSaveStore struct {
	recordStore
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
}

func newGatedSaveStore(t *testing.T, root string) *gatedSaveStore {
	t.Helper()
	store, err := record.Open(root)
	if err != nil {
		t.Fatalf("record.Open: %v", err)
	}
	return &gatedSaveStore{
		recordStore: store,
		entered:     make(chan struct{}),
		release:     make(chan struct{}),
	}
}

func (s *gatedSaveStore) SaveCheckpoint(recordID string, cp record.Checkpoint) (int64, error) {
	s.enterOnce.Do(func() {
		close(s.entered)
		<-s.release
	})
	return s.recordStore.SaveCheckpoint(recordID, cp)
}

func (s *gatedSaveStore) releaseSave() { s.releaseOnce.Do(func() { close(s.release) }) }

// TestBeginUpdateInstallRefusedWhileSaveRetryPending covers the other
// half of the wrap-up contention: a failed final save keeps the slot
// occupied until a retry persists it, so the install waits for the retry
// and is admitted only after that save succeeds.
func TestBeginUpdateInstallRefusedWhileSaveRetryPending(t *testing.T) {
	paths := newTestPaths(t)
	gate := newAdmitThenGateController()
	store := newFlakyStore(t, paths.Data)
	store.failOn = func(int) bool { return true }
	svc := newServiceWithStore(t, paths, store, staticSource{spec: specOf(gate)},
		func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 30*time.Second, "the admitted observation", func() bool {
		return svc.Snapshot().Scan.Counts.Captured == 1
	})
	close(gate.gate)
	waitFor(t, 30*time.Second, "the failed final save", func() bool {
		return svc.Snapshot().FinalSaveFailures == 1
	})
	if err := svc.BeginUpdateInstall(); err == nil {
		t.Fatal("the install began while a save retry was pending")
	}
	store.heal()
	if err := svc.RetrySave(); err != nil {
		t.Fatalf("retry the final save: %v", err)
	}
	waitNotBusy(t, svc)
	if err := svc.BeginUpdateInstall(); err != nil {
		t.Fatalf("begin the install after the retry settled: %v", err)
	}
	svc.EndUpdateInstall()
}

// TestStartRefusedWhileInstallingUpdate pins M-2: the snapshot reason and
// the start refusal agree, and releasing the install restores starts.
func TestStartRefusedWhileInstallingUpdate(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 1, 0)
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if err := svc.BeginUpdateInstall(); err != nil {
		t.Fatalf("begin the install: %v", err)
	}
	if _, err := svc.Start(StartRequest{ID: "r1"}); err == nil || !strings.Contains(err.Error(), "update install") {
		t.Fatalf("start while installing = %v, want the update-install refusal", err)
	}
	if snap := svc.Snapshot(); snap.SessionID != "" || snap.Busy || snap.StartBlocked != StartBlockedUpdateInstall {
		t.Fatalf("snapshot after the refused start = %+v, want no placeholder and the install reason", snap)
	}
	if records, err := svc.ListRecords(); err != nil || len(records) != 0 {
		t.Fatalf("records after the refused start = %+v err %v, want none", records, err)
	}
	svc.EndUpdateInstall()
	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start after the install ended: %v", err)
	}
	waitNotBusy(t, svc)
}

// TestBeginUpdateInstallRefusedWhileStartPrepares pins the other side of
// the shared admission boundary: an accepted start holds the slot from
// its placeholder on, and an install that reaches the service before the
// UI saw that session is refused rather than running beside it. Once the
// session settles, the install is admitted and refuses starts itself.
func TestBeginUpdateInstallRefusedWhileStartPrepares(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 1, 0)
	loaded := make(chan struct{})
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) {
		<-loaded // stand in for the model load
		return newFakeRecognizer(), nil
	})
	type result struct {
		out StartOutcome
		err error
	}
	started := make(chan result, 1)
	go func() {
		out, err := svc.Start(StartRequest{ID: "r1"})
		started <- result{out: out, err: err}
	}()
	waitFor(t, 10*time.Second, "the accepted placeholder", func() bool {
		return svc.Snapshot().SessionID != ""
	})
	if err := svc.BeginUpdateInstall(); err == nil {
		t.Fatal("the install began beside an accepted scan")
	}
	if snap := svc.Snapshot(); !snap.Busy || snap.StartBlocked != StartBlockedOccupied {
		t.Fatalf("placeholder snapshot = %+v, want busy and still occupied", snap)
	}
	close(loaded)
	res := <-started
	if res.err != nil {
		t.Fatalf("start: %v", res.err)
	}
	// The session ends and saves; only now may the install begin.
	svc.Stop()
	waitNotBusy(t, svc)
	if err := svc.BeginUpdateInstall(); err != nil {
		t.Fatalf("begin the install after the session settled: %v", err)
	}
	if _, err := svc.Start(StartRequest{ID: "r2"}); err == nil || !strings.Contains(err.Error(), "update install") {
		t.Fatalf("start during the admitted install = %v, want the update-install refusal", err)
	}
	svc.EndUpdateInstall()
	if _, err := svc.Start(StartRequest{ID: "r2"}); err != nil {
		t.Fatalf("start after the install ended: %v", err)
	}
	waitNotBusy(t, svc)
}

// TestStartCommittedAfterExitNeverOpensInput pins the admission gate: a
// start parked before its record exists must not begin controller work
// when the explicit exit closes admission and the final commit then
// refuses the session. The producer's Prepare runs only after the kernel
// is attached; a refusal cancels it while the gate is still shut.
func TestStartCommittedAfterExitNeverOpensInput(t *testing.T) {
	paths := newTestPaths(t)
	setScanLockBase(t, t.TempDir())
	store := newBlockingCreateStore(t, paths.Data)
	dataLock, err := AcquireDataRootLock(paths.Data)
	if err != nil {
		t.Fatalf("acquire data-root lock: %v", err)
	}
	controller := &admissionRecordingController{}
	svc, err := NewService(Config{
		Paths:         paths,
		DataLock:      dataLock,
		Source:        staticSource{spec: specOf(controller)},
		Store:         store,
		NewRecognizer: func() (Recognizer, error) { return newFakeRecognizer(), nil },
	})
	if err != nil {
		dataLock.Close()
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() {
		// Release the store first: a failure before it could otherwise
		// leave Quit waiting on a start blocked inside CreateRecord.
		store.releaseCreate()
		_ = svc.Quit()
		_ = dataLock.Close()
	})

	started := make(chan error, 1)
	go func() {
		_, err := svc.Start(StartRequest{ID: "gate"})
		started <- err
	}()
	select {
	case <-store.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the start did not reach record creation")
	}

	// The exit closes admission while the start is parked before its
	// kernel exists; releasing the record creation lets the start reach
	// its final commit check.
	svc.PrepareExplicitExit()
	store.releaseCreate()
	select {
	case err := <-started:
		if err == nil || !strings.Contains(err.Error(), "quitting") {
			t.Fatalf("start after the exit = %v, want the quitting refusal", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the refused start did not return")
	}

	if prepared := controller.prepared.Load(); prepared != 0 {
		t.Fatalf("the refused start ran controller Prepare %d times", prepared)
	}
	if collected := controller.collected.Load(); collected != 0 {
		t.Fatalf("the refused start ran controller Collect %d times", collected)
	}
	if controller.inputSeen.Load() {
		t.Fatal("the refused start observed input permission")
	}
	if snap := svc.Snapshot(); snap.SessionID != "" || snap.Busy || snap.Scan.InputOpened || snap.Scan.InputPermitted {
		t.Fatalf("the refused start left a session with input: %+v", snap)
	}
	records, err := svc.ListRecords()
	if err != nil || len(records) != 0 {
		t.Fatalf("records after the refused start = %+v err %v, want none", records, err)
	}
	scanLock, err := dataLock.AcquireScanLock()
	if err != nil {
		t.Fatalf("the refused start kept the scan occupancy: %v", err)
	}
	if err := scanLock.Close(); err != nil {
		t.Fatalf("release the reacquired scan occupancy: %v", err)
	}
	if err := svc.Quit(); err != nil {
		t.Fatalf("quit after the refused start: %v", err)
	}
}

// blockingCreateStore holds the first record creation, the window in
// which a start has been accepted but its kernel does not exist yet.
type blockingCreateStore struct {
	recordStore
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
}

func newBlockingCreateStore(t *testing.T, root string) *blockingCreateStore {
	t.Helper()
	store, err := record.Open(root)
	if err != nil {
		t.Fatalf("record.Open: %v", err)
	}
	return &blockingCreateStore{
		recordStore: store,
		entered:     make(chan struct{}),
		release:     make(chan struct{}),
	}
}

func (s *blockingCreateStore) CreateRecord(id string) error {
	s.enterOnce.Do(func() {
		close(s.entered)
		<-s.release
	})
	return s.recordStore.CreateRecord(id)
}

func (s *blockingCreateStore) releaseCreate() { s.releaseOnce.Do(func() { close(s.release) }) }

// admissionRecordingController records whether the producer ever started
// and whether it ever saw input permission.
type admissionRecordingController struct {
	prepared  atomic.Int32
	collected atomic.Int32
	inputSeen atomic.Bool
}

func (c *admissionRecordingController) Prepare(context.Context, *scan.ControllerHandle) error {
	c.prepared.Add(1)
	return nil
}

func (c *admissionRecordingController) Collect(ctx context.Context, h *scan.ControllerHandle) error {
	c.collected.Add(1)
	if h.InputPermitted() {
		c.inputSeen.Store(true)
	}
	return ctx.Err()
}

// TestPrepareExplicitExitStopsInputBeforeQuit covers the service half of
// the explicit exit's ordering: the UI closes admission before waiting for
// update or export work, so the scan must stop input at once and no new
// start may be admitted while the wrap-up is still pending.
func TestPrepareExplicitExitStopsInputBeforeQuit(t *testing.T) {
	paths := newTestPaths(t)
	gate := newGatedController()
	svc, _ := newTestService(t, paths, staticSource{spec: specOf(gate)},
		func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 10*time.Second, "the capturing session", func() bool {
		snap := svc.Snapshot()
		return snap.Scan.Phase == scan.PhaseCapturing && snap.Scan.InputPermitted
	})

	svc.PrepareExplicitExit()
	waitFor(t, 10*time.Second, "the stopped input and closed admission", func() bool {
		snap := svc.Snapshot()
		return !snap.Scan.InputPermitted && snap.StartBlocked == StartBlockedQuitting
	})
	if _, err := svc.Start(StartRequest{ID: "r2"}); err == nil || !strings.Contains(err.Error(), "quitting") {
		t.Fatalf("start after the exit preparation = %v, want the quitting refusal", err)
	}
	if err := svc.Quit(); err != nil {
		t.Fatalf("quit after the exit preparation: %v", err)
	}
}

// TestStartBlockedNamesTheServiceBlock pins R-14's service half: an
// occupied slot explains itself as occupied or waiting for a retry, and
// an explicit exit reports quitting.
func TestStartBlockedNamesTheServiceBlock(t *testing.T) {
	paths := newTestPaths(t)
	// The gated controller holds the session open deterministically, and
	// a one-observation session makes the wrap-up's save its first save.
	gate := newAdmitThenGateController()
	store := newFlakyStore(t, paths.Data)
	store.failOn = func(int) bool { return true }
	svc := newServiceWithStore(t, paths, store, staticSource{spec: specOf(gate)},
		func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if got := svc.Snapshot().StartBlocked; got != StartBlockedNone {
		t.Fatalf("idle StartBlocked = %q, want none", got)
	}
	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 30*time.Second, "the admitted observation", func() bool {
		return svc.Snapshot().Scan.Counts.Captured == 1
	})
	if got := svc.Snapshot().StartBlocked; got != StartBlockedOccupied {
		t.Fatalf("StartBlocked while the session runs = %q, want %q", got, StartBlockedOccupied)
	}
	svc.Stop()
	waitFor(t, 30*time.Second, "the failed final save", func() bool {
		return svc.Snapshot().FinalSaveFailures == 1
	})
	if got := svc.Snapshot().StartBlocked; got != StartBlockedSaveRetry {
		t.Fatalf("StartBlocked with a failed save = %q, want %q", got, StartBlockedSaveRetry)
	}
	// An explicit exit that cannot finish leaves the process quitting:
	// every later start is refused, so that is the reason to report.
	if err := svc.Quit(); err == nil {
		t.Fatal("Quit after a failed save = nil, want the refusal")
	}
	if got := svc.Snapshot().StartBlocked; got != StartBlockedQuitting {
		t.Fatalf("StartBlocked after the refused quit = %q, want %q", got, StartBlockedQuitting)
	}
}

// TestUpdateInstallingBlocksStarts pins R-14's update-install reason: the
// update flow takes the install admission, the snapshot explains the
// block, and only a change bumps the revision.
func TestUpdateInstallingBlocksStarts(t *testing.T) {
	paths := newTestPaths(t)
	svc, _ := newTestService(t, paths, nil, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	before := svc.Snapshot().Revision
	if err := svc.BeginUpdateInstall(); err != nil {
		t.Fatalf("begin the install: %v", err)
	}
	snap := svc.Snapshot()
	if snap.StartBlocked != StartBlockedUpdateInstall {
		t.Fatalf("StartBlocked while installing = %q, want %q", snap.StartBlocked, StartBlockedUpdateInstall)
	}
	if snap.Revision == before {
		t.Fatal("beginning the install did not bump the revision")
	}
	if err := svc.BeginUpdateInstall(); err != nil {
		t.Fatalf("repeat the install admission: %v", err)
	}
	if again := svc.Snapshot(); again.Revision != snap.Revision {
		t.Fatalf("a repeated install admission bumped the revision from %d to %d", snap.Revision, again.Revision)
	}
	svc.EndUpdateInstall()
	if got := svc.Snapshot().StartBlocked; got != StartBlockedNone {
		t.Fatalf("StartBlocked after the install ended = %q, want none", got)
	}
}

// TestEvidenceFailureAtAdmissionCutsScanKeepsItem injects one failing
// evidence write at admission: the scan cuts with a storage fault, the
// admitted observation still counts, and the record keeps the item with
// the evidence that survived — unprocessed, because the stop terminated
// its recognition before a result existed.
func TestEvidenceFailureAtAdmissionCutsScanKeepsItem(t *testing.T) {
	t.Run("synchronous", func(t *testing.T) {
		testEvidenceFailureAtAdmission(t, storageconfig.Config{})
	})
	t.Run("pipelined", func(t *testing.T) {
		testEvidenceFailureAtAdmission(t, storageconfig.WindowsSettings())
	})
}

func testEvidenceFailureAtAdmission(t *testing.T, storage storageconfig.Config) {
	t.Helper()
	paths := newTestPaths(t)
	// One admitted observation, then the controller holds the session
	// open: the evidence failure of that one admission lands squarely in
	// the capturing phase and cuts the scan.
	gate := newAdmitThenGateController()
	store := newFlakyStore(t, paths.Data)
	store.failEvidence = func(call int) bool { return call == 1 }
	svc := newServiceWithStore(t, paths, store, staticSource{spec: specOf(gate)}, func() (Recognizer, error) { return newFakeRecognizer(), nil })
	svc.cfg.Storage = storage

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitNotBusy(t, svc)
	if snap.Scan.End != scan.EndFailed || !hasFaultCode(snap.Scan, scan.CodeStorageFailure) {
		t.Fatalf("snapshot = end %s faults %+v, want failed with the storage fault", snap.Scan.End, snap.Scan.Faults)
	}
	if snap.Scan.Counts.Captured != 1 || snap.Scan.Counts.Unprocessed != 1 {
		t.Fatalf("counts = %+v, want the one admitted observation as unprocessed", snap.Scan.Counts)
	}
	records, err := svc.ListRecords()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v err %v", records, err)
	}
	rec, err := svc.LoadRecord(records[0].ID)
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if len(rec.Checkpoint.Items) != 1 {
		t.Fatalf("record has %d items, want the admitted observation", len(rec.Checkpoint.Items))
	}
	first := rec.Checkpoint.Items[0]
	if first.Status != record.StatusUnprocessed || first.Reason != record.ReasonInterrupted {
		t.Fatalf("first item = %s/%s, want unprocessed interrupted by the fault", first.Status, first.Reason)
	}
	// The failed line is absent, the rest of the observation's evidence
	// survived.
	if len(first.EvidenceIDs) != 0 {
		t.Fatalf("evidence ids = %v; with one line and its write failing, none is referenced", first.EvidenceIDs)
	}
}

// TestCrashedSessionKeepsAdmittedObservations simulates a crash while
// observations are admitted but not all terminal: the recognizer
// completes the first tasks and then blocks, the pipeline's capacity
// caps the admissions, a batch checkpoint exists with admitted items in
// non-terminal states — and then the process "dies": no finish, no more
// writes. Reopening from the disk alone must keep every admitted
// observation and its sequence, marking what was still queued or
// running as interrupted unprocessed.
func TestCrashedSessionKeepsAdmittedObservations(t *testing.T) {
	paths := newTestPaths(t)
	setScanLockBase(t, t.TempDir())
	store, err := record.Open(paths.Data)
	if err != nil {
		t.Fatalf("record.Open: %v", err)
	}
	id := "crash-sim"
	if err := store.CreateRecord(id); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	shell := record.SessionShell{
		SessionID: id,
		Game:      "zzz",
		Entity:    "driveDisc",
		Client:    record.ClientWindowsLocal,
		Locale:    "zh-CN",
		Scope:     []byte(`{"kind":"test"}`),
		StartedAt: nowUTC(),
		Coverage:  record.Coverage{Status: record.CoverageUnknown},
	}
	deliverer := newRecordDeliverer(store, shell, nil)
	gate := make(chan struct{})
	recognizer := newStallingRecognizer(12, 5*time.Millisecond, gate)
	const completed = 12
	const capacity = scanPipelineCapacity
	session, err := scan.Start(scan.Config{
		ID:         scan.ID(id),
		Capacity:   capacity,
		Controller: admitNController(completed + capacity + 20),
		Recognizer: recognizer,
		Deliverer:  deliverer,
		OnAdmit:    deliverer.Admitted,
	})
	if err != nil {
		t.Fatalf("scan.Start: %v", err)
	}
	t.Cleanup(func() {
		close(gate)
		session.Cancel()
		<-session.Done()
	})
	// The stalling recognizer holds one slot and stops completing; the
	// producer keeps the pipeline full, so admissions settle at
	// completed + capacity and no further checkpoint is written.
	wantCaptured := completed + capacity
	waitFor(t, 30*time.Second, "the stalled admissions", func() bool {
		snap := session.Snapshot()
		return snap.Counts.Captured == wantCaptured && deliverer.status().saved >= 1
	})

	// The crash: nothing below runs — no finish, no wrap-up. A fresh
	// store on the same root reads what the last checkpoint holds.
	reopened, err := record.Open(paths.Data)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	rec, err := reopened.Load(id)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	items := rec.Checkpoint.Items
	if len(items) == 0 || len(items) >= wantCaptured {
		t.Fatalf("recovered %d items, want a partial batch of the %d admitted", len(items), wantCaptured)
	}
	if int(rec.Checkpoint.Session.CapturedCount) != len(items) {
		t.Fatalf("recovered captured count %d over %d items; admissions and items must agree",
			rec.Checkpoint.Session.CapturedCount, len(items))
	}
	for i, item := range items {
		if item.Sequence != int64(i+1) {
			t.Fatalf("recovered item %d has sequence %d; sequences must stay 1..n", i, item.Sequence)
		}
	}
	if len(rec.Interrupted) == 0 {
		t.Fatalf("no interrupted items; the crash left admissions queued or running in the checkpoint")
	}
	for _, item := range items {
		switch item.Status {
		case record.StatusProduced:
			// Terminal outcomes survive exactly as saved.
		case record.StatusUnprocessed:
			if item.Reason != record.ReasonInterrupted {
				t.Fatalf("recovered item %d = %s/%s, want interrupted", item.Sequence, item.Status, item.Reason)
			}
		default:
			t.Fatalf("recovered item %d is %s; recovery must leave no mid-flight state", item.Sequence, item.Status)
		}
	}
	// The interruption mark: the shell has no termination, so the record
	// reads as a session that never finished; coverage stays unknown and
	// is never upgraded.
	if rec.Checkpoint.Session.Termination != nil {
		t.Fatalf("recovered termination %+v, want none (the interruption mark)", rec.Checkpoint.Session.Termination)
	}
	if rec.Checkpoint.Session.Coverage.Status != record.CoverageUnknown || rec.CoverageDowngraded {
		t.Fatalf("coverage = %q downgraded %v, want unknown untouched",
			rec.Checkpoint.Session.Coverage.Status, rec.CoverageDowngraded)
	}
	infos, err := reopened.ListRecords()
	if err != nil || len(infos) != 1 || infos[0].ID != id || infos[0].LatestRevision < 1 {
		t.Fatalf("listing = %+v err %v, want the interrupted record with a saved generation", infos, err)
	}
}

// countStatus counts the items in one status.
func countStatus(items []record.ItemRecord, status record.Status) int {
	n := 0
	for _, item := range items {
		if item.Status == status {
			n++
		}
	}
	return n
}

// newStallingRecognizer builds a recognizer that completes the first
// complete tasks after delay each and then blocks until the gate closes
// or the context ends — a recognition pipeline that stalls mid-session.
func newStallingRecognizer(complete int, delay time.Duration, gate <-chan struct{}) Recognizer {
	var mu sync.Mutex
	done := 0
	return &scriptedRecognizer{recognize: func(ctx context.Context, task scan.Task, submit scan.Submit) error {
		mu.Lock()
		done++
		count := done
		mu.Unlock()
		if count > complete {
			select {
			case <-gate:
				return submit(task.SessionID, task.Seq, scan.Recognition{Result: task.Observation})
			case <-ctx.Done():
				return nil // terminated; the entry ends unprocessed
			}
		}
		select {
		case <-time.After(delay):
			return submit(task.SessionID, task.Seq, scan.Recognition{Result: task.Observation})
		case <-ctx.Done():
			return nil
		}
	}}
}

// TestQuitStopsSessionThenClosesRecognizerThenReleasesOccupancy checks
// the explicit-exit order: the recognizer closes only after the session
// ended (with no recognition in flight), the data-root occupancy frees
// only after the teardown, and repeated quits join the same sequence.
func TestQuitStopsSessionThenClosesRecognizerThenReleasesOccupancy(t *testing.T) {
	paths := newTestPaths(t)
	gate := newGatedController()
	source := staticSource{spec: specOf(gate)}
	rec := &recordingRecognizer{delegate: newFakeRecognizer()}
	shutdownCalls := 0
	svc, dataLock := newTestService(t, paths, source, func() (Recognizer, error) { return rec, nil }, func() error {
		shutdownCalls++
		if rec.closeCount != 1 {
			t.Errorf("OCR shutdown ran before the recognizer closed: close count %d", rec.closeCount)
		}
		if other, err := AcquireDataRootLock(paths.Data); err == nil {
			other.Close()
			t.Error("data-root occupancy released before the OCR shutdown")
		} else if !errors.Is(err, ErrLockHeld) {
			t.Errorf("probe data-root lock during OCR shutdown: %v", err)
		}
		return nil
	})
	rec.wire(svc)

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 10*time.Second, "the capturing phase", func() bool {
		return svc.Snapshot().Scan.Phase == scan.PhaseCapturing
	})
	if _, err := dataLock.AcquireScanLock(); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("scan occupancy during the session: err = %v, want ErrLockHeld", err)
	}

	quitErr := make(chan error, 1)
	go func() { quitErr <- svc.Quit() }()
	waitFor(t, 30*time.Second, "the quit to finish", func() bool {
		return len(quitErr) > 0 // peek, do not consume the result
	})
	if err := <-quitErr; err != nil {
		t.Fatalf("Quit: %v", err)
	}

	snap := svc.Snapshot()
	if snap.Scan.Phase != scan.PhaseEnded || snap.Busy {
		t.Fatalf("snapshot after quit = phase %s busy %v, want ended and free", snap.Scan.Phase, snap.Busy)
	}
	if rec.closeCount != 1 {
		t.Fatalf("recognizer closed %d times, want exactly once", rec.closeCount)
	}
	if rec.inFlightAtCls != 0 {
		t.Fatalf("recognizer closed with %d calls in flight; the session must end first", rec.inFlightAtCls)
	}
	if rec.phaseAtClose != string(scan.PhaseEnded) {
		t.Fatalf("session phase at recognizer close = %q, want %q", rec.phaseAtClose, scan.PhaseEnded)
	}
	if shutdownCalls != 1 {
		t.Fatalf("OCR shutdown calls = %d, want exactly once", shutdownCalls)
	}
	// The data-root occupancy freed with the teardown: this process can
	// take the same root again.
	taken, err := AcquireDataRootLock(paths.Data)
	if err != nil {
		t.Fatalf("data-root occupancy after quit: %v", err)
	}
	taken.Close()

	// A repeated quit returns the same outcome without redoing work.
	if err := svc.Quit(); err != nil {
		t.Fatalf("second Quit: %v", err)
	}
	if rec.closeCount != 1 {
		t.Fatalf("recognizer closed %d times after a repeated quit, want 1", rec.closeCount)
	}
	if shutdownCalls != 1 {
		t.Fatalf("OCR shutdown calls after a repeated quit = %d, want 1", shutdownCalls)
	}
	// Starts are refused once the service is quitting.
	if _, err := svc.Start(StartRequest{ID: "r2"}); err == nil || !strings.Contains(err.Error(), "quitting") {
		t.Fatalf("start after quit: err = %v, want the quitting refusal", err)
	}
}

// TestQuitCleanupFailureKeepsDataRootOccupied pins the explicit-exit rule
// for a failed teardown: when closing the recognizer or shutting the OCR
// environment fails, the data-root occupancy stays held. The failed exit
// leaves the process able to view and save results, so releasing the root
// would let another process take it and write concurrently. The occupancy
// then releases only at process exit — the entry point's deferred Close,
// or the OS after the process is gone.
func TestQuitCleanupFailureKeepsDataRootOccupied(t *testing.T) {
	for _, tc := range []struct {
		name     string
		closeErr error
		shutdown func() error
		wantErr  string
	}{
		{
			name:     "recognizer close",
			closeErr: errors.New("injected recognizer close failure"),
			wantErr:  "close recognizer",
		},
		{
			name: "OCR shutdown",
			shutdown: func() error {
				return errors.New("injected OCR shutdown failure")
			},
			wantErr: "shut down the OCR environment",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := newTestPaths(t)
			rec := &recordingRecognizer{delegate: newFakeRecognizer(), closeErr: tc.closeErr}
			shutdownCalls := 0
			shutdown := func() error {
				shutdownCalls++
				if tc.shutdown != nil {
					return tc.shutdown()
				}
				return nil
			}
			svc, dataLock := newTestService(t, paths,
				devFixtureSource(t, 1, 0),
				func() (Recognizer, error) { return rec, nil },
				shutdown)
			if _, err := svc.Start(StartRequest{ID: "cleanup-failure"}); err != nil {
				t.Fatalf("start: %v", err)
			}
			snap := waitNotBusy(t, svc)

			first := svc.Quit()
			if first == nil || !strings.Contains(first.Error(), tc.wantErr) {
				t.Fatalf("Quit = %v, want the %s failure", first, tc.wantErr)
			}
			// Another process cannot take the root while this process may
			// still write below it.
			if _, err := AcquireDataRootLock(paths.Data); !errors.Is(err, ErrLockHeld) {
				t.Fatalf("data-root occupancy after a failed teardown: %v, want ErrLockHeld", err)
			}
			// The failure dialog invites the user to keep viewing results;
			// saving a revision still writes under the held root.
			if _, err := svc.SaveItemRevision(string(snap.SessionID), 1, 0, ItemRevisionEdit{Data: reviewData()}); err != nil {
				t.Fatalf("save revision after a failed teardown: %v", err)
			}
			// A new start is refused as well. The kept occupancy means the
			// released-guard of AcquireScanLock cannot refuse it here, so
			// the quitting state is what keeps a scan from beginning after
			// the failed exit.
			if _, err := svc.Start(StartRequest{ID: "after-failed-teardown"}); err == nil || !strings.Contains(err.Error(), "quitting") {
				t.Fatalf("start after a failed teardown = %v, want the quitting refusal", err)
			}
			// A repeated Quit returns the same cached outcome without
			// re-running the teardown.
			second := svc.Quit()
			if second == nil || second.Error() != first.Error() {
				t.Fatalf("repeated Quit = %v, want the cached %v", second, first)
			}
			if rec.closeCount != 1 || shutdownCalls != 1 {
				t.Fatalf("teardown re-ran: recognizer closed %d times, OCR shutdown %d times",
					rec.closeCount, shutdownCalls)
			}
			// The entry point's deferred close is the process-exit release;
			// the root becomes acquirable once it runs.
			if err := dataLock.Close(); err != nil {
				t.Fatalf("release the data-root occupancy at exit: %v", err)
			}
			taken, err := AcquireDataRootLock(paths.Data)
			if err != nil {
				t.Fatalf("data root after the exit release: %v", err)
			}
			taken.Close()
		})
	}
}

// TestScanLockReleasedAfterSessionEnd pins the scan occupancy's
// lifetime: held from the accepted start, released when the session
// wraps up — not at process exit.
func TestScanLockReleasedAfterSessionEnd(t *testing.T) {
	paths := newTestPaths(t)
	gate := newGatedController()
	svc, dataLock := newTestService(t, paths, staticSource{spec: specOf(gate)}, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	if _, err := svc.Start(StartRequest{ID: "r1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 10*time.Second, "the capturing phase", func() bool {
		return svc.Snapshot().Scan.Phase == scan.PhaseCapturing
	})
	if _, err := dataLock.AcquireScanLock(); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("scan occupancy during the session: err = %v, want ErrLockHeld", err)
	}
	svc.Stop()
	waitNotBusy(t, svc)
	scanLock, err := dataLock.AcquireScanLock()
	if err != nil {
		t.Fatalf("scan occupancy after the wrap-up: %v (it must release with the session)", err)
	}
	scanLock.Close()
}

func TestSnapshotAndSubscriptionForwarding(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 2, 0)
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })

	sub := svc.Subscribe()
	if sub.Initial.SessionID != "" || sub.Initial.Scan.Phase != "" {
		t.Fatalf("initial snapshot = %+v, want the idle service", sub.Initial)
	}
	rev := sub.Initial.Revision

	out, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	// At least one notification arrives for the session, carrying its
	// identity and a revision above the idle one.
	gotSession, gotRev := false, false
	for deadline := time.Now().Add(10 * time.Second); !gotSession || !gotRev; {
		select {
		case n := <-sub.Changes:
			if n.SessionID == out.SessionID {
				gotSession = true
			}
			if n.Revision > rev {
				gotRev = true
			}
		case <-time.After(time.Until(deadline)):
			t.Fatalf("notification forwarding: session %v revision %v after %v", gotSession, gotRev, time.Since(deadline.Add(-10*time.Second)))
		}
	}
	snap := waitNotBusy(t, svc)
	if snap.Revision <= rev {
		t.Fatalf("revision %d after the session, want it above %d", snap.Revision, rev)
	}
	if snap.SessionID != out.SessionID || snap.Scan.Phase != scan.PhaseEnded {
		t.Fatalf("snapshot = %s %s, want the ended session", snap.SessionID, snap.Scan.Phase)
	}
	sub.Close()
	sub.Close() // idempotent

	// A second session's notifications reach a fresh subscription too.
	sub2 := svc.Subscribe()
	if _, err := svc.Start(StartRequest{ID: "r2"}); err != nil {
		t.Fatalf("start r2: %v", err)
	}
	select {
	case n := <-sub2.Changes:
		if n.SessionID == "" {
			t.Fatalf("notification without a session id: %+v", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no notification for the second session")
	}
	sub2.Close()
	svc.Stop()
	waitNotBusy(t, svc)
}

// TestRestartDoesNotReplayStartRequest proves the request identifiers
// live in memory only: a restarted service on the same data root starts
// a new session for the same request id.
func TestRestartDoesNotReplayStartRequest(t *testing.T) {
	paths := newTestPaths(t)
	source := devFixtureSource(t, 1, 0)
	svc, _ := newTestService(t, paths, source, func() (Recognizer, error) { return newFakeRecognizer(), nil })
	first, err := svc.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitNotBusy(t, svc)
	if err := svc.Quit(); err != nil {
		t.Fatalf("quit: %v", err)
	}

	// The restarted process: a fresh data-root occupancy and service on
	// the same root — the quit released it.
	dataLock2, err := AcquireDataRootLock(paths.Data)
	if err != nil {
		t.Fatalf("reacquire data root after quit: %v", err)
	}
	defer dataLock2.Close()
	svc2, err := NewService(Config{
		Paths:         paths,
		DataLock:      dataLock2,
		Source:        devFixtureSource(t, 1, 0),
		NewRecognizer: func() (Recognizer, error) { return newFakeRecognizer(), nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	second, err := svc2.Start(StartRequest{ID: "r1"})
	if err != nil {
		t.Fatalf("start after restart: %v", err)
	}
	if second.SessionID == first.SessionID || second.Replayed {
		t.Fatalf("start after restart = %+v, want a fresh session (no replay across restarts)", second)
	}
	waitNotBusy(t, svc2)
	records, err := svc2.ListRecords()
	if err != nil || len(records) != 2 {
		t.Fatalf("records after restart = %+v err %v, want both sessions", records, err)
	}
}

// TestQuitWithoutSessionTearsDownImmediately quits an idle service: the
// recognizer (created but unused) closes, the teardown runs and the
// occupancy frees.
func TestQuitWithoutSessionTearsDownImmediately(t *testing.T) {
	paths := newTestPaths(t)
	rec := &recordingRecognizer{delegate: newFakeRecognizer()}
	svc, _ := newTestService(t, paths, nil, func() (Recognizer, error) { return rec, nil })
	if err := svc.Quit(); err != nil {
		t.Fatalf("Quit: %v", err)
	}
	// The recognizer is created on the first start, never in advance: an
	// idle service quit closes nothing and still tears the occupancy down.
	if rec.closeCount != 0 {
		t.Fatalf("recognizer closed %d times without any session, want none", rec.closeCount)
	}
	taken, err := AcquireDataRootLock(paths.Data)
	if err != nil {
		t.Fatalf("data root after quit: %v", err)
	}
	taken.Close()
}

// --- small helpers -------------------------------------------------------

// newFlakyStore opens a real store over root inside a failure-injecting
// wrapper.
func newFlakyStore(t *testing.T, root string) *flakyStore {
	t.Helper()
	store, err := record.Open(root)
	if err != nil {
		t.Fatalf("record.Open: %v", err)
	}
	return &flakyStore{Store: store}
}

// newServiceWithStore assembles a service whose store is the injected
// one.
func newServiceWithStore(t *testing.T, paths Paths, store recordStore, source ScanSource, newRecognizer func() (Recognizer, error)) *Service {
	t.Helper()
	setScanLockBase(t, t.TempDir())
	dataLock, err := AcquireDataRootLock(paths.Data)
	if err != nil {
		t.Fatalf("acquire data-root lock: %v", err)
	}
	t.Cleanup(func() { dataLock.Close() })
	svc, err := NewService(Config{
		Paths:         paths,
		DataLock:      dataLock,
		Source:        source,
		Store:         store,
		NewRecognizer: newRecognizer,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

// hasFaultCode reports whether the snapshot lists a fault with the code.
func hasFaultCode(snap scan.Snapshot, code string) bool {
	for _, f := range snap.Faults {
		if f.Code == code {
			return true
		}
	}
	// The first trigger carries its code too; if the fault cut the scan
	// it is not in the fault list.
	return snap.Trigger != nil && snap.Trigger.Code == code
}

// admitNController is a collection loop admitting n string observations.
func admitNController(n int) scan.Controller {
	return &scriptedController{
		collect: func(ctx context.Context, h *scan.ControllerHandle) error {
			for i := 0; i < n; i++ {
				if !h.InputPermitted() {
					return ctx.Err()
				}
				slot := h.Acquire(ctx)
				if slot == nil {
					return ctx.Err()
				}
				if _, err := slot.Admit(fmt.Sprintf("obs-%d", i)); err != nil {
					slot.Discard()
					return ctx.Err()
				}
			}
			return nil
		},
	}
}

// admitThenGateController admits one observation and then blocks in
// Collect until the gate closes or the context ends, holding the session
// in the capturing phase.
type admitThenGateController struct {
	gate chan struct{}
}

func newAdmitThenGateController() *admitThenGateController {
	return &admitThenGateController{gate: make(chan struct{})}
}

func (c *admitThenGateController) Prepare(ctx context.Context, h *scan.ControllerHandle) error {
	return nil
}

func (c *admitThenGateController) Collect(ctx context.Context, h *scan.ControllerHandle) error {
	slot := h.Acquire(ctx)
	if slot == nil {
		return ctx.Err()
	}
	crop := LineCrop{Role: "name", Source: "gate.png", Image: image.NewNRGBA(image.Rect(0, 0, 2, 2))}
	if _, err := slot.Admit(Observation{Lines: []LineCrop{crop}}); err != nil {
		slot.Discard()
		return ctx.Err()
	}
	select {
	case <-c.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// scriptedController delegates each controller phase to a function.
type scriptedController struct {
	prepare func(ctx context.Context, h *scan.ControllerHandle) error
	collect func(ctx context.Context, h *scan.ControllerHandle) error
}

func (c *scriptedController) Prepare(ctx context.Context, h *scan.ControllerHandle) error {
	if c.prepare == nil {
		return nil
	}
	return c.prepare(ctx, h)
}

func (c *scriptedController) Collect(ctx context.Context, h *scan.ControllerHandle) error {
	if c.collect == nil {
		return nil
	}
	return c.collect(ctx, h)
}
