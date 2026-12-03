package backend

import (
	"strings"
	"testing"
)

// Most steering messages are supplementary — extra context, a refinement, an
// environment note. The old frame ordered a pause ("请暂停当前进行中的工作"),
// which made the model abandon work it should have continued. The frame now
// keeps only the non-deferral signal and lets the model judge the intent.
func TestSteeringFrameDoesNotOrderAPause(t *testing.T) {
	framed := steeringFrame("liveish 的这个环境是特地部署的，可以压测")

	for _, forbidden := range []string{"请暂停", "用户打断"} {
		if strings.Contains(framed, forbidden) {
			t.Fatalf("steering frame must not order a pause, found %q in %q", forbidden, framed)
		}
	}
	// The message itself must survive verbatim, or the user's words are lost.
	if !strings.Contains(framed, "liveish 的这个环境是特地部署的，可以压测") {
		t.Fatalf("steering body lost: %q", framed)
	}
	// The frame still has to prevent the model from deferring the message to a
	// follow-up turn; that was the only reason the frame exists.
	if !strings.Contains(framed, "补充") || !strings.Contains(framed, "影响") {
		t.Fatalf("frame should distinguish supplement from new requirement and ask for impact, got %q", framed)
	}
}

func TestSteeringFramePreservesBodyPosition(t *testing.T) {
	framed := steeringFrame("第二行消息")
	if !strings.HasSuffix(strings.TrimSpace(framed), "第二行消息") {
		t.Fatalf("body should come last so it reads as the instruction, got %q", framed)
	}
}
