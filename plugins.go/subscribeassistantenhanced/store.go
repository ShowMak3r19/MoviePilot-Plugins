package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// KVBackend abstracts host KV storage so unit tests can run purely in-memory.
type KVBackend interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
}

// TaskStore manages per-key mutex protected access to all 9 upstream KV buckets + audit history.
type TaskStore struct {
	metaMu  sync.Mutex
	keyLock map[string]*sync.Mutex
	backend KVBackend
}

func NewTaskStore(backend KVBackend) *TaskStore {
	return &TaskStore{
		keyLock: map[string]*sync.Mutex{},
		backend: backend,
	}
}

func (s *TaskStore) SetBackend(b KVBackend) {
	s.metaMu.Lock()
	s.backend = b
	s.metaMu.Unlock()
}

func (s *TaskStore) lockFor(key string) *sync.Mutex {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	m, ok := s.keyLock[key]
	if !ok {
		m = &sync.Mutex{}
		s.keyLock[key] = m
	}
	return m
}

func (s *TaskStore) getBackend() KVBackend {
	s.metaMu.Lock()
	b := s.backend
	s.metaMu.Unlock()
	return b
}

func readBucket[T any](ctx context.Context, s *TaskStore, key string) map[string]T {
	mu := s.lockFor(key)
	mu.Lock()
	defer mu.Unlock()
	return readBucketLocked[T](ctx, s, key)
}

func readBucketLocked[T any](ctx context.Context, s *TaskStore, key string) map[string]T {
	out := map[string]T{}
	b := s.getBackend()
	if b == nil {
		return out
	}
	found, err := b.KVGet(ctx, key, &out)
	if err != nil || !found || out == nil {
		return map[string]T{}
	}
	return out
}

func updateBucket[T any](ctx context.Context, s *TaskStore, key string, fn func(m map[string]T) bool) error {
	mu := s.lockFor(key)
	mu.Lock()
	defer mu.Unlock()
	m := readBucketLocked[T](ctx, s, key)
	if !fn(m) {
		return nil
	}
	b := s.getBackend()
	if b == nil {
		return nil
	}
	return b.KVSet(ctx, key, m)
}

// ---- Typed helpers for the 9 domain KV buckets ----

func (s *TaskStore) ReadSubscribes(ctx context.Context) map[string]SubscribeTask {
	return readBucket[SubscribeTask](ctx, s, kvSubscribes)
}

func (s *TaskStore) GetSubscribeTask(ctx context.Context, subID int64) (SubscribeTask, bool) {
	m := s.ReadSubscribes(ctx)
	t, ok := m[strconv.FormatInt(subID, 10)]
	return t, ok
}

func (s *TaskStore) UpdateSubscribes(ctx context.Context, fn func(m map[string]SubscribeTask) bool) error {
	return updateBucket[SubscribeTask](ctx, s, kvSubscribes, fn)
}

func (s *TaskStore) ReadTorrents(ctx context.Context) map[string]TorrentTask {
	return readBucket[TorrentTask](ctx, s, kvTorrents)
}

func (s *TaskStore) UpdateTorrents(ctx context.Context, fn func(m map[string]TorrentTask) bool) error {
	return updateBucket[TorrentTask](ctx, s, kvTorrents, fn)
}

func (s *TaskStore) ReadDeletes(ctx context.Context) map[string]DeleteRecord {
	return readBucket[DeleteRecord](ctx, s, kvDeletes)
}

func (s *TaskStore) UpdateDeletes(ctx context.Context, fn func(m map[string]DeleteRecord) bool) error {
	return updateBucket[DeleteRecord](ctx, s, kvDeletes, fn)
}

func (s *TaskStore) ReadVolatility(ctx context.Context) map[string]VolatilityEntry {
	return readBucket[VolatilityEntry](ctx, s, kvVolatility)
}

func (s *TaskStore) UpdateVolatility(ctx context.Context, fn func(m map[string]VolatilityEntry) bool) error {
	return updateBucket[VolatilityEntry](ctx, s, kvVolatility, fn)
}

func (s *TaskStore) ReadBlocks(ctx context.Context) map[string]ObservationRecord {
	return readBucket[ObservationRecord](ctx, s, kvBlocks)
}

