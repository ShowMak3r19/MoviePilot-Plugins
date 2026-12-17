package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ==================== 1. BestVersionOrchestrator (best_version/orchestrator.py) ====================

func bestVersionTypeMatches(mediaType, bestVersionType string) bool {
	if mediaType == MediaTypeUnknown || bestVersionType == "no" {
		return false
	}
	switch bestVersionType {
	case "all":
		return true
	case "movie":
		return mediaType == MediaTypeMovie
	case "tv", "tv_episode":
		return mediaType == MediaTypeTV
	default:
		return false
	}
}

func isFullPackDownloadHistory(row DownloadHistoryRow, totalEpisode int) bool {
	if totalEpisode <= 0 {
		return false
	}
	text := strings.TrimSpace(row.TorrentName + " " + row.TorrentDesc)
	if text == "" {
		return false
	}
	if eps := parseTitleEpisodes(text); len(eps) == totalEpisode {
		return true
	}
	n := strconv.Itoa(totalEpisode)
	for _, pat := range []string{
		fmt.Sprintf(`(?i)全\s*%s\s*集`, n),
		fmt.Sprintf(`(?i)complete\s*%s\s*(?:episodes?|eps?)`, n),
		fmt.Sprintf(`(?i)%s\s*(?:episodes?|eps?)\s*complete`, n),
	} {
		if re, err := regexp.Compile(pat); err == nil && re.MatchString(text) {
			return true
		}
	}
	return false
}

