package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/cookiecloud"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/downloader"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	iyuuBaseURL  = "https://2025.iyuu.cn"
	iyuuVersion  = "8.2.0"
	kvHistoryKey = "history"
	kvCacheKey   = "reseed_done_hashes"
	maxHistory   = 200
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	Notify              bool   `json:"notify"`
	Cron                string `json:"cron"`
	Token               string `json:"token"`
	SkipVerify          bool   `json:"skipverify"`
	AutoStart           bool   `json:"auto_start"`
	ReuseSavePath       bool   `json:"reuse_save_path"`
	AddHostToTag        bool   `json:"addhosttotag"`
	LabelsAfterSeed     string `json:"labelsafterseed"`
	NoLabels            string `json:"nolabels"`
	DownloaderType      string `json:"downloader_type"` // transmission | qbittorrent
	DownloaderHost      string `json:"downloader_host"`
	DownloaderUser      string `json:"downloader_user"`
	DownloaderPass      string `json:"downloader_pass"`
	CookieCloudURL      string `json:"cookiecloud_url"`
	CookieCloudUUID     string `json:"cookiecloud_uuid"`
	CookieCloudPassword string `json:"cookiecloud_password"`
	SitePasskeys        string `json:"site_passkeys"` // 每行: 域名|passkey|可选token
}

type HistoryItem struct {
	Time     string `json:"time"`
	Site     string `json:"site"`
	Torrent  string `json:"torrent"`
	InfoHash string `json:"info_hash"`
	Status   string `json:"status"`
}

