package ui

import (
	"github.com/LoTwT/youkai/internal/app"
	"github.com/LoTwT/youkai/internal/scan"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/lucide"
)

// Page is the shell's destination. The navigation rail has exactly three:
// scan, records and settings (design 07 §3.1). Scan is the only place a
// scan starts and where its live progress shows; record results are the
// records destination's drill-down level, not a fourth destination.
//
// pageResults is the opened record workspace and pageHistory its parent
// list; the rail highlights the records destination for both.
type Page int

const (
	pageScan Page = iota
	pageResults
	pageHistory
	pageSettings
)

// The navigation rail's fixed metrics: 160/128-DIP sidebar with horizontal items and a
// 20-DIP icon, settings pinned to the bottom (design 07 §3.1, wireframe 01).
const (
	navRailWidth     = 160
	navRailItemWidth = 136
)

var (
	scanIcon     = lucide.ScanLine()
	recordsIcon  = lucide.Files()
	settingsIcon = lucide.Settings()
)

// displayPage is the destination the shell renders. The page starts on
// scan (the zero value), never on a record or the records list: startup
// always lands on the scan page (design 07 §4).
func (m *Model) displayPage() Page {
	switch m.page {
	case pageScan, pageResults, pageHistory, pageSettings:
		return m.page
	default:
		return pageScan
	}
}

// viewPages is the shell: the 160/128-DIP navigation sidebar, the current page's
// body, fixed page actions and guarded dialogs.
func (m *Model) viewPages(c *ui.Context) {
	tok := m.applyTheme(c)
	t := c.Theme()
	page := m.displayPage()
	if page != m.lastPage {
		if page == pageHistory {
			// Entering the list puts the keyboard on its first row (08 §5).
			m.historyFocusPending = true
		}
		if page == pageSettings {
			// Entering settings puts the keyboard on the first real control,
			// unless the disk-space entry asked for the storage section.
			m.settingsFocusPending = true
		}
		if m.lastPage == pageSettings && page != pageSettings {
			m.leaveSettingsPage()
		}
		m.lastPage = page
	}
	if page == pageScan {
		// Entering the scan page applies the ten-second freshness rule; a
		// focus or timer event also triggers it while the page stays open.
		m.refreshReadinessIfStale()
	}
	if page != pageResults || m.recordTab != recordTabItems {
		// The pending segment's just-confirmed markers belong to the item
		// browser's current visit; the summary and other destinations
		// refresh it. The browse guard protects only that bar's reused
		// position, so leaving the item browser ends it too.
		m.clearRecentlyConfirmed()
		m.clearReviewBrowseGuard()
	}
	if page != pageHistory {
		// The row menu only exists on the records list; leaving it must not
		// leave an open menu to reappear on the next visit.
		m.historyMenuOpen = false
	}

	ui.Row(c).Fill().Background(tok.SurfaceContent).Children(func() {
		m.navRail(c, t, tok)
		body := ui.Column(c).Grow(1).FillHeight()
		if page == pageHistory {
			// Allocate the records viewport from the window, not the
			// table's intrinsic column width; the table owns overflow.
			body.Basis(0).MinWidth(0)
		}
		body.Children(func() {
			m.pageBody(c, t, tok)
			m.reviewNoticePage(c, t)
		})
	})
	m.exportDialogView(c, t)
	m.rescanDialogView(c, t)
	m.slotMergeDialogView(c, t)
	m.navigationPrompt(c, t)
	m.trayHintDialogView(c, t)
	m.exitDialogView(c, t)
	// The page records text focus as it builds, and a click in the same
	// frame can hand keyboard ownership over to a dialog.
	if !m.pageShortcutsBlocked() {
		m.registerPageShortcuts(c)
		if m.displayPage() == pageResults && m.recordTab == recordTabItems {
			m.registerResultsShortcuts(c)
		}
	}
}

