package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	kvCursorKey  = "last_transfer_id"
	kvHistoryKey = "history"
	maxHistory   = 150
)

type Config struct {
	Enabled       bool   `json:"enabled"`
	OverwriteMode string `json:"overwrite_mode"` // fill_missing | dry_run
	AutoRefresh   bool   `json:"auto_refresh"`
	Notify        bool   `json:"notify"`
}

type HistoryItem struct {
	Time    string `json:"time"`
	OldName string `json:"old_name"`
	NewName string `json:"new_name"`
	Probed  string `json:"probed"`
	Status  string `json:"status"`
}

type Plugin struct {
	mu           sync.RWMutex
	runMu        sync.Mutex
	host         *pluginsdk.HostClient
	cfg          Config
	ffprobeBin   string
	lastCursorID int64
	history      []HistoryItem
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	bin := strings.TrimSpace(os.Getenv("MP_PLUGIN_BIN_FFPROBE"))
	if bin == "" {
		bin = "ffprobe"
	}
	return &Plugin{
		cfg: Config{
			Enabled:       false,
			OverwriteMode: "fill_missing",
			AutoRefresh:   true,
			Notify:        false,
		},
		ffprobeBin: bin,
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
		ID:               "FFprobeNamingSupplement",
		StorageNamespace: "FFprobeNamingSupplement",
		Name:             "ffprobe命名补充",
		Version:          "1.0.2",
		Binary:           "ffprobenamingsupplement",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	if mode := strings.TrimSpace(webui.AsString(m, "overwrite_mode", "")); mode != "" {
		p.cfg.OverwriteMode = mode
	}
	p.cfg.AutoRefresh = webui.AsBool(m, "auto_refresh", p.cfg.AutoRefresh)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":        p.cfg.Enabled,
		"overwrite_mode": p.cfg.OverwriteMode,
		"auto_refresh":   p.cfg.AutoRefresh,
		"notify":         p.cfg.Notify,
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	if envBin := strings.TrimSpace(os.Getenv("MP_PLUGIN_BIN_FFPROBE")); envBin != "" {
		p.ffprobeBin = envBin
	}
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
	p.mu.Unlock()

	if host != nil {
		var cur int64
		if found, err := host.KVGet(ctx, kvCursorKey, &cur); err == nil && found && cur > 0 {
			p.mu.Lock()
			p.lastCursorID = cur
			p.mu.Unlock()
		} else if page, perr := host.ListTransferHistorySince(ctx, 0, 1); perr == nil && page != nil && page.LastID > 0 {
			// Initialize cursor to latest transfer ID so we don't retroactively rename old library files
			p.mu.Lock()
			p.lastCursorID = page.LastID
			p.mu.Unlock()
			_ = host.KVSet(ctx, kvCursorKey, page.LastID)
		}
		var saved []HistoryItem
		if found, err := host.KVGet(ctx, kvHistoryKey, &saved); err == nil && found {
			p.mu.Lock()
			p.history = saved
			p.mu.Unlock()
		}
	}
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

func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type != pluginsdk.EventTransferComplete {
		return nil
	}
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if !cfg.Enabled {
		return nil
	}
	dest := strings.TrimSpace(fmt.Sprint(ev.Payload["dest_path"]))
	if dest == "" || dest == "<nil>" {
		dest = strings.TrimSpace(fmt.Sprint(ev.Payload["dest"]))
	}
	storage := strings.TrimSpace(fmt.Sprint(ev.Payload["dest_storage"]))
	if storage != "" && storage != "local" && storage != "<nil>" {
		return nil
	}
	if dest != "" {
		p.processFile(ctx, dest)
	}
	if tid := toInt64(ev.Payload["transfer_id"]); tid > 0 {
		p.advanceCursor(ctx, tid)
	}
	return nil
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.catchup(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.catchup(ctx)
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
		msg, err := p.catchup(r.Context())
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
	cur := p.lastCursorID
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":     h.Time,
			"old_name": h.OldName,
			"new_name": h.NewName,
			"probed":   h.Probed,
			"status":   h.Status,
		})
	}
	return webui.PanelState{
		PluginID: "FFprobeNamingSupplement",
		Title:    "ffprobe命名补充",
		Subtitle: "监听整理完成事件，利用内置 ffprobe 为缺失规格的本地媒体文件补全分辨率/HDR/音视频编码标签",
		Version:  "1.0.2",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "整理游标 ID", Value: cur},
			{Label: "累计处理记录", Value: len(hist)},
			{Label: "ffprobe 路径", Value: p.ffprobeBin},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "overwrite_mode", Label: "处理模式", Type: "select", Default: "fill_missing", Options: []webui.SelectOption{
				{Label: "仅补全缺失标签 (fill_missing)", Value: "fill_missing"},
				{Label: "仅探测不重命名 (dry_run)", Value: "dry_run"},
			}},
			{Key: "auto_refresh", Label: "重命名后局部刷新 Emby", Type: "boolean", Default: true},
			{Key: "notify", Label: "发送重命名通知", Type: "boolean", Default: false},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "old_name", Label: "原文件名"},
			{Key: "new_name", Label: "新文件名"},
			{Key: "probed", Label: "探测规格"},
			{Key: "status", Label: "状态"},
		},
		History: rows,
	}
}

