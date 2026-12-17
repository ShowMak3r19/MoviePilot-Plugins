package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	pluginID            = "SubscribeAssistantEnhanced"
	pluginName          = "订阅助手（增强版）"
	pluginVersion       = "0.8.1"
	defaultMPAPIURL     = "http://127.0.0.1:13000"
	defaultTMDBDomain   = "api.themoviedb.org"
	defaultTMDBAPIKey   = "db55323b8d3e4154498498a75642b381"
	pendingTagPrefix    = "[待定]"
	maxHistoryItems     = 200
	defaultWatchSec     = 10
	minWatchSec         = 5
	maxWatchSec         = 60
	defaultLockEpisodes = 99
)

const (
	DefaultTrackerResponse = "torrent not registered with this tracker\ntorrent banned"
	DefaultDeleteExclTags  = "H&R"
	DefaultVolatilityDays  = 3
)

const DefaultRecognitionGuardCustomConfig = `####### 配置说明 BEGIN #######
# 1. 本配置只控制识别增强的策略覆盖和关键词，不控制通知、二次识别触发或缓存大小。
# 2. 未配置或保持注释的项目均继承 recognition_guard_mode 当前模板。
# 3. actions 的值可选：inherit / observe / soft_block / block：
#    - inherit：继承当前 recognition_guard_mode 模板，不单独覆盖。
#    - observe：只记录审计和可选通知，不移除候选，下载选择不受影响。
#    - soft_block：先从候选池移除；如果整轮候选被清空，且 empty_pool 策略允许，该候选可降级为 observe 恢复。
#    - block：从候选池移除，集合级保护也不得恢复；用于用户明确不想下载的风险。
# 4. allow 只能抵消非 hard veto 风险；不能覆盖显式 ID 错配、明确类型/形态互串、目标范围完全不覆盖等 hard veto。
# 5. block 是普通黑名单风险，动作由 mode 或 actions.user_block 决定；hard_block 才是一律强拦截。
# 6. 正则使用 Go RE2 语法；非法正则会跳过对应条目并记录配置告警，不影响其他规则。
# 7. keywords 下的内置证据词分组如果取消注释配置，表示替换该分组；未配置的分组继续使用内置默认。
####### 配置说明 END #######

actions:
  # 候选缺少年份。多站点用户可改为 block，少站点用户建议 inherit 或 observe。
  # missing_year: block

  # 候选全集范围明显大于目标窗口，例如目标缺 E08-E19，候选是全 60 集。
  # target_range_oversized: block

  # 命中 keywords.block 时的动作。
  # user_block: soft_block

  # 二次识别结果与订阅目标不一致。
  # secondary_identity_conflict: block

empty_pool:
  # 整轮候选被识别增强清空时的恢复策略：recover_soft_block / never_recover。
  # policy: recover_soft_block

  # 即使动作是 soft_block，也不允许因整轮候选清空而恢复的原因码。
  # non_recoverable_codes:
  #   - target_range_oversized
  #   - missing_year

keywords:
  # 白名单：只抵消非 hard veto 风险。
  # allow:
  #   - 官方合集

  # 普通黑名单：动作由 mode 或 actions.user_block 决定。
  # block:
  #   - 低可信风险词

  # 强黑名单：所有启用模式下 hard veto；audit 只记录 would block。
  # hard_block:
  #   - 强制错误词

  # 以下是内置证据词分组；如需覆盖某一组，取消注释并完整写出该组。
  # live_action:
  #   - 真人版
  #   - 电视剧版
  #   - 实拍版
  #   - 真人剧
  # animation:
  #   - 动画
  #   - 动漫
  #   - 国漫
  #   - 番剧
  # movie:
  #   - 电影版
  #   - 剧场版
  #   - 劇場版
  #   - '\bMovie\b'
  # tv:
  #   - '\bS\d{1,3}(?:E\d{1,4})?\b'
  #   - '第\s*\d+\s*[集季]'
  #   - '全\s*\d+\s*集'
`

var retiredConfigKeys = []string{
	"recognition_guard_enabled",
	"recognition_guard_active",
	"recognition_guard_keyword_config",
	"recognition_guard_target_mode",
	"recognition_guard_missing_year_policy",
	"open_tracker_dialog",
	"progress_diagnostic_mode",
	"progress_diagnostic_stalled_rounds",
	"progress_diagnostic_cooldown_hours",
}

