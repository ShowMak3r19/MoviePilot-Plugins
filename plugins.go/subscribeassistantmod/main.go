package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const (
	pluginVersion              = "1.1.3"
	kvHistoryKey               = "history"
	kvPendingTasksKey          = "pending_tasks"
	maxHistory                 = 200
	maxNotifyOverviewLen       = 200
	pendingTagPrefix           = "[待定]"
	defaultTMDBAPIKey          = "db55323b8d3e4154498498a75642b381"
	defaultTMDBDomain          = "api.themoviedb.org"
	defaultMPAPIURL            = "http://127.0.0.1:13000"
	defaultNewSubWatchInterval = 10
	minNewSubWatchInterval     = 5
	maxNewSubWatchInterval     = 60
	tmdbRetryBackoff           = 10 * time.Minute
)

type Config struct {
	Enabled                     bool   `json:"enabled"`
	Notify                      bool   `json:"notify"`
	MetaCheckInterval           int    `json:"meta_check_interval"`
	NewSubWatchInterval         int    `json:"new_sub_watch_interval"`
	AutoTVPending               bool   `json:"auto_tv_pending"`
	AutoDownloadPending         bool   `json:"auto_download_pending"`
	AutoTVPendingDays           int    `json:"auto_tv_pending_days"`
	AutoTVPendingEpisodes       int    `json:"auto_tv_pending_episodes"`
	AutoUpdateTVPendingEpisodes int    `json:"auto_update_tv_pending_episodes"`
	MarkUserNote                bool   `json:"mark_user_note"`
	ConvertLegacyPState         bool   `json:"convert_legacy_p_state"`
	MPAPIURL                    string `json:"mp_api_url"`
	MPAPIToken                  string `json:"mp_api_token"`
	TMDBAPIDomain               string `json:"tmdb_api_domain"`
	TMDBAPIKey                  string `json:"tmdb_api_key"`
}

type PendingTask struct {
	SubscribeID      int64    `json:"subscribe_id"`
	Name             string   `json:"name"`
	Season           int      `json:"season"`
	TMDBID           int      `json:"tmdb_id"`
	TVPending        bool     `json:"tv_pending"`
	DownloadPending  bool     `json:"download_pending"`
	UnindexedPending bool     `json:"unindexed_pending,omitempty"`
	TMDBFound        bool     `json:"tmdb_found,omitempty"`
	ActiveHashes     []string `json:"active_hashes,omitempty"`
	OrigTotalEpisode int      `json:"orig_total_episode"`
	LockedTotal      int      `json:"locked_total"`
	TMDBEpisodes     int      `json:"tmdb_episodes"`
	AirDate          string   `json:"air_date,omitempty"`
	TMDBStatus       string   `json:"tmdb_status,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	PendingSince     string   `json:"pending_since,omitempty"`
	LastChecked      string   `json:"last_checked,omitempty"`
	LastCheckedUnix  int64    `json:"last_checked_unix,omitempty"`
	RetryAfterUnix   int64    `json:"retry_after_unix,omitempty"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Title  string `json:"title"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

type tmdbTVDetail struct {
	ID               int              `json:"id"`
	Name             string           `json:"name"`
	Status           string           `json:"status"`
	FirstAirDate     string           `json:"first_air_date"`
	Overview         string           `json:"overview"`
	PosterPath       string           `json:"poster_path"`
	BackdropPath     string           `json:"backdrop_path"`
	NumberOfEpisodes int              `json:"number_of_episodes"`
	Seasons          []tmdbSeasonInfo `json:"seasons"`
}

type tmdbSeasonInfo struct {
	SeasonNumber int    `json:"season_number"`
	AirDate      string `json:"air_date"`
	EpisodeCount int    `json:"episode_count"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path"`
}

type tmdbSeasonEpisodesResp struct {
	Episodes []tmdbEpisodeInfo `json:"episodes"`
}

type tmdbEpisodeInfo struct {
	EpisodeNumber int    `json:"episode_number"`
	AirDate       string `json:"air_date"`
	EpisodeType   string `json:"episode_type"`
}

type mpSubscribeDetail struct {
	ID           int64          `json:"id"`
	Name         string         `json:"name"`
	Year         string         `json:"year"`
	Type         string         `json:"type"`
	TMDBID       int            `json:"tmdbid"`
	Season       int            `json:"season"`
	Poster       string         `json:"poster"`
	Backdrop     string         `json:"backdrop"`
	Description  string         `json:"description"`
	State        string         `json:"state"`
	TotalEpisode int            `json:"total_episode"`
	StartEpisode int            `json:"start_episode"`
	LackEpisode  int            `json:"lack_episode"`
	BestVersion  bool           `json:"best_version"`
	UserNote     string         `json:"user_note"`
	Note         map[string]any `json:"note"`
}

type tvPendingEval struct {
	TMDBFound    bool
	Completed    bool
	TVPending    bool
	EpisodeCount int
	AirDate      string
	Year         string
	Status       string
	Overview     string
	PosterPath   string
	BackdropPath string
	Reason       string
}

type pendingChangeItem struct {
	Name          string
	Year          string
	Season        int
	TMDBID        int
	Icon          string
	Action        string
	TableAction   string
	EpisodeChange string
	TableEpisode  string
	Reason        string
	Overview      string
	Backdrop      string
	Poster        string
}

type Plugin struct {
	mu            sync.RWMutex
	runMu         sync.Mutex
	watchMu       sync.Mutex
	watchCancel   context.CancelFunc
	watchDone     chan struct{}
	watchWake     chan struct{}
	fastCheckWake chan struct{}
	host          *pluginsdk.HostClient
	httpCli       *http.Client
	cfg           Config
	history       []HistoryItem
	pendingTasks  map[string]*PendingTask
	lastRun       string
	lastSummary   string
	nowFunc       func() time.Time
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		httpCli: &http.Client{Timeout: 20 * time.Second},
		cfg: Config{
			Enabled:                     false,
			Notify:                      true,
			MetaCheckInterval:           3,
			NewSubWatchInterval:         defaultNewSubWatchInterval,
			AutoTVPending:               true,
			AutoDownloadPending:         true,
			AutoTVPendingDays:           14,
			AutoTVPendingEpisodes:       41,
			AutoUpdateTVPendingEpisodes: 99,
			MarkUserNote:                true,
			ConvertLegacyPState:         true,
			MPAPIURL:                    defaultMPAPIURL,
		},
		pendingTasks:  map[string]*PendingTask{},
		watchWake:     make(chan struct{}, 1),
		fastCheckWake: make(chan struct{}, 1),
		nowFunc:       time.Now,
	}
}

func (p *Plugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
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
		ID:               "SubscribeAssistantMod",
		StorageNamespace: "SubscribeAssistantMod",
		Name:             "订阅助手魔改版",
		Version:          pluginVersion,
		Binary:           "subscribeassistantmod",
	}
}

func asIntAllowZero(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok {
		return def
	}
	if v == nil {
		return 0
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
		return def
	}
	return webui.AsInt(m, key, def)
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	p.cfg.MetaCheckInterval = webui.AsInt(m, "meta_check_interval", p.cfg.MetaCheckInterval)
	if p.cfg.MetaCheckInterval <= 0 {
		p.cfg.MetaCheckInterval = 3
	}
	if p.cfg.MetaCheckInterval > 24 {
		p.cfg.MetaCheckInterval = 24
	}
	watchSec := asIntAllowZero(m, "new_sub_watch_interval", p.cfg.NewSubWatchInterval)
	if watchSec < 0 {
		watchSec = 0
	} else if watchSec > 0 && watchSec < minNewSubWatchInterval {
		watchSec = minNewSubWatchInterval
	} else if watchSec > maxNewSubWatchInterval {
		watchSec = maxNewSubWatchInterval
	}
	p.cfg.NewSubWatchInterval = watchSec
	p.cfg.AutoTVPending = webui.AsBool(m, "auto_tv_pending", p.cfg.AutoTVPending)
	p.cfg.AutoDownloadPending = webui.AsBool(m, "auto_download_pending", p.cfg.AutoDownloadPending)
	p.cfg.AutoTVPendingDays = max(0, asIntAllowZero(m, "auto_tv_pending_days", p.cfg.AutoTVPendingDays))
	p.cfg.AutoTVPendingEpisodes = max(0, asIntAllowZero(m, "auto_tv_pending_episodes", p.cfg.AutoTVPendingEpisodes))
	p.cfg.AutoUpdateTVPendingEpisodes = max(0, asIntAllowZero(m, "auto_update_tv_pending_episodes", p.cfg.AutoUpdateTVPendingEpisodes))
	p.cfg.MarkUserNote = webui.AsBool(m, "mark_user_note", p.cfg.MarkUserNote)
	p.cfg.ConvertLegacyPState = webui.AsBool(m, "convert_legacy_p_state", p.cfg.ConvertLegacyPState)
	if u := strings.TrimSpace(webui.AsString(m, "mp_api_url", p.cfg.MPAPIURL)); u != "" {
		p.cfg.MPAPIURL = strings.TrimRight(u, "/")
	} else if p.cfg.MPAPIURL == "" {
		p.cfg.MPAPIURL = defaultMPAPIURL
	}
	if _, ok := m["mp_api_token"]; ok {
		p.cfg.MPAPIToken = strings.TrimSpace(webui.AsString(m, "mp_api_token", ""))
	}
	if _, ok := m["tmdb_api_domain"]; ok {
		p.cfg.TMDBAPIDomain = strings.TrimSpace(webui.AsString(m, "tmdb_api_domain", ""))
	}
	if _, ok := m["tmdb_api_key"]; ok {
		p.cfg.TMDBAPIKey = strings.TrimSpace(webui.AsString(m, "tmdb_api_key", ""))
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":                         p.cfg.Enabled,
		"notify":                          p.cfg.Notify,
		"meta_check_interval":             strconv.Itoa(p.cfg.MetaCheckInterval),
		"new_sub_watch_interval":          p.cfg.NewSubWatchInterval,
		"auto_tv_pending":                 p.cfg.AutoTVPending,
		"auto_download_pending":           p.cfg.AutoDownloadPending,
		"auto_tv_pending_days":            p.cfg.AutoTVPendingDays,
		"auto_tv_pending_episodes":        p.cfg.AutoTVPendingEpisodes,
		"auto_update_tv_pending_episodes": p.cfg.AutoUpdateTVPendingEpisodes,
		"mark_user_note":                  p.cfg.MarkUserNote,
		"convert_legacy_p_state":          p.cfg.ConvertLegacyPState,
		"mp_api_url":                      p.cfg.MPAPIURL,
		"mp_api_token":                    p.cfg.MPAPIToken,
		"tmdb_api_domain":                 p.cfg.TMDBAPIDomain,
		"tmdb_api_key":                    p.cfg.TMDBAPIKey,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled {
		return nil
	}
	metaExpr := "0 */3 * * *"
	switch {
	case p.cfg.MetaCheckInterval >= 24:
		metaExpr = "0 4 * * *"
	case p.cfg.MetaCheckInterval <= 1:
		metaExpr = "0 * * * *"
	default:
		metaExpr = fmt.Sprintf("0 */%d * * *", min(23, p.cfg.MetaCheckInterval))
	}
	return []pluginsdk.CronJobSpec{
		{
			ID:          "SubscribeAssistantFastCheck",
			Name:        "新订阅与下载待定快速巡检",
			Expr:        "*/10 * * * *",
			Action:      "/fast-check",
			Description: "每 10 分钟快速检查新加入的剧集订阅、旧 P 态订阅与在途下载状态",
		},
		{
			ID:          "SubscribeAssistantMetaCheck",
			Name:        "订阅元数据与待定全量巡检",
			Expr:        metaExpr,
			Action:      "/run",
			Description: "按周期全量复核 TMDB 完结状态与季集数，自动进入或解除待定保护",
		},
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
		var savedHist []HistoryItem
		if found, err := host.KVGet(ctx, kvHistoryKey, &savedHist); err == nil && found {
			p.mu.Lock()
			p.history = savedHist
			p.mu.Unlock()
		}
		var savedTasks map[string]*PendingTask
		if found, err := host.KVGet(ctx, kvPendingTasksKey, &savedTasks); err == nil && found && savedTasks != nil {
			p.mu.Lock()
			p.pendingTasks = savedTasks
			p.mu.Unlock()
		}
	}
	m := p.Manifest()
	p.startWatcher()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: crons}, nil
}

