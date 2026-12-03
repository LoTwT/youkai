// Package ui builds youkai's main window on MyGo's native UI. It owns no
// session, result or save state of its own: the model renders the
// application service's snapshots and record loads, and every interaction
// only schedules asynchronous work against the service — a UI callback
// never waits on a scan, recognition or a save.
//
// The model's state is confined to the UI thread: view callbacks mutate it
// during a frame, background work mutates it through Updater (the window's
// Update), and nothing else touches it. View tests without a window drive
// the same paths through a queued Updater.
package ui

import (
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/LoTwT/youkai/internal/app"
	"github.com/LoTwT/youkai/internal/record"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/egoist/mygo/ui"
)

// Service is the application-service surface the main window drives. It is
// the application service's own exported API, so *app.Service satisfies it
// directly; the entry point also pumps the service's subscription into
// Apply (the model itself stays free of native window types).
type Service interface {
	// Start accepts a start request into the single active slot; the
	// same request ID returns the session it created.
	Start(req app.StartRequest) (app.StartOutcome, error)
	// CheckReadiness is the read-only preparation check (R-01). It never
	// starts a session, takes the scan occupancy or sends input, and it
	// also carries the discovered target candidates.
	CheckReadiness(target *app.TargetCandidate) app.ReadinessReport
	// ScanDurationEstimate is the expected duration of one full scan,
	// taken from the newest normally completed scans (P-14).
	ScanDurationEstimate() (app.ScanDurationEstimate, error)
	// Stop requests an idempotent user stop of the active session.
	Stop()
	// Snapshot is the authoritative state at one service revision.
	Snapshot() app.Snapshot
	// RetrySave re-attempts a failed persistence of the active session.
	RetrySave() error
	// HistoryRecords lists saved records with the metadata the history
	// area shows.
	HistoryRecords() ([]app.HistoryRecord, error)
	// LoadRecord loads one saved record with recovery semantics applied.
	LoadRecord(recordID string) (*record.Recovery, error)
	// SaveItemRevision appends one manual revision to a produced item and
	// returns the updated item.
	SaveItemRevision(recordID string, sequence, expectedRevision int64, edit app.ItemRevisionEdit) (app.ItemRevisionResult, error)
	PreviewSlotMerge(supplementID string) (app.SlotMergePreview, error)
	MergeSlots(request app.SlotMergeRequest) (int64, error)
	// DeleteRecordScreenshots deletes one record's screenshots while
	// keeping its data, revisions and review state.
	DeleteRecordScreenshots(recordID string) (record.EvidenceRemoval, error)
	// DeleteAllScreenshots deletes every record's screenshots.
	DeleteAllScreenshots() (record.EvidenceBatch, error)
	// DeleteRecord permanently deletes one record and its screenshots.
	DeleteRecord(recordID string) (record.RecordDeletion, error)
	// DeleteAllRecords permanently deletes every record.
	DeleteAllRecords() (record.RecordDeletionBatch, error)
	// PreviewRecordScreenshots measures one record's screenshot deletion.
	PreviewRecordScreenshots(recordID string) (app.CleanupPreview, error)
	// PreviewAllScreenshots measures deleting every record's screenshots.
	PreviewAllScreenshots() (app.CleanupPreview, error)
	// PreviewRecordDeletion measures deleting one record.
	PreviewRecordDeletion(recordID string) (app.CleanupPreview, error)
	// PreviewAllRecords measures deleting every record.
	PreviewAllRecords() (app.CleanupPreview, error)
	// StorageUsage measures records, screenshots, cache, logs and the
	// free space of the data volume.
	StorageUsage() (app.StorageUsage, error)
	// PreviewCacheClear measures the rebuildable cache.
	PreviewCacheClear() (app.StorageClearPreview, error)
	// ClearCache removes the rebuildable cache only.
	ClearCache() (app.StorageClearPreview, error)
	// PreviewOldLogClear measures the rotated diagnostic-log backups.
	PreviewOldLogClear() (app.StorageClearPreview, error)
	// ClearOldLogs removes the rotated diagnostic-log backups only.
	ClearOldLogs() (app.StorageClearPreview, error)
	// Quit runs the explicit-exit wrap-up; it blocks until it is done.
	Quit() error
	// PrepareExplicitExit closes scan admission and stops the active
	// session's input before the explicit exit waits for in-flight update
	// or export work. Quit joins the final save later; a failed exit keeps
	// admission closed.
	PrepareExplicitExit()
	// BeginUpdateInstall admits an update install at the service's single
	// admission boundary: an active scan session (including its wrap-up
	// and a pending save retry) or a quitting service refuses it, and an
	// admitted install makes Start refuse until EndUpdateInstall.
	BeginUpdateInstall() error
	// EndUpdateInstall releases the install admission after a failed or
	// cancelled install. A successful install keeps it until the restart.
	EndUpdateInstall()
}

// Updater runs fn on the UI thread and redraws the window. *mygo.Window
// implements it; view tests queue the closures and run them from the test
// goroutine.
type Updater interface {
	Update(fn func())
}

// ScanSourceInfo says whether a scan can start and why. The entry point
// knows whether it wired a source; the service refuses starts without one,
// and the button explains it.
type ScanSourceInfo struct {
	// Available is whether the service has a source to start from.
	Available bool
	// Label names the wired source for the prepare area (empty to hide).
	Label string
	// Reason explains why starts are impossible when Available is false.
	Reason string
	// TargetSelection means the source discovers game windows and starts
	// only the selected candidate (P-01). A unique initial candidate is
	// selected automatically; ambiguity or an invalidated choice requires
	// an explicit selection before starting.
	TargetSelection bool
}

// Config assembles the main-window model.
type Config struct {
	// Service is the application service the window drives. Required.
	Service Service
	// DeferWrapRead leaves the final live record refresh to the save completion.
	DeferWrapRead bool
	// AppIcon is the embedded brand icon used in the navigation rail and
	// the Windows tray hint. A nil bitmap leaves the icon hidden.
	AppIcon *ui.Bitmap
	// ScanSource describes the start availability shown in the prepare
	// area.
	ScanSource ScanSourceInfo
	// Evidence loads evidence images by record and evidence identity;
	// nil disables images (the details show their texts only).
	Evidence EvidenceSource
	// DirectExportSaver writes the usable-data JSON/CSV files straight into
	// the system downloads directory; nil hides the export controls. A
	// saver that also implements CancelableDirectExportSaver lets the
	// dialog stop before a file is committed.
	DirectExportSaver DirectExportSaver
	// OpenDownloadsDirectory reveals the direct export directory with the
	// system file manager; nil hides the "open directory" action.
	OpenDownloadsDirectory func() error
	// OpenDataDirectory opens the managed data root with the system file
	// manager; nil hides the action.
	OpenDataDirectory func() error
	// OpenLicenses opens the bundled third-party notices; nil hides the
	// about section's license action.
	OpenLicenses func() error
	// EvidenceCacheLimit bounds the decoded evidence bitmaps held at
	// once; 0 uses evidenceCacheLimit.
	EvidenceCacheLimit int
	// Updates checks for and installs application updates (see
	// update.go); nil hides the update area entirely.
	Updates UpdateSource
	// AppVersion is the running application's version, shown in the update
	// area as "当前版本 …" so the window itself names the build it runs;
	// the entry point passes mygo.App.Version(). Empty hides the line.
	AppVersion string
	// BuildCommit is the VCS revision the running binary was built from,
	// as app.BuildCommit reports it; empty for an unstamped build. It is a
	// Config value so the diagnostic text can be exercised without a
	// stamped binary.
	BuildCommit string
	// SystemInfo reads the operating-system and display context the copied
	// diagnostic text reports. The entry point passes app.CurrentSystemInfo;
	// nil or a zero result says unknown. It runs only when the user copies,
	// after the window has established the process's DPI awareness.
	SystemInfo func() app.SystemInfo
	// OpenDiagnosticsDirectory reveals the directory holding the diagnostic
	// log and its collector subtrees, as app.DiagnosticsDirectory names it.
	// Nil hides the action.
	OpenDiagnosticsDirectory func() error
	// DevAutoInstall installs an update a check found on its own, without
	// the install button. It is a development switch (the entry point sets
	// it from YOUKAI_DEV_AUTOUPDATE) for driving the real install and
	// restart flow in the update rehearsal (docs/development.md), never a
	// user setting; InstallUpdate's guards still apply.
	DevAutoInstall bool
	// UpdateCheckWait waits for the next periodic update check of
	// StartUpdateChecks; nil waits real time. View tests inject a
	// controllable wait to drive the schedule without sleeping.
	UpdateCheckWait func(interval time.Duration) <-chan time.Time
	// Now reports the current time for the preparation countdown and the
	// readiness freshness rule; nil uses time.Now. Tests inject a fixed
	// clock to assert the countdown text and the ten-second re-check.
	Now func() time.Time
	// After schedules the scan page's one-shot timers: the preparation
	// countdown redraw and the ten-second readiness re-check. Nil starts no
	// timer, so view tests drive those transitions explicitly instead of
	// sleeping. The entry point passes time.After.
	After func(time.Duration) <-chan time.Time
	// OnUpdateInstalled runs on the UI thread after an update installed
	// successfully — the entry point relaunches the application in it,
	// which runs the normal quit sequence (a session whose save keeps
	// failing refuses the restart, and the window stays).
	OnUpdateInstalled func()
	// OnExitSettled runs on the UI thread after an explicit exit
	// succeeded — the entry point quits the application in it. A failed
	// wrap-up (an unsaved result) keeps the window instead.
	OnExitSettled func()
	// OnExitFailed runs on the UI thread after an explicit exit failed and
	// the window stays. The entry point restores the window here: an exit
	// requested from the tray while the window was hidden must not leave
	// the failure invisible.
	OnExitFailed func()
	// CloseBehavior is the persisted preference loaded at startup; empty
	// means CloseBehaviorHide.
	CloseBehavior app.CloseBehavior
	// Appearance is the saved light/dark override. Applying it never
	// navigates away from the current page or replaces this Model.
	Appearance    app.Appearance
	SetAppearance func(app.Appearance) error
	// SaveCloseBehavior persists a preference change from the window. Nil
	// keeps changes in memory only (tests and builds without a data root).
	SaveCloseBehavior func(app.CloseBehavior) error
	// Notify delivers one finished notification description to the entry
	// point, which owns the native notification and its click. Nil disables
	// notifications (tests and builds without a native notification area).
	Notify func(Notification)
	// HideToTray hides the window after the first-hide hint is acknowledged.
	// The entry point wires it to the same hide the close button uses; nil
	// leaves the window visible.
	HideToTray func()
	// TrayHintSeen is the persisted first-hide hint state (R-18). False shows
	// the hint before the first close hides the window.
	TrayHintSeen bool
	// SaveTrayHintSeen persists the hint acknowledgement. Nil keeps the
	// state in memory only.
	SaveTrayHintSeen func(bool) error
}

