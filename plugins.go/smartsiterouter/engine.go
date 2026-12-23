package main

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

// TickStats 汇总单次巡检结果。
type TickStats struct {
	TotalSubs             int
	ManagedSubs           int
	ChasingSubs           int
	OldSubs               int
	FeedTorrents          int
	ColdProbes            int
	VerifiedMatches       int
	ChangesApplied        int
	ChangesPlanned        int
	RuleDegradesApplied   int
	RuleDegradesPlanned   int
	RuleRestoresApplied   int
	SkippedUnhealthySites []string
	Errors                []string
}

var (
	reSeasonRangeEp = regexp.MustCompile(`(?i)\bS(\d{1,2})\s*E(\d{1,3})\s*[-~]\s*E?(\d{1,3})\b`)
	reSeasonEp      = regexp.MustCompile(`(?i)\bS(\d{1,2})\s*E(\d{1,3})\b`)
	reSeasonOnly    = regexp.MustCompile(`(?i)\bS(\d{1,2})\b`)
	reEpRange       = regexp.MustCompile(`(?i)(?:\bEP?|第)\s*(\d{1,3})\s*[-~至到]\s*(?:EP?)?(\d{1,3})\s*(?:集|话)?\b`)
	reEpSingle      = regexp.MustCompile(`(?i)(?:\bEP\s*(\d{1,3})\b|第\s*(\d{1,3})\s*(?:集|话))`)
	reYear4         = regexp.MustCompile(`\b((?:19|20)\d{2})\b`)
	reCompletePack  = regexp.MustCompile(`(?i)(?:complete|全\s*\d*\s*(?:集|话)|合集)`)
	reNormStrip     = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

// ResolveTiers 按配置将所有启用站点归入三档梯队。
func ResolveTiers(sites []SiteInfo, cfg Config) *TierResolution {
	res := &TierResolution{
		ByID: map[int64]SiteInfo{},
	}
	t1Tokens := toLowerSet(webui.SplitCSV(cfg.Tier1Sites))
	t2Tokens := toLowerSet(webui.SplitCSV(cfg.Tier2Sites))

	sorted := append([]SiteInfo(nil), sites...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Pri != sorted[j].Pri {
			return sorted[i].Pri < sorted[j].Pri
		}
		return sorted[i].ID < sorted[j].ID
	})

	for _, s := range sorted {
		if !s.IsActive || s.ID <= 0 {
			continue
		}
		res.AllActive = append(res.AllActive, s)
		res.ByID[s.ID] = s
		switch {
		case matchSiteTokens(s, t1Tokens):
			res.Tier1IDs = append(res.Tier1IDs, s.ID)
		case matchSiteTokens(s, t2Tokens):
			res.Tier2IDs = append(res.Tier2IDs, s.ID)
		default:
			res.Tier3IDs = append(res.Tier3IDs, s.ID)
		}
	}
	res.Tier2Set = append(append([]int64(nil), res.Tier1IDs...), res.Tier2IDs...)
	return res
}

func matchSiteTokens(s SiteInfo, tokens map[string]bool) bool {
	if len(tokens) == 0 {
		return false
	}
	idStr := strconv.FormatInt(s.ID, 10)
	dom := strings.ToLower(strings.TrimSpace(s.Domain))
	name := strings.ToLower(strings.TrimSpace(s.Name))
	if tokens[idStr] || (dom != "" && tokens[dom]) || (name != "" && tokens[name]) {
		return true
	}
	for tok := range tokens {
		if tok == "" {
			continue
		}
		if dom != "" && (strings.HasSuffix(dom, "."+tok) || strings.Contains(dom, tok)) {
			return true
		}
		if name != "" && strings.Contains(name, tok) {
			return true
		}
	}
	return false
}

// ClassifySubscribeMode 根据 TMDB 元数据判定订阅处于「追新态」还是「老资源态」。
func ClassifySubscribeMode(sub *SubscribeRecord, meta *MediaMeta, cfg Config, now time.Time) (RouteMode, string) {
	mt := normalizeMediaType(sub.Type)
	today := now.UTC()

	if mt == "电影" {
		if meta != nil {
			if dt, ok := parseFlexDate(meta.ReleaseDate); ok {
				ageDays := int(today.Sub(dt).Hours() / 24)
				if ageDays > cfg.OldMovieDays {
					return ModeOld, fmt.Sprintf("上映已 %d 天 (>%d天)", ageDays, cfg.OldMovieDays)
				}
				return ModeChasing, fmt.Sprintf("新上映/待上映电影 (%s)", meta.ReleaseDate)
			}
		}
		if y, err := strconv.Atoi(extractYearStr(sub.Year)); err == nil && y > 1900 {
			if now.Year()-y >= 2 {
				return ModeOld, fmt.Sprintf("老片年份 %d", y)
			}
		}
		return ModeChasing, "新片追新"
	}

	// 剧集判定
	if meta != nil {
		st := strings.ToLower(strings.TrimSpace(meta.Status))
		ended := st == "ended" || st == "canceled" || st == "cancelled"
		hasNext := strings.TrimSpace(meta.NextAirDate) != ""
		refDate := nonEmptyOr(meta.SeasonLastAirDate, meta.LastAirDate)
		if ended && !hasNext && refDate != "" {
			if dt, ok := parseFlexDate(refDate); ok {
				ageDays := int(today.Sub(dt).Hours() / 24)
				if ageDays > cfg.OldTVDays {
					return ModeOld, fmt.Sprintf("已完结 %d 天 (>%d天)", ageDays, cfg.OldTVDays)
				}
				return ModeChasing, fmt.Sprintf("近期完结 %d 天内 (%s)", ageDays, refDate)
			}
		}
		if !ended {
			return ModeChasing, fmt.Sprintf("连载追新 (%s)", nonEmptyOr(meta.Status, "在播"))
		}
		if refDate != "" {
			return ModeChasing, fmt.Sprintf("在追季 (%s)", refDate)
		}
	}
	if y, err := strconv.Atoi(extractYearStr(sub.Year)); err == nil && y > 1900 {
		if now.Year()-y >= 3 {
			return ModeOld, fmt.Sprintf("早期剧集 %d（无TMDB详情兜底）", y)
		}
	}
	return ModeChasing, "剧集追新"
}

// EvaluateChasingTier 计算追新订阅的目标梯队与下次升级时间。
// 支持「尊重原站点池上限」：若有效站点池内无 Tier 2 站点（如日番 [观众,青蛙]），满 Tier 1 等待后直接放开至有效站点池，不空等 Tier 2。
func EvaluateChasingTier(
	rec *RouteRecord,
	sub *SubscribeRecord,
	cfg Config,
	tiers *TierResolution,
	effPool []int64,
	now time.Time,
) (TierLevel, int64, string) {
	if rec.ManualOverrideTier >= Tier1 && rec.ManualOverrideTier <= Tier3 {
		return rec.ManualOverrideTier, 0, fmt.Sprintf("手动指定 %s", rec.ManualOverrideTier.Label())
	}

	// 检查有效站点池约束：若有效池不含 Tier 1，直接保持原池不干预
	origPoolLimited := len(effPool) > 0 && tiers != nil
	hasPoolT2 := true
	if origPoolLimited {
		poolT1 := intersectSiteIDs(tiers.Tier1IDs, effPool)
		poolT2 := intersectSiteIDs(tiers.Tier2IDs, effPool)
		poolT3 := intersectSiteIDs(tiers.Tier3IDs, effPool)
		if len(poolT1) == 0 {
			return Tier3, 0, "原站点池不含观众站，保持原站点池"
		}
		if len(poolT2) == 0 && len(poolT3) == 0 {
			return Tier1, 0, "原站点池仅含观众站，保持不变"
		}
		hasPoolT2 = len(poolT2) > 0
	}

	nowUnix := now.Unix()
	t1Sec := int64(math.Round(cfg.Tier1WaitHours * 3600))
	t2Sec := int64(math.Round(cfg.Tier2WaitHours * 3600))
	graceSec := int64(cfg.MinTier1GraceMinutes) * 60
	subCreated := parseSubscribeCreatedUnix(sub.Date)

	// 清理已完成或在途下载的 Watch
	if len(rec.Watches) > 0 && normalizeMediaType(sub.Type) == "电视剧" {
		doneSet := make(map[int]bool, len(sub.CompletedEpisodes)+len(sub.InFlightEpisodes))
		for _, ep := range sub.CompletedEpisodes {
			doneSet[ep] = true
		}
		for _, ep := range sub.InFlightEpisodes {
			doneSet[ep] = true
		}
		for k, w := range rec.Watches {
			if w == nil {
				delete(rec.Watches, k)
				continue
			}
			if w.Episode > 0 && doneSet[w.Episode] {
				delete(rec.Watches, k)
			}
		}
		// 若全季无缺集也清空整季 Watch
		if sub.LackEpisode == 0 && len(sub.CompletedEpisodes) > 0 {
			delete(rec.Watches, "season")
		}
	}

	if len(rec.Watches) == 0 {
		return Tier1, 0, "等待他站出现合规资源（保持观众站）"
	}

	bestTier := Tier1
	var earliestNext int64
	var notes []string

	keys := make([]string, 0, len(rec.Watches))
	for k := range rec.Watches {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		w := rec.Watches[k]
		if w == nil {
			continue
		}
		earliest := minPositiveInt64(w.Tier2FirstSeen, w.Tier3FirstSeen)
		if earliest == 0 {
			continue
		}

		t1ReadyAt := earliest + t1Sec
		if subCreated > 0 && graceSec > 0 && t1ReadyAt < subCreated+graceSec {
			t1ReadyAt = subCreated + graceSec
		}

		nextLabel := "Tier2"
		if origPoolLimited && !hasPoolT2 {
			nextLabel = "原站点池"
		}
		if nowUnix < t1ReadyAt {
			rem := formatRemaining(t1ReadyAt - nowUnix)
			src := nonEmptyOr(w.Tier2Site, w.Tier3Site)
			notes = append(notes, fmt.Sprintf("%s 已见于[%s]，距升 %s 还剩 %s", watchLabel(w), src, nextLabel, rem))
			if earliestNext == 0 || t1ReadyAt < earliestNext {
				earliestNext = t1ReadyAt
			}
			continue
		}

		// 若原站点池内无 Tier 2 站点（例如日番 [观众,青蛙]），满 Tier 1 后直接升回原站点池
		if origPoolLimited && !hasPoolT2 && w.Tier3FirstSeen > 0 {
			notes = append(notes, fmt.Sprintf("%s 已升回原站点池[%s]", watchLabel(w), w.Tier3Site))
			if Tier3 > bestTier {
				bestTier = Tier3
			}
			continue
		}

		// 已满 Tier 1 等待期：进入 Tier 2
		if w.Tier2EnteredAt == 0 {
			w.Tier2EnteredAt = nowUnix
		}
		tierForWatch := Tier2

		if w.Tier3FirstSeen > 0 {
			if !cfg.StrictTwoStage && w.Tier2FirstSeen == 0 {
				tierForWatch = Tier3
				notes = append(notes, fmt.Sprintf("%s 仅 Tier3[%s] 有源，已跳升全站", watchLabel(w), w.Tier3Site))
			} else {
				t2Base := maxInt64(w.Tier2EnteredAt, w.Tier3FirstSeen)
				t2ReadyAt := t2Base + t2Sec
				if nowUnix >= t2ReadyAt {
					tierForWatch = Tier3
					notes = append(notes, fmt.Sprintf("%s 等待 Tier2 满期，已升至全站[%s]", watchLabel(w), w.Tier3Site))
				} else {
					rem := formatRemaining(t2ReadyAt - nowUnix)
					notes = append(notes, fmt.Sprintf("%s 处 Tier2，距升全站还剩 %s", watchLabel(w), rem))
					if earliestNext == 0 || t2ReadyAt < earliestNext {
						earliestNext = t2ReadyAt
					}
				}
			}
		} else {
			notes = append(notes, fmt.Sprintf("%s 已升至 Tier2[%s]", watchLabel(w), w.Tier2Site))
		}

		if tierForWatch > bestTier {
			bestTier = tierForWatch
		}
	}

	note := "等待他站出现合规资源（保持观众站）"
	if len(notes) > 0 {
		if len(notes) > 2 {
			note = strings.Join(notes[:2], "；") + fmt.Sprintf(" 等%d项", len(notes))
		} else {
			note = strings.Join(notes, "；")
		}
	}
	return bestTier, earliestNext, note
}

