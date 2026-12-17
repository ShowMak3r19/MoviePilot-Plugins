package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	timeoutManualReviewIgnoreHours = 24
	manualMissThreshold            = 2
	cleanupSnapshotTTLSeconds      = 36 * 3600
)

var reResourceIDParam = regexp.MustCompile(`(?i)(?:[?&]id=|/details/|/torrents?/|/t/)([A-Za-z0-9_-]+)`)

// ==================== 1. DeletesStore (shared/deletes.py) ====================

func resolveResourceIdentities(site, siteName, enclosure, pageURL string) []string {
	sitePart := strings.ToLower(strings.TrimSpace(firstNonEmpty(siteName, site)))
	resID := ""
	for _, rawURL := range []string{pageURL, enclosure} {
		if m := reResourceIDParam.FindStringSubmatch(rawURL); len(m) == 2 {
			resID = strings.TrimSpace(m[1])
			break
		}
	}
	if resID == "" {
		return nil
	}
	var ids []string
	if sitePart != "" {
		ids = appendUnique(ids, fmt.Sprintf("site:%s|%s", sitePart, resID))
	}
	for _, rawURL := range []string{pageURL, enclosure} {
		low := strings.ToLower(strings.TrimSpace(rawURL))
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
				ids = appendUnique(ids, fmt.Sprintf("host:%s|%s", strings.ToLower(u.Hostname()), resID))
			}
		}
	}
	return ids
}

func saveDeleteFingerprint(ctx context.Context, store *TaskStore, task TorrentTask, reason string, now time.Time) {
	hash := strings.ToLower(strings.TrimSpace(task.Hash))
	if store == nil || hash == "" {
		return
	}
	nowSec := float64(now.Unix())
	_ = store.UpdateDeletes(ctx, func(m map[string]DeleteRecord) bool {
		var prev DeleteRecord
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), hash) {
				prev = v
				delete(m, k)
				break
			}
		}
		var enclosures, pageURLs, identities []string
		for _, e := range append(prev.Enclosures, prev.Enclosure, task.Enclosure) {
			if s := strings.TrimSpace(e); s != "" {
				enclosures = appendUnique(enclosures, s)
			}
		}
		for _, u := range append(prev.PageURLs, prev.PageURL, task.PageURL) {
			if s := strings.TrimSpace(u); s != "" {
				pageURLs = appendUnique(pageURLs, s)
			}
		}
		for _, id := range prev.ResourceIdentities {
			identities = appendUnique(identities, id)
		}
		for _, id := range task.ResourceIdentities {
			identities = appendUnique(identities, id)
		}
		for _, id := range resolveResourceIdentities(prev.Site, prev.SiteName, prev.Enclosure, prev.PageURL) {
			identities = appendUnique(identities, id)
		}
		for _, id := range resolveResourceIdentities(task.Site, task.SiteName, task.Enclosure, task.PageURL) {
			identities = appendUnique(identities, id)
		}
		rec := DeleteRecord{
			Hash:               hash,
			SubscribeID:        task.SubscribeID,
			Site:               firstNonEmpty(task.Site, prev.Site),
			SiteName:           firstNonEmpty(task.SiteName, prev.SiteName),
			Enclosure:          firstNonEmpty(task.Enclosure, prev.Enclosure),
			PageURL:            firstNonEmpty(task.PageURL, prev.PageURL),
			Title:              firstNonEmpty(task.Title, prev.Title),
			Description:        firstNonEmpty(task.Description, prev.Description),
			Enclosures:         enclosures,
			PageURLs:           pageURLs,
			ResourceIdentities: identities,
			DeleteTime:         nowSec,
			DeleteType:         reason,
		}
		m[hash] = rec
		return true
	})
}

func matchDeleteFingerprint(ctx context.Context, store *TaskStore, hashes []string, site, siteName, enclosure, pageURL string, partial bool) (bool, *DeleteRecord) {
	if store == nil {
		return false, nil
	}
	all := store.ReadDeletes(ctx)
	if len(all) == 0 {
		return false, nil
	}
	// Layer 1: Exact info_hash match
	hashSet := map[string]bool{}
	for _, h := range hashes {
		if nh := strings.ToLower(strings.TrimSpace(h)); nh != "" {
			hashSet[nh] = true
		}
	}
	if len(hashSet) > 0 {
		for k, rec := range all {
			if hashSet[strings.ToLower(strings.TrimSpace(k))] || hashSet[strings.ToLower(strings.TrimSpace(rec.Hash))] {
				cp := rec
				return true, &cp
			}
		}
	}
	// Layer 2: Canonical resource identities intersection
	candIDs := map[string]bool{}
	for _, id := range resolveResourceIdentities(site, siteName, enclosure, pageURL) {
		candIDs[id] = true
	}
	if len(candIDs) > 0 {
		for _, rec := range all {
			for _, rid := range allEntryIdentities(rec) {
				if candIDs[rid] {
					cp := rec
					return true, &cp
				}
			}
		}
	}
	// Layer 3: Enclosure / PageURL bidirectional substring or exact match
	urlMatch := func(a, b string) bool {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		if a == "" || b == "" {
			return false
		}
		if partial {
			return strings.Contains(b, a) || strings.Contains(a, b)
		}
		return a == b
	}
	for _, rec := range all {
		if enclosure != "" {
			for _, e := range append(rec.Enclosures, rec.Enclosure) {
				if urlMatch(enclosure, e) {
					cp := rec
					return true, &cp
				}
			}
		}
		if pageURL != "" {
			for _, u := range append(rec.PageURLs, rec.PageURL) {
				if urlMatch(pageURL, u) {
					cp := rec
					return true, &cp
				}
			}
		}
	}
	return false, nil
}