func (p *Plugin) Stop(_ context.Context) error {
	p.stopWatcher()
	return nil
}

func (p *Plugin) startWatcher() {
	p.watchMu.Lock()
	if p.watchCancel != nil {
		p.watchMu.Unlock()
		p.triggerWatchWake()
		return
	}
	if p.watchWake == nil {
		p.watchWake = make(chan struct{}, 1)
	}
	if p.fastCheckWake == nil {
		p.fastCheckWake = make(chan struct{}, 1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.watchCancel = cancel
	p.watchDone = done
	p.watchMu.Unlock()

	go func() {
		defer close(done)
		p.runWatchLoop(ctx)
	}()
}

func (p *Plugin) stopWatcher() {
	p.watchMu.Lock()
	cancel := p.watchCancel
	done := p.watchDone
	p.watchCancel = nil
	p.watchDone = nil
	p.watchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (p *Plugin) triggerWatchWake() {
	if p.watchWake == nil {
		return
	}
	select {
	case p.watchWake <- struct{}{}:
	default:
	}
}

func (p *Plugin) triggerFastCheck() {
	if p.fastCheckWake == nil {
		return
	}
	select {
	case p.fastCheckWake <- struct{}{}:
	default:
	}
}

func (p *Plugin) currentWatchDuration() time.Duration {
	p.mu.RLock()
	enabled := p.cfg.Enabled
	sec := p.cfg.NewSubWatchInterval
	active := p.cfg.AutoTVPending || p.cfg.AutoDownloadPending
	p.mu.RUnlock()
	if !enabled || !active || sec <= 0 {
		return 0
	}
	if sec < minNewSubWatchInterval {
		sec = minNewSubWatchInterval
	}
	return time.Duration(sec) * time.Second
}

func (p *Plugin) runWatchLoop(ctx context.Context) {
	// 启动后稍等 3 秒待宿主就绪再执行首次极速扫描
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()

	resetTimer := func(d time.Duration) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		if d > 0 {
			timer.Reset(d)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if d := p.currentWatchDuration(); d > 0 {
				tickCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				p.watchNewSubscribes(tickCtx)
				cancel()
				resetTimer(p.currentWatchDuration())
			}
		case <-p.watchWake:
			if d := p.currentWatchDuration(); d > 0 {
				tickCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				p.watchNewSubscribes(tickCtx)
				cancel()
				resetTimer(p.currentWatchDuration())
			} else {
				resetTimer(0)
			}
		case <-p.fastCheckWake:
			p.mu.RLock()
			enabled := p.cfg.Enabled
			p.mu.RUnlock()
			if enabled {
				fcCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
				_, _ = p.runCheckForIDs(fcCtx, false, nil)
				cancel()
			}
			if d := p.currentWatchDuration(); d > 0 {
				resetTimer(d)
			}
		}
	}
}

func (p *Plugin) watchNewSubscribes(ctx context.Context) {
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if !cfg.Enabled || host == nil || (!cfg.AutoTVPending && !cfg.AutoDownloadPending) {
		return
	}
	subs, err := p.listActiveSubscribesFast(ctx, host, cfg)
	if err != nil || len(subs) == 0 {
		return
	}
	candidates := p.findNewWatchCandidateIDs(subs, cfg, p.now())
	if len(candidates) == 0 {
		return
	}
	_, _ = p.runCheckForIDs(ctx, false, candidates)
}

func (p *Plugin) listActiveSubscribesFast(ctx context.Context, host *pluginsdk.HostClient, cfg Config) ([]pluginsdk.SubscribeItem, error) {
	if host != nil {
		if items, err := host.ListSubscribes(ctx, ""); err == nil {
			return items, nil
		}
	}
	return p.listAllSubscribes(ctx, host, cfg)
}

func subTotalEpisode(s pluginsdk.SubscribeItem) int {
	if s.TotalEpisode == nil {
		return 0
	}
	return *s.TotalEpisode
}

func isTaskTMDBKnown(t *PendingTask) bool {
	if t == nil {
		return false
	}
	return t.TMDBFound || strings.TrimSpace(t.TMDBStatus) != "" || t.TMDBEpisodes > 0
}

// findNewWatchCandidateIDs 以纯内存方式从当前活跃订阅列表中挑出需要立即评估的新剧集订阅。
// 正常稳定态下返回空集合，避免高频监听产生任何额外 API/TMDB 开销。
func (p *Plugin) findNewWatchCandidateIDs(subs []pluginsdk.SubscribeItem, cfg Config, now time.Time) map[int64]bool {
	var candidates map[int64]bool
	p.mu.RLock()
	defer p.mu.RUnlock()

	nowUnix := now.Unix()
	for _, s := range subs {
		if !isTVType(s.Type) || s.BestVersion {
			continue
		}
		state := strings.ToUpper(strings.TrimSpace(s.State))
		if state != "N" && state != "R" {
			continue
		}
		key := strconv.FormatInt(s.ID, 10)
		task := p.pendingTasks[key]

		needEval := false
		switch {
		case task == nil:
			// 全新添加的剧集订阅，尚未被插件评估过
			needEval = true
		case task.LastCheckedUnix == 0:
			// 仅由下载事件建壳，尚未完成 TMDB 评估
			needEval = true
		case !task.TVPending && !task.DownloadPending && !task.UnindexedPending && !isTaskTMDBKnown(task):
			// 上次未查到 TMDB 且尚未保护：低集数(≤1)未收录剧集立即补保，或非低集数在短退避到期后重试
			if cfg.AutoTVPending && (cfg.AutoTVPendingEpisodes > 0 || cfg.AutoTVPendingDays > 0) && subTotalEpisode(s) <= 1 && !hasPendingNoteTag(s.UserNote) {
				needEval = true
			} else if task.RetryAfterUnix > 0 && nowUnix >= task.RetryAfterUnix {
				needEval = true
			}
		}

		if needEval {
			if candidates == nil {
				candidates = make(map[int64]bool, 4)
			}
			candidates[s.ID] = true
		}
	}
	return candidates
}

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.Manifest()
	if !p.cfg.Enabled {
		return false, nil, nil
	}
	return true, m.SidebarNav, p.cronJobsLocked()
}

func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if !cfg.Enabled || host == nil {
		return nil
	}
	switch ev.Type {
	case pluginsdk.EventDownloadAdded:
		if !cfg.AutoDownloadPending && !cfg.AutoTVPending {
			return nil
		}
		subID := toInt64(ev.Payload["subscribe_id"])
		hash := strings.TrimSpace(fmt.Sprint(ev.Payload["download_hash"]))
		if hash == "<nil>" {
			hash = ""
		}
		if subID > 0 {
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				if cfg.AutoDownloadPending {
					_ = p.handleDownloadAdded(bgCtx, subID, hash)
				}
				if cfg.AutoTVPending {
					_, _ = p.runCheck(bgCtx, false, subID)
				}
			}()
		} else {
			// MP-Go 宿主 download.added 载荷未携带 subscribe_id 时，立即触发一次防抖快检
			p.triggerFastCheck()
		}
	case pluginsdk.EventSubscribeMatched:
		subID := toInt64(ev.Payload["subscribe_id"])
		if subID > 0 && cfg.AutoTVPending {
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				_, _ = p.runCheck(bgCtx, false, subID)
			}()
		} else if cfg.AutoTVPending {
			p.triggerWatchWake()
		}
	case pluginsdk.EventTransferComplete:
		if cfg.AutoDownloadPending {
			p.triggerFastCheck()
		}
	}
	return nil
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	forceAll := jobID != "SubscribeAssistantFastCheck"
	_, err := p.runCheck(ctx, forceAll, 0)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runCheck(ctx, true, 0)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/fast-check":
		msg, err := p.runCheck(ctx, false, 0)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/reset_pending":
		msg, err := p.resetAllPending(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/clear":
		p.clearHistory(ctx)
		return pluginsdk.OK(nil, "已清空运行记录")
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
	p.triggerWatchWake()
	if host != nil {
		return host.ConfigSave(ctx, cfgMap)
	}
	return nil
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
		msg, err := p.runCheck(r.Context(), true, 0)
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/reset_pending" && r.Method == http.MethodPost:
		msg, err := p.resetAllPending(r.Context())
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
	lastSummary := p.lastSummary
	pendingList := make([]*PendingTask, 0, len(p.pendingTasks))
	for _, t := range p.pendingTasks {
		if t != nil && (t.TVPending || t.DownloadPending || t.UnindexedPending) {
			cp := *t
			pendingList = append(pendingList, &cp)
		}
	}
	p.mu.RUnlock()

	sort.Slice(pendingList, func(i, j int) bool {
		return pendingList[i].SubscribeID > pendingList[j].SubscribeID
	})

	pendingRows := make([]map[string]any, 0, len(pendingList))
	for _, t := range pendingList {
		kind := "剧集待定"
		switch {
		case t.UnindexedPending && t.DownloadPending:
			kind = "未收录+下载待定"
		case t.UnindexedPending:
			kind = "未收录待定"
		case t.TVPending && t.DownloadPending:
			kind = "剧集+下载待定"
		case t.DownloadPending:
			kind = "下载中待定"
		}
		tmdbEpStr := "-"
		if t.TMDBEpisodes > 0 {
			tmdbEpStr = strconv.Itoa(t.TMDBEpisodes)
		} else if t.UnindexedPending {
			tmdbEpStr = "未收录"
		}
		pendingRows = append(pendingRows, map[string]any{
			"sub_id":        t.SubscribeID,
			"title":         fmt.Sprintf("%s S%02d", t.Name, max(1, t.Season)),
			"kind":          kind,
			"episodes":      fmt.Sprintf("TMDB %s → 锁定 %d", tmdbEpStr, t.LockedTotal),
			"air_date":      nonEmptyOr(t.AirDate, "未知"),
			"reason":        nonEmptyOr(t.Reason, "-"),
			"pending_since": nonEmptyOr(t.PendingSince, "-"),
		})
	}

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":   h.Time,
			"title":  h.Title,
			"action": h.Action,
			"reason": h.Reason,
		})
	}

	notice := "【MP-Go 适配机制】因 MoviePilot-Neo-Go 核心会跳过 P 状态订阅的 RSS 与定时补搜，本插件采用「极速新订阅监听（默认10秒）+ 保持运行态(N/R) + 锁定待定总集数(如99集) + 备注 [待定]」方案：新剧刚添加订阅即抢在 60 秒首搜冷静期前完成 TMDB 评估与锁集（含 TMDB 暂未收录低集数兜底保护），彻底避免仅 1 集的新剧在首搜下载后直接完结；待 TMDB 收录并完结或出现大结局(finale)后自动恢复真实集数并清除 [待定] 标记。"
	if lastSummary != "" {
		notice += "\n最近巡检结果：" + lastSummary
	}

	pendingBadge := ""
	if len(pendingRows) > 0 {
		pendingBadge = strconv.Itoa(len(pendingRows))
	}

	pendingTab := pluginsdk.UITab{
		ID:    "pending_list",
		Label: "待定清单",
		Badge: pendingBadge,
		Sections: []pluginsdk.UISection{
			{
				ID:          "pending_table",
				Title:       "当前受待定保护的剧集订阅",
				Description: "以下剧集保持运行中(R)继续正常追更，同时总集数已锁高防提前完结；TMDB 完结或超过待定规则后自动恢复真实集数。",
				Kind:        pluginsdk.SectionKindDataTable,
				Columns: []pluginsdk.UITableColumn{
					{Key: "sub_id", Label: "ID", Mono: true},
					{Key: "title", Label: "剧集 / 季"},
					{Key: "kind", Label: "保护类型", Type: "badge"},
					{Key: "episodes", Label: "集数保护", Mono: true},
					{Key: "air_date", Label: "季首播日期", Mono: true},
					{Key: "reason", Label: "待定原因"},
					{Key: "pending_since", Label: "待定时间", Mono: true},
				},
				Rows:      pendingRows,
				EmptyText: "当前暂无处于待定保护中的剧集订阅（点击上方「立即全量巡检」即可扫描）",
			},
		},
	}

	watchLabel := "已关闭"
	if cfg.NewSubWatchInterval > 0 {
		watchLabel = fmt.Sprintf("%ds 即时监听", cfg.NewSubWatchInterval)
	}

	return webui.PanelState{
		PluginID: "SubscribeAssistantMod",
		Title:    "订阅助手魔改版",
		Subtitle: "新剧添加即秒级评估锁集防首搜完结（含 TMDB 未收录兜底），保持运行态正常追更，完结自动还原真实集数",
		Version:  pluginVersion,
		Enabled:  cfg.Enabled,
		CanRun:   true,
		RunLabel: "立即全量巡检",
		Notice:   notice,
		ExtraActions: []pluginsdk.UIActionButton{
			{
				ID:             "reset_pending",
				Label:          "释放全部待定",
				Variant:        "danger",
				Action:         "/reset_pending",
				Method:         "POST",
				ConfirmTitle:   "确认释放全部待定订阅？",
				ConfirmMessage: "将把当前受待定保护（含旧 P 状态）的剧集订阅恢复为运行中(R)、取消手动总集数锁定、还原 TMDB 真实集数并清除 [待定] 备注。",
				RefreshAfter:   true,
			},
		},
		ExtraTabs: []pluginsdk.UITab{pendingTab},
		KPIs: []webui.KPI{
			{Label: "当前待定保护数", Value: len(pendingRows)},
			{Label: "待定规则", Value: fmt.Sprintf("≤%d集 / %d天 → %d集 · %s", cfg.AutoTVPendingEpisodes, cfg.AutoTVPendingDays, cfg.AutoUpdateTVPendingEpisodes, watchLabel)},
			{Label: "最近巡检", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false, Hint: "总开关，启用后自动按计划巡检并实时守护新加入的剧集订阅"},
			{Key: "notify", Label: "状态变更发送通知", Type: "boolean", Default: true, Hint: "当订阅进入待定保护或解除待定还原真实集数时发送系统通知"},
			{Key: "new_sub_watch_interval", Label: "新订阅极速监听间隔（秒）", Type: "number", Default: defaultNewSubWatchInterval, Hint: "每隔多少秒经本机轻量检测新加入的剧集订阅（5~60 秒，默认 10 秒），抢在 MP-Go 60 秒首搜冷静期前锁高总集数；填 0 关闭"},
			{Key: "auto_tv_pending", Label: "自动待定剧集订阅", Type: "boolean", Default: true, Hint: "对 TMDB 未完结且满足待定天数/集数条件（或 TMDB 暂未收录且总集数 ≤ 1）的剧集自动锁高总集数防提前完结"},
			{Key: "auto_download_pending", Label: "自动待定下载中订阅", Type: "boolean", Default: true, Hint: "下载器中存在该剧集未完成种子期间保持待定保护，下载完成后自动复核"},
			{Key: "auto_tv_pending_days", Label: "剧集待定天数", Type: "number", Default: 14, Hint: "当前日期 < 该季首播日期 + N 天，则视为待定（填 0 表示不按天数判断）"},
			{Key: "auto_tv_pending_episodes", Label: "剧集待定集数", Type: "number", Default: 41, Hint: "TMDB 该季总集数 ≤ N 且未完结，则视为待定（填 0 表示不按集数判断）"},
			{Key: "auto_update_tv_pending_episodes", Label: "待定剧集默认总集数", Type: "number", Default: 99, Hint: "进入待定保护时将订阅总集数锁高到此值（如 99），保证缺集 > 0 不会提前完结"},
			{Key: "meta_check_interval", Label: "元数据全量巡检周期", Type: "select", Default: "3", Hint: "每隔多少小时全量复核 TMDB 完结状态；新订阅另由 10 分钟快速巡检实时护航", Options: []webui.SelectOption{
				{Label: "每 1 小时", Value: "1"},
				{Label: "每 3 小时", Value: "3"},
				{Label: "每 6 小时", Value: "6"},
				{Label: "每 12 小时", Value: "12"},
				{Label: "每 24 小时", Value: "24"},
			}},
			{Key: "mark_user_note", Label: "在订阅备注标记 [待定]", Type: "boolean", Default: true, Hint: "在订阅备注前加上 [待定] 方便列表识别，解除待定时自动清除并保留原有备注"},
			{Key: "convert_legacy_p_state", Label: "自动接管修复旧版 P 状态订阅", Type: "boolean", Default: true, Hint: "将从旧版迁移的 state=P 订阅转为运行中(R)恢复自动追更，同时按规则维持待定保护或完结释放"},
			{Key: "mp_api_url", Label: "MP 本机 API 地址", Type: "text", Default: defaultMPAPIURL, Hint: "用于调用 MP-Go 订阅更新接口修改总集数与备注，默认 http://127.0.0.1:13000"},
			{Key: "mp_api_token", Label: "MP API Token（留空自动读取容器配置）", Type: "password", Placeholder: "留空自动读取 /config/app.env 中的 API_TOKEN"},
			{Key: "tmdb_api_domain", Label: "TMDB API 域名（留空自动读取容器配置）", Type: "text", Placeholder: "留空自动读取 TMDB_API_DOMAIN 或默认 api.themoviedb.org"},
			{Key: "tmdb_api_key", Label: "TMDB API Key（留空使用内置默认 Key）", Type: "password", Placeholder: "可选，支持 v3 API Key 或 v4 Bearer Token"},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "title", Label: "订阅名称"},
			{Key: "action", Label: "执行动作"},
			{Key: "reason", Label: "原因"},
		},
		History: rows,
	}
}

