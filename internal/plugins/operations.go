package plugins

import (
	"context"
	"slices"
)

type operation struct {
	cancel context.CancelFunc
	done   chan struct{}
	page   bool
}

// The caller holds mu through package resolution and registration.
func (r *Registry) trackOperation(ctx context.Context, id string, page bool) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	call := &operation{cancel: cancel, done: make(chan struct{}), page: page}
	if r.operations == nil {
		r.operations = map[string][]*operation{}
	}
	r.operations[id] = append(r.operations[id], call)
	return ctx, func() {
		cancel()
		close(call.done)
		r.mu.Lock()
		defer r.mu.Unlock()
		calls := slices.DeleteFunc(r.operations[id], func(other *operation) bool { return other == call })
		if len(calls) == 0 {
			delete(r.operations, id)
		} else {
			r.operations[id] = calls
		}
	}
}

// The caller holds mu so a new operation cannot begin during a version change.
func (r *Registry) cancelOperations(id string) {
	for _, call := range r.operations[id] {
		call.cancel()
	}
	for _, call := range r.operations[id] {
		<-call.done
	}
	delete(r.operations, id)
}