func allEntryIdentities(rec DeleteRecord) []string {
	ids := append([]string(nil), rec.ResourceIdentities...)
	for _, id := range resolveResourceIdentities(rec.Site, rec.SiteName, rec.Enclosure, rec.PageURL) {
		ids = appendUnique(ids, id)
	}
	for _, e := range rec.Enclosures {
		for _, id := range resolveResourceIdentities(rec.Site, rec.SiteName, e, "") {
			ids = appendUnique(ids, id)
		}
	}
	for _, u := range rec.PageURLs {
		for _, id := range resolveResourceIdentities(rec.Site, rec.SiteName, "", u) {
			ids = appendUnique(ids, id)
		}
	}
	return ids
}

func cleanupExpiredDeletes(ctx context.Context, store *TaskStore, retentionHours int, now time.Time) int {
	if store == nil {
		return 0
	}
	cutoff := float64(now.Unix()) - float64(max(1, retentionHours))*3600
	removed := 0
	_ = store.UpdateDeletes(ctx, func(m map[string]DeleteRecord) bool {
		changed := false
		for k, rec := range m {
			if rec.DeleteTime > 0 && rec.DeleteTime < cutoff {
				delete(m, k)
				removed++
				changed = true
			}
		}
		return changed
	})
	return removed
}

// ==================== 2. DownloadMonitor & Timeout State Machine (download/monitor.py) ====================

func hashlessPendingKey(enclosure, pageURL, title string, now float64) string {
	seed := firstNonEmpty(enclosure, pageURL, title, fmt.Sprintf("%f", now))
	sum := sha1.Sum([]byte(seed))
	return "pending:" + hex.EncodeToString(sum[:])
}

func buildTimeoutScopeKey(sub *SubscribeRecord, episodes []int) string {
	if !isTVSub(sub) {
		return "movie"
	}
	seasonPart := "unknown"
	if s := subscribeSeason(sub); s != nil {
		seasonPart = strconv.Itoa(*s)
	}
	if len(episodes) == 0 {
		return fmt.Sprintf("tv:%s:unknown", seasonPart)
	}
	strs := make([]string, 0, len(episodes))
	seen := map[string]bool{}
	for _, e := range episodes {
		if e > 0 {
			es := strconv.Itoa(e)
			if !seen[es] {
				seen[es] = true
				strs = append(strs, es)
			}
		}
	}
	sort.Strings(strs)
	return fmt.Sprintf("tv:%s:%s", seasonPart, strings.Join(strs, ","))
}

func (p *Plugin) hasActiveDownloads(ctx context.Context, subID int64) bool {
	if subID <= 0 {
		return false
	}
	sid := strconv.FormatInt(subID, 10)
	nowSec := float64(p.now().Unix())
	hasActive := false
	droppedAll := false

	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok || len(t.DownloadPending) == 0 {
			return false
		}
		kept := map[string]DownloadPendingEntry{}
		dropped := false
		for k, entry := range t.DownloadPending {
			if strings.TrimSpace(entry.Hash) != "" {
				kept[k] = entry
				continue
			}
			if entry.StartedAt > 0 && nowSec-entry.StartedAt <= pendingGraceSeconds {
				kept[k] = entry
			} else {
				dropped = true
			}
		}
		hasActive = len(kept) > 0
		if !dropped {
			return false
		}
		if len(kept) == 0 {
			t.DownloadPending = nil
			droppedAll = true
		} else {
			t.DownloadPending = kept
		}
		m[sid] = t
		return true
	})

	if droppedAll {
		cfg := p.currentConfig()
		if sub, err := p.api.GetSubscribe(ctx, subID); err == nil && sub != nil {
			_, _ = p.clearPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载器长时间未确认任务", 0)
		}
	}
	return hasActive
}

