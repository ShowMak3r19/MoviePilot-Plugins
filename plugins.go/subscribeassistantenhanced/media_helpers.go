package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- MediaType & Subscribe Identity Helpers (shared/subscribe.py) ----

func normalizeMediaType(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "电影", "movie":
		return MediaTypeMovie
	case "电视剧", "tv", "series":
		return MediaTypeTV
	default:
		return MediaTypeUnknown
	}
}

func resolveSubscribeMediaType(sub *SubscribeRecord) string {
	if sub == nil {
		return MediaTypeUnknown
	}
	return normalizeMediaType(sub.Type)
}

func isTVSub(sub *SubscribeRecord) bool {
	return resolveSubscribeMediaType(sub) == MediaTypeTV
}

func isMovieSub(sub *SubscribeRecord) bool {
	return resolveSubscribeMediaType(sub) == MediaTypeMovie
}

func isFullBestVersionSub(sub *SubscribeRecord) bool {
	if sub == nil || !sub.BestVersion {
		return false
	}
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeMovie {
		return true
	}
	return mt == MediaTypeTV && sub.BestVersionFull
}

func isTVEpisodeBestVersionSub(sub *SubscribeRecord) bool {
	if sub == nil || !sub.BestVersion {
		return false
	}
	return resolveSubscribeMediaType(sub) == MediaTypeTV && !sub.BestVersionFull
}

func subscribeMediaIdentity(sub *SubscribeRecord) (source string, id string) {
	if sub == nil {
		return "", ""
	}
	if sub.TMDBID > 0 {
		return "themoviedb", strconv.Itoa(sub.TMDBID)
	}
	if d := strings.TrimSpace(sub.DoubanID); d != "" {
		return "douban", d
	}
	if sub.BangumiID > 0 {
		return "bangumi", strconv.Itoa(sub.BangumiID)
	}
	if im := strings.TrimSpace(sub.IMDBID); im != "" {
		return "imdb", im
	}
	return "", ""
}

func subscribeTMDBID(sub *SubscribeRecord) int {
	if sub == nil {
		return 0
	}
	if sub.TMDBID > 0 {
		return sub.TMDBID
	}
	return 0
}

func subscribeSeason(sub *SubscribeRecord) *int {
	if sub == nil {
		return nil
	}
	if sub.Season != nil {
		v := *sub.Season
		return &v
	}
	if isTVSub(sub) {
		v := 1
		return &v
	}
	return nil
}

func subscribeSeasonInt(sub *SubscribeRecord) int {
	if s := subscribeSeason(sub); s != nil {
		return *s
	}
	return 0
}

func subscribeEpisodeGroup(sub *SubscribeRecord) string {
	if sub == nil || sub.EpisodeGroup == nil {
		return ""
	}
	return strings.TrimSpace(*sub.EpisodeGroup)
}

func makeSubscribeIdentity(sub *SubscribeRecord) SubscribeIdentity {
	if sub == nil {
		return SubscribeIdentity{}
	}
	src, id := subscribeMediaIdentity(sub)
	return SubscribeIdentity{
		SubscribeID:  sub.ID,
		MediaSource:  src,
		MediaID:      id,
		Season:       subscribeSeason(sub),
		EpisodeGroup: subscribeEpisodeGroup(sub),
	}
}

func isManualTotalEpisode(sub *SubscribeRecord) bool {
	if sub == nil || sub.Note == nil {
		return false
	}
	v, ok := sub.Note["manual_total_episode"]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		low := strings.ToLower(strings.TrimSpace(x))
		return low == "1" || low == "true" || low == "yes"
	default:
		return false
	}
}

func formatSubscribe(sub *SubscribeRecord) string {
	if sub == nil {
		return "未知订阅"
	}
	name := strings.TrimSpace(sub.Name)
	if name == "" {
		name = fmt.Sprintf("订阅 %d", sub.ID)
	}
	if isTVSub(sub) && sub.Season != nil {
		return fmt.Sprintf("%s S%d", name, *sub.Season)
	}
	return name
}

