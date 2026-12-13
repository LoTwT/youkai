package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LoTwT/youkai/internal/game/zzz"
	"github.com/LoTwT/youkai/internal/record"
	"github.com/LoTwT/youkai/internal/scan"
)

// A batch counts one change per persisted admission and one per terminal
// outcome. Larger pipeline batches reduce full-document rewrites at the
// cost of more changes between recoverable checkpoints.
const checkpointBatchSize = 16
const pipelinedCheckpointBatchSize = 64

// scanPipelineCapacity is the bounded pipeline's capacity: the number of
// observations admitted but not yet terminal. Sized to keep capture from
// stalling behind concurrent OCR and evidence packing while keeping memory
// strictly bounded.
const scanPipelineCapacity = 32

// recordStore is the persistence surface the application service needs.
// Production is *record.Store; the seam exists so service tests can
// inject save failures without touching the data root's permissions,
// which is not portable between platforms.
type recordStore interface {
	CreateRecord(id string) error
	WriteEvidence(recordID, evidenceID string, image []byte) (record.EvidenceFile, error)
	SaveCheckpoint(recordID string, cp record.Checkpoint) (int64, error)
	// CheckpointBytes is the saved generation's on-disk size for the
	// checkpoint diagnostic line. A failure only leaves the size unknown;
	// it never fails the save.
	CheckpointBytes(recordID string, revision int64) (int64, error)
	// SaveRevision appends one manual revision to a finished item of the
	// newest saved checkpoint. The review flow reaches it through the
	// service, never through the scan deliverer.
	SaveRevision(recordID string, sequence, expectedRevision int64, edit record.ItemEdit) (record.ItemRecord, int64, error)
	ListRecords() ([]record.RecordInfo, error)
	Load(recordID string) (*record.Recovery, error)
	Peek(recordID string) (*record.Checkpoint, error)
	// LoadLatest verifies and returns only the newest generation, with its
	// evidence and record identity, for callers that must not accept an
	// older fallback.
	LoadLatest(ctx context.Context, recordID string) (*record.Recovery, error)
	CommitSlotMerge(merge record.SlotMergeCommit) (int64, error)
	// Evidence and record cleanup: screenshots are removed by rewriting
	// the checkpoint first, records by removing their directory. The
	// service exposes both with its own activity guards.
	Usage(recordID string) (record.RecordUsage, error)
	StoreUsage() (record.StoreUsage, error)
	DeleteEvidence(recordID string) (record.EvidenceRemoval, error)
	DeleteAllEvidence() (record.EvidenceBatch, error)
	DeleteRecord(recordID string) (record.RecordDeletion, error)
	DeleteAllRecords() (record.RecordDeletionBatch, error)
}

// recordDeliverer records admissions in sequence order. In synchronous
// mode the admission hook writes evidence and appends the queued item.
// In pipeline mode the hook reserves the item and the persistence stage
// writes evidence before recognition. Recovery uses the last saved
// checkpoint, marking its queued or running items as interrupted.
//
// Both entry points count towards the bounded batch that writes a new
// checkpoint generation; the final generation, carrying the session's
// termination and end time, is written once the kernel sealed. A save
// failure is reported to the kernel (a write failure stops collection),
// keeps the previous valid generation untouched and leaves the pending
// changes in memory for a retry.
type recordDeliverer struct {
	store    recordStore
	recordID string
	shell    record.SessionShell
	// onChange reports persisted admissions and terminal outcomes outside
	// the deliverer's locks. The service notifies after finish and retry.
	onChange        func()
	admissionTiming bool
	batchEvidence   bool
	admitPipeline   bool
	// Pipelined checkpoint writers take saveIO before mu and keep saveIO
	// across disk I/O so a newer snapshot cannot overtake an older one.
	saveIO sync.Mutex
	mu     sync.Mutex
	// items holds one item per admitted sequence, in admission order —
	// which is sequence order, the producer being single. Items start
	// queued and are updated in place when their terminal record
	// arrives.
	items []record.ItemRecord
	// In pipeline mode, snapshots include only this prefix of items.
	persistedItems int
	// Final traversal scope can refer to items still awaiting persistence.
	// Apply it only once all admissions and deliveries have drained.
	finalScope json.RawMessage
	// evidence indexes exactly the evidence the document references.
	evidence []record.EvidenceFile
	// sinceSave counts document changes since the last successful save.
	sinceSave int
	// savedItems is the item count of the newest saved generation.
	savedItems int
	// savedGeneration is the revision of the newest saved generation.
	savedGeneration   int64
	savedLiveSnapshot atomic.Pointer[record.Checkpoint]
	cacheLiveSnapshot bool
	// saveErr is the unresolved save failure; nil while clean.
	saveErr error
	// finalSaveFailures counts the wrap-up's failed save attempts: the
	// final generation and every retry after it. Batched saves and user
	// retries before the kernel sealed are running-session attempts and
	// do not count. The count keeps its history after a successful retry;
	// notification code uses "the first failure is 1" to notify once per
	// wrap-up.
	finalSaveFailures int
	// completeCoverageAllowed is false for a scoped partial rescan. The
	// deliverer then keeps any adapter-reported complete conclusion at
	// partial, so one session's subset cannot claim the whole warehouse.
	completeCoverageAllowed bool
	// finished reports that finish ran (the kernel sealed).
	finished bool
	// finalRefused reports that finish refused the final generation
	// because an admitted item was still queued or running. A retry must
	// settle those entries instead of persisting them as the final state.
	finalRefused bool
}