func (p *Plugin) registerDownloadAdded(ctx context.Context, cfg Config, sub *SubscribeRecord, hash, downloader, title, desc, enclosure, pageURL, siteName string, episodes []int) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" || sub == nil || sub.ID <= 0 {
		return
	}
	nowSec := float64(p.now().Unix())
	sid := strconv.FormatInt(sub.ID, 10)
	if len(episodes) == 0 && isTVSub(sub) {
		episodes = parseTitleEpisodes(title + " " + desc)
	}
	ids := resolveResourceIdentities(siteName, siteName, enclosure, pageURL)

	// 1. Write/update torrents[hash]
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		if existing, ok := m[hash]; ok && existing.SubscribeID == sub.ID {
			if existing.Downloader == "" {
				existing.Downloader = downloader
			}
			if existing.Title == "" {
				existing.Title = title
			}
			m[hash] = existing
			return true
		}
		m[hash] = TorrentTask{
			Hash:               hash,
			SubscribeID:        sub.ID,
			Episodes:           normalizePositiveInts(episodes),
			Downloader:         downloader,
			Enclosure:          enclosure,
			PageURL:            pageURL,
			Title:              title,
			Description:        desc,
			BaselineProgress:   0,
			BaselineAt:         nowSec,
			QueueGraceSeconds:  0,
			LastTimeoutCheckAt: nowSec,
			Time:               nowSec,
			SiteName:           siteName,
			ResourceIdentities: ids,
		}
		return true
	})

	// 2. Confirm download_pending & add hash to torrent_task_hashes
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		t.TorrentTaskHashes = appendUnique(t.TorrentTaskHashes, hash)
		if cfg.PendingDownloadEnabled {
			if t.DownloadPending == nil {
				t.DownloadPending = map[string]DownloadPendingEntry{}
			}
			var base DownloadPendingEntry
			for k, v := range t.DownloadPending {
				if v.Hash == "" && ((enclosure != "" && v.Enclosure == enclosure) || (pageURL != "" && v.PageURL == pageURL)) {
					base = v
					delete(t.DownloadPending, k)
					break
				}
			}
			started := base.StartedAt
			if started <= 0 {
				started = nowSec
			}
			eps := normalizePositiveInts(episodes)
			if len(eps) == 0 {
				eps = base.Episodes
			}
			t.DownloadPending[hash] = DownloadPendingEntry{
				Hash:        hash,
				StartedAt:   started,
				Episodes:    eps,
				Downloader:  firstNonEmpty(downloader, base.Downloader),
				Enclosure:   firstNonEmpty(enclosure, base.Enclosure),
				PageURL:     firstNonEmpty(pageURL, base.PageURL),
				Title:       firstNonEmpty(title, base.Title),
				Description: firstNonEmpty(desc, base.Description),
			}
		}
		m[sid] = t
		return true
	})

	if cfg.PendingDownloadEnabled {
		_, _ = p.markPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载器已创建任务，等待整理入库", 0, "", false)
	}
}

func (p *Plugin) clearDownloadPendingHash(ctx context.Context, cfg Config, subID int64, hash string) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if subID <= 0 || hash == "" {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	hadPending := false
	remaining := 0
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok || len(t.DownloadPending) == 0 {
			return false
		}
		for k := range t.DownloadPending {
			if strings.EqualFold(k, hash) {
				delete(t.DownloadPending, k)
				hadPending = true
			}
		}
		remaining = len(t.DownloadPending)
		if remaining == 0 {
			t.DownloadPending = nil
		}
		m[sid] = t
		return hadPending
	})
	if hadPending && remaining == 0 {
		if sub, err := p.api.GetSubscribe(ctx, subID); err == nil && sub != nil {
			_, _ = p.clearPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载待定已清除", 0)
		}
	}
}

func (p *Plugin) cleanLocalTorrentTask(ctx context.Context, cfg Config, subID int64, hash string) {
	p.store.CleanTorrentTask(ctx, hash)
	p.clearDownloadPendingHash(ctx, cfg, subID, hash)
}

