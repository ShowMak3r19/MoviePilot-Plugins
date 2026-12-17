package main

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	probeMaxCandidates  = 10
	resumeGuardHours    = 48
	pendingGraceSeconds = 600 // 10 minutes
)

var pendingSourcePriority = []string{
	PendingSourceJudge,
	PendingSourceGuard,
	PendingSourceDownload,
}

// ==================== 1. PendingStateCoordinator (pending/state.py + MP-Go Lock Adaptation) ====================

func normalizePendingSources(task SubscribeTask) map[string]PendingSourceEntry {
	out := map[string]PendingSourceEntry{}
	if len(task.PendingSources) > 0 {
		for k, v := range task.PendingSources {
			out[k] = v
		}
		return out
	}
	if task.State == "P" && strings.TrimSpace(task.Source) != "" {
		out[task.Source] = PendingSourceEntry{
			Reason:    task.Reason,
			Since:     task.Since,
			UpdatedAt: task.Since,
		}
	}
	return out
}

func pickPrimaryPendingSource(sources map[string]PendingSourceEntry) (string, PendingSourceEntry) {
	for _, s := range pendingSourcePriority {
		if e, ok := sources[s]; ok {
			return s, e
		}
	}
	var keys []string
	for k := range sources {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		return keys[0], sources[keys[0]]
	}
	return "", PendingSourceEntry{}
}

func (p *Plugin) hasActivePendingSources(ctx context.Context, subID int64) bool {
	task, ok := p.store.GetSubscribeTask(ctx, subID)
	if !ok {
		return false
	}
	return len(normalizePendingSources(task)) > 0
}

func (p *Plugin) activePendingSources(ctx context.Context, subID int64) map[string]PendingSourceEntry {
	task, ok := p.store.GetSubscribeTask(ctx, subID)
	if !ok {
		return map[string]PendingSourceEntry{}
	}
	return normalizePendingSources(task)
}

// applyMPGoPendingProtection keeps MP-Go DB state alive (N stays N, R/P -> R) while locking total_episode + [待定] note.
func (p *Plugin) applyMPGoPendingProtection(ctx context.Context, cfg Config, sub *SubscribeRecord, tmdbEps int) (lockedTotal int, dbChanged bool, err error) {
	if sub == nil || sub.ID <= 0 {
		return 0, false, nil
	}
	patch := map[string]any{}
	curState := strings.ToUpper(strings.TrimSpace(sub.State))
	if curState == "P" {
		// MP-Go skips state="P" in RSS/search; convert to R while protecting via locked total_episode.
		patch["state"] = "R"
		dbChanged = true
	}
	if isTVSub(sub) && !isFullBestVersionSub(sub) && cfg.PendingLockEpisodes > 0 {
		targetTotal := computeLockedTotal(cfg.PendingLockEpisodes, sub.TotalEpisode, tmdbEps, sub.StartEpisode)
		lockedTotal = targetTotal
		if targetTotal > 0 && sub.TotalEpisode != targetTotal {
			patch["total_episode"] = targetTotal
			dbChanged = true
		}
		if !isManualTotalEpisode(sub) {
			patch["manual_total_episode"] = true
			dbChanged = true
		}
	}
	if cfg.MarkUserNote {
		desired := addPendingNoteTag(sub.UserNote)
		if desired != sub.UserNote {
			patch["user_note"] = desired
			dbChanged = true
		}
	}
	if !dbChanged {
		return lockedTotal, false, nil
	}
	if err := p.api.UpdateSubscribe(ctx, sub.ID, patch); err != nil {
		return lockedTotal, false, err
	}
	// Reflect updates in memory copy
	if st, ok := patch["state"].(string); ok {
		sub.State = st
	}
	if tot, ok := patch["total_episode"].(int); ok {
		sub.TotalEpisode = tot
	}
	if un, ok := patch["user_note"].(string); ok {
		sub.UserNote = un
	}
	if sub.Note == nil {
		sub.Note = map[string]any{}
	}
	if _, ok := patch["manual_total_episode"]; ok {
		sub.Note["manual_total_episode"] = true
	}
	return lockedTotal, true, nil
}

// releaseMPGoPendingProtection restores real episode total, clears manual_total_episode & [待定], and recomputes progress.
func (p *Plugin) releaseMPGoPendingProtection(ctx context.Context, cfg Config, sub *SubscribeRecord, restoreTotal int, task *SubscribeTask) (bool, error) {
	if sub == nil || sub.ID <= 0 {
		return false, nil
	}
	patch := map[string]any{}
	changed := false
	if strings.EqualFold(strings.TrimSpace(sub.State), "P") {
		patch["state"] = "R"
		changed = true
	}
	if isTVSub(sub) && !isFullBestVersionSub(sub) {
		target := restoreTotal
		if target <= 0 && task != nil && task.TMDBEpisodes > 0 {
			target = task.TMDBEpisodes
		}
		if target <= 0 && task != nil && task.OrigTotalEpisode > 0 && task.OrigTotalEpisode != cfg.PendingLockEpisodes {
			target = task.OrigTotalEpisode
		}
		if target > 0 && sub.StartEpisode > 0 && target < sub.StartEpisode {
			target = sub.StartEpisode
		}
		wasLocked := (task != nil && task.LockedTotal > 0 && sub.TotalEpisode == task.LockedTotal) ||
			(isManualTotalEpisode(sub) && cfg.PendingLockEpisodes > 0 && sub.TotalEpisode == cfg.PendingLockEpisodes)
		if target > 0 && (wasLocked || sub.TotalEpisode != target) {
			patch["total_episode"] = target
			changed = true
		}
		if isManualTotalEpisode(sub) && (wasLocked || hasPendingNoteTag(sub.UserNote) || (task != nil && task.LockedTotal > 0)) {
			patch["manual_total_episode"] = false
			changed = true
		}
	}
	if cleaned := removePendingNoteTag(sub.UserNote); cleaned != sub.UserNote {
		patch["user_note"] = cleaned
		changed = true
	}
	if !changed {
		return false, nil
	}
	if err := p.api.UpdateSubscribe(ctx, sub.ID, patch); err != nil {
		return false, err
	}
	if st, ok := patch["state"].(string); ok {
		sub.State = st
	}
	if tot, ok := patch["total_episode"].(int); ok {
		sub.TotalEpisode = tot
	}
	if un, ok := patch["user_note"].(string); ok {
		sub.UserNote = un
	}
	if _, ok := patch["manual_total_episode"]; ok && sub.Note != nil {
		sub.Note["manual_total_episode"] = false
	}
	_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
	return true, nil
}

// markPendingActive marks a pending source active in KV and applies MP-Go pending lock protection.
// Returns true if subscription newly entered pending state.
func (p *Plugin) markPendingActive(ctx context.Context, cfg Config, sub *SubscribeRecord, source, reason string, tmdbEps int, airDate string, unindexed bool) (bool, error) {
	if sub == nil || sub.ID <= 0 {
		return false, nil
	}
	sid := strconv.FormatInt(sub.ID, 10)
	nowSec := float64(p.now().Unix())
	wasPending := false
	var origTotal int

	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		task := m[sid]
		sources := normalizePendingSources(task)
		wasPending = task.State == "P" && len(sources) > 0
		since := nowSec
		if cur, ok := sources[source]; ok && cur.Since > 0 {
			since = cur.Since
		}
		sources[source] = PendingSourceEntry{
			Reason:    reason,
			Since:     since,
			UpdatedAt: nowSec,
		}
		primary, pEntry := pickPrimaryPendingSource(sources)
		task.PendingSources = sources
		task.State = "P"
		task.Source = primary
		task.Reason = pEntry.Reason
		task.Since = pEntry.Since
		task.Name = sub.Name
		task.Season = subscribeSeasonInt(sub)
		if tmdbEps > 0 {
			task.TMDBEpisodes = tmdbEps
			task.TMDBKnown = true
		}
		if airDate != "" {
			task.AirDate = airDate
		}
		task.UnindexedPending = unindexed
		if task.OrigTotalEpisode <= 0 {
			if tmdbEps > 0 {
				task.OrigTotalEpisode = tmdbEps
			} else if sub.TotalEpisode > 0 && sub.TotalEpisode != cfg.PendingLockEpisodes {
				task.OrigTotalEpisode = sub.TotalEpisode
			}
		}
		origTotal = task.OrigTotalEpisode
		m[sid] = task
		return true
	})

	lockedTotal, dbChanged, err := p.applyMPGoPendingProtection(ctx, cfg, sub, tmdbEps)
	if err != nil {
		return false, err
	}
	if lockedTotal > 0 {
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			task := m[sid]
			if task.LockedTotal == lockedTotal && task.OrigTotalEpisode == origTotal {
				return false
			}
			task.LockedTotal = lockedTotal
			m[sid] = task
			return true
		})
	}
	return !wasPending || dbChanged, nil
}

