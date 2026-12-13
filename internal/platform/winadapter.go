package platform

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"sync"
	"time"

	"github.com/LoTwT/youkai/internal/platform/windows"
)

// The Windows adapter of the unified port (PR 4a). It composes the
// windows base's pure logic — probe collection, target selection and
// identity locking, client geometry with DPI verification, the GDI
// capture choreography, the serial input actor, the hotkey manager —
// into the Port/Session contract, without build tags: the Win32
// implementations live behind the base's interfaces and this adapter
// runs (and is tested) on every platform.
//
// Windows specifics the adapter encodes:
//
//   - Every Frame and every Dispatch re-run ObserveTarget first: the
//     existing InputPrecheck does not re-measure geometry, and a moved
//     window would otherwise be clicked at stale coordinates.
//   - Each full Frame captures the client rect with GDI. The optional
//     regional methods use desktop duplication with a synchronous fallback.
//   - The stop hotkey's RegisterHotKey binds to the registering thread,
//     so registration and the message loop live on one locked thread
//     behind the StartLoop seam; the windows-only host wires the real
//     loop, tests a fake.
type WinNatives struct {
	Win   windows.WindowAPI
	Procs windows.ProcessAPI
	Geo   windows.GeometryAPI
	FG    windows.ForegroundAPI
	GDI   windows.GDI
	Send  windows.Sender
	// Optional factories for session-owned regional capture resources.
	NewRegionDIBCapture     func() *windows.DIBCapture
	NewDesktopRegionCapture func() windows.DesktopRegionCapture
	// Integrity reads mandatory integrity levels (D-1). Required.
	Integrity windows.IntegrityAPI
	// Fullscreen reports the shell's exclusive-fullscreen state. Required.
	Fullscreen windows.FullscreenAPI
	// HotkeyAPI backs the hotkey manager.
	HotkeyAPI windows.HotkeyAPI
	// StartLoop registers the stop hotkey on a thread that owns its
	// message loop and returns the loop's stopper. RegisterHotKey with a
	// NULL hwnd binds to the registering thread, so the real wiring
	// (host_windows.go) runs registration, the loop and the
	// unregistration on one locked OS thread; tests inject a fake of the
	// same shape.
	StartLoop func(mgr *windows.HotkeyManager) (WinHotkeyLoop, error)
	// HotkeyID is the RegisterHotKey id; zero means 1.
	HotkeyID int
}

// WinHotkeyLoop stops the hotkey's message loop; Stop unregisters the
// hotkey on the thread that registered it and waits for the thread.
type WinHotkeyLoop interface {
	Stop() error
}

// WinAdapter is the Windows Port. Zero-value tunables take the
// documented defaults.
type WinAdapter struct {
	natives WinNatives
	// WatchEvery is the watcher's observation interval.
	WatchEvery time.Duration // default 250 ms
	// Sleep backs the actor's hold and drag intervals; tests inject a
	// recorder.
	Sleep func(time.Duration)
	// Now supplies timestamps; tests inject a fake clock.
	Now func() time.Time
	// Log receives diagnostics; nil uses the standard logger.
	Log *log.Logger
	// discoveryLogKey remembers the last discovery warning so the
	// ten-second readiness re-check does not repeat the same line forever.
	logMu           sync.Mutex
	discoveryLogKey string
}

// NewWinAdapter validates the natives and returns the adapter.
func NewWinAdapter(n WinNatives) (*WinAdapter, error) {
	if n.Win == nil || n.Procs == nil || n.Geo == nil || n.FG == nil ||
		n.GDI == nil || n.Send == nil || n.Integrity == nil || n.Fullscreen == nil ||
		n.HotkeyAPI == nil || n.StartLoop == nil {
		return nil, errors.New("platform: windows adapter requires every native surface")
	}
	if n.HotkeyID == 0 {
		n.HotkeyID = 1
	}
	return &WinAdapter{
		natives:    n,
		WatchEvery: 250 * time.Millisecond,
		Sleep:      time.Sleep,
		Now:        time.Now,
	}, nil
}

func (a *WinAdapter) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *WinAdapter) sleep(d time.Duration) {
	if a.Sleep != nil {
		a.Sleep(d)
		return
	}
	time.Sleep(d)
}

func (a *WinAdapter) logf(format string, args ...any) {
	msg := fmt.Sprintf("platform windows: "+format, args...)
	if a.Log != nil {
		a.Log.Print(msg)
	} else {
		log.Print(msg)
	}
}

// Preflight implements Port: the process must be per-monitor-v2 DPI
// aware, or its screen coordinates are virtualized and the whole
// physical-pixel premise collapses. MyGo configures the awareness before
// creating windows; this check reports the process capability, it never
// changes it. A readable awareness that is not per-monitor-v2 carries the
// same dpiAwarenessMismatch code the readiness checklist reports for that
// condition, so a start refusal and the checklist agree; an unreadable
// awareness stays a missing capability (the fact cannot be claimed).
func (a *WinAdapter) Preflight() Preflight {
	self, err := a.natives.Geo.SelfDpiAwareness()
	check := CapabilityCheck{
		Name: "perMonitorV2DpiAwareness",
		OK:   err == nil && self == windows.DpiAwarenessPerMonitorV2,
		Err:  err,
	}
	if err == nil && self != windows.DpiAwarenessPerMonitorV2 {
		check.Code = CodeDpiAwarenessMismatch
	}
	return Preflight{Checks: []CapabilityCheck{check}}
}

var (
	_ Port             = (*WinAdapter)(nil)
	_ TargetDiscovery  = (*WinAdapter)(nil)
	_ ReadinessChecker = (*WinAdapter)(nil)
)

