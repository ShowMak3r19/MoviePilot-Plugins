package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvHistoryKey = "history"
	maxHistory   = 200
)

type Config struct {
	Enabled          bool   `json:"enabled"`
	Notify           bool   `json:"notify"`
	MonitorDirs      string `json:"monitor_dirs"`
	ExcludeDirs      string `json:"exclude_dirs"`
	ExcludeKeywords  string `json:"exclude_keywords"`
	DeleteScrapInfos bool   `json:"delete_scrap_infos"`
	DeleteTorrents   bool   `json:"delete_torrents"`
	DelayedDeletion  bool   `json:"delayed_deletion"`
	DelaySeconds     int    `json:"delay_seconds"`
	DryRun           bool   `json:"dry_run"`
}

type fileKey struct {
	Dev uint64
	Ino uint64
}

type HistoryItem struct {
	Time    string `json:"time"`
	Deleted string `json:"deleted"`
	Linked  int    `json:"linked"`
	Scrap   int    `json:"scrap"`
	Torrent string `json:"torrent"`
	Status  string `json:"status"`
}

type Plugin struct {
	mu           sync.RWMutex
	runMu        sync.Mutex
	host         *pluginsdk.HostClient
	cfg          Config
	knownFiles   map[string]fileKey
	inodeToPaths map[fileKey]map[string]bool
	initialized  bool
	history      []HistoryItem
	lastRun      string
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
			Notify:           false,
			MonitorDirs:      "/media/源数据/电影\n/media/更新媒体库/电影\n/media/源数据/电视剧\n/media/更新媒体库/电视剧",
			DeleteScrapInfos: true,
			DeleteTorrents:   true,
			DelayedDeletion:  true,
			DelaySeconds:     15,
			DryRun:           false,
		},
		knownFiles:   make(map[string]fileKey),
		inodeToPaths: make(map[fileKey]map[string]bool),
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
		ID:               "RemoveLink",
		StorageNamespace: "RemoveLink",
		Name:             "清理媒体文件",
		Version:          "1.0.3",
		Binary:           "removelink",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	if v := strings.TrimSpace(webui.AsString(m, "monitor_dirs", "")); v != "" {
		p.cfg.MonitorDirs = v
	}
	p.cfg.ExcludeDirs = strings.TrimSpace(webui.AsString(m, "exclude_dirs", p.cfg.ExcludeDirs))
	p.cfg.ExcludeKeywords = strings.TrimSpace(webui.AsString(m, "exclude_keywords", p.cfg.ExcludeKeywords))
	p.cfg.DeleteScrapInfos = webui.AsBool(m, "delete_scrap_infos", p.cfg.DeleteScrapInfos)
	p.cfg.DeleteTorrents = webui.AsBool(m, "delete_torrents", p.cfg.DeleteTorrents)
	p.cfg.DelayedDeletion = webui.AsBool(m, "delayed_deletion", p.cfg.DelayedDeletion)
	p.cfg.DelaySeconds = webui.AsInt(m, "delay_seconds", p.cfg.DelaySeconds)
	if p.cfg.DelaySeconds < 0 {
		p.cfg.DelaySeconds = 15
	}
	p.cfg.DryRun = webui.AsBool(m, "dry_run", p.cfg.DryRun)
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":            p.cfg.Enabled,
		"notify":             p.cfg.Notify,
		"monitor_dirs":       p.cfg.MonitorDirs,
		"exclude_dirs":       p.cfg.ExcludeDirs,
		"exclude_keywords":   p.cfg.ExcludeKeywords,
		"delete_scrap_infos": p.cfg.DeleteScrapInfos,
		"delete_torrents":    p.cfg.DeleteTorrents,
		"delayed_deletion":   p.cfg.DelayedDeletion,
		"delay_seconds":      p.cfg.DelaySeconds,
		"dry_run":            p.cfg.DryRun,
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
	// Build initial baseline snapshot in background so startup is instant
	go p.initSnapshot()
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: m.CronJobs}, nil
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
	return true, m.SidebarNav, m.CronJobs
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.scanDiff(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.scanDiff(ctx)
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
	p.initialized = false
	cfgMap := p.configMapLocked()
	host := p.host
	p.mu.Unlock()
	go p.initSnapshot()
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
		webui.WriteOK(w, nil, "配置已保存并重建目录基线")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.scanDiff(r.Context())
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
	tracked := len(p.knownFiles)
	inodes := len(p.inodeToPaths)
	hist := append([]HistoryItem(nil), p.history...)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":    h.Time,
			"deleted": h.Deleted,
			"linked":  h.Linked,
			"scrap":   h.Scrap,
			"torrent": h.Torrent,
			"status":  h.Status,
		})
	}
	return webui.PanelState{
		PluginID: "RemoveLink",
		Title:    "清理媒体文件",
		Subtitle: "跟踪监控目录硬链接 inode 映射，删除任一侧媒体文件时自动联动清理同 inode 硬链、刮削文件与下载种子",
		Version:  "1.0.3",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "已索引媒体文件", Value: tracked},
			{Label: "独立 Inode 数", Value: inodes},
			{Label: "最近巡检", Value: nonEmptyOr(lastRun, "基线已就绪")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "dry_run", Label: "模拟模式（仅记录不实际删文件）", Type: "boolean", Default: false},
			{Key: "notify", Label: "清理完成发送通知", Type: "boolean", Default: false},
			{Key: "delete_scrap_infos", Label: "同步清理关联刮削文件（NFO/海报/字幕）", Type: "boolean", Default: true},
			{Key: "delete_torrents", Label: "同步联动删除下载器种子", Type: "boolean", Default: true},
			{Key: "delayed_deletion", Label: "延迟删除防移动误删", Type: "boolean", Default: true},
			{Key: "delay_seconds", Label: "延迟秒数", Type: "number", Default: 15},
			{Key: "monitor_dirs", Label: "监控目录（每行一个）", Type: "textarea", Full: true},
			{Key: "exclude_dirs", Label: "排除目录（每行一个）", Type: "textarea"},
			{Key: "exclude_keywords", Label: "排除关键字（每行一个）", Type: "textarea"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "deleted", Label: "触发删除文件"},
			{Key: "linked", Label: "清理硬链数"},
			{Key: "scrap", Label: "清理刮削数"},
			{Key: "torrent", Label: "联动删种"},
			{Key: "status", Label: "状态"},
		},
		History: rows,
	}
}

func isMediaFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".ts", ".m2ts", ".wmv", ".iso", ".strm":
		return true
	}
	return false
}

func isScrapFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".nfo", ".jpg", ".jpeg", ".png", ".webp", ".srt", ".ass", ".ssa", ".vtt", ".sup", ".sub", ".idx":
		return true
	}
	return false
}

func (p *Plugin) buildIndex(cfg Config) (map[string]fileKey, map[fileKey]map[string]bool) {
	files := make(map[string]fileKey)
	inodes := make(map[fileKey]map[string]bool)
	excludes := webui.SplitLines(cfg.ExcludeDirs)
	exKw := webui.SplitLines(cfg.ExcludeKeywords)

	for _, root := range webui.SplitLines(cfg.MonitorDirs) {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			for _, ex := range excludes {
				if strings.HasPrefix(path, ex) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if d.IsDir() || !isMediaFile(d.Name()) {
				return nil
			}
			for _, kw := range exKw {
				if strings.Contains(path, kw) {
					return nil
				}
			}
			info, serr := d.Info()
			if serr != nil {
				return nil
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				fk := fileKey{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
				files[path] = fk
				if inodes[fk] == nil {
					inodes[fk] = make(map[string]bool)
				}
				inodes[fk][path] = true
			}
			return nil
		})
	}
	return files, inodes
}

func (p *Plugin) initSnapshot() {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	files, inodes := p.buildIndex(cfg)
	p.mu.Lock()
	p.knownFiles = files
	p.inodeToPaths = inodes
	p.initialized = true
	p.mu.Unlock()
}