// clearPendingActive clears a single pending source. Restores MP-Go real episode total only when last source clears.
func (p *Plugin) clearPendingActive(ctx context.Context, cfg Config, sub *SubscribeRecord, source, reason string, restoreTotal int) (restored bool, err error) {
	if sub == nil || sub.ID <= 0 {
		return false, nil
	}
	sid := strconv.FormatInt(sub.ID, 10)
	nowSec := float64(p.now().Unix())
	var remaining int
	var wasPending bool
	var taskCopy SubscribeTask

	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		task, ok := m[sid]
		if !ok {
			return false
		}
		sources := normalizePendingSources(task)
		wasPending = task.State == "P" || len(sources) > 0
		if _, has := sources[source]; !has && !wasPending {
			return false
		}
		delete(sources, source)
		remaining = len(sources)
		task.PendingSources = sources
		if remaining > 0 {
			primary, pEntry := pickPrimaryPendingSource(sources)
			task.State = "P"
			task.Source = primary
			task.Reason = pEntry.Reason
			task.Since = pEntry.Since
			task.ExitReason = reason
			task.ExitAt = nowSec
		} else {
			task.State = "R"
			task.Source = ""
			task.Reason = reason
			task.Since = 0
			task.ExitAt = nowSec
			task.UnindexedPending = false
			taskCopy = task
			task.LockedTotal = 0
		}
		m[sid] = task
		return true
	})

	if remaining > 0 {
		return false, nil
	}
	if !wasPending && !strings.EqualFold(sub.State, "P") && !hasPendingNoteTag(sub.UserNote) {
		return false, nil
	}
	dbChanged, err := p.releaseMPGoPendingProtection(ctx, cfg, sub, restoreTotal, &taskCopy)
	if err != nil {
		return false, err
	}
	return wasPending || dbChanged, nil
}

func (p *Plugin) clearAllOwnedPending(ctx context.Context, cfg Config, sub *SubscribeRecord, reason string, restoreTotal int) (bool, error) {
	if sub == nil || sub.ID <= 0 {
		return false, nil
	}
	sid := strconv.FormatInt(sub.ID, 10)
	task, ok := p.store.GetSubscribeTask(ctx, sub.ID)
	if !ok || (task.State != "P" && len(normalizePendingSources(task)) == 0 && !hasPendingNoteTag(sub.UserNote)) {
		return false, nil
	}
	dbChanged, err := p.releaseMPGoPendingProtection(ctx, cfg, sub, restoreTotal, &task)
	if err != nil {
		return false, err
	}
	nowSec := float64(p.now().Unix())
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		t.PendingSources = map[string]PendingSourceEntry{}
		t.State = "R"
		t.Source = ""
		t.Reason = reason
		t.Since = 0
		t.ExitAt = nowSec
		t.LockedTotal = 0
		t.UnindexedPending = false
		m[sid] = t
		return true
	})
	return dbChanged || task.State == "P", nil
}

func (p *Plugin) clearPendingForPause(ctx context.Context, subID int64, reason string) bool {
	if subID <= 0 {
		return false
	}
	sid := strconv.FormatInt(subID, 10)
	nowSec := float64(p.now().Unix())
	cleared := false
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok {
			return false
		}
		sources := normalizePendingSources(t)
		if t.State != "P" && len(sources) == 0 {
			return false
		}
		t.PendingSources = map[string]PendingSourceEntry{}
		t.State = "S"
		t.Source = ""
		t.Reason = reason
		t.Since = 0
		t.ExitAt = nowSec
		cleared = true
		m[sid] = t
		return true
	})
	return cleared
}

// ==================== 2. PauseManager (pause/manager.py) ====================

func (p *Plugin) getPauseRecord(ctx context.Context, subID int64) *PauseRecord {
	task, ok := p.store.GetSubscribeTask(ctx, subID)
	if !ok || strings.TrimSpace(task.PauseReason) == "" {
		return nil
	}
	return &PauseRecord{
		Reason: task.PauseReason,
		Since:  task.PauseSince,
		Detail: task.PauseDetail,
	}
}

func (p *Plugin) isPauseGuarded(ctx context.Context, cfg Config, subID int64, reason string) bool {
	if !cfg.PauseEnhancedEnabled || reason == PauseReasonExternal {
		return false
	}
	task, ok := p.store.GetSubscribeTask(ctx, subID)
	if !ok {
		return false
	}
	nowSec := float64(p.now().Unix())
	return task.PausedProbeResumeGuardReason == reason && nowSec < task.PausedProbeResumeGuardUntil
}

func (p *Plugin) setResumeGuard(ctx context.Context, subID int64, reason string, hours int) {
	if subID <= 0 || reason == "" || reason == PauseReasonExternal {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	until := float64(p.now().Unix()) + float64(max(0, hours))*3600
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		t.PausedProbeResumeGuardReason = reason
		t.PausedProbeResumeGuardUntil = until
		m[sid] = t
		return true
	})
}

func (p *Plugin) adoptExternalPause(ctx context.Context, sub *SubscribeRecord, detail string) bool {
	if sub == nil || sub.ID <= 0 || !strings.EqualFold(sub.State, "S") {
		return false
	}
	if p.getPauseRecord(ctx, sub.ID) != nil {
		return false
	}
	sid := strconv.FormatInt(sub.ID, 10)
	nowSec := float64(p.now().Unix())
	adopted := false
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		if t.PauseReason != "" {
			return false
		}
		t.PauseReason = PauseReasonExternal
		t.PauseSince = nowSec
		t.PauseDetail = nonEmptyOr(detail, "外部暂停")
		t.Name = sub.Name
		t.Season = subscribeSeasonInt(sub)
		m[sid] = t
		adopted = true
		return true
	})
	return adopted
}

func (p *Plugin) clearPauseRecord(ctx context.Context, subID int64, includeProbeLast bool) {
	if subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok {
			return false
		}
		t.PauseReason = ""
		t.PauseSince = 0
		t.PauseDetail = ""
		t.PausedProbeScheduledRunAt = 0
		t.PausedProbeReason = ""
		if includeProbeLast {
			t.PausedProbeLastScheduledAt = 0
		}
		m[sid] = t
		return true
	})
}

func (p *Plugin) clearProbeSchedule(ctx context.Context, subID int64, includeLast bool) {
	if subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok {
			return false
		}
		t.PausedProbeScheduledRunAt = 0
		t.PausedProbeReason = ""
		if includeLast {
			t.PausedProbeLastScheduledAt = 0
		}
		m[sid] = t
		return true
	})
}

