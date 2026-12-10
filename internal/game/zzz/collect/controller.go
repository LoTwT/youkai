// Package collect is the ZZZ game adapter's session controller: the
// scan.Controller that drives one scan through the unified platform
// port. The controller owns the lifecycle — preflight, open, wait for a
// ready target, lock the geometry baseline, hand over to the traversal
// (see traversal.go) — while the traversal owns T5's navigation and
// admission rules. PR 4a wired the lifecycle with the observe-only
// traversal; Inventory is the calibrated single-page traversal beside it.
//
// The pure ZZZ field semantics (catalog, disc validation) stay in the
// parent game/zzz package, which must not grow this package's platform
// dependency.
package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log"
	"sync"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/scan"
)

// MacCloudTarget is the App Store cloud client's target on macOS, as
// field round ① identified it (bundle com.miHoYo.cloudgames.Nap).
var MacCloudTarget = platform.TargetSpec{BundleID: "com.miHoYo.cloudgames.Nap"}

// CodePrepareTimeout is the controller's own diagnostic code: the
// target did not become ready within the preparation budget.
const CodePrepareTimeout = "prepareTimeout"

// Preparation pacing defaults: the user gets 30 seconds to switch back
// to the game and satisfy every premise; the controller re-observes
// every 200 ms while waiting.
const (
	DefaultPrepareBudget = 30 * time.Second
	DefaultObserveEvery  = 200 * time.Millisecond
)

// Controller is the ZZZ scan.Controller over the unified platform port.
// One Controller serves one session; the application's scan source
// builds a fresh one per start.
type Controller struct {
	// Port is the platform the session runs on.
	Port platform.Port
	// Target and Hotkey configure the session; the hotkey registers in
	// Prepare and stays until Release.
	Target platform.TargetSpec
	Hotkey platform.HotkeySpec
	// Traversal builds the traversal of this session; PR 4a wires
	// func() collect.Traversal { return collect.ObserveOnly{} }.
	Traversal func() Traversal
	// TraversalForClient, when set, builds the traversal from the
	// session's measured client area (platform.ClientAreaReporter) instead
	// of calling Traversal. The controller calls it after LockBaseline
	// succeeded — the platform precheck has accepted the tier and frozen
	// the geometry — and before the traversal's Precheck, so a Windows
	// local display profile is selected from the measured client area and
	// never guessed before the session opened. It takes precedence over
	// Traversal; a session that cannot report a client area fails as a
	// setup fault rather than falling back to a layout for another
	// display configuration.
	TraversalForClient func(image.Point) (Traversal, error)
	// DisplayPolicy, when set, supplies the Windows local display policy for
	// platform precheck instead of WindowsLocalDisplayPolicy.
	DisplayPolicy func() (platform.WindowDisplayPolicy, error)
	// ScanPositions limits the session to selected wheel positions (the
	// partial-rescan range). Empty keeps the historical full range. The
	// built traversal must implement PositionScoped; a traversal without
	// the capability fails as a setup fault before its Precheck — the
	// session never widens the range.
	ScanPositions []int
	// Stop is the application's idempotent stop entry (the service's
	// Stop). The registered hotkey triggers it; a late trigger after
	// Release is ignored so it cannot cut the next session.
	Stop func()
	// OnScopeObserved, when set, receives the observed-scope payload of
	// the session's traversal (the ScopeReporter capability) after its
	// precheck succeeded and again after Collect — the application's
	// record wiring persists it as the session's observed range (T5 §3).
	// It runs on the producer goroutine; a traversal without the
	// capability or with an empty report never triggers it. A non-nil
	// error means the first report could not be persisted: Prepare fails
	// with a storage fault before input permission opens. The post-collect
	// report stays best-effort; the final checkpoint carries the same
	// state. Wire it via SetScopeSink before the session starts.
	OnScopeObserved func(scope json.RawMessage) error

	// PrepareBudget bounds the whole preparation wait; zero takes the
	// default. ObserveEvery paces the wait loop; zero takes the default.
	PrepareBudget time.Duration
	ObserveEvery  time.Duration

	// sess is the open session, set by Prepare and closed by Release.
	// It is written on the producer goroutine (Prepare) and read there
	// (Collect) and by Release (also on the producer, after the
	// controller returned); released guards the cross-phase state.
	mu           sync.Mutex
	released     bool
	sess         platform.Session
	positionSink func(int)
	trav         Traversal
}

// The kernel releases the platform session through this optional
// capability; a rename must fail at compile time, not only in a test.
var _ scan.Releaser = (*Controller)(nil)

