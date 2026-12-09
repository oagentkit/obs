// Package traceproj —— agent 事件流的**层级投影读模型**（obs#142 下沉件）。
//
// 把事件流投成内存里的 Session → Run → Turn → ToolCall 层级，回答排障
// 八问：几次 Run / 几个 Turn / 最慢的工具调用 / 哪轮失败 / 为何暂停 /
// Token 消耗几何（区分「真零」与「未上报」）。纯读模型：不落库、不解释
// 判据、不带存储面——要长期留存请宿主自行落库。
//
// # 词表注入（不建第三份词表）
//
// 投影只认宿主声明的词表（[Vocabulary]）：事件类型名、载荷键名、状态取值
// 全部注入——本包不定义任何事件词常量。词表的单源与冻结纪律归宿主
// （goagent-runtime ADR-0011：机制层词表在 kernel eventbus、执行层词表
// 冻结在 agentloop，本包一律不复制）。
//
// # 与宿主投影面的分工
//
// 本包承载**核心层级算法**：Run 归拢（run_id 到达序）、Turn 归拢
// （round 序 + 防御性匿名回合）、tool_call→tool_result 按 call_id 配对
// 计时、usage 的「真零 vs 未上报」双计数、终态/挂起收口（FailedRound =
// 已观测轮数 + 1）。宿主自有的事件族（workflow.* / artifact / handoff /
// cost 等扩展投影）由宿主在喂给本包之前或之外自行累积——本包对未知事件
// 类型一律忽略（事件面是开放词表，读模型只认自己会投影的那几种）。
//
// # 用量口径
//
// Turn 级 usage 经 [Vocabulary.UsageExtractor] 抽取（缺省读
// payload["usage"] 的 map 形态：prompt_tokens / completion_tokens /
// total_tokens，数值经宽松归一——JSON 往返产 float64）。**未上报不是
// 上报了 0**：UsageReported=false 的回合不进 Run 合计也不补零，由
// UsageReportedTurns / UsageUnknownTurns 两个计数区分「真零」与「没数据」。
//
// 生命周期: Experimental（新立包，投影面随消费方打磨增删）。
package traceproj

import (
	"sync"
	"time"

	"github.com/oekit/pkg/convert"
)

// Event 投影输入的中立事件形状（宿主从各自事件面映射，通常一行转换）。
type Event struct {
	SessionID  string
	Type       string
	OccurredAt time.Time // 零值 = 投影器补 time.Now
	Payload    map[string]any
}

// Vocabulary 宿主声明的事件词表（全部注入，本包不定义常量）。
type Vocabulary struct {
	// RoundStart / ToolCall / ToolResult / SessionState 四类层级事件类型。
	RoundStart   string
	ToolCall     string
	ToolResult   string
	SessionState string
	// KeyRunID 载荷键：执行身份（Run 归拢锚点；缺省 "run_id"）。
	KeyRunID string
	// KeyRound 载荷键：回合序号（缺省 "round"）。
	KeyRound string
	// KeyCallID / KeyTool / KeyOutcome / KeyBytes 载荷键：工具调用配对面。
	KeyCallID  string
	KeyTool    string
	KeyOutcome string
	KeyBytes   string
	// KeyStatus / KeyError / KeyPendingCallID 载荷键：终态/挂起收口面。
	KeyStatus        string
	KeyError         string
	KeyPendingCallID string
	// KeyUsage 载荷键：回合用量（缺省 "usage"）。
	KeyUsage string
	// StatusFailed / StatusWaitingApproval 状态取值：失败（FailedRound 归因）
	// 与挂起（PauseReason 读取面）。缺省 "failed" / "waiting_approval"。
	StatusFailed          string
	StatusWaitingApproval string
	// UsageExtractor 回合用量的抽取钩子（nil = 缺省 map 形态读取）。宿主的
	// 原生 struct 形态（进程内直发）由宿主在此转换成 [Usage]。
	UsageExtractor func(v any) (Usage, bool)
}

