package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/platform/windows"
)

// Windows adapter tests (W-series), all fake-driven — the Win32
// implementations live in the windows base behind interfaces, and this
// file re-creates the fake shapes here because the base's own fakes are
// test-file-private.

// ---- fakes ----

type fakeWnd struct {
	hwnd      windows.HWND
	pid       windows.ProcessID
	gone      bool
	visible   bool
	iconic    bool
	className string
	title     string
}

type fakeWinWindow struct {
	mu    sync.Mutex
	wnds  []*fakeWnd
	query int
	// titleReads counts Title calls: discovery must never read another
	// process's window caption.
	titleReads int
}

func (f *fakeWinWindow) EnumTopLevel(visit func(windows.HWND)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, w := range f.wnds {
		visit(w.hwnd)
	}
	return nil
}

func (f *fakeWinWindow) lookup(hwnd windows.HWND) *fakeWnd {
	for _, w := range f.wnds {
		if w.hwnd == hwnd {
			return w
		}
	}
	return nil
}

func (f *fakeWinWindow) ThreadProcessID(hwnd windows.HWND) (windows.ProcessID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.query++
	if w := f.lookup(hwnd); w != nil && !w.gone {
		return w.pid, nil
	}
	return 0, nil
}

func (f *fakeWinWindow) IsWindow(hwnd windows.HWND) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.lookup(hwnd)
	return w != nil && !w.gone
}

func (f *fakeWinWindow) IsWindowVisible(hwnd windows.HWND) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.lookup(hwnd); w != nil {
		return w.visible
	}
	return false
}

func (f *fakeWinWindow) IsIconic(hwnd windows.HWND) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.lookup(hwnd); w != nil {
		return w.iconic
	}
	return false
}

func (f *fakeWinWindow) Cloaked(hwnd windows.HWND) (bool, error) { return false, nil }

func (f *fakeWinWindow) ClassName(hwnd windows.HWND) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.lookup(hwnd); w != nil {
		return w.className, nil
	}
	return "", nil
}

func (f *fakeWinWindow) Title(hwnd windows.HWND) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titleReads++
	if w := f.lookup(hwnd); w != nil {
		return w.title, nil
	}
	return "", nil
}

type fakeProcInfo struct {
	path    string
	started time.Time
	// imageName is what a Toolhelp snapshot would report; it stays readable
	// when err models a denied OpenProcess.
	imageName string
	err       error
}

type fakeWinProcs struct {
	mu    sync.Mutex
	byPID map[windows.ProcessID]fakeProcInfo
}

func (f *fakeWinProcs) Query(pid windows.ProcessID) (string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.byPID[pid]; ok {
		if info.err != nil {
			return "", time.Time{}, info.err
		}
		return info.path, info.started, nil
	}
	return "", time.Time{}, fmt.Errorf("no such process %d", pid)
}

func (f *fakeWinProcs) ImageName(pid windows.ProcessID) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := f.byPID[pid]
	if !ok {
		return "", fmt.Errorf("no such process %d", pid)
	}
	if info.imageName != "" {
		return info.imageName, nil
	}
	if i := strings.LastIndexAny(info.path, `\/`); i >= 0 {
		return info.path[i+1:], nil
	}
	return info.path, nil
}

type fakeWinGeo struct {
	mu         sync.Mutex
	clientSize windows.PixelPoint
	origin     windows.PixelPoint
	monitor    windows.PixelRect
	workArea   windows.PixelRect
	windowDPI  uint32
	monitorDPI uint32
	self       windows.DpiAwareness
	selfErr    error
}

func (f *fakeWinGeo) ClientSize(hwnd windows.HWND) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clientSize.X, f.clientSize.Y, nil
}

func (f *fakeWinGeo) ClientPointToScreen(hwnd windows.HWND, x, y int) (windows.PixelPoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return windows.PixelPoint{X: f.origin.X + x, Y: f.origin.Y + y}, nil
}

func (f *fakeWinGeo) WindowDPI(hwnd windows.HWND) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.windowDPI, nil
}

func (f *fakeWinGeo) MonitorDPI(hwnd windows.HWND) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.monitorDPI, nil
}

func (f *fakeWinGeo) MonitorRect(hwnd windows.HWND) (windows.PixelRect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.monitor, nil
}

func (f *fakeWinGeo) MonitorWorkArea(hwnd windows.HWND) (windows.PixelRect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.workArea.Empty() {
		return f.monitor, nil
	}
	return f.workArea, nil
}

func (f *fakeWinGeo) SelfDpiAwareness() (windows.DpiAwareness, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.self, f.selfErr
}

func (f *fakeWinGeo) setOrigin(x, y int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.origin = windows.PixelPoint{X: x, Y: y}
}

type fakeWinFG struct {
	mu         sync.Mutex
	foreground windows.HWND
	hitDefault windows.HWND
	hits       map[windows.PixelPoint]windows.HWND
	roots      map[windows.HWND]windows.HWND
	// requestOK: RequestForeground actually moves the foreground.
	requestOK bool
	requests  []windows.HWND
	// onForeground runs after each foreground read, outside the fake's
	// lock. Tests use it to change an input premise at a precise point of
	// an observation (for example, closing the kernel gate inside a drag's
	// step precheck).
	onForeground func()
}

func (f *fakeWinFG) ForegroundWindow() windows.HWND {
	f.mu.Lock()
	foreground := f.foreground
	hook := f.onForeground
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return foreground
}

func (f *fakeWinFG) RequestForeground(hwnd windows.HWND) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, hwnd)
	if f.requestOK {
		f.foreground = hwnd
	}
	return f.foreground == hwnd
}

func (f *fakeWinFG) requested() []windows.HWND {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]windows.HWND(nil), f.requests...)
}

func (f *fakeWinFG) HitWindow(p windows.PixelPoint) windows.HWND {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.hits[p]; ok {
		return h
	}
	return f.hitDefault
}

func (f *fakeWinFG) RootOf(hwnd windows.HWND) windows.HWND {
	f.mu.Lock()
	defer f.mu.Unlock()
	if root, ok := f.roots[hwnd]; ok {
		return root
	}
	return hwnd
}

func (f *fakeWinFG) set(foreground windows.HWND) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.foreground = foreground
}

type fakeWinGDI struct {
	mu       sync.Mutex
	captures int
	// fill paints one BGRA pixel; nil uses the position pattern below.
	fill func(x, y int) (b, g, r, a byte)
	// onCapture runs after one frame is filled; tests use it to move the
	// window during the precheck capture.
	onCapture func()
}

func (f *fakeWinGDI) GetScreenDC() (windows.DC, error) { return windows.DC(1), nil }
func (f *fakeWinGDI) ReleaseDC(dc windows.DC) error    { return nil }
func (f *fakeWinGDI) CreateCompatibleDC(dc windows.DC) (windows.DC, error) {
	return windows.DC(2), nil
}
func (f *fakeWinGDI) DeleteDC(dc windows.DC) error { return nil }
func (f *fakeWinGDI) CreateCompatibleBitmap(dc windows.DC, w, h int) (windows.GDIObject, error) {
	return windows.GDIObject(3), nil
}
func (f *fakeWinGDI) SelectObject(dc windows.DC, obj windows.GDIObject) (windows.GDIObject, error) {
	return windows.GDIObject(4), nil
}
func (f *fakeWinGDI) DeleteObject(obj windows.GDIObject) error { return nil }
func (f *fakeWinGDI) BitBlt(dst windows.DC, dstX, dstY, w, h int, src windows.DC, srcX, srcY int) error {
	return nil
}

// GetDIBits fills the buffer with a position-derived BGRA pattern:
// pixel (x,y) is B=x, G=y, R=(x+y)%200 — the RGBA conversion and the
// coordinate mapping are both observable through it.
func (f *fakeWinGDI) GetDIBits(dc windows.DC, bmp windows.GDIObject, buf []byte, w, h int) error {
	f.mu.Lock()
	f.captures++
	f.mu.Unlock()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			if f.fill != nil {
				buf[i], buf[i+1], buf[i+2], buf[i+3] = f.fill(x, y)
				continue
			}
			buf[i], buf[i+1], buf[i+2], buf[i+3] = byte(x), byte(y), byte((x+y)%200), 0
		}
	}
	f.mu.Lock()
	hook := f.onCapture
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

type fakeWinSender struct {
	mu      sync.Mutex
	calls   [][]windows.InputEvent
	respond func(call int, events []windows.InputEvent) (int, bool, error)
}

func (f *fakeWinSender) SendInput(events []windows.InputEvent) (int, bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]windows.InputEvent(nil), events...))
	call := len(f.calls) - 1
	f.mu.Unlock()
	if f.respond != nil {
		return f.respond(call, events)
	}
	return len(events), false, nil
}

func (f *fakeWinSender) batches() [][]windows.InputEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]windows.InputEvent(nil), f.calls...)
}

type fakeWinHotkeyAPI struct {
	mu  sync.Mutex
	reg map[int]bool
	err error
}

func (f *fakeWinHotkeyAPI) RegisterHotKey(id int, mods windows.HotkeyModifiers, vk windows.VirtualKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.reg == nil {
		f.reg = make(map[int]bool)
	}
	f.reg[id] = true
	return nil
}

