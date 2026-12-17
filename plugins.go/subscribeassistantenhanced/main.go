package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

type subWatchSnapshot struct {
	ID          int64
	State       string
	BestVersion bool
	Sub         *SubscribeRecord
}

type Plugin struct {
	mu          sync.RWMutex
	runMu       sync.Mutex
	watchMu     sync.Mutex
	watchCancel context.CancelFunc
	watchDone   chan struct{}
	watchWake   chan struct{}

	host     *pluginsdk.HostClient
	api      HostAPI
	store    *TaskStore
	recGuard *RecognitionGuard
	timers   *TimerCoordinator

	cfg         Config
	lastRun     string
	lastSummary string
	knownSubs   map[int64]subWatchSnapshot
	subsSeeded  bool

	nowFunc     func() time.Time
	testNoDelay bool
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
	p := &Plugin{
		cfg:       DefaultConfig(),
		store:     NewTaskStore(nil),
		timers:    NewTimerCoordinator(),
		watchWake: make(chan struct{}, 1),
		knownSubs: map[int64]subWatchSnapshot{},
		nowFunc:   time.Now,
	}
	mp := NewMPClient(nil, p.currentConfig)
	p.api = mp
	p.recGuard = NewRecognitionGuard(mp, p.cfg.RecognitionGuardCacheMaxsize)
	return p
}

func (p *Plugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *Plugin) recordAudit(ctx context.Context, domain, title, action, reason string) {
	if p.store == nil {
		return
	}
	p.store.AppendAuditHistory(ctx, AuditHistoryItem{
		Time:   p.now().Format("2006-01-02 15:04:05"),
		Domain: domain,
		Title:  title,
		Action: action,
		Reason: reason,
	})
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
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		Binary:           "subscribeassistantenhanced",
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.timers.StopAll()
	p.mu.Lock()
	p.host = host
	p.store.SetBackend(host)
	if mp, ok := p.api.(*MPClient); ok {
		mp.SetHost(host)
	}
	rawCfg := req.Config
	if len(rawCfg) == 0 && host != nil {
		if loaded, err := host.ConfigGet(ctx); err == nil && len(loaded) > 0 {
			rawCfg = loaded
		}
	}
	nextCfg, needSave := ParseConfig(DefaultConfig(), rawCfg)
	p.cfg = nextCfg
	p.recGuard = NewRecognitionGuard(p.api, nextCfg.RecognitionGuardCacheMaxsize)
	p.mu.Unlock()

	if !nextCfg.SiteTotalProbeEnabled {
		clearAllSiteLeases(ctx, p.store)
	}

	// Process one-shot switches (aligned with upstream init_plugin)
	oneShotChanged := false
	if nextCfg.ResetTask {
		p.executeResetTasks(ctx, nextCfg)
		nextCfg.ResetTask = false
		oneShotChanged = true
	}
	if nextCfg.BackfillBestVersionNow {
		p.runBackfillNow(ctx, nextCfg)
		nextCfg.BackfillBestVersionNow = false
		oneShotChanged = true
	}
	runOnce := nextCfg.OnlyOnce
	if runOnce {
		nextCfg.OnlyOnce = false
		oneShotChanged = true
	}
	if needSave || oneShotChanged {
		p.mu.Lock()
		p.cfg = nextCfg
		p.mu.Unlock()
		if host != nil {
			_ = host.ConfigSave(ctx, nextCfg.ToMap())
		}
	}

	if runOnce && nextCfg.Enabled {
		go func() {
			time.Sleep(3 * time.Second)
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, _ = p.runAllChecks(bgCtx)
		}()
	}

	p.startWatcherLoop()
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    nextCfg.Enabled,
		SidebarNav: p.Manifest().SidebarNav,
		CronJobs:   nextCfg.BuildCronJobs(),
	}, nil
}

func (p *Plugin) Stop(_ context.Context) error {
	p.timers.StopAll()
	p.stopWatcherLoop()
	return nil
}

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return false, nil, nil
	}
	return true, p.Manifest().SidebarNav, cfg.BuildCronJobs()
}

// ==================== Seconds-Level Watcher (MP-Go Event Parity) ====================

func (p *Plugin) startWatcherLoop() {
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	if p.watchCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.watchCancel = cancel
	p.watchDone = done
	go p.watcherLoop(ctx, done)
}

func (p *Plugin) stopWatcherLoop() {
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
		case <-time.After(3 * time.Second):
		}
	}
}

func (p *Plugin) triggerWatchWake() {
	select {
	case p.watchWake <- struct{}{}:
	default:
	}
}