// DiscoverTargets implements TargetDiscovery: enumerate the visible
// top-level windows of the Windows local client by the process image name
// recorded in the 2026-11-02 field acceptance, with the client's window
// class as a screening hint when several windows remain. Window titles are
// never read. The user confirms exactly one candidate before a session
// starts (P-01). A denied game window is named through the process
// snapshot (no process handle needed): a denial while youkai is not
// elevated becomes the administrator hint, a denial while it is already
// elevated (or its own level is unknown) becomes the generic unreadable
// count, and windows of other executables are never counted.
func (a *WinAdapter) DiscoverTargets() (TargetDiscoveryResult, error) {
	selfLevel, selfErr := a.natives.Integrity.SelfIntegrity()
	selfKnown := selfErr == nil
	selfElevated := selfKnown && selfLevel >= windows.IntegrityHigh
	found, err := windows.DiscoverTargets(a.natives.Win, a.natives.Procs, windows.DiscoverySpec{
		ImageName:          windows.DefaultGameImageName,
		ClassNameHint:      windows.DefaultGameWindowClass,
		SelfElevated:       selfElevated,
		SelfElevationKnown: selfKnown,
	})
	if err != nil {
		return TargetDiscoveryResult{}, err
	}
	// The readiness page re-runs this every ten seconds. Log a warning
	// once per distinct state instead of once per pass, so an access-denied
	// game window cannot flood the diagnostic log.
	state := ""
	switch {
	case selfErr != nil && (found.AccessDeniedWindows > 0 || found.UnreadableGameWindows > 0):
		state = fmt.Sprintf("self=%v denied=%d unreadable=%d",
			selfErr, found.AccessDeniedWindows, found.UnreadableGameWindows)
	case selfErr != nil:
		state = fmt.Sprintf("self=%v", selfErr)
	case found.AccessDeniedWindows > 0 || found.UnreadableGameWindows > 0:
		state = fmt.Sprintf("denied=%d unreadable=%d self=%s",
			found.AccessDeniedWindows, found.UnreadableGameWindows,
			windows.IntegrityLabel(selfLevel, selfErr))
	}
	a.logMu.Lock()
	changed := state != a.discoveryLogKey
	a.discoveryLogKey = state
	a.logMu.Unlock()
	if changed && state != "" {
		if selfErr != nil {
			a.logf("discovery: youkai self integrity unreadable: %v", selfErr)
		}
		if found.AccessDeniedWindows > 0 || found.UnreadableGameWindows > 0 {
			a.logf("discovery: unreadable game windows: elevation-hint=%d generic=%d self=%s",
				found.AccessDeniedWindows, found.UnreadableGameWindows,
				windows.IntegrityLabel(selfLevel, selfErr))
		}
	}
	result := TargetDiscoveryResult{
		AccessDeniedWindows:   found.AccessDeniedWindows,
		UnreadableGameWindows: found.UnreadableGameWindows,
	}
	result.Candidates = make([]TargetCandidate, 0, len(found.Candidates))
	for _, c := range found.Candidates {
		result.Candidates = append(result.Candidates, TargetCandidate{
			Handle:           uintptr(c.HWND),
			PID:              uint32(c.PID),
			ExecutablePath:   c.ImagePath,
			ProcessStartedAt: c.ProcessStartedAt,
			ClassName:        c.ClassName,
		})
	}
	return result, nil
}

// Open implements Port. Sequence: stop hotkey on its message-loop
// thread, probe collection and target selection, identity lock, client
// measurement with DPI verification, a probe capture, the gated actor.
// Failures roll back in reverse.
func (a *WinAdapter) Open(ctx context.Context, cfg SessionConfig) (Session, error) {
	if err := cfg.validate(); err != nil {
		return nil, NewFault(CodeInvalidOperation, err.Error())
	}
	if cfg.Target.ExecutablePath == "" {
		return nil, NewFault(CodeInvalidOperation, "the windows target requires an executable path")
	}
	if cfg.Display == nil {
		return nil, NewFault(CodeInvalidOperation, "the windows session requires a display policy")
	}
	if err := cfg.Display.validate(); err != nil {
		return nil, NewFault(CodeInvalidOperation, err.Error())
	}
	vk, err := WindowsVK(cfg.Hotkey.Key)
	if err != nil {
		return nil, NewFault(CodeInvalidOperation, err.Error())
	}
	mgr, err := windows.NewHotkeyManager(a.natives.HotkeyAPI, a.natives.HotkeyID,
		WindowsHotkeyMods(cfg.Hotkey), vk, cfg.OnStop)
	if err != nil {
		return nil, NewFault(CodeHotkeyUnavailable, err.Error())
	}
	loop, err := a.natives.StartLoop(mgr)
	if err != nil {
		return nil, NewFault(CodeHotkeyUnavailable, err.Error())
	}
	stopHotkey := func() {
		if err := loop.Stop(); err != nil {
			a.logf("open rollback: stop hotkey loop: %v", err)
		}
	}

	probes, err := windows.CollectProbes(a.natives.Win, a.natives.Procs)
	if err != nil {
		stopHotkey()
		return nil, NewFault(CodeObservationFailed, "window enumeration failed: "+err.Error())
	}
	spec := windows.TargetSpec{
		ExecutablePath:       cfg.Target.ExecutablePath,
		HWNDHint:             windows.HWND(cfg.Target.HandleHint),
		PIDHint:              windows.ProcessID(cfg.Target.PIDHint),
		ProcessStartedAtHint: cfg.Target.ProcessStartedAtHint,
		ClassNameHint:        cfg.Target.ClassNameHint,
		RequireVisible:       true,
	}
	probe, err := windows.SelectTarget(probes, spec)
	if err != nil {
		stopHotkey()
		var sel *windows.SelectionError
		if errors.As(err, &sel) {
			switch sel.Kind {
			case windows.SelectionNoWindow:
				return nil, NewFault(CodeTargetNotFound,
					fmt.Sprintf("no top-level window of %q; the game must be running", sel.Executable))
			case windows.SelectionHintGone:
				return nil, NewFault(CodeTargetNotFound,
					fmt.Sprintf("the confirmed window of %q is gone or was replaced; check the target again", sel.Executable))
			case windows.SelectionNotReady:
				return nil, NewFault(CodeTargetHidden,
					fmt.Sprintf("the target window of %q is %s; make it visible and retry", sel.Executable, sel.HintDetail))
			case windows.SelectionAmbiguous:
				a.logf("target resolution: %d candidate windows of %s:", len(sel.Candidates), sel.Executable)
				for _, c := range sel.Candidates {
					// The title is user data and never reaches the log
					// (T2 §3.2).
					a.logf("  hwnd %d class %q visible=%v minimized=%v",
						c.HWND, c.ClassName, c.Visible, c.Minimized)
				}
				return nil, NewFault(CodeTargetAmbiguous,
					fmt.Sprintf("%d windows of %q remain candidates; hints must disambiguate the launcher, login and same-name windows", len(sel.Candidates), sel.Executable))
			}
		}
		return nil, NewFault(CodeObservationFailed, err.Error())
	}
	locked := windows.LockIdentity(probe)

	s := &winSession{
		adapter:   a,
		cfg:       cfg,
		locked:    locked,
		tracker:   &windows.GeometryTracker{},
		hotkey:    mgr,
		loop:      loop,
		watchStop: make(chan struct{}),
		watchDone: make(chan struct{}),
		reported:  make(map[string]bool),
		targetInfo: TargetInfo{
			HWND:           uintptr(locked.HWND),
			ExecutablePath: locked.ImagePath,
			ClassName:      locked.ClassName,
		},
	}
	s.precheck = windows.InputPrecheck(a.natives.Win, a.natives.FG, s.tracker, locked)

	// The first observation verifies identity, window state and client
	// geometry before Open can probe the capture path.
	obs := s.observe()
	if f := obs.blockingFault(); f != nil {
		stopHotkey()
		return nil, f
	}
	if !obs.obs.Matched {
		stopHotkey()
		return nil, NewFault(CodeTargetLost, "the freshly locked target failed its first re-verification")
	}
	geo := obs.obs.Geometry
	if f := displayFault(geo, cfg.Display); f != nil {
		stopHotkey()
		return nil, f
	}
	// D-1: the scanner must be at least as privileged as the game. UIPI
	// silently drops SendInput events otherwise, while the call still
	// reports success.
	targetLevel, selfLevel, targetErr, selfErr, integrityFault := windows.IntegrityPair(a.natives.Integrity, locked.PID)
	a.logf("integrity: target=%s self=%s", windows.IntegrityLabel(targetLevel, targetErr), windows.IntegrityLabel(selfLevel, selfErr))
	if integrityFault != nil {
		stopHotkey()
		return nil, mapWinFault(integrityFault)
	}
	// The probe capture proves the GDI path works on this target before
	// the session starts.
	capture, fault := windows.CaptureFrame(a.natives.GDI, geo, "open-probe")
	if fault != nil {
		stopHotkey()
		return nil, mapWinFault(fault)
	}
	s.frameSeq++
	s.imageW = capture.Image.Width
	s.imageH = capture.Image.Height
	if a.natives.NewRegionDIBCapture != nil {
		s.regionDIB = a.natives.NewRegionDIBCapture()
	}
	if a.natives.NewDesktopRegionCapture != nil {
		s.desktopRegions = a.natives.NewDesktopRegionCapture()
	}

	actor := windows.NewInputActor(a.natives.Send, s.precheck)
	actor.SetSleep(a.sleep)
	actor.SetInputGate(func() bool { return !s.isClosed() && cfg.Gate.InputPermitted() })
	actor.SetStepPrecheck(s.checkStepPremises)
	s.actor = actor
	return s, nil
}