// Config mirrors all 67 upstream SubscribeAssistantEnhanced v0.8.0 config keys
// plus MP-Go runtime adaptation fields.
type Config struct {
	// ---- 全局运行 ----
	Enabled                      bool   `json:"enabled"`
	Notify                       bool   `json:"notify"`
	OnlyOnce                     bool   `json:"onlyonce"`
	ResetTask                    bool   `json:"reset_task"`
	AutoCheckIntervalMinutes     int    `json:"auto_check_interval_minutes"`
	DownloadCheckIntervalMinutes int    `json:"download_check_interval_minutes"`
	MetaCheckIntervalHours       int    `json:"meta_check_interval_hours"`
	BestVersionCron              string `json:"best_version_cron"`

	// ---- 订阅清理 ----
	DownloadMonitorEnabled           bool     `json:"download_monitor_enabled"`
	ManualDeleteListen               bool     `json:"manual_delete_listen"`
	TrackerResponseListen            bool     `json:"tracker_response_listen"`
	AutoSearchWhenDelete             bool     `json:"auto_search_when_delete"`
	SkipDeletion                     bool     `json:"skip_deletion"`
	DownloadTimeoutMinutes           int      `json:"download_timeout_minutes"`
	DownloadProgressThreshold        int      `json:"download_progress_threshold"`
	DownloadQueueGraceMultiplier     int      `json:"download_queue_grace_multiplier"`
	DownloadRetryLimit               int      `json:"download_retry_limit"`
	DeleteExcludeTags                string   `json:"delete_exclude_tags"`
	DefaultTrackerResponse           string   `json:"default_tracker_response"`
	DeleteRecordRetentionHours       int      `json:"delete_record_retention_hours"`
	SubscriptionCleanupHistoryType   string   `json:"subscription_cleanup_history_type"`
	SubscriptionCleanupHistoryScenes []string `json:"subscription_cleanup_history_scenes"`

	// ---- 识别增强 ----
	RecognitionGuardMode            string `json:"recognition_guard_mode"`
	RecognitionGuardNotify          string `json:"recognition_guard_notify"`
	RecognitionGuardNotifyInterval  int    `json:"recognition_guard_notify_interval"`
	RecognitionGuardTMDBRecheckMode string `json:"recognition_guard_tmdb_recheck_mode"`
	RecognitionGuardCacheMaxsize    int    `json:"recognition_guard_cache_maxsize"`
	RecognitionGuardCustomConfig    string `json:"recognition_guard_custom_config"`

	// ---- 订阅待定 ----
	PendingEnhancedEnabled bool `json:"pending_enhanced_enabled"`
	PendingDownloadEnabled bool `json:"pending_download_enabled"`
	AutoTVPendingDays      int  `json:"auto_tv_pending_days"`
	AutoTVPendingEpisodes  int  `json:"auto_tv_pending_episodes"`
	PendingUseVolatility   bool `json:"pending_use_volatility"`

	// ---- 订阅暂停 ----
	PauseEnhancedEnabled bool     `json:"pause_enhanced_enabled"`
	AutoPauseUsers       string   `json:"auto_pause_users"`
	AiringPauseDays      int      `json:"airing_pause_days"`
	AiringPauseDelayDays int      `json:"airing_pause_delay_days"`
	MovieAirPauseDays    int      `json:"movie_air_pause_days"`
	TVAirPauseDays       int      `json:"tv_air_pause_days"`
	MovieNoDownloadDays  int      `json:"movie_no_download_days"`
	TVNoDownloadDays     int      `json:"tv_no_download_days"`
	NoDownloadActions    []string `json:"no_download_actions"`

	// ---- 订阅补全 ----
	SiteTotalProbeEnabled    bool     `json:"site_total_probe_enabled"`
	PausedProbeReasons       []string `json:"paused_probe_reasons"`
	PausedProbeMinPauseDays  int      `json:"paused_probe_min_pause_days"`
	PausedProbeIntervalHours int      `json:"paused_probe_interval_hours"`

	// ---- 订阅洗版 ----
	BestVersionType                 string `json:"best_version_type"`
	BestVersionMovieRemainingDays   int    `json:"best_version_movie_remaining_days"`
	BestVersionTVRemainingDays      int    `json:"best_version_tv_remaining_days"`
	BestVersionEpisodeRemainingDays int    `json:"best_version_episode_remaining_days"`
	BestVersionEpisodeToFull        bool   `json:"best_version_episode_to_full"`
	BestVersionBackfillEnabled      bool   `json:"best_version_backfill_enabled"`
	BackfillBestVersionNow          bool   `json:"backfill_best_version_now"`

	// ---- 完结信号与验证 ----
	CompletionGuardMode          string  `json:"completion_guard_mode"`
	SiteCompletionEvidenceEnable bool    `json:"site_completion_evidence_enabled"`
	VolatilityEnabled            bool    `json:"volatility_enabled"`
	VolatilityWindowDays         int     `json:"volatility_window_days"`
	CadenceEnabled               bool    `json:"cadence_enabled"`
	CadenceMultiplier            float64 `json:"cadence_multiplier"`
	CadenceMinWindowDays         int     `json:"cadence_min_window_days"`
	CadenceMinEpisodes           int     `json:"cadence_min_episodes"`
	SeasonCooldownDays           int     `json:"season_cooldown_days"`
	VerifyEnabled                bool    `json:"verify_enabled"`
	VerifyIntervalHours          int     `json:"verify_interval_hours"`
	VerifyRetentionDays          int     `json:"verify_retention_days"`
	TimeoutReleaseDays           int     `json:"timeout_release_days"`
	TimeoutCadenceAcceleration   bool    `json:"timeout_cadence_acceleration"`

	// ---- MP-Go 适配运行参数 ----
	// MP-Go 核心会跳过 DB state="P" 的订阅，因此采用「保活 R/N + 锁高 total_episode + 备注 [待定]」映射待定语义。
	PendingLockEpisodes int    `json:"pending_lock_episodes"`
	MarkUserNote        bool   `json:"mark_user_note"`
	NewSubWatchInterval int    `json:"new_sub_watch_interval"`
	MPAPIURL            string `json:"mp_api_url"`
	MPAPIToken          string `json:"mp_api_token"`
	TMDBAPIDomain       string `json:"tmdb_api_domain"`
	TMDBAPIKey          string `json:"tmdb_api_key"`

	// Runtime-only validation warning codes (not persisted)
	RecognitionConfigWarnings []string `json:"-"`
}