// pauseSubscribe implements PauseManager.pause() with exact priority arbitration, guard check, and refresh suppression.
func (p *Plugin) pauseSubscribe(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, rec PauseRecord, notify bool) (bool, error) {
	if sub == nil || sub.ID <= 0 {
		return false, nil
	}
	if p.isPauseGuarded(ctx, cfg, sub.ID, rec.Reason) {
		return false, nil
	}
	current := p.getPauseRecord(ctx, sub.ID)
	curPrio := 0
	if current != nil {
		curPrio = pausePriorityOrder[current.Reason]
	}
	newPrio := pausePriorityOrder[rec.Reason]
	if current != nil && newPrio < curPrio {
		return false, nil
	}
	isRefresh := current != nil && current.Reason == rec.Reason

	p.clearPendingForPause(ctx, sub.ID, "订阅暂停覆盖待定")

	sid := strconv.FormatInt(sub.ID, 10)
	since := rec.Since
	if since <= 0 {
		since = float64(p.now().Unix())
	}
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		t.PauseReason = rec.Reason
		t.PauseSince = since
		t.PauseDetail = rec.Detail
		t.Name = sub.Name
		t.Season = subscribeSeasonInt(sub)
		m[sid] = t
		return true
	})

	if isRefresh {
		return false, nil
	}
	if !strings.EqualFold(sub.State, "S") {
		if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"state": "S"}); err != nil {
			return false, err
		}
		sub.State = "S"
	}
	p.recordAudit(ctx, "订阅暂停", formatSubscribe(sub), "已标记暂停("+pauseReasonLabel(rec.Reason)+")", rec.Detail)
	if notify && cfg.Notify && rec.Reason != PauseReasonNoDownload {
		p.notifyPauseChange(ctx, sub, mi, rec.Reason, rec.Detail, true)
	}
	return true, nil
}

func (p *Plugin) resumeSubscribe(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, notify bool) (bool, error) {
	if sub == nil || sub.ID <= 0 {
		return false, nil
	}
	current := p.getPauseRecord(ctx, sub.ID)
	reason := ""
	detail := ""
	if current != nil {
		reason = current.Reason
		detail = current.Detail
	}
	p.clearPauseRecord(ctx, sub.ID, false)
	if strings.EqualFold(sub.State, "S") {
		if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"state": "R"}); err != nil {
			return false, err
		}
		sub.State = "R"
	}
	resumeDetail := formatPauseResumeDetail(reason, detail)
	p.recordAudit(ctx, "订阅暂停", formatSubscribe(sub), "恢复启用("+pauseReasonLabel(reason)+")", resumeDetail)
	if notify && cfg.Notify {
		p.notifyPauseChange(ctx, sub, mi, reason, resumeDetail, false)
	}
	return true, nil
}

func pauseReasonLabel(reason string) string {
	switch reason {
	case PauseReasonPreAir:
		return "上映"
	case PauseReasonAiringGap:
		return "播出"
	case PauseReasonAutoUser:
		return "用户规则"
	case PauseReasonNoDownload:
		return "无下载"
	case PauseReasonExternal:
		return "外部暂停"
	default:
		return "暂停"
	}
}

var (
	reStripMediaPrefix = regexp.MustCompile(`^(?:电影|电视剧|剧集)\s+`)
	reStripRelDays     = regexp.MustCompile(`，(?:距今\s+\d+\s+天|已过\s+\d+\s+天|今天)`)
)

func formatPauseResumeDetail(reason, detail string) string {
	s := strings.TrimSpace(detail)
	if s == "" {
		return "不再满足暂停条件"
	}
	s = reStripMediaPrefix.ReplaceAllString(s, "")
	s = reStripRelDays.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "，暂未到订阅窗口", "，已进入订阅窗口")
	return strings.TrimSpace(s)
}

// ==================== 3. AiringPauseChecker (pause/airing.py) ====================

func checkPreAirPause(sub *SubscribeRecord, mi *MediaInfo, episodes []TMDBEpisode, cfg Config, today time.Time) *PauseRecord {
	mt := resolveSubscribeMediaType(sub)
	switch mt {
	case MediaTypeMovie:
		if cfg.MovieAirPauseDays <= 0 {
			return nil
		}
		relStr := ""
		if mi != nil {
			relStr = mi.ReleaseDate
		}
		relDate, ok := parseDateOnly(relStr)
		if !ok {
			return &PauseRecord{Reason: PauseReasonPreAir, Detail: "上映日期未知，暂停等待"}
		}
		if today.Before(relDate.AddDate(0, 0, -cfg.MovieAirPauseDays)) {
			return &PauseRecord{
				Reason: PauseReasonPreAir,
				Detail: fmt.Sprintf("%s，暂未到订阅窗口", dateContext("上映日期", relDate, today)),
			}
		}
		return nil

	case MediaTypeTV:
		if cfg.TVAirPauseDays <= 0 {
			return nil
		}
		// 3-tier air_date fallback: season_info -> first scope episode -> Douban release_date
		var airDate time.Time
		var ok bool
		if mi != nil {
			if sAir := getTVSeasonAirDate(mi, subscribeSeason(sub)); sAir != "" {
				airDate, ok = parseDateOnly(sAir)
			}
		}
		if !ok {
			airDate, ok = firstScopeEpisodeAirDate(sub, episodes)
		}
		if !ok && mi != nil && strings.EqualFold(mi.MediaSource, "douban") {
			airDate, ok = parseDateOnly(mi.ReleaseDate)
		}
		if !ok {
			return &PauseRecord{Reason: PauseReasonPreAir, Detail: "开播日期未知"}
		}
		if today.Before(airDate.AddDate(0, 0, -cfg.TVAirPauseDays)) {
			return &PauseRecord{
				Reason: PauseReasonPreAir,
				Detail: fmt.Sprintf("%s，暂未到订阅窗口", dateContext("开播日期", airDate, today)),
			}
		}
		return nil
	default:
		return nil
	}
}

func checkAiringGapPause(
	ctx context.Context,
	store *TaskStore,
	api HostAPI,
	sub *SubscribeRecord,
	mi *MediaInfo,
	episodes []TMDBEpisode,
	lastDownloadDate *time.Time,
	cfg Config,
	now time.Time,
) *PauseRecord {
	if cfg.AiringPauseDays <= 0 || !isTVSub(sub) {
		return nil
	}
	today := todayDate(now)
	ev := evaluateCompletionEvidence(ctx, store, api, sub, mi, episodes, cfg, false, now)
	if ev.PrimarySignal.Completed {
		return nil
	}
	var agg *TMDBEpisode
	if mi != nil {
		agg = mi.NextEpisodeToAir
	}
	nextEp := resolveAiringNextEpisode(sub, agg, episodes, today)
	if nextEp == nil {
		return nil
	}
	airDate, ok := parseDateOnly(nextEp.AirDate)
	if !ok {
		return nil
	}
	daysUntil := daysBetween(airDate, today)
	if daysUntil > cfg.AiringPauseDays {
		// airing_pause_delay_days check
		if cfg.AiringPauseDelayDays > 0 && lastDownloadDate != nil {
			elapsed := daysBetween(today, *lastDownloadDate)
			if elapsed < cfg.AiringPauseDelayDays {
				return nil
			}
		}
		return &PauseRecord{
			Reason: PauseReasonAiringGap,
			Detail: dateContext("下一集日期", airDate, today),
		}
	}
	return nil
}

func shouldResumeAiringGap(
	ctx context.Context,
	store *TaskStore,
	api HostAPI,
	sub *SubscribeRecord,
	mi *MediaInfo,
	episodes []TMDBEpisode,
	current *PauseRecord,
	cfg Config,
	now time.Time,
) bool {
	if cfg.AiringPauseDays <= 0 {
		return true
	}
	today := todayDate(now)
	ev := evaluateCompletionEvidence(ctx, store, api, sub, mi, episodes, cfg, false, now)
	if ev.PrimarySignal.Completed {
		return true
	}
	if current != nil && current.Reason == PauseReasonAiringGap {
		if ds := reDateInText.FindString(current.Detail); ds != "" {
			if pd, ok := parseDateOnly(ds); ok && !pd.After(today) {
				return true
			}
		}
	}
	var agg *TMDBEpisode
	if mi != nil {
		agg = mi.NextEpisodeToAir
	}
	resolved := resolveAiringNextEpisode(sub, agg, episodes, today)
	if resolved == nil {
		windowStart := today.AddDate(0, 0, -cfg.AiringPauseDays)
		cands := episodeCandidatesAfter(sub, episodes, windowStart, true)
		if len(cands) > 0 {
			sort.Slice(cands, func(i, j int) bool {
				di, _ := parseDateOnly(cands[i].AirDate)
				dj, _ := parseDateOnly(cands[j].AirDate)
				if !di.Equal(dj) {
					return di.Before(dj)
				}
				return cands[i].EpisodeNumber < cands[j].EpisodeNumber
			})
			cp := cands[0]
			resolved = &cp
		}
	}
	if resolved == nil {
		return false
	}
	airDate, ok := parseDateOnly(resolved.AirDate)
	if !ok {
		return false
	}
	return daysBetween(airDate, today) <= cfg.AiringPauseDays
}