func (p *Plugin) relatedNonPackDownloadHistories(ctx context.Context, sub *SubscribeRecord) ([]DownloadHistoryRow, error) {
	if sub == nil || p.api == nil {
		return nil, nil
	}
	rows, err := p.api.ListDownloadHistory(ctx, 200)
	if err != nil {
		return nil, err
	}
	mt := resolveSubscribeMediaType(sub)
	subDate, hasSubDate := parseDateTimeFlex(sub.Date)
	subSeasonStr := ""
	if mt == MediaTypeTV && sub.Season != nil {
		subSeasonStr = fmt.Sprintf("S%02d", *sub.Season)
	}
	epGroup := subscribeEpisodeGroup(sub)
	var out []DownloadHistoryRow
	for _, r := range rows {
		if normalizeMediaType(r.Type) != mt {
			continue
		}
		// Match by source JSON if present, else by TMDBID/title + season
		matched := false
		if noteMap, ok := r.Note.(map[string]any); ok {
			if srcStr, ok := noteMap["source"].(string); ok && strings.HasPrefix(srcStr, "Subscribe|") {
				var srcObj map[string]any
				if json.Unmarshal([]byte(strings.TrimPrefix(srcStr, "Subscribe|")), &srcObj) == nil {
					if int64(parseFlexInt(srcObj, "id", 0)) == sub.ID {
						matched = true
					}
				}
			}
		}
		if !matched {
			if sub.TMDBID > 0 && r.TMDBID == sub.TMDBID {
				matched = true
			} else if strings.EqualFold(strings.TrimSpace(r.Title), strings.TrimSpace(sub.Name)) {
				matched = true
			}
		}
		if !matched {
			continue
		}
		if hasSubDate {
			if hDate, ok := parseDateTimeFlex(r.Date); ok && !hDate.After(subDate) {
				continue
			}
		}
		if mt == MediaTypeTV {
			if subSeasonStr != "" && r.Seasons != "" && !strings.EqualFold(strings.TrimSpace(r.Seasons), subSeasonStr) {
				continue
			}
			if epGroup != "" && r.EpisodeGroup != "" && r.EpisodeGroup != epGroup {
				continue
			}
			if isFullPackDownloadHistory(r, sub.TotalEpisode) {
				continue
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// startBestVersionOnComplete mirrors BestVersionOrchestrator.start_best_version().
func (p *Plugin) startBestVersionOnComplete(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo) {
	if sub == nil || sub.BestVersion {
		return
	}
	mt := resolveSubscribeMediaType(sub)
	if !bestVersionTypeMatches(mt, cfg.BestVersionType) {
		return
	}
	// Movie top-priority skip & priority inheritance
	if mt == MediaTypeMovie && sub.CurrentPriority >= 100 {
		p.recordAudit(ctx, "订阅洗版", formatSubscribeDesc(sub), "已达顶档跳过洗版", "current_priority >= 100")
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 已达顶档，跳过洗版订阅", formatSubscribeDesc(sub)), "跳过洗版", "", false, 0)
		}
		return
	}
	// tv_episode multi-episode download gate
	if cfg.BestVersionType == "tv_episode" && mt == MediaTypeTV {
		dls, err := p.relatedNonPackDownloadHistories(ctx, sub)
		if err != nil || len(dls) <= 1 {
			return
		}
	}

	payload := map[string]any{
		"name":                 sub.Name,
		"year":                 sub.Year,
		"type":                 mt,
		"tmdbid":               sub.TMDBID,
		"doubanid":             sub.DoubanID,
		"imdbid":               sub.IMDBID,
		"bangumiid":            sub.BangumiID,
		"best_version":         true,
		"manual_total_episode": false,
		"state":                "N",
	}
	if mt == MediaTypeTV {
		payload["best_version_full"] = true
		if sub.Season != nil {
			payload["season"] = *sub.Season
		}
		if eg := subscribeEpisodeGroup(sub); eg != "" {
			payload["episode_group"] = eg
		}
	} else {
		payload["current_priority"] = sub.CurrentPriority
	}
	if sub.SavePath != "" {
		payload["save_path"] = sub.SavePath
	}
	if len(sub.Sites) > 0 {
		payload["sites"] = sub.Sites
	}
	if sub.Filter != "" {
		payload["filter"] = sub.Filter
	}
	if len(sub.FilterGroups) > 0 {
		payload["filter_groups"] = sub.FilterGroups
	}

	newID, err := p.api.CreateSubscribe(ctx, payload)
	if err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribeDesc(sub), "创建洗版订阅失败", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 添加洗版订阅失败", formatSubscribeDesc(sub)), err.Error(), "请检查订阅创建错误", true, 0)
		}
		return
	}
	p.recordAudit(ctx, "订阅洗版", formatSubscribeDesc(sub), fmt.Sprintf("已添加洗版订阅 (#%d)", newID), "普通订阅完成后自动开启洗版")
	if cfg.Notify {
		p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 已添加洗版订阅", formatSubscribeDesc(sub)), fmt.Sprintf("新订阅 #%d", newID), "", false, 0)
	}
}

// ==================== 2. BestVersionConverter (best_version/converter.py) ====================

func (p *Plugin) convertEpisodeBestVersionToFullIfReady(ctx context.Context, cfg Config, sub *SubscribeRecord, trigger string) bool {
	if !cfg.BestVersionEpisodeToFull || !isTVEpisodeBestVersionSub(sub) || sub == nil || sub.ID <= 0 {
		return false
	}
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	if sub.TotalEpisode < start {
		return false
	}
	target := targetEpisodeRange(sub)
	if len(target) == 0 {
		return false
	}
	if p.hasActiveDownloads(ctx, sub.ID) {
		return false
	}
	exists, existing, missing, err := p.api.CheckMediaExists(ctx, sub)
	if err != nil || !exists || len(missing) > 0 || !isIntSubset(target, existing) {
		return false
	}
	epHists, err := p.relatedNonPackDownloadHistories(ctx, sub)
	if err != nil {
		return false // abort on error, retry next round
	}
	fullPriority := sub.CurrentPriority
	if len(epHists) > 1 {
		fullPriority = 0
	}
	mi, _ := p.api.FetchMediaInfo(ctx, sub)

	// Step 1: Save completion snapshot (for postcheck episode-growth verifier)
	saveCompletionSnapshot(ctx, p.store, sub, mi, "", p.now())

	// Step 2: Archive original episode best-version subscription to history
	if err := p.api.ArchiveSubscribeHistory(ctx, sub); err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集归档失败", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 转为全集洗版订阅失败", formatSubscribeDescWithMedia(sub, mi)), err.Error(), "请检查订阅状态", true, 0)
		}
		return false
	}

	// Step 3: In-place patch preserving subscribe ID, completed_episodes & episode_priority
	patch := map[string]any{
		"best_version":         true,
		"best_version_full":    true,
		"manual_total_episode": false,
		"current_priority":     fullPriority,
		"state":                "N",
		"username":             pluginName,
	}
	if err := p.api.UpdateSubscribe(ctx, sub.ID, patch); err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集更新失败（保留原订阅）", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 转为全集洗版订阅失败", formatSubscribeDescWithMedia(sub, mi)), err.Error(), "请检查订阅状态", true, 0)
		}
		return false
	}

	// Step 4: Clean plugin tasks (non-fatal)
	p.store.ClearTasks(ctx, sub.ID)

	// Step 5: Audit & Notify
	p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集洗版成功", fmt.Sprintf("触发来源：%s，优先级基线=%d", trigger, fullPriority))
	if cfg.Notify {
		p.notifyBestVersion(ctx, sub, mi,
			fmt.Sprintf("%s 分集洗版集数已符合目标集数，已从分集洗版转为全集洗版订阅", formatSubscribeDescWithMedia(sub, mi)),
			"已转为全集洗版", "", false, 0)
	}
	return true
}

// ==================== 3. PriorityManager & Periodic BestVersion Check (best_version/priority.py) ====================

