package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/LoTwT/youkai/internal/recognition"
	"github.com/LoTwT/youkai/internal/record"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

// ScanSpec is what one accepted start needs beyond the request itself:
// the collection controller that drives this session, and the
// provenance fields the record shell persists about the scan. The scope
// is opaque here — the game adapter defines what a scan set out to
// cover; M1's development source describes its directory.
type ScanSpec struct {
	// Controller drives the collection side of exactly one session; the
	// scan kernel calls its Prepare and Collect once.
	Controller scan.Controller
	// Game, Entity, Client and Locale populate the record shell and must
	// be non-empty (the client one of record's known clients).
	Game   string
	Entity string
	Client record.Client
	Locale string
	// Scope is the scan's own description of what it set out to cover,
	// persisted as-is; it must be a JSON document, not null.
	Scope json.RawMessage
}

// validate fails fast on a spec the record could only reject at its
// first save, mid-scan.
func (spec ScanSpec) validate() error {
	if spec.Controller == nil {
		return errors.New("controller is nil")
	}
	if spec.Game == "" || spec.Entity == "" || spec.Locale == "" {
		return fmt.Errorf("game %q, entity %q or locale %q is empty", spec.Game, spec.Entity, spec.Locale)
	}
	switch spec.Client {
	case record.ClientWindowsLocal, record.ClientWindowsCloud, record.ClientMacOSCloud:
	default:
		return fmt.Errorf("client %q is not a known record client", spec.Client)
	}
	if len(spec.Scope) == 0 || !json.Valid(spec.Scope) {
		return errors.New("scope is not a JSON document")
	}
	if bytes.Equal(bytes.TrimSpace(spec.Scope), []byte("null")) {
		return errors.New("scope is null")
	}
	return nil
}

// ScanSource supplies a fresh ScanSpec for every accepted start. M1's
// only wired implementation is the development data source; the game
// adapters of M2 take the place without the service changing.
type ScanSource interface {
	NewScan() (ScanSpec, error)
}

// Recognizer is the process-lifetime recognizer the service hands to
// every session: the scan kernel's Recognizer plus the Close the
// explicit-exit wrap-up calls before destroying the OCR environment.
// Sessions share one instance; Close belongs to the application's exit,
// never to a single scan.
type Recognizer interface {
	scan.Recognizer
	Close() error
}

// Config assembles the application service.
type Config struct {
	// Paths are the app's resolved directories. Data is the record
	// store's root and Resources the OCR artifacts' root; the service
	// validates that Data is absolute.
	Paths Paths
	// DataLock is the data-root occupancy this process holds; the
	// service takes the scan occupancy through it on every start and
	// releases the data root itself in the explicit-exit wrap-up.
	DataLock *DataRootLock
	// Source supplies the scans the service can start; nil means no scan
	// source is wired, and starts are refused with a clear error.
	Source ScanSource
	// Storage configures persistence for the selected scan source.
	Storage storageconfig.Config
	// Store persists records below Paths.Data. Nil opens a
	// *record.Store; tests inject a failing wrapper through this seam.
	Store recordStore
	// NewRecognizer creates the process-lifetime recognizer, called on
	// the first accepted start — never at construction, never in a
	// ready callback — and reused afterwards. Nil loads the bundled OCR
	// runtime and model from Paths.Resources.
	NewRecognizer func() (Recognizer, error)
	// ShutdownOCR destroys the process-wide OCR environment after the
	// recognizer closes and before the data-root occupancy is released.
	// Nil calls recognition.Shutdown; tests inject a recorder through
	// this seam to pin the exit order.
	ShutdownOCR func() error
}

// Service is youkai's application service: the owner of the data-root
// occupancy, the record store, the process-lifetime recognizer and the
// single active scan session. Its lifecycle belongs to the process, not
// to a window or a button callback: the UI only calls Start, Stop,
// Snapshot, Subscribe, RetrySave, the record listing, SaveItemRevision,
// BeginUpdateInstall/EndUpdateInstall, PrepareExplicitExit and Quit. A
// window hiding or rebuilding never starts or ends a session.
//
// One start request occupies the single active slot. The slot frees when
// the session ended and its final save succeeded; a failed save keeps it
// occupied — results not yet saved forbid a new session — until a retry
// persists them. An explicit quit does not accept the loss: it reports
// the unsaved result and leaves the process running.
type Service struct {
	cfg           Config
	store         recordStore
	newRecognizer func() (Recognizer, error)
	shutdownOCR   func() error

	mu         sync.Mutex
	revision   uint64
	active     *activeSession
	subs       []*Subscription
	quitting   bool
	recognizer Recognizer
	// Admission and Add share mu with the quit boundary. Wait runs only
	// after admission closed, outside mu, so an accepted writer can finish
	// (including its notification) before the data root is handed over.
	writesClosed   bool
	writesSealed   bool
	acceptedWrites sync.WaitGroup
	drainErr       error
	// updateInstalling reports an update install in progress. The update
	// flow takes it through BeginUpdateInstall at the same lock boundary
	// as Start, so a scan and an install can never both be admitted, and
	// releases it through EndUpdateInstall when the install fails or is
	// cancelled.
	updateInstalling bool

	// readinessLog keeps the last readiness fault state across the page's
	// ten-second re-checks, so unchanged faults do not fill the log.
	readinessLog readinessLogState

	// quitMu publishes one attempt to concurrent callers; each joins its
	// exact result. A later explicit retry may start another attempt.
	quitMu                   sync.Mutex
	quitAttempt              *quitAttempt
	quitTeardownDone         bool
	quitTeardownErr          error
	quitDataReleaseAttempted bool
}

