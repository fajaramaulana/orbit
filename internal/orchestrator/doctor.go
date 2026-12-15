package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/verifier"
)

// Doctor check status constants.
const (
	CheckPass = "PASS"
	CheckWarn = "WARN"
	CheckFail = "FAIL"
)

// DoctorCheck represents one diagnostic check performed by `orbit doctor`.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // PASS | WARN | FAIL
	Detail string `json:"detail"`
}

// DoctorReport is the aggregated result of `orbit doctor`.
type DoctorReport struct {
	OK     bool          `json:"ok"`
	Passed int           `json:"passed"`
	Warned int           `json:"warned"`
	Failed int           `json:"failed"`
	Checks []DoctorCheck `json:"checks"`
}

func (r *DoctorReport) add(name, status, detail string) {
	r.Checks = append(r.Checks, DoctorCheck{Name: name, Status: status, Detail: detail})
	switch status {
	case CheckPass:
		r.Passed++
	case CheckWarn:
		r.Warned++
	case CheckFail:
		r.Failed++
	}
	r.OK = r.Failed == 0
}

// DoctorDeps allows injecting system lookups and commands in unit tests.
type DoctorDeps struct {
	LookPath           func(file string) (string, error)
	RunCmd             func(ctx context.Context, dir, bin string, args ...string) (string, error)
	ProviderOverride   string
	FindProvider       func(providerName, binOverride string) (runner.Provider, string, error)
	ListProviderModels func(ctx context.Context, p runner.Provider, bin string) ([][2]string, error)
	FindAgy            func() (string, error) // legacy test hook
	ListModels         func(ctx context.Context, bin string) ([][2]string, error)
	Getenv             func(key string) string
	Environ            func() []string
}

func defaultDoctorDeps() DoctorDeps {
	return DoctorDeps{
		LookPath: exec.LookPath,
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(cctx, bin, args...)
			if dir != "" {
				cmd.Dir = dir
			}
			cmd.Stdin = nil
			b, err := cmd.CombinedOutput()
			return strings.TrimSpace(string(b)), err
		},
		FindAgy:    runner.FindBinary,
		ListModels: runner.ListModels,
		Getenv:     os.Getenv,
		Environ:    os.Environ,
	}
}

func mergeDoctorDeps(in *DoctorDeps) DoctorDeps {
	d := defaultDoctorDeps()
	if in == nil {
		return d
	}
	if in.LookPath != nil {
		d.LookPath = in.LookPath
	}
	if in.RunCmd != nil {
		d.RunCmd = in.RunCmd
	}
	if in.ProviderOverride != "" {
		d.ProviderOverride = in.ProviderOverride
	}
	if in.FindProvider != nil {
		d.FindProvider = in.FindProvider
	}
	if in.ListProviderModels != nil {
		d.ListProviderModels = in.ListProviderModels
	}
	if in.FindAgy != nil {
		d.FindAgy = in.FindAgy
	}
	if in.ListModels != nil {
		d.ListModels = in.ListModels
	}
	if in.Getenv != nil {
		d.Getenv = in.Getenv
	}
	if in.Environ != nil {
		d.Environ = in.Environ
	}
	return d
}

