package collect

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"strings"
	"testing"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

func TestWindowsStorageDisplayPolicy(t *testing.T) {
	storagePolicy, err := WindowsStorageDisplayPolicy()
	if err != nil {
		t.Fatalf("WindowsStorageDisplayPolicy: %v", err)
	}
	if len(storagePolicy.KnownTiers) != len(ReferenceClientTiers()) {
		t.Fatalf("known tiers = %d, want %d", len(storagePolicy.KnownTiers), len(ReferenceClientTiers()))
	}
	wantOpen := []string{"2560x1440", "1920x1080"}
	if len(storagePolicy.OpenTiers) != len(wantOpen) {
		t.Fatalf("open tiers = %+v, want %v", storagePolicy.OpenTiers, wantOpen)
	}
	for i, name := range wantOpen {
		tier := storagePolicy.OpenTiers[i]
		if tier.Name != name {
			t.Fatalf("open tier[%d] = %q, want %q", i, tier.Name, name)
		}
		probes, ok := storagePolicy.Probes[tier.Client]
		if !ok || len(probes.Occlusion) == 0 {
			t.Fatalf("tier %s has no occlusion probes", tier.Name)
		}
		if probes.EdgeMargins.Top <= 0 {
			t.Fatalf("tier %s has non-positive top edge margin %d", tier.Name, probes.EdgeMargins.Top)
		}
		bounds := image.Rectangle{Max: tier.Client}
		for _, p := range probes.Occlusion {
			if !p.At.In(bounds) {
				t.Fatalf("tier %s probe %q at %v outside %v", tier.Name, p.Name, p.At, bounds)
			}
		}
	}

	// Legacy warehouse policy must stay 1920x1080-only.
	localPolicy, err := WindowsLocalDisplayPolicy()
	if err != nil {
		t.Fatalf("WindowsLocalDisplayPolicy: %v", err)
	}
	if len(localPolicy.OpenTiers) != 1 || localPolicy.OpenTiers[0].Name != "1920x1080" {
		t.Fatalf("legacy local open tiers = %+v, want only 1920x1080", localPolicy.OpenTiers)
	}
}

func TestWindowsStorageProfileForMultiRes(t *testing.T) {
	for _, tc := range []struct {
		client    image.Point
		name      string
		scale     float64
		stencil   *glyphStencil
		sLabelSet *glyphSet
		slot1Min  float64
	}{
		{image.Pt(2560, 1440), "2560x1440", 2560.0 / 1920.0, &storagePageTitle2560x1440, &storagePanelSLabelSet2560x1440, 0.85},
		{image.Pt(1920, 1080), "1920x1080", 1.0, &storagePageTitle, &storagePanelSLabelSet, 0.88},
	} {
		profile, err := WindowsStorageProfileFor(tc.client)
		if err != nil {
			t.Fatalf("WindowsStorageProfileFor(%s): %v", tc.name, err)
		}
		if profile.Tier.Name != tc.name || profile.Layout.Name != "winlocal-storage-"+tc.name {
			t.Fatalf("profile = %+v, want tier/layout %s", profile, tc.name)
		}
		if profile.Scale != tc.scale {
			t.Fatalf("profile(%s).Scale = %v, want %v", tc.name, profile.Scale, tc.scale)
		}
		if profile.Layout.PageTitleStencil != tc.stencil {
			t.Fatalf("profile(%s).Layout.PageTitleStencil does not match expected tier stencil", tc.name)
		}
		if profile.Layout.panelRange == nil || profile.Layout.panelRange.sLabelSet != tc.sLabelSet {
			t.Fatalf("profile(%s).Layout.panelRange.sLabelSet does not match expected tier S label set", tc.name)
		}
		if profile.Layout.CardPositions[0].minScore != tc.slot1Min {
			t.Fatalf("profile(%s).Layout.CardPositions[0].minScore = %v, want %v", tc.name, profile.Layout.CardPositions[0].minScore, tc.slot1Min)
		}
		if err := profile.Layout.Validate(); err != nil {
			t.Fatalf("profile(%s).Layout.Validate: %v", tc.name, err)
		}
		if tc.name == "2560x1440" {
			if profile.Layout.Cell.Border != image.Rect(-67, -35, -56, 35) {
				t.Fatalf("2K Cell.Border = %v, want (-67,-35)-(-56,35)", profile.Layout.Cell.Border)
			}
			if got, want := len(profile.Layout.CardPositions[4].masks), len(storageCardPosition5.masks)+1; got != want {
				t.Fatalf("2K slot-5 mask count = %d, want %d", got, want)
			}
			// Verify all six 2K detail masks are 22x16 and mutually separated by >= minMargin.
			win := image.Rect(0, 0, 28, 20)
			m := &PixelMatcher{}
			for sIdx, set := range profile.Layout.DetailPositions {
				if len(set.masks) != 1 || set.masks[0].size() != image.Pt(22, 16) {
					t.Fatalf("2K detail slot %d mask size = %v, want 22x16", sIdx+1, set.masks[0].size())
				}
				img := image.NewRGBA(win)
				for y, row := range set.masks[0].rows {
					for x := range len(row) {
						if row[x] == '#' {
							img.SetRGBA(3+x, 2+y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
						}
					}
				}
				if got := m.positionVerdictDetail(img, win, profile.Layout.DetailPositions); got != (PositionVerdict{Position: sIdx + 1}) {
					t.Fatalf("2K detail slot %d self-check = %+v, want slot %d", sIdx+1, got, sIdx+1)
				}
			}
		}
		if profile.Layout.Image != image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight) {
			t.Fatalf("profile(%s).Layout.Image = %v, want 1920x1080", tc.name, profile.Layout.Image)
		}
		inv := profile.Inventory(false)
		if inv.nativeClient != tc.client {
			t.Fatalf("profile(%s) inv.nativeClient = %v, want %v", tc.name, inv.nativeClient, tc.client)
		}
	}

	for _, rejected := range []image.Point{
		image.Pt(3840, 2160),
		image.Pt(1600, 900),
		image.Pt(1280, 720),
		image.Pt(1000, 1000),
	} {
		if _, err := WindowsStorageProfileFor(rejected); err == nil {
			t.Fatalf("WindowsStorageProfileFor(%v) unexpectedly succeeded", rejected)
		}
	}
}

