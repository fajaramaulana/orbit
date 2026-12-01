package orchestrator

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// CustomCommand represents a user-defined slash command loaded from
// ~/.config/orbit/commands/<name>.md.
type CustomCommand struct {
	Name        string
	Description string
	Mode        string // optional: loop | direct | ask
	Model       string // optional model override
	Template    string
	FilePath    string
}

const sampleCustomCommand = `---
description: Quick code review of current git diff
mode: ask
---
Review the code changes in this repository (check ` + "`git diff`" + `) focusing on: $ARGUMENTS
Provide concise per-file findings and suggested fixes.
`

// LoadCustomCommands scans dir for *.md templates. When dir does not exist
// yet, it creates the directory and seeds one lightweight example template.
func LoadCustomCommands(dir string) ([]CustomCommand, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
			return nil, mkErr
		}
		_ = writeFileAtomic(filepath.Join(dir, "review-diff.md"), []byte(sampleCustomCommand))
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var cmds []CustomCommand
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		cmd := parseCustomCommandFile(name, p, string(b))
		if strings.TrimSpace(cmd.Template) == "" {
			continue
		}
		cmds = append(cmds, cmd)
	}
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].Name < cmds[j].Name })
	return cmds, nil
}

func parseCustomCommandFile(name, path, raw string) CustomCommand {
	c := CustomCommand{
		Name:        name,
		Description: "Custom command (" + name + ".md)",
		FilePath:    path,
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(norm, "---\n") {
		if end := strings.Index(norm[4:], "\n---"); end >= 0 {
			fm := norm[4 : 4+end]
			body := norm[4+end+4:]
			body = strings.TrimPrefix(body, "\n")
			parseFrontmatter(fm, &c)
			c.Template = strings.TrimSpace(body)
			return c
		}
	}
	c.Template = strings.TrimSpace(norm)
	return c
}

func parseFrontmatter(fm string, c *CustomCommand) {
	for ln := range strings.SplitSeq(fm, "\n") {
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "description", "desc":
			if v != "" {
				c.Description = v
			}
		case "mode":
			c.Mode = strings.ToLower(v)
		case "model":
			c.Model = v
		}
	}
}

var argPlaceholderRe = regexp.MustCompile(`\$ARGUMENTS|\$([1-9][0-9]*)`)

// ExpandCommandTemplate substitutes $ARGUMENTS and positional $1, $2, ...
// placeholders in tmpl.
func ExpandCommandTemplate(tmpl string, args []string) string {
	allArgs := strings.Join(args, " ")
	out := argPlaceholderRe.ReplaceAllStringFunc(tmpl, func(tok string) string {
		if tok == "$ARGUMENTS" {
			return allArgs
		}
		idx, err := strconv.Atoi(tok[1:])
		if err != nil || idx <= 0 || idx > len(args) {
			return ""
		}
		return args[idx-1]
	})
	return strings.TrimSpace(out)
}

// SplitCommandArgs splits an argument string respecting simple single/double
// quotes so `/cmd "foo bar" baz` yields `["foo bar", "baz"]`.
func SplitCommandArgs(s string) []string {
	var args []string
	var cur strings.Builder
	var quote rune
	inTok := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inTok = true
		case r == ' ' || r == '\t' || r == '\n':
			if inTok {
				args = append(args, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteRune(r)
			inTok = true
		}
	}
	if inTok {
		args = append(args, cur.String())
	}
	return args
}
