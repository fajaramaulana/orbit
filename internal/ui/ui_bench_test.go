package ui

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"

	tea "github.com/charmbracelet/bubbletea"
)

func newBenchModel(b *testing.B) *Model {
	b.Helper()
	b.Setenv("ORBIT_HOME", b.TempDir())
	b.Setenv("ORBIT_CONFIG", filepath.Join(b.TempDir(), "config.toml"))
	cfg := orchestrator.DefaultConfig()
	eng := orchestrator.New(b.TempDir(), cfg)
	b.Cleanup(eng.Shutdown)

	m := New(eng, "0.2.0-bench", "dark")
	m.termOut = io.Discard
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return m
}

func BenchmarkStream500Deltas(b *testing.B) {
	m := newBenchModel(b)
	ev := orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "token delta chunk "}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m.clearViewportOnly()
		m.runText = false
		for range 500 {
			m.handleEngine(ev)
		}
		m.finalizeText()
		m.refreshStream(false)
	}
}

func BenchmarkLayout(b *testing.B) {
	m := newBenchModel(b)
	m.snap.Busy = true
	m.snap.PlanTotal = 5
	m.snap.PlanDone = 2
	m.snap.PlanCurrent = "Optimize ui layout"
	m.snap.Phase = orchestrator.PhaseCode
	m.hint = "ctrl+c to pause"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m.layout()
	}
}

func BenchmarkView(b *testing.B) {
	m := newBenchModel(b)
	m.snap.Busy = true
	m.snap.PlanTotal = 5
	m.snap.PlanDone = 2
	m.snap.PlanCurrent = "Optimize ui view"
	m.snap.Phase = orchestrator.PhaseCode
	for range 40 {
		m.add(&block{kind: bkInfo, level: orchestrator.LInfo, text: strings.Repeat("log line ", 8), final: true})
	}
	m.refreshStream(true)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		v := m.View()
		if v == "" {
			b.Fatal("empty view")
		}
	}
}
