package runtime

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSessionQueueSerializesSameConversation(t *testing.T) {
	q := NewSessionQueue(SessionQueueOpts{ConcurrencyPerConversation: 1})
	var mu sync.Mutex
	var order []int
	appendOrder := func(v int) {
		mu.Lock()
		order = append(order, v)
		mu.Unlock()
	}
	q.Enqueue("conv-1", func() {
		appendOrder(1)
		time.Sleep(30 * time.Millisecond)
		appendOrder(-1)
	}, nil)
	q.Enqueue("conv-1", func() {
		appendOrder(2)
		time.Sleep(5 * time.Millisecond)
		appendOrder(-2)
	}, nil)
	q.Idle()
	mu.Lock()
	if len(order) != 4 || order[0] != 1 || order[1] != -1 || order[2] != 2 || order[3] != -2 {
		mu.Unlock()
		t.Fatalf("order = %v", order)
	}
	mu.Unlock()
}

func TestSessionQueueRunsDifferentConversationsInParallel(t *testing.T) {
	q := NewSessionQueue(SessionQueueOpts{ConcurrencyPerConversation: 1})
	var started sync.WaitGroup
	started.Add(2)
	release := make(chan struct{})
	for _, key := range []string{"conv-a", "conv-b"} {
		q.Enqueue(key, func() {
			started.Done()
			<-release
		}, nil)
	}
	done := make(chan struct{})
	go func() { started.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("different conversations did not start in parallel")
	}
	close(release)
	q.Idle()
}

func TestSessionQueueBusyDepth(t *testing.T) {
	var busyCalls atomic.Int32
	q := NewSessionQueue(SessionQueueOpts{
		ConcurrencyPerConversation: 1,
		QueueDepth:                 1,
		OnBusy: func(key string) {
			if key != "conv-1" {
				t.Errorf("busy key = %q", key)
			}
			busyCalls.Add(1)
		},
	})
	release := make(chan struct{})
	if !q.Enqueue("conv-1", func() { <-release }, nil) {
		t.Fatal("first task should start")
	}
	if !q.Enqueue("conv-1", func() {}, nil) {
		t.Fatal("second task should queue at depth 1")
	}
	if q.Enqueue("conv-1", func() {}, nil) {
		t.Fatal("third task should be busy-dropped")
	}
	if busyCalls.Load() != 1 {
		t.Fatalf("onBusy calls = %d", busyCalls.Load())
	}
	close(release)
	q.Idle()
}

func TestSessionQueueRecoversPanicAndContinues(t *testing.T) {
	var errs atomic.Int32
	var recovered atomic.Bool
	q := NewSessionQueue(SessionQueueOpts{
		ConcurrencyPerConversation: 1,
		OnError:                    func(interface{}) { errs.Add(1) },
	})
	q.Enqueue("conv-1", func() { panic("sync boom") }, nil)
	q.Enqueue("conv-1", func() { recovered.Store(true) }, nil)
	q.Idle()
	if !recovered.Load() {
		t.Fatal("queue did not drain after panic")
	}
	if errs.Load() == 0 {
		t.Fatal("panic was not reported")
	}
}

func TestSessionQueueDropWaiting(t *testing.T) {
	q := NewSessionQueue(SessionQueueOpts{ConcurrencyPerConversation: 1, QueueDepth: 2})
	release := make(chan struct{})
	var ran atomic.Int32
	q.Enqueue("conv-1", func() {
		ran.Add(1)
		<-release
	}, nil)
	var dropped atomic.Int32
	q.Enqueue("conv-1", func() { ran.Add(1) }, func() { dropped.Add(1) })
	q.Enqueue("conv-1", func() { ran.Add(1) }, func() { dropped.Add(1) })
	if got := q.DropWaiting("conv-1"); got != 2 {
		t.Fatalf("dropWaiting = %d, want 2", got)
	}
	if dropped.Load() != 2 {
		t.Fatalf("onDropped calls = %d", dropped.Load())
	}
	close(release)
	q.Idle()
	if ran.Load() != 1 {
		t.Fatalf("ran = %d, want only active task", ran.Load())
	}
	if q.DropWaiting("conv-1") != 0 {
		t.Fatal("empty dropWaiting should return 0")
	}
	var after atomic.Bool
	q.Enqueue("conv-1", func() { after.Store(true) }, nil)
	q.Idle()
	if !after.Load() {
		t.Fatal("queue should accept work after idle")
	}
}

func TestSessionQueueConcurrentEnqueueRespectsLimit(t *testing.T) {
	q := NewSessionQueue(SessionQueueOpts{ConcurrencyPerConversation: 1})
	var active atomic.Int32
	var maxActive atomic.Int32
	var total atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.Enqueue("conv-1", func() {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
				total.Add(1)
				active.Add(-1)
			}, nil)
		}()
	}
	wg.Wait()
	q.Idle()
	if maxActive.Load() != 1 {
		t.Fatalf("maxActive = %d, want 1", maxActive.Load())
	}
	if total.Load() != 12 {
		t.Fatalf("executed = %d, want 12", total.Load())
	}
}