// LifecycleStatus is the state the tray/menu bar shows: a short label and
// whether an active session can still be stopped. It is read on the UI
// thread.
type LifecycleStatus struct {
	// Text is one of 就绪, 扫描中, 收尾中, 保存失败 or 退出失败.
	Text string
	// Busy is whether a scan session is still active and stoppable.
	Busy bool
	// ExitCleanupFailed marks an explicit exit whose teardown did not finish.
	// The tray then offers 仍然退出 instead of implying the failed cleanup can
	// be retried (PR-19b, item 13).
	ExitCleanupFailed bool
	// ExitResultsSaved says the session has a result the saved-results
	// wording may claim. It uses the notification facts, not the presence
	// of a session identity.
	ExitResultsSaved bool
}

// TrayMenuLabels is the tray menu text for one lifecycle state (08 §7).
type TrayMenuLabels struct {
	Status      string
	Open        string
	Stop        string
	StopEnabled bool
	Exit        string
}

// TrayMenu returns the four-state menu labels and the stop item's enabled
// state. The first line is the disabled status row and the tooltip.
func (s LifecycleStatus) TrayMenu() TrayMenuLabels {
	switch s.Text {
	case "扫描中":
		return TrayMenuLabels{
			Status:      "youkai · 正在扫描（停止：" + shortcutStopScan + "）",
			Open:        "停止扫描并打开",
			Stop:        "停止扫描",
			StopEnabled: true,
			Exit:        "停止扫描并退出",
		}
	case "收尾中":
		return TrayMenuLabels{
			Status: "youkai · 正在保存结果",
			Open:   "打开 youkai（不取消剩余识别）",
			Stop:   "停止扫描",
			Exit:   "退出 youkai（等保存完成）",
		}
	case "保存失败":
		return TrayMenuLabels{
			Status: "youkai · 结果未保存，需要重试",
			Open:   "打开 youkai",
			Stop:   "停止扫描",
			Exit:   "退出 youkai（会被拒绝并打开窗口）",
		}
	case "退出失败":
		if s.ExitCleanupFailed {
			status := "youkai · 退出清理未完成"
			if s.ExitResultsSaved {
				status += "，结果已保存"
			}
			return TrayMenuLabels{
				Status: status,
				Open:   "打开 youkai",
				Stop:   "停止扫描",
				Exit:   "仍然退出",
			}
		}
		return TrayMenuLabels{
			Status: "youkai · 退出失败",
			Open:   "打开 youkai",
			Stop:   "停止扫描",
			Exit:   "退出 youkai",
		}
	default:
		return TrayMenuLabels{
			Status: "youkai · 就绪",
			Open:   "打开 youkai",
			Stop:   "停止扫描",
			Exit:   "退出 youkai",
		}
	}
}

// exitState is where the explicit-exit flow stands.
type exitState int

const (
	exitIdle exitState = iota
	exitRunning
	exitFailed
	exitDone
)

// exitIntent is the user's unsettled request to leave the application. It
// is the single source that decides what happens after an unsaved prompt or
// an in-flight review save settles; the prompt itself only displays it.
type exitIntent int

const (
	exitIntentNone exitIntent = iota
	exitIntentNormal
	exitIntentForce
)