// evaluateTorrentState implements DownloadMonitor.check_torrent() exact 11-step state machine.
// Returns: "ok" | "ignored" | "delete_tracker" | "timeout" | "manual_review"
func (p *Plugin) evaluateTorrentState(ctx context.Context, cfg Config, info NormalizedTorrent, sub *SubscribeRecord) (action string, detail string) {
	// 1. Excluded tags (exempt from both tracker and timeout deletion)
	excludeTags := cfg.ExcludedTagList()
	for _, t := range info.Tags {
		for _, ex := range excludeTags {
			if strings.EqualFold(strings.TrimSpace(t), ex) {
				return "ignored", ""
			}
		}
	}

	// 2. Tracker response keyword regex/substring check
	if keywords := cfg.TrackerKeywordList(); len(keywords) > 0 && len(info.TrackerResponses) > 0 {
		for _, resp := range info.TrackerResponses {
			for _, kw := range keywords {
				matched := false
				if re, err := regexp.Compile("(?i)" + kw); err == nil {
					matched = re.MatchString(resp)
				} else {
					matched = strings.Contains(strings.ToLower(resp), strings.ToLower(kw))
				}
				if matched {
					return "delete_tracker", fmt.Sprintf("Tracker 响应命中关键字「%s」：%s", kw, resp)
				}
			}
		}
	}

	// 3. Completed check
	if info.Completed {
		return "ok", ""
	}

	nowSec := float64(p.now().Unix())
	hash := strings.ToLower(strings.TrimSpace(info.Hash))
	allTorrents := p.store.ReadTorrents(ctx)
	task, exists := allTorrents[hash]
	if !exists {
		_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
			m[hash] = TorrentTask{
				Hash:               hash,
				Downloader:         info.Downloader,
				Title:              info.Title,
				BaselineProgress:   info.Progress,
				BaselineAt:         nowSec,
				QueueGraceSeconds:  0,
				LastTimeoutCheckAt: nowSec,
				Time:               nowSec,
			}
			return true
		})
		return "ok", ""
	}

	subID := task.SubscribeID
	sid := strconv.FormatInt(subID, 10)
	scopeKey := buildTimeoutScopeKey(sub, task.Episodes)

	// 6. Progress threshold check
	diffPct := (info.Progress - task.BaselineProgress) * 100.0
	if diffPct >= float64(cfg.DownloadProgressThreshold) {
		_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
			t := m[hash]
			t.BaselineProgress = info.Progress
			t.BaselineAt = nowSec
			t.QueueGraceSeconds = 0
			t.LastTimeoutCheckAt = nowSec
			m[hash] = t
			return true
		})
		if subID > 0 {
			_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
				t, ok := m[sid]
				if !ok || t.TimeoutStates == nil {
					return false
				}
				if _, has := t.TimeoutStates[scopeKey]; !has {
					return false
				}
				delete(t.TimeoutStates, scopeKey)
				m[sid] = t
				return true
			})
		}
		return "ok", ""
	}

	// 7. Queue grace accumulation
	timeoutSec := float64(max(1, cfg.DownloadTimeoutMinutes)) * 60.0
	maxQueueGrace := timeoutSec * float64(max(0, cfg.DownloadQueueGraceMultiplier))
	lastChecked := task.LastTimeoutCheckAt
	if lastChecked <= 0 {
		lastChecked = task.BaselineAt
	}
	if lastChecked <= 0 {
		lastChecked = nowSec
	}
	interval := maxFloat(0, nowSec-lastChecked)
	queueGrace := clampFloat(task.QueueGraceSeconds, 0, maxQueueGrace)
	if info.QueueWaiting {
		queueGrace = minFloat(queueGrace+interval, maxQueueGrace)
	}
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		t := m[hash]
		t.QueueGraceSeconds = queueGrace
		t.LastTimeoutCheckAt = nowSec
		m[hash] = t
		return true
	})

	// 8. Effective elapsed time
	baselineAt := task.BaselineAt
	if baselineAt <= 0 {
		baselineAt = nowSec
	}
	elapsed := maxFloat(0, nowSec-baselineAt)
	effectiveElapsed := maxFloat(0, elapsed-queueGrace)
	if effectiveElapsed < timeoutSec {
		return "ok", ""
	}

	// 9. Manual review ignore window check
	if subID > 0 {
		if st, ok := p.store.GetSubscribeTask(ctx, subID); ok && st.TimeoutStates != nil {
			if scopeState, has := st.TimeoutStates[scopeKey]; has {
				if strings.EqualFold(scopeState.LastTorrentHash, hash) && scopeState.IgnoreUntil > nowSec {
					return "ignored", ""
				}
			}
		}
	}

	// 10. Scope-level retry counter
	retryLimit := cfg.DownloadRetryLimitSafe()
	retryWindowSec := maxFloat(24*3600, timeoutSec*float64(retryLimit))
	failCount := 1
	if subID > 0 {
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			t := m[sid]
			if t.TimeoutStates == nil {
				t.TimeoutStates = map[string]TimeoutScopeState{}
			}
			sc := t.TimeoutStates[scopeKey]
			if sc.WindowStart <= 0 || nowSec-sc.WindowStart > retryWindowSec {
				sc = TimeoutScopeState{WindowStart: nowSec}
			}
			sc.FailCount++
			sc.LastFailTime = nowSec
			sc.LastTorrentHash = hash
			failCount = sc.FailCount
			if failCount >= retryLimit {
				sc.IgnoreUntil = nowSec + timeoutManualReviewIgnoreHours*3600
			}
			t.TimeoutStates[scopeKey] = sc
			m[sid] = t
			return true
		})
	}

	reasonDetail := fmt.Sprintf("有效观察 %.0f 分钟内进度增长 %.1f%%（< %d%%，当前 %.1f%%，连续第 %d/%d 次）",
		effectiveElapsed/60.0, diffPct, cfg.DownloadProgressThreshold, info.Progress*100.0, failCount, retryLimit)

	// 11. Manual review vs Timeout deletion
	if failCount >= retryLimit {
		return "manual_review", reasonDetail
	}
	return "timeout", reasonDetail
}

