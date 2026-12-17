package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const maxDiagnosticTextLength = 1500

var platformNameMap = map[string]string{
	"iqiyi":              "爱奇艺",
	"tencent video":      "腾讯视频",
	"wetv":               "腾讯视频",
	"youku":              "优酷",
	"mango tv":           "芒果TV",
	"mgtv":               "芒果TV",
	"mangotv":            "芒果TV",
	"bilibili":           "B站",
	"netflix":            "Netflix",
	"disney+":            "Disney+",
	"apple tv+":          "Apple TV+",
	"amazon prime video": "Prime Video",
	"prime video":        "Prime Video",
	"hbo":                "HBO",
	"hbo max":            "HBO Max",
	"cctv":               "CCTV",
}

var reValidIMDB = regexp.MustCompile(`(?i)^tt\d+$`)

type notifyField struct {
	Label     string
	Value     string
	FullWidth bool
}

type notifyPayload struct {
	NoticeType      string
	Title           string
	Sub             *SubscribeRecord
	Media           *MediaInfo
	MediaType       string
	Season          *int
	Episodes        string
	Score           string
	Platform        string
	User            string
	Torrent         string
	Reason          string
	Action          string
	FollowUp        string
	ExtraFields     []notifyField
	DetailText      string
	Diagnostic      bool
	DiagnosticTitle string
	Image           string
	ForceNoImage    bool
	Link            string
	Links           [][2]string
}

func extractPlatformLabel(mi *MediaInfo) string {
	if mi == nil || len(mi.Networks) == 0 {
		return ""
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range mi.Networks {
		raw := strings.TrimSpace(n)
		if raw == "" {
			continue
		}
		mapped := raw
		if v, ok := platformNameMap[strings.ToLower(raw)]; ok {
			mapped = v
		}
		if !seen[mapped] {
			seen[mapped] = true
			out = append(out, mapped)
			if len(out) >= 2 {
				break
			}
		}
	}
	return strings.Join(out, " · ")
}

func buildMediaLinks(sub *SubscribeRecord, mi *MediaInfo, mediaType string) [][2]string {
	mt := normalizeMediaType(mediaType)
	if mt == MediaTypeUnknown && mi != nil {
		mt = normalizeMediaType(mi.Type)
	}
	if mt == MediaTypeUnknown && sub != nil {
		mt = resolveSubscribeMediaType(sub)
	}

	tmdbID := 0
	doubanID := ""
	bangumiID := 0
	imdbID := ""
	if mi != nil {
		tmdbID = mi.TMDBID
		doubanID = strings.TrimSpace(mi.DoubanID)
		bangumiID = mi.BangumiID
		imdbID = strings.TrimSpace(mi.IMDBID)
	}
	if sub != nil {
		if tmdbID <= 0 {
			tmdbID = sub.TMDBID
		}
		if doubanID == "" {
			doubanID = strings.TrimSpace(sub.DoubanID)
		}
		if bangumiID <= 0 {
			bangumiID = sub.BangumiID
		}
		if imdbID == "" {
			imdbID = strings.TrimSpace(sub.IMDBID)
		}
	}

	var links [][2]string
	seen := map[string]bool{}
	add := func(label, u string) {
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		links = append(links, [2]string{label, u})
	}
	if tmdbID > 0 {
		if mt == MediaTypeMovie {
			add(fmt.Sprintf("TMDB:%d", tmdbID), fmt.Sprintf("https://www.themoviedb.org/movie/%d", tmdbID))
		} else if mt == MediaTypeTV {
			add(fmt.Sprintf("TMDB:%d", tmdbID), fmt.Sprintf("https://www.themoviedb.org/tv/%d", tmdbID))
		}
	}
	if doubanID != "" {
		add("豆瓣:"+doubanID, fmt.Sprintf("https://movie.douban.com/subject/%s", doubanID))
	}
	if bangumiID > 0 {
		add(fmt.Sprintf("Bangumi:%d", bangumiID), fmt.Sprintf("https://bgm.tv/subject/%d", bangumiID))
	}
	if reValidIMDB.MatchString(imdbID) {
		low := strings.ToLower(imdbID)
		add("IMDb:"+low, fmt.Sprintf("https://www.imdb.com/title/%s", low))
	}
	return links
}

func truncateDiagnosticText(text string) string {
	s := strings.TrimSpace(text)
	rs := []rune(s)
	if len(rs) <= maxDiagnosticTextLength {
		return s
	}
	suffix := "\n…（明细已截断）"
	cut := maxDiagnosticTextLength - len([]rune(suffix))
	if cut < 100 {
		cut = 100
	}
	return strings.TrimRight(string(rs[:cut]), " \t\r\n") + suffix
}

func cleanFieldValue(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	var kept []string
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "；")
}

