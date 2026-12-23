package main

import (
	"fmt"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

// Config 定义智能梯队选站插件的持久化配置项。
type Config struct {
	Enabled         bool `json:"enabled"`
	DryRun          bool `json:"dry_run"`
	Notify          bool `json:"notify"`
	NotifyInDryRun  bool `json:"notify_in_dry_run"`

	Tier1Sites string `json:"tier1_sites"`
	Tier2Sites string `json:"tier2_sites"`

	Tier1WaitHours         float64 `json:"tier1_wait_hours"`
	Tier2WaitHours         float64 `json:"tier2_wait_hours"`
	StrictTwoStage         bool    `json:"strict_two_stage"`
	RespectOrigSitePool    bool    `json:"respect_orig_site_pool"`
	UseTorrentPubDate      bool    `json:"use_torrent_pubdate"`
	MinTier1GraceMinutes   int     `json:"min_tier1_grace_minutes"`
	MaxChasingTorrentDays  int     `json:"max_chasing_torrent_days"`

	OldTVDays              int    `json:"old_tv_days"`
	OldMovieDays           int    `json:"old_movie_days"`
	ManageBestVersion      bool   `json:"manage_best_version"`
	OldMinSeedersProfile   string `json:"old_min_seeders_profile"`
	OldEmptyRoundsFallback int    `json:"old_empty_rounds_fallback"`

	// 资源规则梯队降级配置（订阅填充严规 → 放宽附加严规 → MP 底层规则）
	RuleFallbackEnabled       bool    `json:"rule_fallback_enabled"`
	RuleFallbackDryRun        bool    `json:"rule_fallback_dry_run"`
	RuleRelaxFields           string  `json:"rule_relax_fields"`
	RuleTwoStage              bool    `json:"rule_two_stage"`
	RuleWaitHoursTV           float64 `json:"rule_wait_hours_tv"`
	RuleWaitHoursMovie        float64 `json:"rule_wait_hours_movie"`
	RuleOldWaitHours          float64 `json:"rule_old_wait_hours"`
	RuleOldMinBlockedRounds   int     `json:"rule_old_min_blocked_rounds"`
	RuleLockAfterConsecEps    int     `json:"rule_lock_after_consec_eps"`
	RuleSyncFullSites         bool    `json:"rule_sync_full_sites"`
	RuleUseDecisionTime       bool    `json:"rule_use_decision_time"`
	RuleMaxDegradesPerRun     int     `json:"rule_max_degrades_per_run"`
	RuleKeepIncludeCategories string  `json:"rule_keep_include_categories"`
	RuleExcludeCategories     string  `json:"rule_exclude_categories"`

	ScanIntervalMinutes    int  `json:"scan_interval_minutes"`
	UnhealthyFailThreshold int  `json:"unhealthy_fail_threshold"`
	NewSubWatchInterval    int  `json:"new_sub_watch_interval"`
	ColdProbeMaxPerRun     int  `json:"cold_probe_max_per_run"`
	ColdProbeCooldownHours int  `json:"cold_probe_cooldown_hours"`
	TriggerSearchOnUpgrade bool `json:"trigger_search_on_upgrade"`

	ExcludeSubIDs   string `json:"exclude_sub_ids"`
	ExcludeKeywords string `json:"exclude_keywords"`

	MPAPIURL      string `json:"mp_api_url"`
	MPAPIToken    string `json:"mp_api_token"`
	TMDBAPIDomain string `json:"tmdb_api_domain"`
	TMDBAPIKey    string `json:"tmdb_api_key"`
}

// DefaultConfig 返回默认配置（贴合观众 Tier1 → 憨憨/彩虹岛/天空 Tier2 → 全站 Tier3、4h/6h 两段、观察模式起跑）。
func DefaultConfig() Config {
	return Config{
		Enabled:                false,
		DryRun:                 true,
		Notify:                 true,
		NotifyInDryRun:         false,
		Tier1Sites:             "audiences.me",
		Tier2Sites:             "hhanclub.net,hhanclub.top,ptchdbits.co,hdsky.me",
		Tier1WaitHours:         2,
		Tier2WaitHours:         4,
		StrictTwoStage:         true,
		RespectOrigSitePool:    true,
		UseTorrentPubDate:      true,
		MinTier1GraceMinutes:   defaultGraceMins,
		MaxChasingTorrentDays:  14,
		OldTVDays:              90,
		OldMovieDays:           365,
		ManageBestVersion:      false,
		OldMinSeedersProfile:      "老资源最低做种",
		OldEmptyRoundsFallback:    2,
		RuleFallbackEnabled:       false,
		RuleFallbackDryRun:        true,
		RuleRelaxFields:           "resolution,include,effect,quality",
		RuleTwoStage:              true,
		RuleWaitHoursTV:           24,
		RuleWaitHoursMovie:        72,
		RuleOldWaitHours:          2,
		RuleOldMinBlockedRounds:   2,
		RuleLockAfterConsecEps:    2,
		RuleSyncFullSites:         true,
		RuleUseDecisionTime:       true,
		RuleMaxDegradesPerRun:     5,
		RuleKeepIncludeCategories: "",
		RuleExcludeCategories:     "",
		ScanIntervalMinutes:    20,
		UnhealthyFailThreshold: 2,
		NewSubWatchInterval:    10,
		ColdProbeMaxPerRun:     3,
		ColdProbeCooldownHours: 24,
		TriggerSearchOnUpgrade: true,
		MPAPIURL:               defaultMPAPIURL,
	}
}

func ParseConfig(base Config, raw map[string]any) Config {
	cfg := base
	if len(raw) == 0 {
		return cfg
	}
	if _, ok := raw["enabled"]; ok {
		cfg.Enabled = webui.AsBool(raw, "enabled", cfg.Enabled)
	}
	if _, ok := raw["dry_run"]; ok {
		cfg.DryRun = webui.AsBool(raw, "dry_run", cfg.DryRun)
	}
	if _, ok := raw["notify"]; ok {
		cfg.Notify = webui.AsBool(raw, "notify", cfg.Notify)
	}
	if _, ok := raw["notify_in_dry_run"]; ok {
		cfg.NotifyInDryRun = webui.AsBool(raw, "notify_in_dry_run", cfg.NotifyInDryRun)
	}
	if v, ok := raw["tier1_sites"]; ok {
		cfg.Tier1Sites = parseSitesValue(v)
	}
	if v, ok := raw["tier2_sites"]; ok {
		cfg.Tier2Sites = parseSitesValue(v)
	}
	if _, ok := raw["tier1_wait_hours"]; ok {
		v := webui.AsFloat(raw, "tier1_wait_hours", cfg.Tier1WaitHours)
		if v >= 0 && v <= 168 {
			cfg.Tier1WaitHours = v
		}
	}
	if _, ok := raw["tier2_wait_hours"]; ok {
		v := webui.AsFloat(raw, "tier2_wait_hours", cfg.Tier2WaitHours)
		if v >= 0 && v <= 168 {
			cfg.Tier2WaitHours = v
		}
	}
	if _, ok := raw["strict_two_stage"]; ok {
		cfg.StrictTwoStage = webui.AsBool(raw, "strict_two_stage", cfg.StrictTwoStage)
	}
	if _, ok := raw["respect_orig_site_pool"]; ok {
		cfg.RespectOrigSitePool = webui.AsBool(raw, "respect_orig_site_pool", cfg.RespectOrigSitePool)
	}
	if _, ok := raw["use_torrent_pubdate"]; ok {
		cfg.UseTorrentPubDate = webui.AsBool(raw, "use_torrent_pubdate", cfg.UseTorrentPubDate)
	}
	if _, ok := raw["min_tier1_grace_minutes"]; ok {
		v := webui.AsInt(raw, "min_tier1_grace_minutes", cfg.MinTier1GraceMinutes)
		if v >= 0 && v <= 180 {
			cfg.MinTier1GraceMinutes = v
		}
	}
	if _, ok := raw["max_chasing_torrent_days"]; ok {
		v := webui.AsInt(raw, "max_chasing_torrent_days", cfg.MaxChasingTorrentDays)
		if v >= 0 && v <= 365 {
			cfg.MaxChasingTorrentDays = v
		}
	}
	if _, ok := raw["old_tv_days"]; ok {
		v := webui.AsInt(raw, "old_tv_days", cfg.OldTVDays)
		if v >= 7 && v <= 3650 {
			cfg.OldTVDays = v
		}
	}
	if _, ok := raw["old_movie_days"]; ok {
		v := webui.AsInt(raw, "old_movie_days", cfg.OldMovieDays)
		if v >= 14 && v <= 3650 {
			cfg.OldMovieDays = v
		}
	}
	if _, ok := raw["manage_best_version"]; ok {
		cfg.ManageBestVersion = webui.AsBool(raw, "manage_best_version", cfg.ManageBestVersion)
	}
	if _, ok := raw["old_min_seeders_profile"]; ok {
		cfg.OldMinSeedersProfile = strings.TrimSpace(webui.AsString(raw, "old_min_seeders_profile", cfg.OldMinSeedersProfile))
	}
	if _, ok := raw["old_empty_rounds_fallback"]; ok {
		v := webui.AsInt(raw, "old_empty_rounds_fallback", cfg.OldEmptyRoundsFallback)
		if v >= 0 && v <= 20 {
			cfg.OldEmptyRoundsFallback = v
		}
	}
	if _, ok := raw["rule_fallback_enabled"]; ok {
		cfg.RuleFallbackEnabled = webui.AsBool(raw, "rule_fallback_enabled", cfg.RuleFallbackEnabled)
	}
	if _, ok := raw["rule_fallback_dry_run"]; ok {
		cfg.RuleFallbackDryRun = webui.AsBool(raw, "rule_fallback_dry_run", cfg.RuleFallbackDryRun)
	}
	if v, ok := raw["rule_relax_fields"]; ok {
		cfg.RuleRelaxFields = parseRuleFieldsValue(v)
	}
	if _, ok := raw["rule_two_stage"]; ok {
		cfg.RuleTwoStage = webui.AsBool(raw, "rule_two_stage", cfg.RuleTwoStage)
	}
	if _, ok := raw["rule_wait_hours_tv"]; ok {
		v := webui.AsFloat(raw, "rule_wait_hours_tv", cfg.RuleWaitHoursTV)
		if v >= 0 && v <= 720 {
			cfg.RuleWaitHoursTV = v
		}
	}
	if _, ok := raw["rule_wait_hours_movie"]; ok {
		v := webui.AsFloat(raw, "rule_wait_hours_movie", cfg.RuleWaitHoursMovie)
		if v >= 0 && v <= 720 {
			cfg.RuleWaitHoursMovie = v
		}
	}
	if _, ok := raw["rule_old_wait_hours"]; ok {
		v := webui.AsFloat(raw, "rule_old_wait_hours", cfg.RuleOldWaitHours)
		if v >= 0 && v <= 720 {
			cfg.RuleOldWaitHours = v
		}
	}
	if _, ok := raw["rule_old_min_blocked_rounds"]; ok {
		v := webui.AsInt(raw, "rule_old_min_blocked_rounds", cfg.RuleOldMinBlockedRounds)
		if v >= 0 && v <= 20 {
			cfg.RuleOldMinBlockedRounds = v
		}
	}
	if _, ok := raw["rule_lock_after_consec_eps"]; ok {
		v := webui.AsInt(raw, "rule_lock_after_consec_eps", cfg.RuleLockAfterConsecEps)
		if v >= 0 && v <= 50 {
			cfg.RuleLockAfterConsecEps = v
		}
	}
	if _, ok := raw["rule_sync_full_sites"]; ok {
		cfg.RuleSyncFullSites = webui.AsBool(raw, "rule_sync_full_sites", cfg.RuleSyncFullSites)
	}
	if _, ok := raw["rule_use_decision_time"]; ok {
		cfg.RuleUseDecisionTime = webui.AsBool(raw, "rule_use_decision_time", cfg.RuleUseDecisionTime)
	}
	if _, ok := raw["rule_max_degrades_per_run"]; ok {
		v := webui.AsInt(raw, "rule_max_degrades_per_run", cfg.RuleMaxDegradesPerRun)
		if v >= 0 && v <= 100 {
			cfg.RuleMaxDegradesPerRun = v
		}
	}
	if _, ok := raw["rule_keep_include_categories"]; ok {
		cfg.RuleKeepIncludeCategories = strings.TrimSpace(webui.AsString(raw, "rule_keep_include_categories", cfg.RuleKeepIncludeCategories))
	}
	if _, ok := raw["rule_exclude_categories"]; ok {
		cfg.RuleExcludeCategories = strings.TrimSpace(webui.AsString(raw, "rule_exclude_categories", cfg.RuleExcludeCategories))
	}
	if _, ok := raw["scan_interval_minutes"]; ok {
		v := webui.AsInt(raw, "scan_interval_minutes", cfg.ScanIntervalMinutes)
		if v >= 10 && v <= 120 {
			cfg.ScanIntervalMinutes = v
		}
	}
	if _, ok := raw["unhealthy_fail_threshold"]; ok {
		v := webui.AsInt(raw, "unhealthy_fail_threshold", cfg.UnhealthyFailThreshold)
		if v >= 0 && v <= 20 {
			cfg.UnhealthyFailThreshold = v
		}
	}
	if _, ok := raw["new_sub_watch_interval"]; ok {
		v := webui.AsInt(raw, "new_sub_watch_interval", cfg.NewSubWatchInterval)
		if v == 0 {
			cfg.NewSubWatchInterval = 0
		} else if v < minWatchSec {
			cfg.NewSubWatchInterval = minWatchSec
		} else if v > maxWatchSec {
			cfg.NewSubWatchInterval = maxWatchSec
		} else {
			cfg.NewSubWatchInterval = v
		}
	}
	if _, ok := raw["cold_probe_max_per_run"]; ok {
		v := webui.AsInt(raw, "cold_probe_max_per_run", cfg.ColdProbeMaxPerRun)
		if v >= 0 && v <= 30 {
			cfg.ColdProbeMaxPerRun = v
		}
	}
	if _, ok := raw["cold_probe_cooldown_hours"]; ok {
		v := webui.AsInt(raw, "cold_probe_cooldown_hours", cfg.ColdProbeCooldownHours)
		if v >= 1 && v <= 72 {
			cfg.ColdProbeCooldownHours = v
		}
	}
	if _, ok := raw["trigger_search_on_upgrade"]; ok {
		cfg.TriggerSearchOnUpgrade = webui.AsBool(raw, "trigger_search_on_upgrade", cfg.TriggerSearchOnUpgrade)
	}
	if _, ok := raw["exclude_sub_ids"]; ok {
		cfg.ExcludeSubIDs = strings.TrimSpace(webui.AsString(raw, "exclude_sub_ids", cfg.ExcludeSubIDs))
	}
	if _, ok := raw["exclude_keywords"]; ok {
		cfg.ExcludeKeywords = strings.TrimSpace(webui.AsString(raw, "exclude_keywords", cfg.ExcludeKeywords))
	}
	if _, ok := raw["mp_api_url"]; ok {
		if s := strings.TrimSpace(webui.AsString(raw, "mp_api_url", cfg.MPAPIURL)); s != "" {
			cfg.MPAPIURL = s
		}
	}
	if _, ok := raw["mp_api_token"]; ok {
		cfg.MPAPIToken = strings.TrimSpace(webui.AsString(raw, "mp_api_token", cfg.MPAPIToken))
	}
	if _, ok := raw["tmdb_api_domain"]; ok {
		cfg.TMDBAPIDomain = strings.TrimSpace(webui.AsString(raw, "tmdb_api_domain", cfg.TMDBAPIDomain))
	}
	if _, ok := raw["tmdb_api_key"]; ok {
		cfg.TMDBAPIKey = strings.TrimSpace(webui.AsString(raw, "tmdb_api_key", cfg.TMDBAPIKey))
	}
	return cfg
}

// parseSitesValue 兼容前端 multiselect 数组与历史逗号字符串，去重后规范化为 CSV。
func parseSitesValue(v any) string {
	var rawItems []string
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		rawItems = webui.SplitCSV(val)
	case []string:
		for _, item := range val {
			rawItems = append(rawItems, webui.SplitCSV(item)...)
		}
	case []any:
		for _, item := range val {
			if item == nil {
				continue
			}
			rawItems = append(rawItems, webui.SplitCSV(fmt.Sprint(item))...)
		}
	default:
		rawItems = webui.SplitCSV(fmt.Sprint(val))
	}
	seen := make(map[string]bool, len(rawItems))
	out := make([]string, 0, len(rawItems))
	for _, item := range rawItems {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

var validRuleRelaxFields = map[string]bool{
	"resolution": true,
	"include":    true,
	"effect":     true,
	"quality":    true,
	"exclude":    true,
}

// parseRuleFieldsValue 兼容 multiselect 数组与 CSV，仅保留合法订阅过滤字段名。
func parseRuleFieldsValue(v any) string {
	rawCSV := parseSitesValue(v)
	items := webui.SplitCSV(rawCSV)
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		k := strings.ToLower(strings.TrimSpace(it))
		if !validRuleRelaxFields[k] || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return strings.Join(out, ",")
}

func (c Config) RuleRelaxFieldList() []string {
	raw := webui.SplitCSV(c.RuleRelaxFields)
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, it := range raw {
		k := strings.ToLower(strings.TrimSpace(it))
		if !validRuleRelaxFields[k] || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

func (c Config) RuleRelaxFieldSet() map[string]bool {
	list := c.RuleRelaxFieldList()
	m := make(map[string]bool, len(list))
	for _, f := range list {
		m[f] = true
	}
	return m
}

func (c Config) ToMap() map[string]any {
	return map[string]any{
		"enabled":                   c.Enabled,
		"dry_run":                   c.DryRun,
		"notify":                    c.Notify,
		"notify_in_dry_run":         c.NotifyInDryRun,
		"tier1_sites":               c.Tier1Sites,
		"tier2_sites":               c.Tier2Sites,
		"tier1_wait_hours":          c.Tier1WaitHours,
		"tier2_wait_hours":          c.Tier2WaitHours,
		"strict_two_stage":          c.StrictTwoStage,
		"respect_orig_site_pool":    c.RespectOrigSitePool,
		"use_torrent_pubdate":       c.UseTorrentPubDate,
		"min_tier1_grace_minutes":   c.MinTier1GraceMinutes,
		"max_chasing_torrent_days":  c.MaxChasingTorrentDays,
		"old_tv_days":               c.OldTVDays,
		"old_movie_days":            c.OldMovieDays,
		"manage_best_version":       c.ManageBestVersion,
		"old_min_seeders_profile":      c.OldMinSeedersProfile,
		"old_empty_rounds_fallback":    c.OldEmptyRoundsFallback,
		"rule_fallback_enabled":        c.RuleFallbackEnabled,
		"rule_fallback_dry_run":        c.RuleFallbackDryRun,
		"rule_relax_fields":            c.RuleRelaxFields,
		"rule_two_stage":               c.RuleTwoStage,
		"rule_wait_hours_tv":           c.RuleWaitHoursTV,
		"rule_wait_hours_movie":        c.RuleWaitHoursMovie,
		"rule_old_wait_hours":          c.RuleOldWaitHours,
		"rule_old_min_blocked_rounds":  c.RuleOldMinBlockedRounds,
		"rule_lock_after_consec_eps":   c.RuleLockAfterConsecEps,
		"rule_sync_full_sites":         c.RuleSyncFullSites,
		"rule_use_decision_time":       c.RuleUseDecisionTime,
		"rule_max_degrades_per_run":    c.RuleMaxDegradesPerRun,
		"rule_keep_include_categories": c.RuleKeepIncludeCategories,
		"rule_exclude_categories":      c.RuleExcludeCategories,
		"scan_interval_minutes":     c.ScanIntervalMinutes,
		"unhealthy_fail_threshold":  c.UnhealthyFailThreshold,
		"new_sub_watch_interval":    c.NewSubWatchInterval,
		"cold_probe_max_per_run":    c.ColdProbeMaxPerRun,
		"cold_probe_cooldown_hours": c.ColdProbeCooldownHours,
		"trigger_search_on_upgrade": c.TriggerSearchOnUpgrade,
		"exclude_sub_ids":           c.ExcludeSubIDs,
		"exclude_keywords":          c.ExcludeKeywords,
		"mp_api_url":                c.MPAPIURL,
		"mp_api_token":              c.MPAPIToken,
		"tmdb_api_domain":           c.TMDBAPIDomain,
		"tmdb_api_key":              c.TMDBAPIKey,
	}
}

func (c Config) BuildCronJobs() []pluginsdk.CronJobSpec {
	if !c.Enabled {
		return nil
	}
	interval := c.ScanIntervalMinutes
	if interval < 10 {
		interval = 20
	}
	var expr string
	if interval >= 60 {
		hours := interval / 60
		if hours < 1 {
			hours = 1
		}
		// 偏移至 :12 避开各站整点维护/备份窗口
		expr = fmt.Sprintf("12 */%d * * *", hours)
	} else {
		// 错开 :00~:10 整点高峰（如 20m → 12,32,52；30m → 12,42；10m → 7,17,27,37,47,57）
		offset := 12
		if offset >= interval {
			offset = interval/2 + 2
		}
		var mins []string
		for m := offset; m < 60; m += interval {
			mins = append(mins, fmt.Sprintf("%d", m))
		}
		expr = strings.Join(mins, ",") + " * * * *"
	}
	return []pluginsdk.CronJobSpec{
		{
			ID:          pluginID + "_tick",
			Name:        "梯队流探测与状态推进",
			Expr:        expr,
			Action:      "/tick",
			Description: "定时扫描非观众站最新流、L1 规则验真、推进三档倒计时与管理老资源做种门槛",
		},
	}
}
