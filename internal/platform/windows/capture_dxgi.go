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