// RunTick 执行完整的一轮巡检（站点流扫描 + 冷启动探测 + L1 验真 + 状态推进 + 老资源管理）。
func (p *Plugin) RunTick(ctx context.Context, scanFeeds bool) (TickStats, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	stats := TickStats{}
	cfg := p.currentConfig()
	now := p.now()

	sites, err := p.api.ListSites(ctx)
	if err != nil {
		return stats, fmt.Errorf("获取站点列表失败: %w", err)
	}
	tiers := ResolveTiers(sites, cfg)
	if len(tiers.Tier1IDs) == 0 {
		return stats, fmt.Errorf("未匹配到任何 Tier 1 站点（当前配置: %s）", cfg.Tier1Sites)
	}

	subs, err := p.api.ListSubscribes(ctx)
	if err != nil {
		return stats, fmt.Errorf("获取订阅列表失败: %w", err)
	}
	stats.TotalSubs = len(subs)

	globalGroups, _ := p.api.GetSubscribeFilterRuleGroups(ctx)
	profiles, _ := p.api.GetFilterProfiles(ctx)
	catRules, _ := p.api.GetSubscribeCategoryRules(ctx)
	minSeedersProfileReady := hasEnabledPreFilterProfile(profiles, cfg.OldMinSeedersProfile)

	excludeIDs := toLowerSet(webui.SplitCSV(cfg.ExcludeSubIDs))
	excludeKWs := webui.SplitCSV(cfg.ExcludeKeywords)

	// 1. 过滤需要纳管的活跃订阅
	eligible := make([]*SubscribeRecord, 0, len(subs))
	activeIDSet := make(map[string]bool, len(subs))
	for _, s := range subs {
		if s == nil || s.ID <= 0 {
			continue
		}
		activeIDSet[strconv.FormatInt(s.ID, 10)] = true
		if !isEligibleSubscribe(s, cfg, excludeIDs, excludeKWs) {
			continue
		}
		eligible = append(eligible, s)
	}
	stats.ManagedSubs = len(eligible)

	// 2. 并发拉取/读取 TMDB 元数据（先命中 KV 缓存，过期才回源）
	metaCache := p.store.ReadMetaCache(ctx)
	metas := p.resolveMetasConcurrent(ctx, eligible, metaCache, now)

	// 3. 分类新老订阅
	chasingSubs := make([]*SubscribeRecord, 0, len(eligible))
	subModes := make(map[int64]RouteMode, len(eligible))
	subModeReasons := make(map[int64]string, len(eligible))
	for _, s := range eligible {
		mode, reason := ClassifySubscribeMode(s, metas[s.ID], cfg, now)
		subModes[s.ID] = mode
		subModeReasons[s.ID] = reason
		if mode == ModeChasing {
			stats.ChasingSubs++
			chasingSubs = append(chasingSubs, s)
		} else {
			stats.OldSubs++
		}
	}

	// 4. 并发扫描站点首页最新流（开启规则降级时顺带覆盖 Tier 1 观众站，共 O(7) 请求，3 并发约 2 秒完成）
	type taggedTorrent struct {
		Tier TierLevel
		Site SiteInfo
		Tor  TorrentResource
	}
	var feedPool []taggedTorrent
	unhealthySites := map[int64]bool{}
	if scanFeeds && (len(chasingSubs) > 0 || (cfg.RuleFallbackEnabled && len(eligible) > 0)) {
		// 先查询 MP 实时站点健康/熔断快照，对已熔断或濒临熔断站点主动退让，避免补刀推爆熔断及穿透 /site/resource RSS 兜底
		statByDomain := map[string]SiteStatistic{}
		if siteStats, serr := p.api.GetSiteStatistics(ctx); serr == nil {
			for _, st := range siteStats {
				if key := normalizeSiteDomainKey(st.Domain); key != "" {
					statByDomain[key] = st
				}
			}
		}

		var candidateSites []int64
		if cfg.RuleFallbackEnabled {
			candidateSites = append(candidateSites, tiers.Tier1IDs...)
		}
		candidateSites = append(candidateSites, tiers.Tier2IDs...)
		candidateSites = append(candidateSites, tiers.Tier3IDs...)
		scanTargets := make([]int64, 0, len(candidateSites))
		for _, sid := range candidateSites {
			sInfo := tiers.ByID[sid]
			if st, ok := statByDomain[normalizeSiteDomainKey(sInfo.Domain)]; ok {
				if st.CircuitOpen {
					unhealthySites[sid] = true
					stats.SkippedUnhealthySites = append(stats.SkippedUnhealthySites, fmt.Sprintf("%s(熔断)", nonEmptyOr(sInfo.Name, sInfo.Domain)))
					continue
				}
				if cfg.UnhealthyFailThreshold > 0 && st.ConsecutiveFails >= cfg.UnhealthyFailThreshold {
					unhealthySites[sid] = true
					stats.SkippedUnhealthySites = append(stats.SkippedUnhealthySites, fmt.Sprintf("%s(连败%d次)", nonEmptyOr(sInfo.Name, sInfo.Domain), st.ConsecutiveFails))
					continue
				}
			}
			scanTargets = append(scanTargets, sid)
		}
		sort.Strings(stats.SkippedUnhealthySites)

		var feedMu sync.Mutex
		sem := make(chan struct{}, 3)
		var wg sync.WaitGroup
		for _, sid := range scanTargets {
			wg.Add(1)
			go func(siteID int64) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				tLevel := tiers.TierOfSite(siteID)
				sInfo := tiers.ByID[siteID]
				items, ferr := p.api.FetchSiteResources(ctx, siteID, "")
				if ferr != nil {
					feedMu.Lock()
					unhealthySites[siteID] = true
					stats.Errors = append(stats.Errors, fmt.Sprintf("扫描[%s]失败: %v", sInfo.Name, ferr))
					feedMu.Unlock()
					return
				}
				if len(items) == 0 {
					// 首页返回空通常意味着超时或已熔断跳过，本轮冷启动不再重复打该站
					feedMu.Lock()
					unhealthySites[siteID] = true
					feedMu.Unlock()
					return
				}
				local := make([]taggedTorrent, 0, len(items))
				for _, it := range items {
					if it.SiteID == 0 {
						it.SiteID = siteID
					}
					if it.SiteName == "" {
						it.SiteName = sInfo.Name
					}
					if it.SiteDomain == "" {
						it.SiteDomain = sInfo.Domain
					}
					local = append(local, taggedTorrent{Tier: tLevel, Site: sInfo, Tor: it})
				}
				feedMu.Lock()
				feedPool = append(feedPool, local...)
				feedMu.Unlock()
			}(sid)
		}
		wg.Wait()
		stats.FeedTorrents = len(feedPool)
	}

	// 5. 加载持久化路由表并并发预拉所需订阅的 MP 决策历史（纯本机零站点请求）
	routes := p.store.ReadRoutes(ctx)
	routesDirty := false
	for sidStr := range routes {
		if !activeIDSet[sidStr] {
			delete(routes, sidStr)
			routesDirty = true
		}
	}

	effectiveRuleDryRun := cfg.DryRun || cfg.RuleFallbackDryRun
	relaxSet := cfg.RuleRelaxFieldSet()
	var needDecisionIDs []int64
	for _, s := range eligible {
		sidStr := strconv.FormatInt(s.ID, 10)
		rec := routes[sidStr]
		needOldDec := subModes[s.ID] == ModeOld && cfg.OldMinSeedersProfile != "" && minSeedersProfileReady &&
			rec != nil && !rec.OldFallbackRelaxed && rec.MinSeedersAppliedAt > 0 && cfg.OldEmptyRoundsFallback > 0
		needRuleDec := false
		if cfg.RuleFallbackEnabled && !isCategoryInCSV(s.MediaCategory, cfg.RuleExcludeCategories) {
			keepInc := isCategoryInCSV(s.MediaCategory, cfg.RuleKeepIncludeCategories)
			origRules := snapshotSubRules(s)
			if rec != nil && rec.RuleBaselineSaved {
				origRules = rec.OrigRules
			}
			if hasAnyRelaxableRule(origRules, relaxSet, keepInc) {
				needRuleDec = true
			}
		}
		if needOldDec || needRuleDec {
			needDecisionIDs = append(needDecisionIDs, s.ID)
		}
	}
	decisionsMap := p.fetchDecisionsConcurrent(ctx, needDecisionIDs)

	var notifyLines []string
	coldProbeUsed := 0
	ruleDegradesUsed := 0
	tickStarted := time.Now()

	for _, s := range eligible {
		if ctx.Err() != nil {
			break
		}
		sidStr := strconv.FormatInt(s.ID, 10)
		rec := routes[sidStr]
		if rec == nil {
			rec = &RouteRecord{
				SubscribeID:      s.ID,
				Watches:          map[string]*EpisodeWatch{},
				RuleWatches:      map[string]*RuleWatch{},
				RuleDegradedKeys: map[string]RuleTierLevel{},
			}
			routes[sidStr] = rec
			routesDirty = true
		}
		if rec.Watches == nil {
			rec.Watches = map[string]*EpisodeWatch{}
		}
		if !rec.BaselineSaved {
			rec.OrigSites = append([]int64(nil), s.Sites...)
			rec.OrigFilterGroups = append([]string(nil), s.FilterGroups...)
			rec.BaselineSaved = true
			routesDirty = true
		}
		if syncRuleBaseline(rec, s, effectiveRuleDryRun) {
			routesDirty = true
		}

		rec.Title = s.Name
		rec.Year = s.Year
		rec.Type = normalizeMediaType(s.Type)
		if s.Season != nil {
			rec.Season = *s.Season
		}
		rec.Category = s.MediaCategory
		rec.Mode = subModes[s.ID]
		rec.ModeReason = subModeReasons[s.ID]
		rec.Managed = true
		meta := metas[s.ID]

		var targetTier TierLevel
		var targetSites []int64
		var targetGroups []string
		var nextTrans int64
		var statusNote string
		needSearch := false

		catRule := matchSubscribeCategoryRule(s, catRules)
		effPool := resolveEffectiveSitePool(rec.OrigSites, catRule, tiers, cfg.RespectOrigSitePool)
		var origAllowed map[int64]bool
		if len(effPool) > 0 {
			origAllowed = int64SliceToSet(effPool)
		}
		profName := resolvePrimaryProfileName(s, globalGroups, profiles)
		strictSeenKeys := map[string]bool{}

		if rec.Mode == ModeChasing {
			// A. 用非观众站首页流候选匹配 + 原站点池过滤 + 新鲜度校验 + 订阅与分类规则校验 + L1 验真
			var matched []matchedCandidate
			for _, ft := range feedPool {
				if ft.Tier == Tier1 {
					continue
				}
				if origAllowed != nil && !origAllowed[ft.Site.ID] {
					continue
				}
				if !isFreshChasingTorrent(ft.Tor, cfg, now) {
					continue
				}
				watchKeys := matchTorrentToSubscribe(s, meta, ft.Tor)
				if len(watchKeys) == 0 {
					continue
				}
				if !passSubscribeLocalFilter(s, catRule, ft.Tor) {
					continue
				}
				matched = append(matched, matchedCandidate{
					Tier:      ft.Tier,
					Site:      ft.Site,
					Tor:       ft.Tor,
					WatchKeys: watchKeys,
				})
			}

			// B. 仅对新建 24h 内且尚无已入库集的新订阅做最多 1 次冷启动补探（避免待出源电影循环空扫触发站点熔断）
			if scanFeeds && len(matched) == 0 && len(rec.Watches) == 0 &&
				coldProbeUsed < cfg.ColdProbeMaxPerRun &&
				time.Since(tickStarted) < 15*time.Second &&
				shouldColdProbe(s, meta, rec, cfg, now) {
				coldProbeUsed++
				stats.ColdProbes++
				rec.LastColdProbeAt = now.Unix()
				routesDirty = true
				probeItems := p.runColdProbe(ctx, s, meta, catRule, origAllowed, tiers, cfg, now, unhealthySites)
				matched = append(matched, probeItems...)
			}

			// C. 调用 MP-Go 原生 ruletest/pk 过 L1 规则验真
			if len(matched) > 0 {
				passed := p.verifyCandidatesWithPK(ctx, s.ID, profName, matched, minSeedersProfileReady)
				stats.VerifiedMatches += len(passed)
				for _, mc := range passed {
					recordWatchSighting(rec, mc, cfg, now)
					for _, wk := range mc.WatchKeys {
						strictSeenKeys[wk] = true
					}
					routesDirty = true
				}
			}

			// D. 推进两段倒计时并算出目标梯队与目标站点（受有效站点池上限约束）
			prevTier := rec.AppliedTier
			if prevTier == 0 {
				prevTier = inferCurrentTier(s.Sites, tiers)
			}
			targetTier, nextTrans, statusNote = EvaluateChasingTier(rec, s, cfg, tiers, effPool, now)
			targetSites = resolveTargetSitesWithPool(targetTier, effPool, tiers)
			targetGroups = append([]string(nil), rec.OrigFilterGroups...)
			if targetTier > prevTier && prevTier > 0 {
				needSearch = cfg.TriggerSearchOnUpgrade
			}
		} else {
			// 老资源：放开至有效站点池上限（原全站或仅 Tier1 则放开全站）+ 叠加最低做种前置规则 + 检查连续无源兜底
			targetTier = Tier3
			targetSites = resolveTargetSitesWithPool(Tier3, effPool, tiers)
			targetGroups = append([]string(nil), rec.OrigFilterGroups...)

			if cfg.OldMinSeedersProfile != "" && minSeedersProfileReady {
				if !rec.OldFallbackRelaxed && rec.MinSeedersAppliedAt > 0 && cfg.OldEmptyRoundsFallback > 0 {
					dec := decisionsMap[s.ID]
					if dec == nil {
						dec, _ = p.api.GetSubscribeDecisions(ctx, s.ID)
					}
					if dec != nil {
						if shouldRelaxOldMinSeeders(dec, rec.MinSeedersAppliedAt, cfg.OldEmptyRoundsFallback) {
							rec.OldFallbackRelaxed = true
							routesDirty = true
							needSearch = cfg.TriggerSearchOnUpgrade
							statusNote = fmt.Sprintf("连续 %d 轮因做种门槛无源，已自动卸下[%s]兜底", cfg.OldEmptyRoundsFallback, cfg.OldMinSeedersProfile)
						}
					}
				}
				if !rec.OldFallbackRelaxed {
					baseGroups := rec.OrigFilterGroups
					if len(baseGroups) == 0 {
						baseGroups = globalGroups
					}
					targetGroups = appendUniqueString(baseGroups, cfg.OldMinSeedersProfile)
					statusNote = fmt.Sprintf("老资源全站 + 叠加[%s]", cfg.OldMinSeedersProfile)
				}
			} else if cfg.OldMinSeedersProfile != "" && !minSeedersProfileReady {
				statusNote = fmt.Sprintf("老资源全站（前置规则[%s]未创建）", cfg.OldMinSeedersProfile)
			} else {
				statusNote = "老资源全站"
			}
		}

		// E. 资源规则梯队降级探测与推进（订阅填充严规 → 放宽附加严规 → MP 底层规则）
		targetRuleStage := RuleTierStrict
		targetRules := rec.OrigRules
		var ruleNextTrans int64
		var readyRuleKeys []string
		ruleStatusNote := "规则降级未启用"
		if cfg.RuleFallbackEnabled {
			keepInc := isCategoryInCSV(s.MediaCategory, cfg.RuleKeepIncludeCategories)
			if !isCategoryInCSV(s.MediaCategory, cfg.RuleExcludeCategories) && hasAnyRelaxableRule(rec.OrigRules, relaxSet, keepInc) {
				var strictFeedCands []ruleFallbackCandidate
				var fallbackCands []ruleFallbackCandidate

				// 通道 1：全站首页最新流（含 Tier 1 观众站）
				for _, ft := range feedPool {
					if origAllowed != nil && !origAllowed[ft.Site.ID] {
						continue
					}
					if rec.Mode == ModeChasing && !isFreshChasingTorrent(ft.Tor, cfg, now) {
						continue
					}
					wks := matchTorrentToSubscribe(s, meta, ft.Tor)
					if len(wks) == 0 {
						continue
					}
					st, ok := classifyCandidateRuleStage(rec.OrigRules, relaxSet, keepInc, cfg.RuleTwoStage, ft.Tor)
					if !ok {
						continue
					}
					seenUnix := now.Unix()
					if cfg.UseTorrentPubDate {
						if pubUnix := parseTorrentPubDateUnix(ft.Tor.PubDate, now.Location()); pubUnix > 0 && pubUnix <= seenUnix && seenUnix-pubUnix <= 7*24*3600 {
							seenUnix = pubUnix
						}
					}
					rc := ruleFallbackCandidate{
						Stage:     st,
						Site:      ft.Site,
						Tor:       ft.Tor,
						WatchKeys: wks,
						SeenUnix:  seenUnix,
						RoundIdx:  -1,
					}
					if st == RuleTierStrict {
						strictFeedCands = append(strictFeedCands, rc)
					} else {
						fallbackCands = append(fallbackCands, rc)
					}
				}

				// 通道 2：MP 原生订阅决策历史 decisions（覆盖老电影、观众站历史拦截与全站搜索记录）
				if dec := decisionsMap[s.ID]; dec != nil {
					decCands, decStrict := extractDecisionRuleCandidates(
						s, meta, dec, rec.OrigRules, relaxSet, keepInc, origAllowed, tiers, cfg, rec.Mode, now,
					)
					for wk := range decStrict {
						strictSeenKeys[wk] = true
					}
					fallbackCands = append(fallbackCands, decCands...)
				}

				bypassSeeders := rec.Mode == ModeChasing || rec.OldFallbackRelaxed || !minSeedersProfileReady
				if len(strictFeedCands) > 0 {
					passedStrict := p.verifyRuleCandidatesWithPK(ctx, s.ID, profName, strictFeedCands, bypassSeeders)
					for _, rc := range passedStrict {
						for _, wk := range rc.WatchKeys {
							strictSeenKeys[wk] = true
						}
					}
				}
				if len(fallbackCands) > 0 {
					passedFallback := p.verifyRuleCandidatesWithPK(ctx, s.ID, profName, fallbackCands, bypassSeeders)
					if recordRuleWatchSightings(rec, passedFallback, now) {
						routesDirty = true
					}
				}
			}

			targetRuleStage, targetRules, ruleNextTrans, readyRuleKeys, ruleStatusNote =
				EvaluateRuleFallback(rec, s, cfg, strictSeenKeys, now)
		}

		curRules := snapshotSubRules(s)
		rulePatch := diffRulePatch(curRules, targetRules)
		rulesChanged := cfg.RuleFallbackEnabled && len(rulePatch) > 0
		isRuleDegrading := rulesChanged && targetRuleStage > rec.AppliedRuleStage
		isRuleRestoring := rulesChanged && targetRuleStage < rec.AppliedRuleStage
		ruleThrottled := false
		if !effectiveRuleDryRun && isRuleDegrading && cfg.RuleMaxDegradesPerRun > 0 && ruleDegradesUsed >= cfg.RuleMaxDegradesPerRun {
			ruleThrottled = true
			ruleStatusNote = fmt.Sprintf("本轮已达单轮降级上限(%d)，下轮继续：%s", cfg.RuleMaxDegradesPerRun, ruleStatusNote)
		}

		// 规则降级正式生效时，同步放开至全站/原站点池上限（A3）
		ruleSyncedSites := false
		if cfg.RuleFallbackEnabled && !effectiveRuleDryRun && !ruleThrottled && targetRuleStage > RuleTierStrict && cfg.RuleSyncFullSites {
			targetTier = Tier3
			targetSites = resolveTargetSitesWithPool(Tier3, effPool, tiers)
			ruleSyncedSites = true
			if rec.Mode == ModeChasing {
				statusNote = fmt.Sprintf("规则已降级(%s)，同步放开站点池", targetRuleStage.Label())
				nextTrans = 0
			}
		}

		// 检查站点/规则组是否需要变更
		sitesChanged := !sameInt64Set(s.Sites, targetSites)
		groupsChanged := !sameStringSlice(s.FilterGroups, targetGroups)
		planSig := buildAuditPlanSignature(rec, targetTier, targetSites, targetGroups)
		planChanged := rec.LastAuditedPlanSig != planSig
		rulePlanSig := buildRuleAuditSignature(rec, targetRuleStage, targetRules)
		rulePlanChanged := rec.LastAuditedRuleSig != rulePlanSig

		rec.PlannedTier = targetTier
		rec.PlannedSites = append([]int64(nil), targetSites...)
		rec.PlannedFilterGroups = append([]string(nil), targetGroups...)
		rec.NextTransitionAt = nextTrans
		rec.StatusNote = statusNote
		rec.PlannedRuleStage = targetRuleStage
		rec.PlannedRules = targetRules
		rec.RuleNextTransitionAt = ruleNextTrans
		rec.RuleStatusNote = ruleStatusNote
		rec.UpdatedAt = now.Unix()
		routesDirty = true

		// 处理观察模式与无变更状态同步
		siteNeedsApply := !cfg.DryRun && (sitesChanged || groupsChanged)
		ruleNeedsApply := cfg.RuleFallbackEnabled && !effectiveRuleDryRun && rulesChanged && !ruleThrottled

		if cfg.DryRun {
			if sitesChanged || groupsChanged {
				stats.ChangesPlanned++
				if planChanged {
					actionDesc := describeTransition(s, rec, targetTier, targetSites, targetGroups, tiers)
					rec.LastAuditedPlanSig = planSig
					p.recordAudit(ctx, "观察", s.ID, formatSubTitle(s), actionDesc, statusNote)
					if cfg.Notify && cfg.NotifyInDryRun {
						notifyLines = append(notifyLines, fmt.Sprintf("- [观察] `%s`：%s（%s）", formatSubTitle(s), actionDesc, statusNote))
					}
				}
			} else if planChanged && len(rec.Watches) > 0 {
				rec.LastAuditedPlanSig = planSig
				p.recordAudit(ctx, "观察", s.ID, formatSubTitle(s), targetTier.Label()+"（线索更新）", statusNote)
			}
		} else if !sitesChanged && !groupsChanged {
			rec.AppliedTier = targetTier
			rec.AppliedSites = append([]int64(nil), targetSites...)
			rec.AppliedFilterGroups = append([]string(nil), targetGroups...)
			rec.LastAuditedPlanSig = planSig
		}

		if cfg.RuleFallbackEnabled {
			if effectiveRuleDryRun {
				if rulesChanged {
					stats.RuleDegradesPlanned++
					if rulePlanChanged {
						ruleAct := describeRuleTransition(curRules, targetRules, targetRuleStage)
						rec.LastAuditedRuleSig = rulePlanSig
						p.recordAudit(ctx, "观察", s.ID, formatSubTitle(s), ruleAct, ruleStatusNote)
						if cfg.Notify && cfg.NotifyInDryRun {
							notifyLines = append(notifyLines, fmt.Sprintf("- [观察] `%s`：%s（%s）", formatSubTitle(s), ruleAct, ruleStatusNote))
						}
					}
				} else if rulePlanChanged && len(rec.RuleWatches) > 0 {
					rec.LastAuditedRuleSig = rulePlanSig
					p.recordAudit(ctx, "观察", s.ID, formatSubTitle(s), targetRuleStage.Label()+"（规则线索更新）", ruleStatusNote)
				}
			} else if !rulesChanged {
				rec.AppliedRuleStage = targetRuleStage
				rec.AppliedRules = targetRules
				rec.LastAuditedRuleSig = rulePlanSig
			}
		}

		if !siteNeedsApply && !ruleNeedsApply {
			continue
		}

		// 正式执行增量 PATCH（合并站点/规则组与规则降级字段，单次原子提交，绝不覆盖运行态字段）
		patch := map[string]any{}
		if siteNeedsApply {
			if sitesChanged {
				if targetSites == nil {
					targetSites = []int64{}
				}
				patch["sites"] = targetSites
			}
			if groupsChanged {
				if targetGroups == nil {
					targetGroups = []string{}
				}
				patch["filter_groups"] = targetGroups
			}
		}
		if ruleNeedsApply {
			for k, v := range rulePatch {
				patch[k] = v
			}
			if isRuleDegrading && cfg.TriggerSearchOnUpgrade {
				needSearch = true
			}
		}
		if ruleSyncedSites && sitesChanged && cfg.TriggerSearchOnUpgrade {
			needSearch = true
		}

		if uerr := p.api.UpdateSubscribe(ctx, s.ID, patch); uerr != nil {
			stats.Errors = append(stats.Errors, fmt.Sprintf("更新 #%d %s 失败: %v", s.ID, s.Name, uerr))
			continue
		}

		if siteNeedsApply {
			actionDesc := describeTransition(s, rec, targetTier, targetSites, targetGroups, tiers)
			stats.ChangesApplied++
			rec.AppliedTier = targetTier
			rec.AppliedSites = append([]int64(nil), targetSites...)
			rec.AppliedFilterGroups = append([]string(nil), targetGroups...)
			rec.LastAuditedPlanSig = planSig
			if rec.Mode == ModeOld && containsString(targetGroups, cfg.OldMinSeedersProfile) && rec.MinSeedersAppliedAt == 0 {
				rec.MinSeedersAppliedAt = now.Unix()
			}
			p.recordAudit(ctx, "正式", s.ID, formatSubTitle(s), actionDesc, statusNote)
			if cfg.Notify {
				notifyLines = append(notifyLines, fmt.Sprintf("- `%s`：%s（%s）", formatSubTitle(s), actionDesc, statusNote))
			}
		}
		if ruleNeedsApply {
			ruleAct := describeRuleTransition(curRules, targetRules, targetRuleStage)
			rec.AppliedRuleStage = targetRuleStage
			rec.AppliedRules = targetRules
			rec.LastAuditedRuleSig = rulePlanSig
			if isRuleDegrading {
				ruleDegradesUsed++
				stats.RuleDegradesApplied++
				if rec.RuleDegradedKeys == nil {
					rec.RuleDegradedKeys = map[string]RuleTierLevel{}
				}
				for _, wk := range readyRuleKeys {
					rec.RuleDegradedKeys[wk] = targetRuleStage
				}
			} else if isRuleRestoring {
				stats.RuleRestoresApplied++
			}
			p.recordAudit(ctx, "正式", s.ID, formatSubTitle(s), ruleAct, ruleStatusNote)
			if cfg.Notify {
				notifyLines = append(notifyLines, fmt.Sprintf("- `%s`：%s（%s）", formatSubTitle(s), ruleAct, ruleStatusNote))
			}
		}
		if needSearch {
			_ = p.api.ForceSearchSubscribe(ctx, s.ID)
		}
	}

	if routesDirty {
		_ = p.store.UpdateRoutes(ctx, func(m map[string]*RouteRecord) bool {
			for k := range m {
				delete(m, k)
			}
			for k, v := range routes {
				m[k] = v
			}
			return true
		})
	}

	if len(notifyLines) > 0 && cfg.Notify {
		title := "智能梯队选站状态变更"
		if cfg.DryRun {
			title = "[观察模式] 智能梯队选站拟议变更"
		}
		if len(notifyLines) > 15 {
			extra := len(notifyLines) - 15
			notifyLines = append(notifyLines[:15], fmt.Sprintf("... 另有 %d 条变更请在插件面板查看", extra))
		}
		_ = p.api.SendNotify(ctx, pluginsdk.NotifyMessageRequest{
			Title: title,
			Text:  strings.Join(notifyLines, "\n"),
		})
	}

	summary := fmt.Sprintf("纳管 %d（追新 %d / 老资源 %d），流扫描 %d 条，L1 命中 %d，站点变更 %d / 拟议 %d",
		stats.ManagedSubs, stats.ChasingSubs, stats.OldSubs, stats.FeedTorrents, stats.VerifiedMatches, stats.ChangesApplied, stats.ChangesPlanned)
	if cfg.RuleFallbackEnabled {
		summary += fmt.Sprintf("，规则降级 %d / 收回 %d / 拟议 %d",
			stats.RuleDegradesApplied, stats.RuleRestoresApplied, stats.RuleDegradesPlanned)
	}
	if len(stats.SkippedUnhealthySites) > 0 {
		summary += fmt.Sprintf("，健康退让 %d 站[%s]", len(stats.SkippedUnhealthySites), strings.Join(stats.SkippedUnhealthySites, ","))
	}
	p.mu.Lock()
	p.lastRun = now.Format("2006-01-02 15:04:05")
	p.lastSummary = summary
	p.mu.Unlock()

	return stats, nil
}

func normalizeSiteDomainKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "www.")
	return strings.Trim(s, ".")
}

// HandleNewSubscribeFast 在新建订阅 60 秒冷静期内快速收紧追新订阅至 Tier 1。
func (p *Plugin) HandleNewSubscribeFast(ctx context.Context, sub *SubscribeRecord) {
	cfg := p.currentConfig()
	if !cfg.Enabled || sub == nil || sub.ID <= 0 {
		return
	}
	excludeIDs := toLowerSet(webui.SplitCSV(cfg.ExcludeSubIDs))
	excludeKWs := webui.SplitCSV(cfg.ExcludeKeywords)
	if !isEligibleSubscribe(sub, cfg, excludeIDs, excludeKWs) {
		return
	}
	if _, exists := p.store.GetRoute(ctx, sub.ID); exists {
		return
	}

	sites, err := p.api.ListSites(ctx)
	if err != nil {
		return
	}
	tiers := ResolveTiers(sites, cfg)
	if len(tiers.Tier1IDs) == 0 {
		return
	}
	meta, _ := p.api.FetchMediaMeta(ctx, sub)
	mode, reason := ClassifySubscribeMode(sub, meta, cfg, p.now())

	initRules := snapshotSubRules(sub)
	rec := &RouteRecord{
		SubscribeID:       sub.ID,
		Title:             sub.Name,
		Year:              sub.Year,
		Type:              normalizeMediaType(sub.Type),
		Category:          sub.MediaCategory,
		Mode:              mode,
		ModeReason:        reason,
		BaselineSaved:     true,
		OrigSites:         append([]int64(nil), sub.Sites...),
		OrigFilterGroups:  append([]string(nil), sub.FilterGroups...),
		RuleBaselineSaved: true,
		OrigRules:         initRules,
		AppliedRules:      initRules,
		PlannedRules:      initRules,
		Watches:           map[string]*EpisodeWatch{},
		RuleWatches:       map[string]*RuleWatch{},
		RuleDegradedKeys:  map[string]RuleTierLevel{},
		Managed:           true,
		UpdatedAt:         p.now().Unix(),
	}
	if sub.Season != nil {
		rec.Season = *sub.Season
	}

	if mode == ModeChasing {
		catRules, _ := p.api.GetSubscribeCategoryRules(ctx)
		catRule := matchSubscribeCategoryRule(sub, catRules)
		effPool := resolveEffectiveSitePool(rec.OrigSites, catRule, tiers, cfg.RespectOrigSitePool)
		t1Sites := resolveTargetSitesWithPool(Tier1, effPool, tiers)
		rec.PlannedTier = Tier1
		rec.PlannedSites = t1Sites
		rec.PlannedFilterGroups = append([]string(nil), sub.FilterGroups...)
		rec.StatusNote = "新订阅极速锁定 Tier 1（观众）"
		if !sameInt64Set(sub.Sites, t1Sites) {
			if cfg.DryRun {
				p.recordAudit(ctx, "观察", sub.ID, formatSubTitle(sub), "新订阅拟锁定 Tier 1(观众)", reason)
			} else if p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"sites": t1Sites}) == nil {
				rec.AppliedTier = Tier1
				rec.AppliedSites = t1Sites
				p.recordAudit(ctx, "正式", sub.ID, formatSubTitle(sub), "新订阅极速锁定 Tier 1(观众)", reason)
			}
		} else {
			rec.AppliedTier = Tier1
			rec.AppliedSites = t1Sites
		}
	}

	_ = p.store.UpdateRoutes(ctx, func(m map[string]*RouteRecord) bool {
		m[strconv.FormatInt(sub.ID, 10)] = rec
		return true
	})
}