// Model is the state of youkai's main window: what the prepare, progress
// and results areas show. It renders the service's snapshots and loaded
// records; its state is confined to the UI thread (see the package
// comment).
type Model struct {
	pairedHeightIdentity reviewHeightIdentity
	pairedHeights        map[string]float32
	pairedMeasureReady   bool
	cfg                  Config
	theme                *themeState
	upd                  Updater

	// wg tracks the model-spawned background work; view tests wait on it
	// to know a click's asynchronous work has settled.
	wg sync.WaitGroup

	source ScanSourceInfo

	// The last applied service snapshot and its identity, for discarding
	// stale updates by session and revision. priorSession is the session the
	// applied one replaced: a new session equal to it is a refused start
	// rolling back to that already ended session.
	snap            app.Snapshot
	appliedSession  scan.ID
	priorSession    scan.ID
	appliedRevision uint64
	prevBusy        bool

	// The record workspace's state: the one record currently open, its
	// filters, selection, scroll, export snapshot and unsaved editor. The
	// record of the current or last scan and the same record reopened from
	// the records list share it; another record replaces it after the
	// editor settled.
	recordWorkspaceState

	// Start requests: one request ID per attempt, reused until the
	// service answered, so a double click cannot start two sessions.
	startSerial int
	startReqID  string
	// pendingRescan arms the preparation page with P-12's selected range.
	// It survives a Busy/refusal or a pre-input preparation failure so the
	// same range can be retried; only an actual scan start, an explicit
	// cancel/switch, or an explicit context change clears it.
	pendingRescan *pendingRescan
	// rescanAttempt ties the accepted start to the session that will prove
	// whether it actually began. Until input opens, a pre-input failure
	// keeps pendingRescan retryable.
	rescanAttempt *rescanAttempt
	// rescanDialog is the summary's position picker. It only prepares the
	// pending range; the start still uses the normal readiness and precheck.
	rescanDialog rescanDialog
	slotMerge    *slotMergeDialog
	// rescanNotice explains a stale picker or an unusable source record.
	rescanNotice string
	// startErr is the last refused start as a past event, not part of the
	// current reason. It survives automatic re-checks and may sit beside a
	// usable start; only 重新检查, a new window confirmation or 更换目标, or
	// the next start clears it.
	startErr string

	// Target candidates (P-01): the last discovery result, whether a
	// discovery is in flight, its user-facing failure, the chosen row (-1
	// for none), the counts of game windows whose process could not be
	// opened (lower-integrity vs. elevated-or-unknown) and the serial that
	// discards stale results. The candidates now arrive through the
	// readiness report, so one read-only pass feeds both the target row and
	// the rest of the checklist.
	targets             []app.TargetCandidate
	targetsAccessDenied int
	targetsUnreadable   int
	targetChoice        int
	// targetSerial increments whenever the confirmed window changes or is
	// retired. A readiness pass freezes its target and this token on the
	// UI thread; a report that lands after a newer choice must not rewrite
	// that choice with the older pass's view.
	targetSerial int
	// An invalidated instance or an explicit change requires a fresh choice,
	// even if a later discovery has only one candidate.
	targetNeedsChoice bool
	targetInvalidated bool

	// The read-only preparation check (R-01). The report is kept while a
	// newer pass runs, so the checklist never blanks out between checks;
	// the serial discards a superseded pass. readinessLoaded distinguishes
	// the first pass (start disabled until it lands) from a later refresh.
	readiness        app.ReadinessReport
	readinessLoading bool
	readinessLoaded  bool
	readinessSerial  int
	// readinessFocusGiven records that the first completed pass already
	// delivered the initial focus; later passes must never take it again.
	// readinessFocus is the one-shot request the render pass consumes.
	readinessFocusGiven   bool
	readinessFocus        bool
	readinessFocusStart   bool
	readinessFocusRefresh bool
	readinessTimerArmed   bool
	// startFailure is the last session that ended before input ever opened
	// (a preparation-stage refusal). The checklist shows its cause on top
	// and promotes the corresponding row (Q-B, 08 §1.2).
	startFailure        scan.ID
	startFailureItem    app.ReadinessItem
	startFailureCode    string
	startFailureParams  map[string]string
	startFailureMessage string
	// startFailureReadinessSerial is the pass that was current when the
	// refusal was recorded. The next completed read-only pass replaces the
	// failure marker on the rows it can judge.
	startFailureReadinessSerial int
	// estimate is P-14's expected duration; estimateLoaded keeps a missing
	// value apart from a zero one.
	estimate       app.ScanDurationEstimate
	estimateLoaded bool
	// prepareTimerArmed keeps one countdown redraw in flight.
	prepareTimerArmed bool

	history           []HistoryEntry
	histChoice        string
	histErr           string
	historyLoading    bool
	historyOpenSerial int64
	historyOpen       *historyOpen
	historyOpenFailed *historyOpen
	historyOpenError  string
	// Review writes can change the list's counts while it is off screen.
	historyNeedsRefresh bool
	// historyLoadSeq identifies the newest load; a late result from an
	// older load must not replace its list or clear its loading state.
	historyLoadSeq uint64

	// The records list's date filter (08 §5). The two dates are inclusive
	// local days; active is false while the range still spans every record,
	// so an untouched filter never hides a row. The DateInput fields always
	// show a day, so an inactive range is kept at the newest and oldest
	// record's day.
	historyFilterActive bool
	historyFilterStart  time.Time
	historyFilterEnd    time.Time

	// The history table's choice, place and row menu. historyRow indexes
	// the visible (date-filtered) entries; the ListState keeps the scroll
	// and the keyboard choice. Only one row's popover menu is open at once.
	historyList     ui.ListState
	historyRow      int
	historyMenuID   string
	historyMenuOpen bool
	// historyFocusPending moves the keyboard to the first row when the
	// records list is entered (08 §5). lastPage detects that entry.
	historyFocusPending bool
	lastPage            Page

	// Screenshot/history cleanup. cleanup is the preview awaiting
	// confirmation, and storage is the storeroom view's last successful
	// measurement (nil after a failure — old numbers are never shown as
	// exact). A finished scan never asks whether to keep its screenshots
	// (P-13); the summary's detail area and the cleanup entries are the
	// only places screenshots are managed.
	cleanup          *cleanupPrompt
	cleanupNotice    string
	dataDirectoryErr string
	storage          *app.StorageUsage
	storageErr       string
	storageLoading   bool
	storagePrompt    *storagePrompt

	// exporting is the shared export slot: one export runs at a time. Its
	// frozen snapshot lives in the open record's workspace; exportOutcome
	// is the result the modal renders. exportDialog owns the modal's own
	// pre-export, running, canceled, failure and success states, and
	// exportCancel stops the running write when the modal's 取消 is used.
	exporting     bool
	exportOutcome *exportOutcome
	exportDialog  exportDialogState
	exportCancel  func()
	// exportSettled closes when the running export's worker published its
	// outcome. An explicit exit waits on it before the quit, so the write
	// (and a cancelled write's cleanup) cannot be truncated by process
	// exit; nil while no export runs.
	exportSettled chan struct{}
	// pendingNotificationRecordID is a notification click that arrived while
	// the export dialog was writing. Only the last click is kept; closing
	// the dialog replays it through OpenNotification (PR-19b, item 14).
	pendingNotificationRecordID string
	// exportAfterLoadID is the record whose load should open the export
	// dialog when it lands. The records list sets it through navOpenRecord;
	// a normal record open or a failed load clears it.
	exportAfterLoadID string

	// page is the shell's current destination: scan, the records list or
	// one record's workspace, or settings. It starts on scan and only
	// explicit navigation (or the end of a scan, which opens the new
	// record's summary) changes it.
	page Page
	// recordTab is the opened record's chosen view. Opening a record
	// starts on 摘要; the rail and the title bar keep the workspace inside
	// the records destination.
	recordTab recordTab
	// The refs F6 uses to reach the rail and the current page's content.
	// They are bound while their controls are on screen.
	railActiveRef    ui.Ref
	workspaceTabsRef ui.Ref
	scanActionRef    ui.Ref
	scanRefreshRef   ui.Ref
	scanRowRef       ui.Ref
	settingsFirstRef ui.Ref

	// The settings page's in-page directory and section anchors, the
	// pending entry focus (the directory, or storage after 去清理), the
	// "return to the prepare check" strip and the TOC's pending jump.
	settingsSections        settingsSectionRefs
	settingsFocusPending    bool
	settingsFocusStorage    bool
	settingsReturnToPrepare bool
	settingsScrollTarget    settingsSectionID
	settingsScroll          ui.ScrollState
	settingsViewportRef     ui.Ref
	// Diagnostics results and the bundled license entry's failure.
	diagnosticsNotice string
	diagnosticsErr    string
	licensesErr       string
	licensesErrReveal bool

	// contentWidth/contentHeight track the page area so the shell can
	// switch the results split orientation at narrow widths.
	contentWidth  int
	contentHeight int

	// The results list's chosen row lives in the record workspace state;
	// list keeps the toolkit's per-pass list state. tableSelected is the
	// chosen display row of the filtered list, which maps back to the
	// workspace's full-row selected index. textInputFocused is rebuilt
	// every frame: MyGo's text inputs leave Escape to shortcuts, so the
	// shell keeps the key with a focused field instead of taking it.
	list             ui.ListState
	tableSelected    int
	textInputFocused bool
	// The review layout's pane refs. The list is 240 DIP, the form 400,
	// and the screenshots take the rest (never under 360). reviewLayout
	// records the laid-out widths so tests can check the three profiles.
	reviewFilterRef  ui.Ref
	reviewCompactRef ui.Ref
	reviewListRef    ui.Ref
	reviewCropsRef   ui.Ref
	reviewFormRef    ui.Ref
	reviewLayout     reviewLayoutWidths
	// mainUnitBounds records the rendered main-stat unit control for the
	// 960-DIP layout regression; it is layout evidence, not state.
	mainUnitBounds ui.Rect
	// historyRowProbe measures the native history table's tallest cell, so
	// its whole-row cap uses the platform's real line metrics.
	historyRowProbe ui.Ref
	// textScale is the desktop's text size as View last read it. The
	// list rows and badges scale with it.
	textScale float32

	// The review editor: one item's unsaved draft, and the save currently
	// in flight. reviewSerial invalidates a late response when a newer
	// action owns the editor. navPrompt holds a navigation that waits for
	// the dirty draft to be saved or discarded.
	edit             *editState
	reviewSerial     int64
	reviewSaving     bool
	reviewSaveFailed bool
	reviewErr        string
	reviewNotice     string
	// reviewNoticeAcrossPages marks the one review outcome that must stay
	// visible after leaving the item browser: saving a modify draft with
	// 保存并继续 sends the item back to review, and the destination notice
	// repeats that consequence on every destination (08 §3.4, 09 §4.1).
	// Ordinary action results stay on the page that produced them (L-D).
	reviewNoticeAcrossPages bool
	// reviewNoticeKeep survives the selection settlement of the reload that
	// resolves a revision conflict: the reloaded row may leave the current
	// filter and move the selection, but the explanation must stay visible
	// (PR-14b review).
	reviewNoticeKeep bool
	lastAction       reviewAction
	navPrompt        *navigationRequest

	exitState exitState
	// exitIntent survives prompt and save transitions until the exit is
	// settled or cancelled; abandoning its prompt cancels it. A second quit
	// may only upgrade normal to force; a generic quit never downgrades the
	// tray's 仍然退出.
	exitIntent exitIntent
	exitErr    string
	// exitFailureWasSave says the failed wrap-up was blocked by its final
	// save, not by another teardown error. A later successful retry clears
	// that failure and returns the tray to the idle state; a non-save
	// failure keeps its own "exit failed" state until the user retries.
	exitFailureWasSave bool
	// exitFailureDialogOpen shows the unsaved-result dialog once per failed
	// wrap-up; Esc leaves the inline failure and retry on the scan page.
	exitFailureDialogOpen bool

	// The close-window preference and the last persistence failure. The
	// entry point reports a missing tray entry separately: close-to-tray
	// must not hide the only way back into the app.
	closeBehavior    app.CloseBehavior
	closeBehaviorErr string
	appearance       app.Appearance
	appearanceErr    string
	// trayUnavailable is the tray creation failure the entry point reported;
	// empty while the tray exists. The close option then reads as the fixed
	// stop-and-exit behavior and the first-hide hint never appears.
	trayUnavailable string

	// First-hide hint (P-10/R-18): seen is the persisted acknowledgement,
	// open is the dialog currently on screen, and hideOnDone remembers
	// whether acknowledging it must hide the window (the close path) or only
	// close the dialog (the settings replay).
	trayHintSeen       bool
	trayHintOpen       bool
	trayHintHideOnDone bool
	trayHintErr        string

	// Notification edges, derived from the accepted service snapshots:
	// notifyPrev is the last applied snapshot and notifySessions keeps each
	// session's announcements. The map is deliberately not reset on a
	// session switch: a refused start rolls the service back to the
	// previous session, which must not announce its result twice.
	notifyPrev      app.Snapshot
	notifyPrevKnown bool
	notifySessions  map[scan.ID]*sessionNotifications
	// recordReads maps a workspace load version to its in-flight read, so a
	// result notification created after the load started can wait for the
	// same read and the exit flush can inspect its outcome.
	recordReads map[int64]*recordLoad

	// The auto-update corner's state (update.go); updatesEnabled is cached
	// from Updates at construction — Enabled probes the install location,
	// too costly to repeat every frame, and the answer cannot change
	// within a run. appVersion and devAutoInstall come from the config.
	updates           UpdateSource
	updatesEnabled    bool
	updatesState      updateState
	updatesVersion    string
	updatesNotes      string
	updatesHandle     UpdateHandle
	updatesCheckErr   string
	updatesInstallErr string
	updatesProgress   float64
	// updatesInstallSettled closes after a running install published its
	// outcome, so an explicit exit can wait for MyGo's in-process
	// replacement to finish before quitting. A successful install also
	// raises OnUpdateInstalled before the close, so the restart request
	// precedes the exit's own quit. Nil while no install runs.
	updatesInstallSettled chan struct{}
	appVersion            string
	devAutoInstall        bool

	cache *evidenceCache
}

