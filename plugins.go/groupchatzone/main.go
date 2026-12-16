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
	maxHistory   = 150
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	Notify              bool   `json:"notify"`
	Cron                string `json:"cron"`
	CookieCloudURL      string `json:"cookiecloud_url"`
	CookieCloudUUID     string `json:"cookiecloud_uuid"`
	CookieCloudPassword string `json:"cookiecloud_password"`
	SitesMessages       string `json:"sites_messages"` // 每行: 站点URL或域名|消息内容，如 https://www.qingwapt.com|蛙总，求上传
	QingwaDailyBonus    bool   `json:"qingwa_daily_bonus"`
	IntervalSec         int    `json:"interval_cnt"`
	CustomCookies       string `json:"custom_cookies"`
}

type HistoryItem struct {
	Time     string `json:"time"`
	Site     string `json:"site"`
	Message  string `json:"message"`
	Feedback string `json:"feedback"`
	Status   string `json:"status"`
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
			Enabled:          false,
			Notify:           true,
			Cron:             "0 3 * * *",
			CookieCloudURL:   "http://127.0.0.1:13000/cookiecloud",
			SitesMessages:    "https://www.qingwapt.com|蛙总，求上传",
			QingwaDailyBonus: true,
			IntervalSec:      2,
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
		ID:               "GroupChatZone",
		StorageNamespace: "GroupChatZone",
		Name:             "群聊区",
		Version:          "1.0.3",
		Binary:           "groupchatzone",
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
	if sm := strings.TrimSpace(webui.AsString(m, "sites_messages", "")); sm != "" {
		p.cfg.SitesMessages = sm
	}
	p.cfg.QingwaDailyBonus = webui.AsBool(m, "qingwa_daily_bonus", p.cfg.QingwaDailyBonus)
	p.cfg.IntervalSec = webui.AsInt(m, "interval_cnt", p.cfg.IntervalSec)
	if p.cfg.IntervalSec < 1 {
		p.cfg.IntervalSec = 2
	}
	p.cfg.CustomCookies = strings.TrimSpace(webui.AsString(m, "custom_cookies", p.cfg.CustomCookies))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":              p.cfg.Enabled,
		"notify":               p.cfg.Notify,
		"cron":                 p.cfg.Cron,
		"cookiecloud_url":      p.cfg.CookieCloudURL,
		"cookiecloud_uuid":     p.cfg.CookieCloudUUID,
		"cookiecloud_password": p.cfg.CookieCloudPassword,
		"sites_messages":       p.cfg.SitesMessages,
		"qingwa_daily_bonus":   p.cfg.QingwaDailyBonus,
		"interval_cnt":         p.cfg.IntervalSec,
		"custom_cookies":       p.cfg.CustomCookies,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "GroupChatZoneJob", Name: "群聊区定时喊话与每日福利", Expr: p.cfg.Cron, Action: "/run"},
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
	_, err := p.runShout(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runShout(ctx)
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
		msg, err := p.runShout(r.Context())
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
			"time":     h.Time,
			"site":     h.Site,
			"message":  h.Message,
			"status":   h.Status,
			"feedback": h.Feedback,
		})
	}
	return webui.PanelState{
		PluginID: "GroupChatZone",
		Title:    "群聊区",
		Subtitle: "定时站点群聊喊话（如青蛙求上传）并自动领取青蛙每日福利（1000蝌蚪）",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史记录", Value: len(hist)},
			{Label: "青蛙每日福利", Value: cfg.QingwaDailyBonus},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送执行通知", Type: "boolean", Default: true},
			{Key: "qingwa_daily_bonus", Label: "自动购买青蛙每日福利（1000蝌蚪）", Type: "boolean", Default: true},
			{Key: "cron", Label: "执行周期 Cron", Type: "text", Default: "0 3 * * *"},
			{Key: "cookiecloud_url", Label: "CookieCloud 地址", Type: "text", Default: "http://127.0.0.1:13000/cookiecloud"},
			{Key: "cookiecloud_uuid", Label: "CookieCloud Key", Type: "text"},
			{Key: "cookiecloud_password", Label: "CookieCloud 密码", Type: "password"},
			{Key: "sites_messages", Label: "喊话规则（每行：站点名或URL|喊话内容）", Type: "textarea", Full: true, Hint: "支持简写如：青蛙|蛙总，求上传 或完整 URL：https://www.qingwapt.com|蛙总，求上传"},
			{Key: "custom_cookies", Label: "手工覆盖 Cookie（每行：域名|Cookie）", Type: "textarea", Full: true},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "site", Label: "站点"},
			{Key: "message", Label: "消息"},
			{Key: "status", Label: "状态"},
			{Key: "feedback", Label: "反馈"},
		},
		History: rows,
	}
}

