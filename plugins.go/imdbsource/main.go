package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const kvCacheKey = "imdb_trending_cache"

type Config struct {
	Enabled   bool   `json:"enabled"`
	Proxy     bool   `json:"proxy"`
	Interests string `json:"interests"`
	Interval  int    `json:"interval"`
}

type IMDbItem struct {
	IMDbID    string  `json:"imdb_id"`
	Title     string  `json:"title"`
	Year      string  `json:"year"`
	Type      string  `json:"type"`
	Rating    float64 `json:"rating"`
	Category  string  `json:"category"`
	UpdatedAt string  `json:"updated_at"`
}

type Plugin struct {
	mu      sync.RWMutex
	runMu   sync.Mutex
	host    *pluginsdk.HostClient
	cfg     Config
	items   []IMDbItem
	lastRun string
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled:   false,
			Proxy:     true,
			Interests: "Anime,Documentary,Sitcom",
			Interval:  10,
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
		ID:               "ImdbSource",
		StorageNamespace: "ImdbSource",
		Name:             "IMDb源与探索",
		Version:          "1.0.0",
		Binary:           "imdbsource",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Proxy = webui.AsBool(m, "proxy", p.cfg.Proxy)
	p.cfg.Interests = strings.TrimSpace(webui.AsString(m, "interests", p.cfg.Interests))
	p.cfg.Interval = webui.AsInt(m, "interval", p.cfg.Interval)
	if p.cfg.Interval <= 0 {
		p.cfg.Interval = 10
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":   p.cfg.Enabled,
		"proxy":     p.cfg.Proxy,
		"interests": p.cfg.Interests,
		"interval":  p.cfg.Interval,
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
	p.mu.Unlock()
	if host != nil {
		var saved []IMDbItem
		if found, err := host.KVGet(ctx, kvCacheKey, &saved); err == nil && found {
			p.mu.Lock()
			p.items = saved
			p.mu.Unlock()
		}
	}
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: m.CronJobs}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	m := p.Manifest()
	if !en {
		return false, nil, nil
	}
	return true, m.SidebarNav, m.CronJobs
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.refresh(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.refresh(ctx)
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
		msg, err := p.refresh(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		p.mu.Lock()
		p.items = nil
		host := p.host
		p.mu.Unlock()
		if host != nil {
			_ = host.KVSet(r.Context(), kvCacheKey, []IMDbItem{})
		}
		webui.WriteOK(w, nil, "已清空缓存")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) serveState(w http.ResponseWriter) {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.configMapLocked()
	items := append([]IMDbItem(nil), p.items...)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(items))
	for _, it := range items {
		rows = append(rows, map[string]any{
			"imdb_id":  it.IMDbID,
			"title":    it.Title,
			"year":     it.Year,
			"type":     it.Type,
			"rating":   fmt.Sprintf("%.1f", it.Rating),
			"category": it.Category,
		})
	}
	webui.WriteOK(w, webui.PanelState{
		PluginID: "ImdbSource",
		Title:    "IMDb源与探索",
		Subtitle: "聚合 IMDb 热门榜单与兴趣专题（Anime/Documentary/Sitcom 等），支持实时刷新",
		Version:  "1.0.0",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "已缓存条目", Value: len(items)},
			{Label: "兴趣分类", Value: cfg.Interests},
			{Label: "最近刷新", Value: nonEmptyOr(lastRun, "尚未刷新")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "proxy", Label: "使用宿主代理访问 IMDb", Type: "boolean", Default: true},
			{Key: "interests", Label: "关注分类（逗号分隔）", Type: "text", Default: "Anime,Documentary,Sitcom"},
			{Key: "interval", Label: "刷新间隔（小时）", Type: "number", Default: 10},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "imdb_id", Label: "IMDb ID"},
			{Key: "title", Label: "标题"},
			{Key: "year", Label: "年份"},
			{Key: "type", Label: "类型"},
			{Key: "rating", Label: "评分"},
			{Key: "category", Label: "分类"},
		},
		History: rows,
	}, "ok")
}

func (p *Plugin) refresh(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return "", fmt.Errorf("宿主客户端未就绪")
	}

	var collected []IMDbItem
	seen := map[string]bool{}
	now := time.Now().Format("2006-01-02 15:04:05")

	// Query official public imdbapi.dev / suggestion endpoint via host NetFetch
	queries := []struct {
		label string
		url   string
	}{
		{"热门电影", "https://api.imdbapi.dev/titles?types=MOVIE&sortBy=SORT_BY_POPULARITY&limit=20"},
		{"热门剧集", "https://api.imdbapi.dev/titles?types=TV_SERIES&sortBy=SORT_BY_POPULARITY&limit=20"},
	}
	for _, interest := range webui.SplitCSV(cfg.Interests) {
		queries = append(queries, struct {
			label string
			url   string
		}{
			label: interest,
			url:   "https://api.imdbapi.dev/titles?genres=" + url.QueryEscape(interest) + "&sortBy=SORT_BY_POPULARITY&limit=10",
		})
	}

	for _, q := range queries {
		resp, err := host.NetFetch(ctx, pluginsdk.NetFetchRequest{
			Method:         http.MethodGet,
			URL:            q.url,
			UseProxy:       cfg.Proxy,
			TimeoutSeconds: 20,
			Headers:        map[string]string{"Accept": "application/json"},
		})
		if err != nil || resp == nil || resp.StatusCode >= 400 {
			continue
		}
		var body struct {
			Titles []struct {
				ID           string `json:"id"`
				Type         string `json:"type"`
				PrimaryTitle string `json:"primaryTitle"`
				StartYear    int    `json:"startYear"`
				Rating       struct {
					AggregateRating float64 `json:"aggregateRating"`
				} `json:"rating"`
			} `json:"titles"`
		}
		if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
			continue
		}
		for _, t := range body.Titles {
			if t.ID == "" || seen[t.ID] {
				continue
			}
			seen[t.ID] = true
			mt := "电影"
			if strings.Contains(strings.ToUpper(t.Type), "TV") {
				mt = "电视剧"
			}
			yr := ""
			if t.StartYear > 0 {
				yr = fmt.Sprintf("%d", t.StartYear)
			}
			collected = append(collected, IMDbItem{
				IMDbID:    t.ID,
				Title:     t.PrimaryTitle,
				Year:      yr,
				Type:      mt,
				Rating:    t.Rating.AggregateRating,
				Category:  q.label,
				UpdatedAt: now,
			})
		}
	}

	p.mu.Lock()
	if len(collected) > 0 {
		p.items = collected
	}
	p.lastRun = now
	cp := append([]IMDbItem(nil), p.items...)
	p.mu.Unlock()
	_ = host.KVSet(ctx, kvCacheKey, cp)

	return fmt.Sprintf("IMDb 榜单刷新完成：获取 %d 条热门影视", len(collected)), nil
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "ImdbSource 退出异常: %v\n", err)
		os.Exit(1)
	}
}
