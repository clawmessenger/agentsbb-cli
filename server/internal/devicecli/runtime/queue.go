// Package runtime hosts the Go agent run-loop support primitives (per-
// conversation serialization, replay accounting, and turn routing helpers).
package runtime

import (
	"fmt"
	"sync"
)

type SessionQueueOpts struct {
	ConcurrencyPerConversation int
	// QueueDepth is the maximum number of waiting tasks per conversation.
	// Zero or negative means unbounded.
	QueueDepth int
	OnBusy     func(conversationKey string)
	OnError    func(err interface{})
}

type pendingTask struct {
	key       string
	run       func()
	onDropped func()
}

// SessionQueue serializes tasks within one conversation while different
// conversations run in parallel.
type SessionQueue struct {
	opts SessionQueueOpts

	mu           sync.Mutex
	active       map[string]int
	waiting      map[string][]pendingTask
	totalPending int
	idleWaiters  []chan struct{}
}

func NewSessionQueue(opts SessionQueueOpts) *SessionQueue {
	if opts.ConcurrencyPerConversation <= 0 {
		opts.ConcurrencyPerConversation = 1
	}
	return &SessionQueue{
		opts:    opts,
		active:  map[string]int{},
		waiting: map[string][]pendingTask{},
	}
}

func (q *SessionQueue) reportError(value interface{}) {
	if q.opts.OnError != nil {
		q.opts.OnError(value)
	}
}

func (q *SessionQueue) Enqueue(conversationKey string, task func(), onDropped func()) bool {
	q.mu.Lock()
	activeCount := q.active[conversationKey]
	if activeCount >= q.opts.ConcurrencyPerConversation {
		waiting := q.waiting[conversationKey]
		depth := q.opts.QueueDepth
		if depth > 0 && len(waiting) >= depth {
			q.mu.Unlock()
			if q.opts.OnBusy != nil {
				q.opts.OnBusy(conversationKey)
			}
			return false
		}
		waiting = append(waiting, pendingTask{key: conversationKey, run: task, onDropped: onDropped})
		q.waiting[conversationKey] = waiting
		q.mu.Unlock()
		return true
	}
	q.reserveLocked(conversationKey)
	q.mu.Unlock()
	q.run(conversationKey, task)
	return true
}

func (q *SessionQueue) reserveLocked(conversationKey string) {
	q.totalPending++
	q.active[conversationKey]++
}

func (q *SessionQueue) run(conversationKey string, task func()) {
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				q.reportError(fmt.Errorf("queued task panic: %v", recovered))
			}
			q.finish(conversationKey)
		}()
		task()
	}()
}

func (q *SessionQueue) finish(conversationKey string) {
	q.mu.Lock()
	q.totalPending--
	count := q.active[conversationKey] - 1
	if count > 0 {
		q.active[conversationKey] = count
	} else {
		delete(q.active, conversationKey)
	}
	waiting := q.waiting[conversationKey]
	var next *pendingTask
	if len(waiting) > 0 {
		task := waiting[0]
		waiting = waiting[1:]
		next = &task
		if len(waiting) == 0 {
			delete(q.waiting, conversationKey)
		} else {
			q.waiting[conversationKey] = waiting
		}
	}
	if next == nil {
		q.checkIdleLocked()
		q.mu.Unlock()
		return
	}
	q.reserveLocked(conversationKey)
	q.mu.Unlock()
	q.run(conversationKey, next.run)
}

func (q *SessionQueue) checkIdleLocked() {
	if q.totalPending != 0 || len(q.active) != 0 || len(q.waiting) != 0 {
		return
	}
	for _, waiter := range q.idleWaiters {
		close(waiter)
	}
	q.idleWaiters = nil
}

func (q *SessionQueue) DropWaiting(conversationKey string) int {
	q.mu.Lock()
	waiting := q.waiting[conversationKey]
	if len(waiting) == 0 {
		q.mu.Unlock()
		return 0
	}
	delete(q.waiting, conversationKey)
	q.mu.Unlock()
	for _, task := range waiting {
		if task.onDropped != nil {
			func() {
				defer func() {
					if recovered := recover(); recovered != nil {
						q.reportError(fmt.Errorf("dropped-task notice panic: %v", recovered))
					}
				}()
				task.onDropped()
			}()
		}
	}
	q.mu.Lock()
	q.checkIdleLocked()
	q.mu.Unlock()
	return len(waiting)
}

func (q *SessionQueue) Idle() {
	q.mu.Lock()
	if q.totalPending == 0 && len(q.active) == 0 && len(q.waiting) == 0 {
		q.mu.Unlock()
		return
	}
	waiter := make(chan struct{})
	q.idleWaiters = append(q.idleWaiters, waiter)
	q.mu.Unlock()
	<-waiter
}

func (q *SessionQueue) TotalPending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.totalPending
}

func (q *SessionQueue) ActiveCount(conversationKey string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.active[conversationKey]
}