// New creates the main-window model. It starts no work: Attach connects
// the updater and loads the record history.
func New(cfg Config) *Model {
	if cfg.Service == nil {
		panic("ui: new model: service is nil")
	}
	limit := cfg.EvidenceCacheLimit
	if limit <= 0 {
		limit = evidenceCacheLimit
	}
	closeBehavior := cfg.CloseBehavior
	if closeBehavior != app.CloseBehaviorExit {
		closeBehavior = app.CloseBehaviorHide
	}
	m := &Model{
		cfg:            cfg,
		theme:          newThemeState(),
		source:         cfg.ScanSource,
		page:           pageScan,
		recordTab:      recordTabSummary,
		contentWidth:   1440,
		contentHeight:  900,
		cache:          newEvidenceCache(cfg.Evidence, limit),
		historyRow:     -1,
		historyLoading: true,
		targetChoice:   -1,
		closeBehavior:  closeBehavior,
		appearance:     cfg.Appearance.Normalized(),
		trayHintSeen:   cfg.TrayHintSeen,
	}
	if cfg.Updates != nil {
		m.updates = cfg.Updates
		m.updatesEnabled = cfg.Updates.Enabled()
	}
	m.appVersion = cfg.AppVersion
	m.devAutoInstall = cfg.DevAutoInstall
	m.recordWorkspaceState = newRecordWorkspaceState()
	m.list.Selected = &m.tableSelected
	return m
}

// SetContentSize records the page area for responsive layout. The entry
// point calls it once at ready and again from Window.OnResize. The review
// view has two width profiles — standard (with the 256-DIP item list) and
// compact (the list in the top strip) — but both keep the screenshots and
// the form side by side (09 §2).
func (m *Model) SetContentSize(width, height int) {
	if width <= 0 || height <= 0 {
		return
	}
	if m.contentWidth == width && m.contentHeight == height {
		return
	}
	m.contentWidth, m.contentHeight = width, height
	if m.upd != nil {
		m.upd.Update(func() {})
	}
}

// Attach connects the updater every background result flows through and
// loads the record history. It runs before the first frame that reacts to
// input, from the entry point's ready callback.
func (m *Model) Attach(upd Updater) {
	if upd == nil {
		panic("ui: attach: updater is nil")
	}
	m.upd = upd
	m.loadHistory()
	m.refreshStorage()
	// The preparation checklist is one read-only pass (R-01). It also
	// discovers the target candidates the installed source needs confirmed
	// (P-01), so a fixed-target source skips only the candidate list, not
	// the checklist. P-14's estimate is read once per history change.
	if m.source.Available {
		m.refreshReadiness()
		m.loadDurationEstimate()
	}
}

// update applies fn on the UI thread: in the window through Updater, which
// also redraws. Fail fast when nothing is attached — a model that reacts
// must be attached first.
func (m *Model) update(fn func()) {
	if m.upd == nil {
		panic("ui: background work without an attached updater")
	}
	m.upd.Update(fn)
}

// goAsync runs fn as the model's own background work; tests wait for it
// through Idle. fn itself must not touch model state — it publishes
// through update.
func (m *Model) goAsync(fn func()) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		fn()
	}()
}

// Idle waits until the model's background work settled. View tests use it
// before draining the queued updater.
func (m *Model) Idle() { m.wg.Wait() }