// withDefaults 补齐空缺省（零值 Vocabulary 可用：全走缺省键名与取值）。
func (v Vocabulary) withDefaults() Vocabulary {
	if v.KeyRunID == "" {
		v.KeyRunID = "run_id"
	}
	if v.KeyRound == "" {
		v.KeyRound = "round"
	}
	if v.KeyCallID == "" {
		v.KeyCallID = "call_id"
	}
	if v.KeyTool == "" {
		v.KeyTool = "tool"
	}
	if v.KeyOutcome == "" {
		v.KeyOutcome = "outcome"
	}
	if v.KeyBytes == "" {
		v.KeyBytes = "bytes"
	}
	if v.KeyStatus == "" {
		v.KeyStatus = "status"
	}
	if v.KeyError == "" {
		v.KeyError = "error"
	}
	if v.KeyPendingCallID == "" {
		v.KeyPendingCallID = "pending_call_id"
	}
	if v.KeyUsage == "" {
		v.KeyUsage = "usage"
	}
	if v.StatusFailed == "" {
		v.StatusFailed = "failed"
	}
	if v.StatusWaitingApproval == "" {
		v.StatusWaitingApproval = "waiting_approval"
	}
	if v.UsageExtractor == nil {
		v.UsageExtractor = defaultUsageExtractor
	}
	return v
}

// Usage token 用量（中立形态；宿主原生用量结构经 UsageExtractor 转换）。
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
}

// defaultUsageExtractor 缺省用量抽取：payload["usage"] 的 map 形态
// （JSON 往返后数值退化 float64，宽松归一不挑形态）。
func defaultUsageExtractor(v any) (Usage, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return Usage{}, false
	}
	u := Usage{}
	found := false
	if n, ok := convert.MapGetInt64(m, "prompt_tokens"); ok && n != 0 {
		u.PromptTokens = n
		found = true
	}
	if n, ok := convert.MapGetInt64(m, "completion_tokens"); ok && n != 0 {
		u.CompletionTokens = n
		found = true
	}
	if n, ok := convert.MapGetInt64(m, "total_tokens"); ok && n != 0 {
		u.TotalTokens = n
		found = true
	}
	if !found {
		return Usage{}, false
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	return u, true
}

// Projector 一个会话族的内存投影器（并发安全）。
type Projector struct {
	mu   sync.Mutex
	voc  Vocabulary
	sess map[string]*Session
}

// NewProjector 建投影器。voc 可传零值（全走缺省键名/取值/缺省用量抽取）。
func NewProjector(voc Vocabulary) *Projector {
	return &Projector{voc: voc.withDefaults(), sess: map[string]*Session{}}
}

// Session 一个会话的投影（副本形态，见 [Projector.Session]）。
type Session struct {
	ID   string
	Runs []Run
}

// Run 一次执行的投影（副本形态）。
type Run struct {
	RunID string
	// StartedAt 首个事件到达时刻；EndedAt 终态事件到达时刻（零值 = 仍开启）。
	StartedAt time.Time
	EndedAt   time.Time
	// Status 终态/挂起词（宿主词表取值；空 = 未观测到状态事件）。
	Status string
	// Error 失败原因（KeyError 载荷；仅失败时有值）。
	Error string
	// FailedRound 失败发生在第几轮（= 已观测轮数 + 1；非失败为 0）。
	FailedRound int
	// PendingCallID 挂起等审批的调用 ID（Status=挂起词时有值）。
	PendingCallID string
	// Turns 回合（按 RoundStart 到达序）。
	Turns []Turn
	// Usage 已上报回合的用量合计（未上报回合不计入、不补零）。
	Usage Usage
	// UsageReportedTurns / UsageUnknownTurns 已上报 / 未上报用量的回合数；
	// 两者之和 = Turns 数。
	UsageReportedTurns int
	UsageUnknownTurns  int
}