func (p *Plugin) handleDownloadAdded(ctx context.Context, subID int64, hash string) error {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if !cfg.Enabled || !cfg.AutoDownloadPending || host == nil {
		return nil
	}

	detail, err := p.fetchSubscribeDetail(ctx, cfg, subID)
	if err != nil || detail == nil {
		return err
	}
	if !isTVType(detail.Type) || detail.BestVersion {
		return nil
	}
	st := strings.ToUpper(strings.TrimSpace(detail.State))
	if st == "S" || st == "H" {
		return nil
	}

	key := strconv.FormatInt(subID, 10)
	p.mu.Lock()
	task := p.pendingTasks[key]
	if task == nil {
		task = &PendingTask{
			SubscribeID:      detail.ID,
			Name:             detail.Name,
			Season:           max(1, detail.Season),
			TMDBID:           detail.TMDBID,
			OrigTotalEpisode: detail.TotalEpisode,
			PendingSince:     p.now().Format("2006-01-02 15:04:05"),
		}
		p.pendingTasks[key] = task
	}
	task.DownloadPending = true
	if hash != "" && !containsStr(task.ActiveHashes, hash) {
		task.ActiveHashes = append(task.ActiveHashes, hash)
	}
	if task.Reason == "" {
		task.Reason = "存在在途下载任务，防提前完结"
	}
	p.mu.Unlock()

	targetTotal := computeLockedTotal(cfg.AutoUpdateTVPendingEpisodes, detail.TotalEpisode, task.TMDBEpisodes, detail.StartEpisode)
	if targetTotal > 0 {
		changed, uerr := p.applyPendingToSubscribe(ctx, cfg, detail, targetTotal)
		if uerr == nil && changed {
			p.mu.Lock()
			task.LockedTotal = targetTotal
			p.mu.Unlock()
			p.record(ctx, HistoryItem{
				Time:   p.now().Format("2006-01-02 15:04:05"),
				Title:  formatSubLabel(detail.Name, detail.Season),
				Action: "下载待定保护",
				Reason: fmt.Sprintf("检测到新下载任务入队，总集数保护为 %d（状态保持 %s）", targetTotal, targetStateForPending(detail.State, cfg.ConvertLegacyPState)),
			})
		}
	}
	p.persistTasks(ctx)
	return nil
}

