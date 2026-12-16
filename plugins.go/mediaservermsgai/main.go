package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey           = "msgai_history"
	maxHistory             = 80
	defaultOverviewMaxLen  = 150
	defaultEmbyFallbackImg = "https://raw.githubusercontent.com/qqcomeup/MoviePilot-Plugins/bb3ca257f74cf000640f9ebadab257bb0850baac/icons/11-11.jpg"
)

var (
	rePathTMDBID  = regexp.MustCompile(`(?i)[\[{](?:tmdbid|tmdb)[=-](\d+)[\]}]`)
	reSeasonDir   = regexp.MustCompile(`(?i)^(?:Season|季|S\d)`)
	reDescEpRange = regexp.MustCompile(`(?i)S\d+\s*E\d+`)
)

// Country/region mapping supporting both ISO-3166 codes and Emby English country names.
var countryCNMap = map[string]string{
	"CN": "中国大陆", "CHINA": "中国大陆", "MAINLAND CHINA": "中国大陆",
	"US": "美国", "USA": "美国", "UNITED STATES": "美国", "UNITED STATES OF AMERICA": "美国",
	"JP": "日本", "JAPAN": "日本",
	"KR": "韩国", "SOUTH KOREA": "韩国", "KOREA": "韩国",
	"HK": "中国香港", "HONG KONG": "中国香港",
	"TW": "中国台湾", "TAIWAN": "中国台湾",
	"GB": "英国", "UK": "英国", "UNITED KINGDOM": "英国",
	"FR": "法国", "FRANCE": "法国",
	"DE": "德国", "GERMANY": "德国",
	"IT": "意大利", "ITALY": "意大利",
	"ES": "西班牙", "SPAIN": "西班牙",
	"IN": "印度", "INDIA": "印度",
	"TH": "泰国", "THAILAND": "泰国",
	"RU": "俄罗斯", "RUSSIA": "俄罗斯",
	"CA": "加拿大", "CANADA": "加拿大",
	"AU": "澳大利亚", "AUSTRALIA": "澳大利亚",
	"SG": "新加坡", "SINGAPORE": "新加坡",
	"MY": "马来西亚", "MALAYSIA": "马来西亚",
	"VN": "越南", "VIETNAM": "越南",
	"PH": "菲律宾", "PHILIPPINES": "菲律宾",
	"ID": "印度尼西亚", "INDONESIA": "印度尼西亚",
	"BR": "巴西", "BRAZIL": "巴西",
	"MX": "墨西哥", "MEXICO": "墨西哥",
	"AR": "阿根廷", "ARGENTINA": "阿根廷",
	"NL": "荷兰", "NETHERLANDS": "荷兰",
	"BE": "比利时", "BELGIUM": "比利时",
	"SE": "瑞典", "SWEDEN": "瑞典",
	"DK": "丹麦", "DENMARK": "丹麦",
	"NO": "挪威", "NORWAY": "挪威",
	"FI": "芬兰", "FINLAND": "芬兰",
	"PL": "波兰", "POLAND": "波兰",
	"TR": "土耳其", "TURKEY": "土耳其",
	"IE": "爱尔兰", "IRELAND": "爱尔兰",
	"NZ": "新西兰", "NEW ZEALAND": "新西兰",
	"CH": "瑞士", "SWITZERLAND": "瑞士",
	"AT": "奥地利", "AUSTRIA": "奥地利",
}

var statusCNMap = map[string]string{
	"ended":            "已完结",
	"returning series": "连载中",
	"continuing":       "连载中",
	"canceled":         "已取消",
	"cancelled":        "已取消",
	"in production":    "制作中",
	"planned":          "计划中",
	"released":         "已上映",
}

var webhookActionCN = map[string]string{
	"library.new":               "已入库",
	"system.webhooktest":        "测试",
	"system.notificationtest":   "测试",
	"playback.start":            "开始播放",
	"playback.stop":             "停止播放",
	"playback.pause":            "暂停播放",
	"playback.unpause":          "继续播放",
	"user.authenticated":        "登录成功",
	"user.authenticationfailed": "登录失败",
	"media.play":                "开始播放",
	"media.stop":                "停止播放",
	"media.pause":               "暂停播放",
	"media.resume":              "继续播放",
	"item.rate":                 "标记了",
	"item.markplayed":           "标记已播放",
	"item.markunplayed":         "标记未播放",
	"playbackstart":             "开始播放",
	"playbackstop":              "停止播放",
}

type Config struct {
	Enabled              bool     `json:"enabled"`
	Types                []string `json:"types"`
	AggregateEnabled     bool     `json:"aggregate_enabled"`
	AggregateTime        int      `json:"aggregate_time"`
	SmartCategoryEnabled bool     `json:"smart_category_enabled"`
	OverviewMaxLength    int      `json:"overview_max_length"`
	EmbyHost             string   `json:"emby_host"`
	EmbyAPIKey           string   `json:"emby_api_key"`
	TGBotToken           string   `json:"tg_bot_token"`
	TGChatID             string   `json:"tg_chat_id"`
	TGAPIBase            string   `json:"tg_api_base"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Event  string `json:"event"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Count  int    `json:"count"`
}

type embyPerson struct {
	Name string `json:"Name"`
	Type string `json:"Type"`
}

