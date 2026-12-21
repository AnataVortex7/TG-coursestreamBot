package commands

// Long-running admin jobs (UserbotDL / CopyChannel / Pre-download) cha live progress — fakt in-memory.
// Telegram var jo progress text already pathavto toch ithe capture hoto, mhanje Web Admin Panel polling
// kele tari Telegram API la ek pan extra call jat nahi (flood limit var parinam nahi).

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type jobProg struct {
	ID        string
	Kind      string
	Title     string
	Text      string
	StartedAt time.Time
	UpdatedAt time.Time
	Done      bool
	DoneAt    time.Time
}

var (
	jobProgs sync.Map // id -> *jobProg (immutable replace)
	jobSeq   uint64
)

func jobStart(kind, title string) string {
	id := fmt.Sprintf("%s-%d", kind, atomic.AddUint64(&jobSeq, 1))
	now := time.Now()
	jobProgs.Store(id, &jobProg{ID: id, Kind: kind, Title: title, Text: "⏳ Suru hot ahe...", StartedAt: now, UpdatedAt: now})
	return id
}

func jobSet(id, text string) {
	if id == "" {
		return
	}
	if v, ok := jobProgs.Load(id); ok {
		old := v.(*jobProg)
		cp := *old
		cp.Text = text
		cp.UpdatedAt = time.Now()
		jobProgs.Store(id, &cp)
	}
}

func jobFinish(id string) {
	if v, ok := jobProgs.Load(id); ok {
		cp := *v.(*jobProg)
		cp.Done = true
		cp.DoneAt = time.Now()
		cp.UpdatedAt = cp.DoneAt
		jobProgs.Store(id, &cp)
	}
}

type WebJob struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Text      string `json:"text"`
	Running   bool   `json:"running"`
	StartedAt string `json:"started_at"`
	UpdatedAt string `json:"updated_at"`
}

// WebListJobs — running jobs (+ nukatech sampleli, 15 min paryant). Purge jhalele jobs kadhto.
func WebListJobs() []WebJob {
	out := []WebJob{}
	now := time.Now()
	jobProgs.Range(func(k, v any) bool {
		j := v.(*jobProg)
		if j.Done && now.Sub(j.DoneAt) > 15*time.Minute {
			jobProgs.Delete(k)
			return true
		}
		out = append(out, WebJob{
			ID: j.ID, Kind: j.Kind, Title: j.Title,
			Text:      strings.ReplaceAll(j.Text, "`", ""),
			Running:   !j.Done,
			StartedAt: j.StartedAt.Format(time.RFC3339),
			UpdatedAt: j.UpdatedAt.Format(time.RFC3339),
		})
		return true
	})
	sort.Slice(out, func(i, k int) bool {
		if out[i].Running != out[k].Running {
			return out[i].Running
		}
		return out[i].StartedAt > out[k].StartedAt
	})
	return out
}
