package collect

import (
	"context"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
)

// openStorageClientTiers is the subset of referenceClientTiers opened for the
// Windows local drive-storage page. Non-1080p tiers run through the
// canonical-1080p session view (area-box downscale above 1080p) so every
// calibrated 1920x1080 anchor, badge mask, LDA classifier and avatar disc
// geometry operates on one reference canvas. 1280x720 remains closed after
// field testing showed OCR drops high-stroke disc-set characters (e.g. "谶")
// and card slot badges degrade below zero-misidentification thresholds. The
// legacy warehouse entry keeps its own openClientTiers whitelist (1920x1080
// only).
var openStorageClientTiers = [...]DisplayTier{
	{Name: "2560x1440", Client: image.Pt(2560, 1440)},
	{Name: "1920x1080", Client: image.Pt(1920, 1080)},
}

// OpenStorageClientTiers returns a copy of the opened Windows drive-storage
// display tiers.
func OpenStorageClientTiers() []DisplayTier {
	out := make([]DisplayTier, len(openStorageClientTiers))
	copy(out, openStorageClientTiers[:])
	return out
}

func openStorageTierNames() string {
	out := ""
	for i, tier := range openStorageClientTiers {
		if i > 0 {
			out += ", "
		}
		out += tier.Name
	}
	return out
}

func openStorageClientTier(client image.Point) (DisplayTier, error) {
	for _, tier := range openStorageClientTiers {
		if tier.Client == client {
			return tier, nil
		}
	}
	for _, tier := range referenceClientTiers {
		if tier.Client == client {
			return DisplayTier{}, fmt.Errorf(
				"collect: windows storage: display tier %s is not opened yet (open tiers: %s)",
				tier.Name, openStorageTierNames())
		}
	}
	return DisplayTier{}, fmt.Errorf(
		"collect: windows storage: client area %dx%d is not one of the 16:9 tiers (%s; open tiers: %s)",
		client.X, client.Y, tierNames(), openStorageTierNames())
}

// WindowsStorageDisplayPolicy builds the Windows local drive-storage page's
// precheck and readiness contract: all known 16:9 reference tiers, the opened
// drive-storage tiers, and occlusion probes derived from StorageLayout mapped
// to each opened tier's native client area.
func WindowsStorageDisplayPolicy() (platform.WindowDisplayPolicy, error) {
	var policy platform.WindowDisplayPolicy
	for _, tier := range ReferenceClientTiers() {
		policy.KnownTiers = append(policy.KnownTiers, platform.ClientTier{Name: tier.Name, Client: tier.Client})
	}
	policy.Probes = make(map[image.Point]platform.WindowProbes, len(openStorageClientTiers))
	layout := StorageLayout()
	for _, tier := range OpenStorageClientTiers() {
		probes, err := storageClientProbes(layout, tier.Client)
		if err != nil {
			return platform.WindowDisplayPolicy{}, fmt.Errorf("collect: storage display policy: %s: %w", tier.Name, err)
		}
		policy.OpenTiers = append(policy.OpenTiers, platform.ClientTier{Name: tier.Name, Client: tier.Client})
		policy.Probes[tier.Client] = probes
	}
	return policy, nil
}

func storageClientProbes(canonical Layout, native image.Point) (platform.WindowProbes, error) {
	w, h := native.X, native.Y
	if w <= 0 || h <= 0 {
		return platform.WindowProbes{}, fmt.Errorf("native client size %dx%d is invalid", w, h)
	}
	inside := image.Rectangle{Max: native}
	mapPt := func(p image.Point) image.Point {
		return scaleCanonicalPoint(p, canonical.Image, native)
	}
	cornerX := maxInt(1, w/80) // 24 at 1920
	cornerY := maxInt(1, h/45) // 24 at 1080
	viewX := maxInt(1, w/480)  // 4 at 1920
	viewY := maxInt(1, h/270)  // 4 at 1080
	barY := h - maxInt(1, h*52/1080)

	listMin := mapPt(canonical.ListViewport.Min)
	listMax := mapPt(image.Pt(canonical.ListViewport.Max.X-1, canonical.ListViewport.Max.Y-1))
	scrollX := canonical.ScrollTrack.Min.X + canonical.ScrollTrack.Dx()/2

	var probes []platform.ProbePoint
	add := func(name string, at image.Point) error {
		if !at.In(inside) {
			return fmt.Errorf("probe %q at %v is outside the %dx%d client", name, at, w, h)
		}
		probes = append(probes, platform.ProbePoint{Name: name, At: at})
		return nil
	}
	points := []struct {
		name string
		at   image.Point
	}{
		{"corner-top-left", image.Pt(cornerX, cornerY)},
		{"corner-top-right", image.Pt(w-1-cornerX, cornerY)},
		{"corner-bottom-left", image.Pt(cornerX, h-1-cornerY)},
		{"corner-bottom-right", image.Pt(w-1-cornerX, h-1-cornerY)},
		{"bottom-button-bar", image.Pt(w/2, barY)},
		{"scrollbar-top", mapPt(image.Pt(scrollX, canonical.ScrollTrack.Min.Y+1))},
		{"scrollbar-bottom", mapPt(image.Pt(scrollX, canonical.ScrollTrack.Max.Y-2))},
		{"detail-pane", mapPt(rectCenter(canonical.DetailLines[0].Rect))},
		{"filter-button", mapPt(canonical.FilterButton)},
		{"list-top-left", image.Pt(listMin.X+viewX, listMin.Y+viewY)},
		{"list-top-right", image.Pt(listMax.X-viewX, listMin.Y+viewY)},
		{"list-bottom-left", image.Pt(listMin.X+viewX, listMax.Y-viewY)},
		{"list-bottom-right", image.Pt(listMax.X-viewX, listMax.Y-viewY)},
	}
	for _, p := range points {
		if err := add(p.name, p.at); err != nil {
			return platform.WindowProbes{}, err
		}
	}
	topMargin := maxInt(1, h*24/1080)
	return platform.WindowProbes{
		Occlusion: probes,
		EdgeMargins: platform.EdgeMargins{
			Top: topMargin,
		},
	}, nil
}