// navRail is the three-destination rail: icon to the left of its label, the active
// destination with the accent-soft face, and settings pinned to the
// bottom. The rail is built first, so Tab reaches it before any page
// content; inside it Up and Down move the focus between the destinations
// and Enter visits them (design 09 §4.4).
func (m *Model) navRail(c *ui.Context, t *ui.Theme, tok *Tokens) {
	page := m.displayPage()
	railWidth := m.railWidth()
	const railInset, itemInset, brandIconSize, brandGap = 12, 4, 32, 8
	ui.Column(c).Width(railWidth).Shrink(0).FillHeight().Background(tok.SurfaceContent).
		Padding(m.pagePadding(), railInset, m.pagePadding()).Gap(pageHeaderGap).Children(func() {
		ui.Row(c).Height(pageHeaderMinHeight(t)).Shrink(0).Padding(0, 0, 0, itemInset).Gap(brandGap).AlignItems(ui.Center).Children(func() {
			wordmarkWidth := railWidth - 2*railInset - itemInset
			if m.cfg.AppIcon != nil {
				ui.Image(c, m.cfg.AppIcon).Size(brandIconSize, brandIconSize).Fit(ui.Contain).Shrink(0)
				wordmarkWidth -= brandIconSize + brandGap
			}
			wordmark := ui.Span{Text: "Youkai", Size: t.FontSize * 20 / 14, Weight: 600}
			limit := max(1, wordmarkWidth-1)
			for range 4 {
				width, _ := c.MeasureText(0, wordmark)
				if width <= limit {
					break
				}
				wordmark.Size *= (limit - 0.5) / width
			}
			ui.Text(c, wordmark.Text).FontSize(wordmark.Size).FontWeight(wordmark.Weight).SingleLine()
		})
		ui.Column(c).Grow(1).FillWidth().Gap(6).FocusGroup(ui.Vertical).Children(func() {
			m.navRailItem(c, t, tok, "扫描", scanIcon, page == pageScan, false, m.showScanDestination)
			m.navRailItem(c, t, tok, "记录", recordsIcon, page == pageResults || page == pageHistory, false, m.showRecordsDestination)
			ui.Box(c).Grow(1)
			m.navRailItem(c, t, tok, "设置", settingsIcon, page == pageSettings, m.updateDotVisible(), m.showSettingsDestination)
		})
	})
}

// navRailItem is one rail destination. The active item carries the
// accent-soft face and the accent foreground, and its ref lets F6 return
// the keyboard to the rail.
func (m *Model) navRailItem(c *ui.Context, t *ui.Theme, tok *Tokens, label string, icon *ui.SVG, active, showDot bool, action func()) {
	bg, fg := tok.SurfaceContent, tok.TextPrimary
	if active {
		bg, fg = tok.NavActive, tok.NavActiveText
	}
	item := ui.ButtonBase(c).Label(label).Background(bg).TextColor(fg).Border(0, ui.Transparent).
		Radius(controlRadius).Width(m.railWidth()-24).MinHeight(max(44, t.FontSize*1.5+16)).Padding(0, 4)
	if item.Hovered() {
		item.Background(tok.SurfaceHover)
	}
	if item.Pressed() {
		item.Background(tok.SurfacePressed)
	}
	if active {
		item = item.Bind(&m.railActiveRef)
	}
	if item.Clicked() {
		action()
	}
	item.Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Row(c).Size(32, 24).Center().Shrink(0).Children(func() {
				ui.Icon(c, icon).Size(20, 20).TextColor(fg)
			})
			ui.Text(c, label).FontSize(t.FontSize * 15 / 14).FontWeight(600).TextColor(fg).SingleLine()
			if showDot {
				updateDot(c, t, tok)
			}
		})
	})
}

// showScanDestination opens the scan page. Scan is the only destination
// that starts a scan and shows its live progress; a record, live or
// reopened, is read in the records destination.
func (m *Model) showScanDestination() {
	if m.displayPage() == pageScan {
		return
	}
	m.navigatePage(pageScan)
}

// showRecordsDestination opens the records destination. An already open
// workspace stays where it is; from another destination, the record the
// user was reading comes back with its view state, and otherwise the whole
// list opens.
func (m *Model) showRecordsDestination() {
	switch m.displayPage() {
	case pageHistory, pageResults:
		return
	}
	if m.rec != nil && m.rec.ID != "" {
		if !m.rec.Live {
			// A reopened history record returns to its workspace.
			m.openRecord(m.rec.ID)
			return
		}
		if !m.snap.Busy && m.snap.Scan.Phase == scan.PhaseEnded &&
			m.appliedSession != "" && m.exitState != exitRunning && m.exitState != exitDone {
			// A finished session is a saved record; a running one belongs to
			// the scan page, so the records destination opens the list.
			m.ShowLive()
			return
		}
	}
	m.navigatePage(pageHistory)
}

// showSettingsDestination routes settings through the same draft guard as
// the record destinations, so leaving a dirty item prompts instead of
// dropping its input.
func (m *Model) showSettingsDestination() {
	m.navigatePage(pageSettings)
}

// navigatePage switches destinations after the active editor settles.
func (m *Model) navigatePage(page Page) {
	if m.displayPage() == page {
		return
	}
	m.requestNavigation(navigationRequest{kind: navPage, page: page})
}

