package runner

import (
	"context"
	"os"
	"path/filepath"
)

type agyProvider struct{}

func init() {
	RegisterProvider(&agyProvider{})
}

func (p *agyProvider) Name() string        { return "agy" }
func (p *agyProvider) DisplayName() string { return "Antigravity (agy)" }
func (p *agyProvider) BinaryNames() []string {
	return []string{"agy"}
}

func (p *agyProvider) Capabilities() Capabilities {
	return Capabilities{
		Effort:       true,
		Mode:         true,
		Conversation: true,
		ListModels:   true,
		MCP:          true,
		SelfUpdate:   true,
		StreamJSON:   true,
		PrintTimeout: true,
		DisableSlash: true,
		Subagents:    true,
	}
}

func (p *agyProvider) FindBinary() (string, error) {
	var fallbacks []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		fallbacks = append(fallbacks,
			filepath.Join(home, ".gemini", "bin", "agy"),
			filepath.Join(home, ".local", "bin", "agy"),
		)
	}
	fallbacks = append(fallbacks, "/usr/local/bin/agy")
	return findBinaryInPaths("ORBIT_AGY_BIN", "agy", fallbacks, p.ValidateBinary)
}

func (p *agyProvider) ValidateBinary(bin string) error {
	return ValidateBinaryForProvider(p, bin)
}

func (p *agyProvider) BuildArgs(o Options) []string {
	prompt := TruncateMiddle(o.Prompt, MaxPromptBytes)
	args := []string{"-p", prompt, "--output-format", "stream-json", "--disable-slash-commands"}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	if o.Mode != "" {
		args = append(args, "--mode", o.Mode)
	}
	if o.Conversation != "" {
		args = append(args, "--conversation", o.Conversation)
	}
	if o.PrintTimeout > 0 {
		args = append(args, "--print-timeout", formatDuration(o.PrintTimeout))
	}
	if o.SkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	return append(args, o.ExtraArgs...)
}

func (p *agyProvider) ParseLine(line []byte) []Event {
	return parseAgyLine(line)
}

func (p *agyProvider) DefaultModels() (string, string, []string, []string) {
	return "gemini-4-neon-high", "gemini-3.8-flash-medium",
		[]string{"gemini-4-neon-high", "claude-opus-5-5-high", "gemini-4-argon-high"},
		[]string{"gemini-3.8-flash-medium", "gemini-3.8-flash-high", "gemini-4-carbon-medium"}
}

func (p *agyProvider) ListModels(ctx context.Context, bin string) ([][2]string, error) {
	return listAgyModels(ctx, bin)
}

func (p *agyProvider) RunMCP(ctx context.Context, bin string, args ...string) (string, error) {
	return runSubcommandMCP(ctx, p, bin, args...)
}

func (p *agyProvider) UpdateCLI(ctx context.Context, bin string) (string, error) {
	return updateAgyCLI(ctx, bin)
}
