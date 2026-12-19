package orchestrator

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/fajaramaulana/orbit/internal/runner"
)

const maxSkillDiskBytes = 512 * 1024

// Skill represents an on-demand ECC SKILL.md pack loaded from ~/.config/orbit/skills/.
type Skill struct {
	Name        string
	Description string
	Origin      string
	Tags        []string
	Triggers    []string
	Globs       []string
	Roles       []string // planner | coder | reviewer (empty = all)
	Body        string
	FilePath    string
}

// LoadSkills scans dir for ECC skill packs (<dir>/<name>/SKILL.md) and flat
// markdown skills (<dir>/<name>.md). Missing directory returns (nil, nil).
// Malformed, binary, oversized, or empty files are skipped fail-open.
func LoadSkills(dir string) ([]Skill, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var skills []Skill
	seen := map[string]bool{}
	for _, ent := range ents {
		name := ent.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		isDir := ent.IsDir()
		if !isDir && ent.Type()&os.ModeSymlink != 0 {
			st, statErr := os.Stat(fullPath)
			if statErr != nil {
				continue
			}
			isDir = st.IsDir()
		}
		if isDir {
			skillPath := findSkillMarkdown(fullPath)
			if skillPath == "" {
				continue
			}
			sk, ok := loadSkillFile(strings.ToLower(strings.TrimSpace(name)), skillPath)
			if ok && !seen[sk.Name] {
				seen[sk.Name] = true
				skills = append(skills, sk)
			}
			continue
		}
		if !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		base := strings.TrimSuffix(name, filepath.Ext(name))
		base = strings.ToLower(strings.TrimSpace(base))
		if base == "" {
			continue
		}
		sk, ok := loadSkillFile(base, fullPath)
		if ok && !seen[sk.Name] {
			seen[sk.Name] = true
			skills = append(skills, sk)
		}
	}

	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})
	return skills, nil
}

func findSkillMarkdown(dir string) string {
	for _, cand := range []string{"SKILL.md", "skill.md"} {
		p := filepath.Join(dir, cand)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func loadSkillFile(defaultName, path string) (Skill, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxSkillDiskBytes {
		return Skill{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return Skill{}, false
	}
	sk := parseSkillMarkdown(defaultName, path, string(data))
	if strings.TrimSpace(sk.Body) == "" {
		return Skill{}, false
	}
	return sk, true
}

func parseSkillMarkdown(defaultName, path, raw string) Skill {
	sk := Skill{
		Name:     strings.ToLower(strings.TrimSpace(defaultName)),
		FilePath: path,
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(norm, "---\n") {
		if end := strings.Index(norm[4:], "\n---"); end >= 0 {
			fm := norm[4 : 4+end]
			body := strings.TrimPrefix(norm[4+end+4:], "\n")
			parseSkillFrontmatter(fm, &sk)
			sk.Body = strings.TrimSpace(body)
		} else {
			sk.Body = strings.TrimSpace(norm)
		}
	} else {
		sk.Body = strings.TrimSpace(norm)
	}
	if sk.Name == "" {
		sk.Name = strings.ToLower(strings.TrimSpace(defaultName))
	}
	if sk.Description == "" {
		sk.Description = inferSkillDescription(sk.Body)
	}
	return sk
}

func parseSkillFrontmatter(fm string, sk *Skill) {
	lines := strings.Split(fm, "\n")
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		trim := strings.TrimSpace(ln)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		// Skip nested YAML keys we don't directly map unless top-level.
		if len(ln) > 0 && (ln[0] == ' ' || ln[0] == '\t') {
			continue
		}
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)

		// Multiline scalar block (> or |)
		if val == ">" || val == "|" || val == ">-" || val == "|-" {
			var block []string
			for j := i + 1; j < len(lines); j++ {
				next := lines[j]
				if strings.TrimSpace(next) == "" {
					block = append(block, "")
					i = j
					continue
				}
				if len(next) > 0 && (next[0] == ' ' || next[0] == '\t') {
					block = append(block, strings.TrimSpace(next))
					i = j
					continue
				}
				break
			}
			joined := strings.TrimSpace(strings.Join(block, " "))
			if key == "description" || key == "desc" {
				sk.Description = joined
			}
			continue
		}

		// Multiline YAML list (- item)
		if val == "" {
			var list []string
			for j := i + 1; j < len(lines); j++ {
				nextTrim := strings.TrimSpace(lines[j])
				if nextTrim == "" {
					i = j
					continue
				}
				if strings.HasPrefix(nextTrim, "- ") {
					item := unquoteYAML(strings.TrimPrefix(nextTrim, "- "))
					if item != "" {
						list = append(list, item)
					}
					i = j
					continue
				}
				// Nested metadata block (e.g. metadata:\n  origin: ecc)
				if len(lines[j]) > 0 && (lines[j][0] == ' ' || lines[j][0] == '\t') {
					if nk, nv, nok := strings.Cut(nextTrim, ":"); nok {
						nkey := strings.ToLower(strings.TrimSpace(nk))
						nval := unquoteYAML(nv)
						if nkey == "origin" && sk.Origin == "" {
							sk.Origin = nval
						}
					}
					i = j
					continue
				}
				break
			}
			assignSkillListField(sk, key, list)
			continue
		}

		switch key {
		case "name":
			if u := strings.ToLower(unquoteYAML(val)); u != "" {
				sk.Name = u
			}
		case "description", "desc":
			sk.Description = unquoteYAML(val)
		case "origin":
			sk.Origin = unquoteYAML(val)
		case "tags", "triggers", "globs", "roles":
			assignSkillListField(sk, key, parseInlineYAMLList(val))
		}
	}
}

func assignSkillListField(sk *Skill, key string, items []string) {
	if len(items) == 0 {
		return
	}
	norm := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.ToLower(strings.TrimSpace(it))
		if it != "" {
			norm = append(norm, it)
		}
	}
	switch key {
	case "tags":
		sk.Tags = norm
	case "triggers":
		sk.Triggers = norm
	case "globs":
		sk.Globs = norm
	case "roles":
		sk.Roles = norm
	}
}

func parseInlineYAMLList(val string) []string {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		inner := strings.TrimSpace(val[1 : len(val)-1])
		if inner == "" {
			return nil
		}
		parts := strings.Split(inner, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if u := unquoteYAML(p); u != "" {
				out = append(out, u)
			}
		}
		return out
	}
	if u := unquoteYAML(val); u != "" {
		return []string{u}
	}
	return nil
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			if u, err := strconv.Unquote(s); err == nil {
				return strings.TrimSpace(u)
			}
			return strings.TrimSpace(s[1 : len(s)-1])
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

func inferSkillDescription(body string) string {
	for ln := range strings.SplitSeq(body, "\n") {
		trim := strings.TrimSpace(ln)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "```") {
			continue
		}
		return oneLineStr(trim, 120)
	}
	return ""
}

