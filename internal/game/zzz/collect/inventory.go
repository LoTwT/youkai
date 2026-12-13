package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/scan"
)

// Inventory is the ZZZ drive-disc inventory traversal (T5): the
// navigation state machine over a calibrated layout and a page matcher.
// The macOS cloud client shows the warehouse as one page — list, detail
// pane and wheel share the frame — so a visit selects a disc, waits for
// the selection and the detail to settle in the same page, captures and
// attributes the detail to the clicked target, admits, and moves on; no
// close step exists. Scrolls advance only on verified position
// correspondences; the walk completes only on independent end evidence.
//
// One Inventory serves one session (the controller's Traversal factory
// builds a fresh one per start); Precheck and Collect run on the
// producer goroutine in that order.
type Inventory struct {
	positionSink func(int)
	// positions limits the walk to selected wheel positions (a partial
	// rescan). Empty is the historical full range. SetScanPositions is the
	// only writer, so an empty selection cannot be mistaken for "all".
	positions []int
	// Layout is the calibrated anchor set; see Layout. Empty or
	// inconsistent anchors make Precheck fail with anchorsMissing.
	Layout Layout
	// Matcher is the page evidence engine; nil takes Uncalibrated,
	// whose every verdict is “cannot determine”.
	Matcher Matcher
	// fastStorageScroll enables regional scroll matching and early confirmation of a proven bottom rebound.
	fastStorageScroll bool
	// focusedStorageDetail enables regional pre-click checks and focused detail attribution.
	focusedStorageDetail bool
	// nativeClient, when non-zero and different from Layout.Image, adapts the
	// session onto the canonical Layout.Image canvas while mapping dispatched
	// coordinates back to native client pixels.
	nativeClient image.Point
	// RequirePanelRangeProof enables the reset and S effect gates for a
	// profile with calibrated PanelEvidence.Range. The legacy path can
	// collect observations with unproven range and partial coverage.
	RequirePanelRangeProof bool
	// EnableBoundedRecovery opts a validated profile into the stage 5 paths.
	// Range proof is also required. Shipping profiles keep this off until
	// their own recovery sequences and timing have been verified.
	EnableBoundedRecovery bool
	// Project converts an admitted capture before it reaches the kernel.
	// The traversal cannot import the application's projection (that
	// would cycle collect → app), so the caller injects it. Nil admits
	// the Observation unchanged.
	Project func(Observation) (any, error)
	// DiagnosticDir, when non-empty, receives failure diagnostics for a
	// scroll wait that stopped the walk: a bounded frame sequence plus a
	// manifest in a timestamped subdirectory, so a field failure can be
	// re-examined against the matcher's thresholds. The artifacts, limits
	// and retention policy are described in docs/development.md's
	// "扫描耗时诊断" section. It is observation only: write failures are
	// logged and swallowed. Empty disables the dumps.
	DiagnosticDir string

	// ActionBudget bounds one action's whole effect-and-settle wait —
	// from the dispatch to the stable expected verdict. Zero takes the
	// default.
	ActionBudget time.Duration
	// ScrollBudget bounds a scroll's settle wait after the drag. It is
	// longer than ActionBudget because a 1200ms drag plus inertial
	// settling outlasts a click. Zero takes the default. The default was
	// raised to 5s after a field scroll displaced four rows but did not
	// settle within the former 3s budget (T5 §5). It must cover the
	// scroll timing profile's MotionStartBudget: F7 measured a drag's
	// motion becoming observable only ~1s after the action, so stillness
	// inside that window is not evidence the drag failed.
	ScrollBudget time.Duration
	// ScrollTiming is the client's scroll timing profile (decision §4.3
	// K2, F7): the settle window measured from the first observed movement
	// and the consecutive settle confirmations required. Nil takes the
	// macOS cloud profile. It only widens the settle wait for a motion
	// observed near the budget's end; it never shortens the ScrollBudget.
	ScrollTiming *ScrollTiming
	// ScrollNow supplies awaitScroll's clock; nil takes time.Now. Scripted
	// traversal tests inject a frame-driven clock so a slow matcher pass
	// cannot consume a wall-clock budget and change the scroll verdict.
	// When set, the frame request uses the caller's context instead of a
	// real-time deadline; the frame-driven clock still bounds the wait.
	ScrollNow func() time.Time
	// StableFrames is the consecutive same-verdict observation count that
	// counts as settled. Zero takes the default.
	StableFrames int
	// DetailStableSpan is the wall-clock span over which the detail pane
	// must stay unchanged after a selection transition (or before an
	// initial read). Wall-clock, not Frame.ArrivedAt: platform idle
	// confirmations (Reused) carry the last fresh frame's arrival time.
	// Zero takes DefaultDetailStableSpan; negative disables the span check
	// (tests use that to keep scripted sequences fast).
	DetailStableSpan time.Duration
	// MaxRetries bounds re-dispatches of one action whose effect the
	// evidence showed never happened (the pre-action page still held at
	// the deadline). Zero takes the default; negative disables retries —
	// the first ineffective action already stops the walk.
	MaxRetries int
	// RecheckEvery paces re-observation after an idle (Reused) frame.
	// Zero takes the default.
	RecheckEvery time.Duration

	// boundGeometry is the session's baseline geometry version Precheck
	// bound the anchors to; Collect's every input names it and every
	// evidence frame must carry it.
	boundGeometry platform.GeometryVersion
	// scope is the live observed-range report; observedScope is its
	// marshaled form, replaced after every scope change so the controller
	// can relay the final facts after Collect.
	scope         scopePayload
	observedScope json.RawMessage
	// sortChecks and sortVerifiedChecks count every opened filter panel
	// and those whose sort region matched the reference. One mismatch
	// keeps the session's sort unverified: a mid-scan change must not be
	// averaged away.
	sortChecks         int
	sortVerifiedChecks int
}

// Traversal pacing and bound defaults. The detail window's provisional
// value comes from the sample round's click-to-detail timings (change
// starts at 167–212ms, settles at 374–415ms; T5 §4).
const (
	DefaultActionBudget     = 2 * time.Second
	DefaultScrollBudget     = 5 * time.Second
	DefaultStableFrames     = 3
	DefaultDetailStableSpan = 200 * time.Millisecond
	DefaultMaxRetries       = 2
	DefaultRecheckEvery     = 20 * time.Millisecond
)

// Observed-scope vocabulary. Complete coverage needs a full, continuous
// traversal with range and sort evidence at all six positions.
const (
	scopeSortUnverified   = "unverified"
	scopeSortVerified     = "verified"
	scopeCoverageUnknown  = "unknown"
	scopeCoveragePartial  = "partial"
	scopeCoverageComplete = "complete"
	scopePositionCount    = 6
)

func (inv *Inventory) actionBudget() time.Duration {
	if inv.ActionBudget > 0 {
		return inv.ActionBudget
	}
	return DefaultActionBudget
}

func (inv *Inventory) scrollBudget() time.Duration {
	if inv.ScrollBudget > 0 {
		return inv.ScrollBudget
	}
	return DefaultScrollBudget
}

// scrollNow is awaitScroll's clock. The injected clock exists for scripted
// tests, which advance it by frames instead of depending on matcher speed.
func (inv *Inventory) scrollNow() time.Time {
	if inv.ScrollNow != nil {
		return inv.ScrollNow()
	}
	return time.Now()
}

// scrollFrameContext bounds one frame request. A scripted test clock owns
// the wait's deadline by frame count, so its context must not cancel on
// wall-clock time; production keeps the real deadline.
func scrollFrameContext(ctx context.Context, deadline time.Time, injectedClock bool) (context.Context, context.CancelFunc) {
	if injectedClock {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline)
}

// scrollTiming returns the client's scroll timing profile; nil takes the
// macOS cloud default (decision §4.3 K2, F7). The profile governs when the
// settle window runs and how many consecutive confirmations commit a
// candidate; it never shortens the plain scroll budget.
func (inv *Inventory) scrollTiming() ScrollTiming {
	if inv.ScrollTiming != nil {
		if err := inv.ScrollTiming.validate(); err == nil {
			return *inv.ScrollTiming
		}
	}
	return MacCloudScrollTiming()
}

func (inv *Inventory) stableFrames() int {
	if inv.StableFrames > 0 {
		return inv.StableFrames
	}
	return DefaultStableFrames
}

func (inv *Inventory) detailStableSpan() time.Duration {
	if inv.DetailStableSpan < 0 {
		return 0
	}
	if inv.DetailStableSpan > 0 {
		return inv.DetailStableSpan
	}
	return DefaultDetailStableSpan
}

func (inv *Inventory) maxRetries() int {
	if inv.MaxRetries < 0 {
		return 0
	}
	if inv.MaxRetries > 0 {
		return inv.MaxRetries
	}
	return DefaultMaxRetries
}

func (inv *Inventory) recheckEvery() time.Duration {
	if inv.RecheckEvery > 0 {
		return inv.RecheckEvery
	}
	return DefaultRecheckEvery
}

func (inv *Inventory) matcher() Matcher {
	if inv.Matcher != nil {
		return inv.Matcher
	}
	return Uncalibrated{}
}

// Observation is what the inventory traversal admits into the pipeline:
// one captured detail frame and the navigation evidence behind its
// admission. The kernel carries it opaque to the recognizer and the
// persistence layer; the fields align with the scan JSON contract's
// capture record (frameId, frameReceivedAt, geometryRevision,
// visitIndex, viewportIndex, row, column, association).
type Observation struct {
	// Image is the captured frame; ownership moves to the kernel at
	// admission. Not serialized — the pixels live in the record's
	// evidence files once the recognition pipeline's wiring persists
	// them (4b).
	Image *image.RGBA `json:"-"`
	// Content is the frame's valid content region, in Image pixels.
	Content image.Rectangle `json:"content"`
	// FrameID, ArrivedAt and Geometry are the capture's provenance:
	// which frame, when it reached the platform, under which geometry.
	FrameID   uint64                   `json:"frameId"`
	ArrivedAt time.Time                `json:"frameReceivedAt"`
	Geometry  platform.GeometryVersion `json:"geometryRevision"`
	// Viewport, Row and Column locate the visit in the traversal
	// ledger's terms (0-based viewport and grid coordinates). Viewport
	// restarts at 0 for every wheel position; Position says which
	// position the visit belongs to.
	Viewport int `json:"viewportIndex"`
	Row      int `json:"row"`
	Column   int `json:"column"`
	// Position is the wheel position (1..6) this visit belongs to on the
	// old warehouse page, or the card/detail-confirmed slot on the drive
	// storage page.
	Position int `json:"position"`
	// Page names the calibrated page that produced this capture. The
	// recognizer uses it to apply the drive-storage-only OCR slot
	// cross-check, never the old warehouse wheel position.
	Page PageKind `json:"page,omitempty"`
	// Quality is the calibrated rarity evidence the admission rested on.
	Quality Quality `json:"quality"`
	// RarityFilter names the proved rarity filter. "S" requires a verified
	// reset and S selection in this position's preparation and an active
	// funnel on the captured frame.
	RarityFilter string `json:"rarityFilter,omitempty"`
	// ManagementState is the confirmed management state: "locked",
	// "discarded" or "none". Empty means the list badge and the top
	// indicator were unreadable or disagreed; it must never be read as
	// "none".
	ManagementState string `json:"managementState,omitempty"`
	// ManagementEvidence describes the per-frame list badges and the top
	// indicator the state was confirmed from.
	ManagementEvidence string `json:"managementEvidence,omitempty"`
	// EquippedState is "equipped" or "unequipped" when the detail avatar
	// and the list avatar agree. Empty means the evidence was unreadable
	// or conflicting; it is not unequipped.
	EquippedState string `json:"equippedState,omitempty"`
	// EquippedEvidence describes the detail and list avatar verdicts the
	// presence decision rested on. The equipper's identity is matched from
	// the avatar crops in Context by the application projection; this
	// field stays presence-only.
	EquippedEvidence string `json:"equippedEvidence,omitempty"`
	// ScrollEvidence records the latest verified viewport transition that
	// preceded this admission in the same position, if any, and is empty
	// once a capture has carried it.
	ScrollEvidence string `json:"scrollEvidence,omitempty"`
	// FadeGain is the inverse-alpha linear scale (>1.0) applied to detail
	// line crops when drive-storage fadeLock admitted a mid-fade frame.
	FadeGain float64 `json:"fadeGain,omitempty"`
	// AvatarMatch carries the calibrated frame-pixel disc geometry and
	// skin-matching scope for drive-storage admissions. It is runtime-only
	// metadata for the application projection and is excluded from the
	// persisted capture JSON.
	AvatarMatch *AvatarMatchSpec `json:"-"`
	// LineImage, LineContent and LineRegions optionally supply higher-resolution
	// native pixels for OCR line crops when the traversal ran through a
	// downscaling canonical session adapter (e.g. 2560×1440 → 1920×1080).
	// Runtime-only and excluded from the persisted capture JSON.
	LineImage   *image.RGBA     `json:"-"`
	LineContent image.Rectangle `json:"-"`
	LineRegions []LineRegion    `json:"-"`
	// Lines are the detail pane's line regions actually present on this
	// disc, in reading order: name, level, main, sub1..sub3 and, only for
	// a four-substat disc, sub4.
	Lines []LineRegion `json:"lines"`
	// Context are the non-recognition regions that establish the
	// admission: the rarity badge, the selected cell's border and the
	// detail/list equipped-agent avatars. The projection writes them as
	// evidence; the recognizer never reads them. The avatar crops are the
	// identity matcher's input and are saved as evidence files, not
	// exported in the usable data.
	Context []LineRegion `json:"context"`
	// VisitIndex is this admission's visit number (1-based). The
	// skeleton numbers admitted visits in admission order; the full
	// ledger — numbering every started visit, including unresolved and
	// non-S skips — lands with the ledger persistence work.
	VisitIndex int `json:"visitIndex"`
	// Association says how the detail was attributed to the target:
	// initialVerified when the target already carried the selection
	// border before any click, transitionVerified when the selection
	// moved after a click, referenceVerified when a same-detail
	// transition was resolved by one reference round trip.
	Association Association `json:"association"`
	// Reference carries the reference round trip this admission rested
	// on: which visible occupied slot was selected as the distinguishable
	// reference and the stable frame its detail was read from. It is nil
	// for every other association.
	Reference *ReferenceEvidence `json:"reference,omitempty"`
	// PreClickFrameID is the pre-action list frame the click derived
	// from — the page-pair evidence's other half. It is 0 for an initial
	// read: no click and no pre-click frame exist. For a reference
	// admission it is the target's original pre-click frame; the return
	// click's pre-click frame is Reference.FrameID.
	PreClickFrameID uint64 `json:"preClickFrameId"`
	// Evidence is the admission's grounds in prose: the page pair, the
	// selection association, the stability and the matcher's own
	// confidence description (T5 §6: 每件保留…另附目标格位、对应的导航
	// 步骤与接纳理由).
	Evidence string `json:"evidence"`
}

// ReferenceEvidence is the machine-readable half of a
// referenceVerified admission: the distinguishable reference slot, its
// grid position in the viewport and the stable frame that showed its
// distinct detail. That frame is also the return click's pre-click
// frame, so the target's returned detail is tied to the frame that
// showed the reference.
type ReferenceEvidence struct {
	Slot    int    `json:"slot"`
	Row     int    `json:"row"`
	Column  int    `json:"column"`
	FrameID uint64 `json:"frameId"`
}

// scopePayload is the observed-range report the traversal assembles:
// only the facts its evidence actually established. The precheck fills
// the initial facts and writes sort/coverage as unverified/unknown; the
// traversal updates them as panel and position evidence arrives.
type scopePayload struct {
	Kind            string          `json:"kind"`
	Page            string          `json:"page"`
	Layout          string          `json:"layout,omitempty"`
	Geometry        uint64          `json:"geometry"`
	Slots           int             `json:"slots"`
	StartPosition   int             `json:"startPosition"`
	FilterAtStart   string          `json:"filterAtStart"`
	Sort            string          `json:"sort"`
	SortLabel       string          `json:"sortLabel,omitempty"`
	Coverage        string          `json:"coverage,omitempty"`
	CountReconciled bool            `json:"countReconciled"`
	Positions       []positionScope `json:"positions,omitempty"`
}

// positionScope is one wheel position's ledger entry: how many viewports
// it traversed, how many occupied slots were visited, and whether the top
// and bottom evidence completed. Complete records traversal completion;
// Range records whether the filter scope was proven. Stage, ReasonCode
// and Reason are set only for a position the walk marked incomplete
// because its preparation or position proof failed (decision §4.6 K5;
// T5 §1): the failed step ("wheel", "filter", "top", "scroll", "bottom"),
// the underlying diagnostic code and the explanation. They stay empty for
// a complete position and for a position cut by a session-fatal fault
// (whose cause is the session termination), so the result UI can name
// exactly the degraded positions.
type positionScope struct {
	Position   int                 `json:"position"`
	Viewports  int                 `json:"viewports"`
	Visits     int                 `json:"visits"`
	Top        bool                `json:"topVerified"`
	Bottom     bool                `json:"bottomVerified"`
	Complete   bool                `json:"complete"`
	Range      positionRange       `json:"range"`
	SlotLedger *slotLedgerReport   `json:"slotLedger,omitempty"`
	Rebuild    *topRebuildEvidence `json:"rebuild,omitempty"`
	Stage      string              `json:"stage,omitempty"`
	ReasonCode string              `json:"reasonCode,omitempty"`
	Reason     string              `json:"reason,omitempty"`
}

// Precheck implements Traversal: verify, without dispatching any input,
// the page preconditions T5 §3 demands — the anchors are structurally
// sound and exactly match the captured display configuration, the
// session's baseline geometry is bound to them, and the current frame is
// the warehouse page with a grid-shaped occupancy verdict and a unique
// wheel position. Filter state and list position are not preconditions:
// Collect prepares every position itself (filter reset and top evidence).
// Failures carry anchorsMissing or pageUnverified; the matcher's evidence
// rides along.
func (inv *Inventory) sessionView(sess platform.Session) SessionView {
	return wrapCanonicalSession(sess, inv.nativeClient, inv.Layout.Image)
}

func (inv *Inventory) Precheck(ctx context.Context, sess platform.Session) error {
	if _, err := inv.positionOrder(); err != nil {
		return scan.NewFault(platform.CodeInvalidOperation, fmt.Errorf("collect: precheck: %w", err))
	}
	if err := inv.Layout.Validate(); err != nil {
		return scan.NewFault(CodeAnchorsMissing, err)
	}
	view := inv.sessionView(sess)
	if err := ctx.Err(); err != nil {
		return err
	}
	obs, err := view.Observe()
	if err != nil {
		return wrapObservationErr(err)
	}
	if !obs.Ready {
		if len(obs.Problems) > 0 {
			return scan.NewFault(obs.Problems[0].Code, faultCause(obs.Problems[0]))
		}
		return scan.NewFault(platform.CodeObservationFailed, errors.New("the observation is not ready and reports no problem"))
	}
	geo, err := bindGeometry(obs)
	if err != nil {
		return scan.NewFault(platform.CodeObservationFailed, err)
	}
	frame, err := view.Frame(ctx, platform.FrameRequest{})
	if err != nil {
		return wrapObservationErr(err)
	}
	if frame.Geometry != geo {
		return scan.NewFault(platform.CodeGeometryChanged, fmt.Errorf(
			"collect: precheck: frame %d arrived under geometry %d while the observation bound %d",
			frame.ID, frame.Geometry, geo))
	}
	var imgSize image.Point
	if frame.Image != nil {
		imgSize = frame.Image.Bounds().Size()
	}
	if frame.Image == nil || !inv.Layout.MatchesFrame(imgSize, frame.Content) {
		client := "windowsLocal"
		expectedImage := inv.Layout.Image
		expectedContent := inv.Layout.Content
		if inv.nativeClient != (image.Point{}) && inv.nativeClient != inv.Layout.Image {
			expectedImage = inv.nativeClient
			expectedContent = image.Rectangle{Max: inv.nativeClient}
		}
		params := map[string]string{
			"client":          client,
			"image":           pointString(imgSize),
			"content":         rectString(frame.Content),
			"expectedImage":   pointString(expectedImage),
			"expectedContent": rectString(expectedContent),
		}
		if strings.HasPrefix(inv.Layout.Name, "maccloud") {
			client = "macosCloud"
			params["client"] = client
		} else if inv.storagePage() {
			params["allowed"] = openStorageTierNames()
		} else {
			params["allowed"] = openTierNames()
		}
		return scan.NewFaultWithParams(platform.CodeFrameConfigMismatch, fmt.Errorf(
			"collect: precheck: the captured configuration (image %v, content %v) is not this layout's (image %v, content %v)",
			boundsOrNil(frame.Image), frame.Content, expectedImage, expectedContent),
			params)
	}
	if !inv.Layout.FitsContent(frame.Content) {
		return scan.NewFault(CodeAnchorsMissing, fmt.Errorf(
			"collect: precheck: the anchors do not fit the captured content region %v — not this geometry's calibration",
			frame.Content))
	}
	m := inv.matcher().Match(frame)
	if inv.storagePage() {
		if m.Page == PageUnknown {
			m, err = inv.precheckStorageWeakSelection(ctx, view, frame, m)
			if err != nil {
				return err
			}
		}
		if m.Page != PageDriveStorage || m.List == nil || len(m.List.Occupied) != len(inv.Layout.Slots) ||
			len(m.List.Positions) != len(inv.Layout.Slots) {
			return scan.NewFault(CodePageUnverified, fmt.Errorf(
				"collect: precheck: the current frame is not a verifiable drive-storage list (verdict %s): %s",
				m.Page, m.Evidence))
		}
	} else {
		if m.Page != PageWarehouse || m.List == nil || len(m.List.Occupied) != len(inv.Layout.Slots) {
			return scan.NewFault(CodePageUnverified, fmt.Errorf(
				"collect: precheck: the current frame is not a verifiable warehouse list (verdict %s): %s",
				m.Page, m.Evidence))
		}
		if m.Wheel == nil || m.Wheel.Position < 1 || m.Wheel.Position > 6 {
			return scan.NewFault(CodePageUnverified, fmt.Errorf(
				"collect: precheck: no unique wheel position is selected: %s", m.Evidence))
		}
	}
	filterAtStart := FilterUnknown
	if m.Filter != nil {
		filterAtStart = m.Filter.State
	}
	page := string(PageWarehouse)
	startPosition := 0
	if inv.storagePage() {
		page = string(PageDriveStorage)
	} else {
		startPosition = m.Wheel.Position
	}
	inv.scope = scopePayload{
		Kind:          "zzzInventory",
		Page:          page,
		Layout:        inv.Layout.Name,
		Geometry:      uint64(geo),
		Slots:         len(inv.Layout.Slots),
		StartPosition: startPosition,
		FilterAtStart: string(filterAtStart),
		Sort:          scopeSortUnverified,
		Coverage:      scopeCoverageUnknown,
	}
	inv.boundGeometry = geo
	if err := inv.writeScope(); err != nil {
		return fmt.Errorf("collect: precheck: marshal observed scope: %w", err)
	}
	return nil
}