// DefaultConfig returns defaults aligned 1:1 with upstream PluginConfig.defaults().
func DefaultConfig() Config {
	return Config{
		Enabled:                          false,
		Notify:                           true,
		OnlyOnce:                         false,
		ResetTask:                        false,
		AutoCheckIntervalMinutes:         30,
		DownloadCheckIntervalMinutes:     10,
		MetaCheckIntervalHours:           3,
		BestVersionCron:                  "0 15 * * *",
		DownloadMonitorEnabled:           true,
		ManualDeleteListen:               true,
		TrackerResponseListen:            true,
		AutoSearchWhenDelete:             true,
		SkipDeletion:                     true,
		DownloadTimeoutMinutes:           120,
		DownloadProgressThreshold:        10,
		DownloadQueueGraceMultiplier:     2,
		DownloadRetryLimit:               3,
		DeleteExcludeTags:                DefaultDeleteExclTags,
		DefaultTrackerResponse:           DefaultTrackerResponse,
		DeleteRecordRetentionHours:       24,
		SubscriptionCleanupHistoryType:   "no",
		SubscriptionCleanupHistoryScenes: []string{},
		RecognitionGuardMode:             "off",
		RecognitionGuardNotify:           "off",
		RecognitionGuardNotifyInterval:   3600,
		RecognitionGuardTMDBRecheckMode:  "balanced_strict",
		RecognitionGuardCacheMaxsize:     100000,
		RecognitionGuardCustomConfig:     DefaultRecognitionGuardCustomConfig,
		PendingEnhancedEnabled:           true,
		PendingDownloadEnabled:           true,
		AutoTVPendingDays:                0,
		AutoTVPendingEpisodes:            1,
		PendingUseVolatility:             false,
		PauseEnhancedEnabled:             false,
		AutoPauseUsers:                   "",
		AiringPauseDays:                  30,
		AiringPauseDelayDays:             0,
		MovieAirPauseDays:                7,
		TVAirPauseDays:                   14,
		MovieNoDownloadDays:              365,
		TVNoDownloadDays:                 180,
		NoDownloadActions:                []string{},
		SiteTotalProbeEnabled:            false,
		PausedProbeReasons:               []string{"no_download"},
		PausedProbeMinPauseDays:          14,
		PausedProbeIntervalHours:         72,
		BestVersionType:                  "no",
		BestVersionMovieRemainingDays:    0,
		BestVersionTVRemainingDays:       0,
		BestVersionEpisodeRemainingDays:  0,
		BestVersionEpisodeToFull:         false,
		BestVersionBackfillEnabled:       false,
		BackfillBestVersionNow:           false,
		CompletionGuardMode:              "balanced",
		SiteCompletionEvidenceEnable:     true,
		VolatilityEnabled:                true,
		VolatilityWindowDays:             DefaultVolatilityDays,
		CadenceEnabled:                   true,
		CadenceMultiplier:                2.5,
		CadenceMinWindowDays:             7,
		CadenceMinEpisodes:               3,
		SeasonCooldownDays:               14,
		VerifyEnabled:                    false,
		VerifyIntervalHours:              12,
		VerifyRetentionDays:              180,
		TimeoutReleaseDays:               7,
		TimeoutCadenceAcceleration:       true,
		PendingLockEpisodes:              defaultLockEpisodes,
		MarkUserNote:                     true,
		NewSubWatchInterval:              defaultWatchSec,
		MPAPIURL:                         defaultMPAPIURL,
	}
}