func formatSubscribeLabel(sub *SubscribeRecord, fallbackID int64) string {
	if sub != nil {
		return fmt.Sprintf("%s(id=%d)", formatSubscribe(sub), sub.ID)
	}
	if fallbackID > 0 {
		return fmt.Sprintf("订阅 %d", fallbackID)
	}
	return "未知订阅"
}

func formatSubscribeDesc(sub *SubscribeRecord) string {
	base := formatSubscribe(sub)
	if sub != nil && sub.TotalEpisode > 0 {
		done := max(0, sub.TotalEpisode-sub.LackEpisode)
		return fmt.Sprintf("%s (%d/%d)", base, done, sub.TotalEpisode)
	}
	return base
}

func formatSubscribeDescWithMedia(sub *SubscribeRecord, mi *MediaInfo) string {
	title := ""
	if mi != nil && strings.TrimSpace(mi.TitleYear) != "" {
		title = strings.TrimSpace(mi.TitleYear)
	} else if sub != nil {
		title = strings.TrimSpace(sub.Name)
		if y := extractYearStr(sub.Year); y != "" && !strings.Contains(title, "("+y+")") && !strings.Contains(title, "（"+y+"）") {
			title = fmt.Sprintf("%s (%s)", title, y)
		}
	}
	if title == "" && sub != nil {
		title = fmt.Sprintf("订阅 %d", sub.ID)
	}
	if sub != nil && isTVSub(sub) && sub.Season != nil {
		return fmt.Sprintf("%s S%d", title, *sub.Season)
	}
	return title
}

func extractYearStr(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 4 {
		p := s[:4]
		if _, err := strconv.Atoi(p); err == nil {
			return p
		}
	}
	return ""
}

// ---- Date & Calendar Helpers (shared/media.py) ----

func parseDateOnly(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseDateTimeFlex(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	if len(s) >= 19 {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", strings.ReplaceAll(s[:19], "T", " "), time.Local); err == nil {
			return t, true
		}
	}
	return parseDateOnly(s)
}

