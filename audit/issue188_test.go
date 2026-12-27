package audit

// 回归：New 只判 log == nil——typed-nil logger 绕过 logx.NewAuditLogger 兜底，
// 构造期 log.WithService 在 nil 接收者上 panic。

import (
	"strings"
	"testing"

	"github.com/oekit/logx"
)

type typedNilLogger struct{ logx.Logger }

func TestNewTypedNilLoggerFallback(t *testing.T) {
	var nl *typedNilLogger
	var logger *Logger
	out := captureStdout(t, func() {
		logger = New(nl, "test-audit")
		logger.Log("task.create", "task_id", "t1")
	})
	if logger == nil {
		t.Fatal("New 应返回非 nil")
	}
	if isNilLogger(logger.log) {
		t.Fatal("typed-nil logger 应回落缺省审计 logger，不应保留 typed-nil")
	}
	if !strings.Contains(out, "audit.event") {
		t.Fatalf("typed-nil 回落后审计事件应照常落盘，实际输出: %q", out)
	}
}