func (s *TaskStore) UpdateBlocks(ctx context.Context, fn func(m map[string]ObservationRecord) bool) error {
	return updateBucket[ObservationRecord](ctx, s, kvBlocks, fn)
}

func (s *TaskStore) ReadReleases(ctx context.Context) map[string]ReleaseTokenRecord {
	return readBucket[ReleaseTokenRecord](ctx, s, kvReleases)
}

func (s *TaskStore) UpdateReleases(ctx context.Context, fn func(m map[string]ReleaseTokenRecord) bool) error {
	return updateBucket[ReleaseTokenRecord](ctx, s, kvReleases, fn)
}

func (s *TaskStore) ReadSiteEvidence(ctx context.Context) map[string]SiteEvidenceRow {
	return readBucket[SiteEvidenceRow](ctx, s, kvSiteEvidence)
}

func (s *TaskStore) UpdateSiteEvidence(ctx context.Context, fn func(m map[string]SiteEvidenceRow) bool) error {
	return updateBucket[SiteEvidenceRow](ctx, s, kvSiteEvidence, fn)
}

func (s *TaskStore) ReadCleanupHistories(ctx context.Context) map[string]CleanupSnapshot {
	return readBucket[CleanupSnapshot](ctx, s, kvCleanupHistory)
}

func (s *TaskStore) UpdateCleanupHistories(ctx context.Context, fn func(m map[string]CleanupSnapshot) bool) error {
	return updateBucket[CleanupSnapshot](ctx, s, kvCleanupHistory, fn)
}

type snapshotsEnvelope struct {
	List []CompletionSnapshot `json:"list"`
}

func (s *TaskStore) ReadSnapshots(ctx context.Context) []CompletionSnapshot {
	mu := s.lockFor(kvSnapshots)
	mu.Lock()
	defer mu.Unlock()
	b := s.getBackend()
	if b == nil {
		return nil
	}
	var env snapshotsEnvelope
	if found, err := b.KVGet(ctx, kvSnapshots, &env); err == nil && found {
		return env.List
	}
	return nil
}

func (s *TaskStore) UpdateSnapshots(ctx context.Context, fn func(list []CompletionSnapshot) ([]CompletionSnapshot, bool)) error {
	mu := s.lockFor(kvSnapshots)
	mu.Lock()
	defer mu.Unlock()
	b := s.getBackend()
	if b == nil {
		return nil
	}
	var env snapshotsEnvelope
	_, _ = b.KVGet(ctx, kvSnapshots, &env)
	next, changed := fn(env.List)
	if !changed {
		return nil
	}
	if next == nil {
		next = []CompletionSnapshot{}
	}
	return b.KVSet(ctx, kvSnapshots, snapshotsEnvelope{List: next})
}

func (s *TaskStore) ReadAuditHistory(ctx context.Context) []AuditHistoryItem {
	mu := s.lockFor(kvAuditHistory)
	mu.Lock()
	defer mu.Unlock()
	b := s.getBackend()
	if b == nil {
		return nil
	}
	var list []AuditHistoryItem
	if found, err := b.KVGet(ctx, kvAuditHistory, &list); err == nil && found {
		return list
	}
	return nil
}

func (s *TaskStore) AppendAuditHistory(ctx context.Context, item AuditHistoryItem) {
	mu := s.lockFor(kvAuditHistory)
	mu.Lock()
	defer mu.Unlock()
	b := s.getBackend()
	if b == nil {
		return
	}
	var list []AuditHistoryItem
	_, _ = b.KVGet(ctx, kvAuditHistory, &list)
	list = append([]AuditHistoryItem{item}, list...)
	if len(list) > maxHistoryItems {
		list = list[:maxHistoryItems]
	}
	_ = b.KVSet(ctx, kvAuditHistory, list)
}

func (s *TaskStore) ClearAuditHistory(ctx context.Context) {
	mu := s.lockFor(kvAuditHistory)
	mu.Lock()
	defer mu.Unlock()
	if b := s.getBackend(); b != nil {
		_ = b.KVSet(ctx, kvAuditHistory, []AuditHistoryItem{})
	}
}

