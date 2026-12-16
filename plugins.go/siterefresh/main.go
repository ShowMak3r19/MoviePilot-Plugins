package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/cookiecloud"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 150
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	Notify              bool   `json:"notify"`
	Cron                string `json:"cron"`
	FlareSolverrURL     string `json:"flaresolverr_url"`
	CookieCloudURL      string `json:"cookiecloud_url"`
	CookieCloudUUID     string `json:"cookiecloud_uuid"`
	CookieCloudPassword string `json:"cookiecloud_password"`
	SiteConf            string `json:"siteconf"` // 每行：站点URL|用户名|密码(|可选2FA)
}

type HistoryItem struct {
	Time   string `json:"time"`
	Site   string `json:"site"`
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
			Enabled:         false,
			Notify:          false,
			Cron:            "30 2 * * *",
			FlareSolverrURL: "http://192.168.0.106:8191",
			CookieCloudURL:  "http://127.0.0.1:13000/cookiecloud",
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
		ID:               "SiteRefresh",
		StorageNamespace: "SiteRefresh",
		Name:             "站点自动更新",
		Version:          "1.0.3",
		Binary:           "siterefresh",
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
	if fs := strings.TrimSpace(webui.AsString(m, "flaresolverr_url", "")); fs != "" {
		p.cfg.FlareSolverrURL = fs
	}
	if u := strings.TrimSpace(webui.AsString(m, "cookiecloud_url", "")); u != "" {
		p.cfg.CookieCloudURL = u
	}
	p.cfg.CookieCloudUUID = strings.TrimSpace(webui.AsString(m, "cookiecloud_uuid", p.cfg.CookieCloudUUID))
	p.cfg.CookieCloudPassword = strings.TrimSpace(webui.AsString(m, "cookiecloud_password", p.cfg.CookieCloudPassword))
	p.cfg.SiteConf = strings.TrimSpace(webui.AsString(m, "siteconf", p.cfg.SiteConf))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":              p.cfg.Enabled,
		"notify":               p.cfg.Notify,
		"cron":                 p.cfg.Cron,
		"flaresolverr_url":     p.cfg.FlareSolverrURL,
		"cookiecloud_url":      p.cfg.CookieCloudURL,
		"cookiecloud_uuid":     p.cfg.CookieCloudUUID,
		"cookiecloud_password": p.cfg.CookieCloudPassword,
		"siteconf":             p.cfg.SiteConf,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "SiteRefreshJob", Name: "站点 Cookie 巡检与自动刷新", Expr: p.cfg.Cron, Action: "/run"},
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
	_, err := p.runRefresh(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runRefresh(ctx)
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
		msg, err := p.runRefresh(r.Context())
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
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "SiteRefresh",
		Title:    "站点自动更新",
		Subtitle: "定时检测 Cookie 有效性，失效时自动尝试登录（支持 FlareSolverr 过盾）并加密写回本地 CookieCloud",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史刷新记录", Value: len(hist)},
			{Label: "FlareSolverr", Value: nonEmptyOr(cfg.FlareSolverrURL, "未配置")},
			{Label: "最近巡检", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "刷新结果发送通知", Type: "boolean", Default: false},
			{Key: "cron", Label: "巡检周期 Cron", Type: "text", Default: "30 2 * * *"},
			{Key: "flaresolverr_url", Label: "FlareSolverr 地址", Type: "text", Default: "http://192.168.0.106:8191"},
			{Key: "cookiecloud_url", Label: "本地 CookieCloud 地址", Type: "text", Default: "http://127.0.0.1:13000/cookiecloud"},
			{Key: "cookiecloud_uuid", Label: "CookieCloud Key", Type: "text"},
			{Key: "cookiecloud_password", Label: "CookieCloud 密码", Type: "password"},
			{Key: "siteconf", Label: "站点账密配置（每行：站点URL|用户名|密码）", Type: "textarea", Full: true},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "site", Label: "站点"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "说明"},
		},
		History: rows,
	}
}