func (f *fakeWinHotkeyAPI) UnregisterHotKey(id int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.reg, id)
	return nil
}

func (f *fakeWinHotkeyAPI) registered() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reg) > 0
}

type fakeWinIntegrity struct {
	target    windows.IntegrityLevel
	self      windows.IntegrityLevel
	targetErr error
	selfErr   error
}

func (f *fakeWinIntegrity) ProcessIntegrity(pid windows.ProcessID) (windows.IntegrityLevel, error) {
	return f.target, f.targetErr
}

func (f *fakeWinIntegrity) SelfIntegrity() (windows.IntegrityLevel, error) {
	return f.self, f.selfErr
}

type fakeWinFullscreen struct {
	state windows.FullscreenState
	err   error
}

func (f *fakeWinFullscreen) FullscreenState() (windows.FullscreenState, error) {
	if f.err != nil {
		return windows.FullscreenUnknown, f.err
	}
	if f.state == "" {
		return windows.FullscreenNotExclusive, nil
	}
	return f.state, nil
}

// fakeWinLoop is the fake hotkey loop: registration happens on it, the
// trigger is delivered by the test, Stop unregisters.
type fakeWinLoop struct {
	mgr *windows.HotkeyManager
}

func (l fakeWinLoop) Stop() error { return l.mgr.Unregister() }

// ---- the test world ----

const (
	gameExe  = `C:\game\ZenlessZoneZero.exe`
	gamePID  = windows.ProcessID(42)
	gameHwnd = windows.HWND(7)
)

type winWorld struct {
	adapter    *WinAdapter
	win        *fakeWinWindow
	procs      *fakeWinProcs
	geo        *fakeWinGeo
	fg         *fakeWinFG
	gdi        *fakeWinGDI
	send       *fakeWinSender
	integrity  *fakeWinIntegrity
	fullscreen *fakeWinFullscreen
	hotkey     *fakeWinHotkeyAPI
	gate       *fakeGate
	mgr        *windows.HotkeyManager
	started    time.Time

	faultsMu sync.Mutex
	faults   []*Fault
	stops    int
}

// testDisplayPolicy is the adapter's local-client contract for tests: the
// 1920×1080 tier is known and open, with samples at representative client
// positions. The real policy comes from collect.WindowsLocalDisplayPolicy.
func testDisplayPolicy() *WindowDisplayPolicy {
	size := image.Pt(1920, 1080)
	return &WindowDisplayPolicy{
		KnownTiers: []ClientTier{{Name: "1920x1080", Client: size}},
		OpenTiers:  []ClientTier{{Name: "1920x1080", Client: size}},
		Probes: map[image.Point]WindowProbes{
			size: {Occlusion: []ProbePoint{
				{Name: "corner", At: image.Pt(10, 10)},
				{Name: "detail", At: image.Pt(960, 540)},
				{Name: "bottom-bar", At: image.Pt(960, 1028)},
				{Name: "corner-bottom-right", At: image.Pt(1909, 1069)},
			}},
		},
	}
}

func newWinWorld(t *testing.T) *winWorld {
	t.Helper()
	started := time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)
	w := &winWorld{
		started: started,
		win: &fakeWinWindow{wnds: []*fakeWnd{{
			hwnd: gameHwnd, pid: gamePID, visible: true,
			className: "UnityWndClass", title: "绝区零",
		}}},
		procs: &fakeWinProcs{byPID: map[windows.ProcessID]fakeProcInfo{
			gamePID: {path: gameExe, started: started},
		}},
		geo: &fakeWinGeo{
			clientSize: windows.PixelPoint{X: 1920, Y: 1080},
			origin:     windows.PixelPoint{X: 10, Y: 20},
			monitor:    windows.PixelRect{Min: windows.PixelPoint{X: 0, Y: 0}, Max: windows.PixelPoint{X: 2000, Y: 1200}},
			workArea:   windows.PixelRect{Min: windows.PixelPoint{X: 0, Y: 0}, Max: windows.PixelPoint{X: 2000, Y: 1160}},
			windowDPI:  96, monitorDPI: 96,
			self: windows.DpiAwarenessPerMonitorV2,
		},
		fg:         &fakeWinFG{foreground: gameHwnd, hitDefault: gameHwnd},
		gdi:        &fakeWinGDI{},
		send:       &fakeWinSender{},
		integrity:  &fakeWinIntegrity{target: windows.IntegrityMedium, self: windows.IntegrityMedium},
		fullscreen: &fakeWinFullscreen{},
		hotkey:     &fakeWinHotkeyAPI{},
		gate:       &fakeGate{open: true},
	}
	adapter, err := NewWinAdapter(WinNatives{
		Win: w.win, Procs: w.procs, Geo: w.geo, FG: w.fg, GDI: w.gdi,
		Send: w.send, Integrity: w.integrity, Fullscreen: w.fullscreen,
		HotkeyAPI: w.hotkey,
		StartLoop: func(mgr *windows.HotkeyManager) (WinHotkeyLoop, error) {
			if err := mgr.Register(); err != nil {
				return nil, err
			}
			return fakeWinLoop{mgr: mgr}, nil
		},
	})
	if err != nil {
		t.Fatalf("adapter: %v", err)
	}
	adapter.WatchEvery = 2 * time.Millisecond
	w.adapter = adapter
	return w
}

func (w *winWorld) config() SessionConfig {
	return SessionConfig{
		Target:  TargetSpec{ExecutablePath: gameExe, ClassNameHint: "UnityWndClass"},
		Hotkey:  HotkeySpec{Key: KeyS, Ctrl: true, Alt: true, Shift: true},
		OnStop:  func() { w.stops++ },
		Gate:    w.gate,
		Display: testDisplayPolicy(),
		OnFault: func(f *Fault) {
			w.faultsMu.Lock()
			w.faults = append(w.faults, f)
			w.faultsMu.Unlock()
		},
	}
}

type fakeDesktopRegions struct {
	tiles  []windows.PixelRect
	after  time.Time
	err    error
	closed bool
}

func (d *fakeDesktopRegions) CaptureRegions(_ context.Context, geo windows.ClientGeometry, tiles []windows.PixelRect, after time.Time) (windows.RegionCaptureResult, error) {
	d.tiles, d.after = tiles, after
	now := time.Now()
	result := windows.RegionCaptureResult{
		Meta: windows.CaptureMeta{RequestedAt: now.Add(-time.Millisecond), CompletedAt: now},
	}
	if d.err != nil {
		return result, d.err
	}
	w, h := geo.Client.Dx(), geo.Client.Dy()
	result.Image = &windows.CapturedImage{Pixels: make([]byte, w*h*4), Width: w, Height: h, Stride: w * 4}
	return result, nil
}

func (d *fakeDesktopRegions) Close() error {
	d.closed = true
	return nil
}

type fakeWinRegionDIB struct {
	fakeWinGDI
	pixels []byte
	source windows.PixelRect
}

func (g *fakeWinRegionDIB) CreateDIBSection(_ windows.DC, w, h int) (windows.GDIObject, []byte, error) {
	g.pixels = make([]byte, w*h*4)
	return 3, g.pixels, nil
}

func (g *fakeWinRegionDIB) BitBlt(dst windows.DC, _, _, w, h int, _ windows.DC, x, y int) error {
	g.source = windows.PixelRect{
		Min: windows.PixelPoint{X: x, Y: y},
		Max: windows.PixelPoint{X: x + w, Y: y + h},
	}
	return g.GetDIBits(dst, 3, g.pixels, w, h)
}

func (g *fakeWinRegionDIB) Flush() error { return nil }

