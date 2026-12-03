package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/app"
	"github.com/LoTwT/youkai/internal/record"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/egoist/mygo/ui"
)

// TestScanStartShortcutStartsOnPrepare checks Ctrl+R on the scan prepare
// page. The bottom action bar owns the visible start affordance (09 §5.3),
// and the key issues the same start as the button.
func TestScanStartShortcutStartsOnPrepare(t *testing.T) {
	svc := &fakeService{}
	m, q := newTestModel(t, Config{Service: svc})
	tt := ui.NewTester(m.View, 1020, 700)
	settle(t, m, q, tt)

	if got := m.statusShortcutText(); got != "" {
		t.Fatalf("the prepare status bar repeats shortcut hints: %q", got)
	}
	tt.Key(ui.Cmd, ui.KeyR)
	settle(t, m, q, tt)
	if len(svc.starts) != 1 {
		t.Fatalf("⌘R issued %d starts, want 1", len(svc.starts))
	}
}

// TestScanStartShortcutRequiresAPreparableScan checks ⌘R is neither
// registered nor shown off the prepare page, during a scan, or without a
// source.
func TestScanStartShortcutRequiresAPreparableScan(t *testing.T) {
	t.Run("busy scan", func(t *testing.T) {
		svc := &fakeService{}
		m, q := newTestModel(t, Config{Service: svc})
		tt := ui.NewTester(m.View, 1020, 700)
		settle(t, m, q, tt)
		applyAndSettle(t, m, q, tt, snap("s1", 1, true, scan.PhaseCapturing,
			scan.Counts{Captured: 2}, 0, false, ""))
		m.page = pageScan
		tt.Frame()

		if got := m.statusShortcutText(); got != "" {
			t.Fatalf("the running status bar names %q", got)
		}
		tt.Key(ui.Cmd, ui.KeyR)
		settle(t, m, q, tt)
		if len(svc.starts) != 0 {
			t.Fatalf("⌘R started %d scans while one runs", len(svc.starts))
		}
	})

	t.Run("no source", func(t *testing.T) {
		svc := &fakeService{}
		m, q := newTestModel(t, Config{
			Service:    svc,
			ScanSource: ScanSourceInfo{Reason: "当前构建没有接入游戏扫描源"},
		})
		tt := ui.NewTester(m.View, 1020, 700)
		settle(t, m, q, tt)

		if got := m.statusShortcutText(); got != "" {
			t.Fatalf("the unprepared status bar names %q", got)
		}
		tt.Key(ui.Cmd, ui.KeyR)
		settle(t, m, q, tt)
		if len(svc.starts) != 0 {
			t.Fatalf("⌘R started %d scans without a source", len(svc.starts))
		}
	})

	t.Run("results page", func(t *testing.T) {
		svc := &fakeService{
			list: []record.RecordInfo{{
				ID: "rec", LatestRevision: 1,
				SavedAt: time.Date(2026, 10, 21, 14, 2, 0, 0, time.UTC),
			}},
			loads: map[string]*record.Recovery{"rec": responsiveResultRecord(t)},
		}
		m, q := newTestModel(t, Config{Service: svc})
		m.SetContentSize(1024, 700)
		tt := ui.NewTester(m.View, 1024, 700)
		settle(t, m, q, tt)
		m.histChoice = historyLabel(t, m, "rec")
		m.OpenHistory()
		settle(t, m, q, tt)
		showRecordItems(m)
		tt.Frame()

		tt.Key(ui.Cmd, ui.KeyR)
		settle(t, m, q, tt)
		if len(svc.starts) != 0 {
			t.Fatalf("⌘R started %d scans from the results page", len(svc.starts))
		}
	})
}