// scaleCanonicalPoint maps a canonical-canvas pixel center onto the native
// client pixel grid. Caller must ensure p lies inside canonical.
func scaleCanonicalPoint(p, canonical, native image.Point) image.Point {
	x := int(math.Floor((float64(p.X) + 0.5) * float64(native.X) / float64(canonical.X)))
	y := int(math.Floor((float64(p.Y) + 0.5) * float64(native.Y) / float64(canonical.Y)))
	if x < 0 {
		x = 0
	} else if x >= native.X {
		x = native.X - 1
	}
	if y < 0 {
		y = 0
	} else if y >= native.Y {
		y = native.Y - 1
	}
	return image.Pt(x, y)
}

const (
	resampleWeightShift = 14
	resampleWeightScale = 1 << resampleWeightShift // 16384
	resampleInterShift  = 7                        // keeps 7 fractional bits between H and V passes
	resampleFinalShift  = resampleWeightShift*2 - resampleInterShift
	resampleFinalRound  = 1 << (resampleFinalShift - 1)
)

type resampleTap struct {
	start   int
	weights []int32
}

// canonicalResampler maps native client captures onto the canonical 1920x1080
// canvas using exact global 1D separable tap tables. Because taps depend only
// on global destination coordinates, resampling any sub-rectangle produces the
// exact same bytes as resampling the full frame and cropping to that rectangle.
type canonicalResampler struct {
	srcSize  image.Point
	dstSize  image.Point
	xTaps    []resampleTap
	yTaps    []resampleTap
	maxYTaps int
	fast4to3 bool
}

func newCanonicalResampler(srcSize, dstSize image.Point) *canonicalResampler {
	xTaps := buildAxisTaps(srcSize.X, dstSize.X)
	yTaps := buildAxisTaps(srcSize.Y, dstSize.Y)
	maxY := 1
	for _, t := range yTaps {
		if len(t.weights) > maxY {
			maxY = len(t.weights)
		}
	}
	fast4to3 := srcSize.X > dstSize.X && srcSize.Y > dstSize.Y &&
		srcSize.X*3 == dstSize.X*4 && srcSize.Y*3 == dstSize.Y*4
	return &canonicalResampler{
		srcSize:  srcSize,
		dstSize:  dstSize,
		xTaps:    xTaps,
		yTaps:    yTaps,
		maxYTaps: maxY,
		fast4to3: fast4to3,
	}
}

func buildAxisTaps(srcN, dstN int) []resampleTap {
	switch {
	case srcN == dstN:
		taps := make([]resampleTap, dstN)
		for i := range dstN {
			taps[i] = resampleTap{start: i, weights: []int32{resampleWeightScale}}
		}
		return taps
	case srcN > dstN:
		return buildAreaTaps(srcN, dstN)
	default:
		return buildCatmullRomTaps(srcN, dstN)
	}
}

// buildAreaTaps computes exact 1D box-area integration taps for downscaling.
// Each destination pixel d integrates over [d*srcN/dstN, (d+1)*srcN/dstN].
func buildAreaTaps(srcN, dstN int) []resampleTap {
	taps := make([]resampleTap, dstN)
	scale := float64(srcN) / float64(dstN)
	for d := range dstN {
		startF := float64(d) * scale
		endF := float64(d+1) * scale
		first := int(math.Floor(startF))
		last := int(math.Ceil(endF)) - 1
		if first < 0 {
			first = 0
		}
		if last >= srcN {
			last = srcN - 1
		}
		if last < first {
			last = first
		}
		raw := make([]float64, last-first+1)
		for s := first; s <= last; s++ {
			lo := math.Max(startF, float64(s))
			hi := math.Min(endF, float64(s+1))
			if hi > lo {
				raw[s-first] = hi - lo
			}
		}
		taps[d] = finalizeTap(first, raw)
	}
	return taps
}

// buildCatmullRomTaps computes separable Catmull-Rom (Keys cubic a=-0.5) taps
// for upscaling, with center-aligned sampling and clamped border weights.
func buildCatmullRomTaps(srcN, dstN int) []resampleTap {
	taps := make([]resampleTap, dstN)
	scale := float64(srcN) / float64(dstN)
	for d := range dstN {
		pos := (float64(d)+0.5)*scale - 0.5
		base := int(math.Floor(pos))
		t := pos - float64(base)
		t2 := t * t
		t3 := t2 * t
		coeff := [4]float64{
			-0.5*t + t2 - 0.5*t3,
			1.0 - 2.5*t2 + 1.5*t3,
			0.5*t + 2.0*t2 - 1.5*t3,
			-0.5*t2 + 0.5*t3,
		}
		minS := srcN - 1
		maxS := 0
		var indices [4]int
		for k := range 4 {
			s := base - 1 + k
			if s < 0 {
				s = 0
			} else if s >= srcN {
				s = srcN - 1
			}
			indices[k] = s
			if s < minS {
				minS = s
			}
			if s > maxS {
				maxS = s
			}
		}
		raw := make([]float64, maxS-minS+1)
		for k := range 4 {
			raw[indices[k]-minS] += coeff[k]
		}
		taps[d] = finalizeTap(minS, raw)
	}
	return taps
}

// finalizeTap normalizes floating-point weights to sum exactly to
// resampleWeightScale and trims leading/trailing zero-weight entries.
func finalizeTap(start int, raw []float64) resampleTap {
	sum := 0.0
	for _, w := range raw {
		sum += w
	}
	if sum == 0 {
		return resampleTap{start: start, weights: []int32{resampleWeightScale}}
	}
	weights := make([]int32, len(raw))
	intSum := int32(0)
	bestIdx := 0
	bestAbs := -1.0
	for i, w := range raw {
		norm := w / sum
		if math.Abs(norm) > bestAbs {
			bestAbs = math.Abs(norm)
			bestIdx = i
		}
		q := int32(math.Round(norm * resampleWeightScale))
		weights[i] = q
		intSum += q
	}
	weights[bestIdx] += resampleWeightScale - intSum

	lo := 0
	for lo < len(weights)-1 && weights[lo] == 0 {
		lo++
	}
	hi := len(weights)
	for hi > lo+1 && weights[hi-1] == 0 {
		hi--
	}
	trimmed := make([]int32, hi-lo)
	copy(trimmed, weights[lo:hi])
	return resampleTap{start: start + lo, weights: trimmed}
}

