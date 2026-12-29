package hostile

import (
	"sync"
	"time"
)

// handover knows which events the relay behind was sent and has not answered with an OK yet.
type handover struct {
	mu       sync.Mutex
	open     map[string]int
	answered chan struct{}
}

func newHandover() *handover {
	return &handover{open: map[string]int{}, answered: make(chan struct{}, 1)}
}

func (h *handover) sent(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open[id]++
}

func (h *handover) ok(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[id]--; h.open[id] <= 0 {
		delete(h.open, id)
	}
	select {
	case h.answered <- struct{}{}:
	default:
	}
}

func (h *handover) done() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.open) == 0
}

// wait returns when every event is answered, when stop is closed, or after limit.
func (h *handover) wait(stop <-chan struct{}, limit time.Duration) (complete bool) {
	end := time.After(limit)
	for !h.done() {
		select {
		case <-h.answered:
		case <-stop:
			return h.done()
		case <-end:
			return h.done()
		}
	}
	return true
}
