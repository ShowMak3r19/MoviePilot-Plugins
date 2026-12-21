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
	routes := p.store.ReadRoutes(ctx)
	audit := p.store.ReadAudit(ctx)

	var (
		sites    []SiteInfo
		tiers    *TierResolution
		siteOpts []pluginsdk.UIOption
	)
	if list, err := p.api.ListSites(ctx); err == nil {
		sites = list
		tiers = ResolveTiers(sites, cfg)
		siteOpts = buildSiteOptions(sites)
	}

	p.mu.RLock()
	lastRun := p.lastRun
	lastSummary := p.lastSummary
	p.mu.RUnlock()

	nowUnix := p.now().Unix()
	var chasingRows, oldRows []map[string]any
	t1Cnt, t2Cnt, t3Cnt, countingCnt, relaxedCnt := 0, 0, 0, 0, 0

	for _, rec := range routes {
		if rec == nil || !rec.Managed {
			continue
		}
		effTier := rec.PlannedTier
		if !cfg.DryRun && rec.AppliedTier > 0 {
			effTier = rec.AppliedTier
		}
		if rec.Mode == ModeChasing {
			switch effTier {
			case Tier1:
				t1Cnt++
			case Tier2:
				t2Cnt++
			case Tier3:
				t3Cnt++
			}
			if rec.NextTransitionAt > nowUnix {
				countingCnt++
			}
			countdown := "-"
			if rec.NextTransitionAt > nowUnix {
				countdown = formatRemaining(rec.NextTransitionAt - nowUnix)
			}
			siteLabel := formatSitesBrief(rec.PlannedSites, tiers)
			if !cfg.DryRun && rec.AppliedTier > 0 {
				siteLabel = formatSitesBrief(rec.AppliedSites, tiers)
			}
			title := rec.Title
			if rec.Type == "电视剧" && rec.Season > 0 {
				title = fmt.Sprintf("%s S%02d", rec.Title, rec.Season)
			}
			chasingRows = append(chasingRows, map[string]any{
				"sub_id":    strconv.FormatInt(rec.SubscribeID, 10),
				"title":     title,
				"category":  nonEmptyOr(rec.Category, rec.Type),
				"tier":      effTier.Label(),
				"sites":     siteLabel,
				"countdown": countdown,
				"watches":   formatWatchesSummary(rec),
				"note":      nonEmptyOr(rec.StatusNote, "-"),
			})
		} else {
			if rec.OldFallbackRelaxed {
				relaxedCnt++
			}
			seedState := "已叠加[" + nonEmptyOr(cfg.OldMinSeedersProfile, "无") + "]"
			if cfg.OldMinSeedersProfile == "" {
				seedState = "未配置前置规则"
			} else if rec.OldFallbackRelaxed {
				seedState = "已无源降级放宽"
			} else if cfg.DryRun {
				seedState = "拟叠加[" + cfg.OldMinSeedersProfile + "]"
			}
			title := rec.Title
			if rec.Type == "电视剧" && rec.Season > 0 {
				title = fmt.Sprintf("%s S%02d", rec.Title, rec.Season)
			}
			oldRows = append(oldRows, map[string]any{
				"sub_id":     strconv.FormatInt(rec.SubscribeID, 10),
				"title":      title,
				"category":   nonEmptyOr(rec.Category, rec.Type),
				"reason":     nonEmptyOr(rec.ModeReason, "-"),
				"seed_guard": seedState,
				"note":       nonEmptyOr(rec.StatusNote, "-"),
			})
		}
	}

	sort.Slice(chasingRows, func(i, j int) bool {
		ci, cj := fmt.Sprint(chasingRows[i]["countdown"]), fmt.Sprint(chasingRows[j]["countdown"])
		if (ci != "-") != (cj != "-") {
			return ci != "-"
		}
		return fmt.Sprint(chasingRows[i]["sub_id"]) > fmt.Sprint(chasingRows[j]["sub_id"])
	})
	sort.Slice(oldRows, func(i, j int) bool {
		return fmt.Sprint(oldRows[i]["sub_id"]) > fmt.Sprint(oldRows[j]["sub_id"])
	})

	auditRows := make([]map[string]any, 0, min(100, len(audit)))
	for i := 0; i < len(audit) && i < 100; i++ {
		it := audit[i]
		auditRows = append(auditRows, map[string]any{
			"time":   it.Time,
			"mode":   it.Mode,
			"sub_id": strconv.FormatInt(it.SubID, 10),
			"title":  it.Title,
			"action": it.Action,
			"detail": it.Detail,
		})
	}

	statusVal, statusTone := "未启用", "neutral"
	modeHint := "v" + pluginVersion
	if cfg.Enabled {
		if cfg.DryRun {
			statusVal, statusTone = "观察模式", "warning"
			modeHint = "Dry-Run 零写入 · v" + pluginVersion
		} else {
			statusVal, statusTone = "正式接管", "success"
			modeHint = "自动路由中 · v" + pluginVersion
		}
	}

	tierSummary := "Tier1: 观众 → Tier2: 憨憨/彩虹岛/天空 → Tier3: 全站"
	if tiers != nil {
		tierSummary = fmt.Sprintf("Tier 1: %s → Tier 2: +%s → Tier 3: 全站（+%s）",
			formatSitesBrief(tiers.Tier1IDs, tiers),
			formatSitesBrief(tiers.Tier2IDs, tiers),
			formatSitesBrief(tiers.Tier3IDs, tiers))
	}

	noticeText := fmt.Sprintf("当前梯队：%s\n升级逻辑：全追新从 Tier 1 起跑，仅当他站出现通过 L1 过滤的合规资源后才开始倒计时（Tier 1 等 %.1fh → Tier 2 等 %.1fh → 全站），单集入库后自动收回 Tier 1；老资源全站放开并叠加前置规则组「%s」（连续 %d 轮无源自动卸下兜底）。",
		tierSummary, cfg.Tier1WaitHours, cfg.Tier2WaitHours, nonEmptyOr(cfg.OldMinSeedersProfile, "未配置"), cfg.OldEmptyRoundsFallback)
	if lastSummary != "" {
		noticeText += "\n最近巡检：" + lastSummary
	}

	kpis := []pluginsdk.KPICard{
		{ID: "state", Label: "运行模式", Value: statusVal, Hint: modeHint, Tone: statusTone},
		{ID: "chasing", Label: "追新纳管", Value: strconv.Itoa(len(chasingRows)), Hint: fmt.Sprintf("倒计时中 %d", countingCnt), Tone: "info"},
		{ID: "tier_dist", Label: "追新梯队分布", Value: fmt.Sprintf("%d / %d / %d", t1Cnt, t2Cnt, t3Cnt), Hint: "Tier1 / Tier2 / Tier3", Tone: "info"},
		{ID: "old_cnt", Label: "老资源管控", Value: strconv.Itoa(len(oldRows)), Hint: fmt.Sprintf("已无源放宽 %d", relaxedCnt), Tone: "info"},
		{ID: "last_run", Label: "最近巡检", Value: nonEmptyOr(lastRun, "尚未执行"), Hint: fmt.Sprintf("每 %dm 扫流 / %ds 新订监听", cfg.ScanIntervalMinutes, cfg.NewSubWatchInterval), Tone: "neutral"},
	}

	headerActions := []pluginsdk.UIActionButton{
		{ID: "run", Label: "立即扫描并推进", Variant: "primary", Icon: "play", Action: "/run", Method: "POST", RefreshAfter: true},
		{ID: "reconcile", Label: "仅状态推进", Variant: "secondary", Icon: "refresh", Action: "/reconcile", Method: "POST", RefreshAfter: true},
		{
			ID:             "restore_all",
			Label:          "恢复全部原始站点",
			Variant:        "danger",
			Action:         "/restore",
			Method:         "POST",
			ConfirmTitle:   "确认恢复所有受管订阅的原始站点与规则组？",
			ConfirmMessage: "将按首次接管前记录的基线无损还原每条订阅的 sites 与 filter_groups，并清空内部路由状态。",
			RefreshAfter:   true,
		},
	}

	tier1Field := pluginsdk.UIFormField{
		Key:     "tier1_sites",
		Label:   "Tier 1 优先站点",
		Type:    "text",
		ColSpan: 2,
		Default: "audiences.me",
		Help:    "暂未能加载 MP 站点列表，已降级为手动输入（支持域名、站名或站点 ID，逗号分隔）",
	}
	tier2Field := pluginsdk.UIFormField{
		Key:     "tier2_sites",
		Label:   "Tier 2 次优站点",
		Type:    "text",
		ColSpan: 2,
		Default: "hhanclub.net,ptchdbits.co,hdsky.me",
		Help:    "升级至 Tier 2 时自动与 Tier 1 合并生效；其余启用站点自动归入 Tier 3 全站",
	}
	if len(siteOpts) > 0 {
		tier1Field = pluginsdk.UIFormField{
			Key:     "tier1_sites",
			Label:   "Tier 1 优先站点（勾选）",
			Type:    "multiselect",
			ColSpan: 2,
			Default: []string{"audiences.me"},
			Options: siteOpts,
			Help:    "已自动加载 MP 全部启用站点；追新订阅统一从此处勾选的最高优先级站点起跑（默认观众）",
		}
		tier2Field = pluginsdk.UIFormField{
			Key:     "tier2_sites",
			Label:   "Tier 2 次优站点（勾选）",
			Type:    "multiselect",
			ColSpan: 2,
			Default: []string{"hhanclub.net", "ptchdbits.co", "hdsky.me"},
			Options: siteOpts,
			Help:    "升级至 Tier 2 时自动与 Tier 1 合并生效；未勾选的其余启用站点自动归入 Tier 3 全站（与 Tier 1 重叠时自动以 Tier 1 为准）",
		}
	}

	advancedDesc := "通常无需填写：插件默认自动连接本机 MP 并直接复用 MP 宿主的 TMDB 配置与代理。仅当 MP 使用非默认端口或自动读取 API_TOKEN 失败时才需手动覆盖。"
	if mp, ok := p.api.(*MPClient); ok {
		base, tokenSrc, checked, connOK, errMsg := mp.ConnectionSummary()
		if checked && connOK {
			advancedDesc = fmt.Sprintf("✅ 已自动连通本机 MP 接口（%s，Token 来源：%s）；TMDB 元数据直接复用 MP 宿主，无需单独配置。以下仅在非默认端口或异常环境下手动覆盖。", base, tokenSrc)
		} else if checked {
			advancedDesc = fmt.Sprintf("⚠️ 当前未能自动连通本机 MP 接口（%s，Token 来源：%s，原因：%s）；请在下方核对监听地址或手动填写 MP API Token。", base, tokenSrc, nonEmptyOr(errMsg, "连接失败"))
		}
	}

	tabs := []pluginsdk.UITab{
		{
			ID:    "chasing_tab",
			Label: "追新队列",
			Badge: strconv.Itoa(len(chasingRows)),
			Sections: []pluginsdk.UISection{
				{ID: "notice", Title: "梯队路由概览", Description: noticeText, Kind: pluginsdk.SectionKindAlert, Tone: "info"},
				{
					ID:        "chasing_table",
					Title:     "追新订阅状态与倒计时",
					Kind:      pluginsdk.SectionKindDataTable,
					EmptyText: "暂无纳管的追新订阅（请先点击右上角「立即扫描并推进」）",
					Columns: []pluginsdk.UITableColumn{
						{Key: "sub_id", Label: "ID", Mono: true, Width: "70px"},
						{Key: "title", Label: "影视名称"},
						{Key: "category", Label: "分类", Width: "90px"},
						{Key: "tier", Label: "当前/拟议梯队", Width: "130px"},
						{Key: "sites", Label: "目标站点"},
						{Key: "countdown", Label: "剩余倒计时", Mono: true, Width: "100px"},
						{Key: "watches", Label: "他站合规线索"},
						{Key: "note", Label: "状态说明"},
					},
					Rows: chasingRows,
				},
				{
					ID:           "manual_override_form",
					Title:        "单订阅手动切档 / 立即放开",
					Description:  "输入订阅 ID 立即放开到指定梯队（选「恢复自动托管」可取消手动覆盖）",
					Kind:         pluginsdk.SectionKindForm,
					SubmitAction: "/override",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "sub_id", Label: "订阅 ID", Type: "number", Required: true, Placeholder: "例如 1650"},
						{
							Key:     "tier",
							Label:   "目标梯队",
							Type:    "select",
							Default: "3",
							Options: []pluginsdk.UIOption{
								{Label: "Tier 3（立即放开全站）", Value: "3"},
								{Label: "Tier 2（观众 + 憨憨/彩虹岛/天空）", Value: "2"},
								{Label: "Tier 1（仅观众）", Value: "1"},
								{Label: "恢复自动托管（清除手动覆盖）", Value: "0"},
							},
						},
					},
				},
			},
		},
		{
			ID:    "old_tab",
			Label: "老资源管控",
			Badge: strconv.Itoa(len(oldRows)),
			Sections: []pluginsdk.UISection{
				{
					ID:        "old_table",
					Title:     "老剧 / 已完结 / 老电影防死种列表",
					Kind:      pluginsdk.SectionKindDataTable,
					EmptyText: "暂无判定为老资源的活跃订阅",
					Columns: []pluginsdk.UITableColumn{
						{Key: "sub_id", Label: "ID", Mono: true, Width: "70px"},
						{Key: "title", Label: "影视名称"},
						{Key: "category", Label: "分类", Width: "90px"},
						{Key: "reason", Label: "老资源判定依据"},
						{Key: "seed_guard", Label: "做种门槛状态"},
						{Key: "note", Label: "说明"},
					},
					Rows: oldRows,
				},
			},
		},
		{
			ID:    "config_tab",
			Label: "策略配置",
			Sections: []pluginsdk.UISection{
				{
					ID:           "sec_core",
					Title:        "1. 运行开关与三档站点梯队",
					Description:  "推荐先保持「观察模式」跑 1~2 轮核对拟议队列，确认无误后再关闭观察模式正式接管",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false, Help: "总开关，启用后自动按周期扫描并推进状态"},
						{Key: "dry_run", Label: "观察模式（Dry-Run）", Type: "boolean", Default: true, Help: "开启后仅探测、算倒计时并展示拟议变更，不实际改动任何订阅"},
						{Key: "notify", Label: "变更推送通知", Type: "boolean", Default: true, Help: "正式发生梯队升级、收回或老资源无源降级时发送汇总通知"},
						{Key: "notify_in_dry_run", Label: "观察模式也推通知", Type: "boolean", Default: false, Help: "默认关闭避免测试期刷屏"},
						tier1Field,
						tier2Field,
					},
				},
				{
					ID:           "sec_timing",
					Title:        "2. 追新两段倒计时与老资源防死种",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "tier1_wait_hours", Label: "Tier 1 → Tier 2 等待（小时）", Type: "number", Default: 2, Help: "他站首次出现合规资源后，留给观众站的等待时长（默认 2 小时）"},
						{Key: "tier2_wait_hours", Label: "Tier 2 → 全站等待（小时）", Type: "number", Default: 4, Help: "进入 Tier 2 后仍未满足且 Tier 3 有合规资源时的等待时长（默认 4 小时）"},
						{Key: "strict_two_stage", Label: "严格两段升级", Type: "boolean", Default: true, Help: "开启后即使仅 Tier 3 独发也先给 Tier 1 等 2h → Tier 2 等 4h（合计 6h）再放开全站；关闭则 2h 后直跳全站"},
						{Key: "respect_orig_site_pool", Label: "尊重原订阅显式站点池上限", Type: "boolean", Default: true, Help: "开启后，对原本限定了特定站点的订阅（如日番 [观众,青蛙]、综艺 [观众,憨憨]）先锁观众站，超时仅放开回其原站点池，绝不越权扩展到其他站"},
						{Key: "use_torrent_pubdate", Label: "参考种子真实发种时间", Type: "boolean", Default: true, Help: "结合种子 pubdate 校准首次出现时间，减少 20 分钟扫描周期误差"},
						{Key: "min_tier1_grace_minutes", Label: "新订阅观众保护期（分钟）", Type: "number", Default: 15, Help: "新建订阅至少在 Tier 1 停留此时长，确保首搜先查观众站"},
						{Key: "max_chasing_torrent_days", Label: "追新种子最大新鲜天数", Type: "number", Default: 14, Help: "超过该天数的历史归档老种不会触发追新倒计时（0=不限）"},
						{Key: "trigger_search_on_upgrade", Label: "升级/放宽后立即补搜", Type: "boolean", Default: true, Help: "梯队放开或卸下做种门槛后立刻调用订阅补搜"},
						{Key: "old_tv_days", Label: "老剧完结天数阈值", Type: "number", Default: 90, Help: "TMDB 状态已完结且末集播出超过该天数判为老剧"},
						{Key: "old_movie_days", Label: "老电影上映天数阈值", Type: "number", Default: 365, Help: "精确上映日期超过该天数判为老电影（默认 365 天，避免当年院线片等蓝光/流媒体首发被做种门槛误拦）"},
						{Key: "old_min_seeders_profile", Label: "老资源前置规则组名", Type: "text", Default: "老资源最低做种", Help: "需在 MP 过滤规则中建好同名的「前置过滤」规则组（L1 min_seeders>=5），留空则仅放开全站"},
						{Key: "old_empty_rounds_fallback", Label: "老资源无源降级轮数", Type: "number", Default: 2, Help: "连续 N 轮搜索因最低做种数淘汰且 0 选中时，自动卸下前置规则兜底（0=关闭）"},
						{Key: "manage_best_version", Label: "同时管控洗版订阅", Type: "boolean", Default: false, Help: "默认关闭，不干预已开启洗版的订阅"},
					},
				},
				{
					ID:           "sec_probe",
					Title:        "3. 探测频控与排除名单",
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "scan_interval_minutes", Label: "他站最新流扫描周期（分钟）", Type: "number", Default: 20, Help: "每轮仅拉取非观众站第 1 页最新资源（6 次请求覆盖全部订阅）"},
						{Key: "unhealthy_fail_threshold", Label: "健康退让连败阈值", Type: "number", Default: 2, Help: "已熔断站点始终跳过；非 0 时对连续失败达到该次数的站点本轮也主动退让，避免补刀推爆熔断（0=仅跳过已熔断）"},
						{Key: "new_sub_watch_interval", Label: "新订阅极速监听（秒）", Type: "number", Default: 10, Help: "抢在 MP 60 秒首搜冷静期前把新建追新订阅收紧为 Tier 1（0=关闭）"},
						{Key: "cold_probe_max_per_run", Label: "单轮补充探测配额", Type: "number", Default: 5, Help: "每轮最多对多少条首页流未命中的追新订阅做一次关键词补探，保护站点频控"},
						{Key: "cold_probe_cooldown_hours", Label: "单订阅补充探测冷却（小时）", Type: "number", Default: 3, Help: "同一订阅两次关键词补探之间的最小间隔"},
						{Key: "exclude_sub_ids", Label: "排除订阅 ID（逗号分隔）", Type: "text", ColSpan: 2, Help: "填入的订阅 ID 完全不纳管、不改动站点与规则组"},
						{Key: "exclude_keywords", Label: "排除片名/备注关键词", Type: "text", ColSpan: 2, Help: "片名或订阅备注命中任意关键词即跳过纳管"},
					},
				},
				{
					ID:           "sec_advanced",
					Title:        "4. 高级连接兜底（通常无需修改）",
					Description:  advancedDesc,
					Kind:         pluginsdk.SectionKindForm,
					DataAction:   "/config",
					SubmitAction: "/config",
					SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "mp_api_url", Label: "MP 本机 API 地址（可选覆盖）", Type: "text", Default: defaultMPAPIURL, Help: "默认 http://127.0.0.1:13000；仅自定义监听端口时修改"},
						{Key: "mp_api_token", Label: "MP API Token（留空自动读取）", Type: "password", Help: "留空自动读取容器环境变量或 /config/app.env 中的 API_TOKEN"},
					},
				},
			},
		},
		{
			ID:    "audit_tab",
			Label: "运行记录",
			Badge: strconv.Itoa(len(auditRows)),
			Sections: []pluginsdk.UISection{
				{
					ID:        "audit_table",
					Title:     "最近路由变更与观察记录",
					Kind:      pluginsdk.SectionKindDataTable,
					EmptyText: "暂无变更记录",
					Columns: []pluginsdk.UITableColumn{
						{Key: "time", Label: "时间", Mono: true, Width: "155px"},
						{Key: "mode", Label: "模式", Width: "65px"},
						{Key: "sub_id", Label: "ID", Mono: true, Width: "65px"},
						{Key: "title", Label: "订阅"},
						{Key: "action", Label: "动作"},
						{Key: "detail", Label: "原因 / 说明"},
					},
					Rows: auditRows,
				},
				{
					ID:   "audit_actions",
					Kind: pluginsdk.SectionKindActionBar,
					Actions: []pluginsdk.UIActionButton{
						{
							ID:             "clear_audit",
							Label:          "清空运行记录",
							Variant:        "danger",
							Action:         "/clear-audit",
							Method:         "POST",
							ConfirmTitle:   "确认清空运行记录？",
							ConfirmMessage: "仅清空历史展示日志，不影响当前路由状态与配置。",
							RefreshAfter:   true,
						},
					},
				},
			},
		},
		{
			ID:    "logs_tab",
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
		Subtitle:      "追新吃 115 秒传（观众优先 + 他站出种两段倒计时）与老资源防死种动态管家",
		RenderMode:    pluginsdk.RenderModeJSONSchema,
		KPIs:          kpis,
		HeaderActions: headerActions,
		Tabs:          tabs,
	}, nil
}