type quitAttempt struct {
	done chan struct{}
	err  error
}

// activeSession is the one session occupying the active slot, from
// acceptance until its wrap-up (and, after a failed final save, until a
// retry settles it). A session accepted but not yet committed has no
// kernel: its slow preparation runs without the service lock.
type activeSession struct {
	displayPosition int
	rescanPositions []int
	id              scan.ID
	requestID       string
	startedAt       time.Time
	kernel          *scan.Session
	deliverer       *recordDeliverer
	scanLock        *ScanLock
	// stopRequested: a stop arrived before the kernel existed; it is
	// applied at commit, so no stop is lost to the preparation window.
	stopRequested bool
	// rescanCancel aborts the partial-rescan source validation and stops
	// the start before the adapter, record or kernel is entered. It is
	// nil for an ordinary start, whose historical stopRequested lifecycle
	// must not change.
	rescanCancel context.CancelFunc
	// wrapped: the final checkpoint is on disk and the slot is free.
	wrapped bool
	// saveErr: the wrap-up's save failure, kept while a retry is due.
	saveErr error
	// wrapDone closes when the wrap-up goroutine finished its attempt —
	// or when a refused start rolled the session back.
	wrapDone  chan struct{}
	kernelSub *scan.Subscription
}

// StartRequest identifies one start attempt.
type StartRequest struct {
	// ID is the process-unique start request identifier the UI mints.
	// The same ID reaching the service again returns the session it
	// created — even after that session ended — instead of starting
	// another one; a different ID while the slot is occupied returns the
	// active session with a busy marker. Nothing persists request IDs:
	// a restarted process never replays a start.
	ID string
	// Target is the game window the user confirmed from the discovered
	// candidates (P-01). A discovery source refuses a request without it,
	// even when only one window is running. A source with a fixed target
	// ignores it and starts its configured target. The source re-checks
	// that the window instance still exists before accepting.
	Target *TargetCandidate
	// Rescan selects an independent partial rescan of a saved record's
	// incomplete wheel positions (P-12's first slice). The service proves
	// the source record and the selected positions before the source sees
	// the request, and refuses the start instead of falling back to a full
	// scan. Nil keeps the ordinary whole-warehouse start unchanged.
	Rescan *RescanRequest
}

// StartOutcome is what Start returns: the session the request produced
// or found, and why.
type StartOutcome struct {
	// SessionID identifies that session.
	SessionID scan.ID
	// Replayed: the request ID had already been served; SessionID is
	// the original session (which may have ended long ago).
	Replayed bool
	// Busy: the active slot is occupied right now — by this request's
	// own session or by another's — so no new session starts.
	Busy bool
}

// NewService assembles the application service. It takes over the
// data-root occupancy for the explicit-exit wrap-up; callers keep their
// own release for what the wrap-up leaves held — after a failed cleanup
// that release is the normal one at process exit, not a crash fallback
// (Close is idempotent).
func NewService(cfg Config) (*Service, error) {
	if cfg.DataLock == nil {
		return nil, errors.New("app: new service: data-root lock is nil")
	}
	if cfg.Paths.Data == "" || !filepath.IsAbs(cfg.Paths.Data) {
		return nil, fmt.Errorf("app: new service: data directory %q is not an absolute path", cfg.Paths.Data)
	}
	store := cfg.Store
	if store == nil {
		var err error
		store, err = record.Open(cfg.Paths.Data)
		if err != nil {
			return nil, fmt.Errorf("app: new service: %w", err)
		}
	}
	newRecognizer := cfg.NewRecognizer
	if newRecognizer == nil {
		newRecognizer = func() (Recognizer, error) {
			return newOCRRecognizer(cfg.Paths.Resources)
		}
	}
	shutdownOCR := cfg.ShutdownOCR
	if shutdownOCR == nil {
		shutdownOCR = recognition.Shutdown
	}
	svc := &Service{cfg: cfg, store: store, newRecognizer: newRecognizer, shutdownOCR: shutdownOCR}
	// Sources that own a stop entry (the game scan source, whose
	// sessions register a global stop hotkey) receive the service's Stop
	// here, so a hotkey-driven stop walks the same idempotent entry as
	// the UI — including the stopRequested path while a start is still
	// committing.
	if binder, ok := cfg.Source.(interface{ bindStop(func()) }); ok {
		binder.bindStop(svc.Stop)
	}
	return svc, nil
}

// DiscoverTargets enumerates the game windows the wired source offers for
// user confirmation (P-01). The window calls it only when its source
// reports TargetSelection; a source without the capability reports why.
// The raw failure is logged for diagnostics while the window shows
// user-facing copy.
func (s *Service) DiscoverTargets() (TargetDiscoveryResult, error) {
	discovery, ok := s.cfg.Source.(TargetDiscoverer)
	if !ok {
		return TargetDiscoveryResult{}, errors.New("app: the wired scan source cannot discover target windows")
	}
	result, err := discovery.DiscoverTargets()
	if err != nil {
		log.Printf("youkai: discover game windows: %v", err)
		return TargetDiscoveryResult{}, err
	}
	return result, nil
}

// admissionGatedController holds the controller's Prepare until the
// service has run its final admission check and attached the kernel to the
// active slot. scan.Start launches the producer before that check; without
// the gate a quit accepted in that window could cancel a kernel the service
// could not yet stop, while the producer had already opened input on a
// session about to be refused.
type admissionGatedController struct {
	scan.Controller
	ready <-chan struct{}
}