// supportRect returns the exact native source rectangle required to resample
// dstRect onto the canonical canvas.
func (r *canonicalResampler) supportRect(dstRect image.Rectangle) image.Rectangle {
	minX, maxX := r.srcSize.X, 0
	for x := dstRect.Min.X; x < dstRect.Max.X; x++ {
		t := r.xTaps[x]
		if t.start < minX {
			minX = t.start
		}
		if end := t.start + len(t.weights); end > maxX {
			maxX = end
		}
	}
	minY, maxY := r.srcSize.Y, 0
	for y := dstRect.Min.Y; y < dstRect.Max.Y; y++ {
		t := r.yTaps[y]
		if t.start < minY {
			minY = t.start
		}
		if end := t.start + len(t.weights); end > maxY {
			maxY = end
		}
	}
	return image.Rect(minX, minY, maxX, maxY)
}

// resampleRect resamples pixels needed for dstRect from src into dst. Caller
// guarantees dstRect is non-empty, inside dst.Bounds(), inside r.dstSize, and
// supportRect(dstRect) is inside src.Bounds().
func (r *canonicalResampler) resampleRect(src, dst *image.RGBA, dstRect image.Rectangle) {
	if r.fast4to3 {
		resampleRect4to3(src, dst, dstRect)
		return
	}
	r.resampleRectGeneric(src, dst, dstRect)
}

// resampleRects resamples a slice of destination rectangles from src into dst.
// For the 4:3 fast path on sparse tiles (such as storageTiles, where
// ListViewport is large and the right-side detail tiles are small), small tiles
// that do not overlap any large tile run concurrently in the same worker batch
// as the large tile's horizontal strips so right-side resampling overlaps with
// ListViewport without any concurrent writes to shared pixels.
func (r *canonicalResampler) resampleRects(src, dst *image.RGBA, rects []image.Rectangle) {
	if len(rects) == 0 {
		return
	}
	if !r.fast4to3 || len(rects) == 1 {
		for _, rect := range rects {
			r.resampleRect(src, dst, rect)
		}
		return
	}
	resampleRects4to3(src, dst, rects)
}

func rectsOverlapAny(r image.Rectangle, others []image.Rectangle) bool {
	for _, o := range others {
		if r.Overlaps(o) {
			return true
		}
	}
	return false
}

func resampleRects4to3(src, dst *image.RGBA, rects []image.Rectangle) {
	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}
	if workers <= 1 {
		for _, rect := range rects {
			resampleStrip4to3(src, dst, rect.Min.X, rect.Max.X, rect.Min.Y, rect.Max.Y)
		}
		return
	}
	var large, small, overlapSmall []image.Rectangle
	for _, rect := range rects {
		w, h := rect.Dx(), rect.Dy()
		if w*h >= 49152 && h >= 64 {
			large = append(large, rect)
		} else {
			small = append(small, rect)
		}
	}
	if len(large) == 0 {
		for _, rect := range small {
			resampleStrip4to3(src, dst, rect.Min.X, rect.Max.X, rect.Min.Y, rect.Max.Y)
		}
		return
	}
	// Separate any small tile that overlaps a large tile (e.g. SortLabel's
	// 35x17 corner with ListViewport) so parallel workers never write the same
	// destination bytes concurrently.
	disjointSmall := small[:0]
	for _, rect := range small {
		if rectsOverlapAny(rect, large) {
			overlapSmall = append(overlapSmall, rect)
		} else {
			disjointSmall = append(disjointSmall, rect)
		}
	}
	if len(disjointSmall) == 0 {
		for _, rect := range large {
			resampleRect4to3(src, dst, rect)
		}
		for _, rect := range overlapSmall {
			resampleStrip4to3(src, dst, rect.Min.X, rect.Max.X, rect.Min.Y, rect.Max.Y)
		}
		return
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, rect := range disjointSmall {
			resampleStrip4to3(src, dst, rect.Min.X, rect.Max.X, rect.Min.Y, rect.Max.Y)
		}
	}()
	stripWorkers := workers - 1
	if stripWorkers < 1 {
		stripWorkers = 1
	}
	for _, rect := range large {
		resampleRect4to3WithWorkers(src, dst, rect, stripWorkers)
	}
	wg.Wait()
	for _, rect := range overlapSmall {
		resampleStrip4to3(src, dst, rect.Min.X, rect.Max.X, rect.Min.Y, rect.Max.Y)
	}
}

