package ui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"

	tea "github.com/charmbracelet/bubbletea"
)

type pickItem struct {
	label, desc, value string
}

type picker struct {
	title       string
	hint        string
	numberNav   bool
	items       []pickItem
	cursor      int
	offset      int
	onSelect    func(m *Model, it pickItem) tea.Cmd
	onSecondary func(m *Model, it pickItem) tea.Cmd
	onDelete    func(m *Model, it pickItem) tea.Cmd
}

const pickerRows = 8

func (p *picker) clamp() {
	if len(p.items) == 0 {
		p.cursor, p.offset = 0, 0
		return
	}
	p.cursor = clamp(p.cursor, 0, len(p.items)-1)
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	if p.cursor >= p.offset+pickerRows {
		p.offset = p.cursor - pickerRows + 1
	}
	p.offset = clamp(p.offset, 0, len(p.items)-1)
}

func (p *picker) handleKey(m *Model, k tea.KeyMsg) tea.Cmd {
	p.clamp()
	switch k.String() {
	case "up", "k", "ctrl+p":
		if p.cursor > 0 {
			p.cursor--
		}
	case "down", "j", "ctrl+n":
		if p.cursor < len(p.items)-1 {
			p.cursor++
		}
	case "home", "g":
		p.cursor = 0
	case "end", "G":
		p.cursor = max(0, len(p.items)-1)
	case "enter":
		if len(p.items) == 0 {
			m.closePicker()
			return nil
		}
		it := p.items[p.cursor]
		m.closePicker()
		if p.onSelect != nil {
			return p.onSelect(m, it)
		}
		return nil
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		if p.numberNav {
			idx := int(k.String()[0] - '1')
			if idx < len(p.items) {
				p.cursor = idx
			}
		}
	case "p", "v", "r":
		if p.onSecondary != nil && len(p.items) > 0 {
			it := p.items[p.cursor]
			m.closePicker()
			return p.onSecondary(m, it)
		}
	case "d", "delete":
		if p.onDelete != nil && len(p.items) > 0 {
			it := p.items[p.cursor]
			m.closePicker()
			return p.onDelete(m, it)
		}
	case "esc", "q":
		m.closePicker()
	}
	p.clamp()
	return nil
}

func (p *picker) view(w int) string {
	p.clamp()
	var b strings.Builder
	b.WriteString(sSel.Render(p.title))
	hint := "   ↑/↓ select · Enter OK · Esc cancel"
	if p.hint != "" {
		hint = "   " + p.hint
	} else if p.onDelete != nil {
		hint = "   ↑/↓ select · Enter OK · d delete · Esc cancel"
	}
	b.WriteString(sDim.Render(hint))
	b.WriteByte('\n')
	if len(p.items) > 0 {
		end := min(len(p.items), p.offset+pickerRows)
		for i := p.offset; i < end; i++ {
			it := p.items[i]
			line := "  " + it.label
			if it.desc != "" {
				line += sDim.Render("  " + it.desc)
			}
			if i == p.cursor {
				line = sSel.Render("❯ ") + sSel.Render(it.label)
				if it.desc != "" {
					line += sDim.Render("  " + it.desc)
				}
			}
			b.WriteString(truncStr(line, max(10, w-4)))
			b.WriteByte('\n')
		}
	}
	if len(p.items) > pickerRows {
		b.WriteString(sFaint.Render(fmt.Sprintf("  %d/%d", p.cursor+1, len(p.items))))
	}
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

func (m *Model) openPicker(p *picker) {
	if p == nil {
		return
	}
	p.clamp()
	m.picker = p
	m.setMode(modePicker)
}

func (m *Model) closePicker() {
	m.picker = nil
	if m.await == orchestrator.AwaitApproval {
		m.setMode(modeApproval)
	} else {
		m.setMode(modePrompt)
	}
}

func (m *Model) openResumePicker() {
	list := m.eng.Sessions()
	if len(list) == 0 {
		if other := orchestrator.ListAllSessions(""); len(other) > 0 {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("No resumable sessions in %s. Found %d session(s) in other folders (latest: %s) — run `orbit sessions` to browse.", tildify(m.repo.Cwd), len(other), tildify(other[0].RepoPath)))
			return
		}
		m.addInfo(orchestrator.LInfo, "No resumable sessions found for this repo.")
		return
	}
	var items []pickItem
	for _, s := range list {
		items = append(items, pickItem{
			label: fmt.Sprintf("%s  %-17s %-9s iter %d/%d", s.ID, s.Status, s.Phase, s.CompletedIter, s.MaxIter),
			desc:  oneLine(s.Task),
			value: s.ID,
		})
	}
	m.openPicker(&picker{
		title: "↻ Resume session",
		items: items,
		onSelect: func(m *Model, it pickItem) tea.Cmd {
			if err := m.eng.Resume(it.value); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			}
			return m.switchTab(tabStream)
		},
		onDelete: func(m *Model, it pickItem) tea.Cmd {
			if err := m.eng.DeleteSession(it.value); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			} else {
				m.addInfo(orchestrator.LSuccess, "✓ Deleted session "+it.value+".")
			}
			return nil
		},
	})
}