// Apply renders one service snapshot, discarding stale updates: every
// snapshot applies only above the newest applied revision, which the
// service keeps global across sessions. The later delivery of the same
// revision is discarded. A service double that reports no session must not
// erase the session the model already shows. The entry point's
// subscription pump calls it through the window's Update.
func (m *Model) Apply(snap app.Snapshot) {
	// The service's Revision is global across sessions, not per session:
	// a queued delivery older than the newest applied snapshot is stale
	// even when it names another session. Without this comparison a late
	// idle snapshot can undo a busy snapshot the model just read from the
	// service (the install admission reads the authoritative state) and
	// restore a button the service would refuse.
	if snap.Revision <= m.appliedRevision {
		return
	}
	previous, hadPrevious := m.notifyPrev, m.notifyPrevKnown
	m.notifyPrev, m.notifyPrevKnown = snap, true
	prevSession, prevBusy := m.appliedSession, m.prevBusy
	replacedSession := m.priorSession
	m.appliedSession, m.appliedRevision = snap.SessionID, snap.Revision
	m.snap = snap
	m.prevBusy = snap.Busy
	m.observeRescanSnapshot(snap)
	// A service-owned block is the current reason, and a refusal it
	// superseded must not come back once the block clears. Occupied is the
	// placeholder the refused attempt itself published while preparing, not
	// a newer judgement; treating it as one would drop the actual refusal.
	if startBlockSupersedesRefusal(snap.StartBlocked) {
		m.startErr = ""
	}
	// A session that ended before input opened never scanned anything: the
	// page keeps the checklist with the refusal on top (08 §1.2), and the
	// record's summary will say 没有开始 rather than 没有采集到.
	m.notePreparationFailure(snap)
	// A failed exit learns its cause from the authoritative snapshot. The
	// error can be reported before the save-failure delivery arrives, so
	// keep upgrading the classification while the exit is in the failed
	// state.
	if m.exitState == exitFailed && m.snap.SaveError != "" {
		m.exitFailureWasSave = true
	}
	// A save failure that blocked the exit is resolved once the retry
	// persisted the final generation. Return to the idle state; the failed
	// exit is no longer a condition the tray must report.
	if m.exitState == exitFailed && m.exitFailureWasSave &&
		m.snap.SaveError == "" && !m.snap.Busy {
		m.exitState = exitIdle
		m.exitErr = ""
		m.exitFailureWasSave = false
		m.exitFailureDialogOpen = false
	}

	// A new session becomes the open record: the live one, an empty view
	// until its saved generations load (a refused start rolls the service
	// back to the previous session, whose saved record reloads through the
	// growth branch below). Unsaved review input is never thrown away by a
	// scan starting behind the user's back.
	if snap.SessionID != "" && snap.SessionID != prevSession {
		m.priorSession = prevSession
		m.beginSession(string(snap.SessionID), string(replacedSession))
	}
	// The live record's saved count grew: a newer generation is on disk,
	// so reload it while it is the open record (the previous rows stay
	// until the load lands). A dirty live record keeps its snapshot;
	// catchUpLive reloads once it settles. An opened history record stays
	// on screen and loads the live record afresh when the user returns.
	reloadedLive := false
	var finalLoadVersion int64
	// A list-open owns its target until preparation catches this snapshot.
	// Refreshing an old workspace placeholder here would invalidate that
	// read or navigate to details before its final generation is ready.
	pendingLiveOpen := m.historyOpen != nil && m.historyOpen.id == string(snap.SessionID)
	if !pendingLiveOpen && m.rec != nil && m.rec.Live && snap.SessionID != "" &&
		m.rec.ID == string(snap.SessionID) && snap.SavedCount > m.liveSavedShown && !m.deferLiveRecordRead(m.rec.ID) {
		dirtyActive := m.editingDirty() || m.reviewSaving
		if !dirtyActive {
			m.liveSavedShown = snap.SavedCount
			m.reloadRecord(m.rec.ID, true)
			reloadedLive = true
			finalLoadVersion = m.recLoad
		}
	}
	// A session that just wrapped left a durable final record: refresh the
	// history list and, when the saved count did not grow (for example a
	// session with no captured items), reload the live record so its
	// termination and saved revision are the final ones. The idle snapshot
	// at startup loads history once via Attach.
	if prevBusy && !snap.Busy && snap.SessionID != "" {
		if snap.SaveError == "" && snap.Scan.Phase == scan.PhaseEnded && snap.Scan.InputOpened {
			// A preparation-stage refusal never opened input and never
			// operated the game; it remains on the scan page with its cause
			// instead of posing as a completed zero-item scan (08 §1.2).
			if !pendingLiveOpen && m.liveRecordOpen() && !m.editingDirty() && !m.reviewSaving {
				m.openRecordWorkspace()
			}
		}
		m.loadHistory()
		m.refreshStorage()
		m.loadDurationEstimate()
		if !reloadedLive && !pendingLiveOpen {
			if m.rec != nil && m.rec.Live && m.rec.ID == string(snap.SessionID) {
				dirtyActive := m.editingDirty() || m.reviewSaving
				if !dirtyActive {
					m.liveSavedShown = snap.SavedCount
					m.reloadRecord(m.rec.ID, true)
					finalLoadVersion = m.recLoad
				}
			}
		}
	}
	// finalLoadVersion names the workspace load that is already reading the
	// final record; the result notification waits for it and reads the same
	// generation instead of issuing a second read. Zero means no such load
	// is running (another record or page is open), so the notification loads
	// the record itself.
	m.notifySnapshot(previous, hadPrevious, snap, finalLoadVersion)
}

// startBlockSupersedesRefusal reports whether a service block speaks for the
// current state and therefore replaces the last start failure. Quitting, an
// update install and a failed final save outlive the refused attempt.
// Occupied is the placeholder that attempt itself published while preparing,
// so it cannot supersede its own refusal.
func startBlockSupersedesRefusal(block app.StartBlockedReason) bool {
	switch block {
	case app.StartBlockedQuitting, app.StartBlockedUpdateInstall, app.StartBlockedSaveRetry:
		return true
	default:
		return false
	}
}

// beginSession routes a newly started scan into the open record. The new
// live record replaces the shown one unless unsaved input keeps the user
// where they are; a background scan must not discard input. replacedSession
// is the session the previous snapshot replaced; when the new session
// equals it, a refused start rolled the service back to that ended session.
func (m *Model) beginSession(id, replacedSession string) {
	if m.startFailure != "" && m.startFailure != scan.ID(id) {
		m.startFailure = ""
		m.startFailureItem = ""
		m.startFailureCode = ""
		m.startFailureParams = nil
		m.startFailureMessage = ""
		m.startFailureReadinessSerial = 0
	}
	busyEditing := m.reviewSaving || m.editingDirty()
	rolledBack := replacedSession != "" && id == replacedSession
	if busyEditing && m.rec != nil {
		if m.rec.ID == id {
			// A refused start rolled the service back to the record the
			// draft belongs to: keep the editor and make the record live
			// again instead of replacing it.
			m.rec.Live = true
			m.clearReviewNotice()
			return
		}
		// The open record is history now; the new session's record waits
		// until the draft settles so a background scan never discards input.
		m.rec.Live = false
		if rolledBack {
			// The refused start returned to the session that was live
			// before it; no new scan is running, so the notice is stale.
			m.clearReviewNotice()
		} else {
			m.setReviewNotice("新的扫描已开始；保存或放弃当前编辑后可查看本次扫描。")
		}
		return
	}
	m.showRecord(id, true)
}

// ShowLive opens the current (or last) scan's record, after a reopened
// history record replaced it. A fresh live workspace starts a new visit;
// a retained stale workspace first resumes its checkpoint refresh without
// dropping a dirty draft. Another record waits for any draft to settle.
func (m *Model) ShowLive() {
	if m.appliedSession == "" || m.exitState == exitRunning || m.exitState == exitDone {
		return
	}
	m.cancelHistoryOpen()
	if m.liveRecordOpen() && m.recErr == "" {
		m.dropRescanContext()
		m.catchUpLive()
		m.page = pageResults
		// Returning from settings or the records list still starts a new
		// visit: a confirmed-and-stayed row leaves the pending segment and
		// the detail follows the rows the filter shows.
		m.clearRecentlyConfirmed()
		m.settleResultSelection()
		return
	}
	m.requestNavigation(navigationRequest{kind: navOpenRecord, recordID: string(m.appliedSession)})
}

// HistoryEntry is one saved record of the history list, as the reopen flow
// shows it.
type HistoryEntry struct {
	// ID is the record identifier to reopen.
	ID string
	// Label is the date and record identifier the picker and the
	// historyID lookup use.
	Label string

	SavedAt       time.Time
	CapturedCount int64
	Coverage      record.CoverageStatus
	// CoverageExpected is 0 when the record does not know the scope's
	// expected count.
	CoverageExpected int64
	// Termination is the session's first termination trigger; nil for a
	// record whose checkpoint predates the field or never ended.
	Termination *record.Termination
	// Counts is the four-class partition the list's 待处理 and 可导出
	// columns and its conclusion use (app.ItemClassCounts).
	Counts app.ItemClassCounts
	// Interrupted marks a record recovery finished after a crash or a
	// lost process; it is not the still-running session.
	Interrupted bool
	// IncompletePositions is the number of inventory positions the
	// traversal marked degraded. Known is false when the checkpoint carries
	// no per-position conclusions and its scope cannot be read, so zero
	// alone does not mean every position completed.
	IncompletePositions      int
	IncompletePositionsKnown bool
	// PositionOutcomes is the expanded ledger; the partial-rescan wording
	// needs the individual states, not only the degraded count.
	PositionOutcomes []app.PositionOutcome
	// ScanPositions is the declared partial-rescan range (nil for the
	// historical full range); ScanPositionsKnown separates "full" from
	// "the scope cannot be read". RescanOf names the source record.
	ScanPositions      []int
	ScanPositionsKnown bool
	RescanOf           string
	RangeInvalid       bool
	TotalBytes         int64
	// EvidenceFiles and EvidenceBytes are the record's screenshot footprint,
	// shown in the summary's detail area; zero means unknown or no evidence.
	EvidenceFiles int
	EvidenceBytes int64
	Unreadable    bool
}