func todayDate(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func daysBetween(a, b time.Time) int {
	aUTC := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	bUTC := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(aUTC.Sub(bUTC).Hours() / 24)
}

func relativeDayText(target, asOf time.Time) string {
	diff := daysBetween(target, asOf)
	switch {
	case diff > 0:
		return fmt.Sprintf("距今 %d 天", diff)
	case diff < 0:
		return fmt.Sprintf("已过 %d 天", -diff)
	default:
		return "今天"
	}
}

func dateContext(label string, target, asOf time.Time) string {
	return fmt.Sprintf("%s：%s，%s", label, target.Format("2006-01-02"), relativeDayText(target, asOf))
}

// ---- Episode Range, Pending & Airing Helpers ----

func targetEpisodeRange(sub *SubscribeRecord) []int {
	if sub == nil {
		return nil
	}
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	total := sub.TotalEpisode
	if total < start {
		return nil
	}
	out := make([]int, 0, total-start+1)
	for e := start; e <= total; e++ {
		out = append(out, e)
	}
	return out
}

func subscribeDownloadedEpisodes(sub *SubscribeRecord) map[int]bool {
	out := map[int]bool{}
	if sub == nil {
		return out
	}
	for _, ep := range sub.CompletedEpisodes {
		if ep > 0 {
			out[ep] = true
		}
	}
	if sub.Note != nil {
		if rawList, ok := sub.Note["completed_episodes"]; ok {
			for _, ep := range coerceIntSlice(rawList) {
				if ep > 0 {
					out[ep] = true
				}
			}
		}
	}
	for k, v := range sub.EpisodePriority {
		if v > 0 {
			if ep, err := strconv.Atoi(strings.TrimSpace(k)); err == nil && ep > 0 {
				out[ep] = true
			}
		}
	}
	return out
}

func pendingSubscriptionEpisodes(sub *SubscribeRecord) []int {
	target := targetEpisodeRange(sub)
	if len(target) == 0 {
		return nil
	}
	downloaded := subscribeDownloadedEpisodes(sub)
	var pending []int
	for _, ep := range target {
		if !downloaded[ep] {
			pending = append(pending, ep)
		}
	}
	return pending
}

func sameOptionalSeason(epSeason int, hasEpSeason bool, subSeason *int, episodeGroup string) bool {
	if strings.TrimSpace(episodeGroup) != "" {
		return true
	}
	if !hasEpSeason || subSeason == nil {
		return true
	}
	return epSeason == *subSeason
}

func getTVSeasonInfo(mi *MediaInfo, season *int) *TMDBSeason {
	if mi == nil || season == nil {
		return nil
	}
	target := *season
	for i := range mi.Seasons {
		s := &mi.Seasons[i]
		if s.SeasonNumber == target || (s.Order > 0 && s.Order == target) {
			return s
		}
	}
	return nil
}

func getTVSeasonAirDate(mi *MediaInfo, season *int) string {
	if s := getTVSeasonInfo(mi, season); s != nil {
		return strings.TrimSpace(s.AirDate)
	}
	return ""
}

func getTVSeasonEpisodeCount(mi *MediaInfo, season *int, episodes []TMDBEpisode) (int, bool) {
	if s := getTVSeasonInfo(mi, season); s != nil {
		if s.EpisodeCount > 0 {
			return s.EpisodeCount, true
		}
		if len(s.Episodes) > 0 {
			return len(s.Episodes), true
		}
	}
	if len(episodes) > 0 {
		cnt := 0
		for _, ep := range episodes {
			if ep.EpisodeNumber > 0 {
				cnt++
			}
		}
		if cnt > 0 {
			return cnt, true
		}
	}
	return 0, false
}

func firstScopeEpisodeAirDate(sub *SubscribeRecord, episodes []TMDBEpisode) (time.Time, bool) {
	subSeason := subscribeSeason(sub)
	epGroup := subscribeEpisodeGroup(sub)
	bestEp := -1
	var bestDate time.Time
	found := false
	for _, ep := range episodes {
		if ep.EpisodeNumber <= 0 {
			continue
		}
		if !sameOptionalSeason(ep.SeasonNumber, true, subSeason, epGroup) {
			continue
		}
		d, ok := parseDateOnly(ep.AirDate)
		if !ok {
			continue
		}
		if !found || ep.EpisodeNumber < bestEp {
			bestEp = ep.EpisodeNumber
			bestDate = d
			found = true
		}
	}
	return bestDate, found
}

func episodeCandidatesAfter(sub *SubscribeRecord, episodes []TMDBEpisode, after time.Time, inclusive bool) []TMDBEpisode {
	subSeason := subscribeSeason(sub)
	epGroup := subscribeEpisodeGroup(sub)
	targetSet := intSliceToSet(targetEpisodeRange(sub))
	var out []TMDBEpisode
	for _, ep := range episodes {
		if ep.EpisodeNumber <= 0 {
			continue
		}
		if !sameOptionalSeason(ep.SeasonNumber, true, subSeason, epGroup) {
			continue
		}
		if len(targetSet) > 0 && !targetSet[ep.EpisodeNumber] {
			continue
		}
		d, ok := parseDateOnly(ep.AirDate)
		if !ok {
			continue
		}
		if inclusive {
			if !d.Before(after) {
				out = append(out, ep)
			}
		} else {
			if d.After(after) {
				out = append(out, ep)
			}
		}
	}
	return out
}

func unknownTailEpisodeCount(sub *SubscribeRecord, episodes []TMDBEpisode) int {
	target := targetEpisodeRange(sub)
	if len(target) == 0 {
		return 0
	}
	subSeason := subscribeSeason(sub)
	epGroup := subscribeEpisodeGroup(sub)
	maxKnown := 0
	for _, ep := range episodes {
		if ep.EpisodeNumber > 0 && sameOptionalSeason(ep.SeasonNumber, true, subSeason, epGroup) {
			if ep.EpisodeNumber > maxKnown {
				maxKnown = ep.EpisodeNumber
			}
		}
	}
	if maxKnown <= 0 {
		return 0
	}
	cnt := 0
	for _, e := range target {
		if e > maxKnown {
			cnt++
		}
	}
	return cnt
}

func resolveAiringNextEpisode(sub *SubscribeRecord, aggregate *TMDBEpisode, episodes []TMDBEpisode, asOf time.Time) *TMDBEpisode {
	pending := pendingSubscriptionEpisodes(sub)
	if len(pending) == 0 {
		return nil
	}
	firstPending := pending[0]
	subSeason := subscribeSeason(sub)
	epGroup := subscribeEpisodeGroup(sub)

	validCandidate := func(ep *TMDBEpisode) bool {
		if ep == nil {
			return false
		}
		if !sameOptionalSeason(ep.SeasonNumber, ep.SeasonNumber > 0 || (subSeason != nil && *subSeason == 0), subSeason, epGroup) {
			return false
		}
		d, ok := parseDateOnly(ep.AirDate)
		if !ok || !d.After(asOf) {
			return false
		}
		if ep.EpisodeNumber <= 0 {
			return len(episodes) == 0
		}
		return ep.EpisodeNumber == firstPending
	}

	if epGroup == "" && validCandidate(aggregate) {
		cp := *aggregate
		return &cp
	}

	var candidates []TMDBEpisode
	for i := range episodes {
		if validCandidate(&episodes[i]) {
			candidates = append(candidates, episodes[i])
		}
	}

	if len(candidates) == 0 {
		// Inventory fallback when manual downloads aren't recorded in CompletedEpisodes/Note
		futures := episodeCandidatesAfter(sub, episodes, asOf, false)
		if len(futures) > 0 && sub.LackEpisode >= 0 {
			futureCount := len(futures) + unknownTailEpisodeCount(sub, episodes)
			if sub.LackEpisode == futureCount {
				candidates = futures
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		di, _ := parseDateOnly(candidates[i].AirDate)
		dj, _ := parseDateOnly(candidates[j].AirDate)
		if !di.Equal(dj) {
			return di.Before(dj)
		}
		return candidates[i].EpisodeNumber < candidates[j].EpisodeNumber
	})
	best := candidates[0]
	return &best
}

// ---- RE2-Safe Episode Parsers (replacing Python lookarounds) ----

var (
	reHistEpRange    = regexp.MustCompile(`(?i)E?(\d{1,4})\s*-\s*E?(\d{1,4})`)
	reHistEpSingle   = regexp.MustCompile(`(?i)(?:^|[^0-9A-Za-z])E?(\d{1,4})(?:$|[^0-9])`)
	rePathEpRange    = regexp.MustCompile(`(?i)(?:S\d{1,4})?E(\d{1,4})\s*-\s*(?:S\d{1,4})?E?(\d{1,4})`)
	rePathSeasonEp   = regexp.MustCompile(`(?i)S\d{1,4}E(\d{1,4})(?:$|[^0-9])`)
	rePathStandalone = regexp.MustCompile(`(?i)(?:^|[^A-Z0-9])E(\d{1,4})(?:$|[^0-9])`)
	rePathChineseEp  = regexp.MustCompile(`第\s*(\d{1,4})\s*[集话話]`)
	reTitleEpRange   = regexp.MustCompile(`(?i)E(\d{1,4})\s*-\s*E?(\d{1,4})`)
	reTitleCnRange   = regexp.MustCompile(`第\s*(\d{1,4})\s*-\s*(\d{1,4})\s*[集话話]`)
	reTitleFullEp    = regexp.MustCompile(`全\s*(\d{1,4})\s*[集话話]`)
	reDateInText     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)
)

// parseHistoryEpisodes parses transfer_history.episodes string (e.g., "E01-E03", "E05", "1,2,3").
func parseHistoryEpisodes(raw string) []int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	seen := map[int]bool{}
	for _, m := range reHistEpRange.FindAllStringSubmatch(s, -1) {
		a, err1 := strconv.Atoi(m[1])
		b, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil && a > 0 && b >= a && b-a <= 500 {
			for e := a; e <= b; e++ {
				seen[e] = true
			}
		}
	}
	for _, m := range reHistEpSingle.FindAllStringSubmatch(s, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			seen[n] = true
		}
	}
	return setToSortedInts(seen)
}

