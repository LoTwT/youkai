package collect

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

func TestScrollFastPinsBothAnchors(t *testing.T) {
	layout := StorageLayout()
	matcher := NewPixelMatcher(layout, StorageCalibration())
	before := storageSelectedPatternFrame(layout, 1, 0, -1, 300, 323)
	candidate := storageSelectedPatternFrame(layout, 2, 1, -1, 306, 329)
	cache := scrollPageCache{
		matcher:   matcher,
		before:    scrollPageSample{frame: before, page: PageMatch{Evidence: "before"}},
		candidate: scrollPageSample{frame: candidate, page: PageMatch{Evidence: "candidate"}},
	}
	for id := uint64(3); id <= 7; id++ {
		f := candidate
		f.ID = id
		cache.match(f)
	}
	if cache.match(before).Evidence != "before" || cache.match(candidate).Evidence != "candidate" {
		t.Fatal("the rotating frame cache evicted a pinned match")
	}
}

type scrollFastRegionView struct {
	*storageReviewFrames
	calls int
}

func (v *scrollFastRegionView) FrameRegion(ctx context.Context, req platform.FrameRequest, rect image.Rectangle) (platform.Frame, error) {
	v.calls++
	f, err := v.Frame(ctx, req)
	if err == nil {
		pixels := image.NewRGBA(rect)
		draw.Draw(pixels, rect, f.Image, rect.Min, draw.Src)
		f.Image = pixels
	}
	return f, err
}

func TestScrollFastKeepsMatchAndWaitsForMinimumSpan(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(1920, 1080))
	if err != nil {
		t.Fatal(err)
	}
	layout := profile.Layout
	inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
	slow := inv.Matcher.(*ScrollEvidenceMatcher)
	fast := *slow.PixelMatcher
	fast.fastCardBadges = true
	before := storageSelectedPatternFrame(layout, 1, 0, -1, 300, 323)
	moved := storageSelectedPatternFrame(layout, 2, 1, 27, 306, 329)
	region := moved
	region.Image = moved.Image.SubImage(fast.scrollEvidenceRegion).(*image.RGBA)
	if region.Image.Bounds() == moved.Image.Bounds() {
		t.Fatal("the scroll capture region covers the entire client")
	}
	if !reflect.DeepEqual(slow.Match(moved), fast.Match(region)) ||
		!reflect.DeepEqual(slow.MatchScroll(before, moved), slow.matchScrollWithPage(before, region, fast.Match)) {
		t.Fatal("region and fast badge matching changed the scroll classification")
	}
	run := storageSettleRun(layout, slow, before)
	inv.ScrollNow, inv.ScrollTiming = run.inv.ScrollNow, run.inv.ScrollTiming
	run.inv = inv
	run.lastFrame, run.listMatch = before, slow.Match(before)
	var frames []platform.Frame
	start := time.Now()
	for i, millis := range []int{0, 20, 40, 74, 75} {
		f := moved
		f.ID += uint64(i)
		f.ArrivedAt = start.Add(time.Duration(millis) * time.Millisecond)
		frames = append(frames, f)
	}
	regional := &scrollFastRegionView{storageReviewFrames: &storageReviewFrames{frames: frames}}
	regionalRun := *run
	regionalRun.view = regional
	out, err := regionalRun.awaitScrollFrames(context.Background(), before, false, slow.reuseScrollPages)
	if err != nil || !out.settled || out.settleFrameID != 6 || regional.calls != 5 {
		t.Fatalf("expected to settle on the fifth region frame at 75 ms: err=%v settled=%t frame=%d calls=%d", err, out.settled, out.settleFrameID, regional.calls)
	}
	run.view = &storageReviewFrames{frames: frames}
	out, err = run.awaitScrollFrames(context.Background(), before, false, slow.reuseScrollPages)
	if err != nil || !out.settled || out.settleFrameID != 4 || out.after.Image.Bounds() != moved.Image.Bounds() {
		t.Fatalf("expected the full-frame fallback to settle on frame 4: err=%v settled=%t frame=%d", err, out.settled, out.settleFrameID)
	}
	if slow.fastCardBadges {
		t.Fatal("fast scroll altered the shared matcher")
	}
}

