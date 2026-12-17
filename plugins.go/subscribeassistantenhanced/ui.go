package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	cfg := p.currentConfig()
	subTasks := p.store.ReadSubscribes(ctx)
	torrents := p.store.ReadTorrents(ctx)
	blocks := p.store.ReadBlocks(ctx)
	deletes := p.store.ReadDeletes(ctx)
	snaps := p.store.ReadSnapshots(ctx)
	hist := p.store.ReadAuditHistory(ctx)

	p.mu.RLock()
	lastRun := p.lastRun
	lastSummary := p.lastSummary
	p.mu.RUnlock()

	var pendingRows, pauseRows []map[string]any
	pendingCnt, pauseCnt := 0, 0
	for sid, t := range subTasks {
		sources := normalizePendingSources(t)
		if t.State == "P" || len(sources) > 0 {
			pendingCnt++
			srcLabels := make([]string, 0, len(sources))
			for k := range sources {
				switch k {
				case PendingSourceJudge:
					srcLabels = append(srcLabels, "剧集待定")
				case PendingSourceGuard:
					srcLabels = append(srcLabels, "完成前观察")
				case PendingSourceDownload:
					srcLabels = append(srcLabels, "下载待定")
				default:
					srcLabels = append(srcLabels, k)
				}
			}
			sort.Strings(srcLabels)
			epDesc := "-"
			if t.LockedTotal > 0 {
				tmdbStr := "未知"
				if t.TMDBEpisodes > 0 {
					tmdbStr = strconv.Itoa(t.TMDBEpisodes)
				} else if t.UnindexedPending {
					tmdbStr = "未收录"
				}
				epDesc = fmt.Sprintf("TMDB %s → 锁 %d", tmdbStr, t.LockedTotal)
			}
			obsInfo := "-"
			if b, ok := blocks[sid]; ok {
				obsInfo = fmt.Sprintf("%s (%s)", b.ObservationKind, formatUnixTime(b.BlockedAt))
			}
			pendingRows = append(pendingRows, map[string]any{
				"sub_id":   sid,
				"title":    formatTaskTitle(t, sid),
				"sources":  strings.Join(srcLabels, " + "),
				"episodes": epDesc,
				"obs":      obsInfo,
				"reason":   nonEmptyOr(t.Reason, "-"),
				"since":    formatUnixTime(t.Since),
			})
		}
		if t.PauseReason != "" {
			pauseCnt++
			probeDesc := "-"
			if t.PausedProbeScheduledRunAt > 0 {
				probeDesc = "计划 " + formatUnixTime(t.PausedProbeScheduledRunAt)
			} else if t.PausedProbeLastScheduledAt > 0 {
				probeDesc = "上次 " + formatUnixTime(t.PausedProbeLastScheduledAt)
			}
			guardDesc := "-"
			if t.PausedProbeResumeGuardUntil > float64(p.now().Unix()) {
				guardDesc = fmt.Sprintf("%s至%s", pauseReasonLabel(t.PausedProbeResumeGuardReason), formatUnixTime(t.PausedProbeResumeGuardUntil))
			}
			pauseRows = append(pauseRows, map[string]any{
				"sub_id": sid,
				"title":  formatTaskTitle(t, sid),
				"reason": pauseReasonLabel(t.PauseReason),
				"detail": nonEmptyOr(t.PauseDetail, "-"),
				"since":  formatUnixTime(t.PauseSince),
				"probe":  probeDesc,
				"guard":  guardDesc,
			})
		}
	}
	sort.Slice(pendingRows, func(i, j int) bool { return fmt.Sprint(pendingRows[i]["sub_id"]) > fmt.Sprint(pendingRows[j]["sub_id"]) })
	sort.Slice(pauseRows, func(i, j int) bool { return fmt.Sprint(pauseRows[i]["sub_id"]) > fmt.Sprint(pauseRows[j]["sub_id"]) })

	var torrentRows []map[string]any
	for h, t := range torrents {
		shortHash := h
		if len(shortHash) > 10 {
			shortHash = shortHash[:10]
		}
		torrentRows = append(torrentRows, map[string]any{
			"hash":       shortHash,
			"sub_id":     strconv.FormatInt(t.SubscribeID, 10),
			"downloader": nonEmptyOr(t.Downloader, "-"),
			"title":      nonEmptyOr(t.Title, "-"),
			"episodes":   formatEpisodeListBrief(t.Episodes),
			"progress":   fmt.Sprintf("%.1f%%", t.BaselineProgress*100),
			"grace":      fmt.Sprintf("%.0fm", t.QueueGraceSeconds/60),
			"time":       formatUnixTime(t.Time),
		})
	}
	sort.Slice(torrentRows, func(i, j int) bool { return fmt.Sprint(torrentRows[i]["time"]) > fmt.Sprint(torrentRows[j]["time"]) })

	var deleteRows []map[string]any
	for h, d := range deletes {
		shortHash := h
		if len(shortHash) > 10 {
			shortHash = shortHash[:10]
		}
		deleteRows = append(deleteRows, map[string]any{
			"hash":   shortHash,
			"title":  nonEmptyOr(d.Title, "-"),
			"site":   nonEmptyOr(d.SiteName, "-"),
			"reason": downloadReasonLabel(d.DeleteType),
			"time":   formatUnixTime(d.DeleteTime),
		})
	}
	sort.Slice(deleteRows, func(i, j int) bool { return fmt.Sprint(deleteRows[i]["time"]) > fmt.Sprint(deleteRows[j]["time"]) })

	var snapRows []map[string]any
	for _, s := range snaps {
		snapRows = append(snapRows, map[string]any{
			"title":        formatSnapshotLabel(s),
			"source":       s.ScopeSource,
			"total":        strconv.Itoa(s.TotalAtCompletion),
			"completed_at": formatUnixTime(s.CompletedAt),
		})
	}

	var histRows []map[string]any
	limit := min(100, len(hist))
	for _, item := range hist[:limit] {
		histRows = append(histRows, map[string]any{
			"time":   item.Time,
			"domain": item.Domain,
			"title":  item.Title,
			"action": item.Action,
			"reason": item.Reason,
		})
	}

	statusVal, statusTone := "未启用", "neutral"
	if cfg.Enabled {
		statusVal, statusTone = "已启用", "success"
	}
	noticeText := "原版 InfinityPacer《订阅助手（增强版）v0.8.0》全功能 Go 移植版。MP-Go 适配说明：① 待定状态采用「内部多来源待定状态机 + 保活 R/N + 锁高总集数 + 备注 [待定]」，避免被 MP-Go 核心跳过追更；②「跳过近期删除」与「识别增强」通过事件 + 10 秒轮询实现事后秒级核验补救拦截。"
	if lastSummary != "" {
		noticeText += "\n最近巡检：" + lastSummary
	}

	headerActions := []pluginsdk.UIActionButton{
		{ID: "run_all", Label: "立即全量巡检", Variant: "primary", Icon: "play", Action: "/run", Method: "POST", RefreshAfter: true},
		{ID: "backfill", Label: "存量洗版回填", Variant: "secondary", Icon: "refresh", Action: "/backfill", Method: "POST", ConfirmTitle: "确认执行存量洗版回填？", ConfirmMessage: "将扫描全部活跃分集洗版订阅，把媒体库已存在集标为顶档（100）。", RefreshAfter: true},
		{ID: "reset_pending", Label: "释放全部待定", Variant: "ghost", Action: "/reset-pending", Method: "POST", ConfirmTitle: "确认释放全部待定保护？", ConfirmMessage: "将恢复所有插件持有待定剧集的真实总集数并清除 [待定] 标记。", RefreshAfter: true},
		{ID: "reset_tasks", Label: "重置任务数据", Variant: "danger", Action: "/reset-tasks", Method: "POST", ConfirmTitle: "确认重置全部插件任务数据？", ConfirmMessage: "将先恢复插件持有的待定与自动暂停状态，再清空 9 个内部数据桶（保留配置）。", RefreshAfter: true},
	}

	kpis := []pluginsdk.KPICard{
		{ID: "enabled_state", Label: "插件状态", Value: statusVal, Hint: "v" + pluginVersion, Tone: statusTone},
		{ID: "guard_mode", Label: "完结守卫", Value: cfg.CompletionGuardMode, Hint: "识别增强: " + cfg.RecognitionGuardMode, Tone: "info"},
		{ID: "pending_cnt", Label: "待定保护", Value: strconv.Itoa(pendingCnt), Hint: fmt.Sprintf("观察中 %d", len(blocks)), Tone: "info"},
		{ID: "pause_cnt", Label: "暂停管理", Value: strconv.Itoa(pauseCnt), Hint: fmt.Sprintf("完成快照 %d", len(snaps)), Tone: "info"},
		{ID: "torrent_cnt", Label: "监控种子", Value: strconv.Itoa(len(torrents)), Hint: fmt.Sprintf("删除指纹 %d", len(deletes)), Tone: "info"},
		{ID: "last_run", Label: "最近巡检", Value: nonEmptyOr(lastRun, "尚未执行"), Hint: fmt.Sprintf("极速监听 %ds", cfg.NewSubWatchInterval), Tone: "neutral"},
	}

	// Build structured config tabs mirroring all 8 upstream configuration groups cleanly
	tabs := []pluginsdk.UITab{
		{
			ID:    "cfg_global_pending",
			Label: "基础与待定守卫",
			Sections: []pluginsdk.UISection{
				{ID: "notice", Title: "运行说明", Description: noticeText, Kind: pluginsdk.SectionKindAlert, Tone: "info"},
				{
					ID:           "sec_global",
					Title:        "1. 全局运行与公共周期",
					Description:  "修改后点击本区块「保存」立即增量保存生效",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "enabled", Label: "启用插件", Type: "boolean", Help: "开启后插件全生命周期管理与定时巡检生效", Default: false},
						{Key: "notify", Label: "发送通知", Type: "boolean", Help: "是否在关键状态变更/删种/洗版/纠错时发送结构化通知", Default: true},
						{Key: "auto_check_interval_minutes", Label: "通用巡检周期（分钟）", Type: "select", Help: "站点采样、待定释放、无下载处理和过期清理周期", Default: "30", Options: optList("10", "10分钟", "20", "20分钟", "30", "30分钟", "60", "60分钟", "120", "120分钟", "240", "240分钟")},
						{Key: "download_check_interval_minutes", Label: "下载检查周期（分钟）", Type: "select", Help: "定时检查下载进度、超时、Tracker 与手动删种", Default: "10", Options: optList("5", "5分钟", "10", "10分钟", "15", "15分钟", "30", "30分钟", "60", "60分钟", "120", "120分钟")},
						{Key: "meta_check_interval_hours", Label: "元数据检查周期（小时）", Type: "select", Help: "定时复核 TMDB 元数据、待定与暂停状态", Default: "3", Options: optList("1", "1小时", "3", "3小时", "6", "6小时", "12", "12小时", "24", "24小时")},
						{Key: "best_version_cron", Label: "洗版检查周期 (Cron)", Type: "cron", Help: "5 段 Cron 表达式，如 0 15 * * *", Default: "0 15 * * *"},
						{Key: "new_sub_watch_interval", Label: "新订阅与下载极速监听（秒）", Type: "number", Help: "MP-Go 专用：5~60 秒轻量监听新订阅与下载（抢在 60s 首搜冷静期前锁集，0=关闭）", Default: 10},
						{Key: "pending_lock_episodes", Label: "待定保护锁定集数", Type: "number", Help: "MP-Go 专用：待定剧集保活运行态并锁高总集数防提前完结（默认 99，不缩减长篇）", Default: 99},
						{Key: "mark_user_note", Label: "备注添加 [待定] 标识", Type: "boolean", Help: "待定保护期间在订阅备注前加 [待定]，解除时自动剥离", Default: true},
					},
				},
				{
					ID:           "sec_pending_guard",
					Title:        "2. 订阅待定与完结守卫（多信号引擎 + 自动纠错）",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "pending_enhanced_enabled", Label: "自动待定剧集订阅", Type: "boolean", Help: "按开播窗口、已播集数和变更速率保护剧集防提前完结", Default: true},
						{Key: "pending_download_enabled", Label: "自动待定下载中订阅", Type: "boolean", Help: "存在进行中下载时保持待定保护", Default: true},
						{Key: "auto_tv_pending_days", Label: "剧集待定天数", Type: "number", Help: "当前日期小于开播日期+N天时保持待定（0=不按天数）", Default: 0},
						{Key: "auto_tv_pending_episodes", Label: "剧集待定集数", Type: "number", Help: "季集数小于等于N时保持待定（0=不按集数）", Default: 1},
						{Key: "pending_use_volatility", Label: "待定参考变更速率", Type: "boolean", Help: "接近完结且总集数近期变化时提前进入待定", Default: false},
						{Key: "completion_guard_mode", Label: "完结守卫模式", Type: "select", Help: "完成前多信号复核强度（M/F/E/I/L/S/G），默认平衡", Default: "balanced", Options: optList("off", "关闭", "strict", "严格", "balanced", "平衡", "loose", "宽松")},
						{Key: "site_completion_evidence_enabled", Label: "站点完结信号", Type: "boolean", Help: "结合站点候选全集/完结标记佐证完结", Default: true},
						{Key: "site_total_probe_enabled", Label: "站点集数探测", Type: "boolean", Help: "利用站点缓存资源发现更高已发布集数并按 6-24h 租约扩集", Default: false},
						{Key: "volatility_enabled", Label: "变更速率信号", Type: "boolean", Help: "总集数在窗口内发生变化时阻止直接完结", Default: true},
						{Key: "volatility_window_days", Label: "变更速率窗口（天）", Type: "number", Help: "统计总集数变化的滑动窗口天数（默认 3）", Default: 3},
						{Key: "cadence_enabled", Label: "播出节奏信号", Type: "boolean", Help: "按已播间隔中位数估算等待期，用于加速完成前观察释放", Default: true},
						{Key: "cadence_multiplier", Label: "节奏窗口系数", Type: "number", Help: "放大中位播出间隔的倍数（默认 2.5）", Default: 2.5},
						{Key: "cadence_min_window_days", Label: "节奏窗口下限（天）", Type: "number", Help: "节奏估算等待窗口下限（默认 7）", Default: 7},
						{Key: "cadence_min_episodes", Label: "节奏参与最少集数", Type: "number", Help: "已播集数达到该值才计算节奏（默认 3）", Default: 3},
						{Key: "season_cooldown_days", Label: "季冷却期（天）", Type: "number", Help: "末集播出超过该天数才产出低置信冷却完结信号（默认 14）", Default: 14},
						{Key: "timeout_release_days", Label: "完成前观察天数", Type: "number", Help: "完成前观察最长窗口天数（默认 7）", Default: 7},
						{Key: "timeout_cadence_acceleration", Label: "按节奏加速释放", Type: "boolean", Help: "播出节奏等待期结束后观察窗口减半", Default: true},
						{Key: "verify_enabled", Label: "完成后增集自动纠错", Type: "boolean", Help: "定时复核完成快照，TMDB 新增集数时自动重建订阅", Default: false},
						{Key: "verify_interval_hours", Label: "自动纠错间隔（小时）", Type: "number", Help: "完成快照复核周期（默认 12）", Default: 12},
						{Key: "verify_retention_days", Label: "完成快照保留（天）", Type: "number", Help: "完成快照保留天数（默认 180）", Default: 180},
					},
				},
			},
		},
		{
			ID:    "cfg_pause_download",
			Label: "暂停·补搜·清理",
			Sections: []pluginsdk.UISection{
				{
					ID:           "sec_pause",
					Title:        "3. 订阅暂停、无下载处理与暂停低频补搜",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "pause_enhanced_enabled", Label: "自动暂停订阅", Type: "boolean", Help: "按上映/开播日期、播出间隔和用户名规则自动暂停订阅", Default: false},
						{Key: "auto_pause_users", Label: "自动暂停新增订阅的用户（逗号分隔）", Type: "text", Help: "名单内用户新增订阅时自动暂停，留空不启用", Default: ""},
						{Key: "movie_air_pause_days", Label: "电影上映暂停天数", Type: "number", Help: "早于上映日期减N天时暂停（0=不处理）", Default: 7},
						{Key: "tv_air_pause_days", Label: "剧集上映暂停天数", Type: "number", Help: "早于开播日期减N天时暂停（0=不处理）", Default: 14},
						{Key: "airing_pause_days", Label: "即将播出暂停天数", Type: "number", Help: "下一集距离大于N天时暂停（0=不处理）", Default: 30},
						{Key: "airing_pause_delay_days", Label: "播出间隔暂停延迟天数", Type: "number", Help: "最近下载后N天内暂不因播出间隔暂停（0=不延迟）", Default: 0},
						{Key: "movie_no_download_days", Label: "电影无下载处理天数", Type: "number", Help: "上映/更新后超过N天无下载则执行策略（0=不处理）", Default: 365},
						{Key: "tv_no_download_days", Label: "剧集无下载处理天数", Type: "number", Help: "开播/更新后超过N天无下载则执行策略（0=不处理）", Default: 180},
						{Key: "no_download_actions", Label: "无下载处理策略", Type: "multiselect", Help: "按媒体类型分别选择超时无下载动作（破坏性请谨慎）", ColSpan: 2, Options: optList(
							"pause_movie", "暂停电影订阅", "pause_tv", "暂停剧集订阅",
							"complete_movie", "完成电影订阅", "complete_tv", "完成剧集订阅",
							"delete_movie", "删除电影订阅", "delete_tv", "删除剧集订阅",
						)},
						{Key: "paused_probe_reasons", Label: "暂停订阅低频补搜场景", Type: "multiselect", Help: "允许低频主动补搜的暂停原因", ColSpan: 2, Options: optList(
							"no_download", "无下载", "pre_air", "上映/开播", "airing_gap", "播出间隔",
							"auto_user", "用户名", "external", "外部暂停", "all", "全部",
						)},
						{Key: "paused_probe_min_pause_days", Label: "暂停满N天后补搜", Type: "number", Help: "暂停达到天数后才允许低频补搜（0=关闭）", Default: 14},
						{Key: "paused_probe_interval_hours", Label: "补搜间隔（小时）", Type: "select", Help: "同一暂停订阅两次补搜的最小间隔（下限 24 小时）", Default: "72", Options: optList("24", "24小时", "48", "48小时", "72", "72小时", "96", "96小时", "120", "120小时", "144", "144小时")},
					},
				},
				{
					ID:           "sec_cleanup",
					Title:        "4. 下载监控、删种与整理记录清理（含破坏性开关）",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "download_monitor_enabled", Label: "下载超时自动删除", Type: "boolean", Help: "开启后对超时无进度、Tracker 异常与手动删种执行清理与善后（会删下载器源文件）", Default: true},
						{Key: "manual_delete_listen", Label: "监听手动删除种子", Type: "boolean", Help: "连续 2 次确认下载器中种子消失后回滚进度并补搜", Default: true},
						{Key: "tracker_response_listen", Label: "监听 Tracker 响应关键字", Type: "boolean", Help: "Tracker 返回异常关键字时自动删种", Default: true},
						{Key: "auto_search_when_delete", Label: "删除后触发搜索补全", Type: "boolean", Help: "删种后延迟 3~5 分钟自动补搜同订阅", Default: true},
						{Key: "skip_deletion", Label: "跳过近期删除资源", Type: "boolean", Help: "记录 3 层删除指纹，事后秒级核验拦截再次下发的同资源", Default: true},
						{Key: "download_timeout_minutes", Label: "下载超时时间（分钟）", Type: "number", Help: "进度观察窗口（默认 120 分钟）", Default: 120},
						{Key: "download_progress_threshold", Label: "下载超时进度阈值（%）", Type: "number", Help: "窗口内进度增长低于该百分比视为停滞（默认 10%）", Default: 10},
						{Key: "download_queue_grace_multiplier", Label: "下载排队宽限倍数", Type: "number", Help: "排队状态最多额外宽限 N 个超时窗口（0=不宽限）", Default: 2},
						{Key: "download_retry_limit", Label: "下载连续超时重试次数", Type: "number", Help: "同剧/集连续超时达到此次数后保留种子转人工复核 24h", Default: 3},
						{Key: "delete_record_retention_hours", Label: "删除记录保留（小时）", Type: "number", Help: "删除指纹保留小时数（默认 24）", Default: 24},
						{Key: "delete_exclude_tags", Label: "排除标签", Type: "text", Help: "带有任一标签的种子不参与自动删除（逗号分隔，默认 H&R）", Default: "H&R"},
						{Key: "default_tracker_response", Label: "Tracker 响应关键字", Type: "textarea", Help: "每行一个关键字，忽略大小写并支持正则匹配", ColSpan: 2, Default: DefaultTrackerResponse},
						{Key: "subscription_cleanup_history_type", Label: "清理整理记录范围", Type: "select", Help: "下载/整理新资源时两阶段清理旧整理记录、源文件与媒体库旧文件（破坏性）", Default: "no", Options: optList("no", "关闭", "all", "全部", "movie", "电影", "tv", "剧集")},
						{Key: "subscription_cleanup_history_scenes", Label: "清理整理记录场景", Type: "multiselect", Help: "选择触发清理的订阅场景", Options: optList("normal", "普通订阅", "best_version", "洗版订阅", "best_version_episode", "分集洗版")},
					},
				},
			},
		},
		{
			ID:    "cfg_bv_recognition",
			Label: "洗版·识别增强·连接",
			Sections: []pluginsdk.UISection{
				{
					ID:           "sec_best_version",
					Title:        "5. 订阅洗版编排（自动洗版 / 分集转全集 / 已有集回填）",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "best_version_type", Label: "自动洗版类型", Type: "select", Help: "普通订阅完成后自动创建洗版订阅并定时检查时限", Default: "no", Options: optList("no", "关闭", "all", "全部", "movie", "电影", "tv", "剧集", "tv_episode", "剧集（分集下载）")},
						{Key: "best_version_movie_remaining_days", Label: "电影洗版时限（天）", Type: "number", Help: "超过天数无新下载自动标记顶档完成（0=不限）", Default: 0},
						{Key: "best_version_tv_remaining_days", Label: "全集洗版时限（天）", Type: "number", Help: "全集洗版超时标记顶档完成（0=不限）", Default: 0},
						{Key: "best_version_episode_remaining_days", Label: "分集洗版时限（天）", Type: "number", Help: "分集目标齐备后超过天数无更新自动标记完成（0=不限）", Default: 0},
						{Key: "best_version_episode_to_full", Label: "分集转全集", Type: "boolean", Help: "分集洗版集数齐备且无在途下载时原地切换为全集洗版", Default: false},
						{Key: "best_version_backfill_enabled", Label: "回填已存在集", Type: "boolean", Help: "新建或转分集洗版时自动把媒体库已有集标为顶档（100）", Default: false},
					},
				},
				{
					ID:           "sec_recognition",
					Title:        "6. 识别增强（事后秒级核验：互串拦截 / 审计观察 / 自定义 YAML）",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "recognition_guard_mode", Label: "识别增强模式", Type: "select", Help: "off=关闭；audit=仅审计观察不删种；loose/balanced/strict=命中风险后秒级删种回滚并补搜", Default: "off", Options: optList("off", "关闭", "audit", "审计（仅观察）", "loose", "宽松", "balanced", "平衡", "strict", "严格")},
						{Key: "recognition_guard_notify", Label: "识别增强通知", Type: "select", Help: "控制识别风险通知粒度（不影响本地审计）", Default: "off", Options: optList("off", "关闭", "summary", "摘要", "detail", "明细", "all", "全部")},
						{Key: "recognition_guard_notify_interval", Label: "识别增强通知限频（秒）", Type: "number", Help: "同订阅同动作同原因的通知冷却秒数（最小 60）", Default: 3600},
						{Key: "recognition_guard_tmdb_recheck_mode", Label: "二次识别触发范围", Type: "select", Help: "调用宿主识别引擎做 Title + Title+Subtitle 双路复核", Default: "balanced_strict", Options: optList("off", "关闭", "all", "全部", "strict", "仅严格", "balanced_strict", "平衡和严格")},
						{Key: "recognition_guard_cache_maxsize", Label: "二次识别缓存大小", Type: "number", Help: "正命中 LRU 缓存上限（最小 100）", Default: 100000},
						{Key: "recognition_guard_custom_config", Label: "自定义识别规则 (YAML)", Type: "textarea", Help: "支持 actions / empty_pool / keywords 覆盖，留空继承模式默认", ColSpan: 2, Default: DefaultRecognitionGuardCustomConfig},
					},
				},
				{
					ID:           "sec_conn",
					Title:        "7. 本机 API 与 TMDB 连接（留空自动读取容器 /config/app.env）",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "mp_api_url", Label: "本机 MP API 地址", Type: "text", Help: "默认 http://127.0.0.1:13000", Default: defaultMPAPIURL},
						{Key: "mp_api_token", Label: "MP API Token（留空自动读取）", Type: "password", Help: "留空自动读取 /config/app.env 中的 API_TOKEN"},
						{Key: "tmdb_api_domain", Label: "TMDB API 域名（留空自动读取）", Type: "text", Help: "留空自动读取 /config/app.env 中的 TMDB_API_DOMAIN"},
						{Key: "tmdb_api_key", Label: "TMDB API Key（留空自动读取）", Type: "password", Help: "留空自动使用系统内置或 /config/app.env 配置"},
					},
				},
			},
		},
		{
			ID:    "tab_pending_pause",
			Label: "待定与暂停清单",
			Badge: badgeIfPos(pendingCnt + pauseCnt),
			Sections: []pluginsdk.UISection{
				{
					ID:          "tbl_pending",
					Title:       "当前受待定/完成前观察保护的订阅",
					Description: "MP-Go 下保持运行态(R/N)正常追更并锁高总集数防提前完结；所有待定来源解除后自动恢复真实集数。",
					Kind:        pluginsdk.SectionKindDataTable,
					Columns: []pluginsdk.UITableColumn{
						{Key: "sub_id", Label: "ID", Mono: true},
						{Key: "title", Label: "订阅"},
						{Key: "sources", Label: "待定来源", Type: "badge"},
						{Key: "episodes", Label: "集数保护", Mono: true},
						{Key: "obs", Label: "完成前观察"},
						{Key: "reason", Label: "原因"},
						{Key: "since", Label: "开始时间", Mono: true},
					},
					Rows:      pendingRows,
					EmptyText: "当前无待定保护中的订阅",
				},
				{
					ID:          "tbl_pause",
					Title:       "当前受暂停管理的订阅",
					Description: "含上映前暂停、播出间隔暂停、用户名暂停、无下载暂停及已收编外部暂停，以及低频补搜计划与 48h 恢复保护。",
					Kind:        pluginsdk.SectionKindDataTable,
					Columns: []pluginsdk.UITableColumn{
						{Key: "sub_id", Label: "ID", Mono: true},
						{Key: "title", Label: "订阅"},
						{Key: "reason", Label: "暂停原因", Type: "badge"},
						{Key: "detail", Label: "详情"},
						{Key: "since", Label: "暂停时间", Mono: true},
						{Key: "probe", Label: "低频补搜"},
						{Key: "guard", Label: "恢复保护"},
					},
					Rows:      pauseRows,
					EmptyText: "当前无受暂停管理的订阅",
				},
			},
		},
		{
			ID:    "tab_downloads_snaps",
			Label: "下载监控与纠错快照",
			Badge: badgeIfPos(len(torrents) + len(snaps)),
			Sections: []pluginsdk.UISection{
				{
					ID:    "tbl_torrents",
					Title: "正在监控的订阅下载任务",
					Kind:  pluginsdk.SectionKindDataTable,
					Columns: []pluginsdk.UITableColumn{
						{Key: "hash", Label: "Hash", Mono: true},
						{Key: "sub_id", Label: "订阅ID", Mono: true},
						{Key: "downloader", Label: "下载器"},
						{Key: "title", Label: "种子名"},
						{Key: "episodes", Label: "集数"},
						{Key: "progress", Label: "基线进度", Mono: true},
						{Key: "grace", Label: "排队宽限", Mono: true},
						{Key: "time", Label: "登记时间", Mono: true},
					},
					Rows:      torrentRows,
					EmptyText: "当前无在途监控中的订阅种子",
				},
				{
					ID:    "tbl_deletes",
					Title: "近期删除资源指纹（跳过再次下载）",
					Kind:  pluginsdk.SectionKindDataTable,
					Columns: []pluginsdk.UITableColumn{
						{Key: "hash", Label: "Hash", Mono: true},
						{Key: "title", Label: "种子名"},
						{Key: "site", Label: "站点"},
						{Key: "reason", Label: "删除原因", Type: "badge"},
						{Key: "time", Label: "删除时间", Mono: true},
					},
					Rows:      deleteRows,
					EmptyText: "当前无有效删除指纹",
				},
				{
					ID:    "tbl_snapshots",
					Title: "完成后自动纠错快照（180天内复核 TMDB 增集）",
					Kind:  pluginsdk.SectionKindDataTable,
					Columns: []pluginsdk.UITableColumn{
						{Key: "title", Label: "剧集 / 季"},
						{Key: "source", Label: "来源"},
						{Key: "total", Label: "完成时总集数", Mono: true},
						{Key: "completed_at", Label: "完成时间", Mono: true},
					},
					Rows:      snapRows,
					EmptyText: "当前无完成快照",
				},
			},
		},
		{
			ID:    "history",
			Label: "运行记录",
			Badge: badgeIfPos(len(hist)),
			Sections: []pluginsdk.UISection{
				{
					ID:    "history_table",
					Title: "最近运行与生命周期审计记录",
					Kind:  pluginsdk.SectionKindDataTable,
					Columns: []pluginsdk.UITableColumn{
						{Key: "time", Label: "时间", Mono: true},
						{Key: "domain", Label: "业务域", Type: "badge"},
						{Key: "title", Label: "对象"},
						{Key: "action", Label: "动作"},
						{Key: "reason", Label: "说明"},
					},
					Rows:      histRows,
					EmptyText: "暂无运行记录",
				},
				{
					ID:   "history_actions",
					Kind: pluginsdk.SectionKindActionBar,
					Actions: []pluginsdk.UIActionButton{
						{
							ID:             "clear_history",
							Label:          "清空运行记录",
							Variant:        "danger",
							Action:         "/clear",
							Method:         "POST",
							ConfirmTitle:   "确认清空运行记录？",
							ConfirmMessage: "仅清空历史展示记录，不影响插件配置和任务状态。",
							RefreshAfter:   true,
						},
					},
				},
			},
		},
		{
			ID:    "logs",
			Label: "运行日志",
			Sections: []pluginsdk.UISection{
				{
					ID:       "plugin_logs",
					Title:    pluginName + " 专属日志",
					Kind:     pluginsdk.SectionKindLogStream,
					LogScope: "plugin:" + pluginID,
				},
			},
		},
	}

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "多场景订阅全生命周期管理（完整 Go 移植自 InfinityPacer v0.8.0）",
		RenderMode:    pluginsdk.RenderModeJSONSchema,
		KPIs:          kpis,
		HeaderActions: headerActions,
		Tabs:          tabs,
	}, nil
}

func optList(pairs ...string) []pluginsdk.UIOption {
	out := make([]pluginsdk.UIOption, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, pluginsdk.UIOption{Value: pairs[i], Label: pairs[i+1]})
	}
	return out
}

func badgeIfPos(n int) string {
	if n > 0 {
		return strconv.Itoa(n)
	}
	return ""
}

func formatTaskTitle(t SubscribeTask, sid string) string {
	name := strings.TrimSpace(t.Name)
	if name == "" {
		return "订阅 #" + sid
	}
	if t.Season > 0 {
		return fmt.Sprintf("%s S%02d", name, t.Season)
	}
	return name
}

func formatUnixTime(sec float64) string {
	if sec <= 0 {
		return "-"
	}
	return time.Unix(int64(sec), 0).Format("2006-01-02 15:04")
}
