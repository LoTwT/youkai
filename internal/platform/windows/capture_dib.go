package windows

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
)

// DIBGDI adds a system-owned top-down BGRA surface to the GDI operations.
type DIBGDI interface {
	GDI
	CreateDIBSection(dc DC, w, h int) (GDIObject, []byte, error)
	Flush() error
}

// DIBCapture owns one selected bitmap and memory DC for a scan session.
// The mutex serializes use, replacement and cleanup. The mapped pixels
// never escape to callers, which may keep an observation across captures.
type DIBCapture struct {
	gdi DIBGDI

	mu       sync.Mutex
	closed   bool
	geometry GeometryVersion
	width    int
	height   int
	mem      DC
	bitmap   GDIObject
	previous GDIObject
	pixels   []byte
}

func NewDIBCapture(gdi DIBGDI) *DIBCapture { return &DIBCapture{gdi: gdi} }

func (c *DIBCapture) CaptureFrame(geo ClientGeometry, frameRef string) (ImageObservation, *PlatformFault) {
	return captureFrame(geo, frameRef, func(rect PixelRect) (*CapturedImage, CaptureMeta, error) {
		return c.capture(rect, geo.Version)
	})
}

func (c *DIBCapture) capture(rect PixelRect, version GeometryVersion) (img *CapturedImage, meta CaptureMeta, err error) {
	if err := checkCaptureRect(rect); err != nil {
		return nil, meta, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, meta, errors.New("DIB capture session is closed")
	}

	// GetDC and ReleaseDC share a thread. Flush the BitBlt batch on
	// that thread before accessing the mapped pixels or releasing the lock.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	meta.RequestedAt = time.Now()
	defer func() { meta.CompletedAt = time.Now() }()
	defer func() {
		if err != nil {
			err = errors.Join(err, c.releaseDestination())
		}
	}()

	screen, err := c.gdi.GetScreenDC()
	if err != nil {
		return nil, meta, fmt.Errorf("get screen DC: %w", err)
	}
	defer func() { err = errors.Join(err, c.gdi.ReleaseDC(screen)) }()

	w, h := rect.Dx(), rect.Dy()
	if c.geometry != version || c.width != w || c.height != h || len(c.pixels) != w*h*4 {
		if err := c.releaseDestination(); err != nil {
			return nil, meta, err
		}
		c.mem, err = c.gdi.CreateCompatibleDC(screen)
		if err != nil {
			return nil, meta, fmt.Errorf("create compatible DC: %w", err)
		}
		c.bitmap, c.pixels, err = c.gdi.CreateDIBSection(screen, w, h)
		if err != nil {
			return nil, meta, fmt.Errorf("create DIB section: %w", err)
		}
		c.previous, err = c.gdi.SelectObject(c.mem, c.bitmap)
		if err != nil {
			return nil, meta, fmt.Errorf("select DIB section: %w", err)
		}
		c.geometry = version
		c.width, c.height = w, h
	}
	if err := c.gdi.BitBlt(c.mem, 0, 0, w, h, screen, rect.Min.X, rect.Min.Y); err != nil {
		return nil, meta, fmt.Errorf("bitblt %d×%d from %v: %w", w, h, rect.Min, err)
	}
	if err := c.gdi.Flush(); err != nil {
		return nil, meta, fmt.Errorf("flush DIB capture: %w", err)
	}
	img, err = ConvertBGRA(c.pixels, w, h)
	return img, meta, err
}

func (c *DIBCapture) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return c.releaseDestination()
}

func (c *DIBCapture) releaseDestination() error {
	c.geometry = 0
	c.width, c.height = 0, 0
	c.pixels = nil
	var restoreErr, dcErr, bitmapErr error
	if c.previous != 0 {
		if _, restoreErr = c.gdi.SelectObject(c.mem, c.previous); restoreErr == nil {
			c.previous = 0
		}
	}
	if c.mem != 0 {
		if dcErr = c.gdi.DeleteDC(c.mem); dcErr == nil {
			c.mem, c.previous = 0, 0
		}
	}
	if c.bitmap != 0 && c.previous == 0 {
		if bitmapErr = c.gdi.DeleteObject(c.bitmap); bitmapErr == nil {
			c.bitmap = 0
		}
	}
	return errors.Join(restoreErr, dcErr, bitmapErr)
}