// RestoreAllBaselines 将所有曾被正式修改的订阅无损还原至接管前的 sites、filter_groups 与过滤规则字段。
func (p *Plugin) RestoreAllBaselines(ctx context.Context) (int, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	routes := p.store.ReadRoutes(ctx)
	restored := 0
	for _, rec := range routes {
		if rec == nil {
			continue
		}
		needSites := rec.BaselineSaved && rec.AppliedTier != 0
		needRules := rec.RuleBaselineSaved && (rec.AppliedRuleStage > RuleTierStrict || !sameRuleSnapshot(rec.AppliedRules, rec.OrigRules))
		if !needSites && !needRules {
			continue
		}
		patch := map[string]any{}
		if needSites {
			origSites := rec.OrigSites
			if origSites == nil {
				origSites = []int64{}
			}
			origGroups := rec.OrigFilterGroups
			if origGroups == nil {
				origGroups = []string{}
			}
			patch["sites"] = origSites
			patch["filter_groups"] = origGroups
		}
		if needRules {
			patch["resolution"] = rec.OrigRules.Resolution
			patch["quality"] = rec.OrigRules.Quality
			patch["effect"] = rec.OrigRules.Effect
			patch["include"] = rec.OrigRules.Include
			patch["exclude"] = rec.OrigRules.Exclude
		}
		if err := p.api.UpdateSubscribe(ctx, rec.SubscribeID, patch); err != nil {
			continue
		}
		restored++
		p.recordAudit(ctx, "正式", rec.SubscribeID, rec.Title, "还原原始站点、规则组与过滤规则", "管理员触发一键还原")
	}
	_ = p.store.ClearRoutes(ctx)
	return restored, nil
}