// TestEditConfirmShortcutSavesTheDraft checks ⌘↵ in the editor: it saves
// the draft as the confirmation and advances, and a failed save keeps the
// editor and the input in place.
func TestEditConfirmShortcutSavesTheDraft(t *testing.T) {
	t.Run("saves and advances", func(t *testing.T) {
		m, q, tt, svc := openReviewRecordPage(t,
			reviewRowItem(t, 1, 12),
			reviewRowItem(t, 2, 10),
		)
		tt.Frame()
		m.edit.draft.Level = "13"
		tt.Frame()
		if got := m.statusShortcutText(); got != shortcutConfirmNext+" 确认并下一项  ·  "+shortcutSave+" 保存修改  ·  "+shortcutZoomIn+" 放大  ·  "+shortcutZoomOut+" 缩小" {
			t.Fatalf("the editing status bar names %q", got)
		}

		tt.Key(ui.Cmd, ui.KeyEnter)
		settle(t, m, q, tt)
		if svc.saveCount() != 1 || !svc.saves[0].edit.Confirmed {
			t.Fatalf("⌘↵ saves = %+v, want one confirmed save", svc.saves)
		}
		if level := svc.saves[0].edit.Data.Level; level == nil || *level != 13 {
			t.Fatalf("⌘↵ saved level %v, want the draft's 13", level)
		}
		if m.edit == nil || m.edit.seq != 2 {
			t.Fatalf("⌘↵ did not open the next item's editor: %+v", m.edit)
		}
		if m.selected != 1 {
			t.Fatalf("⌘↵ did not advance to the next pending item: selected %d", m.selected)
		}
		if m.rec.Rows[0].Quality != record.QualityHumanConfirmed || m.rec.Rows[0].Revision != 1 {
			t.Fatalf("the confirmed row = quality %q revision %d",
				m.rec.Rows[0].Quality, m.rec.Rows[0].Revision)
		}
	})

	t.Run("save failure stays", func(t *testing.T) {
		m, q, tt, svc := openReviewRecordPage(t,
			reviewRowItem(t, 1, 12),
			reviewRowItem(t, 2, 10),
		)
		svc.saveFn = func(string, int64, int64, app.ItemRevisionEdit) (app.ItemRevisionResult, error) {
			return app.ItemRevisionResult{}, errors.New("disk full")
		}
		tt.Frame()
		m.edit.draft.Level = "13"
		tt.Frame()

		tt.Key(ui.Cmd, ui.KeyEnter)
		settle(t, m, q, tt)
		if m.edit == nil || m.edit.draft.Level != "13" {
			t.Fatalf("a failed ⌘↵ lost the input: %+v", m.edit)
		}
		if m.selected != 0 {
			t.Fatalf("a failed ⌘↵ moved to %d", m.selected)
		}
		if m.rec.Rows[0].Quality != record.QualityNeedsReview || m.rec.Rows[0].Revision != 0 {
			t.Fatalf("a failed ⌘↵ changed the row: quality %q revision %d",
				m.rec.Rows[0].Quality, m.rec.Rows[0].Revision)
		}
		if !strings.Contains(m.reviewErr, "disk full") {
			t.Fatalf("the save failure = %q", m.reviewErr)
		}
		if !tt.HasText("没有保存：保存失败：disk full") {
			t.Fatalf("the save failure does not show: %q", tt.Texts())
		}
	})
}

