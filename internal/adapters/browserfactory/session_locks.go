package browserfactory

import (
	"context"
	"sync"
)

// sessionLocks lets one task at a time use the account profile of a session
// key. Tasks of different keys, which are different people, do not wait for
// each other.
type sessionLocks struct {
	mu    sync.Mutex
	locks map[string]*sessionLock
}

type sessionLock struct {
	token chan struct{}
	users int
}

// acquire waits until key is free, ctx ends, or done closes, and returns the
// function that frees key again.
func (locks *sessionLocks) acquire(ctx context.Context, done <-chan struct{}, key string) (func(), error) {
	locks.mu.Lock()
	if locks.locks == nil {
		locks.locks = make(map[string]*sessionLock)
	}
	lock := locks.locks[key]
	if lock == nil {
		lock = &sessionLock{token: make(chan struct{}, 1)}
		lock.token <- struct{}{}
		locks.locks[key] = lock
	}
	lock.users++
	locks.mu.Unlock()
	forget := func() {
		locks.mu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(locks.locks, key)
		}
		locks.mu.Unlock()
	}
	select {
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	case <-done:
		forget()
		return nil, ErrClosed
	case <-lock.token:
	}
	return func() {
		lock.token <- struct{}{}
		forget()
	}, nil
}