// runDownloadTimeoutCheck implements DownloadMonitor.run_timeout_check() with batch downloader snapshot & tri-state manual delete detection.
func (p *Plugin) runDownloadTimeoutCheck(ctx context.Context, cfg Config) (checked, deleted, completedClean int) {
	torrents := p.store.ReadTorrents(ctx)
	if len(torrents) == 0 {
		return 0, 0, 0
	}
	dlSnapshots, dlErrors := p.api.ListDownloadersSnapshot(ctx)
	if dlErrors["*"] != nil {
		return 0, 0, 0
	}
	// Index live torrents by downloader -> hash and global hash
	byDL := map[string]map[string]NormalizedTorrent{}
	globalLive := map[string]NormalizedTorrent{}
	for dlName, list := range dlSnapshots {
		subMap := map[string]NormalizedTorrent{}
		for _, t := range list {
			subMap[t.Hash] = t
			globalLive[t.Hash] = t
		}
		byDL[dlName] = subMap
	}

	manualEnabled := cfg.DownloadMonitorEnabled && cfg.ManualDeleteListen
	searchedSubs := map[int64]bool{}

	for hash, task := range torrents {
		checked++
		normHash := strings.ToLower(strings.TrimSpace(hash))

		// Lookup torrent with tri-state presence (present: nil=indeterminate, true=found, false=confirmed absent)
		var liveInfo *NormalizedTorrent
		var present *bool
		if task.Downloader != "" {
			if _, hasErr := dlErrors[task.Downloader]; hasErr {
				present = nil
			} else if dlMap, ok := byDL[task.Downloader]; ok {
				if info, found := dlMap[normHash]; found {
					cp := info
					liveInfo = &cp
					tr := true
					present = &tr
				} else {
					fa := false
					present = &fa
				}
			}
		} else {
			if info, found := globalLive[normHash]; found {
				cp := info
				liveInfo = &cp
				tr := true
				present = &tr
			} else if len(dlErrors) == 0 && len(byDL) > 0 {
				fa := false
				present = &fa
			}
		}

		// Case 1: Present in downloader
		if liveInfo != nil {
			if task.MissingCount > 0 {
				_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
					if t, ok := m[hash]; ok && t.MissingCount > 0 {
						t.MissingCount = 0
						m[hash] = t
						return true
					}
					return false
				})
			}
			if liveInfo.Completed {
				p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
				completedClean++
				continue
			}
			if !cfg.DownloadMonitorEnabled {
				continue
			}
			var sub *SubscribeRecord
			if task.SubscribeID > 0 {
				sub, _ = p.api.GetSubscribe(ctx, task.SubscribeID)
			}
			action, detail := p.evaluateTorrentState(ctx, cfg, *liveInfo, sub)
			switch action {
			case "timeout", "delete_tracker":
				if sub != nil {
					searchAllowed := cfg.AutoSearchWhenDelete && !searchedSubs[sub.ID]
					if searchAllowed {
						searchedSubs[sub.ID] = true
					}
					p.handleTorrentDeleted(ctx, cfg, sub, normHash, action, detail, liveInfo.Downloader, true, searchAllowed)
					deleted++
				}
			case "manual_review":
				if sub != nil {
					p.recordAudit(ctx, "下载监控", formatSubscribe(sub), "连续超时转人工复核", detail)
					if cfg.Notify {
						p.notifyDownloadEvent(ctx, sub, &task, "timeout_manual_review", detail, 0, timeoutManualReviewIgnoreHours)
					}
				}
			}
			continue
		}

		// Case 2: Absent from downloader
		if present == nil || *present {
			continue // downloader unreachable -> indeterminate, do not bump missing_count
		}
		if !manualEnabled {
			p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
			continue
		}
		// Debounce 2 consecutive confirmed-absent polls
		missCount := 0
		_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
			if t, ok := m[hash]; ok {
				t.MissingCount++
				missCount = t.MissingCount
				m[hash] = t
				return true
			}
			return false
		})
		if missCount < manualMissThreshold {
			continue
		}
		var sub *SubscribeRecord
		if task.SubscribeID > 0 {
			sub, _ = p.api.GetSubscribe(ctx, task.SubscribeID)
		}
		if sub != nil && cfg.DownloadMonitorEnabled {
			searchAllowed := cfg.AutoSearchWhenDelete && !searchedSubs[sub.ID]
			if searchAllowed {
				searchedSubs[sub.ID] = true
			}
			p.handleTorrentDeleted(ctx, cfg, sub, normHash, "manual", "下载器中种子已被手动移除", task.Downloader, false, searchAllowed)
			deleted++
		} else {
			p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
		}
	}
	return checked, deleted, completedClean
}

// ==================== 3. TorrentCleanup Orchestration (download/cleanup.py) ====================