func (r *canonicalResampler) resampleRectGeneric(src, dst *image.RGBA, dstRect image.Rectangle) {
	w := dstRect.Dx()
	cacheRows := r.maxYTaps
	rowStride := w * 4
	cache := make([]int32, cacheRows*rowStride)
	cachedY := make([]int, cacheRows)
	for i := range cachedY {
		cachedY[i] = -1
	}

	xTaps := r.xTaps[dstRect.Min.X:dstRect.Max.X]
	srcMinX := src.Rect.Min.X
	srcMinY := src.Rect.Min.Y
	srcStride := src.Stride
	srcPix := src.Pix

	filterRow := func(srcY int, out []int32) {
		rowOff := (srcY - srcMinY) * srcStride
		for dx, xt := range xTaps {
			var rAcc, gAcc, bAcc, aAcc int32
			off := rowOff + (xt.start-srcMinX)*4
			for _, wt := range xt.weights {
				rAcc += int32(srcPix[off]) * wt
				gAcc += int32(srcPix[off+1]) * wt
				bAcc += int32(srcPix[off+2]) * wt
				aAcc += int32(srcPix[off+3]) * wt
				off += 4
			}
			o := dx * 4
			out[o] = (rAcc + (1 << (resampleInterShift - 1))) >> resampleInterShift
			out[o+1] = (gAcc + (1 << (resampleInterShift - 1))) >> resampleInterShift
			out[o+2] = (bAcc + (1 << (resampleInterShift - 1))) >> resampleInterShift
			out[o+3] = (aAcc + (1 << (resampleInterShift - 1))) >> resampleInterShift
		}
	}

	for dy := dstRect.Min.Y; dy < dstRect.Max.Y; dy++ {
		yt := r.yTaps[dy]
		for k := range len(yt.weights) {
			sy := yt.start + k
			slot := sy % cacheRows
			if cachedY[slot] != sy {
				filterRow(sy, cache[slot*rowStride:(slot+1)*rowStride])
				cachedY[slot] = sy
			}
		}

		dstOff := dst.PixOffset(dstRect.Min.X, dy)
		for dx := range w {
			var rAcc, gAcc, bAcc, aAcc int32
			o := dx * 4
			for k, wy := range yt.weights {
				slot := (yt.start + k) % cacheRows
				base := slot*rowStride + o
				rAcc += cache[base] * wy
				gAcc += cache[base+1] * wy
				bAcc += cache[base+2] * wy
				aAcc += cache[base+3] * wy
			}
			dst.Pix[dstOff] = clampUint8((rAcc + resampleFinalRound) >> resampleFinalShift)
			dst.Pix[dstOff+1] = clampUint8((gAcc + resampleFinalRound) >> resampleFinalShift)
			dst.Pix[dstOff+2] = clampUint8((bAcc + resampleFinalRound) >> resampleFinalShift)
			dst.Pix[dstOff+3] = clampUint8((aAcc + resampleFinalRound) >> resampleFinalShift)
			dstOff += 4
		}
	}
}

func clampUint8(v int32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

var resample4to3BufPool = sync.Pool{
	New: func() any {
		return new([]uint16)
	},
}

func acquire4to3RowBufs(rowElems int) (*[]uint16, []uint16, []uint16) {
	need := rowElems * 2
	holder := resample4to3BufPool.Get().(*[]uint16)
	buf := *holder
	if cap(buf) < need {
		buf = make([]uint16, need)
		*holder = buf
	} else {
		buf = buf[:need]
	}
	return holder, buf[:rowElems:rowElems], buf[rowElems:need:need]
}

// resampleRect4to3 is a bit-exact fast path for exact 4:3 box-area downscaling
// (e.g. 2560x1440 -> 1920x1080). For every 4 source pixels -> 3 destination
// pixels, the normalized box-area weights are exactly [3/4,1/4], [1/2,1/2],
// [1/4,3/4], which matches resampleRectGeneric bit-for-bit across all 256^4
// RGBA inputs while eliminating tap lookups, allocations, and single-core bottlenecks.
func resampleRect4to3(src, dst *image.RGBA, dstRect image.Rectangle) {
	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}
	resampleRect4to3WithWorkers(src, dst, dstRect, workers)
}

func resampleRect4to3WithWorkers(src, dst *image.RGBA, dstRect image.Rectangle, workers int) {
	w := dstRect.Dx()
	h := dstRect.Dy()
	if maxByRows := h / 32; workers > maxByRows {
		workers = maxByRows
	}
	if workers <= 1 || w*h < 49152 || h < 64 {
		resampleStrip4to3(src, dst, dstRect.Min.X, dstRect.Max.X, dstRect.Min.Y, dstRect.Max.Y)
		return
	}

	// Align interior strip cuts to multiples of 3 output rows so adjacent
	// workers never share or recompute boundary source rows.
	step := ((h + workers - 1) / workers)
	if rem := step % 3; rem != 0 {
		step += 3 - rem
	}
	if step < 3 {
		step = 3
	}

	yMin, yMax := dstRect.Min.Y, dstRect.Max.Y
	var wg sync.WaitGroup
	firstEnd := yMin + step
	if firstEnd < yMax {
		if rem := firstEnd % 3; rem != 0 {
			firstEnd += 3 - rem
		}
	}
	if firstEnd >= yMax {
		resampleStrip4to3(src, dst, dstRect.Min.X, dstRect.Max.X, yMin, yMax)
		return
	}
	for y0 := firstEnd; y0 < yMax; y0 += step {
		y1 := y0 + step
		if y1 > yMax {
			y1 = yMax
		}
		wg.Add(1)
		go func(startY, endY int) {
			defer wg.Done()
			resampleStrip4to3(src, dst, dstRect.Min.X, dstRect.Max.X, startY, endY)
		}(y0, y1)
	}
	resampleStrip4to3(src, dst, dstRect.Min.X, dstRect.Max.X, yMin, firstEnd)
	wg.Wait()
}

