package wmqueue

import (
	"context"
	"testing"
	"time"

	"EverythingSuckz/fsb/config"
)

func newTestQueue() *Queue {
	config.ValueOf.SkipDBWorkers = true
	return &Queue{
		jobs: make(map[string]*WatermarkJob),
	}
}

func TestApplyWorkerTokens_PreDownloadVsPrivateUser(t *testing.T) {
	q := newTestQueue()

	// 1. Silent pre-download job (LogOnly == true): both download & upload switch to worker's sticky bot
	preJob := &WatermarkJob{
		JobID:             "pre-1",
		BotToken:          "MAIN_TOKEN",
		DownloadBotToken:  "MAIN_TOKEN",
		ChannelID:         -100111,
		ChannelAccessHash: 111,
		LogChatID:         -100999,
		LogAccessHash:     999,
		LogOnly:           true,
	}
	q.Enqueue(preJob)
	q.Poll("worker-1")

	updatedPre := q.ApplyWorkerTokens("pre-1", &WorkerTokenAssignment{
		DownloadBotToken:  "BOT_2_TOKEN",
		ChannelAccessHash: 222,
		UploadBotToken:    "BOT_2_TOKEN",
		LogAccessHash:     888,
	})
	if updatedPre == nil {
		t.Fatal("expected updated pre-download job")
	}
	if updatedPre.DownloadBotToken != "BOT_2_TOKEN" || updatedPre.ChannelAccessHash != 222 {
		t.Fatalf("pre-download download token mismatch: %+v", updatedPre)
	}
	if updatedPre.BotToken != "BOT_2_TOKEN" || updatedPre.LogAccessHash != 888 {
		t.Fatalf("pre-download upload token mismatch: %+v", updatedPre)
	}

	// 2. Private user delivery job (LogOnly == false): download uses sticky bot, upload MUST stay MAIN_TOKEN
	privJob := &WatermarkJob{
		JobID:             "priv-1",
		BotToken:          "MAIN_TOKEN",
		DownloadBotToken:  "MAIN_TOKEN",
		ChannelID:         -100111,
		ChannelAccessHash: 111,
		LogChatID:         -100999,
		LogAccessHash:     999,
		LogOnly:           false,
	}
	q.Enqueue(privJob)
	q.Poll("worker-1")

	updatedPriv := q.ApplyWorkerTokens("priv-1", &WorkerTokenAssignment{
		DownloadBotToken:  "BOT_2_TOKEN",
		ChannelAccessHash: 222,
		UploadBotToken:    "BOT_2_TOKEN", // must be ignored for LogOnly == false
		LogAccessHash:     888,
	})
	if updatedPriv == nil {
		t.Fatal("expected updated private job")
	}
	if updatedPriv.DownloadBotToken != "BOT_2_TOKEN" || updatedPriv.ChannelAccessHash != 222 {
		t.Fatalf("private download token mismatch: %+v", updatedPriv)
	}
	if updatedPriv.BotToken != "MAIN_TOKEN" || updatedPriv.LogAccessHash != 999 {
		t.Fatalf("private user upload MUST stay MAIN_TOKEN, got bot=%s logHash=%d", updatedPriv.BotToken, updatedPriv.LogAccessHash)
	}
}