// OverrideSubscribeTier 手动将单条订阅立即放开到指定梯队（0=清除手动覆盖）。
func (p *Plugin) OverrideSubscribeTier(ctx context.Context, subID int64, tier TierLevel) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	sub, err := p.api.GetSubscribe(ctx, subID)
	if err != nil || sub == nil {
		return "", fmt.Errorf("未找到订阅 #%d", subID)
	}
	sites, err := p.api.ListSites(ctx)
	if err != nil {
		return "", err
	}
	tiers := ResolveTiers(sites, p.currentConfig())
	cfg := p.currentConfig()

	var msg string
	_ = p.store.UpdateRoutes(ctx, func(m map[string]*RouteRecord) bool {
		key := strconv.FormatInt(subID, 10)
		rec := m[key]
		if rec == nil {
			rec = &RouteRecord{
				SubscribeID:      sub.ID,
				Title:            sub.Name,
				Type:             normalizeMediaType(sub.Type),
				BaselineSaved:    true,
				OrigSites:        append([]int64(nil), sub.Sites...),
				OrigFilterGroups: append([]string(nil), sub.FilterGroups...),
				Watches:          map[string]*EpisodeWatch{},
				Managed:          true,
			}
			m[key] = rec
		}
		rec.ManualOverrideTier = tier
		rec.UpdatedAt = p.now().Unix()
		if tier == 0 {
			msg = fmt.Sprintf("已清除 #%d %s 的手动梯队覆盖，下轮巡检恢复自动托管", subID, sub.Name)
			return true
		}
		targetSites := tiers.TargetSitesForTier(tier)
		rec.PlannedTier = tier
		rec.PlannedSites = targetSites
		rec.StatusNote = fmt.Sprintf("手动指定 %s", tier.Label())
		if !cfg.DryRun {
			if uerr := p.api.UpdateSubscribe(ctx, subID, map[string]any{"sites": targetSites}); uerr == nil {
				rec.AppliedTier = tier
				rec.AppliedSites = targetSites
				if tier >= Tier2 && cfg.TriggerSearchOnUpgrade {
					_ = p.api.ForceSearchSubscribe(ctx, subID)
				}
			}
		}
		msg = fmt.Sprintf("已将 #%d %s 设为 %s", subID, sub.Name, tier.Label())
		p.recordAudit(ctx, modeTag(cfg.DryRun), subID, formatSubTitle(sub), "手动切档 → "+tier.Label(), "面板手工触发")
		return true
	})
	return msg, nil
}

// ==================== 内部辅助：匹配、探测、验真、决策检查 ====================

type matchedCandidate struct {
	Tier      TierLevel
	Site      SiteInfo
	Tor       TorrentResource
	WatchKeys []string
}

func (p *Plugin) resolveMetasConcurrent(ctx context.Context, subs []*SubscribeRecord, cached map[string]*MediaMeta, now time.Time) map[int64]*MediaMeta {
	out := make(map[int64]*MediaMeta, len(subs))
	var needFetch []*SubscribeRecord
	nowUnix := now.Unix()
	const cacheTTL = 12 * 3600

	for _, s := range subs {
		key := metaCacheKey(s)
		if m, ok := cached[key]; ok && m != nil && nowUnix-m.FetchedAt < cacheTTL {
			out[s.ID] = m
		} else {
			needFetch = append(needFetch, s)
		}
	}
	if len(needFetch) == 0 {
		return out
	}

	var mu sync.Mutex
	updated := false
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, s := range needFetch {
		wg.Add(1)
		go func(sub *SubscribeRecord) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			m, err := p.api.FetchMediaMeta(ctx, sub)
			if err != nil || m == nil {
				return
			}
			m.FetchedAt = nowUnix
			mu.Lock()
			out[sub.ID] = m
			cached[metaCacheKey(sub)] = m
			updated = true
			mu.Unlock()
		}(s)
	}
	wg.Wait()

	if updated {
		_ = p.store.UpdateMetaCache(ctx, func(m map[string]*MediaMeta) bool {
			for k, v := range cached {
				m[k] = v
			}
			return true
		})
	}
	return out
}

