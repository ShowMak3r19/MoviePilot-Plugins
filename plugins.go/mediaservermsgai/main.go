package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	Enabled              bool     `json:"enabled"`
	Types                []string `json:"types"`
	AggregateEnabled     bool     `json:"aggregate_enabled"`
	AggregateTime        int      `json:"aggregate_time"`
	SmartCategoryEnabled bool     `json:"smart_category_enabled"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Event  string `json:"event"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Count  int    `json:"count"`
}

type webhookEvent struct {
	Event       string `json:"Event"`
	Title       string `json:"Title"`
	Description string `json:"Description"`
	Server      struct {
		Name string `json:"Name"`
	} `json:"Server"`
	User struct {
		Name string `json:"Name"`
	} `json:"User"`
	Session struct {
		Client     string `json:"Client"`
		DeviceName string `json:"DeviceName"`
		RemoteEnd  string `json:"RemoteEndPoint"`
	} `json:"Session"`
	Item struct {
		ID                string            `json:"Id"`
		Name              string            `json:"Name"`
		Type              string            `json:"Type"`
		SeriesName        string            `json:"SeriesName"`
		SeriesID          string            `json:"SeriesId"`
		ProductionYear    int               `json:"ProductionYear"`
		ParentIndexNumber int               `json:"ParentIndexNumber"`
		IndexNumber       int               `json:"IndexNumber"`
		Overview          string            `json:"Overview"`
		CommunityRating   float64           `json:"CommunityRating"`
		Genres            []string          `json:"Genres"`
		ProviderIds       map[string]string `json:"ProviderIds"`
	} `json:"Item"`
}

type pendingBucket struct {
	events []*webhookEvent
	timer  *time.Timer
}

type Plugin struct {
	mu      sync.RWMutex
	aggMu   sync.Mutex
	host    *pluginsdk.HostClient
	cfg     Config
	history []HistoryItem
	buckets map[string]*pendingBucket
	dedupe  map[string]time.Time
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func defaultTypes() []string {
	return []string{
		"library.new",
		"playback.start",
		"playback.stop",
		"item.rate",
		"user.authenticated",
		"user.authenticationfailed",
		"system.webhooktest",
		"system.notificationtest",
	}
}

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled:              false,
			Types:                defaultTypes(),
			AggregateEnabled:     true,
			AggregateTime:        15,
			SmartCategoryEnabled: true,
		},
		buckets: make(map[string]*pendingBucket),
		dedupe:  make(map[string]time.Time),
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
		ID:               "MediaServerMsgAI",
		StorageNamespace: "mediaservermsgai",
		Name:             "媒体库服务器通知AI版",
		Version:          "1.0.0",
		Binary:           "mediaservermsgai",
	}
}