// winObservation holds the Windows observation and its native fault.
type winObservation struct {
	obs   windows.TargetObservation
	fault *windows.PlatformFault
}

func (o winObservation) blockingFault() *Fault {
	if o.fault != nil {
		return mapWinFault(o.fault)
	}
	if o.obs.Minimized {
		return winMinimizedFault(o.obs.ObservedAt)
	}
	return nil
}

func winMinimizedFault(at time.Time) *Fault {
	return &Fault{Code: CodeTargetHidden, Class: ClassPremise, Message: "the target window is minimized", At: at}
}

// mapWinFault translates the windows base's fault codes into the port's
// vocabulary: identity loss is targetLost; an untrustworthy measurement
// voids the geometry (geometryInvalid); capture failure stops capture.
// The three DPI codes pass through unchanged: the preparation checklist
// needs the distinct cause (youkai's own DPI awareness vs. a virtualized
// target vs. an unreadable fact), and the UI's fault table already maps
// them.
func mapWinFault(f *windows.PlatformFault) *Fault {
	withParams := func(code string, class FaultClass, message string) *Fault {
		return &Fault{Code: code, Class: class, Message: message, Params: copyParams(f.Params), At: f.At}
	}
	switch f.Code {
	case windows.CodeTargetLost:
		return withParams(CodeTargetLost, ClassBroken, f.Message+rawSuffix(f))
	case windows.CodeDpiAwarenessMismatch:
		return withParams(CodeDpiAwarenessMismatch, ClassSetup, f.Message+rawSuffix(f))
	case windows.CodeDpiVirtualized:
		return withParams(CodeDpiVirtualized, ClassSetup, f.Message+rawSuffix(f))
	case windows.CodeDpiCheckUnavailable:
		return withParams(CodeDpiCheckUnavailable, ClassSetup, f.Message+rawSuffix(f))
	case windows.CodeIntegrityMismatch:
		return withParams(CodeIntegrityMismatch, ClassSetup, f.Message+rawSuffix(f))
	case windows.CodeIntegrityUnverifiable:
		return withParams(CodeIntegrityUnverifiable, ClassSetup, f.Message+rawSuffix(f))
	case windows.CodeExclusiveFullscreen:
		return withParams(CodeExclusiveFullscreen, ClassSetup, f.Message+rawSuffix(f))
	case windows.CodeFrameContentBlank:
		return withParams(CodeFrameContentBlank, ClassPremise, f.Message+rawSuffix(f))
	default:
		// CodeGeometryUnavailable and CodeCaptureFailed: the geometry or
		// capture path cannot be trusted.
		code := CodeGeometryInvalid
		if f.Code == windows.CodeCaptureFailed {
			code = CodeCaptureStopped
		}
		return withParams(code, ClassBroken, f.Message+rawSuffix(f))
	}
}

func rawSuffix(f *windows.PlatformFault) string {
	if f.RawErr == "" {
		return ""
	}
	return ": " + f.RawErr
}

// winSession is one Windows session of the port.
type winSession struct {
	adapter    *WinAdapter
	cfg        SessionConfig
	locked     windows.WindowIdentity
	tracker    *windows.GeometryTracker
	precheck   windows.PrecheckFunc
	actor      *windows.InputActor
	hotkey     *windows.HotkeyManager
	loop       WinHotkeyLoop
	targetInfo TargetInfo

	regionDIB      *windows.DIBCapture
	desktopRegions windows.DesktopRegionCapture

	mu           sync.Mutex
	closed       bool
	report       *CloseReport
	baselined    bool
	baseline     windows.GeometryVersion
	clientArea   image.Point
	watchStarted bool
	watchStop    chan struct{}
	watchDone    chan struct{}
	reported     map[string]bool
	frameSeq     uint64
	imageW       int
	imageH       int
	// fullscreenUnknownLogged keeps the shell-state diagnostic from
	// repeating on every preparation observation.
	fullscreenUnknownLogged bool
	// foreignForeground is the last non-target foreground window logged;
	// foreignForegroundLogged says it is still current, so polling a held
	// foreground writes one line per change.
	foreignForeground       windows.HWND
	foreignForegroundLogged bool
}

