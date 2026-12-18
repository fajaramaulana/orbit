// Package ui implements the full-screen Bubble Tea TUI (omp-style).
package ui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/telegram"
	"github.com/fajaramaulana/orbit/internal/updater"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
)

const (
	tabStream = iota
	tabPlan
	tabDiff
)

var tabNames = []string{"Stream", "Plan", "Diff"}

type inputMode int

const (
	modePrompt inputMode = iota
	modeApproval
	modeRevise
	modePicker
	modeGoalWizard
	modeCommitConfirm
	modeCommitEdit
	modeCopyPlain
)

type (
	engineMsg         struct{ m orchestrator.Msg }
	engineDone        struct{}
	tickMsg           time.Time
	animTickMsg       time.Time
	splashDoneMsg     struct{}
	dragScrollTickMsg struct{}
	diffMsg           struct {
		diff, stat string
		files      []orchestrator.ChangedFile
	}
	modelsMsg struct {
		models [][2]string
		err    error
	}
	updateCheckMsg struct {
		res    updater.CheckResult
		err    error
		manual bool
	}
	updateApplyMsg struct {
		res updater.UpdateResult
		err error
	}
	commitPlanReadyMsg struct {
		plan orchestrator.CommitPlan
		err  error
	}
	commitExecResultMsg struct {
		res orchestrator.CommitResult
		err error
	}
)

// Model is the root Bubble Tea model.
type Model struct {
	eng     *orchestrator.Engine
	version string
	snap    orchestrator.Snapshot
	repo    orchestrator.RepoInfo

	width, height int
	ready         bool

	tab               int
	vps               [3]viewport.Model
	vpContent         [3]string
	ta                textarea.Model
	taLastVisualLines int
	spin              spinner.Model

	mode  inputMode
	await orchestrator.InputMode
	hint  string

	blocks  []*block
	curText *block
	tools   map[int]*block
	verify  *block
	runText bool
	stderrN int

	goalDoc, spec, plan string
	planDirty           bool
	diff, diffStat      string
	diffFiles           []orchestrator.ChangedFile
	diffCursor          int
	diffConfirmRevert   string

	picker           *picker
	goalWiz          *goalWizard
	commitPlan       *orchestrator.CommitPlan
	commitPreparing  bool
	commitCancel     context.CancelFunc
	at               atPopup
	slash            slashPopup
	revertPop        revertPopup
	histSearch       historySearch
	vpSearch         viewportSearch
	repoFiles        []string
	repoFilesAt      time.Time
	repoFilesLoading bool

	expandTools    bool
	lastAgentText  string
	lastAgentBuf   strings.Builder
	curAgentRole   string
	agentResponses []agentResponse
	copyPlain      *copyPlainState
	discOpts       []pickItem
	discCursor     int

	mdStyle string
	md      *glamour.TermRenderer
	mdW     int

	history         []string
	histIdx         int
	historyPath     string
	lastTick        time.Time
	lastState       string
	termOut         io.Writer
	mouseDisabled   bool
	sel             textSelection
	confirmQuit     bool
	toastText       string
	toastUntil      time.Time
	showSplash      bool
	animFrame       int
	updateAvailable string
	updateApplying  bool
	updateDeps      *updater.Deps
	tgBridge        *telegram.Bridge
}

// SetTelegramBridge attaches an active Telegram bridge for /telegram commands.
func (m *Model) SetTelegramBridge(b *telegram.Bridge) {
	m.tgBridge = b
}

func (m *Model) currentLastAgentText() string {
	if m.lastAgentBuf.Len() > 0 {
		return m.lastAgentBuf.String()
	}
	return m.lastAgentText
}

func (m *Model) flushLastAgentText() {
	if m.lastAgentBuf.Len() > 0 {
		m.lastAgentText = m.lastAgentBuf.String()
		m.lastAgentBuf.Reset()
	}
}