// newRecordDeliverer builds the deliverer of one session's record. The
// shell carries the identity and provenance the service resolved at
// acceptance; the volatile parts (captured count, termination, end time)
// are maintained here.
func newRecordDeliverer(store recordStore, shell record.SessionShell, onChange func()) *recordDeliverer {
	// A scoped rescan can never support the warehouse-wide complete
	// conclusion, even if its adapter reports one: the session deliberately
	// covered only part of the warehouse. Unknown or historical scopes keep
	// the old behavior; the traversal itself already refuses complete for
	// anything but all six positions.
	completeAllowed := true
	if plan, ok := DeclaredScanPlan(shell.Scope); ok && !plan.Full() {
		completeAllowed = false
	}
	return &recordDeliverer{
		store:                   store,
		recordID:                shell.SessionID,
		shell:                   shell,
		onChange:                onChange,
		admissionTiming:         os.Getenv("YOUKAI_STORAGE_ADMISSION_TIMING") == "1",
		completeCoverageAllowed: completeAllowed,
	}
}

// Admitted registers a queued item on the producer goroutine. In
// synchronous mode it also writes the evidence and saves any due batch.
//
// An evidence failure does not withdraw the admission — the kernel
// already assigned the sequence number, and the captured count must
// match the admitted observations — so the item is recorded with
// whatever evidence survived and the error is returned for the kernel to
// report as a storage fault.
func (d *recordDeliverer) Admitted(seq scan.Seq, observation any) error {
	var started, locked, evidenceDone time.Time
	var checkpoint time.Duration
	var phases evidenceWriteTiming
	var timing *evidenceWriteTiming
	if d.admissionTiming && !d.admitPipeline {
		started = time.Now()
		timing = &phases
	}
	d.mu.Lock()
	if timing != nil {
		locked = time.Now()
	}
	if d.finished {
		d.mu.Unlock()
		return fmt.Errorf("app: record %s: admission %d after finish", d.recordID, seq)
	}
	// The single producer assigns the sequence numbers in order, so the
	// hook sees them in order; anything else is a contract violation
	// upstream, not a gap to paper over.
	if seq != scan.Seq(len(d.items)+1) {
		d.mu.Unlock()
		return fmt.Errorf("app: record %s: admission %d out of order, want %d", d.recordID, seq, len(d.items)+1)
	}
	if d.admitPipeline {
		d.items = append(d.items, record.ItemRecord{
			Sequence: int64(seq), Status: record.StatusQueued, Quality: record.QualityNotEvaluated,
		})
		d.mu.Unlock()
		return nil
	}
	item, evidence, evErr := d.buildAdmitted(seq, observation, timing)
	if d.admissionTiming {
		evidenceDone = time.Now()
	}
	d.items = append(d.items, item)
	d.evidence = append(d.evidence, evidence...)
	d.sinceSave++
	var err error
	if evErr != nil {
		err = evErr
	} else if d.sinceSave >= checkpointBatchSize {
		var checkpointStarted time.Time
		if d.admissionTiming {
			checkpointStarted = time.Now()
		}
		err = d.saveLocked()
		if d.admissionTiming {
			checkpoint = time.Since(checkpointStarted)
		}
	}
	if err != nil {
		d.saveErr = err
	}
	d.mu.Unlock()
	if d.admissionTiming {
		log.Printf("youkai: admission-timing seq=%d lock_wait_us=%d evidence_us=%d checkpoint_us=%d ok=%t encode_us=%d store_us=%d crop_writes=%d",
			seq, locked.Sub(started).Microseconds(), evidenceDone.Sub(locked).Microseconds(), checkpoint.Microseconds(), err == nil, phases.encode.Microseconds(), phases.store.Microseconds(), phases.writes)
	}
	if d.onChange != nil {
		d.onChange()
	}
	return err
}