// Turn 一个回合的投影（副本形态）。
type Turn struct {
	Round int
	// StartedAt 回合开始时刻。
	StartedAt time.Time
	// Usage 本回合用量；UsageReported=false 时本字段无意义。
	Usage         Usage
	UsageReported bool
	// ToolCalls 本回合的工具调用（call_id 配对计时）。
	ToolCalls []ToolCall
}

// ToolCall 一次工具调用的投影（副本形态）。
type ToolCall struct {
	CallID string
	Tool   string
	// StartedAt / EndedAt：tool_call → tool_result 到达时刻；EndedAt 零值 =
	// 未收口（执行中进程死掉等）。
	StartedAt time.Time
	EndedAt   time.Time
	// Outcome 工具结果的处置词（宿主词表取值）。
	Outcome string
	// Bytes 结果字节数（审计轨迹面；结果未带时为 0）。
	Bytes int
}

// Handle 消费一条事件。未知类型忽略；SessionID 为空的事件忽略。
func (p *Projector) Handle(ev Event) {
	if ev.SessionID == "" {
		return
	}
	at := ev.OccurredAt
	if at.IsZero() {
		at = time.Now()
	}
	v := p.voc

	// 类型分派前置：未知事件类型不建任何投影状态（开放词表——宿主自有
	// 事件族在喂给本包之前自行累积，本包对不认识的类型零副作用）。
	switch ev.Type {
	case v.RoundStart, v.ToolCall, v.ToolResult, v.SessionState:
	default:
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sess[ev.SessionID]
	if s == nil {
		s = &Session{ID: ev.SessionID}
		p.sess[ev.SessionID] = s
	}
	run := s.run(strOf(ev.Payload[v.KeyRunID]), at)

	switch ev.Type {
	case v.RoundStart:
		round, _ := convert.MapGetInt64(ev.Payload, v.KeyRound)
		turn := Turn{Round: int(round), StartedAt: at}
		if u, ok := v.UsageExtractor(ev.Payload[v.KeyUsage]); ok {
			turn.Usage = u
			turn.UsageReported = true
			run.Usage.PromptTokens += u.PromptTokens
			run.Usage.CompletionTokens += u.CompletionTokens
			run.Usage.TotalTokens += u.TotalTokens
			run.UsageReportedTurns++
		} else {
			run.UsageUnknownTurns++
		}
		run.Turns = append(run.Turns, turn)
	case v.ToolCall:
		call := ToolCall{
			CallID:    strOf(ev.Payload[v.KeyCallID]),
			Tool:      strOf(ev.Payload[v.KeyTool]),
			StartedAt: at,
		}
		t := run.currentTurn()
		t.ToolCalls = append(t.ToolCalls, call)
	case v.ToolResult:
		callID := strOf(ev.Payload[v.KeyCallID])
		if t := run.findCall(callID); t != nil {
			t.EndedAt = at
			t.Outcome = strOf(ev.Payload[v.KeyOutcome])
			if n, ok := convert.MapGetInt64(ev.Payload, v.KeyBytes); ok {
				t.Bytes = int(n)
			}
		}
	case v.SessionState:
		run.Status = strOf(ev.Payload[v.KeyStatus])
		run.Error = strOf(ev.Payload[v.KeyError])
		run.PendingCallID = strOf(ev.Payload[v.KeyPendingCallID])
		run.EndedAt = at
		if run.Status == v.StatusFailed && run.FailedRound == 0 {
			run.FailedRound = len(run.Turns) + 1
		}
	}
}

// Reset 丢弃指定会话的内存投影；sessionID 为空时清空全部（长驻进程的
// 内存回收口）。
func (p *Projector) Reset(sessionID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if sessionID == "" {
		clear(p.sess)
		return
	}
	delete(p.sess, sessionID)
}

// Session 读一个会话的投影副本；不存在返回 ok=false。
func (p *Projector) Session(sessionID string) (Session, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sess[sessionID]
	if s == nil {
		return Session{}, false
	}
	return s.clone(), true
}

// RunCount 问 1：会话有多少次 Run（含未观测到终态的开启中执行）。
func (p *Projector) RunCount(sessionID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sess[sessionID]; s != nil {
		return len(s.Runs)
	}
	return 0
}

// TurnCount 问 2：某次 Run 经历多少个回合。
func (p *Projector) TurnCount(sessionID, runID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sess[sessionID]; s != nil {
		for i := range s.Runs {
			if s.Runs[i].RunID == runID {
				return len(s.Runs[i].Turns)
			}
		}
	}
	return 0
}

// SlowestToolCall 问 3：会话内耗时最长且已收口的工具调用（未收口的不参与
// 排名——执行中死掉的进程给不出耗时）。
func (p *Projector) SlowestToolCall(sessionID string) (ToolCall, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sess[sessionID]
	if s == nil {
		return ToolCall{}, false
	}
	var (
		slowest ToolCall
		found   bool
	)
	for _, run := range s.Runs {
		for _, turn := range run.Turns {
			for _, call := range turn.ToolCalls {
				if call.EndedAt.IsZero() || call.StartedAt.IsZero() {
					continue
				}
				if !found || call.EndedAt.Sub(call.StartedAt) > slowest.EndedAt.Sub(slowest.StartedAt) {
					slowest = call
					found = true
				}
			}
		}
	}
	return slowest, found
}

// Failures 问 4：失败的执行清单（状态词 = StatusFailed 的 Run 副本；
// 错误文本缺失也列出——外来事件不隐瞒失败事实）。
func (p *Projector) Failures(sessionID string) []Run {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Run
	if s := p.sess[sessionID]; s != nil {
		for _, run := range s.Runs {
			if run.Status == p.voc.StatusFailed {
				out = append(out, run.clone())
			}
		}
	}
	return out
}

// PauseReason 问 6：会话为什么被暂停——最近一次挂起执行的 PendingCallID
// （ok=false = 没有挂起记录）。
func (p *Projector) PauseReason(sessionID string) (pendingCallID string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sess[sessionID]; s != nil {
		for i := len(s.Runs) - 1; i >= 0; i-- {
			if s.Runs[i].Status == p.voc.StatusWaitingApproval {
				return s.Runs[i].PendingCallID, true
			}
		}
	}
	return "", false
}

// run runID 索引下取（或建）Run。到达序即执行序（同会话执行不并发——
// 快照序号闸与单点执行是宿主判据，本包不重复解释）。
func (s *Session) run(runID string, at time.Time) *Run {
	for i := range s.Runs {
		if s.Runs[i].RunID == runID {
			return &s.Runs[i]
		}
	}
	s.Runs = append(s.Runs, Run{RunID: runID, StartedAt: at})
	return &s.Runs[len(s.Runs)-1]
}

// currentTurn 最近回合（RoundStart 必先于 ToolCall 到达；防御性兜底：
// 没有回合时补一个匿名回合，不让调用丢出层级）。
func (r *Run) currentTurn() *Turn {
	if len(r.Turns) == 0 {
		r.Turns = append(r.Turns, Turn{})
	}
	return &r.Turns[len(r.Turns)-1]
}

// findCall 在本 Run 全部回合里按 call_id 找未收口调用（找不到 = 事件乱序/
// 外来事件，忽略）。
func (r *Run) findCall(callID string) *ToolCall {
	for ti := range r.Turns {
		for ci := range r.Turns[ti].ToolCalls {
			if r.Turns[ti].ToolCalls[ci].CallID == callID {
				return &r.Turns[ti].ToolCalls[ci]
			}
		}
	}
	return nil
}

func (s *Session) clone() Session {
	out := Session{ID: s.ID, Runs: make([]Run, len(s.Runs))}
	for i := range s.Runs {
		out.Runs[i] = s.Runs[i].clone()
	}
	return out
}

func (r Run) clone() Run {
	out := r
	out.Turns = make([]Turn, len(r.Turns))
	for i := range r.Turns {
		t := r.Turns[i]
		t.ToolCalls = append([]ToolCall(nil), r.Turns[i].ToolCalls...)
		out.Turns[i] = t
	}
	return out
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}
