package orchestrator

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkEngineSnapshotWithPlan(b *testing.B) {
	b.Setenv("ORBIT_HOME", b.TempDir())
	b.Setenv("ORBIT_CONFIG", b.TempDir()+"/config.toml")
	cfg := DefaultConfig()
	e := New(b.TempDir(), cfg)
	b.Cleanup(e.Shutdown)

	dir := b.TempDir()
	s, err := NewSession(RepoInfo{Root: dir, Cwd: dir, Name: "bench"}, "bench", cfg.MaxIter)
	if err != nil {
		b.Fatal(err)
	}
	plan := "# PLAN\n## Implementation Steps\n" +
		"1. Step one\n2. Step two\n3. Step three\n4. Step four\n5. Step five\n"
	if err := s.WriteDoc("PLAN.md", plan); err != nil {
		b.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		snap := e.Snapshot()
		if snap.PlanTotal != 5 {
			b.Fatalf("PlanTotal = %d", snap.PlanTotal)
		}
	}
}

func BenchmarkParsePlanProgress(b *testing.B) {
	plan := "# PLAN\n## Implementation Steps\n" +
		"- [x] Step 1\n- [x] Step 2\n- [ ] Step 3\n- [ ] Step 4\n- [ ] Step 5\n"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		p := ParsePlanProgress(plan, 2)
		if p.Total != 5 {
			b.Fatalf("Total = %d", p.Total)
		}
	}
}

func BenchmarkCompressOutput(b *testing.B) {
	var sb strings.Builder
	for i := range 200 {
		if i%10 == 0 {
			sb.WriteString("\x1b[32m=== RUN   TestExample\x1b[0m\n--- PASS: TestExample (0.00s)\n")
		} else {
			fmt.Fprintf(&sb, "ok  \tgithub.com/fajaramaulana/orbit/pkg%d\t0.01%ds\n", i%5, i%9)
		}
	}
	sb.WriteString("FAIL: TestImportant failed at line 42\n")
	raw := sb.String()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, _ := CompressOutput("go test ./...", raw)
		if out == "" {
			b.Fatal("empty output")
		}
	}
}

func BenchmarkCompressDiff(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("diff --git a/package-lock.json b/package-lock.json\nindex 111..222 100644\n--- a/package-lock.json\n+++ b/package-lock.json\n")
	for range 100 {
		sb.WriteString("+  \"dep\": \"1.0.0\",\n-  \"dep\": \"0.9.0\",\n")
	}
	sb.WriteString("diff --git a/main.go b/main.go\nindex 111..222 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,2 @@\n-old\n+new\n")
	raw := sb.String()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, _ := CompressDiff(raw)
		if out == "" {
			b.Fatal("empty diff")
		}
	}
}
