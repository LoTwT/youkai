package collect

import (
	"bytes"
	"context"
	"image"
	"math"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
)

type storageFocusTiming struct {
	detailSpan         time.Duration
	earlySpan          time.Duration
	detailFloor        time.Duration
	clickHold          time.Duration
	pollStep           time.Duration
	confirmCap         time.Duration
	earlyTextMax       float64
	earlyFullTextMax   float64
	fadeLockEnabled    bool
	fadeLockSpan       time.Duration
	fadeTrackMinLuma   uint8
	fadeAcceptMinLuma  uint8
	fadeSubstat3MinLum uint8
	fadeMinNCC         float64
	fadeMaxRMSE        float64
}

// validatedStorageFocusTiming preserves the exact 12f0110 live-verified
// Windows timing set as a single-line rollback preset.
var validatedStorageFocusTiming = storageFocusTiming{
	detailSpan:       40 * time.Millisecond,
	earlySpan:        25 * time.Millisecond,
	detailFloor:      0,
	clickHold:        12 * time.Millisecond,
	pollStep:         4 * time.Millisecond,
	confirmCap:       25 * time.Millisecond,
	earlyTextMax:     0.25,
	earlyFullTextMax: 0.25,
	fadeLockEnabled:  false,
}

var tunedStorageFocusTiming = storageFocusTiming{
	detailSpan:         24 * time.Millisecond,
	earlySpan:          12 * time.Millisecond,
	detailFloor:        0,
	clickHold:          3 * time.Millisecond,
	pollStep:           3 * time.Millisecond,
	confirmCap:         12 * time.Millisecond,
	earlyTextMax:       0.25,
	earlyFullTextMax:   1.5,
	fadeLockEnabled:    true,
	fadeLockSpan:       12 * time.Millisecond,
	fadeTrackMinLuma:   135,
	fadeAcceptMinLuma:  180,
	fadeSubstat3MinLum: 200,
	fadeMinNCC:         0.985,
	fadeMaxRMSE:        4.5,
}

// Switch activeStorageFocusTiming to validatedStorageFocusTiming to roll back
// the entire detail-focus timing bundle without touching structural fixes.
var activeStorageFocusTiming = tunedStorageFocusTiming

var (
	focusedDetailSpan      = activeStorageFocusTiming.detailSpan
	earlyDetailSpan        = activeStorageFocusTiming.earlySpan
	focusedDetailFloor     = activeStorageFocusTiming.detailFloor
	focusedClickHold       = activeStorageFocusTiming.clickHold
	earlyDetailTextMax     = activeStorageFocusTiming.earlyTextMax
	earlyFullDetailTextMax = activeStorageFocusTiming.earlyFullTextMax
)

type storageBadgeAnchor struct {
	frame  platform.Frame
	list   *ListEvidence
	target int
}

// A readable line can visibly change while the mean across all lines stays
// below the transition threshold. The caller also confirms per-line stability.
func (m *PixelMatcher) storageChangedLine(before, after platform.Frame, prior, current *DetailEvidence) bool {
	if prior == nil || current == nil || !prior.Position.known() || !current.Position.known() ||
		prior.Position.Position != current.Position.Position || prior.Substats != current.Substats ||
		before.Geometry != after.Geometry || before.Content != after.Content ||
		!m.frameFits(before) || !m.frameFits(after) ||
		!m.storageDetailLinesReady(before.Image, prior) || !m.storageDetailLinesReady(after.Image, current) {
		return false
	}
	for _, line := range m.L.DetailLines {
		if line.Role != LineSub4 || current.Substats == 4 {
			if lineMAD(before.Image, after.Image, line.Rect) > m.C.DetailDifferentMin {
				return true
			}
		}
	}
	return false
}

// storageMaxLineMAD returns the largest per-band luminance MAD across all
// detail OCR lines.
func (m *PixelMatcher) storageMaxLineMAD(before, after *image.RGBA) float64 {
	if before == nil || after == nil {
		return 0
	}
	maxMAD := 0.0
	for _, line := range m.L.DetailLines {
		if mad := lineMAD(before, after, line.Rect); mad > maxMAD {
			maxMAD = mad
		}
	}
	return maxMAD
}

