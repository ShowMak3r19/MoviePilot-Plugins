package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 200
)

type Config struct {
	Enabled bool   `json:"enabled"`
	Notify  bool   `json:"notify"`
	Cron    string `json:"cron"`
	Days    int    `json:"days"`
	Users   string `json:"users"`
}

type HistoryItem struct {
	Time     string `json:"time"`
	DoubanID string `json:"douban_id"`
	Title    string `json:"title"`
	Year     string `json:"year,omitempty"`
	Type     string `json:"type"`
	TMDBID   int    `json:"tmdb_id,omitempty"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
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
			Enabled: false,
			Notify:  true,
			Cron:    "*/30 * * * *",
			Days:    7,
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
		ID:               "DoubanSync",
		StorageNamespace: "DoubanSync",
		Name:             "豆瓣想看",
		Version:          "1.0.4",
		Binary:           "doubansync",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	if c := strings.TrimSpace(webui.AsString(m, "cron", "")); c != "" {
		p.cfg.Cron = c
	}
	p.cfg.Days = webui.AsInt(m, "days", p.cfg.Days)
	if p.cfg.Days <= 0 {
		p.cfg.Days = 7
	}
	p.cfg.Users = strings.TrimSpace(webui.AsString(m, "users", p.cfg.Users))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled": p.cfg.Enabled,
		"notify":  p.cfg.Notify,
		"cron":    p.cfg.Cron,
		"days":    p.cfg.Days,
		"users":   p.cfg.Users,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "DoubanSyncJob", Name: "豆瓣想看定时同步", Expr: p.cfg.Cron, Action: "/run"},
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	enabled := p.cfg.Enabled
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
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: m.SidebarNav,
		CronJobs:   crons,
	}, nil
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
	_, err := p.syncAll(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.syncAll(ctx)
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
		msg, err := p.syncAll(r.Context())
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
			"time":   h.Time,
			"title":  h.Title,
			"year":   h.Year,
			"type":   h.Type,
			"ids":    fmt.Sprintf("DB:%s / TMDB:%d", h.DoubanID, h.TMDBID),
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "DoubanSync",
		Title:    "豆瓣想看",
		Subtitle: "同步豆瓣用户想看 RSS 数据，经 TMDB 识别与媒体库查重后自动添加订阅",
		Version:  "1.0.4",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史同步记录", Value: len(hist)},
			{Label: "监控天数", Value: cfg.Days},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送订阅通知", Type: "boolean", Default: true},
			{Key: "users", Label: "豆瓣用户 ID（多个用逗号分隔）", Type: "text", Placeholder: "175397349"},
			{Key: "days", Label: "同步最近几天数据", Type: "number", Default: 7},
			{Key: "cron", Label: "执行周期 Cron", Type: "text", Default: "*/30 * * * *"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "title", Label: "标题"},
			{Key: "year", Label: "年份"},
			{Key: "type", Label: "类型"},
			{Key: "ids", Label: "ID"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "说明"},
		},
		History: rows,
	}
}

type rssDoc struct {
	Channel struct {
		Items []struct {
			Title   string `xml:"title"`
			Link    string `xml:"link"`
			PubDate string `xml:"pubDate"`
		} `xml:"item"`
	} `xml:"channel"`
}

var reDoubanSubject = regexp.MustCompile(`subject/(\d+)`)

func (p *Plugin) syncAll(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	existing := make(map[string]bool)
	for _, h := range p.history {
		if h.DoubanID != "" && (h.Status == "已添加订阅" || h.Status == "媒体库已存在" || h.Status == "订阅已存在") {
			existing[h.DoubanID] = true
		}
	}
	p.mu.RUnlock()

	if host == nil {
		return "", fmt.Errorf("宿主客户端未初始化")
	}
	users := webui.SplitCSV(cfg.Users)
	if len(users) == 0 {
		return "未配置豆瓣用户 ID，跳过同步", nil
	}

	cutoff := time.Now().AddDate(0, 0, -cfg.Days)
	addedCount := 0
	scannedCount := 0
	var errs []string

	for _, uid := range users {
		feedURL := fmt.Sprintf("https://www.douban.com/feed/people/%s/interests", uid)
		body, err := fetchDoubanRSS(ctx, host, feedURL)
		if err != nil {
			errs = append(errs, fmt.Sprintf("用户 %s RSS 拉取失败: %v", uid, err))
			continue
		}
		var doc rssDoc
		if err := xml.Unmarshal(body, &doc); err != nil {
			errs = append(errs, fmt.Sprintf("用户 %s RSS 解析失败: %v", uid, err))
			continue
		}
		for _, item := range doc.Channel.Items {
			// Only process "想看" items
			if !strings.HasPrefix(strings.TrimSpace(item.Title), "想看") {
				continue
			}
			if item.PubDate != "" {
				if pub, err := parseRSSDate(item.PubDate); err == nil && pub.Before(cutoff) {
					continue
				}
			}
			m := reDoubanSubject.FindStringSubmatch(item.Link)
			if len(m) < 2 {
				continue
			}
			doubanID := m[1]
			if existing[doubanID] {
				continue
			}
			scannedCount++
			rawTitle := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item.Title), "想看"))
			title := rawTitle
			year := ""
			mediaType := "电影"
			poster := ""
			tmdbID := 0

			if dbMeta, derr := host.GetDoubanMetadata(ctx, doubanID, ""); derr == nil && dbMeta != nil && dbMeta.Title != "" && dbMeta.Error == "" {
				title = dbMeta.Title
				year = dbMeta.Year
				if dbMeta.MediaType == "电视剧" || dbMeta.MediaType == "tv" {
					mediaType = "电视剧"
				}
				poster = dbMeta.PosterPath
			}
			if tRes, terr := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
				Name:      title,
				Year:      year,
				MediaType: mediaType,
			}); terr == nil && tRes != nil && tRes.TMDBID > 0 {
				tmdbID = tRes.TMDBID
				if tRes.Title != "" {
					title = tRes.Title
				}
				if tRes.Year != "" {
					year = tRes.Year
				}
				if tRes.PosterPath != "" {
					poster = tRes.PosterPath
				}
			}

			var seasonPtr *int
			if mediaType == "电视剧" {
				s := 1
				seasonPtr = &s
			}
			var tmdbPtr *int
			if tmdbID > 0 {
				t := tmdbID
				tmdbPtr = &t
			}

			if exResp, eerr := host.CheckMediaLibraryExists(ctx, pluginsdk.MediaLibraryExistsRequest{
				Type: mediaType, Title: title, Year: year, TMDBID: tmdbID, DoubanID: doubanID, Season: seasonPtr,
			}); eerr == nil && exResp != nil && exResp.Complete {
				existing[doubanID] = true
				p.record(ctx, HistoryItem{
					Time: time.Now().Format("2006-01-02 15:04:05"), DoubanID: doubanID, Title: title, Year: year,
					Type: mediaType, TMDBID: tmdbID, Status: "媒体库已存在", Detail: exResp.Reason,
				})
				continue
			}
			if hasSub, serr := host.UserHasSubscribe(ctx, pluginsdk.SubscribeExistsRequest{
				Username: "豆瓣想看", Type: mediaType, TMDBID: tmdbPtr, DoubanID: doubanID, Season: seasonPtr,
			}); serr == nil && hasSub {
				existing[doubanID] = true
				p.record(ctx, HistoryItem{
					Time: time.Now().Format("2006-01-02 15:04:05"), DoubanID: doubanID, Title: title, Year: year,
					Type: mediaType, TMDBID: tmdbID, Status: "订阅已存在", Detail: "已在订阅列表",
				})
				continue
			}

			addResp, aerr := host.AddSubscribe(ctx, pluginsdk.AddSubscribeRequest{
				Title: title, Year: year, Type: mediaType, TMDBID: tmdbPtr, DoubanID: doubanID,
				Season: seasonPtr, Poster: poster, Username: "豆瓣想看", ExistOK: true, SkipIntercept: true,
			})
			if aerr != nil || addResp == nil || !addResp.Success {
				errMsg := ""
				if aerr != nil {
					errMsg = aerr.Error()
				} else if addResp != nil {
					errMsg = addResp.Message
				}
				p.record(ctx, HistoryItem{
					Time: time.Now().Format("2006-01-02 15:04:05"), DoubanID: doubanID, Title: title, Year: year,
					Type: mediaType, TMDBID: tmdbID, Status: "建订失败", Detail: errMsg,
				})
				continue
			}
			existing[doubanID] = true
			addedCount++
			p.record(ctx, HistoryItem{
				Time: time.Now().Format("2006-01-02 15:04:05"), DoubanID: doubanID, Title: title, Year: year,
				Type: mediaType, TMDBID: tmdbID, Status: "已添加订阅", Detail: fmt.Sprintf("ID=%d", addResp.SubscribeID),
			})
			if cfg.Notify {
				doubanURL := ""
				if doubanID != "" {
					doubanURL = "https://movie.douban.com/subject/" + doubanID + "/"
				}
				tmdbURL := ""
				if tmdbID > 0 {
					kind := "movie"
					if mediaType == "电视剧" {
						kind = "tv"
					}
					tmdbURL = fmt.Sprintf("https://www.themoviedb.org/%s/%d", kind, tmdbID)
				}
				link := doubanURL
				if tmdbURL != "" {
					link = tmdbURL
				}
				kvLines := []string{
					fmt.Sprintf("🎬 媒体类型：%s", nonEmptyOr(mediaType, "未知")),
					fmt.Sprintf("📅 上映年份：%s", nonEmptyOr(year, "未知")),
				}
				if seasonPtr != nil && *seasonPtr > 0 {
					kvLines = append(kvLines, fmt.Sprintf("📺 订阅季数：第 %d 季", *seasonPtr))
				}
				if doubanID != "" {
					kvLines = append(kvLines, fmt.Sprintf("🫛 豆瓣条目：[%s](%s)", doubanID, doubanURL))
				}
				if tmdbID > 0 {
					kvLines = append(kvLines, fmt.Sprintf("🎞️ TMDB ID：[%d](%s)", tmdbID, tmdbURL))
				}
				if addResp.SubscribeID > 0 {
					kvLines = append(kvLines, fmt.Sprintf("🆔 订阅编号：#%d", addResp.SubscribeID))
				}
				kvLines = append(kvLines, fmt.Sprintf("⏰ 同步时间：%s", time.Now().Format("2006-01-02 15:04:05")))
				dispTitle := title
				if year != "" {
					dispTitle = fmt.Sprintf("%s (%s)", title, year)
				}
				_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
					MType: "订阅",
					Title: fmt.Sprintf("📌 豆瓣想看自动订阅：%s", dispTitle),
					Text:  strings.Join(kvLines, "\n"),
					Image: poster,
					Link:  link,
				})
			}
		}
	}

	p.mu.Lock()
	p.lastRun = time.Now().Format("2006-01-02 15:04:05")
	p.mu.Unlock()

	msg := fmt.Sprintf("同步完成：检查 %d 条新想看，新增订阅 %d 条", scannedCount, addedCount)
	if len(errs) > 0 {
		msg += "；告警：" + strings.Join(errs, "; ")
	}
	pluginsdk.LogInfo(msg)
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

func fetchDoubanRSS(ctx context.Context, host *pluginsdk.HostClient, feedURL string) ([]byte, error) {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
			if c, err := d.DialContext(dctx, "tcp4", addr); err == nil {
				return c, nil
			}
			return d.DialContext(dctx, network, addr)
		},
		TLSHandshakeTimeout: 10 * time.Second,
	}
	cli := &http.Client{Timeout: 20 * time.Second, Transport: tr}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
		if err != nil {
			lastErr = err
			break
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "application/rss+xml, application/xml, text/xml;q=0.9, */*;q=0.8")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		resp, err := cli.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if resp.StatusCode == http.StatusOK && len(raw) > 0 {
			return raw, nil
		}
		lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	// Fallback to host FetchRSSFeed if direct fetch failed
	if host != nil {
		if resp, err := host.FetchRSSFeed(ctx, pluginsdk.RSSFetchRequest{URL: feedURL, TimeoutSec: 25}); err == nil && resp != nil && len(resp.Body) > 0 {
			return []byte(resp.Body), nil
		}
	}
	return nil, lastErr
}

func parseRSSDate(s string) (time.Time, error) {
	layouts := []string{time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, time.RFC3339}
	for _, l := range layouts {
		if t, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析日期: %s", s)
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "DoubanSync 退出异常: %v\n", err)
		os.Exit(1)
	}
}
