package api

import (
	"context"
	"sync"
)

// keyedMutex is a set of mutexes keyed by string, created on demand. An entry
// lives only while someone holds or waits for its key.
type keyedMutex struct {
	mu      sync.Mutex
	entries map[string]*keyedEntry
}

type keyedEntry struct {
	held chan struct{} // capacity 1: a value in it means the key is held
	refs int           // holder + waiters
}

func newKeyedMutex() *keyedMutex {
	return &keyedMutex{entries: map[string]*keyedEntry{}}
}

// lock blocks until key is free or ctx ends. On success it returns the unlock
// function (safe to call more than once); on ctx end, ctx.Err().
func (k *keyedMutex) lock(ctx context.Context, key string) (unlock func(), err error) {
	k.mu.Lock()
	e := k.entries[key]
	if e == nil {
		e = &keyedEntry{held: make(chan struct{}, 1)}
		k.entries[key] = e
	}
	e.refs++
	k.mu.Unlock()

	// Checked first: with both select cases ready the choice is random.
	if err := ctx.Err(); err != nil {
		k.release(key, e)
		return nil, err
	}
	select {
	case e.held <- struct{}{}:
	case <-ctx.Done():
		k.release(key, e)
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-e.held
			k.release(key, e)
		})
	}, nil
}

// release drops one reference to e and removes it when nobody holds or waits.
func (k *keyedMutex) release(key string, e *keyedEntry) {
	k.mu.Lock()
	defer k.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(k.entries, key)
	}
}