func TestStorageScrollFastBottomConfirmationRequiresReboundProof(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(1920, 1080))
	if err != nil {
		t.Fatal(err)
	}
	layout := profile.Layout
	before := storageSelectedPatternFrame(layout, 1, 0, 27, 842, 865)
	const offset = 18
	shifted := image.NewRGBA(layout.Content)
	draw.Draw(shifted, layout.Content, before.Image, layout.Content.Min, draw.Src)
	draw.Draw(shifted, layout.ListViewport, before.Image, layout.ListViewport.Min.Add(image.Pt(0, offset)), draw.Src)
	draw.Draw(shifted, layout.Funnel.At, before.Image, layout.Funnel.At.Min, draw.Src)
	border := layout.BorderRect(27)
	draw.Draw(shifted, border, before.Image, border.Min, draw.Src)
	invalid := image.NewRGBA(layout.Content)
	draw.Draw(invalid, layout.Content, shifted, layout.Content.Min, draw.Src)
	draw.Draw(invalid, layout.CardPositionRect(35).Add(image.Pt(0, -offset)), image.Black, image.Point{}, draw.Src)
	dropout := image.NewRGBA(layout.Content)
	draw.Draw(dropout, layout.Content, before.Image, layout.Content.Min, draw.Src)
	draw.Draw(dropout, layout.CardPositionRect(35), image.Black, image.Point{}, draw.Src)
	for _, tc := range []struct {
		name      string
		first     *image.RGBA
		early     bool
		times     []int
		dropoutAt int
	}{
		{name: "verified", first: shifted, early: true},
		{name: "verified with only two still frames at 1200 ms", first: shifted, early: true, times: []int{100, 400, 1200, 1201, 1300}},
		{name: "waits past incomplete still frame at 1200 ms", first: shifted, early: true, dropoutAt: 1200, times: []int{100, 400, 900, 1199, 1200, 1300, 1400}},
		{name: "absent", first: before.Image},
		{name: "unreadable card in last cell", first: invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := profile.InventoryWithConfig(storageconfig.WindowsSettings())
			matcher := inv.Matcher.(*ScrollEvidenceMatcher)
			start := time.Now()
			now := start
			inv.ScrollNow = func() time.Time { return now }
			times := tc.times
			if times == nil {
				times = []int{100, 400, 900, 1199, 1200, 1300}
			}
			frames := make([]platform.Frame, 0, len(times))
			for i, ms := range times {
				f := before
				f.ID = uint64(i + 2)
				f.ArrivedAt = start.Add(time.Duration(ms) * time.Millisecond)
				f.Image = image.NewRGBA(layout.Content)
				source := before.Image
				if i == 0 {
					source = tc.first
				} else if ms == tc.dropoutAt {
					source = dropout
				}
				draw.Draw(f.Image, layout.Content, source, layout.Content.Min, draw.Src)
				if ms == tc.dropoutAt {
					page := matcher.Match(f)
					if page.List == nil || !page.List.Occupied[35] || page.List.Positions[35].known() || !matcher.MatchScroll(before, f).Stationary {
						t.Fatalf("invalid stationary dropout fixture: %s", page.Evidence)
					}
				}
				frames = append(frames, f)
			}
			view := &bottomConfirmationView{storageReviewFrames: storageReviewFrames{frames: frames}, now: &now}
			run := &inventoryRun{inv: inv, geo: before.Geometry, view: view, lastFrame: before, listMatch: matcher.Match(before)}
			run.ledger = run.newStorageLedger(run.listMatch, before.ID)
			out, err := run.awaitScrollAction(context.Background(), before, true)
			wantRemaining := 0
			if tc.early {
				wantRemaining = 1
			}
			if err != nil || !out.stationary || out.bottomReboundVerified != tc.early || len(view.frames) != wantRemaining {
				t.Fatalf("bottom wait: err=%v rebound verified=%t after=%d remaining frames=%d evidence=%s", err, out.bottomReboundVerified, out.after.ID, len(view.frames), out.match.Evidence)
			}
			if tc.early && (out.after.ID != frames[len(frames)-2].ID || run.checkLedgerViewport(out.afterMatch) != nil) {
				t.Fatalf("early bottom wait must return the expected ledger-readable frame, got %d: %s", out.after.ID, out.afterMatch.Evidence)
			}
		})
	}
}

