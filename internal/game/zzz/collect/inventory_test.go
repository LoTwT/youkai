package collect_test

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/game/zzz/collect"
	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/platform/platformfake"
	"github.com/LoTwT/youkai/internal/scan"
)

// The traversal tests (T-series): the single-page Inventory state machine
// driven end to end through the real scan kernel, the collect controller
// and a scripted macOS cloud game. The fake renders real 1920×1080 frames
// in the calibrated regions; the production pixel matcher decodes them, so
// every verdict the machine acts on comes from frame pixels.

type pageKind int

const (
	pageWarehouse pageKind = iota
	pagePanel
	pageUnknown
)

// scriptedGame is a scriptable fake of the ZZZ drive-disc warehouse as
// the macOS cloud client shows it: one frame carries the list, the detail
// pane and the wheel. items is the global occupancy list in reading order;
// the viewport is the first visible global row.
type scriptedGame struct {
	mu sync.Mutex

	layout     collect.Layout
	rows, cols int
	// lists holds each wheel position's items in reading order; lists[0]
	// is position 1. newScriptedGame fills position 1 only, so a test that
	// wants several populated positions calls setList.
	lists [6][]bool
	// viewport and selected are the current position's state.
	viewport int
	selected int // current position's global index; -1 none
	// viewportByPos and selectedByPos persist each position's state
	// across wheel switches, as the game does.
	viewportByPos [6]int
	selectedByPos [6]int
	// detailGlobal is the detail pane's content key; -1 unpopulated.
	detailGlobal int

	// the scene
	page   pageKind
	wheel  int
	filter string // clear, active, unknown

	// scripting knobs (see the tests that set them)
	frameInterval     time.Duration
	reuseIdle         bool // serve Reused frames when nothing changed
	effectLag         int  // frame calls until a click's selection shows
	detailLagExtra    int  // extra frame calls until the detail shows
	ignoreClicks      int  // clicks that silently do nothing
	ignoreWheelClicks int  // wheel clicks that silently do nothing
	clickOpensSlot    int  // >=0: clicking any slot selects this visible slot
	clickOpensUnknown bool // the click makes the page undecidable
	scrollRows        int  // rows per advance drag; 0 means 4
	scrollStuck       bool // the advance drag does not move the list
	scrollJump        int  // non-zero: the advance drag jumps this many rows
	topStuck          bool // the top fling does not move the list
	topJumpRows       int  // non-zero: the top fling moves up this many rows
	// falseTopViewport makes the scrollbar claim the top while the list is
	// still at or above this non-zero viewport, modelling a stale thumb
	// during a cloud-video animation.
	falseTopViewport int
	// sClickDoesNothing makes every S rarity click a no-op;
	// sClickDoesNothingAt does so only at one wheel position. The funnel
	// then stays clear after the panel closes.
	sClickDoesNothing   bool
	sClickDoesNothingAt int
	// ignoreWheelClicksAt silently ignores every wheel click targeting that
	// position (0 = never), modelling one position that cannot be switched
	// to while the rest stay healthy.
	ignoreWheelClicksAt int
	// failCloseAtOpen makes the close control of the Nth panel open (1-based)
	// refuse for the retry bound, leaving that position's verified panel
	// open. Later panels and a recovery close work normally.
	failCloseAtOpen int
	failCloseLeft   int
	panelOpens      int
	// filterButtonDoesNothingAt makes the funnel click a no-op at that
	// wheel position, so the panel never opens there.
	filterButtonDoesNothingAt int
	// filterClickMakesUnknownAt turns the page undecidable when the funnel
	// is clicked at that wheel position.
	filterClickMakesUnknownAt int
	// resetClosesPanelAt closes the panel when reset is clicked at that
	// wheel position, modelling a panel that unexpectedly disappears.
	resetClosesPanelAt int
	resetDoesNothingAt int
	// sClosesPanelAt closes the panel when S is clicked at that wheel
	// position.
	sClosesPanelAt int
	// sClickMakesUnknownAt turns the page undecidable when S is clicked at
	// that wheel position.
	sClickMakesUnknownAt int
	// wheelAfterAdvance changes the wheel to this position when the next
	// advance drag is dispatched (0 = never), modelling someone operating
	// the game during the scan.
	wheelAfterAdvance int
	// wheelAfterPanelClose changes the wheel to this position when the next
	// panel close takes effect (0 = never), modelling someone switching the
	// wheel while the panel covered it.
	wheelAfterPanelClose int
	// wheelAfterTopDrag changes the wheel to this position when the next top
	// drag is dispatched (0 = never), modelling someone switching the wheel
	// during the return to top. wheelAfterTopDragViewport is the target
	// position's viewport after the change (mid-list keeps the top
	// confirmation from succeeding).
	wheelAfterTopDrag         int
	wheelAfterTopDragViewport int
	// resetMakesUnknown makes the panel page undecidable after the reset.
	resetMakesUnknown bool
	// sSelected is the panel's S rarity selection. It is test state only:
	// the current layout has no calibrated pixel probe for this control.
	sSelected        bool
	scrollExtraRows  int // >0: the advance drag keeps moving this many more rows
	scrollExtraDelay int // frame calls between the two displacement stages (default 2)
	// respectDispatchCursor serves the pre-action frame to any Frame request
	// whose After predates the last dispatch's FinishedAt. The real platform
	// uses the same contract; the production traversal must never ask with
	// an earlier lower bound.
	respectDispatchCursor bool
	sameDetail            bool // a new selection keeps the old detail content
	detailFlashFrames     int  // >0: a click briefly shows a distinct detail before the target's own
	detailFlicker         bool // the detail content alternates every frame
	qualityUnknown        bool // no gold badge (A/B/unknown rarity)
	substatsUnknown       bool // the fourth row's value column is between tiers
	substats4             bool // four substat rows (default true)
	forceBottom           bool // the scrollbar claims the end while mid-list
	geometryAfter         int  // 0: never; else serve geometry 2 from this frame call on
	abortScrollDrag       bool // the next advance drag reports Aborted
	denyNextDispatch      bool // the next dispatch is refused
	content               image.Rectangle

	// records
	ops               []platform.InputOp
	frameCalls        int
	slotClicks        int
	pending           []pendingEffect
	lastFrame         platform.Frame
	lastSignature     string
	nextID            uint64
	preActionFrame    platform.Frame
	actionFinishedAt  time.Time
	staleFramesServed int
	// detailKeys maps an item's global index to its rendered detail
	// content. Two items may share a key, modelling adjacent discs whose
	// detail pixels are identical. An absent key renders the global index
	// itself, the original behavior.
	detailKeys map[int]int
	// detailTint adds a small grayscale offset to one band of every detail
	// line for the given item, modelling a pane whose comparison with a
	// same-key neighbour falls between the calibrated same and different
	// thresholds instead of deciding either way.
	detailTint map[int]int
	// flickerGlobals makes the detail of the given items alternate every
	// frame, so its comparison never holds a stable run.
	flickerGlobals map[int]bool
	// ignoreSlotClickAt silently ignores the Nth grid click (1-based,
	// counting every position). It models one click that verifiably did
	// nothing at a chosen point in the sequence.
	ignoreSlotClickAt int
}

type pendingEffect struct {
	dueAt int
	apply func(*scriptedGame)
}

func newScriptedGame(items ...bool) *scriptedGame {
	l := collect.MacCloudLayout()
	if len(items) == 0 {
		items = make([]bool, l.Rows*l.Columns)
		for i := range items {
			items[i] = true
		}
	}
	g := &scriptedGame{
		layout:         l,
		rows:           l.Rows,
		cols:           l.Columns,
		page:           pageWarehouse,
		wheel:          1,
		filter:         "clear",
		selected:       -1,
		detailGlobal:   -1,
		clickOpensSlot: -1,
		substats4:      true,
		frameInterval:  time.Millisecond,
		content:        l.Content,
	}
	g.lists[0] = append([]bool(nil), items...)
	for i := range g.selectedByPos {
		g.selectedByPos[i] = -1
	}
	return g
}

// setList replaces one wheel position's items (pos is 1..6).
func (g *scriptedGame) setList(pos int, items []bool) {
	g.lists[pos-1] = append([]bool(nil), items...)
}

// list returns the current position's items.
func (g *scriptedGame) list() []bool {
	if g.wheel < 1 || g.wheel > 6 {
		return nil
	}
	return g.lists[g.wheel-1]
}

func (g *scriptedGame) selectInitially(global int) {
	g.selected = global
	g.detailGlobal = global
	g.selectedByPos[g.wheel-1] = global
}

// detailKey returns the rendered detail content for a selected item.
func (g *scriptedGame) detailKey(global int) int {
	if global >= 0 {
		if key, ok := g.detailKeys[global]; ok {
			return key
		}
	}
	return global
}

func (g *scriptedGame) maxTop() int {
	if g.globalRows() <= g.rows {
		return 0
	}
	return g.globalRows() - g.rows
}

func (g *scriptedGame) globalRows() int {
	n := (len(g.list()) + g.cols - 1) / g.cols
	if n < g.rows {
		n = g.rows
	}
	return n
}

func (g *scriptedGame) globalForSlot(slot int) int {
	return (g.viewport+slot/g.cols)*g.cols + slot%g.cols
}

func (g *scriptedGame) occupied(global int) bool {
	list := g.list()
	return global >= 0 && global < len(list) && list[global]
}

func (g *scriptedGame) observe() (platform.Observation, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	geo := platform.GeometryVersion(1)
	if g.geometryAfter > 0 && g.frameCalls >= g.geometryAfter {
		geo = 2
	}
	return platform.Observation{At: time.Now(), Ready: true, Geometry: geo}, nil
}