func (p *Plugin) capturePriorityBaseline(ctx context.Context, sub *SubscribeRecord, enclosure string, episodes []int, contributedPri int) {
	if sub == nil || !sub.BestVersion || strings.TrimSpace(enclosure) == "" {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	eps := normalizePositiveInts(episodes)
	if len(eps) == 0 && isTVSub(sub) {
		eps = targetEpisodeRange(sub)
	}
	epBase := map[string]int{}
	for _, ep := range eps {
		k := strconv.Itoa(ep)
		epBase[k] = sub.EpisodePriority[k]
	}
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		if t.PriorityBaselines == nil {
			t.PriorityBaselines = map[string]PriorityBaseline{}
		}
		t.PriorityBaselines[enclosure] = PriorityBaseline{
			EpisodePriorityBaseline: epBase,
			ContributedPriority:     contributedPri,
			CurrentPriorityBaseline: sub.CurrentPriority,
		}
		m[sid] = t
		return true
	})
}

func (p *Plugin) rollbackBestVersionPriority(ctx context.Context, sub *SubscribeRecord, enclosure string) {
	if sub == nil || sub.ID <= 0 || !sub.BestVersion {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	task, ok := p.store.GetSubscribeTask(ctx, sub.ID)
	if !ok {
		return
	}
	var base *PriorityBaseline
	byEnclosure := false
	if enclosure != "" && task.PriorityBaselines != nil {
		if b, exists := task.PriorityBaselines[enclosure]; exists {
			cp := b
			base = &cp
			byEnclosure = true
		}
	}
	if base == nil && task.PriorityBaseline != nil {
		cp := *task.PriorityBaseline
		base = &cp
	}
	if base == nil {
		return
	}

	patch := map[string]any{}
	if isTVSub(sub) {
		epPri := map[string]int{}
		for k, v := range sub.EpisodePriority {
			epPri[k] = v
		}
		changedEp := false
		for epKey, oldVal := range base.EpisodePriorityBaseline {
			if !byEnclosure || epPri[epKey] == base.ContributedPriority {
				epPri[epKey] = oldVal
				changedEp = true
			}
		}
		if changedEp {
			patch["episode_priority"] = epPri
		}
		if isFullBestVersionSub(sub) && (!byEnclosure || sub.CurrentPriority == base.ContributedPriority) {
			patch["current_priority"] = base.CurrentPriorityBaseline
		}
	} else if !byEnclosure || sub.CurrentPriority == base.ContributedPriority {
		patch["current_priority"] = base.CurrentPriorityBaseline
	}
	if len(patch) > 0 {
		_ = p.api.UpdateSubscribe(ctx, sub.ID, patch)
		if isTVSub(sub) {
			_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
		}
	}
	if byEnclosure {
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			t, exists := m[sid]
			if !exists || t.PriorityBaselines == nil {
				return false
			}
			delete(t.PriorityBaselines, enclosure)
			m[sid] = t
			return true
		})
	}
}

func (p *Plugin) backfillExistingEpisodes(ctx context.Context, sub *SubscribeRecord) (updated bool, filledCount int) {
	if !isTVEpisodeBestVersionSub(sub) || sub == nil || sub.ID <= 0 || sub.TotalEpisode <= 0 {
		return false, 0
	}
	_, existing, _, err := p.api.CheckMediaExists(ctx, sub)
	if err != nil {
		existing = nil
	}
	unionSet := map[int]bool{}
	for _, ep := range existing {
		if ep >= 1 && ep <= sub.TotalEpisode {
			unionSet[ep] = true
		}
	}
	for ep := range subscribeDownloadedEpisodes(sub) {
		if ep >= 1 && ep <= sub.TotalEpisode {
			unionSet[ep] = true
		}
	}
	if len(unionSet) == 0 {
		return false, 0
	}
	epPri := map[string]int{}
	for k, v := range sub.EpisodePriority {
		epPri[k] = v
	}
	for ep := range unionSet {
		k := strconv.Itoa(ep)
		if epPri[k] < 100 {
			epPri[k] = 100
			filledCount++
		}
	}
	if filledCount == 0 {
		return false, 0
	}
	if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"episode_priority": epPri}); err != nil {
		return false, 0
	}
	_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
	return true, filledCount
}

