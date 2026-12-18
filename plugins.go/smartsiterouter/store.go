package main

import (
	"context"
	"strconv"
	"sync"
)

// KVBackend 抽象宿主 KV 存储，便于单测内存注入。
type KVBackend interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
}

// RouteStore 管理路由状态、元数据缓存与审计记录的并发安全读写。
type RouteStore struct {
	mu      sync.Mutex
	locks   map[string]*sync.Mutex
	backend KVBackend
}

func NewRouteStore(backend KVBackend) *RouteStore {
	return &RouteStore{
		locks:   map[string]*sync.Mutex{},
		backend: backend,
	}
}

func (s *RouteStore) SetBackend(b KVBackend) {
	s.mu.Lock()
	s.backend = b
	s.mu.Unlock()
}

func (s *RouteStore) getBackend() KVBackend {
	s.mu.Lock()
	b := s.backend
	s.mu.Unlock()
	return b
}

func (s *RouteStore) lockFor(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.locks[key]
	if !ok {
		m = &sync.Mutex{}
		s.locks[key] = m
	}
	return m
}

func (s *RouteStore) ReadRoutes(ctx context.Context) map[string]*RouteRecord {
	mu := s.lockFor(kvRoutes)
	mu.Lock()
	defer mu.Unlock()
	return s.readRoutesLocked(ctx)
}

func (s *RouteStore) readRoutesLocked(ctx context.Context) map[string]*RouteRecord {
	out := map[string]*RouteRecord{}
	b := s.getBackend()
	if b == nil {
		return out
	}
	found, err := b.KVGet(ctx, kvRoutes, &out)
	if err != nil || !found || out == nil {
		return map[string]*RouteRecord{}
	}
	return out
}

func (s *RouteStore) UpdateRoutes(ctx context.Context, fn func(m map[string]*RouteRecord) bool) error {
	mu := s.lockFor(kvRoutes)
	mu.Lock()
	defer mu.Unlock()
	m := s.readRoutesLocked(ctx)
	if !fn(m) {
		return nil
	}
	b := s.getBackend()
	if b == nil {
		return nil
	}
	return b.KVSet(ctx, kvRoutes, m)
}

func (s *RouteStore) GetRoute(ctx context.Context, subID int64) (*RouteRecord, bool) {
	m := s.ReadRoutes(ctx)
	rec, ok := m[strconv.FormatInt(subID, 10)]
	return rec, ok
}

func (s *RouteStore) ClearRoutes(ctx context.Context) error {
	mu := s.lockFor(kvRoutes)
	mu.Lock()
	defer mu.Unlock()
	b := s.getBackend()
	if b == nil {
		return nil
	}
	return b.KVSet(ctx, kvRoutes, map[string]*RouteRecord{})
}

func (s *RouteStore) ReadMetaCache(ctx context.Context) map[string]*MediaMeta {
	mu := s.lockFor(kvMeta)
	mu.Lock()
	defer mu.Unlock()
	out := map[string]*MediaMeta{}
	b := s.getBackend()
	if b == nil {
		return out
	}
	found, err := b.KVGet(ctx, kvMeta, &out)
	if err != nil || !found || out == nil {
		return map[string]*MediaMeta{}
	}
	return out
}

func (s *RouteStore) UpdateMetaCache(ctx context.Context, fn func(m map[string]*MediaMeta) bool) error {
	mu := s.lockFor(kvMeta)
	mu.Lock()
	defer mu.Unlock()
	out := map[string]*MediaMeta{}
	b := s.getBackend()
	if b != nil {
		found, err := b.KVGet(ctx, kvMeta, &out)
		if err != nil || !found || out == nil {
			out = map[string]*MediaMeta{}
		}
	}
	if !fn(out) {
		return nil
	}
	if b == nil {
		return nil
	}
	return b.KVSet(ctx, kvMeta, out)
}

func (s *RouteStore) ReadAudit(ctx context.Context) []AuditEntry {
	mu := s.lockFor(kvAudit)
	mu.Lock()
	defer mu.Unlock()
	var out []AuditEntry
	b := s.getBackend()
	if b == nil {
		return out
	}
	found, err := b.KVGet(ctx, kvAudit, &out)
	if err != nil || !found || out == nil {
		return nil
	}
	return out
}

func (s *RouteStore) AppendAudit(ctx context.Context, entry AuditEntry) {
	mu := s.lockFor(kvAudit)
	mu.Lock()
	defer mu.Unlock()
	var list []AuditEntry
	b := s.getBackend()
	if b != nil {
		_, _ = b.KVGet(ctx, kvAudit, &list)
	}
	list = append([]AuditEntry{entry}, list...)
	if len(list) > maxAuditRecords {
		list = list[:maxAuditRecords]
	}
	if b != nil {
		_ = b.KVSet(ctx, kvAudit, list)
	}
}

func (s *RouteStore) ClearAudit(ctx context.Context) error {
	mu := s.lockFor(kvAudit)
	mu.Lock()
	defer mu.Unlock()
	b := s.getBackend()
	if b == nil {
		return nil
	}
	return b.KVSet(ctx, kvAudit, []AuditEntry{})
}