var (
	_ Session                    = (*winSession)(nil)
	_ Activator                  = (*winSession)(nil)
	_ RegionFramer               = (*winSession)(nil)
	_ SparseRegionFramer         = (*winSession)(nil)
	_ BufferedSparseRegionFramer = (*winSession)(nil)
)

// ClientAreaReporter implements the optional measured-client-area
// capability (W2c): the Windows local client's display profile is selected
// from the client area the precheck accepted, not from a value read before
// the session opened.
var _ ClientAreaReporter = (*winSession)(nil)

func (s *winSession) Target() TargetInfo { return s.targetInfo }

// Activate implements Activator: a user-started scan asks the system to
// foreground the locked HWND once. SetForegroundWindow's rules depend on
// the caller being the foreground process (true when the user clicked
// Start in Youkai) or having recently received the foreground; an
// autostarted process may not qualify, so a refusal is an expected result
// and the collector falls back to the readiness wait. The observed
// foreground is polled briefly because an accepted switch lands
// asynchronously. The preparation precheck refuses a minimized target, so
// activation does not restore it with ShowWindow(SW_RESTORE).
func (s *winSession) Activate() error {
	hwnd := s.locked.HWND
	s.adapter.logf("activate: requesting foreground for target hwnd %d", hwnd)
	waited, err := windows.ActivateTarget(s.adapter.natives.FG, hwnd, windows.ForegroundSettle{
		Sleep: s.adapter.sleep,
		Now:   s.adapter.now,
	})
	if err != nil {
		s.adapter.logf("activate: %v; waiting for the user to focus the game", err)
		return err
	}
	s.adapter.logf("activate: target hwnd %d accepted after %d ms; waiting for readiness", hwnd, waited.Milliseconds())
	return nil
}

// observe runs one ObserveTarget pass and maps its premises.
func (s *winSession) observe() winObservation {
	obs := windows.ObserveTarget(s.adapter.natives.Win, s.adapter.natives.Procs,
		s.adapter.natives.Geo, s.adapter.natives.FG, s.locked, s.tracker, s.adapter.now())
	if obs.Matched {
		s.logForeignForeground(obs.ForegroundHWND)
	}
	if obs.Fault != nil {
		return winObservation{obs: obs, fault: obs.Fault}
	}
	return winObservation{obs: obs}
}

// logForeignForeground names the window holding the foreground when it is
// not the target, once per change. The focusLost fault only says that some
// other window won, which cannot tell a user action from another program
// taking the foreground. It logs the window class and the executable file
// name: the caption of an external window is user data and a full path can
// contain the user name, so neither is read. ImageName needs no handle to
// the other process, so an elevated or protected window is still named.
func (s *winSession) logForeignForeground(foreground windows.HWND) {
	s.mu.Lock()
	if foreground == s.locked.HWND {
		s.foreignForegroundLogged = false
		s.mu.Unlock()
		return
	}
	if s.foreignForegroundLogged && s.foreignForeground == foreground {
		s.mu.Unlock()
		return
	}
	s.foreignForeground = foreground
	s.foreignForegroundLogged = true
	s.mu.Unlock()

	if foreground == 0 {
		s.adapter.logf("foreground: no window holds the foreground; target hwnd %d", s.locked.HWND)
		return
	}
	className, processName := "", ""
	if c, err := s.adapter.natives.Win.ClassName(foreground); err == nil {
		className = c
	}
	if pid, err := s.adapter.natives.Win.ThreadProcessID(foreground); err == nil && pid != 0 {
		if name, err := s.adapter.natives.Procs.ImageName(pid); err == nil {
			processName = name
		}
	}
	s.adapter.logf("foreground: hwnd %d class %q process %q holds the foreground; target hwnd %d",
		foreground, className, processName, s.locked.HWND)
}

// Observe implements Session.
func (s *winSession) Observe() (Observation, error) {
	now := s.adapter.now()
	o := s.observe()
	var problems []*Fault
	if f := o.blockingFault(); f != nil {
		problems = append(problems, f)
	} else {
		if !o.obs.Matched {
			problems = append(problems, &Fault{Code: CodeTargetLost, Class: ClassBroken,
				Message: "the locked target no longer matches its identity", At: now})
		}
		if !o.obs.Foreground {
			problems = append(problems, &Fault{Code: CodeFocusLost, Class: ClassPremise,
				Message: "another window is the actual foreground window", At: now})
		}
		if !o.obs.Visible {
			problems = append(problems, &Fault{Code: CodeTargetHidden, Class: ClassPremise,
				Message: "the target window is not visible", At: now})
		}
		if s.baselineLocked() && o.obs.GeometryChanged {
			problems = append(problems, &Fault{Code: CodeGeometryChanged, Class: ClassBroken,
				Message: fmt.Sprintf("the client geometry changed after the baseline (version %d)", o.obs.Geometry.Version), At: now})
		}
		if !s.baselineLocked() {
			problems = append(problems, s.preBaselineProblems(o.obs, now)...)
		}
	}
	return Observation{
		At:       now,
		Ready:    len(problems) == 0,
		Problems: problems,
		Geometry: GeometryVersion(o.obs.Geometry.Version),
	}, nil
}

func (s *winSession) baselineLocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baselined
}

// checkFrameContent captures one frame after the target is foreground and
// applies the non-black edge fallback. A blank capture is a premise the
// preparation loop can retry (the user may still be switching focus or
// the window may be repainting); the controller's budget bounds it.
func (s *winSession) checkFrameContent(geo windows.ClientGeometry, probes WindowProbes) *Fault {
	capture, fault := windows.CaptureFrame(s.adapter.natives.GDI, geo, "precheck-content")
	if fault != nil {
		return mapWinFault(fault)
	}
	return frameContentFault(capture.Image, probes)
}

