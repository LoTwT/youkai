package collect

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

func TestStorageFocusRequiresTextInEachPresentBand(t *testing.T) {
	m := NewPixelMatcher(StorageLayout(), StorageCalibration())
	before := image.NewRGBA(m.L.Content)
	for _, line := range m.L.DetailLines {
		if line.Role != LineSub4 {
			draw.Draw(before, line.Rect, image.White, image.Point{}, draw.Src)
		}
	}
	filled := &DetailEvidence{Quality: QualityS, Substats: 3}
	if m.storageDetailLinesReady(nil, filled) {
		t.Fatal("missing pixels cannot prove readable text")
	}
	if !m.storageDetailLinesReady(before, filled) {
		t.Fatal("three populated substat bands must pass when there is no fourth")
	}
	after := image.NewRGBA(m.L.Content)
	copy(after.Pix, before.Pix)
	draw.Draw(after, m.detailLine(LineSub2), image.Black, image.Point{}, draw.Src)
	if m.storageDetailLinesReady(after, filled) || m.storageTextWithin(before, after, m.C.DetailSameMax) {
		t.Fatal("a missing required text band must invalidate the faster admission")
	}
}

func TestStorageFocusDetailRequest(t *testing.T) {
	start := time.Now()
	previous := start.Add(175 * time.Millisecond)
	native := 20 * time.Millisecond
	got := focusedStorageDetailRequest(previous, previous, native, start.Add(155*time.Millisecond), focusedDetailSpan, 2, 3)
	// stableSince + focusedDetailSpan + 2ms = start+181ms, earlier than previous+12ms (start+187ms);
	// minus native (20ms) gives start+161ms, clamped up to after (previous = start+175ms).
	if want := previous; !got.After.Equal(want) {
		t.Fatalf("confirmation capture starts at %v, want %v", got.After.Sub(start), want.Sub(start))
	}
	got = focusedStorageDetailRequest(previous, previous, 2*time.Millisecond, start.Add(155*time.Millisecond), focusedDetailSpan, 2, 3)
	if want := start.Add(179 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("low-native confirmation capture starts at %v, want %v", got.After.Sub(start), want.Sub(start))
	}
	got = focusedStorageDetailRequest(previous, previous, native, time.Time{}, 200*time.Millisecond, 0, 3)
	if want := previous.Add(3 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("transition capture starts at %v, want %v", got.After, want)
	}
	after := start.Add(205 * time.Millisecond)
	got = focusedStorageDetailRequest(after, previous, native, start, 200*time.Millisecond, 3, 3)
	if !got.After.Equal(after) {
		t.Fatalf("a capture must not be requested before freshness fence %v, got %v", after, got.After)
	}
	stableSince := previous.Add(-10 * time.Millisecond)
	got = focusedStorageDetailRequest(previous, previous, native, stableSince, earlyDetailSpan, 2, 3)
	if want := previous; !got.After.Equal(want) {
		t.Fatalf("early confirmation starts at %v, want %v", got.After, want)
	}
	got = focusedStorageDetailRequest(previous, previous, 0, stableSince, earlyDetailSpan, 1, 3)
	if want := previous.Add(3 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("missing strict sample should be polled at %v, got %v", want, got.After)
	}
}

func TestStorageFocusRowStartRequiresAdjacentSelection(t *testing.T) {
	m := newPixelMatcher(StorageLayout(), StorageCalibration(), storageconfig.WindowsSettings())
	target := m.L.Columns
	list := &ListEvidence{
		Selected:  target - 1,
		Occupied:  make([]bool, len(m.L.Slots)),
		Positions: make([]PositionVerdict, len(m.L.Slots)),
	}
	run := &inventoryRun{
		inv:          &Inventory{focusedStorageDetail: true},
		filterActive: true,
		ledger:       &slotLedger{},
		rangeProof:   positionRange{Verified: true},
		listMatch:    PageMatch{List: list},
	}
	pre := platform.Frame{Content: m.L.Content, Image: image.NewRGBA(m.L.Content)}
	if run.focusedStorageAnchor(m, pre, target) == nil {
		t.Fatal("focused attribution should allow the adjacent row start in the same viewport")
	}
	run.lastScrollEvidence = "committed visible rows"
	if run.focusedStorageAnchor(m, pre, target) == nil {
		t.Fatal("a verified post-scroll adjacent target should be allowed to use focused attribution")
	}
	run.lastScrollEvidence = ""
	bottomStart := len(m.L.Slots) - m.L.Columns
	list.Selected = bottomStart - 1
	if run.focusedStorageAnchor(m, pre, bottomStart) != nil {
		t.Fatal("the first target in the bottom visible row must stay on the ordinary path before bottom")
	}
	list.Bottom = true
	if run.focusedStorageAnchor(m, pre, bottomStart) == nil {
		t.Fatal("the first target in the bottom visible row should allow focused attribution once at bottom")
	}
	list.Bottom = false
	list.Selected = target - 1
	list.Selected--
	if run.focusedStorageAnchor(m, pre, target) != nil {
		t.Fatal("a nonadjacent selection cannot anchor the row start")
	}
	list.Selected = target - 1
	pre.Reused = true
	if run.focusedStorageAnchor(m, pre, target) != nil {
		t.Fatal("a repeated capture cannot anchor focused attribution")
	}
}

func TestStoragePreClickReuseRequiresFreshSameRowProof(t *testing.T) {
	layout := StorageLayout()
	now := time.Now()
	tests := []struct {
		name   string
		target int
		change func(*inventoryRun, *int, *bool)
	}{
		{name: "eligible", target: 2},
		{name: "after scroll", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) { run.lastScrollEvidence = "scroll" }},
		{name: "retrying", target: 2, change: func(_ *inventoryRun, attempt *int, _ *bool) { *attempt = 1 }},
		{name: "previous retry", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) { run.preClickAdmissionID = 0 }},
		{name: "geometry changed", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) { run.geo++ }},
		{name: "empty target", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) { run.listMatch.List.Occupied[2] = false }},
		{name: "unknown badge", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) { run.listMatch.List.Positions[2] = PositionVerdict{} }},
		{name: "not focused", target: 2, change: func(_ *inventoryRun, _ *int, focused *bool) { *focused = false }},
		{name: "row boundary", target: layout.Columns},
		{name: "new frame", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) { run.newestFrameID++ }},
		{name: "idle frame", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) {
			run.lastFrame.Reused = true
			run.lastDetailFrame = run.lastFrame
		}},
		{name: "aged frame", target: 2, change: func(run *inventoryRun, _ *int, _ *bool) {
			run.lastFrame.ArrivedAt = now.Add(-13 * time.Millisecond)
			run.lastDetailFrame, run.lastArrived = run.lastFrame, run.lastFrame.ArrivedAt
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := platform.Frame{ID: 7, Geometry: 1, ArrivedAt: now.Add(-2 * time.Millisecond)}
			page := storageReviewPage()
			page.List.Selected = tc.target - 1
			page.List.Occupied[tc.target] = true
			page.List.Positions[tc.target] = PositionVerdict{Position: 1}
			run := inventoryRun{
				inv: &Inventory{Layout: layout, focusedStorageDetail: true}, geo: 1,
				lastFrame: f, lastDetailFrame: f, lastArrived: f.ArrivedAt, newestFrameID: f.ID,
				preClickAdmissionID: f.ID, listMatch: page,
			}
			attempt, focused := 0, true
			if tc.change != nil {
				tc.change(&run, &attempt, &focused)
			}
			if got, want := run.canReuseAdmittedPreClick(run.preClickSeed(tc.target), tc.target, attempt, focused, now), tc.name == "eligible"; got != want {
				t.Fatalf("reuse=%t, want %t", got, want)
			}
		})
	}
}