func TestBottomReboundStationaryBadges(t *testing.T) {
	layout := StorageLayout()
	matcher := NewScrollEvidenceMatcher(NewPixelMatcher(layout, StorageCalibration()))
	before := storageSelectedPatternFrame(layout, 1, 0, 27, 842, 865)
	baseline := matcher.Match(before)
	const occupied, empty = 34, 35
	baseline.List.Occupied[empty] = false
	baseline.List.Positions[empty] = PositionVerdict{}
	for _, tc := range []struct {
		name   string
		change func([]PositionVerdict) []PositionVerdict
		reject bool
	}{
		{"unreadable", func(p []PositionVerdict) []PositionVerdict { p[occupied] = PositionVerdict{}; return p }, false},
		{"conflicting", func(p []PositionVerdict) []PositionVerdict { p[occupied] = PositionVerdict{Conflict: true}; return p }, false},
		{"known wrong", func(p []PositionVerdict) []PositionVerdict { p[occupied] = PositionVerdict{Position: 1}; return p }, true},
		{"badge in empty slot", func(p []PositionVerdict) []PositionVerdict { p[empty] = PositionVerdict{Position: 1}; return p }, true},
		{"missing position", func(p []PositionVerdict) []PositionVerdict { return p[:empty] }, true},
		{"extra position", func(p []PositionVerdict) []PositionVerdict { return append(p, PositionVerdict{}) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := bottomReboundProof{matcher: matcher, before: before, list: baseline.List, started: before.ArrivedAt, filter: baseline.Filter.State, seen: true}
			f := before
			f.ID = 2
			f.ArrivedAt = before.ArrivedAt.Add(bottomReboundWindow + time.Millisecond)
			page := baseline
			list := *baseline.List
			list.Positions = tc.change(slices.Clone(list.Positions))
			page.List = &list
			stationary := ScrollMatch{Stationary: true}
			proof.observe(f, page, stationary)
			if tc.reject {
				if !proof.invalid || proof.rejected != f.ID || proof.reason != "stationary-badge-mismatch" {
					t.Fatalf("want immediate stationary badge rejection, got frame=%d reason=%q", proof.rejected, proof.reason)
				}
				return
			}
			if proof.invalid || proof.freshStill != 0 {
				t.Fatalf("dropout should leave proof pending, got reason=%q still=%d", proof.reason, proof.freshStill)
			}
			f.ID++
			proof.observe(f, baseline, stationary)
			if proof.verified() || proof.freshStill != 1 {
				t.Fatalf("want one fresh complete frame, got still=%d", proof.freshStill)
			}
			f.ID++
			proof.observe(f, baseline, stationary)
			if !proof.verified() || proof.freshStill != 2 {
				t.Fatalf("want verified rebound after two fresh complete frames, got reason=%q still=%d", proof.reason, proof.freshStill)
			}
		})
	}
}

type bottomConfirmationView struct {
	storageReviewFrames
	now *time.Time
}

func (v *bottomConfirmationView) Frame(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
	f, err := v.storageReviewFrames.Frame(ctx, req)
	if err == nil {
		*v.now = f.ArrivedAt
	}
	return f, err
}

func TestScrollPageReuseRecorded(t *testing.T) {
	root := os.Getenv("YOUKAI_SCROLL_PAGE_REPLAY")
	if root == "" {
		t.Skip("private same-window replay")
	}
	l := StorageLayout()
	m := NewScrollEvidenceMatcher(NewPixelMatcher(l, StorageCalibration()))
	read := func(index int) platform.Frame {
		t.Helper()
		name := filepath.Join(root, fmt.Sprintf("image%03d.png", index))
		return offlineLoadedFrame(t, name, uint64(index+1), l)
	}
	var direct, cached time.Duration
	var displaced, stationary, other int
	for i := 0; i <= 104; i += 4 {
		before, f, after := read(i), read(i+3), read(i+4)
		s := time.Now()
		frames := [][2]platform.Frame{{before, f}, {before, after}, {f, after}, {after, after}}
		want := make([]ScrollMatch, len(frames))
		for j, p := range frames {
			_ = m.PixelMatcher.Match(p[1])
			want[j] = m.MatchScroll(p[0], p[1])
		}
		direct += time.Since(s)
		s = time.Now()
		cache := scrollPageCache{matcher: m.PixelMatcher}
		got := make([]ScrollMatch, len(frames))
		for j, p := range frames {
			_ = cache.match(p[1])
			got[j] = m.matchScrollWithPage(p[0], p[1], cache.match)
		}
		cached += time.Since(s)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("scroll evidence changed at view %d", i)
		}
		for _, v := range got {
			switch {
			case v.Displaced:
				displaced++
			case v.Stationary:
				stationary++
			default:
				other++
			}
		}
	}
	t.Logf("SCROLL_REPLAY displaced=%d stationary=%d other=%d original_ms=%.1f reuse_ms=%.1f", displaced, stationary, other, float64(direct)/1e6, float64(cached)/1e6)
}
