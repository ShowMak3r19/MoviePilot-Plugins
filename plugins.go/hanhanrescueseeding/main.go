package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/cookiecloud"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/downloader"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 200
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	Notify              bool   `json:"notify"`
	NotifyOnZero        bool   `json:"notify_on_zero_torrents"`
	Cron                string `json:"cron"`
	Domain              string `json:"domain"`
	CookieCloudURL      string `json:"cookiecloud_url"`
	CookieCloudUUID     string `json:"cookiecloud_uuid"`
	CookieCloudPassword string `json:"cookiecloud_password"`
	CustomCookie        string `json:"custom_cookie"`
	Passkey             string `json:"passkey"`
	SeedingCount        string `json:"seeding_count"` // e.g. "1-4"
	DownloadLimit       int    `json:"download_limit"`
	SavePath            string `json:"save_path"`
	CustomTag           string `json:"custom_tag"`
	ForceResume         bool   `json:"force_resume"`
	DownloaderType      string `json:"downloader_type"` // qbittorrent | transmission
	DownloaderHost      string `json:"downloader_host"`
	DownloaderUser      string `json:"downloader_user"`
	DownloaderPass      string `json:"downloader_pass"`
}

type HistoryItem struct {
	Time      string `json:"time"`
	TorrentID string `json:"torrent_id"`
	Title     string `json:"title"`
	Size      string `json:"size,omitempty"`
	Seeders   int    `json:"seeders"`
	Status    string `json:"status"`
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
	_ pluginsdk.UISchemaPlugin = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled:        false,
			Notify:         true,
			NotifyOnZero:   true,
			Cron:           "11 14 * * *",
			Domain:         "hhanclub.net",
			CookieCloudURL: "http://127.0.0.1:13000/cookiecloud",
			SeedingCount:   "1-4",
			DownloadLimit:  8,
			SavePath:       "/media/源数据/刷流/HH保种",
			CustomTag:      "MOVIEPILOT,HH保种,已整理",
			ForceResume:    true,
			DownloaderType: "qbittorrent",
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
		ID:               "HanHanRescueSeeding",
		StorageNamespace: "HanHanRescueSeeding",
		Name:             "憨憨保种区",
		Version:          "1.0.3",
		Binary:           "hanhanrescueseeding",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	// Compat with legacy `enable` key
	if _, has := m["enabled"]; has {
		p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	} else if _, has := m["enable"]; has {
		p.cfg.Enabled = webui.AsBool(m, "enable", p.cfg.Enabled)
	}
	if _, has := m["notify"]; has {
		p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	} else if _, has := m["enable_notification"]; has {
		p.cfg.Notify = webui.AsBool(m, "enable_notification", p.cfg.Notify)
	}
	p.cfg.NotifyOnZero = webui.AsBool(m, "notify_on_zero_torrents", p.cfg.NotifyOnZero)
	if c := strings.TrimSpace(webui.AsString(m, "cron", "")); c != "" {
		p.cfg.Cron = c
	}
	if d := strings.TrimSpace(webui.AsString(m, "domain", "")); d != "" {
		p.cfg.Domain = d
	}
	if u := strings.TrimSpace(webui.AsString(m, "cookiecloud_url", "")); u != "" {
		p.cfg.CookieCloudURL = u
	}
	p.cfg.CookieCloudUUID = strings.TrimSpace(webui.AsString(m, "cookiecloud_uuid", p.cfg.CookieCloudUUID))
	p.cfg.CookieCloudPassword = strings.TrimSpace(webui.AsString(m, "cookiecloud_password", p.cfg.CookieCloudPassword))
	p.cfg.CustomCookie = strings.TrimSpace(webui.AsString(m, "custom_cookie", p.cfg.CustomCookie))
	p.cfg.Passkey = strings.TrimSpace(webui.AsString(m, "passkey", p.cfg.Passkey))
	if sc := strings.TrimSpace(webui.AsString(m, "seeding_count", "")); sc != "" {
		p.cfg.SeedingCount = sc
	}
	p.cfg.DownloadLimit = webui.AsInt(m, "download_limit", p.cfg.DownloadLimit)
	if p.cfg.DownloadLimit <= 0 {
		p.cfg.DownloadLimit = 8
	}
	if sp := strings.TrimSpace(webui.AsString(m, "save_path", "")); sp != "" {
		p.cfg.SavePath = sp
	}
	if ct := strings.TrimSpace(webui.AsString(m, "custom_tag", "")); ct != "" {
		p.cfg.CustomTag = ct
	}
	p.cfg.ForceResume = webui.AsBool(m, "force_resume", p.cfg.ForceResume)
	if dt := strings.TrimSpace(webui.AsString(m, "downloader_type", "")); dt != "" {
		p.cfg.DownloaderType = dt
	}
	p.cfg.DownloaderHost = strings.TrimSpace(webui.AsString(m, "downloader_host", p.cfg.DownloaderHost))
	p.cfg.DownloaderUser = strings.TrimSpace(webui.AsString(m, "downloader_user", p.cfg.DownloaderUser))
	p.cfg.DownloaderPass = strings.TrimSpace(webui.AsString(m, "downloader_pass", p.cfg.DownloaderPass))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":                 p.cfg.Enabled,
		"notify":                  p.cfg.Notify,
		"notify_on_zero_torrents": p.cfg.NotifyOnZero,
		"cron":                    p.cfg.Cron,
		"domain":                  p.cfg.Domain,
		"cookiecloud_url":         p.cfg.CookieCloudURL,
		"cookiecloud_uuid":        p.cfg.CookieCloudUUID,
		"cookiecloud_password":    p.cfg.CookieCloudPassword,
		"custom_cookie":           p.cfg.CustomCookie,
		"passkey":                 p.cfg.Passkey,
		"seeding_count":           p.cfg.SeedingCount,
		"download_limit":          p.cfg.DownloadLimit,
		"save_path":               p.cfg.SavePath,
		"custom_tag":              p.cfg.CustomTag,
		"force_resume":            p.cfg.ForceResume,
		"downloader_type":         p.cfg.DownloaderType,
		"downloader_host":         p.cfg.DownloaderHost,
		"downloader_user":         p.cfg.DownloaderUser,
		"downloader_pass":         p.cfg.DownloaderPass,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "HanHanRescueJob", Name: "憨憨保种区定时救种", Expr: p.cfg.Cron, Action: "/run"},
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

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.runRescue(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runRescue(ctx)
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
			if err := p.saveConfig(ctx, body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			p.mu.RLock()
			m := p.configMapLocked()
			p.mu.RUnlock()
			return pluginsdk.OK(m, "配置已保存并生效")
		}
		p.mu.RLock()
		m := p.configMapLocked()
		p.mu.RUnlock()
		return pluginsdk.OK(m)
	case "/clear":
		p.clearHistory(ctx)
		return pluginsdk.OK(nil, "已清空运行记录")
	case "/preview_notify":
		msg, err := p.previewRescueNotify(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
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
		msg, err := p.runRescue(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/preview_notify" && r.Method == http.MethodPost:
		msg, err := p.previewRescueNotify(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		p.clearHistory(r.Context())
		webui.WriteOK(w, nil, "已清空历史")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) clearHistory(ctx context.Context) {
		p.mu.Lock()
		p.history = nil
		host := p.host
		p.mu.Unlock()
		if host != nil {
			_ = host.KVSet(ctx, kvHistoryKey, []HistoryItem{})
		}
}

func (p *Plugin) UISchema(_ context.Context) (*pluginsdk.UISchema, error) {
	return p.buildPanelState().ToUISchema(), nil
}

func (p *Plugin) serveState(w http.ResponseWriter) {
	webui.WriteOK(w, p.buildPanelState(), "ok")
}

func (p *Plugin) buildPanelState() webui.PanelState {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.configMapLocked()
	hist := append([]HistoryItem(nil), p.history...)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":       h.Time,
			"torrent_id": h.TorrentID,
			"title":      h.Title,
			"size":       nonEmptyOr(h.Size, "-"),
			"seeders":    h.Seeders,
			"status":     h.Status,
		})
	}
	return webui.PanelState{
		PluginID: "HanHanRescueSeeding",
		Title:    "憨憨保种区",
		Subtitle: "自动扫描憨憨保种区低做种种子并推送至下载器保种",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		ExtraActions: []pluginsdk.UIActionButton{
			{ID: "preview_notify", Label: "预览通知", Variant: "secondary", Action: "/preview_notify", Method: "POST"},
		},
		KPIs: []webui.KPI{
			{Label: "历史救种数", Value: len(hist)},
			{Label: "单轮上限", Value: cfg.DownloadLimit},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送救种通知", Type: "boolean", Default: true},
			{Key: "notify_on_zero_torrents", Label: "无种可救时也通知", Type: "boolean", Default: true},
			{Key: "force_resume", Label: "强制开始下载", Type: "boolean", Default: true},
			{Key: "cron", Label: "执行 Cron", Type: "text", Default: "11 14 * * *"},
			{Key: "domain", Label: "憨憨域名", Type: "text", Default: "hhanclub.net"},
			{Key: "seeding_count", Label: "做种数范围（如 1-4）", Type: "text", Default: "1-4"},
			{Key: "download_limit", Label: "单次最大救种数", Type: "number", Default: 8},
			{Key: "save_path", Label: "保存路径", Type: "text", Default: "/media/源数据/刷流/HH保种"},
			{Key: "custom_tag", Label: "自定义标签（逗号分隔）", Type: "text", Default: "MOVIEPILOT,HH保种,已整理"},
			{Key: "cookiecloud_url", Label: "CookieCloud 地址", Type: "text", Default: "http://127.0.0.1:13000/cookiecloud"},
			{Key: "cookiecloud_uuid", Label: "CookieCloud Key", Type: "text"},
			{Key: "cookiecloud_password", Label: "CookieCloud 密码", Type: "password"},
			{Key: "custom_cookie", Label: "手工 Cookie（留空则自动读 CookieCloud）", Type: "textarea", Full: true},
			{Key: "passkey", Label: "憨憨 Passkey（可选，留空自动提取）", Type: "password"},
			{Key: "downloader_type", Label: "下载器类型", Type: "select", Default: "qbittorrent", Options: []webui.SelectOption{
				{Label: "qBittorrent", Value: "qbittorrent"},
				{Label: "Transmission", Value: "transmission"},
			}},
			{Key: "downloader_host", Label: "下载器地址", Type: "text", Placeholder: "http://192.168.0.106:8585"},
			{Key: "downloader_user", Label: "下载器用户名", Type: "text"},
			{Key: "downloader_pass", Label: "下载器密码", Type: "password"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "torrent_id", Label: "种子 ID"},
			{Key: "title", Label: "标题"},
			{Key: "size", Label: "体积"},
			{Key: "seeders", Label: "做种数"},
			{Key: "status", Label: "状态"},
		},
		History: rows,
	}
}

