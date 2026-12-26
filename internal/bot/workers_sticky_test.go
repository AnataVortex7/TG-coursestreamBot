package bot

import (
	"testing"

	"github.com/celestix/gotgproto"
	"github.com/gotd/td/tg"
)

func TestGetWorkerOrderForKey_StickyAndSpread(t *testing.T) {
	origWorkers := Workers
	defer func() {
		Workers = origWorkers
		ResetStickyWorkerBots()
	}()
	ResetStickyWorkerBots()

	Workers = &BotWorkers{
		Bots: []*Worker{
			{ID: 1, Client: &gotgproto.Client{}, Self: &tg.User{ID: 1001, Username: "MainBot"}, BotToken: "1001:AAHmain000000000000000000", IsDefault: true, AddedBy: "main"},
			{ID: 2, Client: &gotgproto.Client{}, Self: &tg.User{ID: 1002, Username: "BotTwo"}, BotToken: "1002:AAHtwo0000000000000000000", AddedBy: "admin"},
			{ID: 3, Client: &gotgproto.Client{}, Self: &tg.User{ID: 1003, Username: "BotThree"}, BotToken: "1003:AAHthree00000000000000000", AddedBy: "admin"},
		},
	}

	// 3 distinct Colab workers should each be assigned a distinct bot token (using all 3 bots)
	w1First := GetWorkerOrderForKey("colab-worker-A")
	w2First := GetWorkerOrderForKey("colab-worker-B")
	w3First := GetWorkerOrderForKey("colab-worker-C")

	if len(w1First) != 3 || len(w2First) != 3 || len(w3First) != 3 {
		t.Fatalf("expected all 3 bots in fallback order, got %d/%d/%d", len(w1First), len(w2First), len(w3First))
	}

	tokA := w1First[0].BotToken
	tokB := w2First[0].BotToken
	tokC := w3First[0].BotToken
	if tokA == tokB || tokB == tokC || tokA == tokC {
		t.Fatalf("expected 3 Colab workers to spread across 3 distinct bots, got A=%s B=%s C=%s", tokA, tokB, tokC)
	}

	// Repeated polls by the SAME Colab worker must always return the SAME primary bot token
	for i := 0; i < 10; i++ {
		if got := GetWorkerOrderForKey("colab-worker-A")[0].BotToken; got != tokA {
			t.Fatalf("iteration %d: colab-worker-A switched token from %s to %s", i, tokA, got)
		}
		if got := GetWorkerOrderForKey("colab-worker-B")[0].BotToken; got != tokB {
			t.Fatalf("iteration %d: colab-worker-B switched token from %s to %s", i, tokB, got)
		}
		if got := GetWorkerOrderForKey("colab-worker-C")[0].BotToken; got != tokC {
			t.Fatalf("iteration %d: colab-worker-C switched token from %s to %s", i, tokC, got)
		}
	}

	// Removing BotTwo (1002) should cleanly re-bind whichever worker held it to a remaining healthy bot
	Workers.Bots = []*Worker{Workers.Bots[0], Workers.Bots[2]}
	clearStickyToken("1002:AAHtwo0000000000000000000")

	for _, wk := range []string{"colab-worker-A", "colab-worker-B", "colab-worker-C"} {
		ord := GetWorkerOrderForKey(wk)
		if len(ord) != 2 {
			t.Fatalf("expected 2 remaining bots for %s, got %d", wk, len(ord))
		}
		if ord[0].BotToken == "1002:AAHtwo0000000000000000000" {
			t.Fatalf("worker %s still bound to removed bot", wk)
		}
	}
}