func (c Config) ExcludedTagList() []string {
	raw := strings.TrimSpace(c.DeleteExcludeTags)
	if raw == "" {
		raw = DefaultDeleteExclTags
	}
	// Preserve tags like "H&R" intact; split on commas and Chinese commas / newlines.
	replacer := strings.NewReplacer("，", ",", "\r\n", ",", "\n", ",", ";", ",")
	parts := strings.Split(replacer.Replace(raw), ",")
	out := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func (c Config) TrackerKeywordList() []string {
	if !c.TrackerResponseListen {
		return nil
	}
	raw := c.DefaultTrackerResponse
	if strings.TrimSpace(raw) == "" {
		raw = DefaultTrackerResponse
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c Config) AutoPauseUserSet() map[string]struct{} {
	out := map[string]struct{}{}
	for _, p := range strings.Split(strings.ReplaceAll(c.AutoPauseUsers, "，", ","), ",") {
		if s := strings.TrimSpace(p); s != "" {
			out[s] = struct{}{}
		}
	}
	return out
}

func (c Config) PausedProbeIntervalHoursSafe() int {
	if c.PausedProbeIntervalHours < 24 {
		return 24
	}
	return c.PausedProbeIntervalHours
}

func (c Config) DownloadRetryLimitSafe() int {
	if c.DownloadRetryLimit < 1 {
		return 1
	}
	return c.DownloadRetryLimit
}

func (c Config) VolatilityWindowSeconds() float64 {
	d := c.VolatilityWindowDays
	if d <= 0 {
		d = DefaultVolatilityDays
	}
	return float64(d) * 86400
}

func (c Config) ToMap() map[string]any {
	return map[string]any{
		"enabled":                             c.Enabled,
		"notify":                              c.Notify,
		"onlyonce":                            c.OnlyOnce,
		"reset_task":                          c.ResetTask,
		"auto_check_interval_minutes":         strconv.Itoa(c.AutoCheckIntervalMinutes),
		"download_check_interval_minutes":     strconv.Itoa(c.DownloadCheckIntervalMinutes),
		"meta_check_interval_hours":           strconv.Itoa(c.MetaCheckIntervalHours),
		"best_version_cron":                   c.BestVersionCron,
		"download_monitor_enabled":            c.DownloadMonitorEnabled,
		"manual_delete_listen":                c.ManualDeleteListen,
		"tracker_response_listen":             c.TrackerResponseListen,
		"auto_search_when_delete":             c.AutoSearchWhenDelete,
		"skip_deletion":                       c.SkipDeletion,
		"download_timeout_minutes":            c.DownloadTimeoutMinutes,
		"download_progress_threshold":         c.DownloadProgressThreshold,
		"download_queue_grace_multiplier":     c.DownloadQueueGraceMultiplier,
		"download_retry_limit":                c.DownloadRetryLimit,
		"delete_exclude_tags":                 c.DeleteExcludeTags,
		"default_tracker_response":            c.DefaultTrackerResponse,
		"delete_record_retention_hours":       c.DeleteRecordRetentionHours,
		"subscription_cleanup_history_type":   c.SubscriptionCleanupHistoryType,
		"subscription_cleanup_history_scenes": nonNilStrSlice(c.SubscriptionCleanupHistoryScenes),
		"recognition_guard_mode":              c.RecognitionGuardMode,
		"recognition_guard_notify":            c.RecognitionGuardNotify,
		"recognition_guard_notify_interval":   c.RecognitionGuardNotifyInterval,
		"recognition_guard_tmdb_recheck_mode": c.RecognitionGuardTMDBRecheckMode,
		"recognition_guard_cache_maxsize":     c.RecognitionGuardCacheMaxsize,
		"recognition_guard_custom_config":     c.RecognitionGuardCustomConfig,
		"pending_enhanced_enabled":            c.PendingEnhancedEnabled,
		"pending_download_enabled":            c.PendingDownloadEnabled,
		"auto_tv_pending_days":                c.AutoTVPendingDays,
		"auto_tv_pending_episodes":            c.AutoTVPendingEpisodes,
		"pending_use_volatility":              c.PendingUseVolatility,
		"pause_enhanced_enabled":              c.PauseEnhancedEnabled,
		"auto_pause_users":                    c.AutoPauseUsers,
		"airing_pause_days":                   c.AiringPauseDays,
		"airing_pause_delay_days":             c.AiringPauseDelayDays,
		"movie_air_pause_days":                c.MovieAirPauseDays,
		"tv_air_pause_days":                   c.TVAirPauseDays,
		"movie_no_download_days":              c.MovieNoDownloadDays,
		"tv_no_download_days":                 c.TVNoDownloadDays,
		"no_download_actions":                 nonNilStrSlice(c.NoDownloadActions),
		"site_total_probe_enabled":            c.SiteTotalProbeEnabled,
		"paused_probe_reasons":                nonNilStrSlice(c.PausedProbeReasons),
		"paused_probe_min_pause_days":         c.PausedProbeMinPauseDays,
		"paused_probe_interval_hours":         strconv.Itoa(c.PausedProbeIntervalHours),
		"best_version_type":                   c.BestVersionType,
		"best_version_movie_remaining_days":   c.BestVersionMovieRemainingDays,
		"best_version_tv_remaining_days":      c.BestVersionTVRemainingDays,
		"best_version_episode_remaining_days": c.BestVersionEpisodeRemainingDays,
		"best_version_episode_to_full":        c.BestVersionEpisodeToFull,
		"best_version_backfill_enabled":       c.BestVersionBackfillEnabled,
		"backfill_best_version_now":           c.BackfillBestVersionNow,
		"completion_guard_mode":               c.CompletionGuardMode,
		"site_completion_evidence_enabled":    c.SiteCompletionEvidenceEnable,
		"volatility_enabled":                  c.VolatilityEnabled,
		"volatility_window_days":              c.VolatilityWindowDays,
		"cadence_enabled":                     c.CadenceEnabled,
		"cadence_multiplier":                  c.CadenceMultiplier,
		"cadence_min_window_days":             c.CadenceMinWindowDays,
		"cadence_min_episodes":                c.CadenceMinEpisodes,
		"season_cooldown_days":                c.SeasonCooldownDays,
		"verify_enabled":                      c.VerifyEnabled,
		"verify_interval_hours":               c.VerifyIntervalHours,
		"verify_retention_days":               c.VerifyRetentionDays,
		"timeout_release_days":                c.TimeoutReleaseDays,
		"timeout_cadence_acceleration":        c.TimeoutCadenceAcceleration,
		"pending_lock_episodes":               c.PendingLockEpisodes,
		"mark_user_note":                      c.MarkUserNote,
		"new_sub_watch_interval":              c.NewSubWatchInterval,
		"mp_api_url":                          c.MPAPIURL,
		"mp_api_token":                        c.MPAPIToken,
		"tmdb_api_domain":                     c.TMDBAPIDomain,
		"tmdb_api_key":                        c.TMDBAPIKey,
	}
}

func nonNilStrSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func parseFlexBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "on", "yes", "1", "guard":
			return true
		case "false", "off", "no", "0", "":
			return false
		default:
			return def
		}
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	default:
		return webui.AsBool(m, key, def)
	}
}