func TestStorageFocusChangedLineUsesPopulatedBands(t *testing.T) {
	m := NewPixelMatcher(StorageLayout(), StorageCalibration())
	prior := &DetailEvidence{Quality: QualityS, Substats: 3, Position: PositionVerdict{Position: 5}}
	before := platform.Frame{Geometry: 1, Content: m.L.Content, Image: image.NewRGBA(m.L.Content)}
	for _, line := range m.L.DetailLines {
		if line.Role != LineSub4 {
			draw.Draw(before.Image, line.Rect, image.White, image.Point{}, draw.Src)
		}
	}
	after := before
	after.Image = image.NewRGBA(m.L.Content)
	copy(after.Image.Pix, before.Image.Pix)
	if m.storageChangedLine(before, after, prior, prior) {
		t.Fatal("identical detail must stay on the ordinary comparison path")
	}
	draw.Draw(after.Image, m.detailLine(LineSub4), image.White, image.Point{}, draw.Src)
	if m.storageChangedLine(before, after, prior, prior) {
		t.Fatal("a missing fourth substat is not a readable text band")
	}
	copy(after.Image.Pix, before.Image.Pix)
	changed := m.detailLine(LineSub2)
	changed.Max.X = changed.Min.X + 12
	draw.Draw(after.Image, changed, image.Black, image.Point{}, draw.Src)
	if m.CompareDetail(before, after) == DetailDifferent || !m.storageChangedLine(before, after, prior, prior) {
		t.Fatal("an otherwise readable single-line change should survive averaging across unchanged lines")
	}
	if m.storageTextWithin(before.Image, after.Image, 0.25) {
		t.Fatal("the earlier confirmation gate must still distinguish the changed line")
	}
	otherPosition := *prior
	otherPosition.Position = PositionVerdict{Position: 4}
	if m.storageChangedLine(before, after, prior, &otherPosition) {
		t.Fatal("the single-line rule applies only when the independent position badges agree")
	}
	draw.Draw(after.Image, m.detailLine(LineSub2), image.Black, image.Point{}, draw.Src)
	if m.storageChangedLine(before, after, prior, prior) {
		t.Fatal("an empty text band cannot prove a transition")
	}
}

func TestStorageFocusBadgeCacheChecksEveryPixel(t *testing.T) {
	before := image.NewRGBA(image.Rect(0, 0, 16, 16))
	after := image.NewRGBA(image.Rect(3, 4, 13, 14))
	badge := image.Rect(5, 7, 9, 10)
	if sameStorageBadgePixels(nil, after, badge) || sameStorageBadgePixels(before, nil, badge) {
		t.Fatal("missing badge pixels must force a fresh match")
	}
	if !sameStorageBadgePixels(before, after, badge) {
		t.Fatal("identical bytes must compare equal at client coordinates")
	}
	after.SetRGBA(8, 9, color.RGBA{R: 1, A: 255})
	if sameStorageBadgePixels(before, after, badge) || sameStorageBadgePixels(before, after, image.Rect(2, 3, 4, 5)) {
		t.Fatal("changed or missing badge pixels must force a fresh match")
	}
}

type storagePreClickSparseView struct {
	*scrollFastRegionView
	sparseCalls int
}

func (v *storagePreClickSparseView) FrameRegions(ctx context.Context, req platform.FrameRequest, tiles []image.Rectangle) (platform.Frame, error) {
	v.sparseCalls++
	f, err := v.Frame(ctx, req)
	if err != nil {
		return f, err
	}
	var bounds image.Rectangle
	for _, tile := range tiles {
		bounds = bounds.Union(tile)
	}
	pixels := image.NewRGBA(bounds)
	for _, tile := range tiles {
		draw.Draw(pixels, tile, f.Image, tile.Min, draw.Src)
	}
	f.Image = pixels
	f.Coverage = &platform.FrameCoverage{Regions: tiles}
	return f, nil
}

func TestStorageFocusDetailWait(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		weak bool
	}{
		{name: "readable line proves attribution"},
		{name: "weak selection falls back to full frames", weak: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
			inv.ActionBudget, inv.StableFrames = 10*time.Second, 2
			inv.DetailStableSpan = 2 * inv.ActionBudget
			if tc.weak {
				inv.DetailStableSpan = -1
			}
			m := storagePixelMatcher(inv.Matcher)
			const target = 2
			start := time.Now().Add(-focusedDetailFloor)
			makeFrame := func(id uint64, selected, borderHits int) platform.Frame {
				f := storageReviewPixelFrame(m.L, id, 10, 300, 323)
				f.ArrivedAt = start.Add(time.Duration(id-1) * 40 * time.Millisecond)
				weakSelectionReviewBorder(m.L, f, selected, borderHits)
				weakSelectionReviewDetail(m, f, 3)
				if id != 1 {
					band := m.detailLine(LineSub2)
					width := 12
					if tc.weak {
						width = band.Dx() / 3
					}
					band.Max.X = band.Min.X + width
					draw.Draw(f.Image, band, image.Black, image.Point{}, draw.Src)
				}
				return f
			}
			before := makeFrame(1, target-1, m.C.SelectionHitMin)
			strong := makeFrame(2, target, m.C.SelectionHitMin)
			frames := []platform.Frame{strong, makeFrame(3, target, m.C.SelectionHitMin)}
			if tc.weak {
				frames[1] = makeFrame(3, target, 70)
				frames = append(frames, makeFrame(4, target, m.C.SelectionHitMin), makeFrame(5, target, m.C.SelectionHitMin))
			}
			view := &storagePreClickSparseView{scrollFastRegionView: &scrollFastRegionView{
				storageReviewFrames: &storageReviewFrames{frames: frames},
			}}
			pre := m.Match(before)
			run := inventoryRun{
				inv: inv, view: view, geo: before.Geometry, filterActive: true,
				listMatch: pre, lastArrived: before.ArrivedAt, newestFrameID: before.ID,
				rangeProof: positionRange{Verified: true},
			}
			run.ledger = run.newStorageLedger(pre, before.ID)
			out, err := run.awaitDetailFramesWithPacing(t.Context(), before, pre.Detail, target, false, nil, true, before, true)
			if err != nil || out.class != awaitStable || !out.stable || view.sparseCalls != 2 {
				t.Fatalf("detail wait class=%v, stable=%t, sparse reads=%d, err=%v, match=%s", out.class, out.stable, view.sparseCalls, err, out.match.Evidence)
			}
			if tc.weak {
				if !out.sawWeakSelection || out.frame.ID != 5 || out.frame.Coverage != nil || out.focusedStableSpan != 0 {
					t.Fatalf("weak selection must settle on full frame 5: weak=%t, frame=%d, coverage=%v, focused span=%v",
						out.sawWeakSelection, out.frame.ID, out.frame.Coverage, out.focusedStableSpan)
				}
			} else if out.sawDifferent || out.frame.ID != 3 || out.frame.Coverage == nil || out.focusedStableSpan != earlyDetailSpan {
				t.Fatalf("single-line change must settle on sparse frame 3: whole pane changed=%t, frame=%d, coverage=%v, focused span=%v",
					out.sawDifferent, out.frame.ID, out.frame.Coverage, out.focusedStableSpan)
			}
		})
	}
}