var (
	reCardName   = regexp.MustCompile(`(?s)details\.php\?id=(\d+)[^'"]*['"][^>]*torrent-info-text-name[^>]*>([^<]+)<`)
	reCardSub    = regexp.MustCompile(`(?s)torrent-info-text-small_name[^>]*>([^<]*)<`)
	reCardSize   = regexp.MustCompile(`(?s)torrent-info-text-size[^>]*>\s*([^<]+?)\s*<`)
	reCardSeed   = regexp.MustCompile(`(?s)torrent-info-text-seeders[^>]*>(.*?)</div>`)
	reHTMLTags   = regexp.MustCompile(`<[^>]+>`)
	reDigits     = regexp.MustCompile(`(\d+)`)
	reRescueLink = regexp.MustCompile(`details\.php\?id=(\d+)[^"]*"[^>]*title="([^"]*)"`)
	reDownloadID = regexp.MustCompile(`download\.php\?id=(\d+)(?:&amp;|&)passkey=([a-zA-Z0-9]+)`)
	rePasskey    = regexp.MustCompile(`passkey=([a-zA-Z0-9]{16,64})`)
	reSizeVal    = regexp.MustCompile(`(?i)([\d.]+)\s*(Ti?B|Gi?B|Mi?B|Ki?B|B)\b`)
)

