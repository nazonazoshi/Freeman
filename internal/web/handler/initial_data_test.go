package handler

import (
	"strings"
	"testing"
)

// </script> を含む文字列（<, >, & を含む）でも埋め込み結果に </script> が
// 現れず、\u003c 等に逃げていることを固定する。
func TestEmbedInitialDataEscapesScriptClose(t *testing.T) {
	t.Parallel()
	type payload struct {
		Text string `json:"text"`
	}
	got, err := embedInitialData(payload{Text: `</script><script>alert(1)</script> a & b <tag>`})
	if err != nil {
		t.Fatalf("embedInitialData: %v", err)
	}
	s := string(got)
	if strings.Contains(s, "</script>") {
		t.Errorf("埋め込み結果に </script> が含まれている: %s", s)
	}
	if strings.Contains(s, "<tag>") {
		t.Errorf("埋め込み結果にエスケープされていないタグが含まれている: %s", s)
	}
	if !strings.Contains(s, `\u003c`) {
		t.Errorf(`埋め込み結果に \u003c が含まれていない: %s`, s)
	}
	if !strings.Contains(s, `\u003e`) {
		t.Errorf(`埋め込み結果に \u003e が含まれていない: %s`, s)
	}
	if !strings.Contains(s, `\u0026`) {
		t.Errorf(`埋め込み結果に \u0026 が含まれていない: %s`, s)
	}
}