func TestStoragePreClickUsesSupportedRegionsAndFullFrameFallback(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	layout, m := inv.Layout, storagePixelMatcher(inv.Matcher)
	full := storageSelectedPatternFrame(layout, 1, 0, 1, 300, 323)
	want := m.Match(full)
	if want.Page != PageDriveStorage {
		t.Fatalf("expected a drive-storage fixture, got %s", want.Evidence)
	}
	for _, tc := range []struct {
		name     string
		focused  bool
		attempt  int
		regional bool
		sparse   bool
		bounds   image.Rectangle
	}{
		{name: "sparse", focused: true, regional: true, sparse: true, bounds: m.storageEvidence},
		{name: "contiguous", regional: true, bounds: m.storageEvidence},
		{name: "unsupported sparse", focused: true, regional: true, bounds: layout.Content},
		{name: "unsupported contiguous", bounds: layout.Content},
		{name: "retry", attempt: 1, regional: true, sparse: true, bounds: layout.Content},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &storageReviewFrames{frames: []platform.Frame{full}}
			region := &scrollFastRegionView{storageReviewFrames: base}
			sparse := &storagePreClickSparseView{scrollFastRegionView: region}
			var view SessionView = base
			if tc.sparse {
				view = sparse
			} else if tc.regional {
				view = region
			}
			run := inventoryRun{
				inv: inv, view: view,
				lastFrame: full, filterActive: true, rangeProof: positionRange{Verified: true},
			}
			f, err := run.storagePreClickReader(tc.attempt, tc.focused)(t.Context(), platform.FrameRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if f.Image.Bounds() != tc.bounds || (f.Coverage != nil) != (tc.sparse && tc.attempt == 0) {
				t.Fatalf("unexpected capture bounds %v and coverage %v", f.Image.Bounds(), f.Coverage)
			}
			if !reflect.DeepEqual(m.Match(f), want) {
				t.Fatal("pre-click capture changed the page verdict")
			}
		})
	}
}

func TestStorageFocusFadeTailToleranceOnlyAppliesToFourSubstats(t *testing.T) {
	m := NewPixelMatcher(StorageLayout(), StorageCalibration())
	four := &DetailEvidence{Quality: QualityS, Substats: 4}
	three := &DetailEvidence{Quality: QualityS, Substats: 3}
	if got := earlyDetailTextTolerance(true, four); got != earlyFullDetailTextMax {
		t.Fatalf("quick 4-substat tolerance = %v, want %v", got, earlyFullDetailTextMax)
	}
	if got := earlyDetailTextTolerance(false, four); got != earlyDetailTextMax {
		t.Fatalf("non-quick 4-substat tolerance = %v, want %v", got, earlyDetailTextMax)
	}
	if got := earlyDetailTextTolerance(true, three); got != earlyDetailTextMax {
		t.Fatalf("quick 3-substat tolerance = %v, want %v", got, earlyDetailTextMax)
	}
	if got := earlyDetailTextTolerance(true, nil); got != earlyDetailTextMax {
		t.Fatalf("nil detail tolerance = %v, want %v", got, earlyDetailTextMax)
	}

	// Verify a minor +1 luma fade-tail step (~0.5 MAD across half the band)
	// passes the 4-substat tolerance but fails the strict 3-substat tolerance.
	a := image.NewRGBA(m.L.Content)
	b := image.NewRGBA(m.L.Content)
	for _, line := range m.L.DetailLines {
		draw.Draw(a, line.Rect, image.NewUniform(color.RGBA{R: 200, G: 200, B: 200, A: 255}), image.Point{}, draw.Src)
		draw.Draw(b, line.Rect, image.NewUniform(color.RGBA{R: 200, G: 200, B: 200, A: 255}), image.Point{}, draw.Src)
		half := line.Rect
		half.Max.X = half.Min.X + half.Dx()/2
		draw.Draw(b, half, image.NewUniform(color.RGBA{R: 201, G: 201, B: 201, A: 255}), image.Point{}, draw.Src)
	}
	if !m.storageTextWithin(a, b, earlyDetailTextTolerance(true, four)) {
		t.Fatal("minor fade-tail brightening should pass 4-substat early tolerance")
	}
	if m.storageTextWithin(a, b, earlyDetailTextTolerance(true, three)) {
		t.Fatal("minor fade-tail brightening must not pass strict 3-substat early tolerance")
	}
}

func TestStorageCurrentListUsesFastScrollRegion(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	m := storagePixelMatcher(inv.Matcher)
	full := storageSelectedPatternFrame(inv.Layout, 1, 0, 1, 300, 323)
	full.ArrivedAt = time.Now()
	next := storageSelectedPatternFrame(inv.Layout, 2, 0, 1, 300, 323)
	next.ArrivedAt = full.ArrivedAt.Add(10 * time.Millisecond)
	regionView := &scrollFastRegionView{storageReviewFrames: &storageReviewFrames{frames: []platform.Frame{next}}}
	preMatch := m.Match(full)
	run := inventoryRun{
		inv: inv, view: regionView, geo: full.Geometry, filterActive: true,
		listMatch: preMatch, lastFrame: full, lastArrived: full.ArrivedAt,
		rangeProof: positionRange{Verified: true},
	}
	run.ledger = run.newStorageLedger(preMatch, full.ID)
	got, err := run.currentList(t.Context())
	if err != nil {
		t.Fatalf("currentList failed: %v", err)
	}
	if got.Image.Bounds() != m.scrollEvidenceRegion {
		t.Fatalf("currentList captured %v, want scrollEvidenceRegion %v", got.Image.Bounds(), m.scrollEvidenceRegion)
	}
}

