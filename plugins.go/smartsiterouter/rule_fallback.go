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

	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

type ruleFallbackCandidate struct {
	Stage     RuleTierLevel // RuleTierStrict(严规线索) | RuleTierRelaxAux(Stage1) | RuleTierMPBase(Stage2)
	Site      SiteInfo
	Tor       TorrentResource
	WatchKeys []string
	SeenUnix  int64
	RoundIdx  int // >=0 表示来自 decisions 轮次索引；-1 表示来自首页流
}

func snapshotSubRules(sub *SubscribeRecord) SubRuleSnapshot {
	if sub == nil {
		return SubRuleSnapshot{}
	}
	return SubRuleSnapshot{
		Resolution: strings.TrimSpace(sub.Resolution),
		Quality:    strings.TrimSpace(sub.Quality),
		Effect:     strings.TrimSpace(sub.Effect),
		Include:    strings.TrimSpace(sub.Include),
		Exclude:    strings.TrimSpace(sub.Exclude),
	}
}

func sameRuleSnapshot(a, b SubRuleSnapshot) bool {
	return strings.TrimSpace(a.Resolution) == strings.TrimSpace(b.Resolution) &&
		strings.TrimSpace(a.Quality) == strings.TrimSpace(b.Quality) &&
		strings.TrimSpace(a.Effect) == strings.TrimSpace(b.Effect) &&
		strings.TrimSpace(a.Include) == strings.TrimSpace(b.Include) &&
		strings.TrimSpace(a.Exclude) == strings.TrimSpace(b.Exclude)
}

// diffRulePatch 返回从 cur 变更为 target 所需的增量 PATCH 字段（空串表示清空 MP 订阅字段）。
func diffRulePatch(cur, target SubRuleSnapshot) map[string]any {
	patch := map[string]any{}
	if strings.TrimSpace(cur.Resolution) != strings.TrimSpace(target.Resolution) {
		patch["resolution"] = strings.TrimSpace(target.Resolution)
	}
	if strings.TrimSpace(cur.Quality) != strings.TrimSpace(target.Quality) {
		patch["quality"] = strings.TrimSpace(target.Quality)
	}
	if strings.TrimSpace(cur.Effect) != strings.TrimSpace(target.Effect) {
		patch["effect"] = strings.TrimSpace(target.Effect)
	}
	if strings.TrimSpace(cur.Include) != strings.TrimSpace(target.Include) {
		patch["include"] = strings.TrimSpace(target.Include)
	}
	if strings.TrimSpace(cur.Exclude) != strings.TrimSpace(target.Exclude) {
		patch["exclude"] = strings.TrimSpace(target.Exclude)
	}
	return patch
}

// syncRuleBaseline 初始化或同步规则基线：
// 1) 独立使用 RuleBaselineSaved，无缝兼容旧版 KV 记录，绝不把存量 4K 规则当空串覆盖；
// 2) 当处于严规态且用户手工修改了订阅规则时，自动刷新基线以尊重用户修改。
func syncRuleBaseline(rec *RouteRecord, sub *SubscribeRecord, ruleDryRun bool) bool {
	if rec == nil || sub == nil {
		return false
	}
	dirty := false
	cur := snapshotSubRules(sub)
	if !rec.RuleBaselineSaved {
		rec.OrigRules = cur
		rec.AppliedRules = cur
		rec.AppliedRuleStage = RuleTierStrict
		rec.RuleBaselineSaved = true
		dirty = true
	} else if !ruleDryRun && rec.AppliedRuleStage == RuleTierStrict && !sameRuleSnapshot(cur, rec.AppliedRules) {
		rec.OrigRules = cur
		rec.AppliedRules = cur
		rec.RuleWatches = map[string]*RuleWatch{}
		rec.RuleDegradedKeys = map[string]RuleTierLevel{}
		rec.RuleLockedStage = RuleTierStrict
		rec.ConsecDegradedEps = 0
		dirty = true
	}
	if rec.RuleWatches == nil {
		rec.RuleWatches = map[string]*RuleWatch{}
	}
	if rec.RuleDegradedKeys == nil {
		rec.RuleDegradedKeys = map[string]RuleTierLevel{}
	}
	return dirty
}

func hasRelaxableAux(orig SubRuleSnapshot, relaxSet map[string]bool, keepInclude bool) bool {
	if relaxSet["include"] && !keepInclude && strings.TrimSpace(orig.Include) != "" {
		return true
	}
	if relaxSet["effect"] && strings.TrimSpace(orig.Effect) != "" {
		return true
	}
	if relaxSet["quality"] && strings.TrimSpace(orig.Quality) != "" {
		return true
	}
	return false
}

func hasRelaxablePrimary(orig SubRuleSnapshot, relaxSet map[string]bool) bool {
	if relaxSet["resolution"] && strings.TrimSpace(orig.Resolution) != "" {
		return true
	}
	if relaxSet["exclude"] && strings.TrimSpace(orig.Exclude) != "" {
		return true
	}
	return false
}

func hasAnyRelaxableRule(orig SubRuleSnapshot, relaxSet map[string]bool, keepInclude bool) bool {
	return hasRelaxableAux(orig, relaxSet, keepInclude) || hasRelaxablePrimary(orig, relaxSet)
}

