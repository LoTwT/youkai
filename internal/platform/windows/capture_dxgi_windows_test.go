//go:build windows && cgo

package windows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"testing"
	"time"
)

var dxgiDesktopFixture = flag.String("dxgi-desktop-fixture", "", "path to a live DXGI pattern fixture description")

func TestDXGIUnsupportedMapsToDesktopUnavailable(t *testing.T) {
	const unsupported = 0x887a0004 - 1<<32 // DXGI_ERROR_UNSUPPORTED as a signed HRESULT
	if err := dxgiError(unsupported, "read DXGI output"); !errors.Is(err, ErrDesktopUnavailable) {
		t.Fatalf("dxgiError(DXGI_ERROR_UNSUPPORTED) = %v, want ErrDesktopUnavailable", err)
	}
}

func TestDXGIVisibleDesktopReadsDisjointRegions(t *testing.T) {
	if *dxgiDesktopFixture == "" {
		t.Skip("requires an interactive Windows desktop showing the DXGI test pattern")
	}
	data, err := os.ReadFile(*dxgiDesktopFixture)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		X             int `json:"x"`
		Y             int `json:"y"`
		Width         int `json:"width"`
		Height        int `json:"height"`
		MonitorX      int `json:"monitor_x"`
		MonitorY      int `json:"monitor_y"`
		MonitorWidth  int `json:"monitor_width"`
		MonitorHeight int `json:"monitor_height"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	geo := ClientGeometry{Version: 1, Client: PixelRect{
		Min: PixelPoint{fixture.X, fixture.Y},
		Max: PixelPoint{fixture.X + fixture.Width, fixture.Y + fixture.Height},
	}, Monitor: PixelRect{
		Min: PixelPoint{fixture.MonitorX, fixture.MonitorY},
		Max: PixelPoint{fixture.MonitorX + fixture.MonitorWidth, fixture.MonitorY + fixture.MonitorHeight},
	}}
	if fixture.Width < 825 || fixture.Height < 925 || !geo.Monitor.ContainsRect(geo.Client) {
		t.Fatalf("fixture cannot hold the desktop pattern on one monitor: %+v", fixture)
	}
	gdi, _, err := CaptureRect(RealGDI(), geo.Client)
	if err != nil {
		t.Fatal(err)
	}
	candidates := []PixelRect{
		{Min: PixelPoint{fixture.X + 113, fixture.Y + 251}, Max: PixelPoint{fixture.X + 509, fixture.Y + 374}},
		{Min: PixelPoint{fixture.X + 693, fixture.Y + 761}, Max: PixelPoint{fixture.X + 825, fixture.Y + 917}},
		{Min: PixelPoint{fixture.X + 190, fixture.Y + 791}, Max: PixelPoint{fixture.X + 378, fixture.Y + 925}},
		{Min: PixelPoint{fixture.X + 680, fixture.Y + 110}, Max: PixelPoint{fixture.X + 820, fixture.Y + 245}},
	}
	var tiles []PixelRect
	for _, tile := range candidates {
		visible := true
	visibility:
		for y := tile.Min.Y; y < tile.Max.Y; y++ {
			for x := tile.Min.X; x < tile.Max.X; x++ {
				row, col := (y-fixture.Y)/270, (x-fixture.X)/480
				start := (y-fixture.Y)*gdi.Stride + (x-fixture.X)*4
				want := [4]byte{byte(32 + 48*col), byte(40 + 45*row), byte(60 + 11*(row*4+col)), 255}
				if !bytes.Equal(want[:], gdi.Pixels[start:start+4]) {
					visible = false
					break visibility
				}
			}
		}
		if visible {
			tiles = append(tiles, tile)
			if len(tiles) == 2 {
				break
			}
		}
	}
	if len(tiles) != 2 {
		t.Fatal("need two unobstructed tiles of the desktop test pattern")
	}
	dxgi := NewDesktopDuplication()
	defer dxgi.Close()
	var after time.Time
	fresh := 0
	for attempts := 0; fresh < 16 && attempts < 32; attempts++ {
		result, err := dxgi.CaptureRegions(context.Background(), geo, tiles, after)
		if errors.Is(err, ErrDesktopFrameIdle) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		got, meta := result.Image, result.Meta
		if got.Width != gdi.Width || got.Height != gdi.Height || !meta.CompletedAt.After(after) {
			t.Fatalf("unexpected dimensions or timestamp: %+v", meta)
		}
		for _, tile := range tiles {
			for y := tile.Min.Y; y < tile.Max.Y; y++ {
				start := (y-fixture.Y)*got.Stride + (tile.Min.X-fixture.X)*4
				end := start + tile.Dx()*4
				if !bytes.Equal(got.Pixels[start:end], gdi.Pixels[start:end]) {
					for at := start; at < end; at += 4 {
						if !bytes.Equal(got.Pixels[at:at+4], gdi.Pixels[at:at+4]) {
							t.Fatalf("DXGI pixels differ at (%d,%d): DXGI=%v GDI=%v",
								tile.Min.X+(at-start)/4, y, got.Pixels[at:at+4], gdi.Pixels[at:at+4])
						}
					}
				}
			}
		}
		if !bytes.Equal(got.Pixels[:4], []byte{0, 0, 0, 0}) {
			t.Fatal("unrequested pixels must remain unavailable")
		}
		after = meta.CompletedAt
		fresh++
	}
	if fresh != 16 {
		t.Fatalf("desktop fixture presented only %d fresh frames", fresh)
	}
}