func TestScrollOKDiagnosticAsyncDrain(t *testing.T) {
	dir := t.TempDir()
	l := StorageLayout()
	before := platform.Frame{ID: 10, Content: l.Content, Image: image.NewRGBA(l.Content), ArrivedAt: time.Now()}
	after := platform.Frame{ID: 12, Content: l.Content, Image: image.NewRGBA(l.Content), ArrivedAt: before.ArrivedAt.Add(50 * time.Millisecond)}
	run := &inventoryRun{
		inv:      &Inventory{Layout: l, DiagnosticDir: dir},
		position: 1,
		viewport: 2,
	}
	run.startDiagnostics()
	run.dumpScrollTrace("scroll-ok", 1, scrollOutcome{displaced: true, settled: true, settleFrameID: 12}, before, after, nil, after, true, true)
	run.closeDiagnostics()
	if run.diagQueue != nil || run.diagDone != nil {
		t.Fatal("closeDiagnostics must clear worker channels")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("diagnostic dirs = %d, want 1", len(entries))
	}
	manifestPath := filepath.Join(dir, entries[0].Name(), "manifest.json")
	if _, err := os.Stat(manifestPath); err != nil {
		t.Fatalf("expected drained scroll-ok manifest at %s: %v", manifestPath, err)
	}
}

func TestStorageFocusAnchorRejectsCumulativeFadeDrift(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	inv.ActionBudget, inv.StableFrames = 10*time.Second, 3
	inv.DetailStableSpan = 2 * inv.ActionBudget
	m := storagePixelMatcher(inv.Matcher)
	const target = 2
	start := time.Now()
	makeFrame := func(id uint64, selected int, bright uint8, delta time.Duration) platform.Frame {
		f := storageReviewPixelFrame(m.L, id, 10, 300, 323)
		f.ArrivedAt = start.Add(delta)
		weakSelectionReviewBorder(m.L, f, selected, m.C.SelectionHitMin)
		weakSelectionReviewDetail(m, f, 3)
		if id != 1 {
			for _, line := range m.L.DetailLines {
				draw.Draw(f.Image, line.Rect, image.NewUniform(color.RGBA{R: bright, G: bright, B: bright, A: 255}), image.Point{}, draw.Src)
			}
		}
		return f
	}
	before := makeFrame(1, target-1, 255, 0)
	// Frames 2 -> 3 -> 4 step by +1 luma each: each adjacent step is 1.0 (< 1.5),
	// but cumulative drift from anchor f2 to f4 is 2.0 (>= earlyFullDetailTextMax=1.5
	// and >= DetailSameMax=2.0), so f4 must restart the streak instead of settling.
	// Frames 5 and 6 then hold steady at 202 across >= 12ms so f6 settles cleanly.
	frames := []platform.Frame{
		makeFrame(2, target, 200, 10*time.Millisecond),
		makeFrame(3, target, 201, 14*time.Millisecond),
		makeFrame(4, target, 202, 24*time.Millisecond),
		makeFrame(5, target, 202, 28*time.Millisecond),
		makeFrame(6, target, 202, 38*time.Millisecond),
	}
	view := &storagePreClickSparseView{scrollFastRegionView: &scrollFastRegionView{
		storageReviewFrames: &storageReviewFrames{frames: frames},
	}}
	pre := m.Match(before)
	run := inventoryRun{
		inv: inv, view: view, geo: before.Geometry, filterActive: true,
		listMatch: pre, lastArrived: before.ArrivedAt, newestFrameID: before.ID,
		rangeProof: positionRange{Verified: true},
	}
	run.ledger = run.newStorageLedger(pre, before.ID)
	out, err := run.awaitDetailFramesWithPacing(t.Context(), before, pre.Detail, target, false, nil, true, before, true)
	if err != nil || out.class != awaitStable || !out.stable {
		t.Fatalf("detail wait class=%v stable=%t err=%v", out.class, out.stable, err)
	}
	if out.frame.ID != 6 {
		t.Fatalf("settled on frame %d, want frame 6 after cumulative drift reset on frame 4", out.frame.ID)
	}
	if run.focusAcceptEarly+run.focusAcceptFocused != 1 {
		t.Fatalf("focus accept counters early=%d focused=%d ordinary=%d, want 1 early/focused acceptance",
			run.focusAcceptEarly, run.focusAcceptFocused, run.focusAcceptOrdinary)
	}
}

func TestStorageCoversDetailRejectsMissingDetailTile(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	m := storagePixelMatcher(inv.Matcher)
	full := storageSelectedPatternFrame(inv.Layout, 1, 0, 1, 300, 323)
	if !m.coversStorageDetail(full) {
		t.Fatal("full frame must cover storage detail")
	}
	listOnly := full
	listOnly.Image = full.Image.SubImage(inv.Layout.ListViewport).(*image.RGBA)
	if m.coversStorageDetail(listOnly) {
		t.Fatal("list-only frame must not satisfy coversStorageDetail")
	}
	evidence := full
	evidence.Image = full.Image.SubImage(m.storageEvidence).(*image.RGBA)
	if !m.coversStorageDetail(evidence) {
		t.Fatal("storageEvidence frame must satisfy coversStorageDetail")
	}
	sparse := evidence
	sparse.Coverage = &platform.FrameCoverage{Regions: m.storageTiles}
	if !m.coversStorageDetail(sparse) {
		t.Fatal("storageTiles sparse frame must satisfy coversStorageDetail")
	}
	noDetail := evidence
	noDetail.Coverage = &platform.FrameCoverage{Regions: m.storageTiles[:len(m.storageTiles)-1]}
	if m.coversStorageDetail(noDetail) {
		t.Fatal("sparse frame missing the detail tile must not satisfy coversStorageDetail")
	}
}

func TestDiagnosticIOSerializesSyncFailureBehindAsyncOK(t *testing.T) {
	run := &inventoryRun{inv: &Inventory{DiagnosticDir: t.TempDir()}}
	run.startDiagnostics()
	defer run.closeDiagnostics()

	var order []string
	started := make(chan struct{})
	release := make(chan struct{})
	run.runDiagnosticIO(false, func() {
		close(started)
		<-release
		order = append(order, "async-ok")
	})
	<-started

	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		run.runDiagnosticIO(true, func() {
			order = append(order, "sync-fail")
		})
	}()
	// Confirm sync failure waits behind the in-flight async job.
	select {
	case <-syncDone:
		t.Fatal("sync diagnostic IO bypassed an in-flight async job")
	case <-time.After(15 * time.Millisecond):
	}
	close(release)
	<-syncDone
	if want := []string{"async-ok", "sync-fail"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("diagnostic IO order = %v, want %v", order, want)
	}
}

func TestStorageFocusTimingPresetsAreWellFormed(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    storageFocusTiming
	}{
		{name: "validated12f0110", p: validatedStorageFocusTiming},
		{name: "tuned", p: tunedStorageFocusTiming},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.p.detailSpan <= 0 || tc.p.earlySpan <= 0 || tc.p.earlySpan > tc.p.detailSpan ||
				tc.p.clickHold <= 0 || tc.p.pollStep <= 0 || tc.p.confirmCap < tc.p.pollStep ||
				tc.p.earlyTextMax <= 0 || tc.p.earlyFullTextMax < tc.p.earlyTextMax {
				t.Fatalf("invalid focus timing preset %+v", tc.p)
			}
		})
	}
}