// parsePathEpisodeNumbers extracts episode numbers from media file paths without false-matching 1080p/2026/H265.
func parsePathEpisodeNumbers(text string) []int {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}
	seen := map[int]bool{}
	for _, m := range rePathEpRange.FindAllStringSubmatch(s, -1) {
		a, err1 := strconv.Atoi(m[1])
		b, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil && a > 0 && b >= a && b-a <= 500 {
			for e := a; e <= b; e++ {
				seen[e] = true
			}
		}
	}
	for _, re := range []*regexp.Regexp{rePathSeasonEp, rePathStandalone, rePathChineseEp} {
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				seen[n] = true
			}
		}
	}
	return setToSortedInts(seen)
}

// parseTitleEpisodes extracts episodes from torrent title + subtitle in upstream priority order.
func parseTitleEpisodes(text string) []int {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}
	if m := reTitleEpRange.FindStringSubmatch(s); len(m) == 3 {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a > 0 && b >= a && b-a <= 500 {
			return makeRange(a, b)
		}
	}
	if ms := rePathSeasonEp.FindAllStringSubmatch(s, -1); len(ms) > 0 {
		seen := map[int]bool{}
		for _, m := range ms {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				seen[n] = true
			}
		}
		if len(seen) > 0 {
			return setToSortedInts(seen)
		}
	}
	if m := reTitleCnRange.FindStringSubmatch(s); len(m) == 3 {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a > 0 && b >= a && b-a <= 500 {
			return makeRange(a, b)
		}
	}
	if m := reTitleFullEp.FindStringSubmatch(s); len(m) == 2 {
		if total, err := strconv.Atoi(m[1]); err == nil && total > 0 && total <= 500 {
			return makeRange(1, total)
		}
	}
	if ms := rePathChineseEp.FindAllStringSubmatch(s, -1); len(ms) > 0 {
		seen := map[int]bool{}
		for _, m := range ms {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				seen[n] = true
			}
		}
		if len(seen) > 0 {
			return setToSortedInts(seen)
		}
	}
	return nil
}