type fakeCanonicalBaseSession struct {
	obs      platform.Observation
	frame    platform.Frame
	lastOp   platform.InputOp
	disPatch int
}

func (s *fakeCanonicalBaseSession) Target() platform.TargetInfo { return platform.TargetInfo{} }
func (s *fakeCanonicalBaseSession) Observe() (platform.Observation, error) {
	return s.obs, nil
}
func (s *fakeCanonicalBaseSession) LockBaseline() (platform.GeometryVersion, error) {
	return s.obs.Geometry, nil
}
func (s *fakeCanonicalBaseSession) Frame(context.Context, platform.FrameRequest) (platform.Frame, error) {
	return s.frame, nil
}
func (s *fakeCanonicalBaseSession) Dispatch(op platform.InputOp) platform.InputResult {
	s.disPatch++
	s.lastOp = op
	return platform.InputResult{Status: platform.InputPosted}
}
func (s *fakeCanonicalBaseSession) Close() platform.CloseReport { return platform.CloseReport{} }

type fakeCanonicalRegionSession struct {
	*fakeCanonicalBaseSession
	lastRegion image.Rectangle
}

func (s *fakeCanonicalRegionSession) FrameRegion(_ context.Context, _ platform.FrameRequest, region image.Rectangle) (platform.Frame, error) {
	s.lastRegion = region
	f := s.frame
	if f.Image != nil && region.In(f.Image.Bounds()) {
		f.Image = cropRGBA(f.Image, region)
	}
	return f, nil
}

type fakeCanonicalSparseSession struct {
	*fakeCanonicalBaseSession
	lastRegions []image.Rectangle
}

func (s *fakeCanonicalSparseSession) FrameRegions(_ context.Context, _ platform.FrameRequest, regions []image.Rectangle) (platform.Frame, error) {
	s.lastRegions = append([]image.Rectangle(nil), regions...)
	var bounds image.Rectangle
	for _, r := range regions {
		bounds = bounds.Union(r)
	}
	f := s.frame
	dst := image.NewRGBA(bounds)
	for _, r := range regions {
		if f.Image != nil && r.In(f.Image.Bounds()) {
			copyRectRGBA(dst, f.Image, r)
		}
	}
	f.Image = dst
	if len(regions) > 1 {
		f.Coverage = &platform.FrameCoverage{Regions: append([]image.Rectangle(nil), regions...)}
	}
	return f, nil
}

type fakeCanonicalBothSession struct {
	*fakeCanonicalBaseSession
	lastRegion  image.Rectangle
	lastRegions []image.Rectangle
}

func (s *fakeCanonicalBothSession) FrameRegion(ctx context.Context, req platform.FrameRequest, region image.Rectangle) (platform.Frame, error) {
	s.lastRegion = region
	return (&fakeCanonicalRegionSession{fakeCanonicalBaseSession: s.fakeCanonicalBaseSession}).FrameRegion(ctx, req, region)
}

func (s *fakeCanonicalBothSession) FrameRegions(ctx context.Context, req platform.FrameRequest, regions []image.Rectangle) (platform.Frame, error) {
	s.lastRegions = append([]image.Rectangle(nil), regions...)
	return (&fakeCanonicalSparseSession{fakeCanonicalBaseSession: s.fakeCanonicalBaseSession}).FrameRegions(ctx, req, regions)
}

func cropRGBA(src *image.RGBA, r image.Rectangle) *image.RGBA {
	dst := image.NewRGBA(r)
	copyRectRGBA(dst, src, r)
	return dst
}

func copyRectRGBA(dst, src *image.RGBA, r image.Rectangle) {
	rowBytes := 4 * r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		dOff := dst.PixOffset(r.Min.X, y)
		sOff := src.PixOffset(r.Min.X, y)
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
}

func syntheticPatternRGBA(size image.Point) *image.RGBA {
	img := image.NewRGBA(image.Rectangle{Max: size})
	for y := range size.Y {
		for x := range size.X {
			var r, g, b uint8
			if (x/7+y/5)%2 == 0 {
				r = uint8((x*3 + y*5) % 256)
				g = uint8((x*7 + y*2) % 256)
				b = uint8((x*11 + y*13) % 256)
			} else {
				r = uint8(255 - (x*2)%256)
				g = uint8(255 - (y*3)%256)
				b = uint8((x ^ y) & 0xff)
			}
			// Inject sharp 1-px bright strokes like UI glyphs.
			if x%19 == 0 || y%17 == 0 {
				r, g, b = 250, 240, 220
			}
			off := img.PixOffset(x, y)
			img.Pix[off] = r
			img.Pix[off+1] = g
			img.Pix[off+2] = b
			img.Pix[off+3] = 255
		}
	}
	return img
}