// loadHistory refreshes the history list from the service off the UI
// thread. The list is ordered newest first here as well as in the service,
// so the first row is always the record a returning user looks for
// (07 §4).
func (m *Model) loadHistory() {
	m.historyLoadSeq++
	seq := m.historyLoadSeq
	m.historyNeedsRefresh = false
	m.historyLoading = true
	m.goAsync(func() {
		records, err := m.cfg.Service.HistoryRecords()
		m.update(func() {
			if seq != m.historyLoadSeq {
				// A newer load owns the list and its loading state.
				return
			}
			m.historyLoading = false
			if err != nil {
				m.historyNeedsRefresh = true
				m.histErr = err.Error()
				return
			}
			m.histErr = ""
			entries := make([]HistoryEntry, 0, len(records))
			for _, info := range records {
				label := info.ID
				if !info.SavedAt.IsZero() {
					label = info.SavedAt.Format("2006-01-02 15:04") + " · " + info.ID
				}
				entries = append(entries, HistoryEntry{
					ID:                       info.ID,
					Label:                    label,
					SavedAt:                  info.SavedAt,
					CapturedCount:            info.CapturedCount,
					Coverage:                 info.Coverage,
					CoverageExpected:         info.CoverageExpected,
					Termination:              info.Termination,
					Counts:                   info.Counts,
					Interrupted:              info.Interrupted,
					IncompletePositions:      info.IncompletePositions,
					IncompletePositionsKnown: info.IncompletePositionsKnown,
					PositionOutcomes:         info.PositionOutcomes,
					ScanPositions:            info.ScanPositions,
					ScanPositionsKnown:       info.ScanPositionsKnown,
					RescanOf:                 info.RescanOf,
					RangeInvalid:             info.RangeInvalid,
					TotalBytes:               info.TotalBytes,
					EvidenceFiles:            info.EvidenceFiles,
					EvidenceBytes:            info.EvidenceBytes,
					Unreadable:               info.Unreadable,
				})
			}
			sort.SliceStable(entries, func(i, j int) bool {
				if !entries[i].SavedAt.Equal(entries[j].SavedAt) {
					return entries[i].SavedAt.After(entries[j].SavedAt)
				}
				return entries[i].ID > entries[j].ID
			})
			m.history = entries
			m.settleHistoryFilterRange()
			labels := m.HistoryLabels()
			if m.histChoice == "" && len(labels) > 0 {
				m.histChoice = labels[0]
			}
			if m.histChoice != "" && !m.hasHistoryLabel(m.histChoice) {
				m.histChoice = ""
			}
		})
	})
}

// hasHistoryLabel reports whether a visible row still carries a label,
// so a filter change cannot leave the picker on a hidden record.
func (m *Model) hasHistoryLabel(label string) bool {
	for _, e := range m.history {
		if e.Label == label && m.historyVisible(e) {
			return true
		}
	}
	return false
}

// settleHistoryFilterRange keeps the DateInput fields on the record
// range while the filter is inactive, and on the newest available days
// once records start over an empty list. An active filter keeps the days
// the user chose, even when a later scan adds records outside it.
func (m *Model) settleHistoryFilterRange() {
	if len(m.history) == 0 {
		m.historyFilterActive = false
		m.historyFilterStart, m.historyFilterEnd = time.Time{}, time.Time{}
		return
	}
	if m.historyFilterActive {
		if m.historyFilterStart.IsZero() || m.historyFilterEnd.IsZero() {
			m.resetHistoryFilter()
		}
		return
	}
	m.historyFilterStart = historyDay(m.oldestHistoryTime())
	m.historyFilterEnd = historyDay(m.newestHistoryTime())
}

func (m *Model) newestHistoryTime() time.Time {
	for _, entry := range m.history {
		if !entry.SavedAt.IsZero() {
			return entry.SavedAt
		}
	}
	return time.Time{}
}

func (m *Model) oldestHistoryTime() time.Time {
	for i := len(m.history) - 1; i >= 0; i-- {
		if !m.history[i].SavedAt.IsZero() {
			return m.history[i].SavedAt
		}
	}
	return time.Time{}
}

// resetHistoryFilter puts the date range back on every record.
func (m *Model) resetHistoryFilter() {
	m.historyFilterActive = false
	m.settleHistoryFilterRange()
}

// clampHistoryFilter keeps the range ordered after a DateInput change; the
// field the user just set wins over the other end.
func (m *Model) clampHistoryFilter(startChanged bool) {
	if !m.historyFilterStart.After(m.historyFilterEnd) {
		return
	}
	if startChanged {
		m.historyFilterEnd = m.historyFilterStart
		return
	}
	m.historyFilterStart = m.historyFilterEnd
}