func (g *admissionGatedController) Prepare(ctx context.Context, h *scan.ControllerHandle) error {
	select {
	case <-ctx.Done():
		// A refusal or stop cancels the kernel while this gate is still
		// shut; the controller never starts.
		return ctx.Err()
	case <-g.ready:
	}
	return g.Controller.Prepare(ctx, h)
}

// releasableAdmissionGate preserves a controller's Releaser implementation
// through the gate. The kernel calls Release after Prepare returned or was
// cancelled, exactly as it does without the gate.
type releasableAdmissionGate struct {
	*admissionGatedController
	releaser scan.Releaser
}

func (g *releasableAdmissionGate) Release() error { return g.releaser.Release() }

// gateController wraps c so its Prepare waits for ready. The wrapper keeps
// the kernel's only optional controller interface, Releaser, intact.
func gateController(c scan.Controller, ready <-chan struct{}) scan.Controller {
	gate := &admissionGatedController{Controller: c, ready: ready}
	if rel, ok := c.(scan.Releaser); ok {
		return &releasableAdmissionGate{admissionGatedController: gate, releaser: rel}
	}
	return gate
}

// Start accepts a start request into the single active slot: it takes
// the scan occupancy, creates the session's record, creates the
// process-lifetime recognizer if this is the first start, and starts the
// session kernel. The busy and replay outcomes are protocol answers, not
// errors; errors mean the start was refused (another process holds the
// scan occupancy, no source is wired, the recognizer's resources are
// unusable, the service is quitting, or an update install is running).
//
// Acceptance occupies the slot at once — a placeholder session with the
// new identity — but the slow preparation (scan occupancy, recognizer
// creation, record creation) runs without the service lock, so
// snapshots, stops and subscriptions keep working while the first model
// load takes its time. The commit re-checks the state under the lock and
// rolls the placeholder back on any refusal.
func (s *Service) Start(req StartRequest) (StartOutcome, error) {
	if req.ID == "" {
		cause := errors.New("app: start: request id is empty")
		log.Printf("youkai: start refused: %v", cause)
		return StartOutcome{}, cause
	}
	if req.Rescan != nil {
		if err := req.Rescan.Validate(); err != nil {
			log.Printf("youkai: start refused: %v", err)
			return StartOutcome{}, fmt.Errorf("app: start: %w", err)
		}
		if _, ok := s.cfg.Source.(ScopedScanSource); !ok {
			cause := fmt.Errorf("%w", ErrRescanUnsupported)
			log.Printf("youkai: start refused: %v", cause)
			return StartOutcome{}, fmt.Errorf("app: start: %w", cause)
		}
	}
	recordID, err := record.NewRecordID()
	if err != nil {
		log.Printf("youkai: start refused: %v", err)
		return StartOutcome{}, fmt.Errorf("app: start: %w", err)
	}
	s.mu.Lock()
	if s.quitting {
		s.mu.Unlock()
		cause := errors.New("app: start: the service is quitting")
		log.Printf("youkai: start refused: %v", cause)
		return StartOutcome{}, cause
	}
	if s.updateInstalling {
		// The install ends in a restart; a scan begun now would be cut
		// short. Refusing here keeps the refusal and the snapshot's
		// start-blocked reason in agreement.
		s.mu.Unlock()
		return StartOutcome{}, errors.New("app: start: an update install is in progress")
	}
	var prev *activeSession
	if a := s.active; a != nil {
		if a.requestID == req.ID {
			// The same request again: its session, whatever its state.
			out := s.outcomeLocked(a, true)
			s.mu.Unlock()
			return out, nil
		}
		if !a.wrapped {
			// Another request's session holds the slot.
			out := s.outcomeLocked(a, false)
			s.mu.Unlock()
			return out, nil
		}
		// The previous session wrapped cleanly; this request replaces it.
		prev = a
	}
	var rescanCtx context.Context
	var rescanCancel context.CancelFunc
	if req.Rescan != nil {
		rescanCtx, rescanCancel = context.WithCancel(context.Background())
	}
	a := &activeSession{
		id:           scan.ID(recordID),
		requestID:    req.ID,
		startedAt:    nowUTC(),
		wrapDone:     make(chan struct{}),
		rescanCancel: rescanCancel,
	}
	s.active = a
	s.notifyLocked()
	s.mu.Unlock()

	// abort rolls the placeholder back and restores prev. Only the
	// goroutine that placed the placeholder calls it, exactly once.
	abort := func(cause error) (StartOutcome, error) {
		if rescanCancel != nil {
			rescanCancel()
		}
		s.mu.Lock()
		if s.active == a {
			s.active = prev
		}
		close(a.wrapDone) // a concurrent Quit may be waiting on it
		s.notifyLocked()
		s.mu.Unlock()
		log.Printf("youkai: scan %s refused (request %q): %v", recordID, req.ID, cause)
		return StartOutcome{}, fmt.Errorf("app: start: %w", cause)
	}

	if s.cfg.Source == nil {
		return abort(errors.New("no scan source is wired"))
	}
	var spec ScanSpec
	if req.Rescan != nil {
		if err := rescanCtx.Err(); err != nil {
			return abort(err)
		}
		sourceShell, err := s.validateRescanSource(rescanCtx, *req.Rescan)
		if err != nil {
			return abort(err)
		}
		if err := rescanCtx.Err(); err != nil {
			return abort(err)
		}
		scoped, ok := s.cfg.Source.(ScopedScanSource)
		if !ok {
			return abort(fmt.Errorf("%w", ErrRescanUnsupported))
		}
		spec, err = scoped.NewScanForRescan(req.Target, *req.Rescan)
		if err != nil {
			return abort(err)
		}
		if err := rescanCtx.Err(); err != nil {
			return abort(err)
		}
		if err := validateRescanSpec(spec, *req.Rescan, sourceShell); err != nil {
			return abort(err)
		}
	} else if req.Target != nil {
		targeted, ok := s.cfg.Source.(TargetScanSource)
		if !ok {
			return abort(errors.New("the wired scan source does not accept a confirmed target"))
		}
		spec, err = targeted.NewScanForTarget(*req.Target)
	} else {
		spec, err = s.cfg.Source.NewScan()
	}
	if err != nil {
		return abort(err)
	}
	if err := spec.validate(); err != nil {
		return abort(err)
	}
	// The declared range decides the starting coverage conclusion before any
	// traversal runs. A partial rescan is partial even when its precheck
	// never starts; a full scan keeps the historical "unknown" until the
	// adapter reports evidence. Damaged partial-rescan data is refused here
	// rather than treated as a full range.
	if ScanScopeDamaged(spec.Scope) {
		return abort(errors.New("declared scan scope has invalid partial-rescan data"))
	}
	plan, err := ParseScanPlan(spec.Scope)
	if err != nil {
		return abort(fmt.Errorf("declared scan scope: %w", err))
	}
	initialCoverage := record.Coverage{Status: record.CoverageUnknown}
	if !plan.Full() {
		initialCoverage.Status = record.CoveragePartial
	}
	if req.Rescan != nil {
		if err := rescanCtx.Err(); err != nil {
			return abort(err)
		}
	}
	// The scan occupancy comes first: another youkai process of this OS
	// user must refuse here, before any work begins. The placeholder
	// already owns the in-process slot, so no other start can race for
	// it while this one holds the lock file.
	scanLock, err := s.cfg.DataLock.AcquireScanLock()
	if err != nil {
		return abort(err)
	}
	rollback := func(cause error) (StartOutcome, error) {
		if err := scanLock.Close(); err != nil {
			log.Printf("youkai: release scan occupancy after a refused start: %v", err)
		}
		return abort(cause)
	}
	if req.Rescan != nil {
		if err := rescanCtx.Err(); err != nil {
			return rollback(err)
		}
	}
	// The recognizer is created on the first start and reused for the
	// process lifetime; a failed creation leaves it unset so the next
	// start retries it.
	s.mu.Lock()
	recognizer := s.recognizer
	s.mu.Unlock()
	if recognizer == nil {
		rec, err := s.newRecognizer()
		if err != nil {
			return rollback(fmt.Errorf("create recognizer: %w", err))
		}
		if rec == nil {
			return rollback(errors.New("create recognizer: factory returned nil"))
		}
		recognizer = rec
		s.mu.Lock()
		if s.recognizer == nil {
			s.recognizer = rec
		}
		s.mu.Unlock()
	}
	if req.Rescan != nil {
		if err := rescanCtx.Err(); err != nil {
			return rollback(err)
		}
	}
	if err := s.store.CreateRecord(recordID); err != nil {
		return rollback(err)
	}
	// discardRecord removes the record directory this start just created
	// when a later step refuses the session. It holds no checkpoint, so
	// keeping it would list an unrecoverable record in history. A deletion
	// failure is logged without replacing the refusal the caller sees.
	discardRecord := func(cause error) (StartOutcome, error) {
		if _, err := s.store.DeleteRecord(recordID); err != nil {
			log.Printf("youkai: delete the refused session's record %s: %v", recordID, err)
		}
		return rollback(cause)
	}
	if req.Rescan != nil {
		if err := rescanCtx.Err(); err != nil {
			return discardRecord(err)
		}
	}
	shell := record.SessionShell{
		SessionID: recordID,
		Game:      spec.Game,
		Entity:    spec.Entity,
		Client:    spec.Client,
		Locale:    spec.Locale,
		Scope:     append(json.RawMessage(nil), spec.Scope...),
		StartedAt: a.startedAt,
		// The development source verifies no traversal, so no coverage
		// conclusion is claimed; the game adapter of M2 owns coverage
		// evidence, and recovery never upgrades a conclusion. A scoped
		// session starts partial because it never covers the whole
		// warehouse, even if preparation stops before its first position.
		Coverage: initialCoverage,
	}
	deliverer := newRecordDeliverer(s.store, shell, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.notifyLocked()
	})
	deliverer.batchEvidence = s.cfg.Storage.BatchEvidence
	deliverer.cacheLiveSnapshot = s.cfg.Storage.SavedSnapshot
	deliverer.admitPipeline = s.cfg.Storage.AdmissionPipeline
	var persistAdmission func(scan.Seq, any) error
	if deliverer.admitPipeline {
		persistAdmission = deliverer.persistAdmission
	}
	// A controller whose traversal reports the range it observed during
	// preparation (T5 §3) gets the deliverer's sink wired in before the
	// session starts, so the observed range reaches the record.
	if relay, ok := spec.Controller.(scopeRelay); ok {
		relay.SetScopeSink(deliverer.observeScope)
	}
	if relay, ok := spec.Controller.(positionRelay); ok {
		relay.SetPositionSink(func(position int) { s.observeDisplayPosition(a, position) })
	}
	ready := make(chan struct{})
	kernel, err := scan.Start(scan.Config{
		ID:       scan.ID(recordID),
		Capacity: scanPipelineCapacity,
		Workers:  recognitionWorkerCount(),
		// The gate keeps the producer from preparing, and therefore from
		// opening input, until the commit below admits the session and
		// attaches the kernel the service can cancel.
		Controller: gateController(spec.Controller, ready),
		Recognizer: recognizer,
		Deliverer:  deliverer,
		// Evidence persistence precedes recognition in both modes.
		OnAdmit:          deliverer.Admitted,
		PersistAdmission: persistAdmission,
	})
	if err != nil {
		return discardRecord(err)
	}
	if req.Rescan != nil {
		if err := rescanCtx.Err(); err != nil {
			kernel.Cancel()
			<-kernel.Done()
			return discardRecord(err)
		}
	}

	// Commit under the lock: a quit that began during the preparation
	// refuses the session instead of racing it, so the refusal and the
	// snapshot's start-blocked reason stay in agreement. An install cannot
	// begin beside this placeholder (BeginUpdateInstall refuses an
	// unwrapped active session); the check below keeps the commit safe if
	// that admission rule ever changes.
	s.mu.Lock()
	var refused error
	switch {
	case s.quitting:
		refused = errors.New("the service began quitting while preparing")
	case s.updateInstalling:
		refused = errors.New("an update install began while preparing")
	case s.active != a:
		refused = errors.New("the active slot was taken while preparing")
	case req.Rescan != nil && rescanCtx.Err() != nil:
		refused = rescanCtx.Err()
	}
	if refused != nil {
		s.mu.Unlock()
		// The producer is still at the gate; cancelling the kernel unblocks
		// it through the context, so no controller operation starts.
		kernel.Cancel()
		<-kernel.Done()
		return discardRecord(refused)
	}
	a.kernel = kernel
	a.deliverer = deliverer
	a.scanLock = scanLock
	if plan.RescanOf != "" {
		a.rescanPositions = plan.Positions
	}
	if prev != nil {
		prev.kernelSub.Close()
	}
	a.kernelSub = kernel.Subscribe()
	if a.stopRequested {
		// A stop or exit arrived while the session was still preparing; it
		// applies to this session, whose input never opened. Cancel before
		// opening the gate so the controller cannot enter Prepare.
		kernel.Cancel()
	} else {
		// The kernel is attached and stopRequested is clear: the producer
		// may now leave the gate and prepare.
		close(ready)
	}
	go s.forwardKernel(a)
	go s.wrapUp(a)
	s.notifyLocked()
	s.mu.Unlock()
	log.Printf("youkai: scan %s accepted (request %q)", recordID, req.ID)
	return StartOutcome{SessionID: a.id}, nil
}