func (p *Plugin) runCheck(ctx context.Context, forceAll bool, onlySubID int64) (string, error) {
	var onlyIDs map[int64]bool
	if onlySubID > 0 {
		onlyIDs = map[int64]bool{onlySubID: true}
	}
	return p.runCheckForIDs(ctx, forceAll, onlyIDs)
}

func shouldProtectUnindexedTV(detail *mpSubscribeDetail, eval tvPendingEval, cfg Config) bool {
	if detail == nil || !cfg.AutoTVPending || eval.TMDBFound {
		return false
	}
	if cfg.AutoTVPendingEpisodes <= 0 && cfg.AutoTVPendingDays <= 0 {
		return false
	}
	return detail.TotalEpisode <= 1
}

func (p *Plugin) runCheckForIDs(ctx context.Context, forceAll bool, onlySubIDs map[int64]bool) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return "", fmt.Errorf("宿主客户端未就绪")
	}
	if !cfg.AutoTVPending && !cfg.AutoDownloadPending {
		return "剧集待定与下载待定开关均未开启，已跳过", nil
	}

	targeted := len(onlySubIDs) > 0
	var subs []pluginsdk.SubscribeItem
	if targeted {
		ids := make([]int64, 0, len(onlySubIDs))
		for id := range onlySubIDs {
			if id > 0 {
				ids = append(ids, id)
			}
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		subs = make([]pluginsdk.SubscribeItem, 0, len(ids))
		for _, id := range ids {
			subs = append(subs, pluginsdk.SubscribeItem{ID: id})
		}
	} else {
		var err error
		subs, err = p.listAllSubscribes(ctx, host, cfg)
		if err != nil {
			return "", fmt.Errorf("获取订阅列表失败: %w", err)
		}
		// Track existing subscribe IDs so we can prune deleted/completed subscriptions from KV
		existingSubIDs := make(map[string]bool, len(subs))
		for _, s := range subs {
			existingSubIDs[strconv.FormatInt(s.ID, 10)] = true
		}
		p.mu.Lock()
		for k := range p.pendingTasks {
			if !existingSubIDs[k] {
				delete(p.pendingTasks, k)
			}
		}
		p.mu.Unlock()
	}

	// Build active downloading snapshot for AutoDownloadPending
	activeHashes, activeNames := p.collectActiveDownloads(ctx, host, cfg.AutoDownloadPending)

	now := p.now()
	recheckTTL := time.Duration(max(1, cfg.MetaCheckInterval)) * time.Hour

	checked := 0
	enteredCount := 0
	releasedCount := 0
	legacyFixedCount := 0
	skippedCached := 0
	errCount := 0
	var changes []pendingChangeItem

	for _, s := range subs {
		if !targeted {
			if !isTVType(s.Type) || s.BestVersion {
				continue
			}
			state := strings.ToUpper(strings.TrimSpace(s.State))
			if state != "N" && state != "R" && state != "P" {
				continue
			}
			if state == "P" && !cfg.ConvertLegacyPState {
				continue
			}
		}

		key := strconv.FormatInt(s.ID, 10)
		p.mu.RLock()
		existingTask := p.pendingTasks[key]
		var taskCopy PendingTask
		hasTask := existingTask != nil
		if hasTask {
			taskCopy = *existingTask
		}
		p.mu.RUnlock()

		// In fast-check mode (forceAll=false), skip already-evaluated R subscriptions within recheckTTL
		// unless it's legacy P state, newly added, download_pending changed, or TMDB retry backoff elapsed.
		if !forceAll && !targeted {
			state := strings.ToUpper(strings.TrimSpace(s.State))
			hasActiveDL := cfg.AutoDownloadPending && p.isSubDownloading(s, &taskCopy, activeHashes, activeNames)
			dlChanged := hasTask && (taskCopy.DownloadPending != hasActiveDL)
			needRetryUnfound := hasTask && !taskCopy.TVPending && !taskCopy.UnindexedPending && !isTaskTMDBKnown(&taskCopy) &&
				(taskCopy.RetryAfterUnix == 0 || now.Unix() >= taskCopy.RetryAfterUnix)
			if state != "P" && hasTask && !dlChanged && !needRetryUnfound && taskCopy.LastCheckedUnix > 0 {
				if now.Sub(time.Unix(taskCopy.LastCheckedUnix, 0)) < recheckTTL {
					skippedCached++
					continue
				}
			}
		}

		// Fetch full subscribe detail (needed for StartEpisode, UserNote, Note.manual_total_episode)
		detail, derr := p.fetchSubscribeDetail(ctx, cfg, s.ID)
		if derr != nil || detail == nil {
			errCount++
			continue
		}
		if !isTVType(detail.Type) || detail.BestVersion {
			continue
		}
		detailState := strings.ToUpper(strings.TrimSpace(detail.State))
		if detailState != "N" && detailState != "R" && detailState != "P" {
			continue
		}
		if detailState == "P" && !cfg.ConvertLegacyPState {
			continue
		}
		if s.Name == "" {
			s.Name = detail.Name
		}
		season := detail.Season
		if season <= 0 {
			season = 1
		}
		checked++

		// Resolve TMDB ID (fallback to MatchTMDBMetadata if subscription has tmdbid=0)
		tmdbID := detail.TMDBID
		if tmdbID <= 0 && strings.TrimSpace(detail.Name) != "" {
			sn := season
			if matched, merr := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
				Name:      detail.Name,
				Year:      extractYear(detail.Year),
				MediaType: "tv",
				Season:    &sn,
			}); merr == nil && matched != nil && matched.TMDBID > 0 {
				tmdbID = matched.TMDBID
			} else if extractYear(detail.Year) != "" {
				if matched2, merr2 := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
					Name:      detail.Name,
					MediaType: "tv",
					Season:    &sn,
				}); merr2 == nil && matched2 != nil && matched2.TMDBID > 0 {
					tmdbID = matched2.TMDBID
				}
			}
		}

		var eval tvPendingEval
		if cfg.AutoTVPending && tmdbID > 0 {
			eval = p.evaluateTVPending(ctx, host, cfg, tmdbID, season, now)
		}

		// Re-check active download status
		dlPending := cfg.AutoDownloadPending && p.isSubDownloading(s, &taskCopy, activeHashes, activeNames)
		tvPending := cfg.AutoTVPending && eval.TVPending
		unindexedPending := false

		wasLegacyP := strings.EqualFold(strings.TrimSpace(detail.State), "P")
		wasManagedPending := (hasTask && (taskCopy.TVPending || taskCopy.DownloadPending || taskCopy.UnindexedPending)) ||
			wasLegacyP ||
			hasPendingNoteTag(detail.UserNote) ||
			(isManualTotalEpisode(detail.Note) && cfg.AutoUpdateTVPendingEpisodes > 0 && detail.TotalEpisode == cfg.AutoUpdateTVPendingEpisodes)

		// TMDB 未收录或暂不可达时的保护策略：
		// 1. 已处于待定保护的订阅不提前释放；
		// 2. 新剧集总集数 ≤ 1（含空/0）且 TMDB 暂未收录/不可达时，先锁高保护防首搜下载直接完结。
		if !eval.TMDBFound && cfg.AutoTVPending {
			if wasManagedPending {
				tvPending = true
				unindexedPending = (hasTask && taskCopy.UnindexedPending) || tmdbID <= 0
				if eval.Reason == "" {
					if unindexedPending {
						eval.Reason = "TMDB 暂未收录，维持现有待定保护"
					} else {
						eval.Reason = "TMDB 暂不可达，维持现有待定保护"
					}
				}
			} else if shouldProtectUnindexedTV(detail, eval, cfg) {
				tvPending = true
				unindexedPending = true
				if tmdbID <= 0 {
					eval.Reason = fmt.Sprintf("TMDB 暂未收录且总集数为 %d，先锁高保护防提前完结", detail.TotalEpisode)
				} else {
					eval.Reason = fmt.Sprintf("TMDB 暂不可达且总集数为 %d，先锁高保护防提前完结", detail.TotalEpisode)
				}
			}
		}
		shouldPending := tvPending || dlPending

		// Preserve active hashes that are still downloading
		var stillHashes []string
		for _, h := range taskCopy.ActiveHashes {
			if activeHashes[strings.ToLower(h)] {
				stillHashes = append(stillHashes, h)
			}
		}

		reasonText := buildPendingReason(eval, tvPending, dlPending)
		nowStr := now.Format("2006-01-02 15:04:05")

		if shouldPending {
			targetTotal := computeLockedTotal(cfg.AutoUpdateTVPendingEpisodes, detail.TotalEpisode, eval.EpisodeCount, detail.StartEpisode)
			changed, uerr := p.applyPendingToSubscribe(ctx, cfg, detail, targetTotal)
			if uerr != nil {
				errCount++
				p.record(ctx, HistoryItem{
					Time:   nowStr,
					Title:  formatSubLabel(detail.Name, season),
					Action: "更新失败",
					Reason: uerr.Error(),
				})
				continue
			}

			origTotal := detail.TotalEpisode
			if hasTask && taskCopy.OrigTotalEpisode > 0 {
				origTotal = taskCopy.OrigTotalEpisode
			} else if eval.EpisodeCount > 0 {
				origTotal = eval.EpisodeCount
			}
			since := nowStr
			if hasTask && taskCopy.PendingSince != "" && (taskCopy.TVPending || taskCopy.DownloadPending || taskCopy.UnindexedPending) {
				since = taskCopy.PendingSince
			}

			newTask := &PendingTask{
				SubscribeID:      detail.ID,
				Name:             detail.Name,
				Season:           season,
				TMDBID:           tmdbID,
				TVPending:        tvPending,
				DownloadPending:  dlPending,
				UnindexedPending: unindexedPending,
				TMDBFound:        eval.TMDBFound,
				ActiveHashes:     stillHashes,
				OrigTotalEpisode: origTotal,
				LockedTotal:      targetTotal,
				TMDBEpisodes:     eval.EpisodeCount,
				AirDate:          eval.AirDate,
				TMDBStatus:       eval.Status,
				Reason:           reasonText,
				PendingSince:     since,
				LastChecked:      nowStr,
				LastCheckedUnix:  now.Unix(),
			}
			p.mu.Lock()
			p.pendingTasks[key] = newTask
			p.mu.Unlock()

			if changed {
				action := "进入待定保护"
				icon := "🛡️"
				if wasLegacyP {
					action = "旧P转R并待定保护"
					icon = "🔄"
					legacyFixedCount++
				} else {
					enteredCount++
				}
				epFrom := strconv.Itoa(detail.TotalEpisode)
				if detail.TotalEpisode <= 0 {
					epFrom = "未定"
				}
				detailMsg := fmt.Sprintf("%s；总集数 %s→%d（状态 %s→%s）",
					reasonText, epFrom, targetTotal, detail.State, targetStateForPending(detail.State, cfg.ConvertLegacyPState))
				p.record(ctx, HistoryItem{
					Time:   nowStr,
					Title:  formatSubLabel(detail.Name, season),
					Action: action,
					Reason: detailMsg,
				})
				changes = append(changes, pendingChangeItem{
					Name:          detail.Name,
					Year:          firstNonEmpty(detail.Year, eval.Year),
					Season:        season,
					TMDBID:        tmdbID,
					Icon:          icon,
					Action:        action,
					TableAction:   fmt.Sprintf("🛡️ %s", action),
					EpisodeChange: fmt.Sprintf("%s → %d", epFrom, targetTotal),
					TableEpisode:  fmt.Sprintf("%s → **%d**", epFrom, targetTotal),
					Reason:        reasonText,
					Overview:      firstNonEmpty(detail.Description, eval.Overview),
					Backdrop:      firstNonEmpty(detail.Backdrop, eval.BackdropPath),
					Poster:        firstNonEmpty(detail.Poster, eval.PosterPath),
				})
			}
		} else {
			// Not pending anymore
			if wasManagedPending {
				restoreTotal := eval.EpisodeCount
				if restoreTotal <= 0 && hasTask && taskCopy.OrigTotalEpisode > 0 && taskCopy.OrigTotalEpisode != cfg.AutoUpdateTVPendingEpisodes {
					restoreTotal = taskCopy.OrigTotalEpisode
				}
				changed, uerr := p.releasePendingFromSubscribe(ctx, cfg, detail, restoreTotal)
				if uerr != nil {
					errCount++
					p.record(ctx, HistoryItem{
						Time:   nowStr,
						Title:  formatSubLabel(detail.Name, season),
						Action: "解除待定失败",
						Reason: uerr.Error(),
					})
					continue
				}
				if changed {
					if wasLegacyP {
						legacyFixedCount++
					}
					releasedCount++
					relReason := eval.Reason
					if relReason == "" {
						relReason = "不再满足待定条件"
					}
					detailMsg := fmt.Sprintf("%s；恢复真实集数 %d（状态 %s→%s）",
						relReason, restoreTotal, detail.State, targetStateForRelease(detail.State))
					p.record(ctx, HistoryItem{
						Time:   nowStr,
						Title:  formatSubLabel(detail.Name, season),
						Action: "解除待定恢复",
						Reason: detailMsg,
					})
					epChange := fmt.Sprintf("%d → %d", detail.TotalEpisode, restoreTotal)
					tableEpChange := fmt.Sprintf("%d → **%d**", detail.TotalEpisode, restoreTotal)
					if restoreTotal <= 0 {
						epChange = fmt.Sprintf("%d（保持）", detail.TotalEpisode)
						tableEpChange = epChange
					}
					changes = append(changes, pendingChangeItem{
						Name:          detail.Name,
						Year:          firstNonEmpty(detail.Year, eval.Year),
						Season:        season,
						TMDBID:        tmdbID,
						Icon:          "✅",
						Action:        "解除待定恢复",
						TableAction:   "✅ 解除待定",
						EpisodeChange: epChange,
						TableEpisode:  tableEpChange,
						Reason:        relReason,
						Overview:      firstNonEmpty(detail.Description, eval.Overview),
						Backdrop:      firstNonEmpty(detail.Backdrop, eval.BackdropPath),
						Poster:        firstNonEmpty(detail.Poster, eval.PosterPath),
					})
				}
			}

			// Record non-pending checked timestamp; if TMDB lookup failed, schedule a short backoff retry
			// instead of waiting the full MetaCheckInterval (3h).
			var retryAfter int64
			if cfg.AutoTVPending && !eval.TMDBFound {
				retryAfter = now.Add(tmdbRetryBackoff).Unix()
			}
			p.mu.Lock()
			p.pendingTasks[key] = &PendingTask{
				SubscribeID:      detail.ID,
				Name:             detail.Name,
				Season:           season,
				TMDBID:           tmdbID,
				TVPending:        false,
				DownloadPending:  false,
				UnindexedPending: false,
				TMDBFound:        eval.TMDBFound,
				OrigTotalEpisode: eval.EpisodeCount,
				TMDBEpisodes:     eval.EpisodeCount,
				AirDate:          eval.AirDate,
				TMDBStatus:       eval.Status,
				Reason:           eval.Reason,
				LastChecked:      nowStr,
				LastCheckedUnix:  now.Unix(),
				RetryAfterUnix:   retryAfter,
			}
			p.mu.Unlock()
		}

		// Gentle pacing between live TMDB calls
		if (forceAll || checked > 8) && checked%8 == 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
	}

	p.persistTasks(ctx)

	activePendingCount := 0
	p.mu.Lock()
	for _, t := range p.pendingTasks {
		if t != nil && (t.TVPending || t.DownloadPending || t.UnindexedPending) {
			activePendingCount++
		}
	}
	var summary string
	if targeted {
		summary = fmt.Sprintf("即时检测 %d 部新剧：新增待定 %d，解除待定 %d，当前待定保护共 %d 部",
			checked, enteredCount, releasedCount, activePendingCount)
	} else {
		summary = fmt.Sprintf("检查 %d 部剧集（缓存跳过 %d）：新增待定 %d，旧P转R修复 %d，解除待定 %d，当前待定保护共 %d 部",
			checked, skippedCached, enteredCount, legacyFixedCount, releasedCount, activePendingCount)
	}
	if errCount > 0 {
		summary += fmt.Sprintf("，异常 %d", errCount)
	}
	if !targeted || len(changes) > 0 || p.lastRun == "" {
		p.lastRun = now.Format("2006-01-02 15:04:05")
		p.lastSummary = summary
	}
	p.mu.Unlock()

	if cfg.Notify && len(changes) > 0 {
		// For a single-show card notification, enrich missing cover/overview/year from host TMDB metadata if needed
		if len(changes) == 1 && changes[0].TMDBID > 0 &&
			(strings.TrimSpace(changes[0].Backdrop) == "" || strings.TrimSpace(changes[0].Overview) == "" || strings.TrimSpace(changes[0].Year) == "") {
			if meta, merr := host.GetTMDBMetadata(ctx, "tv", changes[0].TMDBID, "zh-CN"); merr == nil && meta != nil && meta.TMDBID > 0 {
				changes[0].Year = firstNonEmpty(changes[0].Year, meta.Year)
				changes[0].Overview = firstNonEmpty(changes[0].Overview, meta.Overview)
				changes[0].Backdrop = firstNonEmpty(changes[0].Backdrop, meta.BackdropPath)
				changes[0].Poster = firstNonEmpty(changes[0].Poster, meta.PosterPath)
			}
		}
		notifyReq := buildChangeNotifyRequest(changes, enteredCount, legacyFixedCount, releasedCount, activePendingCount, cfg, now)
		_, _ = host.SendMessage(ctx, notifyReq)
	}

	return summary, nil
}