// New builds the TUI model. mdStyle is "dark" or "light".
func New(eng *orchestrator.Engine, version, mdStyle string) *Model {
	ta := textarea.New()
	ta.Placeholder = "Type a task prompt or /help…"
	ta.Prompt = "❯ "
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	ta.MaxHeight = 0
	ta.SetHeight(1)
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.Prompt = sAccent
	ta.BlurredStyle.Prompt = sDim
	ta.FocusedStyle.Placeholder = sDim
	ta.BlurredStyle.Placeholder = sDim
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "shift+enter", "ctrl+j"))
	ta.Focus()

	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	hPath := orchestrator.HistoryPath()
	snap := eng.Snapshot()

	m := &Model{
		eng:           eng,
		version:       version,
		snap:          snap,
		repo:          eng.Repo(),
		ta:            ta,
		spin:          sp,
		tools:         map[int]*block{},
		discCursor:    -1,
		mdStyle:       mdStyle,
		history:       loadHistory(hPath),
		histIdx:       -1,
		historyPath:   hPath,
		lastState:     orchestrator.RuntimeState(snap),
		termOut:       defaultTermOut(),
		mouseDisabled: !eng.Config().MouseCapture,
	}
	for i := range m.vps {
		m.vps[i] = viewport.New(80, 20)
		m.vps[i].MouseWheelEnabled = true
		m.vps[i].MouseWheelDelta = 3
	}
	m.blocks = append(m.blocks, &block{kind: bkBanner, final: true, dirty: true})
	return m
}

func waitEngine(ch <-chan orchestrator.Msg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return engineDone{}
		}
		return engineMsg{msg}
	}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func animTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(t time.Time) tea.Msg { return animTickMsg(t) })
}

func splashDoneTick() tea.Cmd {
	return tea.Tick(1200*time.Millisecond, func(time.Time) tea.Msg { return splashDoneMsg{} })
}

func dragScrollTick() tea.Cmd {
	return tea.Tick(60*time.Millisecond, func(time.Time) tea.Msg { return dragScrollTickMsg{} })
}