func (p *Plugin) catchup(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	host := p.host
	cur := p.lastCursorID
	p.mu.RUnlock()
	if host == nil {
		return "", fmt.Errorf("宿主客户端未就绪")
	}
	page, err := host.ListTransferHistorySince(ctx, cur, 30)
	if err != nil {
		return "", err
	}
	processed := 0
	maxID := cur
	for _, item := range page.Items {
		if item.ID > maxID {
			maxID = item.ID
		}
		if item.DestStorage != "" && item.DestStorage != "local" {
			continue
		}
		if item.DestPath != "" {
			p.processFile(ctx, item.DestPath)
			processed++
		}
	}
	if maxID > cur {
		p.advanceCursor(ctx, maxID)
	}
	return fmt.Sprintf("游标补拉完成：扫描 %d 条新整理记录（当前游标 #%d）", processed, maxID), nil
}

type ffprobeOutput struct {
	Streams []struct {
		CodecType      string `json:"codec_type"`
		CodecName      string `json:"codec_name"`
		Profile        string `json:"profile"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		Channels       int    `json:"channels"`
		ColorTransfer  string `json:"color_transfer"`
		ColorPrimaries string `json:"color_primaries"`
		SideDataList   []struct {
			SideDataType string `json:"side_data_type"`
		} `json:"side_data_list"`
	} `json:"streams"`
}

var (
	reHasRes   = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|4k|uhd)\b`)
	reHasVCode = regexp.MustCompile(`(?i)\b(h\.?265|hevc|x265|h\.?264|avc|x264|av1)\b`)
	reHasACode = regexp.MustCompile(`(?i)\b(ddp|eac3|ac3|truehd|dts|aac|flac|opus|atmos)\b`)
)