func (p *Plugin) watcherLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	// First tick shortly after start so startup never blocks
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-p.watchWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(500 * time.Millisecond)
		case <-timer.C:
			cfg := p.currentConfig()
			interval := cfg.NewSubWatchInterval
			if cfg.Enabled && interval > 0 {
				tickCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				p.runWatchTick(tickCtx, cfg)
				cancel()
			}
			nextDur := time.Duration(max(minWatchSec, interval)) * time.Second
			if !cfg.Enabled || interval == 0 {
				nextDur = 30 * time.Second
			}
			timer.Reset(nextDur)
		}
	}
}

// runWatchTick detects subscribe add/modify/complete/delete & new downloader tasks in seconds.
func (p *Plugin) runWatchTick(ctx context.Context, cfg Config) {
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return
	}
	curMap := make(map[int64]*SubscribeRecord, len(subs))
	for _, s := range subs {
		if s != nil && s.ID > 0 {
			curMap[s.ID] = s
		}
	}

	p.mu.Lock()
	seeded := p.subsSeeded
	prev := make(map[int64]subWatchSnapshot, len(p.knownSubs))
	for k, v := range p.knownSubs {
		prev[k] = v
	}
	nextKnown := make(map[int64]subWatchSnapshot, len(curMap))
	for id, s := range curMap {
		cp := *s
		nextKnown[id] = subWatchSnapshot{
			ID:          id,
			State:       strings.ToUpper(strings.TrimSpace(s.State)),
			BestVersion: s.BestVersion,
			Sub:         &cp,
		}
	}
	p.knownSubs = nextKnown
	p.subsSeeded = true
	p.mu.Unlock()

	if !seeded {
		// On cold start, check any newly-added unassessed N/R TV subscriptions immediately
		for _, s := range curMap {
			if !isTVSub(s) || s.BestVersion {
				continue
			}
			st := strings.ToUpper(strings.TrimSpace(s.State))
			if st != "N" && st != "R" {
				continue
			}
			if _, ok := p.store.GetSubscribeTask(ctx, s.ID); !ok {
				if detail, derr := p.api.GetSubscribe(ctx, s.ID); derr == nil && detail != nil {
					mi, _ := p.api.FetchMediaInfo(ctx, detail)
					p.handleSubscribeAdded(ctx, cfg, detail, mi, nil)
				}
			}
		}
		return
	}

	// 1. Detect newly added & modified subscriptions
	for id, s := range curMap {
		old, existed := prev[id]
		if !existed {
			detail, derr := p.api.GetSubscribe(ctx, id)
			if derr != nil || detail == nil {
				detail = s
			}
			if detail.BestVersion && cfg.BestVersionBackfillEnabled && isTVEpisodeBestVersionSub(detail) {
				_, _ = p.backfillExistingEpisodes(ctx, detail)
			}
			mi, _ := p.api.FetchMediaInfo(ctx, detail)
			p.handleSubscribeAdded(ctx, cfg, detail, mi, nil)
			continue
		}
		curState := strings.ToUpper(strings.TrimSpace(s.State))
		if old.State != curState {
			if old.State != "S" && curState == "S" {
				p.adoptExternalPause(ctx, s, "外部暂停")
			} else if old.State == "S" && curState != "S" {
				p.clearPauseRecord(ctx, id, false)
			}
		}
		if !old.BestVersion && s.BestVersion && cfg.BestVersionBackfillEnabled {
			if detail, derr := p.api.GetSubscribe(ctx, id); derr == nil && detail != nil && isTVEpisodeBestVersionSub(detail) {
				_, _ = p.backfillExistingEpisodes(ctx, detail)
			}
		}
	}

	// 2. Detect disappeared subscriptions (completed & archived vs deleted)
	var disappeared []*SubscribeRecord
	for id, old := range prev {
		if _, still := curMap[id]; !still && old.Sub != nil {
			disappeared = append(disappeared, old.Sub)
		}
	}
	if len(disappeared) > 0 {
		tvHist, _ := p.api.ListSubscribeHistory(ctx, MediaTypeTV, 30)
		mvHist, _ := p.api.ListSubscribeHistory(ctx, MediaTypeMovie, 30)
		allHist := append(tvHist, mvHist...)
		for _, oldSub := range disappeared {
			completed := false
			for _, h := range allHist {
				if h != nil && subIdentitySimilar(oldSub, h) {
					completed = true
					break
				}
			}
			if completed {
				mi, _ := p.api.FetchMediaInfo(ctx, oldSub)
				saveCompletionSnapshot(ctx, p.store, oldSub, mi, "", p.now())
				p.store.ClearTasks(ctx, oldSub.ID)
				p.startBestVersionOnComplete(ctx, cfg, oldSub, mi)
			} else {
				p.store.ClearTasks(ctx, oldSub.ID)
			}
		}
	}

	// 3. Seconds-level post-download check for any newly added active downloads not yet evaluated
	if cfg.SkipDeletion || cfg.RecognitionGuardMode != "off" || cfg.PendingDownloadEnabled {
		p.syncRecentDownloads(ctx, cfg, curMap)
	}
}