func (m *Model) pageBody(c *ui.Context, t *ui.Theme, tok *Tokens) {
	switch m.displayPage() {
	case pageResults:
		m.recordWorkspace(c, t)
	case pageHistory:
		ui.Column(c).Grow(1).FillHeight().MinHeight(0).Padding(m.pagePadding(), m.pagePadding(), m.pagePadding(), m.pageLeftPadding()).Gap(pageHeaderGap).Children(func() { m.historyPage(c, t) })
	case pageSettings:
		ui.Column(c).Grow(1).FillHeight().MinHeight(0).Padding(m.pagePadding(), m.pagePadding(), m.pagePadding(), m.pageLeftPadding()).Gap(pageHeaderGap).Children(func() {
			pageHeader(c).Children(func() { pageTitle(c, "设置") })
			m.settingsPage(c, t)
		})
	default:
		ui.Column(c).Grow(1).FillHeight().MinHeight(0).Padding(m.pagePadding(), m.pagePadding(), m.pagePadding(), m.pageLeftPadding()).Gap(pageHeaderGap).Children(func() {
			m.scanHeader(c, t)
			contentPanel(c, tok).Children(func() {
				// Auto margins center short content. The scroll view shrinks when
				// the checklist needs more space than the panel can provide.
				ui.Scroll(c).Shrink(1).MinHeight(0).FillWidth().Margin(ui.Auto, 0).Children(func() {
					ui.Column(c).FillWidth().Padding(panelInset).Gap(16).Children(func() {
						m.scanArea(c, t, tok)
						if m.exitState != exitIdle {
							m.exitArea(c, t)
						}
					})
				})
				m.pageActions(c, t, tok)
			})
		})
	}
}

// pageActions is the scan page's bottom action bar: the start facts on the
// left, the current reason and the last start failure beside 开始扫描 on the
// right, or 停止扫描 while a session runs. The bar takes its content height
// instead of a fixed one so the minimum window keeps every line and the
// button visible (08 §1.3; v5 removes the estimate).
func (m *Model) pageActions(c *ui.Context, t *ui.Theme, tok *Tokens) {
	if m.displayPage() != pageScan || (m.snap.Busy && m.snap.Scan.Phase == scan.PhaseFinalizing) {
		return
	}
	ui.Divider(c)
	ui.Row(c).Background(tok.SurfaceHeader).Padding(panelInset).
		AlignItems(ui.Center).Gap(t.Space(3)).Children(func() {
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(t.Space(0.5)).Children(func() {
			if !m.snap.Busy || m.snap.Scan.Phase == scan.PhasePreparing {
				ui.Text(c, "中途停止 "+shortcutStopScan).FontSize(t.FontSize * 12 / 14).TextColor(t.TextMuted)
				ui.Text(c, "点开始后 30 秒内保持游戏在前台，扫描期间不要操作游戏").FontSize(t.FontSize * 12 / 14).TextColor(t.TextMuted)
			} else if m.snap.Scan.Phase == scan.PhaseCapturing {
				ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() { ui.Text(c, "停止热键").FontWeight(600); keycaps(c, shortcutStopScan) })
				ui.Text(c, "点击窗口本身也会让游戏失焦而停止").FontSize(t.FontSize * 12 / 14).TextColor(t.TextMuted)
			}
		})
		if m.snap.Busy || m.startReqID != "" {
			button := primaryButton(c, "停止扫描").Bind(&m.scanActionRef)
			if button.Clicked() {
				m.Stop()
			}
			return
		}
		reason := m.scanStartBlockedReason()
		failure := m.scanStartFailureLine()
		if reason != "" || failure != "" {
			// The current reason and the past failure are separate slots:
			// both may show at once, and each may wrap inside the bar.
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(t.Space(0.5)).AlignItems(ui.End).Children(func() {
				if reason != "" {
					ui.Text(c, reason).TextColor(t.TextMuted).FontSize(t.FontSize * 0.9)
				}
				if failure != "" {
					ui.Text(c, failure).TextColor(t.Danger).FontSize(t.FontSize * 0.9)
				}
			})
		}
		button := primaryButton(c, "开始扫描").Disabled(!m.scanStartReady()).Bind(&m.scanActionRef)
		if button.Clicked() {
			m.requestScanStart()
		}
		if m.scanStartReady() && m.readinessFocus && m.readinessFocusStart {
			button.Focus()
			m.readinessFocus = false
			m.readinessFocusStart = false
		}
	})
}

// reviewNoticePage keeps the last review outcome visible when the item
// action bar is not on screen: the summary, the records list and settings
// must not hide that a saved modification went back to review (08 §3.4,
// 09 §4.1). The item browser shows the same line in its action bar.
func (m *Model) reviewNoticePage(c *ui.Context, t *ui.Theme) {
	if m.reviewNotice == "" || m.displayPage() == pageScan {
		return
	}
	// The item browser shows the same line in its action bar, which needs a
	// row and not the finished-review empty state. A failed record load
	// replaces that bar with the error, so the notice must move to the page
	// level instead of being suppressed (PR-19b round 2).
	if m.displayPage() == pageResults && m.recordTab == recordTabItems && m.recErr == "" &&
		m.selectedRow() != nil && !(m.filter == resultFilterPending && m.reviewSettled()) {
		return
	}
	ui.Row(c).Padding(t.Space(1.5), t.Space(3)).Children(func() {
		ui.Text(c, m.reviewNotice).FontSize(t.FontSize * 0.85).TextColor(t.TextMuted)
	})
}