// preBaselineProblems applies the precheck that stays in force until the
// baseline is locked. Stage-1 policy facts (tier, work-area containment)
// are re-applied because the user can resize or move the window while
// preparing. Stage-2 facts are only checked once the target is actually
// foreground: occlusion samples and the exclusive-fullscreen verdict.
func (s *winSession) preBaselineProblems(obs windows.TargetObservation, now time.Time) []*Fault {
	var problems []*Fault
	geo := obs.Geometry
	if geo.Client.Empty() {
		return nil
	}
	if f := displayFault(geo, s.cfg.Display); f != nil {
		problems = append(problems, f)
		return problems
	}
	if !obs.Foreground || !obs.Visible {
		return problems
	}
	probes, ok := s.cfg.Display.probesFor(image.Pt(geo.Client.Dx(), geo.Client.Dy()))
	if !ok {
		// displayFault already accepted this tier, so a missing probe
		// table is a policy wiring fault, not a user condition.
		problems = append(problems, NewFault(CodeInvalidOperation,
			"the display policy accepted the client tier but has no probes for it").at(now))
		return problems
	}
	if f := occlusionFault(s.adapter.natives.FG, s.adapter.natives.Win, s.adapter.natives.Procs, geo, s.locked.HWND, probes); f != nil {
		problems = append(problems, f)
	}
	state, err := s.adapter.natives.Fullscreen.FullscreenState()
	if err == nil && state == windows.FullscreenUnknown {
		s.logFullscreenUnknownOnce()
	}
	if err != nil {
		s.logFullscreenUnknownOnce()
	}
	if f := exclusiveFullscreenFault(state, err); f != nil {
		problems = append(problems, f)
	}
	return problems
}

func (s *winSession) logFullscreenUnknownOnce() {
	s.mu.Lock()
	already := s.fullscreenUnknownLogged
	s.fullscreenUnknownLogged = true
	s.mu.Unlock()
	if !already {
		s.adapter.logf("exclusive fullscreen unknown: SHQueryUserNotificationState did not answer; the frame-content fallback remains")
	}
}

// LockBaseline implements Session.
func (s *winSession) LockBaseline() (GeometryVersion, error) {
	obs, err := s.Observe()
	if err != nil {
		return 0, err
	}
	if !obs.Ready {
		return 0, mostSevere(obs.Problems)
	}
	if obs.Geometry == 0 {
		return 0, &Fault{Code: CodeGeometryInvalid, Class: ClassBroken,
			Message: "no verified client geometry; the baseline cannot freeze", At: s.adapter.now()}
	}
	geo, ok := s.tracker.Current()
	if !ok {
		return 0, &Fault{Code: CodeGeometryInvalid, Class: ClassBroken,
			Message: "no measured client geometry; the baseline cannot freeze", At: s.adapter.now()}
	}
	probes, ok := s.cfg.Display.probesFor(image.Pt(geo.Client.Dx(), geo.Client.Dy()))
	if !ok {
		// The observed geometry is an accepted tier (Observe checked), but
		// the probe table is keyed by that tier's exact size.
		return 0, &Fault{Code: CodeInvalidOperation, Class: ClassSetup,
			Message: "the display policy has no probes for the accepted client tier", At: s.adapter.now()}
	}
	if f := s.checkFrameContent(geo, probes); f != nil {
		return 0, f
	}
	// Re-observe after the capture: CaptureFrame does not update the
	// tracker, so comparing tracker.Current would be a no-op. A window
	// that moved, lost focus or was covered during the capture must not
	// freeze a baseline under the old premises.
	after, err := s.Observe()
	if err != nil {
		return 0, err
	}
	if !after.Ready {
		return 0, mostSevere(after.Problems)
	}
	if after.Geometry != GeometryVersion(geo.Version) {
		return 0, &Fault{Code: CodeStaleGeometry, Class: ClassPremise,
			Message: "the client geometry changed while the precheck frame was captured", At: s.adapter.now()}
	}
	s.mu.Lock()
	s.baselined = true
	s.baseline = windows.GeometryVersion(obs.Geometry)
	s.clientArea = image.Pt(geo.Client.Dx(), geo.Client.Dy())
	s.mu.Unlock()
	s.actor.Permit()
	s.startWatcher()
	return obs.Geometry, nil
}

// ClientArea implements ClientAreaReporter: the exact client area the
// accepted baseline froze. It refuses before LockBaseline succeeded, so a
// caller cannot select a display profile from an unverified measurement.
func (s *winSession) ClientArea() (image.Point, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.baselined || s.clientArea == (image.Point{}) {
		return image.Point{}, errors.New("the windows session has no locked client area; the precheck must accept the geometry first")
	}
	return s.clientArea, nil
}

func (s *winSession) startWatcher() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watchStarted || s.closed {
		return
	}
	s.watchStarted = true
	go s.watch()
}

// watch is the port's observation thread; each fault code is reported at
// most once and nothing is reported after Close.
func (s *winSession) watch() {
	defer close(s.watchDone)
	interval := s.adapter.WatchEvery
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.watchStop:
			return
		case <-ticker.C:
		}
		if s.isClosed() {
			return
		}
		obs, err := s.Observe()
		if err != nil {
			continue // unreachable today: observe never errors
		}
		for _, p := range obs.Problems {
			s.reportOnce(p)
		}
	}
}

func (s *winSession) reportOnce(f *Fault) {
	if f == nil {
		return
	}
	s.mu.Lock()
	if s.closed || s.reported[f.Code] {
		s.mu.Unlock()
		return
	}
	s.reported[f.Code] = true
	onFault := s.cfg.OnFault
	s.mu.Unlock()
	if onFault != nil {
		onFault(f)
	}
}

func (s *winSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *winSession) captureGeometry(ctx context.Context, req FrameRequest) (windows.ClientGeometry, error) {
	var empty windows.ClientGeometry
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if s.isClosed() {
		return empty, &Fault{Code: CodeCaptureStopped, Class: ClassBroken,
			Message: "the session is closed", At: s.adapter.now()}
	}
	if d := time.Until(req.After); d > 0 {
		select {
		case <-ctx.Done():
			return empty, ctx.Err()
		case <-time.After(d):
		}
	}
	o := s.observe()
	if f := o.blockingFault(); f != nil {
		return empty, f
	}
	if s.baselineLocked() && o.obs.GeometryChanged {
		return empty, &Fault{Code: CodeGeometryChanged, Class: ClassBroken,
			Message: "the client geometry changed after the baseline; the frame cannot be captured under the old coordinates", At: s.adapter.now()}
	}
	return o.obs.Geometry, nil
}