func (p *Plugin) processFile(ctx context.Context, path string) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".mkv", ".mp4", ".ts", ".m2ts", ".mov", ".avi", ".wmv":
	default:
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, p.ffprobeBin, "-v", "quiet", "-print_format", "json", "-show_streams", path)
	out, err := cmd.Output()
	if err != nil {
		return
	}
	var parsed ffprobeOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return
	}

	var resTag, hdrTag, vCodec, aCodec string
	for _, st := range parsed.Streams {
		if st.CodecType == "video" && vCodec == "" {
			switch {
			case st.Height >= 2000 || st.Width >= 3800:
				resTag = "2160p"
			case st.Height >= 1000 || st.Width >= 1900:
				resTag = "1080p"
			case st.Height >= 700:
				resTag = "720p"
			}
			switch strings.ToLower(st.CodecName) {
			case "hevc", "h265":
				vCodec = "H265"
			case "h264", "avc":
				vCodec = "H264"
			case "av1":
				vCodec = "AV1"
			}
			for _, sd := range st.SideDataList {
				if strings.Contains(strings.ToLower(sd.SideDataType), "dovi") || strings.Contains(strings.ToLower(sd.SideDataType), "dolby vision") {
					hdrTag = "DV"
				}
			}
			if hdrTag == "" && (st.ColorTransfer == "smpte2084" || st.ColorTransfer == "arib-std-b67") {
				hdrTag = "HDR"
			}
		} else if st.CodecType == "audio" && aCodec == "" {
			ch := ""
			switch st.Channels {
			case 8:
				ch = " 7.1"
			case 6:
				ch = " 5.1"
			case 2:
				ch = " 2.0"
			}
			switch strings.ToLower(st.CodecName) {
			case "eac3":
				aCodec = "DDP" + ch
				if strings.Contains(strings.ToLower(st.Profile), "atmos") {
					aCodec += " Atmos"
				}
			case "ac3":
				aCodec = "DD" + ch
			case "truehd":
				aCodec = "TrueHD" + ch
				if strings.Contains(strings.ToLower(st.Profile), "atmos") {
					aCodec += " Atmos"
				}
			case "dts":
				if strings.Contains(strings.ToLower(st.Profile), "ma") {
					aCodec = "DTS-HD MA" + ch
				} else {
					aCodec = "DTS" + ch
				}
			case "aac":
				aCodec = "AAC" + ch
			case "flac":
				aCodec = "FLAC" + ch
			}
		}
	}

	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, ext)
	var addTags []string
	if resTag != "" && !reHasRes.MatchString(stem) {
		if hdrTag != "" && !strings.Contains(strings.ToUpper(stem), hdrTag) {
			addTags = append(addTags, hdrTag)
		}
		addTags = append(addTags, resTag)
	}
	if vCodec != "" && !reHasVCode.MatchString(stem) {
		addTags = append(addTags, vCodec)
	}
	if aCodec != "" && !reHasACode.MatchString(stem) {
		addTags = append(addTags, aCodec)
	}
	probedDesc := strings.TrimSpace(strings.Join([]string{hdrTag, resTag, vCodec, aCodec}, " "))
	if len(addTags) == 0 {
		return
	}

	newName := stem + "." + strings.Join(addTags, ".") + ext
	newPath := filepath.Join(filepath.Dir(path), newName)
	if cfg.OverwriteMode == "dry_run" {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), OldName: base, NewName: newName, Probed: probedDesc, Status: "模拟预览"})
		return
	}
	if _, err := os.Stat(newPath); err == nil {
		return
	}
	if err := os.Rename(path, newPath); err != nil {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), OldName: base, NewName: newName, Probed: probedDesc, Status: "失败: " + err.Error()})
		return
	}
	// Rename matching sidecar subtitles (.srt/.ass/.nfo)
	for _, sideExt := range []string{".srt", ".ass", ".ssa", ".vtt", ".nfo", ".zh.srt", ".zh.ass", ".chs.srt", ".chs.ass"} {
		oldSide := filepath.Join(filepath.Dir(path), stem+sideExt)
		if _, serr := os.Stat(oldSide); serr == nil {
			_ = os.Rename(oldSide, filepath.Join(filepath.Dir(path), strings.TrimSuffix(newName, ext)+sideExt))
		}
	}
	if cfg.AutoRefresh && host != nil {
		_, _ = host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
			Mode: "by_path",
			Path: filepath.Dir(newPath),
		})
	}
	p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), OldName: base, NewName: newName, Probed: probedDesc, Status: "已补充重命名"})
}

func (p *Plugin) advanceCursor(ctx context.Context, id int64) {
	p.mu.Lock()
	if id <= p.lastCursorID {
		p.mu.Unlock()
		return
	}
	p.lastCursorID = id
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvCursorKey, id)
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

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "FFprobeNamingSupplement 退出异常: %v\n", err)
		os.Exit(1)
	}
}