// outcomeLocked builds the replay or busy answer for a's session.
// Callers hold mu.
func (s *Service) outcomeLocked(a *activeSession, replayed bool) StartOutcome {
	return StartOutcome{SessionID: a.id, Replayed: replayed, Busy: !a.wrapped}
}

// Stop requests a user stop of the active session: idempotent, and a
// pure forward to the kernel's Cancel — the stop's effect (closing input
// permission, marking queued work unprocessed, terminating in-flight
// recognition) belongs to the kernel, and saving is never cancelled by
// it.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.active
	if a == nil {
		return
	}
	if a.rescanCancel != nil {
		// A partial-rescan proof reads the source record before the
		// adapter or a record exists; a stop must cancel that read
		// instead of letting the start continue behind the UI.
		a.rescanCancel()
	}
	if a.kernel != nil {
		a.kernel.Cancel()
		return
	}
	// The session is still preparing: remember the stop and apply it at
	// commit, so no stop is lost to the preparation window.
	a.stopRequested = true
}

// Snapshot is the authoritative state of the scan side at one service
// revision: the active (or last) session's kernel snapshot plus the
// saving progress. Notifications only mean "something changed";
// subscribers re-fetch this and discard what they have already seen.
func (s *Service) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *Service) snapshotLocked() Snapshot {
	snap := Snapshot{Revision: s.revision}
	if a := s.active; a != nil {
		snap.SessionID = a.id
		snap.Busy = !a.wrapped
		if snap.Busy {
			snap.RescanPositions = append([]int(nil), a.rescanPositions...)
		}
		if a.deliverer != nil {
			st := a.deliverer.status()
			snap.SavedCount = st.saved
			snap.SavePending = st.pending
			snap.FinalSaveFailures = st.finalFailures
			if st.err != nil {
				snap.SaveError = st.err.Error()
			}
		}
		// Read the kernel after the deliverer so the captured count includes
		// any admissions already present in the saved generation above.
		if a.kernel != nil {
			snap.Scan = a.kernel.Snapshot()
		} else {
			// Accepted but not yet started: the prechecks (scan
			// occupancy, recognizer resources, the record) run here.
			snap.Scan = scan.Snapshot{SessionID: a.id, Revision: 1, Phase: scan.PhasePreparing}
		}
	}
	if a := s.active; a != nil && !a.wrapped && snap.Scan.Phase == scan.PhaseCapturing {
		snap.DisplayPosition = a.displayPosition
	}
	snap.StartBlocked = s.startBlockedLocked()
	return snap
}