// persistAdmission runs on the kernel's ordered persistence stage. A
// checkpoint can reference only the prefix whose evidence is complete.
func (d *recordDeliverer) persistAdmission(seq scan.Seq, observation any) error {
	item, evidence, err := d.buildAdmitted(seq, observation, nil)
	d.saveIO.Lock()
	d.mu.Lock()
	idx := int(seq) - 1
	if d.finished || idx != d.persistedItems || idx >= len(d.items) {
		d.mu.Unlock()
		d.saveIO.Unlock()
		return fmt.Errorf("app: record %s: unexpected persistence sequence %d", d.recordID, seq)
	}
	d.items[idx] = item
	d.evidence = append(d.evidence, evidence...)
	d.persistedItems++
	d.sinceSave++
	if err == nil && d.saveErr == nil && d.finalScope == nil && d.sinceSave >= pipelinedCheckpointBatchSize {
		err = d.saveLocked()
	}
	if err != nil {
		d.saveErr = err
	}
	d.mu.Unlock()
	d.saveIO.Unlock()
	if d.onChange != nil {
		d.onChange()
	}
	return err
}

// Deliver implements scan.Deliverer: the terminal record of an admitted
// observation updates its item's state and payload in place. The
// observation itself — evidence, observed payload, sequence — was sealed
// at admission and is never rewritten.
func (d *recordDeliverer) Deliver(rec scan.Record) error {
	d.mu.Lock()
	if d.finished {
		d.mu.Unlock()
		return fmt.Errorf("app: record %s: delivery of %d after finish", d.recordID, rec.Seq)
	}
	idx := int(rec.Seq) - 1
	if idx < 0 || idx >= len(d.items) || d.items[idx].Sequence != int64(rec.Seq) {
		d.mu.Unlock()
		return fmt.Errorf("app: record %s: terminal record for sequence %d, which was never admitted", d.recordID, rec.Seq)
	}
	if d.admitPipeline && idx >= d.persistedItems {
		d.mu.Unlock()
		return fmt.Errorf("app: record %s: terminal record for sequence %d before evidence persistence", d.recordID, rec.Seq)
	}
	item := &d.items[idx]
	if item.Status != record.StatusQueued && item.Status != record.StatusRunning {
		// Already terminal: the kernel's exactly-once delivery makes
		// this a defensive no-op, not a duplicate write.
		d.mu.Unlock()
		return nil
	}
	if err := applyTerminalLocked(item, rec); err != nil {
		d.mu.Unlock()
		return fmt.Errorf("app: record %s: item %d: %w", d.recordID, rec.Seq, err)
	}
	d.sinceSave++
	var err error
	if !d.admitPipeline && d.sinceSave >= checkpointBatchSize {
		err = d.saveLocked()
	}
	if err != nil {
		d.saveErr = err
	}
	d.mu.Unlock()
	if d.onChange != nil {
		d.onChange()
	}
	return err
}