// Agreement in every OCR band prevents the mean across bands from masking
// a single changing line.
func (m *PixelMatcher) storageTextWithin(before, after *image.RGBA, tolerance float64) bool {
	if before == nil || after == nil {
		return false
	}
	for _, line := range m.L.DetailLines {
		if lineMAD(before, after, line.Rect) >= tolerance {
			return false
		}
	}
	return true
}

// fadeBandAffineStats computes one-pass least-squares affine fit statistics
// between luminance values in rect r of frames a and b: b ≈ slope*a + offset.
// A pure UI alpha fade-in (I = bg + alpha*(T - bg)) has ncc ≈ 1.0, slope >= 1,
// and near-zero residual RMSE across every text band.
func fadeBandAffineStats(a, b *image.RGBA, r image.Rectangle) (ncc, slope, rmse float64, maxA, maxB uint8, ok bool) {
	if a == nil || b == nil || r.Empty() || !r.In(a.Bounds()) || !r.In(b.Bounds()) {
		return 0, 0, 0, 0, 0, false
	}
	var sumA, sumB, sumAA, sumBB, sumAB float64
	n := float64(r.Dx() * r.Dy())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ga := grayAt(a, x, y)
			gb := grayAt(b, x, y)
			if uint8(ga) > maxA {
				maxA = uint8(ga)
			}
			if uint8(gb) > maxB {
				maxB = uint8(gb)
			}
			fa, fb := float64(ga), float64(gb)
			sumA += fa
			sumB += fb
			sumAA += fa * fa
			sumBB += fb * fb
			sumAB += fa * fb
		}
	}
	meanA := sumA / n
	meanB := sumB / n
	varA := sumAA/n - meanA*meanA
	varB := sumBB/n - meanB*meanB
	// Require real text-stroke contrast (std >= 8.0) so blank or uniform-fill
	// bands never satisfy affine stability.
	if varA < 64 || varB < 64 {
		return 0, 0, 0, maxA, maxB, false
	}
	covAB := sumAB/n - meanA*meanB
	if covAB <= 0 {
		return 0, 0, 0, maxA, maxB, false
	}
	ncc = covAB / math.Sqrt(varA*varB)
	slope = covAB / varA
	resVar := varB - (covAB*covAB)/varA
	if resVar < 0 {
		resVar = 0
	}
	rmse = math.Sqrt(resVar)
	return ncc, slope, rmse, maxA, maxB, true
}

// storageFadeLinesStable verifies that every present detail OCR band in b is
// the same text content as a, allowing only monotonic upward alpha scaling.
func (m *PixelMatcher) storageFadeLinesStable(a, b *image.RGBA, substats int, minNCC, maxRMSE float64) bool {
	if a == nil || b == nil || (substats != 3 && substats != 4) {
		return false
	}
	checked := 0
	for _, line := range m.L.DetailLines {
		if line.Role == LineSub4 && substats == 3 {
			continue
		}
		ncc, slope, rmse, maxA, maxB, ok := fadeBandAffineStats(a, b, line.Rect)
		if !ok || maxB+2 < maxA || slope < 0.97 || ncc < minNCC || rmse >= maxRMSE {
			return false
		}
		checked++
	}
	return checked > 0
}

// storageFadeLinesSame reports whether every present detail OCR band in b is
// an affine brightness-scaled copy of a (e.g. a dim fade-in baseline that
// continued brightening to full white without changing the underlying disc).
func (m *PixelMatcher) storageFadeLinesSame(a, b *image.RGBA, substats int) bool {
	if a == nil || b == nil || (substats != 3 && substats != 4) {
		return false
	}
	checked := 0
	for _, line := range m.L.DetailLines {
		if line.Role == LineSub4 && substats == 3 {
			continue
		}
		ncc, _, rmse, _, _, ok := fadeBandAffineStats(a, b, line.Rect)
		if !ok || ncc < 0.985 || rmse >= 3.5 {
			return false
		}
		checked++
	}
	return checked > 0
}