func TestCanonicalResamplerTileMatchesFullFrame(t *testing.T) {
	canonical := image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight)
	tiles := []image.Rectangle{
		image.Rect(0, 0, 32, 32),
		image.Rect(78, 128, 159, 151),    // PageTitle
		image.Rect(1401, 255, 1851, 875), // Detail pane
		image.Rect(1365, 224, 1366, 880), // 1-px ScrollTrack
		image.Rect(1456, 315, 1500, 359), // DetailAvatar
		image.Rect(1887, 1047, 1920, 1080),
	}

	for _, native := range []image.Point{
		image.Pt(2560, 1440),
		image.Pt(1280, 720),
	} {
		t.Run(pointString(native), func(t *testing.T) {
			src := syntheticPatternRGBA(native)
			sess := &fakeCanonicalBothSession{
				fakeCanonicalBaseSession: &fakeCanonicalBaseSession{
					frame: platform.Frame{
						ID:       1,
						Geometry: 7,
						Image:    src,
						Content:  image.Rectangle{Max: native},
					},
				},
			}
			view := wrapCanonicalSession(sess, native, canonical)
			full, err := view.Frame(context.Background(), platform.FrameRequest{})
			if err != nil {
				t.Fatalf("Frame: %v", err)
			}
			if full.Image.Bounds() != (image.Rectangle{Max: canonical}) || full.Content != (image.Rectangle{Max: canonical}) {
				t.Fatalf("full bounds=%v content=%v, want %v", full.Image.Bounds(), full.Content, canonical)
			}

			rf := view.(platform.RegionFramer)
			for _, tile := range tiles {
				got, err := rf.FrameRegion(context.Background(), platform.FrameRequest{}, tile)
				if err != nil {
					t.Fatalf("FrameRegion(%v): %v", tile, err)
				}
				if got.Image.Bounds() != tile || got.Content != (image.Rectangle{Max: canonical}) || got.Coverage != nil {
					t.Fatalf("FrameRegion(%v) meta: bounds=%v content=%v coverage=%v", tile, got.Image.Bounds(), got.Content, got.Coverage)
				}
				want := cropRGBA(full.Image, tile)
				if !bytes.Equal(got.Image.Pix, want.Pix) {
					t.Fatalf("FrameRegion(%v) differs from full-frame crop", tile)
				}
			}

			srf := view.(platform.SparseRegionFramer)
			sparse, err := srf.FrameRegions(context.Background(), platform.FrameRequest{}, tiles)
			if err != nil {
				t.Fatalf("FrameRegions: %v", err)
			}
			if sparse.Coverage == nil || len(sparse.Coverage.Regions) != len(tiles) {
				t.Fatalf("sparse coverage = %+v, want %d tiles", sparse.Coverage, len(tiles))
			}
			for _, tile := range tiles {
				if !sparse.CoversRegion(tile) {
					t.Fatalf("sparse frame does not cover tile %v", tile)
				}
				gotTile := cropRGBA(sparse.Image, tile)
				wantTile := cropRGBA(full.Image, tile)
				if !bytes.Equal(gotTile.Pix, wantTile.Pix) {
					t.Fatalf("FrameRegions tile %v differs from full-frame crop", tile)
				}
			}

			// Single-tile FrameRegions must behave like FrameRegion (no sparse Coverage).
			single, err := srf.FrameRegions(context.Background(), platform.FrameRequest{}, []image.Rectangle{tiles[1]})
			if err != nil {
				t.Fatalf("FrameRegions(single): %v", err)
			}
			if single.Coverage != nil || single.Image.Bounds() != tiles[1] {
				t.Fatalf("single FrameRegions: bounds=%v coverage=%v", single.Image.Bounds(), single.Coverage)
			}
			if !bytes.Equal(single.Image.Pix, cropRGBA(full.Image, tiles[1]).Pix) {
				t.Fatalf("single FrameRegions differs from full-frame crop")
			}

			// Solid color invariance: uniform color must resample with zero drift.
			solid := image.NewRGBA(image.Rectangle{Max: native})
			c := color.RGBA{R: 123, G: 45, B: 200, A: 255}
			for i := 0; i < len(solid.Pix); i += 4 {
				solid.Pix[i], solid.Pix[i+1], solid.Pix[i+2], solid.Pix[i+3] = c.R, c.G, c.B, c.A
			}
			r := newCanonicalResampler(native, canonical)
			dst := image.NewRGBA(image.Rect(0, 0, 64, 64))
			r.resampleRect(solid, dst, dst.Bounds())
			for i := 0; i < len(dst.Pix); i += 4 {
				if dst.Pix[i] != c.R || dst.Pix[i+1] != c.G || dst.Pix[i+2] != c.B || dst.Pix[i+3] != c.A {
					t.Fatalf("solid pixel drift at byte %d: got (%d,%d,%d,%d) want %v",
						i, dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3], c)
				}
			}
		})
	}
}

func TestCanonicalSessionViewCapabilitiesAndErrors(t *testing.T) {
	canonical := image.Pt(1920, 1080)
	native := image.Pt(2560, 1440)

	base := &fakeCanonicalBaseSession{}
	if got := wrapCanonicalSession(base, canonical, canonical); got != base {
		t.Fatal("1920x1080 must pass through without wrapping")
	}

	vBase := wrapCanonicalSession(base, native, canonical)
	if _, ok := vBase.(platform.RegionFramer); ok {
		t.Fatal("base wrapper unexpectedly implements RegionFramer")
	}
	if _, ok := vBase.(platform.SparseRegionFramer); ok {
		t.Fatal("base wrapper unexpectedly implements SparseRegionFramer")
	}

	vRegion := wrapCanonicalSession(&fakeCanonicalRegionSession{fakeCanonicalBaseSession: base}, native, canonical)
	if _, ok := vRegion.(platform.RegionFramer); !ok {
		t.Fatal("region wrapper missing RegionFramer")
	}
	if _, ok := vRegion.(platform.SparseRegionFramer); ok {
		t.Fatal("region-only wrapper unexpectedly implements SparseRegionFramer")
	}

	vSparse := wrapCanonicalSession(&fakeCanonicalSparseSession{fakeCanonicalBaseSession: base}, native, canonical)
	if _, ok := vSparse.(platform.RegionFramer); ok {
		t.Fatal("sparse-only wrapper unexpectedly implements RegionFramer")
	}
	if _, ok := vSparse.(platform.SparseRegionFramer); !ok {
		t.Fatal("sparse wrapper missing SparseRegionFramer")
	}

	vBoth := wrapCanonicalSession(&fakeCanonicalBothSession{fakeCanonicalBaseSession: base}, native, canonical)
	if _, ok := vBoth.(platform.RegionFramer); !ok {
		t.Fatal("both wrapper missing RegionFramer")
	}
	if _, ok := vBoth.(platform.SparseRegionFramer); !ok {
		t.Fatal("both wrapper missing SparseRegionFramer")
	}

	// Wrong-size full frame is rejected directly with CodeFrameConfigMismatch
	// instead of stretching or leaking non-canonical pixels.
	wrongSize := image.Pt(1600, 900)
	base.frame = platform.Frame{
		Image:   image.NewRGBA(image.Rectangle{Max: wrongSize}),
		Content: image.Rectangle{Max: wrongSize},
	}
	if _, err := vBoth.Frame(context.Background(), platform.FrameRequest{}); err == nil {
		t.Fatal("Frame wrong size succeeded")
	} else if f, ok := err.(*platform.Fault); !ok || f.Code != platform.CodeFrameConfigMismatch || f.Params["expectedImage"] != "2560x1440" || f.Params["image"] != "1600x900" {
		t.Fatalf("Frame wrong size err = %v, want CodeFrameConfigMismatch for 1600x900 vs 2560x1440", err)
	}

	// Out-of-bounds regional capture returns CodeGeometryInvalid.
	if _, err := vBoth.(platform.RegionFramer).FrameRegion(context.Background(), platform.FrameRequest{}, image.Rect(1900, 1000, 1930, 1080)); err == nil {
		t.Fatal("out-of-bounds FrameRegion succeeded")
	} else if f, ok := err.(*platform.Fault); !ok || f.Code != platform.CodeGeometryInvalid {
		t.Fatalf("out-of-bounds FrameRegion err = %v, want CodeGeometryInvalid", err)
	}

	// Regional capture with wrong native Content returns CodeFrameConfigMismatch.
	if _, err := vBoth.(platform.RegionFramer).FrameRegion(context.Background(), platform.FrameRequest{}, image.Rect(0, 0, 10, 10)); err == nil {
		t.Fatal("wrong-content FrameRegion succeeded")
	} else if f, ok := err.(*platform.Fault); !ok || f.Code != platform.CodeFrameConfigMismatch {
		t.Fatalf("wrong-content FrameRegion err = %v, want CodeFrameConfigMismatch", err)
	}
}