func (p *Plugin) scanDiff(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	wasInit := p.initialized
	prevFiles := p.knownFiles
	prevInodes := p.inodeToPaths
	p.mu.RUnlock()

	curFiles, curInodes := p.buildIndex(cfg)
	if !wasInit {
		p.mu.Lock()
		p.knownFiles = curFiles
		p.inodeToPaths = curInodes
		p.initialized = true
		p.lastRun = time.Now().Format("2006-01-02 15:04:05")
		p.mu.Unlock()
		return fmt.Sprintf("基线索引初始化完成：跟踪 %d 个媒体文件（%d 个独立 inode）", len(curFiles), len(curInodes)), nil
	}

	// Find paths removed since previous scan
	type goneEvent struct {
		path string
		fk   fileKey
	}
	var gone []goneEvent
	for oldPath, fk := range prevFiles {
		if _, still := curFiles[oldPath]; !still {
			// Skip if same inode appeared at a new path (moved/renamed!)
			if curSet := curInodes[fk]; len(curSet) >= len(prevInodes[fk]) {
				continue
			}
			gone = append(gone, goneEvent{path: oldPath, fk: fk})
		}
	}

	if len(gone) > 0 && cfg.DelayedDeletion && cfg.DelaySeconds > 0 {
		select {
		case <-time.After(time.Duration(min(cfg.DelaySeconds, 60)) * time.Second):
		case <-ctx.Done():
			return "", ctx.Err()
		}
		// Re-check after delay
		curFiles, curInodes = p.buildIndex(cfg)
	}

	var dls []pluginsdk.DownloaderSnapshot
	if len(gone) > 0 && cfg.DeleteTorrents && host != nil {
		dls, _ = host.ListDownloaders(ctx)
	}

	cleanedEvents := 0
	var detailRows [][]string
	for _, ev := range gone {
		if _, reappeared := curFiles[ev.path]; reappeared {
			continue
		}
		linkedRemoved := 0
		scrapRemoved := 0
		torrentMsg := "-"

		// Remove sibling hardlinks with same inode
		for sib := range curInodes[ev.fk] {
			if sib == ev.path {
				continue
			}
			if !cfg.DryRun {
				if err := os.Remove(sib); err == nil {
					linkedRemoved++
					delete(curFiles, sib)
					if cfg.DeleteScrapInfos {
						scrapRemoved += cleanSidecarScrap(sib)
					}
					removeIfEmptyDir(filepath.Dir(sib))
				}
			} else {
				linkedRemoved++
			}
		}
		if cfg.DeleteScrapInfos && !cfg.DryRun {
			scrapRemoved += cleanSidecarScrap(ev.path)
			removeIfEmptyDir(filepath.Dir(ev.path))
		}

		// Optionally delete matching torrent via host bridge
		if cfg.DeleteTorrents && host != nil && len(dls) > 0 {
			base := filepath.Base(ev.path)
			parent := filepath.Base(filepath.Dir(ev.path))
			for _, d := range dls {
				for _, t := range d.Torrents {
					tName := fmt.Sprint(t["name"])
					tHash := fmt.Sprint(t["hash"])
					if tHash != "" && (tName == base || tName == parent) {
						if !cfg.DryRun {
							ok, _, derr := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{
								Downloader:  d.Name,
								Hash:        tHash,
								DeleteFiles: false,
							})
							if derr == nil && ok {
								torrentMsg = fmt.Sprintf("已删(%s)", d.Name)
							}
						} else {
							torrentMsg = fmt.Sprintf("拟删(%s)", d.Name)
						}
					}
				}
			}
		}

		if linkedRemoved > 0 || scrapRemoved > 0 || torrentMsg != "-" {
			cleanedEvents++
			st := "已联动清理"
			if cfg.DryRun {
				st = "模拟预览"
			}
			p.record(ctx, HistoryItem{
				Time:    time.Now().Format("2006-01-02 15:04:05"),
				Deleted: filepath.Base(ev.path),
				Linked:  linkedRemoved,
				Scrap:   scrapRemoved,
				Torrent: torrentMsg,
				Status:  st,
			})
			detailRows = append(detailRows, []string{
				webui.MDCell(filepath.Base(ev.path), 28),
				fmt.Sprintf("%d", linkedRemoved),
				fmt.Sprintf("%d", scrapRemoved),
				webui.MDCell(torrentMsg, 16),
			})
		}
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.knownFiles = curFiles
	p.inodeToPaths = curInodes
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("目录巡检完成：跟踪 %d 文件，检测删除 %d 条，联动清理 %d 条", len(curFiles), len(gone), cleanedEvents)
	if cfg.Notify && host != nil && cleanedEvents > 0 {
		title := "🧹 媒体文件联动清理完成"
		if cfg.DryRun {
			title = "🧪 媒体文件联动清理预览（Dry-Run）"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"🗑️ 检测删除", "🧹 联动清理", "📁 跟踪文件"},
			[][]string{{
				fmt.Sprintf("%d 条", len(gone)),
				fmt.Sprintf("**%d 条**", cleanedEvents),
				fmt.Sprintf("%d 个", len(curFiles)),
			}},
		))
		if len(detailRows) > 0 {
			sb.WriteString("\n")
			show := detailRows
			if len(show) > 15 {
				show = show[:15]
			}
			sb.WriteString(webui.MDTable([]string{"触发删除文件", "清理硬链", "清理刮削", "关联种子"}, show))
			if len(detailRows) > 15 {
				sb.WriteString(fmt.Sprintf("\n另有 **%d** 条记录未展开，详见插件「运行记录」。", len(detailRows)-15))
			}
		}
		sb.WriteString(fmt.Sprintf("\n⏰ %s", nowStr))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{MType: "整理入库", Title: title, Text: sb.String()})
	}
	return msg, nil
}

func cleanSidecarScrap(videoPath string) int {
	dir := filepath.Dir(videoPath)
	base := filepath.Base(videoPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	otherVideo := false
	for _, e := range entries {
		if !e.IsDir() && isMediaFile(e.Name()) && e.Name() != base {
			otherVideo = true
			break
		}
	}
	for _, e := range entries {
		if e.IsDir() || !isScrapFile(e.Name()) {
			continue
		}
		if strings.HasPrefix(e.Name(), stem) || !otherVideo {
			if os.Remove(filepath.Join(dir, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}

func removeIfEmptyDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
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
		fmt.Fprintf(os.Stderr, "RemoveLink 退出异常: %v\n", err)
		os.Exit(1)
	}
}