func (c *Controller) budget() time.Duration {
	if c.PrepareBudget > 0 {
		return c.PrepareBudget
	}
	return DefaultPrepareBudget
}

func (c *Controller) every() time.Duration {
	if c.ObserveEvery > 0 {
		return c.ObserveEvery
	}
	return DefaultObserveEvery
}

// displayPolicy builds the Windows local client's display contract. A
// macOS target (bundle only) has no Windows display policy; a Windows
// target fails preparation when the reference layout cannot be expressed
// rather than starting without the precheck.
func (c *Controller) displayPolicy() (*platform.WindowDisplayPolicy, error) {
	if c.Target.ExecutablePath == "" {
		return nil, nil
	}
	policyFn := c.DisplayPolicy
	if policyFn == nil {
		policyFn = WindowsLocalDisplayPolicy
	}
	policy, err := policyFn()
	if err != nil {
		return nil, err
	}
	return &policy, nil
}

func (c *Controller) isReleased() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.released
}

// onHotkey is the registered hotkey's trigger: the application's stop
// entry, guarded so a trigger racing the release cannot fall into the
// next session.
func (c *Controller) onHotkey() {
	if c.isReleased() {
		return
	}
	if c.Stop != nil {
		c.Stop()
	}
}

// onFault reports a watcher fault to the kernel, guarded the same way.
func (c *Controller) onFault(h *scan.ControllerHandle, f *platform.Fault) {
	if f == nil || c.isReleased() {
		return
	}
	h.Fail(scanFault(f))
}

// Prepare implements scan.Controller: preflight, open, wait for a ready
// target within the budget, lock the baseline, run the traversal's
// precheck. Setup and broken problems fail immediately; premise
// problems (focus lost, target hidden, ambiguity) and observation
// failures are waited out within the budget — the user is switching
// back to the game. No input is dispatched anywhere in Prepare.
func (c *Controller) Prepare(ctx context.Context, h *scan.ControllerHandle) error {
	if f := c.Port.Preflight().Fault(); f != nil {
		return scanFault(f)
	}
	display, err := c.displayPolicy()
	if err != nil {
		return scan.NewFault(platform.CodeInvalidOperation, err)
	}
	sess, err := c.Port.Open(ctx, platform.SessionConfig{
		Target:  c.Target,
		Hotkey:  c.Hotkey,
		OnStop:  c.onHotkey,
		Gate:    h,
		OnFault: func(f *platform.Fault) { c.onFault(h, f) },
		Display: display,
	})
	if err != nil {
		var f *platform.Fault
		if errors.As(err, &f) {
			return scanFault(f)
		}
		return err
	}
	c.mu.Lock()
	c.sess = sess
	c.mu.Unlock()

	// Starting a scan is a user-intent action: bring the game forward so
	// the user does not have to click back to it. A platform without the
	// capability (or a failed activation) falls through to the readiness
	// wait, where the user can still focus the target manually. The
	// outcome reaches the snapshot: the scan page tells the user whether
	// the switch happened or they must switch themselves.
	if activator, ok := sess.(platform.Activator); ok {
		outcome := scan.ActivationActivated
		if err := activator.Activate(); err != nil {
			outcome = scan.ActivationRefused
			log.Printf("youkai: collect: target activation failed: %v; waiting for the user to focus the game", err)
		}
		h.SetActivation(outcome)
	}

	// The preparation budget starts here, after the activation request:
	// confirming the foreground switch may take up to the settle limit
	// (500 ms on Windows), and that time is not part of the window the
	// user gets to switch back and satisfy the premises. The snapshot
	// therefore learns the deadline only when the wait starts; until then
	// the scan page shows "waiting for the game" without a countdown.
	deadline := time.Now().Add(c.budget())
	h.SetPrepareDeadline(deadline)
	every := c.every()
	var lastProblems []*platform.Fault
	var lastObsErr error
	// The wait loop: observe until ready, then lock the baseline; a
	// premise or observation failure at the baseline re-enters the wait
	// (paced), and the budget spans the whole preparation.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		obs, err := sess.Observe()
		switch {
		case err != nil:
			lastObsErr = err
			lastProblems = nil
			if fault, ok := portFault(err); ok && (fault.Class == platform.ClassSetup || fault.Class == platform.ClassBroken) {
				return scanFault(fault)
			}
			// An observation failure is waited out within the budget;
			// the last error survives into the timeout.
		case obs.Ready:
			lastProblems = nil
			lastObsErr = nil
			// Lock the baseline while the observation holds.
			_, err := sess.LockBaseline()
			if err == nil {
				// The display profile is selected now: the baseline is
				// locked and the platform precheck has accepted the tier,
				// so the traversal is built from a measured client area.
				trav, terr := c.newTraversal(sess)
				if terr != nil {
					return terr
				}
				c.mu.Lock()
				c.trav = trav
				if reporter, ok := trav.(PositionReporter); ok {
					reporter.SetPositionSink(c.positionSink)
				}
				c.mu.Unlock()
				if err := trav.Precheck(ctx, sess); err != nil {
					return err
				}
				if err := c.relayScope(trav); err != nil {
					// The observed range is part of the record the session
					// promises. Failing here stops before input permission
					// opens, so a storage fault cannot turn into game input.
					return scan.NewFault(scan.CodeStorageFailure, err)
				}
				return nil
			}
			if fault, ok := portFault(err); ok {
				switch fault.Class {
				case platform.ClassSetup, platform.ClassBroken:
					return scanFault(fault)
				}
			}
			// A premise or observation failure at the baseline: back to
			// the wait loop, paced.
			lastProblems = []*platform.Fault{faultOrNil(err)}
		default:
			for _, p := range obs.Problems {
				if p.Class == platform.ClassSetup || p.Class == platform.ClassBroken {
					return scanFault(p)
				}
			}
			lastProblems = obs.Problems
			lastObsErr = nil
		}
		if time.Now().After(deadline) {
			// A stage-2 precheck condition that stayed unresolved for the
			// whole budget is more useful as itself than as a generic
			// timeout: the UI maps the code and parameters to the exact
			// Chinese prompt. Other unresolved premises keep the historical
			// prepareTimeout code.
			if p := terminalStageTwoFault(lastProblems); p != nil {
				return scanFault(p)
			}
			return scan.NewFault(CodePrepareTimeout, timeoutDetail(lastProblems, lastObsErr))
		}
		if err := sleepCtx(ctx, every); err != nil {
			return err
		}
	}
}