// precheckStorageWeakSelection only waits on a structurally recognized
// storage frame whose sole page failure is one weak selection border.
func (inv *Inventory) precheckStorageWeakSelection(ctx context.Context, view SessionView, frame platform.Frame, match PageMatch) (PageMatch, error) {
	matcher := inv.matcher()
	provider, ok := matcher.(weakSelectionEvidenceProvider)
	if !ok {
		return match, nil
	}
	wait, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()
	for match.Page == PageUnknown && wait.Err() == nil {
		detail, weak := provider.weakSelectionEvidence(frame)
		if weak == nil || detail.Page != PageDriveStorage || detail.List == nil {
			break
		}
		next, err := view.Frame(wait, platform.FrameRequest{After: frame.ArrivedAt})
		if err != nil {
			if ctx.Err() != nil {
				return match, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return match, wrapObservationErr(err)
		}
		if next.Geometry != frame.Geometry {
			return match, scan.NewFault(platform.CodeGeometryChanged, errors.New("collect: precheck: geometry changed while waiting for a clear selection"))
		}
		if next.Image == nil || !inv.Layout.MatchesFrame(next.Image.Bounds().Size(), next.Content) {
			return match, scan.NewFault(platform.CodeFrameConfigMismatch, errors.New("collect: precheck: capture configuration changed while waiting for a clear selection"))
		}
		if next.Reused || next.ID == frame.ID {
			if err := sleepCtx(wait, inv.recheckEvery()); err != nil {
				break
			}
			continue
		}
		frame, match = next, matcher.Match(next)
	}
	if err := ctx.Err(); err != nil {
		return match, err
	}
	return match, nil
}

// ObservedScope implements ScopeReporter: the range facts the traversal
// has established so far. Nil before a successful precheck. The report is
// refreshed during Collect, so the controller relays the final facts after
// the traversal ends as well as the precheck facts before it starts.
func (inv *Inventory) ObservedScope() json.RawMessage {
	return append(json.RawMessage(nil), inv.observedScope...)
}

// writeScope replaces the marshaled observed-scope report. It runs on the
// producer goroutine only (Precheck, then Collect); the controller reads
// the result on the same goroutine after each phase.
func (inv *Inventory) writeScope() error {
	raw, err := json.Marshal(inv.scope)
	if err != nil {
		return err
	}
	inv.observedScope = raw
	return nil
}

// observeSort records the label check for one opened panel. An unreadable
// label leaves the session's sort unverified even if later panels are read.
func (inv *Inventory) observeSort(label string) {
	inv.sortChecks++
	if label != "" {
		inv.sortVerifiedChecks++
	}
	inv.scope.Sort = scopeSortUnverified
	inv.scope.SortLabel = ""
	if inv.sortChecks > 0 && inv.sortVerifiedChecks == inv.sortChecks {
		inv.scope.Sort = scopeSortVerified
		inv.scope.SortLabel = label
	}
	inv.updateCoverage()
	_ = inv.writeScope()
}

// recordPosition appends one wheel position's ledger entry and refreshes
// the coverage conclusion. A position is complete only when its top and
// bottom were verified; the run records an incomplete entry before it
// returns an error so a stopped traversal still reports where it stopped.
func (inv *Inventory) recordPosition(p positionScope) {
	inv.scope.Positions = append(inv.scope.Positions, p)
	inv.updateCoverage()
	_ = inv.writeScope()
}

// updateCoverage derives the conclusion from the ledger and the sort
// evidence. Complete requires a full-range session, all six positions
// complete with verified ranges, and every panel's sort verified. A walk
// with any recorded position that falls short is partial. A walk with no
// position entry is unknown.
func (inv *Inventory) updateCoverage() {
	complete := inv.fullScope() && len(inv.scope.Positions) == scopePositionCount && inv.scope.Sort == scopeSortVerified
	if complete {
		for i, p := range inv.scope.Positions {
			if p.Position != i+1 || !p.Complete || !p.Top || !p.Bottom || !p.Range.Verified {
				complete = false
				break
			}
		}
	}
	switch {
	case complete:
		inv.scope.Coverage = scopeCoverageComplete
	case len(inv.scope.Positions) > 0:
		inv.scope.Coverage = scopeCoveragePartial
	default:
		inv.scope.Coverage = scopeCoverageUnknown
	}
}

// Collect implements Traversal: run the navigation state machine on the
// prepared session.
func (inv *Inventory) Collect(ctx context.Context, sess platform.Session, h *scan.ControllerHandle) error {
	view := inv.sessionView(sess)
	run := &inventoryRun{
		inv:  inv,
		view: view,
		h:    h,
		geo:  inv.boundGeometry,
	}
	run.startDiagnostics()
	defer run.closeDiagnostics()
	if inv.storagePage() {
		return run.runStorage(ctx)
	}
	return run.run(ctx)
}

// inventoryRun is one Collect's mutable state. It lives on the producer
// goroutine only.
type inventoryRun struct {
	abTiming *storageABTiming
	inv      *Inventory
	view     SessionView
	h        *scan.ControllerHandle

	// geo is the geometry version the anchors are bound to; every input
	// names it and every evidence frame must carry it.
	geo platform.GeometryVersion
	// lastArrived is the arrival time of the newest frame observed and the
	// lower bound for the next Frame request. Before a dispatch it is the
	// current content's arrival; after a posted (or unaborted partial)
	// action it is advanced to the action's FinishedAt, so no frame
	// predating the action can be consumed as its effect.
	lastArrived time.Time
	// position is the wheel position (1..6) currently being traversed.
	position int
	// viewport is the current position's viewport index: 0 after the top
	// confirmation, +1 per verified scroll. It restarts for every wheel
	// position (the scan JSON contract's per-position viewportIndex).
	viewport          int
	ledger            *slotLedger
	detailRevisitUsed bool // one additional observation window for the entire scan
	topRebuildUsed    bool
	rebuildEvidence   *topRebuildEvidence
	rebuildGuard      *rebuildFrameGuard
	newestFrameID     uint64
	rangeProof        positionRange
	sortLabel         string // positively identified baseline for the whole scan
	filterActive      bool   // monitor the funnel after this position's panel closes
	closingPanel      bool   // bounded close wait; unreadable panel frames are transient
	// selectionTracked reports that this position has resolved at least
	// one target, so the next pre-click frame can be checked for an
	// unexpected list shift through the selected cell. A click can make
	// the client scroll the selected item into view after the detail
	// settled; the selection border then moves or disappears, and the
	// next click would silently act on a different grid position.
	selectionTracked bool
	// visitIndex counts admitted visits; the next admission takes
	// visitIndex+1.
	visitIndex int
	// allowInitial is true until the first click of the current wheel
	// position. The initial-read path is only available then: a target
	// that already carries the selection border after a click can only be
	// a transition (or a misdirected click), never a first read.
	allowInitial bool
	// lastScrollRows is the verified row displacement of the newest
	// scroll of this position; 0 when none happened. A displacement below
	// the full step is one of the two independent bottom evidence forms.
	lastScrollRows int
	// listMatch is the current list state: the stable warehouse verdict
	// the next step builds on (its frame is re-taken fresh whenever a
	// click needs pre-action provenance).
	listMatch PageMatch
	// lastFrame is the newest stable warehouse frame observed.
	lastFrame platform.Frame
	// lastDetailFrame is the stable frame of the last admitted detail
	// (including a calibrated NotS disc). It is the baseline for the next
	// same-viewport detail comparison; a newly taken pre-click list frame
	// can still show the previous item's stale detail under cloud video
	// lag, which would otherwise make an identical neighbour look changed.
	lastDetailFrame platform.Frame
	// Only a first-attempt transition admission can authorize same-row reuse.
	preClickAdmissionID uint64
	// lastScrollEvidence describes the latest verified scroll of this
	// position; the next admitted observation carries it, then it is
	// cleared so one viewport transition is not repeated on every item.
	lastScrollEvidence string
	// positionVisitMs, positionScrollMs, positionBottomMs and
	// positionScrolls are the current position's diagnostic accumulators:
	// the summed per-item totals, the summed scroll-call totals, the
	// bottom confirmation drag, and the count of verified scrolls. They
	// are reset for every wheel position and never feed a navigation
	// decision.
	positionVisitMs  time.Duration
	positionScrollMs time.Duration
	positionBottomMs time.Duration
	positionScrolls  int
	// diagnosticDumps counts this walk's scan-failure diagnostic groups
	// (see dumpScrollTrace); it never feeds a navigation decision.
	diagnosticDumps int
	// diagnosticOKManifests counts this walk's committed-scroll diagnostic
	// groups, and diagnosticOKImages the subset that also kept key-frame
	// PNGs. Every committed scroll gets a manifest; only the first
	// maxScrollOKImageDumpsPerRun of a walk pay for the images, so a walk
	// commits many scrolls while the image budget still bounds one walk.
	// Position-level degradation may also continue past several failed
	// positions. Neither counter feeds a navigation decision.
	diagnosticOKManifests int
	diagnosticOKImages    int
	diagQueue             chan func()
	diagDone              chan struct{}
	// pageUnknownTrace is a QA-only in-memory ring for the first
	// PageUnknown rejection inside a normal storage target wait. Normal
	// builds use an empty no-op type.
	pageUnknownTrace *pageUnknownTraceRing
	// incompleteReasons records one reason per degraded wheel position for
	// the failure limit and its diagnostic message (decision §4.6 K5).
	incompleteReasons []string
	// pendingPanelClose permits the next position's establishList to close
	// one verified filter panel left open by a degraded previous position.
	// Only a failure that leaves the panel open sets it; a panel observed
	// without this marker remains session-fatal, because the scanner itself
	// never opens one except during an approved preparation.
	pendingPanelClose bool

	// Drive-storage one-pass state. The mixed list has one global top,
	// bottom and range proof; these facts are mapped to per-slot ledger
	// entries only after the whole pass completes (T5 §3/§5).
	storageTopVerified    bool
	storageBottomVerified bool
	storageComplete       bool
	// clickHoldFallback switches the remainder of this scan back to the
	// platform default click hold (60 ms) once any short focusedClickHold
	// misses and triggers an ineffective-click retry.
	clickHoldFallback   bool
	focusAcceptEarly    int
	focusAcceptFade     int
	focusAcceptFocused  int
	focusAcceptOrdinary int
	focusMaxAnchorMAD   float64
}

// positionTiming is one wheel position's preparation stage durations for
// the position summary. It is diagnostic only and lives on the producer
// goroutine.
type positionTiming struct {
	establish time.Duration
	wheel     time.Duration
	filter    time.Duration
	top       time.Duration
}

// visitTiming is one visitSlot call's stage durations for the per-item
// diagnostic line. The helpers that perform a stage add their own
// duration; no timing value influences a decision.
type visitTiming struct {
	acquire     time.Duration
	ready       time.Duration
	preClick    time.Duration
	selectWait  time.Duration
	click       time.Duration
	detail      time.Duration
	reference   time.Duration
	project     time.Duration
	admit       time.Duration
	retries     int
	quality     Quality
	association Association
	visitIndex  int
	seq         int
	admitted    bool
	completed   bool
}

// maxTopFlings bounds one position's automatic return-to-top.
const maxTopFlings = 16

// run is the two-layer collection loop (T5 §1): for each wheel position,
// prepare the position automatically — switch the wheel, reset the
// filters, select S and verify the funnel is active, then reach and
// confirm the top —
// and walk its list with the single-page state machine. A failure confined
// to one position's preparation or position proof marks that position
// incomplete with its reason and continues with the next one (decision
// §4.6 K5); every position re-runs its own wheel switch, filter
// preparation and return to top, so one position's failure does not leak
// into the next. Session-fatal faults still stop the walk and keep what was
// already admitted, and too many incomplete positions stop it as well so a
// systemic failure cannot hide behind a partial result.
func (run *inventoryRun) run(ctx context.Context) error {
	order, err := run.inv.positionOrder()
	if err != nil {
		return scan.NewFault(platform.CodeInvalidOperation, fmt.Errorf("collect: collect: %w", err))
	}
	failureLimit := min(maxIncompletePositions, len(order))
	for _, pos := range order {
		positionStart := time.Now()
		var timing positionTiming
		var collectMs time.Duration
		err := run.preparePosition(ctx, pos, &timing)
		if err == nil {
			collectStart := time.Now()
			err = run.collectPosition(ctx)
			collectMs = time.Since(collectStart)
		}
		if err := run.finishPosition(err, timing, collectMs, time.Since(positionStart)); err != nil {
			return err
		}
		if len(run.incompleteReasons) >= failureLimit {
			return positionLimitError(failureLimit, run.incompleteReasons)
		}
	}
	return nil
}

// finishPosition records the ledger entry and summary for one wheel
// position. A position-scoped failure adds its reason to the count the
// walk uses for escalation. A nil error records a complete position.
// Every other error stops the walk and is returned unchanged.
func (run *inventoryRun) finishPosition(err error, timing positionTiming, collect, total time.Duration) error {
	incomplete, degraded := asPositionIncomplete(err)
	entry := run.positionScope(err == nil)
	if degraded {
		entry.Stage = incomplete.stage
		entry.ReasonCode = faultDiagnosticCode(incomplete.err)
		entry.Reason = incomplete.err.Error()
	}
	run.inv.recordPosition(entry)
	run.logPositionSummary(timing, collect, total, entry)
	if !degraded {
		return err
	}
	run.incompleteReasons = append(run.incompleteReasons,
		fmt.Sprintf("position %d %s: %s", entry.Position, entry.Stage, entry.Reason))
	log.Printf("youkai: collect: position=%d incomplete stage=%s code=%s reason=%q",
		entry.Position, entry.Stage, entry.ReasonCode, entry.Reason)
	return nil
}

// positionScope snapshots the current position at its last verified viewport.
// A position that never proved the top has no viewport ledger.
func (run *inventoryRun) positionScope(complete bool) positionScope {
	ledger, visits := run.ledger.report()
	viewports := 0
	if ledger != nil {
		viewports = run.viewport + 1
	}
	return positionScope{
		Position:   run.position,
		Viewports:  viewports,
		Visits:     visits,
		Top:        ledger != nil,
		Bottom:     complete,
		Complete:   complete,
		Range:      run.rangeProof,
		SlotLedger: ledger,
		Rebuild:    run.rebuildEvidence,
	}
}

// logVisit writes one resolved visit's fixed-field timing line: every
// accepted S disc and every calibrated non-S skip. The values are
// diagnostic only and never feed a decision.
func (run *inventoryRun) logVisit(i int, timing *visitTiming, total time.Duration) {
	outcome := "skipped"
	if timing.admitted {
		outcome = "admitted"
	}
	quality := "unknown"
	if timing.quality != QualityUnknown {
		quality = string(timing.quality)
	}
	association := "none"
	if timing.admitted {
		association = string(timing.association)
	}
	log.Printf("youkai: collect: item position=%d viewport=%d slot=%d visit_index=%d seq=%d outcome=%s quality=%s association=%s retries=%d acquire_ms=%d ready_ms=%d pre_click_ms=%d select_wait_ms=%d click_ms=%d click_detail_ms=%d reference_ms=%d project_ms=%d admit_ms=%d total_ms=%d",
		run.position, run.viewport, i, timing.visitIndex, timing.seq, outcome, quality, association,
		timing.retries, timing.acquire.Milliseconds(), timing.ready.Milliseconds(),
		timing.preClick.Milliseconds(), timing.selectWait.Milliseconds(), timing.click.Milliseconds(),
		timing.detail.Milliseconds(), timing.reference.Milliseconds(), timing.project.Milliseconds(),
		timing.admit.Milliseconds(), total.Milliseconds())
}

// logPositionSummary writes one wheel position's fixed-field stage totals
// when its preparation and walk ended, successfully or not. visits counts
// every resolved visit, admitted S discs and skipped non-S discs alike.
func (run *inventoryRun) logPositionSummary(timing positionTiming, collect, total time.Duration, entry positionScope) {
	log.Printf("youkai: collect: position=%d summary complete=%t establish_ms=%d wheel_ms=%d filter_ms=%d top_ms=%d visit_ms=%d scroll_ms=%d bottom_ms=%d collect_ms=%d total_ms=%d visits=%d scrolls=%d",
		run.position, entry.Complete, timing.establish.Milliseconds(), timing.wheel.Milliseconds(),
		timing.filter.Milliseconds(), timing.top.Milliseconds(), run.positionVisitMs.Milliseconds(),
		run.positionScrollMs.Milliseconds(), run.positionBottomMs.Milliseconds(),
		collect.Milliseconds(), total.Milliseconds(),
		entry.Visits, run.positionScrolls)
}

// topStep runs scrollToTop, records the phase's decision span, and only
// then writes any failure dump. Keeping the write outside the span keeps
// top_ms a decision cost, matching scroll_ms and bottom_ms.
func (run *inventoryRun) topStep(ctx context.Context, timing *positionTiming) error {
	started := time.Now()
	frames, err := run.scrollToTop(ctx)
	timing.top = time.Since(started)
	run.dumpFailure(frames)
	return err
}

// preparePosition resets one wheel position's traversal state and performs
// its automatic preparation. The state reset comes first so a failed
// preparation never inherits another position's bookkeeping.
func (run *inventoryRun) preparePosition(ctx context.Context, pos int, timing *positionTiming) error {
	run.inv.reportPosition(0)
	run.position = pos
	run.viewport = 0
	run.ledger = nil
	run.rangeProof = positionRange{}
	run.rebuildEvidence = nil
	run.filterActive = false
	run.closingPanel = false
	run.selectionTracked = false
	run.allowInitial = true
	run.lastScrollRows = 0
	run.lastScrollEvidence = ""
	run.lastDetailFrame = platform.Frame{}
	run.positionVisitMs = 0
	run.positionScrollMs = 0
	run.positionBottomMs = 0
	run.positionScrolls = 0

	started := time.Now()
	err := run.establishList(ctx)
	timing.establish = time.Since(started)
	if err != nil {
		return err
	}
	started = time.Now()
	err = run.switchWheel(ctx, pos)
	timing.wheel = time.Since(started)
	if err != nil {
		return err
	}
	run.inv.reportPosition(pos)
	log.Printf("youkai: collect: position %d: wheel selected", pos)
	started = time.Now()
	err = run.resetFilters(ctx)
	timing.filter = time.Since(started)
	if err != nil {
		return err
	}
	log.Printf("youkai: collect: position %d: filter preparation finished, range_verified=%t", pos, run.rangeProof.Verified)
	err = run.topStep(ctx, timing)
	if err != nil {
		return err
	}
	run.ledger = newSlotLedger(run.inv.Layout.Columns, run.listMatch.List.Occupied, run.lastFrame.ID)
	log.Printf("youkai: collect: position %d prepared: funnel active, top confirmed", pos)
	return nil
}

// collectPosition walks the current wheel position's list: visit every
// occupied, unvisited slot of the current viewport in reading order; when
// the viewport is exhausted, complete on independent end evidence or
// advance by one verified scroll (T5 §5). It returns nil only for this
// position's verified end — never because the frames stopped changing.
func (run *inventoryRun) collectPosition(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.h.InputPermitted() {
			return ctx.Err()
		}
		if !run.positionListVerdict(run.listMatch) {
			return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the list no longer shows this position: %s",
				run.position, run.listMatch.Evidence))
		}
		i := run.nextSlot()
		if i < 0 {
			// The viewport is exhausted: every position is visited or
			// unoccupied. Unoccupied slots are not visits (T5 §5: 空格
			// 不产生物品记录).
			if run.listMatch.List.Bottom {
				// Two independent bottom evidence forms satisfy T5 §5: a
				// final scroll that displaced less than the full step, or
				// one more drag that leaves the list stationary. The
				// coverage conclusion itself is the record layer's to draw.
				if run.lastScrollRows > 0 && run.lastScrollRows < run.inv.Layout.Rows-1 {
					return nil
				}
				return run.confirmBottomStep(ctx)
			}
			if err := run.scroll(ctx); err != nil {
				if err := run.rebuildFirstViewport(ctx, err); err != nil {
					return err
				}
			}
			continue
		}
		if err := run.visitSlot(ctx, i); err != nil {
			return err
		}
	}
}

// switchWheel selects the target wheel position. A click whose effect
// never appears is retried within the bound; a wheel that never switches is
// a position preparation failure, while a page that becomes undecidable is
// not re-clicked blindly and stops the session.
func (run *inventoryRun) switchWheel(ctx context.Context, pos int) error {
	if run.listMatch.Wheel == nil {
		return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: wheel position %d: the current page has no wheel verdict: %s", pos, run.listMatch.Evidence))
	}
	if run.listMatch.Wheel.Position == pos {
		return nil
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.h.InputPermitted() {
			return ctx.Err()
		}
		if err := run.observeReady(ctx); err != nil {
			return err
		}
		res := run.view.Dispatch(platform.InputOp{
			Kind:     platform.InputClick,
			Geometry: run.geo,
			FrameID:  run.lastFrame.ID,
			At:       run.inv.Layout.Wheel[pos-1],
		})
		if err := run.dispatchOutcome(ctx, res); err != nil {
			return err
		}
		out := run.awaitSettled(ctx, func(m PageMatch) bool {
			return run.listVerdict(m) && m.Wheel != nil && m.Wheel.Position == pos
		})
		switch out.class {
		case awaitStable:
			run.listMatch = out.match
			run.lastFrame = out.frame
			return nil
		case awaitCanceled, awaitFrameErr:
			return out.err
		case awaitGeometry:
			return run.geometryChanged(out.frame)
		default:
			if run.listVerdict(out.match) && out.match.Wheel != nil && out.match.Wheel.Position != pos {
				if attempt < run.inv.maxRetries() {
					continue
				}
				return positionFault("wheel", CodeNavigationMismatch,
					"collect: the wheel click never switched to position %d within the budget (still %d, attempt %d): %s",
					pos, out.match.Wheel.Position, attempt+1, out.match.Evidence)
			}
			fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: the page became undecidable while switching to wheel position %d (last verdict %s): %s",
				pos, out.match.Page, out.match.Evidence))
			// A verifiable warehouse list whose wheel did not settle on the
			// target is this position's preparation failure; a page that is no
			// longer decidable is session-fatal.
			if run.listVerdict(out.match) {
				return positionIncomplete("wheel", fault)
			}
			return fault
		}
	}
}

// resetFilters uses one panel visit. A calibrated profile verifies reset
// and S in the panel, then checks the warehouse position and Active funnel
// after closing. An uncalibrated profile can prepare the position for
// collection without proving range. Missing preparation evidence can make
// the position incomplete. Losing the warehouse or panel stops the session.
func (run *inventoryRun) resetFilters(ctx context.Context) error {
	if err := run.openFilterPanel(ctx); err != nil {
		return err
	}
	if err := run.resetFilterPanel(ctx); err != nil {
		return err
	}
	if err := run.selectRarityS(ctx); err != nil {
		return err
	}
	if err := run.prepareStoragePartitions(ctx); err != nil {
		return err
	}
	if err := run.closeFilterPanel(ctx); err != nil {
		return err
	}
	if err := run.activateStoragePartitions(); err != nil {
		return err
	}
	run.rangeProof.ClosedFrameID = run.lastFrame.ID
	if run.listMatch.Filter != nil {
		run.rangeProof.ClosedFunnel = run.listMatch.Filter.State
	}
	if !run.inv.storagePage() {
		if err := run.requireWheelPosition("S filter selection"); err != nil {
			return err
		}
	}
	if err := run.requireFilterState(FilterActive, "the funnel did not confirm an active filter after closing the panel"); err != nil {
		return err
	}
	run.rangeProof.Verified = run.inv.RequirePanelRangeProof
	run.filterActive = true
	return nil
}

// requireFilterState accepts only the exact funnel verdict the preparation
// asked for. Unknown and the opposite state both stop the walk: a missing
// verdict is not evidence that the filters are in the wanted state.
func (run *inventoryRun) requireFilterState(want FilterState, what string) error {
	state := FilterUnknown
	if run.listMatch.Filter != nil {
		state = run.listMatch.Filter.State
	}
	if state == want {
		return nil
	}
	return positionFault("filter", CodeNavigationMismatch,
		"collect: %s: %s; the funnel is %q, not %q — refusing to continue so filters cannot be assumed",
		run.positionLabel(), what, state, want)
}

func (run *inventoryRun) observedRarityFilter(match PageMatch) string {
	if run.rangeProof.Verified && match.Filter != nil && match.Filter.State == FilterActive {
		return "S"
	}
	return ""
}

// requireWheelPosition keeps every close of the filter panel tied to the
// wheel position the position's preparation started on. The panel visit
// only clicks panel controls, so a wheel change afterwards means someone
// operated the game; it is session-fatal, not a position-level preparation
// failure. advanceStateFault names a changed or unreadable wheel and a
// warehouse page whose grid cannot be read.
func (run *inventoryRun) requireWheelPosition(step string) error {
	if run.listMatch.Wheel != nil && run.listMatch.Wheel.Position == run.position {
		return nil
	}
	return run.advanceStateFault("closing the panel for the "+step, run.listMatch)
}

// openFilterPanel clicks the funnel and waits for the panel page to settle.
// The settled panel carries the sort evidence; the traversal records every
// check so a later mismatch cannot be hidden by an earlier match.
func (run *inventoryRun) openFilterPanel(ctx context.Context) error {
	if err := run.clickUntilPage(ctx, run.inv.Layout.FilterButton, PageFilterPanel, "the filter panel never opened"); err != nil {
		return err
	}
	run.rangeProof.Opened = panelRangeObservation(run.lastFrame, run.listMatch)
	run.inv.observeSort(observedSortLabel(run.listMatch))
	return nil
}

// resetFilterPanel clicks the panel's reset control and waits for the
// still-open panel to settle.
func (run *inventoryRun) resetFilterPanel(ctx context.Context) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.h.InputPermitted() {
			return ctx.Err()
		}
		if err := run.observeReady(ctx); err != nil {
			return err
		}
		res := run.view.Dispatch(platform.InputOp{
			Kind:     platform.InputClick,
			Geometry: run.geo,
			FrameID:  run.lastFrame.ID,
			At:       run.inv.Layout.PanelReset,
		})
		if err := run.dispatchOutcome(ctx, res); err != nil {
			return err
		}
		out := run.awaitPanelEffect(ctx, (*PanelRangeEvidence).resetConfirmed)
		run.rangeProof.Reset = run.panelEffectObservation(out)
		switch out.class {
		case awaitStable:
			run.listMatch = out.match
			run.lastFrame = out.frame
			return nil
		case awaitCanceled, awaitFrameErr:
			return out.err
		case awaitGeometry:
			return run.geometryChanged(out.frame)
		default:
			if run.panelVerdict(out.match) {
				if attempt < run.inv.maxRetries() {
					continue
				}
				return run.rangeFailure(fmt.Sprintf("the filter reset could not be verified (attempt %d)", attempt+1))
			}
			fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the filter panel did not stay open while resetting (last verdict %s): %s",
				run.position, out.match.Page, out.match.Evidence))
			// Returning to a verifiable warehouse list means the panel closed
			// unexpectedly: a filter-preparation failure for this position. Any
			// other page is no longer decidable and stays session-fatal.
			if run.listVerdict(out.match) {
				return positionIncomplete("filter", fault)
			}
			return fault
		}
	}
}

// selectRarityS clicks the panel's S rarity control and waits for the
// still-open panel to settle. A calibrated profile requires direct evidence
// of S. The same toggle is sent once per panel visit.
func (run *inventoryRun) selectRarityS(ctx context.Context) error {
	if err := run.observeReady(ctx); err != nil {
		return err
	}
	if !run.h.InputPermitted() {
		return ctx.Err()
	}
	res := run.view.Dispatch(platform.InputOp{
		Kind:     platform.InputClick,
		Geometry: run.geo,
		FrameID:  run.lastFrame.ID,
		At:       run.inv.Layout.PanelS,
	})
	if err := run.dispatchOutcome(ctx, res); err != nil {
		return err
	}
	out := run.awaitPanelEffect(ctx, (*PanelRangeEvidence).raritySSelected)
	run.rangeProof.SelectedS = run.panelEffectObservation(out)
	switch out.class {
	case awaitStable:
		run.listMatch = out.match
		run.lastFrame = out.frame
		return nil
	case awaitCanceled, awaitFrameErr:
		return out.err
	case awaitGeometry:
		return run.geometryChanged(out.frame)
	default:
		if run.panelVerdict(out.match) {
			return run.rangeFailure("S selection could not be verified")
		}
		fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: wheel position %d: the filter panel did not stay open while selecting S (last verdict %s): %s",
			run.position, out.match.Page, out.match.Evidence))
		if run.listVerdict(out.match) {
			return positionIncomplete("filter", fault)
		}
		return fault
	}
}

// closeFilterPanel clicks the panel's close control and waits for the
// warehouse page to settle.
func (run *inventoryRun) closeFilterPanel(ctx context.Context) error {
	return run.clickUntilPage(ctx, run.inv.Layout.PanelClose, PageWarehouse, "the filter panel never closed")
}

// nextSlot returns the next slot to visit: the first reading-order slot
// that holds an item and is not yet visited, or -1 when the viewport is
// exhausted.
func (run *inventoryRun) nextSlot() int {
	for i, cell := range run.ledger.visible() {
		if cell.State == slotUnresolved {
			return i
		}
	}
	return -1
}

// establishList waits for the warehouse list to show stably — the state
// every click builds its pre-click evidence on. A verified filter panel is
// accepted only when a degraded previous position left it open
// (pendingPanelClose); that one panel is closed through the normal
// click-and-verify path, so a position-level failure does not poison the
// next position. Any other panel is an unexpected page change and stays
// session-fatal. The top evidence is established per position by
// scrollToTop after the filter reset. A first wait that ends at its
// deadline is retried once: activating the cloud client can restart the
// video stream, and the first stream frames after activation may not yield
// a decidable page at all. The retry only delays a real page fault by one
// action budget; it never accepts a page that was not seen as the warehouse
// for StableFrames consecutive observations.
func (run *inventoryRun) establishList(ctx context.Context) error {
	allowPanelClose := run.pendingPanelClose
	run.pendingPanelClose = false
	accept := run.listVerdict
	if allowPanelClose {
		accept = func(m PageMatch) bool {
			return run.listVerdict(m) || run.panelVerdict(m)
		}
	}
	for attempt := 0; ; attempt++ {
		out := run.awaitSettled(ctx, accept)
		switch out.class {
		case awaitStable:
			if run.listVerdict(out.match) {
				run.listMatch = out.match
				run.lastFrame = out.frame
				return nil
			}
			// Only a degraded previous position can leave a panel that this
			// position is allowed to close; the wait predicate admits a panel
			// only under that marker.
			run.listMatch = out.match
			run.lastFrame = out.frame
			log.Printf("youkai: collect: position %d: the filter panel is still open from the degraded previous position; closing it before preparation", run.position)
			return run.closeFilterPanel(ctx)
		case awaitCanceled, awaitFrameErr:
			return out.err
		case awaitGeometry:
			return run.geometryChanged(out.frame)
		default:
			if attempt == 0 && ctx.Err() == nil {
				log.Printf("youkai: collect: the warehouse list did not settle within %s; retrying once (last verdict %s, %s): %s",
					run.inv.actionBudget(), out.match.Page, frameDiagnostic(out.frame), out.match.Evidence)
				continue
			}
			return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: the warehouse list never showed stably within the budget (last verdict %s, %s): %s",
				out.match.Page, frameDiagnostic(out.frame), out.match.Evidence))
		}
	}
}

// frameDiagnostic names the frame a failed wait rested on. The frame ID,
// geometry, bounds and Reused flag are what distinguish a missing/reshaped
// capture from a stable frame whose verdict fell between tiers.
func frameDiagnostic(f platform.Frame) string {
	return fmt.Sprintf("frame %d (geometry %d, image %v, content %v, reused %t)",
		f.ID, f.Geometry, boundsOrNil(f.Image), f.Content, f.Reused)
}

// clickUntilPage dispatches one click and waits for the wanted page to
// settle. A click that verifiably did nothing (the source page still
// holds at the deadline) is retried within the bound; an undecidable page
// stops the walk.
func (run *inventoryRun) clickUntilPage(ctx context.Context, at image.Point, want PageKind, what string) error {
	expect := run.pageVerdict(want)
	requireSort := want == PageFilterPanel && (run.inv.RequirePanelRangeProof || run.inv.Layout.SortTemplate != nil)
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.h.InputPermitted() {
			return ctx.Err()
		}
		if err := run.observeReady(ctx); err != nil {
			return err
		}
		res := run.view.Dispatch(platform.InputOp{
			Kind:     platform.InputClick,
			Geometry: run.geo,
			FrameID:  run.lastFrame.ID,
			At:       at,
		})
		if err := run.dispatchOutcome(ctx, res); err != nil {
			return err
		}
		var openedFrame platform.Frame
		var openedMatch PageMatch
		match := func(f platform.Frame, m PageMatch) bool {
			if !expect(m) {
				return false
			}
			if want == PageFilterPanel {
				openedFrame, openedMatch = f, m
			}
			return !requireSort || observedSortLabel(m) != ""
		}
		var out awaitOutcome
		closingStep := false
		switch {
		case run.inv.RequirePanelRangeProof && want == PageWarehouse:
			if selected := run.rangeProof.SelectedS; selected != nil && selected.EffectVerified {
				closingStep = true
				run.closingPanel = true
				out = run.awaitRangeStep(ctx, match, true)
				run.closingPanel = false
			} else {
				// This close is cleanup after a degraded position, not
				// the closing step of a proven S selection.
				out = run.awaitSettledFrame(ctx, run.afterInput(match), nil)
			}
		default:
			out = run.awaitSettledFrame(ctx, match, nil)
		}
		switch out.class {
		case awaitStable:
			run.listMatch = out.match
			run.lastFrame = out.frame
			return nil
		case awaitCanceled, awaitFrameErr:
			return out.err
		case awaitGeometry:
			return run.geometryChanged(out.frame)
		default:
			if run.closeTimeoutOnUnreadablePanel(closingStep, out) {
				// The close used its whole budget after the label became
				// unreadable. Retrying would click the shared funnel
				// control again without a verified panel state.
				return run.rangeFailure("the filter panel never closed and its sort label is unreadable after the close input")
			}
			if openedMatch.Panel != nil {
				run.rangeProof.Opened = panelRangeObservation(openedFrame, openedMatch)
				run.inv.observeSort("")
				if run.panelVerdict(out.match) {
					return run.rangeFailure("the filter panel or its sort label could not be verified during preparation")
				}
				if run.listVerdict(out.match) {
					return positionFault("filter", CodeNavigationMismatch,
						"collect: wheel position %d: the filter panel closed before preparation could verify it", run.position)
				}
			}
			if run.sourcePageVerdict(out.match, want) {
				if attempt < run.inv.maxRetries() {
					continue
				}
				// A close that verifiably did nothing leaves the verified
				// panel open. Permit only the next position's establishList
				// to close it; the scanner never opens a panel on its own
				// outside preparation.
				if want == PageWarehouse && run.panelVerdict(out.match) {
					run.pendingPanelClose = true
				}
				return positionFault("filter", CodeNavigationMismatch,
					"collect: wheel position %d: %s within the budget (attempt %d): %s",
					run.position, what, attempt+1, out.match.Evidence)
			}
			return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the page became undecidable while waiting for %s (last verdict %s): %s",
				run.position, want, out.match.Page, out.match.Evidence))
		}
	}
}

// closeTimeoutOnUnreadablePanel is limited to the independent drive-storage
// page. The legacy 1920x1080 warehouse also requires range proof, but its
// close retry is a separate calibrated path; do not alter it here.
func (run *inventoryRun) closeTimeoutOnUnreadablePanel(closingStep bool, out awaitOutcome) bool {
	return closingStep && run.inv != nil && run.inv.storagePage() &&
		run.panelVerdict(out.match) &&
		(out.match.Panel == nil || !out.match.Panel.SortVerified)
}

// pageVerdict is the settled-page predicate for clickUntilPage.
func (run *inventoryRun) pageVerdict(want PageKind) func(PageMatch) bool {
	switch want {
	case PageFilterPanel:
		return run.panelVerdict
	case PageWarehouse:
		return run.listVerdict
	default:
		return func(m PageMatch) bool { return m.Page == want }
	}
}

// sourcePageVerdict reports whether the last verdict is the page the click
// was supposed to leave — the evidence that the click did nothing.
func (run *inventoryRun) sourcePageVerdict(m PageMatch, want PageKind) bool {
	switch want {
	case PageFilterPanel:
		return run.listVerdict(m)
	case PageWarehouse:
		return run.panelVerdict(m)
	default:
		return false
	}
}

// panelVerdict is the structural predicate of a filter-panel verdict.
func (run *inventoryRun) panelVerdict(m PageMatch) bool {
	return m.Page == PageFilterPanel && m.Panel != nil
}

