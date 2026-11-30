package auth

import (
	"container/list"
	"sync"
	"time"
)

// CredentialCache maintains bounded positive results with a non-sliding deadline.
type CredentialCache[T any] struct {
	mu       sync.Mutex
	entries  map[string]*list.Element
	order    list.List
	capacity int
}

type credentialEntry[T any] struct {
	key      string
	value    T
	deadline time.Time
}

func NewCredentialCache[T any]() *CredentialCache[T] {
	return &CredentialCache[T]{entries: make(map[string]*list.Element), capacity: 4096}
}

const CredentialFreshness = 5 * time.Second

func (c *CredentialCache[T]) Get(key string, now time.Time) (T, bool) {
	var zero T
	if c == nil {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return zero, false
	}
	entry := element.Value.(credentialEntry[T])
	if !now.Before(entry.deadline) {
		c.remove(element)
		return zero, false
	}
	c.order.MoveToFront(element)
	return entry.value, true
}

func (c *CredentialCache[T]) Store(key string, value T, checkedAt time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline := checkedAt.Add(CredentialFreshness)
	if !time.Now().Before(deadline) {
		return
	}
	if existing := c.entries[key]; existing != nil {
		if existing.Value.(credentialEntry[T]).deadline.After(deadline) {
			return
		}
		c.remove(existing)
	}
	if len(c.entries) == c.capacity {
		c.remove(c.order.Back())
	}
	c.entries[key] = c.order.PushFront(credentialEntry[T]{key: key, value: value, deadline: deadline})
}

func (c *CredentialCache[T]) remove(element *list.Element) {
	delete(c.entries, element.Value.(credentialEntry[T]).key)
	c.order.Remove(element)
}
