package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 150
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	Notify              bool   `json:"notify"`
	AutoTVPending       bool   `json:"auto_tv_pending"`
	AutoDownloadPending bool   `json:"auto_download_pending"`
	MetaCheckInterval   int    `json:"meta_check_interval"`
	AutoBestCron        string `json:"auto_best_cron"`
	ExcludeEpisodeTypes string `json:"exclude_episode_types"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Title  string `json:"title"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

type Plugin struct {
	mu      sync.RWMutex
	runMu   sync.Mutex
	host    *pluginsdk.HostClient
	cfg     Config
	history []HistoryItem
	lastRun string
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled:             false,
			Notify:              true,
			AutoTVPending:       true,
			AutoDownloadPending: true,
			MetaCheckInterval:   3,
			AutoBestCron:        "0 15 * * *",
			ExcludeEpisodeTypes: "finale",
		},
	}
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(exeDir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "SubscribeAssistantMod",
		StorageNamespace: "SubscribeAssistantMod",
		Name:             "订阅助手魔改版",
		Version:          "1.0.1",
		Binary:           "subscribeassistantmod",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	p.cfg.AutoTVPending = webui.AsBool(m, "auto_tv_pending", p.cfg.AutoTVPending)
	p.cfg.AutoDownloadPending = webui.AsBool(m, "auto_download_pending", p.cfg.AutoDownloadPending)
	p.cfg.MetaCheckInterval = webui.AsInt(m, "meta_check_interval", p.cfg.MetaCheckInterval)
	if p.cfg.MetaCheckInterval <= 0 {
		p.cfg.MetaCheckInterval = 3
	}
	if c := strings.TrimSpace(webui.AsString(m, "auto_best_cron", "")); c != "" {
		p.cfg.AutoBestCron = c
	}
	p.cfg.ExcludeEpisodeTypes = strings.TrimSpace(webui.AsString(m, "exclude_episode_types", p.cfg.ExcludeEpisodeTypes))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":               p.cfg.Enabled,
		"notify":                p.cfg.Notify,
		"auto_tv_pending":       p.cfg.AutoTVPending,
		"auto_download_pending": p.cfg.AutoDownloadPending,
		"meta_check_interval":   p.cfg.MetaCheckInterval,
		"auto_best_cron":        p.cfg.AutoBestCron,
		"exclude_episode_types": p.cfg.ExcludeEpisodeTypes,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled {
		return nil
	}
	expr := fmt.Sprintf("0 */%d * * *", max(1, min(23, p.cfg.MetaCheckInterval)))
	return []pluginsdk.CronJobSpec{
		{ID: "SubscribeAssistantMetaCheck", Name: "订阅元数据与开播待定巡检", Expr: expr, Action: "/run"},
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
	crons := p.cronJobsLocked()
	p.mu.Unlock()

	if host != nil {
		var saved []HistoryItem
		if found, err := host.KVGet(ctx, kvHistoryKey, &saved); err == nil && found {
			p.mu.Lock()
			p.history = saved
			p.mu.Unlock()
		}
	}
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: crons}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.Manifest()
	if !p.cfg.Enabled {
		return false, nil, nil
	}
	return true, m.SidebarNav, p.cronJobsLocked()
}

func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if !cfg.Enabled || host == nil {
		return nil
	}
	if ev.Type == pluginsdk.EventDownloadAdded && cfg.AutoDownloadPending {
		subID := toInt64(ev.Payload["subscribe_id"])
		title := fmt.Sprint(ev.Payload["title"])
		if subID > 0 {
			if _, err := host.SetSubscribeState(ctx, pluginsdk.SetSubscribeStateRequest{
				IDs:   []int64{subID},
				State: "S",
			}); err == nil {
				p.record(ctx, HistoryItem{
					Time:   time.Now().Format("2006-01-02 15:04:05"),
					Title:  title,
					Action: "暂停订阅",
					Reason: fmt.Sprintf("订阅 #%d 已有新下载任务入队，自动挂起防重复", subID),
				})
			}
		}
	}
	return nil
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.runCheck(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			var body map[string]any
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return pluginsdk.Fail("无效 JSON")
			}
			_ = p.saveConfig(ctx, body)
		}
		p.mu.RLock()
		m := p.configMapLocked()
		p.mu.RUnlock()
		return pluginsdk.OK(m)
	default:
		return pluginsdk.OK(map[string]any{"ok": true})
	}
}