// ClearTasks mirrors TaskDataManager.clear_tasks(sid): fixed lock order across buckets.
func (s *TaskStore) ClearTasks(ctx context.Context, subID int64) {
	sid := strconv.FormatInt(subID, 10)
	_ = s.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		changed := false
		for h, t := range m {
			if t.SubscribeID == subID {
				delete(m, h)
				changed = true
			}
		}
		return changed
	})
	_ = s.UpdateVolatility(ctx, func(m map[string]VolatilityEntry) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
}

// ClearTasksForPause mirrors TaskDataManager.clear_tasks_for_pause(sid),
// retaining only pause record and resume guard fields on subscribes[sid].
func (s *TaskStore) ClearTasksForPause(ctx context.Context, subID int64) {
	sid := strconv.FormatInt(subID, 10)
	_ = s.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		cur, ok := m[sid]
		if !ok {
			return false
		}
		kept := SubscribeTask{
			PauseReason:                  cur.PauseReason,
			PauseSince:                   cur.PauseSince,
			PauseDetail:                  cur.PauseDetail,
			PausedProbeResumeGuardReason: cur.PausedProbeResumeGuardReason,
			PausedProbeResumeGuardUntil:  cur.PausedProbeResumeGuardUntil,
			Name:                         cur.Name,
			Season:                       cur.Season,
		}
		if kept.PauseReason == "" && kept.PausedProbeResumeGuardReason == "" {
			delete(m, sid)
		} else {
			m[sid] = kept
		}
		return true
	})
	_ = s.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		changed := false
		for h, t := range m {
			if t.SubscribeID == subID {
				delete(m, h)
				changed = true
			}
		}
		return changed
	})
	_ = s.UpdateVolatility(ctx, func(m map[string]VolatilityEntry) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
	_ = s.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
}

// CleanTorrentTask removes a single torrent hash from torrents and subscribes[*].torrent_task_hashes.
func (s *TaskStore) CleanTorrentTask(ctx context.Context, hash string) {
	norm := strings.ToLower(strings.TrimSpace(hash))
	if norm == "" {
		return
	}
	_ = s.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		changed := false
		for k := range m {
			if strings.EqualFold(k, norm) {
				delete(m, k)
				changed = true
			}
		}
		return changed
	})
	_ = s.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		changed := false
		for sid, task := range m {
			if len(task.TorrentTaskHashes) == 0 {
				continue
			}
			kept := make([]string, 0, len(task.TorrentTaskHashes))
			for _, h := range task.TorrentTaskHashes {
				if !strings.EqualFold(h, norm) {
					kept = append(kept, h)
				} else {
					changed = true
				}
			}
			if len(kept) != len(task.TorrentTaskHashes) {
				task.TorrentTaskHashes = kept
				m[sid] = task
			}
		}
		return changed
	})
}

// ResetAllDomainBuckets wipes all 9 upstream KV buckets cleanly.
func (s *TaskStore) ResetAllDomainBuckets(ctx context.Context) {
	b := s.getBackend()
	if b == nil {
		return
	}
	for _, key := range allDomainKVBuckets {
		mu := s.lockFor(key)
		mu.Lock()
		if key == kvSnapshots {
			_ = b.KVSet(ctx, key, snapshotsEnvelope{List: []CompletionSnapshot{}})
		} else {
			_ = b.KVSet(ctx, key, map[string]any{})
		}
		mu.Unlock()
	}
}

// MemoryKV is an in-memory KVBackend for unit tests.
type MemoryKV struct {
	mu   sync.Mutex
	data map[string][]byte
}

func NewMemoryKV() *MemoryKV {
	return &MemoryKV{data: map[string][]byte{}}
}

func (m *MemoryKV) KVGet(_ context.Context, key string, dst any) (bool, error) {
	m.mu.Lock()
	raw, ok := m.data[key]
	m.mu.Unlock()
	if !ok || len(raw) == 0 {
		return false, nil
	}
	if dst != nil {
		return true, json.Unmarshal(raw, dst)
	}
	return true, nil
}

func (m *MemoryKV) KVSet(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = raw
	m.mu.Unlock()
	return nil
}

var _ KVBackend = (*pluginsdk.HostClient)(nil)