// EnableSplash enables the startup splashscreen (used when launching
// interactive TUI without an initial prompt or --resume).
func (m *Model) EnableSplash() {
	m.showSplash = true
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	title := FormatTerminalTitle(m.snap, m.repo)
	cmds := []tea.Cmd{
		textarea.Blink,
		m.spin.Tick,
		waitEngine(m.eng.Events()),
		tick(),
		animTick(),
		tea.SetWindowTitle(title),
		m.loadRepoFiles(),
		m.checkUpdateCmd(false),
	}
	if m.showSplash {
		cmds = append(cmds, splashDoneTick())
	}
	return tea.Batch(cmds...)
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.ready = true
		m.ensureRenderer()
		m.layout()
		m.refreshStream(true)
		m.refreshPlan()
		m.refreshDiffView()

	case tea.MouseMsg:
		if m.showSplash || m.mode == modeCopyPlain {
			break
		}
		cmds = append(cmds, m.handleMouse(msg))

	case dragScrollTickMsg:
		cmds = append(cmds, m.handleDragScrollTick())

	case tea.KeyMsg:
		if m.showSplash {
			m.showSplash = false
			break
		}
		if msg.Paste && (m.mode == modePrompt || m.mode == modeRevise || m.mode == modeCommitEdit || m.goalWizardWantsText()) {
			m.handlePastedText(string(msg.Runes))
		} else if c, handled := m.handleKey(msg); handled {
			cmds = append(cmds, c)
		} else if m.mode == modePrompt || m.mode == modeRevise || m.mode == modeCommitEdit || m.goalWizardWantsText() {
			var c tea.Cmd
			m.ta, c = m.ta.Update(msg)
			cmds = append(cmds, c)
			if m.mode == modePrompt {
				m.histIdx = -1
				cmds = append(cmds, m.updateAtPopup())
				m.updateSlashPopup()
				m.updateRevertPopup()
			}
		}

	case engineMsg:
		cmds = append(cmds, m.handleEngine(msg.m), waitEngine(m.eng.Events()))

	case engineDone:
		return m, tea.Quit

	case spinner.TickMsg:
		var c tea.Cmd
		m.spin, c = m.spin.Update(msg)
		cmds = append(cmds, c)
		if m.anyRunning() && m.tab == tabStream {
			m.refreshStream(false)
		}

	case tickMsg:
		cmds = append(cmds, tick())
		if m.toastText != "" && !time.Now().Before(m.toastUntil) {
			m.toastText = ""
		}
		if m.tab == tabDiff && time.Since(m.lastTick) >= 2*time.Second {
			m.lastTick = time.Now()
			cmds = append(cmds, m.loadDiff())
		}

	case diffMsg:
		m.diff, m.diffStat, m.diffFiles = msg.diff, msg.stat, msg.files
		if m.diffCursor >= len(m.diffFiles) {
			m.diffCursor = max(0, len(m.diffFiles)-1)
		}
		m.refreshDiffView()

	case modelsMsg:
		m.openModelPicker(msg)

	case bashInlineResultMsg:
		m.handleBashInlineResult(msg)

	case repoFilesMsg:
		m.repoFiles = msg.files
		m.repoFilesAt = time.Now()
		m.repoFilesLoading = false
		if m.mode == modePrompt || m.mode == modeRevise {
			m.updateAtPopup()
		}

	case mcpListMsg:
		m.handleMCPList(msg)

	case mcpActionMsg:
		m.handleMCPAction(msg)

	case editorFinishedMsg:
		m.handleEditorFinished(msg)

	case splashDoneMsg:
		m.showSplash = false

	case animTickMsg:
		m.animFrame++
		if m.tab == tabStream && !m.showSplash && m.mode != modeCopyPlain && !m.sel.active && len(m.blocks) > 0 && m.blocks[0].kind == bkBanner && m.vps[tabStream].YOffset < 25 {
			m.blocks[0].invalidate()
			m.refreshStream(false)
		}
		cmds = append(cmds, animTick())

	case updateCheckMsg:
		if cmd := m.handleUpdateCheck(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case updateApplyMsg:
		m.handleUpdateApply(msg)

	case commitPlanReadyMsg:
		m.handleCommitPlanReady(msg)

	case commitExecResultMsg:
		if cmd := m.handleCommitExecResult(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}

	m.layout()
	return m, tea.Batch(cmds...)
}

// ---- keys ------------------------------------------------------------------

func (m *Model) handleKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if m.confirmQuit {
		switch strings.ToLower(k.String()) {
		case "y", "enter", "ctrl+c":
			m.confirmQuit = false
			return m.quit(), true
		default:
			m.confirmQuit = false
			m.setToast("Quit cancelled")
			return nil, true
		}
	}
	if m.mode == modeCopyPlain {
		return m.handleCopyPlainKey(k), true
	}
	if cmd, handled := m.handleDiffTabKey(k); handled {
		return cmd, true
	}
	if cmd, handled := m.handleViewportSearchKey(k); handled {
		return cmd, true
	}
	if cmd, handled := m.handleHistorySearchKey(k); handled {
		return cmd, true
	}
	if cmd, handled := m.handleGlobalKey(k); handled {
		return cmd, true
	}
	if cmd, handled := m.handleRevertPopupKey(k); handled {
		return cmd, true
	}
	if cmd, handled := m.handleAtPopupKey(k); handled {
		return cmd, true
	}
	if cmd, handled := m.handleSlashPopupKey(k); handled {
		return cmd, true
	}
	if m.mode != modePrompt {
		return m.handleSubModeKey(k)
	}
	if cmd, handled := m.handleDiscoveryKey(k); handled {
		return cmd, true
	}
	return m.handlePromptKey(k)
}

