package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"strings"

	"github.com/LoTwT/youkai/internal/game/zzz/collect"
	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/record"
)

// TargetCandidate is one running game window the user can confirm as the
// scan target (P-01). It is the platform's candidate shape, re-exported so
// the window and the service share one vocabulary.
type TargetCandidate = platform.TargetCandidate

// TargetDiscoveryResult is one candidate enumeration pass, re-exported for
// the same reason: Candidates plus the count of game-class windows whose
// process could not be opened for lack of permission.
type TargetDiscoveryResult = platform.TargetDiscoveryResult

// Sentinel errors the window maps to user-facing Chinese text. The
// original error text stays in the diagnostic log.
var (
	// ErrTargetDiscoveryFailed: enumerating the game windows failed.
	ErrTargetDiscoveryFailed = errors.New("game window discovery failed")
	// ErrTargetGone: the confirmed window vanished or was replaced before
	// the session could lock it.
	ErrTargetGone = errors.New("the confirmed game window is gone or was replaced; check the target again")
	// ErrTargetNotConfirmed: a discovery source was asked to start without
	// a user-confirmed candidate.
	ErrTargetNotConfirmed = errors.New("the game window must be confirmed before starting")
)

// TargetDiscoverer is the optional capability of a ScanSource that can
// enumerate the game windows a user may confirm. Sources with a fixed
// target (macOS, the environment overrides, development fixtures) do not
// implement it.
type TargetDiscoverer interface {
	DiscoverTargets() (TargetDiscoveryResult, error)
}

// TargetScanSource is the optional capability of a ScanSource that starts
// one user-confirmed window. StartRequest.Target reaches it instead of
// NewScan, so a source that discovers targets never starts without the
// user's confirmation.
type TargetScanSource interface {
	NewScanForTarget(TargetCandidate) (ScanSpec, error)
}

// ScopedScanSource is the optional capability of a ScanSource that starts
// a partial rescan of selected wheel positions. The service proves the
// request against the source record first; the source must either apply the
// exact range to its spec or refuse. It must never fall back to a full
// warehouse scan.
type ScopedScanSource interface {
	NewScanForRescan(confirmed *TargetCandidate, scope RescanRequest) (ScanSpec, error)
}

// positionRelay only supplies ephemeral UI progress, never scan control.
type positionRelay interface{ SetPositionSink(func(int)) }

// scopeRelay is the controller capability that receives the traversal's
// observed-scope relay; collect.Controller implements it (see its
// ScopeReporter). The service wires the record deliverer's sink into it
// before the session starts, so the range the precheck actually
// observed reaches the session's record (T5 §3).
type scopeRelay interface {
	SetScopeSink(func(json.RawMessage) error)
}

// GameScanSource supplies scans that run against a real game window
// through the unified platform port. It serves two modes: the observe-only
// rehearsal (the session opens the platform, resolves and observes the
// target and holds until a stop — no input is dispatched and nothing is
// admitted) and the calibrated inventory traversal (the traversal seam
// carries collect.Inventory). The source itself changes nothing between
// modes except the scope label and the traversal factory. A source wired
// without a fixed target discovers the running game windows and starts
// only the candidate the user confirmed (P-01). A partial rescan uses the
// same target path and only narrows the declared and traversed positions.
type GameScanSource struct {
	// Port is the platform the sessions run on (platform.Host()).
	Port platform.Port
	// Target selects the game window. Empty means the user must confirm
	// one of the windows DiscoverTargets returns; the source then refuses
	// NewScan.
	Target platform.TargetSpec
	// Hotkey is the global stop hotkey the sessions register.
	Hotkey platform.HotkeySpec
	// Client is the record shell's client identity (one of record's
	// known clients).
	Client record.Client
	// Traversal builds each session's traversal; nil means the PR 4a
	// observe-only traversal.
	Traversal func() collect.Traversal
	// TraversalForClient builds each session's traversal from the measured
	// client area the platform precheck accepted (the Windows local
	// client, W2c). It takes precedence over Traversal.
	TraversalForClient func(image.Point) (collect.Traversal, error)
	// DisplayPolicy, when set, supplies the Windows local display policy for
	// readiness checks and session precheck instead of
	// collect.WindowsLocalDisplayPolicy.
	DisplayPolicy func() (platform.WindowDisplayPolicy, error)
	// Mode is the scope's mode label: "observeOnly" or "traverse". Empty
	// keeps the historical observe-only label.
	Mode string

	// stop is the application's idempotent stop entry, bound by
	// NewService so the registered hotkey reaches the same stop as the
	// stop button and the quit path.
	stop func()
}