func (p *Plugin) runColdProbe(ctx context.Context, sub *SubscribeRecord, meta *MediaMeta, catRule *SubscribeCategoryRuleSummary, origAllowed map[int64]bool, tiers *TierResolution, cfg Config, now time.Time, unhealthySites map[int64]bool) []matchedCandidate {
	kw := strings.TrimSpace(sub.IMDBID)
	if kw == "" && meta != nil && strings.TrimSpace(meta.IMDBID) != "" {
		kw = strings.TrimSpace(meta.IMDBID)
	}
	if kw == "" {
		kw = strings.TrimSpace(nonEmptyOr(sub.Keyword, sub.Name))
	}
	if kw == "" {
		return nil
	}

	var out []matchedCandidate
	probeGroup := func(siteIDs []int64, tLevel TierLevel) {
		for _, sid := range siteIDs {
			if ctx.Err() != nil {
				return
			}
			if unhealthySites[sid] {
				continue
			}
			if origAllowed != nil && !origAllowed[sid] {
				continue
			}
			sInfo := tiers.ByID[sid]
			items, err := p.api.FetchSiteResources(ctx, sid, kw)
			if err != nil {
				if unhealthySites != nil {
					unhealthySites[sid] = true
				}
				continue
			}
			if len(items) == 0 {
				continue
			}
			foundInSite := false
			for _, it := range items {
				if it.SiteID == 0 {
					it.SiteID = sid
				}
				if it.SiteName == "" {
					it.SiteName = sInfo.Name
				}
				if it.SiteDomain == "" {
					it.SiteDomain = sInfo.Domain
				}
				if !isFreshChasingTorrent(it, cfg, now) {
					continue
				}
				wks := matchTorrentToSubscribe(sub, meta, it)
				if len(wks) == 0 || !passSubscribeLocalFilter(sub, catRule, it) {
					continue
				}
				out = append(out, matchedCandidate{Tier: tLevel, Site: sInfo, Tor: it, WatchKeys: wks})
				foundInSite = true
			}
			if foundInSite {
				return // 该档位已确认有候选即早停，节省站点请求
			}
		}
	}
	probeGroup(tiers.Tier2IDs, Tier2)
	probeGroup(tiers.Tier3IDs, Tier3)
	return out
}

func (p *Plugin) verifyCandidatesWithPK(ctx context.Context, subID int64, profileName string, cands []matchedCandidate, bypassPreFilterMinSeeders bool) []matchedCandidate {
	if len(cands) == 0 {
		return nil
	}
	var toEval []matchedCandidate
	var toEvalReq []RuleTestCandidate
	var passed []matchedCandidate

	now := p.now().Unix()
	p.pkMu.Lock()
	for _, mc := range cands {
		ck := fmt.Sprintf("%d|%s|%s|%s", subID, profileName, nonEmptyOr(mc.Tor.InfoHash, mc.Tor.Title), mc.Site.Domain)
		if ent, ok := p.pkCache[ck]; ok && now < ent.expire {
			if ent.passed {
				passed = append(passed, mc)
			}
			continue
		}
		freePct := 0.0
		if mc.Tor.DownloadVolumeFactor == 0 {
			freePct = 100
		} else if mc.Tor.DownloadVolumeFactor > 0 && mc.Tor.DownloadVolumeFactor < 1 {
			freePct = (1 - mc.Tor.DownloadVolumeFactor) * 100
		}
		// MP-Go /ruletest/pk 会全局串联所有启用的 is_pre_filter 组（含「老资源最低做种」），
		// 而追新订阅实际运行时并不会挂该前置组；因此对已确认 seeders>0 的追新候选做 PK 验真时抬升做种数，避免刚发新种（1-4做种）被误拒。
		evalSeeders := mc.Tor.Seeders
		if bypassPreFilterMinSeeders && evalSeeders > 0 && evalSeeders < 100 {
			evalSeeders = 100
		}
		toEval = append(toEval, mc)
		toEvalReq = append(toEvalReq, RuleTestCandidate{
			Title:       mc.Tor.Title,
			Subtitle:    mc.Tor.Description,
			SizeBytes:   mc.Tor.Size,
			Seeders:     evalSeeders,
			SiteName:    mc.Site.Name,
			FreePercent: freePct,
		})
	}
	p.pkMu.Unlock()

	if len(toEvalReq) == 0 {
		return passed
	}
	results, err := p.api.EvaluateRulePK(ctx, profileName, toEvalReq)
	if err != nil {
		// 规则验真接口临时异常时宁可保守不误触发倒计时
		return passed
	}
	resByIdx := make(map[int]RuleTestResult, len(results))
	for _, r := range results {
		resByIdx[r.Index] = r
	}
	p.pkMu.Lock()
	for i, mc := range toEval {
		r, ok := resByIdx[i]
		okPass := ok && r.Passed
		ck := fmt.Sprintf("%d|%s|%s|%s", subID, profileName, nonEmptyOr(mc.Tor.InfoHash, mc.Tor.Title), mc.Site.Domain)
		p.pkCache[ck] = pkCacheEntry{passed: okPass, expire: now + 6*3600}
		if okPass {
			passed = append(passed, mc)
		}
	}
	p.pkMu.Unlock()
	return passed
}

func recordWatchSighting(rec *RouteRecord, mc matchedCandidate, cfg Config, now time.Time) {
	seenUnix := now.Unix()
	if cfg.UseTorrentPubDate {
		if pubUnix := parseTorrentPubDateUnix(mc.Tor.PubDate, now.Location()); pubUnix > 0 {
			// 合理窗口：不晚于当前时间且距今不超过 7 天
			if pubUnix <= seenUnix && seenUnix-pubUnix <= 7*24*3600 {
				seenUnix = pubUnix
			}
		}
	}
	for _, wk := range mc.WatchKeys {
		w := rec.Watches[wk]
		if w == nil {
			w = &EpisodeWatch{Key: wk}
			if strings.HasPrefix(wk, "E") {
				if ep, err := strconv.Atoi(strings.TrimPrefix(wk, "E")); err == nil {
					w.Episode = ep
				}
			}
			rec.Watches[wk] = w
		}
		switch mc.Tier {
		case Tier2:
			if w.Tier2FirstSeen == 0 || seenUnix < w.Tier2FirstSeen {
				w.Tier2FirstSeen = seenUnix
				w.Tier2Site = mc.Site.Name
				w.Tier2Title = truncateStr(mc.Tor.Title, 80)
			}
		case Tier3:
			if w.Tier3FirstSeen == 0 || seenUnix < w.Tier3FirstSeen {
				w.Tier3FirstSeen = seenUnix
				w.Tier3Site = mc.Site.Name
				w.Tier3Title = truncateStr(mc.Tor.Title, 80)
			}
		}
	}
}

func matchTorrentToSubscribe(sub *SubscribeRecord, meta *MediaMeta, tor TorrentResource) []string {
	return matchTorrentToSubscribeOpts(sub, meta, tor, false)
}

func matchTorrentToSubscribeOpts(sub *SubscribeRecord, meta *MediaMeta, tor TorrentResource, allowZeroSeeders bool) []string {
	if sub == nil || strings.TrimSpace(tor.Title) == "" {
		return nil
	}
	if !allowZeroSeeders && tor.Seeders <= 0 {
		return nil
	}
	subIMDB := strings.ToLower(strings.TrimSpace(sub.IMDBID))
	if subIMDB == "" && meta != nil {
		subIMDB = strings.ToLower(strings.TrimSpace(meta.IMDBID))
	}
	torIMDB := strings.ToLower(strings.TrimSpace(tor.IMDBID))

	titleMatched := false
	if subIMDB != "" && torIMDB != "" {
		if subIMDB != torIMDB {
			return nil
		}
		titleMatched = true
	}

	combined := strings.TrimSpace(tor.Title + " " + tor.Description)
	if !titleMatched {
		candidates := collectSubNames(sub, meta)
		normCombined := normalizeMatchText(combined)
		for _, cand := range candidates {
			if matchTitleName(normCombined, combined, cand) {
				titleMatched = true
				break
			}
		}
	}
	if !titleMatched {
		return nil
	}

	mt := normalizeMediaType(sub.Type)
	if mt == "电影" {
		if ySub, err := strconv.Atoi(extractYearStr(sub.Year)); err == nil && ySub > 1900 {
			if m := reYear4.FindStringSubmatch(tor.Title); len(m) == 2 {
				if yTor, err2 := strconv.Atoi(m[1]); err2 == nil && absInt(yTor-ySub) > 1 {
					return nil
				}
			}
		}
		return []string{"movie"}
	}

	// 剧集：校验季号与缺集范围
	targetSeason := 0
	if sub.Season != nil {
		targetSeason = *sub.Season
	}
	torSeason, torEps, isPack := parseTorrentSeasonEpisodes(tor.Title, tor.Description)
	if targetSeason > 0 && torSeason > 0 && torSeason != targetSeason {
		return nil
	}

	doneSet := make(map[int]bool, len(sub.CompletedEpisodes)+len(sub.InFlightEpisodes))
	for _, ep := range sub.CompletedEpisodes {
		doneSet[ep] = true
	}
	for _, ep := range sub.InFlightEpisodes {
		doneSet[ep] = true
	}

	if len(torEps) > 0 {
		var needed []string
		seen := map[string]bool{}
		for _, ep := range torEps {
			if ep <= 0 || doneSet[ep] {
				continue
			}
			if sub.StartEpisode > 0 && ep < sub.StartEpisode {
				continue
			}
			k := fmt.Sprintf("E%02d", ep)
			if !seen[k] {
				seen[k] = true
				needed = append(needed, k)
			}
		}
		return needed
	}

	if isPack || (torSeason > 0 && (targetSeason == 0 || torSeason == targetSeason)) {
		// 已有已入库集数的连载剧，不再把无具体集号的旧整季包当成新集触发升级
		if len(sub.CompletedEpisodes) == 0 && sub.LackEpisode > 0 {
			return []string{"season"}
		}
	}
	return nil
}