func (p *Plugin) runBackfillNow(ctx context.Context, cfg Config) (scanned, updated, skipped, filled int) {
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return 0, 0, 0, 0
	}
	for _, sub := range subs {
		st := strings.ToUpper(strings.TrimSpace(sub.State))
		if (st != "N" && st != "R" && st != "P") || resolveSubscribeMediaType(sub) == MediaTypeUnknown || !sub.BestVersion {
			continue
		}
		scanned++
		if !isTVEpisodeBestVersionSub(sub) {
			skipped++
			continue
		}
		if ok, cnt := p.backfillExistingEpisodes(ctx, sub); ok {
			updated++
			filled += cnt
		}
	}
	p.recordAudit(ctx, "订阅洗版", "存量回填", fmt.Sprintf("扫描 %d，回填 %d，跳过 %d", scanned, updated, skipped), fmt.Sprintf("累计补写 %d 集顶档优先级", filled))
	if cfg.Notify {
		p.notifyMaintenanceBackfill(ctx, scanned, updated, skipped, filled)
	}
	return scanned, updated, skipped, filled
}

func (p *Plugin) markBestVersionComplete(ctx context.Context, sub *SubscribeRecord) error {
	if sub == nil || sub.ID <= 0 {
		return nil
	}
	if isTVEpisodeBestVersionSub(sub) {
		target := targetEpisodeRange(sub)
		if len(target) == 0 {
			return nil
		}
		epPri := map[string]int{}
		for k, v := range sub.EpisodePriority {
			epPri[k] = v
		}
		for _, ep := range target {
			epPri[strconv.Itoa(ep)] = 100
		}
		if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"episode_priority": epPri}); err != nil {
			return err
		}
		_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
		return nil
	}
	return p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"current_priority": 100})
}

func (p *Plugin) runBestVersionCheck(ctx context.Context, cfg Config) (checked, converted, completed int) {
	if cfg.BestVersionType == "no" {
		return 0, 0, 0
	}
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return 0, 0, 0
	}
	now := p.now()
	nowSec := float64(now.Unix())
	torrents := p.store.ReadTorrents(ctx)

	for _, sub := range subs {
		st := strings.ToUpper(strings.TrimSpace(sub.State))
		if (st != "N" && st != "R" && st != "P") || !sub.BestVersion || resolveSubscribeMediaType(sub) == MediaTypeUnknown {
			continue
		}
		checked++
		if isTVEpisodeBestVersionSub(sub) {
			if p.convertEpisodeBestVersionToFullIfReady(ctx, cfg, sub, "洗版巡检") {
				converted++
				continue
			}
			// Check episode best-version remaining days (>=)
			if cfg.BestVersionEpisodeRemainingDays > 0 && !p.hasActiveDownloads(ctx, sub.ID) {
				target := targetEpisodeRange(sub)
				exists, existing, missing, err := p.api.CheckMediaExists(ctx, sub)
				if err == nil && exists && len(missing) == 0 && len(target) > 0 && isIntSubset(target, existing) {
					if baseTime, ok := parseDateTimeFlex(firstNonEmpty(sub.LastUpdate, sub.Date)); ok {
						if now.Sub(baseTime).Seconds() >= float64(cfg.BestVersionEpisodeRemainingDays)*86400 {
							if err := p.markBestVersionComplete(ctx, sub); err == nil {
								completed++
								p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集洗版超时标记完成",
									fmt.Sprintf("已达时限 %d 天", cfg.BestVersionEpisodeRemainingDays))
								if cfg.Notify {
									p.notifyBestVersion(ctx, sub, nil,
										fmt.Sprintf("%s 分集洗版超过时限（%d天），已标记洗版优先级为完成", formatSubscribe(sub), cfg.BestVersionEpisodeRemainingDays),
										"已标记洗版完成", "", false, cfg.BestVersionEpisodeRemainingDays)
								}
							}
						}
					}
				}
			}
			continue
		}

		if isFullBestVersionSub(sub) {
			days := cfg.BestVersionTVRemainingDays
			if isMovieSub(sub) {
				days = cfg.BestVersionMovieRemainingDays
			}
			if days <= 0 {
				continue
			}
			sid := strconv.FormatInt(sub.ID, 10)
			anchor := nowSec
			_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
				t := m[sid]
				if t.BestVersionAnchor > 0 {
					anchor = t.BestVersionAnchor
					return false
				}
				t.BestVersionAnchor = nowSec
				m[sid] = t
				return true
			})
			lastActivity := anchor
			for _, tt := range torrents {
				if tt.SubscribeID == sub.ID && tt.Time > lastActivity {
					lastActivity = tt.Time
				}
			}
			if nowSec-lastActivity > float64(days)*86400 {
				if err := p.markBestVersionComplete(ctx, sub); err == nil {
					completed++
					p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "洗版超时标记完成", fmt.Sprintf("已达时限 %d 天", days))
					if cfg.Notify {
						p.notifyBestVersion(ctx, sub, nil,
							fmt.Sprintf("%s 洗版超过时限（%d天），已标记洗版优先级为完成", formatSubscribe(sub), days),
							"已标记洗版完成", "", false, days)
					}
				}
			}
		}
	}
	return checked, converted, completed
}