var _ ScopedScanSource = (*GameScanSource)(nil)

// NewScan implements ScanSource: a fresh collect.Controller per start,
// described by the source's mode (observe-only or traverse). A source
// without a fixed target refuses here: the user must confirm one of the
// discovered windows first, even when only one is running (P-01).
func (g *GameScanSource) NewScan() (ScanSpec, error) {
	if g.RequiresTargetConfirmation() {
		return ScanSpec{}, fmt.Errorf("app: game scan source: %w", ErrTargetNotConfirmed)
	}
	return g.newScan(g.Target, nil)
}

// RequiresTargetConfirmation reports whether a start must carry a
// user-confirmed candidate. It is true for the installed Windows source,
// which is wired without a target and discovers the running client.
func (g *GameScanSource) RequiresTargetConfirmation() bool {
	return g.Target.BundleID == "" && g.Target.ExecutablePath == ""
}

// DiscoverTargets implements TargetDiscoverer through the platform port.
func (g *GameScanSource) DiscoverTargets() (TargetDiscoveryResult, error) {
	if g.Port == nil {
		return TargetDiscoveryResult{}, fmt.Errorf("app: game scan source: %w: no port", ErrTargetDiscoveryFailed)
	}
	discovery, ok := g.Port.(platform.TargetDiscovery)
	if !ok {
		return TargetDiscoveryResult{}, fmt.Errorf("app: game scan source: %w: the wired platform cannot discover target windows", ErrTargetDiscoveryFailed)
	}
	result, err := discovery.DiscoverTargets()
	if err != nil {
		return TargetDiscoveryResult{}, fmt.Errorf("app: game scan source: %w: %v", ErrTargetDiscoveryFailed, err)
	}
	return result, nil
}

// NewScanForTarget implements TargetScanSource: it re-enumerates the game
// windows and requires the confirmed window to still be present with the
// same process instance. A window that vanished or was replaced refuses the
// start instead of locking another window of the same executable. A source
// with a fixed target ignores the confirmed candidate and keeps its
// configured target.
func (g *GameScanSource) NewScanForTarget(confirmed TargetCandidate) (ScanSpec, error) {
	target, err := g.resolveTarget(&confirmed)
	if err != nil {
		return ScanSpec{}, err
	}
	return g.newScan(target, nil)
}

// NewScanForRescan implements ScopedScanSource: it resolves the same
// user-confirmed window as an ordinary start and declares the requested
// position subset in the session's scope. The traversal receives the same
// subset before its precheck; unsupported traversals fail instead of
// scanning the whole warehouse.
func (g *GameScanSource) NewScanForRescan(confirmed *TargetCandidate, scope RescanRequest) (ScanSpec, error) {
	if err := scope.Validate(); err != nil {
		return ScanSpec{}, fmt.Errorf("app: game scan source: %w", err)
	}
	if g.RequiresTargetConfirmation() && (confirmed == nil || confirmed.Handle == 0) {
		return ScanSpec{}, fmt.Errorf("app: game scan source: %w: the confirmed target has no window handle", ErrTargetNotConfirmed)
	}
	target, err := g.resolveTarget(confirmed)
	if err != nil {
		return ScanSpec{}, err
	}
	return g.newScan(target, &scope)
}