// buildAdmitted writes one observation's evidence and builds its
// queued item. Evidence first: every image is completely written and
// closed before any checkpoint may reference it; the store enforces the
// write-once discipline and syncs the cited files when that checkpoint is
// saved. A failing line does not stop the others — the evidence that
// survives is what the record keeps — and the first error is returned.
func (d *recordDeliverer) buildAdmitted(seq scan.Seq, observation any, timing *evidenceWriteTiming) (record.ItemRecord, []record.EvidenceFile, error) {
	item := record.ItemRecord{
		Sequence: int64(seq),
		Status:   record.StatusQueued,
		// Admission itself carries no field verdict; the terminal
		// produced update decides needsReview versus autoAccepted from
		// the structured validation.
		Quality: record.QualityNotEvaluated,
	}
	var avatarDone chan struct{}
	if obs, ok := observation.(Observation); ok && obs.avatarMatch != nil {
		// Overlap deferred avatar matching with PNG evidence encoding while
		// still sealing observedPayload at admission time.
		avatarDone = make(chan struct{})
		go func(m *deferredAgentMatch) {
			defer close(avatarDone)
			m.resolve()
		}(obs.avatarMatch)
	}
	if avatarDone == nil {
		observed, err := observedPayloadOf(observation)
		if err != nil {
			return item, nil, err
		}
		item.Observed = observed
	}

	var evidence []record.EvidenceFile
	var evErr error
	if obs, ok := observation.(Observation); ok {
		add := func(ev record.EvidenceFile, err error) {
			if err != nil {
				if evErr == nil {
					evErr = err
				}
				return
			}
			item.EvidenceIDs = append(item.EvidenceIDs, ev.ID)
			evidence = append(evidence, ev)
		}
		// Only the concrete local store opts into the experiment. A
		// substituted store retains its own per-write behavior.
		store, useBatch := d.store.(*record.Store)
		useBatch = useBatch && d.batchEvidence
		var batch []queuedEvidenceWrite
		write := func(id string, img image.Image) {
			if img == nil {
				return
			}
			if useBatch {
				batch = append(batch, queuedEvidenceWrite{id: id, img: img})
				return
			}
			add(d.writeEvidence(id, img, timing))
		}
		for i, crop := range obs.Lines {
			write(evidenceID(seq, i), crop.Image)
		}
		for i, crop := range obs.Context {
			write(contextEvidenceID(seq, i), crop.Image)
		}
		if useBatch {
			d.writeEvidenceBatch(store, batch, timing, add)
		}
	}
	if avatarDone != nil {
		<-avatarDone
		observed, err := observedPayloadOf(observation)
		if err != nil {
			return item, evidence, err
		}
		item.Observed = observed
	}
	return item, evidence, evErr
}

type evidenceWriteTiming struct {
	encode, store time.Duration
	writes        int
}

type queuedEvidenceWrite struct {
	id        string
	img       image.Image
	input     record.EvidenceWrite
	encodeErr error
}

type pngBufferPool struct {
	pool sync.Pool
}

func (p *pngBufferPool) Get() *png.EncoderBuffer {
	if v := p.pool.Get(); v != nil {
		return v.(*png.EncoderBuffer)
	}
	return nil
}

func (p *pngBufferPool) Put(b *png.EncoderBuffer) {
	if b != nil {
		p.pool.Put(b)
	}
}

var evidencePNGPool pngBufferPool

// writeEvidenceBatch encodes crops in parallel with fast PNG compression and
// appends them to the record's evidence pack in one write while preserving
// per-crop result and first-error ordering.
func (d *recordDeliverer) writeEvidenceBatch(store *record.Store, entries []queuedEvidenceWrite, timing *evidenceWriteTiming, add func(record.EvidenceFile, error)) {
	if len(entries) == 0 {
		return
	}
	var encodeStart time.Time
	if timing != nil {
		encodeStart = time.Now()
	}
	if len(entries) == 1 {
		data, err := encodeEvidenceBytes(entries[0].img)
		entries[0].input = record.EvidenceWrite{ID: entries[0].id, PNG: data}
		entries[0].encodeErr = err
	} else {
		var wg sync.WaitGroup
		for i := range entries {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				data, err := encodeEvidenceBytes(entries[idx].img)
				entries[idx].input = record.EvidenceWrite{ID: entries[idx].id, PNG: data}
				entries[idx].encodeErr = err
			}(i)
		}
		wg.Wait()
	}
	if timing != nil {
		timing.encode += time.Since(encodeStart)
	}
	inputs := make([]record.EvidenceWrite, 0, len(entries))
	for _, e := range entries {
		if e.encodeErr == nil {
			inputs = append(inputs, e.input)
		}
	}
	var phase time.Time
	if timing != nil {
		phase = time.Now()
	}
	results := store.WriteEvidencePackBatch(d.recordID, inputs)
	if timing != nil {
		timing.store += time.Since(phase)
		timing.writes += len(inputs)
	}
	for _, e := range entries {
		if e.encodeErr != nil {
			add(record.EvidenceFile{}, e.encodeErr)
			continue
		}
		result := results[0]
		results = results[1:]
		add(finishEvidenceWrite(e.input.ID, e.input.PNG, result.File, result.Err))
	}
}