func normalizeTypes(raw any) []string {
	var items []string
	switch v := raw.(type) {
	case []any:
		for _, it := range v {
			items = append(items, fmt.Sprint(it))
		}
	case []string:
		items = v
	case string:
		items = webui.SplitCSV(v)
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range items {
		for _, seg := range strings.Split(s, "|") {
			k := strings.ToLower(strings.TrimSpace(seg))
			if k != "" && !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	if len(out) == 0 {
		return defaultTypes()
	}
	return out
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	if v, ok := m["types"]; ok && v != nil {
		p.cfg.Types = normalizeTypes(v)
	}
	p.cfg.AggregateEnabled = webui.AsBool(m, "aggregate_enabled", p.cfg.AggregateEnabled)
	p.cfg.AggregateTime = webui.AsInt(m, "aggregate_time", p.cfg.AggregateTime)
	if p.cfg.AggregateTime <= 0 {
		p.cfg.AggregateTime = 15
	}
	p.cfg.SmartCategoryEnabled = webui.AsBool(m, "smart_category_enabled", p.cfg.SmartCategoryEnabled)
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":                p.cfg.Enabled,
		"types":                  strings.Join(p.cfg.Types, ","),
		"aggregate_enabled":      p.cfg.AggregateEnabled,
		"aggregate_time":         p.cfg.AggregateTime,
		"smart_category_enabled": p.cfg.SmartCategoryEnabled,
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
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
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav}, nil
}

func (p *Plugin) Stop(_ context.Context) error {
	p.aggMu.Lock()
	for _, b := range p.buckets {
		if b.timer != nil {
			b.timer.Stop()
		}
	}
	p.buckets = make(map[string]*pendingBucket)
	p.aggMu.Unlock()
	return nil
}

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	m := p.Manifest()
	if !en {
		return false, nil, nil
	}
	return true, m.SidebarNav, nil
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req.Action == "/config" && (req.Method == http.MethodPost || req.Method == http.MethodPut) {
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
	case clean == "/clear" && r.Method == http.MethodPost:
		p.mu.Lock()
		p.history = nil
		host := p.host
		p.mu.Unlock()
		if host != nil {
			_ = host.KVSet(r.Context(), kvHistoryKey, []HistoryItem{})
		}
		webui.WriteOK(w, nil, "已清空历史")
	case clean == "/webhook" || clean == "/webhook/":
		p.handleWebhook(w, r)
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) serveState(w http.ResponseWriter) {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.configMapLocked()
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":   h.Time,
			"event":  h.Event,
			"title":  h.Title,
			"count":  h.Count,
			"detail": h.Detail,
		})
	}
	webui.WriteOK(w, webui.PanelState{
		PluginID: "MediaServerMsgAI",
		Title:    "媒体库服务器通知AI版",
		Subtitle: "接收 Emby Webhook，融合 TMDB 元数据与剧集聚合推送清爽版消息通知",
		Version:  "1.0.0",
		Enabled:  cfg.Enabled,
		CanRun:   false,
		Notice:   "Emby Webhook 地址：http://<MP地址>:<端口>/api/v1/plugin/proxy/MediaServerMsgAI/webhook?token=<API_TOKEN>\n事件可勾选：library.new, playback.start, playback.stop, user.authenticated 等",
		KPIs: []webui.KPI{
			{Label: "已推送条数", Value: len(hist)},
			{Label: "剧集聚合窗口(秒)", Value: cfg.AggregateTime},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "aggregate_enabled", Label: "启用剧集入库聚合", Type: "boolean", Default: true},
			{Key: "aggregate_time", Label: "聚合等待秒数", Type: "number", Default: 15},
			{Key: "smart_category_enabled", Label: "启用智能分类标签", Type: "boolean", Default: true},
			{Key: "types", Label: "监听事件列表（逗号分隔）", Type: "textarea", Full: true, Default: strings.Join(defaultTypes(), ",")},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "event", Label: "事件"},
			{Key: "title", Label: "标题"},
			{Key: "count", Label: "合并数"},
			{Key: "detail", Label: "内容摘要"},
		},
		History: rows,
	}, "ok")
}

func (p *Plugin) handleWebhook(w http.ResponseWriter, r *http.Request) {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if !cfg.Enabled {
		webui.WriteOK(w, map[string]any{"skipped": true}, "插件未启用")
		return
	}
	ev, err := parseWebhook(r)
	if err != nil {
		webui.WriteErr(w, http.StatusBadRequest, err.Error())
		return
	}
	evName := strings.ToLower(strings.TrimSpace(ev.Event))
	if !isEventAllowed(evName, cfg.Types) {
		webui.WriteOK(w, map[string]any{"ignored": ev.Event}, "事件不在监听列表")
		return
	}

	// Aggregate episodes for library.new
	if cfg.AggregateEnabled && evName == "library.new" && strings.EqualFold(ev.Item.Type, "Episode") && (ev.Item.SeriesID != "" || ev.Item.SeriesName != "") {
		key := ev.Item.SeriesID
		if key == "" {
			key = ev.Item.SeriesName
		}
		p.enqueueAggregate(key, ev, time.Duration(cfg.AggregateTime)*time.Second)
		webui.WriteOK(w, map[string]any{"queued": true, "series": key}, "已进入聚合队列")
		return
	}

	go p.processSingle(context.Background(), ev)
	webui.WriteOK(w, map[string]any{"accepted": true}, "已接收处理")
}

func (p *Plugin) enqueueAggregate(seriesKey string, ev *webhookEvent, wait time.Duration) {
	p.aggMu.Lock()
	defer p.aggMu.Unlock()
	b, ok := p.buckets[seriesKey]
	if !ok {
		b = &pendingBucket{}
		p.buckets[seriesKey] = b
	}
	b.events = append(b.events, ev)
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer = time.AfterFunc(wait, func() {
		p.flushAggregate(seriesKey)
	})
}

