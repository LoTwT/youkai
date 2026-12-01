//go:build windows

package windows

import (
	"bytes"
	"runtime"
	"testing"
)

type memorySourceGDI struct {
	DIBGDI
	source DC
}

func (g memorySourceGDI) GetScreenDC() (DC, error) { return g.source, nil }
func (g memorySourceGDI) ReleaseDC(DC) error       { return nil }

func makeMemorySource(t *testing.T, w, h int) (memorySourceGDI, []byte) {
	t.Helper()
	gdi := RealDIBGDI()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	screen, err := gdi.GetScreenDC()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := gdi.ReleaseDC(screen); err != nil {
			t.Error(err)
		}
	}()
	source, err := gdi.CreateCompatibleDC(screen)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := gdi.DeleteDC(source); err != nil {
			t.Error(err)
		}
	})
	bitmap, pixels, err := gdi.CreateDIBSection(screen, w, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := gdi.DeleteObject(bitmap); err != nil {
			t.Error(err)
		}
	})
	previous, err := gdi.SelectObject(source, bitmap)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := gdi.SelectObject(source, previous); err != nil {
			t.Error(err)
		}
	})
	for y := range h {
		for x := range w {
			i := (y*w + x) * 4
			pixels[i], pixels[i+1], pixels[i+2] = byte(x), byte(y), byte(x^y)
		}
	}
	return memorySourceGDI{DIBGDI: gdi, source: source}, pixels
}

func TestDIBCaptureMatchesNativeGDIPixels(t *testing.T) {
	gdi, pixels := makeMemorySource(t, 23, 19)
	geo := ClientGeometry{Version: 1, Client: PixelRect{PixelPoint{3, 2}, PixelPoint{20, 15}}}
	baseline, fault := CaptureFrame(gdi, geo, "baseline")
	if fault != nil {
		t.Fatal(fault)
	}
	capture := NewDIBCapture(gdi)
	t.Cleanup(func() {
		if err := capture.Close(); err != nil {
			t.Error(err)
		}
	})
	first, fault := capture.CaptureFrame(geo, "first")
	if fault != nil {
		t.Fatal(fault)
	}
	if !bytes.Equal(first.Image.Pixels, baseline.Image.Pixels) || !bytes.Equal(first.Image.Pixels[:4], []byte{1, 2, 3, 255}) {
		t.Fatal("native capture differs in crop, orientation or channel order")
	}
	pixels[(2*23+3)*4] = 19
	second, fault := capture.CaptureFrame(geo, "second")
	if fault != nil {
		t.Fatal(fault)
	}
	if first.Image.Pixels[2] != 3 || second.Image.Pixels[2] != 19 {
		t.Fatal("a second capture must observe new pixels and preserve previous output")
	}
}
