package main

import (
	"encoding/json"
	"testing"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

func TestWindowsStorageSelfTestReportsVerifiedDefaults(t *testing.T) {
	// Normal app startup must not pick up stale performance overrides.
	env := envOf(map[string]string{
		"YOUKAI_STORAGE_MATCH_AB":       "A",
		"YOUKAI_STORAGE_FAST_BADGES":    "1",
		"YOUKAI_STORAGE_FAST_SCROLL":    "0",
		"YOUKAI_STORAGE_FOCUSED_DETAIL": "0",
		"YOUKAI_DEFER_WRAP_LIVE_READ":   "0",
	})
	line, err := verifyWindowsStorageSelfTest(env)
	if err != nil {
		t.Fatal(err)
	}
	var actual struct {
		Source            string
		Model             struct{ Version, SHA256 string }
		Config            storageconfig.Config
		DXGIRegionCapture *bool `json:"dxgiRegionCapture"`
	}
	if err := json.Unmarshal([]byte(line), &actual); err != nil {
		t.Fatal(err)
	}
	want := storageconfig.Config{
		ReuseFrameMatch:   true,
		FastBeforeClick:   true,
		PacedDetail:       true,
		FocusedDetail:     true,
		BatchEvidence:     true,
		AdmissionPipeline: true,
		SavedSnapshot:     true,
		DeferWrapRead:     true,
		ReuseScrollPages:  true,
		FastScroll:        true,
	}
	if actual.Source != "drive-storage" || actual.Config != want ||
		len(actual.Model.Version) != 64 || len(actual.Model.SHA256) != 64 {
		t.Fatalf("unexpected Windows startup profile: %s", line)
	}
	if actual.DXGIRegionCapture == nil || *actual.DXGIRegionCapture != platform.WindowsDXGICaptureBuilt {
		t.Fatalf("Windows startup profile must report the compiled DXGI capability: %s", line)
	}
	if mac := storageconfig.ForApp("darwin", envOf(nil)); mac != (storageconfig.Config{}) {
		t.Fatalf("unexpected macOS defaults: %+v", mac)
	}
	if defaults := storageconfig.ForApp("windows", envOf(nil)); defaults != want {
		t.Fatalf("unexpected Windows defaults without overrides: %+v", defaults)
	}
}

func TestWindowsStorageSelfTestRejectsDifferentSettings(t *testing.T) {
	env := envOf(map[string]string{"YOUKAI_GAME_SOURCE": "drive-storage"})
	if _, err := verifyWindowsStorageSelfTest(env); err == nil {
		t.Fatal("expected the self-test to reject an explicit drive-storage source without the verified settings")
	}
}

func TestDeveloperStorageAdmissionPipelineOverride(t *testing.T) {
	for _, value := range []string{"", "0", "1"} {
		env := envOf(map[string]string{
			"YOUKAI_GAME_SOURCE":                "drive-storage",
			"YOUKAI_STORAGE_ADMISSION_PIPELINE": value,
		})
		if got := storageconfig.ForApp("windows", env).AdmissionPipeline; got != (value == "1") {
			t.Errorf("developer override %q enabled the pipeline: %t", value, got)
		}
	}
}

func TestDeveloperStorageFastScrollOverride(t *testing.T) {
	for _, value := range []string{"", "0", "1"} {
		env := envOf(map[string]string{
			"YOUKAI_GAME_SOURCE":         "drive-storage",
			"YOUKAI_STORAGE_FAST_SCROLL": value,
		})
		settings := storageconfig.ForApp("windows", env)
		if settings.FastScroll != (value == "1") || settings.FastBadges {
			t.Errorf("developer override %q produced settings %+v", value, settings)
		}
	}
}

func TestDeveloperStorageFocusedDetailOverride(t *testing.T) {
	for _, value := range []string{"", "0", "1"} {
		env := envOf(map[string]string{
			"YOUKAI_GAME_SOURCE":            "drive-storage",
			"YOUKAI_STORAGE_FOCUSED_DETAIL": value,
		})
		settings := storageconfig.ForApp("windows", env)
		if settings.FocusedDetail != (value == "1") || settings.FastBadges {
			t.Errorf("developer override %q produced settings %+v", value, settings)
		}
	}
}
