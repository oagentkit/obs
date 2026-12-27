package traceproj

import (
	"testing"
	"time"
)

// TestWaitingApprovalDoesNotSetEndedAt #179 回归：SessionState 挂起事件
// （waiting_approval）不是终态，不得写 Run.EndedAt——修复前无条件写 at，
// 挂起中的 Run 显示为已结束，审批恢复后的第 2 回合出现在 EndedAt 之后。
func TestWaitingApprovalDoesNotSetEndedAt(t *testing.T) {
	base := time.Unix(1700000000, 0)
	p := NewProjector(testVocabulary())
	sid := "s1"

	p.Handle(ev(sid, "agent.round_start", base, map[string]any{"run_id": "r1", "round": 1}))
	p.Handle(ev(sid, "agent.tool_call", base.Add(time.Second), map[string]any{"run_id": "r1", "call_id": "c1", "tool": "bash"}))
	p.Handle(ev(sid, "agent.session_status", base.Add(2*time.Second), map[string]any{
		"run_id": "r1", "status": "waiting_approval", "pending_call_id": "c1",
	}))
	p.Handle(ev(sid, "agent.round_start", base.Add(3*time.Second), map[string]any{"run_id": "r1", "round": 2}))

	s, ok := p.Session(sid)
	if !ok || len(s.Runs) != 1 {
		t.Fatalf("会话/Run 投影异常: %+v ok=%v", s, ok)
	}
	r := s.Runs[0]
	if r.Status != "waiting_approval" {
		t.Fatalf("Status = %q, want waiting_approval", r.Status)
	}
	if !r.EndedAt.IsZero() {
		t.Fatalf("挂起（非终态）不得写 EndedAt，实得 %v（第 2 回合 StartedAt=%v）", r.EndedAt, r.Turns[1].StartedAt)
	}
	if len(r.Turns) != 2 || !r.Turns[1].StartedAt.Equal(base.Add(3*time.Second)) {
		t.Fatalf("挂起后继续的第 2 回合投影丢失: %+v", r.Turns)
	}
	if callID, ok := p.PauseReason(sid); !ok || callID != "c1" {
		t.Fatalf("PauseReason = %q ok=%v（挂起语义应保留）", callID, ok)
	}
}

// TestEndedAtSemanticsByStatus 状态词矩阵：终态落 EndedAt、挂起不落、
// 宿主自定义非挂起状态词保守落 EndedAt；自定义词表（held/aborted）同口径。
func TestEndedAtSemanticsByStatus(t *testing.T) {
	base := time.Unix(1700000000, 0)
	cases := []struct {
		name        string
		voc         Vocabulary
		stateEvents []struct {
			at      time.Time
			payload map[string]any
		}
		wantEndedAt time.Time
	}{
		{
			name: "等待审批（缺省词表）",
			voc:  testVocabulary(),
			stateEvents: []struct {
				at      time.Time
				payload map[string]any
			}{
				{base.Add(2 * time.Second), map[string]any{"run_id": "r", "status": "waiting_approval", "pending_call_id": "c1"}},
			},
			wantEndedAt: time.Time{}, // 零值 = 仍开启
		},
		{
			name: "失败终态",
			voc:  testVocabulary(),
			stateEvents: []struct {
				at      time.Time
				payload map[string]any
			}{
				{base.Add(2 * time.Second), map[string]any{"run_id": "r", "status": "failed", "error": "boom"}},
			},
			wantEndedAt: base.Add(2 * time.Second),
		},
		{
			name: "挂起后转失败终态",
			voc:  testVocabulary(),
			stateEvents: []struct {
				at      time.Time
				payload map[string]any
			}{
				{base.Add(2 * time.Second), map[string]any{"run_id": "r", "status": "waiting_approval", "pending_call_id": "c1"}},
				{base.Add(5 * time.Second), map[string]any{"run_id": "r", "status": "failed", "error": "boom"}},
			},
			wantEndedAt: base.Add(5 * time.Second),
		},
		{
			name: "自定义非挂起状态词保守落 EndedAt",
			voc:  testVocabulary(),
			stateEvents: []struct {
				at      time.Time
				payload map[string]any
			}{
				{base.Add(2 * time.Second), map[string]any{"run_id": "r", "status": "completed"}},
			},
			wantEndedAt: base.Add(2 * time.Second),
		},
		{
			name: "自定义词表：held 为挂起",
			voc: func() Vocabulary {
				v := testVocabulary()
				v.StatusFailed = "aborted"
				v.StatusWaitingApproval = "held"
				return v
			}(),
			stateEvents: []struct {
				at      time.Time
				payload map[string]any
			}{
				{base.Add(2 * time.Second), map[string]any{"run_id": "r", "status": "held", "pending_call_id": "c1"}},
			},
			wantEndedAt: time.Time{},
		},
		{
			name: "自定义词表：aborted 为失败终态",
			voc: func() Vocabulary {
				v := testVocabulary()
				v.StatusFailed = "aborted"
				v.StatusWaitingApproval = "held"
				return v
			}(),
			stateEvents: []struct {
				at      time.Time
				payload map[string]any
			}{
				{base.Add(2 * time.Second), map[string]any{"run_id": "r", "status": "aborted", "error": "e"}},
			},
			wantEndedAt: base.Add(2 * time.Second),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewProjector(tc.voc)
			// 用词表事件名（testVocabulary / 自定义词表仅改状态词，事件名不变）
			p.Handle(ev("s", "agent.round_start", base, map[string]any{"run_id": "r", "round": 1}))
			for _, se := range tc.stateEvents {
				p.Handle(ev("s", "agent.session_status", se.at, se.payload))
			}
			s, ok := p.Session("s")
			if !ok {
				t.Fatal("会话应存在")
			}
			r := s.Runs[0]
			if tc.wantEndedAt.IsZero() {
				if !r.EndedAt.IsZero() {
					t.Fatalf("非终态/挂起不应写 EndedAt，实得 %v（status=%q）", r.EndedAt, r.Status)
				}
				return
			}
			if !r.EndedAt.Equal(tc.wantEndedAt) {
				t.Fatalf("EndedAt = %v, want %v（status=%q）", r.EndedAt, tc.wantEndedAt, r.Status)
			}
		})
	}
}