func TestStorageScrollFastTopConfirmationShortWait(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	m := inv.Matcher.(*ScrollEvidenceMatcher)
	topStart := m.L.ScrollTrack.Min.Y
	topEnd := topStart + 23
	before := storageSelectedPatternFrame(inv.Layout, 1, 0, 1, topStart, topEnd)
	baseMatch := m.Match(before)
	if baseMatch.List == nil || !baseMatch.List.Top {
		t.Fatalf("fixture should be at top: %+v", baseMatch.List)
	}

	makeStill := func(id uint64, arrived time.Time) platform.Frame {
		f := storageSelectedPatternFrame(inv.Layout, id, 0, 1, topStart, topEnd)
		f.ArrivedAt = arrived
		return f
	}

	t.Run("pure stillness exits early at 1200ms", func(t *testing.T) {
		clock := time.Now()
		before.ArrivedAt = clock
		frames := []platform.Frame{
			makeStill(2, clock.Add(400*time.Millisecond)),
			makeStill(3, clock.Add(800*time.Millisecond)),
			makeStill(4, clock.Add(1200*time.Millisecond)),
			makeStill(5, clock.Add(5200*time.Millisecond)),
		}
		idx := 0
		invCopy := *inv
		invCopy.ScrollBudget = 5 * time.Second
		invCopy.ScrollNow = func() time.Time { return clock }
		view := &scrollFastRegionView{storageReviewFrames: &storageReviewFrames{}}
		view.frames = frames
		run := &inventoryRun{
			inv: &invCopy, view: &scriptedClockRegionView{
				inner: view,
				onFrame: func(f platform.Frame) {
					if idx < len(frames) {
						clock = frames[idx].ArrivedAt
						idx++
					}
				},
			},
			geo: before.Geometry, filterActive: true,
			listMatch: baseMatch, lastFrame: before, lastArrived: before.ArrivedAt,
			rangeProof: positionRange{Verified: true},
		}
		out, err := run.awaitTopConfirmScroll(t.Context(), before)
		if err != nil {
			t.Fatal(err)
		}
		if !out.stationary || out.after.ID != 4 {
			t.Fatalf("top confirm out = {stationary:%t after:%d}, want stationary at frame 4 (1200ms)", out.stationary, out.after.ID)
		}
	})

	t.Run("not at top before action does not exit early", func(t *testing.T) {
		clock := time.Now()
		mid := storageSelectedPatternFrame(inv.Layout, 1, 0, 1, topStart+80, topEnd+80)
		mid.ArrivedAt = clock
		midMatch := m.Match(mid)
		if midMatch.List == nil || midMatch.List.Top {
			t.Fatalf("mid fixture should not be at top: %+v", midMatch.List)
		}
		frames := []platform.Frame{
			makeStill(2, clock.Add(400*time.Millisecond)),
			makeStill(3, clock.Add(800*time.Millisecond)),
			makeStill(4, clock.Add(1200*time.Millisecond)),
			makeStill(5, clock.Add(5200*time.Millisecond)),
		}
		// Keep mid thumb so stillness holds, verifying !beforeAtTop blocks short exit.
		for i := range frames {
			at := frames[i].ArrivedAt
			frames[i] = storageSelectedPatternFrame(inv.Layout, uint64(i+2), 0, 1, topStart+80, topEnd+80)
			frames[i].ArrivedAt = at
		}
		idx := 0
		invCopy := *inv
		invCopy.ScrollBudget = 5 * time.Second
		invCopy.ScrollNow = func() time.Time { return clock }
		view := &scrollFastRegionView{storageReviewFrames: &storageReviewFrames{frames: frames}}
		run := &inventoryRun{
			inv: &invCopy, view: &scriptedClockRegionView{
				inner: view,
				onFrame: func(f platform.Frame) {
					if idx < len(frames) {
						clock = frames[idx].ArrivedAt
						idx++
					}
				},
			},
			geo: mid.Geometry, filterActive: true,
			listMatch: midMatch, lastFrame: mid, lastArrived: mid.ArrivedAt,
			rangeProof: positionRange{Verified: true},
		}
		out, err := run.awaitTopConfirmScroll(t.Context(), mid)
		if err != nil {
			t.Fatal(err)
		}
		if out.after.ID != 5 {
			t.Fatalf("non-top wait ended at frame %d, want full budget frame 5", out.after.ID)
		}
	})

	t.Run("post-motion return requires 5 fresh frames over 500ms", func(t *testing.T) {
		clock := time.Now()
		before.ArrivedAt = clock
		bounced := makeStill(2, clock.Add(200*time.Millisecond))
		// Shift the card grid region down by 15 px (staying clear of the
		// funnel probe) to simulate a sub-row top bounce that forces
		// stillOnly=false without establishing a full-row displacement.
		vp := inv.Layout.ListViewport
		grid := image.Rect(vp.Min.X, vp.Min.Y, vp.Max.X, inv.Layout.Funnel.At.Min.Y-20)
		shifted := image.NewRGBA(bounced.Image.Bounds())
		draw.Draw(shifted, shifted.Bounds(), bounced.Image, shifted.Bounds().Min, draw.Src)
		draw.Draw(shifted, image.Rect(grid.Min.X, grid.Min.Y+15, grid.Max.X, grid.Max.Y), bounced.Image, grid.Min, draw.Src)
		bounced.Image = shifted
		frames := []platform.Frame{
			bounced, // forces stillOnly=false and resets topStillFresh
			makeStill(3, clock.Add(1000*time.Millisecond)),
			makeStill(4, clock.Add(1100*time.Millisecond)),
			makeStill(5, clock.Add(1200*time.Millisecond)), // elapsed=1200ms, only 3 frames / 200ms -> must NOT exit
			makeStill(6, clock.Add(1400*time.Millisecond)), // 4 frames / 400ms -> must NOT exit
			makeStill(7, clock.Add(1500*time.Millisecond)), // 5 frames / 500ms -> exits!
			makeStill(8, clock.Add(5200*time.Millisecond)),
		}
		idx := 0
		invCopy := *inv
		invCopy.ScrollBudget = 5 * time.Second
		invCopy.ScrollNow = func() time.Time { return clock }
		view := &scrollFastRegionView{storageReviewFrames: &storageReviewFrames{frames: frames}}
		run := &inventoryRun{
			inv: &invCopy, view: &scriptedClockRegionView{
				inner: view,
				onFrame: func(f platform.Frame) {
					if idx < len(frames) {
						clock = frames[idx].ArrivedAt
						idx++
					}
				},
			},
			geo: before.Geometry, filterActive: true,
			listMatch: baseMatch, lastFrame: before, lastArrived: before.ArrivedAt,
			rangeProof: positionRange{Verified: true},
		}
		out, err := run.awaitTopConfirmScroll(t.Context(), before)
		if err != nil {
			t.Fatal(err)
		}
		if !out.stationary || out.after.ID != 7 {
			t.Fatalf("post-motion top confirm out = {stationary:%t after:%d}, want stationary at frame 7 (1500ms)", out.stationary, out.after.ID)
		}
	})
}