func (m *Model) handleGlobalKey(k tea.KeyMsg) (tea.Cmd, bool) {
	switch k.String() {
	case "ctrl+c":
		if m.sel.hasRange {
			if txt := extractViewportSelection(m.vpContent[m.tab], m.sel); txt != "" {
				m.copyTextToClipboard(txt)
			}
			m.sel = textSelection{}
			return nil, true
		}
		if m.diffConfirmRevert != "" {
			m.diffConfirmRevert = ""
			return nil, true
		}
		if m.vpSearch.active {
			m.vpSearch = viewportSearch{}
			return nil, true
		}
		if m.histSearch.active {
			m.histSearch = historySearch{}
			return nil, true
		}
		if m.revertPop.active {
			m.revertPop.dismissed = m.ta.Value()
			m.revertPop.active = false
			return nil, true
		}
		if m.slash.active {
			m.slash.dismissed = m.ta.Value()
			m.slash.active = false
			return nil, true
		}
		if m.at.active {
			m.at.dismissed = m.ta.Value()
			m.at.active = false
			return nil, true
		}
		if m.mode == modePicker {
			m.closePicker()
			return nil, true
		}
		if m.mode == modeGoalWizard {
			m.closeGoalWizard()
			return nil, true
		}
		if m.mode == modeCommitConfirm || m.mode == modeCommitEdit {
			m.cancelCommitModal()
			return nil, true
		}
		if m.commitPreparing && m.commitCancel != nil {
			m.commitCancel()
			m.commitCancel = nil
			m.commitPreparing = false
			m.addInfo(orchestrator.LWarn, "■ Cancelling commit preparation…")
			return nil, true
		}
		if m.sel.hasRange {
			m.sel = textSelection{}
			return nil, true
		}
		if m.eng.Interrupt() {
			m.addInfo(orchestrator.LWarn, fmt.Sprintf("■ Stopping %s process (process group)…", m.eng.ProviderName()))
			return nil, true
		}
		if strings.TrimSpace(m.ta.Value()) != "" {
			m.ta.Reset()
			m.ta.SetHeight(1)
			m.setToast("Input cleared — press Ctrl+C again to quit")
			return nil, true
		}
		m.confirmQuit = true
		return nil, true
	case "shift+tab":
		if m.mode == modePicker || m.mode == modeGoalWizard || m.mode == modeCommitConfirm || m.mode == modeCommitEdit {
			return nil, true
		}
		next := m.eng.CycleExecMode()
		m.snap = m.eng.Snapshot()
		m.updatePlaceholder()
		m.addInfo(orchestrator.LInfo, "Mode: "+string(next))
		return nil, true
	case "tab":
		return m.handleTabKey(), true
	case "pgup":
		m.vps[m.tab].ViewUp()
		return nil, true
	case "pgdown":
		m.vps[m.tab].ViewDown()
		return nil, true
	case "ctrl+home":
		m.vps[m.tab].GotoTop()
		return nil, true
	case "ctrl+end":
		m.vps[m.tab].GotoBottom()
		return nil, true
	case "ctrl+o":
		m.toggleToolExpand()
		return nil, true
	case "ctrl+r":
		if m.mode == modePrompt {
			m.openHistorySearch()
			return nil, true
		}
	case "ctrl+f":
		if m.mode == modePrompt {
			m.openViewportSearch()
			return nil, true
		}
	case "ctrl+g":
		if m.mode == modePrompt || m.mode == modeRevise || m.mode == modeApproval || m.tab == tabPlan {
			return m.openExternalEditor(), true
		}
	case "ctrl+v", "ctrl+shift+v":
		if m.mode == modePrompt || m.mode == modeRevise || m.mode == modeCommitEdit || m.goalWizardWantsText() {
			m.pasteClipboard()
			return nil, true
		}
	case "alt+c":
		m.copyLastResponse("")
		return nil, true
	case "alt+m":
		m.mouseDisabled = !m.mouseDisabled
		if m.mouseDisabled {
			m.sel = textSelection{}
			m.setToast("Mouse capture OFF (native terminal selection)")
			return tea.DisableMouse, true
		}
		m.setToast("Mouse capture ON (drag-select & wheel scroll)")
		return tea.EnableMouseCellMotion, true
	case "f5":
		if m.eng.Busy() {
			m.addInfo(orchestrator.LWarn, "✗ "+orchestrator.ErrBusy.Error())
			return nil, true
		}
		if err := m.eng.RetryLast(); err != nil {
			m.addInfo(orchestrator.LWarn, "✗ "+err.Error())
			return nil, true
		}
		m.addInfo(orchestrator.LInfo, "↻ Retrying last turn/iteration…")
		return m.switchTab(tabStream), true
	case "alt+s":
		if m.mode == modePrompt && m.eng.Busy() {
			text := strings.TrimSpace(m.ta.Value())
			if text != "" {
				m.ta.Reset()
				m.ta.SetHeight(1)
				m.recordPromptHistory(text)
				m.addUser("⚡ steer: " + text)
				if err := m.eng.ImmediateSteer(text); err != nil {
					m.addInfo(orchestrator.LError, "✗ "+err.Error())
				}
				return m.switchTab(tabStream), true
			}
		}
	}
	return nil, false
}