func computeTargetRulesForStage(orig SubRuleSnapshot, stage RuleTierLevel, relaxSet map[string]bool, keepInclude bool) SubRuleSnapshot {
	out := orig
	if stage == RuleTierStrict {
		return out
	}
	// Stage 1：先放宽附加严规（include / effect / quality），保留分辨率（4K）与 exclude
	if relaxSet["include"] && !keepInclude {
		out.Include = ""
	}
	if relaxSet["effect"] {
		out.Effect = ""
	}
	if relaxSet["quality"] {
		out.Quality = ""
	}
	if stage == RuleTierRelaxAux {
		return out
	}
	// Stage 2：进一步放宽 resolution（及勾选时的 exclude），退回 MP 底层规则
	if relaxSet["resolution"] {
		out.Resolution = ""
	}
	if relaxSet["exclude"] {
		out.Exclude = ""
	}
	return out
}

func formatRuleSnapshotBrief(r SubRuleSnapshot) string {
	var parts []string
	if r.Resolution != "" {
		res := r.Resolution
		if strings.Contains(res, "4K") || strings.Contains(res, "2160") {
			res = "4K"
		}
		parts = append(parts, "分辨率:"+truncateStr(res, 16))
	}
	if r.Include != "" {
		parts = append(parts, "包含:"+truncateStr(r.Include, 18))
	}
	if r.Effect != "" {
		parts = append(parts, "特效:"+truncateStr(r.Effect, 14))
	}
	if r.Quality != "" {
		parts = append(parts, "质量:"+truncateStr(r.Quality, 14))
	}
	if r.Exclude != "" {
		parts = append(parts, "排除:已设")
	}
	if len(parts) == 0 {
		return "MP底层规则"
	}
	return strings.Join(parts, " / ")
}