type scriptedClockRegionView struct {
	inner   *scrollFastRegionView
	onFrame func(platform.Frame)
}

func (v *scriptedClockRegionView) Observe() (platform.Observation, error) { return v.inner.Observe() }
func (v *scriptedClockRegionView) Dispatch(op platform.InputOp) platform.InputResult {
	return v.inner.Dispatch(op)
}
func (v *scriptedClockRegionView) Frame(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
	f, err := v.inner.Frame(ctx, req)
	if err == nil && v.onFrame != nil {
		v.onFrame(f)
	}
	return f, err
}
func (v *scriptedClockRegionView) FrameRegion(ctx context.Context, req platform.FrameRequest, region image.Rectangle) (platform.Frame, error) {
	f, err := v.inner.FrameRegion(ctx, req, region)
	if err == nil && v.onFrame != nil {
		v.onFrame(f)
	}
	return f, err
}

func drawPatternedDetailLines(img *image.RGBA, m *PixelMatcher, substats int, peak uint8, variant int) {
	bg := color.RGBA{R: 15, G: 15, B: 15, A: 255}
	fg := color.RGBA{R: peak, G: peak, B: peak, A: 255}
	for idx, line := range m.L.DetailLines {
		draw.Draw(img, line.Rect, image.NewUniform(bg), image.Point{}, draw.Src)
		if line.Role == LineSub4 && substats == 3 {
			continue
		}
		// Draw deterministic crisp horizontal/vertical stroke stripes with
		// variant-specific positions so each disc has realistic text variance.
		for y := line.Rect.Min.Y + 4; y < line.Rect.Max.Y-4; y++ {
			for x := line.Rect.Min.X + 10; x < line.Rect.Max.X-10; x++ {
				if ((x+idx*7+variant*13)%11 < 4) && ((y+idx*3+variant*5)%5 < 3) {
					img.SetRGBA(x, y, fg)
				}
			}
		}
	}
	if substats == 3 {
		draw.Draw(img, m.L.Substat4Probe, image.NewUniform(bg), image.Point{}, draw.Src)
	}
}

func drawDimDetailBadge(img *image.RGBA, m *PixelMatcher, pos int, peak uint8) {
	bg := color.RGBA{R: 15, G: 15, B: 15, A: 255}
	draw.Draw(img, m.L.DetailPositionBadge, image.NewUniform(bg), image.Point{}, draw.Src)
	mask := m.L.DetailPositions[pos-1].masks[0]
	for y, row := range mask.rows {
		for x := range len(row) {
			if row[x] == '#' {
				img.SetRGBA(m.L.DetailPositionBadge.Min.X+x, m.L.DetailPositionBadge.Min.Y+y, color.RGBA{R: peak, G: peak, B: peak, A: 255})
			}
		}
	}
}

func TestPositionVerdictDetailAdaptiveThreshold(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	m := storagePixelMatcher(inv.Matcher)
	for _, tc := range []struct {
		name string
		pos  int
		peak uint8
		want int
	}{
		{name: "full brightness", pos: 3, peak: 255, want: 3},
		{name: "near full 240", pos: 2, peak: 240, want: 2},
		{name: "mid fade 180", pos: 5, peak: 180, want: 5},
		{name: "early fade 140", pos: 6, peak: 140, want: 6},
		{name: "too dim 95 stays unknown", pos: 4, peak: 95, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewRGBA(m.L.Content)
			drawDimDetailBadge(img, m, tc.pos, tc.peak)
			got := m.positionVerdictDetail(img, m.L.DetailPositionBadge, m.L.DetailPositions)
			if got.Position != tc.want || got.Conflict {
				t.Fatalf("positionVerdictDetail(pos=%d peak=%d) = %+v, want position=%d", tc.pos, tc.peak, got, tc.want)
			}
		})
	}
}

