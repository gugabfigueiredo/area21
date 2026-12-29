package hostile

import (
	"slices"
	"sync"
	"time"
)

type postponed struct {
	due  time.Time
	send func()
	lose func()
}

// queue sends what was postponed when it is due, one at a time, and what is due at the same time in the order it came.
type queue struct {
	mu    sync.Mutex
	items []postponed
	wake  chan struct{}
}

func newQueue() *queue { return &queue{wake: make(chan struct{}, 1)} }

func (q *queue) add(item postponed) {
	q.mu.Lock()
	at, _ := slices.BinarySearchFunc(q.items, item, func(have, added postponed) int {
		if have.due.After(added.due) {
			return 1
		}
		return -1
	})
	q.items = slices.Insert(q.items, at, item)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *queue) next() (item postponed, wait time.Duration, any bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return postponed{}, 0, false
	}
	if wait = time.Until(q.items[0].due); wait > 0 {
		return postponed{}, wait, true
	}
	item = q.items[0]
	q.items = q.items[1:]
	return item, 0, true
}

// run ends when stop is closed, losing what is left, or when last is closed and nothing is left.
func (q *queue) run(stop, last <-chan struct{}) {
	defer q.loseAll()
	for {
		item, wait, any := q.next()
		if item.send != nil {
			item.send()
			continue
		}
		var due <-chan time.Time
		ending := last
		if any {
			due, ending = time.After(wait), nil
		}
		select {
		case <-stop:
			return
		case <-ending:
			return
		case <-due:
		case <-q.wake:
		}
	}
}

func (q *queue) loseAll() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.items {
		item.lose()
	}
	q.items = nil
}