func (g *scriptedGame) frame(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
	if err := ctx.Err(); err != nil {
		return platform.Frame{}, err
	}
	if g.frameInterval > 0 {
		timer := time.NewTimer(g.frameInterval)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return platform.Frame{}, ctx.Err()
		case <-timer.C:
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.respectDispatchCursor && !g.actionFinishedAt.IsZero() &&
		req.After.Before(g.actionFinishedAt) && g.preActionFrame.Image != nil {
		// The platform may still deliver the pre-action content to a
		// request whose lower bound predates the dispatch. The traversal
		// must never ask that way after an action.
		g.staleFramesServed++
		g.nextID++
		f := g.preActionFrame
		f.ID = g.nextID
		f.ArrivedAt = g.actionFinishedAt.Add(-time.Millisecond)
		f.Reused = false
		return f, nil
	}
	g.frameCalls++
	for len(g.pending) > 0 && g.pending[0].dueAt <= g.frameCalls {
		effect := g.pending[0]
		g.pending = g.pending[1:]
		effect.apply(g)
	}
	geo := platform.GeometryVersion(1)
	if g.geometryAfter > 0 && g.frameCalls >= g.geometryAfter {
		geo = 2
	}
	sig := g.signature(geo)
	if g.lastFrame.Image != nil && sig == g.lastSignature {
		// The content is unchanged: a fresh frame may share the immutable
		// image. This keeps the deadline-bound waits (and their 1920×1080
		// allocations) bounded under the race detector; the admitted
		// observations own distinct images because each item's content
		// changes the signature.
		g.nextID++
		f := g.lastFrame
		f.ID = g.nextID
		f.ArrivedAt = time.Now()
		f.Reused = g.reuseIdle
		g.lastFrame = f
		return f, nil
	}
	img := g.render()
	g.nextID++
	f := platform.Frame{
		ID:        g.nextID,
		Geometry:  geo,
		Image:     img,
		Content:   g.content,
		ArrivedAt: time.Now(),
	}
	g.lastFrame = f
	g.lastSignature = sig
	return f, nil
}

func (g *scriptedGame) signature(geo platform.GeometryVersion) string {
	flicker := 0
	if g.detailFlicker && g.frameCalls%2 == 1 {
		flicker = 1
	}
	if g.detailGlobal >= 0 && g.flickerGlobals[g.detailGlobal] && g.frameCalls%2 == 1 {
		flicker = 1
	}
	detail := g.detailKey(g.detailGlobal)
	tint := 0
	if g.detailGlobal >= 0 {
		tint = g.detailTint[g.detailGlobal]
	}
	// Hash the current position's occupancy so lists with the same length
	// but different contents produce different frames.
	var listHash uint64 = 1469598103934665603
	for _, occupied := range g.list() {
		if occupied {
			listHash ^= 1099511628211
		}
		listHash *= 1099511628211
	}
	return fmt.Sprintf("%d|%d|%s|%d|%d|%d|%d|%d|%d|%v|%v|%v|%v|%v|%v|%x",
		g.page, g.wheel, g.filter, g.viewport, g.selected, detail, tint, flicker, geo,
		g.qualityUnknown, g.substatsUnknown, g.substats4, g.forceBottom, g.content, g.globalRows(), listHash)
}

func (g *scriptedGame) render() *image.RGBA {
	l := g.layout
	img := image.NewRGBA(image.Rectangle{Max: l.Image})
	fill := func(r image.Rectangle, c color.RGBA) {
		r = r.Intersect(img.Bounds())
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	// The filter panel's probes decide the page.
	if g.page == pagePanel {
		for _, probe := range l.PanelOpen {
			fill(probe.At, probe.Colors["open"])
		}
	} else if g.page == pageWarehouse {
		for _, probe := range l.PanelOpen {
			fill(probe.At, probe.Colors["closed"])
		}
	} else {
		fill(l.PanelOpen[0].At, color.RGBA{R: 100, G: 100, B: 100, A: 255})
		fill(l.PanelOpen[1].At, l.PanelOpen[1].Colors["closed"])
	}
	// The funnel is read on warehouse frames only, but a panel frame may
	// still be ambiguous there; render the scripted state.
	switch g.filter {
	case "clear":
		fill(l.Funnel.At, l.Funnel.Colors["clear"])
	case "active":
		fill(l.Funnel.At, l.Funnel.Colors["active"])
	default:
		fill(l.Funnel.At, color.RGBA{R: 100, G: 100, B: 100, A: 255})
	}
	if g.page != pageWarehouse {
		return img
	}
	// The wheel: exactly one position carries the selection color in its
	// four arc probes.
	if g.wheel >= 1 && g.wheel <= 6 {
		for _, arc := range l.WheelArcs {
			fill(arc.Add(l.Wheel[g.wheel-1]), selectionColor)
		}
	}
	// The grid: per-cell occupancy bars, the selected cell's border, and a
	// per-item pattern inside the viewport so the scroll matcher has
	// content that moves with the list.
	for slot := 0; slot < g.rows*g.cols; slot++ {
		global := g.globalForSlot(slot)
		if g.occupied(global) {
			// Fill the whole slot with the item's grayscale pattern: the
			// real cells are visually dense, and a sparse pattern would
			// let a one-row shift fall below the scroll matcher's
			// stationary threshold in the scripted viewport.
			v := uint8(40 + (global*37)%160)
			fill(l.Slots[slot], color.RGBA{R: v, G: v, B: v, A: 255})
			fill(l.BarRect(slot), barColor)
		}
		if g.selected == global {
			fill(l.BorderRect(slot), selectionColor)
		}
	}
	g.renderScrollbar(img)
	g.renderDetail(img)
	return img
}

func (g *scriptedGame) renderScrollbar(img *image.RGBA) {
	track := g.layout.ScrollTrack
	x := track.Min.X
	start, end := track.Min.Y, track.Max.Y-1
	if !g.forceBottom && g.maxTop() > 0 {
		length := track.Dy() * g.rows / g.globalRows()
		if length < 40 {
			length = 40
		}
		start += (track.Dy() - length) * g.viewport / g.maxTop()
		end = start + length - 1
		if end > track.Max.Y-1 {
			end = track.Max.Y - 1
		}
	}
	if g.falseTopViewport > 0 && g.viewport <= g.falseTopViewport {
		start = track.Min.Y
	}
	thumb := color.RGBA{R: 200, G: 200, B: 200, A: 255}
	for y := start; y <= end; y++ {
		img.SetRGBA(x, y, thumb)
	}
}

func (g *scriptedGame) renderDetail(img *image.RGBA) {
	if g.detailGlobal < 0 {
		return
	}
	fill := func(r image.Rectangle, c color.RGBA) {
		r = r.Intersect(img.Bounds())
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	id := g.detailKey(g.detailGlobal)
	tint := g.detailTint[g.detailGlobal]
	if (g.detailFlicker || g.flickerGlobals[g.detailGlobal]) && g.frameCalls%2 == 1 {
		id ^= 0x7F
	}
	// Seven horizontal bands encode the content key. Every band is ink
	// (>60), so the name line is populated for every id, and any two
	// different keys differ by at least one 120-value band — well above the
	// 4.0 Different threshold.
	for _, line := range g.layout.DetailLines {
		h := line.Rect.Dy()
		for b := 0; b < 7; b++ {
			y0 := line.Rect.Min.Y + b*h/7
			y1 := line.Rect.Min.Y + (b+1)*h/7
			v := uint8(80)
			if id&(1<<b) != 0 {
				v = 200
			}
			if b == 0 && tint != 0 {
				n := int(v) + tint
				if n < 0 {
					n = 0
				}
				if n > 255 {
					n = 255
				}
				v = uint8(n)
			}
			fill(image.Rect(line.Rect.Min.X, y0, line.Rect.Max.X, y1), color.RGBA{R: v, G: v, B: v, A: 255})
		}
	}
	if !g.qualityUnknown {
		fill(g.layout.QualityBadge, goldColor)
	}
	switch {
	case g.substatsUnknown:
		fill(g.layout.Substat4Probe, color.RGBA{A: 255})
		r := g.layout.Substat4Probe
		n := 0
		for y := r.Min.Y; y < r.Max.Y && n < 60; y++ {
			for x := r.Min.X; x < r.Max.X && n < 60; x++ {
				img.SetRGBA(x, y, barColor)
				n++
			}
		}
	case g.substats4:
		fill(g.layout.Substat4Probe, barColor)
	default:
		fill(g.layout.Substat4Probe, color.RGBA{A: 255})
	}
}

func (g *scriptedGame) dispatch(op platform.InputOp) platform.InputResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ops = append(g.ops, op)
	now := time.Now()
	if g.denyNextDispatch {
		g.denyNextDispatch = false
		return platform.InputResult{Status: platform.InputNotDispatched,
			Denial: platform.NewFault(platform.CodeFocusLost, "focus lost in the script")}
	}
	if g.abortScrollDrag && op.Kind == platform.InputDrag &&
		op.At.Eq(g.layout.ScrollFrom) && op.To.Eq(g.layout.ScrollTo) {
		g.abortScrollDrag = false
		return platform.InputResult{Status: platform.InputPartial, Aborted: true,
			EventsPlanned: 12, EventsPosted: 5, StartedAt: now, FinishedAt: now}
	}
	g.preActionFrame = g.lastFrame
	g.actionFinishedAt = now
	lag := g.frameCalls + g.effectLag
	switch op.Kind {
	case platform.InputClick:
		if g.page == pagePanel {
			switch {
			case op.At.Eq(g.layout.PanelReset):
				if g.wheel == g.resetDoesNothingAt {
					return posted(now)
				}
				if g.wheel == g.resetClosesPanelAt {
					g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
						g.page = pageWarehouse
						g.filter = "clear"
						g.sSelected = false
					}})
					return posted(now)
				}
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					if g.resetMakesUnknown {
						g.page = pageUnknown
						g.filter = "unknown"
						g.sSelected = false
						return
					}
					g.filter = "clear"
					g.sSelected = false
				}})
			case op.At.Eq(g.layout.PanelS):
				if g.wheel == g.sClickMakesUnknownAt {
					g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
						g.page = pageUnknown
						g.filter = "unknown"
						g.sSelected = false
					}})
					return posted(now)
				}
				if g.wheel == g.sClosesPanelAt {
					g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
						g.page = pageWarehouse
					}})
					return posted(now)
				}
				if !g.sClickDoesNothing && g.wheel != g.sClickDoesNothingAt {
					g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
						g.filter = "active"
						g.sSelected = true
					}})
				}
			case op.At.Eq(g.layout.PanelClose):
				if g.failCloseLeft > 0 {
					g.failCloseLeft--
					return posted(now)
				}
				next := g.wheelAfterPanelClose
				from := g.wheel
				g.wheelAfterPanelClose = 0
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					g.page = pageWarehouse
					if next != 0 {
						g.selectedByPos[from-1] = g.selected
						g.viewportByPos[from-1] = g.viewport
						g.wheel = next
						g.selected = g.selectedByPos[next-1]
						g.viewport = g.viewportByPos[next-1]
						if g.selected >= 0 {
							g.detailGlobal = g.selected
						} else {
							g.detailGlobal = -1
						}
					}
				}})
			}
			return posted(now)
		}
		if g.page != pageWarehouse {
			return posted(now)
		}
		if pos := g.wheelAt(op.At); pos != 0 {
			if g.ignoreWheelClicks > 0 || pos == g.ignoreWheelClicksAt {
				if g.ignoreWheelClicks > 0 {
					g.ignoreWheelClicks--
				}
				return posted(now)
			}
			from := g.wheel
			g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
				g.selectedByPos[from-1] = g.selected
				g.viewportByPos[from-1] = g.viewport
				g.wheel = pos
				g.selected = g.selectedByPos[pos-1]
				g.viewport = g.viewportByPos[pos-1]
				if g.selected >= 0 {
					g.detailGlobal = g.selected
				} else {
					g.detailGlobal = -1
				}
			}})
			return posted(now)
		}
		if op.At.Eq(g.layout.FilterButton) {
			if g.wheel == g.filterClickMakesUnknownAt {
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					g.page = pageUnknown
				}})
				return posted(now)
			}
			if g.wheel == g.filterButtonDoesNothingAt {
				return posted(now)
			}
			g.panelOpens++
			if g.panelOpens == g.failCloseAtOpen {
				g.failCloseLeft = 3 // one attempt plus two retries
			}
			g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
				g.page = pagePanel
			}})
			return posted(now)
		}
		slot, ok := g.slotAt(op.At)
		if !ok {
			return posted(now)
		}
		g.slotClicks++
		if g.ignoreSlotClickAt == g.slotClicks {
			return posted(now)
		}
		if g.clickOpensUnknown {
			g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
				g.page = pageUnknown
			}})
			return posted(now)
		}
		if g.ignoreClicks > 0 {
			g.ignoreClicks--
			return posted(now)
		}
		target := g.globalForSlot(slot)
		if g.clickOpensSlot >= 0 {
			target = g.globalForSlot(g.clickOpensSlot)
		}
		previousDetail := g.detailKey(g.detailGlobal)
		g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
			g.selected = target
		}})
		if g.sameDetail && previousDetail >= 0 {
			return posted(now)
		}
		due := lag
		if g.detailLagExtra > 0 {
			due += g.detailLagExtra
		}
		if g.detailFlashFrames > 0 && previousDetail >= 0 {
			// Model a cloud-video crossfade: the pane briefly shows content
			// unrelated to both the previous and the target disc before the
			// target's own detail arrives.
			flash := previousDetail ^ 0x7F
			g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
				g.detailGlobal = flash
			}})
			if due <= lag {
				due = lag + g.detailFlashFrames
			}
		}
		g.pending = append(g.pending, pendingEffect{dueAt: due, apply: func(g *scriptedGame) {
			g.detailGlobal = target
		}})
	case platform.InputDrag:
		switch {
		case op.At.Eq(g.layout.ScrollFrom) && op.To.Eq(g.layout.ScrollTo):
			if g.scrollStuck {
				return posted(now)
			}
			step := g.scrollRows
			if step == 0 {
				step = 4
			}
			if g.scrollJump != 0 {
				step = g.scrollJump
			}
			target := g.viewport + step
			if target > g.maxTop() {
				target = g.maxTop()
			}
			if target != g.viewport {
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					g.viewport = target
				}})
			}
			if g.scrollExtraRows > 0 {
				extraTarget := target + g.scrollExtraRows
				if extraTarget > g.maxTop() {
					extraTarget = g.maxTop()
				}
				if extraTarget != target {
					delay := g.scrollExtraDelay
					if delay <= 0 {
						delay = 2
					}
					g.pending = append(g.pending, pendingEffect{dueAt: lag + delay, apply: func(g *scriptedGame) {
						g.viewport = extraTarget
					}})
				}
			}
			if g.wheelAfterAdvance != 0 {
				next := g.wheelAfterAdvance
				g.wheelAfterAdvance = 0
				from := g.wheel
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					g.selectedByPos[from-1] = g.selected
					g.viewportByPos[from-1] = g.viewport
					g.wheel = next
					g.selected = g.selectedByPos[next-1]
					g.viewport = g.viewportByPos[next-1]
					if g.selected >= 0 {
						g.detailGlobal = g.selected
					} else {
						g.detailGlobal = -1
					}
				}})
			}
		case op.At.Eq(g.layout.TopFrom) && op.To.Eq(g.layout.TopTo):
			if g.wheelAfterTopDrag != 0 {
				next := g.wheelAfterTopDrag
				nextViewport := g.wheelAfterTopDragViewport
				g.wheelAfterTopDrag = 0
				from := g.wheel
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					g.selectedByPos[from-1] = g.selected
					g.viewportByPos[from-1] = g.viewport
					g.wheel = next
					g.selected = g.selectedByPos[next-1]
					g.viewport = nextViewport
					g.viewportByPos[next-1] = nextViewport
					if g.selected >= 0 {
						g.detailGlobal = g.selected
					} else {
						g.detailGlobal = -1
					}
				}})
			}
			if g.topStuck || g.viewport == 0 {
				return posted(now)
			}
			target := 0
			if g.topJumpRows > 0 {
				target = g.viewport - g.topJumpRows
				if target < 0 {
					target = 0
				}
			}
			if target != g.viewport {
				g.pending = append(g.pending, pendingEffect{dueAt: lag, apply: func(g *scriptedGame) {
					g.viewport = target
				}})
			}
		}
	}
	return posted(now)
}

func posted(now time.Time) platform.InputResult {
	return platform.InputResult{Status: platform.InputPosted, EventsPlanned: 2, EventsPosted: 2,
		StartedAt: now, FinishedAt: now}
}

func (g *scriptedGame) slotAt(p image.Point) (int, bool) {
	for i, r := range g.layout.Slots {
		if p.In(r) {
			return i, true
		}
	}
	return 0, false
}

// wheelAt returns the wheel position (1..6) whose center is p, or 0.
func (g *scriptedGame) wheelAt(p image.Point) int {
	for i, center := range g.layout.Wheel {
		if p.Eq(center) {
			return i + 1
		}
	}
	return 0
}

func (g *scriptedGame) opsSnapshot() []platform.InputOp {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]platform.InputOp(nil), g.ops...)
}

func (g *scriptedGame) filterState() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.filter
}

func (g *scriptedGame) sSelectedState() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sSelected
}

var (
	selectionColor = color.RGBA{R: 224, G: 208, B: 67, A: 255}
	barColor       = color.RGBA{R: 240, G: 240, B: 240, A: 255}
	goldColor      = color.RGBA{R: 255, G: 200, B: 0, A: 255}
)

// ---- the harness ----

type fastRecognizer struct{}

func (fastRecognizer) Recognize(ctx context.Context, task scan.Task, submit scan.Submit) error {
	return submit(task.SessionID, task.Seq, scan.Recognition{Result: task.Observation})
}

type gatedRecognizer struct {
	arrived chan scan.Seq
	release chan struct{}
}

func (r *gatedRecognizer) Recognize(ctx context.Context, task scan.Task, submit scan.Submit) error {
	r.arrived <- task.Seq
	<-r.release
	return submit(task.SessionID, task.Seq, scan.Recognition{Result: task.Observation})
}

type traversalHarness struct {
	t       *testing.T
	game    *scriptedGame
	session *platformfake.Session
	inv     *collect.Inventory
	kernel  *scan.Session
	sink    *recordSink

	Recognizer scan.Recognizer
	Capacity   int
}

// frameClock advances one step per served frame. The scroll wait's budget
// then counts observations rather than matcher wall time, so a slow CI host
// cannot change which candidate the scripted inertia test observes.
type frameClock struct {
	now time.Time
}

func (c *frameClock) Now() time.Time { return c.now }

func (c *frameClock) Advance(step time.Duration) { c.now = c.now.Add(step) }