// TestScanStartShortcutPromptsForUnsavedEdit checks that a dirty editor
// holds the start behind the ordinary save/discard/stay prompt, and that
// saving then continues into the scan.
func TestScanStartShortcutPromptsForUnsavedEdit(t *testing.T) {
	m, q, tt, svc := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
	tt.Frame()
	m.edit.draft.Level = "13"
	tt.Frame()

	m.page = pageScan
	tt.Frame()
	if got := m.statusShortcutText(); got != "" {
		t.Fatalf("the prepare page repeats shortcut hints with a dirty draft: %q", got)
	}

	tt.Key(ui.Cmd, ui.KeyR)
	settle(t, m, q, tt)
	if m.navPrompt == nil || m.navPrompt.kind != navStartScan {
		t.Fatalf("⌘R did not hold a start behind the prompt: %+v", m.navPrompt)
	}
	if len(svc.starts) != 0 {
		t.Fatalf("⌘R started %d scans before the draft settled", len(svc.starts))
	}
	if !tt.HasText("第 1 件有未保存的修改") || !tt.HasText("留在这里") {
		t.Fatalf("the unsaved-edit prompt does not show: %q", tt.Texts())
	}

	if err := tt.Click("留在这里"); err != nil {
		t.Fatal(err)
	}
	settle(t, m, q, tt)
	if m.navPrompt != nil || m.edit == nil {
		t.Fatalf("staying lost the draft or the prompt: prompt %v edit %+v", m.navPrompt, m.edit)
	}
	if len(svc.starts) != 0 {
		t.Fatalf("staying started %d scans", len(svc.starts))
	}

	tt.Key(ui.Cmd, ui.KeyR)
	settle(t, m, q, tt)
	if err := tt.Click("保存并继续"); err != nil {
		t.Fatal(err)
	}
	settle(t, m, q, tt)
	if svc.saveCount() != 1 {
		t.Fatalf("save-and-start issued %d saves", svc.saveCount())
	}
	if len(svc.starts) != 1 {
		t.Fatalf("save-and-start issued %d starts", len(svc.starts))
	}
	if m.edit != nil || m.navPrompt != nil {
		t.Fatalf("save-and-start did not settle the draft: edit %+v prompt %+v", m.edit, m.navPrompt)
	}
}

// TestScanButtonAndShortcutPromptAlike checks the scan button and ⌘R use
// the same navStartScan path: both prompt for a dirty draft and neither
// starts before it is settled.
func TestScanButtonAndShortcutPromptAlike(t *testing.T) {
	m, q, tt, svc := openReviewRecordPage(t,
		reviewRowItem(t, 1, 12),
		reviewRowItem(t, 2, 10),
	)
	tt.Frame()
	m.edit.draft.Level = "13"
	tt.Frame()
	m.page = pageScan
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyR)
	settle(t, m, q, tt)
	if m.navPrompt == nil || m.navPrompt.kind != navStartScan {
		t.Fatalf("⌘R did not prompt for the dirty draft: %+v", m.navPrompt)
	}
	if len(svc.starts) != 0 {
		t.Fatalf("⌘R started %d scans before the draft settled", len(svc.starts))
	}
	if err := tt.Click("留在这里"); err != nil {
		t.Fatal(err)
	}
	settle(t, m, q, tt)
	if m.navPrompt != nil || len(svc.starts) != 0 {
		t.Fatalf("staying after ⌘R left prompt %+v and %d starts", m.navPrompt, len(svc.starts))
	}

	if err := tt.Click("开始扫描"); err != nil {
		t.Fatal(err)
	}
	settle(t, m, q, tt)
	if m.navPrompt == nil || m.navPrompt.kind != navStartScan {
		t.Fatalf("the start button did not prompt for the dirty draft: %+v", m.navPrompt)
	}
	if len(svc.starts) != 0 {
		t.Fatalf("the start button started %d scans before the draft settled", len(svc.starts))
	}
	if !tt.HasText("第 1 件有未保存的修改") {
		t.Fatalf("the unsaved prompt does not show: %q", tt.Texts())
	}

	if err := tt.Click("保存并继续"); err != nil {
		t.Fatal(err)
	}
	settle(t, m, q, tt)
	if svc.saveCount() != 1 || len(svc.starts) != 1 {
		t.Fatalf("save-and-start from the button issued %d saves and %d starts",
			svc.saveCount(), len(svc.starts))
	}
	if m.edit != nil || m.navPrompt != nil {
		t.Fatalf("save-and-start did not settle: edit %+v prompt %+v", m.edit, m.navPrompt)
	}
}