func encodeEvidenceBytes(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{
		CompressionLevel: png.BestSpeed,
		BufferPool:       &evidencePNGPool,
	}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode evidence: %w", err)
	}
	return buf.Bytes(), nil
}

func encodeEvidence(img image.Image, timing *evidenceWriteTiming) ([]byte, error) {
	var phase time.Time
	if timing != nil {
		phase = time.Now()
	}
	data, err := encodeEvidenceBytes(img)
	if timing != nil {
		timing.encode += time.Since(phase)
	}
	return data, err
}

func (d *recordDeliverer) writeEvidence(id string, img image.Image, timing *evidenceWriteTiming) (record.EvidenceFile, error) {
	data, err := encodeEvidence(img, timing)
	if err != nil {
		return record.EvidenceFile{}, err
	}
	var phase time.Time
	if timing != nil {
		phase = time.Now()
	}
	ev, err := d.store.WriteEvidence(d.recordID, id, data)
	if timing != nil {
		timing.store += time.Since(phase)
		timing.writes++
	}
	return finishEvidenceWrite(id, data, ev, err)
}

func finishEvidenceWrite(id string, data []byte, ev record.EvidenceFile, err error) (record.EvidenceFile, error) {
	if errors.Is(err, record.ErrEvidenceExists) {
		// A previous attempt already wrote this crop (evidence is
		// write-once and the store is the only writer below the data
		// root); the bytes are identical, so the descriptor is
		// recomputed from them. A mismatching leftover file fails the
		// next save's evidence check instead of passing silently.
		sum := sha256.Sum256(data)
		ev = record.EvidenceFile{
			ID:         id,
			ByteLength: int64(len(data)),
			SHA256:     hex.EncodeToString(sum[:]),
			Pack:       ev.Pack,
			Offset:     ev.Offset,
		}
	} else if err != nil {
		return record.EvidenceFile{}, fmt.Errorf("write evidence %s: %w", id, err)
	}
	return ev, nil
}

// autoAcceptable reports whether a recognized disc passed every current
// required-field check without an error issue. It deliberately does not
// use the raw OCR score as a correctness probability: T6's confirmed
// policy is to accept records whose current validation passed and to
// leave incomplete or conflicting records for review.
func autoAcceptable(structured *zzz.StructuredDisc) bool {
	return structured != nil &&
		structured.Validation.Status == zzz.ValidationPassed &&
		!hasIssueError(structured.Issues) &&
		!hasIssueError(structured.Validation.Issues)
}

// applyTerminalLocked updates one item with its terminal record. The
// state mapping mirrors the kernel's: produced carries the result
// payload, failed the failure text, unprocessed the interrupt cause.
func applyTerminalLocked(item *record.ItemRecord, rec scan.Record) error {
	switch rec.State {
	case scan.StateProduced:
		item.Status = record.StatusProduced
		data, err := marshalPayload(rec.Result)
		if err != nil {
			return err
		}
		item.Data = data
		// A fully validated disc is auto-accepted; any missing required
		// field, parse error or unavailable validation stays pending.
		// Auto-accept means the current checks found no problem, not that
		// the OCR reading is guaranteed correct.
		if result, ok := rec.Result.(RecognitionResult); ok {
			item.Quality = record.QualityNeedsReview
			if autoAcceptable(result.Structured) {
				item.Quality = record.QualityAutoAccepted
			}
		}
	case scan.StateFailed:
		item.Status = record.StatusFailed
		item.Failure = rec.Reason
	case scan.StateUnprocessed:
		item.Status = record.StatusUnprocessed
		switch rec.Cause {
		case scan.CauseCancelled:
			item.Reason = record.ReasonCancelled
		case scan.CauseInterrupted:
			item.Reason = record.ReasonInterrupted
		default:
			return fmt.Errorf("unknown unprocessed cause %q", rec.Cause)
		}
	default:
		return fmt.Errorf("non-terminal state %s", rec.State)
	}
	return nil
}