// useScrollFrameClock drives awaitScroll's budget and frame arrival times from
// served frames instead of wall-clock time, so slow CI hosts cannot time out a
// scroll wait while PixelMatcher.MatchScroll is still running.
func useScrollFrameClock(h *traversalHarness, budget, step time.Duration) {
	clock := &frameClock{now: time.Now()}
	h.inv.ScrollNow = clock.Now
	h.inv.ScrollBudget = budget
	baseFrame := h.session.FrameFn
	h.session.FrameFn = func(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
		clock.Advance(step)
		f, err := baseFrame(ctx, req)
		if err == nil {
			f.ArrivedAt = clock.Now()
		}
		return f, err
	}
}

func newTraversalHarness(t *testing.T, game *scriptedGame) *traversalHarness {
	t.Helper()
	l := collect.MacCloudLayout()
	// Scripted pixels carry no sort label. Focused sort tests inject a
	// positive verdict or opt into the calibrated-label requirement.
	l.SortLabel, l.SortTemplate = image.Rectangle{}, nil
	calibration := collect.MacCloudCalibration()
	if testRace {
		// The race detector instruments the matcher's per-pixel loops; a
		// coarser sampling grid keeps one correspondence search inside the
		// bounded scroll wait without changing the navigation semantics.
		calibration.ScrollStepX = 9
		calibration.ScrollStepY = 8
		calibration.ScrollMinSamples = 500
	}
	session := &platformfake.Session{}
	session.ObserveFn = game.observe
	session.FrameFn = game.frame
	session.DispatchFn = game.dispatch
	h := &traversalHarness{
		t:       t,
		game:    game,
		session: session,
		inv: &collect.Inventory{
			Layout:       l,
			Matcher:      collect.NewPixelMatcher(l, calibration),
			ActionBudget: 300 * time.Millisecond,
			ScrollBudget: 300 * time.Millisecond,
			// Scaled-down scroll timing: the traversal tests run
			// millisecond budgets, so the motion-start floor and the settle
			// window shrink with them instead of stretching every
			// deadline-bound wait to the production profile's seconds.
			ScrollTiming: &collect.ScrollTiming{
				MotionStartBudget:  40 * time.Millisecond,
				SettleBudget:       100 * time.Millisecond,
				SettleObservations: 2,
			},
			StableFrames:     3,
			DetailStableSpan: -1,
			MaxRetries:       2,
			RecheckEvery:     time.Millisecond,
		},
	}
	h.Recognizer = fastRecognizer{}
	h.Capacity = 2
	return h
}

func (h *traversalHarness) start() {
	h.t.Helper()
	port := &platformfake.Port{NewSession: func() *platformfake.Session { return h.session }}
	inv := h.inv
	sink := &recordSink{}
	ctrl := &collect.Controller{
		Port:         port,
		Target:       platform.TargetSpec{BundleID: "com.example.game"},
		Hotkey:       platform.HotkeySpec{Key: platform.KeyS, Ctrl: true, Alt: true},
		Traversal:    func() collect.Traversal { return inv },
		Stop:         func() {},
		ObserveEvery: 2 * time.Millisecond,
	}
	kernel, err := scan.Start(scan.Config{
		ID:         scan.ID("single-page-traversal-test"),
		Capacity:   h.Capacity,
		Workers:    1,
		Controller: ctrl,
		Recognizer: h.Recognizer,
		Deliverer:  sink,
	})
	if err != nil {
		h.t.Fatalf("scan.Start: %v", err)
	}
	h.kernel = kernel
	h.sink = sink
}

func (h *traversalHarness) end() scan.Snapshot {
	h.t.Helper()
	select {
	case <-h.kernel.Done():
	case <-time.After(60 * time.Second):
		ops := h.game.opsSnapshot()
		tail := ops
		if len(tail) > 12 {
			tail = tail[len(tail)-12:]
		}
		h.t.Fatalf("timed out waiting for the session to end; %d ops so far; last: %+v", len(ops), tail)
	}
	return h.kernel.Snapshot()
}

func (h *traversalHarness) endCompleted() scan.Snapshot {
	h.t.Helper()
	snap := h.end()
	if snap.End != scan.EndCompleted {
		h.t.Fatalf("end %s (trigger %+v), want completed", snap.End, snap.Trigger)
	}
	if snap.Trigger != nil && snap.Trigger.Code != scan.CodeVerifiedEnd {
		h.t.Fatalf("a completed walk reports verifiedEnd, got %+v", snap.Trigger)
	}
	return snap
}

func (h *traversalHarness) endFailed(code string) scan.Snapshot {
	h.t.Helper()
	snap := h.end()
	if snap.End != scan.EndFailed {
		h.t.Fatalf("end %s, want failed", snap.End)
	}
	if snap.Trigger == nil || snap.Trigger.Code != code {
		h.t.Fatalf("trigger %+v, want code %s", snap.Trigger, code)
	}
	return snap
}

func (h *traversalHarness) observations() []collect.Observation {
	h.t.Helper()
	out := make([]collect.Observation, 0, h.sink.len())
	for _, rec := range h.sink.recordsSnapshot() {
		obs, ok := rec.Observation.(collect.Observation)
		if !ok {
			h.t.Fatalf("record %d carries a %T, want collect.Observation", rec.Seq, rec.Observation)
		}
		out = append(out, obs)
	}
	return out
}

func positions(obs []collect.Observation) [][3]int {
	out := make([][3]int, 0, len(obs))
	for _, o := range obs {
		out = append(out, [3]int{o.Viewport, o.Row, o.Column})
	}
	return out
}

// observedPosition mirrors the traversal's per-position ledger entry as it
// appears in the observed scope. The collect package's payload type is
// unexported, so the external tests decode the JSON document the record
// actually persists.
type observedPosition struct {
	Position   int    `json:"position"`
	Viewports  int    `json:"viewports"`
	Visits     int    `json:"visits"`
	Top        bool   `json:"topVerified"`
	Bottom     bool   `json:"bottomVerified"`
	Complete   bool   `json:"complete"`
	Stage      string `json:"stage"`
	ReasonCode string `json:"reasonCode"`
	Reason     string `json:"reason"`
	Rebuild    struct {
		Before    uint64 `json:"beforeFrameId"`
		Confirmed uint64 `json:"confirmedFrameId"`
	} `json:"rebuild"`
	Range struct {
		Verified                 bool `json:"verified"`
		Opened, Reset, SelectedS struct {
			FrameID        uint64                      `json:"frameId"`
			Controls       *collect.PanelRangeEvidence `json:"controls"`
			EffectVerified bool                        `json:"effectVerified"`
		}
		ClosedFrameID uint64              `json:"closedFrameId"`
		ClosedFunnel  collect.FilterState `json:"closedFunnel"`
	} `json:"range"`
	Ledger *struct {
		RowBase int `json:"rowBase"`
		Slots   []struct {
			AbsoluteRow        int      `json:"absoluteRow"`
			Column             int      `json:"column"`
			State              string   `json:"state"`
			Sequence           scan.Seq `json:"sequence"`
			RevisitFromFrameID uint64   `json:"revisitFromFrameId"`
		} `json:"slots"`
	} `json:"slotLedger"`
}

type observedScopeDoc struct {
	Sort            string             `json:"sort"`
	Coverage        string             `json:"coverage"`
	Positions       []observedPosition `json:"positions"`
	CountReconciled *bool              `json:"countReconciled"`
}

func (h *traversalHarness) scope() observedScopeDoc {
	h.t.Helper()
	var scope observedScopeDoc
	if err := json.Unmarshal(h.inv.ObservedScope(), &scope); err != nil {
		h.t.Fatalf("observed scope is not JSON: %v", err)
	}
	return scope
}

// requireIncompletePosition asserts one degraded position's ledger entry:
// incomplete, with the expected preparation/proof stage, cause code and a
// recorded reason.
func (h *traversalHarness) requireIncompletePosition(pos int, stage, code string) observedPosition {
	h.t.Helper()
	scope := h.scope()
	if len(scope.Positions) < pos {
		h.t.Fatalf("observed scope has %d positions, want position %d: %+v", len(scope.Positions), pos, scope)
	}
	entry := scope.Positions[pos-1]
	if entry.Position != pos || entry.Complete || entry.Stage != stage ||
		entry.ReasonCode != code || entry.Reason == "" {
		h.t.Fatalf("position %d ledger = %+v, want incomplete stage %q code %q with a reason", pos, entry, stage, code)
	}
	if scope.Coverage != "partial" {
		h.t.Fatalf("coverage = %q with an incomplete position, want partial", scope.Coverage)
	}
	return entry
}

// requireCompletePosition asserts one position's ledger entry completed.
func (h *traversalHarness) requireCompletePosition(pos int) observedPosition {
	h.t.Helper()
	scope := h.scope()
	if len(scope.Positions) < pos {
		h.t.Fatalf("observed scope has %d positions, want position %d: %+v", len(scope.Positions), pos, scope)
	}
	entry := scope.Positions[pos-1]
	if entry.Position != pos || !entry.Complete || !entry.Top || !entry.Bottom {
		h.t.Fatalf("position %d ledger = %+v, want a verified complete entry", pos, entry)
	}
	return entry
}

// requireFatallyStoppedPosition asserts that a session-fatal fault cut the
// walk at pos: the ledger ends there and the entry carries no position-level
// stage or reason, so the session termination is the only diagnosis.
func (h *traversalHarness) requireFatallyStoppedPosition(pos int) observedPosition {
	h.t.Helper()
	scope := h.scope()
	if len(scope.Positions) != pos {
		h.t.Fatalf("observed scope has %d positions, want the walk to stop at %d: %+v", len(scope.Positions), pos, scope)
	}
	entry := scope.Positions[pos-1]
	if entry.Position != pos || entry.Complete || entry.Stage != "" || entry.ReasonCode != "" || entry.Reason != "" {
		h.t.Fatalf("position %d ledger = %+v, want a fatal stop without a position-level reason", pos, entry)
	}
	return entry
}

// sortVerifiedMatcher marks the sort label verified in the scripted
// panel without adding a range proof.
type sortVerifiedMatcher struct {
	collect.Matcher
}

func (m sortVerifiedMatcher) Match(f platform.Frame) collect.PageMatch {
	match := m.Matcher.Match(f)
	if match.Page == collect.PageFilterPanel && match.Panel != nil {
		match.Panel.SortVerified = true
		match.Panel.SortLabel = "稀有度"
	}
	return match
}

// unknownAfterCandidateMatcher makes the page verdict become PageUnknown
// after the first verified displacement, modelling a popup, loading page or
// lost cloud stream arriving while the list was already seen moving. The
// retained displacement candidate must not hide that page-level failure.
type unknownAfterCandidateMatcher struct {
	collect.Matcher
	armed bool
}

func (m *unknownAfterCandidateMatcher) Match(f platform.Frame) collect.PageMatch {
	if m.armed {
		return collect.PageMatch{Page: collect.PageUnknown, Evidence: "scripted non-list page after the displacement candidate"}
	}
	return m.Matcher.Match(f)
}

func (m *unknownAfterCandidateMatcher) MatchScroll(before, after platform.Frame) collect.ScrollMatch {
	sm := m.Matcher.MatchScroll(before, after)
	if sm.Displaced && len(sm.Matches) > 0 {
		m.armed = true
	}
	return sm
}

func slotCenter(l collect.Layout, i int) image.Point {
	r := l.Slots[i]
	return r.Min.Add(r.Size().Div(2))
}

func countOps(ops []platform.InputOp, kind platform.InputKind, at, to image.Point) int {
	n := 0
	for _, op := range ops {
		if op.Kind != kind {
			continue
		}
		if at != (image.Point{}) && !op.At.Eq(at) {
			continue
		}
		if to != (image.Point{}) && !op.To.Eq(to) {
			continue
		}
		n++
	}
	return n
}

// countWheelClicks counts clicks on any wheel position's center.
func countWheelClicks(ops []platform.InputOp, l collect.Layout) int {
	n := 0
	for _, op := range ops {
		if op.Kind != platform.InputClick {
			continue
		}
		for _, center := range l.Wheel {
			if op.At.Eq(center) {
				n++
				break
			}
		}
	}
	return n
}

// countFilterClicks counts the filter button, reset, S and close clicks.
func countFilterClicks(ops []platform.InputOp, l collect.Layout) int {
	return countOps(ops, platform.InputClick, l.FilterButton, image.Point{}) +
		countOps(ops, platform.InputClick, l.PanelReset, image.Point{}) +
		countOps(ops, platform.InputClick, l.PanelS, image.Point{}) +
		countOps(ops, platform.InputClick, l.PanelClose, image.Point{})
}

// filterControlSequence names the filter-panel clicks in dispatch order, so
// a test can pin the visit structure (and not only the click counts).
func filterControlSequence(ops []platform.InputOp, l collect.Layout) []string {
	var out []string
	for _, op := range ops {
		if op.Kind != platform.InputClick {
			continue
		}
		switch {
		case op.At.Eq(l.FilterButton):
			out = append(out, "open")
		case op.At.Eq(l.PanelReset):
			out = append(out, "reset")
		case op.At.Eq(l.PanelS):
			out = append(out, "s")
		case op.At.Eq(l.PanelClose):
			out = append(out, "close")
		}
	}
	return out
}

// countSlotClicks counts clicks on the list grid, excluding wheel and
// filter-panel controls.
func countSlotClicks(ops []platform.InputOp, l collect.Layout) int {
	n := 0
	for _, op := range ops {
		if op.Kind != platform.InputClick {
			continue
		}
		for _, r := range l.Slots {
			if op.At.In(r) {
				n++
				break
			}
		}
	}
	return n
}

// ---- the tests ----