func (p *Plugin) flushAggregate(seriesKey string) {
	p.aggMu.Lock()
	b, ok := p.buckets[seriesKey]
	delete(p.buckets, seriesKey)
	p.aggMu.Unlock()
	if !ok || len(b.events) == 0 {
		return
	}
	if len(b.events) == 1 {
		p.processSingle(context.Background(), b.events[0])
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	first := b.events[0]
	seriesName := first.Item.SeriesName
	if seriesName == "" {
		seriesName = first.Item.Name
	}
	epMap := map[int][]int{}
	for _, e := range b.events {
		s := e.Item.ParentIndexNumber
		if s <= 0 {
			s = 1
		}
		if e.Item.IndexNumber > 0 {
			epMap[s] = append(epMap[s], e.Item.IndexNumber)
		}
	}
	var ranges []string
	var seasons []int
	for s := range epMap {
		seasons = append(seasons, s)
	}
	sort.Ints(seasons)
	for _, s := range seasons {
		ranges = append(ranges, fmt.Sprintf("S%02d %s", s, formatEpisodeRange(epMap[s])))
	}
	epSummary := strings.Join(ranges, " / ")
	if epSummary == "" {
		epSummary = fmt.Sprintf("共 %d 集", len(b.events))
	}

	poster, rating, genres := p.enrichTMDB(ctx, first, "tv", seriesName)
	title := fmt.Sprintf("📺 新剧入库：%s（%s）", seriesName, epSummary)
	var lines []string
	lines = append(lines, fmt.Sprintf("📅 更新集数：%s（共 %d 集）", epSummary, len(b.events)))
	if rating > 0 {
		lines = append(lines, fmt.Sprintf("⭐ TMDB 评分：%.1f", rating))
	}
	if len(genres) > 0 {
		lines = append(lines, fmt.Sprintf("🏷️ 分类：%s", strings.Join(genres, " / ")))
	}
	if first.Server.Name != "" {
		lines = append(lines, fmt.Sprintf("🖥️ 媒体服：%s", first.Server.Name))
	}
	text := strings.Join(lines, "\n")
	p.sendAndRecord(ctx, "library.new(聚合)", title, text, poster, len(b.events))
}

func (p *Plugin) processSingle(ctx context.Context, ev *webhookEvent) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	evName := strings.ToLower(strings.TrimSpace(ev.Event))

	// Short dedupe (2s)
	dkey := fmt.Sprintf("%s|%s|%s|%s", evName, ev.Item.ID, ev.User.Name, ev.Session.Client)
	p.mu.Lock()
	if ts, ok := p.dedupe[dkey]; ok && time.Since(ts) < 2*time.Second {
		p.mu.Unlock()
		return
	}
	p.dedupe[dkey] = time.Now()
	p.mu.Unlock()

	switch {
	case strings.Contains(evName, "webhooktest") || strings.Contains(evName, "notificationtest"):
		p.sendAndRecord(ctx, evName, "🔔 Emby Webhook 测试通知", fmt.Sprintf("服务器：%s\n状态：链路正常", ev.Server.Name), "", 1)
		return
	case strings.Contains(evName, "authenticated"):
		status := "登录成功"
		if strings.Contains(evName, "failed") {
			status = "登录失败"
		}
		txt := fmt.Sprintf("用户：%s\n客户端：%s (%s)\nIP：%s", ev.User.Name, ev.Session.Client, ev.Session.DeviceName, ev.Session.RemoteEnd)
		p.sendAndRecord(ctx, evName, fmt.Sprintf("🔐 Emby %s：%s", status, ev.User.Name), txt, "", 1)
		return
	}

	mediaType := "movie"
	displayTitle := ev.Item.Name
	if strings.EqualFold(ev.Item.Type, "Episode") {
		mediaType = "tv"
		if ev.Item.SeriesName != "" {
			displayTitle = fmt.Sprintf("%s S%02dE%02d %s", ev.Item.SeriesName, ev.Item.ParentIndexNumber, ev.Item.IndexNumber, ev.Item.Name)
		}
	} else if strings.EqualFold(ev.Item.Type, "Series") || strings.EqualFold(ev.Item.Type, "Season") {
		mediaType = "tv"
	}

	queryTitle := ev.Item.Name
	if ev.Item.SeriesName != "" {
		queryTitle = ev.Item.SeriesName
	}
	poster, rating, genres := p.enrichTMDB(ctx, ev, mediaType, queryTitle)

	prefix := "🎬 媒体通知"
	switch {
	case evName == "library.new":
		if mediaType == "tv" {
			prefix = "📺 新剧入库"
		} else {
			prefix = "🎬 新片入库"
		}
	case strings.Contains(evName, "playback.start") || strings.Contains(evName, "media.play"):
		prefix = "▶️ 开始播放"
	case strings.Contains(evName, "playback.stop") || strings.Contains(evName, "media.stop"):
		prefix = "⏹️ 停止播放"
	case strings.Contains(evName, "item.rate") || strings.Contains(evName, "markplayed"):
		prefix = "⭐ 评分/标记"
	}

	title := fmt.Sprintf("%s：%s", prefix, displayTitle)
	var lines []string
	if ev.User.Name != "" {
		lines = append(lines, fmt.Sprintf("👤 用户：%s", ev.User.Name))
	}
	if ev.Session.Client != "" {
		lines = append(lines, fmt.Sprintf("📱 设备：%s / %s", ev.Session.Client, ev.Session.DeviceName))
	}
	if ev.Item.ProductionYear > 0 {
		lines = append(lines, fmt.Sprintf("📅 年份：%d", ev.Item.ProductionYear))
	}
	if rating > 0 {
		lines = append(lines, fmt.Sprintf("⭐ 评分：%.1f", rating))
	}
	if len(genres) > 0 {
		lines = append(lines, fmt.Sprintf("🏷️ 分类：%s", strings.Join(genres, " / ")))
	}
	if ov := strings.TrimSpace(ev.Item.Overview); ov != "" {
		runes := []rune(ov)
		if len(runes) > 120 {
			ov = string(runes[:120]) + "..."
		}
		lines = append(lines, fmt.Sprintf("📝 简介：%s", ov))
	}
	p.sendAndRecord(ctx, evName, title, strings.Join(lines, "\n"), poster, 1)
}