func subIdentitySimilar(a, b *SubscribeRecord) bool {
	if a == nil || b == nil {
		return false
	}
	if resolveSubscribeMediaType(a) != resolveSubscribeMediaType(b) {
		return false
	}
	if a.TMDBID > 0 && b.TMDBID > 0 && a.TMDBID == b.TMDBID {
		return subscribeSeasonInt(a) == subscribeSeasonInt(b)
	}
	return strings.EqualFold(strings.TrimSpace(a.Name), strings.TrimSpace(b.Name)) && subscribeSeasonInt(a) == subscribeSeasonInt(b)
}

func (p *Plugin) syncRecentDownloads(ctx context.Context, cfg Config, activeSubs map[int64]*SubscribeRecord) {
	if len(activeSubs) == 0 {
		return
	}
	torrents := p.store.ReadTorrents(ctx)
	dlSnaps, _ := p.api.ListDownloadersSnapshot(ctx)
	dlHists, _ := p.api.ListDownloadHistory(ctx, 30)
	histByHash := map[string]DownloadHistoryRow{}
	for _, r := range dlHists {
		if nh := strings.ToLower(strings.TrimSpace(r.DownloadHash)); nh != "" {
			histByHash[nh] = r
		}
	}

	for dlName, list := range dlSnaps {
		for _, t := range list {
			if t.Completed {
				continue
			}
			existing, tracked := torrents[t.Hash]
			if tracked && existing.PostCheckEvaluated {
				continue
			}
			// Match torrent to active subscription via download history or title
			var matchedSub *SubscribeRecord
			var histRow DownloadHistoryRow
			if r, ok := histByHash[t.Hash]; ok {
				histRow = r
				for _, s := range activeSubs {
					if (s.TMDBID > 0 && r.TMDBID == s.TMDBID) || strings.EqualFold(strings.TrimSpace(r.Title), strings.TrimSpace(s.Name)) {
						matchedSub = s
						break
					}
				}
			}
			if matchedSub == nil && tracked && existing.SubscribeID > 0 {
				matchedSub = activeSubs[existing.SubscribeID]
			}
			if matchedSub == nil {
				continue
			}
			if !tracked {
				eps := parseHistoryEpisodes(histRow.Episodes)
				if len(eps) == 0 {
					eps = parseTitleEpisodes(firstNonEmpty(histRow.TorrentName, t.Title))
				}
				p.registerDownloadAdded(ctx, cfg, matchedSub, t.Hash, dlName,
					firstNonEmpty(histRow.TorrentName, t.Title), histRow.TorrentDesc, "", "", "", eps)
				p.handleDownloadAddedResume(ctx, cfg, matchedSub)
				p.handleDownloadStageHistoryCleanup(ctx, cfg, matchedSub, firstNonEmpty(histRow.TorrentName, t.Title), eps)
				if refreshed, ok := p.store.ReadTorrents(ctx)[t.Hash]; ok {
					existing = refreshed
				}
			}
			if !existing.PostCheckEvaluated {
				p.postCheckNewDownload(ctx, cfg, matchedSub, existing)
			}
		}
	}
}

// ==================== Events & Remote Commands ====================