func TestCanonicalSessionViewDispatchMapping(t *testing.T) {
	canonical := image.Pt(1920, 1080)
	for _, tc := range []struct {
		native image.Point
		at     image.Point
		wantAt image.Point
		to     image.Point
		wantTo image.Point
	}{
		{image.Pt(2560, 1440), image.Pt(0, 0), image.Pt(0, 0), image.Pt(1919, 1079), image.Pt(2559, 1439)},
		{image.Pt(2560, 1440), image.Pt(960, 540), image.Pt(1280, 720), image.Pt(148, 929), image.Pt(198, 1239)},
		{image.Pt(1280, 720), image.Pt(0, 0), image.Pt(0, 0), image.Pt(1919, 1079), image.Pt(1279, 719)},
		{image.Pt(1280, 720), image.Pt(960, 540), image.Pt(640, 360), image.Pt(148, 929), image.Pt(99, 619)},
	} {
		base := &fakeCanonicalBaseSession{}
		view := wrapCanonicalSession(base, tc.native, canonical)

		res := view.Dispatch(platform.InputOp{Kind: platform.InputClick, At: tc.at})
		if res.Status != platform.InputPosted || base.lastOp.At != tc.wantAt {
			t.Fatalf("click %s: status=%s mapped=%v want %v", pointString(tc.native), res.Status, base.lastOp.At, tc.wantAt)
		}

		res = view.Dispatch(platform.InputOp{Kind: platform.InputScroll, At: tc.at, WheelSteps: -1})
		if res.Status != platform.InputPosted || base.lastOp.At != tc.wantAt || base.lastOp.WheelSteps != -1 {
			t.Fatalf("scroll %s: status=%s op=%+v", pointString(tc.native), res.Status, base.lastOp)
		}

		res = view.Dispatch(platform.InputOp{Kind: platform.InputDrag, At: tc.at, To: tc.to})
		if res.Status != platform.InputPosted || base.lastOp.At != tc.wantAt || base.lastOp.To != tc.wantTo {
			t.Fatalf("drag %s: status=%s at=%v to=%v want (%v,%v)", pointString(tc.native), res.Status, base.lastOp.At, base.lastOp.To, tc.wantAt, tc.wantTo)
		}

		res = view.Dispatch(platform.InputOp{Kind: platform.InputKeyPress, Key: platform.KeyEscape})
		if res.Status != platform.InputPosted || base.lastOp.Key != platform.KeyEscape {
			t.Fatalf("keyPress %s: status=%s op=%+v", pointString(tc.native), res.Status, base.lastOp)
		}

		before := base.disPatch
		res = view.Dispatch(platform.InputOp{Kind: platform.InputClick, At: image.Pt(1920, 100)})
		if res.Status != platform.InputNotDispatched || res.Denial == nil || res.Denial.Code != platform.CodeInvalidOperation || base.disPatch != before {
			t.Fatalf("out-of-bounds click %s: res=%+v dispatches=%d/%d", pointString(tc.native), res, base.disPatch, before)
		}
	}
}

func TestCanonicalPrecheckMismatchReportsNativeExpected(t *testing.T) {
	profile, err := WindowsStorageProfileFor(image.Pt(2560, 1440))
	if err != nil {
		t.Fatalf("WindowsStorageProfileFor(2560x1440): %v", err)
	}
	inv := profile.Inventory(false)

	cases := []struct {
		name      string
		img       *image.RGBA
		content   image.Rectangle
		wantImage string
	}{
		{
			name:      "1600x900",
			img:       image.NewRGBA(image.Rect(0, 0, 1600, 900)),
			content:   image.Rect(0, 0, 1600, 900),
			wantImage: "1600x900",
		},
		{
			// Must not pass through un-resampled and satisfy canonical 1920x1080 MatchesFrame.
			name:      "1920x1080",
			img:       image.NewRGBA(image.Rect(0, 0, 1920, 1080)),
			content:   image.Rect(0, 0, 1920, 1080),
			wantImage: "1920x1080",
		},
		{
			name:      "nil image",
			img:       nil,
			content:   image.Rect(0, 0, 2560, 1440),
			wantImage: "0x0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := &fakeCanonicalBaseSession{
				obs: platform.Observation{Ready: true, Geometry: 3},
				frame: platform.Frame{
					ID:       1,
					Geometry: 3,
					Image:    tc.img,
					Content:  tc.content,
				},
			}
			err := inv.Precheck(context.Background(), sess)
			if err == nil {
				t.Fatalf("Precheck unexpectedly accepted %s for 2560x1440 profile", tc.name)
			}
			f, ok := err.(*scan.FaultError)
			if !ok || f.Code != platform.CodeFrameConfigMismatch {
				t.Fatalf("Precheck err = %v, want CodeFrameConfigMismatch", err)
			}
			if f.Params["expectedImage"] != "2560x1440" || f.Params["image"] != tc.wantImage {
				t.Fatalf("Precheck params = %+v, want expectedImage=2560x1440 image=%s", f.Params, tc.wantImage)
			}
			if !strings.Contains(f.Params["allowed"], "2560x1440") || !strings.Contains(f.Params["allowed"], "1920x1080") || strings.Contains(f.Params["allowed"], "1280x720") {
				t.Fatalf("Precheck allowed = %q, want 2560x1440 and 1920x1080 only", f.Params["allowed"])
			}
		})
	}
}