type rescueCandidate struct {
	ID          string
	DisplayName string
	RawName     string
	SizeText    string
	SizeBytes   int64
	Seeders     int
}

func parseRange(raw string) (int, int) {
	parts := strings.Split(strings.TrimSpace(raw), "-")
	if len(parts) == 2 {
		lo, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
		hi, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
		if hi > 0 {
			return lo, hi
		}
	}
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return 1, n
	}
	return 1, 4
}

func parseSizeBytes(raw string) int64 {
	m := reSizeVal.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return 0
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0
	}
	switch strings.ToUpper(m[2]) {
	case "TB", "TIB":
		return int64(val * 1024 * 1024 * 1024 * 1024)
	case "GB", "GIB":
		return int64(val * 1024 * 1024 * 1024)
	case "MB", "MIB":
		return int64(val * 1024 * 1024)
	case "KB", "KIB":
		return int64(val * 1024)
	default:
		return int64(val)
	}
}

func formatBytes(n int64) string {
	if n <= 0 {
		return "-"
	}
	const (
		kb = 1024.0
		mb = kb * 1024
		gb = mb * 1024
		tb = gb * 1024
	)
	f := float64(n)
	switch {
	case f >= tb:
		return fmt.Sprintf("%.2f TB", f/tb)
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	default:
		return fmt.Sprintf("%.0f KB", f/kb)
	}
}