// Frame takes a fresh GDI capture of the re-measured client region.
func (s *winSession) Frame(ctx context.Context, req FrameRequest) (Frame, error) {
	geo, err := s.captureGeometry(ctx, req)
	if err != nil {
		return Frame{}, err
	}
	s.mu.Lock()
	s.frameSeq++
	seq := s.frameSeq
	s.mu.Unlock()
	capture, fault := windows.CaptureFrame(s.adapter.natives.GDI, geo, fmt.Sprintf("frame-%d", seq))
	if fault != nil {
		return Frame{}, mapWinFault(fault)
	}
	s.mu.Lock()
	s.imageW = capture.Image.Width
	s.imageH = capture.Image.Height
	s.mu.Unlock()
	// The capture path allocates fresh pixels per capture; the RGBA image
	// wraps them and the frame owns them.
	img := &image.RGBA{
		Pix:    capture.Image.Pixels,
		Stride: capture.Image.Stride,
		Rect:   image.Rect(0, 0, capture.Image.Width, capture.Image.Height),
	}
	return Frame{
		ID:                    seq,
		Geometry:              GeometryVersion(capture.GeometryVersion),
		Image:                 img,
		Content:               image.Rect(0, 0, capture.Image.Width, capture.Image.Height),
		ArrivedAt:             capture.CompletedAt,
		NativeCaptureDuration: capture.CompletedAt.Sub(capture.RequestedAt),
	}, nil
}

func (s *winSession) FrameRegion(ctx context.Context, req FrameRequest, region image.Rectangle) (Frame, error) {
	return s.FrameRegions(ctx, req, []image.Rectangle{region})
}

func (s *winSession) FrameRegions(ctx context.Context, req FrameRequest, regions []image.Rectangle) (Frame, error) {
	f, _, err := s.frameRegions(ctx, req, regions, nil, false)
	return f, err
}

func (s *winSession) FrameRegionsInto(ctx context.Context, req FrameRequest, regions []image.Rectangle, buf []byte) (Frame, []byte, error) {
	return s.frameRegions(ctx, req, regions, buf, true)
}

func (s *winSession) frameRegions(ctx context.Context, req FrameRequest, regions []image.Rectangle, buf []byte, useBuf bool) (Frame, []byte, error) {
	geo, err := s.captureGeometry(ctx, req)
	if err != nil {
		return Frame{}, buf, err
	}
	client := image.Rect(0, 0, geo.Client.Dx(), geo.Client.Dy())
	var bounds image.Rectangle
	for _, r := range regions {
		if r.Empty() || !r.In(client) {
			return Frame{}, buf, &Fault{Code: CodeGeometryInvalid, Class: ClassBroken,
				Message: "capture region is empty or extends outside the client", At: s.adapter.now()}
		}
		bounds = bounds.Union(r)
	}
	if bounds.Empty() {
		return Frame{}, buf, &Fault{Code: CodeGeometryInvalid, Class: ClassBroken,
			Message: "regional capture requires at least one region", At: s.adapter.now()}
	}
	origin := geo.Client.Min
	toScreen := func(r image.Rectangle) windows.PixelRect {
		return windows.PixelRect{
			Min: windows.PixelPoint{X: origin.X + r.Min.X, Y: origin.Y + r.Min.Y},
			Max: windows.PixelPoint{X: origin.X + r.Max.X, Y: origin.Y + r.Max.Y},
		}
	}
	geo.Client = toScreen(bounds)
	f := Frame{Geometry: GeometryVersion(geo.Version), Content: client}
	var pixels *windows.CapturedImage
	if s.desktopRegions != nil {
		tiles := make([]windows.PixelRect, len(regions))
		for i, r := range regions {
			tiles[i] = toScreen(r)
		}
		var result windows.RegionCaptureResult
		var err error
		if useBuf {
			if buffered, ok := s.desktopRegions.(windows.BufferedDesktopRegionCapture); ok {
				needBytes := bounds.Dx() * bounds.Dy() * 4
				if cap(buf) < needBytes {
					buf = make([]byte, needBytes)
				} else {
					buf = buf[:needBytes]
				}
				result, err = buffered.CaptureRegionsInto(ctx, geo, tiles, req.After, buf)
			} else {
				result, err = s.desktopRegions.CaptureRegions(ctx, geo, tiles, req.After)
			}
		} else {
			result, err = s.desktopRegions.CaptureRegions(ctx, geo, tiles, req.After)
		}
		f.NativeCaptureDuration = result.Meta.CompletedAt.Sub(result.Meta.RequestedAt)
		switch {
		case err == nil:
			pixels = result.Image
			f.ArrivedAt = result.Meta.CompletedAt
			f.CaptureBackend = "dxgi"
			if len(regions) > 1 {
				f.Coverage = &FrameCoverage{Regions: append([]image.Rectangle(nil), regions...)}
			}
		case ctx.Err() != nil:
			return Frame{}, buf, ctx.Err()
		case errors.Is(err, windows.ErrDesktopFrameIdle), errors.Is(err, windows.ErrDesktopUnavailable):
			f.CaptureFallback = true
		default:
			return Frame{}, buf, mapWinFault(windows.NewFault(windows.CodeCaptureFailed, "DXGI regional capture failed", err,
				windows.PhaseCapture, s.adapter.now(), geo.Version))
		}
	}
	if pixels == nil {
		var capture windows.ImageObservation
		var fault *windows.PlatformFault
		if s.regionDIB != nil {
			capture, fault = s.regionDIB.CaptureFrame(geo, "")
			f.CaptureBackend = "gdi-dib"
		} else {
			capture, fault = windows.CaptureFrame(s.adapter.natives.GDI, geo, "")
			f.CaptureBackend = "gdi"
		}
		if fault != nil {
			return Frame{}, buf, mapWinFault(fault)
		}
		pixels = capture.Image
		f.ArrivedAt = capture.CompletedAt
		f.NativeCaptureDuration += capture.CompletedAt.Sub(capture.RequestedAt)
	}
	if err := ctx.Err(); err != nil {
		return Frame{}, buf, err
	}
	f.Image = &image.RGBA{Pix: pixels.Pixels, Stride: pixels.Stride, Rect: bounds}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Frame{}, buf, &Fault{Code: CodeCaptureStopped, Class: ClassBroken,
			Message: "the session is closed", At: s.adapter.now()}
	}
	s.frameSeq++
	f.ID = s.frameSeq
	return f, buf, nil
}

