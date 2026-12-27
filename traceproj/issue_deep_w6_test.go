package traceproj

import (
	"testing"
	"time"
)

// TestAnonymousTurnCountedInUsageUnknown 回归（deep-w6）：Run 的 doc 契约
// 「UsageReportedTurns / UsageUnknownTurns 两者之和 = Turns 数」。tool_call
// 先于 RoundStart 到达时 currentTurn 补出匿名回合（进 Turns），但两条用量
// 计数都不加——双计数之和 != Turns 数，未上报占比/合计面全部少算。
func TestAnonymousTurnCountedInUsageUnknown(t *testing.T) {
	p := NewProjector(testVocabulary())
	base := time.Unix(1700000000, 0)
	p.Handle(ev("s", "agent.tool_call", base, map[string]any{"run_id": "r", "call_id": "c1"}))
	p.Handle(ev("s", "agent.round_start", base.Add(time.Second), map[string]any{"run_id": "r", "round": 1}))
	s, ok := p.Session("s")
	if !ok {
		t.Fatal("会话应存在")
	}
	r := s.Runs[0]
	if len(r.Turns) != 2 {
		t.Fatalf("匿名回合 + 回合1 应为 2 条，实得 %d", len(r.Turns))
	}
	if got := r.UsageReportedTurns + r.UsageUnknownTurns; got != len(r.Turns) {
		t.Fatalf("双计数之和 %d != Turns 数 %d（reported=%d unknown=%d）——Run doc 承诺两者之和 = Turns 数",
			got, len(r.Turns), r.UsageReportedTurns, r.UsageUnknownTurns)
	}
}
