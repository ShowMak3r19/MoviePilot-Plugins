package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/downloader"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 350
)

type Config struct {
	Enabled            bool   `json:"enabled"`
	Notify             bool   `json:"notify"`
	Cron               string `json:"cron"`
	FromType           string `json:"from_type"` // qbittorrent | transmission
	FromHost           string `json:"from_host"`
	FromUser           string `json:"from_user"`
	FromPass           string `json:"from_pass"`
	ToType             string `json:"to_type"` // transmission | qbittorrent
	ToHost             string `json:"to_host"`
	ToUser             string `json:"to_user"`
	ToPass             string `json:"to_pass"`
	FromTorrentPath    string `json:"fromtorrentpath"`
	FromPath           string `json:"frompath"`
	ToPath             string `json:"topath"`
	IncludeLabels      string `json:"includelabels"`
	NoLabels           string `json:"nolabels"`
	TransferEmptyLabel bool   `json:"transferemptylabel"`
	AddTorrentTags     string `json:"add_torrent_tags"`
	AutoStart          bool   `json:"autostart"`
	SkipVerify         bool   `json:"skipverify"`
	DeleteSource       bool   `json:"deletesource"`
	DeleteDuplicate    bool   `json:"deleteduplicate"`
	NoPaths            string `json:"nopaths"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Name   string `json:"name"`
	Hash   string `json:"hash"`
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
			Enabled:            false,
			Notify:             true,
			Cron:               "0 2 * * *",
			FromType:           "qbittorrent",
			ToType:             "transmission",
			FromTorrentPath:    "/BT_backup",
			IncludeLabels:      "保种",
			NoLabels:           "MOVIEPILOT",
			TransferEmptyLabel: true,
			AddTorrentTags:     "转移做种",
			AutoStart:          true,
			SkipVerify:         false,
			DeleteSource:       true,
			DeleteDuplicate:    true,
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
		ID:               "TorrentTransfer",
		StorageNamespace: "TorrentTransfer",
		Name:             "自动转移做种",
		Version:          "1.0.3",
		Binary:           "torrenttransfer",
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
	if v := strings.TrimSpace(webui.AsString(m, "from_type", "")); v != "" {
		p.cfg.FromType = v
	}
	p.cfg.FromHost = strings.TrimSpace(webui.AsString(m, "from_host", p.cfg.FromHost))
	p.cfg.FromUser = strings.TrimSpace(webui.AsString(m, "from_user", p.cfg.FromUser))
	p.cfg.FromPass = strings.TrimSpace(webui.AsString(m, "from_pass", p.cfg.FromPass))
	if v := strings.TrimSpace(webui.AsString(m, "to_type", "")); v != "" {
		p.cfg.ToType = v
	}
	p.cfg.ToHost = strings.TrimSpace(webui.AsString(m, "to_host", p.cfg.ToHost))
	p.cfg.ToUser = strings.TrimSpace(webui.AsString(m, "to_user", p.cfg.ToUser))
	p.cfg.ToPass = strings.TrimSpace(webui.AsString(m, "to_pass", p.cfg.ToPass))
	if v := strings.TrimSpace(webui.AsString(m, "fromtorrentpath", "")); v != "" {
		p.cfg.FromTorrentPath = v
	}
	p.cfg.FromPath = strings.TrimSpace(webui.AsString(m, "frompath", p.cfg.FromPath))
	p.cfg.ToPath = strings.TrimSpace(webui.AsString(m, "topath", p.cfg.ToPath))
	p.cfg.IncludeLabels = strings.TrimSpace(webui.AsString(m, "includelabels", p.cfg.IncludeLabels))
	p.cfg.NoLabels = strings.TrimSpace(webui.AsString(m, "nolabels", p.cfg.NoLabels))
	p.cfg.TransferEmptyLabel = webui.AsBool(m, "transferemptylabel", p.cfg.TransferEmptyLabel)
	p.cfg.AddTorrentTags = strings.TrimSpace(webui.AsString(m, "add_torrent_tags", p.cfg.AddTorrentTags))
	p.cfg.AutoStart = webui.AsBool(m, "autostart", p.cfg.AutoStart)
	p.cfg.SkipVerify = webui.AsBool(m, "skipverify", p.cfg.SkipVerify)
	p.cfg.DeleteSource = webui.AsBool(m, "deletesource", p.cfg.DeleteSource)
	p.cfg.DeleteDuplicate = webui.AsBool(m, "deleteduplicate", p.cfg.DeleteDuplicate)
	p.cfg.NoPaths = strings.TrimSpace(webui.AsString(m, "nopaths", p.cfg.NoPaths))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":            p.cfg.Enabled,
		"notify":             p.cfg.Notify,
		"cron":               p.cfg.Cron,
		"from_type":          p.cfg.FromType,
		"from_host":          p.cfg.FromHost,
		"from_user":          p.cfg.FromUser,
		"from_pass":          p.cfg.FromPass,
		"to_type":            p.cfg.ToType,
		"to_host":            p.cfg.ToHost,
		"to_user":            p.cfg.ToUser,
		"to_pass":            p.cfg.ToPass,
		"fromtorrentpath":    p.cfg.FromTorrentPath,
		"frompath":           p.cfg.FromPath,
		"topath":             p.cfg.ToPath,
		"includelabels":      p.cfg.IncludeLabels,
		"nolabels":           p.cfg.NoLabels,
		"transferemptylabel": p.cfg.TransferEmptyLabel,
		"add_torrent_tags":   p.cfg.AddTorrentTags,
		"autostart":          p.cfg.AutoStart,
		"skipverify":         p.cfg.SkipVerify,
		"deletesource":       p.cfg.DeleteSource,
		"deleteduplicate":    p.cfg.DeleteDuplicate,
		"nopaths":            p.cfg.NoPaths,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "TorrentTransferJob", Name: "定时转移做种任务", Expr: p.cfg.Cron, Action: "/run"},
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
	_, err := p.runTransfer(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runTransfer(ctx)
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
		msg, err := p.runTransfer(r.Context())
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
			"name":   h.Name,
			"hash":   h.Hash,
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "TorrentTransfer",
		Title:    "自动转移做种",
		Subtitle: "从源下载器（如 QB）筛选保种任务，经 /BT_backup 自动转移至目标下载器（如 TR）继续做种",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史转移数", Value: len(hist)},
			{Label: "种子备份目录", Value: cfg.FromTorrentPath},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送转移通知", Type: "boolean", Default: true},
			{Key: "transferemptylabel", Label: "同时转移无标签种子", Type: "boolean", Default: true},
			{Key: "autostart", Label: "转移后自动开始做种", Type: "boolean", Default: true},
			{Key: "skipverify", Label: "跳过校验", Type: "boolean", Default: false},
			{Key: "deletesource", Label: "转移成功后删除源种子（仅删任务不删文件）", Type: "boolean", Default: true},
			{Key: "deleteduplicate", Label: "目标已存在时也删除源种子", Type: "boolean", Default: true},
			{Key: "cron", Label: "执行周期 Cron", Type: "text", Default: "0 2 * * *"},
			{Key: "fromtorrentpath", Label: "源种子目录 (.torrent)", Type: "text", Default: "/BT_backup"},
			{Key: "includelabels", Label: "包含标签（逗号分隔）", Type: "text", Default: "保种"},
			{Key: "nolabels", Label: "排除标签（逗号分隔）", Type: "text", Default: "MOVIEPILOT"},
			{Key: "add_torrent_tags", Label: "目标添加标签", Type: "text", Default: "转移做种"},
			{Key: "from_type", Label: "源下载器类型", Type: "select", Default: "qbittorrent", Options: []webui.SelectOption{{Label: "qBittorrent", Value: "qbittorrent"}, {Label: "Transmission", Value: "transmission"}}},
			{Key: "from_host", Label: "源下载器地址", Type: "text"},
			{Key: "from_user", Label: "源下载器用户名", Type: "text"},
			{Key: "from_pass", Label: "源下载器密码", Type: "password"},
			{Key: "to_type", Label: "目标下载器类型", Type: "select", Default: "transmission", Options: []webui.SelectOption{{Label: "Transmission", Value: "transmission"}, {Label: "qBittorrent", Value: "qbittorrent"}}},
			{Key: "to_host", Label: "目标下载器地址", Type: "text"},
			{Key: "to_user", Label: "目标下载器用户名", Type: "text"},
			{Key: "to_pass", Label: "目标下载器密码", Type: "password"},
			{Key: "frompath", Label: "源路径替换前缀（可选）", Type: "text"},
			{Key: "topath", Label: "目标路径替换前缀（可选）", Type: "text"},
			{Key: "nopaths", Label: "排除路径关键字（逗号分隔）", Type: "text"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "name", Label: "种子名称"},
			{Key: "hash", Label: "Hash"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "说明"},
		},
		History: rows,
	}
}

func (p *Plugin) runTransfer(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	fromDL, err := downloader.New(downloader.Config{Type: cfg.FromType, Host: cfg.FromHost, Username: cfg.FromUser, Password: cfg.FromPass})
	if err != nil {
		return "", fmt.Errorf("初始化源下载器失败: %w", err)
	}
	toDL, err := downloader.New(downloader.Config{Type: cfg.ToType, Host: cfg.ToHost, Username: cfg.ToUser, Password: cfg.ToPass})
	if err != nil {
		return "", fmt.Errorf("初始化目标下载器失败: %w", err)
	}

	srcList, err := fromDL.ListTorrents(ctx)
	if err != nil {
		return "", fmt.Errorf("获取源下载器种子失败: %w", err)
	}
	dstList, err := toDL.ListTorrents(ctx)
	if err != nil {
		return "", fmt.Errorf("获取目标下载器种子失败: %w", err)
	}
	dstHashes := map[string]bool{}
	for _, t := range dstList {
		dstHashes[t.Hash] = true
	}

	incSet := toLowerSet(webui.SplitCSV(cfg.IncludeLabels))
	noSet := toLowerSet(webui.SplitCSV(cfg.NoLabels))
	noPaths := webui.SplitCSV(cfg.NoPaths)
	addTags := webui.SplitCSV(cfg.AddTorrentTags)

	transferred, dupRemoved, failed := 0, 0, 0
	var detailRows [][]string
	for _, t := range srcList {
		if t.Progress < 0.999 {
			continue
		}
		if matchesExcludePath(t.SavePath, noPaths) {
			continue
		}
		if hasAnyTag(t.Tags, noSet) {
			continue
		}
		if len(t.Tags) == 0 {
			if !cfg.TransferEmptyLabel {
				continue
			}
		} else if len(incSet) > 0 && !hasAnyTag(t.Tags, incSet) {
			continue
		}

		// Already in target downloader
		if dstHashes[t.Hash] {
			if cfg.DeleteDuplicate {
				if derr := fromDL.DeleteTorrents(ctx, []string{t.Hash}, false); derr == nil {
					dupRemoved++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "已去重删除源", Detail: "目标下载器已存在"})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 去重删源", "目标下载器已存在"})
				}
			}
			continue
		}

		// Locate .torrent file
		tPath := filepath.Join(cfg.FromTorrentPath, t.Hash+".torrent")
		tBytes, rerr := os.ReadFile(tPath)
		if rerr != nil {
			failed++
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "未找到种子文件: " + tPath})
			detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 失败", "未找到 .torrent 文件"})
			continue
		}

		savePath := t.SavePath
		if cfg.FromPath != "" && cfg.ToPath != "" && strings.HasPrefix(savePath, cfg.FromPath) {
			savePath = cfg.ToPath + strings.TrimPrefix(savePath, cfg.FromPath)
		}
		tags := mergeTags(t.Tags, addTags)
		if aerr := toDL.AddTorrent(ctx, downloader.AddOptions{
			TorrentBytes: tBytes,
			FileName:     t.Hash + ".torrent",
			SavePath:     savePath,
			Tags:         tags,
			Paused:       !cfg.AutoStart,
			SkipChecking: cfg.SkipVerify,
		}); aerr != nil {
			failed++
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移失败", Detail: aerr.Error()})
			detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 转移失败", webui.MDCell(aerr.Error(), 24)})
			continue
		}

		dstHashes[t.Hash] = true
		transferred++
		detail := "已转移至目标下载器"
		if cfg.DeleteSource {
			if derr := fromDL.DeleteTorrents(ctx, []string{t.Hash}, false); derr == nil {
				detail = "已转移并删除源任务（保留数据文件）"
			} else {
				detail = "已转移，删除源任务失败: " + derr.Error()
			}
		}
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移成功", Detail: detail})
		detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "✅ 转移成功", webui.MDCell(detail, 24)})
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("转移做种完成：成功 %d 个，去重删源 %d 个，失败 %d 个", transferred, dupRemoved, failed)
	if cfg.Notify && host != nil && (transferred > 0 || dupRemoved > 0 || failed > 0) {
		title := "🚚 自动转移做种完成"
		if failed > 0 {
			title = "⚠️ 自动转移做种完成（存在失败）"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"✅ 成功转移", "♻️ 去重删源", "❌ 失败"},
			[][]string{{
				fmt.Sprintf("**%d 个**", transferred),
				fmt.Sprintf("%d 个", dupRemoved),
				fmt.Sprintf("%d 个", failed),
			}},
		))
		if len(detailRows) > 0 {
			sb.WriteString("\n")
			show := detailRows
			if len(show) > 15 {
				show = show[:15]
			}
			sb.WriteString(webui.MDTable([]string{"种子名称", "动作", "详情"}, show))
			if len(detailRows) > 15 {
				sb.WriteString(fmt.Sprintf("\n另有 **%d** 条记录未展开，详见插件「运行记录」。", len(detailRows)-15))
			}
		}
		sb.WriteString(fmt.Sprintf("\n⏰ %s · 方向 `%s → %s`", nowStr, cfg.FromType, cfg.ToType))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "下载器",
			Title: title,
			Text:  sb.String(),
		})
	}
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

func toLowerSet(items []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range items {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			m[k] = true
		}
	}
	return m
}

func hasAnyTag(tags []string, set map[string]bool) bool {
	for _, t := range tags {
		if set[strings.ToLower(strings.TrimSpace(t))] {
			return true
		}
	}
	return false
}

func matchesExcludePath(savePath string, excludes []string) bool {
	for _, ex := range excludes {
		if ex != "" && strings.Contains(savePath, ex) {
			return true
		}
	}
	return false
}

func mergeTags(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, t := range list {
			if s := strings.TrimSpace(t); s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "TorrentTransfer 退出异常: %v\n", err)
		os.Exit(1)
	}
}