func (m *Model) handleTabKey() tea.Cmd {
	if m.revertPop.active {
		chosen := m.revertPop.matches[m.revertPop.cursor].Path
		m.ta.SetValue("/revert " + chosen)
		m.ta.CursorEnd()
		m.revertPop.active = false
		return nil
	}
	if m.slash.active {
		m.applySelectedSlash(false)
		return nil
	}
	if m.at.active {
		m.acceptAtMatch()
		return nil
	}
	if m.mode == modePrompt && m.await == orchestrator.AwaitDiscovery && m.discCursor >= 0 && m.discCursor < len(m.discOpts) {
		m.ta.SetValue(discoveryOptionValue(m.discOpts[m.discCursor]))
		m.ta.CursorEnd()
		m.discCursor = -1
		return nil
	}
	if m.mode == modePicker || m.mode == modeGoalWizard || m.mode == modeCommitConfirm || m.mode == modeCommitEdit {
		return nil
	}
	return m.switchTab((m.tab + 1) % len(tabNames))
}

func (m *Model) handleAtPopupKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if !m.at.active || (m.mode != modePrompt && m.mode != modeRevise) {
		return nil, false
	}
	switch k.String() {
	case "up", "ctrl+p":
		if m.at.cursor > 0 {
			m.at.cursor--
		}
		return nil, true
	case "down", "ctrl+n":
		if m.at.cursor < len(m.at.matches)-1 {
			m.at.cursor++
		}
		return nil, true
	case "enter":
		m.acceptAtMatch()
		return nil, true
	case "esc":
		m.at.dismissed = m.ta.Value()
		m.at.active = false
		return nil, true
	}
	return nil, false
}

func (m *Model) handleSubModeKey(k tea.KeyMsg) (tea.Cmd, bool) {
	switch m.mode {
	case modePicker:
		if m.picker == nil {
			m.closePicker()
			return nil, true
		}
		return m.picker.handleKey(m, k), true
	case modeGoalWizard:
		return m.handleGoalWizardKey(k)
	case modeCommitConfirm:
		return m.handleCommitConfirmKey(k)
	case modeCommitEdit:
		return m.handleCommitEditKey(k)
	case modeApproval:
		switch strings.ToLower(k.String()) {
		case "y", "enter":
			if err := m.eng.Approve(); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			} else {
				m.addUser("✓ Plan approved — starting auto-loop")
				m.setMode(modePrompt)
				m.switchTab(tabStream)
			}
		case "r":
			m.setMode(modeRevise)
		case "c", "esc":
			m.eng.CancelPlan()
		}
		return nil, true
	case modeRevise:
		switch k.String() {
		case "esc":
			m.ta.Reset()
			m.setMode(modeApproval)
			return nil, true
		case "enter":
			text := strings.TrimSpace(m.ta.Value())
			if text == "" {
				return nil, true
			}
			if err := m.eng.RevisePlan(text); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
				return nil, true
			}
			m.addUser("✎ Revise plan: " + text)
			m.ta.Reset()
			m.setMode(modePrompt)
			m.switchTab(tabStream)
			return nil, true
		}
		return nil, false
	}
	return nil, false
}

