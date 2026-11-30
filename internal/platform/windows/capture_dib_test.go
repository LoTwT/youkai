package windows

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
)

type fakeDIBGDI struct {
	*fakeGDI
	pixels    []byte
	width     int
	height    int
	flushFail bool
	created   int
}

func (g *fakeDIBGDI) CreateDIBSection(dc DC, w, h int) (GDIObject, []byte, error) {
	bmp, err := g.CreateCompatibleBitmap(dc, w, h)
	if err != nil {
		return 0, nil, err
	}
	g.created++
	g.width, g.height = w, h
	g.pixels = make([]byte, w*h*4)
	return bmp, g.pixels, nil
}

func (g *fakeDIBGDI) BitBlt(dst DC, dx, dy, w, h int, src DC, sx, sy int) error {
	if w != g.width || h != g.height {
		return fmt.Errorf("BitBlt size %dx%d does not match DIB size %dx%d", w, h, g.width, g.height)
	}
	if err := g.fakeGDI.BitBlt(dst, dx, dy, w, h, src, sx, sy); err != nil {
		return err
	}
	return g.GetDIBits(dst, g.selected[dst], g.pixels, w, h)
}

func (g *fakeDIBGDI) Flush() error {
	if g.flushFail {
		return errors.New("GdiFlush failed")
	}
	return nil
}

func TestDIBCaptureReplacesEqualAreaDestination(t *testing.T) {
	gdi := &fakeDIBGDI{fakeGDI: newFakeGDI()}
	capture := NewDIBCapture(gdi)
	t.Cleanup(func() {
		if err := capture.Close(); err != nil {
			t.Error(err)
		}
	})
	geo := ClientGeometry{Version: 1, Client: PixelRect{PixelPoint{-10, 20}, PixelPoint{0, 24}}}
	if _, fault := capture.CaptureFrame(geo, "wide"); fault != nil {
		t.Fatal(fault)
	}
	geo.Client.Max = PixelPoint{-5, 28}
	tall, fault := capture.CaptureFrame(geo, "tall")
	if fault != nil {
		t.Fatal(fault)
	}
	img := tall.Image
	if img.Width != 5 || img.Height != 8 || img.Stride != 20 {
		t.Fatalf("tall capture has size %dx%d and stride %d", img.Width, img.Height, img.Stride)
	}
	offset := 7*img.Stride + 4*4
	if got := img.Pixels[offset : offset+4]; !bytes.Equal(got, []byte{11, 7, 4, 255}) {
		t.Fatalf("tall capture bottom-right pixel = %v, want [11 7 4 255]", got)
	}
}

func TestDIBCaptureReuseAndRecovery(t *testing.T) {
	gdi := &fakeDIBGDI{fakeGDI: newFakeGDI()}
	capture := NewDIBCapture(gdi)
	t.Cleanup(func() {
		if err := capture.Close(); err != nil {
			t.Error(err)
		}
	})
	geo := ClientGeometry{Version: 1, Client: PixelRect{PixelPoint{-10, 20}, PixelPoint{0, 24}}}
	first, fault := capture.CaptureFrame(geo, "one")
	if fault != nil {
		t.Fatal(fault)
	}
	saved := bytes.Clone(first.Image.Pixels)
	gdi.fill = func(x, y int) (byte, byte, byte, byte) { return 1, 2, 3, 4 }
	second, fault := capture.CaptureFrame(geo, "two")
	if fault != nil {
		t.Fatal(fault)
	}
	if gdi.created != 1 || gdi.remaining != 2 || len(gdi.bltSrc) != 2 || !bytes.Equal(saved, first.Image.Pixels) ||
		!bytes.Equal(second.Image.Pixels[:4], []byte{3, 2, 1, 255}) {
		t.Fatal("reused destination must still take a new capture with independent RGBA pixels")
	}

	geo.Version++
	geo.Client.Max.X++
	if resized, fault := capture.CaptureFrame(geo, "resized"); fault != nil || resized.Image.Width != 11 || gdi.created != 2 || gdi.remaining != 2 {
		t.Fatalf("destination was not replaced on geometry change: %v (created=%d, live=%d)", fault, gdi.created, gdi.remaining)
	}
	gdi.flushFail = true
	if _, fault := capture.CaptureFrame(geo, "flush failure"); fault == nil || gdi.remaining != 0 {
		t.Fatalf("flush failure must reject the frame and release handles: %v (live=%d)", fault, gdi.remaining)
	}
	gdi.flushFail = false
	if _, fault := capture.CaptureFrame(geo, "recovered"); fault != nil || gdi.created != 3 {
		t.Fatalf("capture must construct a fresh destination after failure: %v (created=%d)", fault, gdi.created)
	}
	if err := capture.Close(); err != nil || gdi.remaining != 0 {
		t.Fatalf("close: %v (live=%d)", err, gdi.remaining)
	}
	if _, fault := capture.CaptureFrame(geo, "closed"); fault == nil || gdi.remaining != 0 {
		t.Fatal("closed capture must reject frames without acquiring GDI handles")
	}
}