func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch ev.Type {
	case pluginsdk.EventDownloadAdded:
		hash := strings.ToLower(strings.TrimSpace(fmt.Sprint(ev.Payload["download_hash"])))
		if hash == "<nil>" {
			hash = ""
		}
		dlName := strings.TrimSpace(fmt.Sprint(ev.Payload["downloader"]))
		if dlName == "<nil>" {
			dlName = ""
		}
		title := strings.TrimSpace(fmt.Sprint(ev.Payload["title"]))
		if title == "<nil>" {
			title = ""
		}
		subID := toInt64Any(ev.Payload["subscribe_id"])
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			if subID > 0 {
				if sub, err := p.api.GetSubscribe(bgCtx, subID); err == nil && sub != nil {
					eps := parseTitleEpisodes(title)
					if cfg.PendingDownloadEnabled || cfg.DownloadMonitorEnabled {
						p.registerDownloadAdded(bgCtx, cfg, sub, hash, dlName, title, "", "", "", "", eps)
					}
					p.handleDownloadAddedResume(bgCtx, cfg, sub)
					p.handleDownloadStageHistoryCleanup(bgCtx, cfg, sub, title, eps)
					if task, ok := p.store.ReadTorrents(bgCtx)[hash]; ok && !task.PostCheckEvaluated {
						p.postCheckNewDownload(bgCtx, cfg, sub, task)
					}
					return
				}
			}
			p.triggerWatchWake()
		}()

	case pluginsdk.EventSubscribeMatched:
		subID := toInt64Any(ev.Payload["subscribe_id"])
		if subID > 0 {
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				if sub, err := p.api.GetSubscribe(bgCtx, subID); err == nil && sub != nil {
					p.handleMetaCheckSubscription(bgCtx, cfg, sub)
				}
			}()
		} else {
			p.triggerWatchWake()
		}

	case pluginsdk.EventTransferComplete:
		tmdbID := int(toInt64Any(ev.Payload["tmdb_id"]))
		mediaType := strings.TrimSpace(fmt.Sprint(ev.Payload["media_type"]))
		if mediaType == "<nil>" {
			mediaType = ""
		}
		destPath := strings.TrimSpace(fmt.Sprint(ev.Payload["dest_path"]))
		if destPath == "<nil>" {
			destPath = ""
		}
		var seasonPtr, epPtr *int
		if v, ok := ev.Payload["season"]; ok && v != nil {
			n := int(toInt64Any(v))
			seasonPtr = &n
		}
		if v, ok := ev.Payload["episode"]; ok && v != nil {
			n := int(toInt64Any(v))
			if n > 0 {
				epPtr = &n
			}
		}
		dlHash := strings.ToLower(strings.TrimSpace(fmt.Sprint(ev.Payload["download_hash"])))
		if dlHash == "<nil>" {
			dlHash = ""
		}
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			// Stage 2 cleanup of old library dest files
			p.handleTransferStageHistoryCleanup(bgCtx, cfg, tmdbID, mediaType, seasonPtr, epPtr, destPath)

			// Clear download_pending & check airing_gap / episode_to_full
			var subID int64
			if dlHash != "" {
				if tt, ok := p.store.ReadTorrents(bgCtx)[dlHash]; ok {
					subID = tt.SubscribeID
				}
				if subID > 0 {
					p.clearDownloadPendingHash(bgCtx, cfg, subID, dlHash)
				}
			}
			if subID <= 0 && tmdbID > 0 {
				if subs, err := p.api.ListAllSubscribes(bgCtx); err == nil {
					for _, s := range subs {
						if s.TMDBID == tmdbID && (seasonPtr == nil || subscribeSeasonInt(s) == *seasonPtr) {
							subID = s.ID
							break
						}
					}
				}
			}
			if subID > 0 {
				p.handleLibraryUpdated(bgCtx, cfg, subID)
				if sub, err := p.api.GetSubscribe(bgCtx, subID); err == nil && sub != nil {
					p.convertEpisodeBestVersionToFullIfReady(bgCtx, cfg, sub, "TransferComplete")
				}
			}
		}()

	case pluginsdk.EventMessageAction:
		p.handleMessageActionCommand(ctx, cfg, ev.Payload)
	}
	return nil
}

// handleMessageActionCommand supports `/subscribe_toggle <id|name>` remote command.
func (p *Plugin) handleMessageActionCommand(ctx context.Context, cfg Config, payload map[string]any) {
	if payload == nil {
		return
	}
	rawCmd := strings.TrimSpace(firstNonEmpty(
		strFromAny(payload["text"]),
		strFromAny(payload["command"]),
		strFromAny(payload["action"]),
	))
	argStr := strings.TrimSpace(strFromAny(payload["arg_str"]))
	if strings.HasPrefix(strings.ToLower(rawCmd), "/subscribe_toggle") {
		if argStr == "" {
			argStr = strings.TrimSpace(strings.TrimPrefix(rawCmd, "/subscribe_toggle"))
		}
	} else if !strings.EqualFold(rawCmd, "subscribe_toggle") {
		return
	}
	reply := p.executeSubscribeToggleCommand(ctx, cfg, argStr)
	if reply != "" {
		_ = p.api.SendNotify(ctx, pluginsdk.NotifyMessageRequest{
			MType:   "订阅",
			Title:   reply,
			UserID:  strFromAny(payload["user"]),
			Channel: strFromAny(payload["channel"]),
		})
	}
}