func (m *Model) handleDiscoveryKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if m.await != orchestrator.AwaitDiscovery || m.snap.Busy || len(m.discOpts) == 0 {
		return nil, false
	}
	switch k.String() {
	case "alt+1", "alt+2", "alt+3", "alt+4", "alt+5":
		idx := int(k.String()[len(k.String())-1] - '1')
		if idx >= 0 && idx < len(m.discOpts) {
			val := discoveryOptionValue(m.discOpts[idx])
			m.discCursor = -1
			m.ta.Reset()
			m.ta.SetHeight(1)
			m.recordPromptHistory(val)
			return m.submit(val), true
		}
	case "down":
		if strings.TrimSpace(m.ta.Value()) != "" {
			return nil, false
		}
		m.discCursor = (m.discCursor + 1) % len(m.discOpts)
		return nil, true
	case "up":
		if strings.TrimSpace(m.ta.Value()) != "" {
			return nil, false
		}
		if m.discCursor <= 0 {
			m.discCursor = len(m.discOpts) - 1
		} else {
			m.discCursor--
		}
		return nil, true
	case "ctrl+n":
		m.discCursor = (m.discCursor + 1) % len(m.discOpts)
		return nil, true
	case "ctrl+p":
		if m.discCursor <= 0 {
			m.discCursor = len(m.discOpts) - 1
		} else {
			m.discCursor--
		}
		return nil, true
	case "esc":
		if m.discCursor >= 0 {
			m.discCursor = -1
			return nil, true
		}
	case "enter":
		if strings.TrimSpace(m.ta.Value()) != "" {
			m.discCursor = -1
			return nil, false
		}
		if m.discCursor >= 0 && m.discCursor < len(m.discOpts) {
			val := discoveryOptionValue(m.discOpts[m.discCursor])
			m.discCursor = -1
			m.ta.Reset()
			m.ta.SetHeight(1)
			m.recordPromptHistory(val)
			return m.submit(val), true
		}
	}
	return nil, false
}

func (m *Model) handlePromptKey(k tea.KeyMsg) (tea.Cmd, bool) {
	switch k.String() {
	case "enter":
		raw := m.ta.Value()
		if strings.HasSuffix(raw, "\\") {
			m.ta.SetValue(raw[:len(raw)-1] + "\n")
			m.ta.CursorEnd()
			return nil, true
		}
		text := strings.TrimSpace(raw)
		if text == "" {
			return nil, true
		}
		m.discCursor = -1
		m.ta.Reset()
		m.ta.SetHeight(1)
		m.recordPromptHistory(text)
		return m.submit(text), true
	case "up":
		if m.ta.Line() == 0 && len(m.history) > 0 && (m.ta.Value() == "" || m.histIdx >= 0) {
			if m.histIdx < len(m.history)-1 {
				m.histIdx++
			}
			m.ta.SetValue(m.history[len(m.history)-1-m.histIdx])
			return nil, true
		}
	case "down":
		if m.histIdx >= 0 && m.ta.Line() == m.ta.LineCount()-1 {
			m.histIdx--
			if m.histIdx < 0 {
				m.ta.Reset()
			} else {
				m.ta.SetValue(m.history[len(m.history)-1-m.histIdx])
			}
			return nil, true
		}
	case "esc":
		if m.sel.hasRange {
			m.sel = textSelection{}
			return nil, true
		}
		if m.ta.Value() != "" {
			m.ta.Reset()
			return nil, true
		}
	}
	return nil, false
}

func (m *Model) recordPromptHistory(s string) {
	s = maskMCPCommandInput(s)
	if n := len(m.history); n == 0 || m.history[n-1] != s {
		m.history = append(m.history, s)
		if len(m.history) > maxHistoryEntries {
			m.history = m.history[len(m.history)-maxHistoryEntries:]
		}
		if m.historyPath != "" {
			_ = appendHistoryFile(m.historyPath, s)
		}
	}
	m.histIdx = -1
}