// TestEditSaveShortcut checks ⌘S in the editor: it saves modifications,
// reports an unchanged draft, and keeps the editor and its input when the
// save fails.
func TestEditSaveShortcut(t *testing.T) {
	t.Run("saves modifications", func(t *testing.T) {
		m, q, tt, svc := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
		tt.Frame()
		m.edit.draft.Level = "13"
		tt.Frame()
		if got := m.statusShortcutText(); got != shortcutConfirmNext+" 确认并下一项  ·  "+shortcutSave+" 保存修改  ·  "+shortcutZoomIn+" 放大  ·  "+shortcutZoomOut+" 缩小" {
			t.Fatalf("the editing status bar names %q", got)
		}

		tt.Key(ui.Cmd, ui.KeyS)
		settle(t, m, q, tt)
		if svc.saveCount() != 1 || svc.saves[0].edit.Confirmed {
			t.Fatalf("⌘S saves = %+v, want one unconfirmed save", svc.saves)
		}
		if m.edit == nil || m.edit.draft.Level != "13" {
			t.Fatalf("a successful ⌘S did not reopen the saved draft: %+v", m.edit)
		}
		if m.rec.Rows[0].LevelText() != "13 级" {
			t.Fatalf("the saved row shows %q", m.rec.Rows[0].LevelText())
		}
		if got := m.statusShortcutText(); !strings.Contains(got, shortcutSave+" 保存修改") {
			t.Fatalf("the reopened editor lost its keys: %q", got)
		}
	})

	t.Run("no modifications", func(t *testing.T) {
		m, q, tt, svc := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
		tt.Frame()

		tt.Key(ui.Cmd, ui.KeyS)
		settle(t, m, q, tt)
		if svc.saveCount() != 0 {
			t.Fatalf("⌘S saved an unchanged draft %d times", svc.saveCount())
		}
		if m.edit == nil {
			t.Fatal("⌘S closed the unchanged editor")
		}
		if m.reviewNotice != "没有修改需要保存。" {
			t.Fatalf("the unchanged notice = %q", m.reviewNotice)
		}
		if !tt.HasText("没有修改需要保存。") {
			t.Fatalf("the unchanged notice does not show: %q", tt.Texts())
		}
	})

	t.Run("save failure stays in the editor", func(t *testing.T) {
		m, q, tt, svc := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
		svc.saveFn = func(string, int64, int64, app.ItemRevisionEdit) (app.ItemRevisionResult, error) {
			return app.ItemRevisionResult{}, errors.New("disk full")
		}
		tt.Frame()
		m.edit.draft.Level = "13"
		tt.Frame()

		tt.Key(ui.Cmd, ui.KeyS)
		settle(t, m, q, tt)
		if m.edit == nil || m.edit.draft.Level != "13" {
			t.Fatalf("a failed ⌘S lost the input: %+v", m.edit)
		}
		if !strings.Contains(m.reviewErr, "disk full") {
			t.Fatalf("the save failure = %q", m.reviewErr)
		}
		if m.rec.Rows[0].LevelText() != "12 级" {
			t.Fatalf("a failed ⌘S changed the row: %q", m.rec.Rows[0].LevelText())
		}
		if !tt.HasText("没有保存：保存失败：disk full") {
			t.Fatalf("the save failure does not show: %q", tt.Texts())
		}
	})
}

func TestReviewZoomShortcutsRespectTextFocus(t *testing.T) {
	m, _, tt, _ := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
	m.requestReviewFieldFocus(FormFieldLevel)
	tt.Frame()
	tt.Frame()
	if active, _ := tt.TextInputActive(); !active {
		t.Fatal("the level field did not take focus")
	}
	const zoom = 1.5
	for _, binding := range []struct {
		mods ui.Modifiers
		key  ui.Key
	}{{ui.Cmd, ui.KeyEqual}, {ui.Cmd | ui.Shift, ui.KeyEqual}, {ui.Cmd, ui.KeyMinus}, {ui.Cmd, ui.Key0}} {
		m.cropZoom = zoom
		tt.Key(binding.mods, binding.key)
		if m.cropZoom != zoom {
			t.Errorf("key %v with modifiers %v changed zoom with text focus: got %v, want %v", binding.key, binding.mods, m.cropZoom, zoom)
		}
	}
}

