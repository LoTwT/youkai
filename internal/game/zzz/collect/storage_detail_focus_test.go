package collect

import (
	"context"
	"image"
	"image/color"
	"image/draw"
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
	got := focusedStorageDetailRequest(previous, previous, native, start.Add(125*time.Millisecond), focusedDetailSpan, 2, 3)
	if want := start.Add(182 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("confirmation capture starts at %v, want %v", got.After.Sub(start), want.Sub(start))
	}
	got = focusedStorageDetailRequest(previous, previous, native, time.Time{}, 200*time.Millisecond, 0, 3)
	if want := previous.Add(6 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("transition capture starts at %v, want %v", got.After, want)
	}
	after := start.Add(205 * time.Millisecond)
	got = focusedStorageDetailRequest(after, previous, native, start, 200*time.Millisecond, 3, 3)
	if !got.After.Equal(after) {
		t.Fatalf("a capture must not be requested before freshness fence %v, got %v", after, got.After)
	}
	stableSince := previous.Add(-10 * time.Millisecond)
	got = focusedStorageDetailRequest(previous, previous, native, stableSince, earlyDetailSpan, 2, 3)
	if want := previous.Add(7 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("early confirmation starts at %v, want %v", got.After, want)
	}
	got = focusedStorageDetailRequest(previous, previous, 0, stableSince, earlyDetailSpan, 1, 3)
	if want := previous.Add(6 * time.Millisecond); !got.After.Equal(want) {
		t.Fatalf("missing strict sample should be polled at %v, got %v", want, got.After)
	}
}

func TestStorageFocusRowStartRequiresAdjacentSelectionWithoutScroll(t *testing.T) {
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
	if run.focusedStorageAnchor(m, pre, target) != nil {
		t.Fatal("the first target after a scroll must still use the ordinary path")
	}
	run.lastScrollEvidence = ""
	bottomStart := len(m.L.Slots) - m.L.Columns
	list.Selected = bottomStart - 1
	if run.focusedStorageAnchor(m, pre, bottomStart) != nil {
		t.Fatal("the first target in the bottom visible row must still use the ordinary path")
	}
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