// ---- Pending Note Tag Helpers (MP-Go adaptation) ----

func hasPendingNoteTag(note string) bool {
	return strings.Contains(strings.TrimSpace(note), pendingTagPrefix)
}

func addPendingNoteTag(note string) string {
	trimmed := strings.TrimSpace(note)
	if hasPendingNoteTag(trimmed) {
		return trimmed
	}
	if trimmed == "" {
		return pendingTagPrefix
	}
	return pendingTagPrefix + " " + trimmed
}

func removePendingNoteTag(note string) string {
	trimmed := strings.TrimSpace(note)
	if !hasPendingNoteTag(trimmed) {
		return trimmed
	}
	return strings.TrimSpace(strings.ReplaceAll(trimmed, pendingTagPrefix, ""))
}

func computeLockedTotal(defaultPendingTotal, currentTotal, tmdbEpisodes, startEpisode int) int {
	target := defaultPendingTotal
	if target <= 0 {
		return currentTotal
	}
	if tmdbEpisodes > target {
		target = tmdbEpisodes
	}
	if currentTotal > target {
		target = currentTotal
	}
	if startEpisode > target {
		target = startEpisode
	}
	return target
}

// ---- Generic Set / Slice / Conversion Utilities ----

func makeRange(a, b int) []int {
	if b < a {
		return nil
	}
	out := make([]int, 0, b-a+1)
	for i := a; i <= b; i++ {
		out = append(out, i)
	}
	return out
}