func (p *Plugin) enrichTMDB(ctx context.Context, ev *webhookEvent, mediaType, queryTitle string) (poster string, rating float64, genres []string) {
	rating = ev.Item.CommunityRating
	genres = ev.Item.Genres
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	tmdbID := 0
	for k, v := range ev.Item.ProviderIds {
		if strings.EqualFold(k, "tmdb") {
			tmdbID, _ = strconv.Atoi(strings.TrimSpace(v))
			break
		}
	}
	if tmdbID > 0 {
		if meta, err := host.GetTMDBMetadata(ctx, mediaType, tmdbID, "zh-CN"); err == nil && meta != nil && meta.TMDBID > 0 {
			if meta.PosterPath != "" {
				poster = meta.PosterPath
			}
			if meta.VoteAverage > 0 {
				rating = meta.VoteAverage
			}
			return
		}
	}
	if queryTitle != "" {
		mt := "电影"
		if mediaType == "tv" {
			mt = "电视剧"
		}
		yr := ""
		if ev.Item.ProductionYear > 0 {
			yr = strconv.Itoa(ev.Item.ProductionYear)
		}
		if meta, err := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{Name: queryTitle, Year: yr, MediaType: mt}); err == nil && meta != nil && meta.TMDBID > 0 {
			if meta.PosterPath != "" {
				poster = meta.PosterPath
			}
			if meta.VoteAverage > 0 {
				rating = meta.VoteAverage
			}
		}
	}
	return
}

func (p *Plugin) sendAndRecord(ctx context.Context, evName, title, text, image string, count int) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host != nil {
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "媒体服务器",
			Title: title,
			Text:  text,
			Image: image,
		})
	}
	item := HistoryItem{
		Time:   time.Now().Format("2006-01-02 15:04:05"),
		Event:  evName,
		Title:  title,
		Detail: strings.ReplaceAll(text, "\n", " | "),
		Count:  count,
	}
	p.mu.Lock()
	p.history = append([]HistoryItem{item}, p.history...)
	if len(p.history) > maxHistory {
		p.history = p.history[:maxHistory]
	}
	cp := append([]HistoryItem(nil), p.history...)
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvHistoryKey, cp)
	}
}

func formatEpisodeRange(eps []int) string {
	if len(eps) == 0 {
		return ""
	}
	uniq := map[int]bool{}
	var sorted []int
	for _, e := range eps {
		if !uniq[e] {
			uniq[e] = true
			sorted = append(sorted, e)
		}
	}
	sort.Ints(sorted)
	var parts []string
	start, prev := sorted[0], sorted[0]
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == prev+1 {
			prev = sorted[i]
			continue
		}
		if start == prev {
			parts = append(parts, fmt.Sprintf("E%02d", start))
		} else {
			parts = append(parts, fmt.Sprintf("E%02d-E%02d", start, prev))
		}
		start, prev = sorted[i], sorted[i]
	}
	if start == prev {
		parts = append(parts, fmt.Sprintf("E%02d", start))
	} else {
		parts = append(parts, fmt.Sprintf("E%02d-E%02d", start, prev))
	}
	return strings.Join(parts, ",")
}

func isEventAllowed(ev string, allowed []string) bool {
	if ev == "" {
		return false
	}
	for _, a := range allowed {
		if strings.EqualFold(a, ev) {
			return true
		}
	}
	return false
}

func parseWebhook(r *http.Request) (*webhookEvent, error) {
	defer r.Body.Close()
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	var raw []byte
	if strings.Contains(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return nil, err
		}
		s := r.FormValue("data")
		if s == "" {
			s = r.FormValue("payload")
		}
		raw = []byte(s)
	} else {
		var err error
		raw, err = io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			return nil, err
		}
	}
	var ev webhookEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "MediaServerMsgAI 退出异常: %v\n", err)
		os.Exit(1)
	}
}