func resampleStrip4to3(src, dst *image.RGBA, xMin, xMax, yMin, yMax int) {
	w := xMax - xMin
	rowElems := w * 4
	holder, b0, b1 := acquire4to3RowBufs(rowElems)
	defer resample4to3BufPool.Put(holder)

	srcMinX := src.Rect.Min.X
	srcMinY := src.Rect.Min.Y
	srcStride := src.Stride
	srcPix := src.Pix
	dstMinX := dst.Rect.Min.X
	dstMinY := dst.Rect.Min.Y
	dstStride := dst.Stride
	dstPix := dst.Pix

	dy := yMin
	// Handle leading unaligned output rows (yMin % 3 != 0).
	if rem := dy % 3; rem != 0 {
		groupY := (dy / 3) * 4
		if rem == 1 {
			sy1 := groupY + 1
			sy2 := groupY + 2
			filterRow4to3(srcPix[(sy1-srcMinY)*srcStride:], srcMinX, xMin, xMax, b0)
			filterRow4to3(srcPix[(sy2-srcMinY)*srcStride:], srcMinX, xMin, xMax, b1)
			dstOff := (dy-dstMinY)*dstStride + (xMin-dstMinX)*4
			blendRow4to3Phase1(b0, b1, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])
			dy++
			if dy < yMax {
				sy3 := groupY + 3
				filterRow4to3(srcPix[(sy3-srcMinY)*srcStride:], srcMinX, xMin, xMax, b0)
				dstOff += dstStride
				blendRow4to3Phase2(b1, b0, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])
				dy++
			}
		} else { // rem == 2
			sy2 := groupY + 2
			sy3 := groupY + 3
			filterRow4to3(srcPix[(sy2-srcMinY)*srcStride:], srcMinX, xMin, xMax, b0)
			filterRow4to3(srcPix[(sy3-srcMinY)*srcStride:], srcMinX, xMin, xMax, b1)
			dstOff := (dy-dstMinY)*dstStride + (xMin-dstMinX)*4
			blendRow4to3Phase2(b0, b1, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])
			dy++
		}
	}

	// Main aligned 4-source-row -> 3-destination-row loop using only 2 L1-hot row buffers.
	for ; dy+3 <= yMax; dy += 3 {
		sy := (dy / 3) * 4
		sOff := (sy - srcMinY) * srcStride
		dstOff := (dy-dstMinY)*dstStride + (xMin-dstMinX)*4

		filterRow4to3(srcPix[sOff:], srcMinX, xMin, xMax, b0)
		filterRow4to3(srcPix[sOff+srcStride:], srcMinX, xMin, xMax, b1)
		blendRow4to3Phase0(b0, b1, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])

		filterRow4to3(srcPix[sOff+srcStride*2:], srcMinX, xMin, xMax, b0)
		dstOff += dstStride
		blendRow4to3Phase1(b1, b0, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])

		filterRow4to3(srcPix[sOff+srcStride*3:], srcMinX, xMin, xMax, b1)
		dstOff += dstStride
		blendRow4to3Phase2(b0, b1, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])
	}

	// Handle trailing 1 or 2 output rows (dy % 3 == 0 guaranteed here).
	if dy < yMax {
		sy := (dy / 3) * 4
		sOff := (sy - srcMinY) * srcStride
		dstOff := (dy-dstMinY)*dstStride + (xMin-dstMinX)*4

		filterRow4to3(srcPix[sOff:], srcMinX, xMin, xMax, b0)
		filterRow4to3(srcPix[sOff+srcStride:], srcMinX, xMin, xMax, b1)
		blendRow4to3Phase0(b0, b1, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])
		dy++
		if dy < yMax {
			filterRow4to3(srcPix[sOff+srcStride*2:], srcMinX, xMin, xMax, b0)
			dstOff += dstStride
			blendRow4to3Phase1(b1, b0, dstPix[dstOff:dstOff+rowElems:dstOff+rowElems])
		}
	}
}

func filterRow4to3(srcRow []byte, srcMinX, xMin, xMax int, out []uint16) {
	dx := xMin
	doff := 0

	// Leading unaligned pixels (xMin % 3 != 0).
	if rem := dx % 3; rem != 0 {
		groupX := (dx / 3) * 4
		if rem == 1 {
			soff := (groupX + 1 - srcMinX) * 4
			s := srcRow[soff : soff+8 : soff+8]
			d := out[doff : doff+4 : doff+4]
			d[0] = (uint16(s[0]) + uint16(s[4])) << 1
			d[1] = (uint16(s[1]) + uint16(s[5])) << 1
			d[2] = (uint16(s[2]) + uint16(s[6])) << 1
			d[3] = (uint16(s[3]) + uint16(s[7])) << 1
			dx++
			doff += 4
			if dx < xMax {
				soff += 4
				s = srcRow[soff : soff+8 : soff+8]
				d = out[doff : doff+4 : doff+4]
				d[0] = uint16(s[0]) + uint16(s[4])*3
				d[1] = uint16(s[1]) + uint16(s[5])*3
				d[2] = uint16(s[2]) + uint16(s[6])*3
				d[3] = uint16(s[3]) + uint16(s[7])*3
				dx++
				doff += 4
			}
		} else { // rem == 2
			soff := (groupX + 2 - srcMinX) * 4
			s := srcRow[soff : soff+8 : soff+8]
			d := out[doff : doff+4 : doff+4]
			d[0] = uint16(s[0]) + uint16(s[4])*3
			d[1] = uint16(s[1]) + uint16(s[5])*3
			d[2] = uint16(s[2]) + uint16(s[6])*3
			d[3] = uint16(s[3]) + uint16(s[7])*3
			dx++
			doff += 4
		}
	}

	// Main aligned 4-source-pixel -> 3-destination-pixel unrolled loop.
	soff := ((dx/3)*4 - srcMinX) * 4
	for ; dx+3 <= xMax; dx += 3 {
		s := srcRow[soff : soff+16 : soff+16]
		d := out[doff : doff+12 : doff+12]
		d[0] = uint16(s[0])*3 + uint16(s[4])
		d[1] = uint16(s[1])*3 + uint16(s[5])
		d[2] = uint16(s[2])*3 + uint16(s[6])
		d[3] = uint16(s[3])*3 + uint16(s[7])

		d[4] = (uint16(s[4]) + uint16(s[8])) << 1
		d[5] = (uint16(s[5]) + uint16(s[9])) << 1
		d[6] = (uint16(s[6]) + uint16(s[10])) << 1
		d[7] = (uint16(s[7]) + uint16(s[11])) << 1

		d[8] = uint16(s[8]) + uint16(s[12])*3
		d[9] = uint16(s[9]) + uint16(s[13])*3
		d[10] = uint16(s[10]) + uint16(s[14])*3
		d[11] = uint16(s[11]) + uint16(s[15])*3

		soff += 16
		doff += 12
	}

	// Trailing 1 or 2 pixels (dx % 3 == 0 guaranteed here).
	if dx < xMax {
		s := srcRow[soff : soff+8 : soff+8]
		d := out[doff : doff+4 : doff+4]
		d[0] = uint16(s[0])*3 + uint16(s[4])
		d[1] = uint16(s[1])*3 + uint16(s[5])
		d[2] = uint16(s[2])*3 + uint16(s[6])
		d[3] = uint16(s[3])*3 + uint16(s[7])
		dx++
		doff += 4
		if dx < xMax {
			soff += 4
			s = srcRow[soff : soff+8 : soff+8]
			d = out[doff : doff+4 : doff+4]
			d[0] = (uint16(s[0]) + uint16(s[4])) << 1
			d[1] = (uint16(s[1]) + uint16(s[5])) << 1
			d[2] = (uint16(s[2]) + uint16(s[6])) << 1
			d[3] = (uint16(s[3]) + uint16(s[7])) << 1
		}
	}
}