func isFreshChasingTorrent(tor TorrentResource, cfg Config, now time.Time) bool {
	if cfg.MaxChasingTorrentDays <= 0 {
		return true
	}
	pubUnix := parseTorrentPubDateUnix(tor.PubDate, now.Location())
	if pubUnix <= 0 {
		return true
	}
	maxAgeSec := int64(cfg.MaxChasingTorrentDays) * 24 * 3600
	return now.Unix()-pubUnix <= maxAgeSec
}

func parseTorrentSeasonEpisodes(title, desc string) (season int, episodes []int, isPack bool) {
	text := title + " " + desc
	if m := reSeasonRangeEp.FindStringSubmatch(title); len(m) == 4 {
		season, _ = strconv.Atoi(m[1])
		s, _ := strconv.Atoi(m[2])
		e, _ := strconv.Atoi(m[3])
		if s > 0 && e >= s && e-s <= 2000 {
			for i := s; i <= e; i++ {
				episodes = append(episodes, i)
			}
		}
		return season, episodes, false
	}
	if m := reSeasonEp.FindStringSubmatch(title); len(m) == 3 {
		season, _ = strconv.Atoi(m[1])
		ep, _ := strconv.Atoi(m[2])
		if ep > 0 {
			episodes = []int{ep}
		}
		return season, episodes, false
	}
	if m := reSeasonOnly.FindStringSubmatch(title); len(m) == 2 {
		season, _ = strconv.Atoi(m[1])
	}
	if m := reEpRange.FindStringSubmatch(text); len(m) == 3 {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		if s > 0 && e >= s && e-s <= 2000 {
			for i := s; i <= e; i++ {
				episodes = append(episodes, i)
			}
			return season, episodes, false
		}
	}
	if m := reEpSingle.FindStringSubmatch(text); len(m) == 3 {
		raw := nonEmptyOr(m[1], m[2])
		if ep, err := strconv.Atoi(raw); err == nil && ep > 0 {
			episodes = []int{ep}
			return season, episodes, false
		}
	}
	if reCompletePack.MatchString(text) {
		isPack = true
	}
	return season, episodes, isPack
}

func passSubscribeLocalFilter(sub *SubscribeRecord, catRule *SubscribeCategoryRuleSummary, tor TorrentResource) bool {
	if sub == nil {
		return true
	}
	effInc := strings.TrimSpace(sub.Include)
	effExc := strings.TrimSpace(sub.Exclude)
	effRes := strings.TrimSpace(sub.Resolution)
	effQual := strings.TrimSpace(sub.Quality)
	effEff := strings.TrimSpace(sub.Effect)
	if catRule != nil {
		if effInc == "" {
			effInc = strings.TrimSpace(catRule.Include)
		}
		if effExc == "" {
			effExc = strings.TrimSpace(catRule.Exclude)
		}
		if effRes == "" {
			effRes = strings.TrimSpace(catRule.Resolution)
		}
		if effQual == "" {
			effQual = strings.TrimSpace(catRule.Quality)
		}
		if effEff == "" {
			effEff = strings.TrimSpace(catRule.Effect)
		}
	}
	combined := strings.TrimSpace(tor.Title + " " + tor.Description + " " + strings.Join(tor.Labels, " "))
	if effInc != "" {
		if re, err := regexp.Compile("(?i)" + effInc); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	if effExc != "" {
		if re, err := regexp.Compile("(?i)" + effExc); err == nil && re.MatchString(combined) {
			return false
		}
	}
	if effRes != "" {
		if re, err := regexp.Compile("(?i)" + effRes); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	if effQual != "" {
		if re, err := regexp.Compile("(?i)" + effQual); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	if effEff != "" {
		if re, err := regexp.Compile("(?i)" + effEff); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	return true
}

func matchSubscribeCategoryRule(sub *SubscribeRecord, rules []SubscribeCategoryRuleSummary) *SubscribeCategoryRuleSummary {
	if sub == nil || len(rules) == 0 {
		return nil
	}
	cat := strings.TrimSpace(sub.MediaCategory)
	if cat == "" {
		return nil
	}
	subType := normalizeMediaType(sub.Type)
	for i := range rules {
		r := rules[i]
		if r.Enabled != nil && !*r.Enabled {
			continue
		}
		rt := normalizeMediaType(nonEmptyOr(r.Type, r.MediaType))
		if rt != "" && subType != "" && rt != subType {
			continue
		}
		cats := r.Categories
		if len(cats) == 0 && strings.TrimSpace(r.Category) != "" {
			cats = webui.SplitCSV(r.Category)
		}
		for _, c := range cats {
			if strings.EqualFold(strings.TrimSpace(c), cat) {
				matched := r
				return &matched
			}
		}
	}
	return nil
}

// resolveEffectiveSitePool 计算单条订阅的有效站点池上限（返回 nil 表示不限制，走标准三梯队）。
// 当 OrigSites 恰好等于 Tier1IDs（例如接管前曾被锁定到观众站，或插件状态重置后重启）时，
// 不将其误判为「永久只限观众站」，而是回退读取分类默认规则 Sites，否则视为不限制上限，避免锁死自动升级与老资源放开。
func resolveEffectiveSitePool(origSites []int64, catRule *SubscribeCategoryRuleSummary, tiers *TierResolution, respectPool bool) []int64 {
	if !respectPool || tiers == nil {
		return nil
	}
	if len(origSites) > 0 && !sameInt64Set(origSites, tiers.Tier1IDs) {
		return append([]int64(nil), origSites...)
	}
	if catRule != nil && len(catRule.Sites) > 0 && !sameInt64Set(catRule.Sites, tiers.Tier1IDs) {
		return append([]int64(nil), catRule.Sites...)
	}
	return nil
}

func resolveTargetSitesWithPool(tier TierLevel, effPool []int64, tiers *TierResolution) []int64 {
	if len(effPool) == 0 {
		return tiers.TargetSitesForTier(tier)
	}
	poolT1 := intersectSiteIDs(tiers.Tier1IDs, effPool)
	if len(poolT1) == 0 {
		// 有效站点池本身不包含 Tier 1（如用户显式排除观众），完全保留原池
		return append([]int64(nil), effPool...)
	}
	switch tier {
	case Tier1:
		return poolT1
	case Tier2:
		t2 := intersectSiteIDs(tiers.Tier2Set, effPool)
		if len(t2) == 0 {
			return append([]int64(nil), effPool...)
		}
		return t2
	default:
		return append([]int64(nil), effPool...)
	}
}

func intersectSiteIDs(ordered []int64, allowed []int64) []int64 {
	allowSet := int64SliceToSet(allowed)
	out := make([]int64, 0, len(ordered))
	for _, id := range ordered {
		if allowSet[id] {
			out = append(out, id)
		}
	}
	return out
}

func int64SliceToSet(ids []int64) map[int64]bool {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func shouldRelaxOldMinSeeders(dec *DecisionSummary, appliedAtUnix int64, minRounds int) bool {
	if dec == nil || minRounds <= 0 || len(dec.Rounds) == 0 {
		return false
	}
	// 按时间从新到旧排序
	rounds := append([]DecisionRound(nil), dec.Rounds...)
	sort.Slice(rounds, func(i, j int) bool {
		return rounds[i].Timestamp > rounds[j].Timestamp
	})

	consec := 0
	for _, r := range rounds {
		ts := parseFlexTimestampUnix(r.Timestamp)
		if appliedAtUnix > 0 && ts > 0 && ts < appliedAtUnix {
			break
		}
		if r.SelectedCount > 0 {
			return false
		}
		hitMinSeeders := false
		hasPassedL1 := false
		for _, c := range r.Candidates {
			if c.Outcome != "rejected_l1" && c.Outcome != "rejected_variant" && c.Outcome != "rejected_blacklisted" {
				hasPassedL1 = true
			}
			if isMinSeedersReject(c) {
				hitMinSeeders = true
			}
		}
		if hitMinSeeders && !hasPassedL1 {
			consec++
			if consec >= minRounds {
				return true
			}
		} else if r.TotalFound > 0 {
			return false
		}
	}
	return false
}

func isMinSeedersReject(c DecisionCandidate) bool {
	if strings.Contains(c.Reason, "最低做种数") || strings.Contains(strings.ToLower(c.Reason), "min_seeders") {
		return true
	}
	for _, tr := range c.Traces {
		if !tr.Passed && (tr.RuleID == "l1_min_seeders" || strings.Contains(tr.Label, "最低做种数") || strings.Contains(tr.Reason, "做种数")) {
			return true
		}
	}
	return false
}

func shouldColdProbe(sub *SubscribeRecord, meta *MediaMeta, rec *RouteRecord, cfg Config, now time.Time) bool {
	// 每个新订阅仅在创建后 24 小时内最多冷启动探测 1 次，避免长期未出片源的待映电影反复空扫触发站点熔断；
	// 后续全部依赖每 20 分钟一次的 6 站首页最新流 O(6) 捕获。
	if rec.LastColdProbeAt > 0 {
		return false
	}
	createdUnix := parseSubscribeCreatedUnix(sub.Date)
	if createdUnix <= 0 || now.Unix()-createdUnix > 24*3600 {
		return false
	}
	if normalizeMediaType(sub.Type) == "电视剧" && len(sub.CompletedEpisodes) > 0 {
		return false
	}
	today := now.Format("2006-01-02")
	if normalizeMediaType(sub.Type) == "电影" {
		if meta != nil && meta.ReleaseDate != "" && len(strings.TrimSpace(meta.ReleaseDate)) >= 10 && meta.ReleaseDate > today {
			return false // 尚未上映不探测
		}
		return true
	}
	if meta != nil && meta.FirstAirDate != "" && len(strings.TrimSpace(meta.FirstAirDate)) >= 10 && meta.FirstAirDate > today {
		return false // 尚未开播不探测
	}
	return true
}

func resolvePrimaryProfileName(sub *SubscribeRecord, globalGroups []string, profiles []FilterProfileSummary) string {
	byName := make(map[string]FilterProfileSummary, len(profiles))
	for _, p := range profiles {
		if p.Enabled {
			byName[p.Name] = p
		}
	}
	pool := sub.FilterGroups
	if len(pool) == 0 {
		pool = globalGroups
	}
	mt := normalizeMediaType(sub.Type)
	cat := strings.TrimSpace(sub.MediaCategory)

	// 1. 精确匹配二级分类
	if cat != "" {
		for _, name := range pool {
			p, ok := byName[name]
			if !ok || p.IsPreFilter {
				continue
			}
			if p.MediaType != "" && normalizeMediaType(p.MediaType) != mt {
				continue
			}
			for _, pc := range webui.SplitCSV(p.Category) {
				if strings.EqualFold(pc, cat) {
					return p.Name
				}
			}
			if strings.EqualFold(p.Name, cat) {
				return p.Name
			}
		}
	}
	// 2. 匹配同媒体类型规则组
	for _, name := range pool {
		p, ok := byName[name]
		if !ok || p.IsPreFilter {
			continue
		}
		if p.MediaType == "" || normalizeMediaType(p.MediaType) == mt {
			return p.Name
		}
	}
	return "default"
}

func isEligibleSubscribe(sub *SubscribeRecord, cfg Config, excludeIDs map[string]bool, excludeKWs []string) bool {
	st := strings.ToUpper(strings.TrimSpace(sub.State))
	if st != "N" && st != "R" {
		return false
	}
	if (sub.BestVersion || sub.BestVersionFull) && !cfg.ManageBestVersion {
		return false
	}
	if excludeIDs[strconv.FormatInt(sub.ID, 10)] {
		return false
	}
	for _, kw := range excludeKWs {
		if kw == "" {
			continue
		}
		if strings.Contains(strings.ToLower(sub.Name), strings.ToLower(kw)) ||
			strings.Contains(strings.ToLower(sub.UserNote), strings.ToLower(kw)) {
			return false
		}
	}
	return true
}

func hasEnabledPreFilterProfile(profiles []FilterProfileSummary, name string) bool {
	target := strings.TrimSpace(name)
	if target == "" {
		return false
	}
	for _, p := range profiles {
		if p.Enabled && p.IsPreFilter && strings.EqualFold(strings.TrimSpace(p.Name), target) {
			return true
		}
	}
	return false
}

func inferCurrentTier(subSites []int64, tiers *TierResolution) TierLevel {
	if len(subSites) == 0 {
		return Tier3
	}
	if sameInt64Set(subSites, tiers.Tier1IDs) {
		return Tier1
	}
	if sameInt64Set(subSites, tiers.Tier2Set) {
		return Tier2
	}
	return Tier3
}

func describeTransition(sub *SubscribeRecord, rec *RouteRecord, targetTier TierLevel, targetSites []int64, targetGroups []string, tiers *TierResolution) string {
	var parts []string
	if !sameInt64Set(sub.Sites, targetSites) {
		parts = append(parts, fmt.Sprintf("站点 %s → %s", formatSitesBrief(sub.Sites, tiers), formatSitesBrief(targetSites, tiers)))
	}
	if !sameStringSlice(sub.FilterGroups, targetGroups) {
		parts = append(parts, fmt.Sprintf("规则组 → %s", formatGroupsBrief(targetGroups)))
	}
	if len(parts) == 0 {
		return targetTier.Label()
	}
	return strings.Join(parts, "；")
}

// buildAuditPlanSignature 生成结构化状态签名（不含每分钟递减的倒计时文本），防止观察模式反复刷屏。
func buildAuditPlanSignature(rec *RouteRecord, targetTier TierLevel, targetSites []int64, targetGroups []string) string {
	var b strings.Builder
	b.WriteString(string(rec.Mode))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(int(targetTier)))
	b.WriteByte('|')
	sCopy := append([]int64(nil), targetSites...)
	sort.Slice(sCopy, func(i, j int) bool { return sCopy[i] < sCopy[j] })
	for i, id := range sCopy {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	b.WriteByte('|')
	b.WriteString(strings.Join(targetGroups, ","))
	b.WriteByte('|')
	if rec.OldFallbackRelaxed {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
	if len(rec.Watches) > 0 {
		wks := make([]string, 0, len(rec.Watches))
		for k := range rec.Watches {
			wks = append(wks, k)
		}
		sort.Strings(wks)
		for _, k := range wks {
			w := rec.Watches[k]
			if w == nil {
				continue
			}
			b.WriteString(k)
			b.WriteByte(':')
			b.WriteString(w.Tier2Site)
			b.WriteByte('/')
			b.WriteString(w.Tier3Site)
			if w.Tier2EnteredAt > 0 {
				b.WriteString("/t2")
			}
			b.WriteByte(';')
		}
	}
	return b.String()
}

// ==================== 字符串与时间工具 ====================

func collectSubNames(sub *SubscribeRecord, meta *MediaMeta) []string {
	var list []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" {
			list = append(list, s)
		}
	}
	add(sub.Name)
	add(sub.Keyword)
	if meta != nil {
		add(meta.Title)
		add(meta.OriginalTitle)
		for _, a := range meta.Aliases {
			add(a)
		}
	}
	return dedupeStrings(list)
}

func matchTitleName(normCombined, rawCombined, candidate string) bool {
	c := strings.TrimSpace(candidate)
	if c == "" {
		return false
	}
	if hasCJK(c) {
		if len([]rune(c)) < 2 {
			return false
		}
		if strings.Contains(strings.ToLower(rawCombined), strings.ToLower(c)) {
			return true
		}
		nc := normalizeMatchText(c)
		return len([]rune(nc)) >= 2 && strings.Contains(normCombined, nc)
	}
	nc := normalizeMatchText(c)
	if len(nc) < 3 {
		return false
	}
	// ASCII 标题按词边界匹配，避免 "Dark" 误撞 "Darkness"
	padded := " " + normCombined + " "
	return strings.Contains(padded, " "+nc+" ")
}

func normalizeMatchText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = reNormStrip.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai) {
			return true
		}
	}
	return false
}

func normalizeMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影":
		return "电影"
	case "tv", "电视剧", "剧集":
		return "电视剧"
	default:
		return strings.TrimSpace(raw)
	}
}

