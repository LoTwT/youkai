package ui

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/app"
	"github.com/LoTwT/youkai/internal/game/zzz"
	"github.com/LoTwT/youkai/internal/record"
	"github.com/egoist/mygo/ui"
)

func strPtr(s string) *string { return &s }

// TestReviewFormScrollsTargetAboveActionBarAndAllowsWheel guards the P0
// review scroll repair at standard (1440×900) and minimum (960×640) sizes:
// auto-reveal places the entire problem card above the fixed action bar, and
// wheel/trackpad scrolling reaches both ends cleanly.
func TestReviewFormScrollsTargetAboveActionBarAndAllowsWheel(t *testing.T) {
	for _, tc := range []struct {
		name          string
		width, height int
		wheelX        float32
	}{
		{name: "standard-1440x900", width: 1440, height: 900, wheelX: 1200},
		{name: "compact-960x640", width: 960, height: 640, wheelX: 760},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := withStructured(t, reviewRowItem(t, 1, 15), func(s *zzz.StructuredDisc) {
				s.Data.Rarity = strPtr(zzz.RarityS)
				s.Data.ManagementState = nil
				s.Data.Substats = []zzz.SubstatData{
					{StatData: zzz.StatData{Attribute: strPtr(string(zzz.AttrCritDamage)), Value: strPtr("19.2"), Unit: strPtr(string(zzz.UnitPercent))}, EnhancementRolls: intPtr(3)},
					{StatData: zzz.StatData{Attribute: strPtr(string(zzz.AttrPenetration)), Value: strPtr("9"), Unit: strPtr(string(zzz.UnitFlat))}, EnhancementRolls: intPtr(0)},
					{StatData: zzz.StatData{Attribute: strPtr(string(zzz.AttrAttack)), Value: strPtr("6"), Unit: strPtr(string(zzz.UnitPercent))}, EnhancementRolls: intPtr(1)},
					{StatData: zzz.StatData{Attribute: strPtr(string(zzz.AttrCritRate)), Value: strPtr("2.4"), Unit: strPtr(string(zzz.UnitPercent))}, EnhancementRolls: intPtr(0)},
				}
				check := app.CheckDiscData(s.Data)
				s.Issues = check.Issues
				s.Validation = check.Validation
			})
			m, _, tt, _ := openReviewRecordPage(t, item)
			tt.SetSize(tc.width, tc.height)
			m.SetContentSize(tc.width, tc.height)
			m.showRecordTab(recordTabSummary)
			tt.Frame()
			m.showRecordTab(recordTabItems)
			tt.Frame()
			tt.Advance(300 * time.Millisecond)

			confirm, ok := tt.Find("确认并下一项")
			if !ok || confirm.H <= 0 {
				t.Fatalf("confirm button missing: %+v", confirm)
			}
			help, ok := tt.Find("管理状态未读取，不能确认")
			if !ok || help.H <= 0 || help.Y+help.H >= confirm.Y {
				t.Fatalf("problem help text not fully visible above action bar: help=%+v confirm=%+v", help, confirm)
			}

			// Wheel down to the very bottom (equipped + raw disclosure).
			tt.Wheel(tc.wheelX, float32(tc.height)/2, 0, 1500)
			tt.Advance(300 * time.Millisecond)
			raw, ok := tt.Find("原始识别文字与修订（2 条）")
			if !ok || raw.H <= 0 || raw.Y+raw.H >= confirm.Y {
				t.Fatalf("bottom disclosure not reachable by wheel: raw=%+v confirm=%+v", raw, confirm)
			}

			// Wheel up back to the very top.
			tt.Wheel(tc.wheelX, float32(tc.height)/2, 0, -2500)
			tt.Advance(300 * time.Millisecond)
			setLabel, ok := tt.Find("套装")
			if !ok || setLabel.H <= 0 || m.reviewFormScroll.Y > 1 {
				t.Fatalf("wheel up did not return to top: set=%+v scrollY=%.1f", setLabel, m.reviewFormScroll.Y)
			}

			// Precise trackpad scroll down and back up.
			tt.Scroll(tc.wheelX, float32(tc.height)/2, 0, 1500)
			tt.Frame()
			raw, ok = tt.Find("原始识别文字与修订（2 条）")
			if !ok || raw.H <= 0 || raw.Y+raw.H >= confirm.Y {
				t.Fatalf("bottom disclosure not reachable by precise scroll: raw=%+v confirm=%+v", raw, confirm)
			}
			tt.Scroll(tc.wheelX, float32(tc.height)/2, 0, -2500)
			tt.Frame()
			if m.reviewFormScroll.Y > 1 {
				t.Fatalf("precise scroll up did not return to top: scrollY=%.1f", m.reviewFormScroll.Y)
			}
		})
	}
}

