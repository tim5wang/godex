package workemployee

import "testing"

func TestParseOutcomePreservesQuotedProcedure(t *testing.T) {
	procedure := `先区分"结构性缺口"与"视觉问题"，再核对证据。`
	outcome, body := ParseOutcome("发布建议\n\nGODEX_EMPLOYEE deliver " + procedure)
	if body != "发布建议" || outcome.Action != Deliver || outcome.Procedure != procedure {
		t.Fatalf("outcome = %+v, body = %q", outcome, body)
	}
	legacy, _ := ParseOutcome("发布建议\nGODEX_EMPLOYEE {\"action\":\"deliver\",\"procedure\":\"" + procedure + "\"}")
	if legacy.Action != Continue {
		t.Fatalf("invalid legacy JSON should retry, got %+v", legacy)
	}
}