// RunDoctor executes all diagnostic checks for `orbit doctor`.
func RunDoctor(ctx context.Context, cwd string, customDeps *DoctorDeps) DoctorReport {
	if ctx == nil {
		ctx = context.Background()
	}
	deps := mergeDoctorDeps(customDeps)
	var rep DoctorReport

	// 1. config.toml syntax
	cfgPath := ConfigPath()
	cfg, cfgErr := LoadConfigWithErr(false)
	if _, statErr := os.Stat(cfgPath); os.IsNotExist(statErr) {
		rep.add("config", CheckWarn, fmt.Sprintf("%s not found (built-in defaults active)", cfgPath))
	} else if cfgErr != nil {
		rep.add("config", CheckFail, fmt.Sprintf("invalid TOML syntax in %s: %v", cfgPath, cfgErr))
	} else {
		rep.add("config", CheckPass, fmt.Sprintf("%s valid TOML", cfgPath))
	}

	// 2. provider binary (path & version)
	if strings.TrimSpace(deps.ProviderOverride) != "" {
		cfg.SetProviderOverride(deps.ProviderOverride)
	}
	provName := strings.TrimSpace(cfg.Provider)
	effBin := cfg.EffectiveBinaryFor(provName)
	var prov runner.Provider
	var provBin string
	var provErr error

	switch {
	case deps.FindProvider != nil:
		prov, provBin, provErr = deps.FindProvider(provName, effBin)
	case customDeps != nil && customDeps.FindAgy != nil && effBin == "" && provName == "":
		provBin, provErr = deps.FindAgy()
		if provErr == nil {
			prov = runner.InferProviderFromBinary(provBin)
		}
	default:
		if effBin != "" {
			if _, err := os.Stat(effBin); err != nil {
				if p, lerr := deps.LookPath(effBin); lerr == nil {
					effBin = p
				} else {
					provErr = fmt.Errorf("configured binary %q not found", effBin)
				}
			}
		}
		if provErr == nil {
			prov, provBin, provErr = runner.ResolveProvider(provName, effBin)
		}
	}
	if prov == nil {
		if agy, ok := runner.GetProvider("agy"); ok {
			prov = agy
		}
	}
	provLabel := "agent"
	if prov != nil {
		provLabel = prov.Name()
		cfg.ApplyProviderDefaults(prov, false)
	}

	var availableModels [][2]string
	var modelsErr error
	if provErr != nil {
		rep.add("provider_binary", CheckFail, provErr.Error())
		rep.add("provider_auth", CheckFail, "skipped because no provider CLI binary was found")
		rep.add("models", CheckWarn, "skipped because no provider CLI binary was found")
	} else {
		ver, verr := deps.RunCmd(ctx, cwd, provBin, "--version")
		verLine := firstLine(ver)
		if verr != nil || verLine == "" {
			rep.add("provider_binary", CheckPass, fmt.Sprintf("%s: %s (version unavailable)", provLabel, provBin))
		} else {
			rep.add("provider_binary", CheckPass, fmt.Sprintf("%s: %s (%s)", provLabel, provBin, verLine))
		}

		caps := prov.Capabilities()
		if !caps.ListModels {
			rep.add("provider_auth", CheckPass, fmt.Sprintf("%s CLI ready (static model presets)", provLabel))
			rep.add("models", CheckPass, fmt.Sprintf("heavy=%s fast=%s (static preset; %s does not list remote models)",
				cfg.HeavyModel, cfg.FastModel, provLabel))
		} else {
			// 3. provider auth / connectivity via model listing
			switch {
			case deps.ListProviderModels != nil:
				availableModels, modelsErr = deps.ListProviderModels(ctx, prov, provBin)
			case customDeps != nil && customDeps.ListModels != nil:
				availableModels, modelsErr = deps.ListModels(ctx, provBin)
			default:
				availableModels, modelsErr = prov.ListModels(ctx, provBin)
			}
			if modelsErr != nil || len(availableModels) == 0 {
				detail := fmt.Sprintf("failed to list models (check `%s` authentication/connectivity)", provLabel)
				if modelsErr != nil {
					detail = fmt.Sprintf("`%s models` failed: %v", provLabel, modelsErr)
				}
				rep.add("provider_auth", CheckFail, detail)
				rep.add("models", CheckWarn, fmt.Sprintf("skipped model validation (`%s models` unavailable)", provLabel))
			} else {
				rep.add("provider_auth", CheckPass, fmt.Sprintf("connected (%d models available)", len(availableModels)))

				// 4. Validate heavy_model, fast_model, heavy_chain, fast_chain
				availSet := make(map[string]bool, len(availableModels))
				for _, m := range availableModels {
					availSet[m[0]] = true
				}
				var invalid []string
				checkModel := func(label, id string) {
					id = strings.TrimSpace(id)
					if id == "" {
						return
					}
					if !availSet[id] {
						invalid = append(invalid, fmt.Sprintf("%s=%q", label, id))
					}
				}
				checkModel("heavy_model", cfg.HeavyModel)
				checkModel("fast_model", cfg.FastModel)
				checkModel("planner_model", cfg.PlannerModel)
				checkModel("coder_model", cfg.CoderModel)
				for _, m := range cfg.HeavyChain {
					if m != cfg.HeavyModel {
						checkModel("heavy_chain", m)
					}
				}
				for _, m := range cfg.FastChain {
					if m != cfg.FastModel {
						checkModel("fast_chain", m)
					}
				}
				if len(invalid) > 0 {
					rep.add("models", CheckFail, fmt.Sprintf("unknown model(s) not in `%s models`: %s", provLabel, strings.Join(invalid, ", ")))
				} else {
					rep.add("models", CheckPass, fmt.Sprintf("heavy=%s fast=%s (+ %d/%d chain entries valid)",
						cfg.HeavyModel, cfg.FastModel, len(cfg.HeavyChain), len(cfg.FastChain)))
				}
			}
		}
	}

	// 5. git binary
	if gitPath, err := deps.LookPath("git"); err != nil {
		rep.add("git", CheckFail, "`git` not found in PATH")
	} else {
		gver, _ := deps.RunCmd(ctx, cwd, gitPath, "--version")
		detail := gitPath
		if line := firstLine(gver); line != "" {
			detail = fmt.Sprintf("%s (%s)", gitPath, line)
		}
		rep.add("git", CheckPass, detail)
	}

	// 6. $EDITOR / $VISUAL
	editor := strings.TrimSpace(deps.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(deps.Getenv("EDITOR"))
	}
	if editor == "" {
		rep.add("editor", CheckWarn, "$EDITOR / $VISUAL not set (Ctrl+G falls back to vi/nano)")
	} else {
		fields := strings.Fields(editor)
		if len(fields) > 0 {
			if _, err := deps.LookPath(fields[0]); err != nil {
				rep.add("editor", CheckWarn, fmt.Sprintf("$EDITOR=%q binary %q not found in PATH", editor, fields[0]))
			} else {
				rep.add("editor", CheckPass, editor)
			}
		}
	}

	// 7. Optional utilities: clipboard (xclip / wl-paste / pbpaste) & notify-send
	var clipFound, notifyFound string
	for _, c := range []string{"wl-paste", "xclip", "xsel", "pbpaste"} {
		if p, err := deps.LookPath(c); err == nil {
			clipFound = c + " (" + p + ")"
			break
		}
	}
	for _, n := range []string{"notify-send", "osascript"} {
		if p, err := deps.LookPath(n); err == nil {
			notifyFound = n + " (" + p + ")"
			break
		}
	}
	switch {
	case clipFound != "" && notifyFound != "":
		rep.add("optional_utils", CheckPass, fmt.Sprintf("clipboard=%s; notify=%s", clipFound, notifyFound))
	case clipFound != "" || notifyFound != "":
		var parts []string
		if clipFound != "" {
			parts = append(parts, "clipboard="+clipFound)
		} else {
			parts = append(parts, "clipboard=missing (install xclip or wl-paste)")
		}
		if notifyFound != "" {
			parts = append(parts, "notify="+notifyFound)
		} else {
			parts = append(parts, "notify=missing (install notify-send)")
		}
		rep.add("optional_utils", CheckWarn, strings.Join(parts, "; "))
	default:
		rep.add("optional_utils", CheckWarn, "clipboard (xclip/wl-paste) & notify-send not found")
	}

	// 8. Git repo status
	repo := DetectRepo(cwd)
	if !repo.IsGit {
		rep.add("git_repo", CheckWarn, fmt.Sprintf("%s is not a git repository", repo.Cwd))
	} else {
		wt := ""
		if repo.IsWorktree {
			wt = " · worktree:" + repo.WorktreeName
		}
		dirty := "clean"
		if repo.Staged+repo.Modified+repo.Untracked > 0 {
			dirty = fmt.Sprintf("+%d staged ~%d modified ?%d untracked", repo.Staged, repo.Modified, repo.Untracked)
		}
		rep.add("git_repo", CheckPass, fmt.Sprintf("branch=%s%s (%s)", repo.Branch, wt, dirty))
	}

	// 9. Verifier detected / override
	override := strings.TrimSpace(deps.Getenv("ORBIT_VERIFY"))
	overrideSrc := ""
	if override != "" {
		overrideSrc = "ORBIT_VERIFY"
	} else if rc := cfg.VerifyCmdForRepo(repo); rc != "" {
		override = rc
		overrideSrc = "config.toml"
	}
	vplan := verifier.DetectForChanges(repo.Cwd, override)
	if len(vplan.Steps) == 0 {
		rep.add("verifier", CheckWarn, "no verification steps detected (set ORBIT_VERIFY or verify_cmd in config.toml)")
	} else {
		var stepNames []string
		for _, st := range vplan.Steps {
			stepNames = append(stepNames, st.Name)
		}
		detail := fmt.Sprintf("stack=%s · steps=%s", vplan.StackLabel(), strings.Join(stepNames, ", "))
		if overrideSrc != "" {
			detail += " (override: " + overrideSrc + ")"
		}
		if subs := verifier.SubModules(repo.Cwd); len(subs) > 0 && overrideSrc == "" {
			detail += fmt.Sprintf(" · %d sub-module(s)", len(subs))
		}
		rep.add("verifier", CheckPass, detail)
	}

	// 10. Local rules (AGENTS.md / CLAUDE.md + global rules + /remember)
	convs := RepoConventionFiles(repo)
	grules := GlobalRuleFiles()
	hasRepoRules := LoadRepoRules(repo) != ""
	var ruleParts []string
	if len(convs) > 0 {
		ruleParts = append(ruleParts, "repo: "+strings.Join(convs, ", "))
	}
	if len(grules) > 0 {
		ruleParts = append(ruleParts, fmt.Sprintf("global: %d file(s)", len(grules)))
	}
	if hasRepoRules {
		ruleParts = append(ruleParts, "/remember active")
	}
	if len(ruleParts) == 0 {
		rep.add("local_rules", CheckWarn, "no AGENTS.md / CLAUDE.md or global rules detected")
	} else {
		rep.add("local_rules", CheckPass, strings.Join(ruleParts, " · "))
	}

	// 11. ToS guardrails (official binary name + clean environment)
	var tosErrs []string
	if err := runner.ValidateEnv(deps.Environ()); err != nil {
		tosErrs = append(tosErrs, err.Error())
	}
	if provErr == nil && provBin != "" {
		if err := runner.ValidateBinaryName(provBin); err != nil {
			tosErrs = append(tosErrs, err.Error())
		}
	}
	if len(tosErrs) > 0 {
		rep.add("tos_guardrails", CheckFail, strings.Join(tosErrs, "; "))
	} else {
		rep.add("tos_guardrails", CheckPass, fmt.Sprintf("official %s CLI path and clean environment verified", provLabel))
	}

	return rep
}

func firstLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}