// TestDisclosureAccessibleNamesFollowState guards P1: disclosure triggers
// expose state-aware accessible names on RoleDisclosure nodes.
func TestDisclosureAccessibleNamesFollowState(t *testing.T) {
	rec := recovery(
		uiStructuredItem(t, 1, record.QualityAutoAccepted),
		uiStructuredItem(t, 2, record.QualityNeedsReview),
	)
	f := newExportDialogFixture(t, rec, false)
	f.tt.SetSize(1440, 900)
	f.m.SetContentSize(1440, 900)
	f.m.showRecordTab(recordTabSummary)
	f.tt.Frame()

	findDisclosure := func(name string) bool {
		for _, n := range f.tt.AccessAll() {
			if n.Role == ui.RoleDisclosure && n.Name == name {
				return true
			}
		}
		return false
	}

	// 1. Summary details disclosure.
	if !findDisclosure("展开扫描详情") {
		t.Fatal("summary disclosure missing collapsed accessible name 展开扫描详情")
	}
	if err := f.tt.Click("展开扫描详情"); err != nil {
		t.Fatalf("click summary disclosure by accessible name: %v", err)
	}
	f.tt.Frame()
	if !findDisclosure("收起扫描详情") {
		t.Fatal("summary disclosure did not update accessible name to 收起扫描详情")
	}

	// 2. Export dialog excluded reasons disclosure.
	f.open(t)
	if !findDisclosure("展开排除原因明细") {
		t.Fatal("export disclosure missing collapsed accessible name 展开排除原因明细")
	}
	if err := f.tt.Click("展开排除原因明细"); err != nil {
		t.Fatalf("click export disclosure by accessible name: %v", err)
	}
	f.tt.Frame()
	if !findDisclosure("收起排除原因明细") {
		t.Fatal("export disclosure did not update accessible name to 收起排除原因明细")
	}
	f.m.closeExportDialog()
	f.tt.Frame()

	// 3. Review raw text disclosure.
	f.m.showRecordTab(recordTabItems)
	f.tt.Frame()
	f.tt.Scroll(1200, 500, 0, 1500)
	f.tt.Frame()
	if !findDisclosure("展开原始识别文字与修订") {
		t.Fatal("review raw disclosure missing collapsed accessible name 展开原始识别文字与修订")
	}
	if err := f.tt.Click("展开原始识别文字与修订"); err != nil {
		t.Fatalf("click review raw disclosure by accessible name: %v", err)
	}
	f.tt.Frame()
	if !findDisclosure("收起原始识别文字与修订") {
		t.Fatal("review raw disclosure did not update accessible name to 收起原始识别文字与修订")
	}
}

// TestNavRailAndPageHeaderAlignment checks that brand wordmark and nav labels
// share one left edge and the rail top/bottom padding matches the page inset.
func TestNavRailAndPageHeaderAlignment(t *testing.T) {
	icon := image.NewRGBA(image.Rect(0, 0, 32, 32))
	draw.Draw(icon, icon.Bounds(), image.NewUniform(color.RGBA{R: 49, G: 95, B: 232, A: 255}), image.Point{}, draw.Src)
	m, q := newTestModel(t, Config{Service: &fakeService{}, AppIcon: ui.NewBitmap(icon)})
	m.SetContentSize(1440, 900)
	tt := ui.NewTester(m.View, 1440, 900)
	settle(t, m, q, tt)

	brand, ok := tt.Find("Youkai")
	if !ok {
		t.Fatal("brand wordmark missing")
	}
	var scanBtn, settingsBtn ui.Rect
	for _, n := range tt.AccessAll() {
		if n.Role != ui.RoleButton || n.Bounds.X >= navRailWidth {
			continue
		}
		switch n.Name {
		case "扫描":
			scanBtn = n.Bounds
		case "设置":
			settingsBtn = n.Bounds
		}
	}
	if scanBtn.W == 0 || settingsBtn.W == 0 {
		t.Fatalf("missing rail buttons: scan=%+v settings=%+v", scanBtn, settingsBtn)
	}
	// Top brand row shares the pageHeader vertical band with the right-side title,
	// and bottom "设置" shares the 24-DIP bottom margin with the content panel.
	if math.Abs(float64(brand.X-(scanBtn.X+4+32+8))) > 1.5 {
		t.Fatalf("Youkai X=%.1f does not share the nav text axis %.1f", brand.X, scanBtn.X+4+32+8)
	}
	if math.Abs(float64((900-(settingsBtn.Y+settingsBtn.H))-m.pagePadding())) > 1.5 {
		t.Fatalf("settings bottom inset = %.1f, want %.1f", 900-(settingsBtn.Y+settingsBtn.H), m.pagePadding())
	}

	// Compact rail (960×640, 128-DIP rail) must keep the full "Youkai" wordmark
	// inside the rail without ellipsizing.
	for _, scale := range []float32{1.0, 1.5} {
		mc, qc := newTestModel(t, Config{Service: &fakeService{}, AppIcon: ui.NewBitmap(icon)})
		mc.SetContentSize(960, 640)
		ttc := ui.NewTesterWith(mc.View, 960, 640, ui.TesterOptions{Preferences: ui.Preferences{TextScale: scale, ReduceMotion: true}})
		settle(t, mc, qc, ttc)
		compactBrand, ok := ttc.Find("Youkai")
		if !ok || compactBrand.X+compactBrand.W > mc.railWidth()-11.5 {
			t.Fatalf("compact scale=%.1f Youkai bounds=%+v exceed rail=%.1f", scale, compactBrand, mc.railWidth())
		}
	}
}