func (p *Plugin) executeSubscribeToggleCommand(ctx context.Context, cfg Config, keyword string) string {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return "未能获取到订阅信息"
	}
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "读取订阅列表失败：" + err.Error()
	}
	var matched []*SubscribeRecord
	if id, err := strconv.ParseInt(keyword, 10, 64); err == nil && id > 0 {
		for _, s := range subs {
			if s.ID == id {
				matched = append(matched, s)
			}
		}
	} else {
		for _, s := range subs {
			if s.Name == keyword {
				matched = append(matched, s)
			}
		}
	}
	if len(matched) == 0 {
		return "没有找到符合要求的订阅"
	}
	if len(matched) > 1 {
		lines := make([]string, 0, len(matched))
		for _, s := range matched {
			lines = append(lines, fmt.Sprintf("%d. %s", s.ID, s.Name))
		}
		return "回复对应指令切换订阅状态：/subscribe_toggle [id]\n" + strings.Join(lines, "\n")
	}
	res := p.toggleSubscribeByCommand(ctx, cfg, matched[0])
	if res.State == "S" {
		return fmt.Sprintf("%s 已禁用", formatSubscribe(matched[0]))
	}
	return fmt.Sprintf("%s 已启用", formatSubscribe(matched[0]))
}

// ==================== Scheduled Jobs & Orchestration ====================

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch jobID {
	case "SubscribeAssistantEnhanced_meta_check":
		_, err := p.runMetaCheck(ctx)
		return err
	case "SubscribeAssistantEnhanced_download":
		_, err := p.runDownloadCheck(ctx)
		return err
	case "SubscribeAssistantEnhanced_best_version":
		_, err := p.runBestVersionJob(ctx)
		return err
	case "SubscribeAssistantEnhanced_verify":
		_, err := p.runVerifyJob(ctx)
		return err
	case "SubscribeAssistantEnhanced_common_check":
		_, err := p.runCommonCheck(ctx)
		return err
	default:
		_, err := p.runAllChecks(ctx)
		return err
	}
}

func (p *Plugin) runAllChecks(ctx context.Context) (string, error) {
	cfg := p.currentConfig()
	m1, _ := p.runMetaCheck(ctx)
	m2, _ := p.runDownloadCheck(ctx)
	m3, _ := p.runBestVersionJob(ctx)
	m4 := ""
	if cfg.VerifyEnabled {
		m4, _ = p.runVerifyJob(ctx)
	}
	m5, _ := p.runCommonCheck(ctx)
	parts := []string{m1, m2}
	if m3 != "" {
		parts = append(parts, m3)
	}
	if m4 != "" {
		parts = append(parts, m4)
	}
	parts = append(parts, m5)
	summary := strings.Join(parts, "；")
	p.setLastRun(summary)
	return summary, nil
}

func (p *Plugin) runMetaCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "", err
	}
	// Prune KV entries for deleted/archived subscriptions
	activeIDs := map[string]bool{}
	for _, s := range subs {
		activeIDs[strconv.FormatInt(s.ID, 10)] = true
	}
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		changed := false
		for k := range m {
			if !activeIDs[k] {
				delete(m, k)
				changed = true
			}
		}
		return changed
	})

	// Use bounded 6-worker concurrency so 160+ subscriptions finish well under MP-Go's 60s action timeout.
	type checkItem struct {
		sub *SubscribeRecord
	}
	workCh := make(chan checkItem, len(subs))
	for _, s := range subs {
		if resolveSubscribeMediaType(s) == MediaTypeUnknown {
			continue
		}
		if !cfg.PauseEnhancedEnabled && (!isTVSub(s) || isFullBestVersionSub(s)) && !strings.EqualFold(s.State, "S") && !strings.EqualFold(s.State, "P") {
			continue
		}
		workCh <- checkItem{sub: s}
	}
	close(workCh)

	var (
		wg        sync.WaitGroup
		countMu   sync.Mutex
		checked   int
		changed   int
		workers   = 6
	)
	if len(subs) < workers {
		workers = max(1, len(subs))
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range workCh {
				if ctx.Err() != nil {
					return
				}
				detail, derr := p.api.GetSubscribe(ctx, item.sub.ID)
				if derr != nil || detail == nil {
					detail = item.sub
				}
				res := p.handleMetaCheckSubscription(ctx, cfg, detail)
				countMu.Lock()
				checked++
				if res.Changed {
					changed++
				}
				countMu.Unlock()
			}
		}()
	}
	wg.Wait()
	msg := fmt.Sprintf("元数据巡检 %d 项（变更 %d）", checked, changed)
	p.setLastRun(msg)
	return msg, nil
}

func (p *Plugin) runDownloadCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	if !cfg.PendingDownloadEnabled && !cfg.DownloadMonitorEnabled {
		return "下载监控与下载待定均已关闭", nil
	}
	checked, deleted, doneClean := p.runDownloadTimeoutCheck(ctx, cfg)
	msg := fmt.Sprintf("下载巡检 %d 任务（删除 %d，完成清理 %d）", checked, deleted, doneClean)
	p.setLastRun(msg)
	return msg, nil
}

