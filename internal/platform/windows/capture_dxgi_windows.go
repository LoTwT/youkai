//go:build windows && cgo

package windows

/*
#cgo LDFLAGS: -ld3d11 -ldxgi
#include "capture_dxgi_windows.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"
)

// DXGICaptureBuilt reports whether desktop duplication is compiled in.
const DXGICaptureBuilt = true

type desktopDuplication struct {
	mu      sync.Mutex
	state   *C.youkaidxgi
	monitor PixelRect
	nextBuf []byte
	closed  bool
}

func NewDesktopDuplication() DesktopRegionCapture { return &desktopDuplication{} }

func (d *desktopDuplication) CaptureRegions(ctx context.Context, geo ClientGeometry, regions []PixelRect, after time.Time) (RegionCaptureResult, error) {
	return d.captureRegions(ctx, geo, regions, after, nil)
}

func (d *desktopDuplication) CaptureRegionsInto(ctx context.Context, geo ClientGeometry, regions []PixelRect, after time.Time, dst []byte) (RegionCaptureResult, error) {
	return d.captureRegions(ctx, geo, regions, after, dst)
}

func (d *desktopDuplication) captureRegions(ctx context.Context, geo ClientGeometry, regions []PixelRect, after time.Time, dst []byte) (result RegionCaptureResult, err error) {
	bounds := geo.Client
	if err := checkCaptureRect(bounds); err != nil {
		return result, err
	}
	if geo.Version == 0 || !geo.Monitor.ContainsRect(bounds) {
		return result, errors.New("DXGI capture requires verified geometry inside one monitor")
	}
	if len(regions) == 0 {
		return result, errors.New("DXGI capture requires at least one region")
	}
	tiles := make([]C.youi_dxgi_tile, len(regions))
	for i, r := range regions {
		if r.Empty() || !bounds.ContainsRect(r) {
			return result, fmt.Errorf("DXGI region %v is empty or extends outside capture bounds", r)
		}
		tiles[i] = C.youi_dxgi_tile{
			x:      C.UINT(r.Min.X - bounds.Min.X),
			y:      C.UINT(r.Min.Y - bounds.Min.Y),
			width:  C.UINT(r.Dx()),
			height: C.UINT(r.Dy()),
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if d.closed {
		return result, errors.New("DXGI capture session is closed")
	}
	result.Meta.RequestedAt = time.Now()
	defer func() { result.Meta.CompletedAt = time.Now() }()
	if d.state == nil || d.monitor != geo.Monitor {
		d.release()
		m := geo.Monitor
		hr := C.youi_dxgi_open(&d.state, C.LONG(m.Min.X), C.LONG(m.Min.Y), C.LONG(m.Max.X), C.LONG(m.Max.Y))
		if hr < 0 {
			return result, dxgiError(hr, fmt.Sprintf("open DXGI output %v", m))
		}
		d.monitor = m
	}
	// LastPresentTime is in QPC ticks. A pointer-only update can wake
	// duplication without presenting new desktop pixels.
	var fence C.int64_t
	if !after.IsZero() {
		fence = C.youi_dxgi_fence(C.int64_t(time.Since(after).Nanoseconds()))
	}
	width, height := bounds.Dx(), bounds.Dy()
	needBytes := width * height * 4
	usingCallerBuf := len(dst) == needBytes
	var pixels []byte
	if usingCallerBuf {
		pixels = dst
	} else {
		if len(d.nextBuf) != needBytes {
			d.nextBuf = make([]byte, needBytes)
		}
		pixels = d.nextBuf
	}
	deadline := time.Now().Add(46 * time.Millisecond)
	for remaining := time.Until(deadline); remaining > 0; remaining = time.Until(deadline) {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		wait := min(8, (remaining+time.Millisecond-1)/time.Millisecond)
		hr := C.youi_dxgi_read(d.state, C.UINT(wait), fence,
			C.UINT(bounds.Min.X-d.monitor.Min.X), C.UINT(bounds.Min.Y-d.monitor.Min.Y), C.UINT(width), C.UINT(height),
			&tiles[0], C.UINT(len(tiles)), (*C.uint8_t)(unsafe.Pointer(&pixels[0])))
		switch hr {
		case C.S_OK:
			// Hand ownership of internal pixels off immediately so a post-read
			// cancel never retains a partially-tiled buffer for the next capture.
			if !usingCallerBuf {
				d.nextBuf = nil
			}
			if err := ctx.Err(); err != nil {
				return result, err
			}
			result.Image = &CapturedImage{Pixels: pixels, Stride: width * 4, Width: width, Height: height}
			return result, nil
		case C.S_FALSE:
			continue
		default:
			d.release()
			return result, dxgiError(hr, "read DXGI output")
		}
	}
	return result, ErrDesktopFrameIdle
}

func dxgiError(hr C.HRESULT, operation string) error {
	switch hr {
	case C.DXGI_ERROR_NOT_FOUND, C.DXGI_ERROR_UNSUPPORTED, C.DXGI_ERROR_NOT_CURRENTLY_AVAILABLE:
		return fmt.Errorf("%s: HRESULT 0x%08x: %w", operation, uint32(hr), ErrDesktopUnavailable)
	default:
		return fmt.Errorf("%s: HRESULT 0x%08x", operation, uint32(hr))
	}
}

func (d *desktopDuplication) release() {
	if d.state != nil {
		C.youi_dxgi_close(d.state)
		d.state = nil
	}
	d.nextBuf = nil
}

func (d *desktopDuplication) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	d.release()
	return nil
}
