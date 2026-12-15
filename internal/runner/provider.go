package runner

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Capabilities describes which optional CLI features a Provider supports.
type Capabilities struct {
	Effort       bool
	Mode         bool
	Conversation bool
	ListModels   bool
	MCP          bool
	SelfUpdate   bool
	StreamJSON   bool
	PrintTimeout bool
	DisableSlash bool
	Subagents    bool
}

// Provider abstracts an official coding-agent CLI backend (agy, claude, codex, gemini, ...).
type Provider interface {
	Name() string
	DisplayName() string
	BinaryNames() []string
	Capabilities() Capabilities
	FindBinary() (string, error)
	ValidateBinary(bin string) error
	BuildArgs(o Options) []string
	ParseLine(line []byte) []Event
	DefaultModels() (heavy string, fast string, heavyChain []string, fastChain []string)
	ListModels(ctx context.Context, bin string) ([][2]string, error)
	RunMCP(ctx context.Context, bin string, args ...string) (string, error)
	UpdateCLI(ctx context.Context, bin string) (string, error)
}

var (
	providerMu       sync.RWMutex
	providerRegistry = map[string]Provider{}
)

// DefaultProviderOrder defines the auto-detection priority when no provider is configured.
func DefaultProviderOrder() []string {
	return []string{"agy", "claude", "codex", "gemini"}
}

// RegisterProvider registers a provider in the global thread-safe registry.
func RegisterProvider(p Provider) {
	if p == nil {
		return
	}
	name := strings.ToLower(strings.TrimSpace(p.Name()))
	if name == "" {
		return
	}
	providerMu.Lock()
	defer providerMu.Unlock()
	providerRegistry[name] = p
}

// GetProvider looks up a registered provider by name (case-insensitive).
func GetProvider(name string) (Provider, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return nil, false
	}
	providerMu.RLock()
	defer providerMu.RUnlock()
	p, ok := providerRegistry[name]
	return p, ok
}

// RegisteredProviders returns all registered provider names in deterministic order
// (DefaultProviderOrder first, then any custom providers sorted alphabetically).
func RegisteredProviders() []string {
	providerMu.RLock()
	defer providerMu.RUnlock()

	seen := make(map[string]bool, len(providerRegistry))
	var out []string
	for _, name := range DefaultProviderOrder() {
		if _, ok := providerRegistry[name]; ok {
			out = append(out, name)
			seen[name] = true
		}
	}
	var extra []string
	for name := range providerRegistry {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

// AutoDetectProvider searches PATH and standard install locations for the first
// available registered provider CLI.
func AutoDetectProvider() (Provider, string, error) {
	order := RegisteredProviders()
	if len(order) == 0 {
		return nil, "", errors.New("no providers registered")
	}
	var checked []string
	for _, name := range order {
		p, ok := GetProvider(name)
		if !ok {
			continue
		}
		checked = append(checked, name)
		if bin, err := p.FindBinary(); err == nil && bin != "" {
			return p, bin, nil
		}
	}
	return nil, "", fmt.Errorf("no supported agent CLI found in PATH (checked: %s); install one or set --provider / ORBIT_PROVIDER", strings.Join(checked, ", "))
}

// InferProviderFromBinary guesses the provider from a binary path/name.
// Falls back to the agy provider (if registered) when unrecognized.
func InferProviderFromBinary(bin string) Provider {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(bin)), ".exe"))
	for _, name := range RegisteredProviders() {
		p, ok := GetProvider(name)
		if !ok {
			continue
		}
		for _, bn := range p.BinaryNames() {
			bnLow := strings.ToLower(bn)
			if base == bnLow || base == "fake-"+bnLow || strings.HasPrefix(base, bnLow+"-") {
				return p
			}
		}
	}
	if p, ok := GetProvider("agy"); ok {
		return p
	}
	return nil
}

// ResolveProvider resolves the active Provider and executable path from an optional
// provider name and binary override.
func ResolveProvider(name, binary string) (Provider, string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	binary = strings.TrimSpace(binary)

	if name != "" {
		p, ok := GetProvider(name)
		if !ok {
			return nil, "", fmt.Errorf("unknown provider %q (available: %s)", name, strings.Join(RegisteredProviders(), ", "))
		}
		if binary != "" {
			if err := p.ValidateBinary(binary); err != nil {
				return nil, "", err
			}
			return p, binary, nil
		}
		bin, err := p.FindBinary()
		if err != nil {
			return nil, "", err
		}
		return p, bin, nil
	}

	if binary != "" {
		p := InferProviderFromBinary(binary)
		if p == nil {
			return nil, "", fmt.Errorf("no provider registered for binary %q", binary)
		}
		if err := p.ValidateBinary(binary); err != nil {
			return nil, "", err
		}
		return p, binary, nil
	}

	return AutoDetectProvider()
}

// findBinaryInPaths checks an env override, PATH via exec.LookPath, and fallback paths.
func findBinaryInPaths(envVar, binName string, fallbacks []string, validator func(string) error) (string, error) {
	if envVar != "" {
		if p := strings.TrimSpace(getenv(envVar)); p != "" {
			if validator != nil {
				if err := validator(p); err != nil {
					return "", err
				}
			}
			return p, nil
		}
	}
	if p, err := exec.LookPath(binName); err == nil {
		return p, nil
	}
	for _, c := range fallbacks {
		if c == "" {
			continue
		}
		if isExecutableFile(c) {
			return c, nil
		}
	}
	return "", fmt.Errorf("`%s` binary not found (set %s or add it to PATH)", binName, envVar)
}