// SetScopeSink wires OnScopeObserved; the application calls it between
// building the controller and starting the session (the service does it
// right after the scan source handed over the spec). The field is
// written before the kernel starts the producer goroutine and only read
// there, so no synchronization is needed.
func (c *Controller) SetScopeSink(sink func(json.RawMessage) error) { c.OnScopeObserved = sink }

// newTraversal builds this session's traversal. A client-area factory is
// called only after the baseline was accepted; the measured size is the
// one the platform precheck froze, so no display profile is guessed. A
// client-area factory without a session that reports one is a wiring
// error, not a reason to fall back to another layout.
func (c *Controller) newTraversal(sess platform.Session) (Traversal, error) {
	trav, err := c.buildTraversal(sess)
	if err != nil {
		return nil, err
	}
	return c.applyScanPositions(trav)
}

// buildTraversal chooses the configured factory without applying the
// position scope, so a scoped session's error paths stay explicit.
func (c *Controller) buildTraversal(sess platform.Session) (Traversal, error) {
	if c.TraversalForClient != nil {
		reporter, ok := sess.(platform.ClientAreaReporter)
		if !ok {
			return nil, scan.NewFault(platform.CodeInvalidOperation,
				errors.New("collect: the traversal selects its display profile from the measured client area, but the platform session does not report one"))
		}
		client, err := reporter.ClientArea()
		if err != nil {
			return nil, scan.NewFault(platform.CodeInvalidOperation, err)
		}
		trav, err := c.TraversalForClient(client)
		if err != nil {
			return nil, scan.NewFault(platform.CodeInvalidOperation, err)
		}
		return trav, nil
	}
	if c.Traversal != nil {
		return c.Traversal(), nil
	}
	return ObserveOnly{}, nil
}

// applyScanPositions limits a scoped session's traversal before its
// precheck. A traversal without the capability, or one that refuses the
// positions, is a setup fault: the session must never widen a requested
// partial rescan into the whole warehouse.
func (c *Controller) applyScanPositions(trav Traversal) (Traversal, error) {
	if len(c.ScanPositions) == 0 {
		return trav, nil
	}
	scoped, ok := trav.(PositionScoped)
	if !ok {
		return nil, scan.NewFault(platform.CodeInvalidOperation,
			errors.New("collect: the traversal cannot limit the session to selected wheel positions"))
	}
	if err := scoped.SetScanPositions(c.ScanPositions); err != nil {
		return nil, scan.NewFault(platform.CodeInvalidOperation, err)
	}
	return trav, nil
}

