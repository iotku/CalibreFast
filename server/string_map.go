package main

import "sync"

// stringMap is a map from a string (a book's uuid) to V that is safe for
// concurrent use: a plain map behind a RWMutex.
//
// It stands in for sync.Map where an entry is kept for every book in the
// library (uuidPathIndex, modTimeCache, bookPages). sync.Map boxes each
// value in an interface and keeps a trie node per entry: at 68k books its
// three per-book maps held ~24 MB, where plain maps hold a few. Reads are
// a read lock and a map lookup, as quick as sync.Map's for this use (one
// lookup per request, far from the hot loop of anything).
type stringMap[V any] struct {
	mu sync.RWMutex
	m  map[string]V
}

func (s *stringMap[V]) Load(k string) (v V, ok bool) {
	s.mu.RLock()
	v, ok = s.m[k]
	s.mu.RUnlock()
	return v, ok
}

func (s *stringMap[V]) Store(k string, v V) {
	s.mu.Lock()
	if s.m == nil {
		s.m = map[string]V{}
	}
	s.m[k] = v
	s.mu.Unlock()
}

func (s *stringMap[V]) Delete(k string) {
	s.mu.Lock()
	delete(s.m, k)
	s.mu.Unlock()
}

func (s *stringMap[V]) LoadAndDelete(k string) (v V, ok bool) {
	s.mu.Lock()
	v, ok = s.m[k]
	delete(s.m, k)
	s.mu.Unlock()
	return v, ok
}

// Clear drops every entry and the map's buckets with them (clear() would
// keep a full library's worth of buckets allocated).
func (s *stringMap[V]) Clear() {
	s.mu.Lock()
	s.m = nil
	s.mu.Unlock()
}
