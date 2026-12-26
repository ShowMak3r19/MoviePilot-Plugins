package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/cookiecloud"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	pluginVersion  = "1.0.6"
	kvHistoryKey   = "history"
	maxHistory     = 200
	defaultOCRHost = "https://movie-pilot.org"
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	Notify              bool   `json:"notify"`
	Cron                string `json:"cron"`
	CookieCloudURL      string `json:"cookiecloud_url"`
	CookieCloudUUID     string `json:"cookiecloud_uuid"`
	CookieCloudPassword string `json:"cookiecloud_password"`
	UserAgent           string `json:"user_agent"`
	SignDomains         string `json:"sign_domains"`
	LoginDomains        string `json:"login_domains"`
	CustomCookies       string `json:"custom_cookies"`
	MTeamAPIKey         string `json:"mteam_api_key"`
	OCRHost             string `json:"ocr_host"`
	RetryKeyword        string `json:"retry_keyword"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Site   string `json:"site"`
	Action string `json:"action"`
	OK     bool   `json:"ok"`
	Status string `json:"status"`
	Detail string `json:"detail"`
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
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled:        false,
			Notify:         true,
			Cron:           "30 8 * * *",
			CookieCloudURL: "http://127.0.0.1:13000/cookiecloud",
			UserAgent:      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			OCRHost:        defaultOCRHost,
			RetryKeyword:   "错误|失败",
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
		ID:               "AutoSignIn",
		StorageNamespace: "AutoSignIn",
		Name:             "站点自动签到",
		Version:          pluginVersion,
		Binary:           "autosignin",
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
	if u := strings.TrimSpace(webui.AsString(m, "cookiecloud_url", "")); u != "" {
		p.cfg.CookieCloudURL = u
	}
	p.cfg.CookieCloudUUID = strings.TrimSpace(webui.AsString(m, "cookiecloud_uuid", p.cfg.CookieCloudUUID))
	p.cfg.CookieCloudPassword = strings.TrimSpace(webui.AsString(m, "cookiecloud_password", p.cfg.CookieCloudPassword))
	if ua := strings.TrimSpace(webui.AsString(m, "user_agent", "")); ua != "" {
		p.cfg.UserAgent = ua
	}
	p.cfg.SignDomains = strings.TrimSpace(webui.AsString(m, "sign_domains", p.cfg.SignDomains))
	p.cfg.LoginDomains = strings.TrimSpace(webui.AsString(m, "login_domains", p.cfg.LoginDomains))
	p.cfg.CustomCookies = strings.TrimSpace(webui.AsString(m, "custom_cookies", p.cfg.CustomCookies))
	p.cfg.MTeamAPIKey = strings.TrimSpace(webui.AsString(m, "mteam_api_key", p.cfg.MTeamAPIKey))
	if _, exists := m["ocr_host"]; exists {
		p.cfg.OCRHost = strings.TrimSpace(webui.AsString(m, "ocr_host", ""))
	}
	if rk := strings.TrimSpace(webui.AsString(m, "retry_keyword", "")); rk != "" {
		p.cfg.RetryKeyword = rk
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":              p.cfg.Enabled,
		"notify":               p.cfg.Notify,
		"cron":                 p.cfg.Cron,
		"cookiecloud_url":      p.cfg.CookieCloudURL,
		"cookiecloud_uuid":     p.cfg.CookieCloudUUID,
		"cookiecloud_password": p.cfg.CookieCloudPassword,
		"user_agent":           p.cfg.UserAgent,
		"sign_domains":         p.cfg.SignDomains,
		"login_domains":        p.cfg.LoginDomains,
		"custom_cookies":       p.cfg.CustomCookies,
		"mteam_api_key":        p.cfg.MTeamAPIKey,
		"ocr_host":             p.cfg.OCRHost,
		"retry_keyword":        p.cfg.RetryKeyword,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "AutoSignInJob", Name: "站点自动签到与保活", Expr: p.cfg.Cron, Action: "/run"},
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
	_, err := p.runSignIn(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runSignIn(ctx)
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
		msg, err := p.runSignIn(r.Context())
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
			"site":   h.Site,
			"action": h.Action,
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "AutoSignIn",
		Title:    "站点自动签到",
		Subtitle: "优先通过宿主受控 SiteFetch 复用 MP 站点 Cookie 执行多站点签到与保活，异常时自动回退 CookieCloud / 手工 Cookie",
		Version:  pluginVersion,
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史签到记录", Value: len(hist)},
			{Label: "执行 Cron", Value: cfg.Cron},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送签到汇总通知", Type: "boolean", Default: true},
			{Key: "cron", Label: "执行周期 Cron", Type: "text", Default: "30 8 * * *"},
			{Key: "cookiecloud_url", Label: "CookieCloud 服务地址", Type: "text", Default: "http://127.0.0.1:13000/cookiecloud"},
			{Key: "cookiecloud_uuid", Label: "CookieCloud Key (UUID)", Type: "text"},
			{Key: "cookiecloud_password", Label: "CookieCloud 端对端密码", Type: "password"},
			{Key: "sign_domains", Label: "签到站点域名（逗号分隔，留空自动对全部启用站点签到）", Type: "text", Full: true, Placeholder: "hhanclub.net,hdsky.me,ptchdbits.co,qingwapt.com,pterclub.net"},
			{Key: "login_domains", Label: "模拟登录保活域名（逗号分隔）", Type: "text", Full: true, Placeholder: "hhanclub.net,audiences.me,hdsky.me,ptchdbits.co,qingwapt.com,pterclub.net"},
			{Key: "ocr_host", Label: "验证码 OCR 服务地址（用于天空等带验证码站点，留空关闭）", Type: "text", Default: defaultOCRHost, Placeholder: defaultOCRHost},
			{Key: "mteam_api_key", Label: "M-Team API Key（x-api-key，可选）", Type: "password"},
			{Key: "custom_cookies", Label: "手工覆盖 Cookie（每行：域名|Cookie）", Type: "textarea", Full: true},
			{Key: "retry_keyword", Label: "重试关键字正则", Type: "text", Default: "错误|失败"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "site", Label: "站点"},
			{Key: "action", Label: "模式"},
			{Key: "status", Label: "结果"},
			{Key: "detail", Label: "详情"},
		},
		History: rows,
	}
}

type targetSite struct {
	Order         int
	SiteID        int64
	HasHostCookie bool
	HasHostAPIKey bool
	Name          string
	Domain        string
	URL           string
	DoSign        bool
	DoLog         bool
}

func (p *Plugin) runSignIn(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	// Load CookieCloud payload once
	var ccPayload *cookiecloud.Payload
	if cfg.CookieCloudUUID != "" && cfg.CookieCloudPassword != "" {
		cc := cookiecloud.NewClient(cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
		if pl, err := cc.Fetch(ctx); err == nil {
			ccPayload = pl
		} else {
			pluginsdk.LogWarn("拉取本地 CookieCloud 失败，将仅使用手工 Cookie", map[string]any{"err": err.Error()})
		}
	}

	customMap := map[string]string{}
	for _, line := range webui.SplitLines(cfg.CustomCookies) {
		if d, ck, ok := strings.Cut(line, "|"); ok {
			customMap[strings.ToLower(strings.TrimSpace(d))] = strings.TrimSpace(ck)
		}
	}

	// Build target site list from host sites + configured domains in deterministic order
	signList := webui.SplitCSV(cfg.SignDomains)
	loginList := webui.SplitCSV(cfg.LoginDomains)
	signSet := toLowerSet(signList)
	loginSet := toLowerSet(loginList)
	targets := map[string]*targetSite{}
	nextOrder := 0

	if host != nil {
		if sites, err := host.ListSites(ctx); err == nil {
			for _, s := range sites {
				if !s.Enabled {
					continue
				}
				dom := strings.ToLower(strings.TrimSpace(s.Domain))
				if dom == "" {
					continue
				}
				doS := len(signSet) == 0 || signSet[dom]
				doL := loginSet[dom]
				if doS || doL {
					targets[dom] = &targetSite{
						Order:         nextOrder,
						SiteID:        s.ID,
						HasHostCookie: s.HasCookie,
						HasHostAPIKey: s.HasAPIKey,
						Name:          nonEmptyOr(s.Name, dom),
						Domain:        dom,
						URL:           "https://" + dom,
						DoSign:        doS,
						DoLog:         doL,
					}
					nextOrder++
				}
			}
		}
	}
	for _, rawDom := range signList {
		dom := strings.ToLower(strings.TrimSpace(rawDom))
		if dom == "" {
			continue
		}
		if _, ok := targets[dom]; !ok {
			targets[dom] = &targetSite{Order: nextOrder, Name: dom, Domain: dom, URL: "https://" + dom, DoSign: true, DoLog: loginSet[dom]}
			nextOrder++
		}
	}
	for _, rawDom := range loginList {
		dom := strings.ToLower(strings.TrimSpace(rawDom))
		if dom == "" {
			continue
		}
		if t, ok := targets[dom]; ok {
			t.DoLog = true
		} else {
			targets[dom] = &targetSite{Order: nextOrder, Name: dom, Domain: dom, URL: "https://" + dom, DoLog: true}
			nextOrder++
		}
	}

	orderedTargets := make([]*targetSite, 0, len(targets))
	for _, t := range targets {
		orderedTargets = append(orderedTargets, t)
	}
	sort.Slice(orderedTargets, func(i, j int) bool {
		if orderedTargets[i].Order != orderedTargets[j].Order {
			return orderedTargets[i].Order < orderedTargets[j].Order
		}
		return orderedTargets[i].Domain < orderedTargets[j].Domain
	})

	var retryRe *regexp.Regexp
	if rk := strings.TrimSpace(cfg.RetryKeyword); rk != "" {
		if compiled, err := regexp.Compile("(?i)" + rk); err == nil {
			retryRe = compiled
		}
	}

	cli := &http.Client{Timeout: 25 * time.Second}
	okCnt, failCnt := 0, 0
	var detailRows [][]string

	for _, t := range orderedTargets {
		ck := customMap[t.Domain]
		if ck == "" && ccPayload != nil {
			ck = cookiecloud.ExtractDomainCookieString(ccPayload, t.Domain)
		}
		ok, mode, detail := executeTargetSite(ctx, host, cli, t, ck, cfg, retryRe)

		statusStr := "成功"
		if ok {
			okCnt++
		} else {
			failCnt++
			statusStr = "失败"
		}
		statusIcon := "✅ 成功"
		if !ok {
			statusIcon = "❌ 失败"
		}
		detailRows = append(detailRows, []string{
			webui.MDLink(t.Name, t.URL, 16),
			webui.MDCell(mode, 12),
			statusIcon,
			webui.MDCell(detail, 36),
		})
		p.record(ctx, HistoryItem{
			Time:   time.Now().Format("2006-01-02 15:04:05"),
			Site:   t.Name,
			Action: mode,
			OK:     ok,
			Status: statusStr,
			Detail: detail,
		})
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("站点签到完成：成功 %d 个，失败 %d 个", okCnt, failCnt)
	if cfg.Notify && host != nil && len(detailRows) > 0 {
		titlePrefix := "✅ 站点自动签到完成"
		if failCnt > 0 {
			titlePrefix = "⚠️ 站点自动签到完成（存在异常）"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"✅ 成功", "❌ 失败", "🌐 站点总数"},
			[][]string{{
				fmt.Sprintf("**%d 个**", okCnt),
				fmt.Sprintf("**%d 个**", failCnt),
				fmt.Sprintf("%d 个", okCnt+failCnt),
			}},
		))
		sb.WriteString("\n")
		sb.WriteString(webui.MDTable(
			[]string{"站点", "方式", "状态", "结果详情"},
			detailRows,
		))
		sb.WriteString(fmt.Sprintf("\n⏰ %s", nowStr))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: titlePrefix,
			Text:  sb.String(),
		})
	}
	return msg, nil
}

type siteClient interface {
	GetText(ctx context.Context, path string) (int, string, string, error)
	PostFormText(ctx context.Context, path string, form url.Values, referer string) (int, string, string, error)
	SupportsBinary() bool
	GetBytes(ctx context.Context, path string, referer string) (int, []byte, error)
}

type directSiteClient struct {
	cli     *http.Client
	baseURL string
	cookie  string
	ua      string
}

func (c *directSiteClient) resolveURL(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return c.baseURL
	}
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	return strings.TrimRight(strings.TrimSpace(c.baseURL), "/") + "/" + strings.TrimLeft(p, "/")
}

func (c *directSiteClient) GetText(ctx context.Context, path string) (int, string, string, error) {
	return httpGetText(ctx, c.cli, c.resolveURL(path), c.cookie, c.ua)
}

func (c *directSiteClient) PostFormText(ctx context.Context, path string, form url.Values, referer string) (int, string, string, error) {
	ref := strings.TrimSpace(referer)
	if ref != "" && !strings.HasPrefix(ref, "http://") && !strings.HasPrefix(ref, "https://") {
		ref = c.resolveURL(ref)
	}
	return httpPostFormText(ctx, c.cli, c.resolveURL(path), form, c.cookie, c.ua, ref)
}

func (c *directSiteClient) SupportsBinary() bool { return true }

func (c *directSiteClient) GetBytes(ctx context.Context, path string, referer string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.resolveURL(path), nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("User-Agent", c.ua)
	if ref := strings.TrimSpace(referer); ref != "" {
		if !strings.HasPrefix(ref, "http://") && !strings.HasPrefix(ref, "https://") {
			ref = c.resolveURL(ref)
		}
		req.Header.Set("Referer", ref)
	}
	resp, err := c.cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, data, err
}

type hostSiteClient struct {
	host   *pluginsdk.HostClient
	siteID int64
}

func (c *hostSiteClient) GetText(ctx context.Context, path string) (int, string, string, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "/"
	}
	resp, err := c.host.SiteFetch(ctx, pluginsdk.SiteFetchRequest{
		SiteID:         c.siteID,
		Method:         http.MethodGet,
		Target:         pluginsdk.SiteFetchTargetWeb,
		URL:            p,
		Headers:        map[string]string{"Accept-Language": "zh-CN,zh;q=0.9"},
		TimeoutSeconds: 25,
	})
	if err != nil {
		return 0, "", "", err
	}
	return resp.StatusCode, resp.FinalURL, resp.Body, nil
}

func (c *hostSiteClient) PostFormText(ctx context.Context, path string, form url.Values, referer string) (int, string, string, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "/"
	}
	headers := map[string]string{
		"Content-Type":    "application/x-www-form-urlencoded",
		"Accept-Language": "zh-CN,zh;q=0.9",
	}
	if ref := strings.TrimSpace(referer); strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		headers["Referer"] = ref
	}
	resp, err := c.host.SiteFetch(ctx, pluginsdk.SiteFetchRequest{
		SiteID:         c.siteID,
		Method:         http.MethodPost,
		Target:         pluginsdk.SiteFetchTargetWeb,
		URL:            p,
		Headers:        headers,
		Body:           form.Encode(),
		TimeoutSeconds: 25,
	})
	if err != nil {
		return 0, "", "", err
	}
	return resp.StatusCode, resp.FinalURL, resp.Body, nil
}

func (c *hostSiteClient) SupportsBinary() bool { return false }

func (c *hostSiteClient) GetBytes(_ context.Context, _ string, _ string) (int, []byte, error) {
	return 0, nil, fmt.Errorf("宿主机 SiteFetch 不支持原始二进制响应")
}

func isHostBridgeUnavailable(detail string) bool {
	return strings.Contains(detail, "宿主拒绝访问") ||
		strings.Contains(detail, "宿主返回错误") ||
		strings.Contains(detail, "调用宿主")
}

func shouldFallbackFromHostFetch(detail string) bool {
	return isHostBridgeUnavailable(detail) ||
		strings.Contains(detail, "Cookie 已失效") ||
		strings.Contains(detail, "需要本地 Cookie 拉取验证码")
}

// executeTargetSite runs sign-in or simulated login for one site with optional single retry.
// Prefers MP host SiteFetch (reusing host DB Cookie/UA/Proxy) and falls back to custom/CookieCloud cookies when needed.
// A failed sign-in is NEVER masked as success by a simulated login fallback.
func executeTargetSite(ctx context.Context, host *pluginsdk.HostClient, cli *http.Client, t *targetSite, ck string, cfg Config, retryRe *regexp.Regexp) (bool, string, string) {
	runOnce := func() (bool, string, string) {
		if strings.Contains(t.Domain, "m-team") && (cfg.MTeamAPIKey != "" || (host != nil && t.SiteID > 0 && t.HasHostAPIKey)) {
			if host != nil && t.SiteID > 0 && t.HasHostAPIKey {
				if ok, detail := signMTeamViaHost(ctx, host, t.SiteID); ok {
					return true, "M-Team保活", detail
				} else if cfg.MTeamAPIKey == "" {
					return false, "M-Team保活", detail
				}
			}
			ok, detail := signMTeam(ctx, cli, cfg.MTeamAPIKey, cfg.UserAgent)
			return ok, "M-Team保活", detail
		}

		mode := map[bool]string{true: "签到", false: "模拟登录"}[t.DoSign]
		useHost := host != nil && t.SiteID > 0 && t.HasHostCookie
		hasLocalCK := strings.TrimSpace(ck) != ""
		if !useHost && !hasLocalCK {
			return false, mode, "未找到该站点 Cookie（宿主未配置且 CookieCloud/手工配置均未命中）"
		}

		runWith := func(sc siteClient, visitPath string) (bool, string) {
			if t.DoSign {
				return signSiteWithClient(ctx, sc, t.Domain, cfg.OCRHost)
			}
			return visitSiteWithClient(ctx, sc, visitPath)
		}

		var primaryClient siteClient
		var primaryVisitPath string
		if useHost {
			hc := &hostSiteClient{host: host, siteID: t.SiteID}
			primaryClient = hc
			primaryVisitPath = "/"
			ok, detail := runWith(hc, "/")
			if ok {
				return true, mode, detail
			}
			if hasLocalCK && shouldFallbackFromHostFetch(detail) {
				dc := &directSiteClient{cli: cli, baseURL: t.URL, cookie: ck, ua: cfg.UserAgent}
				ok2, detail2 := runWith(dc, "")
				if ok2 {
					return true, mode, detail2
				}
				if isHostBridgeUnavailable(detail) || strings.Contains(detail, "需要本地 Cookie 拉取验证码") {
					detail = detail2
					primaryClient = dc
					primaryVisitPath = ""
				}
			}
			if t.DoSign && t.DoLog && !strings.Contains(detail, "Cookie 已失效") && !isHostBridgeUnavailable(detail) {
				if okKeep, _ := visitSiteWithClient(ctx, primaryClient, primaryVisitPath); okKeep {
					detail += "（已保活，但签到未完成）"
				}
			}
			return false, mode, detail
		}

		dc := &directSiteClient{cli: cli, baseURL: t.URL, cookie: ck, ua: cfg.UserAgent}
		ok, detail := runWith(dc, "")
		if !ok && t.DoSign && t.DoLog && !strings.Contains(detail, "Cookie 已失效") {
			if okKeep, _ := visitSiteWithClient(ctx, dc, ""); okKeep {
				detail += "（已保活，但签到未完成）"
			}
		}
		return ok, mode, detail
	}

	ok, mode, detail := runOnce()
	if !ok && shouldRetryFailure(detail, retryRe) {
		select {
		case <-ctx.Done():
			return ok, mode, detail
		case <-time.After(2 * time.Second):
		}
		ok, mode, detail = runOnce()
	}
	return ok, mode, detail
}

func shouldRetryFailure(detail string, retryRe *regexp.Regexp) bool {
	if detail == "" ||
		strings.Contains(detail, "Cookie 已失效") ||
		strings.Contains(detail, "未找到该站点 Cookie") ||
		strings.Contains(detail, "宿主拒绝访问") ||
		strings.Contains(detail, "需要本地 Cookie 拉取验证码") {
		return false
	}
	if retryRe != nil && retryRe.MatchString(detail) {
		return true
	}
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "eof") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "http 5")
}

var (
	reScriptBlock      = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script>`)
	reStyleBlock       = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style>`)
	reTemplateBlock    = regexp.MustCompile(`(?is)<template\b[^>]*>.*?</template>`)
	reNoScriptBlock    = regexp.MustCompile(`(?is)<noscript\b[^>]*>.*?</noscript>`)
	reHTMLComment      = regexp.MustCompile(`(?s)<!--.*?-->`)
	reLoginForm        = regexp.MustCompile(`(?i)(action=["'][^"']*(?:take)?login\.php|<input[^>]+type=["']password["']|<input[^>]+name=["']password["'])`)
	reLoggedIn         = regexp.MustCompile(`(?i)(logout\.php|userdetails\.php\?id=|usercp\.php)`)
	reNeedLogText      = regexp.MustCompile(`(?i)(需要登录|未登录|请先登录|您尚未登录|not logged in|please log\s*in)`)
	reHTMLTags         = regexp.MustCompile(`<[^>]+>`)
	reInputTag         = regexp.MustCompile(`(?is)<input\b[^>]*>`)
	reButtonTag        = regexp.MustCompile(`(?is)<button\b[^>]*>(.*?)</button>`)
	reAttrName         = regexp.MustCompile(`(?i)\bname\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s/>]+))`)
	reAttrValue        = regexp.MustCompile(`(?i)\bvalue\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s/>]+))`)
	reAttrType         = regexp.MustCompile(`(?i)\btype\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s/>]+))`)
	reSignFailText     = regexp.MustCompile(`(?i)(?:签到|簽到)(?:失败|失敗|未成功)|(?:未|没有|沒有)(?:签到|簽到)成功|(?:您|你)(?:今天|今日)(?:尚未|还未|還未|未|没有|沒有)(?:完成)?(?:签到|簽到)`)
	reAlreadySigned    = regexp.MustCompile(`(?i)(?:今天|今日)(?:已经|已)(?:签过到|签到|簽到)|(?:您|你)(?:今天|今日)(?:已经|已)(?:签过到|签到过|签到|簽到)|请勿重复(?:刷新|签到)|今日已签到|今天已经签过到了|you have already attend`)
	reStrictSignOK     = regexp.MustCompile(`(?i)(签到成功|簽到成功|成功签到|签到已得\s*\d+|(?:本次|此次|今日|今天)(?:签到|簽到)(?:您|你)?(?:获得|獲得)(?:了)?\s*\d+|you have already attended\s+\d+\s+days)`)
	reNexusSummary     = regexp.MustCompile(`这是您的第\s*(\d+)\s*次签到[，,、]?\s*已连续签到\s*(\d+)\s*天[，,。.\s]*(?:本次签到获得\s*(\d+(?:\.\d+)?)\s*(?:个|克|点|枚|颗)?([^\s，,。.!！<]+))?`)
	reCHDBitsAlready   = regexp.MustCompile(`(?i)(?:今天|今日)(?:已经|已)(?:签过到|签到|簽到)`)
	reCHDBitsReward    = regexp.MustCompile(`(?:获得了|获得|得到|奖励|发放)\s*(\d+(?:\.\d+)?)\s*(?:点|个)?魔力值?`)
	reCHDBitsRuleNoise = regexp.MustCompile(`(?:不会用户[,，]?\s*获得|已退学用户签到[,，]?\s*获得|额外获得)\s*\d+(?:\.\d+)?\s*(?:点|个)?魔力值?`)
	reHDSkySigned      = regexp.MustCompile(`(?i)(?:\[\s*已签到\s*\]|今日已签到|今天已签到|已签到)`)
)

func isLoginURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	path := strings.ToLower(strings.TrimRight(u.Path, "/"))
	return path == "/login" || path == "/signin" ||
		strings.HasSuffix(path, "/login.php") ||
		strings.HasSuffix(path, "/takelogin.php")
}

func stripNonVisibleHTML(body string) string {
	s := reScriptBlock.ReplaceAllString(body, " ")
	s = reStyleBlock.ReplaceAllString(s, " ")
	s = reTemplateBlock.ReplaceAllString(s, " ")
	s = reNoScriptBlock.ReplaceAllString(s, " ")
	s = reHTMLComment.ReplaceAllString(s, " ")
	return s
}

func visiblePlainText(body string) string {
	cleaned := stripNonVisibleHTML(body)
	plain := html.UnescapeString(reHTMLTags.ReplaceAllString(cleaned, " "))
	return strings.Join(strings.Fields(plain), " ")
}

func isLoginRequired(finalURL, htmlBody string) bool {
	if isLoginURL(finalURL) {
		return true
	}
	cleaned := stripNonVisibleHTML(htmlBody)
	if reLoginForm.MatchString(cleaned) {
		return true
	}
	if reLoggedIn.MatchString(cleaned) {
		return false
	}
	plain := strings.TrimSpace(reHTMLTags.ReplaceAllString(cleaned, " "))
	return reNeedLogText.MatchString(plain)
}

func firstSubmatch(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			return html.UnescapeString(strings.TrimSpace(m[i]))
		}
	}
	return ""
}

func hasPendingSignInButton(cleanedHTML string) bool {
	pendingLabels := map[string]bool{
		"签到": true, "簽到": true, "立即签到": true, "立即簽到": true,
		"每日签到": true, "打卡": true, "checkin": true, "checkinnow": true,
	}
	for _, tag := range reInputTag.FindAllString(cleanedHTML, -1) {
		typ := strings.ToLower(firstSubmatch(reAttrType, tag))
		if typ != "submit" {
			continue
		}
		val := strings.ToLower(strings.Join(strings.Fields(firstSubmatch(reAttrValue, tag)), ""))
		if pendingLabels[val] {
			return true
		}
	}
	for _, m := range reButtonTag.FindAllStringSubmatch(cleanedHTML, -1) {
		label := strings.ToLower(strings.Join(strings.Fields(html.UnescapeString(reHTMLTags.ReplaceAllString(m[1], ""))), ""))
		if pendingLabels[label] {
			return true
		}
	}
	return false
}

func extractNexusSignSummary(plain string) string {
	m := reNexusSummary.FindStringSubmatch(plain)
	if len(m) == 0 {
		return ""
	}
	cnt, streak := m[1], m[2]
	if len(m) >= 5 && m[3] != "" {
		unit := strings.TrimRight(m[4], "。，,.!！")
		return fmt.Sprintf("第%s次，连签%s天，+%s%s", cnt, streak, m[3], unit)
	}
	return fmt.Sprintf("第%s次签到，连签%s天", cnt, streak)
}

func parseCHDBitsForm(htmlBody string) (questionID string, choices []string, wantSkipVal string) {
	wantSkipVal = "不会"
	seen := map[string]bool{}
	for _, tag := range reInputTag.FindAllString(htmlBody, -1) {
		name := strings.ToLower(firstSubmatch(reAttrName, tag))
		val := firstSubmatch(reAttrValue, tag)
		switch name {
		case "questionid":
			if val != "" && questionID == "" {
				questionID = val
			}
		case "choice[]":
			if val != "" && !seen[val] {
				seen[val] = true
				choices = append(choices, val)
			}
		case "wantskip":
			if val != "" {
				wantSkipVal = val
			}
		}
	}
	return questionID, choices, wantSkipVal
}

func extractCHDBitsReward(plain string) string {
	cleaned := reCHDBitsRuleNoise.ReplaceAllString(plain, " ")
	if m := reCHDBitsReward.FindStringSubmatch(cleaned); len(m) >= 2 {
		return fmt.Sprintf("获得%s魔力", m[1])
	}
	return ""
}

func signMTeamViaHost(ctx context.Context, host *pluginsdk.HostClient, siteID int64) (bool, string) {
	resp, err := host.SiteFetch(ctx, pluginsdk.SiteFetchRequest{
		SiteID:         siteID,
		Method:         http.MethodPost,
		Target:         pluginsdk.SiteFetchTargetAPI,
		URL:            "/api/member/updateLastBrowse",
		TimeoutSeconds: 25,
	})
	if err != nil {
		return false, err.Error()
	}
	if resp.StatusCode == 200 && strings.Contains(resp.Body, `"0"`) {
		return true, "M-Team API 活跃度更新成功"
	}
	return false, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, trimText(resp.Body, 120))
}

func signMTeam(ctx context.Context, cli *http.Client, apiKey, ua string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.m-team.cc/api/member/updateLastBrowse", nil)
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("User-Agent", ua)
	resp, err := cli.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == 200 && strings.Contains(string(body), `"0"`) {
		return true, "M-Team API 活跃度更新成功"
	}
	return false, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, trimText(string(body), 120))
}

func signSite(ctx context.Context, cli *http.Client, domain, baseURL, ck, ua string) (bool, string) {
	return signSiteWithOptions(ctx, cli, domain, baseURL, ck, ua, defaultOCRHost)
}

func signSiteWithOptions(ctx context.Context, cli *http.Client, domain, baseURL, ck, ua, ocrHost string) (bool, string) {
	sc := &directSiteClient{
		cli:     cli,
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		cookie:  ck,
		ua:      ua,
	}
	return signSiteWithClient(ctx, sc, domain, ocrHost)
}

func signSiteWithClient(ctx context.Context, sc siteClient, domain, ocrHost string) (bool, string) {
	if strings.Contains(domain, "pterclub") {
		return signPterClubWithClient(ctx, sc)
	}
	if strings.Contains(domain, "chdbits") {
		return signCHDBitsWithClient(ctx, sc)
	}
	if strings.Contains(domain, "hdsky") {
		return signHDSkyWithClient(ctx, sc, ocrHost)
	}
	return signGenericNexusPHPWithClient(ctx, sc)
}

func signPterClubWithClient(ctx context.Context, sc siteClient) (bool, string) {
	code, finalURL, txt, err := sc.GetText(ctx, "/attendance-ajax.php")
	if err != nil {
		return false, err.Error()
	}
	if isLoginRequired(finalURL, txt) {
		return false, "Cookie 已失效，重定向至登录页"
	}
	if code != 200 {
		return false, fmt.Sprintf("猫站签到返回 HTTP %d", code)
	}
	var j map[string]any
	if err := json.Unmarshal([]byte(txt), &j); err == nil {
		status := strings.TrimSpace(fmt.Sprint(j["status"]))
		rawMsg := ""
		if v, ok := j["message"]; ok && v != nil {
			rawMsg = fmt.Sprint(v)
		}
		cleanMsg := visiblePlainText(rawMsg)
		if status == "1" {
			if summary := extractNexusSignSummary(cleanMsg); summary != "" {
				return true, summary
			}
			return true, nonEmptyOr(trimText(cleanMsg, 80), "猫站签到成功")
		}
		if status == "0" && reAlreadySigned.MatchString(cleanMsg) {
			return true, "今日已签到"
		}
		return false, nonEmptyOr(trimText(cleanMsg, 80), fmt.Sprintf("猫站签到失败（status=%s）", status))
	}
	plain := visiblePlainText(txt)
	if reAlreadySigned.MatchString(plain) {
		return true, "今日已签到"
	}
	if !reSignFailText.MatchString(plain) && reStrictSignOK.MatchString(plain) {
		return true, "猫站签到成功"
	}
	return false, "猫站签到接口返回数据异常"
}

func signCHDBitsWithClient(ctx context.Context, sc siteClient) (bool, string) {
	code, finalURL, body, err := sc.GetText(ctx, "/bakatest.php")
	if err != nil {
		return false, err.Error()
	}
	if isLoginRequired(finalURL, body) {
		return false, "Cookie 已失效，重定向至登录页"
	}
	if code != 200 {
		return false, fmt.Sprintf("彩虹岛签到页返回 HTTP %d", code)
	}

	plain := visiblePlainText(body)
	if reCHDBitsAlready.MatchString(plain) {
		return true, "今日已签到"
	}

	questionID, choices, wantSkipVal := parseCHDBitsForm(body)
	if questionID == "" || len(choices) == 0 {
		return false, "彩虹岛签到失败：未解析到签到题目表单"
	}

	picked := choices[rand.Intn(len(choices))]
	form := url.Values{}
	form.Set("questionid", questionID)
	form.Add("choice[]", picked)
	form.Set("usercomment", "此刻心情:无")
	form.Set("wantskip", wantSkipVal)

	referer := finalURL
	if referer == "" {
		referer = "/bakatest.php"
	}
	postCode, postFinalURL, postBody, err := sc.PostFormText(ctx, "/bakatest.php", form, referer)
	if err != nil {
		return false, "彩虹岛提交签到失败：" + err.Error()
	}
	if isLoginRequired(postFinalURL, postBody) {
		return false, "Cookie 已失效，提交签到跳转登录页"
	}
	if postCode != 200 {
		return false, fmt.Sprintf("彩虹岛提交签到返回 HTTP %d", postCode)
	}

	postPlain := visiblePlainText(postBody)
	reward := extractCHDBitsReward(postPlain)
	if reCHDBitsAlready.MatchString(postPlain) {
		if reward != "" {
			return true, "签到成功（" + reward + "）"
		}
		return true, "今日已签到"
	}

	// 提交后回读 /bakatest.php 二次确认完成状态，避免说明文案里的魔力值数字造成假阳性
	vCode, vFinalURL, vBody, vErr := sc.GetText(ctx, "/bakatest.php")
	if vErr != nil {
		return false, "彩虹岛签到回读确认失败：" + vErr.Error()
	}
	if isLoginRequired(vFinalURL, vBody) {
		return false, "Cookie 已失效，回读确认跳转登录页"
	}
	if vCode == 200 && reCHDBitsAlready.MatchString(visiblePlainText(vBody)) {
		if reward != "" {
			return true, "签到成功（" + reward + "）"
		}
		return true, "签到成功"
	}
	return false, "彩虹岛签到失败：提交后回读未确认已签到"
}

func signHDSkyWithClient(ctx context.Context, sc siteClient, ocrHost string) (bool, string) {
	code, finalURL, txt, err := sc.GetText(ctx, "/index.php")
	if err != nil {
		return false, err.Error()
	}
	if isLoginRequired(finalURL, txt) {
		return false, "Cookie 已失效，重定向至登录页"
	}
	if code != 200 {
		return false, fmt.Sprintf("天空首页返回 HTTP %d", code)
	}

	plain := visiblePlainText(txt)
	if reHDSkySigned.MatchString(plain) {
		return true, "今日已签到"
	}

	if !sc.SupportsBinary() {
		return false, "天空尚未签到（宿主机代发不支持二进制验证码图，需要本地 Cookie 拉取验证码，或由 hdsky-dice 签到）"
	}

	ocrHost = strings.TrimRight(strings.TrimSpace(ocrHost), "/")
	if ocrHost == "" {
		return false, "天空签到失败：未配置验证码 OCR 服务"
	}

	ocrCli := &http.Client{Timeout: 25 * time.Second}
	if dc, ok := sc.(*directSiteClient); ok && dc.cli != nil {
		ocrCli = dc.cli
	}

	// 最多尝试 2 轮验证码获取与提交
	for attempt := 0; attempt < 2; attempt++ {
		imgHash, err := fetchHDSkyCaptchaHash(ctx, sc)
		if err != nil || imgHash == "" {
			continue
		}
		captchaText, err := recognizeHDSkyCaptcha(ctx, sc, ocrCli, imgHash, ocrHost)
		if err != nil || len(captchaText) != 6 {
			continue
		}
		form := url.Values{
			"action":      {"showup"},
			"imagehash":   {imgHash},
			"imagestring": {captchaText},
		}
		pCode, _, pBody, err := sc.PostFormText(ctx, "/showup.php", form, "/index.php")
		if err != nil || pCode != 200 {
			continue
		}
		var res struct {
			Success bool   `json:"success"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(pBody), &res) == nil {
			if res.Success {
				return true, "签到成功"
			}
			if res.Message == "date_unmatch" {
				return true, "今日已签到"
			}
			if res.Message == "invalid_imagehash" {
				continue
			}
			return false, "天空签到失败：" + trimText(res.Message, 80)
		}
	}
	return false, "天空签到失败：验证码获取或 OCR 识别未通过"
}