// scrollToTop flings toward the list's beginning until the scrollbar's
// top evidence holds, requires each fling to move the thumb's start
// upward (or, when the matcher cannot report the thumb, to displace the
// list), and stops after two consecutive flings without progress or the
// fling bound. Lost or Undecided during these flings is allowed: the
// position has no visit records yet, but neither proves the destination
// or that the top was reached, so the next fling re-establishes the base
// from the newest verified frame. After a settled top claim, confirmTop
// must prove the list can move no farther; there an Undecided wait ends the
// position instead of re-dragging. A top that cannot be proven within these
// bounds is a position preparation failure; a page that left the verifiable
// warehouse still stops the session.
func (run *inventoryRun) scrollToTop(ctx context.Context) (*failureFrames, error) {
	flings := 0
	noProgress := 0
	topProven := run.listMatch.List != nil && run.listMatch.List.Top
	var lastBefore platform.Frame
	var lastOut scrollOutcome
	haveWait := false
	for {
		if topProven && run.listMatch.List != nil && run.listMatch.List.Top {
			break
		}
		if noProgress >= 2 {
			fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: two consecutive flings produced no progress toward the top: %s",
				run.position, run.listMatch.Evidence))
			return topWaitFailure("top", lastBefore, lastOut, haveWait), run.topProofFault(lastOut, fault)
		}
		if flings >= run.topFlingBound() {
			fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the top was not reached after %d flings: %s",
				run.position, flings, run.listMatch.Evidence))
			return topWaitFailure("top", lastBefore, lastOut, haveWait), run.topProofFault(lastOut, fault)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !run.h.InputPermitted() {
			return nil, ctx.Err()
		}
		if err := run.observeReady(ctx); err != nil {
			return nil, err
		}
		before := run.lastFrame
		beforeStart, beforeOK := run.thumbStart(before)
		res := run.view.Dispatch(run.topInputOp(before))
		if err := run.dispatchOutcome(ctx, res); err != nil {
			return nil, err
		}
		// Release the previous wait's trace before the next wait allocates
		// its own; two capped traces must not be live together.
		lastOut = scrollOutcome{}
		out, err := run.awaitScroll(ctx, before)
		if err != nil {
			return nil, err
		}
		lastBefore, lastOut, haveWait = before, out, true
		afterStart, afterOK := run.thumbStart(out.after)
		log.Printf("youkai: collect: position %d: top fling %d: thumb %d/%t -> %d/%t, stationary=%t displaced=%t lost=%t rows=%d %s",
			run.position, flings+1, beforeStart, beforeOK, afterStart, afterOK,
			out.stationary, out.displaced, out.lost, out.match.Rows,
			scrollMarginFields(run.inv.matcher(), out.match, out.settleMatch))
		if out.lastMatch.Page != PageUnknown && !run.positionListVerdict(out.lastMatch) {
			return waitFailure(waitKind("top", out), before, out), run.advanceStateFault("the return to top", out.lastMatch)
		}
		if !out.sawFrame || !out.lastFrameIsList {
			evidence := "no frame received"
			if out.sawFrame {
				evidence = out.lastEvidence
				if evidence == "" {
					evidence = "the last frame had no page evidence"
				}
			}
			return waitFailure(waitKind("top", out), before, out), scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the top fling ended without a verifiable warehouse list: %s",
				run.position, evidence))
		}
		flings++
		progressed := false
		topProven = false
		switch {
		case out.lost:
			run.listMatch = out.afterMatch
			run.lastFrame = out.after
			// A fling that overshot the overlap certainly moved; the
			// direction is the fling's own. This is allowed here because
			// no visit exists in this position yet. Its final position is
			// unknown, so it cannot prove the top.
			progressed = true
		case out.displaced:
			run.listMatch = out.afterMatch
			run.lastFrame = out.after
			progressed = true
			if beforeOK {
				if afterStart, ok := run.thumbStart(out.after); ok {
					progressed = afterStart < beforeStart
				}
			}
			if run.listMatch.List != nil && run.listMatch.List.Top {
				progressed = true
				topProven = true
			}
		case out.stationary:
			run.listMatch = out.afterMatch
			run.lastFrame = out.after
			progressed = out.afterMatch.List != nil && out.afterMatch.List.Top
			topProven = progressed
		default:
			// Undecided: a fling is an exploratory action toward a hard
			// boundary, so like Lost it keeps moving toward the top
			// instead of stacking a verification action. It still counts
			// as no progress and stays inside the fling and no-progress
			// bounds.
			run.listMatch = out.afterMatch
			run.lastFrame = out.after
		}
		if progressed {
			noProgress = 0
		} else {
			noProgress++
		}
	}
	return run.confirmTop(ctx)
}

// scrollOutcomeName names one wait's terminal verdict for logs, attempt
// records and dump kinds.
func scrollOutcomeName(out scrollOutcome) string {
	switch {
	case out.lost:
		return "lost"
	case out.displaced && len(out.match.Matches) == 0:
		return "ambiguous"
	case out.displaced:
		return "displaced"
	case out.stationary:
		return "stationary"
	default:
		return "undecided"
	}
}

// waitKind names a wait-phase failure by the last wait's verdict, so the
// dump directory follows the scroll dump's outcome naming.
func waitKind(prefix string, out scrollOutcome) string {
	return prefix + "-" + scrollOutcomeName(out)
}

// topWaitFailure is the deferred dump for a top-phase failure. A failure
// before the first wait has no frame sequence to report.
func topWaitFailure(prefix string, before platform.Frame, out scrollOutcome, haveWait bool) *failureFrames {
	if !haveWait {
		return nil
	}
	return waitFailure(waitKind(prefix, out), before, out)
}

// thumbStart reads the current frame's scrollbar thumb start through the
// matcher's optional capability. Without it, scrollToTop falls back to the
// displacement verdict as its progress evidence.
func (run *inventoryRun) thumbStart(f platform.Frame) (int, bool) {
	if r, ok := run.inv.matcher().(thumbReporter); ok {
		return r.ThumbStart(f)
	}
	return 0, false
}

// thumbReporter is the matcher's optional scrollbar-position capability.
// The Matcher contract needs no thumb position; the top progress check
// uses it when the calibrated implementation offers it.
type thumbReporter interface {
	ThumbStart(frame platform.Frame) (int, bool)
}

// thumbEdgesReporter is the optional matcher capability for boundary
// stillness. The top confirmation needs both thumb edges, not only the
// start used for progress toward the top.
type thumbEdgesReporter interface {
	ThumbEdges(frame platform.Frame) (start, end int, ok bool)
}

// awaitTopBase verifies the current page and wheel before a confirmation
// drag. The stillness wait only paces the drag: at the deadline a readable
// same-position frame can be used even without a stationary pair.
func (run *inventoryRun) awaitTopBase(ctx context.Context) error {
	deadline := time.Now().Add(run.inv.actionBudget())
	prev := run.lastFrame
	latest := PageMatch{Evidence: "no frame received"}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			break
		}
		fctx, cancel := context.WithDeadline(ctx, deadline)
		f, err := run.view.Frame(fctx, platform.FrameRequest{After: run.lastArrived})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return wrapObservationErr(err)
		}
		if f.Geometry != run.geo {
			return run.geometryChanged(f)
		}
		latest, err = run.matchFrame(f)
		if err != nil {
			return err
		}
		if !f.Reused {
			run.lastArrived = f.ArrivedAt
		}
		if run.positionListVerdict(latest) {
			run.listMatch, run.lastFrame = latest, f
			if prev.ID != 0 && (sameFrameContent(prev, f) || run.inv.matcher().MatchScroll(prev, f).Stationary) {
				return nil
			}
			prev = f
		} else {
			if latest.Page != PageUnknown {
				return run.advanceStateFault("the wait for a top confirmation base", latest)
			}
			prev = platform.Frame{}
		}
		if f.Reused {
			if err := sleepCtx(ctx, run.inv.recheckEvery()); err != nil {
				return err
			}
		}
	}
	if !run.positionListVerdict(latest) {
		return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: wheel position %d: no current verifiable warehouse list for the top confirmation: %s",
			run.position, latest.Evidence))
	}
	log.Printf("youkai: collect: position %d: top base did not prove stillness within %s; confirming from frame %d",
		run.position, run.inv.actionBudget(), run.lastFrame.ID)
	return nil
}

// confirmTop performs the "drag again and nothing changes" top evidence:
// once the scrollbar claims the top, further flings toward the beginning
// must leave the list stationary (T5 §5). Lost or moving outcomes are not
// top evidence: they mean the earlier claim was premature or the list was
// still settling, so the loop keeps flinging toward the beginning. An
// undecided wait proves neither movement nor stillness and ends the
// position instead of stacking another drag. The bounded attempt count
// marks the position incomplete rather than admitting items from an
// unverified position.
func (run *inventoryRun) confirmTop(ctx context.Context) (*failureFrames, error) {
	before := run.lastFrame
	var lastOut scrollOutcome
	haveWait := false
	for attempt := 0; attempt < run.topFlingBound(); attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !run.h.InputPermitted() {
			return nil, ctx.Err()
		}
		// An earlier wait may still hold a displacement candidate. Each
		// input needs a current warehouse observation from this wheel.
		if err := run.awaitTopBase(ctx); err != nil {
			return topWaitFailure("top", before, lastOut, haveWait), err
		}
		if err := run.observeReady(ctx); err != nil {
			return nil, err
		}
		before = run.lastFrame
		beforeStart, beforeOK := run.thumbStart(before)
		beforeAtTop := run.listMatch.List != nil && run.listMatch.List.Top
		res := run.view.Dispatch(run.topInputOp(before))
		if err := run.dispatchOutcome(ctx, res); err != nil {
			return nil, err
		}
		// Release the previous wait's trace before the next wait allocates
		// its own; two capped traces must not be live together.
		lastOut = scrollOutcome{}
		out, err := run.awaitTopConfirmScroll(ctx, before)
		if err != nil {
			return nil, err
		}
		afterStart, afterOK := run.thumbStart(out.after)
		out.beforeAtTop = beforeAtTop
		out.thumbStill = beforeOK && afterOK && absInt(afterStart-beforeStart) <= 2
		if r, ok := run.inv.matcher().(thumbEdgesReporter); ok {
			if bs, be, bok := r.ThumbEdges(before); bok {
				if as, ae, aok := r.ThumbEdges(out.after); aok {
					out.thumbStill = absInt(as-bs) <= 2 && absInt(ae-be) <= 2
				}
			}
		}
		if out.afterMatch.Page == PageDriveStorage && out.stationary {
			out.listStill, _ = run.stillnessProven(before, out.after, out.match)
		}
		lastOut, haveWait = out, true
		listOK := run.listVerdict(out.afterMatch) && out.afterMatch.List != nil
		log.Printf("youkai: collect: position %d: top confirmation attempt %d: top=%t thumb %d/%t -> %d/%t stationary=%t displaced=%t lost=%t evidence=%s %s",
			run.position, attempt+1,
			listOK && out.afterMatch.List.Top,
			beforeStart, beforeOK, afterStart, afterOK,
			out.stationary, out.displaced, out.lost, out.match.Evidence,
			scrollMarginFields(run.inv.matcher(), out.match, out.settleMatch))
		if out.sawFrame && !run.positionListVerdict(out.lastMatch) {
			return waitFailure(waitKind("top", out), before, out), run.advanceStateFault("the top confirmation", out.lastMatch)
		}
		if !listOK && (out.lost || out.displaced) {
			return waitFailure(waitKind("top", out), before, out), scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the top confirmation moved the list without a warehouse verdict: %s",
				run.position, out.match.Evidence))
		}
		if listOK {
			run.listMatch = out.afterMatch
			run.lastFrame = out.after
		}
		// The scrollbar is independent of the animated list pixels: a
		// stable thumb at the top plus a settled non-moving outcome proves
		// the drag did not scroll the list even when the pixel comparison
		// is undecided because of live UI animation. Lost or displaced is
		// movement, so it cannot support a top claim.
		if topConfirmed(out, beforeOK, afterOK, beforeStart, afterStart) {
			if out.stationary {
				log.Printf("youkai: collect: position %d: top confirmation accepted: the list stayed still", run.position)
			} else {
				log.Printf("youkai: collect: position %d: top confirmation accepted: the thumb stayed at the top", run.position)
			}
			return nil, nil
		}
		// Lost or displaced means the list moved toward the beginning, so
		// the earlier top claim was premature; another drag is the same
		// upward action from the latest verified frame. An undecided wait
		// proves neither movement nor stillness: another drag would stack
		// an action on an unknown effect (T5 §4).
		if !out.lost && !out.displaced && !out.stationary {
			fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: wheel position %d: the top confirmation produced no verifiable verdict within the budget (attempt %d); no further drag is sent",
				run.position, attempt+1))
			// An undecided confirmation over a still-verifiable list is this
			// position's top-proof failure; no frame or a page that left the
			// warehouse is session-fatal. topProofFault also rejects a wheel
			// change observed in the latest frame.
			if out.sawFrame && out.lastFrameIsList {
				return waitFailure(waitKind("top", out), before, out), run.topProofFault(out, fault)
			}
			return waitFailure(waitKind("top", out), before, out), fault
		}
	}
	fault := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
		"collect: wheel position %d: the top confirmation did not settle after %d attempts", run.position, run.topFlingBound()))
	return topWaitFailure("top", before, lastOut, haveWait), run.topProofFault(lastOut, fault)
}

// topConfirmed accepts a warehouse or drive-storage list frame at the
// scrollbar's top. A settled
// stationary outcome is direct evidence. An undecided pixel comparison
// with an independent, unchanged thumb start is also safe: live UI
// animation can raise the zero-shift error without moving the list, and a
// real row displacement is not Undecided. A Displaced outcome always
// rejects. A Lost outcome also rejects: under the latest-verdict rule a
// later Undecided comparison clears Lost, so the "transient Lost, final
// comparison Undecided" case arrives as an undecided terminal and is
// accepted by the thumb guard below. The Lost branch keeps its match check
// as a safety net for a lost candidate whose final comparison is undecided.
func topConfirmed(out scrollOutcome, beforeOK, afterOK bool, beforeStart, afterStart int) bool {
	storage := out.afterMatch.Page == PageDriveStorage
	if (out.afterMatch.Page != PageWarehouse && !storage) ||
		out.afterMatch.List == nil || !out.afterMatch.List.Top {
		return false
	}
	if storage && !out.beforeAtTop {
		// A frame that moved into the top on this wait is a scroll, not a
		// stationary boundary confirmation. Confirm only from an already
		// proven top base.
		return false
	}
	if out.displaced {
		return false
	}
	thumbStable := beforeOK && afterOK && absInt(afterStart-beforeStart) <= 2
	if storage {
		thumbStable = out.thumbStill
		// A stationary thumb is supporting evidence, not top evidence on
		// its own. The list must independently prove zero displacement; an
		// Undecided comparison therefore cannot confirm the top.
		return out.stationary && out.listStill && thumbStable
	}
	if out.lost {
		return out.match.Undecided && thumbStable
	}
	if out.stationary {
		return true
	}
	return thumbStable
}

// failureFrames is a failed step's wait evidence, returned to the caller
// so the diagnostic write happens after the step's timing is recorded. A
// nil value means the failure has no usable after frame.
type failureFrames struct {
	kind         string
	before       platform.Frame
	after        platform.Frame
	trace        *scrollTrace
	candidate    platform.Frame
	hasCandidate bool
	out          scrollOutcome
}

// waitFailure captures one failed wait for a dump. The wait's trace must
// already exist (awaitScroll always builds one).
func waitFailure(kind string, before platform.Frame, out scrollOutcome) *failureFrames {
	return &failureFrames{
		kind:         kind,
		before:       before,
		after:        out.after,
		trace:        out.trace,
		candidate:    out.candidate,
		hasCandidate: out.hasCandidate,
		out:          out,
	}
}

// dumpFailure writes a failed step's deferred dump, if any. Callers invoke
// it after the step's timing has been recorded.
func (run *inventoryRun) dumpFailure(frames *failureFrames) {
	if frames == nil {
		return
	}
	run.dumpScrollTrace(frames.kind, 0, frames.out, frames.before, frames.after, frames.trace, frames.candidate, frames.hasCandidate, false)
}

// confirmBottomStep runs confirmBottom, accumulates its duration, and only
// then writes any failure crops. Keeping the write outside the timed span
// keeps bottom_ms a decision cost, matching scroll_ms.
func (run *inventoryRun) confirmBottomStep(ctx context.Context) error {
	started := diagnosticNow()
	frames, err := run.confirmBottom(ctx)
	run.positionBottomMs += diagnosticNow().Sub(started)
	run.dumpFailure(frames)
	return err
}

// confirmBottom pairs the scrollbar's bottom evidence with one more drag
// in the advance direction that must leave the list stationary: at the
// list's end the content cannot move further (T5 §5's "再拖一次，前后帧
// 列表区误差 < 4"). The complete walk needs both kinds of evidence, and the
// confirming pair must prove zero displacement under the same stillness
// semantics as the retry and settle gates: a bare MAD-level Stationary can
// hide a final-row advance whose anchors are lost, and accepting it would
// mark an unverified end as complete. A terminal Undecided, an unproven
// Stationary, or a displacement means the drag's effect is unknown, so it
// ends the position instead of stacking another drag on an unproven result
// (T5 §4); the position keeps its admitted items and is marked incomplete.
func (run *inventoryRun) confirmBottom(ctx context.Context) (*failureFrames, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !run.h.InputPermitted() {
		return nil, ctx.Err()
	}
	if err := run.observeReady(ctx); err != nil {
		return nil, err
	}
	before := run.lastFrame
	res := run.view.Dispatch(run.bottomInputOp(before))
	if err := run.dispatchOutcome(ctx, res); err != nil {
		return nil, err
	}
	out, err := run.awaitScrollAction(ctx, before, true)
	if err != nil {
		return nil, err
	}
	log.Printf("youkai: collect: position %d: bottom confirmation attempt 1: stationary=%t displaced=%t lost=%t rows=%d rebound_verified=%t %s",
		run.position, out.stationary, out.displaced, out.lost, out.match.Rows, out.bottomReboundVerified,
		scrollMarginFields(run.inv.matcher(), out.match, out.settleMatch))
	if fault := run.latestAdvanceFault("the bottom confirmation", out); fault != nil {
		if out.after.ID != 0 && out.after.Image != nil {
			return waitFailure("bottom-wrong-position", before, out), fault
		}
		return nil, fault
	}
	switch {
	case out.stationary:
		if run.inv.storagePage() && !out.unmoved && !out.bottomReboundVerified {
			fault := run.positionProofFailure("bottom", CodeNavigationMismatch, out,
				"collect: the bottom confirmation observed movement during the same action and cannot prove the list never left the end (frame %d → %d): %s",
				before.ID, out.after.ID, out.match.Evidence)
			if out.after.ID != 0 && out.after.Image != nil {
				return waitFailure("bottom-unmoved-unproven", before, out), fault
			}
			return nil, fault
		}
		// A Stationary verdict alone is a weak initial judgement, not end
		// evidence: when the confirming drag advances the last row while the
		// anchors are lost, the zero-shift MAD can still read as stillness.
		// The pair must prove zero displacement before the position may count
		// as complete; otherwise the end is unverified and the position is
		// incomplete.
		if proven, why := run.stillnessProven(before, out.after, out.match); !proven {
			fault := run.positionProofFailure("bottom", CodeNavigationMismatch, out,
				"collect: the bottom confirmation did not prove the list stayed at the end (frame %d → %d): %s",
				before.ID, out.after.ID, why)
			if out.after.ID != 0 && out.after.Image != nil {
				return waitFailure("bottom-undecided", before, out), fault
			}
			return nil, fault
		}
		if err := run.checkLedgerViewport(out.afterMatch); err != nil {
			return waitFailure("bottom-grid-changed", before, out), positionIncomplete("bottom", err)
		}
		if !out.afterMatch.List.Bottom {
			fault := run.positionProofFailure("bottom", CodeNavigationMismatch, out,
				"collect: the stationary frame %d did not confirm the bottom indicator", out.after.ID)
			return waitFailure("bottom-indicator-missing", before, out), fault
		}
		run.listMatch = out.afterMatch
		run.lastFrame = out.after
		return nil, nil
	case out.lost:
		fault := run.positionProofFailure("bottom", CodeNavigationMismatch, out,
			"collect: the bottom confirmation could not verify that the list stayed at the end: %s", out.match.Evidence)
		return waitFailure("bottom-lost", before, out), fault
	case out.displaced:
		fault := run.positionProofFailure("bottom", CodeNavigationMismatch, out,
			"collect: the bottom confirmation moved the list, contradicting the scrollbar's bottom evidence: %s", out.match.Evidence)
		return waitFailure("bottom-displaced", before, out), fault
	default:
		fault := run.positionProofFailure("bottom", CodeNavigationMismatch, out,
			"collect: the bottom confirmation produced no verifiable verdict within the budget; no further drag is sent")
		if out.after.ID != 0 && out.after.Image != nil {
			return waitFailure("bottom-undecided", before, out), fault
		}
		return nil, fault
	}
}

// listVerdict is the structural predicate of a usable warehouse verdict:
// the warehouse page with a grid-shaped occupancy verdict. A matcher
// reporting another shape is a contract violation, surfaced as a fault
// rather than papered over.
func (run *inventoryRun) listVerdict(m PageMatch) bool {
	if m.List != nil && m.List.weakSelection != nil {
		return false
	}
	if run.inv.storagePage() {
		return m.Page == PageDriveStorage && m.List != nil &&
			len(m.List.Occupied) == len(run.inv.Layout.Slots) &&
			len(m.List.Positions) == len(run.inv.Layout.Slots)
	}
	return m.Page == PageWarehouse && m.List != nil && len(m.List.Occupied) == len(run.inv.Layout.Slots)
}

// positionListVerdict adds the wheel invariant to listVerdict: collection
// is only allowed to act while the frame still shows the wheel position
// this traversal prepared. A wheel change under the same page/geometry
// would otherwise keep the old position's visited map and range. The
// drive-storage page has one mixed list and no wheel, so its invariant is
// the page and grid shape alone.
func (run *inventoryRun) positionListVerdict(m PageMatch) bool {
	if run.inv.storagePage() {
		return run.listVerdict(m)
	}
	return run.listVerdict(m) && m.Wheel != nil && m.Wheel.Position == run.position
}

// checkLedgerViewport rejects detectable list changes between verified
// transitions. The ledger describes the last proven viewport only.
func (run *inventoryRun) checkLedgerViewport(m PageMatch) error {
	if run.ledger == nil {
		return nil
	}
	ok := run.positionListVerdict(m) && run.ledger.agreesWith(m.List.Occupied)
	if ok && run.inv.storagePage() {
		positions := make([]int, len(m.List.Positions))
		for i, p := range m.List.Positions {
			if p.known() {
				positions[i] = p.Position
			}
		}
		ok = run.ledger.positionsAgree(m.List.Occupied, positions)
	}
	if !ok {
		return scan.NewFault(CodePositionLost, fmt.Errorf("collect: %s viewport %d: the observed grid or card slots no longer agree with the slot ledger: %s",
			run.positionLabel(), run.viewport, m.Evidence))
	}
	return nil
}

// selectionMoved reports an unexpected grid shift between the last
// committed list frame and the fresh pre-click frame. It only applies
// after this position resolved a target: the first target may legitimately
// arrive with any selection. A previous frame with no selection (for
// example after the selected item scrolled out of view) has no identity to
// compare and stays unguarded rather than failing a valid walk.
func (run *inventoryRun) selectionMoved(pre PageMatch) bool {
	if !run.selectionTracked || pre.List == nil ||
		run.listMatch.List == nil || run.listMatch.List.Selected < 0 {
		return false
	}
	return pre.List.Selected != run.listMatch.List.Selected
}

// awaitSelectionReturned gives the selected border a bounded chance to
// reappear after a transient animation or a single undecidable frame. It
// still requires the target to stay occupied and the previous selection to
// be stable again; a persistent move or disappearance reaches the deadline
// and remains a position loss.
func (run *inventoryRun) awaitSelectionReturned(ctx context.Context, target, expected int) awaitOutcome {
	return run.awaitSettledSeeded(ctx, func(m PageMatch) bool {
		return run.positionListVerdict(m) && m.List.Occupied[target] && m.List.Selected == expected
	}, nil)
}

// visitSlot processes one occupied, unvisited slot: acquire capacity,
// re-check the premises, verify the pre-click list evidence, click (or
// take the initial read when the target already carries the selection),
// wait for the detail to settle on the target with a content change as the
// association evidence, admit the capture and continue in the same page.
func (run *inventoryRun) visitSlot(ctx context.Context, i int) (err error) {
	row, col := run.inv.Layout.slotPosition(i)
	target := fmt.Sprintf("%s viewport %d slot %d (row %d, column %d)", run.positionLabel(), run.viewport, i, row, col)
	timing := &visitTiming{}
	started := time.Now()
	if a := run.abTiming; a != nil {
		a.stage = "pre_click"
		a.clickFinishedNS = 0
	}
	defer func() {
		if a := run.abTiming; a != nil && err != nil {
			a.failures = append(a.failures, storageABVisitFailure{Visit: run.visitIndex + 1, Viewport: run.viewport, Stage: a.stage, Code: storageABFailureCode(err), AtNS: time.Since(a.started).Nanoseconds()})
		}
		if err != nil || !timing.completed {
			return
		}
		elapsed := time.Since(started)
		run.positionVisitMs += elapsed
		run.logVisit(i, timing, elapsed)
	}()
	for attempt := 0; ; attempt++ {
		timing.retries = attempt
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.h.InputPermitted() {
			return ctx.Err()
		}
		// Capacity first (T5 §4: 控制者先取得队列容量), then the platform
		// premises (重查平台条件), then the pre-click evidence.
		acquireStart := time.Now()
		slot := run.h.Acquire(ctx)
		timing.acquire += time.Since(acquireStart)
		if slot == nil {
			return ctx.Err()
		}
		readyStart := time.Now()
		readyErr := run.observeReady(ctx)
		timing.ready += time.Since(readyStart)
		if readyErr != nil {
			slot.Discard()
			return readyErr
		}
		// The pre-click evidence: the list shows stably with the target
		// slot occupied (T5 §4.1: 列表仍属于同一范围，目标格位有物品且位置
		// 可对应). The last admitted frame is already a stable observation
		// made after the previous action, so it can seed this wait. A
		// recent, still-current admission can cover the same-row check.
		preStart := time.Now()
		seed := run.preClickSeed(i)
		focusedInput := run.inv.focusedStorageDetail && attempt == 0 && seed != nil && run.pacedStorageDetailEnabled(seed.frame) &&
			run.focusedStorageAnchor(storagePixelMatcher(run.inv.matcher()), seed.frame, i) != nil
		var pre awaitOutcome
		waitingForBadges := false
		if run.canReuseAdmittedPreClick(seed, i, attempt, focusedInput, preStart) {
			pre = *seed
			pre.class = awaitStable
		} else {
			minimum := run.inv.stableFrames()
			if focusedInput && minimum == DefaultStableFrames {
				minimum = 2
			}
			checkStorageBadges := run.inv.fullScope() && run.storageDetailRecoveryEnabled() && run.ledger != nil &&
				run.rangeProof.Verified && run.filterActive
			pre = run.awaitCheckedFramesWithReader(ctx, func(f platform.Frame, m PageMatch) (bool, error) {
				if !run.positionListVerdict(m) {
					return false, nil
				}
				if checkStorageBadges {
					if !run.ledger.agreesWith(m.List.Occupied) {
						return false, run.checkLedgerViewport(m)
					}
					cells := run.ledger.visible()
					unreadable := false
					for slot, pos := range m.List.Positions {
						if !m.List.Occupied[slot] {
							continue
						}
						if !pos.known() {
							unreadable = true
						} else if pos.Position != cells[slot].Position {
							return false, run.checkLedgerViewport(m)
						}
					}
					// After a dropout, only a fresh readable frame can restart the streak.
					waitingForBadges = unreadable || (waitingForBadges && f.Reused)
					if waitingForBadges {
						return false, nil
					}
				}
				return m.List.Occupied[i], nil
			}, seed, run.preClickFrameMatcher(), minimum, run.storagePreClickReader(attempt, focusedInput))
		}
		timing.preClick += time.Since(preStart)
		switch pre.class {
		case awaitStable:
		case awaitCanceled, awaitFrameErr:
			slot.Discard()
			return pre.err
		case awaitGeometry:
			slot.Discard()
			return run.geometryChanged(pre.frame)
		default:
			slot.Discard()
			if pre.match.Page == PageWarehouse && !run.listVerdict(pre.match) {
				return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
					"collect: the matcher's list evidence does not fit the %d-slot grid: %s",
					len(run.inv.Layout.Slots), pre.match.Evidence))
			}
			return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
				"collect: the list never showed %s occupied and stable within the budget (last verdict %s, frame %d, waitingBadges=%t: %s)",
				target, pre.match.Page, pre.frame.ID, waitingForBadges, pre.match.Evidence))
		}
		// A click can make the client scroll the selected item into view
		// after the detail settled. No input since the last admitted item
		// should move the list, so a changed or vanished selection means
		// the next click would address a different grid position. A live
		// cloud stream can also lose the selection border for a frame or
		// two while the UI animates; do not turn that transient miss into
		// a position loss until a bounded fresh observation confirms it.
		if run.selectionMoved(pre.match) {
			focusedInput = false
			expected := run.listMatch.List.Selected
			log.Printf("youkai: collect: %s: selection moved from slot %d to %d between visits (last frame %d reused=%t, pre-click frame %d reused=%t); waiting for slot %d to return before the click (%s)",
				target, expected, pre.match.List.Selected,
				run.lastFrame.ID, run.lastFrame.Reused, pre.frame.ID, pre.frame.Reused, expected, pre.match.Evidence)
			restoreStart := time.Now()
			restored := run.awaitSelectionReturned(ctx, i, expected)
			restoreElapsed := time.Since(restoreStart)
			timing.preClick += restoreElapsed
			timing.selectWait += restoreElapsed
			switch restored.class {
			case awaitStable:
				log.Printf("youkai: collect: %s: selection returned to slot %d on frame %d; continuing with the pre-click evidence",
					target, expected, restored.frame.ID)
				pre = restored
			case awaitCanceled, awaitFrameErr:
				slot.Discard()
				return restored.err
			case awaitGeometry:
				slot.Discard()
				return run.geometryChanged(restored.frame)
			default:
				slot.Discard()
				lastSeen := -2
				if restored.match.List != nil {
					lastSeen = restored.match.List.Selected
				}
				return scan.NewFault(CodePositionLost, fmt.Errorf(
					"collect: the list selection did not return to slot %d (last seen %d) while preparing %s; the grid no longer maps to the visited positions (%s)",
					expected, lastSeen, target, restored.match.Evidence))
			}
		}
		if err := run.checkLedgerViewport(pre.match); err != nil {
			slot.Discard()
			return err
		}
		if err := run.requireCardPosition(pre.match, i, target); err != nil {
			slot.Discard()
			return err
		}
		run.listMatch = pre.match
		run.lastFrame = pre.frame
		preSelected := pre.match.List.Selected

		// Initial read: the target already carries the selection border
		// and no click has been sent yet in this position. Clicking an
		// already-selected target cannot produce the content change the
		// transition rule requires, so this is the only path that admits
		// it.
		if preSelected == i {
			if !run.allowInitial {
				slot.Discard()
				return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
					"collect: %s is already selected after a click was sent earlier in this position; the shown detail cannot be attributed to a transition",
					target))
			}
			detailStart := time.Now()
			out, err := run.awaitTargetDetail(ctx, platform.Frame{}, i, true)
			timing.detail += time.Since(detailStart)
			if err != nil {
				slot.Discard()
				return err
			}
			switch out.class {
			case awaitStable:
				if err := run.requireDetailPosition(out.match, i, target); err != nil {
					slot.Discard()
					return err
				}
				return run.admit(slot, out, pre.frame, pre.match, i, row, col, AssociationInitial, 0, nil, attempt+1, target, timing)
			case awaitCanceled, awaitFrameErr:
				slot.Discard()
				return out.err
			case awaitGeometry:
				slot.Discard()
				return run.geometryChanged(out.frame)
			default:
				slot.Discard()
				return run.detailFault(out, pre.frame, preSelected, i, true, target)
			}
		}

		// One short click on the target slot (T5 §4: 再发一次短点击).
		clickStart := time.Now()
		var hold time.Duration
		if focusedInput && !run.clickHoldFallback && preSelected == i-1 {
			m := storagePixelMatcher(run.inv.matcher())
			if m != nil && m.coversStorageDetail(pre.frame) && run.focusedStorageAnchor(m, pre.frame, i) != nil {
				hold = focusedClickHold
			}
		}
		clickUsedFocusedHold := hold > 0
		res := run.view.Dispatch(platform.InputOp{
			Kind:     platform.InputClick,
			Geometry: run.geo,
			FrameID:  pre.frame.ID,
			At:       run.inv.Layout.slotCenter(i),
			Hold:     hold,
		})
		tracePageUnknownInput(run, i, pre.frame.ID, res)
		if a := run.abTiming; a != nil {
			a.stage = "normal_detail"
			if !res.FinishedAt.IsZero() {
				a.clickFinishedNS = res.FinishedAt.Sub(a.started).Nanoseconds()
			}
		}
		timing.click += time.Since(clickStart)
		if err := run.dispatchOutcome(ctx, res); err != nil {
			slot.Discard()
			return err
		}
		run.allowInitial = false

		baseline := run.detailBaseline(pre.frame)
		detailStart := time.Now()
		var out detailOutcome
		if run.storageDetailRecoveryEnabled() {
			out, err = run.awaitDetailFramesAnchored(ctx, baseline, pre.match.Detail, i, false, nil, true, pre.frame)
		} else {
			out, err = run.awaitTargetDetail(ctx, baseline, i, false)
		}
		timing.detail += time.Since(detailStart)
		if err != nil {
			slot.Discard()
			return err
		}
		switch out.class {
		case awaitStable:
			if err := run.requireDetailPosition(out.match, i, target); err != nil {
				slot.Discard()
				return err
			}
			return run.admit(slot, out, pre.frame, pre.match, i, row, col, AssociationTransition, pre.frame.ID, nil, attempt+1, target, timing)
		case awaitCanceled, awaitFrameErr:
			slot.Discard()
			return out.err
		case awaitGeometry:
			slot.Discard()
			return run.geometryChanged(out.frame)
		default: // awaitDeadline
			if out.sawTargetBadgeTransient {
				slot.Discard()
				tracePageUnknownTimeout(run, i, out)
				return scan.NewFault(CodePositionLost, fmt.Errorf(
					"collect: %s did not independently settle after a target badge dropout within the detail wait", target))
			}
			if out.sawBadgeTransient && !out.badgeRecovered {
				slot.Discard()
				tracePageUnknownTimeout(run, i, out)
				return run.badgeTransientFault(target)
			}
			if out.detailDeferred {
				slot.Discard()
				tracePageUnknownTimeout(run, i, out)
				return run.detailFault(out, baseline, preSelected, i, false, target)
			}
			if run.ineffectiveClick(out, baseline, preSelected) {
				if attempt < run.inv.maxRetries() {
					if clickUsedFocusedHold && !run.clickHoldFallback {
						run.clickHoldFallback = true
						log.Printf("youkai: collect: focused click hold %s missed %s; falling back to default click hold for the rest of the scan",
							focusedClickHold, target)
					}
					// The click verifiably did nothing: re-establish every
					// precondition and re-dispatch within the bound.
					slot.Discard()
					continue
				}
				slot.Discard()
				tracePageUnknownTimeout(run, i, out)
				return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
					"collect: clicking %s never took effect within the budget (attempt %d): %s",
					target, attempt+1, out.match.Evidence))
			}
			if run.sameDetailSelection(out, i) {
				// The selection reached the target but the settled detail
				// stayed the same as the comparison baseline. One reference
				// round trip may still prove the target's detail; it is not
				// a retry of the ineffective click above (T5 §4).
				err := run.referenceRoundTrip(ctx, slot, out, pre.frame, pre.match, i, preSelected, row, col, attempt, target, timing)
				if err != nil {
					tracePageUnknownReferenceFault(run, i, platform.Frame{}, PageMatch{}, err)
				}
				return err
			}
			slot.Discard()
			tracePageUnknownTimeout(run, i, out)
			return run.detailFault(out, baseline, preSelected, i, false, target)
		}
	}
}

