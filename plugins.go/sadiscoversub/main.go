package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 100
)

type Config struct {
	Enabled        bool `json:"enabled"`
	Message        bool `json:"message"`
	SearchDownload bool `json:"search_download"`
	DedupeSeconds  int  `json:"dedupe_seconds"`
}

type HistoryItem struct {
	Time      string `json:"time"`
	Title     string `json:"title"`
	MediaType string `json:"media_type"`
	Season    int    `json:"season,omitempty"`
	DoubanID  string `json:"douban_id,omitempty"`
	TMDBID    int    `json:"tmdb_id,omitempty"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
	User      string `json:"user,omitempty"`
}

type Plugin struct {
	mu      sync.RWMutex
	host    *pluginsdk.HostClient
	cfg     Config
	dedupe  map[string]time.Time
	history []HistoryItem
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled:       false,
			Message:       true,
			DedupeSeconds: 300,
		},
		dedupe: make(map[string]time.Time),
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
		ID:               "SaDiscoverSub",
		StorageNamespace: "SaDiscoverSub",
		Name:             "神医媒体订阅请求",
		Version:          "1.0.3",
		Binary:           "sadiscoversub",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Message = webui.AsBool(m, "message", p.cfg.Message)
	p.cfg.SearchDownload = webui.AsBool(m, "search_download", p.cfg.SearchDownload)
	p.cfg.DedupeSeconds = webui.AsInt(m, "dedupe_seconds", p.cfg.DedupeSeconds)
	if p.cfg.DedupeSeconds < 0 {
		p.cfg.DedupeSeconds = 0
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":         p.cfg.Enabled,
		"message":         p.cfg.Message,
		"search_download": p.cfg.SearchDownload,
		"dedupe_seconds":  p.cfg.DedupeSeconds,
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	enabled := p.cfg.Enabled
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
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: m.SidebarNav,
	}, nil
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
			return pluginsdk.OK(p.getConfigMap(), "配置已保存并生效")
		}
		return pluginsdk.OK(p.getConfigMap())
	case "/clear":
		p.clearHistory(ctx)
		return pluginsdk.OK(nil, "已清空运行记录")
	default:
		return pluginsdk.OK(map[string]any{"ok": true})
	}
}

func (p *Plugin) getConfigMap() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.configMapLocked()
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
			webui.WriteErr(w, http.StatusBadRequest, "解析配置失败: "+err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, "保存配置失败: "+err.Error())
			return
		}
		webui.WriteOK(w, p.getConfigMap(), "配置已保存")
	case clean == "/clear" && r.Method == http.MethodPost:
		p.clearHistory(r.Context())
		webui.WriteOK(w, nil, "已清空历史")
	case clean == "/webhook" || clean == "/webhook/":
		p.handleEmbyWebhook(w, r)
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径: "+clean)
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
		title := h.Title
		if h.Season > 0 {
			title = fmt.Sprintf("%s S%02d", title, h.Season)
		}
		rows = append(rows, map[string]any{
			"time":   h.Time,
			"title":  title,
			"type":   h.MediaType,
			"ids":    fmt.Sprintf("DB:%s / TMDB:%d", h.DoubanID, h.TMDBID),
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "SaDiscoverSub",
		Title:    "神医媒体订阅请求",
		Subtitle: "接收 Emby 神医探索频道 library.subscribe Webhook 并自动查重与创建订阅",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   false,
		Notice:   "Emby Webhook 地址配置为：http://<MP地址>:<端口>/api/v1/plugin/proxy/SaDiscoverSub/webhook?token=<API_TOKEN>\n事件勾选：library.subscribe（神医媒体订阅请求）",
		KPIs: []webui.KPI{
			{Label: "历史记录数", Value: len(hist)},
			{Label: "去重窗口(秒)", Value: cfg.DedupeSeconds},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "message", Label: "发送订阅处理通知", Type: "boolean", Default: true},
			{Key: "dedupe_seconds", Label: "重复事件忽略窗口（秒）", Type: "number", Default: 300, Hint: "0 表示关闭去重"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "title", Label: "影片 / 季"},
			{Key: "type", Label: "类型"},
			{Key: "ids", Label: "外部 ID"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "详情"},
		},
		History: rows,
	}
}

type embyWebhookPayload struct {
	Event string `json:"Event"`
	User  struct {
		Name string `json:"Name"`
	} `json:"User"`
	Item struct {
		Name              string            `json:"Name"`
		OriginalTitle     string            `json:"OriginalTitle"`
		Type              string            `json:"Type"`
		ProductionYear    int               `json:"ProductionYear"`
		IndexNumber       int               `json:"IndexNumber"`
		ParentIndexNumber int               `json:"ParentIndexNumber"`
		ProviderIds       map[string]string `json:"ProviderIds"`
	} `json:"Item"`
}

func parseEmbyPayload(r *http.Request) (*embyWebhookPayload, error) {
	defer r.Body.Close()
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	var raw []byte
	if strings.Contains(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return nil, fmt.Errorf("解析 multipart 失败: %w", err)
		}
		dataStr := r.FormValue("data")
		if dataStr == "" {
			dataStr = r.FormValue("payload")
		}
		raw = []byte(dataStr)
	} else {
		var err error
		raw, err = io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			return nil, err
		}
	}
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return nil, fmt.Errorf("空 Webhook 请求体")
	}
	var payload embyWebhookPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	return &payload, nil
}

var (
	reSeasonEN = regexp.MustCompile(`(?i)(?:season\s*|s)0?(\d{1,2})\b`)
	reSeasonCN = regexp.MustCompile(`第\s*([0-9一二三四五六七八九十]+)\s*季`)
)

func parseSeasonFromTitle(name string, fallback int) int {
	if m := reSeasonEN.FindStringSubmatch(name); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	if m := reSeasonCN.FindStringSubmatch(name); len(m) == 2 {
		if n := cnNumToInt(m[1]); n > 0 {
			return n
		}
	}
	return fallback
}

func cnNumToInt(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	m := map[rune]int{'一': 1, '二': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9, '十': 10}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) == 1 {
		return m[runes[0]]
	}
	if len(runes) == 2 && runes[0] == '十' {
		return 10 + m[runes[1]]
	}
	if len(runes) == 2 && runes[1] == '十' {
		return m[runes[0]] * 10
	}
	if len(runes) == 3 && runes[1] == '十' {
		return m[runes[0]]*10 + m[runes[2]]
	}
	return 0
}

func stripSeasonSuffix(title string) string {
	t := reSeasonCN.ReplaceAllString(title, "")
	t = reSeasonEN.ReplaceAllString(t, "")
	return strings.TrimSpace(t)
}

func (p *Plugin) handleEmbyWebhook(w http.ResponseWriter, r *http.Request) {
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	if !cfg.Enabled {
		webui.WriteOK(w, map[string]any{"skipped": true}, "插件未启用")
		return
	}
	payload, err := parseEmbyPayload(r)
	if err != nil {
		webui.WriteErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ev := strings.ToLower(strings.TrimSpace(payload.Event))
	if ev != "library.subscribe" {
		webui.WriteOK(w, map[string]any{"ignored_event": payload.Event}, "忽略非 library.subscribe 事件")
		return
	}

	pids := payload.Item.ProviderIds
	doubanID := firstNonEmpty(pids["Douban"], pids["douban"], pids["DoubanId"])
	tmdbStr := firstNonEmpty(pids["Tmdb"], pids["tmdb"], pids["TmdbId"])
	discType := strings.ToLower(firstNonEmpty(pids["DiscoverItemType"], pids["discoveritemtype"]))
	rawTitle := strings.TrimSpace(payload.Item.Name)
	year := ""
	if payload.Item.ProductionYear > 0 {
		year = strconv.Itoa(payload.Item.ProductionYear)
	}

	mediaType := "电影"
	if discType == "tv" || discType == "series" || discType == "电视剧" || strings.EqualFold(payload.Item.Type, "Series") || strings.EqualFold(payload.Item.Type, "Season") {
		mediaType = "电视剧"
	}

	season := 0
	if mediaType == "电视剧" {
		season = parseSeasonFromTitle(rawTitle, payload.Item.ParentIndexNumber)
		if season <= 0 {
			season = 1
		}
	}

	// Dedupe check
	dedupeKey := fmt.Sprintf("%s|%s|%s|%d", doubanID, tmdbStr, rawTitle, season)
	if cfg.DedupeSeconds > 0 {
		p.mu.Lock()
		if ts, ok := p.dedupe[dedupeKey]; ok && time.Since(ts) < time.Duration(cfg.DedupeSeconds)*time.Second {
			p.mu.Unlock()
			webui.WriteOK(w, map[string]any{"deduped": true}, "窗口内重复请求已忽略")
			return
		}
		p.dedupe[dedupeKey] = time.Now()
		p.mu.Unlock()
	}

	if host == nil {
		webui.WriteErr(w, http.StatusServiceUnavailable, "宿主客户端未就绪")
		return
	}

	ctx := r.Context()
	title := stripSeasonSuffix(rawTitle)
	tmdbID, _ := strconv.Atoi(tmdbStr)
	poster := ""

	var seasonPtr *int
	if mediaType == "电视剧" && season > 0 {
		s := season
		seasonPtr = &s
	}

	// 1. Resolve Douban -> TMDB if DoubanID exists
	if doubanID != "" {
		if dbMeta, derr := host.GetDoubanMetadata(ctx, doubanID, mediaType); derr == nil && dbMeta != nil && dbMeta.Title != "" && dbMeta.Error == "" {
			title = stripSeasonSuffix(dbMeta.Title)
			if dbMeta.Year != "" {
				year = dbMeta.Year
			}
			if dbMeta.MediaType == "电视剧" || dbMeta.MediaType == "tv" {
				mediaType = "电视剧"
				if season <= 0 {
					season = parseSeasonFromTitle(dbMeta.Title, 1)
					s := season
					seasonPtr = &s
				}
			} else if discType == "" && (dbMeta.MediaType == "电影" || dbMeta.MediaType == "movie") {
				mediaType = "电影"
				season = 0
				seasonPtr = nil
			}
			if dbMeta.PosterPath != "" {
				poster = dbMeta.PosterPath
			}
			if mRes, merr := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
				Name:      title,
				Year:      year,
				MediaType: mediaType,
				Season:    seasonPtr,
			}); merr == nil && mRes != nil && mRes.TMDBID > 0 {
				tmdbID = mRes.TMDBID
				if mRes.Title != "" {
					title = mRes.Title
				}
				if mRes.Year != "" {
					year = mRes.Year
				}
				if mRes.PosterPath != "" {
					poster = mRes.PosterPath
				}
			}
		}
	}

	// 2. Fallback to TMDB direct lookup or title match
	if tmdbID > 0 {
		tType := "movie"
		if mediaType == "电视剧" {
			tType = "tv"
		}
		if tMeta, terr := host.GetTMDBMetadata(ctx, tType, tmdbID, "zh-CN"); terr == nil && tMeta != nil && tMeta.TMDBID > 0 {
			if tMeta.Title != "" {
				title = tMeta.Title
			}
			if tMeta.Year != "" {
				year = tMeta.Year
			}
			if tMeta.PosterPath != "" {
				poster = tMeta.PosterPath
			}
		}
	} else if title != "" {
		if mRes, merr := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
			Name:      title,
			Year:      year,
			MediaType: mediaType,
			Season:    seasonPtr,
		}); merr == nil && mRes != nil && mRes.TMDBID > 0 {
			tmdbID = mRes.TMDBID
			if mRes.Title != "" {
				title = mRes.Title
			}
			if mRes.Year != "" {
				year = mRes.Year
			}
			if mRes.PosterPath != "" {
				poster = mRes.PosterPath
			}
		}
	}

	if title == "" {
		title = rawTitle
	}
	if tmdbID == 0 && doubanID == "" {
		rec := p.record(ctx, HistoryItem{
			Time: time.Now().Format("2006-01-02 15:04:05"), Title: title, MediaType: mediaType, Season: season,
			Status: "识别失败", Detail: "无法解析 TMDB 或豆瓣 ID", User: payload.User.Name,
		})
		p.notifyCard(ctx, cfg, "❌ 神医订阅请求失败", title, year, mediaType, season, payload.User.Name, tmdbID, doubanID, "无法识别 TMDB / 豆瓣 ID", poster)
		webui.WriteOK(w, rec, "识别失败")
		return
	}

	// 3. Media library check
	if existsResp, eerr := host.CheckMediaLibraryExists(ctx, pluginsdk.MediaLibraryExistsRequest{
		Type:     mediaType,
		Title:    title,
		Year:     year,
		TMDBID:   tmdbID,
		DoubanID: doubanID,
		Season:   seasonPtr,
	}); eerr == nil && existsResp != nil && existsResp.Complete {
		rec := p.record(ctx, HistoryItem{
			Time: time.Now().Format("2006-01-02 15:04:05"), Title: title, MediaType: mediaType, Season: season,
			DoubanID: doubanID, TMDBID: tmdbID, Status: "媒体库已存在", Detail: existsResp.Reason, User: payload.User.Name,
		})
		p.notifyCard(ctx, cfg, "⏭️ 神医订阅跳过（媒体库已存在）", title, year, mediaType, season, payload.User.Name, tmdbID, doubanID, firstNonEmpty(existsResp.Reason, "媒体库已收录完整资源"), poster)
		webui.WriteOK(w, rec, "媒体库已存在")
		return
	}

	var tmdbPtr *int
	if tmdbID > 0 {
		t := tmdbID
		tmdbPtr = &t
	}
	subUser := firstNonEmpty(payload.User.Name, "admin")

	// 4. Existing subscribe check
	if hasSub, serr := host.UserHasSubscribe(ctx, pluginsdk.SubscribeExistsRequest{
		Username: subUser,
		Type:     mediaType,
		TMDBID:   tmdbPtr,
		DoubanID: doubanID,
		Season:   seasonPtr,
	}); serr == nil && hasSub {
		rec := p.record(ctx, HistoryItem{
			Time: time.Now().Format("2006-01-02 15:04:05"), Title: title, MediaType: mediaType, Season: season,
			DoubanID: doubanID, TMDBID: tmdbID, Status: "订阅已存在", Detail: "已存在活跃订阅", User: payload.User.Name,
		})
		p.notifyCard(ctx, cfg, "⏭️ 神医订阅跳过（订阅已存在）", title, year, mediaType, season, subUser, tmdbID, doubanID, "已存在活跃订阅", poster)
		webui.WriteOK(w, rec, "订阅已存在")
		return
	}

	// 5. Add subscribe
	addResp, aerr := host.AddSubscribe(ctx, pluginsdk.AddSubscribeRequest{
		Title:         title,
		Year:          year,
		Type:          mediaType,
		TMDBID:        tmdbPtr,
		DoubanID:      doubanID,
		Season:        seasonPtr,
		Poster:        poster,
		Username:      subUser,
		ExistOK:       true,
		SkipIntercept: true,
	})
	if aerr != nil || addResp == nil || !addResp.Success {
		errMsg := ""
		if aerr != nil {
			errMsg = aerr.Error()
		} else if addResp != nil {
			errMsg = addResp.Message
		}
		rec := p.record(ctx, HistoryItem{
			Time: time.Now().Format("2006-01-02 15:04:05"), Title: title, MediaType: mediaType, Season: season,
			DoubanID: doubanID, TMDBID: tmdbID, Status: "建订失败", Detail: errMsg, User: payload.User.Name,
		})
		p.notifyCard(ctx, cfg, "❌ 神医订阅添加失败", title, year, mediaType, season, subUser, tmdbID, doubanID, firstNonEmpty(errMsg, "订阅提交失败"), poster)
		webui.WriteOK(w, rec, "建订失败")
		return
	}

	statusLabel := "已添加订阅"
	detail := fmt.Sprintf("订阅 ID: %d", addResp.SubscribeID)
	if strings.Contains(addResp.Message, "已存在") {
		statusLabel = "订阅已存在"
	}
	rec := p.record(ctx, HistoryItem{
		Time: time.Now().Format("2006-01-02 15:04:05"), Title: title, MediaType: mediaType, Season: season,
		DoubanID: doubanID, TMDBID: tmdbID, Status: statusLabel, Detail: detail, User: payload.User.Name,
	})
	icon := "🎬"
	if statusLabel != "已添加订阅" {
		icon = "⏭️"
	}
	p.notifyCard(ctx, cfg, fmt.Sprintf("%s 神医探索：%s", icon, statusLabel), title, year, mediaType, season, subUser, tmdbID, doubanID, detail, poster)
	webui.WriteOK(w, rec, statusLabel)
}

func (p *Plugin) record(ctx context.Context, item HistoryItem) HistoryItem {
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
	return item
}

func (p *Plugin) notifyCard(ctx context.Context, cfg Config, header, title, year, mediaType string, season int, user string, tmdbID int, doubanID, result, image string) {
	if !cfg.Message {
		return
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	dispTitle := title
	if year != "" {
		dispTitle = fmt.Sprintf("%s (%s)", title, year)
	}
	lines := []string{
		fmt.Sprintf("🎬 影片名称：%s", dispTitle),
		fmt.Sprintf("📂 媒体类型：%s", firstNonEmpty(mediaType, "未知")),
	}
	if season > 0 {
		lines = append(lines, fmt.Sprintf("📺 订阅季数：第 %d 季", season))
	}
	if user != "" {
		lines = append(lines, fmt.Sprintf("👤 请求用户：%s", user))
	}
	link := ""
	if tmdbID > 0 {
		kind := "movie"
		if mediaType == "电视剧" {
			kind = "tv"
		}
		tmdbURL := fmt.Sprintf("https://www.themoviedb.org/%s/%d", kind, tmdbID)
		lines = append(lines, fmt.Sprintf("🎞️ TMDB：[%d](%s)", tmdbID, tmdbURL))
		link = tmdbURL
	}
	if doubanID != "" {
		dbURL := "https://movie.douban.com/subject/" + doubanID + "/"
		lines = append(lines, fmt.Sprintf("🫛 豆瓣：[%s](%s)", doubanID, dbURL))
		if link == "" {
			link = dbURL
		}
	}
	if result != "" {
		lines = append(lines, fmt.Sprintf("📋 处理结果：%s", result))
	}
	lines = append(lines, fmt.Sprintf("⏰ 处理时间：%s", time.Now().Format("2006-01-02 15:04:05")))

	_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		MType: "订阅",
		Title: fmt.Sprintf("%s · %s", header, dispTitle),
		Text:  strings.Join(lines, "\n"),
		Image: image,
		Link:  link,
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "SaDiscoverSub 退出异常: %v\n", err)
		os.Exit(1)
	}
}
