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
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

type pkCacheEntry struct {
	passed bool
	expire int64
}

type Plugin struct {
	mu          sync.RWMutex
	runMu       sync.Mutex
	watchMu     sync.Mutex
	watchCancel context.CancelFunc
	watchDone   chan struct{}
	watchWake   chan struct{}

	host  *pluginsdk.HostClient
	api   HostAPI
	store *RouteStore

	cfg         Config
	lastRun     string
	lastSummary string
	knownSubIDs map[int64]bool
	subsSeeded  bool

	pkMu    sync.Mutex
	pkCache map[string]pkCacheEntry

	nowFunc func() time.Time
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
		cfg:         DefaultConfig(),
		store:       NewRouteStore(nil),
		watchWake:   make(chan struct{}, 1),
		knownSubIDs: map[int64]bool{},
		pkCache:     map[string]pkCacheEntry{},
		nowFunc:     time.Now,
	}
	p.api = NewMPClient(nil, p.currentConfig)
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

func (p *Plugin) recordAudit(ctx context.Context, mode string, subID int64, title, action, detail string) {
	if p.store == nil {
		return
	}
	p.store.AppendAudit(ctx, AuditEntry{
		Time:   p.now().Format("2006-01-02 15:04:05"),
		Mode:   mode,
		SubID:  subID,
		Title:  title,
		Action: action,
		Detail: detail,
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
		Binary:           "smartsiterouter",
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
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
	nextCfg := ParseConfig(DefaultConfig(), rawCfg)
	p.cfg = nextCfg
	p.mu.Unlock()

	p.startWatcherLoop()
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    nextCfg.Enabled,
		SidebarNav: p.Manifest().SidebarNav,
		CronJobs:   nextCfg.BuildCronJobs(),
	}, nil
}

func (p *Plugin) Stop(_ context.Context) error {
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

// ==================== 10s 新订阅极速监听协程 ====================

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
	timer := time.NewTimer(5 * time.Second)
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
			timer.Reset(800 * time.Millisecond)
		case <-timer.C:
			cfg := p.currentConfig()
			interval := cfg.NewSubWatchInterval
			if cfg.Enabled && interval > 0 {
				tickCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				p.runWatchTick(tickCtx)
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

func (p *Plugin) runWatchTick(ctx context.Context) {
	subs, err := p.api.ListSubscribes(ctx)
	if err != nil {
		return
	}
	cur := make(map[int64]*SubscribeRecord, len(subs))
	for _, s := range subs {
		if s != nil && s.ID > 0 {
			cur[s.ID] = s
		}
	}

	p.mu.Lock()
	seeded := p.subsSeeded
	prev := make(map[int64]bool, len(p.knownSubIDs))
	for id := range p.knownSubIDs {
		prev[id] = true
	}
	nextKnown := make(map[int64]bool, len(cur))
	for id := range cur {
		nextKnown[id] = true
	}
	p.knownSubIDs = nextKnown
	p.subsSeeded = true
	p.mu.Unlock()

	if !seeded {
		return
	}
	for id, s := range cur {
		if !prev[id] {
			detail, derr := p.api.GetSubscribe(ctx, id)
			if derr != nil || detail == nil {
				detail = s
			}
			p.HandleNewSubscribeFast(ctx, detail)
		}
	}
}

// ==================== 事件、Cron 与动作路由 ====================

func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch ev.Type {
	case pluginsdk.EventTransferComplete, pluginsdk.EventDownloadAdded:
		// 整理入库或新建下载后，异步轻量推进状态（及时把已入库单集的追新订阅收回 Tier 1）
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			_, _ = p.RunTick(bgCtx, false)
		}()
	}
	return nil
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	_, err := p.RunTick(ctx, true)
	return err
}

func (p *Plugin) saveConfigMap(ctx context.Context, raw map[string]any) error {
	nextCfg := ParseConfig(p.currentConfig(), raw)
	p.mu.Lock()
	p.cfg = nextCfg
	h := p.host
	p.mu.Unlock()
	if h != nil {
		if err := h.ConfigSave(ctx, nextCfg.ToMap()); err != nil {
			return err
		}
	}
	p.triggerWatchWake()
	return nil
}

// uiConfigMap 返回给前端 json_schema 表单的配置载荷：站点列表可用时将梯队站点与规则字段归一化为标准 multiselect 数组。
func (p *Plugin) uiConfigMap(ctx context.Context) map[string]any {
	cfg := p.currentConfig()
	m := cfg.ToMap()
	m["rule_relax_fields"] = cfg.RuleRelaxFieldList()
	if sites, err := p.api.ListSites(ctx); err == nil && len(buildSiteOptions(sites)) > 0 {
		tiers := ResolveTiers(sites, cfg)
		m["tier1_sites"] = siteOptionValuesForIDs(tiers.Tier1IDs, tiers)
		m["tier2_sites"] = siteOptionValuesForIDs(tiers.Tier2IDs, tiers)
	}
	return m
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(req.Action), "/")
	switch clean {
	case "/run", "/tick":
		stats, err := p.RunTick(ctx, true)
		if err != nil {
			return pluginsdk.Fail("扫描推进失败: " + err.Error())
		}
		msg := fmt.Sprintf("完成：纳管 %d（追新 %d / 老资源 %d），流扫描 %d 条，L1 命中 %d，站点变更 %d / 拟议 %d",
			stats.ManagedSubs, stats.ChasingSubs, stats.OldSubs, stats.FeedTorrents, stats.VerifiedMatches, stats.ChangesApplied, stats.ChangesPlanned)
		if p.currentConfig().RuleFallbackEnabled {
			msg += fmt.Sprintf("，规则降级 %d / 收回 %d / 拟议 %d", stats.RuleDegradesApplied, stats.RuleRestoresApplied, stats.RuleDegradesPlanned)
		}
		if len(stats.SkippedUnhealthySites) > 0 {
			msg += fmt.Sprintf("，健康退让 %d 站[%s]", len(stats.SkippedUnhealthySites), strings.Join(stats.SkippedUnhealthySites, ","))
		}
		return pluginsdk.OK(map[string]any{"message": msg, "stats": stats}, msg)
	case "/reconcile":
		stats, err := p.RunTick(ctx, false)
		if err != nil {
			return pluginsdk.Fail("状态推进失败: " + err.Error())
		}
		msg := fmt.Sprintf("状态推进完成：纳管 %d，站点变更 %d / 拟议 %d", stats.ManagedSubs, stats.ChangesApplied, stats.ChangesPlanned)
		if p.currentConfig().RuleFallbackEnabled {
			msg += fmt.Sprintf("，规则降级 %d / 收回 %d / 拟议 %d", stats.RuleDegradesApplied, stats.RuleRestoresApplied, stats.RuleDegradesPlanned)
		}
		return pluginsdk.OK(map[string]any{"message": msg, "stats": stats}, msg)
	case "/restore":
		cnt, err := p.RestoreAllBaselines(ctx)
		if err != nil {
			return pluginsdk.Fail("还原失败: " + err.Error())
		}
		msg := fmt.Sprintf("已还原 %d 条受管订阅的原始站点、规则组与过滤规则，并清空内部路由状态", cnt)
		return pluginsdk.OK(map[string]any{"restored": cnt, "message": msg}, msg)
	case "/restore-rules":
		cnt, err := p.RestoreAllRuleBaselines(ctx)
		if err != nil {
			return pluginsdk.Fail("还原规则失败: " + err.Error())
		}
		msg := fmt.Sprintf("已还原 %d 条订阅的原始过滤规则，并重置全部规则降级状态与连续锁定", cnt)
		return pluginsdk.OK(map[string]any{"restored": cnt, "message": msg}, msg)
	case "/override":
		var body map[string]any
		_ = json.Unmarshal(req.Body, &body)
		subID := int64(webui.AsInt(body, "sub_id", 0))
		tier := TierLevel(webui.AsInt(body, "tier", 3))
		if subID <= 0 {
			return pluginsdk.Fail("请提供有效的订阅 ID")
		}
		msg, err := p.OverrideSubscribeTier(ctx, subID, tier)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/rule-override":
		var body map[string]any
		_ = json.Unmarshal(req.Body, &body)
		subID := int64(webui.AsInt(body, "sub_id", 0))
		override := webui.AsInt(body, "override", 0)
		if subID <= 0 {
			return pluginsdk.Fail("请提供有效的订阅 ID")
		}
		msg, err := p.OverrideSubscribeRule(ctx, subID, override)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/clear-audit":
		_ = p.store.ClearAudit(ctx)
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
			return pluginsdk.OK(p.uiConfigMap(ctx), "配置已保存并生效")
		}
		return pluginsdk.OK(p.uiConfigMap(ctx))
	default:
		return pluginsdk.OK(map[string]any{"ok": true})
	}
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case clean == "/status" && r.Method == http.MethodGet:
		routes := p.store.ReadRoutes(r.Context())
		webui.WriteOK(w, map[string]any{
			"config": p.currentConfig().ToMap(),
			"routes": routes,
		}, "ok")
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
		stats, err := p.RunTick(r.Context(), true)
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, stats, "扫描推进完成")
	case clean == "/restore" && r.Method == http.MethodPost:
		cnt, err := p.RestoreAllBaselines(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"restored": cnt}, fmt.Sprintf("已还原 %d 条订阅", cnt))
	case clean == "/restore-rules" && r.Method == http.MethodPost:
		cnt, err := p.RestoreAllRuleBaselines(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"restored": cnt}, fmt.Sprintf("已还原 %d 条订阅规则", cnt))
	case clean == "/override" && r.Method == http.MethodPost:
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		subID := int64(webui.AsInt(body, "sub_id", 0))
		tier := TierLevel(webui.AsInt(body, "tier", 3))
		if subID <= 0 {
			webui.WriteErr(w, http.StatusBadRequest, "无效订阅 ID")
			return
		}
		msg, err := p.OverrideSubscribeTier(r.Context(), subID, tier)
		if err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/rule-override" && r.Method == http.MethodPost:
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		subID := int64(webui.AsInt(body, "sub_id", 0))
		override := webui.AsInt(body, "override", 0)
		if subID <= 0 {
			webui.WriteErr(w, http.StatusBadRequest, "无效订阅 ID")
			return
		}
		msg, err := p.OverrideSubscribeRule(r.Context(), subID, override)
		if err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径: "+clean)
	}
}

func intPtr(v int) *int { return &v }

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] exited: %v\n", pluginID, err)
		os.Exit(1)
	}
}