// ==================== 4. PendingJudge (pending/judge.py) ====================

func shouldEnterTVPending(
	ctx context.Context,
	store *TaskStore,
	api HostAPI,
	sub *SubscribeRecord,
	mi *MediaInfo,
	episodes []TMDBEpisode,
	preSig *CompletionSignal,
	cfg Config,
	now time.Time,
) (bool, string) {
	if !isTVSub(sub) {
		return false, ""
	}
	today := todayDate(now)
	var cachedSig *CompletionSignal
	if preSig != nil {
		cp := *preSig
		cachedSig = &cp
	}
	getSig := func() CompletionSignal {
		if cachedSig == nil {
			ev := evaluateCompletionEvidence(ctx, store, api, sub, mi, episodes, cfg, false, now)
			cp := ev.PrimarySignal
			cachedSig = &cp
		}
		return *cachedSig
	}
	hasStrongCompletion := func() bool {
		s := getSig()
		return s.Completed && s.Confidence == ConfidenceHigh
	}

	// Rule 1: Air date window (strict >)
	if cfg.AutoTVPendingDays > 0 && mi != nil {
		airStr := firstNonEmpty(getTVSeasonAirDate(mi, subscribeSeason(sub)), mi.FirstAirDate)
		if airDate, ok := parseDateOnly(airStr); ok {
			if airDate.AddDate(0, 0, cfg.AutoTVPendingDays).After(today) {
				if hasStrongCompletion() {
					return false, ""
				}
				return true, fmt.Sprintf("%s，仍在开播待定窗口内", dateContext("开播日期", airDate, today))
			}
		}
	}

	// Rule 2: Episode count <= auto_tv_pending_episodes
	if cfg.AutoTVPendingEpisodes > 0 {
		if epCount, ok := getTVSeasonEpisodeCount(mi, subscribeSeason(sub), episodes); ok {
			if epCount <= cfg.AutoTVPendingEpisodes {
				if hasStrongCompletion() {
					return false, ""
				}
				return true, fmt.Sprintf("集数不足（%d ≤ %d）", epCount, cfg.AutoTVPendingEpisodes)
			}
		}
	}

	// Rule 3: Volatility + Proximity
	if cfg.PendingUseVolatility {
		sig := getSig()
		if !sig.Stable {
			total := sig.ScopeTotal
			if total <= 0 {
				total = sub.TotalEpisode
			}
			if total <= 0 {
				total = len(episodes)
			}
			if near, _ := assessCompletionProximity(episodes, total, nil, today, false); near {
				reason := "目标总集数近期变化"
				if sig.VolatilityDetail != "" {
					reason += "（" + sig.VolatilityDetail + "）"
				}
				return true, reason
			}
		}
	}

	// Rule 4: All episodes missing air_date
	if len(episodes) > 0 {
		anyAir := false
		for _, ep := range episodes {
			if strings.TrimSpace(ep.AirDate) != "" {
				anyAir = true
				break
			}
		}
		if !anyAir {
			if hasStrongCompletion() {
				return false, ""
			}
			return true, "本季无任何 air_date 信息"
		}
	}

	return false, ""
}

// unmaskedSubscribe returns a shallow copy with real (unlocked) TotalEpisode for engine/guard/airing evaluation.
func unmaskedSubscribe(sub *SubscribeRecord, task *SubscribeTask, realEps int) *SubscribeRecord {
	if sub == nil {
		return nil
	}
	cp := *sub
	if task != nil && task.LockedTotal > 0 && cp.TotalEpisode == task.LockedTotal {
		if realEps > 0 {
			cp.TotalEpisode = realEps
		} else if task.TMDBEpisodes > 0 {
			cp.TotalEpisode = task.TMDBEpisodes
		} else if task.OrigTotalEpisode > 0 && task.OrigTotalEpisode != task.LockedTotal {
			cp.TotalEpisode = task.OrigTotalEpisode
		}
		// Recalculate effective lack_episode against real total
		if cp.TotalEpisode > 0 {
			pending := pendingSubscriptionEpisodes(&cp)
			cp.LackEpisode = len(pending)
		}
	}
	return &cp
}

// checkPendingExit implements PendingJudge.check_exit() for pending_judge and guard_veto sources.
func (p *Plugin) checkPendingExit(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, preloadedEps []TMDBEpisode, source string) bool {
	if sub == nil || sub.ID <= 0 {
		return false
	}
	task, ok := p.store.GetSubscribeTask(ctx, sub.ID)
	if !ok {
		return false
	}
	sources := normalizePendingSources(task)
	if task.State != "P" && len(sources) == 0 {
		return false
	}
	activeSource := source
	if activeSource == "" {
		activeSource = nonEmptyOr(task.Source, PendingSourceJudge)
	}
	if _, has := sources[activeSource]; !has {
		return false
	}
	now := p.now()

	switch activeSource {
	case PendingSourceJudge:
		// If unindexed pending & TMDB still not found, hold pending!
		if (mi == nil || !mi.TMDBFound) && task.UnindexedPending {
			return false
		}
		eps := preloadedEps
		if eps == nil {
			if tmdbID := subscribeTMDBID(sub); tmdbID > 0 && subscribeSeason(sub) != nil {
				eps, _ = p.api.FetchTMDBEpisodes(ctx, tmdbID, *subscribeSeason(sub), subscribeEpisodeGroup(sub))
			}
		}
		evalSub := unmaskedSubscribe(sub, &task, len(eps))
		ev := evaluateCompletionEvidence(ctx, p.store, p.api, evalSub, mi, eps, cfg, false, now)
		if ev.PrimarySignal.Completed && ev.PrimarySignal.Confidence == ConfidenceHigh {
			p.exitPendingWithNotify(ctx, cfg, sub, mi, PendingSourceJudge, "信号确认完结", ev.ScopeTotal)
			return true
		}
		if len(eps) == 0 {
			return false // empty fetch cannot prove exit
		}
		stay, _ := shouldEnterTVPending(ctx, p.store, p.api, evalSub, mi, eps, &ev.PrimarySignal, cfg, now)
		if !stay {
			restoreTotal := len(eps)
			if epCnt, okCnt := getTVSeasonEpisodeCount(mi, subscribeSeason(sub), eps); okCnt && epCnt > restoreTotal {
				restoreTotal = epCnt
			}
			// Atomic handoff to guard_veto if all real episodes are already satisfied and CompletionGuard vetoes!
			if cfg.CompletionGuardMode != "off" && evalSub.TotalEpisode > 0 && evalSub.LackEpisode == 0 {
				evGuard := evaluateCompletionEvidence(ctx, p.store, p.api, evalSub, mi, eps, cfg, true, now)
				gd := evaluateCompletionGuard(ctx, p.store, evalSub, evGuard, p.hasActiveDownloads(ctx, sub.ID), cfg, now)
				if !gd.Allow && (gd.ObserveSig != nil || gd.UseBlock) {
					if gd.ClearToken {
						clearReleaseToken(ctx, p.store, sub.ID)
					}
					recordObservation(ctx, p.store, evalSub, gd.ObserveSig, gd.TargetTotal, now)
					_, _ = p.markPendingActive(ctx, cfg, sub, PendingSourceGuard, gd.VetoReason, restoreTotal, getTVSeasonAirDate(mi, subscribeSeason(sub)), false)
					_, _ = p.clearPendingActive(ctx, cfg, sub, PendingSourceJudge, "转入完成前观察", restoreTotal)
					p.recordAudit(ctx, "完结守卫", formatSubscribe(sub), "剧集待定无缝转入完成前观察", gd.VetoReason)
					if cfg.Notify {
						p.notifyPendingChange(ctx, sub, mi, PendingSourceGuard, gd.VetoReason, true)
					}
					return false
				}
			}
			p.exitPendingWithNotify(ctx, cfg, sub, mi, PendingSourceJudge, "待定条件不再满足", restoreTotal)
			return true
		}
		return false

	case PendingSourceGuard:
		eps := preloadedEps
		if eps == nil {
			if tmdbID := subscribeTMDBID(sub); tmdbID > 0 && subscribeSeason(sub) != nil {
				eps, _ = p.api.FetchTMDBEpisodes(ctx, tmdbID, *subscribeSeason(sub), subscribeEpisodeGroup(sub))
			}
		}
		evalSub := unmaskedSubscribe(sub, &task, len(eps))
		ev := evaluateCompletionEvidence(ctx, p.store, p.api, evalSub, mi, eps, cfg, false, now)
		dec := checkObservation(ctx, p.store, evalSub, ev, cfg, now)
		if dec.ExitPending {
			p.exitPendingWithNotify(ctx, cfg, sub, mi, PendingSourceGuard, nonEmptyOr(dec.Reason, "完成前观察结束"), ev.ScopeTotal)
			return true
		}
		return false
	}
	return false
}

