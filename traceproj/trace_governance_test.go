package traceproj

import (
	"testing"
	"time"
)

// TestMaxSessionsEvictsOldest 容量上限（obs#149）：超限时淘汰**最近活动**最旧
// 的会话（LRU）——不是插入序。
func TestMaxSessionsEvictsOldest(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary(), WithMaxSessions(2))
	p.Handle(ev("a", "agent.round_start", base, map[string]any{"run_id": "r"}))
	p.Handle(ev("b", "agent.round_start", base.Add(time.Second), map[string]any{"run_id": "r"}))
	p.Handle(ev("c", "agent.round_start", base.Add(2*time.Second), map[string]any{"run_id": "r"}))

	if _, ok := p.Session("a"); ok {
		t.Fatal("最旧会话应被淘汰")
	}
	for _, id := range []string{"b", "c"} {
		if _, ok := p.Session(id); !ok {
			t.Fatalf("%s 应保留", id)
		}
	}
	// 淘汰按最近活动：a 重新进入并活动后，b 才是最旧的
	p.Handle(ev("a", "agent.round_start", base.Add(3*time.Second), map[string]any{"run_id": "r"}))
	p.Handle(ev("d", "agent.round_start", base.Add(4*time.Second), map[string]any{"run_id": "r"}))
	if _, ok := p.Session("b"); ok {
		t.Fatal("此时 b 才是最旧的，应被淘汰")
	}
	if _, ok := p.Session("a"); !ok {
		t.Fatal("a 有新活动，应保留")
	}
}

// TestMaxSessionsZeroKeepsAll 零值兼容：不设上限（0）时全部会话保留，
// 与容量治理前的行为逐字一致。
func TestMaxSessionsZeroKeepsAll(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary(), WithMaxSessions(0))
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		p.Handle(ev(id, "agent.round_start", base, map[string]any{"run_id": "r"}))
	}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		if _, ok := p.Session(id); !ok {
			t.Fatalf("不设上限时 %s 应保留", id)
		}
	}
}

// TestVacuumRemovesStaleSessions 时效清理口（obs#149）：最近活动早于 before
// 的会话被清掉，未过期的保留；重复调用幂等。
func TestVacuumRemovesStaleSessions(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("old", "agent.round_start", base, map[string]any{"run_id": "r"}))
	p.Handle(ev("new", "agent.round_start", base.Add(time.Hour), map[string]any{"run_id": "r"}))

	if n := p.Vacuum(base.Add(30 * time.Minute)); n != 1 {
		t.Fatalf("应清掉 1 个会话：got %d", n)
	}
	if _, ok := p.Session("old"); ok {
		t.Fatal("过期会话应被清理")
	}
	if _, ok := p.Session("new"); !ok {
		t.Fatal("未过期会话应保留")
	}
	if n := p.Vacuum(base.Add(30 * time.Minute)); n != 0 {
		t.Fatalf("再次清理应无新增：got %d", n)
	}
}

// TestNumericIdentityRoundTrip 数值身份往返（obs#150）：JSON 往返后的数值
// call_id 不再静默变空——各调用各自配对（不串到第一个空 ID 调用上）。
func TestNumericIdentityRoundTrip(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": 1.0, "round": 1}))
	p.Handle(ev("s", "agent.tool_call", base.Add(time.Second), map[string]any{"run_id": 1.0, "call_id": 11.0, "tool": "read"}))
	p.Handle(ev("s", "agent.tool_call", base.Add(2*time.Second), map[string]any{"run_id": 1.0, "call_id": 12.0, "tool": "write"}))
	p.Handle(ev("s", "agent.tool_result", base.Add(3*time.Second), map[string]any{"run_id": 1.0, "call_id": 12.0, "outcome": "applied"}))

	s, ok := p.Session("s")
	if !ok {
		t.Fatal("会话应存在")
	}
	if len(s.Runs) != 1 {
		t.Fatalf("数值 run_id 应成单桶：got %d", len(s.Runs))
	}
	calls := s.Runs[0].Turns[0].ToolCalls
	if len(calls) != 2 {
		t.Fatalf("应有两个调用：got %d", len(calls))
	}
	if calls[0].CallID != "11" || calls[1].CallID != "12" {
		t.Fatalf("数值身份应收敛成字符串：got %q %q", calls[0].CallID, calls[1].CallID)
	}
	if !calls[0].EndedAt.IsZero() {
		t.Fatal("call 11 未收口（数值 ID 不得串到别的调用上）")
	}
	if calls[1].EndedAt.IsZero() {
		t.Fatal("call 12 应收口")
	}
}