func formatWatchesSummary(rec *RouteRecord) string {
	if rec == nil || len(rec.Watches) == 0 {
		return "暂无他站合规资源"
	}
	keys := make([]string, 0, len(rec.Watches))
	for k := range rec.Watches {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, min(3, len(keys)))
	for i := 0; i < len(keys) && i < 3; i++ {
		w := rec.Watches[keys[i]]
		if w == nil {
			continue
		}
		var srcs []string
		if w.Tier2FirstSeen > 0 {
			srcs = append(srcs, fmt.Sprintf("T2:%s(%s)", nonEmptyOr(w.Tier2Site, "T2"), time.Unix(w.Tier2FirstSeen, 0).Format("01-02 15:04")))
		}
		if w.Tier3FirstSeen > 0 {
			srcs = append(srcs, fmt.Sprintf("T3:%s(%s)", nonEmptyOr(w.Tier3Site, "T3"), time.Unix(w.Tier3FirstSeen, 0).Format("01-02 15:04")))
		}
		if len(srcs) > 0 {
			parts = append(parts, watchLabel(w)+":"+strings.Join(srcs, ","))
		}
	}
	if len(parts) == 0 {
		return "暂无他站合规资源"
	}
	if len(keys) > 3 {
		return strings.Join(parts, " | ") + fmt.Sprintf(" +%d", len(keys)-3)
	}
	return strings.Join(parts, " | ")
}

