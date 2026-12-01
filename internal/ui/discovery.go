package ui

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

const defaultDiscoveryFallback = "Use all suggested defaults"

var (
	discBulletOptRe    = regexp.MustCompile(`^(?:[-*]\s+\[\s*\]\s+|[-*]\s+([A-Za-z0-9])[).]\s+|([A-Za-z])[).]\s+|\[(\d+)\]\s+)(.+)$`)
	discNumberedRe     = regexp.MustCompile(`^(\d+)\.\s+(.+)$`)
	discBoldRe         = regexp.MustCompile(`\*\*[^*]+\*\*`)
	discItalicRe       = regexp.MustCompile(`\*([^*]+)\*`)
	discDefaultLabelRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(default|recommended|rekomendasi)_*\s*:_*\s*(.+)$`)
)

// parseDiscoveryOptions extracts selectable choices or quick-default actions
// from an interviewer message.
func parseDiscoveryOptions(resp string) []pickItem {
	lines := strings.Split(strings.ReplaceAll(resp, "\r", ""), "\n")
	var explicit []pickItem
	var questions []string
	var defaults []string

	var curQNum string
	curDefIdx := -1
	curDefExplicit := false

	for _, raw := range lines {
		ln := strings.TrimSpace(raw)
		if ln == "" {
			continue
		}
		if isDiscoverySectionBreak(ln) {
			curQNum = ""
			curDefIdx = -1
			curDefExplicit = false
			continue
		}
		if m := discNumberedRe.FindStringSubmatch(ln); m != nil {
			q := strings.TrimSpace(m[2])
			curQNum = m[1]
			curDefIdx = -1
			curDefExplicit = false
			questions = append(questions, m[1]+". "+stripMarkdown(q))
			if def, isExplicit := extractInlineDefault(q); def != "" {
				curDefIdx = len(defaults)
				defaults = append(defaults, m[1]+". "+def)
				curDefExplicit = isExplicit
			}
			continue
		}
		if m := discBulletOptRe.FindStringSubmatch(ln); m != nil {
			txt := strings.TrimSpace(m[4])
			val := stripMarkdown(txt)
			if val == "" {
				continue
			}
			explicit = append(explicit, pickItem{
				label: truncateLabel(txt, 72),
				value: val,
			})
			continue
		}
		if curQNum != "" && !curDefExplicit {
			if def := extractDefaultLabel(ln); def != "" {
				entry := curQNum + ". " + def
				if curDefIdx >= 0 {
					defaults[curDefIdx] = entry
				} else {
					curDefIdx = len(defaults)
					defaults = append(defaults, entry)
				}
				curDefExplicit = true
			}
		}
	}

	var opts []pickItem
	if len(defaults) > 0 {
		opts = append(opts, pickItem{
			label: "✓ " + defaultDiscoveryFallback,
			desc:  truncateLabel(strings.Join(defaults, " | "), 48),
			value: defaultDiscoveryFallback + ": " + strings.Join(defaults, "; "),
		})
	} else if len(questions) > 0 {
		opts = append(opts, pickItem{
			label: "✓ " + defaultDiscoveryFallback,
			desc:  "proceed with standard assumptions",
			value: defaultDiscoveryFallback,
		})
	}
	for _, ex := range explicit {
		if len(opts) >= 5 {
			break
		}
		opts = append(opts, ex)
	}
	if len(opts) < 5 && len(questions) > 0 && len(explicit) == 0 {
		for _, d := range defaults {
			if len(opts) >= 5 {
				break
			}
			opts = append(opts, pickItem{
				label: truncateLabel(d, 72),
				value: d,
			})
		}
	}
	return opts
}

func isDiscoverySectionBreak(ln string) bool {
	if strings.HasPrefix(ln, "#") || strings.HasPrefix(strings.ToUpper(ln), "STATUS:") {
		return true
	}
	trimmed := strings.Trim(ln, "-=*_ ")
	return len(ln) >= 3 && trimmed == ""
}

func extractInlineDefault(q string) (string, bool) {
	noBold := discBoldRe.ReplaceAllString(q, "")
	im := discItalicRe.FindAllStringSubmatch(noBold, -1)
	if len(im) > 0 {
		lastItalic := strings.TrimSpace(im[len(im)-1][1])
		if def := extractDefaultLabel(lastItalic); def != "" {
			return def, true
		}
	}
	if def := extractDefaultLabel(q); def != "" {
		return def, true
	}
	if len(im) > 0 {
		return stripMarkdown(im[len(im)-1][1]), false
	}
	return "", false
}

func extractDefaultLabel(raw string) string {
	clean := stripMarkdown(raw)
	loc := discDefaultLabelRe.FindStringSubmatchIndex(clean)
	if loc == nil {
		return ""
	}
	prefix := clean[loc[0]:loc[2]]
	label := clean[loc[2]:loc[3]]
	val := strings.TrimSpace(clean[loc[4]:loc[5]])
	if strings.Contains(prefix, "_") {
		val = strings.TrimRight(val, "_")
	}
	for strings.HasSuffix(val, ")") && strings.Count(val, ")") > strings.Count(val, "(") {
		val = strings.TrimSpace(strings.TrimSuffix(val, ")"))
	}
	for strings.HasSuffix(val, "]") && strings.Count(val, "]") > strings.Count(val, "[") {
		val = strings.TrimSpace(strings.TrimSuffix(val, "]"))
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return ""
	}
	return label + ": " + val
}

func discoveryOptionValue(opt pickItem) string {
	if v := strings.TrimSpace(opt.value); v != "" {
		return v
	}
	if lbl := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(opt.label), "✓")); lbl != "" {
		return lbl
	}
	return defaultDiscoveryFallback
}

func stripMarkdown(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "*", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

func truncateLabel(s string, maxLen int) string {
	s = strings.Join(strings.Fields(stripMarkdown(s)), " ")
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen-1]) + "…"
}

func (m *Model) renderDiscoveryWidget(w int) string {
	if len(m.discOpts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(sInfo.Bold(true).Render("Quick Discovery Choices"))
	b.WriteString(sDim.Render("  Ctrl+N/P select · Enter send · Tab edit · Alt+1..5"))
	b.WriteByte('\n')
	for i, opt := range m.discOpts {
		prefix := "  "
		st := sDim
		if i == m.discCursor {
			prefix = sSel.Render("❯ ")
			st = sSel
		}
		num := sFaint.Render("[" + strconv.Itoa(i+1) + "] ")
		line := prefix + num + st.Render(opt.label)
		if opt.desc != "" {
			line += " " + sFaint.Render("— "+opt.desc)
		}
		b.WriteString(truncStr(line, max(10, w-4)))
		b.WriteByte('\n')
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cFaint).Padding(0, 1).Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}