func (p *Plugin) handleTorrentDeleted(
	ctx context.Context,
	cfg Config,
	sub *SubscribeRecord,
	torrentHash, reason, reasonDetail, downloader string,
	deleteFromDownloader bool,
	searchEnabled bool,
) {
	allTorrents := p.store.ReadTorrents(ctx)
	task, hasTask := allTorrents[torrentHash]
	if !hasTask {
		task = TorrentTask{Hash: torrentHash, SubscribeID: sub.ID, Downloader: downloader}
	}

	// 1. Archive delete fingerprint BEFORE cleaning torrent task
	if cfg.DownloadMonitorEnabled && torrentHash != "" {
		saveDeleteFingerprint(ctx, p.store, task, reason, p.now())
	}

	// 2. Rollback subscription progress / completed episodes
	if sub != nil && sub.ID > 0 {
		if isTVSub(sub) && len(task.Episodes) > 0 {
			dropSet := intSliceToSet(task.Episodes)
			var kept []int
			for _, ep := range sub.CompletedEpisodes {
				if !dropSet[ep] {
					kept = append(kept, ep)
				}
			}
			_ = p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"completed_episodes": kept})
			_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
		} else if isMovieSub(sub) {
			_ = p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"completed_episodes": []int{}})
		}
	}

	// 3. Delete torrent + downloaded files from downloader
	if deleteFromDownloader && downloader != "" && torrentHash != "" {
		_, _ = p.api.DeleteTorrent(ctx, downloader, torrentHash, true)
	}

	// 4. Rollback best-version priority if applicable
	if sub != nil && sub.BestVersion {
		p.rollbackBestVersionPriority(ctx, sub, task.Enclosure)
	}

	// 5. Clean local task & release download_pending
	p.cleanLocalTorrentTask(ctx, cfg, sub.ID, torrentHash)

	// 6. Schedule delayed supplement search
	delaySec := 0.0
	if searchEnabled && sub != nil && sub.ID > 0 {
		delaySec = p.scheduleDelayedSubscribeSearch(sub.ID, "种子删除补搜")
	}

	// 7. Record audit & send NOTICE_DOWNLOAD
	p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "已删除种子("+downloadReasonLabel(reason)+")",
		firstNonEmpty(reasonDetail, task.Title, torrentHash))
	if cfg.Notify {
		p.notifyDownloadEvent(ctx, sub, &task, reason, reasonDetail, delaySec, 0)
	}
}

// ==================== 4. Post-Download Seconds-Level Interception (MP-Go Adaptation) ====================
// Because MP-Go v1.0.1 lacks synchronous pre-download ResourceSelection/ResourceSubmit plugin hooks,
// we perform seconds-level verification on newly added downloads for BOTH:
//   (a) skip_deletion (DeletesStore 3-layer fingerprint match)
//   (b) recognition_guard (RecognitionGuard rules + secondary recognition)

func (p *Plugin) postCheckNewDownload(ctx context.Context, cfg Config, sub *SubscribeRecord, task TorrentTask) bool {
	if sub == nil || task.Hash == "" {
		return false
	}
	// Mark evaluated so we never check the same hash twice
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		t, ok := m[task.Hash]
		if !ok || t.PostCheckEvaluated {
			return false
		}
		t.PostCheckEvaluated = true
		m[task.Hash] = t
		return true
	})

	// (A) Skip recently deleted resources
	if cfg.SkipDeletion && cfg.DownloadMonitorEnabled {
		if hit, rec := matchDeleteFingerprint(ctx, p.store, []string{task.Hash}, task.Site, task.SiteName, task.Enclosure, task.PageURL, true); hit {
			detail := fmt.Sprintf("事后秒级核验命中近期删除指纹（原删除原因：%s）", downloadReasonLabel(rec.DeleteType))
			p.handleTorrentDeleted(ctx, cfg, sub, task.Hash, "skip_deleted", detail, task.Downloader, true, cfg.AutoSearchWhenDelete)
			return true
		}
	}

	// (B) Recognition guard post-download verification
	if cfg.RecognitionGuardMode != "off" {
		mi, _ := p.api.FetchMediaInfo(ctx, sub)
		var eps []TMDBEpisode
		if isTVSub(sub) && isFullBestVersionSub(sub) && mi != nil && mi.TMDBID > 0 && subscribeSeason(sub) != nil {
			eps, _ = p.api.FetchTMDBEpisodes(ctx, mi.TMDBID, *subscribeSeason(sub), subscribeEpisodeGroup(sub))
		}
		cand := RecognitionCandidate{
			Title:       task.Title,
			Description: task.Description,
			SiteName:    task.SiteName,
			Enclosure:   task.Enclosure,
			PageURL:     task.PageURL,
			Episodes:    task.Episodes,
		}
		dec := p.recGuard.EvaluateSingle(ctx, cfg, sub, mi, eps, cand)
		p.recordAudit(ctx, "识别增强", formatSubscribe(sub), fmt.Sprintf("复核结果：%s (%s)", dec.FinalAction, dec.Code), dec.Reason)

		if cfg.Notify && cfg.RecognitionGuardNotify != "off" {
			p.notifyRecognitionDecision(ctx, cfg, sub, mi, cand, dec)
		}
		// Only delete when FinalAction is block/soft_block (audit mode rewrites FinalAction to observe!)
		if dec.FinalAction == "block" || dec.FinalAction == "soft_block" {
			detail := fmt.Sprintf("识别增强拦截（%s）：%s", dec.Code, dec.Reason)
			p.handleTorrentDeleted(ctx, cfg, sub, task.Hash, "recognition_guard", detail, task.Downloader, true, cfg.AutoSearchWhenDelete)
			return true
		}
	}
	return false
}

// ==================== 5. Subscription History & File Cleanup (cleanup/subscription.py) ====================