func siteOptionValue(s SiteInfo) string {
	if dom := strings.ToLower(strings.TrimSpace(s.Domain)); dom != "" {
		return dom
	}
	return strconv.FormatInt(s.ID, 10)
}

func buildSiteOptions(sites []SiteInfo) []pluginsdk.UIOption {
	sorted := append([]SiteInfo(nil), sites...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Pri != sorted[j].Pri {
			return sorted[i].Pri < sorted[j].Pri
		}
		return sorted[i].ID < sorted[j].ID
	})
	opts := make([]pluginsdk.UIOption, 0, len(sorted))
	seen := make(map[string]bool, len(sorted))
	for _, s := range sorted {
		if !s.IsActive || s.ID <= 0 {
			continue
		}
		val := siteOptionValue(s)
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		label := strings.TrimSpace(s.Name)
		dom := strings.TrimSpace(s.Domain)
		if label == "" {
			label = nonEmptyOr(dom, strconv.FormatInt(s.ID, 10))
		} else if dom != "" && !strings.EqualFold(label, dom) {
			label = fmt.Sprintf("%s (%s)", label, dom)
		}
		opts = append(opts, pluginsdk.UIOption{
			Label:       label,
			Value:       val,
			Description: fmt.Sprintf("站点 ID: %d · 域名: %s", s.ID, nonEmptyOr(dom, "-")),
		})
	}
	return opts
}

func siteOptionValuesForIDs(ids []int64, tiers *TierResolution) []string {
	out := make([]string, 0, len(ids))
	if tiers == nil {
		return out
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		s, ok := tiers.ByID[id]
		if !ok {
			continue
		}
		val := siteOptionValue(s)
		if val != "" && !seen[val] {
			seen[val] = true
			out = append(out, val)
		}
	}
	return out
}