type Plugin struct {
	mu      sync.RWMutex
	runMu   sync.Mutex
	host    *pluginsdk.HostClient
	cfg     Config
	history []HistoryItem
	doneSet map[string]bool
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
			Enabled:         false,
			Notify:          true,
			Cron:            "23 4 * * *",
			SkipVerify:      true,
			AutoStart:       true,
			ReuseSavePath:   true,
			AddHostToTag:    true,
			LabelsAfterSeed: "已整理,辅种",
			DownloaderType:  "transmission",
			CookieCloudURL:  "http://127.0.0.1:13000/cookiecloud",
		},
		doneSet: map[string]bool{},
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
		ID:               "IYUUAutoSeed",
		StorageNamespace: "IYUUAutoSeed",
		Name:             "IYUU自动辅种",
		Version:          "1.0.3",
		Binary:           "iyuuautoseed",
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
	p.cfg.Token = strings.TrimSpace(webui.AsString(m, "token", p.cfg.Token))
	p.cfg.SkipVerify = webui.AsBool(m, "skipverify", p.cfg.SkipVerify)
	p.cfg.AutoStart = webui.AsBool(m, "auto_start", p.cfg.AutoStart)
	p.cfg.ReuseSavePath = webui.AsBool(m, "reuse_save_path", p.cfg.ReuseSavePath)
	p.cfg.AddHostToTag = webui.AsBool(m, "addhosttotag", p.cfg.AddHostToTag)
	p.cfg.LabelsAfterSeed = strings.TrimSpace(webui.AsString(m, "labelsafterseed", p.cfg.LabelsAfterSeed))
	p.cfg.NoLabels = strings.TrimSpace(webui.AsString(m, "nolabels", p.cfg.NoLabels))
	if dt := strings.TrimSpace(webui.AsString(m, "downloader_type", "")); dt != "" {
		p.cfg.DownloaderType = dt
	}
	p.cfg.DownloaderHost = strings.TrimSpace(webui.AsString(m, "downloader_host", p.cfg.DownloaderHost))
	p.cfg.DownloaderUser = strings.TrimSpace(webui.AsString(m, "downloader_user", p.cfg.DownloaderUser))
	p.cfg.DownloaderPass = strings.TrimSpace(webui.AsString(m, "downloader_pass", p.cfg.DownloaderPass))
	if u := strings.TrimSpace(webui.AsString(m, "cookiecloud_url", "")); u != "" {
		p.cfg.CookieCloudURL = u
	}
	p.cfg.CookieCloudUUID = strings.TrimSpace(webui.AsString(m, "cookiecloud_uuid", p.cfg.CookieCloudUUID))
	p.cfg.CookieCloudPassword = strings.TrimSpace(webui.AsString(m, "cookiecloud_password", p.cfg.CookieCloudPassword))
	p.cfg.SitePasskeys = strings.TrimSpace(webui.AsString(m, "site_passkeys", p.cfg.SitePasskeys))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":              p.cfg.Enabled,
		"notify":               p.cfg.Notify,
		"cron":                 p.cfg.Cron,
		"token":                p.cfg.Token,
		"skipverify":           p.cfg.SkipVerify,
		"auto_start":           p.cfg.AutoStart,
		"reuse_save_path":      p.cfg.ReuseSavePath,
		"addhosttotag":         p.cfg.AddHostToTag,
		"labelsafterseed":      p.cfg.LabelsAfterSeed,
		"nolabels":             p.cfg.NoLabels,
		"downloader_type":      p.cfg.DownloaderType,
		"downloader_host":      p.cfg.DownloaderHost,
		"downloader_user":      p.cfg.DownloaderUser,
		"downloader_pass":      p.cfg.DownloaderPass,
		"cookiecloud_url":      p.cfg.CookieCloudURL,
		"cookiecloud_uuid":     p.cfg.CookieCloudUUID,
		"cookiecloud_password": p.cfg.CookieCloudPassword,
		"site_passkeys":        p.cfg.SitePasskeys,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "IYUUAutoSeedJob", Name: "IYUU 定时自动辅种", Expr: p.cfg.Cron, Action: "/run"},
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
		var cache map[string]bool
		if found, err := host.KVGet(ctx, kvCacheKey, &cache); err == nil && found && cache != nil {
			p.mu.Lock()
			p.doneSet = cache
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
	_, err := p.runReseed(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runReseed(ctx)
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
		msg, err := p.runReseed(r.Context())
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
		p.doneSet = map[string]bool{}
		host := p.host
		p.mu.Unlock()
		if host != nil {
			_ = host.KVSet(ctx, kvHistoryKey, []HistoryItem{})
			_ = host.KVSet(ctx, kvCacheKey, map[string]bool{})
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
	cacheCnt := len(p.doneSet)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":      h.Time,
			"site":      h.Site,
			"torrent":   h.Torrent,
			"info_hash": h.InfoHash,
			"status":    h.Status,
		})
	}
	return webui.PanelState{
		PluginID: "IYUUAutoSeed",
		Title:    "IYUU自动辅种",
		Subtitle: "对接新版 2025.iyuu.cn API，批量匹配下载器做种 info_hash 并执行跨站自动辅种",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史辅种缓存", Value: cacheCnt},
			{Label: "历史记录", Value: len(hist)},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送辅种汇总通知", Type: "boolean", Default: true},
			{Key: "skipverify", Label: "跳过校验", Type: "boolean", Default: true},
			{Key: "auto_start", Label: "辅种后自动开始", Type: "boolean", Default: true},
			{Key: "reuse_save_path", Label: "复用原种子保存路径", Type: "boolean", Default: true},
			{Key: "addhosttotag", Label: "自动添加站点域名标签", Type: "boolean", Default: true},
			{Key: "cron", Label: "执行 Cron", Type: "text", Default: "23 4 * * *"},
			{Key: "token", Label: "IYUU Token", Type: "password"},
			{Key: "labelsafterseed", Label: "辅种后添加标签（逗号分隔）", Type: "text", Default: "已整理,辅种"},
			{Key: "nolabels", Label: "排除标签（逗号分隔）", Type: "text"},
			{Key: "downloader_type", Label: "下载器类型", Type: "select", Default: "transmission", Options: []webui.SelectOption{
				{Label: "Transmission", Value: "transmission"},
				{Label: "qBittorrent", Value: "qbittorrent"},
			}},
			{Key: "downloader_host", Label: "下载器地址", Type: "text", Placeholder: "http://192.168.0.106:9091"},
			{Key: "downloader_user", Label: "下载器用户名", Type: "text"},
			{Key: "downloader_pass", Label: "下载器密码", Type: "password"},
			{Key: "cookiecloud_url", Label: "CookieCloud 地址", Type: "text", Default: "http://127.0.0.1:13000/cookiecloud"},
			{Key: "cookiecloud_uuid", Label: "CookieCloud Key", Type: "text"},
			{Key: "cookiecloud_password", Label: "CookieCloud 密码", Type: "password"},
			{Key: "site_passkeys", Label: "辅种站点 Passkey 配置（每行：域名|passkey）", Type: "textarea", Full: true, Hint: "如：hhanclub.net|你的passkey（留空时尝试带 Cookie 下载种子）"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "site", Label: "目标站点"},
			{Key: "torrent", Label: "种子"},
			{Key: "info_hash", Label: "InfoHash"},
			{Key: "status", Label: "状态"},
		},
		History: rows,
	}
}

