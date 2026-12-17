package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ==================== 1. Completion Observation Timeout Manager (postcheck/timeout.py) ====================

func observationKindFromSignal(sig *CompletionSignal) string {
	if sig == nil {
		return ObsNone
	}
	if sig.Confidence == ConfidenceLow && equalStringSlice(sig.Signals, []string{"L:target_satisfied"}) {
		return ObsLowL
	}
	if sig.Confidence == ConfidenceLow && (equalStringSlice(sig.Signals, []string{"I:all_aired"}) || equalStringSlice(sig.Signals, []string{"I:cooldown"})) {
		return ObsLowI
	}
	if sig.Confidence == ConfidenceMedium && containsStrFold(sig.Signals, "L:target_satisfied") {
		return ObsMediumTargetComplete
	}
	if sig.Confidence == ConfidenceMedium {
		return ObsIMedium
	}
	if sig.Confidence == ConfidenceHigh {
		return ObsHighCompletion
	}
	if containsStrFold(sig.Signals, "M:mid_season") || (containsStrFold(sig.Signals, "F:unstable") && sig.VolatilityDirection == "down") {
		return ObsHardVeto
	}
	if containsStrFold(sig.Signals, "F:unstable") || !sig.Stable {
		return ObsUnstable
	}
	return ObsNone
}

func signalFromEvidence(ev CompletionEvidence) CompletionSignal {
	switch ev.ObservationKind {
	case ObsHardVeto:
		if ev.HardVeto != nil {
			return *ev.HardVeto
		}
	case ObsUnstable:
		if ev.UnstableSignal != nil {
			return *ev.UnstableSignal
		}
	case ObsMediumTargetComplete:
		if ev.TargetCompleteSignal != nil {
			return *ev.TargetCompleteSignal
		}
	case ObsHighCompletion:
		if ev.HighCompletion != nil {
			return *ev.HighCompletion
		}
	case ObsLowL:
		if ev.LocalSignal != nil {
			return *ev.LocalSignal
		}
	case ObsLowI:
		if ev.ILowSignal != nil {
			return *ev.ILowSignal
		}
	case ObsIMedium:
		if ev.ISignal != nil {
			return *ev.ISignal
		}
	}
	for _, s := range []*CompletionSignal{
		ev.HardVeto, ev.HighCompletion, ev.TargetCompleteSignal,
		ev.UnstableSignal, ev.LocalSignal, ev.ILowSignal, ev.ISignal,
	} {
		if s != nil {
			return *s
		}
	}
	return ev.PrimarySignal
}

func recordObservation(ctx context.Context, store *TaskStore, sub *SubscribeRecord, sig *CompletionSignal, totalEpisode int, now time.Time) {
	if store == nil || sub == nil || sub.ID <= 0 {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	nowSec := float64(now.Unix())
	_ = store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		if cur, exists := m[sid]; exists {
			if cur.Identity == nil || cur.Identity.Equals(ident) {
				return false // idempotent: never reset blocked_at on repeated vetoes
			}
		}
		rec := ObservationRecord{
			BlockedAt:       nowSec,
			ObservationKind: observationKindFromSignal(sig),
			TotalEpisode:    totalEpisode,
			Identity:        &ident,
			Reason:          "guard_veto",
		}
		if sig != nil {
			rec.Signals = append([]string(nil), sig.Signals...)
			rec.Confidence = sig.Confidence
			if sig.ScopeTotal > 0 {
				rec.TotalEpisode = sig.ScopeTotal
			}
			if sig.Reason != "" {
				rec.Reason = sig.Reason
			}
		}
		m[sid] = rec
		return true
	})
}

func clearObservation(ctx context.Context, store *TaskStore, subID int64) {
	if store == nil || subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
}

func recordReleaseToken(ctx context.Context, store *TaskStore, sub *SubscribeRecord, sig CompletionSignal, totalEpisode int, now time.Time) {
	if store == nil || sub == nil || sub.ID <= 0 {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	total := sig.ScopeTotal
	if total <= 0 {
		total = totalEpisode
	}
	_ = store.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		m[sid] = ReleaseTokenRecord{
			Signals:      append([]string(nil), sig.Signals...),
			Confidence:   sig.Confidence,
			TotalEpisode: total,
			ReleasedAt:   float64(now.Unix()),
			Identity:     &ident,
		}
		return true
	})
}

func clearReleaseToken(ctx context.Context, store *TaskStore, subID int64) {
	if store == nil || subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = store.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
}