func TestCardGlyph23LowerAsymmetryDisambiguationAndVeto(t *testing.T) {
	layout := StorageLayout()
	window := image.Rect(0, 0, 34, 26)

	// Build a badge whose upper half is a slot-3 glyph missing its topmost
	// row (row 0), reproducing the 2K R2C1 failure mode where s2[A] edges out
	// s3[A] by ~0.01 while s2[A] and s3[A] have different internal left padding.
	makeR2C1Like := func(lowerLeft, lowerRight uint8) *image.RGBA {
		img := image.NewRGBA(window)
		ox, oy := 8, 4
		for y, row := range storageCardPosition3A.rows {
			if y == 0 {
				continue // top row dimmed below 180
			}
			for x := range len(row) {
				if row[x] == '#' {
					img.SetRGBA(ox+x, oy+y, color.RGBA{R: 230, G: 230, B: 230, A: 255})
				}
			}
		}
		// Paint lower stem band (rows 14..16, cols 11..15 left vs 22..26 right).
		for y := 14; y < 17; y++ {
			for x := 11; x < 16; x++ {
				img.SetRGBA(x, y, color.RGBA{R: lowerLeft, G: lowerLeft, B: lowerLeft, A: 255})
			}
			for x := 22; x < 27; x++ {
				img.SetRGBA(x, y, color.RGBA{R: lowerRight, G: lowerRight, B: lowerRight, A: 255})
			}
		}
		return img
	}

	// Build a clean slot-2A upper half (well above 0.04 F1 margin) to test the
	// hard lower-half contradiction veto.
	makeClear2A := func(lowerLeft, lowerRight uint8) *image.RGBA {
		img := image.NewRGBA(window)
		ox, oy := 6, 4
		for y, row := range storageCardPosition2A.rows {
			for x := range len(row) {
				if row[x] == '#' {
					img.SetRGBA(ox+x, oy+y, color.RGBA{R: 235, G: 235, B: 235, A: 255})
				}
			}
		}
		for y := 15; y < 18; y++ {
			for x := 11; x < 16; x++ {
				img.SetRGBA(x, y, color.RGBA{R: lowerLeft, G: lowerLeft, B: lowerLeft, A: 255})
			}
			for x := 22; x < 27; x++ {
				img.SetRGBA(x, y, color.RGBA{R: lowerRight, G: lowerRight, B: lowerRight, A: 255})
			}
		}
		return img
	}

	for _, fast := range []bool{false, true} {
		m := &PixelMatcher{fastCardBadges: fast}
		// Close 2-vs-3 with right lower stem -> must resolve as slot 3 (never misidentify as 2).
		if got := m.positionVerdict(makeR2C1Like(25, 155), window, layout.CardPositions); got != (PositionVerdict{Position: 3}) {
			t.Fatalf("fast=%v R2C1-like right stem = %+v, want slot 3", fast, got)
		}
		// Close 2-vs-3 with left lower stem -> must resolve as slot 2.
		if got := m.positionVerdict(makeR2C1Like(155, 25), window, layout.CardPositions); got != (PositionVerdict{Position: 2}) {
			t.Fatalf("fast=%v R2C1-like left stem = %+v, want slot 2", fast, got)
		}
		// Close 2-vs-3 with ambiguous lower ink (deadband < 40) -> must stay Conflict.
		if got := m.positionVerdict(makeR2C1Like(130, 115), window, layout.CardPositions); !got.Conflict {
			t.Fatalf("fast=%v deadband lower ink = %+v, want Conflict", fast, got)
		}
		// Clear upper 2A with contradictory lower-right stem -> safety veto must return Conflict.
		if got := m.positionVerdict(makeClear2A(20, 155), window, layout.CardPositions); !got.Conflict {
			t.Fatalf("fast=%v contradictory clear-2A lower-right stem = %+v, want Conflict", fast, got)
		}
		// Clear upper 2A with consistent lower-left stem -> slot 2.
		if got := m.positionVerdict(makeClear2A(155, 20), window, layout.CardPositions); got != (PositionVerdict{Position: 2}) {
			t.Fatalf("fast=%v consistent clear-2A lower-left stem = %+v, want slot 2", fast, got)
		}
		// Synthetic binary mask with black lower half -> unchanged passthrough to slot 2.
		if got := m.positionVerdict(makeClear2A(0, 0), window, layout.CardPositions); got != (PositionVerdict{Position: 2}) {
			t.Fatalf("fast=%v synthetic black lower half = %+v, want slot 2", fast, got)
		}
	}

	// Equal-F1 placements where one sees real lower-half ink and another is out
	// of bounds or lacks lower-half ink must return (0, true) so callers emit
	// Conflict instead of falling through as hasInk=false.
	imgRight := makeR2C1Like(25, 155)
	goodPlacement := glyphPlacement{at: image.Pt(8, 4), mask: storageCardPosition3A}
	oobPlacement := glyphPlacement{at: image.Pt(8, 20), mask: storageCardPosition3A}
	for _, pair := range [][]glyphPlacement{
		{goodPlacement, oobPlacement},
		{oobPlacement, goodPlacement},
	} {
		pos, hasInk := cardGlyph23Decision(imgRight, window, pair)
		if pos != 0 || !hasInk {
			t.Fatalf("mixed placements %+v = (%d, %v), want (0, true)", pair, pos, hasInk)
		}
	}

	// Promoting secondPosition (slot 3) must still verify minMargin against a
	// third class: construct a third template right behind slot 3 so best=slot2
	// clears the third class, but second=slot3 does not.
	var custom [6]glyphSet
	for i := range custom {
		custom[i] = layout.CardPositions[i]
	}
	// Make slot 4 a slightly trimmed copy of slot 3A so its score sits within
	// slot 3's 0.04 minMargin when R2C1-like input is evaluated.
	trimmed3A := make([]string, len(storageCardPosition3A.rows))
	copy(trimmed3A, storageCardPosition3A.rows)
	trimmed3A[0] = ".........................."
	trimmed3A[1] = strings.Replace(trimmed3A[1], "#", ".", 2)
	custom[3] = glyphSet{
		minBrightness: 180,
		minScore:      0.88,
		minMargin:     0.04,
		masks:         []glyphMask{{rows: trimmed3A}},
	}
	for _, fast := range []bool{false, true} {
		m := &PixelMatcher{fastCardBadges: fast}
		if got := m.positionVerdict(imgRight, window, custom); !got.Conflict {
			t.Fatalf("fast=%v close third class should block promoting slot 3, got %+v", fast, got)
		}
	}
}