func TestHandleStalledJobs_RequeueOnceThenFailFast(t *testing.T) {
	q := newTestQueue()
	j := &WatermarkJob{JobID: "stall-1", FileName: "lec1.mp4"}
	q.Enqueue(j)
	polled := q.Poll("worker-A")
	if polled == nil {
		t.Fatal("expected job to be polled")
	}

	// Simulate no progress for 4 minutes
	q.mu.Lock()
	q.jobs["stall-1"].UpdatedAt = time.Now().Add(-4 * time.Minute)
	q.mu.Unlock()

	requeued, failed := q.HandleStalledJobs(3 * time.Minute)
	if len(requeued) != 1 || len(failed) != 0 {
		t.Fatalf("first stall should requeue once, got requeued=%d failed=%d", len(requeued), len(failed))
	}
	if got, _ := q.Get("stall-1"); got.Status != StatusPending {
		t.Fatalf("expected StatusPending after first stall, got %s", got.Status)
	}

	// Second pickup and second stall -> must immediately fail!
	polled2 := q.Poll("worker-B")
	if polled2 == nil {
		t.Fatal("expected job to be polled on retry")
	}
	q.mu.Lock()
	q.jobs["stall-1"].UpdatedAt = time.Now().Add(-4 * time.Minute)
	q.mu.Unlock()

	requeued2, failed2 := q.HandleStalledJobs(3 * time.Minute)
	if len(requeued2) != 0 || len(failed2) != 1 {
		t.Fatalf("second stall should fail immediately, got requeued=%d failed=%d", len(requeued2), len(failed2))
	}
	if got, _ := q.Get("stall-1"); got.Status != StatusFailed {
		t.Fatalf("expected StatusFailed after second stall, got %s", got.Status)
	}
}

func TestRequeueStaleProcessingForWorker_ImmediateAndCapped(t *testing.T) {
	q := newTestQueue()
	q.Enqueue(&WatermarkJob{JobID: "off-1", FileName: "lec2.mp4"})

	// Even if UpdatedAt is just 5 seconds ago, once worker is offline it must requeue immediately
	for attempt := 1; attempt <= maxOfflineWorkerRetries; attempt++ {
		if j := q.Poll("dead-worker"); j == nil {
			t.Fatalf("attempt %d: expected poll", attempt)
		}
		affected := q.RequeueStaleProcessingForWorker("dead-worker")
		if len(affected) != 1 {
			t.Fatalf("attempt %d: expected immediate requeue, got %d", attempt, len(affected))
		}
	}

	// Exceeding maxOfflineWorkerRetries must mark StatusFailed instead of infinite loop
	if j := q.Poll("dead-worker"); j == nil {
		t.Fatal("final attempt: expected poll")
	}
	affected := q.RequeueStaleProcessingForWorker("dead-worker")
	if len(affected) != 0 {
		t.Fatalf("expected 0 requeued after exceeding max retries, got %d", len(affected))
	}
	if got, _ := q.Get("off-1"); got.Status != StatusFailed {
		t.Fatalf("expected StatusFailed after repeated offline worker, got %s", got.Status)
	}
}

func TestRetryIfTransient_FastCapAndPermanentImmediateFail(t *testing.T) {
	q := newTestQueue()
	q.Enqueue(&WatermarkJob{JobID: "perm-1", FileName: "bad.mp4"})
	q.Poll("w1")
	if q.RetryIfTransient("perm-1", "CHANNEL_INVALID") {
		t.Fatal("permanent error must NOT be retried")
	}

	q.Enqueue(&WatermarkJob{JobID: "trans-1", FileName: "net.mp4"})
	q.Poll("w1")
	if !q.RetryIfTransient("trans-1", "read timed out") {
		t.Fatal("transient error attempt 1 should retry")
	}
	if !q.RetryIfTransient("trans-1", "connection reset") {
		t.Fatal("transient error attempt 2 should retry")
	}
	if q.RetryIfTransient("trans-1", "connection reset") {
		t.Fatal("transient error attempt 3 should NOT retry (maxTransientRetries=2)")
	}
}

func TestWaitForDone_MarksFailedOnCancel(t *testing.T) {
	origDefault := Default
	Default = newTestQueue()
	defer func() { Default = origDefault }()

	Default.Enqueue(&WatermarkJob{JobID: "cancel-1", FileName: "c.mp4"})
	Default.Poll("w1")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	ok, _, _, _ := WaitForDone(ctx, "cancel-1")
	if ok {
		t.Fatal("expected WaitForDone to fail on cancel")
	}
	if got, _ := Default.Get("cancel-1"); got.Status != StatusFailed {
		t.Fatalf("expected cancelled job to be marked StatusFailed, got %s", got.Status)
	}
}