func TestReviewShortcutsLeaveUnsavedPromptInCharge(t *testing.T) {
	m, q, tt, svc := openReviewRecordPage(t, reviewRowItem(t, 1, 12), reviewRowItem(t, 2, 10))
	m.edit.draft.Level = "13"
	m.requestNavigation(navigationRequest{kind: navSelect, seq: 2})
	tt.Frame()
	if m.navPrompt == nil {
		t.Fatal("navigation did not open the unsaved prompt")
	}
	tt.Key(ui.Cmd, ui.KeyS)
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Key(0, ui.KeyF6)
	settle(t, m, q, tt)
	if svc.saveCount() != 0 || m.navPrompt == nil || m.selectedSeq() != 1 {
		t.Fatalf("page shortcuts changed the prompt or draft: saves=%d prompt=%+v seq=%d", svc.saveCount(), m.navPrompt, m.selectedSeq())
	}
	tt.Key(0, ui.KeyEscape)
	settle(t, m, q, tt)
	if m.navPrompt != nil {
		t.Fatal("Escape did not close the prompt")
	}
	tt.Key(ui.Cmd, ui.KeyS)
	settle(t, m, q, tt)
	if svc.saveCount() != 1 {
		t.Fatalf("page save shortcut after closing the prompt: got %d saves, want one", svc.saveCount())
	}
}

func TestReviewSaveRefusedDuringExit(t *testing.T) {
	m, q, tt, svc := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
	m.edit.draft.Level = "13"
	m.exitState = exitRunning
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyS)
	m.saveEdit(reviewSave, nil)
	settle(t, m, q, tt)
	if svc.saveCount() != 0 {
		t.Fatalf("exit accepted %d review writes", svc.saveCount())
	}
}

