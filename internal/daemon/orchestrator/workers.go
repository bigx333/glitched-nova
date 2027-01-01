package orchestrator

import "sync"

// workers counts the work that the end of the engine waits for. Unlike a
// sync.WaitGroup, it takes new work while someone waits, such as that of a
// request that came in just before the end.
type workers struct {
	mu   sync.Mutex
	n    int
	idle chan struct{} // Closes when n is zero again.
}

func (w *workers) Add(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n == 0 && n > 0 {
		w.idle = make(chan struct{})
	}
	w.n += n
	if w.n < 0 {
		panic("orchestrator: more work ended than began")
	}
	if w.n == 0 && n < 0 {
		close(w.idle)
	}
}

func (w *workers) Done() { w.Add(-1) }

func (w *workers) Go(fn func()) {
	w.Add(1)
	go func() {
		defer w.Done()
		fn()
	}()
}

// Wait returns once no work was left for a moment.
func (w *workers) Wait() {
	w.mu.Lock()
	n, idle := w.n, w.idle
	w.mu.Unlock()
	if n > 0 {
		<-idle
	}
}