func (m *Model) setToast(msg string) {
	m.setToastFor(msg, 3*time.Second)
}

func (m *Model) setToastFor(msg string, d time.Duration) {
	m.toastText = msg
	m.toastUntil = time.Now().Add(d)
}

func (m *Model) handleMouse(msg tea.MouseMsg) tea.Cmd {
	vp := &m.vps[m.tab]
	vpTop := m.viewportTopY()
	maxLine := max(0, vp.TotalLineCount()-1)
	maxOffset := max(0, vp.TotalLineCount()-vp.Height)
	relY := msg.Y - vpTop
	inVP := relY >= 0 && relY < vp.Height
	col := max(0, msg.X)

	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown ||
		msg.Button == tea.MouseButtonWheelLeft || msg.Button == tea.MouseButtonWheelRight {
		var c tea.Cmd
		m.vps[m.tab], c = m.vps[m.tab].Update(msg)
		if m.sel.active {
			clampedRel := clamp(relY, 0, max(0, m.vps[m.tab].Height-1))
			m.sel.endLine = clamp(m.vps[m.tab].YOffset+clampedRel, 0, maxLine)
			m.sel.endCol = col
		}
		return c
	}

	absLine := clamp(vp.YOffset+clamp(relY, 0, max(0, vp.Height-1)), 0, maxLine)

	switch msg.Action {
	case tea.MouseActionPress:
		if msg.Button == tea.MouseButtonLeft && inVP {
			m.sel = textSelection{
				active:    true,
				hasRange:  true,
				startLine: absLine,
				startCol:  col,
				endLine:   absLine,
				endCol:    col,
			}
		} else {
			m.sel = textSelection{}
		}
	case tea.MouseActionMotion:
		if !m.sel.active {
			return nil
		}
		if relY < 0 {
			step := min(3, -relY)
			if vp.YOffset > 0 {
				vp.SetYOffset(max(0, vp.YOffset-step))
			}
			m.sel.endLine = clamp(vp.YOffset, 0, maxLine)
			m.sel.endCol = col
			m.sel.scrollCol = col
			if m.sel.scrollDir != -1 {
				m.sel.scrollDir = -1
				if vp.YOffset > 0 {
					return dragScrollTick()
				}
			}
		} else if relY >= vp.Height {
			step := min(3, relY-vp.Height+1)
			if vp.YOffset < maxOffset {
				vp.SetYOffset(min(maxOffset, vp.YOffset+step))
			}
			m.sel.endLine = clamp(vp.YOffset+max(0, vp.Height-1), 0, maxLine)
			m.sel.endCol = col
			m.sel.scrollCol = col
			if m.sel.scrollDir != 1 {
				m.sel.scrollDir = 1
				if vp.YOffset < maxOffset {
					return dragScrollTick()
				}
			}
		} else {
			m.sel.scrollDir = 0
			m.sel.endLine = absLine
			m.sel.endCol = col
		}
	case tea.MouseActionRelease:
		if m.sel.active {
			m.sel.scrollDir = 0
			if inVP {
				m.sel.endLine = absLine
				m.sel.endCol = col
			}
			m.sel.active = false
			if txt := extractViewportSelection(m.vpContent[m.tab], m.sel); txt != "" {
				m.copyTextToClipboard(txt)
			} else {
				m.sel = textSelection{}
			}
		}
	}
	return nil
}

func (m *Model) handleDragScrollTick() tea.Cmd {
	if !m.sel.active || m.sel.scrollDir == 0 {
		return nil
	}
	vp := &m.vps[m.tab]
	maxLine := max(0, vp.TotalLineCount()-1)
	maxOffset := max(0, vp.TotalLineCount()-vp.Height)
	if m.sel.scrollDir < 0 {
		if vp.YOffset <= 0 {
			m.sel.scrollDir = 0
			return nil
		}
		vp.SetYOffset(vp.YOffset - 1)
		m.sel.endLine = clamp(vp.YOffset, 0, maxLine)
		m.sel.endCol = m.sel.scrollCol
		if vp.YOffset > 0 {
			return dragScrollTick()
		}
		m.sel.scrollDir = 0
		return nil
	}
	if vp.YOffset >= maxOffset {
		m.sel.scrollDir = 0
		return nil
	}
	vp.SetYOffset(vp.YOffset + 1)
	m.sel.endLine = clamp(vp.YOffset+max(0, vp.Height-1), 0, maxLine)
	m.sel.endCol = m.sel.scrollCol
	if vp.YOffset < maxOffset {
		return dragScrollTick()
	}
	m.sel.scrollDir = 0
	return nil
}