func (p *Plugin) exitPendingWithNotify(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, source, reason string, restoreTotal int) {
	if source == PendingSourceGuard {
		clearObservation(ctx, p.store, sub.ID)
	}
	restored, err := p.clearPendingActive(ctx, cfg, sub, source, reason, restoreTotal)
	if err != nil {
		p.recordAudit(ctx, "订阅待定", formatSubscribe(sub), "解除待定失败", err.Error())
		return
	}
	if restored {
		p.recordAudit(ctx, "订阅待定", formatSubscribe(sub), "解除待定恢复启用", reason)
		if cfg.Notify {
			p.notifyPendingChange(ctx, sub, mi, source, reason, false)
		}
	}
}

func (p *Plugin) enterPendingWithNotify(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, source, reason string, tmdbEps int, airDate string, unindexed bool) (bool, error) {
	alreadyTagged := sub != nil && (hasPendingNoteTag(sub.UserNote) || (isManualTotalEpisode(sub) && cfg.PendingLockEpisodes > 0 && sub.TotalEpisode == cfg.PendingLockEpisodes))
	var preLockTotal int
	if sub != nil {
		preLockTotal = sub.TotalEpisode
	}
	changed, err := p.markPendingActive(ctx, cfg, sub, source, reason, tmdbEps, airDate, unindexed)
	if err != nil {
		return false, err
	}
	if changed {
		if alreadyTagged {
			p.recordAudit(ctx, "订阅待定", formatSubscribe(sub), "接管待定("+source+")", reason)
		} else {
			p.recordAudit(ctx, "订阅待定", formatSubscribe(sub), "进入待定("+source+")", reason)
			if cfg.Notify && (source == PendingSourceJudge || source == PendingSourceGuard) {
				notifySub := sub
				if sub != nil {
					cp := *sub
					if tmdbEps > 0 {
						cp.TotalEpisode = tmdbEps
					} else if preLockTotal > 0 {
						cp.TotalEpisode = preLockTotal
					}
					notifySub = &cp
				}
				p.notifyPendingChange(ctx, notifySub, mi, source, reason, true)
			}
		}
	}
	return changed, nil
}

// ==================== 5. NoDownloadPolicy (pause/nodownload.py) ====================

func evaluateNoDownloadPolicy(sub *SubscribeRecord, mi *MediaInfo, lastDLDate *time.Time, cfg Config, today time.Time) *NoDownloadDecision {
	mt := resolveSubscribeMediaType(sub)
	var days int
	var suffix, airLabel string
	switch mt {
	case MediaTypeMovie:
		days = cfg.MovieNoDownloadDays
		suffix = "movie"
		airLabel = "上映日期"
	case MediaTypeTV:
		days = cfg.TVNoDownloadDays
		suffix = "tv"
		airLabel = "开播日期"
	default:
		return nil
	}
	if days <= 0 {
		return nil
	}
	action := ""
	for _, item := range cfg.NoDownloadActions {
		if strings.HasSuffix(item, "_"+suffix) {
			parts := strings.SplitN(item, "_", 2)
			if len(parts) == 2 && (parts[0] == "pause" || parts[0] == "complete" || parts[0] == "delete") {
				action = parts[0]
				break
			}
		}
	}
	if action == "" || mi == nil {
		return nil
	}
	var airStr string
	if mt == MediaTypeMovie {
		airStr = mi.ReleaseDate
	} else {
		airStr = firstNonEmpty(getTVSeasonAirDate(mi, subscribeSeason(sub)), mi.FirstAirDate)
	}
	airDate, ok := parseDateOnly(airStr)
	if !ok {
		return nil
	}
	latest := airDate
	if d, ok := parseDateTimeFlex(sub.Date); ok {
		dd := todayDate(d)
		if dd.After(latest) {
			latest = dd
		}
	}
	if d, ok := parseDateTimeFlex(sub.LastUpdate); ok {
		dd := todayDate(d)
		if dd.After(latest) {
			latest = dd
		}
	}
	if lastDLDate != nil {
		dd := todayDate(*lastDLDate)
		if dd.After(latest) {
			latest = dd
		}
	}
	deadline := latest.AddDate(0, 0, days)
	if !today.After(deadline) {
		return nil
	}
	overDays := daysBetween(today, deadline)
	return &NoDownloadDecision{
		Action:   action,
		AirDate:  airDate.Format("2006-01-02"),
		Deadline: deadline.Format("2006-01-02"),
		Days:     days,
		Reason:   fmt.Sprintf("%s，无下载截止日：%s，已超过 %d 天", dateContext(airLabel, airDate, today), deadline.Format("2006-01-02"), overDays),
	}
}

// ==================== 6. SubscribeLifecycleCoordinator (lifecycle/coordinator.py) ====================

// handleSubscribeAdded runs exact upstream on_subscribe_added coordinator flow.
func (p *Plugin) handleSubscribeAdded(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, preloadedEps []TMDBEpisode) LifecycleResult {
	if sub == nil || sub.ID <= 0 {
		return LifecycleResult{}
	}
	// 1. Auto-pause by username
	userSet := cfg.AutoPauseUserSet()
	if _, hit := userSet[strings.TrimSpace(sub.Username)]; hit && sub.Username != "" {
		rec := PauseRecord{Reason: PauseReasonAutoUser, Detail: fmt.Sprintf("用户 %s 命中自动暂停规则", sub.Username)}
		changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, rec, true)
		return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: PauseReasonAutoUser}
	}

	// Fetch episodes if TV
	eps := preloadedEps
	if eps == nil && isTVSub(sub) && subscribeTMDBID(sub) > 0 && subscribeSeason(sub) != nil {
		eps, _ = p.api.FetchTMDBEpisodes(ctx, subscribeTMDBID(sub), *subscribeSeason(sub), subscribeEpisodeGroup(sub))
	}

	// 2. Pre-air pause (applies to Movie & TV including full best-version)
	if cfg.PauseEnhancedEnabled && mi != nil {
		if preRec := checkPreAirPause(sub, mi, eps, cfg, todayDate(p.now())); preRec != nil {
			changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, *preRec, true)
			return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: PauseReasonPreAir}
		}
	}

	// 3. Full best-version stops here
	if isFullBestVersionSub(sub) {
		return LifecycleResult{Stopped: true, Reason: "full_best_version"}
	}
	if !isTVSub(sub) {
		return LifecycleResult{}
	}

	// 4. TV pending check (including unindexed low-episode fallback for MP-Go)
	if cfg.PendingEnhancedEnabled {
		if res := p.tryEnterPendingFromJudge(ctx, cfg, sub, mi, eps); res.Stopped {
			return res
		}
	}

	// 5. State == N skips airing_gap
	if strings.EqualFold(sub.State, "N") {
		return LifecycleResult{State: "N"}
	}

	// 6. Airing gap pause
	if cfg.PauseEnhancedEnabled && mi != nil {
		lastDL := p.findLastDownloadDate(ctx, sub)
		if gapRec := checkAiringGapPause(ctx, p.store, p.api, sub, mi, eps, lastDL, cfg, p.now()); gapRec != nil {
			changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, *gapRec, true)
			return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: PauseReasonAiringGap}
		}
	}
	return LifecycleResult{}
}