func (run *inventoryRun) positionLabel() string {
	if run.inv.storagePage() {
		if run.position >= 1 && run.position <= 6 {
			return fmt.Sprintf("card slot %d", run.position)
		}
		return "drive storage"
	}
	return fmt.Sprintf("wheel position %d", run.position)
}

// preClickSeed returns the last admitted frame as the first stability
// sample for the next pre-click wait when it still proves the target
// occupied in the same wheel position. No input happened after that frame,
// so it is a valid action-before observation; the wait still requires
// fresh observations to confirm the list is current.
func (run *inventoryRun) preClickSeed(i int) *awaitOutcome {
	if run.lastFrame.ID == 0 || run.lastFrame.Geometry != run.geo {
		return nil
	}
	if !run.listVerdict(run.listMatch) || !run.listMatch.List.Occupied[i] {
		return nil
	}
	if run.inv.storagePage() {
		if len(run.listMatch.List.Positions) != len(run.inv.Layout.Slots) ||
			!run.listMatch.List.Positions[i].known() {
			return nil
		}
		return &awaitOutcome{frame: run.lastFrame, match: run.listMatch, expected: true}
	}
	if run.listMatch.Wheel == nil || run.listMatch.Wheel.Position != run.position {
		return nil
	}
	return &awaitOutcome{frame: run.lastFrame, match: run.listMatch, expected: true}
}

// detailBaseline chooses the detail comparison frame for the next click.
// On drive storage the fresh pre-click frame is the authoritative "before"
// observation: the right pane can already show a detail that differs from
// the last admitted item, and after the click that same pane may remain
// unchanged. Comparing only with the last admitted frame would mislabel that
// unchanged old pane as a transition when the old and target cards share a
// slot. The old warehouse keeps its cloud-video lag guard (the last admitted
// detail frame); both paths fall back to the other frame when one is missing.
func (run *inventoryRun) detailBaseline(pre platform.Frame) platform.Frame {
	if run.inv != nil && run.inv.storagePage() {
		if pre.ID != 0 {
			return pre
		}
		if run.lastDetailFrame.ID != 0 {
			return run.lastDetailFrame
		}
		return pre
	}
	if run.lastDetailFrame.ID != 0 {
		return run.lastDetailFrame
	}
	return pre
}

// ineffectiveClick reports the deadline case the table calls "选中框没动，
// 详情 Same": the selection is still where it was before the click and the
// detail did not change, so re-clicking cannot skip a position. A page
// that became undecidable is never retried blindly.
func (run *inventoryRun) ineffectiveClick(out detailOutcome, pre platform.Frame, preSelected int) bool {
	if !run.listVerdict(out.match) {
		return false
	}
	if out.lastSelected != preSelected || out.sawDifferent {
		return false
	}
	return run.inv.matcher().CompareDetail(pre, out.frame) == DetailSame
}

// sameDetailSelection reports the deadline case the attribution rule
// sends to one reference round trip: the selection reached the target and
// the pane settled on content that was not proven different from the
// baseline. That covers a stable equal pane and a stable comparison that
// falls between the calibrated same/different bands; the reference round
// trip is the only honest way to decide the latter. A transient crossfade
// or a never-settled pane is unclear rather than "same", and a click that
// never moved the selection is an ineffective click with its own retry
// path. Sending a verification click while the first click's effect is
// still unclear would violate T5 §4's rule against a next action from an
// unclear result.
func (run *inventoryRun) sameDetailSelection(out detailOutcome, target int) bool {
	return run.listVerdict(out.match) && out.match.List.Selected == target &&
		out.sawPopulated && out.settledNotDifferent
}

// referenceSlot picks the one visible occupied slot used as the
// distinguishable reference for a same-detail target. The target is
// excluded, and so is the slot selected before the target's click: the
// pre-click frame carried exactly the detail the target repeated, so
// clicking that slot back would only repeat the same ambiguity. Among the
// remaining occupied slots the nearest grid neighbor wins (reading order
// breaks ties), keeping the click inside the current viewport. A scoped
// drive-storage rescan additionally excludes cards whose badge lies outside
// the declared positions, so a reference never clicks outside the approved
// range. No scroll is ever used to find a reference.
func (run *inventoryRun) referenceSlot(m PageMatch, target, previous int) (int, bool) {
	if !run.listVerdict(m) {
		return 0, false
	}
	l := run.inv.Layout
	targetRow, targetColumn := l.slotPosition(target)
	best, bestDistance := -1, 0
	bestDifferent := false
	bestSafeRow := false
	targetPosition := 0
	if run.inv.storagePage() && run.inv.fullScope() && m.List.Positions[target].known() {
		targetPosition = m.List.Positions[target].Position
	}
	for i, occupied := range m.List.Occupied {
		if !occupied || i == target || i == previous {
			continue
		}
		if run.inv.storagePage() && len(run.inv.positions) > 0 {
			pos := m.List.Positions[i]
			if !pos.known() || !containsPosition(run.inv.positions, pos.Position) {
				continue
			}
		}
		row, column := l.slotPosition(i)
		// Clicking the top row while !Top or the bottom row while !Bottom
		// triggers ZZZ's drive-storage auto-scroll, shifting the grid out
		// from under the reference round trip. Prefer interior rows first.
		safeRow := true
		if run.inv.storagePage() && l.Rows >= 3 {
			if (row == 0 && !m.List.Top) || (row == l.Rows-1 && !m.List.Bottom) {
				safeRow = false
			}
		}
		distance := absInt(row-targetRow) + absInt(column-targetColumn)
		different := targetPosition != 0 && m.List.Positions[i].known() && m.List.Positions[i].Position != targetPosition
		better := best < 0 ||
			(safeRow && !bestSafeRow) ||
			(safeRow == bestSafeRow && different && !bestDifferent) ||
			(safeRow == bestSafeRow && different == bestDifferent && distance < bestDistance)
		if better {
			best, bestDistance, bestDifferent, bestSafeRow = i, distance, different, safeRow
		}
	}
	return best, best >= 0
}

// awaitReferenceDetail shares the verified weak-border wait only when
// its expected position comes from the verified current ledger.
func (run *inventoryRun) awaitReferenceDetail(ctx context.Context, baseline platform.Frame, baselineDetail *DetailEvidence, target int) (detailOutcome, error) {
	if run.storageDetailRecoveryEnabled() && run.ledger != nil {
		cells := run.ledger.visible()
		if target >= 0 && target < len(cells) && cells[target].Position > 0 {
			return run.awaitNormalTargetDetail(ctx, baseline, baselineDetail, target)
		}
	}
	return run.awaitDetail(ctx, baseline, target, false)
}

// referenceRoundTrip resolves one same-detail target with the single
// round trip T5 §4 allows: click a different visible occupied slot, prove
// its detail differs from the target's and holds stable, then click the
// target back and prove the returned detail differs from the reference and
// holds stable. Success admits the target once, with the reference slot
// and frame as evidence; the reference slot itself is never admitted and
// never consumes a visited position. Any failure — no usable reference, an
// ineffective reference click, the same reference detail, a failed return
// click or an unstable pane — stops the walk and keeps the already
// admitted results. There is exactly one round trip: no retry, no scroll.
func (run *inventoryRun) referenceRoundTrip(ctx context.Context, slot *scan.Slot, targetOut detailOutcome, pre platform.Frame, preMatch PageMatch, target, previous, row, column, attempt int, targetName string, timing *visitTiming) error {
	referenceStart := time.Now()
	if timing == nil {
		timing = &visitTiming{}
	}
	tracePageUnknownStage(run, "reference-preparation")
	if err := run.checkLedgerViewport(targetOut.match); err != nil {
		slot.Discard()
		tracePageUnknownFrameFault(run, target, targetOut.frame, targetOut.match, true, err)
		return err
	}
	ref, ok := run.referenceSlot(targetOut.match, target, previous)
	if !ok {
		slot.Discard()
		err := scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the selection reached %s but its settled detail was not proven different from the comparison baseline, and no other visible occupied slot is available as a distinguishable reference (T5 §4): %s",
			targetName, targetOut.match.Evidence))
		tracePageUnknownReferenceFault(run, target, platform.Frame{}, PageMatch{}, err)
		return err
	}
	refRow, refColumn := run.inv.Layout.slotPosition(ref)
	log.Printf("youkai: collect: %s: the settled detail was not proven different after the click; trying one reference round trip via slot %d (row %d, column %d)",
		targetName, ref, refRow, refColumn)

	// The reference click needs its own stable pre-click frame with the
	// target still selected; this only re-observes, it never scrolls.
	preRef := run.awaitSettledSeeded(ctx, func(m PageMatch) bool {
		return run.listVerdict(m) && m.List.Selected == target && m.List.Occupied[ref] && m.Detail != nil
	}, &awaitOutcome{frame: targetOut.frame, match: targetOut.match, expected: true})
	switch preRef.class {
	case awaitStable:
		tracePageUnknownObserve(run, preRef.frame, preRef.match, target, detailOutcome{})
	case awaitCanceled, awaitFrameErr:
		if preRef.frame.ID != 0 {
			tracePageUnknownObserve(run, preRef.frame, preRef.match, target, detailOutcome{})
		}
		slot.Discard()
		return preRef.err
	case awaitGeometry:
		slot.Discard()
		err := run.geometryChanged(preRef.frame)
		tracePageUnknownFrameFault(run, target, preRef.frame, PageMatch{}, false, err)
		return err
	default:
		slot.Discard()
		err := scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the same-detail reference round trip for %s could not establish a stable pre-reference frame with the target selected and reference slot %d occupied: %s",
			targetName, ref, preRef.match.Evidence))
		if preRef.frame.ID != 0 && !run.listVerdict(preRef.match) {
			tracePageUnknownFrameFault(run, target, preRef.frame, preRef.match, true, err)
		} else if preRef.frame.ID != 0 {
			tracePageUnknownWaitTimeout(run, target, detailOutcome{frame: preRef.frame, match: preRef.match}, err)
		} else {
			tracePageUnknownReferenceFault(run, target, platform.Frame{}, PageMatch{}, err)
		}
		return err
	}
	if err := run.checkLedgerViewport(preRef.match); err != nil {
		slot.Discard()
		tracePageUnknownFrameFault(run, target, preRef.frame, preRef.match, true, err)
		return err
	}
	run.listMatch = preRef.match
	run.lastFrame = preRef.frame
	if got := run.inv.matcher().CompareDetail(targetOut.frame, preRef.frame); got != DetailSame {
		slot.Discard()
		err := scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the target %s's detail changed while preparing the reference (frames %d -> %d compare %v); one round trip can no longer attribute the click",
			targetName, targetOut.frame.ID, preRef.frame.ID, got))
		tracePageUnknownFrameFault(run, target, preRef.frame, preRef.match, true, err)
		return err
	}

	if err := run.observeReady(ctx); err != nil {
		slot.Discard()
		return err
	}
	tracePageUnknownStage(run, "reference-wait")
	res := run.view.Dispatch(platform.InputOp{
		Kind:     platform.InputClick,
		Geometry: run.geo,
		FrameID:  preRef.frame.ID,
		At:       run.inv.Layout.slotCenter(ref),
	})
	tracePageUnknownAction(run, "reference-click", ref, preRef.frame.ID, res)
	if a := run.abTiming; a != nil {
		a.stage = "reference_out"
		if !res.FinishedAt.IsZero() {
			a.clickFinishedNS = res.FinishedAt.Sub(a.started).Nanoseconds()
		}
	}
	if err := run.dispatchOutcome(ctx, res); err != nil {
		slot.Discard()
		return err
	}
	refOut, err := run.awaitReferenceDetail(ctx, preRef.frame, preRef.match.Detail, ref)
	if err != nil {
		if refOut.frame.ID != 0 {
			tracePageUnknownObserve(run, refOut.frame, refOut.match, target, detailOutcome{})
		}
		slot.Discard()
		return err
	}
	if refOut.frame.ID != 0 {
		tracePageUnknownObserve(run, refOut.frame, refOut.match, target, detailOutcome{})
	}
	switch refOut.class {
	case awaitStable:
	case awaitCanceled, awaitFrameErr:
		slot.Discard()
		return refOut.err
	case awaitGeometry:
		slot.Discard()
		err := run.geometryChanged(refOut.frame)
		tracePageUnknownFrameFault(run, target, refOut.frame, PageMatch{}, false, err)
		return err
	case awaitDeadline:
		slot.Discard()
		err := run.referenceFault("the reference click", refOut, targetName, ref)
		if refOut.frame.ID != 0 && run.listVerdict(refOut.match) && refOut.match.List != nil &&
			refOut.match.List.Selected == ref && refOut.sawDifferent {
			tracePageUnknownWaitTimeout(run, target, refOut, err)
		} else if refOut.frame.ID != 0 {
			tracePageUnknownFrameFault(run, target, refOut.frame, refOut.match, true, err)
		} else {
			tracePageUnknownReferenceFault(run, target, platform.Frame{}, PageMatch{}, err)
		}
		return err
	default:
		slot.Discard()
		err := run.referenceFault("the reference click", refOut, targetName, ref)
		tracePageUnknownFrameFault(run, target, refOut.frame, refOut.match, true, err)
		return err
	}
	if err := run.checkLedgerViewport(refOut.match); err != nil {
		slot.Discard()
		tracePageUnknownFrameFault(run, target, refOut.frame, refOut.match, true, err)
		return err
	}
	run.listMatch = refOut.match
	run.lastFrame = refOut.frame
	log.Printf("youkai: collect: %s: reference slot %d selected, its detail differs from the target's and held stable on frame %d",
		targetName, ref, refOut.frame.ID)

	tracePageUnknownStage(run, "return-preparation")
	if err := run.observeReady(ctx); err != nil {
		slot.Discard()
		return err
	}
	res = run.view.Dispatch(platform.InputOp{
		Kind:     platform.InputClick,
		Geometry: run.geo,
		FrameID:  refOut.frame.ID,
		At:       run.inv.Layout.slotCenter(target),
	})
	tracePageUnknownAction(run, "return-click", target, refOut.frame.ID, res)
	if a := run.abTiming; a != nil {
		a.stage = "reference_return"
		if !res.FinishedAt.IsZero() {
			a.clickFinishedNS = res.FinishedAt.Sub(a.started).Nanoseconds()
		}
	}
	if err := run.dispatchOutcome(ctx, res); err != nil {
		slot.Discard()
		return err
	}
	tracePageUnknownStage(run, "return-wait")
	backOut, err := run.awaitReferenceDetail(ctx, refOut.frame, refOut.match.Detail, target)
	if err != nil {
		if backOut.frame.ID != 0 {
			tracePageUnknownObserve(run, backOut.frame, backOut.match, target, detailOutcome{})
		}
		slot.Discard()
		return err
	}
	if backOut.frame.ID != 0 {
		tracePageUnknownObserve(run, backOut.frame, backOut.match, target, detailOutcome{})
	}
	switch backOut.class {
	case awaitStable:
		log.Printf("youkai: collect: %s: return click selected the target and its detail differs from reference frame %d, stable on frame %d",
			targetName, refOut.frame.ID, backOut.frame.ID)
		if err := run.requireDetailPosition(backOut.match, target, targetName); err != nil {
			slot.Discard()
			tracePageUnknownFrameFault(run, target, backOut.frame, backOut.match, true, err)
			return err
		}
		timing.reference += time.Since(referenceStart)
		return run.admit(slot, backOut, pre, preMatch, target, row, column, AssociationReference, pre.ID,
			&referenceCapture{slot: ref, row: refRow, column: refColumn, frame: refOut.frame}, attempt+1, targetName, timing)
	case awaitCanceled, awaitFrameErr:
		slot.Discard()
		return backOut.err
	case awaitGeometry:
		slot.Discard()
		err := run.geometryChanged(backOut.frame)
		tracePageUnknownFrameFault(run, target, backOut.frame, PageMatch{}, false, err)
		return err
	case awaitDeadline:
		slot.Discard()
		err := run.referenceFault("the return click on the target", backOut, targetName, ref)
		if backOut.frame.ID != 0 && run.listVerdict(backOut.match) && backOut.match.List != nil &&
			backOut.match.List.Selected == target && backOut.sawDifferent {
			tracePageUnknownWaitTimeout(run, target, backOut, err)
		} else if backOut.frame.ID != 0 {
			tracePageUnknownFrameFault(run, target, backOut.frame, backOut.match, true, err)
		} else {
			tracePageUnknownReferenceFault(run, target, platform.Frame{}, PageMatch{}, err)
		}
		return err
	default:
		slot.Discard()
		err := run.referenceFault("the return click on the target", backOut, targetName, ref)
		tracePageUnknownFrameFault(run, target, backOut.frame, backOut.match, true, err)
		return err
	}
}

// referenceFault classifies a failed leg of the reference round trip. A
// page that stopped being a warehouse verdict is a navigation fault; every
// other outcome is unattributed, because the target's detail was never
// proven distinct from the reference with a stable pair.
func (run *inventoryRun) referenceFault(step string, out detailOutcome, target string, ref int) error {
	if !run.listVerdict(out.match) {
		return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: the page became undecidable during %s of the same-detail reference round trip for %s (last verdict %s): %s",
			step, target, out.match.Page, out.match.Evidence))
	}
	return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
		"collect: the same-detail reference round trip for %s failed at %s (reference slot %d, last selection %d, detail decidable %t, detail changed %t): %s",
		target, step, ref, out.lastSelected, out.sawPopulated, out.sawDifferent, out.match.Evidence))
}

// detailFault classifies a detail wait that ended without a stable,
// attributable detail (design §3's deadline table).
func (run *inventoryRun) detailFault(out detailOutcome, pre platform.Frame, preSelected, target int, initial bool, targetName string) error {
	if !run.listVerdict(out.match) {
		return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: the page became undecidable while waiting for the detail of %s (last verdict %s): %s",
			targetName, out.match.Page, out.match.Evidence))
	}
	selected := out.match.List.Selected
	if initial {
		switch {
		case selected != target:
			return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
				"collect: the initially selected target %s lost its selection border while its detail settled (now slot %d)",
				targetName, selected))
		case !out.sawPopulated:
			return scan.NewFault(CodeDetailUnresolved, fmt.Errorf(
				"collect: the detail pane of the initially selected %s never became decidable within the budget: %s",
				targetName, out.match.Evidence))
		default:
			return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
				"collect: the initial detail of %s never held stable within the budget: %s",
				targetName, out.match.Evidence))
		}
	}
	switch {
	case selected == target && !out.sawPopulated:
		return scan.NewFault(CodeDetailUnresolved, fmt.Errorf(
			"collect: the detail pane of %s never became decidable within the budget: %s",
			targetName, out.match.Evidence))
	case selected == target && !out.sawDifferent:
		return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the selection reached %s but the detail never changed from its comparison baseline and no reference round trip resolved it (T5 §4): %s",
			targetName, out.match.Evidence))
	case selected == target:
		return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the detail of %s changed but never held stable for the required window: %s",
			targetName, out.match.Evidence))
	case selected == preSelected:
		return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the selection's effect from clicking %s could not be verified (still slot %d, detail evidence %v): %s",
			targetName, selected, run.inv.matcher().CompareDetail(pre, out.frame), out.match.Evidence))
	default:
		return scan.NewFault(CodeDetailUnattributed, fmt.Errorf(
			"collect: the selection landed on slot %d instead of %s: %s",
			selected, targetName, out.match.Evidence))
	}
}

// referenceCapture is one successful reference round trip's provenance
// before it becomes the Observation's public ReferenceEvidence.
type referenceCapture struct {
	slot, row, column int
	frame             platform.Frame
}

// mergeManagement unions per-frame badge verdicts. The lock flashes, so a
// single frame may miss its annulus; a positive lock in any frame wins
// over none or unknown, and a red trash glyph in any frame wins over none.
// Locked and discarded together are contradictory and stay unknown.
func mergeManagement(states ...ManagementState) ManagementState {
	locked, discarded, none, unknown := false, false, false, false
	for _, state := range states {
		switch state {
		case ManagementLocked:
			locked = true
		case ManagementDiscarded:
			discarded = true
		case ManagementNone:
			none = true
		default:
			unknown = true
		}
	}
	switch {
	case locked && discarded:
		return ManagementUnknown
	case locked:
		return ManagementLocked
	case discarded:
		return ManagementDiscarded
	case unknown:
		return ManagementUnknown
	case none:
		return ManagementNone
	default:
		return ManagementUnknown
	}
}

// managementVerdict combines the list badges from the target's pre-click
// and final frames with the detail page's top indicator. The list badge is
// primary: locked must be confirmed by a filled top indicator, and
// discarded/none by an open one. A missing, unreadable or disagreeing
// source yields an empty observation state (JSON null), never none.
func managementVerdict(pre, out PageMatch, slot int) (string, string) {
	var states []ManagementState
	for _, match := range []PageMatch{pre, out} {
		if match.List != nil && slot >= 0 && slot < len(match.List.Management) {
			states = append(states, match.List.Management[slot])
		}
	}
	listState := mergeManagement(states...)
	topState := TopManagementUnknown
	if out.List != nil {
		topState = out.List.TopManagement
	}
	evidence := fmt.Sprintf("list badge %s across %d frame(s), top indicator %s",
		managementStateName(listState), len(states), topManagementName(topState))
	if listState == ManagementUnknown {
		return "", evidence
	}
	switch listState {
	case ManagementLocked:
		if topState != TopManagementLocked {
			return "", evidence + ": the top indicator does not confirm locked"
		}
	case ManagementDiscarded, ManagementNone:
		if topState != TopManagementUnlocked {
			return "", evidence + ": the top indicator does not confirm an unlocked state"
		}
	default:
		return "", evidence
	}
	return string(listState), evidence
}

// mergeAvatar unions per-frame avatar verdicts. A positive avatar wins
// over an unreadable frame, but present and absent together are
// contradictory and stay unknown.
func mergeAvatar(states ...AvatarState) AvatarState {
	present, absent, unknown := false, false, false
	for _, state := range states {
		switch state {
		case AvatarPresent:
			present = true
		case AvatarAbsent:
			absent = true
		default:
			unknown = true
		}
	}
	switch {
	case present && absent:
		return AvatarUnknown
	case present:
		return AvatarPresent
	case unknown:
		return AvatarUnknown
	case absent:
		return AvatarAbsent
	default:
		return AvatarUnknown
	}
}

// equippedVerdict combines the detail avatar (primary) with the target
// cell's top-right avatar (confirmation). Only present/present becomes
// equipped and absent/absent unequipped; a conflict or an unreadable
// source yields an empty observation state (JSON null). Agent identity is
// not read here (PR 6b).
func equippedVerdict(pre, out PageMatch, slot int) (string, string) {
	detail := AvatarUnknown
	if out.Detail != nil {
		detail = out.Detail.Avatar
	}
	var states []AvatarState
	for _, match := range []PageMatch{pre, out} {
		if match.List != nil && slot >= 0 && slot < len(match.List.Avatars) {
			states = append(states, match.List.Avatars[slot])
		}
	}
	list := mergeAvatar(states...)
	evidence := fmt.Sprintf("detail avatar %s, list avatar %s across %d frame(s)",
		avatarName(detail), avatarName(list), len(states))
	switch {
	case detail == AvatarPresent && list == AvatarPresent:
		return EquippedStateEquipped, evidence
	case detail == AvatarAbsent && list == AvatarAbsent:
		return EquippedStateUnequipped, evidence
	case out.Page == PageDriveStorage && detail == AvatarAbsent && !slices.Contains(states, AvatarPresent):
		// The visible detail placeholder is sufficient for this page.
		// A readable portrait on the list remains contradictory evidence.
		return EquippedStateUnequipped, evidence
	default:
		return "", evidence + ": the detail and list evidence do not agree on presence"
	}
}

func managementStateName(state ManagementState) string {
	if state == ManagementUnknown {
		return "unknown"
	}
	return string(state)
}

func topManagementName(state TopManagementState) string {
	if state == TopManagementUnknown {
		return "unknown"
	}
	return string(state)
}

func avatarName(state AvatarState) string {
	if state == AvatarUnknown {
		return "unknown"
	}
	return string(state)
}

// admit checks the admission gates and hands one capture to the kernel:
// the target is selected, the detail changed and held stable, and the pane
// shows a calibrated S disc with 3 or 4 substats. A calibrated NotS disc
// is marked visited and discarded without a record; an undecidable rarity
// or line count stops the walk with detailUnresolved. ref is non-nil only
// for a referenceVerified admission.
func (run *inventoryRun) admit(slot *scan.Slot, out detailOutcome, pre platform.Frame, preMatch PageMatch, i, row, col int, assoc Association, preID uint64, ref *referenceCapture, attempt int, target string, timing *visitTiming) error {
	if err := run.checkLedgerViewport(out.match); err != nil {
		slot.Discard()
		return err
	}
	cell := &run.ledger.visible()[i]
	if cell.State != slotUnresolved {
		slot.Discard()
		return scan.NewFault(CodePositionLost, fmt.Errorf("collect: %s cannot be admitted from ledger state %q", target, cell.State))
	}
	if out.match.Detail == nil {
		slot.Discard()
		return scan.NewFault(CodeDetailUnresolved, fmt.Errorf(
			"collect: %s settled without a decidable detail pane: %s", target, out.match.Evidence))
	}
	if timing == nil {
		timing = &visitTiming{}
	}
	timing.quality = out.match.Detail.Quality
	timing.association = assoc
	switch out.match.Detail.Quality {
	case QualityNotS:
		run.preClickAdmissionID = 0
		cell.State = slotNotS
		cell.ResolvedFrameID = out.frame.ID
		run.selectionTracked = true
		run.listMatch = out.match
		run.lastFrame = out.frame
		run.lastDetailFrame = out.frame
		slot.Discard()
		timing.completed = true
		return nil
	case QualityS:
	default:
		slot.Discard()
		return scan.NewFault(CodeDetailUnresolved, fmt.Errorf(
			"collect: %s settled with an undecidable rarity: %s", target, out.match.Evidence))
	}
	if out.match.Detail.Substats != 3 && out.match.Detail.Substats != 4 {
		slot.Discard()
		return scan.NewFault(CodeDetailUnresolved, fmt.Errorf(
			"collect: %s settled with an undecidable substat row count: %s", target, out.match.Evidence))
	}
	managementState, managementEvidence := managementVerdict(preMatch, out.match, i)
	equippedState, equippedEvidence := equippedVerdict(preMatch, out.match, i)
	obs := Observation{
		Image:              out.frame.Image,
		Content:            out.frame.Content,
		FrameID:            out.frame.ID,
		ArrivedAt:          out.frame.ArrivedAt,
		Geometry:           out.frame.Geometry,
		Viewport:           run.viewport,
		Row:                row,
		Column:             col,
		Position:           run.position,
		Page:               run.inv.Layout.Page,
		Quality:            out.match.Detail.Quality,
		RarityFilter:       run.observedRarityFilter(out.match),
		ScrollEvidence:     run.lastScrollEvidence,
		ManagementState:    managementState,
		ManagementEvidence: managementEvidence,
		EquippedState:      equippedState,
		EquippedEvidence:   equippedEvidence,
		FadeGain:           out.fadeGain,
		AvatarMatch:        run.inv.Layout.AvatarMatchSpecFor(i),
		Lines:              run.inv.Layout.detailLines(out.match.Detail.Substats),
		Context:            run.inv.Layout.contextLines(i),
		VisitIndex:         run.visitIndex + 1,
		Association:        assoc,
		PreClickFrameID:    preID,
		Evidence:           run.admissionEvidence(target, pre, out, attempt, assoc, ref),
	}
	if provider, ok := run.view.(nativeLineProvider); ok {
		if img, content, lines, ok := provider.nativeLinesFor(out.frame.ID, obs.Lines); ok {
			obs.LineImage = img
			obs.LineContent = content
			obs.LineRegions = lines
		}
	}
	if ref != nil {
		obs.Reference = &ReferenceEvidence{
			Slot:    ref.slot,
			Row:     ref.row,
			Column:  ref.column,
			FrameID: ref.frame.ID,
		}
	}
	payload := any(obs)
	if run.inv.Project != nil {
		projectStart := time.Now()
		projected, err := run.inv.Project(obs)
		timing.project += time.Since(projectStart)
		if err != nil {
			slot.Discard()
			return scan.NewFault(CodeEvidenceFailed, fmt.Errorf(
				"collect: project %s: %w", target, err))
		}
		payload = projected
	}
	admitStart := time.Now()
	seq, admitErr := slot.Admit(payload)
	timing.admit += time.Since(admitStart)
	if admitErr != nil {
		slot.Discard()
		return scan.NewFault(CodeEvidenceFailed, fmt.Errorf(
			"collect: admit %s: %w", target, admitErr))
	}
	cell.State = slotAdmitted
	cell.ResolvedFrameID = out.frame.ID
	cell.Sequence = seq
	run.visitIndex++
	timing.admitted = true
	timing.visitIndex = run.visitIndex
	timing.seq = int(seq)
	timing.completed = true
	run.listMatch = out.match
	run.lastFrame = out.frame
	run.lastDetailFrame = out.frame
	run.selectionTracked = true
	run.preClickAdmissionID = 0
	if run.inv.focusedStorageDetail && assoc == AssociationTransition && attempt == 1 && run.lastScrollEvidence == "" {
		run.preClickAdmissionID = out.frame.ID
	}
	run.lastScrollEvidence = ""
	return nil
}