func (p *Plugin) resetAllPending(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return "", fmt.Errorf("宿主客户端未就绪")
	}

	subs, err := p.listAllSubscribes(ctx, host, cfg)
	if err != nil {
		return "", fmt.Errorf("获取订阅列表失败: %w", err)
	}

	now := p.now()
	nowStr := now.Format("2006-01-02 15:04:05")
	restored := 0
	errCount := 0

	for _, s := range subs {
		if !isTVType(s.Type) {
			continue
		}
		key := strconv.FormatInt(s.ID, 10)
		p.mu.RLock()
		task := p.pendingTasks[key]
		p.mu.RUnlock()

		detail, derr := p.fetchSubscribeDetail(ctx, cfg, s.ID)
		if derr != nil || detail == nil {
			continue
		}
		isManaged := (task != nil && (task.TVPending || task.DownloadPending || task.UnindexedPending)) ||
			strings.EqualFold(detail.State, "P") ||
			hasPendingNoteTag(detail.UserNote) ||
			(isManualTotalEpisode(detail.Note) && cfg.AutoUpdateTVPendingEpisodes > 0 && detail.TotalEpisode == cfg.AutoUpdateTVPendingEpisodes)
		if !isManaged {
			continue
		}

		season := max(1, detail.Season)
		restoreTotal := 0
		if detail.TMDBID > 0 {
			eval := p.evaluateTVPending(ctx, host, cfg, detail.TMDBID, season, now)
			if eval.EpisodeCount > 0 {
				restoreTotal = eval.EpisodeCount
			}
		}
		if restoreTotal <= 0 && task != nil && task.OrigTotalEpisode > 0 && task.OrigTotalEpisode != cfg.AutoUpdateTVPendingEpisodes {
			restoreTotal = task.OrigTotalEpisode
		}

		changed, uerr := p.releasePendingFromSubscribe(ctx, cfg, detail, restoreTotal)
		if uerr != nil {
			errCount++
			continue
		}
		if changed {
			restored++
			p.record(ctx, HistoryItem{
				Time:   nowStr,
				Title:  formatSubLabel(detail.Name, season),
				Action: "手动释放待定",
				Reason: fmt.Sprintf("重置为运行中(R)，总集数还原为 %d", restoreTotal),
			})
		}
	}

	p.mu.Lock()
	p.pendingTasks = map[string]*PendingTask{}
	p.mu.Unlock()
	p.persistTasks(ctx)

	msg := fmt.Sprintf("已释放 %d 条待定订阅并清空待定任务缓存", restored)
	if errCount > 0 {
		msg += fmt.Sprintf("（%d 条失败）", errCount)
	}
	return msg, nil
}