func TestStorageFadeLockAcceptsAlphaRampAndGuardsChanges(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	inv.ActionBudget, inv.StableFrames = 10*time.Second, 3
	inv.DetailStableSpan = 2 * inv.ActionBudget
	m := storagePixelMatcher(inv.Matcher)
	const target = 2
	start := time.Now()

	makeRampFrame := func(id uint64, selected int, badgePos int, peak uint8, variant int, delta time.Duration) platform.Frame {
		f := storageReviewPixelFrame(m.L, id, 10, 300, 323)
		f.ArrivedAt = start.Add(delta)
		weakSelectionReviewBorder(m.L, f, selected, m.C.SelectionHitMin)
		weakSelectionReviewDetail(m, f, badgePos)
		drawPatternedDetailLines(f.Image, m, 4, peak, variant)
		drawDimDetailBadge(f.Image, m, badgePos, peak)
		// Paint an unlocked TopManagement glyph matching the fixture's unlocked cards.
		draw.Draw(f.Image, m.L.TopManagement, image.NewUniform(color.RGBA{R: peak, G: peak, B: peak, A: 255}), image.Point{}, draw.Src)
		return f
	}

	t.Run("accepts monotonic fade-in ramp at 188 luma and records inverse-alpha gain", func(t *testing.T) {
		before := makeRampFrame(1, target-1, 1, 255, 0, 0)
		// Ramp peak 145 -> 168 -> 188 across 16ms: raw MAD is large (>10),
		// so earlyStable cannot fire, while fadeLock verifies affine invariance
		// and accepts on frame 4 with FadeGain ≈ 255/188.
		frames := []platform.Frame{
			makeRampFrame(2, target, 3, 145, 1, 95*time.Millisecond),
			makeRampFrame(3, target, 3, 168, 1, 103*time.Millisecond),
			makeRampFrame(4, target, 3, 188, 1, 111*time.Millisecond),
		}
		view := &storagePreClickSparseView{scrollFastRegionView: &scrollFastRegionView{
			storageReviewFrames: &storageReviewFrames{frames: frames},
		}}
		pre := m.Match(before)
		run := inventoryRun{
			inv: inv, view: view, geo: before.Geometry, filterActive: true,
			listMatch: pre, lastArrived: before.ArrivedAt, newestFrameID: before.ID,
			rangeProof: positionRange{Verified: true},
		}
		run.ledger = run.newStorageLedger(pre, before.ID)
		out, err := run.awaitDetailFramesWithPacing(t.Context(), before, pre.Detail, target, false, nil, true, before, true)
		if err != nil || out.class != awaitStable || !out.stable {
			t.Fatalf("fadeLock wait class=%v stable=%t err=%v", out.class, out.stable, err)
		}
		if out.frame.ID != 4 || run.focusAcceptFade != 1 {
			t.Fatalf("fadeLock frame=%d focusAcceptFade=%d, want frame 4 and fade=1", out.frame.ID, run.focusAcceptFade)
		}
		if out.fadeGain < 1.3 || out.fadeGain > 1.4 {
			t.Fatalf("fadeGain = %.3f, want ~1.356 (255/188)", out.fadeGain)
		}
	})

	t.Run("dim baseline brightening of same disc stays DetailSame", func(t *testing.T) {
		// Baseline was captured mid-fade at peak=190 (same slot badge 3, variant 0).
		// Frames 2..4 merely brighten the exact same disc (variant 0) from 220 -> 240 -> 255:
		// dim-baseline guard must treat them as DetailSame (settledNotDifferent), never new disc!
		before := makeRampFrame(1, target-1, 3, 190, 0, 0)
		frames := []platform.Frame{
			makeRampFrame(2, target, 3, 220, 0, 10*time.Millisecond),
			makeRampFrame(3, target, 3, 240, 0, 20*time.Millisecond),
			makeRampFrame(4, target, 3, 255, 0, 30*time.Millisecond),
			// Then the real new disc (variant 2) ramps up and accepts.
			makeRampFrame(5, target, 3, 145, 2, 95*time.Millisecond),
			makeRampFrame(6, target, 3, 168, 2, 103*time.Millisecond),
			makeRampFrame(7, target, 3, 190, 2, 111*time.Millisecond),
		}
		view := &storagePreClickSparseView{scrollFastRegionView: &scrollFastRegionView{
			storageReviewFrames: &storageReviewFrames{frames: frames},
		}}
		pre := m.Match(before)
		run := inventoryRun{
			inv: inv, view: view, geo: before.Geometry, filterActive: true,
			listMatch: pre, lastArrived: before.ArrivedAt, newestFrameID: before.ID,
			rangeProof: positionRange{Verified: true},
		}
		run.ledger = run.newStorageLedger(pre, before.ID)
		out, err := run.awaitDetailFramesWithPacing(t.Context(), before, pre.Detail, target, false, nil, true, before, true)
		if err != nil || out.class != awaitStable || !out.stable {
			t.Fatalf("wait class=%v stable=%t err=%v", out.class, out.stable, err)
		}
		if out.frame.ID != 7 {
			t.Fatalf("settled on frame %d, want frame 7 (frames 2..4 were same disc brightening)", out.frame.ID)
		}
	})

	t.Run("rejects text change, dimming, unsafe 3-substat, and unready auxiliary badges", func(t *testing.T) {
		a := image.NewRGBA(m.L.Content)
		b := image.NewRGBA(m.L.Content)
		c := image.NewRGBA(m.L.Content)
		drawPatternedDetailLines(a, m, 4, 145, 1)
		drawPatternedDetailLines(b, m, 4, 190, 1)
		drawPatternedDetailLines(c, m, 4, 190, 2)
		if !m.storageFadeLinesStable(a, b, 4, 0.985, 4.5) {
			t.Fatal("uniform alpha ramp 145->190 must satisfy storageFadeLinesStable")
		}
		if m.storageFadeLinesStable(b, a, 4, 0.985, 4.5) {
			t.Fatal("dimming 190->145 must fail storageFadeLinesStable")
		}
		if m.storageFadeLinesStable(a, c, 4, 0.985, 4.5) {
			t.Fatal("different text content must fail storageFadeLinesStable")
		}
		// 3-substat guard rejects peak < 200 and rejects faint ink in Substat4Probe.
		s3 := image.NewRGBA(m.L.Content)
		drawPatternedDetailLines(s3, m, 3, 190, 1)
		if m.storageFadeSubstat3Safe(s3, 190) {
			t.Fatal("3-substat guard must reject peak 190 (< 200)")
		}
		drawPatternedDetailLines(s3, m, 3, 210, 1)
		if !m.storageFadeSubstat3Safe(s3, 210) {
			t.Fatal("clean 3-substat at peak 210 must pass storageFadeSubstat3Safe")
		}
		// Paint faint 4th substat value ink (luma 55) that misses InkThreshold=60
		// but is caught by the scaled threshold (~49).
		for y := m.L.Substat4Probe.Min.Y + 2; y < m.L.Substat4Probe.Min.Y+8; y++ {
			for x := m.L.Substat4Probe.Min.X + 2; x < m.L.Substat4Probe.Min.X+12; x++ {
				s3.SetRGBA(x, y, color.RGBA{R: 55, G: 55, B: 55, A: 255})
			}
		}
		if m.storageFadeSubstat3Safe(s3, 210) {
			t.Fatal("faint 4th substat ink must fail storageFadeSubstat3Safe")
		}
		// Auxiliary badge guard checks management and avatar agreement. When the
		// pre-click card avatar is unknown, block only AvatarAbsent (which could
		// rise back to Unknown at full brightness), while Unknown/Present detail
		// portraits stay safe by monotonicity.
		preList := &ListEvidence{
			Management: []ManagementState{ManagementLocked, ManagementNone},
			Avatars:    []AvatarState{AvatarPresent, AvatarUnknown},
		}
		unready := PageMatch{
			List:   &ListEvidence{TopManagement: TopManagementUnlocked},
			Detail: &DetailEvidence{Avatar: AvatarUnknown},
		}
		if storageFadeAuxiliaryReady(preList, 0, unready) {
			t.Fatal("mismatched lock/avatar must fail storageFadeAuxiliaryReady")
		}
		ready := PageMatch{
			List:   &ListEvidence{TopManagement: TopManagementLocked},
			Detail: &DetailEvidence{Avatar: AvatarPresent},
		}
		if !storageFadeAuxiliaryReady(preList, 0, ready) {
			t.Fatal("matching lock/avatar must pass storageFadeAuxiliaryReady")
		}
		unknownCardAvatarAbsent := PageMatch{
			List:   &ListEvidence{TopManagement: TopManagementUnlocked},
			Detail: &DetailEvidence{Avatar: AvatarAbsent},
		}
		if storageFadeAuxiliaryReady(preList, 1, unknownCardAvatarAbsent) {
			t.Fatal("unknown pre-click card avatar must refuse fadeLock when dim detail reads AvatarAbsent")
		}
		unknownCardAvatarStillUnknown := PageMatch{
			List:   &ListEvidence{TopManagement: TopManagementUnlocked},
			Detail: &DetailEvidence{Avatar: AvatarUnknown},
		}
		if !storageFadeAuxiliaryReady(preList, 1, unknownCardAvatarStillUnknown) {
			t.Fatal("unknown pre-click card avatar with Unknown detail portrait must allow fadeLock")
		}
	})
}