func cleanupSceneForSubscribe(sub *SubscribeRecord) (scene string, label string) {
	if isFullBestVersionSub(sub) {
		return "best_version", "洗版"
	}
	if isTVEpisodeBestVersionSub(sub) {
		return "best_version_episode", "分集洗版"
	}
	return "normal", "普通订阅"
}

func cleanupEnabledForSubscribe(cfg Config, sub *SubscribeRecord) (bool, string, string) {
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeUnknown {
		return false, "", ""
	}
	scope := cfg.SubscriptionCleanupHistoryType
	typeOK := scope == "all" || (scope == "movie" && mt == MediaTypeMovie) || (scope == "tv" && mt == MediaTypeTV)
	if !typeOK {
		return false, "", ""
	}
	scene, label := cleanupSceneForSubscribe(sub)
	for _, sc := range cfg.SubscriptionCleanupHistoryScenes {
		if sc == scene {
			return true, scene, label
		}
	}
	return false, "", ""
}

// handleDownloadStageHistoryCleanup implements Stage 1 (cleaning old source files & transfer records while snapshotting Stage 2).
func (p *Plugin) handleDownloadStageHistoryCleanup(ctx context.Context, cfg Config, sub *SubscribeRecord, torrentTitle string, torrentEps []int) {
	ok, scene, modeLabel := cleanupEnabledForSubscribe(cfg, sub)
	if !ok || sub == nil {
		return
	}
	mt := resolveSubscribeMediaType(sub)
	actualEps := normalizePositiveInts(torrentEps)
	if len(actualEps) == 0 && torrentTitle != "" {
		actualEps = parseTitleEpisodes(torrentTitle)
	}

	// Coverage check for Full-Season TV Best Version
	if mt == MediaTypeTV && scene == "best_version" {
		targetEps := targetEpisodeRange(sub)
		if len(actualEps) == 0 || len(targetEps) == 0 || !isIntSubset(targetEps, actualEps) {
			p.recordAudit(ctx, "订阅清理", formatSubscribe(sub), "跳过历史清理（覆盖校验未通过）",
				fmt.Sprintf("目标 %s vs 资源 %s", formatEpisodeListBrief(targetEps), formatEpisodeListBrief(actualEps)))
			if cfg.Notify {
				p.notifyCleanupSkipped(ctx, sub, torrentTitle, formatEpisodeListBrief(targetEps), formatEpisodeListBrief(actualEps))
			}
			return
		}
	}

	src, mediaID := subscribeMediaIdentity(sub)
	if src == "" || mediaID == "" {
		return
	}
	seasonStr := ""
	if mt == MediaTypeTV {
		if s := subscribeSeason(sub); s == nil {
			return
		} else {
			seasonStr = fmt.Sprintf("S%02d", *s)
		}
	}

	var targetEps []int
	if mt == MediaTypeTV && (scene == "normal" || scene == "best_version_episode") {
		if len(actualEps) == 0 {
			return // refuse to widen scope when episode cannot be identified
		}
		targetEps = actualEps
	}

	histories, err := p.api.ListTransferHistory(ctx, sub.Name, 100)
	if err != nil || len(histories) == 0 {
		return
	}
	var matched []TransferHistoryEntry
	for _, h := range histories {
		if sub.TMDBID > 0 && h.TMDBID > 0 && h.TMDBID != sub.TMDBID {
			continue
		}
		if normalizeMediaType(h.Type) != mt {
			continue
		}
		if seasonStr != "" && h.Seasons != "" && !strings.EqualFold(strings.TrimSpace(h.Seasons), seasonStr) {
			continue
		}
		if len(targetEps) > 0 {
			hEps := parseHistoryEpisodes(h.Episodes)
			if !intsIntersect(hEps, targetEps) {
				continue
			}
		}
		matched = append(matched, h)
	}
	if len(matched) == 0 {
		return
	}

	// Stage 1a: Persist Stage-2 cleanup snapshot FIRST
	epKey := "all"
	if len(targetEps) > 0 {
		parts := make([]string, len(targetEps))
		for i, e := range targetEps {
			parts[i] = strconv.Itoa(e)
		}
		epKey = strings.Join(parts, ",")
	}
	taskKey := strings.Join([]string{src, mediaID, mt, seasonStr, scene, epKey}, "|")
	snap := CleanupSnapshot{
		SubscribeID:    sub.ID,
		SubscribeDesc:  formatSubscribeDesc(sub),
		SubscribeImage: getSubscribeImage(sub, nil),
		Username:       sub.Username,
		MediaSource:    src,
		MediaID:        mediaID,
		Type:           mt,
		Season:         seasonStr,
		Scene:          scene,
		TargetEpisodes: targetEps,
		ModeLabel:      modeLabel,
		Histories:      matched,
		Time:           float64(p.now().Unix()),
	}
	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m[taskKey] = snap
		return true
	})

	// Stage 1b: Delete old source files & transfer records (keeping dest files until Stage 2 TransferComplete)
	var srcPaths []string
	for _, h := range matched {
		if h.Src != "" {
			srcPaths = append(srcPaths, h.Src)
		}
		if h.ID > 0 {
			_ = p.api.DeleteTransferHistory(ctx, h.ID, true, false)
		}
	}
	p.recordAudit(ctx, "订阅清理", formatSubscribe(sub), fmt.Sprintf("已清理 %d 条旧整理记录及源文件", len(matched)), modeLabel)
	if cfg.Notify {
		p.notifyCleanupStage(ctx, sub, snap, "source", len(matched), srcPaths)
	}
}