func TestCanonicalSessionNativeLinesFor(t *testing.T) {
	canonical := image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight)
	native2K := image.Pt(2560, 1440)
	layout := StorageLayout()
	lines := layout.detailLines(4)

	// 2K sparse FrameRegions covering the detail tile should retain native
	// pixels for OCR lines and map LineName (1405,272)-(1835,305) to the
	// watermark-free (1873,363)-(2193,407) (320x44) crop.
	m := newPixelMatcher(layout, StorageCalibration(), storageconfig.Config{FocusedDetail: true})
	if len(m.storageTiles) == 0 {
		t.Fatal("expected storageTiles to be populated")
	}
	sess := &fakeCanonicalBothSession{
		fakeCanonicalBaseSession: &fakeCanonicalBaseSession{
			frame: platform.Frame{
				ID:      42,
				Image:   syntheticPatternRGBA(native2K),
				Content: image.Rectangle{Max: native2K},
			},
		},
	}
	view := wrapCanonicalSession(sess, native2K, canonical)
	srf, ok := view.(platform.SparseRegionFramer)
	if !ok {
		t.Fatal("expected wrapped 2K session to implement SparseRegionFramer")
	}
	f, err := srf.FrameRegions(context.Background(), platform.FrameRequest{}, m.storageTiles)
	if err != nil {
		t.Fatalf("FrameRegions: %v", err)
	}
	provider, ok := view.(nativeLineProvider)
	if !ok {
		t.Fatal("expected wrapped 2K session to implement nativeLineProvider")
	}
	img, content, nativeLines, ok := provider.nativeLinesFor(f.ID, lines)
	if !ok {
		t.Fatal("nativeLinesFor(42) = false, want true")
	}
	if content != (image.Rectangle{Max: native2K}) {
		t.Fatalf("native content = %v, want %v", content, image.Rectangle{Max: native2K})
	}
	if img == nil {
		t.Fatal("native image is nil")
	}
	wantName := image.Rect(1873, 363, 2193, 407)
	if nativeLines[0].Role != LineName || nativeLines[0].Rect != wantName {
		t.Fatalf("native LineName = %+v, want role=%q rect=%v", nativeLines[0], LineName, wantName)
	}
	for _, nl := range nativeLines {
		if !nl.Rect.In(img.Bounds()) {
			t.Fatalf("native line %q rect %v not inside image bounds %v", nl.Role, nl.Rect, img.Bounds())
		}
		for y := nl.Rect.Min.Y; y < nl.Rect.Max.Y; y++ {
			for x := nl.Rect.Min.X; x < nl.Rect.Max.X; x++ {
				if img.RGBAAt(x, y) != sess.frame.Image.RGBAAt(x, y) {
					t.Fatalf("native line %q pixel (%d,%d) = %v, want %v", nl.Role, x, y, img.RGBAAt(x, y), sess.frame.Image.RGBAAt(x, y))
				}
			}
		}
	}

	// Eviction after more than nativeSnapshotCapacity distinct frames.
	for id := uint64(43); id <= 42+nativeSnapshotCapacity; id++ {
		sess.frame.ID = id
		if _, err := srf.FrameRegions(context.Background(), platform.FrameRequest{}, m.storageTiles); err != nil {
			t.Fatalf("FrameRegions(%d): %v", id, err)
		}
	}
	if _, _, _, ok := provider.nativeLinesFor(42, lines); ok {
		t.Fatal("expected frame 42 to be evicted from native snapshot ring")
	}
	if _, _, _, ok := provider.nativeLinesFor(42+nativeSnapshotCapacity, lines); !ok {
		t.Fatal("expected latest frame to remain in native snapshot ring")
	}

	// Upscaling sessions (< 1080p) must not override canonical lines.
	native720 := image.Pt(1280, 720)
	upSess := &fakeCanonicalBaseSession{
		frame: platform.Frame{
			ID:      7,
			Image:   syntheticPatternRGBA(native720),
			Content: image.Rectangle{Max: native720},
		},
	}
	upView := wrapCanonicalSession(upSess, native720, canonical)
	if _, err := upView.Frame(context.Background(), platform.FrameRequest{}); err != nil {
		t.Fatalf("720p Frame: %v", err)
	}
	if _, _, _, ok := upView.(nativeLineProvider).nativeLinesFor(7, lines); ok {
		t.Fatal("upscaling session must not supply native OCR lines")
	}
}

func BenchmarkCanonicalResampleFull2560x1440(b *testing.B) {
	benchmarkCanonicalResample(b, image.Pt(2560, 1440), image.Rect(0, 0, 1920, 1080))
}