func (p *Plugin) tryEnterPendingFromJudge(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, eps []TMDBEpisode) LifecycleResult {
	now := p.now()
	shouldPend := false
	reason := ""
	unindexed := false

	if mi != nil && mi.TMDBFound {
		shouldPend, reason = shouldEnterTVPending(ctx, p.store, p.api, sub, mi, eps, nil, cfg, now)
	} else if (cfg.AutoTVPendingEpisodes > 0 || cfg.AutoTVPendingDays > 0) && sub.TotalEpisode <= 1 {
		// Unindexed / TMDB unreachable low-episode safety net
		shouldPend = true
		unindexed = true
		reason = fmt.Sprintf("TMDB 暂未收录或暂不可达且总集数为 %d，先锁高保护防提前完结", sub.TotalEpisode)
	}

	if !shouldPend {
		return LifecycleResult{}
	}
	tmdbEps := len(eps)
	if cnt, ok := getTVSeasonEpisodeCount(mi, subscribeSeason(sub), eps); ok && cnt > tmdbEps {
		tmdbEps = cnt
	}
	airDate := ""
	if mi != nil {
		airDate = firstNonEmpty(getTVSeasonAirDate(mi, subscribeSeason(sub)), mi.FirstAirDate)
	}
	changed, _ := p.enterPendingWithNotify(ctx, cfg, sub, mi, PendingSourceJudge, reason, tmdbEps, airDate, unindexed)
	return LifecycleResult{Changed: changed, Stopped: true, State: "P", Reason: PendingSourceJudge}
}

// handleMetaCheckSubscription implements SubscribeLifecycleCoordinator.handle_meta_check_subscription().
func (p *Plugin) handleMetaCheckSubscription(ctx context.Context, cfg Config, sub *SubscribeRecord) LifecycleResult {
	if sub == nil || sub.ID <= 0 || resolveSubscribeMediaType(sub) == MediaTypeUnknown {
		return LifecycleResult{}
	}
	state := strings.ToUpper(strings.TrimSpace(sub.State))
	now := p.now()
	sid := strconv.FormatInt(sub.ID, 10)

	// 1. Flag-paused handling (auto_user / no_download)
	curPause := p.getPauseRecord(ctx, sub.ID)
	if curPause != nil && (curPause.Reason == PauseReasonNoDownload || curPause.Reason == PauseReasonAutoUser) {
		if state == "S" {
			return LifecycleResult{Stopped: true, State: "S", Reason: curPause.Reason}
		}
		// User manually resumed a flag-paused subscription
		p.clearPauseRecord(ctx, sub.ID, false)
	}

	// Adopt external pause if state == S with no pause record
	if state == "S" && curPause == nil {
		p.adoptExternalPause(ctx, sub, "外部暂停")
		curPause = p.getPauseRecord(ctx, sub.ID)
	}

	// 2. Seamless takeover of legacy SubscribeAssistantMod [待定] / P-state subscriptions
	task, hasTask := p.store.GetSubscribeTask(ctx, sub.ID)
	hasActiveDL := p.hasActiveDownloads(ctx, sub.ID)
	if !hasTask && (state == "P" || hasPendingNoteTag(sub.UserNote) || (isManualTotalEpisode(sub) && cfg.PendingLockEpisodes > 0 && sub.TotalEpisode == cfg.PendingLockEpisodes)) {
		// Adopt into pending_judge so normal evaluation decides whether to keep or release cleanly
		_, _ = p.markPendingActive(ctx, cfg, sub, PendingSourceJudge, "接管存量待定保护状态", 0, "", false)
		task, hasTask = p.store.GetSubscribeTask(ctx, sub.ID)
		state = strings.ToUpper(strings.TrimSpace(sub.State))
	}

	// 3. Reconcile orphaned pending
	if (state == "P" || (hasTask && task.State == "P")) && !hasActiveDL && !p.hasActivePendingSources(ctx, sub.ID) {
		changed, _ := p.clearAllOwnedPending(ctx, cfg, sub, "无有效待定来源，状态恢复", 0)
		if changed {
			clearObservation(ctx, p.store, sub.ID)
			clearReleaseToken(ctx, p.store, sub.ID)
			return LifecycleResult{Changed: true, Stopped: true, State: "R", Reason: "reconcile_orphan"}
		}
	}

	// Fast path: skip movies & full best-version when pause_enhanced_enabled is off (avoids hundreds of unneeded TMDB calls)
	if !cfg.PauseEnhancedEnabled && (!isTVSub(sub) || isFullBestVersionSub(sub)) {
		return LifecycleResult{}
	}

	// 4. Resolve MediaInfo & Episodes
	mi, _ := p.api.FetchMediaInfo(ctx, sub)
	var eps []TMDBEpisode
	if isTVSub(sub) && mi != nil && mi.TMDBID > 0 && subscribeSeason(sub) != nil {
		eps, _ = p.api.FetchTMDBEpisodes(ctx, mi.TMDBID, *subscribeSeason(sub), subscribeEpisodeGroup(sub))
	}

	// Record volatility sample & evaluate site_total_probe lease
	if isTVSub(sub) && !isFullBestVersionSub(sub) && len(eps) > 0 {
		if cfg.VolatilityEnabled {
			recordVolatility(ctx, p.store, len(eps), sub, cfg.VolatilityWindowSeconds(), float64(now.Unix()))
		}
		if expandedTotal, expandReason := evaluateSiteLease(ctx, p.store, p.api, sub, mi, len(eps), cfg, now); expandedTotal > 0 {
			if expandedTotal > sub.TotalEpisode && (!hasTask || task.LockedTotal == 0) {
				if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"total_episode": expandedTotal}); err == nil {
					sub.TotalEpisode = expandedTotal
					p.recordAudit(ctx, "站点集数探测", formatSubscribe(sub), fmt.Sprintf("扩集至 %d 集", expandedTotal), expandReason)
				}
			}
		}
	}

	// Stamp last checked timestamp
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		t.LastCheckedUnix = now.Unix()
		t.Name = sub.Name
		t.Season = subscribeSeasonInt(sub)
		if mi != nil && mi.TMDBFound {
			t.TMDBKnown = true
			if len(eps) > 0 {
				t.TMDBEpisodes = len(eps)
			}
		} else {
			t.RetryAfterUnix = now.Add(10 * time.Minute).Unix()
		}
		m[sid] = t
		return true
	})

	// 5. Full best-version branch: only pre_air pause/resume
	if isFullBestVersionSub(sub) {
		if state != "N" && cfg.PauseEnhancedEnabled && mi != nil {
			preRec := checkPreAirPause(sub, mi, eps, cfg, todayDate(now))
			if preRec != nil {
				if state != "S" {
					changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, *preRec, true)
					return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: PauseReasonPreAir}
				}
				if curPause != nil {
					changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, *preRec, false)
					return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: PauseReasonPreAir}
				}
				return LifecycleResult{Stopped: true, State: "S"}
			}
			if state == "S" && curPause != nil && curPause.Reason == PauseReasonPreAir {
				changed, _ := p.resumeSubscribe(ctx, cfg, sub, mi, true)
				return LifecycleResult{Changed: changed, Stopped: true, State: "R", Reason: PauseReasonPreAir}
			}
		}
		return LifecycleResult{Stopped: true, Reason: "full_best_version"}
	}

	// 6. Pending exit check (for subscriptions currently in plugin pending state)
	if p.hasActivePendingSources(ctx, sub.ID) {
		for _, src := range []string{PendingSourceJudge, PendingSourceGuard} {
			if p.checkPendingExit(ctx, cfg, sub, mi, eps, src) {
				return LifecycleResult{Changed: true, Stopped: true, State: "R", Reason: "pending_exit"}
			}
		}
	}

	// 7. Pause enter / refresh / resume (skip when state == N)
	if state != "N" && cfg.PauseEnhancedEnabled && mi != nil {
		recNow := checkPreAirPause(sub, mi, eps, cfg, todayDate(now))
		if recNow == nil && isTVSub(sub) {
			lastDL := p.findLastDownloadDate(ctx, sub)
			recNow = checkAiringGapPause(ctx, p.store, p.api, sub, mi, eps, lastDL, cfg, now)
		}
		if recNow != nil {
			if state != "S" {
				changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, *recNow, true)
				return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: recNow.Reason}
			}
			if curPause != nil {
				changed, _ := p.pauseSubscribe(ctx, cfg, sub, mi, *recNow, false)
				return LifecycleResult{Changed: changed, Stopped: true, State: "S", Reason: recNow.Reason}
			}
			return LifecycleResult{Stopped: true, State: "S"}
		}
		if state == "S" {
			if curPause == nil || (curPause.Reason != PauseReasonPreAir && curPause.Reason != PauseReasonAiringGap) {
				return LifecycleResult{Stopped: true, State: "S"}
			}
			if curPause.Reason == PauseReasonAiringGap && !shouldResumeAiringGap(ctx, p.store, p.api, sub, mi, eps, curPause, cfg, now) {
				return LifecycleResult{Stopped: true, State: "S"}
			}
			_, _ = p.resumeSubscribe(ctx, cfg, sub, mi, true)
			// Fall through to pending enter check right after resume!
		}
	}

	// 8. Pending enter check (pending_judge)
	if cfg.PendingEnhancedEnabled && isTVSub(sub) && !strings.EqualFold(sub.State, "S") {
		if res := p.tryEnterPendingFromJudge(ctx, cfg, sub, mi, eps); res.Stopped {
			return res
		}
	}

	// 9. Completion Guard evaluation for MP-Go (if TV target is currently satisfied and guard vetoes, enter guard_veto pending!)
	if cfg.CompletionGuardMode != "off" && isTVSub(sub) && !strings.EqualFold(sub.State, "S") && mi != nil && mi.TMDBFound {
		// Only run completion guard proactively when local target appears nearly/fully satisfied
		if sub.TotalEpisode > 0 && sub.LackEpisode == 0 && !p.hasActivePendingSources(ctx, sub.ID) {
			ev := evaluateCompletionEvidence(ctx, p.store, p.api, sub, mi, eps, cfg, true, now)
			gd := evaluateCompletionGuard(ctx, p.store, sub, ev, hasActiveDL, cfg, now)
			if !gd.Allow && (gd.ObserveSig != nil || gd.UseBlock) {
				if gd.ClearToken {
					clearReleaseToken(ctx, p.store, sub.ID)
				}
				recordObservation(ctx, p.store, sub, gd.ObserveSig, gd.TargetTotal, now)
				changed, _ := p.enterPendingWithNotify(ctx, cfg, sub, mi, PendingSourceGuard, gd.VetoReason, len(eps), getTVSeasonAirDate(mi, subscribeSeason(sub)), false)
				return LifecycleResult{Changed: changed, Stopped: true, State: "P", Reason: PendingSourceGuard}
			}
			if gd.Allow && gd.ClearToken {
				clearReleaseToken(ctx, p.store, sub.ID)
			}
		}
	}

	return LifecycleResult{}
}

