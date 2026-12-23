package routes

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"EverythingSuckz/fsb/internal/wmqueue"

	"github.com/gin-gonic/gin"
)

// approvedWorker lets an admin approved worker in without a valid secret.
func approvedWorker(c *gin.Context) bool {
	path := c.Request.URL.Path
	// The worker sends no ID here. The URL already carries a random token,
	// so allow it while at least one worker is approved.
	if path != "/api/colab/poll" && c.Request.Method == http.MethodGet {
		return c.Param("token") != "" && len(wmqueue.ApprovedWorkers()) > 0
	}
	id := c.Query("worker_id")
	if id == "" {
		id = c.GetHeader("X-Worker-ID")
	}
	if c.Request.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
		if err != nil {
			return false
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		var body struct {
			WorkerID string `json:"worker_id"`
			JobID    string `json:"job_id"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return false
		}
		if body.WorkerID != "" {
			id = body.WorkerID
		}
		// done/failed send only job_id: use the worker that holds the job.
		if id == "" {
			if job, ok := wmqueue.Default.Get(body.JobID); ok {
				id = job.WorkerID
			}
		}
	}
	if id != "" && wmqueue.IsWorkerApproved(id) {
		return true
	}
	if path == "/api/colab/poll" {
		wmqueue.NotePendingWorker(id, c.ClientIP())
	}
	return false
}