func TestWinDesktopRegionsReportCoverageAndDIBFallback(t *testing.T) {
	w := newWinWorld(t)
	dxgi := &fakeDesktopRegions{}
	dib := &fakeWinRegionDIB{}
	w.adapter.natives.NewDesktopRegionCapture = func() windows.DesktopRegionCapture { return dxgi }
	w.adapter.natives.NewRegionDIBCapture = func() *windows.DIBCapture { return windows.NewDIBCapture(dib) }
	ctx := context.Background()
	session, err := w.adapter.Open(ctx, w.config())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	regional := session.(SparseRegionFramer)
	first, second := image.Rect(30, 40, 40, 50), image.Rect(61, 72, 71, 82)
	bounds := first.Union(second)
	regions := []image.Rectangle{first, second}
	req := FrameRequest{After: time.Now()}
	f, err := regional.FrameRegions(ctx, req, regions)
	if err != nil {
		t.Fatal(err)
	}
	content := image.Rect(0, 0, 1920, 1080)
	if f.CaptureBackend != "dxgi" || f.CaptureFallback || f.Geometry == 0 ||
		f.Image.Bounds() != bounds || f.Content != content ||
		!f.CoversRegion(first) || !f.CoversRegion(second) || f.CoversRegion(bounds) {
		t.Fatalf("unexpected sparse frame: %+v", f)
	}
	firstScreen := windows.PixelRect{Min: windows.PixelPoint{X: 40, Y: 60}, Max: windows.PixelPoint{X: 50, Y: 70}}
	if len(dxgi.tiles) != 2 || dxgi.tiles[0] != firstScreen || dxgi.after != req.After {
		t.Fatalf("DXGI got tiles %v and fence %v", dxgi.tiles, dxgi.after)
	}
	regions[0] = second
	if !f.CoversRegion(first) {
		t.Fatal("changing the request's slice invalidated coverage of a published frame")
	}
	regions[0] = first

	for _, backendErr := range []error{windows.ErrDesktopFrameIdle, windows.ErrDesktopUnavailable} {
		dxgi.err = backendErr
		fallback, err := regional.FrameRegions(ctx, req, regions)
		if err != nil {
			t.Fatal(err)
		}
		if fallback.ID <= f.ID || fallback.CaptureBackend != "gdi-dib" || !fallback.CaptureFallback ||
			fallback.Image.Bounds() != bounds || !fallback.CoversRegion(bounds) ||
			fallback.NativeCaptureDuration < time.Millisecond {
			t.Fatalf("unexpected DIB frame for %v: %+v", backendErr, fallback)
		}
	}
	wantSource := windows.PixelRect{Min: firstScreen.Min, Max: windows.PixelPoint{X: 81, Y: 102}}
	if dib.source != wantSource || w.gdi.captures != 1 {
		t.Fatalf("fallback captured %v, want %v, full-frame GDI calls %d", dib.source, wantSource, w.gdi.captures)
	}
	dxgi.err = errors.New("desktop capture denied")
	_, err = regional.FrameRegions(ctx, req, regions)
	var fault *Fault
	if !errors.As(err, &fault) || fault.Code != CodeCaptureStopped || dib.captures != 2 {
		t.Fatalf("hard DXGI error got %v and %d DIB captures", err, dib.captures)
	}
	full, err := session.Frame(ctx, req)
	if err != nil || full.Image.Bounds() != content || !full.CoversRegion(content) || full.CaptureBackend != "" || w.gdi.captures != 2 {
		t.Fatalf("full-frame GDI: %+v, err=%v, GDI calls=%d", full, err, w.gdi.captures)
	}
	if report := session.Close(); !report.CaptureStopped || !dxgi.closed {
		t.Fatalf("closing the session did not release DXGI: %+v", report)
	}
}

func TestWinRegionRejectsInvalidTiles(t *testing.T) {
	w := newWinWorld(t)
	ctx := context.Background()
	session, err := w.adapter.Open(ctx, w.config())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	regional := session.(SparseRegionFramer)
	for _, regions := range [][]image.Rectangle{
		nil,
		{image.Rect(10, 10, 20, 20), image.Rect(11, 11, 11, 20)},
		{image.Rect(1900, 0, 1930, 10)},
	} {
		_, err := regional.FrameRegions(ctx, FrameRequest{}, regions)
		var fault *Fault
		if !errors.As(err, &fault) || fault.Code != CodeGeometryInvalid {
			t.Fatalf("regions %v: got %v, want geometry fault", regions, err)
		}
	}
	if w.gdi.captures != 1 {
		t.Fatalf("invalid regional requests performed a capture: %d GDI calls including the open probe", w.gdi.captures)
	}
}

func TestWinRegionUsesDIBWithoutDXGI(t *testing.T) {
	w := newWinWorld(t)
	w.adapter.natives.NewRegionDIBCapture = func() *windows.DIBCapture {
		return windows.NewDIBCapture(&fakeWinRegionDIB{})
	}
	ctx := context.Background()
	s, err := w.adapter.Open(ctx, w.config())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	region := image.Rect(1400, 200, 1410, 210)
	f, err := s.(RegionFramer).FrameRegion(ctx, FrameRequest{}, region)
	if err != nil || f.CaptureBackend != "gdi-dib" || f.CaptureFallback ||
		f.Image.Bounds() != region || !f.CoversRegion(region) || w.gdi.captures != 1 {
		t.Fatalf("unexpected DIB-only frame: %+v, err=%v", f, err)
	}
}

type fakeBufferedDesktopRegions struct {
	fakeDesktopRegions
	intoCalls int
	lastDst   []byte
}

func (d *fakeBufferedDesktopRegions) CaptureRegionsInto(_ context.Context, geo windows.ClientGeometry, tiles []windows.PixelRect, after time.Time, dst []byte) (windows.RegionCaptureResult, error) {
	d.intoCalls++
	d.lastDst = dst
	d.tiles, d.after = tiles, after
	now := time.Now()
	result := windows.RegionCaptureResult{
		Meta: windows.CaptureMeta{RequestedAt: now.Add(-time.Millisecond), CompletedAt: now},
	}
	if d.err != nil {
		return result, d.err
	}
	w, h := geo.Client.Dx(), geo.Client.Dy()
	need := w * h * 4
	if len(dst) != need {
		dst = make([]byte, need)
	}
	dst[0] = byte(d.intoCalls)
	result.Image = &windows.CapturedImage{Pixels: dst, Width: w, Height: h, Stride: w * 4}
	return result, nil
}

func TestWinFrameRegionsIntoReusesBufferAndPreservesOnFallback(t *testing.T) {
	w := newWinWorld(t)
	dxgi := &fakeBufferedDesktopRegions{}
	dib := &fakeWinRegionDIB{}
	w.adapter.natives.NewDesktopRegionCapture = func() windows.DesktopRegionCapture { return dxgi }
	w.adapter.natives.NewRegionDIBCapture = func() *windows.DIBCapture { return windows.NewDIBCapture(dib) }
	ctx := context.Background()
	session, err := w.adapter.Open(ctx, w.config())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	bsrf, ok := session.(BufferedSparseRegionFramer)
	if !ok {
		t.Fatal("winSession must implement BufferedSparseRegionFramer")
	}
	regions := []image.Rectangle{image.Rect(30, 40, 40, 50), image.Rect(61, 72, 71, 82)}
	f1, buf, err := bsrf.FrameRegionsInto(ctx, FrameRequest{}, regions, nil)
	if err != nil {
		t.Fatalf("first FrameRegionsInto: %v", err)
	}
	if f1.CaptureBackend != "dxgi" || len(buf) == 0 || &f1.Image.Pix[0] != &buf[0] {
		t.Fatalf("first call did not populate scratch buffer: backend=%q len=%d", f1.CaptureBackend, len(buf))
	}
	firstAddr := &buf[0]

	f2, buf2, err := bsrf.FrameRegionsInto(ctx, FrameRequest{}, regions, buf)
	if err != nil {
		t.Fatalf("second FrameRegionsInto: %v", err)
	}
	if &buf2[0] != firstAddr || &f2.Image.Pix[0] != firstAddr || dxgi.intoCalls != 2 {
		t.Fatalf("second call reallocated scratch buffer or bypassed CaptureRegionsInto (intoCalls=%d)", dxgi.intoCalls)
	}

	// Fallback to DIB must allocate its own frame while returning the scratch buffer intact.
	dxgi.err = windows.ErrDesktopFrameIdle
	fb, buf3, err := bsrf.FrameRegionsInto(ctx, FrameRequest{}, regions, buf2)
	if err != nil {
		t.Fatalf("fallback FrameRegionsInto: %v", err)
	}
	if fb.CaptureBackend != "gdi-dib" || !fb.CaptureFallback {
		t.Fatalf("expected gdi-dib fallback, got backend=%q fallback=%t", fb.CaptureBackend, fb.CaptureFallback)
	}
	if &buf3[0] != firstAddr || &fb.Image.Pix[0] == firstAddr {
		t.Fatal("fallback must keep caller scratch intact without aliasing DIB pixels")
	}
}

func (w *winWorld) faultCount(code string) int {
	w.faultsMu.Lock()
	defer w.faultsMu.Unlock()
	n := 0
	for _, f := range w.faults {
		if f.Code == code {
			n++
		}
	}
	return n
}

// openReady opens a session and drives it to a locked baseline.
func (w *winWorld) openReady(t *testing.T) Session {
	t.Helper()
	sess, err := w.adapter.Open(context.Background(), w.config())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	obs, err := sess.Observe()
	if err != nil || !obs.Ready {
		t.Fatalf("observe after open: err=%v obs=%+v", err, obs)
	}
	if _, err := sess.LockBaseline(); err != nil {
		t.Fatalf("lock baseline: %v", err)
	}
	return sess
}

func (w *winWorld) minimize() {
	w.win.mu.Lock()
	w.win.wnds[0].iconic = true
	w.win.mu.Unlock()
	w.geo.mu.Lock()
	w.geo.clientSize = windows.PixelPoint{}
	w.geo.mu.Unlock()
	w.fg.set(999)
}

// ---- tests ----

func TestWinMinimizedWindowRefusesOpen(t *testing.T) {
	w := newWinWorld(t)
	w.minimize()

	_, err := w.adapter.Open(context.Background(), w.config())
	var f *Fault
	if !errors.As(err, &f) || f.Code != CodeTargetHidden || f.Class != ClassPremise {
		t.Fatalf("open on a minimized window = %v, want targetHidden premise", err)
	}
	if w.hotkey.registered() || w.gdi.captures != 0 {
		t.Fatal("refused open must not keep a hotkey or capture the minimized window")
	}
}