// Dispatch implements Session: observe (re-measure), precheck, gate,
// act. A drag's first batch is gated like its interpolated steps: inside
// the actor's serial section the live premises are re-verified at the
// actual start point (fresh measurement) and the gate is checked again
// after that check before any event is inserted. Other operations keep
// the entry precheck contract.
func (s *winSession) Dispatch(op InputOp) InputResult {
	started := s.adapter.now()
	deny := func(f *Fault) InputResult {
		return InputResult{Status: InputNotDispatched, Denial: f, StartedAt: started, FinishedAt: s.adapter.now()}
	}
	if s.isClosed() {
		return deny(&Fault{Code: CodeCaptureStopped, Class: ClassBroken, Message: "the session is closed", At: started})
	}

	// 1. Re-measure: the precheck alone would click stale coordinates
	// after a window move.
	o := s.observe()
	if f := o.blockingFault(); f != nil {
		return deny(f)
	}
	if s.baselineLocked() && o.obs.GeometryChanged {
		return deny(&Fault{Code: CodeStaleGeometry, Class: ClassPremise,
			Message: fmt.Sprintf("the client geometry changed after the baseline (version %d); re-derive the coordinates", o.obs.Geometry.Version), At: started})
	}
	geo := o.obs.Geometry
	if !s.baselineLocked() || op.Geometry != GeometryVersion(geo.Version) {
		return deny(&Fault{Code: CodeStaleGeometry, Class: ClassPremise,
			Message: fmt.Sprintf("the request's geometry version %d is not the current %d", op.Geometry, geo.Version), At: started})
	}

	// 2. Image pixels → screen pixels through the measured geometry.
	s.mu.Lock()
	imageW, imageH := s.imageW, s.imageH
	s.mu.Unlock()
	if imageW == 0 || imageH == 0 {
		return deny(&Fault{Code: CodePositionOutside, Class: ClassPremise,
			Message: "no frame captured yet; input coordinates cannot be mapped", At: started})
	}
	at, err := windows.ImagePointToScreen(geo, imageW, imageH, windows.PixelPoint{X: op.At.X, Y: op.At.Y})
	if err != nil {
		return deny(&Fault{Code: CodePositionOutside, Class: ClassPremise, Message: err.Error(), At: started})
	}

	var wop windows.InputOp
	switch op.Kind {
	case InputClick:
		wop = windows.InputOp{Kind: windows.OpClick, Point: at, Button: windows.MouseButtonLeft, Hold: op.Hold}
	case InputKeyPress:
		vk, err := WindowsVK(op.Key)
		if err != nil {
			return deny(&Fault{Code: CodeInvalidOperation, Class: ClassPremise, Message: err.Error(), At: started})
		}
		wop = windows.InputOp{Kind: windows.OpKeyPress, Key: vk}
	case InputDrag:
		to, err := windows.ImagePointToScreen(geo, imageW, imageH, windows.PixelPoint{X: op.To.X, Y: op.To.Y})
		if err != nil {
			return deny(&Fault{Code: CodePositionOutside, Class: ClassPremise, Message: err.Error(), At: started})
		}
		wop = windows.InputOp{Kind: windows.OpDrag, Point: at, To: to, Button: windows.MouseButtonLeft,
			Steps: op.Steps, Duration: op.Duration}
	case InputScroll:
		wop = windows.InputOp{Kind: windows.OpScroll, Point: at, WheelSteps: op.WheelSteps}
	default:
		return deny(&Fault{Code: CodeInvalidOperation, Class: ClassPremise,
			Message: fmt.Sprintf("unknown input kind %q", op.Kind), At: started})
	}
	wreq := windows.InputRequest{
		GeometryVersion: windows.GeometryVersion(op.Geometry),
		FrameRef:        fmt.Sprintf("frame-%d", op.FrameID),
		Op:              wop,
	}

	// 3. Precheck, then the kernel's gate (the design order for the
	// Windows side); the actor re-runs the precheck inside its serial
	// section.
	if err := s.precheck(wreq); err != nil {
		return deny(precheckFault(err, started))
	}
	if !s.cfg.Gate.InputPermitted() {
		return deny(&Fault{Code: CodePermitClosed, Class: ClassPremise,
			Message: "the kernel's input permission is closed", At: started})
	}
	// A drag's destination needs its own client-membership and hit test:
	// the precheck only checks the op's primary point.
	if op.Kind == InputDrag {
		if !geo.Client.Contains(wop.To) {
			return deny(&Fault{Code: CodePositionOutside, Class: ClassPremise,
				Message: fmt.Sprintf("the drag destination %v lies outside the client rect %v", wop.To, geo.Client), At: started})
		}
		if hit := s.adapter.natives.FG.HitWindow(wop.To); hit == 0 || s.adapter.natives.FG.RootOf(hit) != s.locked.HWND {
			return deny(&Fault{Code: CodePositionOutside, Class: ClassPremise,
				Message: fmt.Sprintf("the drag destination %v is covered or unresolvable", wop.To), At: started})
		}
	}

	res := s.actor.Dispatch(wreq)
	return mapWinResult(res, started, s.adapter.now())
}

// checkStepPremises re-verifies the live premises at the exact screen
// point of a wheel or the next interpolated drag move. The shared InputPrecheck
// reads the tracked geometry and hit-tests the request's press point;
// during a multi-batch drag both are stale — the watcher may not tick
// between steps, and the point actually inserted changes every step.
// ObserveTarget re-measures the client area here, so a 1 px move bumps the
// geometry version even when the watcher has not run, and the hit test
// covers the point about to receive motion.
func (s *winSession) checkStepPremises(req windows.InputRequest, at windows.PixelPoint) error {
	obs := s.observe()
	if obs.fault != nil {
		return obs.fault
	}
	if !obs.obs.Matched {
		return &windows.PrecheckError{Code: windows.PrecheckTargetGone,
			Detail: "the locked target no longer matches its identity"}
	}
	if obs.obs.Minimized {
		return &windows.PrecheckError{Code: windows.PrecheckMinimized, Detail: "target window is minimized"}
	}
	if !obs.obs.Foreground {
		return &windows.PrecheckError{Code: windows.PrecheckFocusLost,
			Detail: fmt.Sprintf("foreground window is %d, target is %d", obs.obs.ForegroundHWND, s.locked.HWND)}
	}
	geo := obs.obs.Geometry
	if obs.obs.GeometryChanged || req.GeometryVersion != windows.GeometryVersion(geo.Version) {
		return &windows.PrecheckError{Code: windows.PrecheckStaleGeometry,
			Detail: fmt.Sprintf("request geometry version %d, current version %d; the client area moved or resized during the drag",
				req.GeometryVersion, geo.Version)}
	}
	if !geo.Client.Contains(at) {
		return &windows.PrecheckError{Code: windows.PrecheckPointOutside,
			Detail: fmt.Sprintf("input point %v outside client rect %v", at, geo.Client)}
	}
	hit := s.adapter.natives.FG.HitWindow(at)
	if hit == 0 {
		return &windows.PrecheckError{Code: windows.PrecheckOccluded,
			Detail: fmt.Sprintf("hit test at input point %v returned no window", at)}
	}
	if root := s.adapter.natives.FG.RootOf(hit); root != s.locked.HWND {
		return &windows.PrecheckError{Code: windows.PrecheckOccluded,
			Detail: fmt.Sprintf("input point %v is covered by window %d (root %d), not target %d", at, hit, root, s.locked.HWND)}
	}
	return nil
}

