package wmqueue

import (
	"regexp"
	"sync"
	"time"
)

// Workers with a wrong or missing secret wait here for an admin decision.
// Kept in memory only: a server restart clears every decision.

const (
	pendingTTL = 2 * time.Minute
	maxPending = 10
)

var workerIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{4,36}$`)

type PendingWorker struct {
	ID, IP   string
	lastSeen time.Time
}

var approval = struct {
	sync.Mutex
	pending  map[string]PendingWorker
	approved map[string]bool
	rejected map[string]bool
}{pending: map[string]PendingWorker{}, approved: map[string]bool{}, rejected: map[string]bool{}}

func prunePendingLocked() {
	for id, p := range approval.pending {
		if time.Since(p.lastSeen) > pendingTTL {
			delete(approval.pending, id)
		}
	}
}

// NotePendingWorker records an unauthorised poll.
func NotePendingWorker(id, ip string) {
	if !workerIDPattern.MatchString(id) {
		return
	}
	approval.Lock()
	defer approval.Unlock()
	prunePendingLocked()
	if approval.approved[id] || approval.rejected[id] {
		return
	}
	if _, ok := approval.pending[id]; !ok && len(approval.pending) >= maxPending {
		return
	}
	approval.pending[id] = PendingWorker{ID: id, IP: ip, lastSeen: time.Now()}
}

func PendingWorkers() []PendingWorker {
	approval.Lock()
	defer approval.Unlock()
	prunePendingLocked()
	out := make([]PendingWorker, 0, len(approval.pending))
	for _, p := range approval.pending {
		out = append(out, p)
	}
	return out
}

func ApprovedWorkers() []string {
	approval.Lock()
	defer approval.Unlock()
	out := make([]string, 0, len(approval.approved))
	for id := range approval.approved {
		out = append(out, id)
	}
	return out
}

// DecideWorker accepts or rejects a pending or previously accepted worker.
func DecideWorker(id string, accept bool) bool {
	approval.Lock()
	defer approval.Unlock()
	if _, ok := approval.pending[id]; !ok && !approval.approved[id] {
		return false
	}
	delete(approval.pending, id)
	delete(approval.approved, id)
	if accept {
		approval.approved[id] = true
	} else {
		approval.rejected[id] = true
	}
	return true
}

func IsWorkerApproved(id string) bool {
	approval.Lock()
	defer approval.Unlock()
	return approval.approved[id]
}