// startBlockedLocked names the service's part of why a start would not
// begin a new session now. Callers hold mu.
func (s *Service) startBlockedLocked() StartBlockedReason {
	switch {
	case s.quitting:
		return StartBlockedQuitting
	case s.updateInstalling:
		return StartBlockedUpdateInstall
	case s.active != nil && !s.active.wrapped && s.active.saveErr != nil:
		// The wrap-up's final save failed. A batch save failure during
		// capturing is not this reason: that session has not reached its
		// wrap-up yet, so it reports occupied until the final attempt
		// either succeeds (the slot frees) or fails (this reason).
		return StartBlockedSaveRetry
	case s.active != nil && !s.active.wrapped:
		return StartBlockedOccupied
	default:
		return StartBlockedNone
	}
}

// StartBlockedReason names why the service would not begin a new session
// right now. It is the service's part of the start button's explanation;
// the UI adds the reasons it owns — unsaved review edits, an export or a
// review save in flight.
type StartBlockedReason string

const (
	// StartBlockedNone: nothing service-side blocks a start.
	StartBlockedNone StartBlockedReason = ""
	// StartBlockedOccupied: the previous session still occupies the
	// active slot and has not wrapped up — it may be preparing, capturing,
	// or in its wrap-up. The start surface only ever displays this for an
	// unwrapped previous session, where its copy reads "the previous scan
	// is still wrapping up".
	StartBlockedOccupied StartBlockedReason = "occupied"
	// StartBlockedSaveRetry: the previous session's final save failed and
	// waits for a retry; unsaved results forbid a new session.
	StartBlockedSaveRetry StartBlockedReason = "saveRetry"
	// StartBlockedUpdateInstall: an update install is in progress and the
	// process is about to restart.
	StartBlockedUpdateInstall StartBlockedReason = "updateInstall"
	// StartBlockedQuitting: the explicit-exit wrap-up began; starts are
	// refused for the rest of the process.
	StartBlockedQuitting StartBlockedReason = "quitting"
)

