package db

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCourseInviteLinkMatches(t *testing.T) {
	stored := "https://t.me/+AbCdEfGhIjKlMnOpQrSt"

	cases := []struct {
		name     string
		a, b     string
		expected bool
	}{
		{"exact", stored, stored, true},
		{"http_vs_https", stored, "http://t.me/+AbCdEfGhIjKlMnOpQrSt", true},
		{"trailing_slash", stored, stored + "/", true},
		{"telegram_masked_prefix", stored, "https://t.me/+AbCdEfGhIj...", true},
		{"stored_masked_prefix", "https://t.me/+AbCdEfGhIj...", stored, true},
		{"too_short_prefix_rejected", stored, "https://t.me/...", false},
		{"different_link", stored, "https://t.me/+ZzYyXxWwVvUuTtSsRrQq", false},
		{"empty_incoming", stored, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CourseInviteLinkMatches(tc.a, tc.b); got != tc.expected {
				t.Fatalf("CourseInviteLinkMatches(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.expected)
			}
		})
	}
}

func TestCourseInviteJSONTags(t *testing.T) {
	until := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	inv := CourseInvite{
		CourseTtl:      "MPSC Batch 2026",
		ChatID:         -1001234567890,
		ChatTitle:      "MPSC Premium Channel",
		StudentTG:      0,
		Link:           "https://t.me/+TestInvite123",
		Status:         InviteUsed,
		JoinedTG:       987654321,
		JoinedName:     "Rahul Patil",
		JoinedUsername: "rahul_p",
		MemberDays:     15,
		MemberUntil:    until,
	}
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	for _, key := range []string{"link", "joined_tg", "joined_name", "joined_username", "member_days", "member_until", "course_title", "chat_title", "status"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("expected JSON key %q in %s", key, string(b))
		}
	}
	if m["link"] != inv.Link {
		t.Fatalf("link = %v, want %v", m["link"], inv.Link)
	}
	if m["joined_name"] != "Rahul Patil" {
		t.Fatalf("joined_name = %v, want Rahul Patil", m["joined_name"])
	}
}

func TestNormalizeMobileCandidates(t *testing.T) {
	cands := NormalizeMobileCandidates("+91 98765-43210")
	want := map[string]bool{"9876543210": false, "919876543210": false, "+919876543210": false, "09876543210": false}
	for _, c := range cands {
		if _, ok := want[c]; ok {
			want[c] = true
		}
	}
	for k, found := range want {
		if !found {
			t.Fatalf("expected candidate %q in %v", k, cands)
		}
	}
}
