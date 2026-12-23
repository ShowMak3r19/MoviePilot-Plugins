package main

const (
	pluginID      = "SmartSiteRouter"
	pluginName    = "智能梯队选站"
	pluginVersion = "1.1.0"

	defaultMPAPIURL  = "http://127.0.0.1:13000"
	defaultTMDBBase  = "https://api.themoviedb.org/3"
	minWatchSec      = 5
	maxWatchSec      = 60
	maxAuditRecords  = 1000
	defaultGraceMins = 15

	kvRoutes = "routes"
	kvAudit  = "audit"
	kvMeta   = "meta_cache"
)

// RouteMode 表示订阅被判定的新老生命周期模式。
type RouteMode string

const (
	ModeChasing RouteMode = "chasing" // 追新态：Tier 1 起跑，他站出合规源后按两段计时升级
	ModeOld     RouteMode = "old"     // 老资源态：全站放开 + 最低做种数前置规则组（无源自动卸下）
)

// TierLevel 表示当前站点梯队档位（1=观众，2=观众+Tier2，3=全站）。
type TierLevel int

const (
	Tier1 TierLevel = 1
	Tier2 TierLevel = 2
	Tier3 TierLevel = 3
)

func (t TierLevel) Label() string {
	switch t {
	case Tier1:
		return "Tier 1 (观众)"
	case Tier2:
		return "Tier 2 (主力大站)"
	case Tier3:
		return "Tier 3 (全站)"
	default:
		return "未分配"
	}
}

// RuleTierLevel 表示资源规则梯队降级档位。
type RuleTierLevel int

const (
	RuleTierStrict   RuleTierLevel = 0 // Stage 0：原始订阅填充规则（严格）
	RuleTierRelaxAux RuleTierLevel = 1 // Stage 1：放宽附加严规（include/effect/quality），保留分辨率（4K）
	RuleTierMPBase   RuleTierLevel = 2 // Stage 2：退回 MP 底层规则（清空允许降级的订阅字段）
)

func (r RuleTierLevel) Label() string {
	switch r {
	case RuleTierStrict:
		return "Stage 0 (订阅严规)"
	case RuleTierRelaxAux:
		return "Stage 1 (放宽附加/保分辨率)"
	case RuleTierMPBase:
		return "Stage 2 (MP 底层规则)"
	default:
		return "未知"
	}
}

// SubRuleSnapshot 保存单条订阅的 5 个订阅级过滤字段快照，用于无损基线与增量比对。
type SubRuleSnapshot struct {
	Resolution string `json:"resolution,omitempty"`
	Quality    string `json:"quality,omitempty"`
	Effect     string `json:"effect,omitempty"`
	Include    string `json:"include,omitempty"`
	Exclude    string `json:"exclude,omitempty"`
}

// SiteInfo 表示 MP 站点摘要信息。
type SiteInfo struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	IsActive bool   `json:"is_active"`
	Pri      int    `json:"pri"`
}

// SiteStatistic 映射 GET /api/v1/site/statistic 返回的站点实时健康与熔断快照。
type SiteStatistic struct {
	Domain           string `json:"domain"`
	ConsecutiveFails int    `json:"consecutive_fails,omitempty"`
	CircuitOpen      bool   `json:"circuit_open,omitempty"`
	LastError        string `json:"last_error,omitempty"`
}

// SubscribeRecord 映射 MP-Go /api/v1/subscribe 记录。
type SubscribeRecord struct {
	ID                int64            `json:"id"`
	Name              string           `json:"name"`
	Year              string           `json:"year,omitempty"`
	Type              string           `json:"type"`
	Keyword           string           `json:"keyword,omitempty"`
	TMDBID            int              `json:"tmdbid,omitempty"`
	IMDBID            string           `json:"imdbid,omitempty"`
	DoubanID          string           `json:"doubanid,omitempty"`
	BangumiID         int              `json:"bangumiid,omitempty"`
	Season            *int             `json:"season,omitempty"`
	TotalEpisode      int              `json:"total_episode,omitempty"`
	StartEpisode      int              `json:"start_episode,omitempty"`
	LackEpisode       int              `json:"lack_episode"`
	State             string           `json:"state"`
	Sites             []int64          `json:"sites,omitempty"`
	FilterGroups      []string         `json:"filter_groups,omitempty"`
	Include           string           `json:"include,omitempty"`
	Exclude           string           `json:"exclude,omitempty"`
	Quality           string           `json:"quality,omitempty"`
	Resolution        string           `json:"resolution,omitempty"`
	Effect            string           `json:"effect,omitempty"`
	BestVersion       bool             `json:"best_version"`
	BestVersionFull   bool             `json:"best_version_full"`
	EpisodeGroup      *string          `json:"episode_group,omitempty"`
	MediaCategory     string           `json:"media_category,omitempty"`
	MissingEpisodes   map[string][]int `json:"missing_episodes,omitempty"`
	CompletedEpisodes []int            `json:"completed_episodes,omitempty"`
	InFlightEpisodes  []int            `json:"in_flight_episodes,omitempty"`
	UserNote          string           `json:"user_note,omitempty"`
	Date              string           `json:"date,omitempty"`
	LastUpdate        string           `json:"last_update,omitempty"`
}

