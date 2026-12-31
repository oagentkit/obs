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
// # 身份抽取
//
// 身份字段（run_id / call_id / tool / outcome / status / error /
// pending_call_id）经投影器统一抽取：字符串直取（判定单源在
// oekit/pkg/convert，本包不再自写一份「只认 string、抽不到就归空」的本地
// 实现），**数值身份按 fmt.Sprint 收敛**（obs#150）——JSON 往返后的数值 ID
// 原先静默变空：所有无串 ID 的 Run 并进同一个空 ID 桶、tool_result 配到
// 第一个空 ID 调用上（计时错配、SlowestToolCall 失真），全程无任何信号。
// 既非字符串也非数值形态（map/结构体）不猜：归空串并经 [WithIdentityDiag]
// 留痕。
//
// # 容量治理
//
// 会话投影**有上限**（obs#149）：[WithMaxSessions] 设容量上限（0 = 不设上限，
// 保持既有行为），超限时按**最近活动**（事件到达）淘汰最旧的会话；
// [Projector.Vacuum] 是时效清理口——宿主按自己的保留窗口周期调用。
// 长驻进程（面板/网关形态宿主）不设上限即内存泄漏：纯读模型不落库，内存是
// 唯一留存面（观测面自身的内存病最隐蔽：监控组件泄漏没人监控）。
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
	// KeyUsagePrompt / KeyUsageCompletion / KeyUsageTotal 用量**内层**键名
	// （缺省 "prompt_tokens" / "completion_tokens" / "total_tokens"）。
	//
	// 为什么注入（obs#151）：外层 KeyUsage 早就注入了，内层三键却写死在缺省
	// 抽取器里——Anthropic 系口径（input_tokens / output_tokens）的宿主透传
	// 原生 map 时，缺省抽取得全零但 ok=true：「真零」与「键名不对」不可分，
	// Run 合计静默缩水。键名进词表 ⇒ 同一份抽取逻辑覆盖各家口径。
	KeyUsagePrompt     string
	KeyUsageCompletion string
	KeyUsageTotal      string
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
	if v.KeyUsagePrompt == "" {
		v.KeyUsagePrompt = "prompt_tokens"
	}
	if v.KeyUsageCompletion == "" {
		v.KeyUsageCompletion = "completion_tokens"
	}
	if v.KeyUsageTotal == "" {
		v.KeyUsageTotal = "total_tokens"
	}
	if v.StatusFailed == "" {
		v.StatusFailed = "failed"
	}
	if v.StatusWaitingApproval == "" {
		v.StatusWaitingApproval = "waiting_approval"
	}
	if v.UsageExtractor == nil {
		// 缺省抽取器按**注入后的键名**取键（obs#151）——闭包捕获本副本
		// （键名缺省已在上文补齐）。
		v.UsageExtractor = defaultUsageExtractor(v)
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
//
// 口径：**map 在场即「已上报」**——全零用量是「真零」，不是「没数据」
// （下游 usage 全上报判定依赖这一区分）；键缺失的抽取出 0。
//
// total 的补值按**键是否在场**（MapGetInt64 的 ok）区分（obs#206）：键缺失
// 才补 prompt+completion；键在场（含显式 0、负值钳 0）按上报值记账——值判零
// 会把「显式 0」与「缺键」重新混在一起，篡改 provider 报数。
//
// 内层键名取词表注入值（obs#151）：缺省三键时行为与注入前**逐字一致**。
//
// 负值按 0 计入（坏数据防御）：负 token 数不是可用数字——进合计会反向抹掉
// 整条 Run 的用量合计（口径对齐 textx/budget 的 Meter）。
func defaultUsageExtractor(voc Vocabulary) func(any) (Usage, bool) {
	return func(v any) (Usage, bool) {
		m, ok := v.(map[string]any)
		if !ok {
			return Usage{}, false
		}
		u := Usage{}
		// 负值按 0 计入（obs#151）：宿主坏数据不得进入投影——抽取面与合计面
		// 同口径（合计面另有一次钳位，覆盖宿主自定义抽取器）。
		if n, ok := convert.MapGetInt64(m, voc.KeyUsagePrompt); ok {
			u.PromptTokens = nonNegative(n)
		}
		if n, ok := convert.MapGetInt64(m, voc.KeyUsageCompletion); ok {
			u.CompletionTokens = nonNegative(n)
		}
		if n, ok := convert.MapGetInt64(m, voc.KeyUsageTotal); ok {
			// 键在场：显式 0 / 负值钳 0 均按上报值记账，不得再被合计覆盖（obs#206）。
			u.TotalTokens = nonNegative(n)
		} else {
			// 键缺失才补 prompt+completion。
			u.TotalTokens = u.PromptTokens + u.CompletionTokens
		}
		return u, true
	}
}

// Projector 一个会话族的内存投影器（并发安全）。
type Projector struct {
	mu   sync.Mutex
	voc  Vocabulary
	sess map[string]*Session
	// maxSessions 会话投影容量上限（0 = 不设上限，保持既有行为）。
	maxSessions int
	// identityDiag 身份抽取诊断钩子（nil = 不留痕）。
	identityDiag func(field string, value any)
}

// ProjectorOption 投影器的可选行为（函数选项；命名带 XxxOption 前缀，多包
// co-import 不冲突）。
type ProjectorOption func(*projectorConfig)

// projectorConfig 选项装配面（内部）。
type projectorConfig struct {
	maxSessions  int
	identityDiag func(field string, value any)
}

// WithMaxSessions 会话投影容量上限（n ≤ 0 = 不设上限，保持既有行为）。
//
// 超限时按**最近活动**（事件到达时刻）淘汰最旧的会话（LRU）——长驻进程
// （面板/网关形态宿主）每会话都建 Run/Turn/ToolCall 全量留存，纯读模型不
// 落库 ⇒ 内存是唯一留存面，无上限即泄漏（obs#149）。
//
// 与 [Projector.Vacuum] 互补：一个管**上限**（插满了挤掉最旧的），一个管
// **时效**（宿主按自己的保留窗口周期清）。
func WithMaxSessions(n int) ProjectorOption {
	return func(c *projectorConfig) {
		if n > 0 {
			c.maxSessions = n
		}
	}
}

// WithIdentityDiag 身份抽取诊断钩子（可选；nil = 不留痕）。
//
// 身份字段的值**不是字符串形态**时调用（obs#150）：数值身份经收敛后仍留痕
// ——形态不对是宿主侧的事实（JSON 往返把 ID 变成数字）；不可收敛形态
// （map/结构体）归空串。
//
// ⚠️ 钩子在投影器锁内**同步**调用——不得回调投影器（会自锁）。
func WithIdentityDiag(fn func(field string, value any)) ProjectorOption {
	return func(c *projectorConfig) {
		c.identityDiag = fn
	}
}

// NewProjector 建投影器。voc 可传零值（全走缺省键名/取值/缺省用量抽取）；
// opts 可选（容量上限 / 身份诊断钩子）。
func NewProjector(voc Vocabulary, opts ...ProjectorOption) *Projector {
	var cfg projectorConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	return &Projector{
		voc:          voc.withDefaults(),
		sess:         map[string]*Session{},
		maxSessions:  cfg.maxSessions,
		identityDiag: cfg.identityDiag,
	}
}

// Session 一个会话的投影（副本形态，见 [Projector.Session]）。
type Session struct {
	ID   string
	Runs []Run
	// lastAt 最近活动时刻（最近一次事件到达）——容量淘汰（LRU）的依据。
	// 不导出：会话投影的公开形状是对外契约，内部活动时刻不外泄。
	lastAt time.Time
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
		s = &Session{ID: ev.SessionID, lastAt: at}
		p.sess[ev.SessionID] = s
		p.evictLocked() // 容量上限（obs#149）：插满即淘汰最近活动最旧的会话
	} else {
		s.lastAt = at
	}
	run := s.run(p.identity(ev.Payload, v.KeyRunID), at)

	switch ev.Type {
	case v.RoundStart:
		round, _ := convert.MapGetInt64(ev.Payload, v.KeyRound)
		turn := Turn{Round: int(round), StartedAt: at}
		if u, ok := v.UsageExtractor(ev.Payload[v.KeyUsage]); ok {
			turn.Usage = u
			turn.UsageReported = true
			// 负值按 0 计入合计（obs#151）：一次宿主坏数据（负用量）不得
			// 反向抹掉整条 Run 的合计（口径对齐 textx/budget 的 Meter）。
			// 回合级 Usage 保留宿主上报的原值——回合面要原样证据，合计面要
			// 可用数字。
			run.Usage.PromptTokens += nonNegative(u.PromptTokens)
			run.Usage.CompletionTokens += nonNegative(u.CompletionTokens)
			run.Usage.TotalTokens += nonNegative(u.TotalTokens)
			run.UsageReportedTurns++
		} else {
			run.UsageUnknownTurns++
		}
		run.Turns = append(run.Turns, turn)
	case v.ToolCall:
		call := ToolCall{
			CallID:    p.identity(ev.Payload, v.KeyCallID),
			Tool:      p.identity(ev.Payload, v.KeyTool),
			StartedAt: at,
		}
		hadTurn := len(run.Turns) > 0
		t := run.currentTurn()
		if !hadTurn {
			// 匿名回合（obs#186）：无 RoundStart 携带的 usage 上报，按未上报
			// 计——守住 Run doc「UsageReportedTurns + UsageUnknownTurns 两者
			// 之和 = Turns 数」（否则补出的匿名回合进 Turns 却不进任何计数）。
			run.UsageUnknownTurns++
		}
		t.ToolCalls = append(t.ToolCalls, call)
	case v.ToolResult:
		callID := p.identity(ev.Payload, v.KeyCallID)
		if t := run.findCall(callID); t != nil {
			t.EndedAt = at
			t.Outcome = p.identity(ev.Payload, v.KeyOutcome)
			if n, ok := convert.MapGetInt64(ev.Payload, v.KeyBytes); ok {
				t.Bytes = int(n)
			}
		}
	case v.SessionState:
		run.Status = p.identity(ev.Payload, v.KeyStatus)
		run.Error = p.identity(ev.Payload, v.KeyError)
		run.PendingCallID = p.identity(ev.Payload, v.KeyPendingCallID)
		// EndedAt 契约是「终态事件到达时刻（零值 = 仍开启）」（obs#179）：
		// 挂起（waiting_approval）不是终态——审批通过后同一 Run 还有新回合，
		// 落 EndedAt 会造出「第 2 回合在结束之后」的矛盾读模型。宿主自定义
		// 状态词未知终态与否，保守方向是只有非挂起状态才落 EndedAt。
		if run.Status != v.StatusWaitingApproval {
			run.EndedAt = at
		}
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

// Vacuum 清理最近活动早于 before 的会话投影，返回清理掉的会话数。
//
// 时效清理口（obs#149）：宿主按自己的保留窗口周期调用（保留窗口是宿主口径
// ——本包不猜「留多久」）。与 [WithMaxSessions] 的容量上限互补：一个管上限，
// 一个管时效。
func (p *Projector) Vacuum(before time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for id, s := range p.sess {
		if s.lastAt.Before(before) {
			delete(p.sess, id)
			n++
		}
	}
	return n
}

// evictLocked 超容量时淘汰最近活动最旧的会话（LRU）；maxSessions ≤ 0 时不淘汰。
// 调用方持锁。
func (p *Projector) evictLocked() {
	if p.maxSessions <= 0 {
		return // 不设上限（0）= 保持既有行为（零值兼容）
	}
	for len(p.sess) > p.maxSessions {
		oldestID := ""
		var oldestAt time.Time
		found := false
		for id, s := range p.sess {
			// 同刻平局按会话 ID 字典序取最小者淘汰：map 遍历序随机，只比
			// lastAt 会让同毫秒（或零值时间）下淘汰谁随运行变化。
			if !found || s.lastAt.Before(oldestAt) || (s.lastAt.Equal(oldestAt) && id < oldestID) {
				oldestID, oldestAt, found = id, s.lastAt, true
			}
		}
		if !found {
			return
		}
		delete(p.sess, oldestID)
	}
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
// 外来事件，忽略）。已收口的调用不再命中：同 call_id 的重试/重投形态下，
// 第二次 tool_result 收口第二个调用；全部已收口后的重复 result 忽略
// （obs#172）。
func (r *Run) findCall(callID string) *ToolCall {
	for ti := range r.Turns {
		for ci := range r.Turns[ti].ToolCalls {
			call := &r.Turns[ti].ToolCalls[ci]
			if call.CallID == callID && call.EndedAt.IsZero() {
				return call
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

// identity 身份字段抽取（单源 + 数值收敛 + 诊断留痕）。
//
// 单源（obs#150）：字符串的判定与取值委托 convert（MapGetString 口径）——
// 本包不再自写一份「只认 string、抽不到就归空」的本地实现。
//
// 数值收敛：非字符串但可转数值（JSON 往返后的数字 ID、json.Number）按
// fmt.Sprint 收敛成字符串（口径对齐 convert.MapGetStringMap 的展示面）——
// 身份不再丢：否则所有无串 ID 的 Run 并进同一个空 ID 桶、tool_result 配到
// 第一个空 ID 调用上（计时错配、SlowestToolCall 失真），全程无任何信号。
// tool_call 与 tool_result 走同一取值 ⇒ 配对不丢。
//
// 不可收敛形态（map/结构体等）：不猜——归空串（与既有行为一致）。
//
// 字段**缺失**或为 nil：既无身份也无坏数据——归空串且不诊断（缺失是常态）。
//
// ⚠️ 在投影器锁内调用（诊断钩子同步执行——不得回调投影器，会自锁）。
func (p *Projector) identity(payload map[string]any, field string) string {
	if s, ok := convert.MapGetString(payload, field); ok {
		return s
	}
	raw, present := payload[field]
	if !present || raw == nil {
		return ""
	}
	if p.identityDiag != nil {
		p.identityDiag(field, raw)
	}
	if _, ok := convert.AnyToInt64OK(raw); ok {
		return convert.AnyToStr(raw)
	}
	return ""
}

// nonNegative 负值按 0 计入（宿主坏数据防御；口径对齐 textx/budget 的 Meter）。
func nonNegative(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}