// observeScope saves the precheck report before input opens. In pipeline
// mode the later, post-traversal report joins the final checkpoint after
// the persistence stage drains. Prepare treats an error as a storage fault.
func (d *recordDeliverer) observeScope(raw json.RawMessage) error {
	d.saveIO.Lock()
	defer d.saveIO.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return d.saveErr
	}
	if len(raw) == 0 || !json.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		d.saveErr = fmt.Errorf("app: record %s: observed scope is not a JSON document: %q", d.recordID, raw)
		return d.saveErr
	}
	if d.admitPipeline && (len(d.shell.ObservedScope) > 0 || len(d.items) > 0) {
		d.finalScope = append(json.RawMessage(nil), raw...)
		return d.saveErr
	}
	d.setObservedScopeLocked(raw)
	d.sinceSave++
	if d.saveErr == nil {
		d.saveErr = d.saveLocked()
	}
	return d.saveErr
}

func (d *recordDeliverer) setObservedScopeLocked(raw json.RawMessage) {
	d.shell.ObservedScope = append(json.RawMessage(nil), raw...)
	if status, ok := observedCoverage(raw); ok {
		if !d.completeCoverageAllowed {
			// A scoped session is partial from acceptance through every
			// report. The traversal's precheck report legitimately says
			// "unknown" before it has a position; that must not erase the
			// fixed partial conclusion of a rescan that never starts.
			status = record.CoveragePartial
		}
		d.shell.Coverage.Status = status
	}
	if ledger, ok := record.DecodePositionLedger(raw); ok {
		d.shell.PositionLedger = &ledger
	} else {
		// A final report that cannot be decoded must not leave an older
		// ledger looking current: readers go back to "cannot list".
		d.shell.PositionLedger = nil
	}
}

// observedCoverage reads the coverage conclusion the traversal wrote into
// its observed-scope report. An absent or unknown field leaves the shell's
// existing conclusion alone; only the three valid record statuses are
// accepted, so a malformed scope cannot invent a conclusion.
func observedCoverage(raw json.RawMessage) (record.CoverageStatus, bool) {
	var scope struct {
		Coverage string `json:"coverage"`
	}
	if err := json.Unmarshal(raw, &scope); err != nil {
		return "", false
	}
	switch status := record.CoverageStatus(scope.Coverage); status {
	case record.CoverageUnknown, record.CoveragePartial, record.CoverageComplete:
		return status, true
	default:
		return "", false
	}
}

// saveLocked writes the document under construction as a new checkpoint
// generation. The captured count reflects the persisted prefix in pipeline
// mode. Callers hold mu and, in pipeline mode, also saveIO.
func (d *recordDeliverer) saveLocked() error {
	count := len(d.items)
	if d.admitPipeline {
		count = d.persistedItems
	}
	d.shell.CapturedCount = int64(count)
	doc := record.Checkpoint{
		Session:  d.shell,
		Items:    append([]record.ItemRecord(nil), d.items[:count]...),
		Evidence: append([]record.EvidenceFile(nil), d.evidence...),
	}
	pending := d.sinceSave
	if d.admitPipeline {
		d.mu.Unlock()
	}
	started := time.Now()
	gen, err := d.store.SaveCheckpoint(d.recordID, doc)
	elapsed := time.Since(started)
	size := int64(-1)
	if err == nil {
		if bytes, sizeErr := d.store.CheckpointBytes(d.recordID, gen); sizeErr == nil {
			size = bytes
		}
	}
	if d.admitPipeline {
		d.mu.Lock()
	}
	if err != nil {
		return fmt.Errorf("app: save checkpoint of %s: %w", d.recordID, err)
	}
	d.savedGeneration = gen
	if d.cacheLiveSnapshot {
		doc.Format = record.FormatName
		doc.FormatVersion = record.FormatVersion
		doc.SavedRevision = gen
		d.savedLiveSnapshot.Store(&doc)
	}
	d.savedItems = count
	d.sinceSave -= pending
	log.Printf("youkai: scan %s: checkpoint generation %d saved (%d items, %d bytes, %d ms)",
		d.recordID, gen, d.savedItems, size, elapsed.Milliseconds())
	return nil
}