func TestReferenceSlotAvoidsAutoScrollEdgeRowsOnDriveStorage(t *testing.T) {
	l := StorageLayout()
	occupied := make([]bool, len(l.Slots))
	positions := make([]PositionVerdict, len(l.Slots))
	for i := range occupied {
		occupied[i] = true
		positions[i] = PositionVerdict{Position: 4}
	}
	// Make slot 0 (top row, distance 1 from target=9) a different position (1)
	// and slot 10 (interior row 1, distance 1) a different position (2), while
	// !Top && !Bottom: referenceSlot must pick interior slot 10, never top-row slot 0.
	positions[0] = PositionVerdict{Position: 1}
	positions[10] = PositionVerdict{Position: 2}
	m := PageMatch{
		Page: PageDriveStorage,
		List: &ListEvidence{
			Occupied:  occupied,
			Positions: positions,
			Selected:  9,
			Top:       false,
			Bottom:    false,
		},
		Filter: &FilterEvidence{State: FilterActive},
	}
	run := &inventoryRun{inv: &Inventory{Layout: l}, filterActive: true}
	ref, ok := run.referenceSlot(m, 9, 8)
	if !ok {
		t.Fatal("expected a safe reference slot")
	}
	refRow, _ := l.slotPosition(ref)
	if refRow == 0 || refRow == l.Rows-1 {
		t.Fatalf("referenceSlot picked edge row slot %d (row %d) while !Top && !Bottom", ref, refRow)
	}
	if ref != 10 {
		t.Fatalf("referenceSlot = %d, want interior slot 10", ref)
	}
	// Even if only edge rows have a different slot position, an interior row
	// same-position card is still preferred over triggering auto-scroll.
	positions[10] = PositionVerdict{Position: 4}
	ref, ok = run.referenceSlot(m, 9, 8)
	if !ok {
		t.Fatal("expected a safe interior reference slot")
	}
	refRow, _ = l.slotPosition(ref)
	if refRow == 0 || refRow == l.Rows-1 {
		t.Fatalf("referenceSlot picked edge row slot %d (row %d) over safe interior row", ref, refRow)
	}
}

func TestStorageWeakSelectionRecoversFastOnFullFrames(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	if err != nil {
		t.Fatal(err)
	}
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	inv.ActionBudget, inv.StableFrames = 10*time.Second, 3
	inv.DetailStableSpan = 2 * inv.ActionBudget
	m := storagePixelMatcher(inv.Matcher)
	const target = 9
	start := time.Now()
	makeFrame := func(id uint64, selected, borderHits int, badgePos int, peak uint8, variant int, delta time.Duration) platform.Frame {
		f := storageReviewPixelFrame(m.L, id, 10, 300, 323)
		f.ArrivedAt = start.Add(delta)
		weakSelectionReviewBorder(m.L, f, selected, borderHits)
		weakSelectionReviewDetail(m, f, badgePos)
		drawPatternedDetailLines(f.Image, m, 4, peak, variant)
		drawDimDetailBadge(f.Image, m, badgePos, peak)
		draw.Draw(f.Image, m.L.TopManagement, image.NewUniform(color.RGBA{R: peak, G: peak, B: peak, A: 255}), image.Point{}, draw.Src)
		return f
	}
	before := makeFrame(1, target-1, m.C.SelectionHitMin, 1, 255, 0, 0)
	// Frame 2 establishes strong selection on target=9 (sparse call 1),
	// frame 3 dips to a transient weak border (70 hits, sparse call 2),
	// switching capture permanently to full frames (Coverage==nil).
	// Full frames 4..6 recover strong selection and ramp 145->168->188 across
	// 16ms, settling via fadeLock on full frame 6 without waiting for ordinary
	// 200ms span.
	frames := []platform.Frame{
		makeFrame(2, target, m.C.SelectionHitMin, 3, 140, 1, 30*time.Millisecond),
		makeFrame(3, target, 70, 3, 142, 1, 35*time.Millisecond),
		makeFrame(4, target, m.C.SelectionHitMin, 3, 145, 1, 95*time.Millisecond),
		makeFrame(5, target, m.C.SelectionHitMin, 3, 168, 1, 103*time.Millisecond),
		makeFrame(6, target, m.C.SelectionHitMin, 3, 188, 1, 111*time.Millisecond),
	}
	view := &storagePreClickSparseView{scrollFastRegionView: &scrollFastRegionView{
		storageReviewFrames: &storageReviewFrames{frames: frames},
	}}
	var reqAfter []time.Time
	recordView := &weakRecoveryRequestRecorder{storagePreClickSparseView: view, reqAfter: &reqAfter}
	pre := m.Match(before)
	run := inventoryRun{
		inv: inv, view: recordView, geo: before.Geometry, filterActive: true,
		listMatch: pre, lastArrived: before.ArrivedAt, newestFrameID: before.ID,
		rangeProof: positionRange{Verified: true},
	}
	run.ledger = run.newStorageLedger(pre, before.ID)
	out, err := run.awaitDetailFramesWithPacing(t.Context(), before, pre.Detail, target, false, nil, true, before, true)
	if err != nil || out.class != awaitStable || !out.stable {
		t.Fatalf("weak recovery wait class=%v stable=%t err=%v", out.class, out.stable, err)
	}
	if !out.sawWeakSelection || view.sparseCalls != 2 || out.frame.ID != 6 || out.frame.Coverage != nil || run.focusAcceptFade != 1 {
		t.Fatalf("weak recovery = {weak:%t sparse:%d frame:%d cov:%v fade:%d}, want weak=true sparse=2 frame=6 cov=nil fade=1",
			out.sawWeakSelection, view.sparseCalls, out.frame.ID, out.frame.Coverage, run.focusAcceptFade)
	}
	// Request index 2 (for full frame 4 immediately after weak frame 3) must
	// keep the 40 ms paced hold while weakSinceStrong is true, whereas request
	// index 3 (for full frame 5 after strong recovery) resumes focused polling.
	if len(reqAfter) < 4 {
		t.Fatalf("recorded %d frame requests, want >= 4", len(reqAfter))
	}
	if gap := reqAfter[2].Sub(frames[1].ArrivedAt); gap < storageDetailCaptureHold {
		t.Fatalf("post-weak request gap = %v, want >= %v paced hold while weakSinceStrong is true", gap, storageDetailCaptureHold)
	}
	if gap := reqAfter[3].Sub(frames[2].ArrivedAt); gap >= storageDetailCaptureHold {
		t.Fatalf("post-recovery request gap = %v, want < %v focused poll after strong recovery", gap, storageDetailCaptureHold)
	}
}

type weakRecoveryRequestRecorder struct {
	*storagePreClickSparseView
	reqAfter *[]time.Time
}

func (v *weakRecoveryRequestRecorder) Frame(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
	*v.reqAfter = append(*v.reqAfter, req.After)
	return v.storagePreClickSparseView.Frame(ctx, req)
}

func (v *weakRecoveryRequestRecorder) FrameRegions(ctx context.Context, req platform.FrameRequest, tiles []image.Rectangle) (platform.Frame, error) {
	*v.reqAfter = append(*v.reqAfter, req.After)
	return v.storagePreClickSparseView.FrameRegions(ctx, req, tiles)
}
