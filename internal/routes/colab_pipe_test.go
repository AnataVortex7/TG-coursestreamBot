package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/wmqueue"

	"github.com/gin-gonic/gin"
)

func TestColabPoll_PerWorkerDownloadMode_DirectVsPipe(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origSecret := os.Getenv("COLAB_SECRET_KEY")
	origKoyeb := os.Getenv("KOYEB_URL")
	origSkipDB := config.ValueOf.SkipDBWorkers
	origQueue := wmqueue.Default
	defer func() {
		_ = os.Setenv("COLAB_SECRET_KEY", origSecret)
		_ = os.Setenv("KOYEB_URL", origKoyeb)
		config.ValueOf.SkipDBWorkers = origSkipDB
		wmqueue.Default = origQueue
	}()

	_ = os.Setenv("COLAB_SECRET_KEY", "unit-test-secret-key")
	_ = os.Setenv("KOYEB_URL", "https://example-main.koyeb.app")
	config.ValueOf.SkipDBWorkers = true
	wmqueue.Default = &wmqueue.Queue{}

	// Re-init internal map via SubmitJob? Queue.jobs is unexported, so use a fresh map via Enqueue on origQueue or helper:
	// Wait: use SubmitJob on a clean queue? Instead just enqueue two jobs on the real wmqueue.Default after saving/restoring.
	wmqueue.Default = origQueue

	jobDirectID, err := wmqueue.SubmitJob(
		"", "lec_direct.mp4", 1024, "99999", "MAIN_TOK",
		100, 0, 100, 0, 0, 0, 0, 0, 0, 0,
		"cap", 501, true, false,
		-100555, 777, "DL_BOT_TOK",
	)
	if err != nil {
		t.Fatalf("SubmitJob direct failed: %v", err)
	}
	jobPipeID, err := wmqueue.SubmitJob(
		"", "lec_pipe.mp4", 2048, "99999", "MAIN_TOK",
		100, 0, 100, 0, 0, 0, 0, 0, 0, 0,
		"cap", 502, true, false,
		-100555, 777, "DL_BOT_TOK",
	)
	if err != nil {
		t.Fatalf("SubmitJob pipe failed: %v", err)
	}
	defer func() {
		wmqueue.Default.UpdateStatus(jobDirectID, wmqueue.StatusDone, "")
		wmqueue.Default.UpdateStatus(jobPipeID, wmqueue.StatusDone, "")
	}()

	r := gin.New()
	r.GET("/api/colab/poll", handleColabPoll)

	// 1. Old worker (no dl_mode) -> MUST get direct Telegram download fields unchanged
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/colab/poll?worker_id=old-worker-1", nil)
	req1.Header.Set("X-Secret-Key", "unit-test-secret-key")
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("old worker poll status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	var resp1 struct {
		Job *wmqueue.WatermarkJob `json:"job"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil || resp1.Job == nil {
		t.Fatalf("old worker decode failed: %v %s", err, rec1.Body.String())
	}
	if resp1.Job.ChannelID != -100555 || resp1.Job.DownloadBotToken != "DL_BOT_TOK" || resp1.Job.FileURL != "" {
		t.Fatalf("old worker should stay direct-TG mode, got %+v", resp1.Job)
	}

	// 2. New worker (dl_mode=pipe) -> MUST get Main Server HTTP file_url and empty download_bot_token
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/colab/poll?worker_id=new-worker-pipe&dl_mode=pipe", nil)
	req2.Header.Set("X-Secret-Key", "unit-test-secret-key")
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("pipe worker poll status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		Job *wmqueue.WatermarkJob `json:"job"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil || resp2.Job == nil {
		t.Fatalf("pipe worker decode failed: %v %s", err, rec2.Body.String())
	}
	expectedURL := "https://example-main.koyeb.app/api/colab/jobfile/" + resp2.Job.JobID
	if resp2.Job.FileURL != expectedURL || resp2.Job.DownloadBotToken != "" || resp2.Job.ChannelID != 0 {
		t.Fatalf("pipe worker should get HTTP jobfile URL and cleared TG fields, got %+v", resp2.Job)
	}

	// 3. Stored job in wmqueue.Default must STILL retain its real ChannelID & MsgID for /api/colab/jobfile/:job_id
	stored, ok := wmqueue.Default.Get(resp2.Job.JobID)
	if !ok || stored.ChannelID != -100555 || stored.MsgID != 502 {
		t.Fatalf("stored job lost source channel/msg metadata: %+v", stored)
	}
	if !strings.HasSuffix(resp2.Job.FileURL, "/api/colab/jobfile/"+jobPipeID) {
		t.Fatalf("unexpected jobfile URL: %s", resp2.Job.FileURL)
	}
}
