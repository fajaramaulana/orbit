package ui

import (
	"fmt"
	"sort"
	"strings"

	"orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

// CommandDef describes one built-in or user-defined slash command in the
// unified command registry.
type CommandDef struct {
	Name        string
	Aliases     []string
	Args        string
	Description string
	Category    string
	NeedsArgs   bool
	Custom      *orchestrator.CustomCommand
}

var builtinCommands = []CommandDef{
	// Sesi & Navigasi
	{Name: "/new", Description: "Mulai task/sesi baru & bersihkan layar", Category: "Sesi"},
	{Name: "/clear", Description: "Bersihkan viewport sesi aktif tanpa hapus sesi", Category: "Sesi"},
	{Name: "/resume", Args: "[id]", Description: "Lanjutkan sesi yang di-pause / kena rate limit", Category: "Sesi"},
	{Name: "/tree", Description: "Picker hierarki sesi (parent -> fork)", Category: "Sesi"},
	{Name: "/fork", Args: "[nama]", Description: "Gandakan sesi aktif ke cabang fork baru", Category: "Sesi"},
	{Name: "/rewind", Args: "[iter]", Description: "Kembalikan working tree ke snapshot pra-iterasi", Category: "Sesi"},
	{Name: "/rename", Args: "<nama>", Description: "Beri nama ramah pada sesi aktif", Category: "Sesi", NeedsArgs: true},
	{Name: "/export", Args: "[path.md]", Description: "Ekspor ringkasan sesi ke file Markdown", Category: "Sesi"},
	{Name: "/quit", Aliases: []string{"/exit", "/q"}, Description: "Keluar dengan aman", Category: "Sesi"},

	// Konteks & Utilitas
	{Name: "/compact", Args: "[fokus]", Description: "Ringkas konteks dengan handoff terstruktur", Category: "Konteks"},
	{Name: "/context", Description: "Visual breakdown token, model, pinned files, konvensi & artefak", Category: "Konteks"},
	{Name: "/pin", Args: "[file]", Description: "Pin file agar selalu masuk ke konteks setiap turn & subagent", Category: "Konteks"},
	{Name: "/unpin", Args: "[file|all]", Description: "Lepas pin file dari konteks aktif", Category: "Konteks"},
	{Name: "/copy", Args: "[code|all]", Description: "Salin blok kode terakhir / respons (clipboard + OSC 52)", Category: "Konteks"},
	{Name: "/plan", Description: "Buka tab SPEC.md & PLAN.md", Category: "Konteks"},
	{Name: "/diff", Description: "Buka tab live git diff", Category: "Konteks"},
	{Name: "/verify", Description: "Jalankan formatter, linter & unit test lokal", Category: "Konteks"},

	// Mode & Eksekusi
	{Name: "/guided-goal", Aliases: []string{"/gg"}, Args: "[tujuan]", Description: "Wizard interaktif Guided Goal (DoD, verifikasi, scope, budget)", Category: "Eksekusi"},
	{Name: "/goal", Args: "[tujuan|status|edit]", Description: "Lihat/edit kontrak GOAL aktif atau mulai Guided Goal cepat", Category: "Eksekusi"},
	{Name: "/subagent", Aliases: []string{"/sa"}, Args: "[role] [--model m] <task>", Description: "Jalankan subagent khusus (research|review|coder) dengan live telemetry", Category: "Eksekusi", NeedsArgs: true},
	{Name: "/parallel", Aliases: []string{"/par"}, Args: "<t1> ;; <t2>", Description: "Fan-out beberapa subagent paralel secara bersamaan", Category: "Eksekusi", NeedsArgs: true},
	{Name: "/agents", Description: "Tampilkan daftar agent/subagent aktif & riwayat model/token", Category: "Eksekusi"},
	{Name: "/caveman", Args: "[off|lite|full|ultra]", Description: "Mode hemat output token bergaya Caveman", Category: "Optimasi"},
	{Name: "/compress", Aliases: []string{"/rtk"}, Args: "[on|off]", Description: "Kompresi output CLI ala RTK sebelum masuk konteks AI", Category: "Optimasi"},
	{Name: "/effort", Args: "[auto|low|medium|high|xhigh|max]", Description: "Atur level reasoning `agy --effort`", Category: "Optimasi"},
	{Name: "/mcp", Args: "[list|add|remove|enable|disable]", Description: "Kelola & hubungkan MCP server lewat `agy mcp`", Category: "Ekstensi"},
	{Name: "/remember", Aliases: []string{"/rule"}, Args: "[aturan|clear|edit]", Description: "Simpan aturan koreksi persisten per-repo (zero repo clutter)", Category: "Ekstensi"},
	{Name: "/worktree", Aliases: []string{"/wt"}, Args: "[list|add|remove]", Description: "Kelola git worktree (list, tambah, atau hapus)", Category: "Ekstensi"},
	{Name: "/model", Aliases: []string{"/models"}, Args: "[heavy] [fast]", Description: "Ganti pasangan model heavy/fast", Category: "Eksekusi"},
	{Name: "/mode", Args: "[loop|direct|ask]", Description: "Ubah mode eksekusi (LOOP / DIRECT / ASK)", Category: "Eksekusi"},
	{Name: "/quick", Aliases: []string{"/q!"}, Args: "<prompt>", Description: "Mode cepat sekali jalan tanpa siklus 5 fase", Category: "Eksekusi", NeedsArgs: true},
	{Name: "/done", Description: "Akhiri fase Discovery & susun PLAN.md", Category: "Eksekusi"},
	{Name: "/steer", Args: "<instruksi>", Description: "Immediate steer: potong turn aktif & koreksi langsung", Category: "Eksekusi", NeedsArgs: true},

	// Config & Sistem
	{Name: "/commands", Description: "Daftar seluruh built-in & custom commands", Category: "Sistem"},
	{Name: "/config", Description: "Tampilkan lokasi & ringkasan config.toml", Category: "Sistem"},
	{Name: "/reload", Description: "Muat ulang config.toml, konvensi repo & custom commands", Category: "Sistem"},
	{Name: "/status", Description: "Tampilkan status runtime sesi & file status herdr", Category: "Sistem"},
	{Name: "/hotkeys", Description: "Tampilkan daftar seluruh shortcut keyboard", Category: "Sistem"},
	{Name: "/help", Aliases: []string{"/h", "/?"}, Description: "Tampilkan bantuan lengkap", Category: "Sistem"},
}

const slashPopupMaxRows = 8

type slashPopup struct {
	active    bool
	query     string
	matches   []CommandDef
	cursor    int
	dismissed string
}

// AllCommands returns the merged registry of built-in and custom commands.
func (m *Model) AllCommands() []CommandDef {
	customs := m.eng.CustomCommands()
	out := make([]CommandDef, 0, len(builtinCommands)+len(customs))
	out = append(out, builtinCommands...)
	for i := range customs {
		cc := customs[i]
		needsArgs := strings.Contains(cc.Template, "$ARGUMENTS") || strings.Contains(cc.Template, "$1")
		out = append(out, CommandDef{
			Name:        "/" + cc.Name,
			Args:        "[args]",
			Description: cc.Description,
			Category:    "Custom",
			NeedsArgs:   needsArgs,
			Custom:      &cc,
		})
	}
	return out
}

func (m *Model) updateSlashPopup() {
	if m.mode != modePrompt || m.at.active || m.histSearch.active {
		m.slash.active = false
		return
	}
	val := m.ta.Value()
	if !strings.HasPrefix(val, "/") || strings.ContainsAny(val, " \t\r\n") {
		m.slash.active = false
		m.slash.dismissed = ""
		return
	}
	if m.slash.dismissed != "" && m.slash.dismissed == val {
		m.slash.active = false
		return
	}
	m.slash.dismissed = ""
	q := strings.ToLower(strings.TrimPrefix(val, "/"))
	matches := filterCommands(m.AllCommands(), q)
	if len(matches) == 0 {
		m.slash.active = false
		return
	}
	m.slash.active = true
	m.slash.query = q
	m.slash.matches = matches
	if m.slash.cursor >= len(matches) {
		m.slash.cursor = 0
	}
}

type scoredCmd struct {
	cmd   CommandDef
	score int
}

func filterCommands(cmds []CommandDef, q string) []CommandDef {
	if q == "" {
		return cmds
	}
	var scored []scoredCmd
	for _, c := range cmds {
		name := strings.TrimPrefix(strings.ToLower(c.Name), "/")
		sc := 0
		ok := false
		switch {
		case name == q:
			sc, ok = 2000, true
		case strings.HasPrefix(name, q):
			sc, ok = 1000-len(name), true
		case strings.Contains(name, q):
			sc, ok = 800-len(name), true
		case fuzzySubseqMatch(name, q):
			sc, ok = 600-len(name), true
		case strings.Contains(strings.ToLower(c.Description), q):
			sc, ok = 400-len(name), true
		default:
			for _, al := range c.Aliases {
				an := strings.TrimPrefix(strings.ToLower(al), "/")
				if strings.HasPrefix(an, q) {
					sc, ok = 900-len(an), true
					break
				}
			}
		}
		if ok {
			scored = append(scored, scoredCmd{cmd: c, score: sc})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].cmd.Name < scored[j].cmd.Name
	})
	out := make([]CommandDef, len(scored))
	for i, s := range scored {
		out[i] = s.cmd
	}
	return out
}