func BenchmarkCanonicalResampleStorageTiles2560x1440(b *testing.B) {
	layout := StorageLayout()
	m := newPixelMatcher(layout, StorageCalibration(), storageconfig.Config{FocusedDetail: true})
	src := syntheticPatternRGBA(image.Pt(2560, 1440))
	r := newCanonicalResampler(image.Pt(2560, 1440), image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	var bounds image.Rectangle
	for _, tile := range m.storageTiles {
		bounds = bounds.Union(tile)
	}
	dst := image.NewRGBA(bounds)
	b.ResetTimer()
	for b.Loop() {
		r.resampleRects(src, dst, m.storageTiles)
	}
}

type fakeCanonicalBufferedSparseSession struct {
	*fakeCanonicalBaseSession
	frames    []*image.RGBA
	callIdx   int
	bufAddrs  []*byte
	intoCalls int
}

func (s *fakeCanonicalBufferedSparseSession) FrameRegions(ctx context.Context, req platform.FrameRequest, regions []image.Rectangle) (platform.Frame, error) {
	f, _, err := s.FrameRegionsInto(ctx, req, regions, nil)
	return f, err
}

func (s *fakeCanonicalBufferedSparseSession) FrameRegionsInto(_ context.Context, _ platform.FrameRequest, regions []image.Rectangle, buf []byte) (platform.Frame, []byte, error) {
	s.intoCalls++
	src := s.frames[s.callIdx%len(s.frames)]
	s.callIdx++
	var bounds image.Rectangle
	for _, r := range regions {
		bounds = bounds.Union(r)
	}
	need := bounds.Dx() * bounds.Dy() * 4
	if cap(buf) < need {
		buf = make([]byte, need)
	} else {
		buf = buf[:need]
	}
	s.bufAddrs = append(s.bufAddrs, &buf[0])
	out := &image.RGBA{Pix: buf, Stride: bounds.Dx() * 4, Rect: bounds}
	for _, r := range regions {
		copyRGBARect(out, src, r)
	}
	f := platform.Frame{
		ID:      uint64(100 + s.callIdx),
		Content: image.Rectangle{Max: src.Bounds().Size()},
		Image:   out,
	}
	if len(regions) > 1 {
		f.Coverage = &platform.FrameCoverage{Regions: append([]image.Rectangle(nil), regions...)}
	}
	return f, buf, nil
}

func TestCanonicalSessionBufferedSparseReusesScratchWithoutAliasing(t *testing.T) {
	canonical := image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight)
	native2K := image.Pt(2560, 1440)
	layout := StorageLayout()
	m := newPixelMatcher(layout, StorageCalibration(), storageconfig.Config{FocusedDetail: true})
	lines := layout.detailLines(4)

	// Verify compact right-side storageTiles stay mutually disjoint and shrink
	// right-side pixels substantially vs the monolithic box.
	var rightTiles []image.Rectangle
	var rightPixels int
	for _, tile := range m.storageTiles {
		if tile.Max.X > layout.ListViewport.Max.X {
			rightTiles = append(rightTiles, tile)
			rightPixels += tile.Dx() * tile.Dy()
		}
	}
	for i := 0; i < len(rightTiles); i++ {
		for j := i + 1; j < len(rightTiles); j++ {
			if rightTiles[i].Overlaps(rightTiles[j]) {
				t.Fatalf("right-side storageTiles overlap: %v and %v", rightTiles[i], rightTiles[j])
			}
		}
	}
	if rightPixels > 120000 {
		t.Fatalf("compact right-side storageTiles cover %d px, want <= 120000", rightPixels)
	}

	frameA := syntheticPatternRGBA(native2K)
	frameB := syntheticPatternRGBA(native2K)
	for i := 0; i < len(frameB.Pix); i += 4 {
		frameB.Pix[i] ^= 0x5A
		frameB.Pix[i+1] ^= 0x3C
		frameB.Pix[i+2] ^= 0xC3
	}

	sess := &fakeCanonicalBufferedSparseSession{
		fakeCanonicalBaseSession: &fakeCanonicalBaseSession{},
		frames:                   []*image.RGBA{frameA, frameB},
	}
	view := wrapCanonicalSession(sess, native2K, canonical)
	srf, ok := view.(platform.SparseRegionFramer)
	if !ok {
		t.Fatal("expected wrapped buffered session to implement SparseRegionFramer")
	}
	provider := view.(nativeLineProvider)

	gotA, err := srf.FrameRegions(context.Background(), platform.FrameRequest{}, m.storageTiles)
	if err != nil {
		t.Fatalf("FrameRegions(A): %v", err)
	}
	gotB, err := srf.FrameRegions(context.Background(), platform.FrameRequest{}, m.storageTiles)
	if err != nil {
		t.Fatalf("FrameRegions(B): %v", err)
	}
	if sess.intoCalls != 2 || len(sess.bufAddrs) != 2 || sess.bufAddrs[0] != sess.bufAddrs[1] {
		t.Fatalf("expected FrameRegionsInto to reuse one scratch buffer across calls (intoCalls=%d addrs=%v)", sess.intoCalls, sess.bufAddrs)
	}
	// Native line snapshots must preserve frameA's exact pixels even after frameB
	// overwrote the shared native scratch buffer.
	imgA, _, nativeLinesA, ok := provider.nativeLinesFor(gotA.ID, lines)
	if !ok {
		t.Fatalf("nativeLinesFor(%d) = false, want true", gotA.ID)
	}
	for _, nl := range nativeLinesA {
		for y := nl.Rect.Min.Y; y < nl.Rect.Max.Y; y++ {
			for x := nl.Rect.Min.X; x < nl.Rect.Max.X; x++ {
				if imgA.RGBAAt(x, y) != frameA.RGBAAt(x, y) {
					t.Fatalf("frameA native line %q pixel (%d,%d) was corrupted after reuse: got %v want %v",
						nl.Role, x, y, imgA.RGBAAt(x, y), frameA.RGBAAt(x, y))
				}
			}
		}
	}
	imgB, _, nativeLinesB, ok := provider.nativeLinesFor(gotB.ID, lines)
	if !ok {
		t.Fatalf("nativeLinesFor(%d) = false, want true", gotB.ID)
	}
	for _, nl := range nativeLinesB {
		for y := nl.Rect.Min.Y; y < nl.Rect.Max.Y; y++ {
			for x := nl.Rect.Min.X; x < nl.Rect.Max.X; x++ {
				if imgB.RGBAAt(x, y) != frameB.RGBAAt(x, y) {
					t.Fatalf("frameB native line %q pixel (%d,%d) mismatch: got %v want %v",
						nl.Role, x, y, imgB.RGBAAt(x, y), frameB.RGBAAt(x, y))
				}
			}
		}
	}
	// Verify resampleRects matches resampleRectGeneric bit-for-bit on m.storageTiles.
	r := newCanonicalResampler(native2K, canonical)
	var bounds image.Rectangle
	for _, tile := range m.storageTiles {
		bounds = bounds.Union(tile)
	}
	wantA := image.NewRGBA(bounds)
	for _, tile := range m.storageTiles {
		r.resampleRectGeneric(frameA, wantA, tile)
	}
	if !bytes.Equal(gotA.Image.Pix, wantA.Pix) {
		t.Fatal("buffered resampleRects output differs from generic areaBox resampler on storageTiles")
	}
}

