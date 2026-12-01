package sources

import (
	"context"
	"sync"
)

type backgroundTasks struct {
	mu sync.Mutex
	wg sync.WaitGroup
}

func (tasks *backgroundTasks) start(ctx context.Context, run func()) bool {
	tasks.mu.Lock()
	defer tasks.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	tasks.wg.Go(run)
	return true
}

func (tasks *backgroundTasks) wait() {
	// The lifetime is already canceled. Synchronize with any start that
	// passed the cancellation check before waiting.
	tasks.mu.Lock()
	tasks.mu.Unlock()
	tasks.wg.Wait()
}