func cleanDisplayTitle(subtitle, rawName, tid string) string {
	s := strings.TrimSpace(subtitle)
	if s != "" {
		if idx := strings.Index(s, "|"); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
		if len([]rune(s)) > 20 {
			if idx := strings.Index(s, " / "); idx > 0 {
				first := strings.TrimSpace(s[:idx])
				if first != "" {
					s = first
				}
			}
		}
	}
	if s == "" {
		s = strings.TrimSpace(rawName)
	}
	if s == "" {
		s = "种子 #" + tid
	}
	s = strings.NewReplacer("|", " ", "[", "【", "]", "】", "\r", " ", "\n", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > 26 {
		s = strings.TrimSpace(string(runes[:25])) + "…"
	}
	return s
}

func parseRescueCandidates(pageHTML string) ([]rescueCandidate, string) {
	var passkey string
	if m := rePasskey.FindStringSubmatch(pageHTML); len(m) == 2 {
		passkey = m[1]
	}

	var out []rescueCandidate
	seen := map[string]bool{}

	// 1. Primary: HanHan Tailwind card layout (`torrent-table-sub-info`)
	if parts := strings.Split(pageHTML, "torrent-table-sub-info"); len(parts) > 1 {
		for _, blk := range parts[1:] {
			mn := reCardName.FindStringSubmatch(blk)
			if len(mn) != 3 {
				continue
			}
			tid := mn[1]
			if seen[tid] {
				continue
			}
			seen[tid] = true
			rawName := strings.TrimSpace(html.UnescapeString(mn[2]))
			var sub string
			if ms := reCardSub.FindStringSubmatch(blk); len(ms) == 2 {
				sub = strings.TrimSpace(html.UnescapeString(ms[1]))
			}
			var sizeTxt string
			if mz := reCardSize.FindStringSubmatch(blk); len(mz) == 2 {
				sizeTxt = strings.TrimSpace(html.UnescapeString(mz[1]))
			}
			seeders := -1
			if msd := reCardSeed.FindStringSubmatch(blk); len(msd) == 2 {
				txt := strings.TrimSpace(reHTMLTags.ReplaceAllString(msd[1], ""))
				if md := reDigits.FindStringSubmatch(txt); len(md) == 2 {
					if v, err := strconv.Atoi(md[1]); err == nil {
						seeders = v
					}
				}
			}
			out = append(out, rescueCandidate{
				ID:          tid,
				DisplayName: cleanDisplayTitle(sub, rawName, tid),
				RawName:     rawName,
				SizeText:    nonEmptyOr(sizeTxt, "-"),
				SizeBytes:   parseSizeBytes(sizeTxt),
				Seeders:     seeders,
			})
		}
	}

	// 2. Legacy fallback: classic NexusPHP anchor
	if len(out) == 0 {
		for _, m := range reRescueLink.FindAllStringSubmatch(pageHTML, -1) {
			tid := m[1]
			if seen[tid] {
				continue
			}
			seen[tid] = true
			rawName := strings.TrimSpace(html.UnescapeString(m[2]))
			out = append(out, rescueCandidate{
				ID:          tid,
				DisplayName: cleanDisplayTitle("", rawName, tid),
				RawName:     rawName,
				SizeText:    "-",
				Seeders:     -1,
			})
		}
	}
	if len(out) == 0 {
		for _, m := range reDownloadID.FindAllStringSubmatch(pageHTML, -1) {
			tid := m[1]
			if passkey == "" {
				passkey = m[2]
			}
			if seen[tid] {
				continue
			}
			seen[tid] = true
			out = append(out, rescueCandidate{
				ID:          tid,
				DisplayName: "种子 #" + tid,
				SizeText:    "-",
				Seeders:     -1,
			})
		}
	}
	return out, passkey
}

func (p *Plugin) fetchRescueCandidates(ctx context.Context, cli *http.Client, baseURL, ck, ua string, lo, hi, need int, doneIDs map[string]bool) (allCount int, eligible []rescueCandidate, passkey string, err error) {
	seen := map[string]bool{}
	for page := 0; page < 2; page++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/rescue.php?page=%d", baseURL, page), nil)
		req.Header.Set("Cookie", ck)
		req.Header.Set("User-Agent", ua)
		resp, derr := cli.Do(req)
		if derr != nil {
			if page == 0 {
				return 0, nil, "", fmt.Errorf("访问憨憨保种区失败: %w", derr)
			}
			break
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		pageHTML := string(bodyBytes)
		if resp.StatusCode >= 400 || strings.Contains(strings.ToLower(pageHTML), "login.php") {
			if page == 0 {
				return 0, nil, "", fmt.Errorf("憨憨保种区返回 HTTP %d 或 Cookie 失效", resp.StatusCode)
			}
			break
		}
		items, pk := parseRescueCandidates(pageHTML)
		if passkey == "" && pk != "" {
			passkey = pk
		}
		allCount += len(items)
		for _, it := range items {
			if seen[it.ID] || (doneIDs != nil && doneIDs[it.ID]) {
				continue
			}
			seen[it.ID] = true
			if it.Seeders >= 0 && (it.Seeders < lo || it.Seeders > hi) {
				continue
			}
			eligible = append(eligible, it)
		}
		if len(eligible) >= need || len(items) == 0 {
			break
		}
	}
	return allCount, eligible, passkey, nil
}

func buildRescueNotification(cfg Config, baseURL string, totalScanned, eligibleCount int, addedItems []rescueCandidate, preview bool) (string, string) {
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	dlLabel := "QB"
	if strings.EqualFold(cfg.DownloaderType, "transmission") {
		dlLabel = "TR"
	}
	title := "🛟 憨憨保种区救种完成"
	if preview {
		title = "🛟 憨憨保种区通知预览（未实际下发下载）"
	}

	if len(addedItems) == 0 {
		lines := []string{
			"🎯 成功救种：0 个",
			fmt.Sprintf("🔍 符合做种：%d / %d 个", eligibleCount, totalScanned),
			fmt.Sprintf("👥 做种范围：%s 人", nonEmptyOr(cfg.SeedingCount, "1-4")),
			fmt.Sprintf("⬇️ 下载器：%s", dlLabel),
			"📡 状态：本轮无新增可救种子",
			fmt.Sprintf("⏰ 时间：%s", nowStr),
		}
		return title, strings.Join(lines, "\n")
	}

	var totalBytes int64
	for _, it := range addedItems {
		totalBytes += it.SizeBytes
	}

	var sb strings.Builder
	sb.WriteString("| 🎯 成功救种 | 📦 新增体积 | 🔍 符合条件 |\n")
	sb.WriteString("| --- | --- | --- |\n")
	sb.WriteString(fmt.Sprintf("| **%d 个** | **%s** | %d / %d 个 |\n\n",
		len(addedItems), formatBytes(totalBytes), eligibleCount, totalScanned))

	sb.WriteString("| 种子名称 | 体积 | 做种 |\n")
	sb.WriteString("| --- | --- | --- |\n")
	for _, it := range addedItems {
		detailURL := fmt.Sprintf("%s/details.php?id=%s", baseURL, it.ID)
		seedStr := "-"
		if it.Seeders >= 0 {
			seedStr = strconv.Itoa(it.Seeders)
		}
		sb.WriteString(fmt.Sprintf("| [%s](%s) | %s | %s |\n",
			it.DisplayName, detailURL, nonEmptyOr(it.SizeText, "-"), seedStr))
	}
	sb.WriteString(fmt.Sprintf("\n⏰ %s · 下载器 `%s` · 做种 `%s`", nowStr, dlLabel, nonEmptyOr(cfg.SeedingCount, "1-4")))
	if strings.TrimSpace(cfg.CustomTag) != "" {
		sb.WriteString(fmt.Sprintf(" · 标签 `%s`", strings.TrimSpace(cfg.CustomTag)))
	}
	return title, sb.String()
}

func (p *Plugin) resolveCookie(ctx context.Context, cfg Config) string {
	ck := cfg.CustomCookie
	if ck == "" && cfg.CookieCloudUUID != "" && cfg.CookieCloudPassword != "" {
		cc := cookiecloud.NewClient(cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
		if c, err := cc.GetDomainCookieString(ctx, cfg.Domain); err == nil {
			ck = c
		}
	}
	return ck
}

func (p *Plugin) previewRescueNotify(ctx context.Context) (string, error) {
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	ck := p.resolveCookie(ctx, cfg)
	if ck == "" {
		return "", fmt.Errorf("未获取到憨憨站点 Cookie")
	}
	cli := &http.Client{Timeout: 25 * time.Second}
	ua := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	baseURL := "https://" + strings.TrimPrefix(strings.TrimPrefix(cfg.Domain, "https://"), "http://")
	lo, hi := parseRange(cfg.SeedingCount)

	totalScanned, eligible, _, err := p.fetchRescueCandidates(ctx, cli, baseURL, ck, ua, lo, hi, cfg.DownloadLimit, nil)
	if err != nil {
		return "", err
	}
	sample := eligible
	if len(sample) > cfg.DownloadLimit {
		sample = sample[:cfg.DownloadLimit]
	}
	title, body := buildRescueNotification(cfg, baseURL, totalScanned, len(eligible), sample, true)
	if host != nil {
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: title,
			Text:  body,
		})
	}
	return fmt.Sprintf("预览通知已发送：扫描 %d 个，符合做种 %s 共 %d 个，展示 %d 条", totalScanned, cfg.SeedingCount, len(eligible), len(sample)), nil
}