// MatchSkills scores and selects up to maxSkills relevant skills for task, stack, and role.
func MatchSkills(skills []Skill, task, stackLabel, role string, maxSkills int) []Skill {
	if len(skills) == 0 {
		return nil
	}
	if maxSkills <= 0 {
		maxSkills = DefaultSkillsMaxSkills
	}
	lowTask := strings.ToLower(strings.TrimSpace(task))
	lowStack := strings.ToLower(strings.TrimSpace(stackLabel))
	combined := strings.TrimSpace(lowTask + " " + lowStack)
	if combined == "" {
		return nil
	}
	lowRole := strings.ToLower(strings.TrimSpace(role))

	type scored struct {
		skill Skill
		score int
	}
	var matches []scored
	for _, sk := range skills {
		if !skillMatchesRole(sk, lowRole) {
			continue
		}
		sc := scoreSkill(sk, lowTask, lowStack, combined)
		if sc > 0 {
			matches = append(matches, scored{skill: sk, score: sc})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].skill.Name < matches[j].skill.Name
	})
	if len(matches) > maxSkills {
		matches = matches[:maxSkills]
	}
	out := make([]Skill, len(matches))
	for i, m := range matches {
		out[i] = m.skill
	}
	return out
}

func skillMatchesRole(sk Skill, lowRole string) bool {
	if len(sk.Roles) == 0 || lowRole == "" {
		return true
	}
	for _, r := range sk.Roles {
		if r == lowRole || r == "all" || r == "*" {
			return true
		}
	}
	return false
}