// buildStructuredNotifyRequest mirrors shared/notification.py:build_notification_content + image/footer policy.
func (p *Plugin) buildStructuredNotifyRequest(np notifyPayload) pluginsdk.NotifyMessageRequest {
	mt := normalizeMediaType(np.MediaType)
	if mt == MediaTypeUnknown && np.Media != nil {
		mt = normalizeMediaType(np.Media.Type)
	}
	if mt == MediaTypeUnknown && np.Sub != nil {
		mt = resolveSubscribeMediaType(np.Sub)
	}

	season := np.Season
	if season == nil && np.Sub != nil && mt == MediaTypeTV {
		season = subscribeSeason(np.Sub)
	}

	episodes := strings.TrimSpace(np.Episodes)
	if episodes == "" && mt == MediaTypeTV {
		epNum := 0
		if np.Sub != nil && np.Sub.TotalEpisode > 0 {
			epNum = np.Sub.TotalEpisode
		} else if np.Media != nil && np.Media.NumberOfEpisodes > 0 {
			epNum = np.Media.NumberOfEpisodes
		}
		if epNum > 0 {
			episodes = fmt.Sprintf("共 %d 集", epNum)
		}
	} else if n, err := strconv.Atoi(episodes); err == nil && n > 0 {
		episodes = fmt.Sprintf("共 %d 集", n)
	}

	score := strings.TrimSpace(np.Score)
	if score == "" && np.Media != nil && np.Media.VoteAverage > 0 {
		score = fmt.Sprintf("%.1f", np.Media.VoteAverage)
	}
	platform := strings.TrimSpace(np.Platform)
	if platform == "" {
		platform = extractPlatformLabel(np.Media)
	}
	user := strings.TrimSpace(np.User)
	if user == "" && np.Sub != nil {
		user = strings.TrimSpace(np.Sub.Username)
	}

	var lines []string
	addKV := func(icon, label, val string) {
		if v := cleanFieldValue(val); v != "" {
			lines = append(lines, fmt.Sprintf("%s %s：%s", icon, label, v))
		}
	}

	// Short fields in exact upstream order
	if mt != MediaTypeUnknown {
		addKV("🎬", "类型", mt)
	}
	if season != nil && mt == MediaTypeTV {
		addKV("📺", "季号", fmt.Sprintf("S%d", *season))
	}
	addKV("🔢", "集数", episodes)
	addKV("⭐", "评分", score)
	addKV("📡", "平台", platform)
	addKV("👤", "用户", user)
	for _, ef := range np.ExtraFields {
		if !ef.FullWidth {
			addKV("📌", ef.Label, ef.Value)
		}
	}

	// Long fields in exact upstream order
	addKV("🧲", "种子", np.Torrent)
	addKV("📋", "原因", np.Reason)
	addKV("⚙️", "处理", np.Action)
	addKV("➡️", "后续", np.FollowUp)
	for _, ef := range np.ExtraFields {
		if ef.FullWidth {
			addKV("📎", ef.Label, ef.Value)
		}
	}

	// External links
	links := np.Links
	if len(links) == 0 && (np.Sub != nil || np.Media != nil) {
		links = buildMediaLinks(np.Sub, np.Media, mt)
	}
	primaryLink := strings.TrimSpace(np.Link)
	if len(links) > 0 {
		parts := make([]string, 0, len(links))
		for _, lk := range links {
			parts = append(parts, fmt.Sprintf("[%s](%s)", lk[0], lk[1]))
			if primaryLink == "" {
				primaryLink = lk[1]
			}
		}
		lines = append(lines, "🔗 链接："+strings.Join(parts, " · "))
	}

	// Optional detail / diagnostic block
	if dt := strings.TrimSpace(np.DetailText); dt != "" {
		if np.Diagnostic {
			title := nonEmptyOr(np.DiagnosticTitle, "诊断明细")
			lines = append(lines, fmt.Sprintf("🧾 %s：\n%s", title, truncateDiagnosticText(dt)))
		} else {
			lines = append(lines, dt)
		}
	}

	// Image selection strategy & plugin footer rule:
	// Image cards have NO plugin source footer; text-only notices carry "来源：订阅助手（增强版）".
	image := ""
	if !np.ForceNoImage {
		image = strings.TrimSpace(np.Image)
		if image == "" {
			image = getSubscribeImage(np.Sub, np.Media)
		}
	}
	if image == "" {
		lines = append(lines, "🏷️ 来源："+pluginName)
	}

	mtype := "订阅"
	switch np.NoticeType {
	case NoticeDownload:
		mtype = "资源下载"
	case NoticeCleanup:
		mtype = "整理入库"
	}
	return pluginsdk.NotifyMessageRequest{
		MType: mtype,
		Title: np.Title,
		Text:  strings.Join(lines, "\n"),
		Image: image,
		Link:  primaryLink,
	}
}