func extractYearStr(raw string) string {
	if m := reYear4.FindStringSubmatch(raw); len(m) == 2 {
		return m[1]
	}
	return ""
}

func parseFlexDate(raw string) (time.Time, bool) {
	// 仅解析完整的 YYYY-MM-DD 精确日期，避免将仅 4 位年份（如 "2026"）误当成当年 1 月 1 日导致新片被误判老电影
	s := strings.TrimSpace(raw)
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseFlexTimestampUnix(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func parseSubscribeCreatedUnix(raw string) int64 {
	return parseFlexTimestampUnix(raw)
}

func parseTorrentPubDateUnix(raw string, loc *time.Location) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if loc == nil {
		loc = time.Local
	}
	for _, layout := range []string{time.RFC3339, time.RFC1123Z, time.RFC1123, "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func metaCacheKey(sub *SubscribeRecord) string {
	sn := 0
	if sub.Season != nil {
		sn = *sub.Season
	}
	return fmt.Sprintf("%s:%d:%s:%d", normalizeMediaType(sub.Type), sub.TMDBID, strings.TrimSpace(sub.DoubanID), sn)
}

func watchLabel(w *EpisodeWatch) string {
	if w.Key == "movie" {
		return "电影"
	}
	if w.Key == "season" {
		return "整季"
	}
	return w.Key
}

func formatRemaining(sec int64) string {
	if sec <= 0 {
		return "即将升级"
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	if m < 1 {
		return "<1m"
	}
	return fmt.Sprintf("%dm", m)
}

func formatSitesBrief(ids []int64, tiers *TierResolution) string {
	if len(ids) == 0 {
		return "全站"
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if tiers != nil {
			if s, ok := tiers.ByID[id]; ok && s.Name != "" {
				names = append(names, s.Name)
				continue
			}
		}
		names = append(names, "#"+strconv.FormatInt(id, 10))
	}
	return strings.Join(names, "/")
}

func formatGroupsBrief(groups []string) string {
	if len(groups) == 0 {
		return "默认全局"
	}
	if len(groups) > 3 {
		return fmt.Sprintf("%s等%d组", groups[len(groups)-1], len(groups))
	}
	return strings.Join(groups, ",")
}

func formatSubTitle(sub *SubscribeRecord) string {
	if sub == nil {
		return ""
	}
	if normalizeMediaType(sub.Type) == "电视剧" && sub.Season != nil && *sub.Season > 0 {
		return fmt.Sprintf("%s S%02d", sub.Name, *sub.Season)
	}
	if sub.Year != "" {
		return fmt.Sprintf("%s (%s)", sub.Name, sub.Year)
	}
	return sub.Name
}

func modeTag(dryRun bool) string {
	if dryRun {
		return "观察"
	}
	return "正式"
}

func sameInt64Set(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	ma := make(map[int64]int, len(a))
	for _, v := range a {
		ma[v]++
	}
	for _, v := range b {
		if ma[v] <= 0 {
			return false
		}
		ma[v]--
	}
	return true
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func appendUniqueString(list []string, item string) []string {
	out := append([]string(nil), list...)
	for _, s := range out {
		if s == item {
			return out
		}
	}
	return append(out, item)
}

func containsString(list []string, item string) bool {
	for _, s := range list {
		if s == item {
			return true
		}
	}
	return false
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func toLowerSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, it := range items {
		if s := strings.ToLower(strings.TrimSpace(it)); s != "" {
			out[s] = true
		}
	}
	return out
}

func nonEmptyOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func truncateStr(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "..."
}

func minPositiveInt64(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