func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.mu.Lock()
	p.applyConfigMap(body)
	cfgMap := p.configMapLocked()
	host := p.host
	p.mu.Unlock()
	if host != nil {
		return host.ConfigSave(ctx, cfgMap)
	}
	return nil
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		p.serveState(w)
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, nil, "配置已保存")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.runCheck(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		p.mu.Lock()
		p.history = nil
		host := p.host
		p.mu.Unlock()
		if host != nil {
			_ = host.KVSet(r.Context(), kvHistoryKey, []HistoryItem{})
		}
		webui.WriteOK(w, nil, "已清空历史")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) serveState(w http.ResponseWriter) {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.configMapLocked()
	hist := append([]HistoryItem(nil), p.history...)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":   h.Time,
			"title":  h.Title,
			"action": h.Action,
			"reason": h.Reason,
		})
	}
	webui.WriteOK(w, webui.PanelState{
		PluginID: "SubscribeAssistantMod",
		Title:    "订阅助手魔改版",
		Subtitle: "巡检订阅开播状态与在途下载，自动切换待定暂停与恢复（核心原生负责洗版替旧）",
		Version:  "1.0.1",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "累计状态调整", Value: len(hist)},
			{Label: "巡检周期(小时)", Value: cfg.MetaCheckInterval},
			{Label: "最近巡检", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "状态变更发送通知", Type: "boolean", Default: true},
			{Key: "auto_tv_pending", Label: "未开播剧集自动暂停（开播自动恢复）", Type: "boolean", Default: true},
			{Key: "auto_download_pending", Label: "下载中自动挂起订阅防重复", Type: "boolean", Default: true},
			{Key: "meta_check_interval", Label: "元数据巡检间隔（小时）", Type: "number", Default: 3},
			{Key: "exclude_episode_types", Label: "排除分集类型（逗号分隔）", Type: "text", Default: "finale"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "title", Label: "订阅名称"},
			{Key: "action", Label: "执行动作"},
			{Key: "reason", Label: "原因"},
		},
		History: rows,
	}, "ok")
}

func (p *Plugin) runCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return "", fmt.Errorf("宿主客户端未就绪")
	}

	subs, err := host.ListSubscribes(ctx, "")
	if err != nil {
		return "", fmt.Errorf("获取订阅列表失败: %w", err)
	}

	// Collect active downloading names/titles to avoid premature resume
	activeDownloads := map[string]bool{}
	if cfg.AutoDownloadPending {
		if dls, derr := host.ListDownloaders(ctx); derr == nil {
			for _, d := range dls {
				for _, t := range d.Torrents {
					if webui.AsFloat(t, "progress", 0) < 0.999 {
						if nm := strings.ToLower(webui.AsString(t, "name", "")); nm != "" {
							activeDownloads[nm] = true
						}
					}
				}
			}
		}
	}

	today := time.Now().Format("2006-01-02")
	var toPause []int64
	var toResume []int64
	var changes []string

	for _, s := range subs {
		state := strings.ToUpper(strings.TrimSpace(s.State))
		if state != "R" && state != "S" && state != "P" {
			continue
		}
		if !cfg.AutoTVPending {
			continue
		}
		if s.TMDBID <= 0 {
			continue
		}
		mType := "movie"
		if s.Type == "电视剧" || strings.EqualFold(s.Type, "tv") {
			mType = "tv"
		}
		meta, merr := host.GetTMDBMetadata(ctx, mType, s.TMDBID, "zh-CN")
		if merr != nil || meta == nil || meta.TMDBID == 0 {
			continue
		}
		relDate := strings.TrimSpace(webui.AsString(meta.Raw, "first_air_date", ""))
		if relDate == "" {
			relDate = strings.TrimSpace(webui.AsString(meta.Raw, "release_date", ""))
		}
		if relDate == "" {
			continue
		}
		// If release date is strictly in the future and currently running -> pause (S)
		if relDate > today && state == "R" {
			toPause = append(toPause, s.ID)
			reason := fmt.Sprintf("尚未开播/上映（日期 %s > 今日），自动暂停", relDate)
			changes = append(changes, fmt.Sprintf("⏸️ %s：%s", s.Name, reason))
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Title: s.Name, Action: "自动暂停", Reason: reason})
		} else if relDate <= today && (state == "S" || state == "P") {
			// Check if currently downloading
			downloading := false
			lowName := strings.ToLower(strings.TrimSpace(s.Name))
			if lowName != "" {
				for dn := range activeDownloads {
					if strings.Contains(dn, lowName) {
						downloading = true
						break
					}
				}
			}
			if !downloading {
				toResume = append(toResume, s.ID)
				reason := fmt.Sprintf("已达开播日期（%s）且无在途下载，自动恢复订阅", relDate)
				changes = append(changes, fmt.Sprintf("▶️ %s：%s", s.Name, reason))
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Title: s.Name, Action: "自动恢复", Reason: reason})
			}
		}
	}

	if len(toPause) > 0 {
		_, _ = host.SetSubscribeState(ctx, pluginsdk.SetSubscribeStateRequest{IDs: toPause, State: "S"})
	}
	if len(toResume) > 0 {
		_, _ = host.SetSubscribeState(ctx, pluginsdk.SetSubscribeStateRequest{IDs: toResume, State: "R"})
	}

	p.mu.Lock()
	p.lastRun = time.Now().Format("2006-01-02 15:04:05")
	p.mu.Unlock()

	msg := fmt.Sprintf("巡检 %d 条订阅：自动暂停 %d 条，自动恢复 %d 条", len(subs), len(toPause), len(toResume))
	if cfg.Notify && len(changes) > 0 {
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "订阅",
			Title: "订阅助手巡检状态变更",
			Text:  strings.Join(changes, "\n"),
		})
	}
	return msg, nil
}

func (p *Plugin) record(ctx context.Context, item HistoryItem) {
	p.mu.Lock()
	p.history = append([]HistoryItem{item}, p.history...)
	if len(p.history) > maxHistory {
		p.history = p.history[:maxHistory]
	}
	cp := append([]HistoryItem(nil), p.history...)
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvHistoryKey, cp)
	}
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "SubscribeAssistantMod 退出异常: %v\n", err)
		os.Exit(1)
	}
}
