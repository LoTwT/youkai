package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/record"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

func newPipelinedDeliverer(t *testing.T, store recordStore, id string) *recordDeliverer {
	t.Helper()
	if err := store.CreateRecord(id); err != nil {
		t.Fatal(err)
	}
	d := newRecordDeliverer(store, record.SessionShell{
		SessionID: id, Game: "zzz", Entity: "driveDisc", Client: record.ClientWindowsLocal,
		Locale: "zh-CN", Scope: []byte(`{"kind":"test"}`), StartedAt: nowUTC(),
		Coverage: record.Coverage{Status: record.CoverageUnknown},
	}, nil)
	d.admitPipeline = storageconfig.WindowsSettings().AdmissionPipeline
	return d
}

func TestPipelinedFinalScopePendingWithoutAdmissions(t *testing.T) {
	const id = "pipelined-empty-final-scope"
	store := newFlakyStore(t, t.TempDir())
	d := newPipelinedDeliverer(t, store, id)
	if err := d.observeScope([]byte(`{"coverage":"unknown"}`)); err != nil {
		t.Fatal(err)
	}
	savedGeneration := d.generation()
	if status := d.status(); status.pending || status.saved != 0 {
		t.Fatalf("after precheck: status=%+v, want a clean empty checkpoint", status)
	}
	const finalScope = `{"coverage":"partial"}`
	if err := d.observeScope([]byte(finalScope)); err != nil {
		t.Fatal(err)
	}
	if status := d.status(); !status.pending || status.saved != 0 || d.generation() != savedGeneration {
		t.Fatalf("before finish: status=%+v, generation=%d, want only the final scope pending", status, d.generation())
	}
	if err := d.finish(scan.Snapshot{End: scan.EndCompleted}); err != nil {
		t.Fatal(err)
	}
	if status := d.status(); status.pending || status.saved != 0 {
		t.Fatalf("after finish: status=%+v, want a clean empty checkpoint", status)
	}
	final, err := store.LoadLatest(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var savedScope bytes.Buffer
	if err := json.Compact(&savedScope, final.Checkpoint.Session.ObservedScope); err != nil || savedScope.String() != finalScope {
		t.Fatalf("saved scope=%s, err=%v, want %s", final.Checkpoint.Session.ObservedScope, err, finalScope)
	}
}

func TestPipelinedAdmissionCheckpointContainsOnlyWrittenEvidence(t *testing.T) {
	const id = "pipelined-checkpoint"
	store := newFlakyStore(t, t.TempDir())
	d := newPipelinedDeliverer(t, store, id)
	if err := d.observeScope([]byte(`{"coverage":"unknown"}`)); err != nil {
		t.Fatal(err)
	}
	if d.generation() == 0 {
		t.Fatal("precheck scope was not saved immediately")
	}
	obs := Observation{Lines: []LineCrop{{Image: image.NewRGBA(image.Rect(0, 0, 8, 8))}}}
	for seq := scan.Seq(1); seq <= 3; seq++ {
		if err := d.Admitted(seq, obs); err != nil {
			t.Fatal(err)
		}
	}
	d.mu.Lock()
	d.sinceSave = pipelinedCheckpointBatchSize - 1
	d.mu.Unlock()
	if err := d.persistAdmission(1, obs); err != nil {
		t.Fatal(err)
	}
	good, err := store.LoadLatest(context.Background(), id)
	if err != nil || len(good.Checkpoint.Items) != 1 || len(good.Checkpoint.Evidence) != 1 {
		t.Fatalf("saved checkpoint = %+v, error %v", good, err)
	}
	baselineShell := d.shell
	baselineShell.SessionID = "synchronous-checkpoint"
	if err := store.CreateRecord(baselineShell.SessionID); err != nil {
		t.Fatal(err)
	}
	baseline := newRecordDeliverer(store, baselineShell, nil)
	if err := baseline.Admitted(1, obs); err != nil {
		t.Fatal(err)
	}
	if len(baseline.evidence) != 1 || baseline.evidence[0] != good.Checkpoint.Evidence[0] {
		t.Fatalf("same-input evidence changed: synchronous %v, pipelined %v", baseline.evidence, good.Checkpoint.Evidence)
	}
	store.failEvidence = func(int) bool { return true }
	if err := d.persistAdmission(2, obs); err == nil {
		t.Fatal("the failing write did not reach the persistence stage")
	}
	recovered, err := store.LoadLatest(context.Background(), id)
	if err != nil || recovered.Checkpoint.SavedRevision != good.Checkpoint.SavedRevision {
		t.Fatalf("previous checkpoint was not recoverable: %+v, error %v", recovered, err)
	}
	// The final scope can describe the third admission while its evidence
	// is still queued. Even a retry must retain the precheck scope then.
	if err := d.observeScope([]byte(`{"coverage":"partial"}`)); err == nil {
		t.Fatal("final scope report hid the outstanding storage error")
	}
	if err := d.retry(); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := store.LoadLatest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	cp := checkpoint.Checkpoint
	if cp.Session.CapturedCount != 2 || len(cp.Evidence) != 1 || cp.Session.Coverage.Status != record.CoverageUnknown {
		t.Fatalf("retry exceeded the persisted prefix or included final scope: %+v", cp)
	}

	store.failEvidence = nil
	if err := d.persistAdmission(3, obs); err != nil {
		t.Fatal(err)
	}
	for seq := scan.Seq(1); seq <= 3; seq++ {
		if err := d.Deliver(scan.Record{Seq: seq, State: scan.StateUnprocessed, Cause: scan.CauseInterrupted}); err != nil {
			t.Fatal(err)
		}
	}
	store.failOn = func(int) bool { return true }
	trigger := &scan.Trigger{Kind: scan.TriggerFault, Code: scan.CodeStorageFailure, Phase: scan.PhaseCapturing}
	if err := d.finish(scan.Snapshot{End: scan.EndFailed, Trigger: trigger}); err == nil {
		t.Fatal("final checkpoint unexpectedly succeeded")
	}
	store.heal()
	if err := d.retry(); err != nil {
		t.Fatal(err)
	}
	final, err := store.LoadLatest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	cp = final.Checkpoint
	if cp.Session.CapturedCount != 3 || len(cp.Evidence) != 2 || cp.Session.Coverage.Status != record.CoveragePartial ||
		cp.Session.Termination == nil || cp.Session.Termination.Code != scan.CodeStorageFailure {
		t.Fatalf("final checkpoint lost admitted items, evidence or scope: %+v", cp)
	}
}

func TestPipelinedCheckpointPreservesChangesDuringSave(t *testing.T) {
	store := newGatedSaveStore(t, t.TempDir())
	t.Cleanup(store.releaseSave)
	d := newPipelinedDeliverer(t, store, "checkpoint-in-flight")
	if err := d.Admitted(1, "first"); err != nil {
		t.Fatal(err)
	}
	if err := d.persistAdmission(1, "first"); err != nil {
		t.Fatal(err)
	}
	if err := d.Admitted(2, "second"); err != nil {
		t.Fatal(err)
	}
	d.sinceSave = pipelinedCheckpointBatchSize - 1
	saved := make(chan error, 1)
	go func() { saved <- d.persistAdmission(2, "second") }()
	select {
	case <-store.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the persistence stage did not start the due batch")
	}

	changed := make(chan error, 1)
	go func() {
		if err := d.Admitted(3, "third"); err != nil {
			changed <- err
			return
		}
		changed <- d.Deliver(scan.Record{Seq: 1, State: scan.StateProduced, Result: "recognized"})
	}()
	select {
	case err := <-changed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("checkpoint I/O blocked admission or delivery")
	}
	store.releaseSave()
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if st := d.status(); st.saved != 2 || !st.pending || d.sinceSave != 1 {
		t.Fatalf("save state = %+v with %d changes pending, want two saved items and one pending change", st, d.sinceSave)
	}
}

func TestBatchEvidenceDuplicatePreservesPackLocation(t *testing.T) {
	store, err := record.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const id = "packed-evidence-duplicate"
	d := newPipelinedDeliverer(t, store, id)
	d.batchEvidence = true

	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Pix[0] = 0x7f
	encoded, err := encodeEvidenceBytes(img)
	if err != nil {
		t.Fatal(err)
	}
	// Pre-populate evidence.pack as if a prior attempt wrote this crop already.
	pre := store.WriteEvidencePackBatch(id, []record.EvidenceWrite{{
		ID:  evidenceID(1, 0),
		PNG: encoded,
	}})
	if pre[0].Err != nil {
		t.Fatalf("pre-write pack: %v", pre[0].Err)
	}

	obs := Observation{Lines: []LineCrop{{Role: "name", Image: img}}}
	if err := d.Admitted(1, obs); err != nil {
		t.Fatal(err)
	}
	if err := d.persistAdmission(1, obs); err != nil {
		t.Fatalf("persistAdmission on existing packed evidence: %v", err)
	}
	if err := d.Deliver(scan.Record{Seq: 1, State: scan.StateProduced, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := d.finish(scan.Snapshot{End: scan.EndCompleted}); err != nil {
		t.Fatalf("finish failed (likely lost Pack/Offset on ErrEvidenceExists): %v", err)
	}
	rec, err := store.LoadLatest(context.Background(), id)
	if err != nil {
		t.Fatalf("LoadLatest: %v", err)
	}
	if len(rec.Checkpoint.Evidence) != 1 || rec.Checkpoint.Evidence[0].Pack != record.DefaultEvidencePack || rec.Checkpoint.Evidence[0].Offset != pre[0].File.Offset {
		t.Fatalf("saved evidence = %+v, want pack %q offset %d", rec.Checkpoint.Evidence, record.DefaultEvidencePack, pre[0].File.Offset)
	}
}