func TestWinMinimizedWindowRefusesCaptureAndInput(t *testing.T) {
	w := newWinWorld(t)
	w.adapter.WatchEvery = time.Hour
	sess := w.openReady(t)
	defer sess.Close()
	before := w.gdi.captures
	w.minimize()

	obs, err := sess.Observe()
	if err != nil || obs.Ready || mostSevere(obs.Problems).Code != CodeTargetHidden {
		t.Errorf("observe on a minimized window = %+v, %v, want targetHidden", obs, err)
	}
	_, err = sess.Frame(context.Background(), FrameRequest{})
	var f *Fault
	if !errors.As(err, &f) || f.Code != CodeTargetHidden {
		t.Errorf("frame on a minimized window = %v, want targetHidden", err)
	}
	res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Pt(3, 5)})
	if res.Status != InputNotDispatched || res.Denial == nil || res.Denial.Code != CodeTargetHidden {
		t.Errorf("dispatch on a minimized window = %+v, want targetHidden", res)
	}
	if w.gdi.captures != before || len(w.send.batches()) != 0 {
		t.Fatal("a minimized window must not receive a capture or input")
	}
}

// W1: target resolution and geometry/DPI verification at open.
func TestWinOpenResolution(t *testing.T) {
	t.Run("healthy open locks the target", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		info := sess.Target()
		if info.HWND != uintptr(gameHwnd) || info.ExecutablePath != gameExe {
			t.Fatalf("target info: %+v", info)
		}
		sess.Close()
	})
	t.Run("no window reports targetNotFound", func(t *testing.T) {
		w := newWinWorld(t)
		w.win.mu.Lock()
		w.win.wnds = nil
		w.win.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeTargetNotFound || f.Class != ClassSetup {
			t.Fatalf("want targetNotFound, got %v", err)
		}
		if w.hotkey.registered() {
			t.Fatal("the hotkey must be unregistered on rollback")
		}
	})
	t.Run("ambiguous candidates are refused and logged", func(t *testing.T) {
		w := newWinWorld(t)
		w.win.mu.Lock()
		w.win.wnds = append(w.win.wnds, &fakeWnd{
			hwnd: 8, pid: gamePID, visible: true, className: "UnityWndClass", title: "登录",
		})
		w.win.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeTargetAmbiguous {
			t.Fatalf("want targetAmbiguous, got %v", err)
		}
	})
	t.Run("hidden single window reports targetHidden", func(t *testing.T) {
		w := newWinWorld(t)
		w.win.mu.Lock()
		w.win.wnds[0].visible = false
		w.win.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeTargetHidden {
			t.Fatalf("want targetHidden, got %v", err)
		}
	})
	t.Run("client outside the work area reports windowOutsideWorkArea", func(t *testing.T) {
		w := newWinWorld(t)
		w.geo.mu.Lock()
		w.geo.monitor = windows.PixelRect{Min: windows.PixelPoint{X: 0, Y: 0}, Max: windows.PixelPoint{X: 100, Y: 100}}
		w.geo.workArea = windows.PixelRect{Min: windows.PixelPoint{X: 0, Y: 0}, Max: windows.PixelPoint{X: 100, Y: 100}}
		w.geo.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeWindowOutsideWorkArea {
			t.Fatalf("want windowOutsideWorkArea, got %v", err)
		}
	})
	t.Run("DPI-virtualized target reports dpiVirtualized", func(t *testing.T) {
		w := newWinWorld(t)
		w.geo.mu.Lock()
		w.geo.windowDPI = 96
		w.geo.monitorDPI = 144
		w.geo.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeDpiVirtualized || f.Class != ClassSetup {
			t.Fatalf("want dpiVirtualized, got %v", err)
		}
	})
	t.Run("unreadable DPI facts report dpiCheckUnavailable", func(t *testing.T) {
		w := newWinWorld(t)
		w.geo.mu.Lock()
		w.geo.windowDPI = 0
		w.geo.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeDpiCheckUnavailable || f.Class != ClassSetup {
			t.Fatalf("want dpiCheckUnavailable, got %v", err)
		}
	})
	t.Run("non-PMv2 youkai reports dpiAwarenessMismatch", func(t *testing.T) {
		w := newWinWorld(t)
		w.geo.mu.Lock()
		w.geo.self = windows.DpiAwarenessSystem
		w.geo.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeDpiAwarenessMismatch || f.Class != ClassSetup {
			t.Fatalf("want dpiAwarenessMismatch, got %v", err)
		}
	})
	t.Run("preflight demands per-monitor-v2", func(t *testing.T) {
		w := newWinWorld(t)
		if f := w.adapter.Preflight().Fault(); f != nil {
			t.Fatalf("healthy preflight: %+v", f)
		}
		w.geo.mu.Lock()
		w.geo.self = windows.DpiAwarenessSystem
		w.geo.mu.Unlock()
		f := w.adapter.Preflight().Fault()
		if f == nil || f.Code != CodeDpiAwarenessMismatch || !contains(f.Message, "perMonitorV2DpiAwareness") {
			t.Fatalf("pm2 missing: %+v", f)
		}
	})
	t.Run("hotkey registration failure reports hotkeyUnavailable", func(t *testing.T) {
		w := newWinWorld(t)
		w.hotkey.mu.Lock()
		w.hotkey.err = errors.New("RegisterHotKey: conflict")
		w.hotkey.mu.Unlock()
		_, err := w.adapter.Open(context.Background(), w.config())
		var f *Fault
		if !errors.As(err, &f) || f.Code != CodeHotkeyUnavailable {
			t.Fatalf("want hotkeyUnavailable, got %v", err)
		}
		if w.send.batches() != nil {
			t.Fatal("nothing may be sent on a failed open")
		}
	})
}

// W2-prep: the measured client area (W2c) exists only after the precheck
// locked the baseline, and it stays the accepted tier when the window
// later changes — the traversal is already bound to that geometry.
func TestWinClientAreaReportedAfterBaselineOnly(t *testing.T) {
	w := newWinWorld(t)
	sess, err := w.adapter.Open(context.Background(), w.config())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	reporter, ok := sess.(ClientAreaReporter)
	if !ok {
		t.Fatalf("session %T does not report a client area", sess)
	}
	if _, err := reporter.ClientArea(); err == nil {
		t.Fatal("the client area was reported before the baseline was locked")
	}
	obs, err := sess.Observe()
	if err != nil || !obs.Ready {
		t.Fatalf("observe: err=%v obs=%+v", err, obs)
	}
	if _, err := sess.LockBaseline(); err != nil {
		t.Fatalf("lock baseline: %v", err)
	}
	got, err := reporter.ClientArea()
	if err != nil || got != image.Pt(1920, 1080) {
		t.Fatalf("client area = %v, %v; want the locked 1920x1080", got, err)
	}
	// A later resize must not silently re-select a profile. The session
	// reports the geometry change and keeps the accepted tier.
	w.geo.mu.Lock()
	w.geo.clientSize = windows.PixelPoint{X: 1280, Y: 720}
	w.geo.mu.Unlock()
	got, err = reporter.ClientArea()
	if err != nil || got != image.Pt(1920, 1080) {
		t.Fatalf("client area after the resize = %v, %v; want the locked 1920x1080", got, err)
	}
	sess.Close()
}

// settleClock advances only when the injected sleep is called, so the
// activation wait tests never block on a real clock. It is safe for the
// watcher goroutine to read concurrently.
type settleClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *settleClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *settleClock) sleep(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// The Windows session exposes Activator: a user-started scan asks for the
// locked HWND once and logs both the request and its observed outcome.
func TestWinSessionActivate(t *testing.T) {
	t.Run("granted", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		defer sess.Close()
		var logs bytes.Buffer
		w.adapter.Log = log.New(&logs, "", 0)
		w.fg.mu.Lock()
		w.fg.foreground = 999 // Youkai is foreground when the user starts
		w.fg.requestOK = true
		w.fg.mu.Unlock()

		activator, ok := sess.(Activator)
		if !ok {
			t.Fatalf("session %T does not implement Activator", sess)
		}
		if err := activator.Activate(); err != nil {
			t.Fatalf("Activate: %v", err)
		}
		if calls := w.fg.requested(); len(calls) != 1 || calls[0] != gameHwnd {
			t.Fatalf("RequestForeground calls = %v, want the locked hwnd %d", calls, gameHwnd)
		}
		if got := w.fg.ForegroundWindow(); got != gameHwnd {
			t.Fatalf("foreground = %d, want the locked hwnd %d", got, gameHwnd)
		}
		if !strings.Contains(logs.String(), fmt.Sprintf("requesting foreground for target hwnd %d", gameHwnd)) ||
			!strings.Contains(logs.String(), fmt.Sprintf("target hwnd %d accepted after 0 ms", gameHwnd)) {
			t.Fatalf("activation logs do not name the request and result:\n%s", logs.String())
		}
		obs, err := sess.Observe()
		if err != nil || !obs.Ready {
			t.Fatalf("observe after activation: err=%v obs=%+v", err, obs)
		}
	})

	t.Run("refused", func(t *testing.T) {
		w := newWinWorld(t)
		clock := &settleClock{at: time.Unix(0, 0)}
		w.adapter.Now = clock.now
		w.adapter.Sleep = clock.sleep
		sess := w.openReady(t)
		defer sess.Close()
		var logs bytes.Buffer
		w.adapter.Log = log.New(&logs, "", 0)
		w.fg.mu.Lock()
		w.fg.foreground = 999
		w.fg.requestOK = false
		w.fg.mu.Unlock()

		activator, ok := sess.(Activator)
		if !ok {
			t.Fatalf("session %T does not implement Activator", sess)
		}
		err := activator.Activate()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("hwnd %d", gameHwnd)) {
			t.Fatalf("want a refusal naming the locked hwnd, got %v", err)
		}
		if calls := w.fg.requested(); len(calls) != 1 || calls[0] != gameHwnd {
			t.Fatalf("RequestForeground calls = %v, want the locked hwnd %d", calls, gameHwnd)
		}
		if got := w.fg.ForegroundWindow(); got != 999 {
			t.Fatalf("a refused request changed the foreground to %d", got)
		}
		if !strings.Contains(logs.String(), "not foreground after 500 ms") ||
			!strings.Contains(logs.String(), "waiting for the user to focus the game") {
			t.Fatalf("the refusal does not explain the bounded fallback:\n%s", logs.String())
		}
		obs, err := sess.Observe()
		if err != nil {
			t.Fatalf("observe after refusal: %v", err)
		}
		if obs.Ready {
			t.Fatalf("a refused activation must not make the session ready: %+v", obs)
		}
		var focusLost bool
		for _, p := range obs.Problems {
			if p.Code == CodeFocusLost {
				focusLost = true
			}
		}
		if !focusLost {
			t.Fatalf("the refusal should leave the focusLost premise: %+v", obs.Problems)
		}
	})
}