func parseFlexInt(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return def
		}
		return int(x)
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return def
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int(f)
		}
		return def
	default:
		return def
	}
}

func parseFlexFloat(m map[string]any, key string, def float64) float64 {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return def
		}
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return def
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
		return def
	default:
		return def
	}
}

func parseFlexList(m map[string]any, key string, def []string) []string {
	if m == nil {
		return append([]string(nil), def...)
	}
	v, ok := m[key]
	if !ok || v == nil {
		return append([]string(nil), def...)
	}
	switch x := v.(type) {
	case []string:
		out := make([]string, 0, len(x))
		for _, s := range x {
			if st := strings.TrimSpace(s); st != "" {
				out = append(out, st)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if st := strings.TrimSpace(fmt.Sprint(item)); st != "" && st != "<nil>" {
				out = append(out, st)
			}
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return []string{}
		}
		parts := strings.Split(strings.ReplaceAll(x, "，", ","), ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if st := strings.TrimSpace(p); st != "" {
				out = append(out, st)
			}
		}
		return out
	default:
		return append([]string(nil), def...)
	}
}

func parseStrictMinInt(m map[string]any, key string, def, minVal int, warnCode string, warnings *[]string) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if _, isBool := v.(bool); isBool {
		*warnings = appendUnique(*warnings, warnCode)
		return def
	}
	var parsed int
	switch x := v.(type) {
	case int:
		parsed = x
	case int64:
		parsed = int(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
			*warnings = appendUnique(*warnings, warnCode)
			return def
		}
		parsed = int(x)
	case string:
		s := strings.TrimSpace(x)
		if s == "" || strings.ContainsAny(s, ".eE") {
			*warnings = appendUnique(*warnings, warnCode)
			return def
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			*warnings = appendUnique(*warnings, warnCode)
			return def
		}
		parsed = n
	default:
		*warnings = appendUnique(*warnings, warnCode)
		return def
	}
	if parsed < minVal {
		*warnings = appendUnique(*warnings, warnCode)
		return def
	}
	return parsed
}

func parseEnumWarn(m map[string]any, key, def string, allowed map[string]struct{}, warnCode string, warnings *[]string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
	if _, ok := allowed[s]; ok {
		return s
	}
	*warnings = appendUnique(*warnings, warnCode)
	return def
}