// consumeReleaseToken always consumes (deletes) any stored token; returns true iff identity & signal match.
func consumeReleaseToken(ctx context.Context, store *TaskStore, sub *SubscribeRecord, sig CompletionSignal, totalEpisode int) bool {
	if store == nil || sub == nil || sub.ID <= 0 {
		return false
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	total := sig.ScopeTotal
	if total <= 0 {
		total = totalEpisode
	}
	matched := false
	_ = store.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		tok, ok := m[sid]
		if !ok {
			return false
		}
		delete(m, sid)
		if tok.Identity != nil && !tok.Identity.Equals(ident) {
			return true
		}
		if tok.Confidence == sig.Confidence && equalStringSlice(tok.Signals, sig.Signals) &&
			(tok.TotalEpisode == 0 || tok.TotalEpisode == total) {
			matched = true
		}
		return true
	})
	return matched
}

func sameObservationFamily(a, b ObservationRecord) bool {
	return a.ObservationKind == b.ObservationKind &&
		equalStringSlice(a.Signals, b.Signals) &&
		(a.TotalEpisode == 0 || b.TotalEpisode == 0 || a.TotalEpisode == b.TotalEpisode)
}

func isAllowedCompletionInTimeout(ev CompletionEvidence, sig CompletionSignal, mode string) bool {
	if sig.Completed && sig.Confidence == ConfidenceHigh {
		return true
	}
	if !sig.Completed || sig.Confidence != ConfidenceMedium {
		return false
	}
	if ev.ObservationKind == ObsMediumTargetComplete || containsStrFold(sig.Signals, "L:target_satisfied") {
		return mode == "balanced" || mode == "loose"
	}
	return ev.ObservationKind == ObsIMedium || ev.ISignal != nil
}

func effectiveObservationTimeout(ev CompletionEvidence, sig CompletionSignal, cfg Config) float64 {
	base := float64(max(1, cfg.TimeoutReleaseDays)) * 86400
	if cfg.TimeoutCadenceAcceleration && (ev.CadenceExpired || sig.CadenceExpired) {
		return base / 2.0
	}
	return base
}