// finish writes the final checkpoint after the kernel sealed: the shell
// gains its termination and end time and the final generation is written
// even when the last batch already flushed — the termination must reach
// disk. Every admitted sequence is terminal by then; a non-terminal item
// would mean the seal happened without a delivery, which is refused
// rather than persisted as a lie. A failure leaves the previous
// generation as the last valid state and the pending changes in memory;
// retry clears it.
func (d *recordDeliverer) finish(final scan.Snapshot) error {
	d.saveIO.Lock()
	defer d.saveIO.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return d.saveErr
	}
	d.finished = true
	for i := range d.items {
		switch d.items[i].Status {
		case record.StatusQueued, record.StatusRunning:
			// The kernel seals only after every admitted sequence reached
			// a terminal outcome, so this is a broken invariant. Refuse to
			// record the kernel's end while an item is still mid-flight;
			// the failure stays visible, and a retry settles the entries as
			// interrupted instead of persisting a completed session with
			// unfinished rows.
			d.saveErr = fmt.Errorf("app: record %s: item %d is still %s at the end of the session",
				d.recordID, d.items[i].Sequence, d.items[i].Status)
			d.finalSaveFailures++
			d.finalRefused = true
			return d.saveErr
		}
	}
	if d.finalScope != nil {
		d.setObservedScopeLocked(d.finalScope)
		d.finalScope = nil
		d.sinceSave++
	}
	ended := nowUTC()
	d.shell.EndedAt = &ended
	term := terminationFrom(final)
	d.shell.Termination = &term
	d.shell.FailureParams = failureParamsFrom(final)
	if err := d.saveLocked(); err != nil {
		d.saveErr = err
		d.finalSaveFailures++
		return err
	}
	d.saveErr = nil
	return nil
}

// retry re-attempts the failed save as a new generation. It is a no-op
// while clean. When the final generation was refused because an item
// never reached a terminal outcome, the retry cannot invent that outcome:
// it settles the record the way recovery reads an interrupted session —
// the unfinished entries become unprocessed/interrupted, a complete
// coverage claim is downgraded, and the termination says interrupted.
// Without that settlement a successful retry would persist a mid-flight
// row as the final result.
func (d *recordDeliverer) retry() error {
	d.saveIO.Lock()
	defer d.saveIO.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.saveErr == nil {
		return nil
	}
	if d.finalRefused {
		for i := range d.items {
			switch d.items[i].Status {
			case record.StatusQueued, record.StatusRunning:
				d.items[i].Status = record.StatusUnprocessed
				d.items[i].Reason = record.ReasonInterrupted
			}
		}
		if d.shell.Coverage.Status == record.CoverageComplete {
			// Missing terminal outcomes cannot uphold a complete scan.
			d.shell.Coverage.Status = record.CoveragePartial
		}
		ended := nowUTC()
		d.shell.EndedAt = &ended
		d.shell.Termination = &record.Termination{
			Kind:  record.TerminationInterrupted,
			Code:  "interrupted",
			Phase: record.PhaseCapturing,
		}
		d.shell.FailureParams = nil
	}
	if err := d.saveLocked(); err != nil {
		d.saveErr = err
		// A retry before the seal belongs to the running session's batch
		// saving, not to the wrap-up: the notification edge counts only
		// attempts made after the kernel sealed.
		if d.finished {
			d.finalSaveFailures++
		}
		return err
	}
	d.saveErr = nil
	d.finalRefused = false
	return nil
}