// ParseConfig applies raw map onto base config and returns normalized config + whether persisted cleanup is needed.
func ParseConfig(base Config, raw map[string]any) (Config, bool) {
	if raw == nil {
		return base, false
	}
	changed := false
	for _, retired := range retiredConfigKeys {
		if _, exists := raw[retired]; exists {
			changed = true
		}
	}

	cfg := base
	cfg.RecognitionConfigWarnings = nil

	// Global
	cfg.Enabled = parseFlexBool(raw, "enabled", cfg.Enabled)
	cfg.Notify = parseFlexBool(raw, "notify", cfg.Notify)
	cfg.OnlyOnce = parseFlexBool(raw, "onlyonce", false)
	cfg.ResetTask = parseFlexBool(raw, "reset_task", false)
	cfg.AutoCheckIntervalMinutes = clampInt(parseFlexInt(raw, "auto_check_interval_minutes", cfg.AutoCheckIntervalMinutes), 5, 1440)
	cfg.DownloadCheckIntervalMinutes = clampInt(parseFlexInt(raw, "download_check_interval_minutes", cfg.DownloadCheckIntervalMinutes), 1, 720)
	cfg.MetaCheckIntervalHours = clampInt(parseFlexInt(raw, "meta_check_interval_hours", cfg.MetaCheckIntervalHours), 1, 24)
	if v, ok := raw["best_version_cron"]; ok && v != nil {
		cfg.BestVersionCron = strings.TrimSpace(fmt.Sprint(v))
	}

	// Cleanup & Download monitor
	cfg.DownloadMonitorEnabled = parseFlexBool(raw, "download_monitor_enabled", cfg.DownloadMonitorEnabled)
	cfg.ManualDeleteListen = parseFlexBool(raw, "manual_delete_listen", cfg.ManualDeleteListen)
	cfg.TrackerResponseListen = parseFlexBool(raw, "tracker_response_listen", cfg.TrackerResponseListen)
	cfg.AutoSearchWhenDelete = parseFlexBool(raw, "auto_search_when_delete", cfg.AutoSearchWhenDelete)
	cfg.SkipDeletion = parseFlexBool(raw, "skip_deletion", cfg.SkipDeletion)
	cfg.DownloadTimeoutMinutes = max(1, parseFlexInt(raw, "download_timeout_minutes", cfg.DownloadTimeoutMinutes))
	cfg.DownloadProgressThreshold = clampInt(parseFlexInt(raw, "download_progress_threshold", cfg.DownloadProgressThreshold), 0, 100)
	cfg.DownloadQueueGraceMultiplier = max(0, parseFlexInt(raw, "download_queue_grace_multiplier", cfg.DownloadQueueGraceMultiplier))
	cfg.DownloadRetryLimit = max(1, parseFlexInt(raw, "download_retry_limit", cfg.DownloadRetryLimit))

	if v, ok := raw["delete_exclude_tags"]; ok {
		s := strings.TrimSpace(fmt.Sprint(v))
		if v == nil || s == "" || s == "<nil>" {
			cfg.DeleteExcludeTags = DefaultDeleteExclTags
			changed = true
		} else {
			cfg.DeleteExcludeTags = s
		}
	}
	if v, ok := raw["default_tracker_response"]; ok {
		s := fmt.Sprint(v)
		if v == nil || strings.TrimSpace(s) == "" || s == "<nil>" {
			cfg.DefaultTrackerResponse = DefaultTrackerResponse
			changed = true
		} else {
			cfg.DefaultTrackerResponse = s
		}
	}
	cfg.DeleteRecordRetentionHours = max(1, parseFlexInt(raw, "delete_record_retention_hours", cfg.DeleteRecordRetentionHours))

	if v, ok := raw["subscription_cleanup_history_type"]; ok && v != nil {
		s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
		switch s {
		case "no", "all", "movie", "tv":
			cfg.SubscriptionCleanupHistoryType = s
		default:
			cfg.SubscriptionCleanupHistoryType = "no"
		}
	}
	if _, ok := raw["subscription_cleanup_history_scenes"]; ok {
		rawScenes := parseFlexList(raw, "subscription_cleanup_history_scenes", nil)
		allowed := map[string]struct{}{"normal": {}, "best_version": {}, "best_version_episode": {}}
		filtered := make([]string, 0, len(rawScenes))
		for _, sc := range rawScenes {
			if _, ok := allowed[sc]; ok {
				filtered = appendUnique(filtered, sc)
			}
		}
		cfg.SubscriptionCleanupHistoryScenes = filtered
	}

	// Recognition guard
	for _, rk := range []string{
		"recognition_guard_mode", "recognition_guard_notify", "recognition_guard_notify_interval",
		"recognition_guard_tmdb_recheck_mode", "recognition_guard_cache_maxsize", "recognition_guard_custom_config",
	} {
		if _, exists := raw[rk]; !exists {
			changed = true
		}
	}
	cfg.RecognitionGuardMode = parseEnumWarn(raw, "recognition_guard_mode", "off",
		map[string]struct{}{"off": {}, "audit": {}, "loose": {}, "balanced": {}, "strict": {}},
		"invalid_mode", &cfg.RecognitionConfigWarnings)
	cfg.RecognitionGuardNotify = parseEnumWarn(raw, "recognition_guard_notify", "off",
		map[string]struct{}{"off": {}, "summary": {}, "detail": {}, "all": {}},
		"invalid_recognition_notify", &cfg.RecognitionConfigWarnings)
	cfg.RecognitionGuardNotifyInterval = parseStrictMinInt(raw, "recognition_guard_notify_interval", 3600, 60,
		"invalid_notify_interval", &cfg.RecognitionConfigWarnings)
	cfg.RecognitionGuardTMDBRecheckMode = parseEnumWarn(raw, "recognition_guard_tmdb_recheck_mode", "balanced_strict",
		map[string]struct{}{"off": {}, "all": {}, "strict": {}, "balanced_strict": {}},
		"invalid_tmdb_recheck_mode", &cfg.RecognitionConfigWarnings)
	cfg.RecognitionGuardCacheMaxsize = parseStrictMinInt(raw, "recognition_guard_cache_maxsize", 100000, 100,
		"invalid_cache_maxsize", &cfg.RecognitionConfigWarnings)
	if v, ok := raw["recognition_guard_custom_config"]; ok {
		if v == nil {
			cfg.RecognitionGuardCustomConfig = ""
		} else {
			cfg.RecognitionGuardCustomConfig = fmt.Sprint(v)
		}
	}

	// Pending
	cfg.PendingEnhancedEnabled = parseFlexBool(raw, "pending_enhanced_enabled", cfg.PendingEnhancedEnabled)
	cfg.PendingDownloadEnabled = parseFlexBool(raw, "pending_download_enabled", cfg.PendingDownloadEnabled)
	cfg.AutoTVPendingDays = max(0, parseFlexInt(raw, "auto_tv_pending_days", cfg.AutoTVPendingDays))
	cfg.AutoTVPendingEpisodes = max(0, parseFlexInt(raw, "auto_tv_pending_episodes", cfg.AutoTVPendingEpisodes))
	cfg.PendingUseVolatility = parseFlexBool(raw, "pending_use_volatility", cfg.PendingUseVolatility)

	// Pause
	cfg.PauseEnhancedEnabled = parseFlexBool(raw, "pause_enhanced_enabled", cfg.PauseEnhancedEnabled)
	if v, ok := raw["auto_pause_users"]; ok {
		if v == nil {
			cfg.AutoPauseUsers = ""
		} else {
			cfg.AutoPauseUsers = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	cfg.AiringPauseDays = max(0, parseFlexInt(raw, "airing_pause_days", cfg.AiringPauseDays))
	cfg.AiringPauseDelayDays = max(0, parseFlexInt(raw, "airing_pause_delay_days", cfg.AiringPauseDelayDays))
	cfg.MovieAirPauseDays = max(0, parseFlexInt(raw, "movie_air_pause_days", cfg.MovieAirPauseDays))
	cfg.TVAirPauseDays = max(0, parseFlexInt(raw, "tv_air_pause_days", cfg.TVAirPauseDays))
	cfg.MovieNoDownloadDays = max(0, parseFlexInt(raw, "movie_no_download_days", cfg.MovieNoDownloadDays))
	cfg.TVNoDownloadDays = max(0, parseFlexInt(raw, "tv_no_download_days", cfg.TVNoDownloadDays))
	if _, ok := raw["no_download_actions"]; ok {
		cfg.NoDownloadActions = parseFlexList(raw, "no_download_actions", nil)
	}

	// Completion / Probe
	cfg.SiteTotalProbeEnabled = parseFlexBool(raw, "site_total_probe_enabled", cfg.SiteTotalProbeEnabled)
	if _, ok := raw["paused_probe_reasons"]; ok {
		cfg.PausedProbeReasons = parseFlexList(raw, "paused_probe_reasons", []string{"no_download"})
	}
	cfg.PausedProbeMinPauseDays = max(0, parseFlexInt(raw, "paused_probe_min_pause_days", cfg.PausedProbeMinPauseDays))
	cfg.PausedProbeIntervalHours = max(24, parseFlexInt(raw, "paused_probe_interval_hours", cfg.PausedProbeIntervalHours))

	// Best Version
	if v, ok := raw["best_version_type"]; ok && v != nil {
		s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
		switch s {
		case "no", "all", "movie", "tv", "tv_episode":
			cfg.BestVersionType = s
		default:
			cfg.BestVersionType = "no"
		}
	}
	cfg.BestVersionMovieRemainingDays = max(0, parseFlexInt(raw, "best_version_movie_remaining_days", cfg.BestVersionMovieRemainingDays))
	cfg.BestVersionTVRemainingDays = max(0, parseFlexInt(raw, "best_version_tv_remaining_days", cfg.BestVersionTVRemainingDays))
	cfg.BestVersionEpisodeRemainingDays = max(0, parseFlexInt(raw, "best_version_episode_remaining_days", cfg.BestVersionEpisodeRemainingDays))
	cfg.BestVersionEpisodeToFull = parseFlexBool(raw, "best_version_episode_to_full", cfg.BestVersionEpisodeToFull)
	cfg.BestVersionBackfillEnabled = parseFlexBool(raw, "best_version_backfill_enabled", cfg.BestVersionBackfillEnabled)
	cfg.BackfillBestVersionNow = parseFlexBool(raw, "backfill_best_version_now", false)

	// Guard & Verification
	if v, ok := raw["completion_guard_mode"]; ok && v != nil {
		s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
		switch s {
		case "off", "strict", "balanced", "loose":
			cfg.CompletionGuardMode = s
		default:
			cfg.CompletionGuardMode = "balanced"
		}
	}
	cfg.SiteCompletionEvidenceEnable = parseFlexBool(raw, "site_completion_evidence_enabled", cfg.SiteCompletionEvidenceEnable)
	cfg.VolatilityEnabled = parseFlexBool(raw, "volatility_enabled", cfg.VolatilityEnabled)
	cfg.VolatilityWindowDays = max(1, parseFlexInt(raw, "volatility_window_days", cfg.VolatilityWindowDays))
	cfg.CadenceEnabled = parseFlexBool(raw, "cadence_enabled", cfg.CadenceEnabled)
	cfg.CadenceMultiplier = parseFlexFloat(raw, "cadence_multiplier", cfg.CadenceMultiplier)
	if cfg.CadenceMultiplier <= 0 {
		cfg.CadenceMultiplier = 2.5
	}
	cfg.CadenceMinWindowDays = max(1, parseFlexInt(raw, "cadence_min_window_days", cfg.CadenceMinWindowDays))
	cfg.CadenceMinEpisodes = max(2, parseFlexInt(raw, "cadence_min_episodes", cfg.CadenceMinEpisodes))
	cfg.SeasonCooldownDays = max(0, parseFlexInt(raw, "season_cooldown_days", cfg.SeasonCooldownDays))
	cfg.VerifyEnabled = parseFlexBool(raw, "verify_enabled", cfg.VerifyEnabled)
	cfg.VerifyIntervalHours = max(1, parseFlexInt(raw, "verify_interval_hours", cfg.VerifyIntervalHours))
	cfg.VerifyRetentionDays = max(1, parseFlexInt(raw, "verify_retention_days", cfg.VerifyRetentionDays))
	cfg.TimeoutReleaseDays = max(1, parseFlexInt(raw, "timeout_release_days", cfg.TimeoutReleaseDays))
	cfg.TimeoutCadenceAcceleration = parseFlexBool(raw, "timeout_cadence_acceleration", cfg.TimeoutCadenceAcceleration)

	// MP-Go runtime adaptation fields
	cfg.PendingLockEpisodes = max(0, parseFlexInt(raw, "pending_lock_episodes", cfg.PendingLockEpisodes))
	cfg.MarkUserNote = parseFlexBool(raw, "mark_user_note", cfg.MarkUserNote)
	watchSec := parseFlexInt(raw, "new_sub_watch_interval", cfg.NewSubWatchInterval)
	if watchSec < 0 {
		watchSec = 0
	} else if watchSec > 0 && watchSec < minWatchSec {
		watchSec = minWatchSec
	} else if watchSec > maxWatchSec {
		watchSec = maxWatchSec
	}
	cfg.NewSubWatchInterval = watchSec

	if v, ok := raw["mp_api_url"]; ok && v != nil {
		if u := strings.TrimRight(strings.TrimSpace(fmt.Sprint(v)), "/"); u != "" && u != "<nil>" {
			cfg.MPAPIURL = u
		}
	}
	if cfg.MPAPIURL == "" {
		cfg.MPAPIURL = defaultMPAPIURL
	}
	if v, ok := raw["mp_api_token"]; ok {
		if v == nil {
			cfg.MPAPIToken = ""
		} else {
			cfg.MPAPIToken = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	if v, ok := raw["tmdb_api_domain"]; ok {
		if v == nil {
			cfg.TMDBAPIDomain = ""
		} else {
			cfg.TMDBAPIDomain = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	if v, ok := raw["tmdb_api_key"]; ok {
		if v == nil {
			cfg.TMDBAPIKey = ""
		} else {
			cfg.TMDBAPIKey = strings.TrimSpace(fmt.Sprint(v))
		}
	}

	return cfg, changed
}

// BuildCronJobs returns the active dynamic CronJobSpec list according to upstream get_service() rules.
func (c Config) BuildCronJobs() []pluginsdk.CronJobSpec {
	if !c.Enabled {
		return nil
	}
	jobs := make([]pluginsdk.CronJobSpec, 0, 5)
	jobs = append(jobs, pluginsdk.CronJobSpec{
		ID:          "SubscribeAssistantEnhanced_meta_check",
		Name:        "元数据检查",
		Expr:        hoursToCron(c.MetaCheckIntervalHours, 3),
		Action:      "/meta-check",
		Description: "定时复核订阅元数据、剧集待定与自动暂停状态",
	})
	if c.PendingDownloadEnabled || c.DownloadMonitorEnabled {
		jobs = append(jobs, pluginsdk.CronJobSpec{
			ID:          "SubscribeAssistantEnhanced_download",
			Name:        "下载任务检查",
			Expr:        minutesToCron(c.DownloadCheckIntervalMinutes, 10),
			Action:      "/download-check",
			Description: "定时检查下载进度、超时、Tracker 关键字、手动删种与下载待定状态",
		})
	}
	if c.BestVersionType != "no" && strings.TrimSpace(c.BestVersionCron) != "" {
		jobs = append(jobs, pluginsdk.CronJobSpec{
			ID:          "SubscribeAssistantEnhanced_best_version",
			Name:        "洗版订阅检查",
			Expr:        strings.TrimSpace(c.BestVersionCron),
			Action:      "/best-version-check",
			Description: "定时巡检洗版时限与分集转全集转换",
		})
	}
	if c.VerifyEnabled {
		jobs = append(jobs, pluginsdk.CronJobSpec{
			ID:          "SubscribeAssistantEnhanced_verify",
			Name:        "自动纠错",
			Expr:        hoursToCron(c.VerifyIntervalHours, 12),
			Action:      "/verify-check",
			Description: "定时复核完成快照，发现新增集数自动重建订阅",
		})
	}
	jobs = append(jobs, pluginsdk.CronJobSpec{
		ID:          "SubscribeAssistantEnhanced_common_check",
		Name:        "通用巡检",
		Expr:        minutesToCron(c.AutoCheckIntervalMinutes, 30),
		Action:      "/common-check",
		Description: "待定释放、状态一致性对账、无下载处理、暂停补搜、站点证据采样与过期清理",
	})
	return jobs
}

func minutesToCron(mins, fallback int) string {
	if mins <= 0 {
		mins = fallback
	}
	if mins < 60 {
		return fmt.Sprintf("*/%d * * * *", mins)
	}
	hours := mins / 60
	if hours <= 1 {
		return "0 * * * *"
	}
	if hours >= 24 {
		return "0 4 * * *"
	}
	return fmt.Sprintf("0 */%d * * *", hours)
}

func hoursToCron(hours, fallback int) string {
	if hours <= 0 {
		hours = fallback
	}
	if hours <= 1 {
		return "0 * * * *"
	}
	if hours >= 24 {
		return "0 4 * * *"
	}
	return fmt.Sprintf("0 */%d * * *", hours)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}