type embyItem struct {
	ID                  string            `json:"Id"`
	Name                string            `json:"Name"`
	SeriesName          string            `json:"SeriesName"`
	SeriesID            string            `json:"SeriesId"`
	Type                string            `json:"Type"`
	Path                string            `json:"Path"`
	IsFolder            bool              `json:"IsFolder"`
	ProductionYear      int               `json:"ProductionYear"`
	IndexNumber         int               `json:"IndexNumber"`
	ParentIndexNumber   int               `json:"ParentIndexNumber"`
	CommunityRating     float64           `json:"CommunityRating"`
	Status              string            `json:"Status"`
	Genres              []string          `json:"Genres"`
	ProductionLocations []string          `json:"ProductionLocations"`
	Overview            string            `json:"Overview"`
	ProviderIds         map[string]string `json:"ProviderIds"`
	People              []embyPerson      `json:"People"`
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
	Item embyItem `json:"Item"`
}

type pendingBucket struct {
	events []*webhookEvent
	timer  *time.Timer
}

type Plugin struct {
	mu      sync.RWMutex
	host    *pluginsdk.HostClient
	httpCli *http.Client
	cfg     Config
	history []HistoryItem
	dedupe  map[string]time.Time

	aggMu   sync.Mutex
	buckets map[string]*pendingBucket
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func defaultTypes() []string {
	return []string{
		"library.new",
		"playback.start", "media.play", "playbackstart",
		"playback.stop", "media.stop", "playbackstop",
		"item.rate", "item.markplayed", "item.markunplayed",
		"user.authenticated", "user.authenticationfailed",
		"system.webhooktest", "system.notificationtest",
	}
}

func NewPlugin() *Plugin {
	return &Plugin{
		httpCli: &http.Client{Timeout: 15 * time.Second},
		cfg: Config{
			Enabled:              false,
			Types:                defaultTypes(),
			AggregateEnabled:     true,
			AggregateTime:        15,
			SmartCategoryEnabled: true,
			OverviewMaxLength:    defaultOverviewMaxLen,
		},
		dedupe:  make(map[string]time.Time),
		buckets: make(map[string]*pendingBucket),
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
		Version:          "1.0.4",
		Binary:           "mediaservermsgai",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.AggregateEnabled = webui.AsBool(m, "aggregate_enabled", p.cfg.AggregateEnabled)
	p.cfg.AggregateTime = webui.AsInt(m, "aggregate_time", p.cfg.AggregateTime)
	if p.cfg.AggregateTime <= 0 {
		p.cfg.AggregateTime = 15
	}
	p.cfg.SmartCategoryEnabled = webui.AsBool(m, "smart_category_enabled", p.cfg.SmartCategoryEnabled)
	p.cfg.OverviewMaxLength = webui.AsInt(m, "overview_max_length", p.cfg.OverviewMaxLength)
	if p.cfg.OverviewMaxLength <= 0 {
		p.cfg.OverviewMaxLength = defaultOverviewMaxLen
	}
	if h := strings.TrimRight(strings.TrimSpace(webui.AsString(m, "emby_host", "")), "/"); h != "" {
		p.cfg.EmbyHost = h
	}
	if k := strings.TrimSpace(webui.AsString(m, "emby_api_key", "")); k != "" {
		p.cfg.EmbyAPIKey = k
	}
	if tk := strings.TrimSpace(webui.AsString(m, "tg_bot_token", "")); tk != "" {
		p.cfg.TGBotToken = tk
	}
	if cid := strings.TrimSpace(webui.AsString(m, "tg_chat_id", "")); cid != "" {
		p.cfg.TGChatID = cid
	}
	if base := strings.TrimRight(strings.TrimSpace(webui.AsString(m, "tg_api_base", "")), "/"); base != "" {
		p.cfg.TGAPIBase = base
	}
	if raw, ok := m["types"]; ok && raw != nil {
		var list []string
		switch v := raw.(type) {
		case []any:
			for _, it := range v {
				for _, seg := range strings.Split(fmt.Sprint(it), "|") {
					if t := strings.TrimSpace(seg); t != "" {
						list = append(list, strings.ToLower(t))
					}
				}
			}
		case string:
			for _, seg := range webui.SplitCSV(strings.ReplaceAll(v, "|", ",")) {
				list = append(list, strings.ToLower(seg))
			}
		}
		if len(list) > 0 {
			p.cfg.Types = list
		}
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":                p.cfg.Enabled,
		"types":                  strings.Join(p.cfg.Types, ","),
		"aggregate_enabled":      p.cfg.AggregateEnabled,
		"aggregate_time":         p.cfg.AggregateTime,
		"smart_category_enabled": p.cfg.SmartCategoryEnabled,
		"overview_max_length":    p.cfg.OverviewMaxLength,
		"emby_host":              p.cfg.EmbyHost,
		"emby_api_key":           p.cfg.EmbyAPIKey,
		"tg_bot_token":           p.cfg.TGBotToken,
		"tg_chat_id":             p.cfg.TGChatID,
		"tg_api_base":            p.cfg.TGAPIBase,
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
	switch req.Action {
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
	case clean == "/clear" && r.Method == http.MethodPost:
		p.clearHistory(r.Context())
		webui.WriteOK(w, nil, "已清空历史")
	case clean == "/webhook" || clean == "/webhook/":
		p.handleWebhook(w, r)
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
	return webui.PanelState{
		PluginID: "MediaServerMsgAI",
		Title:    "媒体库服务器通知AI版",
		Subtitle: "接收 Emby Webhook，融合 Emby 详情与 TMDB 元数据，按原版清爽排版与剧集聚合推送通知",
		Version:  "1.0.4",
		Enabled:  cfg.Enabled,
		CanRun:   false,
		Notice:   "Emby Webhook 地址：http://<MP地址>:<端口>/api/v1/plugin/proxy/MediaServerMsgAI/webhook?token=<API_TOKEN>&source=Emby\n已配置 Emby 详情增强与 Telegram 标题超链接 Rich HTML 卡片渲染。",
		KPIs: []webui.KPI{
			{Label: "已推送条数", Value: len(hist)},
			{Label: "剧集聚合窗口(秒)", Value: cfg.AggregateTime},
			{Label: "Emby 详情增强", Value: map[bool]string{true: "已启用", false: "未配置"}[cfg.EmbyHost != "" && cfg.EmbyAPIKey != ""]},
			{Label: "TG 标题超链", Value: map[bool]string{true: "已启用", false: "默认渠道"}[cfg.TGBotToken != "" && cfg.TGChatID != ""]},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "aggregate_enabled", Label: "启用剧集入库聚合", Type: "boolean", Default: true},
			{Key: "aggregate_time", Label: "聚合等待秒数", Type: "number", Default: 15},
			{Key: "smart_category_enabled", Label: "启用智能分类标签", Type: "boolean", Default: true},
			{Key: "overview_max_length", Label: "简介最大字数", Type: "number", Default: defaultOverviewMaxLen},
			{Key: "emby_host", Label: "Emby 地址（用于补全演员/地区/状态）", Type: "text", Placeholder: "http://192.168.0.106:8096"},
			{Key: "emby_api_key", Label: "Emby API Key", Type: "password"},
			{Key: "tg_bot_token", Label: "Telegram Bot Token（可选，用于标题 TMDB 超链接 Rich HTML）", Type: "password"},
			{Key: "tg_chat_id", Label: "Telegram Chat ID", Type: "text"},
			{Key: "tg_api_base", Label: "Telegram API 地址（留空默认官方）", Type: "text", Placeholder: "https://api.telegram.org"},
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
	}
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

type richMeta struct {
	TMDBID   int
	TMDBURL  string
	Title    string
	Year     string
	Category string
	Rating   float64
	Region   string
	Status   string
	Genres   []string
	Actors   []string
	Overview string
	ImageURL string
}

func (p *Plugin) fetchEmbyItem(ctx context.Context, itemID string) *embyItem {
	p.mu.RLock()
	host := p.cfg.EmbyHost
	apiKey := p.cfg.EmbyAPIKey
	p.mu.RUnlock()
	if host == "" || apiKey == "" || strings.TrimSpace(itemID) == "" {
		return nil
	}
	u := fmt.Sprintf("%s/emby/Items?Ids=%s&Fields=ProviderIds,Overview,Genres,People,ProductionLocations,Path,Status,Studios,ProductionYear,CommunityRating&api_key=%s",
		host, url.QueryEscape(itemID), url.QueryEscape(apiKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	resp, err := p.httpCli.Do(req)
	if err != nil || resp == nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var body struct {
		Items []embyItem `json:"Items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&body); err != nil || len(body.Items) == 0 {
		return nil
	}
	return &body.Items[0]
}

func normalizeTMDBImage(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/") {
		return "https://image.tmdb.org/t/p/w500" + s
	}
	return "https://image.tmdb.org/t/p/w500/" + s
}

func mapCountriesToCN(raw []string) string {
	var out []string
	seen := map[string]bool{}
	for _, c := range raw {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		cn, ok := countryCNMap[strings.ToUpper(c)]
		if !ok {
			cn = c
		}
		if !seen[cn] {
			seen[cn] = true
			out = append(out, cn)
			if len(out) >= 2 {
				break
			}
		}
	}
	return strings.Join(out, "、")
}

func mapStatusToCN(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if cn, ok := statusCNMap[strings.ToLower(s)]; ok {
		return cn
	}
	return s
}

func extractCategoryFromPath(rawPath, mediaType string, isFolder bool) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean(p)
	if isFolder && mediaType == "tv" {
		cat := path.Base(path.Dir(p))
		if cat != "" && cat != "." && cat != "/" {
			return cat
		}
	}
	curDir := path.Dir(p)
	if reSeasonDir.MatchString(path.Base(curDir)) {
		curDir = path.Dir(curDir)
	}
	cat := path.Base(path.Dir(curDir))
	if cat == "" || cat == "." || cat == "/" || cat == "media" || cat == "媒体库" || cat == "更新媒体库" || cat == "电影" || cat == "电视剧" {
		return ""
	}
	return cat
}

func inferSmartCategory(mediaType, region string, genres []string) string {
	gLower := strings.ToLower(strings.Join(genres, ","))
	isAnim := strings.Contains(gLower, "动画") || strings.Contains(gLower, "animation")
	isVariety := strings.Contains(gLower, "真人秀") || strings.Contains(gLower, "脱口秀") || strings.Contains(gLower, "reality") || strings.Contains(gLower, "talk")
	isDoc := strings.Contains(gLower, "纪录") || strings.Contains(gLower, "documentary")
	isCN := strings.Contains(region, "中国")
	isJP := strings.Contains(region, "日本")
	isKR := strings.Contains(region, "韩国")

	if mediaType == "movie" {
		if isAnim {
			return "动画电影"
		}
		if isCN {
			return "华语电影"
		}
		if region != "" {
			return "外语电影"
		}
		return "电影"
	}
	if isVariety {
		return "综艺"
	}
	if isAnim {
		if isJP {
			return "日番"
		}
		return "动漫"
	}
	if isDoc {
		return "纪录片"
	}
	if isCN {
		return "国产剧"
	}
	if isJP || isKR {
		return "日韩剧"
	}
	if region != "" {
		return "欧美剧"
	}
	return "剧集"
}

func getServerNameCN(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = "Nas"
	}
	if !strings.HasSuffix(strings.ToLower(name), "emby") {
		name += "Emby"
	}
	return name
}

func (p *Plugin) enrichMetadata(ctx context.Context, ev *webhookEvent, mediaType, baseTitle string) richMeta {
	p.mu.RLock()
	host := p.host
	smartCat := p.cfg.SmartCategoryEnabled
	p.mu.RUnlock()

	out := richMeta{
		Title:    baseTitle,
		Rating:   ev.Item.CommunityRating,
		Genres:   append([]string(nil), ev.Item.Genres...),
		Overview: strings.TrimSpace(ev.Item.Overview),
		Status:   mapStatusToCN(ev.Item.Status),
		Region:   mapCountriesToCN(ev.Item.ProductionLocations),
	}
	if ev.Item.ProductionYear > 0 {
		out.Year = strconv.Itoa(ev.Item.ProductionYear)
	}
	for _, pe := range ev.Item.People {
		if strings.EqualFold(pe.Type, "Actor") && strings.TrimSpace(pe.Name) != "" {
			out.Actors = append(out.Actors, strings.TrimSpace(pe.Name))
			if len(out.Actors) >= 3 {
				break
			}
		}
	}
	itemPath := ev.Item.Path
	isFolder := ev.Item.IsFolder

	// Extract TMDB ID from webhook ProviderIds or Path
	for k, v := range ev.Item.ProviderIds {
		if strings.EqualFold(k, "tmdb") {
			out.TMDBID, _ = strconv.Atoi(strings.TrimSpace(v))
			break
		}
	}
	if out.TMDBID == 0 && itemPath != "" {
		if m := rePathTMDBID.FindStringSubmatch(itemPath); len(m) == 2 {
			out.TMDBID, _ = strconv.Atoi(m[1])
		}
	}

	// Enrich from local Emby API (Series item preferred for TV episodes to get actors/region/status/TMDB)
	lookupID := ev.Item.ID
	if mediaType == "tv" && strings.TrimSpace(ev.Item.SeriesID) != "" {
		lookupID = ev.Item.SeriesID
	}
	if detail := p.fetchEmbyItem(ctx, lookupID); detail != nil {
		if out.TMDBID == 0 {
			for k, v := range detail.ProviderIds {
				if strings.EqualFold(k, "tmdb") {
					out.TMDBID, _ = strconv.Atoi(strings.TrimSpace(v))
					break
				}
			}
		}
		if detail.ProductionYear > 0 && out.Year == "" {
			out.Year = strconv.Itoa(detail.ProductionYear)
		}
		if detail.CommunityRating > 0 && out.Rating == 0 {
			out.Rating = detail.CommunityRating
		}
		if out.Status == "" {
			out.Status = mapStatusToCN(detail.Status)
		}
		if out.Region == "" {
			out.Region = mapCountriesToCN(detail.ProductionLocations)
		}
		if len(out.Genres) == 0 && len(detail.Genres) > 0 {
			out.Genres = append([]string(nil), detail.Genres...)
		}
		if len(out.Actors) == 0 {
			for _, pe := range detail.People {
				if strings.EqualFold(pe.Type, "Actor") && strings.TrimSpace(pe.Name) != "" {
					out.Actors = append(out.Actors, strings.TrimSpace(pe.Name))
					if len(out.Actors) >= 3 {
						break
					}
				}
			}
		}
		if out.Overview == "" {
			out.Overview = strings.TrimSpace(detail.Overview)
		}
		if itemPath == "" {
			itemPath = detail.Path
			isFolder = detail.IsFolder
		}
		if out.TMDBID == 0 && detail.Path != "" {
			if m := rePathTMDBID.FindStringSubmatch(detail.Path); len(m) == 2 {
				out.TMDBID, _ = strconv.Atoi(m[1])
			}
		}
	}

	// Enrich from host TMDB metadata (authoritative Chinese overview, backdrop, rating, genres)
	if host != nil {
		var meta *pluginsdk.TMDBMetadataResponse
		if out.TMDBID > 0 {
			if m, err := host.GetTMDBMetadata(ctx, mediaType, out.TMDBID, "zh-CN"); err == nil && m != nil && m.TMDBID > 0 {
				meta = m
			}
		}
		if meta == nil && baseTitle != "" {
			mt := "电影"
			if mediaType == "tv" {
				mt = "电视剧"
			}
			if m, err := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{Name: baseTitle, Year: out.Year, MediaType: mt}); err == nil && m != nil && m.TMDBID > 0 {
				meta = m
			}
		}
		if meta != nil {
			if meta.TMDBID > 0 {
				out.TMDBID = meta.TMDBID
			}
			if strings.TrimSpace(meta.Title) != "" {
				out.Title = strings.TrimSpace(meta.Title)
			}
			if strings.TrimSpace(meta.Year) != "" {
				out.Year = strings.TrimSpace(meta.Year)
			}
			if meta.VoteAverage > 0 {
				out.Rating = meta.VoteAverage
			}
			if len(meta.Genres) > 0 {
				out.Genres = append([]string(nil), meta.Genres...)
			}
			if strings.TrimSpace(meta.Overview) != "" {
				out.Overview = strings.TrimSpace(meta.Overview)
			}
			// Prefer widescreen BackdropPath over vertical PosterPath (matching legacy mediaservermsgai)
			if bg := normalizeTMDBImage(meta.BackdropPath); bg != "" {
				out.ImageURL = bg
			} else if ps := normalizeTMDBImage(meta.PosterPath); ps != "" {
				out.ImageURL = ps
			}
		}
	}

	if out.TMDBID > 0 {
		out.TMDBURL = fmt.Sprintf("https://www.themoviedb.org/%s/%d", mediaType, out.TMDBID)
	}
	if out.ImageURL == "" {
		out.ImageURL = defaultEmbyFallbackImg
	}

	// Category: prefer exact Emby library folder category from path, fallback to smart category
	out.Category = extractCategoryFromPath(itemPath, mediaType, isFolder)
	if out.Category == "" && smartCat {
		out.Category = inferSmartCategory(mediaType, out.Region, out.Genres)
	}
	return out
}

func (p *Plugin) buildFormattedBody(meta richMeta, seasonEp string, ev *webhookEvent) string {
	p.mu.RLock()
	maxOv := p.cfg.OverviewMaxLength
	p.mu.RUnlock()
	if maxOv <= 0 {
		maxOv = defaultOverviewMaxLen
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("⏰ 时间：%s", time.Now().Format("2006-01-02 15:04:05")))
	if meta.Category != "" {
		lines = append(lines, fmt.Sprintf("📂 分类：%s", meta.Category))
	}
	if seasonEp != "" {
		lines = append(lines, fmt.Sprintf("📺 季集：%s", seasonEp))
	}
	if meta.Rating > 0 {
		lines = append(lines, fmt.Sprintf("⭐️ 评分：%.1f/10", meta.Rating))
	}
	if meta.Region != "" {
		lines = append(lines, fmt.Sprintf("🏳️ 地区：%s", meta.Region))
	}
	if meta.Status != "" {
		lines = append(lines, fmt.Sprintf("📡 状态：%s", meta.Status))
	}
	if len(meta.Genres) > 0 {
		g := meta.Genres
		if len(g) > 3 {
			g = g[:3]
		}
		lines = append(lines, fmt.Sprintf("🎭 类型：%s", strings.Join(g, "、")))
	}
	if len(meta.Actors) > 0 {
		a := meta.Actors
		if len(a) > 3 {
			a = a[:3]
		}
		lines = append(lines, fmt.Sprintf("🎬 演员：%s", strings.Join(a, "、")))
	}
	if ev != nil {
		if strings.TrimSpace(ev.User.Name) != "" {
			lines = append(lines, fmt.Sprintf("👤 用户：%s", strings.TrimSpace(ev.User.Name)))
		}
		if dev := strings.TrimSpace(strings.TrimSpace(ev.Session.Client) + " " + strings.TrimSpace(ev.Session.DeviceName)); dev != "" {
			lines = append(lines, fmt.Sprintf("📱 设备：%s", dev))
		}
		if strings.TrimSpace(ev.Session.RemoteEnd) != "" {
			lines = append(lines, fmt.Sprintf("🌐 IP：%s", strings.TrimSpace(ev.Session.RemoteEnd)))
		}
	}
	if ov := strings.TrimSpace(meta.Overview); ov != "" {
		runes := []rune(ov)
		if len(runes) > maxOv {
			ov = strings.TrimSpace(string(runes[:maxOv])) + "..."
		}
		lines = append(lines, fmt.Sprintf("📖 剧情简介：%s", ov))
	}
	return strings.Join(lines, "\n")
}

func formatTitleWithYear(name, year string) string {
	n := strings.TrimSpace(name)
	y := strings.TrimSpace(year)
	if y != "" && !strings.Contains(n, "("+y+")") && !strings.Contains(n, y) {
		return fmt.Sprintf("%s (%s)", n, y)
	}
	return n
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
	seriesName := strings.TrimSpace(first.Item.SeriesName)
	if seriesName == "" {
		seriesName = strings.TrimSpace(first.Item.Name)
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
	epSummary := strings.Join(ranges, ", ")
	if epSummary == "" {
		epSummary = fmt.Sprintf("共 %d 集", len(b.events))
	}

	meta := p.enrichMetadata(ctx, first, "tv", seriesName)
	titleYear := formatTitleWithYear(meta.Title, meta.Year)
	serverName := getServerNameCN(first.Server.Name)
	suffix := fmt.Sprintf("已入库 (含%d个文件) %s", len(b.events), serverName)
	title := fmt.Sprintf("%s %s", titleYear, suffix)
	text := p.buildFormattedBody(meta, epSummary, nil)
	richHTML := p.buildTelegramRichHTML(titleYear, suffix, meta, epSummary, nil)
	p.sendAndRecord(ctx, "library.new(聚合)", title, text, meta.ImageURL, meta.TMDBURL, richHTML, len(b.events))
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

	serverName := getServerNameCN(ev.Server.Name)
	switch {
	case strings.Contains(evName, "webhooktest") || strings.Contains(evName, "notificationtest"):
		lines := []string{
			fmt.Sprintf("🖥️ 来自：%s", serverName),
			fmt.Sprintf("⏰ 时间：%s", time.Now().Format("2006-01-02 15:04:05")),
			"📡 状态：连接正常",
		}
		if strings.TrimSpace(ev.User.Name) != "" {
			lines = append(lines, fmt.Sprintf("👤 用户：%s", strings.TrimSpace(ev.User.Name)))
		}
		p.sendAndRecord(ctx, evName, "🔔 媒体服务器通知测试", strings.Join(lines, "\n"), defaultEmbyFallbackImg, "", "", 1)
		return
	case strings.Contains(evName, "authenticated"):
		status := "登录成功"
		if strings.Contains(evName, "failed") {
			status = "登录失败"
		}
		lines := []string{
			fmt.Sprintf("👤 用户：%s", ev.User.Name),
			fmt.Sprintf("⏰ 时间：%s", time.Now().Format("2006-01-02 15:04:05")),
		}
		if dev := strings.TrimSpace(ev.Session.Client + " " + ev.Session.DeviceName); dev != "" {
			lines = append(lines, fmt.Sprintf("📱 设备：%s", dev))
		}
		if ev.Session.RemoteEnd != "" {
			lines = append(lines, fmt.Sprintf("🌐 IP：%s", ev.Session.RemoteEnd))
		}
		lines = append(lines, fmt.Sprintf("🖥️ 服务器：%s", serverName))
		p.sendAndRecord(ctx, evName, fmt.Sprintf("🔐 %s提醒", status), strings.Join(lines, "\n"), defaultEmbyFallbackImg, "", "", 1)
		return
	}

	mediaType := "movie"
	typeCN := "电影"
	baseTitle := strings.TrimSpace(ev.Item.Name)
	seasonEp := ""

	if strings.EqualFold(ev.Item.Type, "Episode") {
		mediaType = "tv"
		typeCN = "剧集"
		if strings.TrimSpace(ev.Item.SeriesName) != "" {
			baseTitle = strings.TrimSpace(ev.Item.SeriesName)
		}
		if ev.Item.ParentIndexNumber > 0 && ev.Item.IndexNumber > 0 {
			seasonEp = fmt.Sprintf("S%02d E%02d", ev.Item.ParentIndexNumber, ev.Item.IndexNumber)
			if epName := strings.TrimSpace(ev.Item.Name); epName != "" && epName != baseTitle {
				seasonEp += " - " + epName
			}
		}
	} else if strings.EqualFold(ev.Item.Type, "Series") || strings.EqualFold(ev.Item.Type, "Season") {
		mediaType = "tv"
		typeCN = "剧集"
		if strings.TrimSpace(ev.Item.SeriesName) != "" {
			baseTitle = strings.TrimSpace(ev.Item.SeriesName)
		}
		// Emby grouped notifications place "S01 E11-E13" on the first line of Description
		if desc := strings.TrimSpace(ev.Description); desc != "" {
			firstLine := strings.TrimSpace(strings.Split(desc, "\n")[0])
			if reDescEpRange.MatchString(firstLine) {
				seasonEp = firstLine
			}
		}
	}

	meta := p.enrichMetadata(ctx, ev, mediaType, baseTitle)
	titleYear := formatTitleWithYear(meta.Title, meta.Year)
	actionBase := webhookActionCN[evName]
	if actionBase == "" {
		actionBase = "通知"
	}
	suffix := fmt.Sprintf("%s%s %s", typeCN, actionBase, serverName)
	title := fmt.Sprintf("%s %s", titleYear, suffix)

	var extraEv *webhookEvent
	if evName != "library.new" {
		extraEv = ev
	}
	text := p.buildFormattedBody(meta, seasonEp, extraEv)
	richHTML := p.buildTelegramRichHTML(titleYear, suffix, meta, seasonEp, extraEv)
	p.sendAndRecord(ctx, evName, title, text, meta.ImageURL, meta.TMDBURL, richHTML, 1)
}

func (p *Plugin) buildTelegramRichHTML(titleYear, suffix string, meta richMeta, seasonEp string, ev *webhookEvent) string {
	p.mu.RLock()
	maxOv := p.cfg.OverviewMaxLength
	p.mu.RUnlock()
	if maxOv <= 0 {
		maxOv = defaultOverviewMaxLen
	}

	var blocks []string
	if meta.TMDBURL != "" {
		blocks = append(blocks, fmt.Sprintf(`<p><b><a href="%s">%s</a> %s</b></p>`,
			html.EscapeString(meta.TMDBURL), html.EscapeString(titleYear), html.EscapeString(suffix)))
	} else {
		blocks = append(blocks, fmt.Sprintf(`<p><b>%s %s</b></p>`,
			html.EscapeString(titleYear), html.EscapeString(suffix)))
	}

	type kv struct{ k, v string }
	var shortRows, wideRows []kv
	if meta.Category != "" {
		shortRows = append(shortRows, kv{"📂 分类", meta.Category})
	}
	if meta.Rating > 0 {
		shortRows = append(shortRows, kv{"⭐️ 评分", fmt.Sprintf("%.1f/10", meta.Rating)})
	}
	if seasonEp != "" {
		if len([]rune(seasonEp)) <= 16 {
			shortRows = append(shortRows, kv{"📺 季集", seasonEp})
		} else {
			wideRows = append(wideRows, kv{"📺 季集", seasonEp})
		}
	}
	if meta.Region != "" {
		shortRows = append(shortRows, kv{"🏳️ 地区", meta.Region})
	}
	if meta.Status != "" {
		shortRows = append(shortRows, kv{"📡 状态", meta.Status})
	}
	if len(meta.Genres) > 0 {
		g := meta.Genres
		if len(g) > 3 {
			g = g[:3]
		}
		wideRows = append(wideRows, kv{"🎭 类型", strings.Join(g, "、")})
	}
	if len(meta.Actors) > 0 {
		a := meta.Actors
		if len(a) > 3 {
			a = a[:3]
		}
		wideRows = append(wideRows, kv{"🎬 演员", strings.Join(a, "、")})
	}
	if ev != nil {
		if strings.TrimSpace(ev.User.Name) != "" {
			shortRows = append(shortRows, kv{"👤 用户", strings.TrimSpace(ev.User.Name)})
		}
		if dev := strings.TrimSpace(strings.TrimSpace(ev.Session.Client) + " " + strings.TrimSpace(ev.Session.DeviceName)); dev != "" {
			wideRows = append(wideRows, kv{"📱 设备", dev})
		}
		if strings.TrimSpace(ev.Session.RemoteEnd) != "" {
			wideRows = append(wideRows, kv{"🌐 IP", strings.TrimSpace(ev.Session.RemoteEnd)})
		}
	}

	if len(shortRows) > 0 || len(wideRows) > 0 {
		var tbl strings.Builder
		tbl.WriteString("<table bordered striped compact>")
		for i := 0; i < len(shortRows); i += 2 {
			r1 := shortRows[i]
			if i+1 < len(shortRows) {
				r2 := shortRows[i+1]
				tbl.WriteString(fmt.Sprintf("<tr><td>%s</td><td><b>%s</b></td><td>%s</td><td><b>%s</b></td></tr>",
					html.EscapeString(r1.k), html.EscapeString(r1.v), html.EscapeString(r2.k), html.EscapeString(r2.v)))
			} else {
				tbl.WriteString(fmt.Sprintf(`<tr><td>%s</td><td colspan="3"><b>%s</b></td></tr>`,
					html.EscapeString(r1.k), html.EscapeString(r1.v)))
			}
		}
		for _, w := range wideRows {
			tbl.WriteString(fmt.Sprintf(`<tr><td>%s</td><td colspan="3">%s</td></tr>`,
				html.EscapeString(w.k), html.EscapeString(w.v)))
		}
		tbl.WriteString("</table>")
		blocks = append(blocks, tbl.String())
	}

	if ov := strings.TrimSpace(meta.Overview); ov != "" {
		runes := []rune(ov)
		if len(runes) > maxOv {
			ov = strings.TrimSpace(string(runes[:maxOv])) + "..."
		}
		blocks = append(blocks, "<hr/>")
		blocks = append(blocks, fmt.Sprintf("<p><b>📖 剧情简介</b><br>%s</p>", html.EscapeString(ov)))
	}
	blocks = append(blocks, fmt.Sprintf("<footer>⏰ 时间：%s</footer>", time.Now().Format("2006-01-02 15:04:05")))
	return strings.Join(blocks, "\n")
}

func (p *Plugin) fetchCoverImage(ctx context.Context, imageURL string) ([]byte, string, string) {
	u := strings.TrimSpace(imageURL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, "", ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", ""
	}
	resp, err := p.httpCli.Do(req)
	if err != nil || resp == nil {
		return nil, "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil || len(data) == 0 {
		return nil, "", ""
	}
	ct := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	if ct == "" || !strings.HasPrefix(strings.ToLower(ct), "image/") {
		ct = http.DetectContentType(data)
	}
	if !strings.HasPrefix(strings.ToLower(ct), "image/") {
		return nil, "", ""
	}
	ext := ".jpg"
	switch strings.ToLower(ct) {
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	}
	return data, "cover" + ext, ct
}

func (p *Plugin) callTelegramSendRich(ctx context.Context, base, tok, chatID, htmlBody string, coverBytes []byte, coverName, coverMime string) (bool, string) {
	richObj := map[string]any{"html": htmlBody}
	useMultipart := len(coverBytes) > 0 && strings.Contains(htmlBody, "tg://photo?id=cover")
	if useMultipart {
		richObj["media"] = []map[string]any{
			{
				"id": "cover",
				"media": map[string]any{
					"type":  "photo",
					"media": "attach://cover",
				},
			},
		}
	}

	endpoint := fmt.Sprintf("%s/bot%s/sendRichMessage", base, tok)
	var req *http.Request
	var err error
	if useMultipart {
		rmJSON, merr := json.Marshal(richObj)
		if merr != nil {
			return false, merr.Error()
		}
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		_ = w.WriteField("chat_id", chatID)
		_ = w.WriteField("rich_message", string(rmJSON))
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="cover"; filename="%s"`, coverName))
		h.Set("Content-Type", coverMime)
		part, perr := w.CreatePart(h)
		if perr != nil {
			return false, perr.Error()
		}
		_, _ = part.Write(coverBytes)
		_ = w.Close()
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
		if err == nil {
			req.Header.Set("Content-Type", w.FormDataContentType())
		}
	} else {
		body, _ := json.Marshal(map[string]any{
			"chat_id":      chatID,
			"rich_message": richObj,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return false, "build request failed"
	}
	resp, derr := p.httpCli.Do(req)
	if derr != nil || resp == nil {
		return false, strings.ReplaceAll(fmt.Sprint(derr), tok, "<REDACTED>")
	}
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK && strings.Contains(string(rawResp), `"ok":true`) {
		return true, ""
	}
	return false, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
}

func (p *Plugin) sendTelegramRichHTML(ctx context.Context, richHTML, fallbackTitle, fallbackText, imageURL, tmdbURL string) error {
	p.mu.RLock()
	tok := p.cfg.TGBotToken
	chatID := p.cfg.TGChatID
	base := p.cfg.TGAPIBase
	p.mu.RUnlock()
	if tok == "" || chatID == "" {
		return fmt.Errorf("未配置 Telegram 凭据")
	}
	if base == "" {
		base = "https://api.telegram.org"
	}

	// 1. Primary: Telegram Bot API 10.1+ sendRichMessage with multipart cover photo (matching MP-Go core)
	coverBytes, coverName, coverMime := p.fetchCoverImage(ctx, imageURL)
	htmlWithCover := richHTML
	if len(coverBytes) > 0 {
		htmlWithCover = `<img src="tg://photo?id=cover"/>` + "\n" + richHTML
	} else if strings.HasPrefix(imageURL, "http://") || strings.HasPrefix(imageURL, "https://") {
		htmlWithCover = fmt.Sprintf(`<img src="%s"/>`, html.EscapeString(imageURL)) + "\n" + richHTML
	}

	if ok, reason := p.callTelegramSendRich(ctx, base, tok, chatID, htmlWithCover, coverBytes, coverName, coverMime); ok {
		return nil
	} else {
		fmt.Fprintf(os.Stderr, "[MediaServerMsgAI] sendRichMessage(with cover) failed: %s\n", reason)
		// Retry without image in case cover attachment was rejected
		if htmlWithCover != richHTML {
			if ok2, reason2 := p.callTelegramSendRich(ctx, base, tok, chatID, richHTML, nil, "", ""); ok2 {
				return nil
			} else {
				fmt.Fprintf(os.Stderr, "[MediaServerMsgAI] sendRichMessage(no cover) failed: %s\n", reason2)
			}
		}
	}

	// 2. Fallback: sendPhoto with classic HTML caption (preserving clickable title hyperlink)
	capTitle := html.EscapeString(fallbackTitle)
	if tmdbURL != "" {
		capTitle = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(tmdbURL), capTitle)
	}
	caption := fmt.Sprintf("<b>%s</b>\n%s", capTitle, html.EscapeString(fallbackText))
	if r := []rune(caption); len(r) > 1000 {
		caption = string(r[:1000]) + "..."
	}
	fbBody, _ := json.Marshal(map[string]any{
		"chat_id":    chatID,
		"photo":      imageURL,
		"caption":    caption,
		"parse_mode": "HTML",
	})
	req2, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/bot%s/sendPhoto", base, tok), bytes.NewReader(fbBody))
	if err != nil {
		return err
	}
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := p.httpCli.Do(req2)
	if err != nil {
		return err
	}
	defer resp2.Body.Close()
	if resp2.StatusCode >= 400 {
		return fmt.Errorf("Telegram sendPhoto HTTP %d", resp2.StatusCode)
	}
	return nil
}

func (p *Plugin) sendAndRecord(ctx context.Context, evName, title, text, image, link, richHTML string, count int) {
	p.mu.RLock()
	host := p.host
	hasDirectTG := p.cfg.TGBotToken != "" && p.cfg.TGChatID != ""
	p.mu.RUnlock()

	if hasDirectTG && richHTML != "" {
		// Send native Rich HTML (with clickable TMDB title hyperlink) directly to Telegram
		if err := p.sendTelegramRichHTML(ctx, richHTML, title, text, image, link); err != nil && host != nil {
			// Fallback to host telegram channel if direct send fails
			_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
				Channel: "telegram",
				MType:   "媒体服务器",
				Title:   title,
				Text:    text,
				Image:   image,
				Link:    link,
			})
		}
		// Send clean news card to WeChat via host
		if host != nil {
			_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
				Channel: "wechat",
				MType:   "媒体服务器",
				Title:   title,
				Text:    text,
				Image:   image,
				Link:    link,
			})
		}
	} else if host != nil {
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "媒体服务器",
			Title: title,
			Text:  text,
			Image: image,
			Link:  link,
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