// handleDownloadAddedResume resumes a paused (S) subscription when a download hits and installs a 48h resume guard.
func (p *Plugin) handleDownloadAddedResume(ctx context.Context, cfg Config, sub *SubscribeRecord) LifecycleResult {
	if sub == nil || sub.ID <= 0 || !strings.EqualFold(sub.State, "S") {
		return LifecycleResult{}
	}
	rec := p.getPauseRecord(ctx, sub.ID)
	if rec == nil {
		p.adoptExternalPause(ctx, sub, "外部暂停")
		rec = p.getPauseRecord(ctx, sub.ID)
	}
	if rec == nil {
		return LifecycleResult{}
	}
	pauseReason := rec.Reason
	if _, err := p.resumeSubscribe(ctx, cfg, sub, nil, false); err != nil {
		return LifecycleResult{State: "S"}
	}
	p.clearProbeSchedule(ctx, sub.ID, true)
	if pauseReason != PauseReasonExternal {
		p.setResumeGuard(ctx, sub.ID, pauseReason, resumeGuardHours)
	}
	if cfg.Notify {
		p.notifyDownloadResume(ctx, sub, pauseReason)
	}
	return LifecycleResult{Changed: true, State: "R", Reason: pauseReason}
}

// handleLibraryUpdated checks airing_gap pause after TransferComplete updates library progress.
func (p *Plugin) handleLibraryUpdated(ctx context.Context, cfg Config, subID int64) {
	if !cfg.PauseEnhancedEnabled || subID <= 0 {
		return
	}
	sub, err := p.api.GetSubscribe(ctx, subID)
	if err != nil || sub == nil || !strings.EqualFold(sub.State, "R") || isFullBestVersionSub(sub) || !isTVSub(sub) {
		return
	}
	mi, _ := p.api.FetchMediaInfo(ctx, sub)
	if mi == nil {
		return
	}
	var eps []TMDBEpisode
	if mi.TMDBID > 0 && subscribeSeason(sub) != nil {
		eps, _ = p.api.FetchTMDBEpisodes(ctx, mi.TMDBID, *subscribeSeason(sub), subscribeEpisodeGroup(sub))
	}
	lastDL := p.findLastDownloadDate(ctx, sub)
	if gapRec := checkAiringGapPause(ctx, p.store, p.api, sub, mi, eps, lastDL, cfg, p.now()); gapRec != nil {
		_, _ = p.pauseSubscribe(ctx, cfg, sub, mi, *gapRec, true)
	}
}

// toggleSubscribeByCommand implements /subscribe_toggle remote command semantics.
func (p *Plugin) toggleSubscribeByCommand(ctx context.Context, cfg Config, sub *SubscribeRecord) LifecycleResult {
	if sub == nil || sub.ID <= 0 {
		return LifecycleResult{}
	}
	if strings.EqualFold(sub.State, "S") {
		if p.getPauseRecord(ctx, sub.ID) == nil {
			p.adoptExternalPause(ctx, sub, "插件命令手动暂停")
		}
		_, _ = p.resumeSubscribe(ctx, cfg, sub, nil, false)
		return LifecycleResult{Changed: true, State: "R", Reason: PauseReasonExternal}
	}
	_, _ = p.pauseSubscribe(ctx, cfg, sub, nil, PauseRecord{
		Reason: PauseReasonExternal,
		Detail: "插件命令手动暂停",
	}, false)
	return LifecycleResult{Changed: true, State: "S", Reason: PauseReasonExternal}
}

// restoreOwnedStatesBeforeReset restores plugin-owned pending and auto-pause (pre_air/airing_gap) states before wiping KV.
func (p *Plugin) restoreOwnedStatesBeforeReset(ctx context.Context, cfg Config) (pendingRestored int, pauseRestored int) {
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return 0, 0
	}
	for _, sub := range subs {
		if resolveSubscribeMediaType(sub) == MediaTypeUnknown {
			continue
		}
		if p.hasActivePendingSources(ctx, sub.ID) || strings.EqualFold(sub.State, "P") || hasPendingNoteTag(sub.UserNote) {
			if ok, _ := p.clearAllOwnedPending(ctx, cfg, sub, "插件任务重置", 0); ok {
				pendingRestored++
			}
		}
		if strings.EqualFold(sub.State, "S") {
			if rec := p.getPauseRecord(ctx, sub.ID); rec != nil && (rec.Reason == PauseReasonPreAir || rec.Reason == PauseReasonAiringGap) {
				if ok, _ := p.resumeSubscribe(ctx, cfg, sub, nil, false); ok {
					pauseRestored++
				}
			}
		}
	}
	return pendingRestored, pauseRestored
}