// evaluateTVPending implements the original SubscribeAssistantMod pending decision algorithm:
// 1. If TMDB show status is Ended/Canceled, or the season contains any episode with episode_type == "finale",
//    the season is considered completed -> tv_pending = false.
// 2. Otherwise (not completed):
//    - condition_days: auto_tv_pending_days > 0 && air_date != "" && (air_date + days) > now
//    - condition_episodes: auto_tv_pending_episodes > 0 && episode_count <= auto_tv_pending_episodes
//    - tv_pending = condition_days || condition_episodes
func evaluateTVPendingPure(detail *tmdbTVDetail, episodes []tmdbEpisodeInfo, season int, cfg Config, now time.Time) tvPendingEval {
	res := tvPendingEval{}
	if detail == nil || detail.ID <= 0 {
		return res
	}
	res.TMDBFound = true
	res.Status = strings.TrimSpace(detail.Status)
	res.Overview = strings.TrimSpace(detail.Overview)
	res.PosterPath = strings.TrimSpace(detail.PosterPath)
	res.BackdropPath = strings.TrimSpace(detail.BackdropPath)
	res.Year = extractYear(detail.FirstAirDate)

	if season <= 0 {
		season = 1
	}

	var seasonAirDate string
	var epCount int
	seasonFound := false
	for _, sn := range detail.Seasons {
		if sn.SeasonNumber == season {
			seasonFound = true
			seasonAirDate = strings.TrimSpace(sn.AirDate)
			epCount = sn.EpisodeCount
			if ov := strings.TrimSpace(sn.Overview); ov != "" {
				res.Overview = ov
			}
			if ps := strings.TrimSpace(sn.PosterPath); ps != "" {
				res.PosterPath = ps
			}
			break
		}
	}
	if !seasonFound && season == 1 {
		seasonAirDate = strings.TrimSpace(detail.FirstAirDate)
		epCount = detail.NumberOfEpisodes
	}
	if len(episodes) > epCount {
		epCount = len(episodes)
	}
	if seasonAirDate == "" && len(episodes) > 0 {
		sorted := append([]tmdbEpisodeInfo(nil), episodes...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].EpisodeNumber < sorted[j].EpisodeNumber })
		for _, ep := range sorted {
			if d := strings.TrimSpace(ep.AirDate); d != "" {
				seasonAirDate = d
				break
			}
		}
	}
	res.AirDate = seasonAirDate
	if res.Year == "" {
		res.Year = extractYear(seasonAirDate)
	}
	res.EpisodeCount = epCount

	// 1. Check completion status (Ended / Canceled / episode_type == "finale")
	if strings.EqualFold(res.Status, "Ended") || strings.EqualFold(res.Status, "Canceled") {
		res.Completed = true
		res.TVPending = false
		res.Reason = fmt.Sprintf("TMDB 剧集状态为 %s（已完结，共 %d 集）", res.Status, epCount)
		return res
	}
	for _, ep := range episodes {
		if strings.EqualFold(strings.TrimSpace(ep.EpisodeType), "finale") {
			res.Completed = true
			res.TVPending = false
			res.Reason = fmt.Sprintf("TMDB 第 %d 集已标记 finale 大结局（共 %d 集）", ep.EpisodeNumber, epCount)
			return res
		}
	}

	// 2. Not completed -> check condition_days || condition_episodes
	condDays := false
	if cfg.AutoTVPendingDays > 0 && seasonAirDate != "" {
		if airT, err := time.ParseInLocation("2006-01-02", seasonAirDate, now.Location()); err == nil {
			deadline := airT.AddDate(0, 0, cfg.AutoTVPendingDays)
			if deadline.After(now) {
				condDays = true
			}
		}
	}
	condEpisodes := false
	if cfg.AutoTVPendingEpisodes > 0 && (seasonFound || epCount > 0 || len(episodes) > 0) {
		if epCount <= cfg.AutoTVPendingEpisodes {
			condEpisodes = true
		}
	}

	res.TVPending = condDays || condEpisodes
	if res.TVPending {
		var reasons []string
		if condDays {
			reasons = append(reasons, fmt.Sprintf("首播 %s 起 %d 天内", seasonAirDate, cfg.AutoTVPendingDays))
		}
		if condEpisodes {
			reasons = append(reasons, fmt.Sprintf("TMDB 未完结且集数 %d ≤ %d", epCount, cfg.AutoTVPendingEpisodes))
		}
		res.Reason = strings.Join(reasons, "；")
	} else {
		res.Reason = fmt.Sprintf("已超待定天数(%d天)且 TMDB 集数(%d) > %d", cfg.AutoTVPendingDays, epCount, cfg.AutoTVPendingEpisodes)
	}
	return res
}

func (p *Plugin) evaluateTVPending(ctx context.Context, host *pluginsdk.HostClient, cfg Config, tmdbID, season int, now time.Time) tvPendingEval {
	detail, episodes, err := p.fetchTMDBTVAndSeason(ctx, host, cfg, tmdbID, season)
	if err == nil && detail != nil {
		return evaluateTVPendingPure(detail, episodes, season, cfg, now)
	}

	// Fallback: use host.GetTMDBMetadata (gives seasons episode_count) + local /api/v1/tmdb/{id}/{season}
	meta, merr := host.GetTMDBMetadata(ctx, "tv", tmdbID, "zh-CN")
	if merr != nil || meta == nil || meta.TMDBID == 0 {
		return tvPendingEval{TMDBFound: false}
	}
	fallbackDetail := &tmdbTVDetail{
		ID:           meta.TMDBID,
		Name:         meta.Title,
		FirstAirDate: meta.Year,
		Overview:     meta.Overview,
		PosterPath:   meta.PosterPath,
		BackdropPath: meta.BackdropPath,
	}
	for _, sm := range meta.Seasons {
		sn := webui.AsInt(sm, "season_number", 0)
		ec := webui.AsInt(sm, "episode_count", 0)
		ad := strings.TrimSpace(webui.AsString(sm, "air_date", ""))
		ov := strings.TrimSpace(webui.AsString(sm, "overview", ""))
		ps := strings.TrimSpace(webui.AsString(sm, "poster_path", ""))
		fallbackDetail.Seasons = append(fallbackDetail.Seasons, tmdbSeasonInfo{
			SeasonNumber: sn,
			AirDate:      ad,
			EpisodeCount: ec,
			Overview:     ov,
			PosterPath:   ps,
		})
	}
	localEps, _ := p.fetchLocalTMDBSeasonEpisodes(ctx, cfg, tmdbID, season)
	return evaluateTVPendingPure(fallbackDetail, localEps, season, cfg, now)
}