func (p *Plugin) sendStructuredNotify(ctx context.Context, np notifyPayload) {
	if p.api == nil {
		return
	}
	req := p.buildStructuredNotifyRequest(np)
	_ = p.api.SendNotify(ctx, req)
}

// ---- All 9 Upstream Notification Dispatchers ----

// 1. NOTICE_PENDING
func (p *Plugin) notifyPendingChange(ctx context.Context, sub *SubscribeRecord, mi *MediaInfo, source, reason string, entered bool) {
	desc := formatSubscribeDescWithMedia(sub, mi)
	var title string
	if entered {
		if source == PendingSourceGuard {
			title = fmt.Sprintf("🛡️ %s 完成证据需观察，订阅已进入待定", desc)
		} else {
			title = fmt.Sprintf("🛡️ %s 剧集信息待确认，订阅已进入待定", desc)
		}
	} else {
		if source == PendingSourceGuard {
			title = fmt.Sprintf("✅ %s 完成前观察结束，订阅已恢复启用", desc)
		} else {
			title = fmt.Sprintf("✅ %s 剧集待定条件解除，订阅已恢复启用", desc)
		}
	}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticePending,
		Title:      title,
		Sub:        sub,
		Media:      mi,
		Reason:     reason,
	})
}

// 2a. NOTICE_PAUSE (pause / resume)
func (p *Plugin) notifyPauseChange(ctx context.Context, sub *SubscribeRecord, mi *MediaInfo, reasonCode, detail string, paused bool) {
	desc := formatSubscribeDescWithMedia(sub, mi)
	label := pauseReasonLabel(reasonCode)
	var title string
	if paused {
		title = fmt.Sprintf("⏸️ %s %s满足订阅暂停，已标记暂停", desc, label)
	} else {
		title = fmt.Sprintf("▶️ %s %s不再满足订阅暂停，已标记订阅中", desc, label)
	}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticePause,
		Title:      title,
		Sub:        sub,
		Media:      mi,
		Reason:     detail,
	})
}

// 2b. NOTICE_PAUSE (download-triggered resume)
func (p *Plugin) notifyDownloadResume(ctx context.Context, sub *SubscribeRecord, pauseReason string) {
	isExt := pauseReason == PauseReasonExternal
	var title, followUp string
	if isExt {
		title = fmt.Sprintf("▶️ %s 检测到下载任务，已恢复外部暂停订阅", formatSubscribe(sub))
		followUp = "用户再次手动暂停仍会立即生效"
	} else {
		title = fmt.Sprintf("▶️ %s 检测到下载任务，已恢复暂停订阅", formatSubscribe(sub))
		followUp = "48小时内不会因同一原因再次自动暂停"
	}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticePause,
		Title:      title,
		Sub:        sub,
		Reason:     pauseReasonLabel(pauseReason),
		Action:     "已恢复为订阅中",
		FollowUp:   followUp,
	})
}

// 3. NOTICE_NO_DOWNLOAD
func (p *Plugin) notifyNoDownload(ctx context.Context, sub *SubscribeRecord, mi *MediaInfo, dec *NoDownloadDecision) {
	actLabel := "暂停"
	switch dec.Action {
	case "complete":
		actLabel = "完成"
	case "delete":
		actLabel = "删除"
	}
	title := fmt.Sprintf("⏳ %s 近 %d 天未有下载记录，已标记%s", formatSubscribeDescWithMedia(sub, mi), dec.Days, actLabel)
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticeNoDownload,
		Title:      title,
		Sub:        sub,
		Media:      mi,
		Reason:     nonEmptyOr(dec.Reason, "上映后超期且无下载"),
	})
}

// 4. NOTICE_BEST_VERSION
func (p *Plugin) notifyBestVersion(ctx context.Context, sub *SubscribeRecord, mi *MediaInfo, title, detailOrErr, followUp string, isError bool, timeoutDays int) {
	np := notifyPayload{
		NoticeType: NoticeBestVersion,
		Title:      "✨ " + title,
		Sub:        sub,
		Media:      mi,
		FollowUp:   followUp,
	}
	if isError {
		np.Title = "⚠️ " + title
		np.Reason = detailOrErr
		np.Diagnostic = true
	} else {
		np.Action = detailOrErr
	}
	if timeoutDays > 0 {
		np.ExtraFields = append(np.ExtraFields, notifyField{Label: "洗版时限", Value: fmt.Sprintf("%d 天", timeoutDays)})
	}
	p.sendStructuredNotify(ctx, np)
}