func (m *Model) handleSlashPopupKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if !m.slash.active || m.mode != modePrompt {
		return nil, false
	}
	switch k.String() {
	case "up", "ctrl+p":
		if m.slash.cursor > 0 {
			m.slash.cursor--
		}
		return nil, true
	case "down", "ctrl+n":
		if m.slash.cursor < len(m.slash.matches)-1 {
			m.slash.cursor++
		}
		return nil, true
	case "esc":
		m.slash.dismissed = m.ta.Value()
		m.slash.active = false
		return nil, true
	case "tab":
		m.applySelectedSlash(false)
		return nil, true
	case "enter":
		chosen := m.slash.matches[m.slash.cursor]
		cur := strings.TrimSpace(m.ta.Value())
		if cur == chosen.Name || !chosen.NeedsArgs {
			m.slash.active = false
			m.ta.Reset()
			m.ta.SetHeight(1)
			m.recordPromptHistory(chosen.Name)
			return m.runCommand(chosen.Name), true
		}
		m.applySelectedSlash(true)
		return nil, true
	}
	return nil, false
}

func (m *Model) applySelectedSlash(forArgs bool) {
	if !m.slash.active || len(m.slash.matches) == 0 {
		return
	}
	chosen := m.slash.matches[m.slash.cursor]
	val := chosen.Name
	if chosen.Args != "" || forArgs {
		val += " "
	}
	m.ta.SetValue(val)
	m.ta.CursorEnd()
	m.slash.active = false
}

