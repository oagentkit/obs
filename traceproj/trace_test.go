package traceproj

import (
	"testing"
	"time"
)

func ev(sessionID, typ string, at time.Time, payload map[string]any) Event {
	return Event{SessionID: sessionID, Type: typ, OccurredAt: at, Payload: payload}
}

// testVocabulary 测试注入的执行层词表（形态即宿主声明的样子——本包不设
// 事件类型缺省：类型词表是宿主冻结面，键名/取值缺省只是惯例便利）。
func testVocabulary() Vocabulary {
	return Vocabulary{
		RoundStart:   "agent.round_start",
		ToolCall:     "agent.tool_call",
		ToolResult:   "agent.tool_result",
		SessionState: "agent.session_status",
	}
}

// TestHierarchyProjection 八问主链：两 Run（其一失败）× 两回合 × 工具调用
// 配对计时 + usage 真零语义。
func TestHierarchyProjection(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	sid := "s1"

	p.Handle(ev(sid, "agent.round_start", base, map[string]any{"run_id": "r1", "round": 1, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}}))
	p.Handle(ev(sid, "agent.tool_call", base.Add(time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "tool": "read_file"}))
	p.Handle(ev(sid, "agent.tool_result", base.Add(3*time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "outcome": "applied", "bytes": 120}))
	// 第二回合：未上报 usage（区分「真零」与「没数据」）
	p.Handle(ev(sid, "agent.round_start", base.Add(4*time.Second), map[string]any{"run_id": "r1", "round": 2}))
	p.Handle(ev(sid, "agent.tool_call", base.Add(5*time.Second), map[string]any{"run_id": "r1", "call_id": "c2", "tool": "write_file"}))
	// c2 未收口（进程死掉的形态）
	p.Handle(ev(sid, "agent.session_status", base.Add(6*time.Second), map[string]any{"run_id": "r1", "status": "failed", "error": "boom"}))
	// 第二次执行（同会话）
	p.Handle(ev(sid, "agent.round_start", base.Add(7*time.Second), map[string]any{"run_id": "r2", "round": 1}))
	p.Handle(ev(sid, "agent.session_status", base.Add(8*time.Second), map[string]any{"run_id": "r2", "status": "waiting_approval", "pending_call_id": "c9"}))

	if got := p.RunCount(sid); got != 2 {
		t.Fatalf("问1 RunCount = %d，want 2", got)
	}
	if got := p.TurnCount(sid, "r1"); got != 2 {
		t.Fatalf("问2 TurnCount = %d，want 2", got)
	}
	slowest, ok := p.SlowestToolCall(sid)
	if !ok || slowest.CallID != "c1" || slowest.Outcome != "applied" || slowest.Bytes != 120 {
		t.Fatalf("问3 SlowestToolCall = %+v ok=%v（c2 未收口不参与）", slowest, ok)
	}
	if d := slowest.EndedAt.Sub(slowest.StartedAt); d != 2*time.Second {
		t.Fatalf("配对计时 = %v，want 2s", d)
	}
	fails := p.Failures(sid)
	if len(fails) != 1 || fails[0].RunID != "r1" || fails[0].Error != "boom" || fails[0].FailedRound != 3 {
		t.Fatalf("问4 Failures = %+v（FailedRound=已观测轮数+1）", fails)
	}
	callID, ok := p.PauseReason(sid)
	if !ok || callID != "c9" {
		t.Fatalf("问6 PauseReason = %q %v", callID, ok)
	}
	s, ok := p.Session(sid)
	if !ok {
		t.Fatal("会话应存在")
	}
	r1 := s.Runs[0]
	if r1.Usage != (Usage{10, 5, 15}) {
		t.Fatalf("Run usage 合计只含已上报回合: %+v", r1.Usage)
	}
	if r1.UsageReportedTurns != 1 || r1.UsageUnknownTurns != 1 {
		t.Fatalf("真零/未上报双计数: reported=%d unknown=%d", r1.UsageReportedTurns, r1.UsageUnknownTurns)
	}
	if !r1.Turns[1].ToolCalls[0].EndedAt.IsZero() {
		t.Fatal("未收口调用的 EndedAt 应为零值")
	}
	if r1.Turns[0].Usage != (Usage{10, 5, 15}) || r1.Turns[0].UsageReported != true {
		t.Fatalf("回合 usage: %+v", r1.Turns[0])
	}
}

// TestUsageExtractorInjection 原生 struct 形态经 UsageExtractor 注入
// （进程内直发不走 JSON 往返的宿主形态）。
func TestUsageExtractorInjection(t *testing.T) {
	type nativeUsage struct {
		Prompt, Completion int64
	}
	p := NewProjector(Vocabulary{
		RoundStart:   "round.start",
		SessionState: "run.state",
		UsageExtractor: func(v any) (Usage, bool) {
			u, ok := v.(nativeUsage)
			if !ok {
				return Usage{}, false
			}
			return Usage{PromptTokens: u.Prompt, CompletionTokens: u.Completion, TotalTokens: u.Prompt + u.Completion}, true
		},
	})
	base := time.Unix(1700000000, 0)
	p.Handle(ev("s", "round.start", base, map[string]any{"run_id": "r", "round": 1, "usage": nativeUsage{Prompt: 8, Completion: 2}}))
	p.Handle(ev("s", "round.start", base, map[string]any{"run_id": "r", "round": 2, "usage": "不是用量形态"}))

	if got := p.TurnCount("s", "r"); got != 2 {
		t.Fatalf("TurnCount = %d", got)
	}
	s, _ := p.Session("s")
	if s.Runs[0].Usage.TotalTokens != 10 {
		t.Fatalf("注入抽取器生效: %+v", s.Runs[0].Usage)
	}
	if s.Runs[0].UsageUnknownTurns != 1 {
		t.Fatalf("非用量形态按未上报: %d", s.Runs[0].UsageUnknownTurns)
	}
}

