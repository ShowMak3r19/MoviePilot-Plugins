package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/cookiecloud"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 200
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
			Cron:           "30 8 * * *",
			CookieCloudURL: "http://127.0.0.1:13000/cookiecloud",
			UserAgent:      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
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
		Version:          "1.0.4",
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
		Subtitle: "自动从本地 CookieCloud 拉取最新 Cookie 执行多站点签到与登录保活",
		Version:  "1.0.4",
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

	// Build target site list from host sites + configured domains
	type targetSite struct {
		Name   string
		Domain string
		URL    string
		DoSign bool
		DoLog  bool
	}
	signSet := toLowerSet(webui.SplitCSV(cfg.SignDomains))
	loginSet := toLowerSet(webui.SplitCSV(cfg.LoginDomains))
	targets := map[string]*targetSite{}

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
						Name:   nonEmptyOr(s.Name, dom),
						Domain: dom,
						URL:    "https://" + dom,
						DoSign: doS,
						DoLog:  doL,
					}
				}
			}
		}
	}
	for dom := range signSet {
		if _, ok := targets[dom]; !ok {
			targets[dom] = &targetSite{Name: dom, Domain: dom, URL: "https://" + dom, DoSign: true, DoLog: loginSet[dom]}
		}
	}
	for dom := range loginSet {
		if t, ok := targets[dom]; ok {
			t.DoLog = true
		} else {
			targets[dom] = &targetSite{Name: dom, Domain: dom, URL: "https://" + dom, DoLog: true}
		}
	}

	cli := &http.Client{Timeout: 25 * time.Second}
	okCnt, failCnt := 0, 0
	var detailRows [][]string

	for _, t := range targets {
		ck := customMap[t.Domain]
		if ck == "" && ccPayload != nil {
			ck = cookiecloud.ExtractDomainCookieString(ccPayload, t.Domain)
		}
		var ok bool
		var detail string
		mode := "签到"
		if strings.Contains(t.Domain, "m-team") && cfg.MTeamAPIKey != "" {
			mode = "M-Team保活"
			ok, detail = signMTeam(ctx, cli, cfg.MTeamAPIKey, cfg.UserAgent)
		} else if ck == "" {
			ok = false
			detail = "未找到该站点 Cookie（请检查 CookieCloud 同步或手工配置）"
		} else if t.DoSign {
			ok, detail = signSite(ctx, cli, t.Domain, t.URL, ck, cfg.UserAgent)
			if !ok && t.DoLog {
				// Fallback to simulated login visit
				ok2, detail2 := visitSite(ctx, cli, t.URL, ck, cfg.UserAgent)
				if ok2 {
					ok = true
					mode = "模拟登录"
					detail = detail2 + "（签到回退）"
				}
			}
		} else {
			mode = "模拟登录"
			ok, detail = visitSite(ctx, cli, t.URL, ck, cfg.UserAgent)
		}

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

var (
	reSignedOK    = regexp.MustCompile(`(?i)(签到成功|已签到|已经签到|重复签到|连续签到|获得.*魔力|获得.*蝌蚪|获得.*猫粮|成功签到|attendance.*already|already.*check)`)
	reScriptBlock = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script>`)
	reStyleBlock  = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style>`)
	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reLoginForm   = regexp.MustCompile(`(?i)(action=["'][^"']*(?:take)?login\.php|<input[^>]+type=["']password["']|<input[^>]+name=["']password["'])`)
	reLoggedIn    = regexp.MustCompile(`(?i)(logout\.php|userdetails\.php\?id=|usercp\.php)`)
	reNeedLogText = regexp.MustCompile(`(?i)(需要登录|未登录|请先登录|您尚未登录|not logged in|please log\s*in)`)
	reHTMLTags    = regexp.MustCompile(`<[^>]+>`)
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
	s = reHTMLComment.ReplaceAllString(s, " ")
	return s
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
	// PterClub uses /attendance-ajax.php
	if strings.Contains(domain, "pterclub") {
		code, finalURL, txt, err := httpGetText(ctx, cli, baseURL+"/attendance-ajax.php", ck, ua)
		if err != nil {
			return false, err.Error()
		}
		if isLoginRequired(finalURL, txt) {
			return false, "Cookie 已失效，重定向至登录页"
		}
		var j map[string]any
		if json.Unmarshal([]byte(txt), &j) == nil {
			msg := strings.TrimSpace(fmt.Sprintf("%v %v", j["status"], j["message"]))
			if fmt.Sprint(j["status"]) == "1" || strings.Contains(msg, "已") || strings.Contains(msg, "签到") {
				return true, trimText(msg, 120)
			}
			return false, trimText(msg, 120)
		}
		if code == 200 && reSignedOK.MatchString(txt) {
			return true, "猫站签到成功"
		}
		return false, fmt.Sprintf("HTTP %d", code)
	}

	// CHDBits uses /bakatest.php or /attendance.php
	if strings.Contains(domain, "chdbits") {
		code, finalURL, txt, err := httpGetText(ctx, cli, baseURL+"/attendance.php", ck, ua)
		if err == nil && code == 200 && !isLoginRequired(finalURL, txt) && reSignedOK.MatchString(txt) {
			return true, "彩虹岛签到成功"
		}
		return visitSite(ctx, cli, baseURL+"/index.php", ck, ua)
	}

	// HDSky uses /showup.php (needs captcha if not already signed; verify index first)
	if strings.Contains(domain, "hdsky") {
		code, finalURL, txt, err := httpGetText(ctx, cli, baseURL+"/index.php", ck, ua)
		if err != nil {
			return false, err.Error()
		}
		if code == 200 && !isLoginRequired(finalURL, txt) {
			if strings.Contains(txt, "已签到") {
				return true, "天空今日已签到"
			}
			// Try posting showup action
			form := url.Values{"action": {"showup"}}
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/showup.php", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Cookie", ck)
			req.Header.Set("User-Agent", ua)
			if resp, serr := cli.Do(req); serr == nil {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
				resp.Body.Close()
				if strings.Contains(string(raw), `"success":true`) || reSignedOK.MatchString(string(raw)) {
					return true, "天空签到成功"
				}
			}
			return true, "天空模拟登录保活成功（若需验证码签到请手动或配 OCR）"
		}
		return false, "天空 Cookie 已失效或需登录"
	}

	// Generic NexusPHP (/attendance.php) — works for hhanclub, qingwapt, audiences, etc.
	code, finalURL, txt, err := httpGetText(ctx, cli, baseURL+"/attendance.php", ck, ua)
	if err != nil {
		return false, err.Error()
	}
	if isLoginRequired(finalURL, txt) {
		return false, "Cookie 已失效，重定向至登录页"
	}
	if code == 200 && reSignedOK.MatchString(txt) {
		plain := strings.Join(strings.Fields(reHTMLTags.ReplaceAllString(stripNonVisibleHTML(txt), " ")), " ")
		if m := reSignedOK.FindString(plain); m != "" {
			return true, "签到成功：" + trimText(m, 80)
		}
		return true, "签到成功"
	}
	if code == 200 {
		return true, "已访问签到页（HTTP 200）"
	}
	return false, fmt.Sprintf("HTTP %d", code)
}

func visitSite(ctx context.Context, cli *http.Client, targetURL, ck, ua string) (bool, string) {
	code, finalURL, txt, err := httpGetText(ctx, cli, targetURL, ck, ua)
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