// TestEscapeClosesTheRowMenu checks the first Escape step: MyGo's popover
// takes the key before the shell and closes the menu.
func TestEscapeClosesTheRowMenu(t *testing.T) {
	svc := &fakeService{history: historyTableRecords(3)}
	m, q := newTestModel(t, Config{Service: svc, DirectExportSaver: &fakeDirectExportSaver{}})
	m.SetContentSize(1020, 700)
	tt := ui.NewTester(m.View, 1020, 700)
	settle(t, m, q, tt)
	openRecordsList(t, m, q, tt)

	m.openHistoryMenu("r01")
	tt.Frame()
	if !m.historyMenuOpen {
		t.Fatal("the row menu did not open")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if m.historyMenuOpen {
		t.Fatal("Escape did not close the row menu")
	}
}

// TestEscapeClosesTheSelectPopup checks that an open Select keeps Escape
// with MyGo: the popup closes and the shell does not move the focus to the
// table behind it.
func TestEscapeClosesTheSelectPopup(t *testing.T) {
	m, _, tt := openResponsiveResults(t, responsiveResultRecord(t), 1180, 760)
	m.requestReviewFieldFocus(FormFieldEquipped)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("装备状态"); err != nil {
		t.Fatalf("%v: %q", err, tt.Texts())
	}
	tt.Frame()
	if _, ok := tt.Find("未装备（unequipped）"); !ok {
		t.Fatalf("the equipment popup did not open: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.Find("未装备（unequipped）"); ok {
		t.Fatal("Escape did not close the select popup")
	}
	if tt.Focused("河豚电音") {
		t.Fatal("the shell took Escape from the select popup")
	}
}

// TestEscapeCancelsTheUnsavedPrompt checks the second Escape step: with a
// held navigation it stays on the current item and keeps the draft.
func TestEscapeCancelsTheUnsavedPrompt(t *testing.T) {
	m, q, tt, _ := openReviewRecordPage(t, reviewRowItem(t, 1, 12))
	tt.Frame()
	m.edit.draft.Level = "13"
	tt.Frame()

	m.openRecord("r2")
	settle(t, m, q, tt)
	showRecordItems(m)
	tt.Frame()
	if m.navPrompt == nil {
		t.Fatal("the dirty switch did not prompt")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if m.navPrompt != nil {
		t.Fatal("Escape did not cancel the unsaved prompt")
	}
	if m.edit == nil || m.edit.draft.Level != "13" {
		t.Fatalf("Escape lost the draft: %+v", m.edit)
	}
}

// TestEscapeReturnsTheFocusToTheTable checks the last Escape step on both
// table destinations: from a page control the key gives the table the
// keyboard again.
func TestEscapeReturnsTheFocusToTheTable(t *testing.T) {
	t.Run("history", func(t *testing.T) {
		svc := &fakeService{history: historyTableRecords(3)}
		m, q := newTestModel(t, Config{Service: svc, DirectExportSaver: &fakeDirectExportSaver{}})
		m.SetContentSize(1180, 760)
		tt := ui.NewTester(m.View, 1180, 760)
		settle(t, m, q, tt)
		openRecordsList(t, m, q, tt)

		// The first Escape closes the row menu and returns the focus to the
		// menu trigger; the next one gives the table the keyboard again.
		m.openHistoryMenu("r01")
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if m.historyMenuOpen {
			t.Fatal("Escape did not close the row menu")
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Frame()
		if !tt.Focused(historyTimeText(m.history[0])) {
			t.Fatalf("Escape did not give the history table the focus: %q", tt.Texts())
		}
	})
}

// TestEscapeStaysInATextField checks that Escape in a text input is not
// pulled away to the table. MyGo's text inputs leave the key unhandled, so
// the shell has to keep its hands off while one holds the keyboard.
func TestEscapeStaysInATextField(t *testing.T) {
	m, _, tt := openResponsiveResults(t, recovery(reviewRowItem(t, 1, 12)), 1024, 700)
	tt.Frame()
	// The view sets this while a text input holds the keyboard. Escape must
	// leave that decision to the input instead of focusing the list.
	m.textInputFocused = true
	m.handleEscapeShortcut(nil)
	if m.focusListRequested {
		t.Fatal("Escape moved the keyboard out of the text field")
	}
}

// TestEditNextShortcutPromptsForUnsavedEdit checks that ⌘J in the editor
// runs through the shared unsaved prompt: it stays on 留在当前项 and moves
// only after the draft is saved or discarded.
func TestEditNextShortcutPromptsForUnsavedEdit(t *testing.T) {
	setup := func(t *testing.T) (*Model, *queueUpdater, *ui.Tester, *fakeService) {
		t.Helper()
		m, q, tt, svc := openReviewRecordPage(t,
			reviewRowItem(t, 1, 12),
			reviewRowItem(t, 2, 10),
		)
		tt.Frame()
		m.edit.draft.Level = "13"
		tt.Frame()
		return m, q, tt, svc
	}

	t.Run("stays", func(t *testing.T) {
		m, q, tt, svc := setup(t)
		tt.Key(ui.Cmd, ui.KeyJ)
		settle(t, m, q, tt)
		if m.navPrompt == nil {
			t.Fatal("⌘J bypassed the unsaved prompt")
		}
		if m.selected != 0 || svc.saveCount() != 0 {
			t.Fatalf("⌘J moved before the draft settled: selected %d saves %d", m.selected, svc.saveCount())
		}
		if !tt.HasText("第 1 件有未保存的修改") || !tt.HasText("留在这里") {
			t.Fatalf("the unsaved prompt does not show: %q", tt.Texts())
		}
		if err := tt.Click("留在这里"); err != nil {
			t.Fatal(err)
		}
		settle(t, m, q, tt)
		if m.navPrompt != nil || m.selected != 0 || m.edit == nil {
			t.Fatalf("staying moved or lost the draft: prompt %v selected %d edit %+v",
				m.navPrompt, m.selected, m.edit)
		}
	})

	t.Run("saves and moves", func(t *testing.T) {
		m, q, tt, svc := setup(t)
		tt.Key(ui.Cmd, ui.KeyJ)
		settle(t, m, q, tt)
		if m.navPrompt == nil {
			t.Fatal("⌘J bypassed the unsaved prompt")
		}
		if err := tt.Click("保存并继续"); err != nil {
			t.Fatal(err)
		}
		settle(t, m, q, tt)
		if svc.saveCount() != 1 || svc.saves[0].edit.Confirmed {
			t.Fatalf("⌘J saves = %+v, want one unconfirmed save", svc.saves)
		}
		if m.selected != 1 || m.edit == nil || m.edit.seq != 2 {
			t.Fatalf("save-and-continue did not open the next item: selected %d edit %+v", m.selected, m.edit)
		}
	})

	t.Run("discards and moves", func(t *testing.T) {
		m, q, tt, svc := setup(t)
		tt.Key(ui.Cmd, ui.KeyJ)
		settle(t, m, q, tt)
		if m.navPrompt == nil {
			t.Fatal("⌘J bypassed the unsaved prompt")
		}
		if err := tt.Click("放弃修改"); err != nil {
			t.Fatal(err)
		}
		settle(t, m, q, tt)
		if svc.saveCount() != 0 {
			t.Fatalf("discarding saved %d revisions", svc.saveCount())
		}
		if m.selected != 1 || m.edit == nil || m.edit.seq != 2 || m.navPrompt != nil {
			t.Fatalf("discard-and-continue did not open the next item: selected %d edit %+v prompt %+v",
				m.selected, m.edit, m.navPrompt)
		}
	})

	t.Run("form change", func(t *testing.T) {
		m, q, tt, _ := openReviewRecordPage(t,
			reviewRowItem(t, 1, 12),
			reviewRowItem(t, 2, 10),
		)
		tt.Frame()

		// Make the draft dirty through the form, not a test-only field
		// assignment: the picker writes the bound draft value.
		if err := tt.Click("河豚电音（31100）"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if err := tt.Click("震星迪斯科（31200）"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if m.edit == nil || m.edit.draft.SetID == m.edit.original.SetID {
			t.Fatalf("the form change did not dirty the draft: %+v", m.edit)
		}

		tt.Key(ui.Cmd, ui.KeyJ)
		settle(t, m, q, tt)
		if m.navPrompt == nil {
			t.Fatal("⌘J dropped a draft changed through the form")
		}
		if m.selected != 0 {
			t.Fatalf("⌘J moved before the form draft settled: selected %d", m.selected)
		}
	})
}

// TestStatusBarNamesOnlyUsableShortcuts checks the destination-specific
// key line: the scan page names none (its action bar owns them), an editor
// names its save-and-confirm and save keys, results name their list keys,
// history names Return, and settings names none.
func TestStatusBarNamesOnlyUsableShortcuts(t *testing.T) {
	m, q := newTestModel(t, Config{Service: &fakeService{}})
	tt := ui.NewTester(m.View, 1020, 700)
	settle(t, m, q, tt)
	if got := m.statusShortcutText(); got != "" {
		t.Fatalf("the prepare status = %q", got)
	}

	m2, _, tt2 := openResponsiveResults(t, responsiveResultRecord(t), 1024, 700)
	if got := m2.statusShortcutText(); got != shortcutConfirmNext+" 确认并下一项  ·  "+shortcutSave+" 保存修改  ·  "+shortcutZoomIn+" 放大  ·  "+shortcutZoomOut+" 缩小" {
		t.Fatalf("the editing status = %q", got)
	}
	if tt2.HasText(shortcutNextPending + " 下一个待校对") {
		t.Fatalf("the editing status still names the pending walk keys: %q", tt2.Texts())
	}

	svc := &fakeService{history: historyTableRecords(3)}
	m3, q3 := newTestModel(t, Config{Service: svc, DirectExportSaver: &fakeDirectExportSaver{}})
	m3.SetContentSize(1020, 700)
	tt3 := ui.NewTester(m3.View, 1020, 700)
	settle(t, m3, q3, tt3)
	openRecordsList(t, m3, q3, tt3)
	if got := m3.statusShortcutText(); got != "" {
		t.Fatalf("the history status names shortcut keys: %q", got)
	}
	openSettings(t, m3, q3, tt3)
	if got := m3.statusShortcutText(); got != "" {
		t.Fatalf("the settings status names %q", got)
	}
}
