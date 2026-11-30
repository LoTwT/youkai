//go:build windows && !cgo

package windows

// DXGICaptureBuilt reports whether desktop duplication is compiled in.
const DXGICaptureBuilt = false

func NewDesktopDuplication() DesktopRegionCapture { return nil }