// admissionEvidence assembles one admission's prose grounds: the page
// pair, the selection association, the stability and the matcher's own
// confidence description (T5 §6).
func (run *inventoryRun) admissionEvidence(target string, pre platform.Frame, out detailOutcome, attempts int, assoc Association, ref *referenceCapture) string {
	lead := fmt.Sprintf("%s admitted after %d attempt(s): the selection border was already on the target before any click (initial read); the detail held stable on frame %d (geometry %d)",
		target, attempts, out.frame.ID, out.frame.Geometry)
	switch assoc {
	case AssociationTransition:
		lead = fmt.Sprintf("%s admitted after %d attempt(s): pre-click list frame %d showed the target occupied; the detail changed after the click and held stable on frame %d (geometry %d)",
			target, attempts, pre.ID, out.frame.ID, out.frame.Geometry)
	case AssociationReference:
		if ref == nil {
			// admit enforces the pairing; this is only a defensive fallback
			// so evidence never silently loses its provenance.
			lead = fmt.Sprintf("%s admitted after %d attempt(s): a same-detail reference round trip resolved the target; the returned detail held stable on frame %d (geometry %d)",
				target, attempts, out.frame.ID, out.frame.Geometry)
			break
		}
		lead = fmt.Sprintf("%s admitted after %d attempt(s): pre-click frame %d showed the target occupied but the settled detail was not proven different from the comparison baseline; one reference round trip selected reference slot %d (row %d, column %d), whose detail differed and held stable on frame %d, then the return click on the target showed a detail different from that reference and stable on frame %d (geometry %d)",
			target, attempts, pre.ID, ref.slot, ref.row, ref.column, ref.frame.ID, out.frame.ID, out.frame.Geometry)
	}
	stability := ""
	span := run.inv.detailStableSpan()
	if out.focusedStableSpan > 0 {
		span = out.focusedStableSpan
	}
	if span > 0 {
		stability = fmt.Sprintf(" for at least %s", span)
	}
	slotEvidence := ""
	if run.inv.storagePage() && out.match.Detail != nil {
		slotEvidence = fmt.Sprintf("; drive-storage card slot %d and detail badge slot %d agree",
			run.position, out.match.Detail.Position.Position)
	}
	return fmt.Sprintf("%s%s%s; matcher: %s", lead, stability, slotEvidence, out.match.Evidence)
}

// storageBadgeDisposition classifies one frame inside the normal
// full-inventory drive-storage target click. It returns:
//   - unconfirmed: non-target badges are unreadable/conflicting, so the
//     frame is skipped and the existing detail wait keeps observing;
//   - ready: every badge, the target card and the target detail are fully
//     confirmed, so a later same-detail deadline may use its existing
//     reference path;
//   - err: a known wrong badge, target/page/selection/filter/occupancy or
//     client drift, which keeps the original safe stop.
//
// It never feeds the production verdict and never supplies a missing badge
// from an earlier frame.
type weakSelectionEvidenceProvider interface {
	weakSelectionEvidence(platform.Frame) (PageMatch, *weakSelectionEvidence)
}

// detailViewportSame proves a weak candidate stayed in the same viewport
// without relying on its unreadable selection border: the list comparison
// must be Stationary, the scrollbar thumb must be available and unchanged,
// and the evidence matcher must not report sub-row movement.
func (run *inventoryRun) detailViewportSame(before, after platform.Frame) (bool, string) {
	return run.detailViewportSameWithSingleEdge(before, after, false)
}

func (run *inventoryRun) detailViewportSameWithSingleEdge(before, after platform.Frame, allowSingleEdge bool) (bool, string) {
	if before.ID == 0 || after.ID == 0 || before.Geometry != after.Geometry || before.Content != after.Content {
		return false, "missing or changed frame geometry/content"
	}
	if sameFrameContent(before, after) {
		return true, "the same immutable frame content"
	}
	sm := run.inv.matcher().MatchScroll(before, after)
	if sm.Displaced || sm.Lost || sm.Undecided || sm.SelectionConflict || !sm.Stationary {
		return false, sm.Evidence
	}
	thumbs, ok := run.inv.matcher().(thumbEdgesReporter)
	if !ok {
		return false, "the scrollbar thumb probe is unavailable"
	}
	bs, be, bok := thumbs.ThumbEdges(before)
	as, ae, aok := thumbs.ThumbEdges(after)
	mover, observedMovement := run.inv.matcher().(scrollMovementProver)
	// A one-pixel change in length with one unchanged endpoint is
	// allowed only with independent list stillness and movement checks.
	edgeOnly := allowSingleEdge && observedMovement &&
		((bs == as && absInt(be-ae) == 1) || (be == ae && absInt(bs-as) == 1))
	if !bok || !aok || ((bs != as || be != ae) && !edgeOnly) {
		return false, fmt.Sprintf("scrollbar thumb changed or unreadable (%d..%d -> %d..%d)", bs, be, as, ae)
	}
	if observedMovement {
		if moved, why := mover.zeroShiftMovement(before, after); moved {
			return false, why
		}
	}
	return true, sm.Evidence
}

// A click can select another card while the viewport remains still. The
// scroll matcher treats that border change as movement or a conflict, so
// recovery across the click needs its own selection-independent proof.
func (run *inventoryRun) targetBadgeViewportSame(before, after platform.Frame, target int) (bool, string) {
	if run.inv == nil || run.inv.Matcher == nil {
		return false, "the viewport matcher is unavailable"
	}
	matcher, ok := run.inv.Matcher.(*ScrollEvidenceMatcher)
	if ok && (matcher == nil || matcher.PixelMatcher == nil || !matcher.valid || target < 0 || target >= len(matcher.L.Slots)) {
		return false, "invalid scroll evidence matcher or target slot"
	}
	stable, why := run.detailViewportSame(before, after)
	if stable || before.ID == 0 || after.ID == 0 || before.Geometry != after.Geometry || before.Content != after.Content {
		return stable, why
	}
	if !ok || !matcher.frameFits(before) || !matcher.frameFits(after) {
		return false, why
	}
	previous := matcher.selectionAnchor(before.Image)
	if previous < 0 || previous == target || matcher.selectionAnchor(after.Image) != target {
		return false, why
	}
	return matcher.detailViewportSameAcrossSelection(before, after, previous, target)
}

// storageWeakSelectionPending accepts one private matcher weak-selection hint
// only in the normal target detail wait. The public matcher still reports the
// same PageUnknown/List=nil as v8. A copied probe, with the prior target
// selection, lets existing structural gates validate the frame; the weak
// frame itself is never admitted or written to the ledger.
func (run *inventoryRun) storageWeakSelectionPending(f platform.Frame, baseline platform.Frame, baselineDetail *DetailEvidence, target int, out *detailOutcome, candidate *storageCandidateMatch, sample *storageABFrameTiming) (pending, comparableDetail bool, err error) {
	if !out.sawTarget || f.Reused || !run.storageDetailRecoveryEnabled() ||
		f.Geometry != run.geo || f.Content != run.inv.Layout.Content ||
		run.ledger == nil || !run.rangeProof.Verified || !run.filterActive {
		return false, false, nil
	}
	provider, ok := run.inv.matcher().(weakSelectionEvidenceProvider)
	if !ok {
		return false, false, nil
	}
	detailed, weak := run.timedStorageWeakMatch(f, provider, candidate, sample)
	if weak == nil || detailed.Page != PageDriveStorage || detailed.List == nil ||
		detailed.List.Selected != -1 || weak.Slot != target {
		return false, false, nil
	}
	anchor := out.lastVerifiedFrame
	incompleteAnchor := anchor.ID == 0
	if incompleteAnchor {
		anchor = out.lastIncompleteStrongFrame
		if anchor.ID == 0 {
			return false, false, nil
		}
	}
	if out.weakSinceStrong && out.tentativeWeakFrames == 0 && out.preClickAnchor.ID == 0 {
		err := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: frame %d shows a second weak target selection without a verified strong frame in between", f.ID))
		tracePageUnknownTerminal(run, f, detailed, target, err, "weak-selection-second")
		return false, false, err
	}
	if !out.weakSinceStrong {
		tracePageUnknownWeak(run, f, weak.Slot, weak.Hits)
	}
	probe := detailed
	list := *detailed.List
	list.Selected = target
	list.weakSelection = nil
	probe.List = &list
	verifiedTarget := platform.Frame{}
	if !incompleteAnchor && out.sawTargetDetail && run.inv.fullScope() && out.preClickAnchor.ID != 0 && !out.preClickAnchor.Reused {
		verifiedTarget = anchor
	}
	unconfirmed, ready, detailDeferred, err := run.storageBadgeDisposition(f, verifiedTarget, baselineDetail, probe, target, true, out.sawTargetDetail)
	if err != nil {
		tracePageUnknownTerminal(run, f, detailed, target, err, "weak-selection-probe")
		return false, false, err
	}
	// A weak transition may see the same trailing-edge raster change
	// as its eventual strong frame. Both stillness checks remain active.
	allowEdge := run.inv.fullScope() && out.preClickAnchor.ID != 0 &&
		!out.preClickAnchor.Reused && anchor.ID < f.ID &&
		f.ArrivedAt.After(anchor.ArrivedAt)
	if stable, why := run.detailViewportSameWithSingleEdge(anchor, f, allowEdge); !stable {
		err := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: frame %d has a weak target selection but its viewport is not proven unchanged from frame %d: %s",
			f.ID, anchor.ID, why))
		tracePageUnknownTerminal(run, f, detailed, target, err, "weak-selection-viewport")
		return false, false, err
	}
	// The checked pre-click view and the same-viewport strong target
	// give a partially readable transition enough context to wait.
	// Disposition above already rejected every known mismatch, and the
	// advancing path still requires a later fully checked strong frame.
	if detailDeferred && run.inv.fullScope() && !out.sawTargetDetail &&
		out.preClickAnchor.ID != 0 && !out.preClickAnchor.Reused &&
		out.preClickAnchor.ID < anchor.ID && out.preClickAnchor.ArrivedAt.Before(anchor.ArrivedAt) &&
		anchor.ID < f.ID && anchor.ArrivedAt.Before(f.ArrivedAt) &&
		(detailed.Detail == nil || detailed.Detail.Position == (PositionVerdict{})) &&
		(!out.weakSinceStrong || (out.tentativeWeakFrames > 0 && f.ID > out.frame.ID && f.ArrivedAt.After(out.frame.ArrivedAt))) {
		const maxTentativeWeakFrames = 4
		stable, _ := run.detailViewportSameWithSingleEdge(out.preClickAnchor, f, allowEdge)
		if stable && out.tentativeWeakFrames < maxTentativeWeakFrames {
			out.tentativeWeakFrames++
			log.Printf("youkai: collect: weak target awaits fresh proof from pre-click anchor: viewport=%d target=%d pre=%d strong=%d frame=%d attempt=%d", run.viewport, target, out.preClickAnchor.ID, anchor.ID, f.ID, out.tentativeWeakFrames)
			return true, false, nil
		}
	}
	// Consecutive weak frames can only buy time for a new strong frame.
	// Recheck occupancy, the readable badges and the target detail badge
	// on every fresh frame. Detail similarity is tested on the eventual
	// strong frames, and this wait neither contributes stability nor
	// allows a different known badge.
	targetBadgePending := verifiedTarget.ID != 0 && unconfirmed && !ready && !detailDeferred &&
		list.Positions[target] == (PositionVerdict{})
	if targetBadgePending && !out.weakSinceStrong {
		return true, false, nil
	}
	if out.weakSinceStrong && !incompleteAnchor && out.preClickAnchor.ID != 0 &&
		run.inv.fullScope() && out.sawTargetDetail && out.verifiedWeakRepeats < 2 &&
		f.ID > out.frame.ID && f.ArrivedAt.After(out.frame.ArrivedAt) &&
		(ready || targetBadgePending) && decidableDisc(detailed.Detail) {
		out.verifiedWeakRepeats++
		log.Printf("youkai: collect: consecutive weak target awaiting strong selection: viewport=%d target=%d frame=%d attempt=%d", run.viewport, target, f.ID, out.verifiedWeakRepeats)
		return true, false, nil
	}
	if out.weakSinceStrong {
		err := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: frame %d shows a second weak target selection without a verified strong frame in between", f.ID))
		tracePageUnknownTerminal(run, f, detailed, target, err, "weak-selection-second")
		return false, false, err
	}
	// At this point geometry, occupancy, target and every readable badge
	// agree. An unreadable non-target badge may consume the one bounded
	// weak wait only if the target's own detail badge already agrees.
	if incompleteAnchor && (unconfirmed || !ready) {
		err := scan.NewFault(CodePositionLost, fmt.Errorf(
			"collect: frame %d cannot verify the full viewport and target detail after an incomplete strong selection", f.ID))
		tracePageUnknownTerminal(run, f, detailed, target, err, "weak-selection-incomplete-anchor")
		return false, false, err
	}
	if unconfirmed && ready {
		return true, false, nil
	}

	// A strong anchor can have a complete grid while the detail pane
	// is still transitioning. Let one weak frame with the same grid
	// and one unreadable non-target badge wait for fresh strong
	// evidence, even if this frame cannot prove the detail association.
	if !incompleteAnchor && detailDeferred && run.inv.fullScope() &&
		f.ID > anchor.ID && f.ArrivedAt.After(anchor.ArrivedAt) &&
		(detailed.Detail == nil || detailed.Detail.Position == (PositionVerdict{})) {
		if unknownOnlyBadgeCount(list) == 1 {
			log.Printf("youkai: collect: weak target and unreadable non-target badge awaiting fresh frame: viewport=%d target=%d anchor=%d frame=%d", run.viewport, target, anchor.ID, f.ID)
			return true, false, nil
		}
	}
	if err := run.checkLedgerViewport(probe); err != nil {
		tracePageUnknownTerminal(run, f, detailed, target, err, "weak-selection-ledger")
		return false, false, err
	}
	return true, ready && detailed.Detail.Quality == QualityS && detailed.Detail.Substats > 0, nil
}

// A conflict cannot use the same grace as one unreadable badge.
func unknownOnlyBadgeCount(list ListEvidence) int {
	unreadable := 0
	for i, pos := range list.Positions {
		if !list.Occupied[i] || pos.known() {
			continue
		}
		if pos.Conflict {
			return len(list.Positions)
		}
		unreadable++
	}
	return unreadable
}

// storageTargetBadgeMayWait permits a bounded stationary wait when a confirmed
// full-scan target card badge transiently drops out during detail recovery.
// It provides no position verdict and never writes the ledger.
func (run *inventoryRun) storageTargetBadgeMayWait(anchor, f platform.Frame, baselineDetail *DetailEvidence, m PageMatch, target, expectedPos int, seenTarget, seenTargetDetail bool) bool {
	if !run.inv.fullScope() || f.Reused || anchor.ID == 0 || f.ID <= anchor.ID ||
		!f.ArrivedAt.After(anchor.ArrivedAt) || (seenTarget && m.List.Selected != target) {
		return false
	}
	if seenTargetDetail {
		if m.Detail == nil || m.Detail.Position != (PositionVerdict{Position: expectedPos}) ||
			m.Detail.Quality != QualityS || m.Detail.Substats == 0 {
			return false
		}
	} else if m.Detail != nil && m.Detail.Position.known() && m.Detail.Position.Position != expectedPos &&
		(baselineDetail == nil || m.Detail.Position != baselineDetail.Position) {
		return false
	}
	stable, _ := run.targetBadgeViewportSame(anchor, f, target)
	return stable
}

const maxTargetRecheckOtherUnconfirmed = 3

func (run *inventoryRun) storageBadgeDisposition(f platform.Frame, badgeAnchor platform.Frame, baselineDetail *DetailEvidence, m PageMatch, target int, seenTarget, seenTargetDetail bool) (unconfirmed, ready, detailDeferred bool, err error) {
	if run.inv == nil || !run.storageDetailRecoveryEnabled() || !run.rangeProof.Verified || run.ledger == nil ||
		!run.filterActive || f.Geometry != run.geo {
		return false, false, false, nil
	}
	if m.Page != PageDriveStorage || m.List == nil {
		if m.Page == PageUnknown && !seenTarget {
			return false, false, false, nil
		}
		return false, false, false, scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: frame %d shows a different page (%s) during detail recovery", f.ID, m.Page))
	}
	if f.Content != run.inv.Layout.Content || m.Filter == nil || m.Filter.State != FilterActive {
		return false, false, false, scan.NewFault(CodePositionLost, fmt.Errorf(
			"collect: frame %d changed client content or filter during detail recovery", f.ID))
	}
	slots := len(run.inv.Layout.Slots)
	if target < 0 || target >= slots || len(m.List.Occupied) != slots || len(m.List.Positions) != slots {
		return false, false, false, run.advanceStateFault("waiting for detail", m)
	}
	cells := run.ledger.visible()
	if len(cells) != slots || !run.ledger.agreesWith(m.List.Occupied) {
		return false, false, false, run.advanceStateFault("waiting for detail", m)
	}
	targetCell := cells[target]
	targetPos := m.List.Positions[target]
	targetUnconfirmed := targetCell.State != "" && targetCell.Position >= 1 && targetCell.Position <= 6 && targetPos == (PositionVerdict{}) &&
		run.storageTargetBadgeMayWait(badgeAnchor, f, baselineDetail, m, target, targetCell.Position, seenTarget, seenTargetDetail)
	if !targetUnconfirmed && (targetCell.State == "" || !targetPos.known() || targetPos.Position != targetCell.Position) {
		var detailPos PositionVerdict
		if m.Detail != nil {
			detailPos = m.Detail.Position
		}
		fault := scan.NewFault(CodePositionLost, fmt.Errorf(
			"collect: target %d lost its confirmed card badge during detail recovery: frame=%d expected=%d got=%+v selected=%d seen_target=%t seen_detail=%t detail_pos=%+v",
			target, f.ID, targetCell.Position, targetPos, m.List.Selected, seenTarget, seenTargetDetail, detailPos))
		tracePageUnknownTargetBadgeFault(run, f, m, target, fault)
		return false, false, false, fault
	}
	// The visible ledger carries the clicked cell's expected position.
	// References may be on a different position from the item being saved.
	var unconfirmedSlots, conflictingSlots []int
	for i, pos := range m.List.Positions {
		if i == target || !m.List.Occupied[i] {
			continue
		}
		if cells[i].State == "" {
			return false, false, false, run.advanceStateFault("waiting for detail", m)
		}
		if pos.known() {
			if pos.Position != cells[i].Position {
				return false, false, false, scan.NewFault(CodePositionLost, fmt.Errorf(
					"collect: frame %d: non-target cell %d says slot %d while the ledger says %d",
					f.ID, i, pos.Position, cells[i].Position))
			}
			continue
		}
		unconfirmed = true
		if targetUnconfirmed {
			if pos == (PositionVerdict{}) {
				unconfirmedSlots = append(unconfirmedSlots, i)
			} else {
				conflictingSlots = append(conflictingSlots, i)
			}
		}
	}
	if targetUnconfirmed {
		if len(unconfirmedSlots)+len(conflictingSlots) > maxTargetRecheckOtherUnconfirmed {
			fault := scan.NewFault(CodePositionLost, fmt.Errorf(
				"collect: frame %d failed the non-target badge check while rechecking target %d: unconfirmedSlots=%v conflictingSlots=%v",
				f.ID, target, unconfirmedSlots, conflictingSlots))
			tracePageUnknownTargetBadgeFault(run, f, m, target, fault)
			return false, false, false, fault
		}
		return true, false, false, nil
	}
	if m.List.Selected != target {
		if seenTarget {
			return false, false, false, scan.NewFault(CodePositionLost, fmt.Errorf(
				"collect: frame %d moved the selected target away from %d during detail recovery", f.ID, target))
		}
		return false, false, false, nil
	}
	detailReady := false
	if m.Detail == nil {
		detailDeferred = true
	} else {
		switch {
		case m.Detail.Position.Conflict, !m.Detail.Position.known():
			// A transition can briefly expose an unreadable/old detail
			// badge. Continue waiting for the detail to become attributable.
			detailDeferred = true
		case m.Detail.Position.Position == targetPos.Position:
			detailReady = true
		default:
			if seenTargetDetail {
				// This click already showed the target's own detail. A later
				// different detail is a new contradiction, even if its badge
				// happens to equal the pre-click baseline.
				return false, false, false, scan.NewFault(CodePositionConflict, fmt.Errorf(
					"collect: frame %d changed the already observed target detail from slot %d to slot %d",
					f.ID, targetPos.Position, m.Detail.Position.Position))
			}
			if baselineDetail != nil && !baselineDetail.Position.Conflict && baselineDetail.Position.known() &&
				m.Detail.Position.Position == baselineDetail.Position.Position {
				// Before any target detail is observed, this can be the old
				// pane a click has not refreshed yet.
				detailDeferred = true
			} else if baselineDetail == nil || baselineDetail.Position.Conflict || !baselineDetail.Position.known() {
				// Without independent baseline detail evidence, an immediate
				// text comparison is not enough to call this a new wrong
				// slot. Keep waiting for the target detail or the deadline.
				detailDeferred = true
			} else {
				return false, false, false, scan.NewFault(CodePositionConflict, fmt.Errorf(
					"collect: frame %d target detail says slot %d while the target card says %d",
					f.ID, m.Detail.Position.Position, targetPos.Position))
			}
		}
	}
	if detailDeferred {
		return false, false, true, nil
	}
	if unconfirmed {
		return true, detailReady, false, nil
	}
	return false, detailReady, false, nil
}

// storageBadgeTransientFrame is retained for the diagnostic-style helper
// tests: it reports only the skippable unconfirmed state, never a known
// contradiction.
func (run *inventoryRun) storageBadgeTransientFrame(f platform.Frame, m PageMatch, target int) bool {
	unconfirmed, _, deferred, err := run.storageBadgeDisposition(f, platform.Frame{}, nil, m, target, false, false)
	return err == nil && unconfirmed && !deferred
}

// badgeTransientFault preserves the original safe stop after a badge
// transient that never cleared. It is not an admission, a retry, or a
// reference-round-trip trigger.
func (run *inventoryRun) badgeTransientFault(target string) error {
	return scan.NewFault(CodePositionLost, fmt.Errorf(
		"collect: %s: non-target card badges did not become fully readable within the detail wait; refusing to admit from an unconfirmed frame",
		target))
}

// awaitDetail waits for the detail pane to become attributable to the
// target.
//
// Transition: the frame must show the target selected and a decidable
// detail; adjacent observations must settle on the same content for
// StableFrames samples and a wall-clock span of DetailStableSpan, and that
// settled pane is then compared with the baseline. A settled pane that
// differs is a transition; one that is equal or falls between the
// calibrated same/different bands at the deadline is the same-detail case
// the reference round trip resolves. A transient animation frame never
// decides the comparison. Wall-clock, not
// Frame.ArrivedAt: Reused confirmations carry the last fresh frame's
// arrival time but still prove the content is unchanged now.
//
// Initial: no pre-click frame exists; consecutive observations must stay
// the same over the same window, starting from the first decidable frame.
func (run *inventoryRun) awaitDetail(ctx context.Context, baseline platform.Frame, target int, initial bool) (detailOutcome, error) {
	return run.awaitDetailFrames(ctx, baseline, nil, target, initial, nil, false)
}

// awaitNormalTargetDetail opts a verified drive-storage click into the
// non-target badge transient wait. Revisits still use the strict path.
func (run *inventoryRun) awaitNormalTargetDetail(ctx context.Context, baseline platform.Frame, baselineDetail *DetailEvidence, target int) (detailOutcome, error) {
	return run.awaitDetailFrames(ctx, baseline, baselineDetail, target, false, nil, true)
}

func (run *inventoryRun) compareDetailBaseline(baseline, current platform.Frame, baselineDetail, currentDetail *DetailEvidence) DetailComparison {
	if run.inv.storagePage() && baseline.Geometry == current.Geometry && baseline.Content == current.Content &&
		baselineDetail != nil && currentDetail != nil &&
		baselineDetail.Position.known() && currentDetail.Position.known() &&
		baselineDetail.Position.Position != currentDetail.Position.Position {
		// Two independently verified detail positions cannot identify the
		// same pane, even when the short text regions have a low mean MAD.
		return DetailDifferent
	}
	return run.inv.matcher().CompareDetail(baseline, current)
}

func (run *inventoryRun) awaitDetailFrames(ctx context.Context, baseline platform.Frame, baselineDetail *DetailEvidence, target int, initial bool, revisitCheck func(platform.Frame, PageMatch) error, allowBadgeTransient bool) (detailOutcome, error) {
	return run.awaitDetailFramesAnchored(ctx, baseline, baselineDetail, target, initial, revisitCheck, allowBadgeTransient, platform.Frame{})
}

func (run *inventoryRun) awaitDetailFramesAnchored(ctx context.Context, baseline platform.Frame, baselineDetail *DetailEvidence, target int, initial bool, revisitCheck func(platform.Frame, PageMatch) error, allowBadgeTransient bool, preClick platform.Frame) (detailOutcome, error) {
	paced := allowBadgeTransient && revisitCheck == nil && !initial && run.pacedStorageDetailEnabled(preClick)
	return run.awaitDetailFramesWithPacing(ctx, baseline, baselineDetail, target, initial, revisitCheck, allowBadgeTransient, preClick, paced)
}