func scoreSkill(sk Skill, lowTask, lowStack, combined string) int {
	score := 0
	for _, trig := range sk.Triggers {
		if trig != "" && strings.Contains(combined, trig) {
			score += 10
		}
	}
	if sk.Name != "" {
		if containsWordOrSubstr(combined, sk.Name) {
			score += 6
		}
		for tok := range strings.FieldsFuncSeq(sk.Name, func(r rune) bool {
			return r == '-' || r == '_' || r == ' '
		}) {
			if len(tok) >= 3 && containsWordOrSubstr(combined, tok) {
				score += 3
			}
		}
	}
	for _, tag := range sk.Tags {
		if tag != "" && containsWordOrSubstr(combined, tag) {
			score += 4
		}
	}
	for _, g := range sk.Globs {
		if g == "" {
			continue
		}
		// Match extension or path token from glob (e.g. "*.go", "internal/ui/**")
		clean := strings.Trim(g, "*./ ")
		if clean != "" && (containsWordOrSubstr(lowTask, clean) || containsWordOrSubstr(lowStack, clean)) {
			score += 4
		}
	}
	if lowTask != "" && sk.Description != "" {
		seen := map[string]bool{}
		for tok := range strings.FieldsFuncSeq(strings.ToLower(sk.Description), func(r rune) bool {
			return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' && r != '_'
		}) {
			if len(tok) < 4 || seen[tok] || isSkillStopWord(tok) {
				continue
			}
			seen[tok] = true
			if containsWordOrSubstr(lowTask, tok) {
				score++
			}
		}
	}
	return score
}

func containsWordOrSubstr(haystack, needle string) bool {
	if len(needle) <= 2 {
		for tok := range strings.FieldsFuncSeq(haystack, func(r rune) bool {
			switch r {
			case ' ', '\t', '\n', '\r', '/', '+', ',', '.', ':', ';', '!', '?', '(', ')', '[', ']', '{', '}', '"', '\'', '`':
				return true
			default:
				return false
			}
		}) {
			if tok == needle {
				return true
			}
		}
		return false
	}
	return strings.Contains(haystack, needle)
}

func isSkillStopWord(w string) bool {
	switch w {
	case "with", "from", "that", "this", "when", "your", "into", "about", "using", "used", "only", "code", "file", "files":
		return true
	default:
		return false
	}
}

// FormatSkillsPrompt formats matched skills into a secret-redacted, byte-capped prompt section.
func FormatSkillsPrompt(matched []Skill, maxBytes int) string {
	if len(matched) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = DefaultSkillsMaxBytes
	}
	const header = "# RELEVANT SKILLS (auto-loaded from ~/.config/orbit/skills)\n"
	if len(header) >= maxBytes {
		return ""
	}

	var b strings.Builder
	b.WriteString(header)
	for _, sk := range matched {
		desc, _ := RedactSecrets(strings.TrimSpace(sk.Description))
		body, _ := RedactSecrets(strings.TrimSpace(sk.Body))
		if body == "" {
			continue
		}
		entryHeader := "## Skill: " + sk.Name
		if desc != "" {
			entryHeader += " (" + desc + ")"
		}
		entryHeader += "\n"
		entry := entryHeader + body
		if b.Len() > len(header) {
			entry = "\n\n" + entry
		}
		rem := maxBytes - b.Len()
		if rem <= 0 {
			break
		}
		if len(entry) <= rem {
			b.WriteString(entry)
			continue
		}
		prefix := entryHeader
		if b.Len() > len(header) {
			prefix = "\n\n" + entryHeader
		}
		if rem > len(prefix)+64 {
			b.WriteString(prefix)
			b.WriteString(runner.TruncateMiddle(body, rem-len(prefix)))
		}
		break
	}
	if b.Len() == len(header) {
		return ""
	}
	out := b.String()
	if len(out) > maxBytes {
		out = runner.TruncateMiddle(out, maxBytes)
	}
	return out
}

// Skills returns a copy of the loaded on-demand skills.
func (e *Engine) Skills() []Skill {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Skill, len(e.skills))
	copy(out, e.skills)
	return out
}

// ReloadSkills reloads ECC skill packs from SkillsDir().
func (e *Engine) ReloadSkills() (int, error) {
	skills, err := LoadSkills(SkillsDir())
	if err != nil {
		return 0, err
	}
	e.mu.Lock()
	e.skills = skills
	n := len(e.skills)
	e.mu.Unlock()
	e.emitStatus()
	return n, nil
}

// SetSkillsEnabled enables or disables on-demand skill injection and persists config.
func (e *Engine) SetSkillsEnabled(enabled bool) error {
	e.mu.Lock()
	e.cfg.Skills.Enabled = &enabled
	e.cfg.normalize()
	cfg := e.cfg
	e.mu.Unlock()
	err := SaveConfig(cfg)
	e.emitStatus()
	return err
}

func (e *Engine) skillsSection(task, role string) string {
	cfg := e.Config()
	if !cfg.Skills.IsEnabled() {
		return ""
	}
	skills := e.Skills()
	if len(skills) == 0 {
		return ""
	}
	matched := MatchSkills(skills, task, e.VerifyPlan().StackLabel(), role, cfg.Skills.EffectiveMaxSkills())
	return FormatSkillsPrompt(matched, cfg.Skills.EffectiveMaxBytes())
}