// pageStatusBar is the window's bottom status line: the page's conclusion
// on the left and the keys that work there on the right.
func (m *Model) pageStatusBar(c *ui.Context, t *ui.Theme) {
	ui.Row(c).Background(t.Surface).Padding(t.Space(2), t.Space(3)).Children(func() {
		ui.Text(c, m.pageStatusText()).TextColor(t.TextMuted).FontSize(t.FontSize * 0.85)
		ui.Box(c).Grow(1)
		if shortcuts := m.statusShortcutText(); shortcuts != "" {
			ui.Text(c, shortcuts).TextColor(t.TextMuted).FontSize(t.FontSize * 0.85)
		}
	})
}

// statusShortcutText names only the keys this build registers for the
// current page. Every label comes from shortcut_text.go, so the interface
// shows one platform's notation.
func (m *Model) statusShortcutText() string {
	switch m.displayPage() {
	case pageResults:
		// The review keys belong to the item browser; the summary has no
		// list and names none of them.
		if m.recordTab == recordTabItems {
			return m.resultShortcutText()
		}
	case pageScan:
		// The bottom action bar already names the stop hotkey; 09 §5.3 keeps further shortcut hints out of the page.
		return ""
	}
	// The records list names no keys: 09 §5.3 keeps shortcut hints out of
	// the interface text.
	return ""
}

// scanStartBlockedReason names why the start button is unavailable now, in
// the order the user meets the conditions: exit and update flows, the
// service's current state, page-owned work, the source and target, and the
// checklist. It returns empty when nothing blocks the start. The last
// refused start is a past event rendered separately by
// scanStartFailureLine, so it can neither hide a current reason nor be
// mistaken for one. The text sits left of the button (08 §1, R-14); a busy
// session shows the stop button instead and never reaches this copy.
func (m *Model) scanStartBlockedReason() string {
	switch {
	case m.exitState == exitRunning || m.exitState == exitDone:
		return "正在退出，不能再开始扫描。"
	case m.snap.StartBlocked == app.StartBlockedSaveRetry:
		return "上次扫描的结果还没有保存，请先重试保存。"
	case m.snap.StartBlocked == app.StartBlockedUpdateInstall:
		return "更新正在安装，应用重启前不能开始扫描。"
	case m.snap.StartBlocked == app.StartBlockedQuitting:
		return "退出清理没有完成，不能再开始扫描；请退出 youkai 后重新打开。"
	case m.snap.StartBlocked == app.StartBlockedOccupied:
		return "上次扫描仍在收尾，等它结束或点“停止扫描”。"
	case m.updateRestartImminent():
		return "正在安装更新，应用稍后将自动重启；暂不能开始扫描。"
	case m.reviewSaving:
		return "正在保存校对修改，完成前不能开始扫描。"
	case m.exportBusy():
		return "正在导出，完成前不能开始扫描。"
	case !m.source.Available:
		return "这个版本还不能扫描。"
	case !m.readinessLoaded:
		return "正在检查……"
	case m.startReqID != "":
		return "正在开始扫描……"
	case m.rescanAwaitingSnapshot():
		return "正在等待扫描会话……"
	case m.rescanStartBlocked():
		return m.pendingRescan.blockedReason
	default:
		if reason := m.readinessStartReason(); reason != "" {
			return reason
		}
		if !m.targetReady() {
			// A target row without its own blocking conclusion must still
			// explain why the button is disabled.
			return "请先确认要扫描的游戏窗口。"
		}
		return ""
	}
}

// scanStartFailureLine is the last refused start as a past event. It is
// shown beside the current reason and may stay while the start is usable
// again; its copy names only what happened, so no stale action guidance
// survives a recovered window. Only a user action clears it (08 §1.1).
func (m *Model) scanStartFailureLine() string {
	if m.startErr == "" {
		return ""
	}
	return "上次开始失败：" + m.startErr
}

func (m *Model) pageStatusText() string {
	switch m.displayPage() {
	case pageResults:
		if m.completionVisible() {
			return m.completionStatusText()
		}
		return m.pendingText()
	case pageHistory:
		return m.historyStatusText()
	case pageSettings:
		return "设置更改会立即保存"
	default:
		switch {
		case m.snap.SaveError != "":
			return "扫描结果未保存 · 需要重试"
		case m.snap.Busy:
			return "扫描" + phaseText(m.snap.Scan.Phase)
		default:
			return "就绪 · 自动保存已开启"
		}
	}
}
