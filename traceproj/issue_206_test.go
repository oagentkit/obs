package traceproj

import (
	"testing"
	"time"
)

// TestUsageExplicitZeroTotalPreserved obs#206 回归：total_tokens 键在场且显式
// 上报 0 时按上报值记账，不得当缺失改写为 prompt+completion（修复前 10+5 被
// 改写为 15）。
func TestUsageExplicitZeroTotalPreserved(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 0},
	}))
	s, ok := p.Session("s")
	if !ok || len(s.Runs) != 1 || len(s.Runs[0].Turns) != 1 {
		t.Fatalf("投影异常: %+v ok=%v", s, ok)
	}
	turn := s.Runs[0].Turns[0]
	if !turn.UsageReported {
		t.Fatal("usage map 在场应记 UsageReported=true")
	}
	if turn.Usage != (Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 0}) {
		t.Fatalf("显式 total_tokens=0 应如实保留: got %+v", turn.Usage)
	}
	if s.Runs[0].Usage.TotalTokens != 0 {
		t.Fatalf("Run 合计应取上报值 0: got %+v", s.Runs[0].Usage)
	}
}

// TestUsageNegativeTotalClampedNotOverwritten obs#206 回归：显式负 total 经
// nonNegative 钳 0 后不得再被 prompt+completion 覆盖（修复前被改写为 15）。
func TestUsageNegativeTotalClampedNotOverwritten(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": -7},
	}))
	s, ok := p.Session("s")
	if !ok || len(s.Runs) != 1 || len(s.Runs[0].Turns) != 1 {
		t.Fatalf("投影异常: %+v ok=%v", s, ok)
	}
	if got := s.Runs[0].Turns[0].Usage; got != (Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 0}) {
		t.Fatalf("显式负 total 应钳 0 且不被合计覆盖: got %+v", got)
	}
	if s.Runs[0].Usage.TotalTokens != 0 {
		t.Fatalf("Run 合计应取钳位后的 0: got %+v", s.Runs[0].Usage)
	}
}

// TestUsageMissingTotalStillSummed 既有行为回归护栏：total 键缺失才补
// prompt+completion。
func TestUsageMissingTotalStillSummed(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
	}))
	s, _ := p.Session("s")
	if got := s.Runs[0].Turns[0].Usage; got != (Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}) {
		t.Fatalf("total 缺失应补 prompt+completion: got %+v", got)
	}
}

// TestUsageExplicitTotalKeptVerbatim 键在场按上报值记账：显式 total 与
// prompt+completion 不等时不得覆盖。
func TestUsageExplicitTotalKeptVerbatim(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 99},
	}))
	s, _ := p.Session("s")
	if got := s.Runs[0].Turns[0].Usage; got != (Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 99}) {
		t.Fatalf("显式 total 应逐字保留: got %+v", got)
	}
}