// W2: frames and dispatch refuse after a geometry change.
func TestWinGeometryChange(t *testing.T) {
	w := newWinWorld(t)
	sess := w.openReady(t)
	frame, err := sess.Frame(context.Background(), FrameRequest{})
	if err != nil {
		t.Fatalf("frame: %v", err)
	}
	// The fake GDI pattern: pixel (3,5) is BGRA (3,5,8,·) → RGBA (8,5,3).
	if c := frame.Image.RGBAAt(3, 5); c.R != 8 || c.G != 5 || c.B != 3 || c.A != 255 {
		t.Fatalf("RGBA at (3,5): %+v", c)
	}
	if frame.Content != image.Rect(0, 0, 1920, 1080) || frame.Geometry != 1 {
		t.Fatalf("frame: content %v geometry %d", frame.Content, frame.Geometry)
	}
	if frame.Reused {
		t.Fatal("a GDI frame is always fresh")
	}
	// A fresh capture arrives under the same geometry.
	second, err := sess.Frame(context.Background(), FrameRequest{After: frame.ArrivedAt})
	if err != nil {
		t.Fatalf("second frame: %v", err)
	}
	if second.ID <= frame.ID {
		t.Fatalf("frame ids must advance: %d then %d", frame.ID, second.ID)
	}

	// The window moves: the tracker bumps the version, and both Frame
	// and Dispatch refuse the stale baseline.
	w.geo.setOrigin(500, 20)
	_, err = sess.Frame(context.Background(), FrameRequest{})
	var f *Fault
	if !errors.As(err, &f) || f.Code != CodeGeometryChanged {
		t.Fatalf("frame after the move: %v", err)
	}
	res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
	if res.Status != InputNotDispatched || res.Denial == nil || res.Denial.Code != CodeStaleGeometry {
		t.Fatalf("dispatch after the move: %+v", res)
	}
	sess.Close()
}

// W3: dispatch re-observes, prechecks and honors the gate before any
// event is inserted.
func TestWinDispatchDenials(t *testing.T) {
	t.Run("focus lost refuses without sending", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		w.fg.set(999)
		res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
		if res.Status != InputNotDispatched || res.Denial == nil || res.Denial.Code != CodeFocusLost {
			t.Fatalf("want focusLost, got %+v", res)
		}
		if batches := w.send.batches(); len(batches) != 0 {
			t.Fatalf("a denied dispatch must not send: %+v", batches)
		}
		sess.Close()
	})
	t.Run("closed gate refuses without sending", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		w.gate.set(false)
		res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
		if res.Status != InputNotDispatched || res.Denial == nil || res.Denial.Code != CodePermitClosed {
			t.Fatalf("want permitClosed, got %+v", res)
		}
		if batches := w.send.batches(); len(batches) != 0 {
			t.Fatalf("a denied dispatch must not send: %+v", batches)
		}
		sess.Close()
	})
	t.Run("point outside the client refuses", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{7000, 5}})
		if res.Status != InputNotDispatched || res.Denial.Code != CodePositionOutside {
			t.Fatalf("want positionOutside, got %+v", res)
		}
		sess.Close()
	})
	t.Run("occluded point refuses", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		w.fg.mu.Lock()
		w.fg.hitDefault = 55
		w.fg.mu.Unlock()
		res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
		if res.Status != InputNotDispatched || res.Denial.Code != CodePositionOutside {
			t.Fatalf("want positionOutside for the occluded point, got %+v", res)
		}
		sess.Close()
	})
	t.Run("unknown key refuses", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		res := sess.Dispatch(InputOp{Kind: InputKeyPress, Geometry: 1, Key: "nonsense"})
		if res.Status != InputNotDispatched || res.Denial.Code != CodeInvalidOperation {
			t.Fatalf("want invalidOperation, got %+v", res)
		}
		sess.Close()
	})
}

// W4: the click hold and drag batches, and the UIPI block is sticky.
func TestWinDispatchDelivery(t *testing.T) {
	t.Run("click holds between two batches and maps the image point", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
		if res.Status != InputPosted || res.EventsPlanned != 3 || res.EventsPosted != 3 {
			t.Fatalf("click: %+v", res)
		}
		batches := w.send.batches()
		if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 1 {
			t.Fatalf("click batches: %+v", batches)
		}
		// Image (3,5) → client origin (10,20) → screen (13,25).
		if mv := batches[0][0]; mv.Kind != windows.EventMouseMove || mv.Point != (windows.PixelPoint{X: 13, Y: 25}) {
			t.Fatalf("the move must target the mapped screen point: %+v", mv)
		}
		if res.FinishedAt.Before(res.StartedAt) {
			t.Fatal("the result must bound the operation in time")
		}
		sess.Close()
	})
	t.Run("drag delivers one batch per interpolated move", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		res := sess.Dispatch(InputOp{Kind: InputDrag, Geometry: 1, At: image.Point{3, 5}, To: image.Point{3, 105}, Steps: 4, Duration: 40 * time.Millisecond})
		if res.Status != InputPosted || res.Aborted {
			t.Fatalf("drag: %+v", res)
		}
		batches := w.send.batches()
		if len(batches) != 6 { // press + 4 moves + release
			t.Fatalf("drag batches: %d: %+v", len(batches), batches)
		}
		// Image (3,5)→(13,25); image (3,105)→(13,125).
		last := batches[4][0]
		if last.Kind != windows.EventMouseMove || last.Point != (windows.PixelPoint{X: 13, Y: 125}) {
			t.Fatalf("the last step must land on the destination: %+v", last)
		}
		// The drag destination passed its own client and hit checks.
		sess.Close()
	})
	t.Run("drag rechecks live premises before every move batch", func(t *testing.T) {
		w := newWinWorld(t)
		// The watcher would report focusLost on its own; this test drives
		// the dispatch path, so keep the observation thread away.
		w.adapter.WatchEvery = time.Hour
		sess := w.openReady(t)
		w.adapter.Sleep = func(time.Duration) {}
		// The first interpolated move is inserted, then the game loses the
		// foreground before the watcher could tick. Every later move must
		// be refused and the pressed button released.
		w.send.respond = func(call int, events []windows.InputEvent) (int, bool, error) {
			if call == 1 {
				w.fg.set(999)
			}
			return len(events), false, nil
		}
		res := sess.Dispatch(InputOp{Kind: InputDrag, Geometry: 1, At: image.Point{3, 5}, To: image.Point{3, 105}, Steps: 4, Duration: 40 * time.Millisecond})
		if res.Status != InputPartial || !res.Aborted {
			t.Fatalf("drag after focus loss: %+v, want partial aborted", res)
		}
		if res.Denial == nil || res.Denial.Code != CodeFocusLost {
			t.Fatalf("denial = %+v, want focusLost", res.Denial)
		}
		batches := w.send.batches()
		if len(batches) != 3 { // press + first move + release
			t.Fatalf("batches after focus loss: %d %+v, want press, one move and the release", len(batches), batches)
		}
		last := batches[2]
		if len(last) != 1 || last[0].Kind != windows.EventMouseUp {
			t.Fatalf("the abort must insert the release: %+v", last)
		}
		if res.EventsPlanned != 4 || res.EventsPosted != 4 {
			t.Fatalf("event accounting = %d/%d, want 4/4", res.EventsPosted, res.EventsPlanned)
		}
		winSess, ok := sess.(*winSession)
		if !ok {
			t.Fatalf("session type %T", sess)
		}
		if held := winSess.actor.Held(); len(held) != 0 {
			t.Fatalf("the pressed button must be released: %+v", held)
		}
		sess.Close()
	})
	t.Run("drag with an occluded destination refuses", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		w.fg.mu.Lock()
		w.fg.hitDefault = 55
		w.fg.mu.Unlock()
		res := sess.Dispatch(InputOp{Kind: InputDrag, Geometry: 1, At: image.Point{3, 5}, To: image.Point{3, 105}})
		if res.Status != InputNotDispatched || res.Denial.Code != CodePositionOutside {
			t.Fatalf("the drag destination needs its own hit test: %+v", res)
		}
		if len(w.send.batches()) != 0 {
			t.Fatal("a denied drag must not send")
		}
		sess.Close()
	})
	t.Run("UIPI block is failed and sticky", func(t *testing.T) {
		w := newWinWorld(t)
		sess := w.openReady(t)
		w.send.respond = func(call int, events []windows.InputEvent) (int, bool, error) {
			return 0, true, nil
		}
		res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
		if res.Status != InputFailed || res.Denial == nil || res.Denial.Code != CodeInputBlocked {
			t.Fatalf("want failed inputBlocked, got %+v", res)
		}
		w.send.respond = nil
		res = sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
		if res.Status != InputNotDispatched || res.Denial.Code != CodeInputBlocked {
			t.Fatalf("the block must be sticky: %+v", res)
		}
		if len(w.send.batches()) != 1 {
			t.Fatalf("no second send after the block: %d", len(w.send.batches()))
		}
		sess.Close()
	})
}