// ==================== 7. PausedProbeCoordinator & Delayed Search Timers (pause/probe.py) ====================

type TimerCoordinator struct {
	mu          sync.Mutex
	generation  int64
	probeTimers map[string]*time.Timer
	miscTimers  []*time.Timer
}

func NewTimerCoordinator() *TimerCoordinator {
	return &TimerCoordinator{probeTimers: map[string]*time.Timer{}}
}

func (tc *TimerCoordinator) StopAll() {
	tc.mu.Lock()
	tc.generation++
	for k, t := range tc.probeTimers {
		t.Stop()
		delete(tc.probeTimers, k)
	}
	for _, t := range tc.miscTimers {
		t.Stop()
	}
	tc.miscTimers = nil
	tc.mu.Unlock()
}

func (tc *TimerCoordinator) ScheduleDelayedSearch(delay time.Duration, fn func()) {
	tc.mu.Lock()
	gen := tc.generation
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		tc.mu.Lock()
		valid := tc.generation == gen
		tc.mu.Unlock()
		if valid {
			fn()
		}
	})
	tc.miscTimers = append(tc.miscTimers, t)
	tc.mu.Unlock()
}

func (p *Plugin) scheduleDelayedSubscribeSearch(subID int64, scene string) float64 {
	// Random 3..5 minutes (180..300s) aligned with upstream _schedule_delayed_subscribe_search
	delaySec := 180.0 + rand.Float64()*120.0
	if p.testNoDelay {
		delaySec = 0.05
	}
	p.timers.ScheduleDelayedSearch(time.Duration(delaySec*float64(time.Second)), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_ = p.api.ForceSearchSubscribe(ctx, subID)
		p.recordAudit(ctx, scene, fmt.Sprintf("订阅 #%d", subID), "触发延迟补搜", fmt.Sprintf("延迟 %.1f 秒后执行单订阅搜索", delaySec))
	})
	return delaySec
}

func (p *Plugin) runPausedProbeCheck(ctx context.Context, cfg Config) int {
	if !cfg.PauseEnhancedEnabled {
		return 0
	}
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return 0
	}
	now := p.now()
	nowSec := float64(now.Unix())
	selected := map[string]bool{}
	for _, r := range cfg.PausedProbeReasons {
		if s := strings.TrimSpace(r); s != "" {
			selected[s] = true
		}
	}
	intervalSec := float64(cfg.PausedProbeIntervalHoursSafe()) * 3600
	scheduled := 0

	for _, sub := range subs {
		if !strings.EqualFold(sub.State, "S") || resolveSubscribeMediaType(sub) == MediaTypeUnknown {
			continue
		}
		if scheduled >= probeMaxCandidates {
			break
		}
		rec := p.getPauseRecord(ctx, sub.ID)
		if rec == nil {
			p.adoptExternalPause(ctx, sub, "外部暂停")
			rec = p.getPauseRecord(ctx, sub.ID)
		}
		if rec == nil || len(selected) == 0 {
			continue
		}
		task, _ := p.store.GetSubscribeTask(ctx, sub.ID)
		if task.PausedProbeScheduledRunAt > 0 {
			if task.PausedProbeScheduledRunAt <= nowSec {
				p.clearProbeSchedule(ctx, sub.ID, false)
			}
			continue
		}
		if !selected["all"] && !selected[rec.Reason] {
			continue
		}
		if cfg.PausedProbeMinPauseDays <= 0 {
			continue
		}
		if nowSec-rec.Since < float64(cfg.PausedProbeMinPauseDays)*86400 {
			continue
		}
		if task.PausedProbeLastScheduledAt > 0 && nowSec-task.PausedProbeLastScheduledAt < intervalSec {
			continue
		}
		if p.hasActiveDownloads(ctx, sub.ID) {
			continue
		}

		delaySec := float64(60 + rand.Intn(241)) // 60..300s inclusive
		if p.testNoDelay {
			delaySec = 0.05
		}
		runAt := nowSec + delaySec
		sid := strconv.FormatInt(sub.ID, 10)
		reasonCopy := rec.Reason
		subID := sub.ID
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			t := m[sid]
			t.PausedProbeLastScheduledAt = nowSec
			t.PausedProbeScheduledRunAt = runAt
			t.PausedProbeReason = reasonCopy
			m[sid] = t
			return true
		})

		p.timers.mu.Lock()
		gen := p.timers.generation
		if old, ok := p.timers.probeTimers[sid]; ok {
			old.Stop()
		}
		p.timers.probeTimers[sid] = time.AfterFunc(time.Duration(delaySec*float64(time.Second)), func() {
			p.executePausedProbe(subID, sid, gen)
		})
		p.timers.mu.Unlock()
		scheduled++
	}
	return scheduled
}

func (p *Plugin) executePausedProbe(subID int64, sid string, gen int64) {
	p.timers.mu.Lock()
	if gen != p.timers.generation {
		p.timers.mu.Unlock()
		return // stale generation: do not touch KV
	}
	delete(p.timers.probeTimers, sid)
	p.timers.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cfg := p.currentConfig()
	cleanupLast := false
	skip := false
	selected := map[string]bool{}
	for _, r := range cfg.PausedProbeReasons {
		if s := strings.TrimSpace(r); s != "" {
			selected[s] = true
		}
	}

	var sub *SubscribeRecord
	var rec *PauseRecord
	var task SubscribeTask
	switch {
	case !cfg.PauseEnhancedEnabled, len(selected) == 0, cfg.PausedProbeMinPauseDays <= 0:
		skip = true
		cleanupLast = true
	default:
		var err error
		sub, err = p.api.GetSubscribe(ctx, subID)
		if err != nil || sub == nil {
			skip = true
			cleanupLast = false
		} else if !strings.EqualFold(sub.State, "S") {
			skip = true
			cleanupLast = false
		} else {
			rec = p.getPauseRecord(ctx, subID)
			task, _ = p.store.GetSubscribeTask(ctx, subID)
			if rec == nil {
				skip = true
				cleanupLast = false
			} else if rec.Reason != task.PausedProbeReason || (!selected["all"] && !selected[rec.Reason]) {
				skip = true
				cleanupLast = true
			}
		}
	}

	if skip {
		p.clearProbeSchedule(ctx, subID, cleanupLast)
		return
	}
	_ = p.api.ForceSearchSubscribe(ctx, subID)
	p.recordAudit(ctx, "暂停补搜", formatSubscribe(sub), "执行低频补搜", fmt.Sprintf("暂停原因：%s", pauseReasonLabel(rec.Reason)))
	p.clearProbeSchedule(ctx, subID, false)
}

func (p *Plugin) findLastDownloadDate(ctx context.Context, sub *SubscribeRecord) *time.Time {
	if sub == nil || p.api == nil {
		return nil
	}
	rows, err := p.api.ListDownloadHistory(ctx, 200)
	if err != nil || len(rows) == 0 {
		return nil
	}
	mt := resolveSubscribeMediaType(sub)
	seasonStr := ""
	if mt == MediaTypeTV && sub.Season != nil {
		seasonStr = fmt.Sprintf("S%02d", *sub.Season)
	}
	var latest *time.Time
	for _, r := range rows {
		if normalizeMediaType(r.Type) != mt {
			continue
		}
		matched := false
		if sub.TMDBID > 0 && r.TMDBID == sub.TMDBID {
			matched = true
		} else if strings.EqualFold(strings.TrimSpace(r.Title), strings.TrimSpace(sub.Name)) {
			matched = true
		}
		if !matched {
			continue
		}
		if seasonStr != "" && r.Seasons != "" && !strings.EqualFold(strings.TrimSpace(r.Seasons), seasonStr) {
			continue
		}
		if dt, ok := parseDateTimeFlex(r.Date); ok {
			d := todayDate(dt)
			if latest == nil || d.After(*latest) {
				latest = &d
			}
		}
	}
	return latest
}