// saveStatus is the deliverer's contribution to the service snapshot.
type saveStatus struct {
	saved   int
	pending bool
	err     error
	// finalFailures counts the wrap-up's failed save attempts so far; see
	// recordDeliverer.finalSaveFailures.
	finalFailures int
}

// status reports the save state for the snapshot. Callers hold no locks
// of the deliverer.
func (d *recordDeliverer) status() saveStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return saveStatus{
		saved:         d.savedItems,
		pending:       d.saveErr != nil || d.sinceSave > 0 || d.savedItems < len(d.items) || d.finalScope != nil,
		err:           d.saveErr,
		finalFailures: d.finalSaveFailures,
	}
}

// failed reports an unresolved save failure.
func (d *recordDeliverer) failed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.saveErr != nil
}

// settled reports that the final checkpoint — the one carrying the
// termination — is on disk.
func (d *recordDeliverer) settled() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.finished && d.saveErr == nil
}

// generation returns the newest saved generation's revision.
func (d *recordDeliverer) generation() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.savedGeneration
}

// observedPayloadOf renders an observation as the observed payload. An
// Observation persists its line metadata (the pixels live in the
// evidence files); any other payload — a test double, or a future
// controller's own type — is stored as its JSON encoding, if it has one.
func observedPayloadOf(observation any) (json.RawMessage, error) {
	switch obs := observation.(type) {
	case nil:
		return nil, nil
	case Observation:
		return observedPayload(obs)
	default:
		return marshalPayload(obs)
	}
}

// marshalPayload encodes a payload as JSON, treating a literal null as
// absence: payloads use omission for "no result yet" and must not fake
// one with null (the same distinction the record package keeps).
func marshalPayload(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	if string(raw) == "null" {
		return nil, nil
	}
	return raw, nil
}

// evidenceID names one line's evidence file: the capture sequence and
// the line's index within the observation, stable across retries so a
// second attempt addresses the same file.
func evidenceID(seq scan.Seq, line int) string {
	return fmt.Sprintf("%06d-line%d", seq, line)
}

// contextEvidenceID names one non-recognition context crop's evidence
// file: the capture sequence and the context index. Context evidence is
// written beside the line crops and never recognized.
func contextEvidenceID(seq scan.Seq, context int) string {
	return fmt.Sprintf("%06d-context%d", seq, context)
}

// terminationFrom maps the kernel's final snapshot onto the record's
// termination: the end kind from the first trigger (the kernel derives
// it), the trigger's code and phase, and the verified-end code for a
// normal completion. A completed session has no trigger; its phase is
// the capturing the range completed from.
func terminationFrom(final scan.Snapshot) record.Termination {
	t := record.Termination{Phase: record.PhaseCapturing}
	if final.Trigger != nil {
		t.Phase = record.Phase(final.Trigger.Phase)
		t.Code = final.Trigger.Code
	}
	switch final.End {
	case scan.EndCompleted:
		t.Kind = record.TerminationCompleted
		if t.Code == "" {
			t.Code = scan.CodeVerifiedEnd
		}
	case scan.EndCancelled:
		t.Kind = record.TerminationCancelled
		if t.Code == "" {
			t.Code = scan.CodeUserCancelled
		}
	case scan.EndFailed:
		t.Kind = record.TerminationFailed
		if t.Code == "" {
			t.Code = scan.CodeControllerFailed
		}
	default:
		// The kernel sets the end kind at sealing; anything else is a
		// wiring fault, recorded as such rather than guessed at.
		t.Kind = record.TerminationFailed
		t.Code = "unknownEnd"
	}
	return t
}

// failureParamsFrom copies the first trigger's structured parameters; an
// interrupted or completed session has none.
func failureParamsFrom(final scan.Snapshot) map[string]string {
	if final.Trigger == nil || len(final.Trigger.Params) == 0 {
		return nil
	}
	out := make(map[string]string, len(final.Trigger.Params))
	for k, v := range final.Trigger.Params {
		out[k] = v
	}
	return out
}

// nowUTC is the persistence layer's clock; timestamps are UTC throughout.
func nowUTC() time.Time {
	return time.Now().UTC()
}