func (m *Model) quit() tea.Cmd {
	if m.commitCancel != nil {
		m.commitCancel()
		m.commitCancel = nil
		m.commitPreparing = false
	}
	emitTerminalSeq(m.termOut, BuildOSC0Title("orbit"))
	m.eng.Shutdown()
	return tea.Quit
}

func (m *Model) setMode(md inputMode) {
	m.mode = md
	switch md {
	case modePrompt, modeRevise, modeCommitEdit:
		m.ta.Focus()
	case modeGoalWizard:
		if m.goalWizardWantsText() {
			m.ta.Focus()
		} else {
			m.ta.Blur()
		}
	default:
		m.ta.Blur()
	}
	m.updatePlaceholder()
}

func (m *Model) updatePlaceholder() {
	switch {
	case m.mode == modeGoalWizard && m.goalWiz != nil:
		switch m.goalWiz.step {
		case gwObjective:
			m.ta.Placeholder = "What is the final goal objective? (e.g. refactor auth + add tests)"
		case gwCriteria:
			m.ta.Placeholder = "Optional: success criteria separated by ';' (Enter = let AI clarify)"
		case gwVerifyCustom:
			m.ta.Placeholder = "Custom verify command (e.g. go test ./internal/auth/...)"
		}
	case m.mode == modeRevise:
		m.ta.Placeholder = "Write revision feedback for PLAN… (Enter to send · Esc to go back)"
	case m.mode == modeCommitEdit:
		m.ta.Placeholder = "Edit commit message… (Enter to save · Esc to cancel)"
	case m.snap.Busy:
		m.ta.Placeholder = "Enter: follow-up queue · Alt+S: immediate steer · Ctrl+C: stop"
	case m.snap.ExecMode == orchestrator.ModeDirect:
		m.ta.Placeholder = "[DIRECT] Direct edit with session context… (Shift+Tab to switch mode)"
	case m.snap.ExecMode == orchestrator.ModeAsk:
		m.ta.Placeholder = "[ASK] Read-only codebase Q&A… (Shift+Tab to switch mode)"
	case m.await == orchestrator.AwaitDiscovery:
		m.ta.Placeholder = "Answer interviewer questions… (/done to proceed to PLAN)"
	default:
		m.ta.Placeholder = "Type a task, /command, @context, or !bash…"
	}
}

func (m *Model) switchTab(t int) tea.Cmd {
	m.tab = t
	switch t {
	case tabPlan:
		m.refreshPlan()
	case tabDiff:
		m.lastTick = time.Now()
		return m.loadDiff()
	case tabStream:
		m.refreshStream(true)
	}
	return nil
}

func (m *Model) loadDiff() tea.Cmd {
	dir := m.repo.Cwd
	eng := m.eng
	return func() tea.Msg {
		return diffMsg{
			diff:  orchestrator.GitDiff(dir),
			stat:  orchestrator.GitDiffStat(dir),
			files: eng.ChangedFiles(),
		}
	}
}

func (m *Model) loadModels() tea.Cmd {
	prov := m.eng.Provider()
	bin, _ := m.eng.ProviderBinary()
	return func() tea.Msg {
		if prov == nil {
			ms, err := runner.ListModels(context.Background(), bin)
			return modelsMsg{models: ms, err: err}
		}
		ms, err := prov.ListModels(context.Background(), bin)
		return modelsMsg{models: ms, err: err}
	}
}