func intSliceToSet(in []int) map[int]bool {
	if len(in) == 0 {
		return nil
	}
	out := make(map[int]bool, len(in))
	for _, v := range in {
		out[v] = true
	}
	return out
}

func setToSortedInts(s map[int]bool) []int {
	if len(s) == 0 {
		return nil
	}
	out := make([]int, 0, len(s))
	for v := range s {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func intsIntersect(a, b []int) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	set := intSliceToSet(a)
	for _, v := range b {
		if set[v] {
			return true
		}
	}
	return false
}

func isIntSubset(sub, super []int) bool {
	if len(sub) == 0 {
		return true
	}
	if len(super) == 0 {
		return false
	}
	supSet := intSliceToSet(super)
	for _, v := range sub {
		if !supSet[v] {
			return false
		}
	}
	return true
}

func normalizePositiveInts(in []int) []int {
	seen := map[int]bool{}
	for _, v := range in {
		if v > 0 {
			seen[v] = true
		}
	}
	return setToSortedInts(seen)
}

func coerceIntSlice(raw any) []int {
	if raw == nil {
		return nil
	}
	var out []int
	switch x := raw.(type) {
	case []int:
		return normalizePositiveInts(x)
	case []any:
		for _, item := range x {
			switch n := item.(type) {
			case float64:
				if int(n) > 0 {
					out = append(out, int(n))
				}
			case int:
				if n > 0 {
					out = append(out, n)
				}
			case string:
				if v, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && v > 0 {
					out = append(out, v)
				}
			}
		}
	}
	return normalizePositiveInts(out)
}

func formatEpisodeListBrief(eps []int) string {
	eps = normalizePositiveInts(eps)
	if len(eps) == 0 {
		return "未知"
	}
	if len(eps) == 1 {
		return fmt.Sprintf("E%02d", eps[0])
	}
	// Collapse contiguous ranges
	var parts []string
	start := eps[0]
	prev := eps[0]
	for i := 1; i < len(eps); i++ {
		if eps[i] == prev+1 {
			prev = eps[i]
			continue
		}
		if start == prev {
			parts = append(parts, fmt.Sprintf("E%02d", start))
		} else {
			parts = append(parts, fmt.Sprintf("E%02d-E%02d", start, prev))
		}
		start = eps[i]
		prev = eps[i]
	}
	if start == prev {
		parts = append(parts, fmt.Sprintf("E%02d", start))
	} else {
		parts = append(parts, fmt.Sprintf("E%02d-E%02d", start, prev))
	}
	return strings.Join(parts, ", ")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func normalizeTMDBImage(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/original/", "/w500/")
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/") {
		return "https://image.tmdb.org/t/p/w500" + s
	}
	return "https://image.tmdb.org/t/p/w500/" + s
}

func getSubscribeImage(sub *SubscribeRecord, mi *MediaInfo) string {
	if sub != nil {
		if b := strings.TrimSpace(sub.Backdrop); b != "" {
			return normalizeTMDBImage(b)
		}
		if p := strings.TrimSpace(sub.Poster); p != "" {
			return normalizeTMDBImage(p)
		}
	}
	if mi != nil {
		if b := strings.TrimSpace(mi.BackdropPath); b != "" {
			return normalizeTMDBImage(b)
		}
		if p := strings.TrimSpace(mi.PosterPath); p != "" {
			return normalizeTMDBImage(p)
		}
	}
	return ""
}

func containsStrFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}