func (p *Plugin) fetchTMDBTVAndSeason(ctx context.Context, host *pluginsdk.HostClient, cfg Config, tmdbID, season int) (*tmdbTVDetail, []tmdbEpisodeInfo, error) {
	domain := resolveTMDBDomain(cfg)
	apiKey := resolveTMDBAPIKey(cfg)
	base := normalizeTMDBBase(domain)

	tvURL := fmt.Sprintf("%s/tv/%d?language=zh-CN", base, tmdbID)
	headers := map[string]string{"Accept": "application/json"}
	if isTMDBBearerToken(apiKey) {
		headers["Authorization"] = "Bearer " + apiKey
	} else {
		tvURL += "&api_key=" + apiKey
	}

	rawTV, err := p.netFetchJSON(ctx, host, tvURL, headers)
	if err != nil {
		return nil, nil, err
	}
	var detail tmdbTVDetail
	if err := json.Unmarshal(rawTV, &detail); err != nil {
		return nil, nil, err
	}
	if detail.ID <= 0 {
		return nil, nil, fmt.Errorf("TMDB TV %d 返回空对象", tmdbID)
	}

	// If already Ended/Canceled, no need to fetch season episodes unless episode_count is 0
	var episodes []tmdbEpisodeInfo
	if season <= 0 {
		season = 1
	}
	needSeason := !strings.EqualFold(detail.Status, "Ended") && !strings.EqualFold(detail.Status, "Canceled")
	if !needSeason {
		for _, sn := range detail.Seasons {
			if sn.SeasonNumber == season && sn.EpisodeCount <= 0 {
				needSeason = true
			}
		}
	}
	if needSeason {
		snURL := fmt.Sprintf("%s/tv/%d/season/%d?language=zh-CN", base, tmdbID, season)
		if !isTMDBBearerToken(apiKey) {
			snURL += "&api_key=" + apiKey
		}
		if rawSn, serr := p.netFetchJSON(ctx, host, snURL, headers); serr == nil {
			var snResp tmdbSeasonEpisodesResp
			if json.Unmarshal(rawSn, &snResp) == nil {
				episodes = snResp.Episodes
			}
		}
	}
	return &detail, episodes, nil
}

func (p *Plugin) netFetchJSON(ctx context.Context, host *pluginsdk.HostClient, targetURL string, headers map[string]string) ([]byte, error) {
	if host != nil {
		res, err := host.NetFetch(ctx, pluginsdk.NetFetchRequest{
			Method:         http.MethodGet,
			URL:            targetURL,
			Headers:        headers,
			UseProxy:       true,
			TimeoutSeconds: 20,
		})
		if err == nil && res != nil && res.StatusCode >= 200 && res.StatusCode < 300 {
			return []byte(res.Body), nil
		}
		if err == nil && res != nil {
			return nil, fmt.Errorf("TMDB HTTP %d", res.StatusCode)
		}
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func (p *Plugin) fetchLocalTMDBSeasonEpisodes(ctx context.Context, cfg Config, tmdbID, season int) ([]tmdbEpisodeInfo, error) {
	token := resolveMPAPIToken(cfg)
	if token == "" {
		return nil, fmt.Errorf("未配置 MP API Token")
	}
	u := fmt.Sprintf("%s/api/v1/tmdb/%d/%d", strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/"), tmdbID, max(1, season))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-KEY", token)
	resp, err := p.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var eps []tmdbEpisodeInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&eps); err != nil {
		return nil, err
	}
	return eps, nil
}

func (p *Plugin) listAllSubscribes(ctx context.Context, host *pluginsdk.HostClient, cfg Config) ([]pluginsdk.SubscribeItem, error) {
	// Prefer local MP-Go REST API GET /api/v1/subscribe because host.ListSubscribes only returns active N/R/H states
	// and omits legacy P (pending) subscriptions.
	if token := resolveMPAPIToken(cfg); token != "" {
		u := fmt.Sprintf("%s/api/v1/subscribe", strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/"))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err == nil {
			req.Header.Set("X-API-KEY", token)
			resp, rerr := p.httpCli.Do(req)
			if rerr == nil {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					type apiSubLite struct {
						ID           int64  `json:"id"`
						Name         string `json:"name"`
						Type         string `json:"type"`
						TMDBID       int    `json:"tmdbid"`
						Season       *int   `json:"season"`
						State        string `json:"state"`
						TotalEpisode *int   `json:"total_episode"`
						LackEpisode  *int   `json:"lack_episode"`
						BestVersion  bool   `json:"best_version"`
						UserNote     string `json:"user_note"`
					}
					var rawItems []apiSubLite
					if json.Unmarshal(raw, &rawItems) != nil {
						var wrapped struct {
							Data []apiSubLite `json:"data"`
						}
						if json.Unmarshal(raw, &wrapped) == nil {
							rawItems = wrapped.Data
						}
					}
					if rawItems != nil {
						out := make([]pluginsdk.SubscribeItem, 0, len(rawItems))
						for _, it := range rawItems {
							out = append(out, pluginsdk.SubscribeItem{
								ID:           it.ID,
								Name:         it.Name,
								Type:         it.Type,
								TMDBID:       it.TMDBID,
								Season:       it.Season,
								State:        it.State,
								TotalEpisode: it.TotalEpisode,
								LackEpisode:  it.LackEpisode,
								BestVersion:  it.BestVersion,
								UserNote:     it.UserNote,
							})
						}
						return out, nil
					}
				}
			}
		}
	}
	if host != nil {
		return host.ListSubscribes(ctx, "")
	}
	return nil, fmt.Errorf("无法获取订阅列表")
}