// TorrentResource 映射 GET /api/v1/site/resource/{id} 返回的种子条目。
type TorrentResource struct {
	SiteID               int64    `json:"site,omitempty"`
	SiteName             string   `json:"site_name,omitempty"`
	SiteDomain           string   `json:"site_domain,omitempty"`
	Title                string   `json:"title"`
	Description          string   `json:"description,omitempty"`
	Size                 int64    `json:"size,omitempty"`
	Seeders              int      `json:"seeders,omitempty"`
	PubDate              string   `json:"pubdate,omitempty"`
	Freeleech            string   `json:"volume_factor,omitempty"`
	DownloadVolumeFactor float64  `json:"downloadvolumefactor"`
	Labels               []string `json:"labels,omitempty"`
	IMDBID               string   `json:"imdbid,omitempty"`
	InfoHash             string   `json:"info_hash,omitempty"`
}

// FilterProfileSummary 映射 StructuredFilterProfiles 的路由与前置信息。
type FilterProfileSummary struct {
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	IsPreFilter bool   `json:"is_pre_filter,omitempty"`
	MediaType   string `json:"media_type,omitempty"`
	Category    string `json:"category,omitempty"`
}

// SubscribeCategoryRuleSummary 映射 MP-Go SubscribeCategoryRules 运行时动态填充规则。
type SubscribeCategoryRuleSummary struct {
	ID         string   `json:"id,omitempty"`
	Enabled    *bool    `json:"enabled,omitempty"`
	Type       string   `json:"type,omitempty"`
	MediaType  string   `json:"media_type,omitempty"`
	Category   string   `json:"category,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Resolution string   `json:"resolution,omitempty"`
	Quality    string   `json:"quality,omitempty"`
	Effect     string   `json:"effect,omitempty"`
	Include    string   `json:"include,omitempty"`
	Exclude    string   `json:"exclude,omitempty"`
	Sites      []int64  `json:"sites,omitempty"`
}

// DecisionSummary 映射 GET /api/v1/subscribe/{id}/decisions。
type DecisionSummary struct {
	Rounds []DecisionRound `json:"rounds,omitempty"`
}

type DecisionRound struct {
	RoundID         string              `json:"round_id,omitempty"`
	Trigger         string              `json:"trigger,omitempty"`
	Timestamp       string              `json:"timestamp,omitempty"`
	TotalFound      int                 `json:"total_found"`
	SelectedCount   int                 `json:"selected_count"`
	RejectedL1Count int                 `json:"rejected_l1_count"`
	Candidates      []DecisionCandidate `json:"candidates,omitempty"`
}

type DecisionCandidate struct {
	Title       string              `json:"title,omitempty"`
	Description string              `json:"description,omitempty"`
	SiteName    string              `json:"site_name,omitempty"`
	SiteDomain  string              `json:"site_domain,omitempty"`
	Size        int64               `json:"size,omitempty"`
	Seeders     int                 `json:"seeders,omitempty"`
	Episodes    []int               `json:"episodes,omitempty"`
	Outcome     string              `json:"outcome,omitempty"`
	Reason      string              `json:"reason,omitempty"`
	TierName    string              `json:"tier_name,omitempty"`
	Traces      []FilterTraceRecord `json:"traces,omitempty"`
}

type FilterTraceRecord struct {
	Layer  string `json:"layer,omitempty"`
	RuleID string `json:"rule_id,omitempty"`
	Label  string `json:"label,omitempty"`
	Passed bool   `json:"passed"`
	Reason string `json:"reason,omitempty"`
}

// RuleTestCandidate 为 POST /api/v1/system/ruletest/pk 的单条候选入参。
type RuleTestCandidate struct {
	Title       string  `json:"title"`
	Subtitle    string  `json:"subtitle,omitempty"`
	SizeBytes   int64   `json:"size_bytes,omitempty"`
	Seeders     int     `json:"seeders,omitempty"`
	SiteName    string  `json:"site_name,omitempty"`
	FreePercent float64 `json:"free_percent,omitempty"`
}

// RuleTestResult 为 ruletest/pk 返回的单条决策摘要。
type RuleTestResult struct {
	Index        int    `json:"index"`
	Passed       bool   `json:"passed"`
	RejectReason string `json:"reject_reason,omitempty"`
	TierName     string `json:"tier_name,omitempty"`
	L3Score      int    `json:"l3_score,omitempty"`
}

// MediaMeta 持久化缓存的 TMDB/豆瓣生命周期元数据（避免重复请求 TMDB）。
type MediaMeta struct {
	Type              string   `json:"type"`
	TMDBID            int      `json:"tmdb_id,omitempty"`
	IMDBID            string   `json:"imdb_id,omitempty"`
	Title             string   `json:"title,omitempty"`
	OriginalTitle     string   `json:"original_title,omitempty"`
	OriginalLanguage  string   `json:"original_language,omitempty"`
	Aliases           []string `json:"aliases,omitempty"`
	Year              string   `json:"year,omitempty"`
	Status            string   `json:"status,omitempty"` // Returning Series / Ended / Canceled / Released
	ReleaseDate       string   `json:"release_date,omitempty"`
	FirstAirDate      string   `json:"first_air_date,omitempty"`
	LastAirDate       string   `json:"last_air_date,omitempty"`
	NextAirDate       string   `json:"next_air_date,omitempty"`
	SeasonLastAirDate string   `json:"season_last_air_date,omitempty"`
	SeasonAiredCount  int      `json:"season_aired_count,omitempty"`
	FetchedAt         int64    `json:"fetched_at"`
}

// EpisodeWatch 记录某个目标集（或电影 "movie"）在其他梯队站点的首次合规出现时间。
type EpisodeWatch struct {
	Key            string `json:"key"` // "movie" | "season" | "E05"
	Episode        int    `json:"episode,omitempty"`
	Tier2FirstSeen int64  `json:"tier2_first_seen,omitempty"`
	Tier2Site      string `json:"tier2_site,omitempty"`
	Tier2Title     string `json:"tier2_title,omitempty"`
	Tier3FirstSeen int64  `json:"tier3_first_seen,omitempty"`
	Tier3Site      string `json:"tier3_site,omitempty"`
	Tier3Title     string `json:"tier3_title,omitempty"`
	Tier2EnteredAt int64  `json:"tier2_entered_at,omitempty"`
}

// RuleWatch 记录某个缺失集（或电影）符合 MP 底层规则但不满足订阅严规的兜底资源出现线索。
type RuleWatch struct {
	Key             string `json:"key"` // "movie" | "season" | "E05"
	Episode         int    `json:"episode,omitempty"`
	Stage1FirstSeen int64  `json:"stage1_first_seen,omitempty"`
	Stage1Site      string `json:"stage1_site,omitempty"`
	Stage1Title     string `json:"stage1_title,omitempty"`
	Stage1EnteredAt int64  `json:"stage1_entered_at,omitempty"`
	Stage2FirstSeen int64  `json:"stage2_first_seen,omitempty"`
	Stage2Site      string `json:"stage2_site,omitempty"`
	Stage2Title     string `json:"stage2_title,omitempty"`
	BlockedRounds   int    `json:"blocked_rounds,omitempty"`
}

// RouteRecord 持久化单条订阅的路由状态与原始配置基线。
type RouteRecord struct {
	SubscribeID int64     `json:"subscribe_id"`
	Title       string    `json:"title"`
	Year        string    `json:"year,omitempty"`
	Type        string    `json:"type"`
	Season      int       `json:"season,omitempty"`
	Category    string    `json:"category,omitempty"`
	Mode        RouteMode `json:"mode"`
	ModeReason  string    `json:"mode_reason,omitempty"`

	// 首次纳管前保存的原始用户配置基线，用于无损恢复
	BaselineSaved    bool     `json:"baseline_saved"`
	OrigSites        []int64  `json:"orig_sites,omitempty"`
	OrigFilterGroups []string `json:"orig_filter_groups,omitempty"`

	// 实际已写入（非 Dry-Run）与拟议（Dry-Run 预览）的目标状态
	AppliedSites        []int64   `json:"applied_sites,omitempty"`
	AppliedFilterGroups []string  `json:"applied_filter_groups,omitempty"`
	AppliedTier         TierLevel `json:"applied_tier,omitempty"`
	PlannedTier         TierLevel `json:"planned_tier,omitempty"`
	PlannedSites        []int64   `json:"planned_sites,omitempty"`
	PlannedFilterGroups []string  `json:"planned_filter_groups,omitempty"`
	StatusNote          string    `json:"status_note,omitempty"`
	NextTransitionAt    int64     `json:"next_transition_at,omitempty"`
	ManualOverrideTier  TierLevel `json:"manual_override_tier,omitempty"`
	LastAuditedPlanSig  string    `json:"last_audited_plan_sig,omitempty"`

	// 追新单集/电影时钟与探测节流
	Watches         map[string]*EpisodeWatch `json:"watches,omitempty"`
	LastColdProbeAt int64                    `json:"last_cold_probe_at,omitempty"`

	// 老资源前置做种规则状态
	MinSeedersAppliedAt int64 `json:"min_seeders_applied_at,omitempty"`
	OldFallbackRelaxed  bool  `json:"old_fallback_relaxed,omitempty"`

	// 资源规则梯队降级基线与状态（独立标志位，无损兼容旧版 KV 记录）
	RuleBaselineSaved    bool                     `json:"rule_baseline_saved,omitempty"`
	OrigRules            SubRuleSnapshot          `json:"orig_rules,omitempty"`
	AppliedRuleStage     RuleTierLevel            `json:"applied_rule_stage,omitempty"`
	AppliedRules         SubRuleSnapshot          `json:"applied_rules,omitempty"`
	PlannedRuleStage     RuleTierLevel            `json:"planned_rule_stage,omitempty"`
	PlannedRules         SubRuleSnapshot          `json:"planned_rules,omitempty"`
	RuleStatusNote       string                   `json:"rule_status_note,omitempty"`
	RuleNextTransitionAt int64                    `json:"rule_next_transition_at,omitempty"`
	ManualOverrideRule   int                      `json:"manual_override_rule,omitempty"` // 0=自动, 1=强制严规, 2=强制Stage1, 3=强制MP底层
	LastAuditedRuleSig   string                   `json:"last_audited_rule_sig,omitempty"`
	RuleWatches          map[string]*RuleWatch    `json:"rule_watches,omitempty"`
	RuleDegradedKeys     map[string]RuleTierLevel `json:"rule_degraded_keys,omitempty"`
	RuleLastSeenDoneEps  []int                    `json:"rule_last_seen_done_eps,omitempty"`
	RuleDoneSeeded       bool                     `json:"rule_done_seeded,omitempty"`
	ConsecDegradedEps    int                      `json:"consec_degraded_eps,omitempty"`
	RuleLockedStage      RuleTierLevel            `json:"rule_locked_stage,omitempty"`

	Managed   bool  `json:"managed"`
	UpdatedAt int64 `json:"updated_at"`
}

// AuditEntry 记录最近路由变更与观察建议，展示在 UI 运行记录页签。
type AuditEntry struct {
	Time   string `json:"time"`
	Mode   string `json:"mode"` // 正式 | 观察
	SubID  int64  `json:"sub_id"`
	Title  string `json:"title"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

// TierResolution 保存当前解析后的站点三档分组结果。
type TierResolution struct {
	AllActive []SiteInfo
	ByID      map[int64]SiteInfo
	Tier1IDs  []int64
	Tier2IDs  []int64 // 仅 Tier 2 新增站点（不含 Tier 1）
	Tier3IDs  []int64 // 仅 Tier 3 剩余站点（不含 Tier 1/2）
	Tier2Set  []int64 // Tier 1 ∪ Tier 2
}

func (r *TierResolution) TierOfSite(siteID int64) TierLevel {
	for _, id := range r.Tier1IDs {
		if id == siteID {
			return Tier1
		}
	}
	for _, id := range r.Tier2IDs {
		if id == siteID {
			return Tier2
		}
	}
	if _, ok := r.ByID[siteID]; ok {
		return Tier3
	}
	return 0
}

func (r *TierResolution) TargetSitesForTier(t TierLevel) []int64 {
	switch t {
	case Tier1:
		return append([]int64(nil), r.Tier1IDs...)
	case Tier2:
		return append([]int64(nil), r.Tier2Set...)
	default:
		return []int64{} // 空切片表示 MP 全站
	}
}
