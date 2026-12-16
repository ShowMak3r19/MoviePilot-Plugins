package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	kvCacheKey    = "imdb_trending_cache"
	imdbGraphQL   = "https://caching.graphql.imdb.com/"
	imdbUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// Subset of official IMDb interest IDs (from wumode/MoviePilot-Plugins officialapi.py).
var imdbInterestIDs = map[string]string{
	"action":      "in0000001",
	"adventure":   "in0000012",
	"animation":   "in0000026",
	"anime":       "in0000027",
	"comedy":      "in0000034",
	"sitcom":      "in0000044",
	"crime":       "in0000052",
	"documentary": "in0000060",
	"docuseries":  "in0000061",
	"drama":       "in0000076",
	"family":      "in0000090",
	"fantasy":     "in0000098",
	"horror":      "in0000105",
	"mystery":     "in0000139",
	"romance":     "in0000152",
	"sci-fi":      "in0000162",
	"scifi":       "in0000162",
	"sport":       "in0000174",
	"thriller":    "in0000186",
	"western":     "in0000191",
	"isekai":      "in0000201",
	"mecha":       "in0000204",
	"shonen":      "in0000206",
	"slice of life": "in0000208",
}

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
	httpCli *http.Client
	cfg     Config
	items   []IMDbItem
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
		httpCli: &http.Client{Timeout: 20 * time.Second},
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
		Version:          "1.0.2",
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
		p.clearHistory(r.Context())
		webui.WriteOK(w, nil, "已清空历史")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) clearHistory(ctx context.Context) {
		p.mu.Lock()
		p.items = nil
		host := p.host
		p.mu.Unlock()
		if host != nil {
			_ = host.KVSet(ctx, kvCacheKey, []IMDbItem{})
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
	items := append([]IMDbItem(nil), p.items...)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(items))
	for _, it := range items {
		ratingStr := "-"
		if it.Rating > 0 {
			ratingStr = fmt.Sprintf("%.1f", it.Rating)
		}
		rows = append(rows, map[string]any{
			"imdb_id":  it.IMDbID,
			"title":    it.Title,
			"year":     it.Year,
			"type":     it.Type,
			"rating":   ratingStr,
			"category": it.Category,
		})
	}
	return webui.PanelState{
		PluginID: "ImdbSource",
		Title:    "IMDb源与探索",
		Subtitle: "对接 IMDb 官方 GraphQL 聚合热门榜单与兴趣专题（Anime/Documentary/Sitcom 等），支持实时刷新",
		Version:  "1.0.2",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "已缓存条目", Value: len(items)},
			{Label: "兴趣分类", Value: cfg.Interests},
			{Label: "最近刷新", Value: nonEmptyOr(lastRun, "尚未刷新")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "proxy", Label: "优先环境代理访问 IMDb", Type: "boolean", Default: true},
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
	}
}

func (p *Plugin) queryGraphQL(ctx context.Context, first int, constraintExpr string) ([]IMDbItem, error) {
	q := fmt.Sprintf(`query {
  advancedTitleSearch(
    first: %d
    sort: {sortBy: POPULARITY, sortOrder: ASC}
    constraints: {%s}
  ) {
    edges {
      node {
        title {
          id
          titleText { text }
          releaseYear { year }
          ratingsSummary { aggregateRating }
          titleType { id }
        }
      }
    }
  }
}`, first, constraintExpr)

	payload, err := json.Marshal(map[string]any{"query": q})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, imdbGraphQL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/graphql+json, application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-imdb-client-name", "imdb-web-next-localized")
	req.Header.Set("User-Agent", imdbUserAgent)

	resp, err := p.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("IMDb GraphQL HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Data struct {
			AdvancedTitleSearch struct {
				Edges []struct {
					Node struct {
						Title struct {
							ID        string `json:"id"`
							TitleText struct {
								Text string `json:"text"`
							} `json:"titleText"`
							ReleaseYear *struct {
								Year int `json:"year"`
							} `json:"releaseYear"`
							RatingsSummary *struct {
								AggregateRating float64 `json:"aggregateRating"`
							} `json:"ratingsSummary"`
							TitleType struct {
								ID string `json:"id"`
							} `json:"titleType"`
						} `json:"title"`
					} `json:"node"`
				} `json:"edges"`
			} `json:"advancedTitleSearch"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}

	out := make([]IMDbItem, 0, len(parsed.Data.AdvancedTitleSearch.Edges))
	for _, edge := range parsed.Data.AdvancedTitleSearch.Edges {
		t := edge.Node.Title
		if t.ID == "" || t.TitleText.Text == "" {
			continue
		}
		mt := "电影"
		tid := strings.ToLower(t.TitleType.ID)
		if strings.Contains(tid, "tvseries") || strings.Contains(tid, "miniseries") || strings.Contains(tid, "tvshort") {
			mt = "电视剧"
		}
		yr := ""
		if t.ReleaseYear != nil && t.ReleaseYear.Year > 0 {
			yr = fmt.Sprintf("%d", t.ReleaseYear.Year)
		}
		rating := 0.0
		if t.RatingsSummary != nil {
			rating = t.RatingsSummary.AggregateRating
		}
		out = append(out, IMDbItem{
			IMDbID: t.ID,
			Title:  t.TitleText.Text,
			Year:   yr,
			Type:   mt,
			Rating: rating,
		})
	}
	return out, nil
}

func (p *Plugin) refresh(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	var collected []IMDbItem
	seen := map[string]bool{}
	now := time.Now().Format("2006-01-02 15:04:05")

	type spec struct {
		label      string
		first      int
		constraint string
	}
	queries := []spec{
		{"热门电影", 20, `titleTypeConstraint: {anyTitleTypeIds: ["movie"]}`},
		{"热门剧集", 20, `titleTypeConstraint: {anyTitleTypeIds: ["tvSeries", "tvMiniSeries"]}`},
	}
	for _, interest := range webui.SplitCSV(cfg.Interests) {
		key := strings.ToLower(strings.TrimSpace(interest))
		if inID, ok := imdbInterestIDs[key]; ok {
			queries = append(queries, spec{
				label:      interest,
				first:      12,
				constraint: fmt.Sprintf(`interestConstraint: {allInterestIds: ["%s"]}`, inID),
			})
		} else {
			safeGenre := strings.ReplaceAll(interest, `"`, "")
			queries = append(queries, spec{
				label:      interest,
				first:      12,
				constraint: fmt.Sprintf(`genreConstraint: {allGenreIds: ["%s"]}`, safeGenre),
			})
		}
	}

	var firstErr error
	for _, q := range queries {
		items, err := p.queryGraphQL(ctx, q.first, q.constraint)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, it := range items {
			if seen[it.IMDbID] {
				continue
			}
			seen[it.IMDbID] = true
			it.Category = q.label
			it.UpdatedAt = now
			collected = append(collected, it)
		}
	}

	p.mu.Lock()
	if len(collected) > 0 {
		p.items = collected
	}
	p.lastRun = now
	cp := append([]IMDbItem(nil), p.items...)
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvCacheKey, cp)
	}

	if len(collected) == 0 && firstErr != nil {
		return fmt.Sprintf("IMDb 榜单刷新失败: %v", firstErr), firstErr
	}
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