func (p *Plugin) runRefresh(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	lines := webui.SplitLines(cfg.SiteConf)
	if len(lines) == 0 {
		return "未配置站点账密，跳过刷新", nil
	}
	cc := cookiecloud.NewClient(cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
	ccPayload, _ := cc.Fetch(ctx)

	cli := &http.Client{Timeout: 25 * time.Second}
	ua := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	validCnt, refreshedCnt, failedCnt := 0, 0, 0
	var detailRows [][]string

	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) < 3 {
			continue
		}
		rawURL := strings.TrimSpace(parts[0])
		rawURL = strings.Replace(rawURL, "https://https://", "https://", 1)
		user := strings.TrimSpace(parts[1])
		pass := strings.TrimSpace(parts[2])
		u, err := url.Parse(rawURL)
		if err != nil || u.Hostname() == "" {
			continue
		}
		domain := strings.ToLower(u.Hostname())
		baseURL := fmt.Sprintf("%s://%s", u.Scheme, u.Host)

		// 1. Check current cookie validity first
		if ccPayload != nil {
			if curCK := cookiecloud.ExtractDomainCookieString(ccPayload, domain); curCK != "" {
				if isCookieAlive(ctx, cli, baseURL+"/index.php", curCK, ua) {
					validCnt++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: domain, Status: "有效", Detail: "现有 Cookie 仍有效，无需重登"})
					continue
				}
			}
		}

		// 2. Attempt NexusPHP form login (optionally via FlareSolverr if configured)
		newCK, ferr := attemptSiteLogin(ctx, cfg.FlareSolverrURL, baseURL, user, pass, ua)
		if ferr != nil || newCK == "" {
			failedCnt++
			detail := "登录失败（可能需要图形验证码或 2FA，请用浏览器 CookieCloud 同步）"
			if ferr != nil {
				detail = ferr.Error()
			}
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: domain, Status: "刷新失败", Detail: detail})
			detailRows = append(detailRows, []string{webui.MDLink(domain, baseURL, 24), "❌ 刷新失败", webui.MDCell(detail, 34)})
			continue
		}

		if cfg.CookieCloudUUID != "" && cfg.CookieCloudPassword != "" {
			entries := cookiecloud.ParseCookieHeader(domain, newCK)
			if uerr := cc.UpdateDomainCookies(ctx, domain, entries); uerr != nil {
				failedCnt++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: domain, Status: "回写失败", Detail: uerr.Error()})
				detailRows = append(detailRows, []string{webui.MDLink(domain, baseURL, 24), "❌ 回写失败", webui.MDCell(uerr.Error(), 34)})
				continue
			}
		}
		refreshedCnt++
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: domain, Status: "已刷新", Detail: "已登录并加密更新本地 CookieCloud"})
		detailRows = append(detailRows, []string{webui.MDLink(domain, baseURL, 24), "🔄 已刷新", "已登录并同步至 CookieCloud"})
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("站点 Cookie 巡检完成：有效 %d，已刷新 %d，失败 %d", validCnt, refreshedCnt, failedCnt)
	if cfg.Notify && host != nil && len(detailRows) > 0 {
		title := "🍪 站点 Cookie 自动刷新完成"
		if failedCnt > 0 {
			title = "⚠️ 站点 Cookie 巡检存在异常"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"✅ 仍有效", "🔄 已刷新", "❌ 失败"},
			[][]string{{
				fmt.Sprintf("%d 站", validCnt),
				fmt.Sprintf("**%d 站**", refreshedCnt),
				fmt.Sprintf("**%d 站**", failedCnt),
			}},
		))
		sb.WriteString("\n")
		sb.WriteString(webui.MDTable([]string{"站点域名", "状态", "详情"}, detailRows))
		sb.WriteString(fmt.Sprintf("\n⏰ %s", nowStr))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: title,
			Text:  sb.String(),
		})
	}
	return msg, nil
}

func isCookieAlive(ctx context.Context, cli *http.Client, target, ck, ua string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", ua)
	resp, err := cli.Do(req)
	if err != nil {
		return false
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	resp.Body.Close()
	low := strings.ToLower(string(raw))
	return resp.StatusCode == 200 && !strings.Contains(low, "takelogin.php") && !strings.Contains(low, `name="password"`)
}

func attemptSiteLogin(ctx context.Context, flareURL, baseURL, user, pass, ua string) (string, error) {
	// Direct NexusPHP takelogin.php POST first
	jar, _ := cookiejar.New(nil)
	cli := &http.Client{Jar: jar, Timeout: 25 * time.Second}
	form := url.Values{
		"username": {user},
		"password": {pass},
		"logout":   {"no"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/takelogin.php", strings.NewReader(form.Encode()))
	if err == nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Referer", baseURL+"/login.php")
		if resp, derr := cli.Do(req); derr == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
			resp.Body.Close()
			if u, perr := url.Parse(baseURL); perr == nil {
				cks := jar.Cookies(u)
				if len(cks) > 0 && !strings.Contains(strings.ToLower(string(raw)), "takelogin.php") {
					var parts []string
					for _, c := range cks {
						parts = append(parts, c.Name+"="+c.Value)
					}
					return strings.Join(parts, "; "), nil
				}
			}
		}
	}

	// Fallback: FlareSolverr request.post
	if strings.TrimSpace(flareURL) != "" {
		fsEndpoint := strings.TrimRight(strings.TrimSpace(flareURL), "/") + "/v1"
		payload, _ := json.Marshal(map[string]any{
			"cmd":        "request.post",
			"url":        baseURL + "/takelogin.php",
			"postData":   form.Encode(),
			"maxTimeout": 30000,
		})
		fReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, fsEndpoint, bytes.NewReader(payload))
		fReq.Header.Set("Content-Type", "application/json")
		fCli := &http.Client{Timeout: 35 * time.Second}
		fResp, ferr := fCli.Do(fReq)
		if ferr != nil {
			return "", fmt.Errorf("FlareSolverr 请求失败: %w", ferr)
		}
		raw, _ := io.ReadAll(io.LimitReader(fResp.Body, 4<<20))
		fResp.Body.Close()
		var res struct {
			Status   string `json:"status"`
			Solution struct {
				Response string `json:"response"`
				Cookies  []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"cookies"`
			} `json:"solution"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Status == "ok" && len(res.Solution.Cookies) > 0 {
			if !strings.Contains(strings.ToLower(res.Solution.Response), "takelogin.php") {
				var parts []string
				for _, c := range res.Solution.Cookies {
					parts = append(parts, c.Name+"="+c.Value)
				}
				return strings.Join(parts, "; "), nil
			}
		}
	}
	return "", fmt.Errorf("自动登录未通过（站点可能开启了验证码/CF人机校验）")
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
		fmt.Fprintf(os.Stderr, "SiteRefresh 退出异常: %v\n", err)
		os.Exit(1)
	}
}