// Snapshot is the service's authoritative state. Scan carries the
// kernel's snapshot, zero when no session ever started.
type Snapshot struct {
	// DisplayPosition is ephemeral UI progress: 0 unknown, otherwise 1–6.
	// It is deliberately absent from scan, records and export entities.
	DisplayPosition int
	// RescanPositions holds the accepted plan for an active rescan.
	RescanPositions []int
	// SessionID identifies the session this snapshot describes; empty
	// when the service has never started one.
	SessionID scan.ID
	// Revision increases on every change — kernel events, save state,
	// slot transitions. The pair (SessionID, Revision) is what a
	// subscriber compares to discard stale reads.
	Revision uint64
	// Busy: the active slot is occupied; a start would not begin a new
	// session now.
	Busy bool
	// SavedCount is the number of item records in the newest saved
	// checkpoint generation, including any still being recognized.
	SavedCount int
	// SavePending: terminal content exists that no saved generation
	// covers — a batch in flight, or a failed save awaiting retry.
	SavePending bool
	// SaveError is the unresolved save failure's text, empty while
	// clean.
	SaveError string
	// FinalSaveFailures counts the failed save attempts of the session's
	// wrap-up: the final generation and every retry after it. It stays
	// zero while no wrap-up save failed; the first failure makes it 1 and
	// each failed retry increments it. A successful retry stops it from
	// growing but keeps the history. Notification code uses "the first
	// failure is 1" to notify once per wrap-up (Q-04 option A).
	FinalSaveFailures int
	// StartBlocked is the service's part of why a start would not begin
	// a new session now; the UI adds the reasons it owns.
	StartBlocked StartBlockedReason
	// Scan is the kernel's authoritative snapshot of the session.
	Scan scan.Snapshot
}

// Notification tells a subscriber that the service's state changed; it
// carries no state of its own. Notifications coalesce: a slow subscriber
// misses intermediate ones and still sees the latest revision on the
// next snapshot.
type Notification struct {
	SessionID scan.ID
	Revision  uint64
}

// Subscription is one registered change listener of the service.
type Subscription struct {
	Initial Snapshot
	Changes <-chan Notification

	s      *Service
	ch     chan Notification
	closed bool
}

// Subscribe registers a change listener and returns the authoritative
// snapshot at subscription time. Close removes it; reading Changes
// afterwards yields the buffered remainder and then the closed channel.
func (s *Service) Subscribe() *Subscription {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan Notification, 1)
	sub := &Subscription{
		Initial: s.snapshotLocked(),
		Changes: ch,
		s:       s,
		ch:      ch,
	}
	s.subs = append(s.subs, sub)
	return sub
}

// Close removes the subscription. It is safe to call more than once.
func (sub *Subscription) Close() {
	s := sub.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub.closed {
		return
	}
	sub.closed = true
	for i, cur := range s.subs {
		if cur == sub {
			s.subs = append(s.subs[:i], s.subs[i+1:]...)
			break
		}
	}
	close(sub.ch)
}

// notifyLocked bumps the revision and notifies every subscriber without
// blocking. Callers hold mu.
func (s *Service) notifyLocked() {
	s.revision++
	n := Notification{Revision: s.revision}
	if s.active != nil {
		n.SessionID = s.active.id
	}
	for _, sub := range s.subs {
		select {
		case sub.ch <- n:
		default:
		}
	}
}

// forwardKernel forwards the kernel's coalesced notifications into the
// service's own stream for as long as a's subscription lives.
func (s *Service) forwardKernel(a *activeSession) {
	for range a.kernelSub.Changes {
		s.mu.Lock()
		if s.active != a {
			s.mu.Unlock()
			return
		}
		s.notifyLocked()
		s.mu.Unlock()
	}
}