// storageFadeSubstat3Safe prevents a dim short fourth substat value (e.g. "9")
// from being misclassified as a three-substat disc during fade-in.
func (m *PixelMatcher) storageFadeSubstat3Safe(img *image.RGBA, namePeak uint8) bool {
	if img == nil || namePeak < activeStorageFocusTiming.fadeSubstat3MinLum {
		return false
	}
	scaledThreshold := (m.C.InkThreshold * int(namePeak)) / 255
	if scaledThreshold < 30 {
		scaledThreshold = 30
	}
	return m.inkCount(img, m.L.Substat4Probe, scaledThreshold) <= 20
}

// storageFadeAuxiliaryReady confirms the detail pane's lock indicator and
// equipped-agent avatar already agree with the pre-click card badges before
// accepting a frame mid-fade-in. When the card badge itself is unknown (for
// example a non-standard portrait color), refuse fadeLock so the disc settles
// at full brightness and cannot falsely drop below the absent threshold.
func storageFadeAuxiliaryReady(preList *ListEvidence, target int, m PageMatch) bool {
	if preList == nil || m.List == nil || m.Detail == nil {
		return false
	}
	if target >= 0 && target < len(preList.Management) {
		switch preList.Management[target] {
		case ManagementLocked:
			if m.List.TopManagement != TopManagementLocked {
				return false
			}
		case ManagementNone, ManagementDiscarded:
			if m.List.TopManagement != TopManagementUnlocked {
				return false
			}
		default:
			return false
		}
	}
	if target >= 0 && target < len(preList.Avatars) {
		switch preList.Avatars[target] {
		case AvatarPresent:
			if m.Detail.Avatar != AvatarPresent {
				return false
			}
		case AvatarAbsent:
			if m.Detail.Avatar != AvatarAbsent {
				return false
			}
		default:
			// When the pre-click card avatar is unknown, brightening to full
			// white can only raise luminance — it can never lower an Unknown
			// or Present detail portrait into Absent. Only block fadeLock when
			// a dim portrait currently reads AvatarAbsent and might rise back
			// to AvatarUnknown at full brightness.
			if m.Detail.Avatar == AvatarAbsent {
				return false
			}
		}
	}
	return true
}

// coversStorageDetail reports whether f satisfies frameFits and explicitly
// covers every calibrated detail region (quality badge, detail slot badge, and
// all detail OCR lines).
func (m *PixelMatcher) coversStorageDetail(f platform.Frame) bool {
	if m == nil || !m.valid || !m.frameFits(f) {
		return false
	}
	if !m.L.QualityBadge.Empty() && !f.CoversRegion(m.L.QualityBadge) {
		return false
	}
	if !m.L.DetailPositionBadge.Empty() && !f.CoversRegion(m.L.DetailPositionBadge) {
		return false
	}
	for _, line := range m.L.DetailLines {
		if !line.Rect.Empty() && !f.CoversRegion(line.Rect) {
			return false
		}
	}
	return true
}

// earlyDetailTextTolerance selects the consecutive-frame per-band MAD limit
// for early confirmation. A complete four-substat layout cannot hide a late
// fourth substat behind a fading band, so it tolerates minor alpha-tail
// brightening while three-substat and single-line transitions keep the strict
// 0.25 limit.
func earlyDetailTextTolerance(quickFrame bool, detail *DetailEvidence) float64 {
	if quickFrame && detail != nil && detail.Substats == 4 {
		return earlyFullDetailTextMax
	}
	return earlyDetailTextMax
}

func (m *PixelMatcher) storageDetailLinesReady(img *image.RGBA, detail *DetailEvidence) bool {
	if img == nil || !decidableDisc(detail) {
		return false
	}
	for _, line := range m.L.DetailLines {
		if line.Role == LineSub4 && detail.Substats == 3 {
			continue
		}
		if m.inkCount(img, line.Rect, m.C.InkThreshold) < 32 {
			return false
		}
	}
	return true
}