// TestVocabularyInjection 非缺省词表（自定义事件类型/键名/状态取值）全链生效。
func TestVocabularyInjection(t *testing.T) {
	p := NewProjector(Vocabulary{
		RoundStart:            "turn.begin",
		ToolCall:              "call.begin",
		ToolResult:            "call.end",
		SessionState:          "run.state",
		KeyRunID:              "execution",
		KeyCallID:             "id",
		StatusFailed:          "aborted",
		StatusWaitingApproval: "held",
	})
	base := time.Unix(1700000000, 0)
	p.Handle(ev("s", "turn.begin", base, map[string]any{"execution": "e1", "round": 1}))
	p.Handle(ev("s", "call.begin", base, map[string]any{"execution": "e1", "id": "x"}))
	p.Handle(ev("s", "run.state", base, map[string]any{"execution": "e1", "status": "aborted", "error": "e"}))
	fails := p.Failures("s")
	if len(fails) != 1 || fails[0].RunID != "e1" {
		t.Fatalf("注入词表生效: %+v", fails)
	}
	if _, ok := p.Session("s"); !ok {
		t.Fatal("会话应存在")
	}
}

// TestDefensiveFallbacks 防御性兜底：tool_call 先于任何回合到达（补匿名
// 回合不出层级）、tool_result 配不到（乱序/外来忽略）、SessionID 空忽略、
// 零值 OccurredAt 补钟。
func TestDefensiveFallbacks(t *testing.T) {
	p := NewProjector(testVocabulary())
	p.Handle(Event{Payload: map[string]any{"call_id": "c"}}) // 空 SessionID 忽略
	p.Handle(ev("s", "agent.tool_call", time.Time{}, map[string]any{"run_id": "r", "call_id": "c1"}))
	p.Handle(ev("s", "agent.tool_result", time.Time{}, map[string]any{"run_id": "r", "call_id": "ghost", "outcome": "applied"})) // 配不到忽略
	s, ok := p.Session("s")
	if !ok || len(s.Runs) != 1 || len(s.Runs[0].Turns) != 1 || len(s.Runs[0].Turns[0].ToolCalls) != 1 {
		t.Fatalf("匿名回合兜底: %+v", s)
	}
	if s.Runs[0].Turns[0].ToolCalls[0].EndedAt.IsZero() && s.Runs[0].Turns[0].ToolCalls[0].StartedAt.IsZero() {
		t.Fatal("零值 OccurredAt 应补钟（StartedAt 非零）")
	}
}

// TestReset 内存回收口：单会话清空与全清。
func TestReset(t *testing.T) {
	p := NewProjector(testVocabulary())
	base := time.Unix(1700000000, 0)
	p.Handle(ev("a", "agent.round_start", base, map[string]any{"run_id": "r"}))
	p.Handle(ev("b", "agent.round_start", base, map[string]any{"run_id": "r"}))
	p.Reset("a")
	if p.RunCount("a") != 0 || p.RunCount("b") != 1 {
		t.Fatal("单会话 Reset")
	}
	p.Reset("")
	if p.RunCount("b") != 0 {
		t.Fatal("全清")
	}
}

// TestCloneIsolation 读面返回副本——调用方改写不得污染投影内部状态。
func TestCloneIsolation(t *testing.T) {
	p := NewProjector(testVocabulary())
	base := time.Unix(1700000000, 0)
	p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": "r", "round": 1}))
	s, _ := p.Session("s")
	s.Runs[0].Status = "tampered"
	s.Runs[0].Turns = nil
	s2, _ := p.Session("s")
	if s2.Runs[0].Status != "" || len(s2.Runs[0].Turns) != 1 {
		t.Fatal("副本改写污染了内部状态")
	}
}

// TestUnknownEventsIgnored 未知事件类型忽略（开放词表纪律）。
func TestUnknownEventsIgnored(t *testing.T) {
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "workflow.step_started", time.Unix(1700000000, 0), map[string]any{"run_id": "r", "status": "failed"}))
	if p.RunCount("s") != 0 {
		t.Fatal("未知类型应忽略（宿主自有事件族在喂给本包之前自行累积）")
	}
}

// TestUsageZeroReported 真零口径：usage map 在场（即使全零）= 已上报；
// 「上报了 0」不得被当成「没数据」。
func TestUsageZeroReported(t *testing.T) {
	p := NewProjector(testVocabulary())
	base := time.Unix(1700000000, 0)
	p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": "r", "round": 1, "usage": map[string]any{"prompt_tokens": 0, "completion_tokens": 0}}))
	s, ok := p.Session("s")
	if !ok {
		t.Fatal("会话应存在")
	}
	if !s.Runs[0].Turns[0].UsageReported {
		t.Fatal("全零 usage map 在场应判「已上报」")
	}
	if s.Runs[0].UsageUnknownTurns != 0 || s.Runs[0].UsageReportedTurns != 1 {
		t.Fatalf("双计数: reported=%d unknown=%d", s.Runs[0].UsageReportedTurns, s.Runs[0].UsageUnknownTurns)
	}
}
