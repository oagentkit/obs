package audit

import (
	"encoding/json"
	"testing"
)

// TestEmptyRawMessageRedactionStaysMarshalable 回归（deep-w6）：非 nil 空
// json.RawMessage 与 nil 同属「空 body」形态，但旧实现只对 nil 短路——
// RedactJSON(空) 回吐空非 nil 切片，重铸回 RawMessage 后 json.Marshal
// 报 unexpected end of JSON input（slog JSON 渲染期炸），与 obs#87 同形。
func TestEmptyRawMessageRedactionStaysMarshalable(t *testing.T) {
	for _, in := range []json.RawMessage{{}, json.RawMessage("")} {
		out := redactValueField(in)
		rm, ok := out.(json.RawMessage)
		if !ok {
			t.Fatalf("空 RawMessage 应保型返回，实得 %T", out)
		}
		b, err := json.Marshal(rm)
		if err != nil {
			t.Fatalf("打码产物无法 JSON 渲染（渲染期报错）: %v", err)
		}
		if string(b) != "null" {
			t.Fatalf("空 RawMessage 应归一为 null，实得 %q", b)
		}
	}
	// 顶层 kv 路径（非凭证键）同样不得把空 RawMessage 交给渲染层。
	out := redactFields([]any{"body", json.RawMessage{}})
	b, err := json.Marshal(out[1])
	if err != nil || string(b) != "null" {
		t.Fatalf("redactFields 空 RawMessage 渲染失败: %q err=%v", b, err)
	}
}