func (run *inventoryRun) awaitDetailFramesWithPacing(ctx context.Context, baseline platform.Frame, baselineDetail *DetailEvidence, target int, initial bool, revisitCheck func(platform.Frame, PageMatch) error, allowBadgeTransient bool, preClick platform.Frame, paced bool) (detailOutcome, error) {
	deadline := time.Now().Add(run.inv.actionBudget())
	stage := "normal_detail"
	if a := run.abTiming; a != nil && (a.stage == "reference_out" || a.stage == "reference_return") {
		stage = a.stage
	}
	if initial {
		stage = "initial_detail"
	}
	if revisitCheck != nil {
		stage = "reference_detail"
	}
	if a := run.abTiming; a != nil {
		a.stage = stage
	}
	span := run.inv.detailStableSpan()
	need := run.inv.stableFrames()
	out := detailOutcome{lastSelected: -2, preClickAnchor: preClick}
	const weakSettleWindow = 600 * time.Millisecond
	weakSettleLimit := deadline.Add(weakSettleWindow)
	extendWeakSettle := func() {
		until := time.Now().Add(weakSettleWindow)
		if until.After(weakSettleLimit) {
			until = weakSettleLimit
		}
		if until.After(deadline) {
			deadline = until
		}
	}
	var targetBadgeAnchor platform.Frame
	readFrame := run.view.Frame
	var focus *storageBadgeAnchor
	var preFocusList *ListEvidence
	var confirmAfter time.Time
	if capture, ok := run.view.(platform.SparseRegionFramer); run.inv.focusedStorageDetail && paced && ok {
		m := storagePixelMatcher(run.inv.matcher())
		if m != nil && m.L.Image == image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight) &&
			!m.storageEvidence.Empty() && m.storageEvidence.In(preClick.Content) && m.coversStorageDetail(preClick) {
			focus = run.focusedStorageAnchor(m, preClick, target)
			if focus != nil {
				preFocusList = focus.list
				readFrame = func(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
					return capture.FrameRegions(ctx, req, m.storageTiles)
				}
				confirmAfter = run.lastArrived.Add(focusedDetailFloor)
			}
		}
	}
	var previousFresh time.Time
	var previousNative time.Duration
	var earlySince time.Time
	var earlyAnchor platform.Frame
	var earlyAnchorTol float64
	var earlyFrames int
	var fadeSince time.Time
	var fadeAnchor platform.Frame
	var fadePrev platform.Frame
	var fadeFrames int
	var fadeSubstats int
	var baselineFadeDim bool
	if !initial && baseline.Image != nil {
		if mBase := storagePixelMatcher(run.inv.matcher()); mBase != nil && mBase.coversStorageDetail(baseline) {
			if name := mBase.detailLine(LineName); !name.Empty() {
				baselineFadeDim = regionMaxLuma(baseline.Image, name) < 245
			}
		}
	}
	var quickStable, lineStable bool
	weakSettleWindowUsed := false
	after := run.lastArrived
	var last platform.Frame
	var runAnchor platform.Frame
	var abPrev platform.Frame
	lastSet := false
	runLen := 0
	var runStart time.Time
	for {
		// A live stream must not extend the detail wait past its budget.
		if err := ctx.Err(); err != nil {
			out.class, out.err = awaitCanceled, err
			return out, nil
		}
		if !time.Now().Before(deadline) {
			out.class = awaitDeadline
			return out, nil
		}
		fctx, cancel := context.WithDeadline(ctx, deadline)
		if focus != nil && (out.sawWeakSelection || out.sawBadgeTransient || targetBadgeAnchor.ID != 0) {
			focus = nil
			readFrame = run.view.Frame
			quickStable, lineStable, earlyFrames, fadeFrames = false, false, 0, 0
		}
		weakFullFocus := preFocusList != nil && out.sawWeakSelection && !out.sawBadgeTransient && targetBadgeAnchor.ID == 0
		weakFullRecoveredPoll := weakFullFocus && !out.weakSinceStrong && out.lastVerifiedFrame.ID != 0
		request := platform.FrameRequest{After: after}
		if paced {
			request = pacedStorageDetailRequest(after, previousFresh)
		}
		// While weakSinceStrong is still active, keep the 40 ms paced hold so
		// a ~15 ms selection-border transition finishes before the next full
		// frame instead of sampling a second consecutive weak frame. Only
		// resume focused polling after a fresh full frame has restored strong
		// selection.
		if focus != nil || weakFullRecoveredPoll {
			var stableSince time.Time
			pollSpan, pollFrames := span, runLen
			if lastSet {
				stableSince = runStart
				if quickStable {
					pollSpan = focusedDetailSpan
				}
				if earlyFrames >= need-1 {
					stableSince, pollSpan, pollFrames = earlySince, earlyDetailSpan, earlyFrames
				} else if fadeFrames >= need-1 {
					stableSince, pollSpan, pollFrames = fadeSince, activeStorageFocusTiming.fadeLockSpan, fadeFrames
				} else if earlyFrames > 0 {
					// A coarse streak can grow while the stricter streak restarts.
					pollFrames = earlyFrames
				} else if fadeFrames > 0 {
					pollFrames = fadeFrames
				}
			}
			request = focusedStorageDetailRequest(after, previousFresh, previousNative, stableSince, pollSpan, pollFrames, need)
		}
		f, err := run.storageABRead(fctx, request, readFrame)
		cancel()
		if err != nil {
			switch {
			case ctx.Err() != nil:
				out.class, out.err = awaitCanceled, ctx.Err()
			case errors.Is(err, context.DeadlineExceeded):
				out.class = awaitDeadline
			default:
				out.class, out.err = awaitFrameErr, wrapObservationErr(err)
			}
			return out, nil
		}
		if f.Geometry != run.geo {
			out.class, out.frame = awaitGeometry, f
			tracePageUnknownWaitFault(run, target, f, PageMatch{}, run.geometryChanged(f))
			return out, nil
		}
		fresh := !f.Reused && f.ID > run.newestFrameID && f.ArrivedAt.After(after)
		if paced && fresh {
			previousFresh = f.ArrivedAt
			previousNative = f.NativeCaptureDuration
		}
		sample := run.storageABFrame(f, stage)
		var candidate storageCandidateMatch
		if allowBadgeTransient && !initial && revisitCheck == nil {
			candidate = run.storageCandidate(f)
			candidate.fastBadges = paced && candidate.matcher != nil
			if candidate.fastBadges {
				candidate.anchor = focus
			}
			if sample != nil {
				sample.PacedFastDetail = candidate.fastBadges
			}
		}
		m, err := run.checkMatchedFrame(f, run.timedStoragePublicMatch(f, &candidate, sample))
		if sample != nil {
			sample.StrongTarget = err == nil && sample.FreshByGate && m.List != nil && m.List.Selected == target
		}
		if err != nil {
			tracePageUnknownWaitFault(run, target, f, m, err)
			return out, err
		}
		if allowBadgeTransient && !initial && revisitCheck == nil {
			tracePageUnknownObserve(run, f, m, target, out)
			if targetBadgeAnchor.ID != 0 {
				if stable, why := run.targetBadgeViewportSame(targetBadgeAnchor, f, target); !stable {
					fault := scan.NewFault(CodePositionLost, fmt.Errorf(
						"collect: frame %d changed the target viewport during badge recheck: %s", f.ID, why))
					tracePageUnknownTargetBadgeFault(run, f, m, target, fault)
					return out, fault
				}
				if m.Page != PageUnknown && (m.Page != PageDriveStorage || m.List == nil || (out.sawTarget && m.List.Selected != target)) {
					fault := scan.NewFault(CodePositionLost, fmt.Errorf("collect: frame %d lost the selected target during badge recheck", f.ID))
					tracePageUnknownTargetBadgeFault(run, f, m, target, fault)
					return out, fault
				}
			}
			if out.sawWeakSelection && out.lastVerifiedFrame.ID != 0 && m.Page != PageUnknown {
				fullStrongTarget := !f.Reused && f.ID > out.lastVerifiedFrame.ID &&
					f.ArrivedAt.After(out.lastVerifiedFrame.ArrivedAt) &&
					run.positionListVerdict(m) && m.List.Selected == target &&
					target >= 0 && target < len(m.List.Positions) &&
					m.Detail != nil && m.Detail.Quality == QualityS && m.Detail.Substats > 0 &&
					m.Detail.Position.known() && m.Detail.Position == m.List.Positions[target] &&
					m.Filter != nil && m.Filter.State == FilterActive && run.checkLedgerViewport(m) == nil
				if stable, why := run.detailViewportSameWithSingleEdge(out.lastVerifiedFrame, f, fullStrongTarget); !stable {
					err := scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
						"collect: frame %d changed the verified target viewport after a weak selection (frame %d): %s",
						f.ID, out.lastVerifiedFrame.ID, why))
					tracePageUnknownTerminal(run, f, m, target, err, "weak-selection-viewport")
					return out, err
				}
			}
			if weak, comparableDetail, err := run.storageWeakSelectionPending(f, baseline, baselineDetail, target, &out, &candidate, sample); err != nil {
				out.frame, out.match = f, m
				return out, err
			} else if weak {
				if out.lastVerifiedFrame.ID == 0 && out.tentativeWeakFrames == 0 {
					// A weak frame reached through an incomplete anchor
					// has independently verified the full list and detail.
					out.lastVerifiedFrame = f
				}
				if comparableDetail && lastSet {
					// A late weak frame can otherwise consume the deadline
					// before any fresh strong frame can confirm recovery.
					extendWeakSettle()
				}
				recheckGap := out.sawWeakSelection
				out.sawWeakSelection = true
				out.weakSinceStrong = true
				out.detailDeferred = true
				out.badgeRecovered = false
				out.frame, out.match = f, m
				if !f.Reused {
					run.lastArrived = f.ArrivedAt
					after = f.ArrivedAt
				}
				// A fully accounted weak frame with the same readable
				// pane can bridge a visual gap but never counts as strong.
				if !recheckGap || !comparableDetail || !lastSet || run.inv.matcher().CompareDetail(last, f) != DetailSame {
					runLen, lastSet = 0, false
				}
				out.settledNotDifferent = false
				continue
			}
			if targetBadgeAnchor.ID != 0 && m.Page == PageUnknown {
				// Only the preceding private weak-target check can hold
				// a public unknown frame during badge revalidation.
				fault := scan.NewFault(CodePositionLost, fmt.Errorf("collect: frame %d lost the selected target during badge recheck", f.ID))
				tracePageUnknownTargetBadgeFault(run, f, m, target, fault)
				return out, fault
			}
			if m.Page == PageDriveStorage && m.List != nil && m.List.Selected == target {
				out.sawTarget = true
				out.lastSelected = target
			}
			badgeAnchor := targetBadgeAnchor
			if badgeAnchor.ID == 0 {
				badgeAnchor = out.lastVerifiedFrame
				if badgeAnchor.ID == 0 {
					badgeAnchor = baseline
				}
			}
			unconfirmed, ready, deferred, err := run.storageBadgeDisposition(f, badgeAnchor, baselineDetail, m, target, out.sawTarget, out.sawTargetDetail)
			if sample != nil {
				mPixels := candidate.matcher
				if mPixels == nil {
					mPixels = storagePixelMatcher(run.inv.matcher())
				}
				populateStorageABDetail(sample, mPixels, baseline, abPrev, f, m, deferred)
				if !f.Reused {
					abPrev = f
				}
			}
			if err != nil {
				tracePageUnknownWaitFault(run, target, f, m, err)
				tracePageUnknownReject(run, f, m, target, err)
				return out, err
			}
			if !f.Reused && run.listVerdict(m) && m.List.Selected == target {
				// A strong selection can anchor the viewport while detail is
				// still transitioning, if the whole list agrees with the ledger.
				if (ready && !unconfirmed) || (deferred && out.lastVerifiedFrame.ID == 0 && run.checkLedgerViewport(m) == nil) {
					out.lastVerifiedFrame = f
				} else if deferred && out.lastVerifiedFrame.ID == 0 {
					// Known badges, occupancy and the target card passed
					// disposition; this frame can only anchor geometry.
					out.lastIncompleteStrongFrame = f
				}
			}
			if ready {
				out.sawTargetDetail = true
			}
			if deferred {
				out.detailDeferred = true
				out.badgeRecovered = false
				out.frame, out.match = f, m
				if !f.Reused {
					run.lastArrived = f.ArrivedAt
					after = f.ArrivedAt
				}
				runLen, lastSet, earlyFrames, fadeFrames = 0, false, 0, 0
				out.settledNotDifferent = false
				continue
			}
			if unconfirmed {
				if !m.List.Positions[target].known() && targetBadgeAnchor.ID == 0 {
					targetBadgeAnchor = badgeAnchor
					out.sawTargetBadgeTransient = true
					log.Printf("youkai: collect: target badge recheck pending viewport=%d target=%d anchor=%d frame=%d", run.viewport, target, targetBadgeAnchor.ID, f.ID)
				}
				out.sawBadgeTransient = true
				out.badgeRecovered = false
				out.frame, out.match = f, m
				if !f.Reused {
					run.lastArrived = f.ArrivedAt
					after = f.ArrivedAt
				}
				runLen, lastSet, earlyFrames, fadeFrames = 0, false, 0, 0
				out.settledNotDifferent = false
				continue
			}
			out.detailDeferred = false
			if ready && !f.Reused {
				out.weakSinceStrong = false
			}
			if out.sawWeakSelection && ready && !f.Reused && !weakSettleWindowUsed {
				// Give the first fully verified strong frame after a weak
				// observation a bounded opportunity to meet the ordinary
				// stability gate. This never sends another input.
				extendWeakSettle()
				weakSettleWindowUsed = true
			}
			if out.sawBadgeTransient {
				// The transient state and the validation remain active for
				// the rest of this detail wait. A correct frame only records
				// that badges are currently recovered; it does not disable
				// checks for later frames. Target badge recovery requires
				// independently fresh stability samples.
				if f.Reused || (out.sawTargetBadgeTransient && !fresh) {
					runLen, lastSet = 0, false
					out.settledNotDifferent = false
					continue
				}
				out.badgeRecovered = ready
			}
		}
		if run.inv.EnableBoundedRecovery && run.ledger != nil && !run.positionListVerdict(m) && (m.Page != PageUnknown || revisitCheck != nil) {
			err := run.advanceStateFault("waiting for detail", m)
			tracePageUnknownWaitFault(run, target, f, m, err)
			return out, err
		}
		if run.inv.EnableBoundedRecovery && run.rangeProof.Verified && run.ledger != nil {
			if err := run.checkLedgerViewport(m); err != nil {
				tracePageUnknownWaitFault(run, target, f, m, err)
				return out, err
			}
			if out.sawTarget && m.List.Selected != target {
				err := scan.NewFault(CodePositionLost, fmt.Errorf("collect: frame %d lost the selected detail target %d", f.ID, target))
				tracePageUnknownWaitFault(run, target, f, m, err)
				return out, err
			}
		}
		if revisitCheck != nil {
			if err := revisitCheck(f, m); err != nil {
				tracePageUnknownWaitFault(run, target, f, m, err)
				return out, err
			}
		}
		out.frame, out.match = f, m
		if !f.Reused {
			run.lastArrived = f.ArrivedAt
			after = f.ArrivedAt
		}
		usable := false
		if run.listVerdict(m) {
			out.lastSelected = m.List.Selected
			if m.List.Selected == target {
				out.sawTarget = true
				if m.Detail != nil {
					out.sawPopulated = true
					usable = revisitCheck == nil || decidableDisc(m.Detail)
				}
			}
		}
		if !usable {
			runLen, lastSet, earlyFrames, fadeFrames = 0, false, 0, 0
			out.settledNotDifferent = false
		} else if out.sawWeakSelection && f.Reused {
			// A reused frame repeats the preceding fresh observation. It may
			// remain a neutral wait sample, but after a weak candidate it
			// cannot become an independent stable confirmation. Leave the
			// already proven settled/not-different state intact so a legal
			// reference round trip can still resolve it.
		} else {
			// Settle on the frame sequence itself first. A click can pass
			// through a transient crossfade or dim frame that differs from
			// the baseline; treating that frame as the transition would
			// hide an identical neighbour and skip the reference round
			// trip. Only the stable pane is compared with the baseline.
			mPixels := candidate.matcher
			baselineSameByFade := false
			cmp := DetailSame
			if !initial {
				cmp = run.compareDetailBaseline(baseline, f, baselineDetail, m.Detail)
				if baselineFadeDim && mPixels != nil && baselineDetail != nil && m.Detail != nil &&
					baselineDetail.Position == m.Detail.Position && baselineDetail.Substats == m.Detail.Substats &&
					mPixels.storageFadeLinesSame(baseline.Image, f.Image, m.Detail.Substats) {
					baselineSameByFade = true
					if cmp == DetailDifferent {
						cmp = DetailSame
					}
				}
				if cmp == DetailDifferent {
					// Keep the any-frame evidence for the ineffective-click
					// gate, which must not retry after a visible change.
					out.sawDifferent = true
				}
			}
			if sample != nil && sample.FreshByGate && (initial || cmp == DetailDifferent) {
				sample.AttributableCandidate = true
			}
			// After a transient weak selection border, keep full-frame capture
			// and uncached full-grid badge verification (focus==nil), but once
			// strong selection recovers on fresh full frames allow the same
			// focused/early/fadeLock stability windows instead of stalling on
			// 40 ms pacing + 200 ms ordinary span.
			weakFullRecovered := weakFullFocus && !out.weakSinceStrong && f.Coverage == nil && out.lastVerifiedFrame.ID != 0
			focusedActive := focus != nil || weakFullRecovered
			focusedFrame := focusedActive && fresh && mPixels != nil
			quickFrame := focusedFrame && cmp == DetailDifferent && mPixels.storageDetailLinesReady(f.Image, m.Detail) &&
				mPixels.CompareDetail(baseline, f) == DetailDifferent
			lineChanged := focusedFrame && cmp != DetailDifferent && !baselineSameByFade &&
				mPixels.storageChangedLine(baseline, f, baselineDetail, m.Detail)
			samePane := lastSet && run.inv.matcher().CompareDetail(last, f) == DetailSame
			if samePane && focusedActive {
				samePane = mPixels != nil &&
					mPixels.storageTextWithin(last.Image, f.Image, mPixels.C.DetailSameMax) &&
					mPixels.storageTextWithin(runAnchor.Image, f.Image, mPixels.C.DetailSameMax) &&
					lineChanged == lineStable
			}
			currentEarlyTol := earlyDetailTextTolerance(quickFrame, m.Detail)
			windowEarlyTol := currentEarlyTol
			if earlyFrames > 0 && earlyAnchorTol < windowEarlyTol {
				windowEarlyTol = earlyAnchorTol
			}
			switch {
			case !quickFrame && !lineChanged:
				earlyFrames = 0
			case !samePane || earlyFrames == 0 ||
				!mPixels.storageTextWithin(last.Image, f.Image, windowEarlyTol) ||
				!mPixels.storageTextWithin(earlyAnchor.Image, f.Image, windowEarlyTol):
				earlyFrames, earlySince, earlyAnchor, earlyAnchorTol = 1, f.ArrivedAt, f, currentEarlyTol
			default:
				earlyFrames++
			}
			fadeCfg := activeStorageFocusTiming
			var namePeak uint8
			if fadeCfg.fadeLockEnabled && focusedFrame && m.Detail != nil {
				if name := mPixels.detailLine(LineName); !name.Empty() {
					namePeak = regionMaxLuma(f.Image, name)
				}
			}
			fadeCandidate := fadeCfg.fadeLockEnabled && focusedFrame && cmp == DetailDifferent &&
				mPixels.CompareDetail(baseline, f) == DetailDifferent &&
				m.Detail != nil && (m.Detail.Substats == 3 || m.Detail.Substats == 4) &&
				namePeak >= fadeCfg.fadeTrackMinLuma
			switch {
			case !fadeCandidate:
				fadeFrames = 0
			case fadeFrames == 0 || m.Detail.Substats != fadeSubstats ||
				!mPixels.storageFadeLinesStable(fadePrev.Image, f.Image, m.Detail.Substats, fadeCfg.fadeMinNCC, fadeCfg.fadeMaxRMSE) ||
				!mPixels.storageFadeLinesStable(fadeAnchor.Image, f.Image, m.Detail.Substats, fadeCfg.fadeMinNCC, fadeCfg.fadeMaxRMSE):
				fadeFrames, fadeSince, fadeAnchor, fadePrev, fadeSubstats = 1, f.ArrivedAt, f, f, m.Detail.Substats
			default:
				fadeFrames++
				fadePrev = f
			}
			if !lastSet {
				runLen, runStart, last, runAnchor, lastSet = 1, time.Now(), f, f, true
				quickStable = quickFrame
				out.settledNotDifferent = false
			} else if samePane {
				runLen++
				last = f
				quickStable = quickStable && quickFrame
			} else {
				// Another change or an undecidable comparison: restart the
				// stable run at this frame.
				runLen, runStart, last, runAnchor = 1, time.Now(), f, f
				quickStable = quickFrame
				out.settledNotDifferent = false
			}
			lineStable = lineChanged
			acceptSpan := span
			if quickStable {
				acceptSpan = min(span, focusedDetailSpan)
			}
			now := time.Now()
			floorReached := !now.Before(confirmAfter)
			ordinaryStable := runLen >= need && now.Sub(runStart) >= acceptSpan && (!quickStable && !lineStable || floorReached)
			earlyStable := earlyFrames >= need && f.ArrivedAt.Sub(earlySince) >= earlyDetailSpan && floorReached
			fadeStable := fadeCfg.fadeLockEnabled && quickFrame &&
				fadeFrames >= need && f.ArrivedAt.Sub(fadeSince) >= fadeCfg.fadeLockSpan &&
				floorReached && namePeak >= fadeCfg.fadeAcceptMinLuma &&
				(m.Detail.Substats != 3 || mPixels.storageFadeSubstat3Safe(f.Image, namePeak)) &&
				storageFadeAuxiliaryReady(preFocusList, target, m)
			if ordinaryStable || earlyStable || fadeStable {
				switch {
				case initial || cmp == DetailDifferent || lineStable:
					if out.sawTargetBadgeTransient {
						log.Printf("youkai: collect: target badge recheck settled viewport=%d target=%d frame=%d", run.viewport, target, f.ID)
					}
					acceptPath := "ordinary"
					anchorFrame := runAnchor
					if ordinaryStable && acceptSpan < span {
						out.focusedStableSpan = acceptSpan
						acceptPath = "focused"
						run.focusAcceptFocused++
					} else if ordinaryStable {
						run.focusAcceptOrdinary++
					} else if earlyStable {
						out.focusedStableSpan = earlyDetailSpan
						acceptPath = "early"
						anchorFrame = earlyAnchor
						run.focusAcceptEarly++
					} else if fadeStable {
						out.focusedStableSpan = fadeCfg.fadeLockSpan
						acceptPath = "fade"
						anchorFrame = fadeAnchor
						run.focusAcceptFade++
						if namePeak >= 160 && namePeak < 248 {
							gain := 255.0 / float64(namePeak)
							if gain > 1.6 {
								gain = 1.6
							}
							out.fadeGain = gain
						}
					}
					anchorMAD := 0.0
					if acceptPath != "fade" && mPixels != nil && anchorFrame.Image != nil && f.Image != nil {
						anchorMAD = mPixels.storageMaxLineMAD(anchorFrame.Image, f.Image)
						if anchorMAD > run.focusMaxAnchorMAD {
							run.focusMaxAnchorMAD = anchorMAD
						}
					}
					if sample != nil {
						sample.StableAccepted = true
						sample.AcceptPath = acceptPath
						sample.AcceptAnchorMaxMAD = anchorMAD
						sample.DecisionNS = time.Since(run.abTiming.started).Nanoseconds()
					}
					out.class = awaitStable
					out.stable = true
					return out, nil
				case cmp == DetailSame || cmp == DetailUndecided:
					// The settled pane is not proven different from the
					// baseline. Keep waiting for the budget: a delayed
					// detail update can still replace this pane. Content
					// that remains unchanged or ambiguous at the deadline
					// goes to the reference round trip instead of being
					// admitted as a transition.
					if sample != nil {
						sample.StableNotDifferent = true
						sample.DecisionNS = time.Since(run.abTiming.started).Nanoseconds()
					}
					out.settledNotDifferent = true
				default:
					out.settledNotDifferent = false
				}
			}
		}
		if f.Reused {
			if err := sleepCtx(ctx, run.inv.recheckEvery()); err != nil {
				out.class, out.err = awaitCanceled, err
				return out, nil
			}
		}
	}
}

// scrollAttempt retains one drag attempt's evidence until the whole scroll
// action ends. A failed scroll writes every attempt after its timings are
// recorded; a retry is only possible when the earlier attempt ended
// stationary and unmoved. At most MaxRetries+1 traces are live at once, and
// each trace keeps its own frame and byte caps.
type scrollAttempt struct {
	number  int
	before  platform.Frame
	outcome string
	out     scrollOutcome
}

// scroll advances the list by one small drag step and verifies the
// transition by correspondence (T5 §5): the pages before and after are
// the same warehouse, so only the matcher's overlap correspondences
// prove where the list went — a stable warehouse verdict alone proves
// nothing. A scroll whose final position cannot be verified is a position
// proof failure: the position is marked incomplete with its already
// admitted items kept, and the walk moves on. A page that left the
// verifiable warehouse still stops the session.
func (run *inventoryRun) scroll(ctx context.Context) (err error) {
	before, err := run.currentList(ctx)
	if err != nil {
		return err
	}
	started := time.Now()
	fromViewport := run.viewport
	var drag, settle time.Duration
	attempts := 0
	rows := 0
	var afterID uint64
	var waitOut scrollOutcome
	var attemptLog []scrollAttempt
	outcome := "error"
	defer func() {
		if attempts == 0 {
			return
		}
		// Time and log first: the dump below encodes and writes PNGs, and
		// that cost must not inflate total_ms or the position's scroll_ms.
		elapsed := time.Since(started)
		run.positionScrollMs += elapsed
		log.Printf("youkai: collect: scroll position=%d viewport_from=%d viewport_to=%d outcome=%s attempts=%d drag_ms=%d settle_ms=%d total_ms=%d rows=%d before_frame=%d after_frame=%d %s %s",
			run.position, fromViewport, run.viewport, outcome, attempts,
			drag.Milliseconds(), settle.Milliseconds(), elapsed.Milliseconds(),
			rows, before.ID, afterID,
			scrollTimingFields(waitOut), scrollMarginFields(run.inv.matcher(), waitOut.match, waitOut.settleMatch))
		if err == nil && outcome == "displaced" {
			// A committed scroll also lands its frame time series (decision
			// §4.3: stage 2 records precise frame times through the
			// application diagnostics): the manifest keeps every retained
			// frame's verdicts and arrival times, with PNG crops only for
			// the key frames, so a successful wait stays replayable without
			// paying the failure dumps' image volume.
			for _, a := range attemptLog {
				if a.out.after.ID == 0 || a.outcome != "displaced" {
					continue
				}
				run.dumpScrollTrace("scroll-ok", a.number, a.out, a.before, a.out.after, a.out.trace, a.out.candidate, a.out.hasCandidate, true)
			}
			return
		}
		if err != nil && outcome != "error" {
			// Every attempt keeps its own before frame, trace and
			// verdict; the dumps are written after scroll_ms and the
			// position total are recorded above.
			for _, a := range attemptLog {
				if a.out.after.ID == 0 {
					continue
				}
				run.dumpScrollTrace("scroll-"+a.outcome, a.number, a.out, a.before, a.out.after, a.out.trace, a.out.candidate, a.out.hasCandidate, false)
			}
		}
	}()
	for attempt := 0; ; attempt++ {
		// A retry starts a fresh judgement: a failure before this attempt
		// produces a verdict (focus loss, geometry change, cancellation)
		// leaves the action's outcome as an error, so no dump is
		// attributed to this attempt. Earlier completed attempts keep
		// their own evidence in attemptLog.
		afterID = 0
		waitOut = scrollOutcome{}
		outcome = "error"
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.h.InputPermitted() {
			return ctx.Err()
		}
		if err := run.observeReady(ctx); err != nil {
			return err
		}
		dispatchStart := time.Now()
		res := run.view.Dispatch(run.scrollInputOp(before))
		drag += time.Since(dispatchStart)
		attempts++
		if err := run.dispatchOutcome(ctx, res); err != nil {
			return err
		}
		settleStart := time.Now()
		matcher := storagePixelMatcher(run.inv.matcher())
		out, err := run.awaitScrollFrames(ctx, before, false, run.inv.fastStorageScroll || (matcher != nil && matcher.reuseScrollPages))
		settle += time.Since(settleStart)
		if err != nil {
			return err
		}
		waitOut = out
		afterID = out.after.ID
		outcome = scrollOutcomeName(out)
		stateFault := run.latestAdvanceFault("the scroll", out)
		if stateFault != nil {
			outcome = "wrong-position"
		}
		attemptLog = append(attemptLog, scrollAttempt{number: attempts, before: before, outcome: outcome, out: out})
		log.Printf("youkai: collect: scroll position=%d viewport_from=%d attempt=%d before_frame=%d after_frame=%d outcome=%s unmoved=%t rows=%d %s",
			run.position, fromViewport, attempts, before.ID, out.after.ID, outcome, out.unmoved, out.match.Rows,
			scrollMarginFields(run.inv.matcher(), out.match, out.settleMatch))
		if stateFault != nil {
			return stateFault
		}
		switch {
		case out.lost:
			log.Printf("youkai: collect: position %d scroll %d -> %d lost: unsettled=%t after=%d rows=%d matches=%d evidence=%s",
				run.position, before.ID, out.after.ID, out.unsettled, out.after.ID,
				out.match.Rows, len(out.match.Matches), out.match.Evidence)
			if out.unsettled {
				return run.positionProofFailure("scroll", CodePositionLost, out,
					"collect: the list displaced but did not settle within the scroll budget, so its final position is unverified (last candidate frame %d): %s",
					out.after.ID, out.match.Evidence)
			}
			return run.positionProofFailure("scroll", CodePositionLost, out,
				"collect: the list displaced but no unique correspondence verified where it went (frame %d): %s",
				out.after.ID, out.match.Evidence)
		case out.displaced:
			if len(out.match.Matches) == 0 {
				log.Printf("youkai: collect: position %d scroll %d -> %d displaced without correspondences: rows=%d evidence=%s",
					run.position, before.ID, out.after.ID, out.match.Rows, out.match.Evidence)
				return run.positionProofFailure("scroll", CodePositionLost, out,
					"collect: the list displaced but the matcher reported no correspondences")
			}
			if err := run.applyTransition(before, out.after, run.listMatch, out.afterMatch, out.match); err != nil {
				outcome = "rejected"
				attemptLog[len(attemptLog)-1].outcome = outcome
				log.Printf("youkai: collect: position %d scroll %d -> %d rejected: %v", run.position, before.ID, out.after.ID, err)
				return positionIncomplete("scroll", err)
			}
			rows = out.match.Rows
			run.positionScrolls++
			run.listMatch = out.afterMatch
			run.lastFrame = out.after
			run.lastScrollRows = out.match.Rows
			run.lastScrollEvidence = fmt.Sprintf(
				"frame %d -> %d: %d rows, %d correspondences; matcher: %s",
				before.ID, out.after.ID, out.match.Rows, len(out.match.Matches), out.match.Evidence)
			log.Printf("youkai: collect: position %d scroll %d -> %d: %d rows, %d correspondences",
				run.position, before.ID, out.after.ID, out.match.Rows, len(out.match.Matches))
			return nil
		case out.stationary:
			if !out.unmoved {
				// The last comparison was Stationary, but the wait also
				// saw movement or an undecided comparison: the drag's
				// effect is not proven, so no second drag is sent.
				return run.positionProofFailure("scroll", CodeNavigationMismatch, out,
					"collect: the drag ended stationary but the wait also observed movement or an undecided comparison, so its effect is unverified (attempt %d)", attempt+1)
			}
			if attempt < run.inv.maxRetries() {
				// Only a proven unmoved drag may be retried, and the
				// retry must compare against the newest verified frame
				// instead of the first attempt's stale baseline. A
				// navigation mismatch on that read is a verdict failure:
				// keep this attempt's outcome so the deferred handler
				// writes the collected evidence. Operational errors
				// (cancellation, focus loss, geometry change) keep the
				// error outcome and write no dump.
				next, err := run.currentList(ctx)
				if err != nil {
					var fault *scan.FaultError
					if !errors.As(err, &fault) || fault.Code != CodeNavigationMismatch {
						outcome = "error"
						afterID = 0
						waitOut = scrollOutcome{}
					}
					return err
				}
				// The retry may only rebase on a frame proven to be at the
				// same position: the old visit bookkeeping is carried over
				// unchanged, so a baseline that could already have moved
				// would silently skip a row of items on the next accepted
				// displacement.
				if proven, why := run.retryBaseProven(before, next); !proven {
					return run.positionProofFailure("scroll", CodeNavigationMismatch, out,
						"collect: the drag was judged unmoved, but the retry baseline (frame %d → %d) is not proven to be the same position, so a second drag would carry the visit bookkeeping over an unaccounted move: %s",
						before.ID, next.ID, why)
				}
				before = next
				continue
			}
			return run.positionProofFailure("scroll", CodeNavigationMismatch, out,
				"collect: the drag never displaced the list within the budget (attempt %d) and no end evidence held", attempt+1)
		default:
			// No verifiable verdict: the drag's effect is unknown, so a
			// second drag would stack an action on an unproven result. The
			// helper keeps a still-verifiable list position-scoped but lets
			// a page that left the warehouse stop the session.
			return run.positionProofFailure("scroll", CodeNavigationMismatch, out,
				"collect: the scroll drag produced no verifiable verdict within the budget (attempt %d); no further drag is sent", attempt+1)
		}
	}
}