// T1: one full viewport completes on the scrollbar's bottom evidence,
// paired with a stationary advance drag. Every occupied slot is admitted
// through the real pixel matcher; no close step exists.
func TestSinglePageCompletesOneViewport(t *testing.T) {
	game := newScriptedGame(true, true, true, true, true, true, true, true, true, true, true, true, true, true, true, true, true, true, true, true)
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endCompleted()

	obs := h.observations()
	if len(obs) != 20 {
		t.Fatalf("admitted %d, want 20: %v", len(obs), positions(obs))
	}
	for i, o := range obs {
		if o.Position != 1 || o.Viewport != 0 || o.Row != i/4 || o.Column != i%4 {
			t.Fatalf("observation %d at position %d %v, want position 1 viewport 0 slot %d",
				i+1, o.Position, [3]int{o.Viewport, o.Row, o.Column}, i)
		}
		if o.Quality != collect.QualityS || len(o.Lines) != 7 || len(o.Context) != 4 {
			t.Fatalf("observation %d lacks its quality/lines/context: quality %q lines %d context %d",
				i+1, o.Quality, len(o.Lines), len(o.Context))
		}
		if o.Context[2].Role != collect.LineDetailAvatar || o.Context[3].Role != collect.LineListAvatar {
			t.Fatalf("observation %d context lacks the avatar crops: %+v", i+1, o.Context)
		}
		if o.RarityFilter != "" {
			t.Fatalf("observation %d claims rarityFilter %q without a proved panel range", i+1, o.RarityFilter)
		}
		if o.Association != collect.AssociationTransition {
			t.Fatalf("observation %d association %s, want transition", i+1, o.Association)
		}
		if o.Geometry != 1 || o.FrameID == 0 || o.PreClickFrameID == 0 || o.PreClickFrameID >= o.FrameID {
			t.Fatalf("observation %d provenance broken: %+v", i+1, o)
		}
		if o.Image == nil || o.Evidence == "" || !strings.Contains(o.Evidence, "matcher:") {
			t.Fatalf("observation %d lacks its capture or evidence", i+1)
		}
	}
	if snap.Counts.Captured != 20 {
		t.Fatalf("captured count %+v", snap.Counts)
	}

	ops := game.opsSnapshot()
	if clicks := countOps(ops, platform.InputClick, image.Point{}, image.Point{}); clicks != 20+5+4*6 {
		t.Fatalf("%d clicks, want 20 slot clicks, 5 wheel switches and 24 filter-control clicks", clicks)
	}
	if wheelClicks := countWheelClicks(ops, game.layout); wheelClicks != 5 {
		t.Fatalf("%d wheel clicks, want 5", wheelClicks)
	}
	if filterClicks := countFilterClicks(ops, game.layout); filterClicks != 24 {
		t.Fatalf("%d filter-control clicks, want 4 per position", filterClicks)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 6 {
		t.Fatalf("%d advance drags, want one per position's bottom confirmation", drags)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 6 {
		t.Fatalf("%d top drags, want one per position", drags)
	}
	// The observed-scope report carries what the precheck established.
	scope := string(h.inv.ObservedScope())
	for _, want := range []string{`"kind":"zzzInventory"`, `"page":"warehouse"`, `"layout":"maccloud-1920x1080"`, `"geometry":1`, `"slots":20`, `"startPosition":1`, `"filterAtStart":"clear"`, `"sort":"unverified"`} {
		if !strings.Contains(scope, want) {
			t.Fatalf("observed scope %s lacks %s", scope, want)
		}
	}
}

// T1b: after every dispatched action the next Frame request's lower bound
// is the action's FinishedAt. The fake serves the pre-action frame to any
// request that predates it; a traversal that consumed such a frame would
// stall in the detail wait or fail to verify the scroll. The list needs
// one advance scroll, so both waits are exercised.
func TestTraverseFrameCursorUsesFinishedAt(t *testing.T) {
	game := newScriptedGame(listOf(24)...)
	game.respectDispatchCursor = true
	h := newTraversalHarness(t, game)
	h.inv.ScrollBudget = 800 * time.Millisecond
	h.start()
	h.endCompleted()
	if game.staleFramesServed != 0 {
		t.Fatalf("the traversal requested %d frames predating the action's FinishedAt", game.staleFramesServed)
	}
	if obs := h.observations(); len(obs) != 24 {
		t.Fatalf("admitted %d, want 24", len(obs))
	}
}

// T2: a short list (three discs) verifies the top and the bottom on the
// same scrollbar state and admits only the occupied slots; the bottom is
// still paired with a stationary advance drag.
func TestSinglePageShortList(t *testing.T) {
	game := newScriptedGame(true, true, true)
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	obs := h.observations()
	want := [][3]int{{0, 0, 0}, {0, 0, 1}, {0, 0, 2}}
	if fmt.Sprint(positions(obs)) != fmt.Sprint(want) {
		t.Fatalf("positions %v, want %v", positions(obs), want)
	}
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 6 {
		t.Fatalf("%d advance drags, want one bottom confirmation per position", drags)
	}
}

// T3: a list with an empty slot completes with no item record for it.
func TestSinglePageSparseList(t *testing.T) {
	items := make([]bool, 20)
	for i := range items {
		items[i] = true
	}
	items[3] = false
	items[11] = false
	game := newScriptedGame(items...)
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 18 {
		t.Fatalf("admitted %d, want 18: %v", len(obs), positions(obs))
	}
	for _, o := range obs {
		if o.Viewport == 0 && ((o.Row == 0 && o.Column == 3) || (o.Row == 2 && o.Column == 3)) {
			t.Fatalf("an empty slot was admitted: %+v", o)
		}
	}
}

// T4: an all-empty list admits nothing and still verifies its end.
func TestSinglePageEmptyList(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 0 {
		t.Fatalf("admitted %d, want 0", got)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 0 {
		t.Fatalf("%d slot clicks on an empty list", clicks)
	}
}

// T5: a four-row scroll over nine rows visits the new rows only; the
// overlap row's visit state is carried across the verified
// correspondences, and the walk completes at the bottom.
func TestSinglePageScrollCarriesOverlap(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	items[3] = false
	game := newScriptedGame(items...)
	h := newTraversalHarness(t, game)
	// Advance the scroll budget by frames, not wall time: PixelMatcher's
	// full-list correspondence search must not time out on a loaded CI host.
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 35 {
		t.Fatalf("admitted %d, want 35: %v", len(obs), positions(obs))
	}
	for i, o := range obs[:19] {
		want := [3]int{0, i / 4, i % 4}
		if i >= 3 {
			want = [3]int{0, (i + 1) / 4, (i + 1) % 4}
		}
		if got := [3]int{o.Viewport, o.Row, o.Column}; got != want {
			t.Fatalf("observation %d at %v, want %v", i+1, got, want)
		}
	}
	for i, o := range obs[19:] {
		if o.Viewport != 1 || o.Row < 1 || o.Row > 4 {
			t.Fatalf("observation %d at %v, want viewport 1's new rows 1..4: %v", i+20, [3]int{o.Viewport, o.Row, o.Column}, positions(obs[19:]))
		}
	}
	if !strings.Contains(obs[19].Evidence, "pre-click list frame") {
		t.Fatalf("the first post-scroll admission lacks its pre-click evidence: %s", obs[19].Evidence)
	}
	if obs[19].ScrollEvidence == "" || !strings.Contains(obs[19].ScrollEvidence, "4 rows") {
		t.Fatalf("the first post-scroll admission lacks its scroll evidence: %q", obs[19].ScrollEvidence)
	}
	for i, o := range obs[20:] {
		if o.ScrollEvidence != "" {
			t.Fatalf("observation %d repeats the viewport's scroll evidence: %q", i+21, o.ScrollEvidence)
		}
	}

	ops := game.opsSnapshot()
	if drags := countOps(ops, platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 7 {
		t.Fatalf("%d advance drags, want one scroll + one bottom confirmation per position", drags)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 6 {
		t.Fatalf("%d top drags, want one per position", drags)
	}
}

// T6: a three-row displacement is accepted as the matcher measured it;
// the after-viewport overlap covers two rows.
func TestSinglePageThreeRowScroll(t *testing.T) {
	items := make([]bool, 32) // eight rows
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.scrollRows = 3
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 32 {
		t.Fatalf("admitted %d, want 32: %v", len(obs), positions(obs))
	}
	seen := make(map[[3]int]bool, len(obs))
	for _, o := range obs {
		key := [3]int{o.Viewport, o.Row, o.Column}
		if seen[key] {
			t.Fatalf("duplicate position %v", key)
		}
		seen[key] = true
	}
}

// T6b: an inertial second displacement replaces the scroll candidate; the
// traversal commits the latest total (four rows) only after the frames
// settle relative to that candidate.
func TestSinglePageScrollCandidateFollowsInertia(t *testing.T) {
	items := listOf(36) // nine rows: the four-row step reaches the end
	game := newScriptedGame(items...)
	game.scrollRows = 3
	game.scrollExtraRows = 1
	game.scrollExtraDelay = 2
	h := newTraversalHarness(t, game)
	// Advance the scroll budget by frames, not wall time: a slow matcher
	// pass must not cut the inertia observation short. Twenty-four frames
	// cover the staged displacement and its settle (T6b, F7).
	useScrollFrameClock(h, 1200*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 36 {
		t.Fatalf("admitted %d, want 36: %v", len(obs), positions(obs))
	}
	seen := make(map[[3]int]bool, len(obs))
	for _, o := range obs {
		key := [3]int{o.Viewport, o.Row, o.Column}
		if seen[key] {
			t.Fatalf("duplicate position %v", key)
		}
		seen[key] = true
	}
	if obs[20].ScrollEvidence == "" || !strings.Contains(obs[20].ScrollEvidence, "4 rows") {
		t.Fatalf("the first post-scroll admission did not commit the settled total: %q", obs[20].ScrollEvidence)
	}
}

// T7: an already-selected target is admitted through the initial-read
// path, with no click and no pre-click frame; the rest are transitions.
func TestSinglePageInitialRead(t *testing.T) {
	game := newScriptedGame(true, true, true, true)
	game.selectInitially(0)
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 4 {
		t.Fatalf("admitted %d, want 4", len(obs))
	}
	if obs[0].Association != collect.AssociationInitial || obs[0].PreClickFrameID != 0 {
		t.Fatalf("first admission %+v, want an initial read", obs[0])
	}
	for _, o := range obs[1:] {
		if o.Association != collect.AssociationTransition || o.PreClickFrameID == 0 {
			t.Fatalf("later admission %+v, want a verified transition", o)
		}
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 3 {
		t.Fatalf("%d slot clicks, want 3 after the initial read", clicks)
	}
}

// T8: a click whose selection and detail arrive after an animation lag is
// still attributed; the machine waits within the budget instead of
// re-clicking.
func TestSinglePageClickEffectLag(t *testing.T) {
	game := newScriptedGame(true, true, true)
	game.effectLag = 4
	game.detailLagExtra = 2
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 3 {
		t.Fatalf("admitted %d, want 3", got)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 3 {
		t.Fatalf("%d slot clicks, want one per item", clicks)
	}
}

// T9: an idle stream's Reused confirmations count as stability evidence,
// and a stationary drag is verified through the same reused content.
func TestSinglePageIdleConfirmation(t *testing.T) {
	game := newScriptedGame(true)
	game.reuseIdle = true
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 1 {
		t.Fatalf("admitted %d, want 1", got)
	}
}

// T10: clicks that verifiably do nothing are re-dispatched within the
// retry bound.
func TestSinglePageClickRetriesThenSucceeds(t *testing.T) {
	game := newScriptedGame(true, true)
	game.ignoreClicks = 2
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 2 {
		t.Fatalf("admitted %d, want 2", got)
	}
	clicks := 0
	for _, op := range game.opsSnapshot() {
		if op.Kind == platform.InputClick && op.At.Eq(slotCenter(game.layout, 0)) {
			clicks++
		}
	}
	if clicks != 3 { // one attempt plus two retries on slot 0
		t.Fatalf("%d clicks on slot 0, want 3 (1 + 2 retries)", clicks)
	}
}

// T11: a click that never takes effect stops with navigationMismatch.
func TestSinglePageClickNeverTakesStops(t *testing.T) {
	game := newScriptedGame(true, true)
	game.ignoreClicks = 99
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Counts.Captured != 0 {
		t.Fatalf("an ineffective click admits nothing: %+v", snap.Counts)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 3 {
		t.Fatalf("%d slot clicks, want 3 (1 + 2 retries)", clicks)
	}
}

// T12: a click that turns the page undecidable stops at once — no blind
// re-click.
func TestSinglePageUnknownPageStopsWithoutRetry(t *testing.T) {
	game := newScriptedGame(true, true)
	game.clickOpensUnknown = true
	h := newTraversalHarness(t, game)
	h.start()
	h.endFailed(collect.CodeNavigationMismatch)
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 1 {
		t.Fatalf("%d slot clicks, want 1", clicks)
	}
}

// T13: a detail whose selection names another slot is not attributable.
func TestSinglePageWrongSelectionStopsUnattributed(t *testing.T) {
	game := newScriptedGame(true, true)
	game.clickOpensSlot = 1
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeDetailUnattributed)
	if snap.Counts.Captured != 0 {
		t.Fatalf("an unattributed detail admits nothing: %+v", snap.Counts)
	}
}

// T14: a same-detail neighbor with no usable reference stops unattributed;
// the first admission stands.
func TestSinglePageSameDetailStopsUnattributed(t *testing.T) {
	game := newScriptedGame(true, true)
	game.sameDetail = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeDetailUnattributed)
	if snap.Counts.Captured != 1 {
		t.Fatalf("the first admission must stand: %+v", snap.Counts)
	}
}

// T14b: a target whose detail repeats its neighbor's pixels is admitted
// through one reference round trip. The reference slot is selected, shows a
// different stable detail, and the return click proves the target's own
// detail; both duplicate discs stay in the output, never merged by detail
// pixels or text.
func TestSinglePageSameDetailReferenceRoundTripAdmitsDuplicates(t *testing.T) {
	game := newScriptedGame(true, true, true)
	// Items 0 and 1 are the duplicate pair; item 2 is the distinguishable
	// reference.
	game.detailKeys = map[int]int{0: 41, 1: 41, 2: 7}
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 3 {
		t.Fatalf("admitted %d, want 3 (both duplicates plus the reference item): %v", len(obs), positions(obs))
	}
	if got := fmt.Sprint(positions(obs)); got != fmt.Sprint([][3]int{{0, 0, 0}, {0, 0, 1}, {0, 0, 2}}) {
		t.Fatalf("positions %s, want the reading-order slots", got)
	}
	if obs[0].Association != collect.AssociationTransition || obs[2].Association != collect.AssociationTransition {
		t.Fatalf("the non-reference admissions lost their transition association: %q, %q",
			obs[0].Association, obs[2].Association)
	}
	refObs := obs[1]
	if refObs.Association != collect.AssociationReference {
		t.Fatalf("the same-detail target association = %q, want %q", refObs.Association, collect.AssociationReference)
	}
	if refObs.Reference == nil {
		t.Fatal("the reference admission carries no reference evidence")
	}
	if ref := refObs.Reference; ref.Slot != 2 || ref.Row != 0 || ref.Column != 2 || ref.FrameID == 0 {
		t.Fatalf("reference evidence = %+v, want visible slot 2 (row 0, column 2) with a frame", ref)
	}
	if refObs.PreClickFrameID == 0 || refObs.PreClickFrameID >= refObs.Reference.FrameID ||
		refObs.Reference.FrameID >= refObs.FrameID {
		t.Fatalf("reference frames are not ordered: pre-click %d, reference %d, returned target %d",
			refObs.PreClickFrameID, refObs.Reference.FrameID, refObs.FrameID)
	}
	for _, want := range []string{"reference slot 2", "return click", "differed", "stable"} {
		if !strings.Contains(refObs.Evidence, want) {
			t.Fatalf("reference evidence %q lacks %q", refObs.Evidence, want)
		}
	}
	if refObs.VisitIndex != 2 || refObs.PreClickFrameID == 0 {
		t.Fatalf("the reference admission must consume exactly one visit and keep its pre-click frame: %+v", refObs)
	}
	if obs[0].VisitIndex != 1 || obs[2].VisitIndex != 3 {
		t.Fatalf("visit indices %d, %d, %d, want 1, 2, 3", obs[0].VisitIndex, obs[1].VisitIndex, obs[2].VisitIndex)
	}

	// The duplicate pair's detail pixels are identical, yet both records
	// remain: the traversal never deduplicates by text or image content.
	matcher := collect.NewPixelMatcher(collect.MacCloudLayout(), collect.MacCloudCalibration())
	frameOf := func(o collect.Observation) platform.Frame {
		return platform.Frame{Image: o.Image, Content: o.Content}
	}
	if got := matcher.CompareDetail(frameOf(obs[0]), frameOf(obs[1])); got != collect.DetailSame {
		t.Fatalf("the duplicate pair's detail comparison = %v, want Same", got)
	}
	if got := matcher.CompareDetail(frameOf(obs[1]), frameOf(obs[2])); got != collect.DetailDifferent {
		t.Fatalf("the reference item's detail comparison = %v, want Different", got)
	}

	ops := game.opsSnapshot()
	for slot, want := range map[int]int{0: 1, 1: 2, 2: 2} {
		if got := countOps(ops, platform.InputClick, slotCenter(game.layout, slot), image.Point{}); got != want {
			t.Fatalf("slot %d clicked %d times, want %d (reference and return are separate clicks)", slot, got, want)
		}
	}
}

// T14b2: a cloud-video crossfade frame between the click and the settled
// duplicate pane must not count as the transition. The earlier baseline
// fix compared against the previous admitted detail, but a single
// transient frame that differed still admitted the duplicate as
// transitionVerified and skipped the reference round trip.
func TestSinglePageSameDetailTransientFrameStillRoundTrips(t *testing.T) {
	game := newScriptedGame(true, true, true)
	game.detailKeys = map[int]int{0: 41, 1: 41, 2: 7}
	game.detailFlashFrames = 2
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 3 {
		t.Fatalf("admitted %d, want 3: %v", len(obs), positions(obs))
	}
	if obs[1].Association != collect.AssociationReference {
		t.Fatalf("the duplicate behind a transient frame = %q, want %q; evidence: %s",
			obs[1].Association, collect.AssociationReference, obs[1].Evidence)
	}
	if obs[1].Reference == nil {
		t.Fatal("the duplicate admission carries no reference evidence")
	}
	for _, i := range []int{0, 2} {
		if obs[i].Association != collect.AssociationTransition || obs[i].Reference != nil {
			t.Fatalf("observation %d took the reference path: %+v", i+1, obs[i])
		}
	}
}

// T14b3: a stable pane whose comparison with the previous detail falls
// between the calibrated same/different bands must still reach the
// reference round trip. It is not a verified transition, but the traversal
// must not stop as if the pane had never settled.
func TestSinglePageUndecidedBaselineStillRoundTrips(t *testing.T) {
	game := newScriptedGame(true, true, true)
	game.detailKeys = map[int]int{0: 41, 1: 41, 2: 7}
	game.detailTint = map[int]int{1: 20}
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 3 {
		t.Fatalf("admitted %d, want 3: %v", len(obs), positions(obs))
	}
	if obs[1].Association != collect.AssociationReference {
		t.Fatalf("the undecided-baseline duplicate = %q, want %q; evidence: %s",
			obs[1].Association, collect.AssociationReference, obs[1].Evidence)
	}
	if obs[1].Reference == nil {
		t.Fatal("the undecided-baseline admission carries no reference evidence")
	}
	for _, i := range []int{0, 2} {
		if obs[i].Association != collect.AssociationTransition || obs[i].Reference != nil {
			t.Fatalf("observation %d took the reference path: %+v", i+1, obs[i])
		}
	}
}

// T14b4: a detail update that arrives after the stability window must not
// be mistaken for identical content. The settled pre-update pane is not
// enough to start a reference round trip while the action budget remains.
func TestSinglePageDelayedDetailDoesNotRoundTrip(t *testing.T) {
	game := newScriptedGame(true, true, true)
	game.detailKeys = map[int]int{0: 1, 1: 2, 2: 3}
	game.detailLagExtra = 20
	game.frameInterval = 0
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 3 {
		t.Fatalf("admitted %d, want 3: %v", len(obs), positions(obs))
	}
	for i, o := range obs {
		if o.Association != collect.AssociationTransition || o.Reference != nil {
			t.Fatalf("observation %d took the reference path for a delayed update: %+v", i+1, o)
		}
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 3 {
		t.Fatalf("%d slot clicks, want one per item and no reference round trip", clicks)
	}
}

// T14c: a same-detail target with no other occupied slot has no possible
// reference; the walk stops without admitting it.
func TestSinglePageSameDetailWithoutReferenceStops(t *testing.T) {
	game := newScriptedGame(true)
	game.detailGlobal = 9
	game.sameDetail = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeDetailUnattributed)
	if snap.Counts.Captured != 0 {
		t.Fatalf("a same-detail target without a reference admits nothing: %+v", snap.Counts)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 1 {
		t.Fatalf("%d slot clicks, want only the target click", clicks)
	}
}

// T14d: a reference whose detail also repeats the target's cannot
// distinguish it; the walk stops after that one reference click.
func TestSinglePageReferenceDetailSameStops(t *testing.T) {
	game := newScriptedGame(true, true, true)
	game.detailKeys = map[int]int{0: 5, 1: 5, 2: 5}
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeDetailUnattributed)
	if snap.Counts.Captured != 1 {
		t.Fatalf("the earlier admission must stand: %+v", snap.Counts)
	}
	obs := h.observations()
	if len(obs) != 1 || obs[0].Association != collect.AssociationTransition {
		t.Fatalf("a same reference detail admitted a target: %+v", obs)
	}
	ops := game.opsSnapshot()
	if got := countOps(ops, platform.InputClick, slotCenter(game.layout, 1), image.Point{}); got != 1 {
		t.Fatalf("the target was clicked %d times, want one; no return click may follow an indistinguishable reference", got)
	}
	if got := countOps(ops, platform.InputClick, slotCenter(game.layout, 2), image.Point{}); got != 1 {
		t.Fatalf("the reference was clicked %d times, want one", got)
	}
}

// T14e: each failed leg of the reference round trip stops without an
// admission and keeps the earlier result.
func TestSinglePageReferenceRoundTripFailures(t *testing.T) {
	cases := []struct {
		name string
		set  func(*scriptedGame)
	}{
		{"reference click ignored", func(g *scriptedGame) { g.ignoreSlotClickAt = 3 }},
		{"return click ignored", func(g *scriptedGame) { g.ignoreSlotClickAt = 4 }},
		{"reference detail unstable", func(g *scriptedGame) { g.flickerGlobals = map[int]bool{2: true} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			game := newScriptedGame(true, true, true)
			game.detailKeys = map[int]int{0: 5, 1: 5, 2: 9}
			tc.set(game)
			h := newTraversalHarness(t, game)
			h.start()
			snap := h.endFailed(collect.CodeDetailUnattributed)
			if snap.Counts.Captured != 1 {
				t.Fatalf("the earlier admission must stand: %+v", snap.Counts)
			}
			obs := h.observations()
			if len(obs) != 1 || obs[0].Association != collect.AssociationTransition {
				t.Fatalf("a failed round trip admitted another record: %+v", obs)
			}
			if got := countOps(game.opsSnapshot(), platform.InputClick, slotCenter(game.layout, 1), image.Point{}); got > 2 {
				t.Fatalf("the target was clicked %d times, want at most the initial click and one return", got)
			}
		})
	}
}

// T14f: a detail that changes normally never takes the reference path.
func TestSinglePageDifferentDetailDoesNotRoundTrip(t *testing.T) {
	game := newScriptedGame(true, true, true)
	game.detailKeys = map[int]int{0: 1, 1: 2, 2: 3}
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 3 {
		t.Fatalf("admitted %d, want 3", len(obs))
	}
	for i, o := range obs {
		if o.Association != collect.AssociationTransition || o.Reference != nil {
			t.Fatalf("observation %d took the reference path for a changed detail: %+v", i+1, o)
		}
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 3 {
		t.Fatalf("%d slot clicks, want one per item and no reference round trip", clicks)
	}
}

// T15: a flickering detail never settles; the effect appeared, so the
// machine must not re-click.
func TestSinglePageDetailFlickerStopsUnattributed(t *testing.T) {
	game := newScriptedGame(true)
	game.detailFlicker = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeDetailUnattributed)
	if snap.Counts.Captured != 0 {
		t.Fatalf("an unsettled detail admits nothing: %+v", snap.Counts)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 1 {
		t.Fatalf("%d slot clicks, want 1", clicks)
	}
}

// T16: an undecidable rarity stops unresolved and keeps the position
// unresolved; nothing is admitted.
func TestSinglePageQualityUnknownStopsUnresolved(t *testing.T) {
	game := newScriptedGame(true, true)
	game.qualityUnknown = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeDetailUnresolved)
	if snap.Counts.Captured != 0 {
		t.Fatalf("an unknown rarity admits nothing: %+v", snap.Counts)
	}
}

// T17: an undecidable fourth-substat row count stops unresolved.
func TestSinglePageSubstatsUnknownStopsUnresolved(t *testing.T) {
	game := newScriptedGame(true, true)
	game.substatsUnknown = true
	game.setList(2, listOf(1))
	h := newTraversalHarness(t, game)
	h.inv.RequirePanelRangeProof = true
	h.inv.Matcher = rangeMatcher{Matcher: h.inv.Matcher, game: game}
	h.start()
	snap := h.endFailed(collect.CodeDetailUnresolved)
	h.requireFatallyStoppedPosition(1)
	ops := game.opsSnapshot()
	if len(ops) == 0 || ops[len(ops)-1].At != slotCenter(game.layout, 0) {
		t.Fatalf("expected input to stop at the unresolved cell, got %v", ops)
	}
	if snap.Counts.Captured != 0 {
		t.Fatalf("an unknown substat count admits nothing: %+v", snap.Counts)
	}
}

// notSMatcher flips a settled S detail to the NotS verdict. The pixel
// matcher itself only knows S and unknown; A/B classification is not
// implemented, so this pins the defensive skip path without claiming it.
type notSMatcher struct {
	collect.Matcher
}

func (m notSMatcher) Match(f platform.Frame) collect.PageMatch {
	pm := m.Matcher.Match(f)
	if pm.Detail != nil && pm.Detail.Quality == collect.QualityS {
		pm.Detail.Quality = collect.QualityNotS
	}
	return pm
}

// T18: a calibrated NotS disc is marked visited and discarded without a
// record; the walk continues and completes with zero admissions.
func TestSinglePageNotSSkipsWithoutAdmission(t *testing.T) {
	game := newScriptedGame(true, true, true)
	h := newTraversalHarness(t, game)
	h.inv.Matcher = notSMatcher{Matcher: h.inv.Matcher}
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 0 {
		t.Fatalf("a NotS disc admitted a record: %d", got)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 3 {
		t.Fatalf("%d slot clicks, want 3", clicks)
	}
	entry := h.scope().Positions[0]
	if entry.Visits != 3 || entry.Ledger == nil || len(entry.Ledger.Slots) != 3 {
		t.Fatalf("non-S ledger = %+v", entry)
	}
	for _, cell := range entry.Ledger.Slots {
		if cell.State != "notS" || cell.Sequence != 0 {
			t.Fatalf("non-S ledger slot = %+v", cell)
		}
	}
}

// T19: precheck refusals start with the right code and dispatch nothing.
func TestSinglePagePrecheckRefusals(t *testing.T) {
	cases := []struct {
		name string
		set  func(*scriptedGame, *collect.Inventory)
		code string
	}{
		{"empty layout", func(g *scriptedGame, inv *collect.Inventory) {
			inv.Layout = collect.Layout{}
		}, collect.CodeAnchorsMissing},
		{"wrong content region", func(g *scriptedGame, inv *collect.Inventory) {
			g.content = image.Rect(0, 0, 1600, 1080)
		}, platform.CodeFrameConfigMismatch},
		{"uncalibrated matcher", func(g *scriptedGame, inv *collect.Inventory) {
			inv.Matcher = nil
		}, collect.CodePageUnverified},
		{"undecidable page", func(g *scriptedGame, inv *collect.Inventory) {
			g.page = pageUnknown
		}, collect.CodePageUnverified},
		{"filter panel open", func(g *scriptedGame, inv *collect.Inventory) {
			g.page = pagePanel
		}, collect.CodePageUnverified},
		{"undecidable funnel", func(g *scriptedGame, inv *collect.Inventory) {
			g.filter = "unknown"
		}, collect.CodePageUnverified},
		{"no wheel position", func(g *scriptedGame, inv *collect.Inventory) {
			g.wheel = 0
		}, collect.CodePageUnverified},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			game := newScriptedGame(make([]bool, 20)...)
			h := newTraversalHarness(t, game)
			tc.set(game, h.inv)
			h.start()
			snap := h.endFailed(tc.code)
			if snap.Counts.Captured != 0 {
				t.Fatalf("a refused precheck admits nothing: %+v", snap.Counts)
			}
			if ops := game.opsSnapshot(); len(ops) != 0 {
				t.Fatalf("a refused precheck dispatches nothing: %+v", ops)
			}
		})
	}
}

// T20: the observed scope reports what precheck actually established.
func TestSinglePageObservedScope(t *testing.T) {
	game := newScriptedGame(true)
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	scope := string(h.inv.ObservedScope())
	for _, want := range []string{`"kind":"zzzInventory"`, `"startPosition":1`, `"filterAtStart":"clear"`, `"sort":"unverified"`} {
		if !strings.Contains(scope, want) {
			t.Fatalf("observed scope %s lacks %s", scope, want)
		}
	}
}

// T21: a geometry change under the anchors stops the walk; the admitted
// past stays.
func TestSinglePageGeometryChangeStops(t *testing.T) {
	game := newScriptedGame(true, true)
	game.geometryAfter = 4 // during the first list wait
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(platform.CodeGeometryChanged)
	if snap.Counts.Captured != 0 {
		t.Fatalf("the change arrived before any admission: %+v", snap.Counts)
	}
}

// T22: a false bottom claim is caught by the stationary confirmation
// drag; the machine does not complete on the scrollbar alone. The failed
// position keeps its admitted viewport and the walk continues with the
// later positions.
func TestSinglePageBottomConfirmationMustBeStationary(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.forceBottom = true
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 20 {
		t.Fatalf("the first viewport's admissions must stand: %+v", snap.Counts)
	}
	h.requireIncompletePosition(1, "bottom", collect.CodeNavigationMismatch)
	// Position 1's failed confirmation plus one stationary confirmation for
	// each of the five empty later positions.
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 6 {
		t.Fatalf("%d advance drags, want the failed bottom confirmation and five later confirmations", drags)
	}
}

// T23: a list that jumps by ten rows has no verifiable overlap within the
// search radius; the position is lost, not guessed. Its admitted viewport
// stays and the remaining positions are still walked.
func TestSinglePageScrollLostDegradesPosition(t *testing.T) {
	items := make([]bool, 120) // thirty rows
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.scrollJump = 10
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 20 {
		t.Fatalf("the first viewport's admissions must stand: %+v", snap.Counts)
	}
	h.requireIncompletePosition(1, "scroll", collect.CodePositionLost)
	for pos := 2; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
}

// ambiguousMatcher injects a displacement without correspondences.
type ambiguousMatcher struct {
	collect.Matcher
}

func (m ambiguousMatcher) MatchScroll(before, after platform.Frame) collect.ScrollMatch {
	sm := m.Matcher.MatchScroll(before, after)
	if sm.Displaced {
		sm.Matches = nil
	}
	return sm
}

// raggedMatcher drops one correspondence from a verified overlap.
type raggedMatcher struct {
	collect.Matcher
}

func (m raggedMatcher) MatchScroll(before, after platform.Frame) collect.ScrollMatch {
	sm := m.Matcher.MatchScroll(before, after)
	if sm.Displaced && len(sm.Matches) > 1 {
		sm.Matches = sm.Matches[:len(sm.Matches)-1]
	}
	return sm
}

func TestSinglePageScrollAmbiguityDegradesPosition(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	h := newTraversalHarness(t, game)
	h.inv.Matcher = ambiguousMatcher{Matcher: h.inv.Matcher}
	h.start()
	h.endCompleted()
	h.requireIncompletePosition(1, "scroll", collect.CodePositionLost)
	h.requireCompletePosition(2)
}

func TestSinglePageRaggedCorrespondenceDegradesPosition(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	h := newTraversalHarness(t, game)
	h.inv.Matcher = raggedMatcher{Matcher: h.inv.Matcher}
	h.start()
	h.endCompleted()
	h.requireIncompletePosition(1, "scroll", collect.CodePositionLost)
	h.requireCompletePosition(2)
}

// T24: a stuck advance drag is not an end; it is retried to the bound and
// the position ends incomplete instead of claiming the list's end.
func TestSinglePageStuckScrollIsNotAnEnd(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.scrollStuck = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 20 {
		t.Fatalf("the first viewport's admissions must stand: %+v", snap.Counts)
	}
	h.requireIncompletePosition(1, "scroll", collect.CodeNavigationMismatch)
	// Three attempts at position 1 plus one stationary confirmation for each
	// of the five empty later positions.
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 8 {
		t.Fatalf("%d advance drags, want 3 attempts and five later confirmations", drags)
	}
}

// T25: an aborted advance drag unwinds; the admitted past stays.
func TestSinglePageAbortedScrollDragUnwinds(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.abortScrollDrag = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(platform.CodePermitClosed)
	if snap.Counts.Captured != 20 {
		t.Fatalf("the first viewport's admissions must stand: %+v", snap.Counts)
	}
	ops := game.opsSnapshot()
	if len(ops) == 0 || ops[len(ops)-1].Kind != platform.InputDrag {
		t.Fatalf("the last operation must be the aborted drag: %+v", ops)
	}
}

// T26: a platform refusal carries its own code into the session trigger.
func TestSinglePageDeniedDispatchStopsWithCode(t *testing.T) {
	game := newScriptedGame(true, true)
	game.denyNextDispatch = true
	h := newTraversalHarness(t, game)
	h.start()
	h.endFailed(platform.CodeFocusLost)
}

// T27: a user stop while the machine waits for pipeline capacity unwinds
// promptly and dispatches nothing further.
func TestSinglePageStopCancelsPromptly(t *testing.T) {
	game := newScriptedGame(true, true, true)
	rec := &gatedRecognizer{arrived: make(chan scan.Seq, 4), release: make(chan struct{})}
	h := newTraversalHarness(t, game)
	h.Recognizer = rec
	h.Capacity = 1
	h.start()

	select {
	case <-rec.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the first item never reached the recognizer")
	}
	clicksBefore := countSlotClicks(game.opsSnapshot(), game.layout)
	if clicksBefore != 1 {
		t.Fatalf("slot clicks before the stop: %d, want 1", clicksBefore)
	}
	started := time.Now()
	h.kernel.Cancel()
	close(rec.release)
	snap := h.end()
	if snap.End != scan.EndCancelled {
		t.Fatalf("end %s, want cancelled", snap.End)
	}
	if d := time.Since(started); d > 3*time.Second {
		t.Fatalf("the stop must unwind promptly, took %s", d)
	}
	time.Sleep(20 * time.Millisecond)
	if after := countSlotClicks(game.opsSnapshot(), game.layout); after != clicksBefore {
		t.Fatalf("the stopped machine dispatched further: %d → %d", clicksBefore, after)
	}
}

// T28: a full pipeline stops the next click; the machine waits for
// capacity instead of clicking ahead.
func TestSinglePageWaitsForPipelineCapacity(t *testing.T) {
	game := newScriptedGame(true, true)
	rec := &gatedRecognizer{arrived: make(chan scan.Seq, 4), release: make(chan struct{})}
	h := newTraversalHarness(t, game)
	h.Recognizer = rec
	h.Capacity = 1
	h.start()

	select {
	case <-rec.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the first item never reached the recognizer")
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks > 1 {
			t.Fatalf("clicked ahead of a full pipeline: %d slot clicks", clicks)
		}
		time.Sleep(2 * time.Millisecond)
	}
	close(rec.release)
	snap := h.endCompleted()
	if snap.Counts.Captured != 2 || len(h.observations()) != 2 {
		t.Fatalf("end %s, captured %+v, observations %d; want completed with 2", snap.End, snap.Counts, len(h.observations()))
	}
}

// ---- the two-layer traversal (4b-2) ----

// listOf returns n occupied slots in reading order.
func listOf(n int) []bool {
	out := make([]bool, n)
	for i := range out {
		out[i] = true
	}
	return out
}

// loseNextScrollMatcher reports one scripted Lost verdict for the first
// scroll after arming, then delegates. It pins the "Lost during the
// return-to-top flings is allowed" branch without depending on whether a
// particular scripted jump happens to fall inside the matcher's search
// radius.
type loseNextScrollMatcher struct {
	collect.Matcher
	armed bool
}

func (m *loseNextScrollMatcher) MatchScroll(before, after platform.Frame) collect.ScrollMatch {
	if m.armed {
		m.armed = false
		return collect.ScrollMatch{Lost: true, Evidence: "scripted lost during the return to top"}
	}
	return m.Matcher.MatchScroll(before, after)
}

// T29: six wheel positions are prepared and walked in order; each
// position restarts its viewport numbering, and only its own list is
// visited. Position 2 needs one verified scroll; position 3 is empty.
func TestTraverseWalksSixPositions(t *testing.T) {
	game := newScriptedGame()
	game.setList(1, listOf(3))
	game.setList(2, listOf(24)) // six rows: one four-row scroll
	game.setList(4, listOf(1))
	game.setList(5, listOf(2))
	game.setList(6, listOf(1))
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()

	obs := h.observations()
	wantCount := map[int]int{1: 3, 2: 24, 3: 0, 4: 1, 5: 2, 6: 1}
	gotCount := make(map[int]int, 6)
	viewports := make(map[int]map[int]bool, 6)
	lastPos := 0
	for _, o := range obs {
		if o.Position < 1 || o.Position > 6 {
			t.Fatalf("observation at position %d, want 1..6", o.Position)
		}
		if o.Position < lastPos {
			t.Fatalf("positions went backwards: %d after %d", o.Position, lastPos)
		}
		lastPos = o.Position
		gotCount[o.Position]++
		if viewports[o.Position] == nil {
			viewports[o.Position] = make(map[int]bool)
		}
		viewports[o.Position][o.Viewport] = true
	}
	for pos, want := range wantCount {
		if gotCount[pos] != want {
			t.Fatalf("position %d admitted %d, want %d", pos, gotCount[pos], want)
		}
	}
	if len(viewports[1]) != 1 || !viewports[1][0] {
		t.Fatalf("position 1 viewports = %v, want only 0", viewports[1])
	}
	if len(viewports[2]) != 2 || !viewports[2][0] || !viewports[2][1] {
		t.Fatalf("position 2 viewports = %v, want 0 and 1", viewports[2])
	}
	if _, ok := viewports[3]; ok {
		t.Fatalf("an empty position admitted observations: %v", viewports[3])
	}
	for _, o := range obs {
		if o.Position == 2 && o.Viewport == 1 && o.Row < 4 {
			t.Fatalf("position 2 viewport 1 admitted an overlap row: %+v", o)
		}
	}

	ops := game.opsSnapshot()
	if clicks := countWheelClicks(ops, game.layout); clicks != 5 {
		t.Fatalf("%d wheel clicks, want 5 switches after the initial position", clicks)
	}
	if clicks := countFilterClicks(ops, game.layout); clicks != 6*4 {
		t.Fatalf("%d filter-control clicks, want reset and S flow for every position", clicks)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 6 {
		t.Fatalf("%d top drags, want one confirmation per position", drags)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 6 {
		t.Fatalf("%d advance drags, want one per position (position 2's partial scroll is its end evidence)", drags)
	}
	for pos := 1; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
	ledger := h.scope().Positions[1].Ledger
	if ledger == nil || ledger.RowBase != 1 || len(ledger.Slots) != 24 {
		t.Fatalf("position 2 ledger = %+v, want one proven row of movement and 24 identities", ledger)
	}
	for i, cell := range ledger.Slots {
		if cell.AbsoluteRow != i/4 || cell.Column != i%4 || cell.State != "admitted" || cell.Sequence != scan.Seq(4+i) {
			t.Fatalf("position 2 ledger slot %d = %+v", i, cell)
		}
	}
}

// T29c: a scoped traversal visits only its selected wheel position. The
// scope records that one position as complete but stays partial, because a
// subset is never the warehouse-wide conclusion.
func TestTraverseScopedPositionsOnlyWalkTheSelection(t *testing.T) {
	game := newScriptedGame()
	game.setList(1, nil)
	game.setList(4, listOf(2))
	h := newTraversalHarness(t, game)
	if err := h.inv.SetScanPositions([]int{4}); err != nil {
		t.Fatalf("SetScanPositions: %v", err)
	}
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 2 {
		t.Fatalf("admitted %d observations, want position 4's two", len(obs))
	}
	for _, o := range obs {
		if o.Position != 4 {
			t.Fatalf("observation at position %d, want only 4", o.Position)
		}
	}
	ops := game.opsSnapshot()
	if clicks := countWheelClicks(ops, game.layout); clicks != 1 {
		t.Fatalf("%d wheel clicks, want one switch to position 4", clicks)
	}
	if clicks := countFilterClicks(ops, game.layout); clicks != 4 {
		t.Fatalf("%d filter-control clicks, want one position's reset and S flow", clicks)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 1 {
		t.Fatalf("%d top drags, want one for position 4", drags)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo); drags != 1 {
		t.Fatalf("%d advance drags, want one for position 4", drags)
	}
	scope := h.scope()
	if scope.Coverage != "partial" || len(scope.Positions) != 1 {
		t.Fatalf("scope = coverage %q positions %+v, want partial with only position 4", scope.Coverage, scope.Positions)
	}
	entry := scope.Positions[0]
	if entry.Position != 4 || !entry.Complete || !entry.Top || !entry.Bottom {
		t.Fatalf("position 4 ledger = %+v, want complete", entry)
	}
}

// T29d: an explicitly selected full range is still a scoped rescan and
// cannot claim complete warehouse coverage.
func TestTraverseExplicitFullSelectionStaysPartial(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	h := newTraversalHarness(t, game)
	h.inv.RequirePanelRangeProof = true
	h.inv.Matcher = rangeMatcher{Matcher: h.inv.Matcher, game: game}
	if err := h.inv.SetScanPositions([]int{1, 2, 3, 4, 5, 6}); err != nil {
		t.Fatalf("SetScanPositions: %v", err)
	}
	h.start()
	h.endCompleted()
	scope := h.scope()
	if scope.Sort != "verified" || scope.Coverage != "partial" || len(scope.Positions) != 6 {
		t.Fatalf("scope = sort %q coverage %q positions %d, want verified/partial over six",
			scope.Sort, scope.Coverage, len(scope.Positions))
	}
	for i, entry := range scope.Positions {
		if entry.Position != i+1 || !entry.Complete || !entry.Range.Verified {
			t.Fatalf("position %d ledger = %+v, want complete", i+1, entry)
		}
	}
}

// T29b: a verified scroll at the end of position 1 whose new viewport holds
// no admitted disc must not leak its scrollEvidence into position 2's first
// capture.
func TestTraverseScrollEvidenceDoesNotLeakAcrossPositions(t *testing.T) {
	items := make([]bool, 36)
	for i := 0; i < 20; i++ {
		items[i] = true // rows 0..4; rows 5..8 are empty
	}
	game := newScriptedGame(items...)
	game.setList(2, listOf(1))
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 21 {
		t.Fatalf("admitted %d, want 20 at position 1 and 1 at position 2", len(obs))
	}
	first := obs[20]
	if first.Position != 2 || first.ScrollEvidence != "" {
		t.Fatalf("position 2's first capture = %+v, want no inherited scrollEvidence", first)
	}
	// Position 1 spent one advance drag and its bottom confirmation; every
	// later position contributes its bottom confirmation only.
	drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.ScrollFrom, game.layout.ScrollTo)
	if drags != 7 {
		t.Fatalf("%d advance drags, want position 1's verified scroll plus six bottom confirmations", drags)
	}
}

// T30: an ineffective wheel click is retried within the bound and the
// switch then succeeds.
func TestTraverseWheelSwitchRetriesThenSucceeds(t *testing.T) {
	game := newScriptedGame()
	game.setList(1, listOf(1))
	game.wheel = 2
	game.ignoreWheelClicks = 2
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 1 || obs[0].Position != 1 {
		t.Fatalf("observations = %v, want one at position 1", positions(obs))
	}
	if clicks := countOps(game.opsSnapshot(), platform.InputClick, game.layout.Wheel[0], image.Point{}); clicks != 3 {
		t.Fatalf("%d clicks on wheel position 1, want 3 (1 + 2 retries)", clicks)
	}
}

// T31: a wheel click that never takes effect ends only that position after
// the retry bound; the remaining positions are still prepared and walked,
// and the session reports partial coverage.
func TestTraverseWheelSwitchRetriesExhaustedDegradesPosition(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.ignoreWheelClicksAt = 2
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 0 {
		t.Fatalf("a failed switch admits nothing: %+v", snap.Counts)
	}
	h.requireCompletePosition(1)
	h.requireIncompletePosition(2, "wheel", collect.CodeNavigationMismatch)
	for pos := 3; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
	if clicks := countOps(game.opsSnapshot(), platform.InputClick, game.layout.Wheel[1], image.Point{}); clicks != 3 {
		t.Fatalf("%d clicks on wheel position 2, want 3 (1 + 2 retries)", clicks)
	}
}

// T32: an S rarity click whose effect never appears leaves the funnel clear
// after the panel closes; that position ends incomplete before any list
// visit and the later positions are still prepared. The precheck accepted
// the active filter that was present at the start, and the observed scope
// still reports that pre-preparation state.
func TestTraverseSFilterNotActiveDegradesPosition(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.filter = "active"
	game.sClickDoesNothingAt = 1
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 0 {
		t.Fatalf("a failed S selection admits nothing: %+v", snap.Counts)
	}
	ops := game.opsSnapshot()
	if clicks := countSlotClicks(ops, game.layout); clicks != 0 {
		t.Fatalf("%d slot clicks before the funnel check", clicks)
	}
	if clicks := countFilterClicks(ops, game.layout); clicks != 6*4 {
		t.Fatalf("%d filter-control clicks, want open/reset/S/close for every position", clicks)
	}
	if drags := countOps(ops, platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 5 {
		t.Fatalf("%d top drags, want one for each healthy position after the failed one", drags)
	}
	h.requireIncompletePosition(1, "filter", collect.CodeNavigationMismatch)
	for pos := 2; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
	if scope := string(h.inv.ObservedScope()); !strings.Contains(scope, `"filterAtStart":"active"`) {
		t.Fatalf("observed scope %s lacks the active filter at start", scope)
	}
}

// T32f: when preparation keeps failing across positions, the third
// incomplete position stops the whole scan instead of letting a systemic
// failure look like a plausible partial result.
func TestTraverseIncompletePositionLimitStops(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.sClickDoesNothing = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodePositionFailureLimit)
	if snap.Counts.Captured != 0 {
		t.Fatalf("failed preparations admit nothing: %+v", snap.Counts)
	}
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "limit of 3") {
		t.Fatalf("the limit trigger does not name the threshold: %+v", snap.Trigger)
	}
	scope := h.scope()
	if len(scope.Positions) != 3 || scope.Coverage != "partial" {
		t.Fatalf("scope = %+v, want three recorded positions and partial coverage", scope)
	}
	for i, entry := range scope.Positions {
		if entry.Complete || entry.Stage != "filter" || entry.ReasonCode != collect.CodeNavigationMismatch || entry.Reason == "" {
			t.Fatalf("position %d ledger = %+v, want an incomplete filter failure with a reason", i+1, entry)
		}
	}
	// Three positions each opened, reset, selected S and closed the panel;
	// no position reached the top.
	if clicks := countFilterClicks(game.opsSnapshot(), game.layout); clicks != 3*4 {
		t.Fatalf("%d filter-control clicks, want three full panel visits before the limit", clicks)
	}
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 0 {
		t.Fatalf("%d top drags after three failed preparations", drags)
	}
}

func TestTraverseScopedPositionsAllIncompleteFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		positions []int
	}{
		{"one position", []int{4}},
		{"two positions", []int{2, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			game := newScriptedGame()
			game.sClickDoesNothing = true
			h := newTraversalHarness(t, game)
			if err := h.inv.SetScanPositions(tc.positions); err != nil {
				t.Fatal(err)
			}
			h.start()
			snap := h.endFailed(collect.CodePositionFailureLimit)
			if !strings.Contains(snap.Trigger.Message, fmt.Sprintf("limit of %d", len(tc.positions))) {
				t.Errorf("the trigger does not name the selected threshold: %+v", snap.Trigger)
			}
			if snap.Counts.Captured != 0 {
				t.Fatalf("failed preparations admitted items: %+v", snap.Counts)
			}
			scope := h.scope()
			if len(scope.Positions) != len(tc.positions) || scope.Coverage != "partial" {
				t.Fatalf("scope = %+v, want partial coverage for %v", scope, tc.positions)
			}
			for i, entry := range scope.Positions {
				if entry.Position != tc.positions[i] || entry.Complete || entry.Stage != "filter" ||
					entry.ReasonCode != collect.CodeNavigationMismatch || entry.Reason == "" {
					t.Errorf("position ledger = %+v, want incomplete position %d with the filter failure", entry, tc.positions[i])
				}
			}
		})
	}
}

func TestTraverseScopedPositionsOneCompleteFinishes(t *testing.T) {
	game := newScriptedGame()
	game.sClickDoesNothingAt = 2
	h := newTraversalHarness(t, game)
	if err := h.inv.SetScanPositions([]int{2, 4}); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.endCompleted()

	scope := h.scope()
	if len(scope.Positions) != 2 || scope.Coverage != "partial" {
		t.Fatalf("scope = %+v, want partial coverage for positions 2 and 4", scope)
	}
	if first := scope.Positions[0]; first.Position != 2 || first.Complete || first.Stage != "filter" {
		t.Errorf("first position = %+v, want incomplete position 2", first)
	}
	if second := scope.Positions[1]; second.Position != 4 || !second.Complete || !second.Top || !second.Bottom {
		t.Errorf("second position = %+v, want position 4 with complete coverage of its empty list", second)
	}
}

// T32b: the combined reset and S selection is accepted: after the panel
// closes, an active funnel is the only evidence available, so the walk
// continues. A clear funnel still stops (T32).
func TestTraverseSFilterActiveContinues(t *testing.T) {
	game := newScriptedGame(true)
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	if obs := h.observations(); len(obs) != 1 {
		t.Fatalf("admitted %d, want 1", len(obs))
	}
	if got := game.filterState(); got != "active" {
		t.Fatalf("funnel %q after preparation, want active", got)
	}
	if clicks := countFilterClicks(game.opsSnapshot(), game.layout); clicks != 6*4 {
		t.Fatalf("%d filter-control clicks, want open/reset/S/close for every position", clicks)
	}
}

// T32c: the default daily preparation keeps one panel visit per position.
func TestTraverseDailyFilterPreparationKeepsOnePanelVisit(t *testing.T) {
	game := newScriptedGame(true)
	h := newTraversalHarness(t, game)
	h.inv.ScrollBudget = 80 * time.Millisecond
	h.start()
	h.endCompleted()

	ops := game.opsSnapshot()
	if got := countOps(ops, platform.InputClick, game.layout.FilterButton, image.Point{}); got != 6 {
		t.Fatalf("%d panel opens, want one per position", got)
	}
	if got := countOps(ops, platform.InputClick, game.layout.PanelClose, image.Point{}); got != 6 {
		t.Fatalf("%d panel closes, want one per position", got)
	}
	sequence := filterControlSequence(ops, game.layout)
	want := []string{"open", "reset", "s", "close"}
	if len(sequence) != 6*len(want) || fmt.Sprint(sequence[:len(want)]) != fmt.Sprint(want) {
		t.Fatalf("filter sequence starts %v, want %v repeated for every position", sequence, want)
	}
}

// T32d: an active old filter is reset and S is selected in the same panel
// visit. Every position opens and closes the filter panel exactly once.
func TestTraverseFilterResetAndSShareOnePanelVisit(t *testing.T) {
	game := newScriptedGame(true)
	game.filter = "active"
	game.sSelected = true
	h := newTraversalHarness(t, game)
	h.inv.ScrollBudget = 80 * time.Millisecond
	h.start()
	h.endCompleted()

	if got := len(h.observations()); got != 1 {
		t.Fatalf("admitted %d, want 1", got)
	}
	if got := game.filterState(); got != "active" {
		t.Fatalf("funnel %q after preparation, want active", got)
	}
	if !game.sSelectedState() {
		t.Fatal("the S rarity control is not selected after the combined preparation")
	}
	ops := game.opsSnapshot()
	if got := countOps(ops, platform.InputClick, game.layout.FilterButton, image.Point{}); got != 6 {
		t.Fatalf("%d panel opens, want one per position", got)
	}
	if got := countOps(ops, platform.InputClick, game.layout.PanelClose, image.Point{}); got != 6 {
		t.Fatalf("%d panel closes, want one per position", got)
	}
	sequence := filterControlSequence(ops, game.layout)
	want := []string{"open", "reset", "s", "close"}
	if len(sequence) != 6*len(want) || fmt.Sprint(sequence[:len(want)]) != fmt.Sprint(want) {
		t.Fatalf("filter sequence starts %v, want %v repeated for every position", sequence, want)
	}
}

// T32e: a reset that makes the panel page undecidable stops with
// navigationMismatch; the traversal never closes or clicks around it.
func TestTraverseFilterResetStopsOnUndecidablePanel(t *testing.T) {
	game := newScriptedGame(true)
	game.resetMakesUnknown = true
	h := newTraversalHarness(t, game)
	h.inv.ActionBudget = 100 * time.Millisecond
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Counts.Captured != 0 {
		t.Fatalf("an undecidable reset page admits nothing: %+v", snap.Counts)
	}
	ops := game.opsSnapshot()
	if got := countFilterClicks(ops, game.layout); got != 2 {
		t.Fatalf("%d filter-control clicks, want only open/reset before stopping", got)
	}
	if got := countOps(ops, platform.InputClick, game.layout.PanelClose, image.Point{}); got != 0 {
		t.Fatalf("%d close clicks after the reset page became undecidable", got)
	}
}

// T33: two return-to-top flings without progress end only that position;
// mid-list starts are accepted by the precheck and the later positions are
// still walked.
func TestTraverseTopWithoutProgressDegradesPosition(t *testing.T) {
	game := newScriptedGame(listOf(36)...) // nine rows
	game.viewport = 3
	game.topStuck = true
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 0 {
		t.Fatalf("a failed return to top admits nothing: %+v", snap.Counts)
	}
	// Two failed flings at position 1 plus one confirmation for each of the
	// five empty later positions.
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 7 {
		t.Fatalf("%d top drags, want two before the position ends and five later confirmations", drags)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 0 {
		t.Fatalf("%d slot clicks before the top was reached", clicks)
	}
	h.requireIncompletePosition(1, "top", collect.CodeNavigationMismatch)
	for pos := 2; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
}

// T33b: a wheel change during a return-to-top fling plus a later top
// failure is session-fatal, not a position-level top failure. The scanner
// never touches the wheel, so the position-level explanation would hide
// someone operating the game.
func TestTopFlingWheelChangeStopsSession(t *testing.T) {
	game := newScriptedGame(listOf(36)...) // position 1: nine rows, mid-list start
	game.setList(2, listOf(60))            // position 2: twelve rows, mid-list target
	game.viewport = 3
	game.topStuck = true
	game.wheelAfterTopDrag = 2
	game.wheelAfterTopDragViewport = 5
	h := newTraversalHarness(t, game)
	h.inv.ScrollBudget = 100 * time.Millisecond
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Counts.Captured != 0 {
		t.Fatalf("a failed return to top admits nothing: %+v", snap.Counts)
	}
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "changed the wheel position to 2") {
		t.Fatalf("the trigger does not name the wheel change: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T33c: the same rule for the top confirmation. The wheel changes on the
// first confirmation drag; the confirmation then fails at the new wheel and
// the session stops instead of marking position 1 incomplete.
func TestTopConfirmWheelChangeStopsSession(t *testing.T) {
	game := newScriptedGame(listOf(20)...) // position 1: top, one viewport
	game.setList(2, listOf(60))            // position 2: twelve rows, mid-list target
	game.viewport = 0
	game.topStuck = true
	game.wheelAfterTopDrag = 2
	game.wheelAfterTopDragViewport = 5
	h := newTraversalHarness(t, game)
	h.inv.ScrollBudget = 80 * time.Millisecond
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Counts.Captured != 0 {
		t.Fatalf("a failed top confirmation admits nothing: %+v", snap.Counts)
	}
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "changed the wheel position to 2") {
		t.Fatalf("the trigger does not name the wheel change: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T34: a Lost verdict during the return-to-top flings is allowed and the
// walk continues to the top and the list's end.
func TestTraverseTopLostThenContinues(t *testing.T) {
	game := newScriptedGame(listOf(24)...) // six rows
	game.viewport = 5
	game.topJumpRows = 5
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	lost := new(loseNextScrollMatcher)
	lost.Matcher = h.inv.Matcher
	lost.armed = true
	h.inv.Matcher = lost
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 24 {
		t.Fatalf("admitted %d, want all 24 after the lost fling", got)
	}
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 7 {
		t.Fatalf("%d top drags, want two at position 1 and one per empty position", drags)
	}
}

// T35: a mid-list start is prepared automatically: the precheck accepts
// it and the walk begins at the top.
func TestTraversePrecheckAcceptsMidListStart(t *testing.T) {
	game := newScriptedGame(listOf(24)...) // six rows
	game.viewport = 5
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 24 {
		t.Fatalf("admitted %d, want all 24", len(obs))
	}
	if obs[0].Viewport != 0 || obs[0].Row != 0 || obs[0].Column != 0 {
		t.Fatalf("first admission = %+v, want the top of the list", obs[0])
	}
	if scope := string(h.inv.ObservedScope()); !strings.Contains(scope, `"startPosition":1`) {
		t.Fatalf("observed scope %s lacks the start position", scope)
	}
}

// T35b: a stale scrollbar that claims the top while the list is still
// mid-way must not start traversal there. The confirmation drag moves the
// list closer to its real start, and only the settled top admits items.
func TestTraverseTopClaimMustSettleAtRealStart(t *testing.T) {
	game := newScriptedGame(listOf(36)...) // nine rows
	game.viewport = 4
	game.topJumpRows = 2
	game.falseTopViewport = 2
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	h.endCompleted()

	obs := h.observations()
	if len(obs) != 36 {
		t.Fatalf("admitted %d, want all 36 after the real top settled", len(obs))
	}
	if obs[0].Viewport != 0 || obs[0].Row != 0 || obs[0].Column != 0 {
		t.Fatalf("first admission = %+v, want the top of the list", obs[0])
	}
	if drags := countOps(game.opsSnapshot(), platform.InputDrag, game.layout.TopFrom, game.layout.TopTo); drags != 8 {
		t.Fatalf("%d top drags, want one fling and two confirmations at position 1 plus one per empty position", drags)
	}
}

// T36: delayed wheel and panel effects still settle within the budgets.
func TestTraversePreparationAnimationLag(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.effectLag = 8
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	if got := len(h.observations()); got != 0 {
		t.Fatalf("an all-empty inventory admitted %d", got)
	}
	if clicks := countFilterClicks(game.opsSnapshot(), game.layout); clicks != 6*4 {
		t.Fatalf("%d filter-control clicks, want every position prepared", clicks)
	}
}

// T37: a degraded later position keeps the earlier position's admissions
// in the usable result and reports its own reason; the walk continues.
func TestTraverseRetainsAdmittedOnDegradedPosition(t *testing.T) {
	game := newScriptedGame(listOf(2)...)
	game.setList(2, listOf(1))
	game.sClickDoesNothingAt = 2
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endCompleted()
	if snap.Counts.Captured != 2 {
		t.Fatalf("captured = %+v, want the first position's two admissions", snap.Counts)
	}
	obs := h.observations()
	if len(obs) != 2 || obs[0].Position != 1 || obs[1].Position != 1 {
		t.Fatalf("observations = %v, want two at position 1", positions(obs))
	}
	h.requireCompletePosition(1)
	h.requireIncompletePosition(2, "filter", collect.CodeNavigationMismatch)
	h.requireCompletePosition(3)
}

// T37b: a failure that leaves the verified filter panel open must not leak
// into the next position. Its preparation closes the panel through the
// normal verified click and then runs its own wheel/filter/top sequence.
func TestTraverseFilterFailureDoesNotPolluteNextPosition(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.failCloseAtOpen = 2 // position 2's close never takes effect
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	h.requireIncompletePosition(2, "filter", collect.CodeNavigationMismatch)
	h.requireCompletePosition(3)
	ops := game.opsSnapshot()
	if opens := countOps(ops, platform.InputClick, game.layout.FilterButton, image.Point{}); opens != 6 {
		t.Fatalf("%d panel opens, want one per position", opens)
	}
	// One close per clean position, three refused close clicks at position
	// 2, and the recovery close of the panel it left open during position
	// 3's preparation.
	if closes := countOps(ops, platform.InputClick, game.layout.PanelClose, image.Point{}); closes != 9 {
		t.Fatalf("%d panel closes, want 3 refused attempts plus six successful closes", closes)
	}
	if got := game.filterState(); got != "active" {
		t.Fatalf("funnel %q after recovery, want active", got)
	}
}

// T37e: a funnel click that never opens the panel is a position
// preparation failure; the later positions still prepare and walk.
func TestTraverseFilterPanelOpenFailureDegradesPosition(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.filterButtonDoesNothingAt = 1
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	h.requireIncompletePosition(1, "filter", collect.CodeNavigationMismatch)
	for pos := 2; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
	// Three refused open clicks at position 1 plus one open per later
	// position.
	if opens := countOps(game.opsSnapshot(), platform.InputClick, game.layout.FilterButton, image.Point{}); opens != 8 {
		t.Fatalf("%d panel opens, want 3 refused attempts and five successful opens", opens)
	}
}

// T37f: a funnel click that makes the page undecidable is not a position
// preparation failure: the page itself is no longer verifiable, so the
// session stops before any later position.
func TestTraverseFilterPanelOpenUnknownStops(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.filterClickMakesUnknownAt = 1
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "became undecidable") {
		t.Fatalf("the trigger does not preserve the page-level cause: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T37g: a reset that closes the panel back to the verified warehouse list
// is a filter-preparation failure for that position; the next position
// starts cleanly.
func TestTraverseResetPanelCloseDegradesPosition(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.resetClosesPanelAt = 1
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	h.requireIncompletePosition(1, "filter", collect.CodeNavigationMismatch)
	h.requireCompletePosition(2)
}

// T37h: the same unexpected close while selecting S is also confined to
// the position.
func TestTraverseSelectSPanelCloseDegradesPosition(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.sClosesPanelAt = 1
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	h.requireIncompletePosition(1, "filter", collect.CodeNavigationMismatch)
	h.requireCompletePosition(2)
}

// T37i: an S click that makes the page undecidable stops the session
// instead of degrading the position.
func TestTraverseSelectSPanelUnknownStops(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.sClickMakesUnknownAt = 1
	h := newTraversalHarness(t, game)
	h.start()
	h.endFailed(collect.CodeNavigationMismatch)
	h.requireFatallyStoppedPosition(1)
}

// T37j: a displacement candidate followed by a non-warehouse page is a
// page-level failure, not positionLost. The retained candidate must not
// hide the popup, loading page or lost stream that ended the wait.
func TestScrollPageDepartureAfterCandidateStopsSession(t *testing.T) {
	items := make([]bool, 120)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.inv.Matcher = &unknownAfterCandidateMatcher{Matcher: h.inv.Matcher}
	h.start()
	snap := h.endFailed(collect.CodePositionLost)
	if snap.Counts.Captured != 20 {
		t.Fatalf("the first viewport's admissions must stand: %+v", snap.Counts)
	}
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "did not settle") {
		t.Fatalf("the trigger does not preserve the unverified scroll cause: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T37k: the bottom confirmation's retained candidate has the same rule: a
// non-warehouse page after the candidate stops the session.
func TestBottomPageDepartureAfterCandidateStopsSession(t *testing.T) {
	items := make([]bool, 36)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.forceBottom = true
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.inv.Matcher = &unknownAfterCandidateMatcher{Matcher: h.inv.Matcher}
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Counts.Captured != 20 {
		t.Fatalf("the first viewport's admissions must stand: %+v", snap.Counts)
	}
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "could not verify that the list stayed at the end") {
		t.Fatalf("the trigger does not preserve the bottom-confirmation cause: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T37l: the scanner never touches the wheel, so a wheel change during an
// advance scroll is a session-fatal page-level change, not positionLost.
func TestScrollWheelChangeStopsSession(t *testing.T) {
	items := make([]bool, 120)
	for i := range items {
		items[i] = true
	}
	game := newScriptedGame(items...)
	game.wheelAfterAdvance = 2
	h := newTraversalHarness(t, game)
	useScrollFrameClock(h, 800*time.Millisecond, 50*time.Millisecond)
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "changed the wheel position to 2") {
		t.Fatalf("the trigger does not name the wheel change: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T37m: a wheel change during the bottom confirmation is session-fatal in
// the same way.
func TestBottomWheelChangeStopsSession(t *testing.T) {
	game := newScriptedGame(listOf(20)...)
	game.wheelAfterAdvance = 2
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "changed the wheel position to 2") {
		t.Fatalf("the trigger does not name the wheel change: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T37n: the panel visit only clicks panel controls, so a wheel change
// observed after closing the panel means someone operated the game. It is
// session-fatal and is not degraded to a filter-preparation failure.
func TestWheelChangeAfterPanelCloseStopsSession(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	game.wheelAfterPanelClose = 2
	h := newTraversalHarness(t, game)
	h.start()
	snap := h.endFailed(collect.CodeNavigationMismatch)
	if snap.Trigger == nil || !strings.Contains(snap.Trigger.Message, "changed the wheel position to 2") {
		t.Fatalf("the trigger does not name the wheel change: %+v", snap.Trigger)
	}
	h.requireFatallyStoppedPosition(1)
}

// T37c: a session-fatal premise failure while preparing a position is not
// degraded. The walk stops immediately and no later position starts.
func TestTraverseSessionFatalDuringPreparationStops(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	h := newTraversalHarness(t, game)
	orig := h.session.DispatchFn
	h.session.DispatchFn = func(op platform.InputOp) platform.InputResult {
		if op.Kind == platform.InputClick && op.At.Eq(game.layout.Wheel[1]) {
			return platform.InputResult{Status: platform.InputNotDispatched,
				Denial: platform.NewFault(platform.CodeFocusLost, "focus lost in the script")}
		}
		return orig(op)
	}
	h.start()
	h.endFailed(platform.CodeFocusLost)
	scope := h.scope()
	if len(scope.Positions) != 2 {
		t.Fatalf("recorded %d positions before the fatal stop, want position 1 and the stopped position 2: %+v",
			len(scope.Positions), scope.Positions)
	}
	if !scope.Positions[0].Complete {
		t.Fatalf("position 1 ledger = %+v, want complete", scope.Positions[0])
	}
	if stopped := scope.Positions[1]; stopped.Complete || stopped.Stage != "" || stopped.Reason != "" {
		t.Fatalf("the fatally stopped position 2 = %+v, want an uncredited entry without a position-level reason", stopped)
	}
}

// T37d: an identified sort alone leaves the range of a legacy walk unproven.
func TestTraverseLegacySortAloneLeavesCoveragePartial(t *testing.T) {
	game := newScriptedGame(make([]bool, 20)...)
	h := newTraversalHarness(t, game)
	h.inv.Matcher = sortVerifiedMatcher{Matcher: h.inv.Matcher}
	h.start()
	h.endCompleted()
	scope := h.scope()
	if scope.Sort != "verified" || scope.Coverage != "partial" {
		t.Fatalf("scope = sort %q coverage %q, want verified/partial", scope.Sort, scope.Coverage)
	}
	for pos := 1; pos <= 6; pos++ {
		h.requireCompletePosition(pos)
	}
}

// T38: a three-substat disc's observation carries no sub4 line; the
// context still carries the badge and the selected border.
func TestTraverseThreeSubstatObservationOmitsSub4(t *testing.T) {
	game := newScriptedGame(true)
	game.substats4 = false
	h := newTraversalHarness(t, game)
	h.start()
	h.endCompleted()
	obs := h.observations()
	if len(obs) != 1 {
		t.Fatalf("admitted %d, want 1", len(obs))
	}
	if len(obs[0].Lines) != 6 {
		t.Fatalf("lines = %d, want name/level/main/sub1..3", len(obs[0].Lines))
	}
	for _, line := range obs[0].Lines {
		if line.Role == collect.LineSub4 {
			t.Fatalf("a three-substat observation carries sub4: %+v", obs[0].Lines)
		}
	}
	if len(obs[0].Context) != 4 ||
		obs[0].Context[0].Role != collect.LineQualityBadge ||
		obs[0].Context[1].Role != collect.LineSelectedCell ||
		obs[0].Context[2].Role != collect.LineDetailAvatar ||
		obs[0].Context[3].Role != collect.LineListAvatar {
		t.Fatalf("context = %+v, want qualityBadge, selectedCell, detailAvatar and listAvatar", obs[0].Context)
	}
}

// T39: the injected projection runs once per admission and its result is
// what the kernel carries.
func TestTraverseProjectInjection(t *testing.T) {
	game := newScriptedGame(true, true)
	h := newTraversalHarness(t, game)
	var seen []collect.Observation
	h.inv.Project = func(obs collect.Observation) (any, error) {
		seen = append(seen, obs)
		return obs, nil
	}
	h.start()
	h.endCompleted()
	if len(seen) != 2 {
		t.Fatalf("project ran %d times, want one per admission", len(seen))
	}
	for i, obs := range seen {
		if obs.Position != 1 || obs.Quality != collect.QualityS || len(obs.Lines) != 7 {
			t.Fatalf("projected observation %d = %+v", i+1, obs)
		}
	}
	if got := len(h.observations()); got != 2 {
		t.Fatalf("admitted %d, want 2", got)
	}
}

// T40: a projection error fails that admission and stops the walk without
// admitting anything.
func TestTraverseProjectErrorStops(t *testing.T) {
	game := newScriptedGame(true)
	h := newTraversalHarness(t, game)
	h.inv.Project = func(obs collect.Observation) (any, error) {
		return nil, fmt.Errorf("projection refused")
	}
	h.start()
	snap := h.endFailed(collect.CodeEvidenceFailed)
	if snap.Counts.Captured != 0 {
		t.Fatalf("a failed projection admits nothing: %+v", snap.Counts)
	}
	if clicks := countSlotClicks(game.opsSnapshot(), game.layout); clicks != 1 {
		t.Fatalf("%d slot clicks, want the one refused admission", clicks)
	}
	entry := h.scope().Positions[0]
	if entry.Visits != 0 || entry.Ledger == nil || len(entry.Ledger.Slots) != 1 ||
		entry.Ledger.Slots[0].State != "unresolved" || entry.Ledger.Slots[0].Sequence != 0 {
		t.Fatalf("failed projection ledger = %+v", entry)
	}
}