// checkObservation executes the complete upstream CompletionTimeoutManager.check_observation state machine.
func checkObservation(ctx context.Context, store *TaskStore, sub *SubscribeRecord, ev CompletionEvidence, cfg Config, now time.Time) CompletionObservationDecision {
	mode := cfg.CompletionGuardMode
	if sub == nil || sub.ID <= 0 {
		return CompletionObservationDecision{Action: "release_guard", Reason: "订阅无效", ExitPending: true}
	}
	if mode == "off" {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "完成守卫已关闭", ExitPending: true}
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	nowSec := float64(now.Unix())

	allBlocks := store.ReadBlocks(ctx)
	rec, hasRec := allBlocks[sid]
	if hasRec && rec.Identity != nil && !rec.Identity.Equals(ident) {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		hasRec = false
		rec = ObservationRecord{}
	}

	sig := signalFromEvidence(ev)
	curTotal := ev.ScopeTotal
	if curTotal <= 0 {
		curTotal = sig.ScopeTotal
	}
	if curTotal <= 0 {
		curTotal = sub.TotalEpisode
	}

	kind := ev.ObservationKind
	if kind == "" {
		kind = observationKindFromSignal(&sig)
	}
	snap := ObservationRecord{
		BlockedAt:       nowSec,
		ObservationKind: kind,
		Signals:         append([]string(nil), sig.Signals...),
		Confidence:      sig.Confidence,
		TotalEpisode:    curTotal,
		Reason:          nonEmptyOr(sig.Reason, "guard_veto"),
		Identity:        &ident,
	}
	if ev.HardVeto != nil {
		snap.ObservationKind = ObsHardVeto
		snap.Signals = append([]string(nil), ev.HardVeto.Signals...)
		snap.Confidence = ev.HardVeto.Confidence
		snap.Reason = nonEmptyOr(ev.HardVeto.Reason, "guard_veto")
	}

	writeObs := func(resetTimer bool) ObservationRecord {
		var saved ObservationRecord
		_ = store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
			next := snap
			if !resetTimer {
				if cur, ok := m[sid]; ok && cur.BlockedAt > 0 {
					next.BlockedAt = cur.BlockedAt
				}
			}
			m[sid] = next
			saved = next
			return true
		})
		return saved
	}

	recParseable := hasRec && rec.ObservationKind != ""

	// 1. Episode growth immediately releases guard observation
	if recParseable && rec.TotalEpisode > 0 && curTotal > 0 && curTotal > rec.TotalEpisode {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "观察期间目标总集数增长", ExitPending: true}
	}

	// 2. Hard veto / Unstable: always hold
	if snap.ObservationKind == ObsHardVeto || snap.ObservationKind == ObsUnstable {
		reset := !recParseable || !sameObservationFamily(rec, snap)
		writeObs(reset)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
	}

	// 3. Already allowed completion
	if isAllowedCompletionInTimeout(ev, sig, mode) {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "allow_complete", Reason: "信号确认完结", ExitPending: true}
	}

	// 4. Medium target complete (only reaches here under strict mode)
	if snap.ObservationKind == ObsMediumTargetComplete {
		reset := !recParseable || !sameObservationFamily(rec, snap)
		saved := writeObs(reset)
		clearReleaseToken(ctx, store, sub.ID)
		effTimeout := effectiveObservationTimeout(ev, sig, cfg)
		if nowSec-saved.BlockedAt <= effTimeout {
			return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
		}
		clearObservation(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "完成前观察到期", ExitPending: true}
	}

	// 5. Low-confidence observation (low_l or low_i)
	if snap.ObservationKind == ObsLowL || snap.ObservationKind == ObsLowI {
		reset := false
		if !hasRec || !recParseable {
			reset = true
		} else if sameObservationFamily(rec, snap) {
			reset = false
		} else if rec.ObservationKind == ObsLowI && snap.ObservationKind == ObsLowI {
			// I-family switching inherits observation timer
			reset = false
		} else {
			reset = true
		}
		saved := writeObs(reset)
		clearReleaseToken(ctx, store, sub.ID)
		effTimeout := effectiveObservationTimeout(ev, sig, cfg)
		if nowSec-saved.BlockedAt <= effTimeout {
			return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
		}
		recordReleaseToken(ctx, store, sub, sig, curTotal, now)
		clearObservation(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_with_token", Reason: "完成前观察到期", ExitPending: true, WriteReleaseToken: true}
	}

	// 6. No completion signal observation
	if !hasRec {
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "完成前观察记录缺失", ExitPending: true}
	}
	if !recParseable {
		writeObs(true)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
	}
	clearReleaseToken(ctx, store, sub.ID)
	effTimeout := effectiveObservationTimeout(ev, sig, cfg)
	if nowSec-rec.BlockedAt <= effTimeout {
		return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
	}
	clearObservation(ctx, store, sub.ID)
	return CompletionObservationDecision{Action: "release_guard", Reason: "完成前观察到期", ExitPending: true}
}

// ==================== 2. Completion Verifier & Rebuilder (postcheck/verifier.py & rebuilder.py) ====================

func snapshotKey(snap CompletionSnapshot) string {
	sn := ""
	if snap.Season != nil {
		sn = strconv.Itoa(*snap.Season)
	}
	return strings.Join([]string{snap.MediaSource, snap.MediaID, sn, snap.EpisodeGroupID}, "|")
}

func formatSnapshotLabel(snap CompletionSnapshot) string {
	name := ""
	if snap.SubscribeConfig != nil {
		if n, ok := snap.SubscribeConfig["name"].(string); ok {
			name = strings.TrimSpace(n)
		}
	}
	if name == "" {
		name = fmt.Sprintf("%s:%s", snap.MediaSource, snap.MediaID)
	}
	if snap.Season != nil {
		return fmt.Sprintf("%s S%d", name, *snap.Season)
	}
	return name
}

func extractSubscribeConfigForSnapshot(sub *SubscribeRecord) map[string]any {
	if sub == nil {
		return map[string]any{}
	}
	src, id := subscribeMediaIdentity(sub)
	m := map[string]any{
		"name":              sub.Name,
		"year":              sub.Year,
		"media_source":      src,
		"media_id":          id,
		"tmdbid":            sub.TMDBID,
		"type":              resolveSubscribeMediaType(sub),
		"best_version":      sub.BestVersion,
		"best_version_full": sub.BestVersionFull,
	}
	if sub.Season != nil {
		m["season"] = *sub.Season
	}
	if eg := subscribeEpisodeGroup(sub); eg != "" {
		m["episode_group"] = eg
	}
	if sub.Keyword != "" {
		m["keyword"] = sub.Keyword
	}
	if sub.SavePath != "" {
		m["save_path"] = sub.SavePath
	}
	if len(sub.Sites) > 0 {
		m["sites"] = sub.Sites
	}
	if sub.Downloader != "" {
		m["downloader"] = sub.Downloader
	}
	if sub.Filter != "" {
		m["filter"] = sub.Filter
	}
	if len(sub.FilterGroups) > 0 {
		m["filter_groups"] = sub.FilterGroups
	}
	if sub.Include != "" {
		m["include"] = sub.Include
	}
	if sub.Exclude != "" {
		m["exclude"] = sub.Exclude
	}
	if sub.Quality != "" {
		m["quality"] = sub.Quality
	}
	if sub.Resolution != "" {
		m["resolution"] = sub.Resolution
	}
	if sub.Effect != "" {
		m["effect"] = sub.Effect
	}
	if sub.SearchIMDBID {
		m["search_imdbid"] = true
	}
	if sub.CustomWords != "" {
		m["custom_words"] = sub.CustomWords
	}
	if sub.MediaCategory != "" {
		m["media_category"] = sub.MediaCategory
	}
	return m
}