// currentList takes the current list frame — the latest content, fresh or
// idle-reused — and requires a usable warehouse verdict on it.
func (run *inventoryRun) currentList(ctx context.Context) (platform.Frame, error) {
	readFrame := run.view.Frame
	matchFrame := run.matchFrame
	if run.inv.storagePage() && run.inv.fastStorageScroll {
		if matcher, ok := run.inv.matcher().(*ScrollEvidenceMatcher); ok {
			region := matcher.scrollEvidenceRegion
			if capture, ok := run.view.(platform.RegionFramer); ok &&
				matcher.valid && !region.Empty() && region.In(run.lastFrame.Content) {
				fast := *matcher.PixelMatcher
				fast.fastCardBadges = true
				readFrame = func(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
					return capture.FrameRegion(ctx, req, region)
				}
				matchFrame = func(f platform.Frame) (PageMatch, error) {
					sample := run.storageABFrame(f, "pre_scroll")
					var started time.Time
					if sample != nil {
						started = time.Now()
					}
					m := fast.Match(f)
					if sample != nil {
						sample.PublicNS = time.Since(started).Nanoseconds()
						sample.Page = m.Page
					}
					return run.checkMatchedFrame(f, m)
				}
			}
		}
	}
	f, err := readFrame(ctx, platform.FrameRequest{After: run.lastArrived})
	if err != nil {
		return platform.Frame{}, wrapObservationErr(err)
	}
	if f.Geometry != run.geo {
		return platform.Frame{}, run.geometryChanged(f)
	}
	m, err := matchFrame(f)
	if err != nil {
		return platform.Frame{}, err
	}
	if !f.Reused {
		run.lastArrived = f.ArrivedAt
	}
	if !run.positionListVerdict(m) {
		return platform.Frame{}, scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: the current list frame (id %d) is not a verifiable warehouse list at wheel position %d: %s",
			f.ID, run.position, m.Evidence))
	}
	if err := run.checkLedgerViewport(m); err != nil {
		return platform.Frame{}, err
	}
	if run.selectionMoved(m) {
		return platform.Frame{}, scan.NewFault(CodePositionLost, fmt.Errorf("collect: wheel position %d viewport %d: selection moved before the scroll", run.position, run.viewport))
	}
	run.listMatch = m
	run.lastFrame = f
	return f, nil
}

// sameFrameContent reports whether two observations carry the same complete
// frame. The scripted tests and replay may reuse one immutable image, but
// production copies the latest frame into a new RGBA buffer for every
// request; an idle confirmation keeps the complete frame's ID. Frame IDs are
// session-monotonic, so equal non-zero IDs under one geometry are the
// content invariant even when the buffer differs.
func sameFrameContent(a, b platform.Frame) bool {
	if a.Content != b.Content || a.Geometry != b.Geometry {
		return false
	}
	if a.ID != 0 && a.ID == b.ID {
		return true
	}
	return a.Image != nil && a.Image == b.Image
}

// zeroDisplacementProver is the optional matcher capability that reports a
// stillness proof strong enough to rebase a scroll retry or to accept a
// settling confirmation. The stage 2 evidence matcher implements it; the
// legacy pixel matcher falls back to its bare Stationary verdict below,
// keeping the ablation semantics.
type zeroDisplacementProver interface {
	zeroDisplacementProven(before, after platform.Frame) (bool, string)
}

// scrollMovementProver is the optional matcher capability that reports
// observable movement counter-evidence even when the latest verdict is a
// MAD-level Stationary. The wait uses it to keep its "unmoved" fact false;
// a later frame returning to the baseline does not erase the observation.
type scrollMovementProver interface {
	zeroShiftMovement(before, after platform.Frame) (bool, string)
}

// stillnessProven reports whether before → after is strong enough proof the
// list stayed at the same position. The stage 2 evidence matcher owns the
// shared stillness semantics; the legacy pixel matcher keeps its Stationary
// verdict (the ablation profile's semantics). sm is the comparison the caller
// already made and is used only by that legacy fallback.
func (run *inventoryRun) stillnessProven(before, after platform.Frame, sm ScrollMatch) (bool, string) {
	if sameFrameContent(before, after) {
		return true, "the same immutable frame content"
	}
	if prover, ok := run.inv.matcher().(zeroDisplacementProver); ok {
		return prover.zeroDisplacementProven(before, after)
	}
	return sm.Stationary, sm.Evidence
}

// retryBaseProven reports whether the candidate retry baseline next is
// proven to sit at the same list position as before. The retry keeps the
// visited bookkeeping unchanged, so rebasing on a frame that may already
// have moved would account for that move nowhere and silently skip its
// row; a failed proof stops the position instead.
func (run *inventoryRun) retryBaseProven(before, next platform.Frame) (bool, string) {
	if sameFrameContent(before, next) {
		return true, "the same immutable frame content"
	}
	matcher := run.inv.matcher()
	if prover, ok := matcher.(zeroDisplacementProver); ok {
		return prover.zeroDisplacementProven(before, next)
	}
	sm := matcher.MatchScroll(before, next)
	return sm.Stationary, sm.Evidence
}

// scrollOutcome is one awaitScroll's terminal result.
type scrollOutcome struct {
	stationary bool
	displaced  bool
	lost       bool
	// beforeAtTop reports that the frame immediately before this wait's
	// action was already at the scrollbar's top. Drive-storage top
	// confirmation requires it: a thumb moving into the top on the same
	// wait is a scroll, not a stationary boundary proof.
	beforeAtTop bool
	// thumbStill reports that both thumb edges stayed within the 2 px
	// jitter floor across this wait. It is computed from both edges when
	// the matcher exposes them, not only from the start used for progress.
	thumbStill bool
	// listStill reports that the complete stillness predicate accepted the
	// before/after list content. A stationary thumb alone is not enough to
	// establish the top: the list pixels must independently prove no
	// displacement.
	listStill bool
	// unmoved reports that every observation in the wait was proof the
	// list had not moved: the same content as the pre-drag frame or a
	// Stationary comparison uncontradicted by observable movement, with no
	// displacement, Lost, Undecided or unreadable page at any point.
	// Information-rich sub-row movement counter-evidence and undecided
	// comparisons veto it permanently: a later frame returning to the
	// baseline does not turn a wait that observed movement into proof the
	// drag did nothing. Only then may a caller treat the Stationary deadline
	// as "the drag did nothing" and send one more drag (T5 §5).
	unmoved               bool
	bottomReboundVerified bool
	// sawFrame reports that the wait received at least one observation.
	// lastFrameIsList reports that the most recently received observation
	// was a verifiable warehouse list. Together they let a caller tell a
	// list that merely did not decide from a page that left the warehouse
	// (popup, loading) or a wait with no frames at all.
	sawFrame        bool
	lastFrameIsList bool
	// lastEvidence is the page-match evidence of the most recently
	// received observation, even when that frame is not a verifiable
	// warehouse list. A stop message can then describe what was actually
	// last seen instead of an older list frame or "no frame received".
	lastEvidence string
	// lastMatch is the page verdict of the most recently received
	// observation. Unlike afterMatch (which an unsettled Lost may reset to
	// an older candidate), it always describes the newest frame. All drag
	// callers use it to distinguish position proof loss from a warehouse or
	// wheel change before continuing.
	lastMatch PageMatch
	// unsettled reports a displacement that never settled relative to its
	// candidate within the budget. It is a Lost outcome, but the position
	// was verified to have moved; only where it finally stopped is unknown.
	unsettled  bool
	after      platform.Frame
	afterMatch PageMatch
	match      ScrollMatch
	// settleMatch is the candidate-relative comparison that confirmed the
	// candidate stopped moving. It is zero when the settle rested on
	// identical frame content instead of a matcher comparison, or when the
	// wait did not settle.
	settleMatch ScrollMatch
	// settled reports that the wait committed a displacement whose
	// candidate stayed stable for the timing profile's consecutive settle
	// observations; settleFrameID is the observation that completed the
	// streak. The diagnostics use them, never a navigation decision.
	settled       bool
	settleFrameID uint64
	// motionStarted, motionAt and motionFrameID record the first
	// observation that the list's content changed after the drag (F7's
	// late-start window ends there). The stage 2 diagnostics calibrate the
	// timing budgets from them; they never feed a navigation decision.
	motionStarted bool
	motionAt      time.Time
	motionFrameID uint64
	// waitStart is when the wait began (after the drag's dispatch), the
	// origin of the manifest's frame-time axis.
	waitStart time.Time
	// candidate and hasCandidate describe the wait's final candidate for
	// the failure dump; they never feed a decision.
	candidate    platform.Frame
	hasCandidate bool
	// trace retains the frames the wait received. The failure dump writes
	// it after the callers record their timings.
	trace *scrollTrace
}

// waitVerdict is the latest judgement one awaitScroll produced. The
// deadline reports this state, not a union of everything the wait ever
// saw: a later Undecided supersedes an earlier Stationary or Lost instead
// of leaving a stale flag behind (2026-10-28 field failure: a Lost frame
// followed by 34 Undecided frames still ended as positionLost). A frame
// that cannot be read as the warehouse list also leaves the wait
// undecided until a later readable frame decides it.
type waitVerdict int

const (
	waitVerdictNone waitVerdict = iota
	waitVerdictStationary
	waitVerdictDisplaced
	waitVerdictLost
	waitVerdictAmbiguous
	waitVerdictUndecided
)

// awaitScroll waits for the scroll's effect and its settling on fresh
// warehouse frames, under the stage 2 timing model (decision §4.3 K2, F7):
// the wait first observes that the list's movement started, and only then
// judges the settle. A displacement is only a candidate: the matcher may
// still be watching an inertial or snapping animation, so the candidate must
// stay stable relative to itself for ScrollTiming.SettleObservations
// consecutive independent observations — each one a fresh frame that either
// carries the candidate's content or proves zero displacement under the shared
// stillness semantics (a same-slot selection box with no measurable thumb
// travel, or a unique zero-shift normalized candidate passing the calibrated
// floors) — before the traversal commits anything. A bare MAD-level Stationary
// is not enough: repeated rows can hide an ongoing whole-row move behind a
// near-zero mean error. Platform idle
// confirmations (Reused frames) are neutral: they repeat the newest fresh
// frame's already-judged content, so the same idle state re-served every
// recheck interval is one observation, not many, and must not complete the
// streak by itself. A later total displacement relative to the pre-drag
// frame replaces the candidate (late inertia and bottom bounces land here)
// and restarts the stability count; a total Lost keeps the wait alive to
// the budget (the list may still settle) but ends as Lost when no settling
// confirmation arrives. Reused confirmations never create a displacement of
// their own. Without a candidate, Stationary remains a deadline verdict,
// not an early one (the drag's effect may still be in flight; F7 measured
// motion starting ~1s after the action).
//
// The wait's deadline is the scroll budget, with two profile-driven
// widenings: before any motion is observed the deadline is at least
// MotionStartBudget after the wait began (F7: stillness inside the
// late-start window is not evidence the drag failed, whatever the
// configured scroll budget), and a motion observed near the budget's end
// gets its own SettleBudget settle window instead of being cut off
// mid-settle. Neither widening ever shortens the plain scroll budget.
//
// scrollSignedRows returns the signed total row displacement. Positive
// rows move content up and the selected card toward lower row indices.
func scrollSignedRows(sm ScrollMatch) (int, bool) {
	if !sm.Displaced || sm.Rows == 0 || len(sm.Matches) == 0 {
		return 0, false
	}
	if sm.Matches[0].FromRow < sm.Matches[0].ToRow {
		return -sm.Rows, true
	}
	return sm.Rows, true
}

// The terminal verdict is the latest one: Undecided supersedes an earlier
// Stationary or Lost. An existing candidate still dominates — it cannot be
// committed without a settling confirmation — and the separate unmoved
// flag records whether the whole wait only ever proved stillness.
func (run *inventoryRun) awaitScroll(ctx context.Context, before platform.Frame) (scrollOutcome, error) {
	return run.awaitScrollAction(ctx, before, false)
}

func (run *inventoryRun) awaitScrollAction(ctx context.Context, before platform.Frame, confirmEnd bool) (scrollOutcome, error) {
	return run.awaitScrollFrames(ctx, before, confirmEnd, false)
}

func (run *inventoryRun) awaitTopConfirmScroll(ctx context.Context, before platform.Frame) (scrollOutcome, error) {
	return run.awaitScrollFramesWithTop(ctx, before, false, true, run.inv.fastStorageScroll)
}

func (run *inventoryRun) awaitScrollFrames(ctx context.Context, before platform.Frame, confirmEnd, reusePages bool) (scrollOutcome, error) {
	return run.awaitScrollFramesWithTop(ctx, before, confirmEnd, false, reusePages)
}

func (run *inventoryRun) awaitScrollFramesWithTop(ctx context.Context, before platform.Frame, confirmEnd, confirmTop, reusePages bool) (scrollOutcome, error) {
	timing := run.inv.scrollTiming()
	waitStart := run.inv.scrollNow()
	deadline := waitStart.Add(run.inv.scrollBudget())
	// motionStarted and motionAt record the first observation that the
	// list's content changed (a displacement, a lost overlap, or a
	// zero-shift normalized correlation clearly below the stationary
	// threshold); motionFrameID names the frame. Stillness before that is
	// the F7 late-start window and proves nothing about the drag's effect.
	// The zero-shift MAD alone is deliberately not movement evidence:
	// codec noise keeps a static cloud list at 5–10 against the 4.0
	// threshold, so an err0-based rule would mark motion on the first
	// noisy frame.
	var (
		motionStarted bool
		motionAt      time.Time
		motionFrameID uint64
		settleStreak  int
	)
	// effectiveDeadline is the scroll budget with the profile's widenings:
	// the motion-start floor before any movement, and the settle window
	// measured from the observed motion afterwards. Zero arrival times (a
	// scripted view without frame times) never widen anything.
	effectiveDeadline := func() time.Time {
		if motionStarted {
			if !motionAt.IsZero() {
				if extended := motionAt.Add(timing.SettleBudget); extended.After(deadline) {
					return extended
				}
			}
			return deadline
		}
		if floor := waitStart.Add(timing.MotionStartBudget); floor.After(deadline) {
			return floor
		}
		return deadline
	}
	// observeMotion records the first movement evidence on a fresh or reused
	// frame: a verified displacement, a lost overlap, or a zero-shift
	// normalized correlation clearly below the stationary threshold on a
	// support rich enough for that correlation to mean anything. The MAD
	// error alone never counts (see the motionStarted comment), and neither
	// does a low ncc0 over a low-information support: codec noise on
	// near-uniform content decorrelates to an ncc0 near zero without any list
	// movement. When the MAD shortcut returned Stationary before measuring
	// the normalized features, the evidence matcher's zeroShiftMovement
	// supplies the same check, so a sub-row creep hidden under the MAD
	// threshold still starts the clock.
	observeMotion := func(f platform.Frame, sm ScrollMatch) {
		if motionStarted {
			return
		}
		moved := sm.Displaced || sm.Lost
		if threshold, infoMin := run.stationaryNCC(); threshold > 0 &&
			sm.Metrics != nil && sm.Metrics.NCCMeasured {
			if ncc0, ok := sm.Metrics.RowNCC[0]; ok && ncc0 < threshold &&
				sm.Metrics.InfoStd >= infoMin {
				moved = true
			}
		}
		if !moved && sm.Stationary && (sm.Metrics == nil || !sm.Metrics.NCCMeasured) {
			// The MAD shortcut returns Stationary before measuring the
			// normalized features. Ask the evidence matcher whether the same
			// pair carries information-rich sub-row movement; once seen, the
			// wait must keep that fact even if a later frame returns to the
			// baseline.
			if prover, ok := run.inv.matcher().(scrollMovementProver); ok {
				if counter, _ := prover.zeroShiftMovement(before, f); counter {
					moved = true
				}
			}
		}
		if moved {
			motionStarted = true
			motionAt, motionFrameID = f.ArrivedAt, f.ID
		}
	}
	after := run.lastArrived
	trace := newScrollTrace(run.inv.Layout, before)
	out := scrollOutcome{trace: trace, waitStart: waitStart}
	storageAction := run.inv.storagePage()
	matchFrame := run.matchFrame
	matchScroll := run.inv.matcher().MatchScroll
	readFrame := run.view.Frame
	var pages *scrollPageCache
	fastScroll := false
	var lastScrollSample *storageABFrameTiming
	if matcher, ok := run.inv.matcher().(*ScrollEvidenceMatcher); reusePages && storageAction && !confirmEnd && ok {
		pages = &scrollPageCache{matcher: matcher.PixelMatcher}
		region := matcher.scrollEvidenceRegion
		if capture, ok := run.view.(platform.RegionFramer); run.inv.fastStorageScroll && ok &&
			matcher.valid && !region.Empty() && region.In(before.Content) {
			fast := *matcher.PixelMatcher
			fast.fastCardBadges = true
			pages.matcher = &fast
			fastScroll = true
			readFrame = func(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
				return capture.FrameRegion(ctx, req, region)
			}
		}
		matchScroll = func(a, b platform.Frame) ScrollMatch {
			return matcher.matchScrollWithPage(a, b, pages.match)
		}
		matchFrame = func(f platform.Frame) (PageMatch, error) {
			var started time.Time
			sample := run.storageABFrame(f, run.storageABStage())
			lastScrollSample = sample
			if sample != nil {
				started = time.Now()
			}
			m := pages.match(f)
			if sample != nil {
				sample.PublicNS = time.Since(started).Nanoseconds()
				sample.Page = m.Page
			}
			return run.checkMatchedFrame(f, m)
		}
	}
	actionBeforeMatch := PageMatch{}
	if storageAction {
		actionBeforeMatch = run.listMatch
		if actionBeforeMatch.List == nil {
			actionBeforeMatch = run.inv.matcher().Match(before)
		}
	}
	if pages != nil {
		page := actionBeforeMatch
		if run.lastFrame != before {
			page = pages.match(before)
		}
		pages.before = scrollPageSample{frame: before, page: page}
	}
	var rebound bottomReboundProof
	if confirmEnd && storageAction {
		if matcher, ok := run.inv.matcher().(*ScrollEvidenceMatcher); ok &&
			run.checkLedgerViewport(actionBeforeMatch) == nil && run.listVerdict(actionBeforeMatch) &&
			actionBeforeMatch.List.Bottom && actionBeforeMatch.List.Selected >= 0 && actionBeforeMatch.Filter != nil {
			rebound = bottomReboundProof{matcher: matcher, before: before, list: actionBeforeMatch.List, started: waitStart, filter: actionBeforeMatch.Filter.State}
		}
	}
	var (
		topShortArmed     bool
		topBeforeStart    int
		topBeforeEnd      int
		topBeforeHasEdges bool
		topStillFresh     int
		topStillSince     time.Time
	)
	if confirmTop && storageAction && run.inv.fastStorageScroll &&
		run.listVerdict(actionBeforeMatch) && actionBeforeMatch.List != nil && actionBeforeMatch.List.Top &&
		actionBeforeMatch.Filter != nil && actionBeforeMatch.Filter.State == FilterActive {
		if r, ok := run.inv.matcher().(thumbEdgesReporter); ok {
			if bs, be, bok := r.ThumbEdges(before); bok {
				topShortArmed, topBeforeStart, topBeforeEnd, topBeforeHasEdges = true, bs, be, true
			}
		} else if bs, bok := run.thumbStart(before); bok {
			topShortArmed, topBeforeStart = true, bs
		}
	}
	topThumbStill := func(f platform.Frame) bool {
		if !topShortArmed {
			return false
		}
		if topBeforeHasEdges {
			if r, ok := run.inv.matcher().(thumbEdgesReporter); ok {
				as, ae, aok := r.ThumbEdges(f)
				return aok && absInt(as-topBeforeStart) <= 2 && absInt(ae-topBeforeEnd) <= 2
			}
			return false
		}
		as, aok := run.thumbStart(f)
		return aok && absInt(as-topBeforeStart) <= 2
	}
	topBadgesMatchBefore := func(list *ListEvidence) bool {
		if list == nil || actionBeforeMatch.List == nil ||
			!slices.Equal(actionBeforeMatch.List.Occupied, list.Occupied) ||
			len(actionBeforeMatch.List.Positions) != len(list.Positions) {
			return false
		}
		for i, occupied := range list.Occupied {
			if !occupied {
				continue
			}
			if !list.Positions[i].known() || !actionBeforeMatch.List.Positions[i].known() ||
				list.Positions[i].Position != actionBeforeMatch.List.Positions[i].Position {
				return false
			}
		}
		return true
	}
	anchorColumn := -1
	anchorSlot := -1
	anchorRows := 0
	anchorRowsKnown := false
	if storageAction && actionBeforeMatch.List != nil {
		if selected := actionBeforeMatch.List.Selected; selected >= 0 && selected < len(run.inv.Layout.Slots) {
			_, anchorColumn = run.inv.Layout.slotPosition(selected)
			anchorSlot, anchorRows, anchorRowsKnown = selected, 0, true
		}
	}
	completeBadges := func(list *ListEvidence) bool {
		if list == nil || len(list.Positions) != len(list.Occupied) {
			return false
		}
		for i, occupied := range list.Occupied {
			if occupied && !list.Positions[i].known() {
				return false
			}
		}
		return true
	}
	knownBadges := map[int]int{}
	if actionBeforeMatch.List != nil {
		for i, p := range actionBeforeMatch.List.Positions {
			if p.known() {
				knownBadges[i] = p.Position
			}
		}
	}
	type badgeObservation struct {
		rows, position int
		frameID        uint64
	}
	pendingBadges := map[int]badgeObservation{}
	recordBadges := func(rows int, f platform.Frame, m PageMatch) bool {
		if m.List == nil {
			return false
		}
		// Incomplete and reused frames may contradict established badges.
		// A new badge needs two fresh readings at the same offset, even
		// when one frame was independently localized by both comparisons.
		canCorroborate := !f.Reused && f.ID > before.ID && completeBadges(m.List)
		for i := range m.List.Positions {
			p := m.List.Positions[i]
			if !p.known() {
				continue
			}
			absolute := i + rows*run.inv.Layout.Columns
			if previous, ok := knownBadges[absolute]; ok {
				if previous != p.Position {
					return true
				}
				continue
			}
			previous := pendingBadges[absolute]
			if !canCorroborate || f.ID <= previous.frameID {
				continue
			}
			if previous.frameID != 0 && previous.rows == rows && previous.position == p.Position {
				knownBadges[absolute] = p.Position
				delete(pendingBadges, absolute)
			} else {
				pendingBadges[absolute] = badgeObservation{rows: rows, position: p.Position, frameID: f.ID}
			}
		}
		return false
	}
	observeFrame := func(rows int, rowsKnown bool, f platform.Frame, m PageMatch) bool {
		if rowsKnown && recordBadges(rows, f, m) {
			return true
		}
		if m.List == nil {
			return false
		}
		selected := m.List.Selected
		if selected < 0 || selected >= len(run.inv.Layout.Slots) {
			return false
		}
		_, column := run.inv.Layout.slotPosition(selected)
		switch {
		case anchorColumn < 0:
			anchorColumn, anchorSlot = column, selected
			anchorRows, anchorRowsKnown = rows, rowsKnown
		case column != anchorColumn:
			return true
		case !rowsKnown:
			return false
		case !anchorRowsKnown:
			// A previous readable frame established only the column; this
			// independently localized frame upgrades it to an absolute row.
			anchorSlot, anchorRows, anchorRowsKnown = selected, rows, true
		default:
			expected := anchorSlot - (rows-anchorRows)*run.inv.Layout.Columns
			if expected != selected {
				return true
			}
		}
		return false
	}
	actionConflict := false
	var (
		candidate             platform.Frame
		candidateMatch        PageMatch
		candidateScroll       ScrollMatch
		haveCandidate         bool
		candidateBadgeChanged bool
		bottomMissFrame       uint64
		verdict               = waitVerdictNone
		stillOnly             = true
	)
	pinCandidate := func(f platform.Frame, m PageMatch) {
		candidateBadgeChanged = false
		trace.pinCandidate(f)
		if pages != nil {
			pages.candidate = scrollPageSample{frame: f, page: m}
		}
	}
	settle := func(confirming platform.Frame) (scrollOutcome, error) {
		out.displaced = true
		out.after, out.afterMatch, out.match = candidate, candidateMatch, candidateScroll
		out.candidate, out.hasCandidate = candidate, true
		out.settled, out.settleFrameID = true, confirming.ID
		out.motionStarted, out.motionAt, out.motionFrameID = motionStarted, motionAt, motionFrameID
		return out, nil
	}
	finish := func() (scrollOutcome, error) {
		// A retry is only safe when the wait never saw anything but
		// proof that the list stayed where it was. A Stationary final
		// verdict after an Undecided or a displacement is not that proof.
		out.unmoved = stillOnly && verdict == waitVerdictStationary && !haveCandidate
		out.bottomReboundVerified = rebound.verified() && !actionConflict && !haveCandidate && verdict == waitVerdictStationary
		if confirmEnd && storageAction {
			log.Printf("youkai: collect: bottom rebound evidence: baseline=%d eligible=%t seen=%t rejected=%d reason=%q fresh_settled=%d scroll_conflict=%t",
				before.ID, rebound.matcher != nil, rebound.seen, rebound.rejected, rebound.reason, rebound.freshStill, actionConflict)
		}
		out.motionStarted, out.motionAt, out.motionFrameID = motionStarted, motionAt, motionFrameID
		switch {
		case haveCandidate:
			// A displacement was seen but never settled: commit
			// nothing and stop at the unverified position (T5 §5).
			out.lost, out.unsettled = true, true
			out.after, out.afterMatch, out.match = candidate, candidateMatch, candidateScroll
			if bottomMissFrame != 0 {
				out.match.Evidence += fmt.Sprintf(
					". Candidate frame %d and stationary frame %d disagree on the bottom indicator", candidate.ID, bottomMissFrame)
			}
			out.candidate, out.hasCandidate = candidate, true
		case verdict == waitVerdictLost || verdict == waitVerdictAmbiguous || verdict == waitVerdictDisplaced:
			out.lost = true
		case verdict == waitVerdictStationary:
			out.stationary = true
		}
		return out, nil
	}
	for {
		// A live stream keeps delivering frames; the deadline must be
		// enforced here as well, not only by Frame's context.
		if err := ctx.Err(); err != nil {
			return scrollOutcome{}, err
		}
		if !run.inv.scrollNow().Before(effectiveDeadline()) {
			return finish()
		}
		fctx, cancel := scrollFrameContext(ctx, effectiveDeadline(), run.inv.ScrollNow != nil)
		f, err := run.storageABRead(fctx, platform.FrameRequest{After: after}, readFrame)
		cancel()
		if err != nil {
			switch {
			case ctx.Err() != nil:
				return scrollOutcome{}, ctx.Err()
			case errors.Is(err, context.DeadlineExceeded):
				return finish()
			default:
				return scrollOutcome{}, wrapObservationErr(err)
			}
		}
		trace.record(f)
		if f.Geometry != run.geo {
			return scrollOutcome{}, run.geometryChanged(f)
		}
		m, err := matchFrame(f)
		if err != nil {
			return scrollOutcome{}, err
		}
		out.sawFrame = true
		out.lastFrameIsList = run.listVerdict(m)
		out.lastEvidence = m.Evidence
		out.lastMatch = m
		if run.inv.EnableBoundedRecovery && run.rangeProof.Verified && run.ledger != nil && !run.positionListVerdict(m) {
			return scrollOutcome{}, run.advanceStateFault("waiting for a scroll in the verified range", m)
		}
		if run.position != 0 && m.Page != PageUnknown && !run.positionListVerdict(m) {
			// An identified non-list page or a warehouse at another
			// position cannot create or settle a candidate.
			out.after, out.afterMatch = f, m
			rebound.reject(f, "different-page-during-confirmation")
			return finish()
		}
		var (
			direct      ScrollMatch
			directRows  int
			directKnown bool
		)
		if storageAction && !actionConflict && m.List != nil {
			direct = matchScroll(before, f)
			if direct.SelectionConflict {
				actionConflict = true
				haveCandidate = false
				out.match = direct
				verdict, stillOnly = waitVerdictUndecided, false
				settleStreak = 0
			}
			if !actionConflict {
				directRows, directKnown = scrollSignedRows(direct)
				if !directKnown && !direct.Lost {
					if proven, _ := run.stillnessProven(before, f, direct); proven {
						directRows, directKnown = 0, true
					}
				}
				if observeFrame(directRows, directKnown, f, m) {
					actionConflict = true
					haveCandidate = false
					out.match = ScrollMatch{
						Undecided: true, SelectionConflict: true,
						Evidence: fmt.Sprintf("frames %d → %d: the independently localized frame conflicts with the action's known cells or selection; the scroll action is invalidated", before.ID, f.ID),
					}
					verdict, stillOnly = waitVerdictUndecided, false
					settleStreak = 0
				}
			}
		}
		hadRejection := rebound.invalid
		rebound.observe(f, m, direct)
		if rebound.invalid && !hadRejection {
			trace.pinRejection(f)
		}
		var (
			candidateRel   ScrollMatch
			candidateStill bool
		)
		if !actionConflict && out.lastFrameIsList && m.List != nil && haveCandidate {
			// Read the candidate-relative comparison once. Its signed
			// displacement and its independently proven stillness are both
			// localizations; neither is allowed to reach a state branch
			// before the action's known cells and badges were checked.
			if sameFrameContent(candidate, f) {
				candidateStill = true
			} else {
				candidateRel = matchScroll(candidate, f)
				trace.noteCandidate(candidate, f, candidateRel)
				out.match = candidateRel
				if candidateRel.SelectionConflict {
					actionConflict = true
					haveCandidate = false
					verdict, stillOnly = waitVerdictUndecided, false
					settleStreak = 0
				} else {
					// A reused frame can prove the pending candidate was
					// still there, but only through an independent zero
					// proof; it cannot prove a new displacement.
					candidateStill, _ = run.stillnessProven(candidate, f, candidateRel)
				}
			}
			if !actionConflict && storageAction && (!f.Reused || candidateStill) {
				if candidateStill {
					if delta, displaced := scrollSignedRows(candidateRel); displaced && delta != 0 {
						actionConflict = true
						haveCandidate = false
						out.match = ScrollMatch{
							Undecided: true, SelectionConflict: true,
							Evidence: fmt.Sprintf("frames %d → %d: the candidate-relative comparison proves both stillness and a %+d-row displacement; the scroll action is invalidated", candidate.ID, f.ID, delta),
						}
						verdict, stillOnly = waitVerdictUndecided, false
						settleStreak = 0
					}
				}
				base, baseKnown := scrollSignedRows(candidateScroll)
				rows, rowsKnown := 0, false
				if !actionConflict && baseKnown {
					if candidateStill {
						rows, rowsKnown = base, true
					} else if delta, displaced := scrollSignedRows(candidateRel); displaced {
						rows, rowsKnown = base+delta, true
					}
				}
				if !actionConflict && rowsKnown {
					switch {
					case directKnown && directRows != rows:
						actionConflict = true
						haveCandidate = false
						out.match = ScrollMatch{
							Undecided: true, SelectionConflict: true,
							Evidence: fmt.Sprintf("frames %d → %d: the action-start comparison locates the frame at %+d rows but the candidate-relative localization locates it at %+d rows; the scroll action is invalidated", before.ID, f.ID, directRows, rows),
						}
						verdict, stillOnly = waitVerdictUndecided, false
						settleStreak = 0
					case observeFrame(rows, true, f, m):
						actionConflict = true
						haveCandidate = false
						out.match = ScrollMatch{
							Undecided: true, SelectionConflict: true,
							Evidence: fmt.Sprintf("frames %d → %d: the candidate-relative localization disagrees with the action's known absolute cells or selection; the scroll action is invalidated", candidate.ID, f.ID),
						}
						verdict, stillOnly = waitVerdictUndecided, false
						settleStreak = 0
					}
				}
			}
		}
		if actionConflict {
			if !f.Reused {
				run.lastArrived = f.ArrivedAt
				after = f.ArrivedAt
			}
			out.after, out.afterMatch = f, m
			verdict, stillOnly = waitVerdictUndecided, false
			settleStreak = 0
			topStillFresh, topStillSince = 0, time.Time{}
			if f.Reused {
				if err := sleepCtx(ctx, run.inv.recheckEvery()); err != nil {
					return scrollOutcome{}, err
				}
			}
			continue
		}
		if storageAction && directKnown && directRows == 0 && haveCandidate {
			// A proven return to offset zero clears the old candidate only
			// after the frame's candidate-relative localization was checked;
			// an incompatible source invalidates the action above.
			haveCandidate = false
		}
		if f.Reused {
			// Unchanged content can prove the candidate stayed still; it
			// cannot prove a displacement not yet seen fresh. It also never
			// drives the settle streak: an idle confirmation repeats the
			// newest fresh frame's content — the same idle state re-served
			// every recheck interval is one observation, not many, and a
			// fresh confirmation followed by its reused copy must not count
			// as two. The streak advances only on fresh frames (below);
			// reused frames neither count nor reset it.
			if run.listVerdict(m) {
				out.after, out.afterMatch = f, m
				if haveCandidate {
					if !sameFrameContent(candidate, f) && candidateRel.Stationary {
						// The candidate-relative comparison and the action's
						// known cells were checked before this branch.
						out.settleMatch = candidateRel
					}
				} else {
					if sameFrameContent(before, f) {
						verdict = waitVerdictStationary
					} else {
						sm := direct
						if !storageAction {
							sm = matchScroll(before, f)
						}
						trace.noteBefore(f, sm)
						observeMotion(f, sm)
						out.match = sm
						if storageAction && sm.SelectionConflict {
							actionConflict = true
							haveCandidate = false
							verdict, stillOnly = waitVerdictUndecided, false
							settleStreak = 0
						}
						switch {
						case sm.Stationary:
							verdict = waitVerdictStationary
							if motionStarted {
								stillOnly = false
							}
						case sm.Lost:
							verdict, stillOnly = waitVerdictLost, false
						default:
							// A reused frame cannot prove a displacement,
							// and any other comparison leaves the effect
							// unproven.
							verdict, stillOnly = waitVerdictUndecided, false
						}
					}
				}
			} else {
				// Not a readable warehouse list: no proof of stillness.
				verdict, stillOnly = waitVerdictUndecided, false
			}
			if err := sleepCtx(ctx, run.inv.recheckEvery()); err != nil {
				return scrollOutcome{}, err
			}
			continue
		}
		run.lastArrived = f.ArrivedAt
		after = f.ArrivedAt
		out.after, out.afterMatch = f, m
		if !run.listVerdict(m) {
			// Transition or animation frame: keep observing within the
			// deadline, but the last observation proves nothing.
			verdict, stillOnly = waitVerdictUndecided, false
			settleStreak = 0
			topStillFresh, topStillSince = 0, time.Time{}
			continue
		}
		if haveCandidate {
			if storageAction && candidateStill && !candidateBadgeChanged {
				// List geometry can be still while an uncorroborated badge
				// changes. Require a new displacement candidate in that case.
				for i, badge := range m.List.Positions {
					previous := candidateMatch.List.Positions[i]
					if badge.known() && previous.known() && badge.Position != previous.Position {
						candidateBadgeChanged = true
						break
					}
				}
			}
			// A settling confirmation must be proof the list stayed at the
			// candidate, not merely a Stationary verdict: on repeated rows a
			// still-moving list can keep the zero-shift MAD low, and accepting
			// that would commit a stale offset while the scene has moved on.
			if candidateStill && !candidateBadgeChanged {
				if storageAction && !completeBadges(candidateMatch.List) {
					// A geometric candidate may have unreadable badges. Before
					// committing it, require a complete fresh view that also
					// independently proves the same displacement from the start.
					if !completeBadges(m.List) || !direct.Displaced ||
						direct.Rows != candidateScroll.Rows || len(direct.Matches) == 0 {
						settleStreak = 0
						continue
					}
					candidate, candidateMatch, candidateScroll = f, m, direct
					pinCandidate(f, m)
				}
				// Even a stationary grid cannot inherit a candidate's
				// correspondence if the occupied slots disagree.
				if !slices.Equal(candidateMatch.List.Occupied, m.List.Occupied) {
					candidateScroll.Evidence += fmt.Sprintf(
						". Candidate frame %d and stationary frame %d disagree on occupied slots", candidate.ID, f.ID)
					return finish()
				}
				if candidateMatch.List.Bottom != m.List.Bottom {
					// The thumb edge can briefly fall outside its threshold
					// while the list is still. Require a new full streak.
					bottomMissFrame = f.ID
					settleStreak = 0
					continue
				}
				total := direct
				if !storageAction {
					if sameFrameContent(candidate, f) {
						total = candidateScroll
					} else {
						total = matchScroll(before, f)
					}
					trace.noteBefore(f, total)
					if total.SelectionConflict ||
						(candidateScroll.Displaced && total.Displaced && total.Rows != candidateScroll.Rows) {
						actionConflict = true
						haveCandidate = false
						verdict, stillOnly = waitVerdictUndecided, false
						out.match = total
						settleStreak = 0
						continue
					}
				} else {
					trace.noteBefore(f, total)
				}
				out.settleMatch = candidateRel
				settleStreak++
				if lastScrollSample != nil {
					lastScrollSample.ScrollState = "candidate_still"
				}
				if scrollSettled(settleStreak, timing.SettleObservations, fastScroll, candidate.ArrivedAt, f.ArrivedAt) {
					if lastScrollSample != nil {
						lastScrollSample.ScrollState = "settled"
					}
					return settle(f)
				}
				continue
			}
			settleStreak = 0
			total := direct
			if !storageAction {
				total = matchScroll(before, f)
			}
			trace.noteBefore(f, total)
			observeMotion(f, total)
			if total.SelectionConflict {
				// The total rejudgment is an action-level check too. Its
				// conflict invalidates the whole action; it is not a generic
				// Undecided that leaves the old candidate pending.
				actionConflict = true
				haveCandidate = false
				verdict, stillOnly = waitVerdictUndecided, false
				out.match = total
				settleStreak = 0
				continue
			}
			switch {
			case total.Displaced && len(total.Matches) > 0:
				// Use the latest independently proven displacement, still
				// uncommitted until it settles.
				candidate, candidateMatch, candidateScroll = f, m, total
				bottomMissFrame = 0
				pinCandidate(f, m)
				out.match = total
				verdict = waitVerdictDisplaced
			case total.Lost:
				// Possibly still mid-animation; wait to the budget for a
				// settling confirmation.
				verdict = waitVerdictLost
				out.match = total
			case total.Stationary:
				// Only a proven return to the pre-drag position clears the
				// candidate. An unproven stillness may still be a further
				// move hidden by repeated rows; keeping the candidate pending
				// makes the deadline end as an unsettled Lost instead of
				// committing it.
				if proven, _ := run.stillnessProven(before, f, total); proven {
					haveCandidate = false
					verdict = waitVerdictStationary
				} else {
					verdict = waitVerdictUndecided
					out.match = total
				}
			case total.Displaced:
				// Moved, but without a unique correspondence: cannot keep
				// updating the candidate; a later verified total may still
				// produce one.
				haveCandidate = false
				verdict = waitVerdictAmbiguous
				out.match = total
			default:
				// Undecided: the candidate stays pending and still needs
				// its settling confirmation.
				verdict = waitVerdictUndecided
				out.match = total
			}
			continue
		}
		checkShortTop := func() (scrollOutcome, bool, error) {
			if !topShortArmed || actionConflict || haveCandidate || verdict != waitVerdictStationary ||
				m.List == nil || !m.List.Top || !topThumbStill(f) || !topBadgesMatchBefore(m.List) {
				topStillFresh, topStillSince = 0, time.Time{}
				return scrollOutcome{}, false, nil
			}
			stillProven := sameFrameContent(before, f)
			if !stillProven {
				stillProven, _ = run.stillnessProven(before, f, direct)
			}
			if !stillProven {
				topStillFresh, topStillSince = 0, time.Time{}
				return scrollOutcome{}, false, nil
			}
			if topStillFresh == 0 {
				topStillSince = f.ArrivedAt
			}
			topStillFresh++
			elapsed := run.inv.scrollNow().Sub(waitStart)
			if elapsed < 1200*time.Millisecond {
				return scrollOutcome{}, false, nil
			}
			settled := (stillOnly && topStillFresh >= 3) ||
				(!stillOnly && topStillFresh >= 5 && !topStillSince.IsZero() && f.ArrivedAt.Sub(topStillSince) >= 500*time.Millisecond)
			if !settled {
				return scrollOutcome{}, false, nil
			}
			log.Printf("youkai: collect: boundary short top wait_ms=%d still_only=%t fresh_settled=%d",
				elapsed.Milliseconds(), stillOnly, topStillFresh)
			res, err := finish()
			return res, true, err
		}
		if sameFrameContent(before, f) {
			// The same immutable frame content as the pre-drag frame is
			// proof the list did not move; Stationary is still a deadline
			// verdict, so keep observing.
			out.match = ScrollMatch{Stationary: true, Evidence: fmt.Sprintf(
				"frames %d → %d: the same immutable frame content — the list did not move", before.ID, f.ID)}
			verdict = waitVerdictStationary
			if res, done, err := checkShortTop(); done {
				return res, err
			}
			continue
		}
		sm := direct
		if !storageAction {
			sm = matchScroll(before, f)
		}
		trace.noteBefore(f, sm)
		observeMotion(f, sm)
		out.match = sm
		if storageAction && sm.SelectionConflict {
			// A conflict discovered before the first candidate is still an
			// action failure; it must not be stored as a generic Undecided
			// and then be forgotten when a later candidate appears.
			actionConflict = true
			haveCandidate = false
			verdict, stillOnly = waitVerdictUndecided, false
			settleStreak = 0
			continue
		}
		switch {
		case sm.Displaced && len(sm.Matches) > 0:
			haveCandidate = true
			candidate, candidateMatch, candidateScroll = f, m, sm
			bottomMissFrame = 0
			pinCandidate(f, m)
			verdict = waitVerdictDisplaced
			stillOnly = false
			settleStreak = 0
			if lastScrollSample != nil {
				lastScrollSample.ScrollState = fmt.Sprintf("candidate_%+d", sm.Rows)
			}
		case sm.Lost:
			verdict, stillOnly = waitVerdictLost, false
		case sm.Stationary:
			verdict = waitVerdictStationary
			if motionStarted {
				// A low-MAD Stationary contradicted by observable sub-row
				// movement is not proof the drag did nothing; the retry must
				// stay disabled even if a later frame returns to the
				// baseline.
				stillOnly = false
			}
		case sm.Displaced:
			verdict, stillOnly = waitVerdictAmbiguous, false
		default:
			// Undecided — including a matcher that set no verdict at all:
			// it proves neither movement nor stillness.
			verdict, stillOnly = waitVerdictUndecided, false
		}
		if res, done, err := checkShortTop(); done {
			return res, err
		}
		if run.inv.fastStorageScroll && confirmEnd && !actionConflict && !haveCandidate &&
			verdict == waitVerdictStationary && rebound.verified() && rebound.freshStill >= 3 && completeBadges(m.List) {
			if elapsed := run.inv.scrollNow().Sub(waitStart); elapsed >= 1200*time.Millisecond {
				log.Printf("youkai: collect: boundary short bottom wait_ms=%d", elapsed.Milliseconds())
				return finish()
			}
		}
	}
}