// 5. NOTICE_DOWNLOAD
func (p *Plugin) notifyDownloadEvent(ctx context.Context, sub *SubscribeRecord, task *TorrentTask, reason, reasonDetail string, searchDelaySec float64, ignoreHours int) {
	var title, action, followUp string
	if reason == "timeout_manual_review" {
		title = fmt.Sprintf("⚠️ %s %s，已保留当前种子，%d 小时内不再自动删除",
			formatSubscribe(sub), nonEmptyOr(reasonDetail, downloadReasonLabel(reason)), ignoreHours)
		action = fmt.Sprintf("已保留当前种子，%d 小时内不再自动删除", ignoreHours)
		followUp = "请手动判断"
	} else {
		title = fmt.Sprintf("🗑️ %s %s，已删除", formatSubscribe(sub), nonEmptyOr(reasonDetail, downloadReasonLabel(reason)))
		action = "已删除"
		if searchDelaySec > 0 {
			followUp = fmt.Sprintf("将在 %.2f 分钟后触发搜索补全", searchDelaySec/60.0)
		}
	}
	torrentTitle := ""
	detailText := ""
	diag := false
	if task != nil {
		torrentTitle = task.Title
		if d := strings.TrimSpace(task.Description); d != "" {
			detailText = "内容：" + d
			diag = strings.Contains(d, "\n") || len([]rune(detailText)) > 120
		}
	}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticeDownload,
		Title:      title,
		Sub:        sub,
		Torrent:    torrentTitle,
		Reason:     nonEmptyOr(reasonDetail, downloadReasonLabel(reason)),
		Action:     action,
		FollowUp:   followUp,
		DetailText: detailText,
		Diagnostic: diag,
	})
}

// 6a. NOTICE_CLEANUP (skipped)
func (p *Plugin) notifyCleanupSkipped(ctx context.Context, sub *SubscribeRecord, torrentTitle, targetDesc, actualDesc string) {
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticeCleanup,
		Title:      fmt.Sprintf("⚠️ %s 洗版资源未覆盖目标范围，已跳过历史清理", formatSubscribeDesc(sub)),
		Sub:        sub,
		Torrent:    torrentTitle,
		Action:     "已跳过历史清理",
		FollowUp:   "请人工核对资源覆盖范围",
		ExtraFields: []notifyField{
			{Label: "目标集数", Value: targetDesc},
			{Label: "资源集数", Value: actualDesc},
		},
	})
}

// 6b. NOTICE_CLEANUP (source / dest stage)
func (p *Plugin) notifyCleanupStage(ctx context.Context, sub *SubscribeRecord, snap CleanupSnapshot, stage string, count int, paths []string) {
	var title, scopeLabel string
	if stage == "source" {
		title = fmt.Sprintf("🧹 %s 即将开始%s下载，已处理 %d 条整理记录对应的源文件", snap.SubscribeDesc, snap.ModeLabel, count)
		scopeLabel = "源文件"
	} else {
		title = fmt.Sprintf("🧹 %s 即将开始%s整理，已处理 %d 条整理记录对应的媒体库文件", snap.SubscribeDesc, snap.ModeLabel, count)
		scopeLabel = "媒体库目标文件"
	}
	detailText := ""
	if len(snap.TargetEpisodes) == 1 && len(paths) > 0 {
		detailText = strings.Join(paths, "\n")
	}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType:      NoticeCleanup,
		Title:           title,
		Sub:             sub,
		MediaType:       snap.Type,
		User:            snap.Username,
		Image:           snap.SubscribeImage,
		Action:          fmt.Sprintf("已处理 %d 条整理记录", count),
		ExtraFields:     []notifyField{{Label: "清理范围", Value: scopeLabel, FullWidth: true}},
		DetailText:      detailText,
		Diagnostic:      detailText != "",
		DiagnosticTitle: "清理路径",
	})
}