func saveCompletionSnapshot(ctx context.Context, store *TaskStore, sub *SubscribeRecord, mi *MediaInfo, scopeSource string, now time.Time) {
	if store == nil || sub == nil || !isTVSub(sub) {
		return
	}
	tmdbID := subscribeTMDBID(sub)
	if tmdbID <= 0 {
		return
	}
	src, id := subscribeMediaIdentity(sub)
	if scopeSource == "" {
		scopeSource = "main_season"
		if subscribeEpisodeGroup(sub) != "" {
			scopeSource = "episode_group"
		}
	}
	snap := CompletionSnapshot{
		MediaSource:       src,
		MediaID:           id,
		Season:            subscribeSeason(sub),
		EpisodeGroupID:    subscribeEpisodeGroup(sub),
		ScopeSource:       scopeSource,
		TotalAtCompletion: sub.TotalEpisode,
		CompletedAt:       float64(now.Unix()),
		SubscribeImage:    getSubscribeImage(sub, mi),
		SubscribeConfig:   extractSubscribeConfigForSnapshot(sub),
	}
	key := snapshotKey(snap)
	_ = store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		kept := make([]CompletionSnapshot, 0, len(list)+1)
		for _, item := range list {
			if snapshotKey(item) != key {
				kept = append(kept, item)
			}
		}
		kept = append(kept, snap)
		return kept, true
	})
}

func cleanupExpiredSnapshots(ctx context.Context, store *TaskStore, retentionDays int, now time.Time) int {
	if store == nil {
		return 0
	}
	retentionSec := float64(max(1, retentionDays)) * 86400
	nowSec := float64(now.Unix())
	removed := 0
	_ = store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		kept := make([]CompletionSnapshot, 0, len(list))
		for _, item := range list {
			if item.CompletedAt > 0 && nowSec-item.CompletedAt > retentionSec {
				removed++
				continue
			}
			kept = append(kept, item)
		}
		return kept, removed > 0
	})
	return removed
}

func resolveRebuildMode(ctx context.Context, api HostAPI, snap CompletionSnapshot) (bestVersion bool, bestVersionFull bool) {
	defBV, defBVF := false, false
	if api != nil {
		defBV, defBVF = api.GetDefaultTVSubscribeMode(ctx)
	}
	if !defBVF {
		return defBV, false
	}
	snapBV := parseFlexBool(snap.SubscribeConfig, "best_version", false)
	snapBVF := parseFlexBool(snap.SubscribeConfig, "best_version_full", false)
	if snapBV && !snapBVF {
		return true, false
	}
	return false, false
}

func isValidRebuiltSubscribe(sub *SubscribeRecord, snap CompletionSnapshot, reqStart, reqTotal int, wantBV bool) bool {
	if sub == nil {
		return false
	}
	src, id := subscribeMediaIdentity(sub)
	if src != snap.MediaSource || id != snap.MediaID {
		return false
	}
	if subscribeEpisodeGroup(sub) != snap.EpisodeGroupID {
		return false
	}
	if snap.Season != nil && (sub.Season == nil || *sub.Season != *snap.Season) {
		return false
	}
	if sub.BestVersion != wantBV || sub.BestVersionFull {
		return false
	}
	actualStart := sub.StartEpisode
	if actualStart <= 0 {
		actualStart = 1
	}
	return actualStart <= reqStart && sub.TotalEpisode >= reqTotal
}