func BenchmarkCanonicalFrameRegions2560x1440Buffered(b *testing.B) {
	benchmarkCanonicalFrameRegions2560x1440(b, true)
}

func BenchmarkCanonicalFrameRegions2560x1440Unbuffered(b *testing.B) {
	benchmarkCanonicalFrameRegions2560x1440(b, false)
}

func benchmarkCanonicalFrameRegions2560x1440(b *testing.B, buffered bool) {
	canonical := image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight)
	native2K := image.Pt(2560, 1440)
	layout := StorageLayout()
	m := newPixelMatcher(layout, StorageCalibration(), storageconfig.Config{FocusedDetail: true})
	src := syntheticPatternRGBA(native2K)

	var sess platform.Session
	if buffered {
		sess = &fakeCanonicalBufferedSparseSession{
			fakeCanonicalBaseSession: &fakeCanonicalBaseSession{},
			frames:                   []*image.RGBA{src},
		}
	} else {
		sess = &fakeCanonicalSparseSession{
			fakeCanonicalBaseSession: &fakeCanonicalBaseSession{
				frame: platform.Frame{
					ID:      1,
					Image:   src,
					Content: image.Rectangle{Max: native2K},
				},
			},
		}
	}
	view := wrapCanonicalSession(sess, native2K, canonical)
	srf := view.(platform.SparseRegionFramer)
	ctx := context.Background()
	// Warm up native scratch & 4-slot line ring so steady-state per-frame cost is measured.
	for i := 0; i < nativeSnapshotCapacity+1; i++ {
		if _, err := srf.FrameRegions(ctx, platform.FrameRequest{}, m.storageTiles); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := srf.FrameRegions(ctx, platform.FrameRequest{}, m.storageTiles); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCanonicalResampleDetail2560x1440(b *testing.B) {
	benchmarkCanonicalResample(b, image.Pt(2560, 1440), image.Rect(1401, 255, 1851, 875))
}

func TestCanonicalResample4to3BitExact(t *testing.T) {
	native := image.Pt(2560, 1440)
	canonical := image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight)
	r := newCanonicalResampler(native, canonical)
	if !r.fast4to3 {
		t.Fatal("expected fast4to3=true for 2560x1440 -> 1920x1080")
	}
	src := syntheticPatternRGBA(native)
	// Paint extreme channel edge values in top-left 16x16 to stress rounding.
	edgeVals := []uint8{0, 1, 2, 127, 128, 253, 254, 255}
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			idx := (y*16 + x) % len(edgeVals)
			src.SetRGBA(x, y, color.RGBA{
				R: edgeVals[idx],
				G: edgeVals[(idx+3)%len(edgeVals)],
				B: edgeVals[(idx+5)%len(edgeVals)],
				A: edgeVals[(idx+7)%len(edgeVals)],
			})
		}
	}

	// Test full frame + all 3x3 phase alignments + small/odd rects + storageTiles.
	rects := []image.Rectangle{
		image.Rect(0, 0, 1920, 1080),
		image.Rect(0, 0, 1, 1),
		image.Rect(1, 1, 2, 2),
		image.Rect(2, 2, 3, 3),
		image.Rect(1, 1, 10, 10),
		image.Rect(2, 1, 11, 9),
		image.Rect(1, 2, 9, 11),
		image.Rect(1401, 255, 1851, 875),
		image.Rect(70, 184, 1320, 956),
		image.Rect(71, 185, 1319, 955),
		image.Rect(72, 186, 1318, 954),
	}
	for _, rect := range rects {
		// Also test with a cropped src (matching FrameRegion / FrameRegions).
		sup := r.supportRect(rect)
		croppedSrc := image.NewRGBA(sup)
		for y := sup.Min.Y; y < sup.Max.Y; y++ {
			copy(
				croppedSrc.Pix[(y-sup.Min.Y)*croppedSrc.Stride:(y-sup.Min.Y)*croppedSrc.Stride+sup.Dx()*4],
				src.Pix[(y-src.Rect.Min.Y)*src.Stride+(sup.Min.X-src.Rect.Min.X)*4:(y-src.Rect.Min.Y)*src.Stride+(sup.Max.X-src.Rect.Min.X)*4],
			)
		}
		gotFast := image.NewRGBA(rect)
		gotGeneric := image.NewRGBA(rect)
		resampleRect4to3(croppedSrc, gotFast, rect)
		r.resampleRectGeneric(croppedSrc, gotGeneric, rect)
		if !bytes.Equal(gotFast.Pix, gotGeneric.Pix) {
			t.Fatalf("rect %v: fast 4:3 output differs from generic areaBox resampler", rect)
		}
	}
}

func BenchmarkCanonicalResampleFull1280x720(b *testing.B) {
	benchmarkCanonicalResample(b, image.Pt(1280, 720), image.Rect(0, 0, 1920, 1080))
}

func BenchmarkCanonicalResampleDetail1280x720(b *testing.B) {
	benchmarkCanonicalResample(b, image.Pt(1280, 720), image.Rect(1401, 255, 1851, 875))
}

func benchmarkCanonicalResample(b *testing.B, native image.Point, dstRect image.Rectangle) {
	src := syntheticPatternRGBA(native)
	r := newCanonicalResampler(native, image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight))
	dst := image.NewRGBA(dstRect)
	b.ResetTimer()
	for b.Loop() {
		r.resampleRect(src, dst, dstRect)
	}
}
