package db

import "testing"

func TestMaskBotToken(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"123456789:AAH1234567890abcdefghijXYZ9", "123456789:AAH...XYZ9"},
		{"123456:short", "123456:****"},
		{"notoken", "****"},
		{"abcdefghijkl", "abcd...ijkl"},
	}
	for _, tc := range cases {
		if got := MaskBotToken(tc.in); got != tc.want {
			t.Errorf("MaskBotToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStreamingBotsNilCollectionSafety(t *testing.T) {
	old := ColStreamingBots
	ColStreamingBots = nil
	defer func() { ColStreamingBots = old }()

	if list, err := GetAllStreamingBots(); err != nil || list != nil {
		t.Fatalf("expected (nil, nil) when DB disconnected, got (%v, %v)", list, err)
	}
	if err := UpsertStreamingBot(&StreamingBot{BotID: 1, Token: "1:abc"}); err == nil {
		t.Fatal("expected error from UpsertStreamingBot when DB disconnected")
	}
	if err := DeleteStreamingBot(1); err == nil {
		t.Fatal("expected error from DeleteStreamingBot when DB disconnected")
	}
}

func TestStreamingBotInvalidStatusHelpersNilDB(t *testing.T) {
	old := ColStreamingBots
	ColStreamingBots = nil
	defer func() { ColStreamingBots = old }()

	if err := UpdateStreamingBotStatus(123, TokenStatusInvalid, "Unauthorized"); err == nil {
		t.Fatal("expected error from UpdateStreamingBotStatus when DB disconnected")
	}
	if n, err := DeleteInvalidStreamingBots(); err == nil || n != 0 {
		t.Fatalf("expected (0, err) from DeleteInvalidStreamingBots when DB disconnected, got (%d, %v)", n, err)
	}
}