// precheckFault maps a PrecheckFunc refusal to the port's vocabulary.
func precheckFault(err error, at time.Time) *Fault {
	var pe *windows.PrecheckError
	if errors.As(err, &pe) {
		switch pe.Code {
		case windows.PrecheckNoGeometry:
			return &Fault{Code: CodeGeometryInvalid, Class: ClassBroken, Message: pe.Detail, At: at}
		case windows.PrecheckStaleGeometry:
			return &Fault{Code: CodeStaleGeometry, Class: ClassPremise, Message: pe.Detail, At: at}
		case windows.PrecheckTargetGone, windows.PrecheckTargetReplaced:
			return &Fault{Code: CodeTargetLost, Class: ClassBroken, Message: pe.Detail, At: at}
		case windows.PrecheckFocusLost:
			return &Fault{Code: CodeFocusLost, Class: ClassPremise, Message: pe.Detail, At: at}
		case windows.PrecheckMinimized:
			return &Fault{Code: CodeTargetHidden, Class: ClassPremise, Message: pe.Detail, At: at}
		case windows.PrecheckPointOutside, windows.PrecheckOccluded:
			return &Fault{Code: CodePositionOutside, Class: ClassPremise, Message: pe.Detail, At: at}
		}
		return &Fault{Code: CodeObservationFailed, Class: ClassObservation, Message: pe.Detail, At: at}
	}
	var pf *windows.PlatformFault
	if errors.As(err, &pf) {
		return mapWinFault(pf)
	}
	return &Fault{Code: CodeInvalidOperation, Class: ClassPremise, Message: err.Error(), At: at}
}

// mapWinResult translates the actor's result into the port's.
func mapWinResult(res windows.InputResult, started, finished time.Time) InputResult {
	out := InputResult{
		EventsPlanned: res.EventsPlanned,
		EventsPosted:  res.EventsInserted,
		Aborted:       res.Aborted,
		ReleaseFault:  releaseFailureFault(res.ReleaseErr),
		StartedAt:     started,
		FinishedAt:    finished,
	}
	switch res.State {
	case windows.StateDelivered:
		out.Status = InputPosted
	case windows.StatePartialDelivered:
		out.Status = InputPartial
		if res.Err != nil {
			out.Denial = precheckResultFault(res.Err)
		}
	case windows.StateBlocked:
		out.Status = InputFailed
		out.Denial = NewFault(CodeInputBlocked, faultMessage(res.Err))
	case windows.StateFailed:
		out.Status = InputFailed
		out.Denial = NewFault(CodeInputFailed, faultMessage(res.Err))
	default: // StateNotDispatched
		out.Status = InputNotDispatched
		out.Denial = precheckResultFault(res.Err)
	}
	return out
}

// releaseFailureFault maps the abort release's failure. A UIPI-shaped
// zero delivery keeps its own code; any other insertion failure is an
// input failure. Nil means the release was inserted.
func releaseFailureFault(err error) *Fault {
	if err == nil {
		return nil
	}
	var pf *windows.PlatformFault
	if errors.As(err, &pf) && pf.Code == windows.CodeInputBlocked {
		return NewFault(CodeInputBlocked, faultMessage(err))
	}
	return NewFault(CodeInputFailed, faultMessage(err))
}

// precheckResultFault maps the actor's refusal error; a closed
// permission and the sticky UIPI refusal have their own codes.
func precheckResultFault(err error) *Fault {
	if err == nil {
		return NewFault(CodeInvalidOperation, "the operation was refused")
	}
	msg := err.Error()
	if len(msg) >= 24 && msg[:24] == "input permission closed:" {
		return NewFault(CodePermitClosed, msg)
	}
	if len(msg) >= 22 && msg[:22] == "input refused after an" {
		return NewFault(CodeInputBlocked, msg)
	}
	return precheckFault(err, time.Now())
}

func faultMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Close implements Session: close the actor's permission, stop the
// watcher, release the actor's own presses, stop the hotkey loop and close
// the regional capture resources. SendInput is synchronous.
func (s *winSession) Close() CloseReport {
	s.mu.Lock()
	if s.closed {
		rep := CloseReport{}
		if s.report != nil {
			rep = *s.report
		}
		s.mu.Unlock()
		return rep
	}
	s.closed = true
	watchStarted := s.watchStarted
	s.mu.Unlock()

	s.actor.ClosePermission("session closed")
	if watchStarted {
		close(s.watchStop)
		<-s.watchDone
	}
	releases := s.actor.ReleaseHeld()
	hotkeyErr := s.loop.Stop()
	var captureErr error
	if s.desktopRegions != nil {
		captureErr = s.desktopRegions.Close()
	}
	if s.regionDIB != nil {
		captureErr = errors.Join(captureErr, s.regionDIB.Close())
	}

	rep := CloseReport{
		CaptureStopped: captureErr == nil,
		Drained:        true,
		Released:       captureErr == nil,
		HotkeyErr:      hotkeyErr,
	}
	for _, r := range releases {
		rep.Releases = append(rep.Releases, ReleaseOutcome{
			Input:    r.Key.String(),
			Released: r.Released,
			Err:      r.Err,
		})
	}
	var errs []error
	if captureErr != nil {
		errs = append(errs, fmt.Errorf("close regional capture: %w", captureErr))
	}
	if hotkeyErr != nil {
		errs = append(errs, fmt.Errorf("stop hotkey loop: %w", hotkeyErr))
	}
	for _, r := range rep.Releases {
		if !r.Released {
			errs = append(errs, fmt.Errorf("release of %s was not inserted", r.Input))
		}
	}
	rep.Err = errors.Join(errs...)
	s.adapter.logf("session close: releases=%d hotkeyErr=%v err=%v", len(rep.Releases), rep.HotkeyErr, rep.Err)
	s.mu.Lock()
	cached := rep
	s.report = &cached
	s.mu.Unlock()
	return rep
}