func blendRow4to3Phase0(r0, r1 []uint16, dst []byte) {
	for i := 0; i < len(dst); i += 4 {
		a := r0[i : i+4 : i+4]
		b := r1[i : i+4 : i+4]
		d := dst[i : i+4 : i+4]
		d[0] = uint8((uint32(a[0])*3 + uint32(b[0]) + 8) >> 4)
		d[1] = uint8((uint32(a[1])*3 + uint32(b[1]) + 8) >> 4)
		d[2] = uint8((uint32(a[2])*3 + uint32(b[2]) + 8) >> 4)
		d[3] = uint8((uint32(a[3])*3 + uint32(b[3]) + 8) >> 4)
	}
}

func blendRow4to3Phase1(r0, r1 []uint16, dst []byte) {
	for i := 0; i < len(dst); i += 4 {
		a := r0[i : i+4 : i+4]
		b := r1[i : i+4 : i+4]
		d := dst[i : i+4 : i+4]
		d[0] = uint8((uint32(a[0]) + uint32(b[0]) + 4) >> 3)
		d[1] = uint8((uint32(a[1]) + uint32(b[1]) + 4) >> 3)
		d[2] = uint8((uint32(a[2]) + uint32(b[2]) + 4) >> 3)
		d[3] = uint8((uint32(a[3]) + uint32(b[3]) + 4) >> 3)
	}
}

func blendRow4to3Phase2(r0, r1 []uint16, dst []byte) {
	for i := 0; i < len(dst); i += 4 {
		a := r0[i : i+4 : i+4]
		b := r1[i : i+4 : i+4]
		d := dst[i : i+4 : i+4]
		d[0] = uint8((uint32(a[0]) + uint32(b[0])*3 + 8) >> 4)
		d[1] = uint8((uint32(a[1]) + uint32(b[1])*3 + 8) >> 4)
		d[2] = uint8((uint32(a[2]) + uint32(b[2])*3 + 8) >> 4)
		d[3] = uint8((uint32(a[3]) + uint32(b[3])*3 + 8) >> 4)
	}
}

// wrapCanonicalSession adapts a native-resolution platform session onto the
// canonical 1920x1080 canvas when native != canonical. At native == canonical
// (or when native is unset) it returns sess unchanged with zero overhead.
// Optional RegionFramer and SparseRegionFramer capabilities are preserved
// strictly: the returned view implements an optional interface if and only if
// sess does.
func wrapCanonicalSession(sess platform.Session, native, canonical image.Point) SessionView {
	if sess == nil || native.X <= 0 || native.Y <= 0 || canonical.X <= 0 || canonical.Y <= 0 || native == canonical {
		return sess
	}
	base := &canonicalSessionView{
		inner:     sess,
		native:    native,
		canonical: canonical,
		resampler: newCanonicalResampler(native, canonical),
	}
	if base.remembersNative() {
		base.initNativeLineRegions()
	}
	rf, hasRegion := sess.(platform.RegionFramer)
	srf, hasSparse := sess.(platform.SparseRegionFramer)
	switch {
	case hasRegion && hasSparse:
		return &canonicalSparseRegionSessionView{canonicalSessionView: base, rf: rf, srf: srf}
	case hasRegion:
		return &canonicalRegionSessionView{canonicalSessionView: base, rf: rf}
	case hasSparse:
		return &canonicalSparseSessionView{canonicalSessionView: base, srf: srf}
	default:
		return base
	}
}

const nativeSnapshotCapacity = 4

type nativeLineProvider interface {
	nativeLinesFor(frameID uint64, canonical []LineRegion) (*image.RGBA, image.Rectangle, []LineRegion, bool)
}

type nativeLineSnapshot struct {
	id      uint64
	content image.Rectangle
	img     *image.RGBA
	covered []image.Rectangle
}

func (s *nativeLineSnapshot) coversRegion(r image.Rectangle) bool {
	if s.img == nil || r.Empty() || !r.In(s.img.Bounds()) {
		return false
	}
	for _, c := range s.covered {
		if r.In(c) {
			return true
		}
	}
	return false
}

type canonicalSessionView struct {
	inner     SessionView
	native    image.Point
	canonical image.Point
	resampler *canonicalResampler

	nativeLineRects  []image.Rectangle
	nativeLineBounds image.Rectangle

	scratchMu     sync.Mutex
	nativeScratch []byte

	mu          sync.Mutex
	nativeRing  [nativeSnapshotCapacity]nativeLineSnapshot
	nativeIndex int
}

func (v *canonicalSessionView) remembersNative() bool {
	return v.native.X > v.canonical.X && v.native.Y > v.canonical.Y
}

func (v *canonicalSessionView) initNativeLineRegions() {
	layout := StorageLayout()
	rects := make([]image.Rectangle, 0, len(layout.DetailLines))
	var bounds image.Rectangle
	for _, line := range layout.DetailLines {
		r := scaleCanonicalRect(line.Rect, v.canonical, v.native)
		if r.Empty() {
			continue
		}
		rects = append(rects, r)
		bounds = bounds.Union(r)
	}
	v.nativeLineRects = rects
	v.nativeLineBounds = bounds
}