var (
	reFirstLi  = regexp.MustCompile(`(?is)<ul[^>]*>\s*<li[^>]*>(.*?)</li>`)
	reHTMLTags = regexp.MustCompile(`<[^>]+>`)
)

func resolveSiteURL(raw string) (name, siteURL string) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "青蛙") {
		return "青蛙", "https://www.qingwapt.com"
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err == nil {
			return u.Hostname(), strings.TrimRight(s, "/")
		}
	}
	return s, "https://" + strings.TrimRight(s, "/")
}

func (p *Plugin) runShout(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	var ccPayload *cookiecloud.Payload
	if cfg.CookieCloudUUID != "" && cfg.CookieCloudPassword != "" {
		cc := cookiecloud.NewClient(cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
		if pl, err := cc.Fetch(ctx); err == nil {
			ccPayload = pl
		}
	}
	customMap := map[string]string{}
	for _, line := range webui.SplitLines(cfg.CustomCookies) {
		if d, ck, ok := strings.Cut(line, "|"); ok {
			customMap[strings.ToLower(strings.TrimSpace(d))] = strings.TrimSpace(ck)
		}
	}

	cli := &http.Client{Timeout: 20 * time.Second}
	ua := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	var detailRows [][]string
	okCnt, failCnt := 0, 0

	for _, line := range webui.SplitLines(cfg.SitesMessages) {
		sitePart, msgPart, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		siteName, siteURL := resolveSiteURL(sitePart)
		msg := strings.TrimSpace(msgPart)
		if msg == "" {
			continue
		}
		ck := findCookie(siteURL, customMap, ccPayload)
		if ck == "" {
			rec := HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Message: msg, Status: "失败", Feedback: "未获取到 Cookie"}
			p.record(ctx, rec)
			failCnt++
			detailRows = append(detailRows, []string{
				webui.MDLink(siteName, siteURL, 14),
				webui.MDCell(msg, 18),
				"❌ 失败",
				"未获取到 Cookie",
			})
			continue
		}

		// NexusPHP / Qingwa shoutbox GET/POST
		q := url.Values{
			"shbox_text": {msg},
			"shout":      {"发送"},
			"sent":       {"yes"},
			"type":       {"shoutbox"},
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, siteURL+"/shoutbox.php?"+q.Encode(), nil)
		req.Header.Set("Cookie", ck)
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Referer", siteURL+"/index.php")
		resp, err := cli.Do(req)
		if err != nil {
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Message: msg, Status: "失败", Feedback: err.Error()})
			failCnt++
			detailRows = append(detailRows, []string{
				webui.MDLink(siteName, siteURL, 14),
				webui.MDCell(msg, 18),
				"❌ 失败",
				webui.MDCell(err.Error(), 34),
			})
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		resp.Body.Close()
		txt := string(raw)
		fb := "喊话已发送"
		if m := reFirstLi.FindStringSubmatch(txt); len(m) == 2 {
			cleanFb := strings.TrimSpace(reHTMLTags.ReplaceAllString(m[1], ""))
			if cleanFb != "" {
				if cleanFb == "发了！" {
					cleanFb = "发了！（一般为10G上传）"
				}
				fb = cleanFb
			}
		}
		status := "成功"
		if resp.StatusCode >= 400 || strings.Contains(strings.ToLower(txt), "login.php") {
			status = "失败"
			fb = fmt.Sprintf("HTTP %d（Cookie 可能失效）", resp.StatusCode)
		}
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Message: msg, Status: status, Feedback: fb})
		stBadge := "✅ 成功"
		if status == "失败" {
			failCnt++
			stBadge = "❌ 失败"
		} else {
			okCnt++
		}
		detailRows = append(detailRows, []string{
			webui.MDLink(siteName, siteURL, 14),
			webui.MDCell(msg, 18),
			stBadge,
			webui.MDCell(fb, 34),
		})
		time.Sleep(time.Duration(cfg.IntervalSec) * time.Second)
	}

	// Qingwa daily bonus (item_id=28, amount=1 -> /api/bonus-shop/exchange)
	if cfg.QingwaDailyBonus {
		qwURL := "https://www.qingwapt.com"
		if ck := findCookie(qwURL, customMap, ccPayload); ck != "" {
			form := url.Values{"id": {"28"}, "amount": {"1"}}
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, qwURL+"/api/bonus-shop/exchange", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Cookie", ck)
			req.Header.Set("User-Agent", ua)
			req.Header.Set("Referer", qwURL+"/mybonus.php")
			if resp, err := cli.Do(req); err == nil {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
				resp.Body.Close()
				fb := strings.TrimSpace(string(raw))
				if len(fb) > 120 {
					fb = fb[:120]
				}
				st := "成功"
				if resp.StatusCode >= 400 {
					st = "失败"
				}
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "青蛙", Message: "购买每日福利(1000蝌蚪)", Status: st, Feedback: fb})
				stBadge := "✅ 成功"
				if st == "失败" {
					failCnt++
					stBadge = "❌ 失败"
				} else {
					okCnt++
				}
				detailRows = append(detailRows, []string{
					webui.MDLink("青蛙", qwURL, 14),
					"购买每日福利(1000蝌蚪)",
					stBadge,
					webui.MDCell(fb, 34),
				})
			}
		}
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("群聊区任务完成：成功 %d 项，失败 %d 项", okCnt, failCnt)
	if cfg.Notify && host != nil && len(detailRows) > 0 {
		title := "💬 群聊区与每日福利完成"
		if failCnt > 0 {
			title = "⚠️ 群聊区与每日福利完成（存在失败）"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"✅ 成功", "❌ 失败", "📋 任务总数"},
			[][]string{{
				fmt.Sprintf("**%d 项**", okCnt),
				fmt.Sprintf("**%d 项**", failCnt),
				fmt.Sprintf("%d 项", okCnt+failCnt),
			}},
		))
		sb.WriteString("\n")
		sb.WriteString(webui.MDTable(
			[]string{"站点", "执行内容", "状态", "站点反馈"},
			detailRows,
		))
		sb.WriteString(fmt.Sprintf("\n⏰ %s", nowStr))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: title,
			Text:  sb.String(),
		})
	}
	return msg, nil
}

func findCookie(siteURL string, custom map[string]string, pl *cookiecloud.Payload) string {
	u, err := url.Parse(siteURL)
	host := siteURL
	if err == nil && u.Hostname() != "" {
		host = strings.ToLower(u.Hostname())
	}
	for k, v := range custom {
		if strings.Contains(host, k) || strings.Contains(k, host) {
			return v
		}
	}
	if pl != nil {
		return cookiecloud.ExtractDomainCookieString(pl, host)
	}
	return ""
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
		fmt.Fprintf(os.Stderr, "GroupChatZone 退出异常: %v\n", err)
		os.Exit(1)
	}
}