type iyuuSite struct {
	ID           int    `json:"id"`
	Site         string `json:"site"`
	Nickname     string `json:"nickname"`
	BaseURL      string `json:"base_url"`
	DownloadPage string `json:"download_page"`
	IsHTTPS      int    `json:"is_https"`
}

func iyuuReq(ctx context.Context, cli *http.Client, token, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, iyuuBaseURL+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("token", token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("IYUU 响应解析失败 (HTTP %d): %s", resp.StatusCode, string(raw[:min(200, len(raw))]))
	}
	if env.Code != 0 {
		return fmt.Errorf("IYUU 接口返回 code=%d: %s", env.Code, env.Msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func (p *Plugin) runReseed(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	if cfg.Token == "" {
		return "", fmt.Errorf("未配置 IYUU Token")
	}
	dl, err := downloader.New(downloader.Config{
		Type:     cfg.DownloaderType,
		Host:     cfg.DownloaderHost,
		Username: cfg.DownloaderUser,
		Password: cfg.DownloaderPass,
	})
	if err != nil {
		return "", err
	}
	torrents, err := dl.ListTorrents(ctx)
	if err != nil {
		return "", fmt.Errorf("读取下载器种子列表失败: %w", err)
	}

	noLabels := map[string]bool{}
	for _, l := range webui.SplitCSV(cfg.NoLabels) {
		noLabels[strings.ToLower(l)] = true
	}

	existingHashes := map[string]downloader.Torrent{}
	var queryHashes []string
	for _, t := range torrents {
		existingHashes[t.Hash] = t
		if t.Progress < 0.999 {
			continue
		}
		skip := false
		for _, tg := range t.Tags {
			if noLabels[strings.ToLower(tg)] {
				skip = true
				break
			}
		}
		if !skip {
			queryHashes = append(queryHashes, t.Hash)
		}
	}
	if len(queryHashes) == 0 {
		return "下载器中无满足条件的已完成种子", nil
	}

	cli := &http.Client{Timeout: 60 * time.Second}
	var sitesResp struct {
		Sites []iyuuSite `json:"sites"`
	}
	if err := iyuuReq(ctx, cli, cfg.Token, http.MethodGet, "/reseed/sites/index", nil, &sitesResp); err != nil {
		return "", fmt.Errorf("拉取 IYUU 站点清单失败: %w", err)
	}
	siteMap := map[int]iyuuSite{}
	var allSids []int
	for _, s := range sitesResp.Sites {
		siteMap[s.ID] = s
		allSids = append(allSids, s.ID)
	}

	var reportResp struct {
		SidSHA1 string `json:"sid_sha1"`
	}
	if err := iyuuReq(ctx, cli, cfg.Token, http.MethodPost, "/reseed/sites/reportExisting", map[string]any{"sid_list": allSids}, &reportResp); err != nil {
		return "", fmt.Errorf("IYUU 汇报站点失败: %w", err)
	}

	// Parse passkeys & optional CookieCloud
	passkeys := map[string]string{}
	for _, line := range webui.SplitLines(cfg.SitePasskeys) {
		parts := strings.Split(line, "|")
		if len(parts) >= 2 {
			passkeys[strings.ToLower(strings.TrimSpace(parts[0]))] = strings.TrimSpace(parts[1])
		}
	}
	var ccPayload *cookiecloud.Payload
	if cfg.CookieCloudUUID != "" && cfg.CookieCloudPassword != "" {
		cc := cookiecloud.NewClient(cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
		if pl, cerr := cc.Fetch(ctx); cerr == nil {
			ccPayload = pl
		}
	}

	// Query in batches of 100
	addedCnt := 0
	matchedCnt := 0
	failedCnt := 0
	var detailRows [][]string
	baseTags := webui.SplitCSV(cfg.LabelsAfterSeed)
	for i := 0; i < len(queryHashes); i += 100 {
		end := min(len(queryHashes), i+100)
		batch := append([]string(nil), queryHashes[i:end]...)
		sort.Strings(batch)
		jsonBytes, _ := json.Marshal(batch)
		sum := sha1.Sum(jsonBytes)
		var reseedData map[string]struct {
			Torrent []struct {
				SID       int    `json:"sid"`
				TorrentID any    `json:"torrent_id"`
				InfoHash  string `json:"info_hash"`
			} `json:"torrent"`
		}
		err := iyuuReq(ctx, cli, cfg.Token, http.MethodPost, "/reseed/index/index", map[string]any{
			"hash":      string(jsonBytes),
			"sha1":      hex.EncodeToString(sum[:]),
			"sid_sha1":  reportResp.SidSHA1,
			"timestamp": time.Now().Unix(),
			"version":   iyuuVersion,
		}, &reseedData)
		if err != nil {
			continue
		}
		for srcHash, item := range reseedData {
			srcT := existingHashes[strings.ToLower(srcHash)]
			for _, cand := range item.Torrent {
				nh := strings.ToLower(strings.TrimSpace(cand.InfoHash))
				if nh == "" || existingHashes[nh].Hash != "" {
					continue
				}
				p.mu.RLock()
				alreadyDone := p.doneSet[nh]
				p.mu.RUnlock()
				if alreadyDone {
					continue
				}
				site, ok := siteMap[cand.SID]
				if !ok {
					continue
				}
				dom := strings.ToLower(strings.TrimSpace(site.BaseURL))
				pk := matchPasskey(dom, passkeys)
				ck := ""
				if ccPayload != nil {
					ck = cookiecloud.ExtractDomainCookieString(ccPayload, dom)
				}
				if pk == "" && ck == "" {
					continue
				}
				matchedCnt++
				dlURL := buildIYUUDownloadURL(site, fmt.Sprint(cand.TorrentID), pk)
				if dlURL == "" {
					continue
				}
				tReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
				if ck != "" {
					tReq.Header.Set("Cookie", ck)
				}
				tReq.Header.Set("User-Agent", "Mozilla/5.0")
				tResp, terr := cli.Do(tReq)
				if terr != nil {
					continue
				}
				tBytes, _ := io.ReadAll(io.LimitReader(tResp.Body, 8<<20))
				tResp.Body.Close()
				if tResp.StatusCode >= 400 || len(tBytes) < 32 || tBytes[0] != 'd' {
					continue
				}
				tags := append([]string(nil), baseTags...)
				if cfg.AddHostToTag && dom != "" {
					tags = append(tags, dom)
				}
				savePath := ""
				if cfg.ReuseSavePath {
					savePath = srcT.SavePath
				}
				if aerr := dl.AddTorrent(ctx, downloader.AddOptions{
					TorrentBytes: tBytes,
					FileName:     fmt.Sprintf("iyuu_%s_%v.torrent", site.Site, cand.TorrentID),
					SavePath:     savePath,
					Tags:         tags,
					Paused:       !cfg.AutoStart,
					SkipChecking: cfg.SkipVerify,
				}); aerr != nil {
					failedCnt++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: srcT.Name, InfoHash: nh, Status: "添加失败: " + aerr.Error()})
					detailRows = append(detailRows, []string{
						webui.MDCell(site.Nickname, 12),
						webui.MDCell(srcT.Name, 32),
						"❌ 失败",
					})
					continue
				}
				addedCnt++
				existingHashes[nh] = srcT
				p.markDone(ctx, nh)
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: srcT.Name, InfoHash: nh, Status: "辅种成功"})
				detailRows = append(detailRows, []string{
					webui.MDCell(site.Nickname, 12),
					webui.MDCell(srcT.Name, 32),
					"✅ 辅种成功",
				})
			}
		}
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("IYUU 辅种完成：扫描 %d 种子，命中候选 %d 条，成功辅种 %d 条", len(queryHashes), matchedCnt, addedCnt)
	if cfg.Notify && host != nil && (addedCnt > 0 || failedCnt > 0) {
		dlLabel := "qBittorrent"
		if strings.EqualFold(cfg.DownloaderType, "transmission") {
			dlLabel = "Transmission"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"🌱 成功辅种", "🔍 命中候选", "📦 扫描做种", "❌ 失败"},
			[][]string{{
				fmt.Sprintf("**%d 条**", addedCnt),
				fmt.Sprintf("%d 条", matchedCnt),
				fmt.Sprintf("%d 个", len(queryHashes)),
				fmt.Sprintf("%d 条", failedCnt),
			}},
		))
		if len(detailRows) > 0 {
			sb.WriteString("\n")
			show := detailRows
			if len(show) > 15 {
				show = show[:15]
			}
			sb.WriteString(webui.MDTable([]string{"辅种站点", "种子名称", "状态"}, show))
			if len(detailRows) > 15 {
				sb.WriteString(fmt.Sprintf("\n另有 **%d** 条记录未展开，详见插件「运行记录」。", len(detailRows)-15))
			}
		}
		sb.WriteString(fmt.Sprintf("\n⏰ %s · 下载器 `%s`", nowStr, dlLabel))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: "🌱 IYUU 自动辅种完成",
			Text:  sb.String(),
		})
	}
	return msg, nil
}