func (p *Plugin) fetchSubscribeDetail(ctx context.Context, cfg Config, subID int64) (*mpSubscribeDetail, error) {
	token := resolveMPAPIToken(cfg)
	if token == "" {
		return nil, fmt.Errorf("未配置 MP API Token（请检查配置或 /config/app.env）")
	}
	u := fmt.Sprintf("%s/api/v1/subscribe/%d", strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/"), subID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-KEY", token)
	resp, err := p.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET subscribe/%d 返回 HTTP %d: %s", subID, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var detail mpSubscribeDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (p *Plugin) putSubscribePatch(ctx context.Context, cfg Config, payload map[string]any) error {
	token := resolveMPAPIToken(cfg)
	if token == "" {
		return fmt.Errorf("未配置 MP API Token（请检查配置或 /config/app.env）")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	u := fmt.Sprintf("%s/api/v1/subscribe", strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-KEY", token)
	resp, err := p.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("PUT /api/v1/subscribe 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func (p *Plugin) applyPendingToSubscribe(ctx context.Context, cfg Config, detail *mpSubscribeDetail, targetTotal int) (bool, error) {
	patch := map[string]any{"id": detail.ID}
	changed := false

	desiredState := targetStateForPending(detail.State, cfg.ConvertLegacyPState)
	if desiredState != "" && !strings.EqualFold(strings.TrimSpace(detail.State), desiredState) {
		patch["state"] = desiredState
		changed = true
	}
	if targetTotal > 0 && detail.TotalEpisode != targetTotal {
		patch["total_episode"] = targetTotal
		changed = true
	}
	if !isManualTotalEpisode(detail.Note) {
		patch["manual_total_episode"] = true
		changed = true
	}
	if cfg.MarkUserNote {
		desiredNote := addPendingNoteTag(detail.UserNote)
		if desiredNote != detail.UserNote {
			patch["user_note"] = desiredNote
			changed = true
		}
	}

	if !changed {
		return false, nil
	}
	if err := p.putSubscribePatch(ctx, cfg, patch); err != nil {
		return false, err
	}
	return true, nil
}

func (p *Plugin) releasePendingFromSubscribe(ctx context.Context, cfg Config, detail *mpSubscribeDetail, restoreTotal int) (bool, error) {
	patch := map[string]any{"id": detail.ID}
	changed := false

	desiredState := targetStateForRelease(detail.State)
	if desiredState != "" && !strings.EqualFold(strings.TrimSpace(detail.State), desiredState) {
		patch["state"] = desiredState
		changed = true
	}
	if restoreTotal > 0 && detail.StartEpisode > 0 && restoreTotal < detail.StartEpisode {
		restoreTotal = detail.StartEpisode
	}
	if restoreTotal > 0 && detail.TotalEpisode != restoreTotal {
		patch["total_episode"] = restoreTotal
		changed = true
	}
	if isManualTotalEpisode(detail.Note) {
		patch["manual_total_episode"] = false
		changed = true
	}
	cleanedNote := removePendingNoteTag(detail.UserNote)
	if cleanedNote != detail.UserNote {
		patch["user_note"] = cleanedNote
		changed = true
	}

	if !changed {
		return false, nil
	}
	if err := p.putSubscribePatch(ctx, cfg, patch); err != nil {
		return false, err
	}
	return true, nil
}

func (p *Plugin) collectActiveDownloads(ctx context.Context, host *pluginsdk.HostClient, enabled bool) (map[string]bool, []string) {
	hashes := map[string]bool{}
	var names []string
	if !enabled || host == nil {
		return hashes, names
	}
	dls, err := host.ListDownloaders(ctx)
	if err != nil {
		return hashes, names
	}
	for _, d := range dls {
		for _, t := range d.Torrents {
			progress := webui.AsFloat(t, "progress", 0)
			if progress >= 0.999 {
				continue
			}
			state := strings.ToLower(strings.TrimSpace(webui.AsString(t, "state", "")))
			if strings.Contains(state, "seed") || state == "uploading" || state == "stalledup" || state == "pausedup" || state == "stoppedup" {
				continue
			}
			if h := strings.ToLower(strings.TrimSpace(webui.AsString(t, "hash", ""))); h != "" {
				hashes[h] = true
			}
			if nm := strings.ToLower(strings.TrimSpace(webui.AsString(t, "name", ""))); nm != "" {
				names = append(names, nm)
			}
		}
	}
	return hashes, names
}

func (p *Plugin) isSubDownloading(sub pluginsdk.SubscribeItem, task *PendingTask, activeHashes map[string]bool, activeNames []string) bool {
	if task != nil {
		for _, h := range task.ActiveHashes {
			if activeHashes[strings.ToLower(strings.TrimSpace(h))] {
				return true
			}
		}
	}
	lowTitle := strings.ToLower(strings.TrimSpace(sub.Name))
	if len([]rune(lowTitle)) < 2 {
		return false
	}
	for _, nm := range activeNames {
		if strings.Contains(nm, lowTitle) {
			return true
		}
	}
	return false
}

func (p *Plugin) persistTasks(ctx context.Context) {
	p.mu.RLock()
	host := p.host
	snap := make(map[string]*PendingTask, len(p.pendingTasks))
	for k, v := range p.pendingTasks {
		if v != nil {
			cp := *v
			snap[k] = &cp
		}
	}
	p.mu.RUnlock()
	if host != nil {
		_ = host.KVSet(ctx, kvPendingTasksKey, snap)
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

func computeLockedTotal(defaultPendingTotal, currentTotal, tmdbEpisodes, startEpisode int) int {
	target := defaultPendingTotal
	if target <= 0 {
		return currentTotal
	}
	// Never shrink a long-running series (e.g. 200+ episodes anime) below its real/current count
	if tmdbEpisodes > target {
		target = tmdbEpisodes
	}
	if currentTotal > target {
		target = currentTotal
	}
	if startEpisode > target {
		target = startEpisode
	}
	return target
}

func targetStateForPending(curState string, convertLegacyP bool) string {
	st := strings.ToUpper(strings.TrimSpace(curState))
	if st == "P" && convertLegacyP {
		return "R"
	}
	// Keep N as N (so JobNewSubscribeSearch runs initial search) and R as R
	return st
}

func targetStateForRelease(curState string) string {
	st := strings.ToUpper(strings.TrimSpace(curState))
	if st == "P" {
		return "R"
	}
	return st
}

func hasPendingNoteTag(note string) bool {
	return strings.Contains(strings.TrimSpace(note), pendingTagPrefix)
}

func addPendingNoteTag(note string) string {
	trimmed := strings.TrimSpace(note)
	if hasPendingNoteTag(trimmed) {
		return trimmed
	}
	if trimmed == "" {
		return pendingTagPrefix
	}
	return pendingTagPrefix + " " + trimmed
}

func removePendingNoteTag(note string) string {
	trimmed := strings.TrimSpace(note)
	if !hasPendingNoteTag(trimmed) {
		return trimmed
	}
	cleaned := strings.ReplaceAll(trimmed, pendingTagPrefix, "")
	return strings.TrimSpace(cleaned)
}

func isManualTotalEpisode(note map[string]any) bool {
	if note == nil {
		return false
	}
	return webui.AsBool(note, "manual_total_episode", false)
}

func buildPendingReason(eval tvPendingEval, tvPending, dlPending bool) string {
	var parts []string
	if (eval.TVPending || tvPending) && eval.Reason != "" {
		parts = append(parts, eval.Reason)
	}
	if dlPending {
		parts = append(parts, "下载器存在未完成任务")
	}
	if len(parts) == 0 && eval.Reason != "" {
		return eval.Reason
	}
	return strings.Join(parts, "；")
}

func isTVType(t string) bool {
	s := strings.TrimSpace(t)
	return s == "电视剧" || strings.EqualFold(s, "tv")
}

func tmdbTVURL(tmdbID int) string {
	if tmdbID <= 0 {
		return ""
	}
	return fmt.Sprintf("https://www.themoviedb.org/tv/%d", tmdbID)
}

func formatSubLabel(name string, season int) string {
	if season > 0 {
		return fmt.Sprintf("%s S%02d", name, season)
	}
	return name
}

func formatTitleYearSeason(name, year string, season int) string {
	n := strings.TrimSpace(name)
	y := extractYear(year)
	if y != "" && !strings.Contains(n, "("+y+")") && !strings.Contains(n, "（"+y+"）") {
		n = fmt.Sprintf("%s (%s)", n, y)
	}
	if season > 0 {
		return fmt.Sprintf("%s S%02d", n, season)
	}
	return n
}

func extractYear(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 4 {
		prefix := s[:4]
		if _, err := strconv.Atoi(prefix); err == nil {
			return prefix
		}
	}
	return ""
}

func normalizeTMDBImage(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/") {
		return "https://image.tmdb.org/t/p/w500" + s
	}
	return "https://image.tmdb.org/t/p/w500/" + s
}

func cleanOverviewForNotify(raw string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")), " ")
	if cleaned == "" {
		return ""
	}
	if maxRunes > 0 {
		rs := []rune(cleaned)
		if len(rs) > maxRunes {
			return strings.TrimSpace(string(rs[:maxRunes])) + "…"
		}
	}
	return cleaned
}

func buildChangeNotifyRequest(
	changes []pendingChangeItem,
	enteredCount, legacyFixedCount, releasedCount, activePendingCount int,
	cfg Config,
	now time.Time,
) pluginsdk.NotifyMessageRequest {
	// Single-show state transition: render a concise media card with backdrop/poster + overview
	// (matching MP-Go subscribeAdded style) instead of the multi-show summary table.
	if len(changes) == 1 {
		c := changes[0]
		icon := nonEmptyOr(c.Icon, "🛡️")
		title := fmt.Sprintf("%s %s · %s", icon, formatTitleYearSeason(c.Name, c.Year, c.Season), c.Action)
		link := tmdbTVURL(c.TMDBID)
		image := normalizeTMDBImage(firstNonEmpty(c.Backdrop, c.Poster))

		lines := []string{
			fmt.Sprintf("📡 状态：%s", c.Action),
			fmt.Sprintf("🔢 集数：%s", c.EpisodeChange),
		}
		if link != "" {
			lines = append(lines, fmt.Sprintf("🔗 链接：[TMDB 详情](%s)", link))
		}
		if reason := strings.Join(strings.Fields(strings.TrimSpace(c.Reason)), " "); reason != "" {
			lines = append(lines, fmt.Sprintf("📋 原因：%s", reason))
		}
		if ov := cleanOverviewForNotify(c.Overview, maxNotifyOverviewLen); ov != "" {
			lines = append(lines, fmt.Sprintf("📝 简介：%s", ov))
		}
		lines = append(lines, fmt.Sprintf("⏰ 时间：%s", now.Format("2006-01-02 15:04:05")))

		return pluginsdk.NotifyMessageRequest{
			MType: "订阅",
			Title: title,
			Text:  strings.Join(lines, "\n"),
			Image: image,
			Link:  link,
		}
	}

	// Multiple shows changed together: keep the compact dual Markdown table summary.
	var sb strings.Builder
	sb.WriteString(webui.MDTable(
		[]string{"🛡️ 新增待定", "🔄 旧P修复", "✅ 解除待定", "📌 当前待定"},
		[][]string{{
			fmt.Sprintf("**%d 部**", enteredCount),
			fmt.Sprintf("**%d 部**", legacyFixedCount),
			fmt.Sprintf("**%d 部**", releasedCount),
			fmt.Sprintf("**%d 部**", activePendingCount),
		}},
	))
	sb.WriteString("\n")
	displayItems := changes
	if len(displayItems) > 20 {
		displayItems = displayItems[:20]
	}
	displayRows := make([][]string, 0, len(displayItems))
	for _, c := range displayItems {
		titleLink := webui.MDLink(formatSubLabel(c.Name, c.Season), tmdbTVURL(c.TMDBID), 22)
		displayRows = append(displayRows, []string{
			titleLink,
			c.TableAction,
			c.TableEpisode,
			webui.MDCell(c.Reason, 32),
		})
	}
	sb.WriteString(webui.MDTable(
		[]string{"剧集", "状态变更", "总集数", "原因"},
		displayRows,
	))
	if len(changes) > 20 {
		sb.WriteString(fmt.Sprintf("\n另有 **%d** 条变更未展开，请前往插件「待定清单 / 运行记录」查看。", len(changes)-20))
	}
	sb.WriteString(fmt.Sprintf("\n⏰ %s · 规则 `≤%d集 / %d天 → %d集`",
		now.Format("2006-01-02 15:04:05"), cfg.AutoTVPendingEpisodes, cfg.AutoTVPendingDays, cfg.AutoUpdateTVPendingEpisodes))
	return pluginsdk.NotifyMessageRequest{
		MType: "订阅",
		Title: fmt.Sprintf("🛡️ 订阅助手：待定状态变更（共 %d 项）", len(changes)),
		Text:  sb.String(),
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func resolveMPAPIToken(cfg Config) string {
	if t := strings.TrimSpace(cfg.MPAPIToken); t != "" {
		return t
	}
	if t := strings.TrimSpace(os.Getenv("API_TOKEN")); t != "" {
		return t
	}
	return readEnvFileKey("/config/app.env", "API_TOKEN")
}

func resolveTMDBDomain(cfg Config) string {
	if d := strings.TrimSpace(cfg.TMDBAPIDomain); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv("TMDB_API_DOMAIN")); d != "" {
		return d
	}
	if d := readEnvFileKey("/config/app.env", "TMDB_API_DOMAIN"); d != "" {
		return d
	}
	return defaultTMDBDomain
}

func resolveTMDBAPIKey(cfg Config) string {
	if k := strings.TrimSpace(cfg.TMDBAPIKey); k != "" {
		return k
	}
	if k := strings.TrimSpace(os.Getenv("TMDB_API_KEY")); k != "" {
		return k
	}
	if k := readEnvFileKey("/config/app.env", "TMDB_API_KEY"); k != "" {
		return k
	}
	return defaultTMDBAPIKey
}

func normalizeTMDBBase(domain string) string {
	d := strings.TrimSpace(domain)
	if d == "" {
		d = defaultTMDBDomain
	}
	if !strings.HasPrefix(d, "http://") && !strings.HasPrefix(d, "https://") {
		d = "https://" + d
	}
	d = strings.TrimRight(d, "/")
	if !strings.HasSuffix(d, "/3") {
		d += "/3"
	}
	return d
}

func isTMDBBearerToken(k string) bool {
	return len(strings.TrimSpace(k)) > 40
}

func readEnvFileKey(path, key string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	prefix := key + "="
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, prefix) {
			v := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			v = strings.Trim(v, `"'`)
			return v
		}
	}
	return ""
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if strings.EqualFold(s, target) {
			return true
		}
	}
	return false
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
			return i
		}
	}
	return 0
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "[SubscribeAssistantMod] exited: %v\n", err)
		os.Exit(1)
	}
}
