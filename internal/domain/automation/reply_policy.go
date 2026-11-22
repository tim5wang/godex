package automation

import (
	"strings"
	"unicode"
)

type ReplyPolicy struct {
	FirstSectionRunes int
}

func WearReplyPolicy() ReplyPolicy { return ReplyPolicy{FirstSectionRunes: 120} }
func IMReplyPolicy() ReplyPolicy   { return ReplyPolicy{FirstSectionRunes: 300} }

// SplitReply keeps the original text reachable and prefers a late sentence
// break within the first section. Zero budget means the full reply.
func (p ReplyPolicy) SplitReply(text string) (string, string) {
	text = strings.TrimSpace(text)
	limit := p.FirstSectionRunes
	runes := []rune(text)
	if limit <= 0 || len(runes) <= limit {
		return text, ""
	}
	cut := limit
	for i := limit - 1; i >= limit/2; i-- {
		if strings.ContainsRune(".!?。！？\n", runes[i]) {
			return strings.TrimSpace(string(runes[:i+1])), strings.TrimSpace(string(runes[i+1:]))
		}
	}
	for i := limit - 1; i >= limit*3/4; i-- {
		if unicode.IsSpace(runes[i]) {
			cut = i
			break
		}
	}
	return strings.TrimSpace(string(runes[:cut])), strings.TrimSpace(string(runes[cut:]))
}