// wrapUp waits for the session to end, persists the final checkpoint and
// releases the scan occupancy: the process stopped operating the game
// the moment the kernel sealed, so the occupancy frees now rather than
// at process exit. The slot itself stays occupied until the final save
// succeeded — unsaved results forbid a new session.
func (s *Service) wrapUp(a *activeSession) {
	<-a.kernel.Done()
	final := a.kernel.Snapshot()
	logSessionTrigger(a.id, final)
	err := a.deliverer.finish(final)
	a.releaseScanLock()
	s.mu.Lock()
	if err != nil && a.wrapped {
		// A retry persisted the final generation while this attempt was
		// failing. The newer success is the outcome: do not revive the
		// stale failure, which would keep the slot occupied and make Quit
		// refuse an exit whose save is already complete.
		a.saveErr = nil
		log.Printf("youkai: scan %s ended (%s): final save completed on a concurrent retry",
			a.id, final.End)
	} else if err != nil {
		a.saveErr = err
		log.Printf("youkai: scan %s ended (%s): final save failed: %v (retry available)",
			a.id, final.End, err)
	} else {
		a.saveErr = nil
		if !a.wrapped {
			a.wrapped = true
			log.Printf("youkai: scan %s ended (%s): %d captured, %d produced, %d unprocessed; checkpoint %s",
				a.id, final.End, final.Counts.Captured, final.Counts.Produced, final.Counts.Unprocessed,
				filepath.Join(s.cfg.Paths.Data, "sessions", string(a.id), "checkpoints",
					fmt.Sprintf("%d.json", a.deliverer.generation())))
		}
	}
	close(a.wrapDone)
	a.kernelSub.Close()
	s.notifyLocked()
	s.mu.Unlock()
}

func (a *activeSession) releaseScanLock() {
	if err := a.scanLock.Close(); err != nil {
		log.Printf("youkai: scan %s: release scan occupancy: %v", a.id, err)
	}
}

// logSessionTrigger writes the sealed session's first stop trigger and
// the faults recorded after it. The checkpoint's termination keeps only
// the kind, code and phase, so without this line a field failure such as
// focusLost or navigationMismatch leaves no explanation of its own.
func logSessionTrigger(id scan.ID, final scan.Snapshot) {
	if t := final.Trigger; t != nil {
		log.Printf("youkai: scan %s stop trigger: kind=%s code=%s phase=%s message=%q params=%v",
			id, t.Kind, t.Code, t.Phase, t.Message, t.Params)
	}
	for _, f := range final.Faults {
		log.Printf("youkai: scan %s later fault: code=%s phase=%s message=%q", id, f.Code, f.Phase, f.Message)
	}
}

// RetrySave re-attempts the pending persistence of the active session
// after a save failure by writing a new checkpoint of the persisted
// evidence and results. It is a no-op while nothing failed. A successful
// retry of a failed final save frees the active slot.
func (s *Service) RetrySave() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writesClosed {
		return ErrServiceClosing
	}
	a := s.active
	if a == nil || a.deliverer == nil || !a.deliverer.failed() {
		return nil
	}
	if err := a.deliverer.retry(); err != nil {
		s.notifyLocked()
		return err
	}
	if a.deliverer.settled() && !a.wrapped {
		// The failed final save is now complete: the wrap-up's own
		// attempt failed, this retry wrote the final generation. It can
		// win before wrapUp releases the lock, so release it here too
		// before publishing an available slot.
		a.releaseScanLock()
		a.wrapped = true
		a.saveErr = nil
		log.Printf("youkai: scan %s: final checkpoint saved on retry (generation %d)",
			a.id, a.deliverer.generation())
	}
	s.notifyLocked()
	return nil
}

// BeginUpdateInstall admits an update install at the service's single
// admission boundary. The update flow owns the install and calls this
// before any download work; the service cannot observe it otherwise.
//
// The check runs under the same lock as Start: a session that already
// occupies the active slot — still preparing, capturing, wrapping up its
// final save, or waiting for a save retry — refuses the install, and an
// admitted install makes Start refuse until EndUpdateInstall. The UI's
// snapshot can lag this boundary, so its disabled button alone cannot
// keep an install from starting beside an accepted scan.
func (s *Service) BeginUpdateInstall() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.quitting:
		return errors.New("app: update install: the service is quitting")
	case s.updateInstalling:
		// The caller already owns the admission; no second notification.
		return nil
	case s.active != nil && !s.active.wrapped:
		return errors.New("app: update install: the active scan session has not finished saving")
	}
	s.updateInstalling = true
	s.notifyLocked()
	return nil
}

// EndUpdateInstall releases the install admission after a failed or
// cancelled install, so scans can start again. A successful install keeps
// it: the process restarts into the installed version instead.
func (s *Service) EndUpdateInstall() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.updateInstalling {
		return
	}
	s.updateInstalling = false
	s.notifyLocked()
}

// ListRecords lists the saved records below the data root, newest save
// first, for the reopen flow of the UI.
func (s *Service) ListRecords() ([]record.RecordInfo, error) {
	return s.store.ListRecords()
}

// LoadRecord loads one saved record: the newest checkpoint generation
// that verifies, with the record package's recovery semantics applied —
// entries the crash left queued or running come back interrupted, and a
// coverage conclusion is never upgraded.
func (s *Service) LoadRecord(recordID string) (*record.Recovery, error) {
	return s.store.Load(recordID)
}

// stopForQuit closes admission and cancels input without joining work.
func (s *Service) stopForQuit(sealWrites bool) *activeSession {
	s.mu.Lock()
	s.writesSealed = s.writesSealed || sealWrites
	s.quitting = true
	if !s.writesClosed {
		s.drainErr = nil
	}
	s.writesClosed = true
	a := s.active
	var kernel *scan.Session
	if a != nil {
		a.stopRequested = true
		if a.rescanCancel != nil {
			a.rescanCancel()
		}
		kernel = a.kernel
	}
	s.notifyLocked()
	s.mu.Unlock()
	if kernel != nil {
		kernel.Cancel()
	}
	return a
}