// resolveTarget applies the source's target policy: a configured target
// ignores the confirmed candidate, while a discovery source requires the
// confirmed window to still be the same process instance.
func (g *GameScanSource) resolveTarget(confirmed *TargetCandidate) (platform.TargetSpec, error) {
	if !g.RequiresTargetConfirmation() {
		return g.Target, nil
	}
	if confirmed == nil || confirmed.Handle == 0 {
		return platform.TargetSpec{}, errors.New("app: game scan source: the confirmed target has no window handle")
	}
	found, err := g.DiscoverTargets()
	if err != nil {
		return platform.TargetSpec{}, err
	}
	for _, c := range found.Candidates {
		if sameTargetInstance(c, *confirmed) {
			return platform.TargetSpec{
				ExecutablePath:       c.ExecutablePath,
				HandleHint:           c.Handle,
				PIDHint:              c.PID,
				ProcessStartedAtHint: c.ProcessStartedAt,
			}, nil
		}
	}
	return platform.TargetSpec{}, fmt.Errorf("app: game scan source: %w", ErrTargetGone)
}

// sameTargetInstance reports whether two candidates describe the same
// window of the same process instance. Paths compare case-insensitively
// like Windows compares them.
func sameTargetInstance(a, b TargetCandidate) bool {
	return a.Handle == b.Handle && a.PID == b.PID &&
		a.ProcessStartedAt.Equal(b.ProcessStartedAt) &&
		strings.EqualFold(a.ExecutablePath, b.ExecutablePath)
}

// newScan builds the accepted spec for one target. A partial rescan
// declares its position subset and source record in the scope and passes
// the subset to the traversal; a full scan keeps the historical scope
// shape unchanged.
func (g *GameScanSource) newScan(target platform.TargetSpec, rescan *RescanRequest) (ScanSpec, error) {
	if g.Port == nil {
		return ScanSpec{}, fmt.Errorf("app: game scan source: no port")
	}
	scopeDoc := struct {
		Kind      string `json:"kind"`
		Mode      string `json:"mode"`
		Positions []int  `json:"positions,omitempty"`
		RescanOf  string `json:"rescanOf,omitempty"`
	}{Kind: "zzzInventory", Mode: g.scopeMode()}
	var positions []int
	if rescan != nil {
		scopeDoc.Positions = append([]int(nil), rescan.Positions...)
		scopeDoc.RescanOf = rescan.SourceRecordID
		positions = append([]int(nil), rescan.Positions...)
		if g.TraversalForClient == nil && g.Traversal == nil {
			return ScanSpec{}, fmt.Errorf("app: game scan source: %w: no inventory traversal is wired", ErrRescanUnsupported)
		}
	}
	scope, err := json.Marshal(scopeDoc)
	if err != nil {
		return ScanSpec{}, fmt.Errorf("app: game scan source: marshal scope: %w", err)
	}
	return ScanSpec{
		Game:   "zzz",
		Entity: "driveDisc",
		Client: g.Client,
		Locale: "zh-CN",
		Scope:  scope,
		Controller: &collect.Controller{
			Port:               g.Port,
			Target:             target,
			Hotkey:             g.Hotkey,
			Traversal:          g.Traversal,
			TraversalForClient: g.TraversalForClient,
			DisplayPolicy:      g.DisplayPolicy,
			ScanPositions:      positions,
			Stop:               g.stop,
		},
	}, nil
}

// scopeMode is the declared scan mode: the configured one, or the
// historical observe-only label when the source was built without one.
func (g *GameScanSource) scopeMode() string {
	if g.Mode != "" {
		return g.Mode
	}
	return "observeOnly"
}

// bindStop receives the service's stop entry; NewService calls it on
// every source implementing this unexported hook. The bound stop is
// what the registered hotkey triggers, so a hotkey-driven stop walks
// the exact same idempotent entry as the UI's stop button — including
// the stopRequested path when the kernel has not committed yet.
func (g *GameScanSource) bindStop(stop func()) { g.stop = stop }