func matchPasskey(domain string, passkeys map[string]string) string {
	for k, v := range passkeys {
		if strings.Contains(domain, k) || strings.Contains(k, domain) {
			return v
		}
	}
	return ""
}

func buildIYUUDownloadURL(site iyuuSite, tid, passkey string) string {
	scheme := "https"
	if site.IsHTTPS == 0 {
		scheme = "http"
	}
	base := strings.TrimRight(site.BaseURL, "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = scheme + "://" + base
	}
	page := strings.TrimLeft(site.DownloadPage, "/")
	if page == "" {
		page = "download.php?id={}"
	}
	page = strings.ReplaceAll(page, "{}", url.QueryEscape(tid))
	full := base + "/" + page
	if passkey != "" && !strings.Contains(full, "passkey=") {
		sep := "&"
		if !strings.Contains(full, "?") {
			sep = "?"
		}
		full += sep + "passkey=" + url.QueryEscape(passkey)
	}
	return full
}

func (p *Plugin) markDone(ctx context.Context, hash string) {
	p.mu.Lock()
	p.doneSet[hash] = true
	cp := make(map[string]bool, len(p.doneSet))
	for k, v := range p.doneSet {
		cp[k] = v
	}
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvCacheKey, cp)
	}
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
		fmt.Fprintf(os.Stderr, "IYUUAutoSeed 退出异常: %v\n", err)
		os.Exit(1)
	}
}