// 7. NOTICE_POSTCHECK
func (p *Plugin) notifyPostcheckRebuild(ctx context.Context, snap CompletionSnapshot, curTotal int, removedFullBV bool) {
	name := formatSnapshotLabel(snap)
	actionText := "已自动重建订阅"
	if removedFullBV {
		actionText = "已移除旧洗版订阅并重建订阅"
	}
	title := fmt.Sprintf("🔄 %s 检测到新增集数（%d→%d），%s", name, snap.TotalAtCompletion, curTotal, actionText)
	tmdbID, _ := strconv.Atoi(snap.MediaID)
	fakeSub := &SubscribeRecord{Type: MediaTypeTV, TMDBID: tmdbID, Season: snap.Season}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticePostcheck,
		Title:      title,
		MediaType:  MediaTypeTV,
		Season:     snap.Season,
		Episodes:   fmt.Sprintf("共 %d 集", curTotal),
		Action:     actionText,
		ExtraFields: []notifyField{
			{Label: "集数变化", Value: fmt.Sprintf("%d → %d", snap.TotalAtCompletion, curTotal)},
		},
		Links: buildMediaLinks(fakeSub, nil, MediaTypeTV),
		Image: snap.SubscribeImage,
	})
}

// 8. NOTICE_RECOGNITION
func (p *Plugin) notifyRecognitionDecision(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, cand RecognitionCandidate, dec RecognitionDecision) {
	mode := cfg.RecognitionGuardNotify
	if mode == "off" || dec.FinalAction == "allow" || dec.FinalAction == "fail_open" {
		return
	}
	if (mode == "summary" || mode == "detail") && dec.FinalAction != "block" && dec.FinalAction != "soft_block" {
		return
	}
	if !p.recGuard.ShouldNotifyRateLimited(sub.ID, dec, cfg.RecognitionGuardNotifyInterval, float64(p.now().Unix())) {
		return
	}
	bCnt, sbCnt, oCnt := 0, 0, 0
	switch dec.FinalAction {
	case "block":
		bCnt = 1
	case "soft_block":
		sbCnt = 1
	case "observe":
		oCnt = 1
	}
	detailText := ""
	if mode == "detail" || mode == "all" {
		sum := RedactAuditText(cand.Title)
		if rs := []rune(sum); len(rs) > 120 {
			sum = string(rs[:120]) + "…"
		}
		detailText = fmt.Sprintf("- %s：%s；%s", dec.Code, RedactAuditText(dec.Reason), sum)
	}
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType: NoticeRecognition,
		Title:      fmt.Sprintf("🔎 识别增强：%s 候选风险", nonEmptyOr(sub.Name, "订阅")),
		Sub:        sub,
		Media:      mi,
		ExtraFields: []notifyField{
			{Label: "拦截", Value: fmt.Sprintf("%d 条", bCnt)},
			{Label: "软拦截", Value: fmt.Sprintf("%d 条", sbCnt)},
			{Label: "观察", Value: fmt.Sprintf("%d 条", oCnt)},
			{Label: "限频", Value: fmt.Sprintf("%d 秒", cfg.RecognitionGuardNotifyInterval)},
		},
		DetailText:      detailText,
		Diagnostic:      detailText != "",
		DiagnosticTitle: "候选明细",
	})
}

// 9a. NOTICE_MAINTENANCE (reset restore)
func (p *Plugin) notifyMaintenanceReset(ctx context.Context, pendingRestored, pauseRestored int) {
	summary := fmt.Sprintf("已将 %d 个待定订阅恢复为启用；已将 %d 个自动暂停订阅恢复为启用", pendingRestored, pauseRestored)
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType:   NoticeMaintenance,
		Title:        "🧹 订阅助手数据重置前已恢复订阅状态",
		Action:       "已恢复为启用",
		DetailText:   summary,
		ForceNoImage: true,
		ExtraFields: []notifyField{
			{Label: "待定恢复", Value: fmt.Sprintf("%d 个", pendingRestored)},
			{Label: "暂停恢复", Value: fmt.Sprintf("%d 个", pauseRestored)},
		},
	})
}

// 9b. NOTICE_MAINTENANCE (backfill summary)
func (p *Plugin) notifyMaintenanceBackfill(ctx context.Context, scanned, updated, skipped, filled int) {
	p.sendStructuredNotify(ctx, notifyPayload{
		NoticeType:   NoticeMaintenance,
		Title:        "📦 洗版下载事实回填完成",
		ForceNoImage: true,
		ExtraFields: []notifyField{
			{Label: "扫描", Value: fmt.Sprintf("%d 个订阅", scanned)},
			{Label: "成功回填", Value: fmt.Sprintf("%d 个", updated)},
			{Label: "跳过", Value: fmt.Sprintf("%d 个", skipped)},
			{Label: "累计补写", Value: fmt.Sprintf("%d 集", filled)},
		},
	})
}