// historyDay is the local calendar day of t, the granularity of the list's
// date filter.
func historyDay(t time.Time) time.Time {
	y, m, d := t.In(time.Local).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// historyVisible applies the inclusive date range. An inactive filter
// shows every record, including one whose date is unknown.
func (m *Model) historyVisible(entry HistoryEntry) bool {
	if !m.historyFilterActive {
		return true
	}
	if entry.SavedAt.IsZero() {
		return false
	}
	day := historyDay(entry.SavedAt)
	return !day.Before(m.historyFilterStart) && !day.After(m.historyFilterEnd)
}

func (m *Model) visibleHistory() []HistoryEntry {
	out := make([]HistoryEntry, 0, len(m.history))
	for _, entry := range m.history {
		if m.historyVisible(entry) {
			out = append(out, entry)
		}
	}
	return out
}

// HistoryLabels returns the visible history labels for the picker.
func (m *Model) HistoryLabels() []string {
	entries := m.visibleHistory()
	labels := make([]string, len(entries))
	for i, e := range entries {
		labels[i] = e.Label
	}
	return labels
}

// OpenHistory opens the chosen record in the record workspace. The record
// of the current scan and the same record reopened here are one workspace:
// reopening it keeps its filters, selection and unsaved edit.
func (m *Model) OpenHistory() {
	id := m.historyID(m.histChoice)
	if id == "" || m.exitState == exitRunning || m.exitState == exitDone {
		return
	}
	m.openRecord(id)
}

// openRecord routes the records list and the live-session entry into the
// one record workspace. The record already on screen keeps its filters,
// selection, scroll and unsaved edit; another record waits for the editor
// to settle before it replaces the workspace.
func (m *Model) openRecord(id string) {
	if id == "" || m.Exiting() || m.recordDeletionRunning(id) {
		return
	}
	if m.historyOpen != nil || m.exitIntent != exitIntentNone || m.navPrompt != nil {
		return
	}
	if m.reviewSaving {
		m.reviewErr = "正在保存，完成前不能切换。"
		return
	}
	if m.recordIsReady(id) {
		m.dropRescanContext()
		m.page = pageResults
		// Entering from the list is a new visit: the previous visit's
		// confirmed-and-stayed rows leave the pending segment, so the
		// selection is checked against the rows the filters still show.
		// Everything else — the segment, set/slot facets, a still visible
		// selection, scroll and the unsaved edit — stays.
		m.clearRecentlyConfirmed()
		m.settleResultSelection()
		return
	}
	m.requestNavigation(navigationRequest{kind: navOpenRecord, recordID: id})
}

// performOpenRecord is the navigation action behind OpenHistory and
// ShowLive. The entry checks keep a record already on screen in place, so
// this action always replaces the workspace and loads from disk; it also
// retries a record whose previous load failed.
func (m *Model) performOpenRecord(id string, exportAfterLoad bool) {
	if id == "" || m.recordDeletionRunning(id) {
		return
	}
	m.dropRescanContext()
	if m.displayPage() == pageHistory {
		m.beginHistoryOpen(id, m.recordIsLive(id), exportAfterLoad)
		return
	}
	m.page = pageResults
	if exportAfterLoad {
		m.exportAfterLoadID = id
	} else {
		m.exportAfterLoadID = ""
	}
	live := m.recordIsLive(id)
	m.showRecord(id, live)
	m.recordTab = recordTabSummary
	if live {
		// The loaded generation is the latest this snapshot knows of;
		// growth beyond it reloads through Apply or catchUpLive.
		m.liveSavedShown = m.snap.SavedCount
	}
	m.reloadRecord(id, live)
}

func (m *Model) historyID(label string) string {
	for _, e := range m.visibleHistory() {
		if e.Label == label {
			return e.ID
		}
	}
	return ""
}

// selectedSeq returns the selected row's capture sequence, 0 for none.
func (m *Model) selectedSeq() int64 {
	if m.rec == nil || m.selected < 0 || m.selected >= len(m.rec.Rows) {
		return 0
	}
	return m.rec.Rows[m.selected].Seq
}

// Start begins a scan: a fresh request identity per attempt, reused until
// the service answered, so repeated clicks cannot start two sessions. The
// click only schedules the call; the outcome arrives through update and
// the service's snapshots. A source that discovers targets starts only the
// candidate the user confirmed.
func (m *Model) Start() {
	if !m.canStart() {
		return
	}
	m.cancelHistoryOpen()
	m.page = pageScan
	if m.startReqID == "" {
		m.startSerial++
		m.startReqID = "ui-" + strconv.Itoa(m.startSerial)
	}
	m.startErr = ""
	reqID := m.startReqID
	rescanIntent := m.pendingRescan
	var rescan *app.RescanRequest
	if m.pendingRescan != nil && !m.pendingRescan.blocked {
		m.pendingRescan.retryNotice = ""
		request := m.pendingRescan.request()
		rescan = &request
	}
	req := app.StartRequest{ID: reqID, Target: m.chosenTarget(), Rescan: rescan}
	m.goAsync(func() {
		outcome, err := m.cfg.Service.Start(req)
		m.update(func() {
			if m.startReqID != reqID {
				// A newer request owns the state; a late answer must not
				// clear its identity, error or rescan intent.
				return
			}
			m.startReqID = ""
			staleRescan := req.Rescan != nil && m.pendingRescan != rescanIntent
			m.observeRescanStartResult(rescanIntent, req, outcome, err)
			if staleRescan {
				return
			}
			if err != nil {
				// A service block that outlives this attempt is newer than the
				// refusal and replaces it. Occupied is this attempt's own
				// placeholder, so the refusal behind it is still this start's
				// outcome and must be kept.
				if !startBlockSupersedesRefusal(m.snap.StartBlocked) {
					m.startErr = err.Error()
					if m.source.TargetSelection {
						// The installed UI shows past-event copy; the raw error
						// stays in the diagnostic log for most refusals. An
						// update-install refusal is not logged (follow-up #126).
						m.startErr = startErrorText(err)
					}
				}
				// The refused start may be a window that vanished
				// between confirmation and start: refresh the checklist so
				// the stale candidate cannot be chosen again. The automatic
				// pass only re-enumerates; the refusal stays until a user
				// action clears it.
				if m.source.TargetSelection {
					m.refreshReadiness()
				}
			}
		})
	})
}

// canStart says whether the start button is usable: a source must be
// wired, the read-only checklist must have loaded with no known-unsatisfied
// row (an unknown row still lets the session's full precheck decide), a
// discovery source must have a confirmed candidate, no start may be in
// flight, no session may hold the active slot, the process may not be
// exiting, and no update may be installing or done and about to restart — a
// scan just begun would be cut short by it.
func (m *Model) canStart() bool {
	return m.source.Available && m.readinessLoaded && !m.readinessBlocked() &&
		m.targetReady() && m.startReqID == "" && !m.snap.Busy && m.snap.SaveError == "" &&
		m.snap.StartBlocked == app.StartBlockedNone && !m.rescanStartBlocked() &&
		!m.rescanAwaitingSnapshot() &&
		m.exitState == exitIdle && !m.updateRestartImminent()
}

// updateRestartImminent reports whether an update is downloading or has
// installed and the restart is due: the model stops offering scans for
// the rest of the run.
func (m *Model) updateRestartImminent() bool {
	return m.updatesState == updateInstalling || m.updatesState == updateInstalled
}

// Stop requests the idempotent user stop of the active session. A start
// request already in flight has no Busy snapshot yet, but the service has
// already placed its placeholder session; stop it too so the request
// cannot begin collecting behind a disabled button.
func (m *Model) Stop() {
	if !m.snap.Busy && m.startReqID == "" {
		return
	}
	m.goAsync(func() { m.cfg.Service.Stop() })
}

// RetrySave re-attempts the failed persistence the progress area shows.
func (m *Model) RetrySave() {
	if m.snap.SaveError == "" {
		return
	}
	m.goAsync(func() { _ = m.cfg.Service.RetrySave() })
}

// CloseBehavior returns the current close-window preference. The entry
// point reads it on the UI thread to decide between hiding the window and
// running the explicit-exit wrap-up.
func (m *Model) CloseBehavior() app.CloseBehavior {
	if m.closeBehavior == app.CloseBehaviorExit {
		return app.CloseBehaviorExit
	}
	return app.CloseBehaviorHide
}

// SetCloseBehavior applies and persists the close-window preference. The
// change takes effect immediately even when persistence fails; the failure
// is shown next to the setting so the user knows it will not survive a
// restart. The save is a small file write, deliberately synchronous: it
// finishes before the user can quit, so no settings write can outlive the
// data-root occupancy the exit wrap-up releases.
func (m *Model) SetCloseBehavior(behavior app.CloseBehavior) {
	if behavior != app.CloseBehaviorExit {
		behavior = app.CloseBehaviorHide
	}
	if behavior == m.closeBehavior {
		return
	}
	m.closeBehavior = behavior
	m.closeBehaviorErr = ""
	if m.cfg.SaveCloseBehavior == nil {
		return
	}
	if err := m.cfg.SaveCloseBehavior(behavior); err != nil {
		m.closeBehaviorErr = "保存设置失败：" + err.Error()
	}
}

// Exiting reports whether an explicit exit is running or already settled.
// The window's close handler must not turn that exit into a hide.
func (m *Model) Exiting() bool {
	return m.exitState == exitRunning || m.exitState == exitDone
}

// PrepareRestore is the restore entry every route uses (tray, Dock, second
// instance, deep links): an active session is stopped before the window
// becomes interactive again. It never starts a scan. The stop is the same
// idempotent request as the window's stop button; saving continues after
// it.
//
// The request is issued synchronously, unlike the stop button's background
// call: the entry point shows the window right after this returns, and
// Service.Stop only takes the service lock and closes input permission — it
// does not wait for collection, recognition or a save. An accepted start
// still in preparation has no Busy snapshot yet, so the in-flight request
// is stopped too (the service records it and applies it at commit).
func (m *Model) PrepareRestore() {
	if !m.snap.Busy && m.startReqID == "" {
		return
	}
	m.cfg.Service.Stop()
}

// savedExitResults answers the exit-failure copy from the notification's
// own facts. The open record is used only when it belongs to the failed
// session, so an unrelated history record cannot lend it a result.
func (m *Model) savedExitResults() bool {
	var rec *record.Recovery
	if m.recData != nil && m.snap.SessionID != "" &&
		m.recData.Checkpoint.Session.SessionID == string(m.snap.SessionID) {
		rec = m.recData
	}
	return snapshotHasSavedResults(m.snap, rec)
}

// LifecycleStatus renders the tray/menu bar state from the authoritative
// snapshot and the exit flow.
func (m *Model) LifecycleStatus() LifecycleStatus {
	switch {
	case m.exitState == exitRunning:
		return LifecycleStatus{Text: "收尾中", Busy: false}
	case m.snap.SaveError != "":
		// The authoritative snapshot, not the last exit attempt: a retry
		// that persisted the conditional result clears the failure and the
		// tray must stop claiming the result is unsaved.
		return LifecycleStatus{Text: "保存失败", Busy: m.snap.Busy && !m.Exiting()}
	case m.exitState == exitFailed:
		// Results are saved; only the teardown did not finish. The tray must
		// not suggest a retry that the service caches as the same error.
		return LifecycleStatus{
			Text:              "退出失败",
			Busy:              false,
			ExitCleanupFailed: !m.exitFailedFromSave(),
			ExitResultsSaved:  m.savedExitResults(),
		}
	case m.snap.Busy || m.startReqID != "":
		if m.snap.Busy && wrappingUp(m.snap.Scan.Phase) {
			return LifecycleStatus{Text: "收尾中", Busy: false}
		}
		return LifecycleStatus{Text: "扫描中", Busy: true}
	default:
		return LifecycleStatus{Text: "就绪", Busy: false}
	}
}

// wrappingUp reports the phases where collection is over and only the
// final save remains. The service keeps Busy true until that save settles.
func wrappingUp(phase scan.Phase) bool {
	return phase == scan.PhaseFinalizing || phase == scan.PhaseEnded
}

// SetTrayUnavailable records that the tray/menu bar entry could not be
// created. Hiding then has no way back, so the close path falls back to the
// explicit-exit wrap-up; the settings page shows that fixed option and the
// reason, and the first-hide hint never appears.
func (m *Model) SetTrayUnavailable(reason string) {
	m.trayUnavailable = reason
}

// TrayUnavailable reports the tray creation failure, empty while the entry
// exists.
func (m *Model) TrayUnavailable() string { return m.trayUnavailable }

// FirstHideHintDue reports whether closing would hide the window before
// the first-hide hint was acknowledged.
func (m *Model) FirstHideHintDue() bool {
	return !m.trayHintSeen
}

// ShowFirstHideHint opens the hint before a close hides the window. The
// acknowledgement then hides the window; a dismissal with Esc only closes
// the dialog.
func (m *Model) ShowFirstHideHint() {
	m.trayHintOpen = true
	m.trayHintHideOnDone = true
	m.trayHintErr = ""
}

// ShowTrayHint reopens the hint from settings without hiding the window
// afterwards.
func (m *Model) ShowTrayHint() {
	m.trayHintOpen = true
	m.trayHintHideOnDone = false
	m.trayHintErr = ""
}

// trayHintDismissed handles Escape or a backdrop press: it closes the
// dialog without acknowledging or hiding.
func (m *Model) trayHintDismissed() {
	m.trayHintOpen = false
	m.trayHintHideOnDone = false
}

// acknowledgeTrayHint records the acknowledgement and, on the close path,
// hides the window. A failed settings write does not block the hide; the
// next launch shows the hint again and settings reports the error.
func (m *Model) acknowledgeTrayHint() {
	m.trayHintOpen = false
	hide := m.trayHintHideOnDone
	m.trayHintHideOnDone = false
	if !m.trayHintSeen {
		m.trayHintSeen = true
		if m.cfg.SaveTrayHintSeen != nil {
			if err := m.cfg.SaveTrayHintSeen(true); err != nil {
				m.trayHintErr = "保存设置失败：" + err.Error()
			}
		}
	}
	// A quit request can arrive while the hint is open and leave its unsaved
	// dialog waiting. Hiding now would put that prompt behind the tray icon
	// and swallow the exit; keep the window so the user can answer it
	// (PR-18, 09 §4.1). A failed cleanup is not such a prompt: with
	// close-to-tray the close still hides, and the tray restores it.
	if hide && m.navPrompt == nil && !m.Exiting() && m.cfg.HideToTray != nil {
		m.cfg.HideToTray()
	}
}

// AllowClose reports whether the window may close now. Every explicit-exit
// ask starts or joins the wrap-up and refuses the close; a dirty editor or
// an in-flight review save is settled through the ordinary prompt first.
// A failed final save keeps the window with its retry; after a non-save
// teardown failure the ask reopens the failure dialog, except for the tray's
// 仍然退出 path, which settles directly after the same editor guards. A
// completed wrap-up allows every later ask.
//
// This is the explicit-exit path, used by the window close when the user
// chose close-to-exit, and by every quit event regardless of the close
// preference. The close-to-tray default must not call it.
func (m *Model) AllowClose() bool {
	switch m.exitState {
	case exitDone:
		return true
	case exitRunning:
		return false
	}
	m.requestExit(false)
	return false
}

// ExitAnyway is the tray's 仍然退出 action. It takes the settled exit path
// after the ordinary unsaved-input and save-in-flight guards. The failure
// dialog's 仍然退出 button uses the same method (PR-19b, decision 2).
func (m *Model) ExitAnyway() {
	if m.exitState != exitFailed || m.exitFailedFromSave() {
		return
	}
	m.requestExit(true)
}

// requestExit records the exit intent, then settles the editor through its
// ordinary save/discard prompt. The intent lives outside the prompt so a
// navigation prompt cannot swallow a quit and a successful in-flight save
// can continue it. An exit prompt replaces a non-exit prompt; a second quit
// may only upgrade normal to force, never downgrade 仍然退出.
func (m *Model) requestExit(force bool) {
	if m.exitState == exitRunning || m.exitState == exitDone {
		return
	}
	if force {
		m.exitIntent = exitIntentForce
	} else if m.exitIntent == exitIntentNone {
		m.exitIntent = exitIntentNormal
	}
	m.cancelHistoryOpen()
	if m.navPrompt != nil {
		if m.navPrompt.kind != navExit {
			m.navPrompt = &navigationRequest{kind: navExit}
			m.compactListOpen = false
			m.compactListFocusRequested = false
		}
		if m.reviewSaving {
			m.reviewErr = "正在保存，完成前不能退出。"
		}
		m.exitFailureDialogOpen = false
		return
	}
	req := &navigationRequest{kind: navExit}
	if m.reviewSaving {
		m.reviewErr = "正在保存，完成前不能退出。"
		m.navPrompt = req
		m.exitFailureDialogOpen = false
		return
	}
	if m.editingDirty() {
		m.navPrompt = req
		m.exitFailureDialogOpen = false
		return
	}
	m.continueExit()
}

// continueExit consumes the exit intent after the editor settled. A generic
// quit during a non-save teardown failure only reopens the dialog; the
// tray/dialog 仍然退出 takes the settled exit path.
func (m *Model) continueExit() {
	intent := m.exitIntent
	if intent == exitIntentNone {
		return
	}
	m.exitIntent = exitIntentNone
	m.navPrompt = nil
	if m.exitState == exitFailed && !m.exitFailedFromSave() {
		if intent == exitIntentForce {
			m.exitAnyway()
			return
		}
		m.exitFailureDialogOpen = true
		return
	}
	m.beginExit()
}

// continueExitAfterSave reports whether a settled review save consumed a
// pending exit. It runs before a navigation's after callback because the
// exit owns the application, not the discarded prompt target.
func (m *Model) continueExitAfterSave() bool {
	if m.exitIntent == exitIntentNone {
		return false
	}
	m.continueExit()
	return true
}

// applyLatestSnapshot applies the service's authoritative snapshot before an
// exit decision that must not depend on the subscription pump's delivery
// order. The later delivery of the same revision is discarded. A service
// double that reports no session must not erase the session the model
// already shows.
func (m *Model) applyLatestSnapshot() {
	latest := m.cfg.Service.Snapshot()
	if latest.SessionID == "" && m.snap.SessionID != "" {
		return
	}
	m.Apply(latest)
}

// beginExit starts the explicit-exit wrap-up. It runs once the editor is
// settled (or absent).
func (m *Model) beginExit() {
	if m.exitState == exitRunning || m.exitState == exitDone {
		return
	}
	m.edit = nil
	m.navPrompt = nil
	m.exitIntent = exitIntentNone
	// The exit progress owns the window: an earlier hint or export dialog
	// would otherwise stack under it, with buttons the user cannot reach.
	m.trayHintOpen = false
	m.trayHintHideOnDone = false
	m.pendingNotificationRecordID = ""
	m.closeExportDialog()
	m.exitState = exitRunning
	m.exitErr = ""
	m.exitFailureDialogOpen = false
	// The session must stop operating the game as soon as the exit is
	// accepted, but this callback must not wait for the service's lock: a
	// cleanup or save retry can hold it through disk work. The background
	// exit closes admission and input first, then waits for a started
	// update install or export — MyGo's Windows install replaces the
	// executable in process and the export writes a file from its worker,
	// so quitting during either can truncate it. Quit joins the final
	// save only after those waits. All of it runs on this goroutine,
	// never on the UI thread: the completion closures — the install's
	// OnUpdateInstalled among them — are delivered through the UI thread,
	// and waiting there would deadlock the exit against the very work it
	// is waiting for.
	installSettled, exportSettled := m.updatesInstallSettled, m.exportSettled
	m.goAsync(func() {
		m.cfg.Service.PrepareExplicitExit()
		if installSettled != nil {
			<-installSettled
		}
		if exportSettled != nil {
			<-exportSettled
		}
		err := m.cfg.Service.Quit()
		m.update(func() {
			// Quit's own update can be posted before the subscription pump's
			// final snapshot. Read the authoritative snapshot first so both
			// the failure classification and the pending result see the end.
			m.applyLatestSnapshot()
			if err != nil {
				m.exitState = exitFailed
				m.exitFailureWasSave = m.snap.SaveError != ""
				m.exitErr = err.Error()
				m.exitFailureDialogOpen = true
				if m.cfg.OnExitFailed != nil {
					m.cfg.OnExitFailed()
				}
				return
			}
			m.finishExit()
		})
	})
}

// finishExit runs the settled exit path exactly once. Service.Quit's
// teardown may have failed, but once the user chooses 仍然退出 the process
// must end through the same callback as a successful exit (PR-19b, item 13).
func (m *Model) finishExit() {
	m.exitState = exitDone
	m.exitIntent = exitIntentNone
	m.exitFailureDialogOpen = false
	// The entry point quits the application from OnExitSettled and then
	// stops delivering queued updates. A result notification still waiting
	// for its record must be settled first, or the first segment stays on
	// screen and the promise to notify again is never kept.
	m.flushResultsBeforeExit()
	if m.cfg.OnExitSettled != nil {
		m.cfg.OnExitSettled()
	}
}

// exitAnyway is the dialog's 仍然退出 action. It is only valid when the
// failed exit was not a final-save failure; a save failure must keep the
// retry path and never allow bypassing the unsaved result.
func (m *Model) exitAnyway() {
	if m.exitState != exitFailed || m.exitFailedFromSave() || m.reviewSaving || m.editingDirty() {
		return
	}
	m.finishExit()
}