func (p *Plugin) runBestVersionJob(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	if cfg.BestVersionType == "no" {
		return "", nil
	}
	checked, converted, completed := p.runBestVersionCheck(ctx, cfg)
	msg := fmt.Sprintf("洗版巡检 %d 项（转全集 %d，超时完成 %d）", checked, converted, completed)
	p.setLastRun(msg)
	return msg, nil
}

func (p *Plugin) runVerifyJob(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	checked, rebuilt := p.runCompletionVerifyAll(ctx, cfg)
	msg := fmt.Sprintf("自动纠错复核 %d 快照（重建 %d）", checked, rebuilt)
	p.setLastRun(msg)
	return msg, nil
}

// runCommonCheck executes all 8 isolated upstream common-check sub-tasks in exact sequence.
func (p *Plugin) runCommonCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	now := p.now()

	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "", err
	}
	subByID := map[int64]*SubscribeRecord{}
	for _, s := range subs {
		subByID[s.ID] = s
	}

	// 1. 待定释放 (run_pending_release) + orphan blocks GC (bounded 6-worker concurrency)
	released := 0
	var relCandidates []*SubscribeRecord
	for _, s := range subs {
		if resolveSubscribeMediaType(s) == MediaTypeUnknown {
			continue
		}
		if !p.hasActivePendingSources(ctx, s.ID) && !strings.EqualFold(s.State, "P") {
			continue
		}
		relCandidates = append(relCandidates, s)
	}
	if len(relCandidates) > 0 {
		relCh := make(chan *SubscribeRecord, len(relCandidates))
		for _, s := range relCandidates {
			relCh <- s
		}
		close(relCh)
		var rwg sync.WaitGroup
		var rmu sync.Mutex
		for i := 0; i < min(6, len(relCandidates)); i++ {
			rwg.Add(1)
			go func() {
				defer rwg.Done()
				for s := range relCh {
					if ctx.Err() != nil {
						return
					}
					_ = p.hasActiveDownloads(ctx, s.ID)
					mi, _ := p.api.FetchMediaInfo(ctx, s)
					sources := p.activePendingSources(ctx, s.ID)
					for _, src := range []string{PendingSourceJudge, PendingSourceGuard} {
						if _, ok := sources[src]; ok {
							if p.checkPendingExit(ctx, cfg, s, mi, nil, src) {
								rmu.Lock()
								released++
								rmu.Unlock()
							}
						}
					}
				}
			}()
		}
		rwg.Wait()
	}
	for sid := range p.store.ReadBlocks(ctx) {
		id, _ := strconv.ParseInt(sid, 10, 64)
		sub := subByID[id]
		sources := p.activePendingSources(ctx, id)
		if sub == nil || len(sources) == 0 || sources[PendingSourceGuard].Since == 0 {
			clearObservation(ctx, p.store, id)
			clearReleaseToken(ctx, p.store, id)
		}
	}

	// 2. 待定状态一致性检查 (run_pending_state_reconcile)
	reconciled := 0
	for _, s := range subs {
		if resolveSubscribeMediaType(s) == MediaTypeUnknown {
			continue
		}
		task, hasTask := p.store.GetSubscribeTask(ctx, s.ID)
		if (strings.EqualFold(s.State, "P") || (hasTask && task.State == "P")) &&
			!p.hasActiveDownloads(ctx, s.ID) && !p.hasActivePendingSources(ctx, s.ID) {
			if ok, _ := p.clearAllOwnedPending(ctx, cfg, s, "待定状态一致性检查", 0); ok {
				clearObservation(ctx, p.store, s.ID)
				clearReleaseToken(ctx, p.store, s.ID)
				reconciled++
			}
		}
	}

	// 3. 无下载处理 (run_no_download_check) — only query TMDB when actions are configured
	noDLHandled := 0
	if len(cfg.NoDownloadActions) > 0 && (cfg.MovieNoDownloadDays > 0 || cfg.TVNoDownloadDays > 0) {
		for _, s := range subs {
			st := strings.ToUpper(strings.TrimSpace(s.State))
			if (st != "N" && st != "R" && st != "P") || resolveSubscribeMediaType(s) == MediaTypeUnknown {
				continue
			}
			mi, _ := p.api.FetchMediaInfo(ctx, s)
			lastDL := p.findLastDownloadDate(ctx, s)
			dec := evaluateNoDownloadPolicy(s, mi, lastDL, cfg, todayDate(now))
			if dec == nil {
				continue
			}
			switch dec.Action {
			case "pause":
				changed, err := p.pauseSubscribe(ctx, cfg, s, mi, PauseRecord{Reason: PauseReasonNoDownload, Detail: dec.Reason}, false)
				if err != nil || !changed {
					continue
				}
				p.store.ClearTasksForPause(ctx, s.ID)
			case "complete":
				_ = p.api.ArchiveSubscribeHistory(ctx, s)
				_ = p.api.DeleteSubscribe(ctx, s.ID)
				p.store.ClearTasks(ctx, s.ID)
			case "delete":
				_ = p.api.DeleteSubscribe(ctx, s.ID)
				p.store.ClearTasks(ctx, s.ID)
			}
			noDLHandled++
			p.recordAudit(ctx, "无下载处理", formatSubscribe(s), "标记"+dec.Action, dec.Reason)
			if cfg.Notify {
				p.notifyNoDownload(ctx, s, mi, dec)
			}
		}
	}

	// 4. 暂停订阅低频补搜 (run_paused_probe_check)
	probed := p.runPausedProbeCheck(ctx, cfg)

	// 5. 站点证据采样 (run_site_evidence_scan)
	siteScanned := 0
	if cfg.SiteTotalProbeEnabled || cfg.SiteCompletionEvidenceEnable {
		for _, s := range subs {
			task, _ := p.store.GetSubscribeTask(ctx, s.ID)
			if !eligibleSiteEvidenceSubscribe(s, &task) {
				continue
			}
			decSum, _ := p.api.GetSubscribeDecisions(ctx, s.ID)
			var cands []DecisionCandidateBrief
			if decSum != nil {
				for _, r := range decSum.Rounds {
					cands = append(cands, r.Candidates...)
				}
			}
			if len(cands) == 0 {
				continue
			}
			targetTotal := s.TotalEpisode
			if task.LockedTotal > 0 && s.TotalEpisode == task.LockedTotal && task.TMDBEpisodes > 0 {
				targetTotal = task.TMDBEpisodes
			}
			snap := classifySiteCandidates(s, cands, targetTotal, now)
			saveSiteEvidenceSnapshot(ctx, p.store, s, snap)
			siteScanned++
		}
	}

	// 6. 删除记录清理
	if cfg.DownloadMonitorEnabled {
		cleanupExpiredDeletes(ctx, p.store, cfg.DeleteRecordRetentionHours, now)
	}
	// 7. 完成快照清理
	cleanupExpiredSnapshots(ctx, p.store, cfg.VerifyRetentionDays, now)
	// 8. 订阅清理事务快照清理 (36h TTL)
	cleanupExpiredHistorySnapshots(ctx, p.store, now)

	msg := fmt.Sprintf("通用巡检完成：释放待定 %d，对账 %d，无下载处理 %d，补搜排程 %d，站点采样 %d",
		released, reconciled, noDLHandled, probed, siteScanned)
	p.setLastRun(msg)
	return msg, nil
}