func (m *Model) openTreePicker() {
	all := m.eng.AllSessions()
	if len(all) == 0 {
		if other := orchestrator.ListAllSessions(""); len(other) > 0 {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("No saved sessions in %s. Found %d session(s) in other folders (latest: %s) — run `orbit sessions` to browse.", tildify(m.repo.Cwd), len(other), tildify(other[0].RepoPath)))
			return
		}
		m.addInfo(orchestrator.LInfo, "No saved sessions for this repo yet.")
		return
	}
	nodes := orchestrator.BuildSessionTree(all)
	curID := m.snap.SessionID
	items := make([]pickItem, 0, len(nodes))
	for _, n := range nodes {
		s := n.Session
		indent := ""
		if n.Depth > 0 {
			indent = strings.Repeat("  ", n.Depth-1) + "└─ "
		}
		title := s.ID
		if s.Name != "" {
			title = s.Name + " (" + s.ID + ")"
		}
		if s.ID == curID {
			title = "★ " + title
		}
		mode := s.ExecMode
		if mode == "" {
			mode = orchestrator.ModeLoop
		}
		items = append(items, pickItem{
			label: fmt.Sprintf("%s%s", indent, title),
			desc:  fmt.Sprintf("[%s · %s · %s · %d/%d · %s] %s", s.Status, s.Phase, mode, s.CompletedIter, s.MaxIter, s.UpdatedAt.Format("01/02 15:04"), oneLine(s.Task)),
			value: s.ID,
		})
	}
	m.openPicker(&picker{
		title: "🌳 Session Hierarchy (parent -> fork)",
		items: items,
		onSelect: func(m *Model, it pickItem) tea.Cmd {
			if err := m.eng.Resume(it.value); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			}
			return m.switchTab(tabStream)
		},
		onDelete: func(m *Model, it pickItem) tea.Cmd {
			if err := m.eng.DeleteSession(it.value); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			} else {
				m.addInfo(orchestrator.LSuccess, "✓ Deleted session "+it.value+".")
			}
			return nil
		},
	})
}

func (m *Model) openRewindPicker() {
	snaps := m.eng.Snapshots()
	if len(snaps) == 0 {
		m.addInfo(orchestrator.LInfo, "No git snapshots in this session yet.")
		return
	}
	var items []pickItem
	for i := len(snaps) - 1; i >= 0; i-- {
		sn := snaps[i]
		shortHash := sn.Hash
		if len(shortHash) > 8 {
			shortHash = shortHash[:8]
		}
		items = append(items, pickItem{
			label: fmt.Sprintf("Iteration %d  (%s · %s)", sn.Iter, shortHash, sn.CreatedAt.Format("15:04:05")),
			desc:  oneLine(sn.DiffStat),
			value: strconv.Itoa(sn.Iter),
		})
	}
	m.openPicker(&picker{
		title: "↺ Rewind working tree to pre-iteration snapshot",
		items: items,
		onSelect: func(m *Model, it pickItem) tea.Cmd {
			iter, _ := strconv.Atoi(it.value)
			if err := m.eng.Rewind(iter); err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			}
			return m.loadDiff()
		},
	})
}

