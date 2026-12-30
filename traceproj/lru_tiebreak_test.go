package traceproj

import (
	"testing"
	"time"
)

// 容量淘汰在最近活动时刻相同时（同毫秒/零值时间）必须按会话 ID 字典序
// 取最小者淘汰，不得随 map 遍历顺序随机（旧实现 100 次里随机翻车）。
func TestMaxSessionsTieBreakByID(t *testing.T) {
	base := time.Unix(1700000000, 0)
	for i := 0; i < 100; i++ {
		p := NewProjector(testVocabulary(), WithMaxSessions(1))
		p.Handle(ev("b", "agent.round_start", base, map[string]any{"run_id": "r"}))
		p.Handle(ev("a", "agent.round_start", base, map[string]any{"run_id": "r"}))
		if _, ok := p.Session("a"); ok {
			t.Fatalf("第 %d 次：同刻平局应淘汰字典序最小的 a", i)
		}
		if _, ok := p.Session("b"); !ok {
			t.Fatalf("第 %d 次：b 应保留", i)
		}
	}
}