func passRulesSnapshot(rules SubRuleSnapshot, tor TorrentResource) bool {
	combined := strings.TrimSpace(tor.Title + " " + tor.Description + " " + strings.Join(tor.Labels, " "))
	if s := strings.TrimSpace(rules.Exclude); s != "" {
		if re, err := regexp.Compile("(?i)" + s); err == nil && re.MatchString(combined) {
			return false
		}
	}
	if s := strings.TrimSpace(rules.Include); s != "" {
		if re, err := regexp.Compile("(?i)" + s); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	if s := strings.TrimSpace(rules.Resolution); s != "" {
		pat := s
		if strings.EqualFold(pat, "4K") {
			pat = "4K|2160p|x2160"
		}
		if re, err := regexp.Compile("(?i)" + pat); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	if s := strings.TrimSpace(rules.Quality); s != "" {
		if re, err := regexp.Compile("(?i)" + s); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	if s := strings.TrimSpace(rules.Effect); s != "" {
		if re, err := regexp.Compile("(?i)" + s); err == nil && !re.MatchString(combined) {
			return false
		}
	}
	return true
}

// classifyCandidateRuleStage 判断候选种子满足哪个规则档位：
// Stage 0 = 满足原订阅严规；Stage 1 = 仅放宽附加严规即满足（保4K）；Stage 2 = 退回 MP 底层规则后满足。
func classifyCandidateRuleStage(
	orig SubRuleSnapshot,
	relaxSet map[string]bool,
	keepInclude bool,
	twoStage bool,
	tor TorrentResource,
) (RuleTierLevel, bool) {
	if passRulesSnapshot(orig, tor) {
		return RuleTierStrict, true
	}
	canStage1 := twoStage && hasRelaxableAux(orig, relaxSet, keepInclude) && hasRelaxablePrimary(orig, relaxSet)
	if canStage1 {
		s1Rules := computeTargetRulesForStage(orig, RuleTierRelaxAux, relaxSet, keepInclude)
		if passRulesSnapshot(s1Rules, tor) {
			return RuleTierRelaxAux, true
		}
	}
	s2Rules := computeTargetRulesForStage(orig, RuleTierMPBase, relaxSet, keepInclude)
	if passRulesSnapshot(s2Rules, tor) {
		return RuleTierMPBase, true
	}
	return RuleTierStrict, false
}

func isSubscribeRuleRejectReason(reason string) bool {
	if strings.TrimSpace(reason) == "" {
		return false
	}
	for _, kw := range []string{
		"不满足订阅分辨率",
		"不满足订阅包含规则",
		"不满足订阅质量",
		"不满足订阅特效",
		"命中订阅排除规则",
	} {
		if strings.Contains(reason, kw) {
			return true
		}
	}
	return false
}

func isCategoryInCSV(cat string, csv string) bool {
	c := strings.TrimSpace(cat)
	if c == "" || strings.TrimSpace(csv) == "" {
		return false
	}
	for _, it := range webui.SplitCSV(csv) {
		if strings.EqualFold(strings.TrimSpace(it), c) {
			return true
		}
	}
	return false
}

func resolveSiteInfoFromDecision(c DecisionCandidate, tiers *TierResolution) SiteInfo {
	if tiers != nil {
		domKey := normalizeSiteDomainKey(c.SiteDomain)
		nameLow := strings.ToLower(strings.TrimSpace(c.SiteName))
		for _, s := range tiers.AllActive {
			if domKey != "" && normalizeSiteDomainKey(s.Domain) == domKey {
				return s
			}
			if nameLow != "" && strings.ToLower(strings.TrimSpace(s.Name)) == nameLow {
				return s
			}
		}
	}
	return SiteInfo{
		Name:   nonEmptyOr(c.SiteName, c.SiteDomain),
		Domain: c.SiteDomain,
	}
}

func matchDecisionCandidateKeys(sub *SubscribeRecord, meta *MediaMeta, c DecisionCandidate, tor TorrentResource) []string {
	if normalizeMediaType(sub.Type) == "电视剧" && len(c.Episodes) > 0 {
		doneSet := make(map[int]bool, len(sub.CompletedEpisodes)+len(sub.InFlightEpisodes))
		for _, ep := range sub.CompletedEpisodes {
			doneSet[ep] = true
		}
		for _, ep := range sub.InFlightEpisodes {
			doneSet[ep] = true
		}
		seen := map[string]bool{}
		var out []string
		for _, ep := range c.Episodes {
			if ep <= 0 || doneSet[ep] {
				continue
			}
			if sub.StartEpisode > 0 && ep < sub.StartEpisode {
				continue
			}
			k := fmt.Sprintf("E%02d", ep)
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
		if len(out) > 0 {
			return out
		}
		// 明确给出了集号且全部已入库/在途，说明是旧集记录，直接丢弃
		return nil
	}
	return matchTorrentToSubscribeOpts(sub, meta, tor, true)
}

// extractDecisionRuleCandidates 从 MP 订阅决策历史中提取因订阅严规被拒但可能符合 MP 底层规则的候选，
// 同时标记已存在严规合规源的目标集以防误降级。
func extractDecisionRuleCandidates(
	sub *SubscribeRecord,
	meta *MediaMeta,
	dec *DecisionSummary,
	orig SubRuleSnapshot,
	relaxSet map[string]bool,
	keepInclude bool,
	origAllowed map[int64]bool,
	tiers *TierResolution,
	cfg Config,
	mode RouteMode,
	now time.Time,
) (cands []ruleFallbackCandidate, strictSeen map[string]bool) {
	strictSeen = map[string]bool{}
	if dec == nil || len(dec.Rounds) == 0 {
		return nil, strictSeen
	}

	nowUnix := now.Unix()
	maxAgeDays := cfg.MaxChasingTorrentDays
	if maxAgeDays <= 0 {
		maxAgeDays = 30
	}
	if mode == ModeOld || normalizeMediaType(sub.Type) == "电影" {
		if maxAgeDays < 60 {
			maxAgeDays = 60
		}
	}
	maxAgeSec := int64(maxAgeDays) * 24 * 3600

	// 按时间从旧到新排序，确保拿到最早有效拦截时间
	rounds := append([]DecisionRound(nil), dec.Rounds...)
	sort.Slice(rounds, func(i, j int) bool {
		return rounds[i].Timestamp < rounds[j].Timestamp
	})

	for rIdx, r := range rounds {
		roundUnix := parseFlexTimestampUnix(r.Timestamp)
		if roundUnix > 0 && nowUnix-roundUnix > maxAgeSec {
			continue
		}
		seenUnix := nowUnix
		if cfg.RuleUseDecisionTime && roundUnix > 0 && roundUnix <= nowUnix {
			seenUnix = roundUnix
		}

		// 先检查本轮是否已有严规合规源（通过了订阅规则与底层规则，处于 selected 或非 rejected_l1）
		roundStrictKeys := map[string]bool{}
		for _, c := range r.Candidates {
			if c.Outcome == "selected" || c.Outcome == "downloaded" || c.Outcome == "passed" {
				tor := TorrentResource{
					Title:       c.Title,
					Description: c.Description,
					Size:        c.Size,
					Seeders:     c.Seeders,
					SiteName:    c.SiteName,
					SiteDomain:  c.SiteDomain,
				}
				for _, wk := range matchDecisionCandidateKeys(sub, meta, c, tor) {
					roundStrictKeys[wk] = true
					strictSeen[wk] = true
				}
			}
		}

		for _, c := range r.Candidates {
			if !isSubscribeRuleRejectReason(c.Reason) {
				continue
			}
			sInfo := resolveSiteInfoFromDecision(c, tiers)
			if origAllowed != nil && sInfo.ID > 0 && !origAllowed[sInfo.ID] {
				continue
			}
			tor := TorrentResource{
				SiteID:      sInfo.ID,
				SiteName:    sInfo.Name,
				SiteDomain:  sInfo.Domain,
				Title:       c.Title,
				Description: c.Description,
				Size:        c.Size,
				Seeders:     c.Seeders,
			}
			wks := matchDecisionCandidateKeys(sub, meta, c, tor)
			if len(wks) == 0 {
				continue
			}
			// 过滤掉本轮已有严规源的目标集
			var filteredWKs []string
			for _, wk := range wks {
				if !roundStrictKeys[wk] {
					filteredWKs = append(filteredWKs, wk)
				}
			}
			if len(filteredWKs) == 0 {
				continue
			}
			stage, ok := classifyCandidateRuleStage(orig, relaxSet, keepInclude, cfg.RuleTwoStage, tor)
			if !ok || stage == RuleTierStrict {
				continue
			}
			cands = append(cands, ruleFallbackCandidate{
				Stage:     stage,
				Site:      sInfo,
				Tor:       tor,
				WatchKeys: filteredWKs,
				SeenUnix:  seenUnix,
				RoundIdx:  rIdx,
			})
		}
	}
	return cands, strictSeen
}

// verifyRuleCandidatesWithPK 批量调用 MP 原生 ruletest/pk 验证候选是否符合 MP 底层规则（前置过滤 + 分类规则组 L1/L2）。
func (p *Plugin) verifyRuleCandidatesWithPK(
	ctx context.Context,
	subID int64,
	profileName string,
	cands []ruleFallbackCandidate,
	bypassMinSeeders bool,
) []ruleFallbackCandidate {
	if len(cands) == 0 {
		return nil
	}
	var toEval []ruleFallbackCandidate
	var toEvalReq []RuleTestCandidate
	var passed []ruleFallbackCandidate

	now := p.now().Unix()
	p.pkMu.Lock()
	for _, rc := range cands {
		evalSeeders := rc.Tor.Seeders
		// decisions 中被订阅规则提前拦截的候选常无 seeders 字段（0），且 /ruletest/pk 会全局串联「老资源最低做种」前置组；
		// 验真 MP 底层画质/字幕/片源规则时抬升做种数，避免未填做种数或刚发新种被误拒。
		if bypassMinSeeders || evalSeeders <= 0 {
			if evalSeeders < 100 {
				evalSeeders = 100
			}
		}
		ck := fmt.Sprintf("rf|%d|%s|%s|%s|%d", subID, profileName, nonEmptyOr(rc.Tor.InfoHash, rc.Tor.Title), rc.Site.Domain, evalSeeders)
		if ent, ok := p.pkCache[ck]; ok && now < ent.expire {
			if ent.passed {
				passed = append(passed, rc)
			}
			continue
		}
		freePct := 0.0
		if rc.Tor.DownloadVolumeFactor == 0 && rc.Tor.SiteID > 0 {
			freePct = 100
		} else if rc.Tor.DownloadVolumeFactor > 0 && rc.Tor.DownloadVolumeFactor < 1 {
			freePct = (1 - rc.Tor.DownloadVolumeFactor) * 100
		}
		toEval = append(toEval, rc)
		toEvalReq = append(toEvalReq, RuleTestCandidate{
			Title:       rc.Tor.Title,
			Subtitle:    rc.Tor.Description,
			SizeBytes:   rc.Tor.Size,
			Seeders:     evalSeeders,
			SiteName:    rc.Site.Name,
			FreePercent: freePct,
		})
	}
	p.pkMu.Unlock()

	if len(toEvalReq) == 0 {
		return passed
	}
	results, err := p.api.EvaluateRulePK(ctx, profileName, toEvalReq)
	if err != nil {
		return passed
	}
	resByIdx := make(map[int]RuleTestResult, len(results))
	for _, r := range results {
		resByIdx[r.Index] = r
	}
	p.pkMu.Lock()
	for i, rc := range toEval {
		evalSeeders := rc.Tor.Seeders
		if bypassMinSeeders || evalSeeders <= 0 {
			if evalSeeders < 100 {
				evalSeeders = 100
			}
		}
		r, ok := resByIdx[i]
		okPass := ok && r.Passed
		ck := fmt.Sprintf("rf|%d|%s|%s|%s|%d", subID, profileName, nonEmptyOr(rc.Tor.InfoHash, rc.Tor.Title), rc.Site.Domain, evalSeeders)
		p.pkCache[ck] = pkCacheEntry{passed: okPass, expire: now + 6*3600}
		if okPass {
			passed = append(passed, rc)
		}
	}
	p.pkMu.Unlock()
	return passed
}

// recordRuleWatchSightings 写入通过 MP 底层规则验真的兜底线索，按轮次去重统计 BlockedRounds。
func recordRuleWatchSightings(rec *RouteRecord, passed []ruleFallbackCandidate, now time.Time) bool {
	if rec == nil || len(passed) == 0 {
		return false
	}
	if rec.RuleWatches == nil {
		rec.RuleWatches = map[string]*RuleWatch{}
	}
	changed := false
	roundSets := map[string]map[int]bool{}

	for _, rc := range passed {
		if rc.Stage == RuleTierStrict {
			continue
		}
		seenUnix := rc.SeenUnix
		if seenUnix <= 0 {
			seenUnix = now.Unix()
		}
		for _, wk := range rc.WatchKeys {
			w := rec.RuleWatches[wk]
			if w == nil {
				w = &RuleWatch{Key: wk}
				if strings.HasPrefix(wk, "E") {
					if ep, err := strconv.Atoi(strings.TrimPrefix(wk, "E")); err == nil {
						w.Episode = ep
					}
				}
				rec.RuleWatches[wk] = w
				changed = true
			}
			switch rc.Stage {
			case RuleTierRelaxAux:
				if w.Stage1FirstSeen == 0 || seenUnix < w.Stage1FirstSeen {
					w.Stage1FirstSeen = seenUnix
					w.Stage1Site = rc.Site.Name
					w.Stage1Title = truncateStr(rc.Tor.Title, 80)
					changed = true
				}
			case RuleTierMPBase:
				if w.Stage2FirstSeen == 0 || seenUnix < w.Stage2FirstSeen {
					w.Stage2FirstSeen = seenUnix
					w.Stage2Site = rc.Site.Name
					w.Stage2Title = truncateStr(rc.Tor.Title, 80)
					changed = true
				}
			}
			if rc.RoundIdx >= 0 {
				if roundSets[wk] == nil {
					roundSets[wk] = map[int]bool{}
				}
				roundSets[wk][rc.RoundIdx] = true
			}
		}
	}
	for wk, rs := range roundSets {
		if w := rec.RuleWatches[wk]; w != nil && len(rs) > w.BlockedRounds {
			w.BlockedRounds = len(rs)
			changed = true
		}
	}
	return changed
}

// reconcileRuleEpisodeProgress 追踪连载剧新入库/在途集，实现「单集收回 + 连续 N 集降级自动锁定 + 严规入库清零计数」。
func reconcileRuleEpisodeProgress(rec *RouteRecord, sub *SubscribeRecord, cfg Config) bool {
	if rec == nil || sub == nil || normalizeMediaType(sub.Type) != "电视剧" {
		return false
	}
	dirty := false
	doneSet := make(map[int]bool, len(sub.CompletedEpisodes)+len(sub.InFlightEpisodes))
	for _, ep := range sub.CompletedEpisodes {
		if ep > 0 {
			doneSet[ep] = true
		}
	}
	for _, ep := range sub.InFlightEpisodes {
		if ep > 0 {
			doneSet[ep] = true
		}
	}

	sortedDone := make([]int, 0, len(doneSet))
	for ep := range doneSet {
		sortedDone = append(sortedDone, ep)
	}
	sort.Ints(sortedDone)

	if !rec.RuleDoneSeeded {
		rec.RuleLastSeenDoneEps = sortedDone
		rec.RuleDoneSeeded = true
		dirty = true
	} else {
		prevSet := make(map[int]bool, len(rec.RuleLastSeenDoneEps))
		for _, ep := range rec.RuleLastSeenDoneEps {
			prevSet[ep] = true
		}
		for _, ep := range sortedDone {
			if prevSet[ep] {
				continue
			}
			ek := fmt.Sprintf("E%02d", ep)
			degradedStage, wasDegraded := rec.RuleDegradedKeys[ek]
			if !wasDegraded && rec.AppliedRuleStage > RuleTierStrict {
				if seasonStage, ok := rec.RuleDegradedKeys["season"]; ok && seasonStage > RuleTierStrict {
					degradedStage = seasonStage
					wasDegraded = true
				}
			}
			if wasDegraded {
				rec.ConsecDegradedEps++
				delete(rec.RuleDegradedKeys, ek)
				if cfg.RuleLockAfterConsecEps > 0 && rec.ConsecDegradedEps >= cfg.RuleLockAfterConsecEps {
					lockStage := degradedStage
					if rec.AppliedRuleStage > lockStage {
						lockStage = rec.AppliedRuleStage
					}
					if lockStage > rec.RuleLockedStage {
						rec.RuleLockedStage = lockStage
					}
				}
				dirty = true
			} else if rec.AppliedRuleStage == RuleTierStrict {
				if rec.ConsecDegradedEps != 0 {
					rec.ConsecDegradedEps = 0
					dirty = true
				}
			}
		}
		if !sameIntSlice(rec.RuleLastSeenDoneEps, sortedDone) {
			rec.RuleLastSeenDoneEps = sortedDone
			dirty = true
		}
	}

	// 清理已完成/在途集的 RuleWatches，以便触发自动收回严规
	for k, w := range rec.RuleWatches {
		if w == nil {
			delete(rec.RuleWatches, k)
			dirty = true
			continue
		}
		if w.Episode > 0 && doneSet[w.Episode] {
			delete(rec.RuleWatches, k)
			dirty = true
		}
	}
	if sub.LackEpisode == 0 && len(sub.CompletedEpisodes) > 0 {
		if _, ok := rec.RuleWatches["season"]; ok {
			delete(rec.RuleWatches, "season")
			dirty = true
		}
	}
	return dirty
}

func sameIntSlice(a, b []int) bool {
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

// EvaluateRuleFallback 计算单条订阅的目标规则降级档位、目标字段快照、下次切换时间、已到期触发键列表与说明。
func EvaluateRuleFallback(
	rec *RouteRecord,
	sub *SubscribeRecord,
	cfg Config,
	strictSeenKeys map[string]bool,
	now time.Time,
) (RuleTierLevel, SubRuleSnapshot, int64, []string, string) {
	orig := rec.OrigRules
	if !cfg.RuleFallbackEnabled {
		return RuleTierStrict, orig, 0, nil, "规则降级未启用"
	}
	if isCategoryInCSV(sub.MediaCategory, cfg.RuleExcludeCategories) {
		return RuleTierStrict, orig, 0, nil, "分类已豁免规则降级"
	}
	relaxSet := cfg.RuleRelaxFieldSet()
	keepInclude := isCategoryInCSV(sub.MediaCategory, cfg.RuleKeepIncludeCategories)
	if !hasAnyRelaxableRule(orig, relaxSet, keepInclude) {
		return RuleTierStrict, orig, 0, nil, "无订阅填充限制（默认走 MP 底层规则）"
	}

	// 手动覆盖（1=强制严规, 2=强制Stage1, 3=强制Stage2）
	switch rec.ManualOverrideRule {
	case 1:
		return RuleTierStrict, orig, 0, nil, "手动锁定保持原订阅严规"
	case 2:
		st := RuleTierRelaxAux
		if !hasRelaxableAux(orig, relaxSet, keepInclude) {
			st = RuleTierMPBase
		}
		return st, computeTargetRulesForStage(orig, st, relaxSet, keepInclude), 0, nil, "手动指定 " + st.Label()
	case 3:
		return RuleTierMPBase, computeTargetRulesForStage(orig, RuleTierMPBase, relaxSet, keepInclude), 0, nil, "手动指定 " + RuleTierMPBase.Label()
	}

	// 推进连载剧集进度（智能收回 + 连续 N 集降级锁定 + 严规入库清零）
	reconcileRuleEpisodeProgress(rec, sub, cfg)

	// 严规合规源已存在时，清除对应目标集的降级线索，严防有 4K 时误降级
	for wk := range strictSeenKeys {
		delete(rec.RuleWatches, wk)
	}
	// 站点梯队已捕获他站严规线索的集同样屏蔽规则降级
	for wk := range rec.Watches {
		delete(rec.RuleWatches, wk)
	}

	// 连载剧连续 N 集降级后已锁定
	if rec.RuleLockedStage > RuleTierStrict {
		targetRules := computeTargetRulesForStage(orig, rec.RuleLockedStage, relaxSet, keepInclude)
		return rec.RuleLockedStage, targetRules, 0, nil,
			fmt.Sprintf("已连续 %d 集触发降级并锁定（%s）", rec.ConsecDegradedEps, rec.RuleLockedStage.Label())
	}

	if len(rec.RuleWatches) == 0 {
		if rec.AppliedRuleStage > RuleTierStrict {
			return RuleTierStrict, orig, 0, nil, "目标集已入库/已有严规源，自动收回订阅严规"
		}
		return RuleTierStrict, orig, 0, nil, "保持订阅严规（暂无兜底触发线索）"
	}

	nowUnix := now.Unix()
	var waitHours float64
	switch {
	case rec.Mode == ModeOld:
		waitHours = cfg.RuleOldWaitHours
	case normalizeMediaType(sub.Type) == "电影":
		waitHours = cfg.RuleWaitHoursMovie
	default:
		waitHours = cfg.RuleWaitHoursTV
	}
	waitSec := int64(math.Round(waitHours * 3600))
	canTwoStage := cfg.RuleTwoStage && hasRelaxableAux(orig, relaxSet, keepInclude) && hasRelaxablePrimary(orig, relaxSet)

	bestStage := RuleTierStrict
	var earliestNext int64
	var readyKeys []string
	var notes []string

	keys := make([]string, 0, len(rec.RuleWatches))
	for k := range rec.RuleWatches {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		w := rec.RuleWatches[k]
		if w == nil {
			continue
		}
		earliest := minPositiveInt64(w.Stage1FirstSeen, w.Stage2FirstSeen)
		if earliest == 0 {
			continue
		}
		label := ruleWatchLabel(w)

		// 老资源需满足最低拦截轮数门槛（首页流已满追新时长的除外）
		if rec.Mode == ModeOld && cfg.RuleOldMinBlockedRounds > 0 && w.BlockedRounds < cfg.RuleOldMinBlockedRounds {
			// 若没有轮次信息（纯流扫描），则需等待满等待时长
			if w.BlockedRounds > 0 {
				notes = append(notes, fmt.Sprintf("%s 已拦截 %d/%d 轮（待满轮次后快降）", label, w.BlockedRounds, cfg.RuleOldMinBlockedRounds))
				continue
			}
		}

		if !canTwoStage {
			readyAt := earliest + waitSec
			if nowUnix >= readyAt {
				if RuleTierMPBase > bestStage {
					bestStage = RuleTierMPBase
				}
				readyKeys = append(readyKeys, k)
				src := nonEmptyOr(w.Stage2Site, w.Stage1Site)
				notes = append(notes, fmt.Sprintf("%s 等待严规超时，降级 MP 底层规则[%s]", label, src))
			} else {
				rem := formatRemaining(readyAt - nowUnix)
				src := nonEmptyOr(w.Stage2Site, w.Stage1Site)
				notes = append(notes, fmt.Sprintf("%s 已有底层源[%s]，距降级还剩 %s", label, src, rem))
				if earliestNext == 0 || readyAt < earliestNext {
					earliestNext = readyAt
				}
			}
			continue
		}

		// 渐进两段模式（订阅同时有附加严规如 HDR/国语 和 分辨率 4K）
		if w.Stage1FirstSeen > 0 {
			s1ReadyAt := w.Stage1FirstSeen + waitSec
			if nowUnix < s1ReadyAt {
				rem := formatRemaining(s1ReadyAt - nowUnix)
				notes = append(notes, fmt.Sprintf("%s 已有 4K 兜底源[%s]，距放宽附加规则还剩 %s", label, w.Stage1Site, rem))
				if earliestNext == 0 || s1ReadyAt < earliestNext {
					earliestNext = s1ReadyAt
				}
				continue
			}
			// 已满 Stage 1 等待期：先放宽附加严规，保 4K
			if w.Stage1EnteredAt == 0 {
				w.Stage1EnteredAt = nowUnix
			}
			stageForWatch := RuleTierRelaxAux
			if w.Stage2FirstSeen > 0 {
				s2Base := maxInt64(w.Stage1EnteredAt, w.Stage2FirstSeen)
				s2ReadyAt := s2Base + waitSec
				if nowUnix >= s2ReadyAt {
					stageForWatch = RuleTierMPBase
					notes = append(notes, fmt.Sprintf("%s Stage 1 仍无源，降级 MP 底层规则[%s]", label, w.Stage2Site))
				} else {
					rem := formatRemaining(s2ReadyAt - nowUnix)
					notes = append(notes, fmt.Sprintf("%s 已放宽附加规则(保4K)[%s]，距降 MP 底层还剩 %s", label, w.Stage1Site, rem))
					if earliestNext == 0 || s2ReadyAt < earliestNext {
						earliestNext = s2ReadyAt
					}
				}
			} else {
				notes = append(notes, fmt.Sprintf("%s 已放宽附加规则(保4K)[%s]", label, w.Stage1Site))
			}
			if stageForWatch > bestStage {
				bestStage = stageForWatch
			}
			readyKeys = append(readyKeys, k)
		} else if w.Stage2FirstSeen > 0 {
			// 压根没有 Stage 1 候选（连 4K SDR 都没有，只有 1080P 等），等满等待期直降 Stage 2 不白等两轮
			s2ReadyAt := w.Stage2FirstSeen + waitSec
			if nowUnix >= s2ReadyAt {
				if RuleTierMPBase > bestStage {
					bestStage = RuleTierMPBase
				}
				readyKeys = append(readyKeys, k)
				notes = append(notes, fmt.Sprintf("%s 仅见底层兜底源[%s]且等待超时，直降 MP 底层规则", label, w.Stage2Site))
			} else {
				rem := formatRemaining(s2ReadyAt - nowUnix)
				notes = append(notes, fmt.Sprintf("%s 仅见底层源[%s]，距直降 MP 底层还剩 %s", label, w.Stage2Site, rem))
				if earliestNext == 0 || s2ReadyAt < earliestNext {
					earliestNext = s2ReadyAt
				}
			}
		}
	}

	targetRules := computeTargetRulesForStage(orig, bestStage, relaxSet, keepInclude)
	note := "保持订阅严规（暂无兜底触发线索）"
	if len(notes) > 0 {
		if len(notes) > 2 {
			note = strings.Join(notes[:2], "；") + fmt.Sprintf(" 等%d项", len(notes))
		} else {
			note = strings.Join(notes, "；")
		}
	}
	return bestStage, targetRules, earliestNext, readyKeys, note
}

func ruleWatchLabel(w *RuleWatch) string {
	if w.Key == "movie" {
		return "电影"
	}
	if w.Key == "season" {
		return "整季"
	}
	return w.Key
}

func buildRuleAuditSignature(rec *RouteRecord, stage RuleTierLevel, targetRules SubRuleSnapshot) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(int(stage)))
	b.WriteByte('|')
	b.WriteString(targetRules.Resolution)
	b.WriteByte('|')
	b.WriteString(targetRules.Include)
	b.WriteByte('|')
	b.WriteString(targetRules.Effect)
	b.WriteByte('|')
	b.WriteString(targetRules.Quality)
	b.WriteByte('|')
	b.WriteString(targetRules.Exclude)
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(int(rec.RuleLockedStage)))
	b.WriteByte('|')
	if len(rec.RuleWatches) > 0 {
		wks := make([]string, 0, len(rec.RuleWatches))
		for k := range rec.RuleWatches {
			wks = append(wks, k)
		}
		sort.Strings(wks)
		for _, k := range wks {
			w := rec.RuleWatches[k]
			if w == nil {
				continue
			}
			b.WriteString(k)
			b.WriteByte(':')
			b.WriteString(w.Stage1Site)
			b.WriteByte('/')
			b.WriteString(w.Stage2Site)
			b.WriteByte(';')
		}
	}
	return b.String()
}

func describeRuleTransition(cur, target SubRuleSnapshot, stage RuleTierLevel) string {
	if stage == RuleTierStrict {
		return "规则收回 → " + formatRuleSnapshotBrief(target)
	}
	return fmt.Sprintf("规则降级 → %s（%s → %s）", stage.Label(), formatRuleSnapshotBrief(cur), formatRuleSnapshotBrief(target))
}

func (p *Plugin) fetchDecisionsConcurrent(ctx context.Context, subIDs []int64) map[int64]*DecisionSummary {
	out := make(map[int64]*DecisionSummary, len(subIDs))
	if len(subIDs) == 0 {
		return out
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, sid := range subIDs {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			dec, err := p.api.GetSubscribeDecisions(ctx, id)
			if err != nil || dec == nil {
				return
			}
			mu.Lock()
			out[id] = dec
			mu.Unlock()
		}(sid)
	}
	wg.Wait()
	return out
}

// RestoreAllRuleBaselines 仅无损还原所有曾被规则降级修改过的订阅字段，不影响站点梯队状态。
func (p *Plugin) RestoreAllRuleBaselines(ctx context.Context) (int, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	routes := p.store.ReadRoutes(ctx)
	restored := 0
	dirty := false
	for _, rec := range routes {
		if rec == nil || !rec.RuleBaselineSaved {
			continue
		}
		needAPI := rec.AppliedRuleStage > RuleTierStrict || !sameRuleSnapshot(rec.AppliedRules, rec.OrigRules)
		if needAPI {
			patch := map[string]any{
				"resolution": rec.OrigRules.Resolution,
				"quality":    rec.OrigRules.Quality,
				"effect":     rec.OrigRules.Effect,
				"include":    rec.OrigRules.Include,
				"exclude":    rec.OrigRules.Exclude,
			}
			if err := p.api.UpdateSubscribe(ctx, rec.SubscribeID, patch); err != nil {
				continue
			}
			restored++
			p.recordAudit(ctx, "正式", rec.SubscribeID, rec.Title, "还原订阅原始过滤规则", "管理员触发仅还原规则降级")
		}
		rec.AppliedRuleStage = RuleTierStrict
		rec.AppliedRules = rec.OrigRules
		rec.PlannedRuleStage = RuleTierStrict
		rec.PlannedRules = rec.OrigRules
		rec.RuleWatches = map[string]*RuleWatch{}
		rec.RuleDegradedKeys = map[string]RuleTierLevel{}
		rec.ConsecDegradedEps = 0
		rec.RuleLockedStage = RuleTierStrict
		rec.ManualOverrideRule = 0
		rec.RuleNextTransitionAt = 0
		rec.RuleStatusNote = "已还原为原始订阅严规"
		rec.LastAuditedRuleSig = ""
		dirty = true
	}
	if dirty {
		_ = p.store.UpdateRoutes(ctx, func(m map[string]*RouteRecord) bool {
			for k, v := range routes {
				m[k] = v
			}
			return true
		})
	}
	return restored, nil
}

// OverrideSubscribeRule 手动控制单条订阅的规则降级档位（0=恢复自动并清锁定, 1=强制严规, 2=强制Stage1, 3=强制MP底层）。
func (p *Plugin) OverrideSubscribeRule(ctx context.Context, subID int64, override int) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	if override < 0 || override > 3 {
		return "", fmt.Errorf("无效规则挡位参数: %d", override)
	}
	sub, err := p.api.GetSubscribe(ctx, subID)
	if err != nil || sub == nil {
		return "", fmt.Errorf("未找到订阅 #%d", subID)
	}
	cfg := p.currentConfig()
	ruleDryRun := cfg.DryRun || cfg.RuleFallbackDryRun
	relaxSet := cfg.RuleRelaxFieldSet()
	keepInclude := isCategoryInCSV(sub.MediaCategory, cfg.RuleKeepIncludeCategories)

	sites, _ := p.api.ListSites(ctx)
	var tiers *TierResolution
	if len(sites) > 0 {
		tiers = ResolveTiers(sites, cfg)
	}
	catRules, _ := p.api.GetSubscribeCategoryRules(ctx)
	catRule := matchSubscribeCategoryRule(sub, catRules)

	var msg string
	_ = p.store.UpdateRoutes(ctx, func(m map[string]*RouteRecord) bool {
		key := strconv.FormatInt(subID, 10)
		rec := m[key]
		if rec == nil {
			rec = &RouteRecord{
				SubscribeID:       sub.ID,
				Title:             sub.Name,
				Year:              sub.Year,
				Type:              normalizeMediaType(sub.Type),
				Category:          sub.MediaCategory,
				BaselineSaved:     true,
				OrigSites:         append([]int64(nil), sub.Sites...),
				OrigFilterGroups:  append([]string(nil), sub.FilterGroups...),
				RuleBaselineSaved: true,
				OrigRules:         snapshotSubRules(sub),
				AppliedRules:      snapshotSubRules(sub),
				Watches:           map[string]*EpisodeWatch{},
				RuleWatches:       map[string]*RuleWatch{},
				RuleDegradedKeys:  map[string]RuleTierLevel{},
				Managed:           true,
			}
			m[key] = rec
		} else if !rec.RuleBaselineSaved {
			rec.OrigRules = snapshotSubRules(sub)
			rec.AppliedRules = rec.OrigRules
			rec.RuleBaselineSaved = true
		}

		rec.ManualOverrideRule = override
		rec.UpdatedAt = p.now().Unix()
		if override == 0 {
			rec.RuleLockedStage = RuleTierStrict
			rec.ConsecDegradedEps = 0
			rec.RuleWatches = map[string]*RuleWatch{}
			rec.RuleDegradedKeys = map[string]RuleTierLevel{}
			msg = fmt.Sprintf("已恢复 #%d %s 规则自动托管并重置连续降级锁定", subID, sub.Name)
			p.recordAudit(ctx, modeTag(ruleDryRun), subID, formatSubTitle(sub), "恢复规则自动托管", "面板手工触发")
			return true
		}

		var targetStage RuleTierLevel
		switch override {
		case 1:
			targetStage = RuleTierStrict
			rec.RuleLockedStage = RuleTierStrict
			rec.ConsecDegradedEps = 0
		case 2:
			targetStage = RuleTierRelaxAux
			if !hasRelaxableAux(rec.OrigRules, relaxSet, keepInclude) {
				targetStage = RuleTierMPBase
			}
		default:
			targetStage = RuleTierMPBase
		}

		targetRules := computeTargetRulesForStage(rec.OrigRules, targetStage, relaxSet, keepInclude)
		rec.PlannedRuleStage = targetStage
		rec.PlannedRules = targetRules
		rec.RuleStatusNote = "手动指定 " + targetStage.Label()

		if !ruleDryRun {
			patch := diffRulePatch(snapshotSubRules(sub), targetRules)
			if targetStage > RuleTierStrict && cfg.RuleSyncFullSites && tiers != nil {
				effPool := resolveEffectiveSitePool(rec.OrigSites, catRule, tiers, cfg.RespectOrigSitePool)
				fullSites := resolveTargetSitesWithPool(Tier3, effPool, tiers)
				if !sameInt64Set(sub.Sites, fullSites) {
					patch["sites"] = fullSites
					rec.AppliedTier = Tier3
					rec.AppliedSites = fullSites
				}
			}
			if len(patch) > 0 {
				if uerr := p.api.UpdateSubscribe(ctx, subID, patch); uerr == nil {
					rec.AppliedRuleStage = targetStage
					rec.AppliedRules = targetRules
					if targetStage > RuleTierStrict && cfg.TriggerSearchOnUpgrade {
						_ = p.api.ForceSearchSubscribe(ctx, subID)
					}
				}
			} else {
				rec.AppliedRuleStage = targetStage
				rec.AppliedRules = targetRules
			}
		}

		msg = fmt.Sprintf("已将 #%d %s 规则设为 %s（%s）", subID, sub.Name, targetStage.Label(), formatRuleSnapshotBrief(targetRules))
		p.recordAudit(ctx, modeTag(ruleDryRun), subID, formatSubTitle(sub), "手动切规则 → "+targetStage.Label(), formatRuleSnapshotBrief(targetRules))
		return true
	})
	return msg, nil
}