// handleTransferStageHistoryCleanup implements Stage 2: consumes matching cleanup snapshot and removes old dest library files.
func (p *Plugin) handleTransferStageHistoryCleanup(ctx context.Context, cfg Config, tmdbID int, mediaType string, season *int, epNum *int, destPath string) {
	if tmdbID <= 0 {
		return
	}
	mt := normalizeMediaType(mediaType)
	if mt == MediaTypeUnknown {
		return
	}
	seasonStr := ""
	if mt == MediaTypeTV && season != nil {
		seasonStr = fmt.Sprintf("S%02d", *season)
	}
	var eventEps []int
	if epNum != nil && *epNum > 0 {
		eventEps = []int{*epNum}
	} else if destPath != "" {
		eventEps = parsePathEpisodeNumbers(destPath)
	}
	nowSec := float64(p.now().Unix())
	mediaID := strconv.Itoa(tmdbID)

	var claimedKey string
	var claimed CleanupSnapshot
	found := false

	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		for k, snap := range m {
			if snap.MediaSource != "themoviedb" || snap.MediaID != mediaID {
				continue
			}
			if snap.Type != "" && snap.Type != mt {
				continue
			}
			if snap.Type == MediaTypeTV && snap.Season != "" && snap.Season != seasonStr {
				continue
			}
			if snap.Type == MediaTypeTV && (snap.Scene == "normal" || snap.Scene == "best_version_episode") && len(eventEps) == 0 {
				continue // file-level safety guard
			}
			if len(snap.TargetEpisodes) > 0 && !intsIntersect(snap.TargetEpisodes, eventEps) {
				continue
			}
			if snap.Time <= 0 || nowSec-snap.Time > cleanupSnapshotTTLSeconds {
				continue
			}
			// Partial episode consumption vs whole snapshot
			if (snap.Scene == "normal" || snap.Scene == "best_version_episode") && len(eventEps) > 0 {
				var consumed, remaining []TransferHistoryEntry
				for _, h := range snap.Histories {
					if intsIntersect(parseHistoryEpisodes(h.Episodes), eventEps) {
						consumed = append(consumed, h)
					} else {
						remaining = append(remaining, h)
					}
				}
				if len(consumed) > 0 && len(remaining) > 0 {
					claimed = snap
					claimed.Histories = consumed
					claimed.TargetEpisodes = eventEps
					snap.Histories = remaining
					m[k] = snap
					claimedKey = k
					found = true
					return true
				}
			}
			claimed = snap
			claimedKey = k
			delete(m, k)
			found = true
			return true
		}
		return false
	})

	if !found {
		return
	}
	var destPaths []string
	var failed []TransferHistoryEntry
	for _, h := range claimed.Histories {
		if h.Dest != "" {
			destPaths = append(destPaths, h.Dest)
		}
		if h.ID > 0 {
			if err := p.api.DeleteTransferHistory(ctx, h.ID, false, true); err != nil {
				failed = append(failed, h)
			}
		}
	}
	if len(failed) > 0 {
		// Restore failed subset atomically for next retry
		_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
			restored := claimed
			restored.Histories = failed
			m[claimedKey] = restored
			return true
		})
		return
	}
	p.recordAudit(ctx, "订阅清理", claimed.SubscribeDesc, fmt.Sprintf("已清理 %d 条旧媒体库文件", len(claimed.Histories)), claimed.ModeLabel)
	if cfg.Notify {
		p.notifyCleanupStage(ctx, nil, claimed, "dest", len(claimed.Histories), destPaths)
	}
}

func cleanupExpiredHistorySnapshots(ctx context.Context, store *TaskStore, now time.Time) int {
	if store == nil {
		return 0
	}
	nowSec := float64(now.Unix())
	removed := 0
	_ = store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		changed := false
		for k, snap := range m {
			if snap.Time <= 0 || nowSec-snap.Time > cleanupSnapshotTTLSeconds {
				delete(m, k)
				removed++
				changed = true
			}
		}
		return changed
	})
	return removed
}

func downloadReasonLabel(reason string) string {
	switch reason {
	case "timeout", "download_timeout":
		return "超时无进度"
	case "delete_tracker":
		return "Tracker 返回内容包含删除关键字"
	case "manual":
		return "订阅种子手动删除"
	case "skip_deleted":
		return "命中近期删除资源指纹"
	case "recognition_guard":
		return "识别增强风险拦截"
	case "timeout_manual_review":
		return "连续下载超时转人工复核"
	default:
		return nonEmptyOr(reason, "下载异常")
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
