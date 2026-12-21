package commands

import (
	"errors"
	"testing"
	"time"

	"EverythingSuckz/fsb/internal/db"
	"github.com/gotd/td/tg"
)

func TestCourseInviteDisplayName(t *testing.T) {
	inv := &db.CourseInvite{
		JoinedTG:       5551234,
		JoinedName:     "Sneha Joshi",
		JoinedUsername: "sneha_j",
	}
	if got := ciDisplayName(inv); got != "Sneha Joshi (@sneha_j · 5551234)" {
		t.Fatalf("got %q", got)
	}
	inv2 := &db.CourseInvite{JoinedTG: 5551234, JoinedName: "Sneha Joshi"}
	if got := ciDisplayName(inv2); got != "Sneha Joshi (5551234)" {
		t.Fatalf("got %q", got)
	}
	inv3 := &db.CourseInvite{JoinedTG: 5551234, JoinedUsername: "@sneha_j"}
	if got := ciDisplayName(inv3); got != "@sneha_j (5551234)" {
		t.Fatalf("got %q", got)
	}
	if got := ccMemberName(inv); got != "Sneha Joshi" {
		t.Fatalf("ccMemberName got %q, want Sneha Joshi", got)
	}
}

func TestCourseInviteMemberExpiry(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	until := now.AddDate(0, 0, 10)

	// 1. Explicit MemberUntil set
	inv1 := &db.CourseInvite{MemberDays: 10, MemberUntil: until}
	exp1 := ciMemberExpiry(inv1)
	if exp1 == nil || !exp1.Equal(until) {
		t.Fatalf("expected %v, got %v", until, exp1)
	}

	// 2. Custom days set, MemberUntil missing -> fallback to UsedAt + MemberDays
	inv2 := &db.CourseInvite{MemberDays: 7, UsedAt: now}
	exp2 := ciMemberExpiry(inv2)
	want2 := now.AddDate(0, 0, 7)
	if exp2 == nil || !exp2.Equal(want2) {
		t.Fatalf("expected fallback expiry %v, got %v", want2, exp2)
	}

	// 3. No validity and no joined user
	inv3 := &db.CourseInvite{MemberDays: 0, JoinedTG: 0}
	if exp3 := ciMemberExpiry(inv3); exp3 != nil {
		t.Fatalf("expected nil expiry, got %v", exp3)
	}
}

func TestCourseInviteExtractEntityUser(t *testing.T) {
	entities := &tg.Entities{
		Users: map[int64]*tg.User{
			424242: {
				ID:         424242,
				AccessHash: 9988776655,
				FirstName:  "Akshay",
				LastName:   "Merat",
				Username:   "akshay_m",
			},
		},
	}
	hash, name, uname := ciExtractEntityUser(entities, 424242)
	if hash != 9988776655 || name != "Akshay Merat" || uname != "akshay_m" {
		t.Fatalf("got hash=%d name=%q uname=%q", hash, name, uname)
	}
}

func TestCourseInviteNotParticipantErr(t *testing.T) {
	if !ciIsNotParticipantErr(errors.New("rpc error code 400: USER_NOT_PARTICIPANT")) {
		t.Fatal("expected USER_NOT_PARTICIPANT to match")
	}
	if !ciIsNotParticipantErr(errors.New("PARTICIPANT_ID_INVALID")) {
		t.Fatal("expected PARTICIPANT_ID_INVALID to match")
	}
	if ciIsNotParticipantErr(errors.New("CHAT_ADMIN_REQUIRED")) {
		t.Fatal("unexpected match for CHAT_ADMIN_REQUIRED")
	}
}

func TestAutoSyncNormCopyMode(t *testing.T) {
	if got := asNormCopyMode(""); got != "auto" {
		t.Fatalf("empty -> %q, want auto", got)
	}
	if got := asNormCopyMode("fast"); got != "auto" {
		t.Fatalf("fast -> %q, want auto", got)
	}
	if got := asNormCopyMode("auto"); got != "auto" {
		t.Fatalf("auto -> %q, want auto", got)
	}
	if got := asNormCopyMode("bot_fast"); got != "bot_fast" {
		t.Fatalf("bot_fast -> %q, want bot_fast", got)
	}
	if got := asNormCopyMode("full"); got != "full" {
		t.Fatalf("full -> %q, want full", got)
	}
}