func (m *Model) openModelPicker(msg modelsMsg) {
	provName := m.eng.ProviderName()
	if msg.err != nil || len(msg.models) == 0 {
		e := "no models found"
		if msg.err != nil {
			e = msg.err.Error()
		}
		m.addInfo(orchestrator.LError, fmt.Sprintf("✗ failed to read %s models: %s — use /model <heavy> <fast>", provName, e))
		return
	}
	cfg := m.eng.Config()
	mk := func(current string) []pickItem {
		var items []pickItem
		for _, md := range msg.models {
			desc := md[1]
			if md[0] == current {
				desc += "  (active)"
			}
			items = append(items, pickItem{label: md[0], desc: desc, value: md[0]})
		}
		return items
	}
	cursorOf := func(items []pickItem, v string) int {
		for i, it := range items {
			if it.value == v {
				return i
			}
		}
		return 0
	}
	heavyItems := mk(cfg.HeavyModel)
	p := &picker{title: fmt.Sprintf("1/2 · Select HEAVY model (%s)", provName), items: heavyItems}
	p.cursor = cursorOf(heavyItems, cfg.HeavyModel)
	p.offset = max(0, p.cursor-pickerRows+1)
	p.onSelect = func(m *Model, heavy pickItem) tea.Cmd {
		fastItems := mk(cfg.FastModel)
		p2 := &picker{title: fmt.Sprintf("2/2 · Select FAST model (%s)", provName), items: fastItems}
		p2.cursor = cursorOf(fastItems, cfg.FastModel)
		p2.offset = max(0, p2.cursor-pickerRows+1)
		p2.onSelect = func(m *Model, fast pickItem) tea.Cmd {
			m.applyModels(heavy.value, fast.value)
			return nil
		}
		m.openPicker(p2)
		return nil
	}
	m.openPicker(p)
}

func (m *Model) openProviderPicker() {
	active := m.eng.ProviderName()
	var items []pickItem
	cursor := 0
	for _, name := range runner.RegisteredProviders() {
		p, ok := runner.GetProvider(name)
		if !ok {
			continue
		}
		desc := p.DisplayName()
		if _, err := p.FindBinary(); err != nil {
			desc += "  (not installed)"
		} else if name == active {
			desc += "  (active)"
		}
		if name == active {
			cursor = len(items)
		}
		items = append(items, pickItem{label: name, desc: desc, value: name})
	}
	if len(items) == 0 {
		m.addInfo(orchestrator.LError, "✗ no providers registered")
		return
	}
	p := &picker{title: "Select agent CLI provider", items: items, cursor: cursor}
	p.offset = max(0, p.cursor-pickerRows+1)
	p.onSelect = func(m *Model, item pickItem) tea.Cmd {
		m.applyProvider(item.value)
		return nil
	}
	m.openPicker(p)
}

func (m *Model) applyModels(heavy, fast string) {
	if err := m.eng.SetModels(heavy, fast); err != nil {
		m.addInfo(orchestrator.LWarn, "models updated, but failed to save config: "+err.Error())
	}
	cfg := m.eng.Config()
	m.snap = m.eng.Snapshot()
	m.blocks[0].invalidate()
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Models: heavy %s · fast %s (saved)", cfg.HeavyModel, cfg.FastModel))
}

func (m *Model) applyPhaseModels(planner, coder string) {
	if err := m.eng.SetPhaseModels(planner, coder); err != nil {
		m.addInfo(orchestrator.LWarn, "phase models updated, but failed to save config: "+err.Error())
	}
	cfg := m.eng.Config()
	m.snap = m.eng.Snapshot()
	m.blocks[0].invalidate()
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Phase models: planner=%s · coder=%s (saved)",
		fallbackStr(cfg.PlannerModel, "default ("+cfg.HeavyModel+")"),
		fallbackStr(cfg.CoderModel, "default (auto)")))
}

func fallbackStr(v, def string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return def
}