// PrepareExplicitExit closes scan admission and stops the active
// session's input before an explicit exit waits for in-flight update or
// export work. The scan must not keep operating the game while that wait
// runs. Quit later joins the accepted writes and the final save; calling
// it again after this preparation is harmless, and a failed exit keeps
// admission closed exactly as Quit does.
func (s *Service) PrepareExplicitExit() { s.stopForQuit(false) }

// PrepareSystemTermination stops input and admission before the native
// preparation on the UI thread. It never waits for finalization; Quit
// joins the accepted work after native main-queue dependencies are safe.
func (s *Service) PrepareSystemTermination() { s.stopForQuit(true) }

// Quit stops new writes and input, joins accepted writes and scan saving,
// then closes OCR and releases the data root. Run it off the UI thread,
// except after PrepareSystemTermination and native preparation in the
// irrevocable OS callback. An explicit exit may call PrepareExplicitExit
// first so the session stops before the UI waits for other pending work;
// this call repeats that step. Concurrent calls join the same attempt.
// A failed save retains the root and permits repair/retry. A failed OCR
// teardown stays cached and retains the root for viewing and saving.
func (s *Service) Quit() error {
	s.quitMu.Lock()
	if current := s.quitAttempt; current != nil {
		s.quitMu.Unlock()
		<-current.done
		return current.err
	}
	current := &quitAttempt{done: make(chan struct{})}
	s.quitAttempt = current
	s.quitMu.Unlock()
	err := s.quit()
	s.quitMu.Lock()
	current.err = err
	s.quitAttempt = nil
	close(current.done)
	s.quitMu.Unlock()
	return err
}

func (s *Service) quit() error {
	a := s.stopForQuit(false)
	// A failed exit keeps the root and permits repair saves again. Starts
	// stay refused, and cleanup keeps its existing failure-state contract.
	defer func() {
		if !s.quitDataReleaseAttempted {
			s.mu.Lock()
			if !s.writesSealed {
				s.writesClosed = false
			}
			s.mu.Unlock()
		}
	}()
	drainErr := s.waitForAcceptedWrites()
	if a != nil {
		<-a.wrapDone
		s.mu.Lock()
		saveErr := a.saveErr
		s.mu.Unlock()
		if saveErr != nil {
			drainErr = errors.Join(drainErr, fmt.Errorf("scan %s still has an unsaved result: %w", a.id, saveErr))
		}
	}
	if drainErr != nil {
		return fmt.Errorf("app: quit: an accepted write failed: %w (retry the save, then quit again)", drainErr)
	}
	if s.quitTeardownDone {
		return s.quitTeardownErr
	}
	err := s.teardown()
	s.quitTeardownDone = true
	s.quitTeardownErr = err
	return err
}

// teardown runs the exit sequence exactly once: recognizer close, OCR
// environment shutdown, data-root release. The recognizer closes only
// after every session ended — its Recognize calls run on session
// workers, which the wrap-up already joined — and the data-root
// occupancy goes last, after which nothing below the root may be written
// again.
//
// A failed recognizer close or OCR shutdown deliberately leaves the
// data-root occupancy held: the failed exit lets the user keep viewing
// and saving results, so releasing the root here would let another
// process take it and write concurrently. The release then belongs to the
// process exit — the entry point's deferred DataRootLock.Close, or the OS
// after the process is gone — unless the explicit exit is the installed
// update's restart, whose handoff in OnQuit releases the root before the
// new process starts. The error is still returned so the caller can offer
// the explicit exit.
func (s *Service) teardown() error {
	s.mu.Lock()
	rec := s.recognizer
	s.recognizer = nil
	s.mu.Unlock()
	var errs []error
	if rec != nil {
		if err := rec.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close recognizer: %w", err))
		}
	}
	if err := s.shutdownOCR(); err != nil {
		errs = append(errs, fmt.Errorf("shut down the OCR environment: %w", err))
	}
	if len(errs) > 0 {
		err := errors.Join(errs...)
		log.Printf("youkai: exit wrap-up: %v (data-root occupancy kept for the restart handoff or process exit)", err)
		return err
	}
	s.quitDataReleaseAttempted = true
	if err := s.cfg.DataLock.Close(); err != nil {
		errs = append(errs, fmt.Errorf("release the data-root occupancy: %w", err))
	}
	err := errors.Join(errs...)
	if err != nil {
		log.Printf("youkai: exit wrap-up: %v", err)
	} else {
		log.Printf("youkai: exit wrap-up complete")
	}
	return err
}

// observeDisplayPosition accepts early producer events before Start commits
// its kernel, while rejecting stale sessions and all known wrap-up events.
func (s *Service) observeDisplayPosition(a *activeSession, position int) {
	if position < 0 || position > 6 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != a || a.wrapped {
		return
	}
	if a.kernel != nil {
		phase := a.kernel.Snapshot().Phase
		if phase == scan.PhaseFinalizing || phase == scan.PhaseEnded {
			return
		}
	}
	if a.displayPosition == position {
		return
	}
	a.displayPosition = position
	s.notifyLocked()
}

// recognitionWorkerCount sizes the concurrent OCR worker pool for a scan
// session while leaving CPU headroom for the game process.
func recognitionWorkerCount() int {
	n := runtime.GOMAXPROCS(0) / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}