// Step-level drag premises are re-measured and hit-tested at the point
// that will actually be inserted. The watcher stays out of these cases:
// each failure must be caught by the next step, not by an observation
// tick.
func TestWinDragStepPremises(t *testing.T) {
	drag := func() InputOp {
		return InputOp{Kind: InputDrag, Geometry: 1, At: image.Point{3, 5}, To: image.Point{3, 105},
			Steps: 4, Duration: 40 * time.Millisecond}
	}

	t.Run("client area moves one pixel between steps", func(t *testing.T) {
		w := newWinWorld(t)
		w.adapter.WatchEvery = time.Hour
		sess := w.openReady(t)
		w.adapter.Sleep = func(time.Duration) {}
		// The first move is inserted elsewhere; then the client origin
		// moves by one pixel while the watcher is idle. The old cached
		// precheck kept version 1 and inserted the remaining moves.
		w.send.respond = func(call int, events []windows.InputEvent) (int, bool, error) {
			if call == 1 {
				w.geo.setOrigin(11, 20)
			}
			return len(events), false, nil
		}
		res := sess.Dispatch(drag())
		if res.Status != InputPartial || !res.Aborted {
			t.Fatalf("drag after a one-pixel move: %+v, want partial aborted", res)
		}
		if res.Denial == nil || res.Denial.Code != CodeStaleGeometry {
			t.Fatalf("denial = %+v, want staleGeometry", res.Denial)
		}
		if got := len(w.send.batches()); got != 3 { // press + first move + release
			t.Fatalf("batches = %d %+v, want no moves after the geometry change", got, w.send.batches())
		}
		sess.Close()
	})

	t.Run("only the next move point is occluded", func(t *testing.T) {
		w := newWinWorld(t)
		w.adapter.WatchEvery = time.Hour
		sess := w.openReady(t)
		w.adapter.Sleep = func(time.Duration) {}
		// Image (3,55) is the second interpolated move and maps to screen
		// (13,75). The press point (13,25) and destination stay clear.
		w.send.respond = func(call int, events []windows.InputEvent) (int, bool, error) {
			if call == 1 {
				w.fg.mu.Lock()
				w.fg.hits = map[windows.PixelPoint]windows.HWND{{X: 13, Y: 75}: 55}
				w.fg.mu.Unlock()
			}
			return len(events), false, nil
		}
		res := sess.Dispatch(drag())
		if res.Status != InputPartial || !res.Aborted {
			t.Fatalf("drag over the covered point: %+v, want partial aborted", res)
		}
		if res.Denial == nil || res.Denial.Code != CodePositionOutside {
			t.Fatalf("denial = %+v, want positionOutside", res.Denial)
		}
		if got := len(w.send.batches()); got != 3 {
			t.Fatalf("batches = %d %+v, want the first move and no more", got, w.send.batches())
		}
		sess.Close()
	})

	t.Run("gate closes inside the step precheck", func(t *testing.T) {
		w := newWinWorld(t)
		w.adapter.WatchEvery = time.Hour
		sess := w.openReady(t)
		w.adapter.Sleep = func(time.Duration) {}
		armed := false
		w.fg.mu.Lock()
		w.fg.onForeground = func() {
			if armed {
				armed = false
				w.gate.set(false)
			}
		}
		w.fg.mu.Unlock()
		w.send.respond = func(call int, events []windows.InputEvent) (int, bool, error) {
			if call == 0 {
				armed = true
			}
			return len(events), false, nil
		}
		res := sess.Dispatch(drag())
		if res.Status != InputPartial || !res.Aborted {
			t.Fatalf("drag with the gate closed by the precheck: %+v, want partial aborted", res)
		}
		batches := w.send.batches()
		if len(batches) != 2 { // press + release
			t.Fatalf("batches = %d %+v; a move slipped past the closed gate", len(batches), batches)
		}
		if len(batches[1]) != 1 || batches[1][0].Kind != windows.EventMouseUp {
			t.Fatalf("the release is not the second batch: %+v", batches[1])
		}
		sess.Close()
	})

	t.Run("blocked abort release keeps both diagnostics and the ledger", func(t *testing.T) {
		w := newWinWorld(t)
		w.adapter.WatchEvery = time.Hour
		sess := w.openReady(t)
		w.adapter.Sleep = func(time.Duration) {}
		w.send.respond = func(call int, events []windows.InputEvent) (int, bool, error) {
			switch call {
			case 1:
				w.fg.set(999) // focus lost after the first move
			case 2:
				return 0, true, nil // the abort release is refused
			}
			return len(events), false, nil
		}
		res := sess.Dispatch(drag())
		if res.Status != InputPartial || !res.Aborted {
			t.Fatalf("aborted drag with a refused release: %+v, want partial aborted", res)
		}
		if res.Denial == nil || res.Denial.Code != CodeFocusLost {
			t.Fatalf("denial = %+v, want the original focusLost", res.Denial)
		}
		if res.ReleaseFault == nil || res.ReleaseFault.Code != CodeInputBlocked {
			t.Fatalf("release fault = %+v, want inputBlocked", res.ReleaseFault)
		}
		if res.EventsPlanned != 4 || res.EventsPosted != 3 {
			t.Fatalf("event accounting = %d/%d, want 3 of 4", res.EventsPosted, res.EventsPlanned)
		}
		winSess, ok := sess.(*winSession)
		if !ok {
			t.Fatalf("session type %T", sess)
		}
		if held := winSess.actor.Held(); len(held) != 1 {
			t.Fatalf("the refused release must stay ledgered: %+v", held)
		}
		// Close retries the release and reports the retry's outcome.
		rep := sess.Close()
		if len(rep.Releases) != 1 || !rep.Releases[0].Released || rep.Err != nil {
			t.Fatalf("close release = %+v err=%v, want the retry to insert it", rep.Releases, rep.Err)
		}
		if held := winSess.actor.Held(); len(held) != 0 {
			t.Fatalf("the retried release must clear the ledger: %+v", held)
		}
	})
}

// The drag's first batch shares the live-premise and permission checks of
// the interpolated steps. A premise lost during the entry check must leave
// the operation notDispatched with zero inserted events and nothing to
// release; the old entry precheck trusted the cached geometry and pressed
// first.
func TestWinDragFirstBatchPremises(t *testing.T) {
	drag := func() InputOp {
		return InputOp{Kind: InputDrag, Geometry: 1, At: image.Point{3, 5}, To: image.Point{3, 105},
			Steps: 4, Duration: 40 * time.Millisecond}
	}
	// setup returns a ready session whose third foreground read — the one
	// inside the actor's start-point check — runs fn. The two earlier reads
	// are the adapter's dispatch observation and its precheck.
	setup := func(t *testing.T, fn func(*winWorld)) (*winWorld, Session, *bool) {
		t.Helper()
		w := newWinWorld(t)
		w.adapter.WatchEvery = time.Hour
		sess := w.openReady(t)
		w.adapter.Sleep = func(time.Duration) {}
		calls := 0
		fired := false
		w.fg.mu.Lock()
		w.fg.onForeground = func() {
			calls++
			if calls == 3 {
				fired = true
				fn(w)
			}
		}
		w.fg.mu.Unlock()
		return w, sess, &fired
	}
	requireStartRefused := func(t *testing.T, w *winWorld, sess Session, res InputResult, code string) {
		t.Helper()
		if res.Status != InputNotDispatched || res.Aborted {
			t.Fatalf("result = %+v, want notDispatched before the press", res)
		}
		if res.Denial == nil || res.Denial.Code != code {
			t.Fatalf("denial = %+v, want %s", res.Denial, code)
		}
		if res.EventsPlanned != 0 || res.EventsPosted != 0 {
			t.Fatalf("event counts = %d/%d, want none", res.EventsPosted, res.EventsPlanned)
		}
		if batches := w.send.batches(); len(batches) != 0 {
			t.Fatalf("a refused first batch inserted events: %+v", batches)
		}
		winSess, ok := sess.(*winSession)
		if !ok {
			t.Fatalf("session type %T", sess)
		}
		if held := winSess.actor.Held(); len(held) != 0 {
			t.Fatalf("a refused first batch ledgered a press: %+v", held)
		}
		sess.Close()
	}

	t.Run("client area moves one pixel during the entry check", func(t *testing.T) {
		w, sess, fired := setup(t, func(w *winWorld) { w.geo.setOrigin(11, 20) })
		res := sess.Dispatch(drag())
		if !*fired {
			t.Fatal("the fixture did not reach the actor's start-point check")
		}
		requireStartRefused(t, w, sess, res, CodeStaleGeometry)
	})

	t.Run("permission closes during the entry check", func(t *testing.T) {
		w, sess, fired := setup(t, func(w *winWorld) { w.gate.set(false) })
		res := sess.Dispatch(drag())
		if !*fired {
			t.Fatal("the fixture did not reach the actor's start-point check")
		}
		requireStartRefused(t, w, sess, res, CodePermitClosed)
	})

	t.Run("start point becomes occluded during the entry check", func(t *testing.T) {
		w, sess, fired := setup(t, func(w *winWorld) {
			w.fg.mu.Lock()
			w.fg.hits = map[windows.PixelPoint]windows.HWND{{X: 13, Y: 25}: 55}
			w.fg.mu.Unlock()
		})
		res := sess.Dispatch(drag())
		if !*fired {
			t.Fatal("the fixture did not reach the actor's start-point check")
		}
		requireStartRefused(t, w, sess, res, CodePositionOutside)
	})
}