func (p *Plugin) executeResetTasks(ctx context.Context, cfg Config) string {
	p.timers.StopAll()
	pRestored, sRestored := p.restoreOwnedStatesBeforeReset(ctx, cfg)
	p.store.ResetAllDomainBuckets(ctx)
	if (pRestored > 0 || sRestored > 0) && cfg.Notify {
		p.notifyMaintenanceReset(ctx, pRestored, sRestored)
	}
	msg := fmt.Sprintf("已重置全部任务数据（恢复待定 %d、恢复自动暂停 %d）", pRestored, sRestored)
	p.recordAudit(ctx, "维护", "重置任务数据", "已完成", msg)
	return msg
}

func (p *Plugin) resetAllPendingAction(ctx context.Context) (string, error) {
	cfg := p.currentConfig()
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "", err
	}
	count := 0
	for _, s := range subs {
		if p.hasActivePendingSources(ctx, s.ID) || strings.EqualFold(s.State, "P") || hasPendingNoteTag(s.UserNote) {
			if ok, _ := p.clearAllOwnedPending(ctx, cfg, s, "手动释放全部待定", 0); ok {
				clearObservation(ctx, p.store, s.ID)
				clearReleaseToken(ctx, p.store, s.ID)
				count++
			}
		}
	}
	msg := fmt.Sprintf("已释放 %d 个待定保护订阅", count)
	p.recordAudit(ctx, "维护", "手动释放待定", "已完成", msg)
	return msg, nil
}

func (p *Plugin) buildSummaryPayload(ctx context.Context) map[string]any {
	cfg := p.currentConfig()
	subs := p.store.ReadSubscribes(ctx)
	pendingCnt := 0
	for _, t := range subs {
		if t.State == "P" || len(normalizePendingSources(t)) > 0 {
			pendingCnt++
		}
	}
	torrents := p.store.ReadTorrents(ctx)
	return map[string]any{
		"domains": map[string]any{
			"完结守卫模式": cfg.CompletionGuardMode,
			"待定增强":   cfg.PendingEnhancedEnabled,
			"暂停优化":   cfg.PauseEnhancedEnabled,
			"自动洗版":   cfg.BestVersionType != "no",
			"下载管理":   cfg.DownloadMonitorEnabled,
			"完成后验证":  cfg.VerifyEnabled,
			"站点集数探测": cfg.SiteTotalProbeEnabled,
			"站点完结信号": cfg.SiteCompletionEvidenceEnable,
			"识别增强":   cfg.RecognitionGuardMode,
		},
		"pending_count":      pendingCnt,
		"monitored_torrents": len(torrents),
	}
}

