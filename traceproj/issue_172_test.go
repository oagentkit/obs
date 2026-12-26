package traceproj

import (
	"testing"
	"time"
)

// TestToolResultPairsWithUnclosedCall 回归（obs#172）：findCall 只配未收口
// 调用——同 call_id 重试/重投时，第二次 tool_result 收口第二个调用，不得
// 改写已收口的第一个调用（否则时延被撑成两次之和、第二个永不收口）。
func TestToolResultPairsWithUnclosedCall(t *testing.T) {
	p := NewProjector(testVocabulary())
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	const sid = "s1"
	p.Handle(ev(sid, "agent.round_start", base, map[string]any{"run_id": "r1", "round": 1}))
	p.Handle(ev(sid, "agent.tool_call", base.Add(time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "tool": "t1"}))
	p.Handle(ev(sid, "agent.tool_result", base.Add(2*time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "outcome": "ok"}))
	p.Handle(ev(sid, "agent.tool_call", base.Add(3*time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "tool": "t1"}))
	p.Handle(ev(sid, "agent.tool_result", base.Add(4*time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "outcome": "ok"}))

	s, ok := p.Session(sid)
	if !ok {
		t.Fatal("session missing")
	}
	run := s.Runs[0]
	if len(run.Turns) != 1 || len(run.Turns[0].ToolCalls) != 2 {
		t.Fatalf("期望 1 回合 2 次调用，实际 %+v", run.Turns)
	}
	c1, c2 := run.Turns[0].ToolCalls[0], run.Turns[0].ToolCalls[1]
	d1 := c1.EndedAt.Sub(c1.StartedAt)
	d2 := c2.EndedAt.Sub(c2.StartedAt)
	if d1 != time.Second || d2 != time.Second {
		t.Fatalf("期望两次调用时延各 1s，实际 d1=%v d2=%v（c2.EndedAt=%v）", d1, d2, c2.EndedAt)
	}
	slowest, ok := p.SlowestToolCall(sid)
	if !ok || slowest.EndedAt.Sub(slowest.StartedAt) != time.Second {
		t.Fatalf("SlowestToolCall 时延应为 1s，实得 %+v ok=%v", slowest, ok)
	}

	// 全部已收口后的重复 result 按 godoc 语义忽略，不得改写任何调用。
	p.Handle(ev(sid, "agent.tool_result", base.Add(10*time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "outcome": "dup"}))
	s2, _ := p.Session(sid)
	if s2.Runs[0].Turns[0].ToolCalls[0].Outcome != "ok" || s2.Runs[0].Turns[0].ToolCalls[1].Outcome != "ok" {
		t.Fatalf("重复 result 不应改写已收口调用: %+v", s2.Runs[0].Turns[0].ToolCalls)
	}
}