// W5: the hotkey trigger reaches OnStop and close tears everything down.
func TestWinHotkeyAndClose(t *testing.T) {
	w := newWinWorld(t)
	sess := w.openReady(t)

	// The hotkey fires: the manager delivers the trigger, the stop entry
	// runs (the kernel's stop is the app's idempotent entry, wired by
	// the caller).
	w.fg.set(999) // simulate the user switching away; irrelevant here
	w.fg.set(gameHwnd)
	if mgr := sess.(*winSession); mgr != nil {
		_ = mgr
	}
	// Deliver through the manager the adapter created.
	sessWin, ok := sess.(*winSession)
	if !ok {
		t.Fatalf("session type %T", sess)
	}
	sessWin.hotkey.DeliverTrigger()
	if w.stops != 1 {
		t.Fatalf("the hotkey trigger must reach OnStop, got %d", w.stops)
	}

	rep := sess.Close()
	if !rep.CaptureStopped || !rep.Drained || !rep.Released {
		t.Fatalf("windows close facts: %+v", rep)
	}
	if rep.HotkeyErr != nil || rep.Err != nil {
		t.Fatalf("clean close errors: %+v", rep)
	}
	if w.hotkey.registered() {
		t.Fatal("the hotkey must be unregistered")
	}
	// Dispatch after close is refused and sends nothing.
	res := sess.Dispatch(InputOp{Kind: InputClick, Geometry: 1, At: image.Point{3, 5}})
	if res.Status != InputNotDispatched || res.Denial.Code != CodeCaptureStopped {
		t.Fatalf("post-close dispatch: %+v", res)
	}
	// The watcher stops with the close: later faults are not delivered.
	w.fg.set(999)
	time.Sleep(50 * time.Millisecond)
	if n := w.faultCount(CodeFocusLost); n != 0 {
		t.Fatalf("no watcher faults after close, got %d", n)
	}
	// A second close is a no-op returning the same facts.
	rep2 := sess.Close()
	if rep2.CaptureStopped != rep.CaptureStopped {
		t.Fatalf("close must be idempotent: %+v", rep2)
	}
}

func TestWinCloseClosesInputBeforeWaitingForWatcher(t *testing.T) {
	w := newWinWorld(t)
	session, err := w.adapter.Open(context.Background(), w.config())
	if err != nil {
		t.Fatal(err)
	}
	s := session.(*winSession)
	s.actor.Permit()
	if s.actor.Closed() {
		t.Fatal("the actor did not accept input before close")
	}
	// Represent a watcher that is still finishing its last observation.
	s.watchStarted = true
	closed := make(chan CloseReport, 1)
	go func() { closed <- s.Close() }()
	<-s.watchStop
	wasClosed := s.actor.Closed()
	close(s.watchDone)
	if rep := <-closed; rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if !wasClosed {
		t.Fatal("Close left the actor open while waiting for the watcher")
	}
}

// The watcher reports premise faults once during the session.
func TestWinWatcherReportsFaults(t *testing.T) {
	w := newWinWorld(t)
	sess := w.openReady(t)
	defer sess.Close()
	w.fg.set(999)
	waitFor(t, 2*time.Second, "focusLost", func() bool { return w.faultCount(CodeFocusLost) > 0 })
	time.Sleep(50 * time.Millisecond)
	if n := w.faultCount(CodeFocusLost); n != 1 {
		t.Fatalf("focusLost delivered %d times, want 1", n)
	}
}

// Discovery (P-01): the adapter enumerates the game client's visible
// windows by process image name, lists two installations as two
// candidates, and never reads a window title.
func TestWinDiscoverTargets(t *testing.T) {
	w := newWinWorld(t)
	started := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds,
		&fakeWnd{hwnd: 0xB0ABF, pid: gamePID, visible: false, className: "MSCTFIME UI", title: "Default IME"},
		&fakeWnd{hwnd: 0xB0AC0, pid: 7777, visible: true, className: "UnityWndClass", title: "Second install"},
	)
	w.win.mu.Unlock()
	w.procs.mu.Lock()
	w.procs.byPID[7777] = fakeProcInfo{path: `D:\Other\ZenlessZoneZero.exe`, started: started}
	w.procs.mu.Unlock()

	result, err := w.adapter.DiscoverTargets()
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(result.Candidates) != 2 {
		t.Fatalf("want the two visible installations, got %+v", result)
	}
	if result.Candidates[0].Handle != uintptr(gameHwnd) || result.Candidates[0].PID != uint32(gamePID) ||
		result.Candidates[0].ExecutablePath != gameExe || result.Candidates[0].ProcessStartedAt.IsZero() {
		t.Fatalf("first candidate: %+v", result.Candidates[0])
	}
	if result.Candidates[1].ExecutablePath != `D:\Other\ZenlessZoneZero.exe` {
		t.Fatalf("second candidate keeps its own path: %+v", result.Candidates[1])
	}
	if result.AccessDeniedWindows != 0 || result.UnreadableGameWindows != 0 {
		t.Fatalf("unexpected unreadable count: %+v", result)
	}
	w.win.mu.Lock()
	titles := w.win.titleReads
	w.win.mu.Unlock()
	if titles != 0 {
		t.Fatalf("discovery read %d window titles; it must not read them", titles)
	}
}

// M1/M1′ at the adapter: only a denied window whose image name is the game
// counts, and an already-elevated youkai gets the generic unreadable count
// instead of the administrator hint.
func TestWinDiscoverTargetsCountsAccessDenied(t *testing.T) {
	w := newWinWorld(t)
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds,
		&fakeWnd{hwnd: 0xB0AC0, pid: 8888, visible: true, className: "UnityWndClass", title: "绝区零"},
		// Another elevated Unity game: the shared class alone must not count.
		&fakeWnd{hwnd: 0xB0AC1, pid: 9999, visible: true, className: "UnityWndClass", title: "原神"},
	)
	w.win.mu.Unlock()
	w.procs.mu.Lock()
	w.procs.byPID[8888] = fakeProcInfo{err: windows.ErrProcessAccessDenied, imageName: "ZenlessZoneZero.exe"}
	w.procs.byPID[9999] = fakeProcInfo{err: windows.ErrProcessAccessDenied, imageName: "GenshinImpact.exe"}
	w.procs.mu.Unlock()

	result, err := w.adapter.DiscoverTargets()
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	// The existing game window is still readable and remains a candidate;
	// the unreadable game window is only a hint.
	if len(result.Candidates) != 1 || result.Candidates[0].Handle != uintptr(gameHwnd) {
		t.Fatalf("candidates = %+v, want the readable game window", result.Candidates)
	}
	if result.AccessDeniedWindows != 1 || result.UnreadableGameWindows != 0 {
		t.Fatalf("lower-integrity denial: %+v, want one elevation hint and no unreadable", result)
	}

	// The same denial while youkai is already elevated is not an elevation
	// mismatch: it becomes the generic unreadable count.
	w.integrity.self = windows.IntegrityHigh
	result, err = w.adapter.DiscoverTargets()
	if err != nil {
		t.Fatalf("discover while elevated: %v", err)
	}
	if result.AccessDeniedWindows != 0 || result.UnreadableGameWindows != 1 {
		t.Fatalf("elevated denial: %+v, want one unreadable and no elevation hint", result)
	}
}