func fetchHDSkyCaptchaHash(ctx context.Context, sc siteClient) (string, error) {
	form := url.Values{"action": {"new"}}
	for i := 0; i < 3; i++ {
		code, _, body, err := sc.PostFormText(ctx, "/image_code_ajax.php", form, "/index.php")
		if err == nil && code == 200 {
			var res struct {
				Success bool   `json:"success"`
				Code    string `json:"code"`
			}
			if json.Unmarshal([]byte(body), &res) == nil && res.Success && strings.TrimSpace(res.Code) != "" {
				return strings.TrimSpace(res.Code), nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return "", fmt.Errorf("获取验证码 hash 失败")
}

func recognizeHDSkyCaptcha(ctx context.Context, sc siteClient, ocrCli *http.Client, imgHash, ocrHost string) (string, error) {
	imgPath := fmt.Sprintf("/image.php?action=regimage&imagehash=%s", url.QueryEscape(imgHash))
	ocrURL := ocrHost + "/captcha/base64"
	for i := 0; i < 3; i++ {
		code, imgBytes, err := sc.GetBytes(ctx, imgPath, "/index.php")
		if err != nil || code != 200 || len(imgBytes) == 0 {
			continue
		}

		payload, _ := json.Marshal(map[string]string{
			"base64_img": base64.StdEncoding.EncodeToString(imgBytes),
		})
		oReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ocrURL, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		oReq.Header.Set("Content-Type", "application/json")
		oResp, err := ocrCli.Do(oReq)
		if err != nil {
			continue
		}
		oBody, _ := io.ReadAll(io.LimitReader(oResp.Body, 8192))
		oResp.Body.Close()
		if oResp.StatusCode == 200 {
			var out struct {
				Result string `json:"result"`
			}
			if json.Unmarshal(oBody, &out) == nil {
				resCode := strings.TrimSpace(out.Result)
				if len(resCode) == 6 {
					return resCode, nil
				}
			}
		}
	}
	return "", fmt.Errorf("OCR 识别未返回 6 位验证码")
}

func signGenericNexusPHP(ctx context.Context, cli *http.Client, baseURL, ck, ua string) (bool, string) {
	sc := &directSiteClient{
		cli:     cli,
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		cookie:  ck,
		ua:      ua,
	}
	return signGenericNexusPHPWithClient(ctx, sc)
}

func signGenericNexusPHPWithClient(ctx context.Context, sc siteClient) (bool, string) {
	code, finalURL, txt, err := sc.GetText(ctx, "/attendance.php")
	if err != nil {
		return false, err.Error()
	}
	if isLoginRequired(finalURL, txt) {
		return false, "Cookie 已失效，重定向至登录页"
	}
	if code != 200 {
		return false, fmt.Sprintf("签到页返回 HTTP %d", code)
	}

	cleaned := stripNonVisibleHTML(txt)
	plain := visiblePlainText(txt)

	if reSignFailText.MatchString(plain) || hasPendingSignInButton(cleaned) {
		return false, "签到失败：页面提示未完成签到"
	}
	if summary := extractNexusSignSummary(plain); summary != "" {
		return true, summary
	}
	if reAlreadySigned.MatchString(plain) {
		return true, "今日已签到"
	}
	if m := reStrictSignOK.FindString(plain); m != "" {
		return true, trimText(m, 60)
	}
	return false, "签到页未检测到成功凭据（HTTP 200）"
}

func visitSite(ctx context.Context, cli *http.Client, targetURL, ck, ua string) (bool, string) {
	sc := &directSiteClient{cli: cli, baseURL: targetURL, cookie: ck, ua: ua}
	return visitSiteWithClient(ctx, sc, "")
}

func visitSiteWithClient(ctx context.Context, sc siteClient, path string) (bool, string) {
	code, finalURL, txt, err := sc.GetText(ctx, path)
	if err != nil {
		return false, err.Error()
	}
	if isLoginRequired(finalURL, txt) {
		return false, "Cookie 已失效（页面要求登录）"
	}
	if code == 200 {
		return true, "模拟登录访问成功（HTTP 200）"
	}
	return false, fmt.Sprintf("模拟登录返回 HTTP %d", code)
}

func httpGetText(ctx context.Context, cli *http.Client, target, ck, ua string) (int, string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, "", "", err
	}
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	resp, err := cli.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	finalURL := target
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, finalURL, string(raw), err
}

func httpPostFormText(ctx context.Context, cli *http.Client, target string, form url.Values, ck, ua, referer string) (int, string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	finalURL := target
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, finalURL, string(raw), err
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

func toLowerSet(items []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range items {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			m[k] = true
		}
	}
	return m
}

func trimText(s string, maxLen int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > maxLen {
		return string(r[:maxLen]) + "..."
	}
	return string(r)
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "AutoSignIn 退出异常: %v\n", err)
		os.Exit(1)
	}
}