func (p *Plugin) runRescue(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	doneIDs := map[string]bool{}
	for _, h := range p.history {
		if h.Status == "已下发" {
			doneIDs[h.TorrentID] = true
		}
	}
	p.mu.RUnlock()

	ck := p.resolveCookie(ctx, cfg)
	if ck == "" {
		return "", fmt.Errorf("未获取到憨憨站点 Cookie")
	}
	dl, err := downloader.New(downloader.Config{
		Type:     cfg.DownloaderType,
		Host:     cfg.DownloaderHost,
		Username: cfg.DownloaderUser,
		Password: cfg.DownloaderPass,
	})
	if err != nil {
		return "", fmt.Errorf("初始化下载器失败: %w", err)
	}

	cli := &http.Client{Timeout: 25 * time.Second}
	ua := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	baseURL := "https://" + strings.TrimPrefix(strings.TrimPrefix(cfg.Domain, "https://"), "http://")
	lo, hi := parseRange(cfg.SeedingCount)

	totalScanned, cands, autoPasskey, err := p.fetchRescueCandidates(ctx, cli, baseURL, ck, ua, lo, hi, cfg.DownloadLimit, doneIDs)
	if err != nil {
		return "", err
	}
	passkey := cfg.Passkey
	if passkey == "" {
		passkey = autoPasskey
	}

	var addedItems []rescueCandidate
	tags := webui.SplitCSV(cfg.CustomTag)

	for _, c := range cands {
		if len(addedItems) >= cfg.DownloadLimit {
			break
		}
		dlURL := fmt.Sprintf("%s/download.php?id=%s", baseURL, c.ID)
		if passkey != "" {
			dlURL += "&passkey=" + passkey
		}
		tReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
		tReq.Header.Set("Cookie", ck)
		tReq.Header.Set("User-Agent", ua)
		tResp, terr := cli.Do(tReq)
		if terr != nil {
			continue
		}
		tBytes, _ := io.ReadAll(io.LimitReader(tResp.Body, 8<<20))
		tResp.Body.Close()
		if tResp.StatusCode >= 400 || len(tBytes) < 32 || tBytes[0] != 'd' {
			continue
		}
		if aerr := dl.AddTorrent(ctx, downloader.AddOptions{
			TorrentBytes: tBytes,
			FileName:     fmt.Sprintf("hanhan_%s.torrent", c.ID),
			SavePath:     cfg.SavePath,
			Tags:         tags,
			ForceStart:   cfg.ForceResume,
		}); aerr != nil {
			p.record(ctx, HistoryItem{
				Time:      time.Now().Format("2006-01-02 15:04:05"),
				TorrentID: c.ID,
				Title:     c.DisplayName,
				Size:      c.SizeText,
				Seeders:   c.Seeders,
				Status:    "失败: " + aerr.Error(),
			})
			continue
		}
		addedItems = append(addedItems, c)
		p.record(ctx, HistoryItem{
			Time:      time.Now().Format("2006-01-02 15:04:05"),
			TorrentID: c.ID,
			Title:     c.DisplayName,
			Size:      c.SizeText,
			Seeders:   c.Seeders,
			Status:    "已下发",
		})
	}

	p.mu.Lock()
	p.lastRun = time.Now().Format("2006-01-02 15:04:05")
	p.mu.Unlock()

	msg := fmt.Sprintf("憨憨保种区巡检完成：扫描 %d 个，符合做种 %d 个，成功救种 %d 个", totalScanned, len(cands), len(addedItems))
	if cfg.Notify && host != nil && (len(addedItems) > 0 || cfg.NotifyOnZero) {
		title, body := buildRescueNotification(cfg, baseURL, totalScanned, len(cands), addedItems, false)
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: title,
			Text:  body,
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

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "HanHanRescueSeeding 退出异常: %v\n", err)
		os.Exit(1)
	}
}