func (p *Plugin) saveConfigMap(ctx context.Context, body map[string]any) error {
	p.mu.Lock()
	nextCfg, _ := ParseConfig(p.cfg, body)
	p.cfg = nextCfg
	p.recGuard = NewRecognitionGuard(p.api, nextCfg.RecognitionGuardCacheMaxsize)
	host := p.host
	p.mu.Unlock()

	if !nextCfg.SiteTotalProbeEnabled {
		clearAllSiteLeases(ctx, p.store)
	}
	if nextCfg.ResetTask {
		p.executeResetTasks(ctx, nextCfg)
		nextCfg.ResetTask = false
	}
	if nextCfg.BackfillBestVersionNow {
		p.runBackfillNow(ctx, nextCfg)
		nextCfg.BackfillBestVersionNow = false
	}
	runOnce := nextCfg.OnlyOnce
	if runOnce {
		nextCfg.OnlyOnce = false
	}
	p.mu.Lock()
	p.cfg = nextCfg
	cfgMap := nextCfg.ToMap()
	p.mu.Unlock()

	p.triggerWatchWake()
	if runOnce && nextCfg.Enabled {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, _ = p.runAllChecks(bgCtx)
		}()
	}
	if host != nil {
		return host.ConfigSave(ctx, cfgMap)
	}
	return nil
}

func (p *Plugin) setLastRun(summary string) {
	p.mu.Lock()
	p.lastRun = p.now().Format("01-02 15:04:05")
	p.lastSummary = summary
	p.mu.Unlock()
}

// ==================== Action & HTTP Proxy Handlers ====================

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/summary":
		return pluginsdk.OK(p.buildSummaryPayload(ctx))
	case "/run":
		msg, err := p.runAllChecks(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/meta-check":
		msg, err := p.runMetaCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/download-check":
		msg, err := p.runDownloadCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/common-check":
		msg, err := p.runCommonCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/best-version-check":
		msg, err := p.runBestVersionJob(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/verify-check":
		msg, err := p.runVerifyJob(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/backfill":
		sc, up, sk, fl := p.runBackfillNow(ctx, p.currentConfig())
		msg := fmt.Sprintf("存量回填完成：扫描 %d、更新 %d、跳过 %d、补写 %d 集", sc, up, sk, fl)
		return pluginsdk.OK(map[string]any{"message": msg, "scanned": sc, "updated": up, "skipped": sk, "filled": fl}, msg)
	case "/reset-pending":
		msg, err := p.resetAllPendingAction(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/reset-tasks":
		msg := p.executeResetTasks(ctx, p.currentConfig())
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/toggle":
		var body struct {
			Keyword string `json:"keyword"`
		}
		_ = req.DecodeJSON(&body)
		msg := p.executeSubscribeToggleCommand(ctx, p.currentConfig(), body.Keyword)
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/clear":
		p.store.ClearAuditHistory(ctx)
		return pluginsdk.OK(nil, "已清空运行记录")
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			var body map[string]any
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return pluginsdk.Fail("无效 JSON")
			}
			if err := p.saveConfigMap(ctx, body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			return pluginsdk.OK(p.currentConfig().ToMap(), "配置已保存并生效")
		}
		return pluginsdk.OK(p.currentConfig().ToMap())
	default:
		return pluginsdk.OK(map[string]any{"ok": true})
	}
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case clean == "/summary" && r.Method == http.MethodGet:
		webui.WriteOK(w, p.buildSummaryPayload(r.Context()), "ok")
	case clean == "/config" && r.Method == http.MethodGet:
		webui.WriteOK(w, p.currentConfig().ToMap(), "ok")
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := p.saveConfigMap(r.Context(), body); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, p.currentConfig().ToMap(), "配置已保存")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.runAllChecks(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/toggle" && r.Method == http.MethodPost:
		var body struct {
			Keyword string `json:"keyword"`
		}
		_ = webui.DecodeBody(r, &body)
		msg := p.executeSubscribeToggleCommand(r.Context(), p.currentConfig(), body.Keyword)
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func toInt64Any(v any) int64 {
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

func strFromAny(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] exited: %v\n", pluginID, err)
		os.Exit(1)
	}
}
