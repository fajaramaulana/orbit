package orchestrator

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CrossRepoSession represents a session discovered across all repositories
// under ~/.local/share/orbit/sessions/*/*.
type CrossRepoSession struct {
	RepoPath      string    `json:"repo_path"`
	RepoHash      string    `json:"repo_hash"`
	SessionID     string    `json:"session_id"`
	Name          string    `json:"name,omitempty"`
	Status        string    `json:"status"`
	Phase         Phase     `json:"phase"`
	Goal          string    `json:"goal"`
	Iterations    int       `json:"iterations"`
	MaxIter       int       `json:"max_iter"`
	TotalTokens   int       `json:"total_tokens"`
	UpdatedAt     time.Time `json:"updated_at"`
	ResumeCommand string    `json:"resume_command"`
}

// ListAllSessions scans ~/.local/share/orbit/sessions/*/* and returns sessions
// across every repository, optionally filtered by a case-insensitive substring
// query against repo path, session ID, name, status, or goal/summary.
func ListAllSessions(query string) []CrossRepoSession {
	root := filepath.Join(DataDir(), "sessions")
	repoDirs, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var out []CrossRepoSession
	for _, rd := range repoDirs {
		if !rd.IsDir() {
			continue
		}
		repoHash := rd.Name()
		sessDirs, err := os.ReadDir(filepath.Join(root, repoHash))
		if err != nil {
			continue
		}
		for _, sd := range sessDirs {
			if !sd.IsDir() {
				continue
			}
			statePath := filepath.Join(root, repoHash, sd.Name(), "state.json")
			b, err := os.ReadFile(statePath)
			if err != nil {
				continue
			}
			var s Session
			if err := json.Unmarshal(b, &s); err != nil {
				continue
			}
			if s.ID == "" {
				s.ID = sd.Name()
			}
			goalSummary := sessionGoalSummary(&s)
			resumeCmd := buildResumeCommand(s.RepoCwd, s.ID)
			iter := s.CurrentIter
			if s.CompletedIter > iter {
				iter = s.CompletedIter
			}
			item := CrossRepoSession{
				RepoPath:      s.RepoCwd,
				RepoHash:      repoHash,
				SessionID:     s.ID,
				Name:          s.Name,
				Status:        s.Status,
				Phase:         s.Phase,
				Goal:          goalSummary,
				Iterations:    iter,
				MaxIter:       s.MaxIter,
				TotalTokens:   s.TotalTokens,
				UpdatedAt:     s.UpdatedAt,
				ResumeCommand: resumeCmd,
			}
			if q != "" && !matchesSessionQuery(item, q) {
				continue
			}
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func sessionGoalSummary(s *Session) string {
	if s.Goal != nil && strings.TrimSpace(s.Goal.Objective) != "" {
		return oneLineStr(s.Goal.Objective, 120)
	}
	if strings.TrimSpace(s.Name) != "" && strings.TrimSpace(s.Task) != "" {
		return oneLineStr(s.Name+": "+s.Task, 120)
	}
	if strings.TrimSpace(s.Task) != "" {
		return oneLineStr(s.Task, 120)
	}
	if strings.TrimSpace(s.Name) != "" {
		return oneLineStr(s.Name, 120)
	}
	return "(no description)"
}

func buildResumeCommand(repoPath, sessionID string) string {
	if strings.TrimSpace(repoPath) == "" {
		return fmt.Sprintf("orbit -resume %s", sessionID)
	}
	return fmt.Sprintf("orbit -dir %s -resume %s", shellQuotePath(repoPath), sessionID)
}

func shellQuotePath(p string) string {
	if !strings.ContainsAny(p, " \t\n'\"\\$`!&;()<>|*?[]") {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

func matchesSessionQuery(item CrossRepoSession, lowQuery string) bool {
	haystack := strings.ToLower(strings.Join([]string{
		item.RepoPath,
		item.RepoHash,
		item.SessionID,
		item.Name,
		item.Status,
		string(item.Phase),
		item.Goal,
	}, " "))
	return strings.Contains(haystack, lowQuery)
}