// TestReviewPickersFitChineseFirstLabels verifies that the equipped-state and
// main-stat attribute pickers give Chinese-first labels enough room without
// truncating at standard width.
func TestReviewPickersFitChineseFirstLabels(t *testing.T) {
	item := withStructured(t, reviewRowItem(t, 1, 15), func(s *zzz.StructuredDisc) {
		s.Data.Equipped = &zzz.Equipped{State: zzz.EquippedStateUnequipped}
		check := app.CheckDiscData(s.Data)
		s.Issues = check.Issues
		s.Validation = check.Validation
	})
	m, _, tt, _ := openReviewRecordPage(t, item)
	tt.SetSize(1440, 900)
	m.SetContentSize(1440, 900)
	tt.Frame()
	var mainAttr, equipped ui.Rect
	for _, n := range tt.AccessAll() {
		switch n.Name {
		case "主词条类型":
			mainAttr = n.Bounds
		case "装备状态":
			equipped = n.Bounds
		}
	}
	if mainAttr.W <= reviewMainAttributeWidth {
		t.Fatalf("main-stat attribute picker did not grow past %d DIP at 1440: %+v", reviewMainAttributeWidth, mainAttr)
	}
	if equipped.W < 190 {
		t.Fatalf("equipped state picker too narrow for 未装备（unequipped）: %+v", equipped)
	}
}

// TestHistoryActionButtonHitTarget verifies the records row "more" trigger
// provides at least a 40×40 DIP hit area.
func TestHistoryActionButtonHitTarget(t *testing.T) {
	records := historyTableRecords(1)
	m, q := newTestModel(t, Config{Service: &fakeService{history: records}})
	m.SetContentSize(1440, 900)
	tt := ui.NewTester(m.View, 1440, 900)
	settle(t, m, q, tt)
	openRecordsList(t, m, q, tt)

	for _, n := range tt.AccessAll() {
		if n.Role == ui.RoleButton && strings.HasPrefix(n.Name, "更多操作 ") {
			if n.Bounds.W < 39.5 || n.Bounds.H < 39.5 {
				t.Fatalf("history more button hit target too small: %+v, want >= 40×40", n.Bounds)
			}
			return
		}
	}
	t.Fatal("history more button not found in accessibility tree")
}

// TestExportDialogFormatNoteAboveButtons checks that format descriptions sit
// above the equal-weight JSON and CSV export buttons.
func TestExportDialogFormatNoteAboveButtons(t *testing.T) {
	rec := recovery(uiStructuredItem(t, 1, record.QualityAutoAccepted))
	f := newExportDialogFixture(t, rec, false)
	f.open(t)

	csvNote, ok := f.tt.Find("CSV 每行一件，适合用表格查看。")
	if !ok {
		t.Fatal("CSV format note missing")
	}
	jsonBtn, ok := f.tt.Find("导出 JSON")
	if !ok {
		t.Fatal("JSON export button missing")
	}
	if csvNote.Y+csvNote.H > jsonBtn.Y {
		t.Fatalf("format note (%+v) should sit above export buttons (%+v)", csvNote, jsonBtn)
	}
}

// TestCatalogLabelsPutChineseFirstAndRoundTrip ensures picker labels lead with
// Chinese names while preserving machine values and legacy label parsing.
func TestCatalogLabelsPutChineseFirstAndRoundTrip(t *testing.T) {
	cases := []struct {
		got  string
		want string
		val  string
	}{
		{describeSet(31100), "河豚电音（31100）", "31100"},
		{describeAttribute(string(zzz.AttrCritDamage)), "暴击伤害（critDamage）", "critDamage"},
		{describeManagement(zzz.ManagementLocked), "锁定（locked）", "locked"},
		{describeEquipped(zzz.EquippedStateEquipped), "已装备（equipped）", "equipped"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("label = %q, want %q", tc.got, tc.want)
		}
		if val := optionValue(tc.got); val != tc.val {
			t.Errorf("optionValue(%q) = %q, want %q", tc.got, val, tc.val)
		}
	}
	if val := optionValue("31100 河豚电音"); val != "31100" {
		t.Errorf("legacy optionValue = %q, want 31100", val)
	}
	if val := optionValue(unreadOption); val != "" {
		t.Errorf("unread optionValue = %q, want empty", val)
	}
}