// stationaryNCC reports the matcher's zero-shift normalized-correlation
// stationary threshold and information floor when the implementation
// exposes them. awaitScroll's motion detection uses them: a zero-shift
// correlation clearly below the stationary threshold on an information-rich
// support is movement evidence even when the displacement itself is not yet
// verifiable, while the MAD error alone never is (cloud codec noise keeps a
// static list above the MAD threshold) and a low-information support
// proves nothing either way (noise on near-uniform content decorrelates to
// an ncc0 near zero).
func (run *inventoryRun) stationaryNCC() (stationary, infoStdMin float64) {
	if reporter, ok := run.inv.matcher().(scrollFeatureReporter); ok {
		stationary, _, _, _, infoStdMin = reporter.ScrollFeatureThresholds()
		return stationary, infoStdMin
	}
	return 0, 0
}

// applyTransition validates one scroll correspondence (T5 §5) and carries
// the visited bookkeeping across it. A correspondence is accepted only
// when it is complete and consistent: every pair in bounds and one-to-one,
// columns preserved, the forward row displacement uniform and equal to the
// matcher's verified row count, and the overlap fully accounted for (an
// unaccounted overlap position could hold an old or a new item — the
// machine does not guess which). Anything else is positionLost: the
// machine stops rather than guessing how far the list went.
func (run *inventoryRun) applyTransition(before, after platform.Frame, beforeMatch, afterMatch PageMatch, sm ScrollMatch) error {
	l := run.inv.Layout
	fail := func(reason string) error {
		return scan.NewFault(CodePositionLost, fmt.Errorf(
			"collect: the scroll transition %d → %d was rejected: %s (correspondence evidence: %s)",
			before.ID, after.ID, reason, sm.Evidence))
	}
	if !sm.Displaced || sm.Stationary || sm.Lost || sm.Undecided {
		return fail("the matcher did not prove displacement")
	}
	if !run.listVerdict(beforeMatch) || !run.listVerdict(afterMatch) || run.ledger == nil || !run.ledger.agreesWith(beforeMatch.List.Occupied) {
		return fail("the before-viewport does not agree with the ledger, or the after-viewport is unreadable")
	}
	if sm.Rows < 1 || sm.Rows > l.Rows-1 {
		return fail(fmt.Sprintf("the verified row count %d is outside 1..%d", sm.Rows, l.Rows-1))
	}
	if len(sm.Matches) == 0 {
		return fail("no correspondences")
	}
	fromSeen := make(map[int]bool, len(sm.Matches))
	toSeen := make(map[int]bool, len(sm.Matches))
	for _, p := range sm.Matches {
		if p.FromRow < 0 || p.FromRow >= l.Rows || p.FromColumn < 0 || p.FromColumn >= l.Columns ||
			p.ToRow < 0 || p.ToRow >= l.Rows || p.ToColumn < 0 || p.ToColumn >= l.Columns {
			return fail(fmt.Sprintf("the pair (%d,%d)→(%d,%d) is outside the %d×%d grid",
				p.FromRow, p.FromColumn, p.ToRow, p.ToColumn, l.Rows, l.Columns))
		}
		from, to := l.positionSlot(p.FromRow, p.FromColumn), l.positionSlot(p.ToRow, p.ToColumn)
		if fromSeen[from] || toSeen[to] {
			return fail("the correspondences are not one-to-one")
		}
		fromSeen[from], toSeen[to] = true, true
		if p.FromColumn != p.ToColumn {
			return fail(fmt.Sprintf("the pair (%d,%d)→(%d,%d) changes column",
				p.FromRow, p.FromColumn, p.ToRow, p.ToColumn))
		}
		if p.FromRow-p.ToRow != sm.Rows {
			return fail(fmt.Sprintf("the pair (%d,%d)→(%d,%d) disagrees with the verified %d-row displacement",
				p.FromRow, p.FromColumn, p.ToRow, p.ToColumn, sm.Rows))
		}
		// The same item cannot appear or disappear: occupancy must agree
		// on both sides of a correspondence.
		if beforeMatch.List.Occupied[from] != afterMatch.List.Occupied[to] {
			return fail(fmt.Sprintf("the correspondence (%d,%d)→(%d,%d) changes occupancy",
				p.FromRow, p.FromColumn, p.ToRow, p.ToColumn))
		}
		if run.inv.storagePage() && beforeMatch.List.Occupied[from] {
			// Empty cells have no card badge to read. Their correspondence is
			// already proven by equal occupancy above; requiring a badge here
			// would reject a proven overlap as soon as it contains an empty
			// cell.
			beforePos := beforeMatch.List.Positions[from]
			afterPos := afterMatch.List.Positions[to]
			if !beforePos.known() || !afterPos.known() || beforePos.Position != afterPos.Position {
				return fail(fmt.Sprintf("the correspondence (%d,%d)→(%d,%d) changes or loses the card slot badge",
					p.FromRow, p.FromColumn, p.ToRow, p.ToColumn))
			}
		}
	}
	// Full overlap coverage: the after-viewport's overlap rows must be
	// exactly the matched to-positions.
	for row := 0; row < l.Rows-sm.Rows; row++ {
		for col := 0; col < l.Columns; col++ {
			if !toSeen[l.positionSlot(row, col)] {
				return fail(fmt.Sprintf("the overlap position (%d,%d) has no correspondence — the machine cannot tell old from new there",
					row, col))
			}
		}
	}
	if run.inv.storagePage() {
		positions := make([]int, len(afterMatch.List.Positions))
		for i, p := range afterMatch.List.Positions {
			if p.known() {
				positions[i] = p.Position
			}
		}
		run.ledger.advanceWithPositions(sm.Rows, afterMatch.List.Occupied, positions, after.ID)
	} else {
		run.ledger.advance(sm.Rows, afterMatch.List.Occupied, after.ID)
	}
	run.viewport++
	return nil
}

// awaitClass classifies how one bounded wait ended.
type awaitClass int

const (
	awaitStable   awaitClass = iota // the expected verdict held for StableFrames consecutive observations
	awaitDeadline                   // the action budget expired first
	awaitCanceled                   // the scan context ended
	awaitFrameErr                   // Frame failed
	awaitGeometry                   // a frame arrived under a different geometry version
)

// awaitOutcome is one bounded wait's result: the class, the last observed
// frame and verdict (set for every class but awaitCanceled), the error for
// the error classes, and whether any observation carried the expected
// verdict.
type awaitOutcome struct {
	class    awaitClass
	frame    platform.Frame
	match    PageMatch
	err      error
	expected bool
}

// detailOutcome is one detail wait's result. lastSelected is -2 until a
// warehouse list verdict with the layout's slot count is seen. sawDifferent
// records any usable frame that differed from the baseline, so an
// ineffective click is never retried after a visible change.
// settledNotDifferent records that the pane held stable on content that
// was not proven different from the baseline: an equal pane, or one whose
// comparison fell between the calibrated same/different bands. The
// reference round trip then decides the target's detail instead of the
// traversal guessing a transition.
type detailOutcome struct {
	class                     awaitClass
	frame                     platform.Frame
	match                     PageMatch
	err                       error
	sawTarget                 bool
	sawPopulated              bool
	sawDifferent              bool
	settledNotDifferent       bool
	lastSelected              int
	stable                    bool
	focusedStableSpan         time.Duration
	fadeGain                  float64
	sawBadgeTransient         bool
	sawTargetBadgeTransient   bool
	badgeRecovered            bool
	detailDeferred            bool
	sawTargetDetail           bool
	sawWeakSelection          bool
	weakSinceStrong           bool
	lastVerifiedFrame         platform.Frame
	lastIncompleteStrongFrame platform.Frame
	preClickAnchor            platform.Frame
	tentativeWeakFrames       int
	verifiedWeakRepeats       int
}

// awaitSettled waits for the expected page verdict to hold stably:
// StableFrames consecutive observations with the verdict, where an
// observation is a fresh frame or an idle (Reused) confirmation of the
// frame the previous observation rested on — unchanged content is still
// current content, so an idle confirmation is stability evidence too. A
// contradicting observation resets the count (a transition frame, an
// animation frame, another page). The whole wait is bounded by the action
// budget; Frame runs under a deadline-bounded context so a silent stream
// cannot outlive the budget.
func (run *inventoryRun) awaitSettled(ctx context.Context, expect func(PageMatch) bool) awaitOutcome {
	return run.awaitSettledSeeded(ctx, expect, nil)
}

// awaitSettledSeeded is awaitSettled with one optional prior observation.
// A seed must already carry the expected verdict and the current geometry;
// it counts as the first stable sample, so the remaining samples still
// come from fresh or reused frames returned by the session. This preserves
// the "current content" proof while avoiding a duplicate settle after an
// action whose resulting frame is already known and unchanged.
func (run *inventoryRun) awaitSettledSeeded(ctx context.Context, expect func(PageMatch) bool, seed *awaitOutcome) awaitOutcome {
	return run.awaitSettledFrame(ctx, func(_ platform.Frame, m PageMatch) bool { return expect(m) }, seed)
}

func (run *inventoryRun) awaitSettledFrame(ctx context.Context, expect func(platform.Frame, PageMatch) bool, seed *awaitOutcome) awaitOutcome {
	return run.awaitCheckedFrame(ctx, func(f platform.Frame, m PageMatch) (bool, error) {
		return expect(f, m), nil
	}, seed)
}

// awaitCheckedFrame also lets a step reject a verified contradiction before
// additional observations can be counted toward the expected state.
func (run *inventoryRun) awaitCheckedFrame(ctx context.Context, check func(platform.Frame, PageMatch) (bool, error), seed *awaitOutcome) awaitOutcome {
	return run.awaitCheckedFrames(ctx, check, seed, run.matchFrame)
}

func (run *inventoryRun) awaitCheckedFrames(ctx context.Context, check func(platform.Frame, PageMatch) (bool, error), seed *awaitOutcome, match func(platform.Frame) (PageMatch, error)) awaitOutcome {
	return run.awaitCheckedFramesWithReader(ctx, check, seed, match, run.inv.stableFrames(), run.view.Frame)
}

func (run *inventoryRun) awaitCheckedFramesWithReader(ctx context.Context, check func(platform.Frame, PageMatch) (bool, error), seed *awaitOutcome, match func(platform.Frame) (PageMatch, error), minimum int, read func(context.Context, platform.FrameRequest) (platform.Frame, error)) awaitOutcome {
	deadline := time.Now().Add(run.inv.actionBudget())
	samples := 0
	out := awaitOutcome{}
	if seed != nil && seed.frame.ID != 0 && seed.frame.Geometry == run.geo {
		ok, err := check(seed.frame, seed.match)
		if err != nil {
			return awaitOutcome{class: awaitFrameErr, frame: seed.frame, match: seed.match, err: err}
		}
		if ok {
			out.frame, out.match, out.expected = seed.frame, seed.match, true
			samples = 1
		}
	}
	after := run.lastArrived
	for {
		// A live stream must not extend the wait past its budget.
		if err := ctx.Err(); err != nil {
			out.class, out.err = awaitCanceled, err
			return out
		}
		if !time.Now().Before(deadline) {
			out.class = awaitDeadline
			return out
		}
		fctx, cancel := context.WithDeadline(ctx, deadline)
		f, err := run.storageABRead(fctx, platform.FrameRequest{After: after}, read)
		cancel()
		if err != nil {
			switch {
			case ctx.Err() != nil:
				out.class, out.err = awaitCanceled, ctx.Err()
			case errors.Is(err, context.DeadlineExceeded):
				out.class = awaitDeadline
			default:
				out.class, out.err = awaitFrameErr, wrapObservationErr(err)
			}
			return out
		}
		if f.Geometry != run.geo {
			out.class, out.frame = awaitGeometry, f
			return out
		}
		m, err := match(f)
		if err != nil {
			out.class, out.frame, out.match, out.err = awaitFrameErr, f, m, err
			return out
		}
		out.frame, out.match = f, m
		if !f.Reused {
			run.lastArrived = f.ArrivedAt
			after = f.ArrivedAt
		}
		ok, err := check(f, m)
		if err != nil {
			out.class, out.err = awaitFrameErr, err
			return out
		}
		if ok {
			out.expected = true
			samples++
			if samples >= minimum {
				out.class = awaitStable
				return out
			}
		} else {
			samples = 0
		}
		if f.Reused {
			// Nothing new: pace the re-observation; the deadline bounds
			// the rest.
			if err := sleepCtx(ctx, run.inv.recheckEvery()); err != nil {
				out.class, out.err = awaitCanceled, err
				return out
			}
		}
	}
}

// observeReady re-checks the platform premises before an input: the
// observation must succeed and be Ready, under the bound geometry (T5
// §4's 重查平台条件). A failed observation or an unmet premise stops the
// session with its fault — premise problems during collection are not
// waited out; stopping is one-way.
func (run *inventoryRun) observeReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	obs, err := run.view.Observe()
	if err != nil {
		return wrapObservationErr(err)
	}
	if !obs.Ready {
		if len(obs.Problems) > 0 {
			return scan.NewFault(obs.Problems[0].Code, faultCause(obs.Problems[0]))
		}
		return scan.NewFault(platform.CodeObservationFailed, errors.New(
			"collect: the observation is not ready and reports no problem"))
	}
	if obs.Geometry != run.geo {
		return scan.NewFault(platform.CodeGeometryChanged, fmt.Errorf(
			"collect: the observation carries geometry %d; the anchors are bound to %d",
			obs.Geometry, run.geo))
	}
	return nil
}

// dispatchOutcome interprets one dispatch result per the platform
// contract: posted and unaborted partial proceed to effect verification
// — only the page evidence confirms an effect, never the dispatch
// result; notDispatched and failed carry the platform's refusal and
// stop the session; an aborted drag means the input gate closed or a
// live premise failed mid-operation — the stop path is already running,
// so the machine unwinds without dispatching anything further (T5: the
// platform never replays).
func (run *inventoryRun) dispatchOutcome(ctx context.Context, res platform.InputResult) error {
	switch res.Status {
	case platform.InputPosted:
		run.advanceFrameCursor(res.FinishedAt)
		return nil
	case platform.InputPartial:
		if res.Aborted {
			if err := ctx.Err(); err != nil {
				return err
			}
			if res.Denial != nil {
				// The live premise that failed mid-drag owns the
				// diagnostic; falling back to permitClosed would hide
				// focusLost, targetLost or staleGeometry.
				return scan.NewFault(res.Denial.Code, faultCause(res.Denial))
			}
			return scan.NewFault(platform.CodePermitClosed, errors.New(
				"collect: the drag aborted because the input gate closed"))
		}
		// Some events ran; the effect evidence decides, but no frame may
		// predate the events that did run.
		run.advanceFrameCursor(res.FinishedAt)
		return nil
	case platform.InputNotDispatched, platform.InputFailed:
		if res.Denial != nil {
			return scan.NewFault(res.Denial.Code, faultCause(res.Denial))
		}
		return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: dispatch reported %s without a denial", res.Status))
	default:
		return scan.NewFault(CodeNavigationMismatch, fmt.Errorf(
			"collect: dispatch reported unknown status %q", res.Status))
	}
}

// advanceFrameCursor moves the next Frame request's lower bound past a
// dispatched action (the platform contract's FinishedAt): the action's
// effect cannot be observed in a frame that predates its last event. The
// cursor never moves backwards.
func (run *inventoryRun) advanceFrameCursor(finished time.Time) {
	if finished.After(run.lastArrived) {
		run.lastArrived = finished
	}
}

// geometryChanged stops on a frame that arrived under a different
// geometry version than the anchors are bound to: old anchors must not
// judge new frames (the platform's watcher reports the same change as a
// session fault on its own).
func (run *inventoryRun) geometryChanged(f platform.Frame) error {
	return scan.NewFault(platform.CodeGeometryChanged, fmt.Errorf(
		"collect: frame %d arrived under geometry %d; the anchors are bound to %d",
		f.ID, f.Geometry, run.geo))
}

// wrapObservationErr wraps a non-fault frame/observation error as an
// observationFailed fault; faults pass through with their code.
func wrapObservationErr(err error) error {
	var f *platform.Fault
	if errors.As(err, &f) {
		if len(f.Params) > 0 {
			return scan.NewFaultWithParams(f.Code, faultCause(f), f.Params)
		}
		return scan.NewFault(f.Code, faultCause(f))
	}
	return scan.NewFault(platform.CodeObservationFailed, err)
}

// SetPositionSink binds the optional display relay before Precheck/Collect.
func (inv *Inventory) SetPositionSink(sink func(int)) { inv.positionSink = sink }
func (inv *Inventory) reportPosition(position int) {
	if inv.positionSink != nil {
		inv.positionSink(position)
	}
}

// SetScanPositions implements PositionScoped: it limits the walk to the
// selected wheel positions. The list must be non-empty, strictly ascending,
// unique and within 1..6; the traversal refuses anything else instead of
// widening a partial rescan into a full warehouse scan. It is called before
// the session's Precheck, on the producer goroutine.
func (inv *Inventory) SetScanPositions(positions []int) error {
	if len(positions) == 0 {
		return errors.New("collect: no wheel positions selected")
	}
	if _, err := inventoryPositionOrder(positions); err != nil {
		return fmt.Errorf("collect: scan positions: %w", err)
	}
	inv.positions = append([]int(nil), positions...)
	return nil
}

// positionOrder returns the wheel positions this session walks, in the one
// canonical ascending order.
func (inv *Inventory) positionOrder() ([]int, error) {
	if len(inv.positions) == 0 {
		all := make([]int, 0, scopePositionCount)
		for position := 1; position <= scopePositionCount; position++ {
			all = append(all, position)
		}
		return all, nil
	}
	return inventoryPositionOrder(inv.positions)
}

// fullScope reports whether the session set out to scan the whole
// warehouse. A scoped session never supports the complete conclusion.
func (inv *Inventory) fullScope() bool { return len(inv.positions) == 0 }

// inventoryPositionOrder validates one canonical position list.
func inventoryPositionOrder(positions []int) ([]int, error) {
	previous := 0
	for _, position := range positions {
		if position < 1 || position > scopePositionCount {
			return nil, fmt.Errorf("position %d is outside 1..%d", position, scopePositionCount)
		}
		if position <= previous {
			return nil, fmt.Errorf("position %d is not after position %d", position, previous)
		}
		previous = position
	}
	return append([]int(nil), positions...), nil
}