// A confirmed handle locks exactly that window, and a stale handle fails
// closed instead of locking another window of the same executable.
func TestWinOpenConfirmedHandleHint(t *testing.T) {
	w := newWinWorld(t)
	const second = windows.HWND(9)
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds, &fakeWnd{
		hwnd: second, pid: gamePID, visible: true, className: "UnityWndClass", title: "绝区零",
	})
	w.win.mu.Unlock()
	w.fg.set(second)

	cfg := w.config()
	cfg.Target.HandleHint = uintptr(second)
	cfg.Target.PIDHint = uint32(gamePID)
	cfg.Target.ProcessStartedAtHint = w.started
	sess, err := w.adapter.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open with the confirmed handle: %v", err)
	}
	if info := sess.Target(); info.HWND != uintptr(second) {
		t.Fatalf("locked hwnd %d, want the confirmed %d", info.HWND, second)
	}
	sess.Close()

	stale := w.config()
	stale.Target.HandleHint = 0xDEAD
	_, err = w.adapter.Open(context.Background(), stale)
	var f *Fault
	if !errors.As(err, &f) || f.Code != CodeTargetNotFound || f.Class != ClassSetup {
		t.Fatalf("a vanished confirmed window must report targetNotFound, got %v", err)
	}
	if w.hotkey.registered() {
		t.Fatal("the hotkey must be unregistered on rollback")
	}

	// L2: a handle whose process instance changed is stale too, even
	// though the handle and path still match.
	recycled := w.config()
	recycled.Target.HandleHint = uintptr(second)
	recycled.Target.PIDHint = uint32(gamePID) + 1
	recycled.Target.ProcessStartedAtHint = w.started
	_, err = w.adapter.Open(context.Background(), recycled)
	if !errors.As(err, &f) || f.Code != CodeTargetNotFound {
		t.Fatalf("a recycled handle must report targetNotFound, got %v", err)
	}
}

// TestWinObserveLogsForeignForeground pins the focusLost diagnostic: the line
// names the foreground window's class and executable file name, never its
// caption or full path, and polling writes it once per change.
func TestWinObserveLogsForeignForeground(t *testing.T) {
	const (
		shellHwnd = windows.HWND(0x51)
		otherHwnd = windows.HWND(0x52)
		shellPID  = windows.ProcessID(5100)
	)
	w := newWinWorld(t)
	// The session watcher would otherwise observe and log on its own
	// goroutine while this test reads the buffer without a lock.
	w.adapter.WatchEvery = time.Hour
	sess := w.openReady(t)
	defer sess.Close()
	var logs bytes.Buffer
	w.adapter.Log = log.New(&logs, "", 0)
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds,
		&fakeWnd{hwnd: shellHwnd, pid: shellPID, visible: true, className: "Shell_TrayWnd", title: "private caption"},
		&fakeWnd{hwnd: otherHwnd, pid: 5200, visible: true, className: "OtherClass", title: "private other caption"})
	w.win.titleReads = 0
	w.win.mu.Unlock()
	w.procs.mu.Lock()
	w.procs.byPID[shellPID] = fakeProcInfo{path: `C:\Users\private\explorer.exe`, started: w.started}
	w.procs.mu.Unlock()

	setForeground := func(hwnd windows.HWND) {
		t.Helper()
		w.fg.mu.Lock()
		w.fg.foreground = hwnd
		w.fg.mu.Unlock()
		if _, err := sess.Observe(); err != nil {
			t.Fatalf("observe: %v", err)
		}
	}
	count := func(fragment string) int { return strings.Count(logs.String(), fragment) }
	shellLine := fmt.Sprintf(`foreground: hwnd %d class "Shell_TrayWnd" process "explorer.exe" holds the foreground; target hwnd %d`, shellHwnd, gameHwnd)

	setForeground(shellHwnd)
	setForeground(shellHwnd)
	if got := count(shellLine); got != 1 {
		t.Fatalf("lines for a held foreign foreground = %d, want 1:\n%s", got, logs.String())
	}

	// A different window and a moment with no foreground are new facts. An
	// unnameable process still logs the hwnd and class.
	setForeground(otherHwnd)
	if got := count(fmt.Sprintf(`foreground: hwnd %d class "OtherClass" process ""`, otherHwnd)); got != 1 {
		t.Fatalf("lines for an unnameable process = %d, want 1:\n%s", got, logs.String())
	}
	setForeground(0)
	if got := count("foreground: no window holds the foreground"); got != 1 {
		t.Fatalf("lines for no foreground = %d, want 1:\n%s", got, logs.String())
	}

	// Regaining the foreground writes nothing, and losing it to the same
	// window again is a new event.
	setForeground(shellHwnd)
	before := count("foreground:")
	setForeground(gameHwnd)
	if got := count("foreground:"); got != before {
		t.Fatalf("regaining the foreground logged a line:\n%s", logs.String())
	}
	setForeground(shellHwnd)
	if got := count(shellLine); got != 3 {
		t.Fatalf("shell lines after losing the foreground again = %d, want 3:\n%s", got, logs.String())
	}

	// The privacy guard applies to every branch above, including an
	// unnameable process and a window whose caption also says "private".
	if strings.Contains(logs.String(), "private") {
		t.Fatalf("the line leaks a caption or path:\n%s", logs.String())
	}
	w.win.mu.Lock()
	titleReads := w.win.titleReads
	w.win.mu.Unlock()
	if titleReads != 0 {
		t.Fatalf("title reads = %d, want 0", titleReads)
	}
}

// A lost target is not a foreign foreground: the observation stops before it
// reads the foreground, so it must not write the no-foreground line for a
// handle that no longer names the locked target.
func TestWinObserveLostTargetLogsNoForeground(t *testing.T) {
	w := newWinWorld(t)
	w.adapter.WatchEvery = time.Hour
	sess := w.openReady(t)
	defer sess.Close()
	var logs bytes.Buffer
	w.adapter.Log = log.New(&logs, "", 0)

	// Another window owns the foreground while the target disappears.
	w.fg.set(windows.HWND(0x53))
	w.win.mu.Lock()
	w.win.wnds[0].gone = true
	w.win.mu.Unlock()

	obs, err := sess.Observe()
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	var targetLost bool
	for _, p := range obs.Problems {
		if p.Code == CodeTargetLost {
			targetLost = true
		}
	}
	if obs.Ready || !targetLost {
		t.Fatalf("a vanished target must report targetLost: %+v", obs)
	}
	if strings.Contains(logs.String(), "foreground:") {
		t.Fatalf("a lost target logged a foreground line:\n%s", logs.String())
	}
}

// TestWinObserveEscapesForegroundClass pins the quoted formatting: a window
// class is arbitrary text from another process, so it must not be able to end
// the diagnostic line or forge a new one.
func TestWinObserveEscapesForegroundClass(t *testing.T) {
	const hostileHwnd = windows.HWND(0x54)
	w := newWinWorld(t)
	w.adapter.WatchEvery = time.Hour
	sess := w.openReady(t)
	defer sess.Close()
	var logs bytes.Buffer
	w.adapter.Log = log.New(&logs, "", 0)
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds, &fakeWnd{
		hwnd: hostileHwnd, pid: 5400, visible: true, className: "Evil\nClass",
	})
	w.win.mu.Unlock()
	w.fg.set(hostileHwnd)

	if _, err := sess.Observe(); err != nil {
		t.Fatalf("observe: %v", err)
	}
	out := strings.TrimSuffix(logs.String(), "\n")
	if strings.Contains(out, "\n") || !strings.Contains(out, `class "Evil\nClass"`) {
		t.Fatalf("the class control character was not escaped: %q", out)
	}
}

// TestWinDiscoverTargetsDeduplicatesDenialLog pins the readiness page's
// ten-second re-check against a flooding diagnostic log: the same denial
// state is logged once, and a new state logs again.
func TestWinDiscoverTargetsDeduplicatesDenialLog(t *testing.T) {
	w := newWinWorld(t)
	var logs bytes.Buffer
	w.adapter.Log = log.New(&logs, "", 0)
	denied := &fakeWnd{hwnd: 0xB0AC0, pid: 8888, visible: true, className: "UnityWndClass", title: "绝区零"}
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds, denied)
	w.win.mu.Unlock()
	w.procs.mu.Lock()
	w.procs.byPID[8888] = fakeProcInfo{err: windows.ErrProcessAccessDenied, imageName: "ZenlessZoneZero.exe"}
	w.procs.mu.Unlock()

	for i := 0; i < 3; i++ {
		if _, err := w.adapter.DiscoverTargets(); err != nil {
			t.Fatalf("discover %d: %v", i, err)
		}
	}
	if got := strings.Count(logs.String(), "unreadable game windows"); got != 1 {
		t.Fatalf("denial log lines = %d after three passes, want 1:\n%s", got, logs.String())
	}

	// The window disappears: the state resets, and the same denial later
	// is a new event worth one line.
	w.win.mu.Lock()
	w.win.wnds = w.win.wnds[:1]
	w.win.mu.Unlock()
	if _, err := w.adapter.DiscoverTargets(); err != nil {
		t.Fatalf("discover after the denial cleared: %v", err)
	}
	w.win.mu.Lock()
	w.win.wnds = append(w.win.wnds, denied)
	w.win.mu.Unlock()
	if _, err := w.adapter.DiscoverTargets(); err != nil {
		t.Fatalf("discover after the denial returned: %v", err)
	}
	if got := strings.Count(logs.String(), "unreadable game windows"); got != 2 {
		t.Fatalf("denial log lines = %d after a cleared and returned denial, want 2:\n%s", got, logs.String())
	}
}