// runCompletionVerifyAll mirrors CompletionVerifier.verify_all().
func (p *Plugin) runCompletionVerifyAll(ctx context.Context, cfg Config) (checked int, rebuilt int) {
	now := p.now()
	cleanupExpiredSnapshots(ctx, p.store, cfg.VerifyRetentionDays, now)
	snaps := p.store.ReadSnapshots(ctx)
	if len(snaps) == 0 {
		return 0, 0
	}
	existingSubs, _ := p.api.ListAllSubscribes(ctx)
	removeKeys := map[string]bool{}

	for _, snap := range snaps {
		if snap.MediaSource != "themoviedb" || snap.Season == nil {
			continue
		}
		tmdbID, err := strconv.Atoi(snap.MediaID)
		if err != nil || tmdbID <= 0 {
			continue
		}
		checked++
		eps, err := p.api.FetchTMDBEpisodes(ctx, tmdbID, *snap.Season, snap.EpisodeGroupID)
		if err != nil || len(eps) == 0 {
			continue
		}
		curTotal := len(eps)
		if curTotal <= snap.TotalAtCompletion {
			continue
		}
		// Match existing subscriptions for same (source, id, season, episode_group)
		var matched []*SubscribeRecord
		for _, s := range existingSubs {
			src, id := subscribeMediaIdentity(s)
			if src == snap.MediaSource && id == snap.MediaID &&
				subscribeEpisodeGroup(s) == snap.EpisodeGroupID &&
				((s.Season == nil && snap.Season == nil) || (s.Season != nil && snap.Season != nil && *s.Season == *snap.Season)) {
				matched = append(matched, s)
			}
		}

		removedFullBV := false
		var fullBV []*SubscribeRecord
		for _, s := range matched {
			if isFullBestVersionSub(s) {
				fullBV = append(fullBV, s)
			}
		}
		wantBV, _ := resolveRebuildMode(ctx, p.api, snap)
		reqStart := snap.TotalAtCompletion + 1
		if len(fullBV) > 0 {
			for _, s := range fullBV {
				_ = p.api.DeleteSubscribe(ctx, s.ID)
				removedFullBV = true
			}
		} else {
			alreadyCovered := false
			for _, s := range matched {
				if s.TotalEpisode >= curTotal && isValidRebuiltSubscribe(s, snap, reqStart, curTotal, wantBV) {
					alreadyCovered = true
					break
				}
			}
			if alreadyCovered {
				removeKeys[snapshotKey(snap)] = true
				continue
			}
			if len(matched) > 0 {
				// Normal or episode best-version already exists but hasn't reached curTotal; keep snapshot.
				continue
			}
		}

		// Rebuild subscription for added episodes
		payload := map[string]any{}
		for k, v := range snap.SubscribeConfig {
			switch k {
			case "id", "media_source", "media_id", "best_version", "best_version_full":
				continue
			default:
				payload[k] = v
			}
		}
		payload["type"] = MediaTypeTV
		payload["tmdbid"] = tmdbID
		payload["season"] = *snap.Season
		if snap.EpisodeGroupID != "" {
			payload["episode_group"] = snap.EpisodeGroupID
		}
		payload["best_version"] = wantBV
		payload["best_version_full"] = false
		payload["manual_total_episode"] = false
		payload["start_episode"] = reqStart
		payload["total_episode"] = curTotal
		payload["lack_episode"] = curTotal - snap.TotalAtCompletion
		payload["state"] = "N"
		payload["username"] = pluginName

		newID, cerr := p.api.CreateSubscribe(ctx, payload)
		if cerr != nil {
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(snap), "重建失败", cerr.Error())
			continue
		}
		if newID > 0 {
			if created, gerr := p.api.GetSubscribe(ctx, newID); gerr == nil && created != nil {
				if !isValidRebuiltSubscribe(created, snap, reqStart, curTotal, wantBV) {
					continue
				}
			}
		}
		rebuilt++
		removeKeys[snapshotKey(snap)] = true
		actionText := "已自动重建订阅"
		if removedFullBV {
			actionText = "已移除旧洗版订阅并重建订阅"
		}
		p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(snap), actionText,
			fmt.Sprintf("TMDB 增集 %d→%d（新订阅 #%d）", snap.TotalAtCompletion, curTotal, newID))
		if cfg.Notify {
			p.notifyPostcheckRebuild(ctx, snap, curTotal, removedFullBV)
		}
	}

	if len(removeKeys) > 0 {
		_ = p.store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
			kept := make([]CompletionSnapshot, 0, len(list))
			for _, item := range list {
				if !removeKeys[snapshotKey(item)] {
					kept = append(kept, item)
				}
			}
			return kept, len(kept) != len(list)
		})
	}
	return checked, rebuilt
}
