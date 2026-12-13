package windows

import (
	"context"
	"errors"
	"time"
)

// DesktopRegionCapture reads physical screen rectangles from one desktop frame.
// Implementations keep mapped GPU storage private.
type DesktopRegionCapture interface {
	CaptureRegions(context.Context, ClientGeometry, []PixelRect, time.Time) (RegionCaptureResult, error)
	Close() error
}

// BufferedDesktopRegionCapture is an optional extension of DesktopRegionCapture
// that writes captured RGBA pixels into a caller-supplied slice when its length
// matches the bounding rectangle's byte size, avoiding per-frame multi-megabyte
// allocations when the caller immediately consumes or resamples the frame.
type BufferedDesktopRegionCapture interface {
	CaptureRegionsInto(ctx context.Context, geo ClientGeometry, regions []PixelRect, after time.Time, dst []byte) (RegionCaptureResult, error)
}

// RegionCaptureResult holds Go-owned pixels in the requested bounding rectangle.
// Only the requested regions contain pixels when the capture succeeds.
type RegionCaptureResult struct {
	Image *CapturedImage
	Meta  CaptureMeta
}

var (
	ErrDesktopFrameIdle   = errors.New("no fresh DXGI desktop frame within the capture budget")
	ErrDesktopUnavailable = errors.New("DXGI desktop duplication is unavailable")
)