// TestNumericIdentitySeparatesRuns 数值 run_id 各自成桶（obs#150）——不并进
// 同一个空 ID 桶。
func TestNumericIdentitySeparatesRuns(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": 1.0, "round": 1}))
	p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": 2.0, "round": 1}))
	if got := p.RunCount("s"); got != 2 {
		t.Fatalf("两个数值 run_id 应成两桶：got %d", got)
	}
	s, _ := p.Session("s")
	if s.Runs[0].RunID == s.Runs[1].RunID {
		t.Fatalf("数值 run_id 不得并桶：got %q %q", s.Runs[0].RunID, s.Runs[1].RunID)
	}
}

// TestIdentityDiagHook 诊断面（obs#150）：身份字段非字符串形态时留痕；字符串
// 身份与字段缺失不留痕。
func TestIdentityDiagHook(t *testing.T) {
	base := time.Unix(1700000000, 0)
	var hits []string
	p := NewProjector(testVocabulary(), WithIdentityDiag(func(field string, value any) {
		hits = append(hits, field)
	}))
	p.Handle(ev("s", "agent.tool_call", base, map[string]any{"run_id": "r", "call_id": 11.0, "tool": "read"}))
	if len(hits) != 1 {
		t.Fatalf("数值身份应留痕一次：got %v", hits)
	}
	p.Handle(ev("s", "agent.tool_call", base, map[string]any{"run_id": "r", "call_id": "c2", "tool": "read"}))
	p.Handle(ev("s", "agent.tool_call", base, map[string]any{"run_id": "r", "tool": "read"}))
	if len(hits) != 1 {
		t.Fatalf("字符串身份与字段缺失不应留痕：got %v", hits)
	}
}

// TestUsageInnerKeysInjectable 用量内层键名注入（obs#151）：宿主键名生效。
func TestUsageInnerKeysInjectable(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(Vocabulary{
		RoundStart:         "agent.round_start",
		KeyUsagePrompt:     "input_tokens",
		KeyUsageCompletion: "output_tokens",
		KeyUsageTotal:      "total",
	})
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"input_tokens": 7, "output_tokens": 3, "total": 10},
	}))
	s, ok := p.Session("s")
	if !ok {
		t.Fatal("会话应存在")
	}
	if s.Runs[0].Usage != (Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10}) {
		t.Fatalf("注入的用量键名应生效：%+v", s.Runs[0].Usage)
	}
}

// TestUsageDefaultKeysUnchanged 缺省三键：行为与注入前逐字一致。
func TestUsageDefaultKeysUnchanged(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
	}))
	s, _ := p.Session("s")
	if s.Runs[0].Usage != (Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}) {
		t.Fatalf("缺省键名行为应不变：%+v", s.Runs[0].Usage)
	}
}

// TestUsageNegativeClamped 负值钳位（obs#151）：宿主坏数据不得反向抹掉整条
// Run 的用量合计。
func TestUsageNegativeClamped(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	p.Handle(ev("s", "agent.round_start", base, map[string]any{
		"run_id": "r", "round": 1,
		"usage": map[string]any{"prompt_tokens": -100, "completion_tokens": 5},
	}))
	s, _ := p.Session("s")
	if s.Runs[0].Usage.PromptTokens != 0 {
		t.Fatalf("负值应按 0 计入：got %d", s.Runs[0].Usage.PromptTokens)
	}
	if s.Runs[0].Usage.CompletionTokens != 5 {
		t.Fatalf("非负部分应照常计入：got %d", s.Runs[0].Usage.CompletionTokens)
	}
	if s.Runs[0].Usage.TotalTokens != 5 {
		t.Fatalf("合计应为可用值之和：got %d", s.Runs[0].Usage.TotalTokens)
	}
}

// TestUsageNegativeClampedCustomExtractor 自定义抽取器返回负值时，合计面仍
// 钳位（合计面是防线，不依赖抽取器自觉）。
func TestUsageNegativeClampedCustomExtractor(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(Vocabulary{
		RoundStart: "agent.round_start",
		UsageExtractor: func(v any) (Usage, bool) {
			return Usage{PromptTokens: -50, CompletionTokens: 7, TotalTokens: -43}, true
		},
	})
	p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": "r", "round": 1, "usage": map[string]any{}}))
	s, _ := p.Session("s")
	if s.Runs[0].Usage.PromptTokens != 0 || s.Runs[0].Usage.TotalTokens != 0 {
		t.Fatalf("合计面应钳位负值：%+v", s.Runs[0].Usage)
	}
	if s.Runs[0].Usage.CompletionTokens != 7 {
		t.Fatalf("非负部分应照常计入：%+v", s.Runs[0].Usage)
	}
}