func (run *inventoryRun) focusedStorageAnchor(m *PixelMatcher, pre platform.Frame, target int) *storageBadgeAnchor {
	list := run.listMatch.List
	if !run.inv.focusedStorageDetail || m == nil || !m.valid || !m.fastBeforeClick || !m.frameFits(pre) ||
		pre.Reused || run.ledger == nil || !run.rangeProof.Verified || !run.filterActive ||
		list == nil || len(list.Occupied) != len(m.L.Slots) || len(list.Positions) != len(m.L.Slots) ||
		target <= 0 || target >= len(m.L.Slots) || list.Selected != target-1 {
		return nil
	}
	// Clicking the first cell of the bottom row can auto-scroll the viewport
	// until the list is already at the bottom.
	if target == len(m.L.Slots)-m.L.Columns && !list.Bottom {
		return nil
	}
	return &storageBadgeAnchor{frame: pre, list: list, target: target}
}

func (run *inventoryRun) storagePreClickReader(attempt int, focused bool) func(context.Context, platform.FrameRequest) (platform.Frame, error) {
	if run.inv.focusedStorageDetail && attempt == 0 && run.rangeProof.Verified && run.filterActive {
		m := storagePixelMatcher(run.inv.matcher())
		if m != nil && m.valid && !m.storageEvidence.Empty() && m.storageEvidence.In(run.lastFrame.Content) {
			if focused {
				if capture, ok := run.view.(platform.SparseRegionFramer); ok {
					return func(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
						return capture.FrameRegions(ctx, req, m.storageTiles)
					}
				}
			} else if capture, ok := run.view.(platform.RegionFramer); ok {
				return func(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
					return capture.FrameRegion(ctx, req, m.storageEvidence)
				}
			}
		}
	}
	return run.view.Frame
}

func (run *inventoryRun) canReuseAdmittedPreClick(seed *awaitOutcome, target, attempt int, focused bool, now time.Time) bool {
	if !run.inv.focusedStorageDetail || !focused || attempt != 0 || seed == nil ||
		run.lastScrollEvidence != "" || target%run.inv.Layout.Columns == 0 {
		return false
	}
	f := seed.frame
	if f.ID == 0 || f.ID != run.preClickAdmissionID || f != run.lastDetailFrame ||
		f.Reused || f.Geometry != run.geo || f.ID != run.newestFrameID ||
		f.ArrivedAt.IsZero() || !f.ArrivedAt.Equal(run.lastArrived) {
		return false
	}
	// Queue waits and scheduling can age the frame even if the ledger agrees.
	age := now.Sub(f.ArrivedAt)
	return age >= 0 && age <= 12*time.Millisecond
}

// Unchanged non-target badges can reuse their pre-click verdict. The badge
// window is at the same client coordinates even in a cropped capture.
func sameStorageBadgePixels(before, after *image.RGBA, r image.Rectangle) bool {
	if before == nil || after == nil || r.Empty() || !r.In(before.Bounds()) || !r.In(after.Bounds()) {
		return false
	}
	width := 4 * r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		a, b := before.PixOffset(r.Min.X, y), after.PixOffset(r.Min.X, y)
		if !bytes.Equal(before.Pix[a:a+width], after.Pix[b:b+width]) {
			return false
		}
	}
	return true
}

// Poll early through the transition. When enough frames agree, schedule the
// next capture to finish at the end of the stability window.
func focusedStorageDetailRequest(after, previous time.Time, native time.Duration, stableSince time.Time, span time.Duration, have, need int) platform.FrameRequest {
	if previous.IsZero() {
		return platform.FrameRequest{After: after}
	}
	earliest := previous.Add(activeStorageFocusTiming.pollStep)
	if !stableSince.IsZero() && have >= need-1 && span > 0 {
		next := previous.Add(activeStorageFocusTiming.confirmCap)
		boundary := stableSince.Add(span + 2*time.Millisecond)
		if boundary.Before(next) {
			next = boundary
		}
		earliest = next.Add(-native)
	}
	if earliest.After(after) {
		after = earliest
	}
	return platform.FrameRequest{After: after}
}