// rememberNative copies only the compact native OCR detail-line bands (~510 KB
// at 2K) into a reused ring slot so the 10.5-14.7 MB native frame is never
// pinned in memory and caller scratch buffers can be safely reused.
func (v *canonicalSessionView) rememberNative(f platform.Frame) {
	if !v.remembersNative() || f.ID == 0 || f.Image == nil || v.nativeLineBounds.Empty() {
		return
	}
	wantNative := image.Rectangle{Max: v.native}
	if f.Content != wantNative {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.nativeRing {
		if v.nativeRing[i].id == f.ID {
			return
		}
	}
	slot := &v.nativeRing[v.nativeIndex]
	slot.covered = slot.covered[:0]
	for _, r := range v.nativeLineRects {
		if f.CoversRegion(r) {
			slot.covered = append(slot.covered, r)
		}
	}
	if len(slot.covered) == 0 {
		return
	}
	if slot.img == nil || slot.img.Bounds() != v.nativeLineBounds {
		slot.img = image.NewRGBA(v.nativeLineBounds)
	}
	for _, r := range slot.covered {
		copyRGBARect(slot.img, f.Image, r)
	}
	slot.id = f.ID
	slot.content = f.Content
	v.nativeIndex = (v.nativeIndex + 1) % len(v.nativeRing)
}

func copyRGBARect(dst, src *image.RGBA, r image.Rectangle) {
	rowBytes := r.Dx() * 4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		dOff := dst.PixOffset(r.Min.X, y)
		sOff := src.PixOffset(r.Min.X, y)
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
}

func (v *canonicalSessionView) nativeLinesFor(frameID uint64, canonical []LineRegion) (*image.RGBA, image.Rectangle, []LineRegion, bool) {
	if !v.remembersNative() || frameID == 0 || len(canonical) == 0 {
		return nil, image.Rectangle{}, nil, false
	}
	v.mu.Lock()
	var snap nativeLineSnapshot
	for i := range v.nativeRing {
		if v.nativeRing[i].id == frameID {
			snap = v.nativeRing[i]
			break
		}
	}
	v.mu.Unlock()
	if snap.img == nil {
		return nil, image.Rectangle{}, nil, false
	}
	nativeContent := image.Rectangle{Max: v.native}
	if snap.content != nativeContent {
		return nil, image.Rectangle{}, nil, false
	}
	// Drive-storage LineName spans x=1405..1835 so PixelMatcher's
	// DetailPopulatedInk check stays untouched, while the right half (x>1645)
	// holds background italic watermark and disc cover art that distract OCR on
	// native 2K crops. Aligning native OCR LineName's right edge to 1645 (matching
	// LineLevel -> 320x44 at 2K) keeps 42 px past the longest 6-char set title.
	const storageNativeLineNameMinX = 1405
	const storageNativeLineNameMaxX = 1645

	scaled := make([]LineRegion, len(canonical))
	for i, line := range canonical {
		rect := line.Rect
		if line.Role == LineName && rect.Min.X == storageNativeLineNameMinX && rect.Max.X > storageNativeLineNameMaxX {
			rect.Max.X = storageNativeLineNameMaxX
		}
		r := scaleCanonicalRect(rect, v.canonical, v.native)
		if r.Empty() || !snap.coversRegion(r) {
			return nil, image.Rectangle{}, nil, false
		}
		scaled[i] = LineRegion{Role: line.Role, Rect: r}
	}
	return snap.img, nativeContent, scaled, true
}

func scaleCanonicalRect(r image.Rectangle, canonical, native image.Point) image.Rectangle {
	if r.Empty() || canonical.X <= 0 || canonical.Y <= 0 || native.X <= 0 || native.Y <= 0 {
		return image.Rectangle{}
	}
	minX := int(math.Round(float64(r.Min.X) * float64(native.X) / float64(canonical.X)))
	minY := int(math.Round(float64(r.Min.Y) * float64(native.Y) / float64(canonical.Y)))
	maxX := int(math.Round(float64(r.Max.X) * float64(native.X) / float64(canonical.X)))
	maxY := int(math.Round(float64(r.Max.Y) * float64(native.Y) / float64(canonical.Y)))
	return image.Rect(minX, minY, maxX, maxY).Intersect(image.Rectangle{Max: native})
}

func (v *canonicalSessionView) Observe() (platform.Observation, error) {
	return v.inner.Observe()
}

func (v *canonicalSessionView) Frame(ctx context.Context, req platform.FrameRequest) (platform.Frame, error) {
	f, err := v.inner.Frame(ctx, req)
	if err != nil {
		return f, err
	}
	wantNative := image.Rectangle{Max: v.native}
	// Never pass an unexpected resolution, nil, or cropped frame through
	// un-resampled: during Precheck a 1920x1080 frame would otherwise match the
	// canonical layout on a 2560x1440 profile, and during Collect it would leak
	// non-canonical pixels into the matcher.
	if f.Image == nil || f.Image.Bounds() != wantNative || f.Content != wantNative || f.Coverage != nil {
		var imgSize image.Point
		if f.Image != nil {
			imgSize = f.Image.Bounds().Size()
		}
		return platform.Frame{}, platform.NewFaultWithParams(
			platform.CodeFrameConfigMismatch,
			fmt.Sprintf("collect: canonical session: frame (image %v, content %v) does not match native %s",
				boundsOrNil(f.Image), f.Content, pointString(v.native)),
			map[string]string{
				"client":          "windowsLocal",
				"allowed":         openStorageTierNames(),
				"image":           pointString(imgSize),
				"content":         rectString(f.Content),
				"expectedImage":   pointString(v.native),
				"expectedContent": rectString(wantNative),
			},
		)
	}
	v.rememberNative(f)
	canonicalRect := image.Rectangle{Max: v.canonical}
	dst := image.NewRGBA(canonicalRect)
	v.resampler.resampleRect(f.Image, dst, canonicalRect)
	f.Image = dst
	f.Content = canonicalRect
	return f, nil
}

func (v *canonicalSessionView) Dispatch(op platform.InputOp) platform.InputResult {
	canonicalRect := image.Rectangle{Max: v.canonical}
	denyPoint := func(label string, p image.Point) platform.InputResult {
		now := time.Now()
		return platform.InputResult{
			Status: platform.InputNotDispatched,
			Denial: platform.NewFault(platform.CodeInvalidOperation, fmt.Sprintf(
				"collect: canonical session: %s point %v is outside canonical canvas %s",
				label, p, pointString(v.canonical))),
			StartedAt:  now,
			FinishedAt: now,
		}
	}
	switch op.Kind {
	case platform.InputClick, platform.InputScroll:
		if !op.At.In(canonicalRect) {
			return denyPoint("input", op.At)
		}
		op.At = scaleCanonicalPoint(op.At, v.canonical, v.native)
	case platform.InputDrag:
		if !op.At.In(canonicalRect) {
			return denyPoint("drag start", op.At)
		}
		if !op.To.In(canonicalRect) {
			return denyPoint("drag end", op.To)
		}
		op.At = scaleCanonicalPoint(op.At, v.canonical, v.native)
		op.To = scaleCanonicalPoint(op.To, v.canonical, v.native)
	}
	return v.inner.Dispatch(op)
}

func (v *canonicalSessionView) frameRegion(ctx context.Context, rf platform.RegionFramer, req platform.FrameRequest, region image.Rectangle) (platform.Frame, error) {
	canonicalRect := image.Rectangle{Max: v.canonical}
	if region.Empty() || !region.In(canonicalRect) {
		return platform.Frame{}, platform.NewFault(platform.CodeGeometryInvalid,
			fmt.Sprintf("collect: canonical session: capture region %v is empty or outside %s", region, pointString(v.canonical)))
	}
	nativeRegion := v.resampler.supportRect(region)
	f, err := rf.FrameRegion(ctx, req, nativeRegion)
	if err != nil {
		return f, err
	}
	wantNative := image.Rectangle{Max: v.native}
	if f.Content != wantNative || !f.CoversRegion(nativeRegion) {
		return platform.Frame{}, platform.NewFault(platform.CodeFrameConfigMismatch,
			fmt.Sprintf("collect: canonical session: regional frame (content %v) does not cover native support %v", f.Content, nativeRegion))
	}
	v.rememberNative(f)
	dst := image.NewRGBA(region)
	v.resampler.resampleRect(f.Image, dst, region)
	f.Image = dst
	f.Content = canonicalRect
	f.Coverage = nil
	return f, nil
}

func (v *canonicalSessionView) frameRegions(ctx context.Context, srf platform.SparseRegionFramer, req platform.FrameRequest, regions []image.Rectangle) (platform.Frame, error) {
	canonicalRect := image.Rectangle{Max: v.canonical}
	if len(regions) == 0 {
		return platform.Frame{}, platform.NewFault(platform.CodeGeometryInvalid,
			"collect: canonical session: regional capture requires at least one region")
	}
	nativeRegions := make([]image.Rectangle, len(regions))
	var canonicalBounds image.Rectangle
	for i, r := range regions {
		if r.Empty() || !r.In(canonicalRect) {
			return platform.Frame{}, platform.NewFault(platform.CodeGeometryInvalid,
				fmt.Sprintf("collect: canonical session: capture region %v is empty or outside %s", r, pointString(v.canonical)))
		}
		nativeRegions[i] = v.resampler.supportRect(r)
		canonicalBounds = canonicalBounds.Union(r)
	}
	if bsrf, ok := srf.(platform.BufferedSparseRegionFramer); ok {
		v.scratchMu.Lock()
		defer v.scratchMu.Unlock()
		var f platform.Frame
		var err error
		f, v.nativeScratch, err = bsrf.FrameRegionsInto(ctx, req, nativeRegions, v.nativeScratch)
		if err != nil {
			return f, err
		}
		return v.finishSparseFrame(f, nativeRegions, regions, canonicalBounds, canonicalRect)
	}
	f, err := srf.FrameRegions(ctx, req, nativeRegions)
	if err != nil {
		return f, err
	}
	return v.finishSparseFrame(f, nativeRegions, regions, canonicalBounds, canonicalRect)
}

func (v *canonicalSessionView) finishSparseFrame(f platform.Frame, nativeRegions, regions []image.Rectangle, canonicalBounds, canonicalRect image.Rectangle) (platform.Frame, error) {
	wantNative := image.Rectangle{Max: v.native}
	if f.Content != wantNative {
		return platform.Frame{}, platform.NewFault(platform.CodeFrameConfigMismatch,
			fmt.Sprintf("collect: canonical session: sparse frame content %v does not match native %v", f.Content, wantNative))
	}
	for _, nr := range nativeRegions {
		if !f.CoversRegion(nr) {
			return platform.Frame{}, platform.NewFault(platform.CodeFrameConfigMismatch,
				fmt.Sprintf("collect: canonical session: sparse frame does not cover native support %v", nr))
		}
	}
	v.rememberNative(f)
	dst := image.NewRGBA(canonicalBounds)
	v.resampler.resampleRects(f.Image, dst, regions)
	f.Image = dst
	f.Content = canonicalRect
	if len(regions) > 1 {
		f.Coverage = &platform.FrameCoverage{Regions: append([]image.Rectangle(nil), regions...)}
	} else {
		f.Coverage = nil
	}
	return f, nil
}

type canonicalRegionSessionView struct {
	*canonicalSessionView
	rf platform.RegionFramer
}

func (v *canonicalRegionSessionView) FrameRegion(ctx context.Context, req platform.FrameRequest, region image.Rectangle) (platform.Frame, error) {
	return v.frameRegion(ctx, v.rf, req, region)
}

type canonicalSparseSessionView struct {
	*canonicalSessionView
	srf platform.SparseRegionFramer
}

func (v *canonicalSparseSessionView) FrameRegions(ctx context.Context, req platform.FrameRequest, regions []image.Rectangle) (platform.Frame, error) {
	return v.frameRegions(ctx, v.srf, req, regions)
}

type canonicalSparseRegionSessionView struct {
	*canonicalSessionView
	rf  platform.RegionFramer
	srf platform.SparseRegionFramer
}

func (v *canonicalSparseRegionSessionView) FrameRegion(ctx context.Context, req platform.FrameRequest, region image.Rectangle) (platform.Frame, error) {
	return v.frameRegion(ctx, v.rf, req, region)
}

func (v *canonicalSparseRegionSessionView) FrameRegions(ctx context.Context, req platform.FrameRequest, regions []image.Rectangle) (platform.Frame, error) {
	return v.frameRegions(ctx, v.srf, req, regions)
}