// relayScope hands the traversal's observed-scope report (T5 §3) to the
// application's sink. It runs after a successful precheck and again after
// Collect, on the producer goroutine; the later report carries the sort
// and coverage facts the traversal established while running. The error is
// only actionable before collection: Prepare turns it into a storage fault.
func (c *Controller) relayScope(trav Traversal) error {
	if c.OnScopeObserved == nil {
		return nil
	}
	r, ok := trav.(ScopeReporter)
	if !ok {
		return nil
	}
	if scope := r.ObservedScope(); len(scope) > 0 {
		return c.OnScopeObserved(scope)
	}
	return nil
}

// Collect implements scan.Controller: the traversal runs the collection
// loop on the open session. The observed scope is relayed again after the
// traversal returns — including a stopped traversal — because the sort
// and coverage facts are only known once panels and positions have been
// observed; the deliverer overwrites the precheck report with this final
// one.
func (c *Controller) Collect(ctx context.Context, h *scan.ControllerHandle) error {
	c.mu.Lock()
	sess, trav := c.sess, c.trav
	c.mu.Unlock()
	if sess == nil || trav == nil {
		return errors.New("collect: collect called without a prepared session")
	}
	err := trav.Collect(ctx, sess, h)
	// The final report is best-effort: the traversal has ended and the
	// final checkpoint will persist the same observed scope. A save
	// failure is already visible through the record's save status.
	if relayErr := c.relayScope(trav); relayErr != nil {
		log.Printf("youkai: collect: final observed scope was not saved: %v", relayErr)
	}
	return err
}

// Release implements scan.Releaser: close the platform session exactly
// once, after the controller returned, and report its teardown.
func (c *Controller) Release() error {
	c.mu.Lock()
	if c.released {
		c.mu.Unlock()
		return nil
	}
	c.released = true
	sess := c.sess
	c.sess = nil
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	rep := sess.Close()
	log.Printf("youkai: collect: platform session closed: captureStopped=%v drained=%v released=%v hotkeyErr=%v dwell=%s err=%v",
		rep.CaptureStopped, rep.Drained, rep.Released, rep.HotkeyErr, rep.Dwell, rep.Err)
	return rep.Err
}

// portFault extracts a port fault from an error.
func portFault(err error) (*platform.Fault, bool) {
	var f *platform.Fault
	if errors.As(err, &f) {
		return f, true
	}
	return nil, false
}

// faultOrNil wraps a non-fault error as a plain fault-less problem
// holder; the timeout detail falls back to the error text.
func faultOrNil(err error) *platform.Fault {
	if f, ok := portFault(err); ok {
		return f
	}
	return &platform.Fault{Code: platform.CodeObservationFailed,
		Class: platform.ClassObservation, Message: err.Error(), At: time.Now()}
}

// timeoutDetail assembles the prepareTimeout message from what the wait
// observed last.
func timeoutDetail(problems []*platform.Fault, obsErr error) error {
	var parts []string
	if obsErr != nil {
		parts = append(parts, "last observation error: "+obsErr.Error())
	}
	for _, p := range problems {
		if p != nil {
			parts = append(parts, p.Code+": "+p.Message)
		}
	}
	if len(parts) == 0 {
		return errors.New("the target did not become ready within the preparation budget")
	}
	return fmt.Errorf("the target did not become ready within the preparation budget (%s)", joinParts(parts))
}

func joinParts(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "; "
		}
		out += p
	}
	return out
}

// terminalStageTwoFault reports the one stage-2 precheck fault that
// should replace the generic preparation timeout: occlusion or the frame
// content fallback when it is the only outstanding premise. The user can
// act on those causes directly, and the UI maps their parameters.
func terminalStageTwoFault(problems []*platform.Fault) *platform.Fault {
	if len(problems) != 1 || problems[0] == nil {
		return nil
	}
	switch problems[0].Code {
	case platform.CodeWindowOccluded, platform.CodeFrameContentBlank:
		return problems[0]
	default:
		return nil
	}
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// faultCause adapts a platform fault's message to the cause an outer scan
// fault wraps. The platform's Error already prefixes its code and
// scan.FaultError prefixes the code again, so wrapping the fault itself
// repeated the code in the trigger message. The message alone keeps the
// code once; class, code and parameters travel separately.
func faultCause(f *platform.Fault) error {
	if f == nil || f.Message == "" {
		return nil
	}
	return errors.New(f.Message)
}

// scanFault carries a platform fault's code and structured parameters
// through the kernel to the record and UI. The platform message stays a
// diagnostic; localization happens in the UI.
func scanFault(f *platform.Fault) error {
	if f == nil {
		return nil
	}
	return scan.NewFaultWithParams(f.Code, faultCause(f), f.Params)
}

// SetPositionSink binds display progress before the controller starts.
func (c *Controller) SetPositionSink(sink func(int)) { c.positionSink = sink }