func (m *Model) renderSlashPopup(w int) string {
	if !m.slash.active || len(m.slash.matches) == 0 {
		return ""
	}
	total := len(m.slash.matches)
	start := 0
	if m.slash.cursor >= slashPopupMaxRows {
		start = m.slash.cursor - slashPopupMaxRows + 1
	}
	end := min(total, start+slashPopupMaxRows)

	var b strings.Builder
	b.WriteString(sAccent.Render("/ Commands"))
	b.WriteString(sDim.Render("  ↑/↓ pilih · Tab lengkapi · Enter jalankan · Esc tutup"))
	b.WriteByte('\n')
	for i := start; i < end; i++ {
		c := m.slash.matches[i]
		name := c.Name
		if c.Args != "" {
			name += " " + c.Args
		}
		badge := ""
		if c.Custom != nil {
			badge = sWarn.Render("[custom] ")
		}
		prefix := "  "
		nameSt := sBold
		if i == m.slash.cursor {
			prefix = sSel.Render("❯ ")
			nameSt = sSel
		}
		line := prefix + nameSt.Render(fmt.Sprintf("%-22s", name)) + " " + badge + sDim.Render(c.Description)
		b.WriteString(truncStr(line, max(12, w-4)))
		b.WriteByte('\n')
	}
	if total > slashPopupMaxRows {
		b.WriteString(sFaint.Render(fmt.Sprintf("  … (%d/%d)", m.slash.cursor+1, total)))
	}
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}
