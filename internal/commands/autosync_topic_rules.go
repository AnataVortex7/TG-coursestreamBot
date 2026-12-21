package commands

import (
	"strings"

	"EverythingSuckz/fsb/internal/db"
)

// asMatchTopicRule — caption madhe kontya rule cha Match text (case-insensitive) sapadto te baghto.
// Pahila match jinkto. title = rule.Topic (rikama asel tar rule.Match), key = lower-case normalised.
func asMatchTopicRule(caption string, rules []db.TopicRule) (title, normKey string) {
	low := strings.ToLower(caption)
	if strings.TrimSpace(low) == "" {
		return "", ""
	}
	for _, r := range rules {
		m := strings.TrimSpace(r.Match)
		if m == "" {
			continue
		}
		if !strings.Contains(low, strings.ToLower(m)) {
			continue
		}
		title = strings.TrimSpace(r.Topic)
		if title == "" {
			title = m
		}
		if rs := []rune(title); len(rs) > 120 {
			title = strings.TrimSpace(string(rs[:120]))
		}
		return title, strings.ToLower(strings.Join(strings.Fields(title), " "))
	}
	return "", ""
}
