package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type memKV struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newMemKV() *memKV {
	return &memKV{data: map[string][]byte{}}
}

func (m *memKV) KVGet(_ context.Context, key string, dst any) (bool, error) {
	m.mu.Lock()
	raw, ok := m.data[key]
	m.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (m *memKV) KVSet(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = raw
	m.mu.Unlock()
	return nil
}

type mockHostAPI struct {
	mu             sync.Mutex
	sites          []SiteInfo
	subs           map[int64]*SubscribeRecord
	metas          map[int64]*MediaMeta
	feeds          map[int64][]TorrentResource
	feedErrors     map[int64]error
	keywordResults map[int64][]TorrentResource
	keywordErrors  map[int64]error
	keywordCalls   map[int64]int
	globalGroups   []string
	profiles       []FilterProfileSummary
	decisions      map[int64]*DecisionSummary
	pkHandler      func(profileName string, cands []RuleTestCandidate) []RuleTestResult

	updates     []map[string]any
	forceSearch []int64
	notifies    []pluginsdk.NotifyMessageRequest
}

func newMockHostAPI() *mockHostAPI {
	return &mockHostAPI{
		sites: []SiteInfo{
			{ID: 9, Name: "观众", Domain: "audiences.me", IsActive: true, Pri: 1},
			{ID: 4, Name: "彩虹岛", Domain: "ptchdbits.co", IsActive: true, Pri: 2},
			{ID: 3, Name: "天空", Domain: "hdsky.me", IsActive: true, Pri: 3},
			{ID: 12, Name: "憨憨", Domain: "hhanclub.net", IsActive: true, Pri: 4},
			{ID: 2, Name: "馒头", Domain: "m-team.cc", IsActive: true, Pri: 5},
			{ID: 10, Name: "猫站", Domain: "pterclub.net", IsActive: true, Pri: 6},
			{ID: 8, Name: "青蛙", Domain: "qingwapt.com", IsActive: true, Pri: 7},
		},
		subs:           map[int64]*SubscribeRecord{},
		metas:          map[int64]*MediaMeta{},
		feeds:          map[int64][]TorrentResource{},
		feedErrors:     map[int64]error{},
		keywordResults: map[int64][]TorrentResource{},
		keywordErrors:  map[int64]error{},
		keywordCalls:   map[int64]int{},
		globalGroups:   []string{"前置过滤", "华语电影", "外语电影", "国产剧", "欧美剧", "日韩剧"},
		profiles: []FilterProfileSummary{
			{Name: "前置过滤", Enabled: true, IsPreFilter: true},
			{Name: "老资源最低做种", Enabled: true, IsPreFilter: true},
			{Name: "欧美剧", Enabled: true, MediaType: "电视剧", Category: "欧美剧"},
			{Name: "日韩剧", Enabled: true, MediaType: "电视剧", Category: "日韩剧"},
			{Name: "外语电影", Enabled: true, MediaType: "电影", Category: "外语电影"},
		},
		decisions: map[int64]*DecisionSummary{},
	}
}

func (m *mockHostAPI) ListSites(_ context.Context) ([]SiteInfo, error) {
	return append([]SiteInfo(nil), m.sites...), nil
}

func (m *mockHostAPI) ListSubscribes(_ context.Context) ([]*SubscribeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*SubscribeRecord, 0, len(m.subs))
	for _, s := range m.subs {
		cp := *s
		cp.Sites = append([]int64(nil), s.Sites...)
		cp.FilterGroups = append([]string(nil), s.FilterGroups...)
		cp.CompletedEpisodes = append([]int(nil), s.CompletedEpisodes...)
		out = append(out, &cp)
	}
	return out, nil
}

func (m *mockHostAPI) GetSubscribe(_ context.Context, id int64) (*SubscribeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.subs[id]; ok {
		cp := *s
		cp.Sites = append([]int64(nil), s.Sites...)
		cp.FilterGroups = append([]string(nil), s.FilterGroups...)
		return &cp, nil
	}
	return nil, nil
}

func (m *mockHostAPI) UpdateSubscribe(_ context.Context, id int64, patch map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := map[string]any{"id": id}
	for k, v := range patch {
		rec[k] = v
	}
	m.updates = append(m.updates, rec)
	if s, ok := m.subs[id]; ok {
		if rawSites, ok := patch["sites"]; ok {
			if ids, ok2 := rawSites.([]int64); ok2 {
				s.Sites = append([]int64(nil), ids...)
			}
		}
		if rawGroups, ok := patch["filter_groups"]; ok {
			if gs, ok2 := rawGroups.([]string); ok2 {
				s.FilterGroups = append([]string(nil), gs...)
			}
		}
	}
	return nil
}

func (m *mockHostAPI) ForceSearchSubscribe(_ context.Context, id int64) error {
	m.mu.Lock()
	m.forceSearch = append(m.forceSearch, id)
	m.mu.Unlock()
	return nil
}

func (m *mockHostAPI) GetSubscribeDecisions(_ context.Context, id int64) (*DecisionSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.decisions[id], nil
}

func (m *mockHostAPI) FetchSiteResources(_ context.Context, siteID int64, keyword string) ([]TorrentResource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(keyword) != "" {
		m.keywordCalls[siteID]++
		if err := m.keywordErrors[siteID]; err != nil {
			return nil, err
		}
		return append([]TorrentResource(nil), m.keywordResults[siteID]...), nil
	}
	if err := m.feedErrors[siteID]; err != nil {
		return nil, err
	}
	return append([]TorrentResource(nil), m.feeds[siteID]...), nil
}

func (m *mockHostAPI) GetSubscribeFilterRuleGroups(_ context.Context) ([]string, error) {
	return append([]string(nil), m.globalGroups...), nil
}

func (m *mockHostAPI) GetFilterProfiles(_ context.Context) ([]FilterProfileSummary, error) {
	return append([]FilterProfileSummary(nil), m.profiles...), nil
}

func (m *mockHostAPI) EvaluateRulePK(_ context.Context, profileName string, cands []RuleTestCandidate) ([]RuleTestResult, error) {
	if m.pkHandler != nil {
		return m.pkHandler(profileName, cands), nil
	}
	out := make([]RuleTestResult, len(cands))
	for i, c := range cands {
		// 默认模拟 L1 中字门禁：不含 "中字"/"CHS"/"CHT" 的生肉直接淘汰
		txt := strings.ToUpper(c.Title + " " + c.Subtitle)
		passed := strings.Contains(txt, "中字") || strings.Contains(txt, "CHS") || strings.Contains(txt, "CHT") || strings.Contains(txt, "中英")
		out[i] = RuleTestResult{Index: i, Passed: passed}
	}
	return out, nil
}

func (m *mockHostAPI) FetchMediaMeta(_ context.Context, sub *SubscribeRecord) (*MediaMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if meta, ok := m.metas[sub.ID]; ok {
		cp := *meta
		return &cp, nil
	}
	return nil, nil
}

func (m *mockHostAPI) SendNotify(_ context.Context, req pluginsdk.NotifyMessageRequest) error {
	m.mu.Lock()
	m.notifies = append(m.notifies, req)
	m.mu.Unlock()
	return nil
}

func newTestPlugin(mock *mockHostAPI, now time.Time, dryRun bool) *Plugin {
	p := NewPlugin()
	p.api = mock
	p.store = NewRouteStore(newMemKV())
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.DryRun = dryRun
	cfg.UseTorrentPubDate = false // 单测直接以模拟时钟精确验证时间推进
	cfg.MinTier1GraceMinutes = 0
	p.cfg = cfg
	cur := now
	p.nowFunc = func() time.Time { return cur }
	return p
}

func TestResolveTiers(t *testing.T) {
	mock := newMockHostAPI()
	tiers := ResolveTiers(mock.sites, DefaultConfig())
	if !sameInt64Set(tiers.Tier1IDs, []int64{9}) {
		t.Fatalf("Tier1 expected [9], got %v", tiers.Tier1IDs)
	}
	if !sameInt64Set(tiers.Tier2IDs, []int64{4, 3, 12}) {
		t.Fatalf("Tier2 expected [4,3,12], got %v", tiers.Tier2IDs)
	}
	if !sameInt64Set(tiers.Tier3IDs, []int64{2, 10, 8}) {
		t.Fatalf("Tier3 expected [2,10,8], got %v", tiers.Tier3IDs)
	}
	if !sameInt64Set(tiers.Tier2Set, []int64{9, 4, 3, 12}) {
		t.Fatalf("Tier2Set expected [9,4,3,12], got %v", tiers.Tier2Set)
	}
}

func TestChasingStrictTwoStageAndShrinkBack(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.subs[101] = &SubscribeRecord{
		ID:            101,
		Name:          "深夜食堂东京",
		Type:          "电视剧",
		Season:        intPtr(1),
		TotalEpisode:  12,
		LackEpisode:   7,
		State:         "R",
		MediaCategory: "日韩剧",
		Sites:         nil, // 初始为全站，应先被收紧至 Tier 1（观众）
		CompletedEpisodes: []int{1, 2, 3, 4},
	}
	mock.metas[101] = &MediaMeta{
		Type:         "电视剧",
		Title:        "深夜食堂东京",
		Status:       "Returning Series",
		FirstAirDate: "2026-11-20",
	}

	p := newTestPlugin(mock, t0, false)
	ctx := context.Background()

	// 1. 尚无任何他站合规资源 → 收紧至 Tier 1 (观众 id=9)，不启动倒计时
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[101].Sites, []int64{9}) {
		t.Fatalf("expected Tier1 [9], got %v", mock.subs[101].Sites)
	}

	// 2. 馒头（Tier 3）先发了无中字生肉 → 经 L1 验真拒绝，绝不启动倒计时！
	mock.feeds[2] = []TorrentResource{
		{SiteID: 2, Title: "深夜食堂东京 S01E05 1080p WEB-DL RAW", Seeders: 15},
	}
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	rec, _ := p.store.GetRoute(ctx, 101)
	if len(rec.Watches) != 0 {
		t.Fatalf("RAW torrent should not start watch timer, got %+v", rec.Watches)
	}

	// 3. t0 + 1h：馒头（Tier 3 独发，Tier 2 未出）出了带中字的合规 E05 → 启动时钟，保持 Tier 1
	t1 := t0.Add(1 * time.Hour)
	p.nowFunc = func() time.Time { return t1 }
	mock.feeds[2] = []TorrentResource{
		{SiteID: 2, Title: "深夜食堂东京 S01E05 1080p WEB-DL 中字", Seeders: 12},
	}
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[101].Sites, []int64{9}) {
		t.Fatalf("at +0h from sighting should still stay Tier1 [9], got %v", mock.subs[101].Sites)
	}

	// 4. t1 + 3h59m：未满 4h，仍在 Tier 1
	p.nowFunc = func() time.Time { return t1.Add(3*time.Hour + 59*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[101].Sites, []int64{9}) {
		t.Fatalf("before 4h should still stay Tier1 [9], got %v", mock.subs[101].Sites)
	}

	// 5. t1 + 4h01m：严格两段选项 1 → 先升至 Tier 2（观众+憨憨+彩虹岛+天空），并触发补搜！
	t2Enter := t1.Add(4*time.Hour + 1*time.Minute)
	p.nowFunc = func() time.Time { return t2Enter }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[101].Sites, []int64{9, 4, 3, 12}) {
		t.Fatalf("at 4h should escalate to Tier2 [9,4,3,12], got %v", mock.subs[101].Sites)
	}
	if len(mock.forceSearch) != 1 || mock.forceSearch[0] != 101 {
		t.Fatalf("expected force search on Tier2 upgrade, got %v", mock.forceSearch)
	}

	// 6. t2Enter + 5h59m：未满 Tier 2 的 6h 等待，仍保持 Tier 2
	p.nowFunc = func() time.Time { return t2Enter.Add(5*time.Hour + 59*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[101].Sites, []int64{9, 4, 3, 12}) {
		t.Fatalf("before 6h in Tier2 should still stay Tier2, got %v", mock.subs[101].Sites)
	}

	// 7. t2Enter + 6h01m：满 6h → 升至 Tier 3（全站 []）并触发第二次补搜！
	p.nowFunc = func() time.Time { return t2Enter.Add(6*time.Hour + 1*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if len(mock.subs[101].Sites) != 0 {
		t.Fatalf("after 4h+6h should escalate to Tier3 (all sites []), got %v", mock.subs[101].Sites)
	}
	if len(mock.forceSearch) != 2 {
		t.Fatalf("expected second force search on Tier3 upgrade, got %v", mock.forceSearch)
	}

	// 8. E05 入库完成 → 自动收回 Tier 1（观众 [9]），准备迎接 E06！
	mock.subs[101].CompletedEpisodes = append(mock.subs[101].CompletedEpisodes, 5)
	mock.subs[101].LackEpisode = 6
	mock.feeds[2] = nil
	p.nowFunc = func() time.Time { return t2Enter.Add(6*time.Hour + 20*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[101].Sites, []int64{9}) {
		t.Fatalf("after E05 completed should shrink back to Tier1 [9], got %v", mock.subs[101].Sites)
	}
}

func TestOldMediaMinSeedersPreFilterAndAutoRelax(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.subs[201] = &SubscribeRecord{
		ID:            201,
		Name:          "冷门老电影",
		Year:          "2018",
		Type:          "电影",
		State:         "R",
		MediaCategory: "外语电影",
		Sites:         []int64{9},
		FilterGroups:  nil, // 原为全局默认
	}
	mock.metas[201] = &MediaMeta{
		Type:        "电影",
		Title:       "冷门老电影",
		ReleaseDate: "2018-05-10",
		Status:      "Released",
	}

	p := newTestPlugin(mock, t0, false)
	ctx := context.Background()

	// 1. 首次巡检：判为老电影 → 放开全站 [] 并叠加「老资源最低做种」前置规则
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if len(mock.subs[201].Sites) != 0 {
		t.Fatalf("old movie should open all sites [], got %v", mock.subs[201].Sites)
	}
	if !containsString(mock.subs[201].FilterGroups, "老资源最低做种") {
		t.Fatalf("old movie should attach pre-filter 老资源最低做种, got %v", mock.subs[201].FilterGroups)
	}

	// 2. 模拟连续 2 轮搜索全部因 l1_min_seeders 淘汰且 0 选中 → 自动卸下前置规则并还原默认 []，同时触发补搜
	mock.decisions[201] = &DecisionSummary{
		Rounds: []DecisionRound{
			{
				RoundID:       "r2",
				Timestamp:     t0.Add(2 * time.Hour).Format(time.RFC3339),
				TotalFound:    3,
				SelectedCount: 0,
				Candidates: []DecisionCandidate{
					{
						Title:   "Old.Movie.2018.1080p.CHS",
						Seeders: 2,
						Outcome: "rejected_l1",
						Reason:  "当前做种数 2 低于门槛 5",
						Traces:  []FilterTraceRecord{{Layer: "L1", RuleID: "l1_min_seeders", Passed: false}},
					},
				},
			},
			{
				RoundID:       "r1",
				Timestamp:     t0.Add(1 * time.Hour).Format(time.RFC3339),
				TotalFound:    2,
				SelectedCount: 0,
				Candidates: []DecisionCandidate{
					{
						Title:   "Old.Movie.2018.1080p.CHS",
						Seeders: 1,
						Outcome: "rejected_l1",
						Reason:  "最低做种数不满足",
					},
				},
			},
		},
	}

	p.nowFunc = func() time.Time { return t0.Add(3 * time.Hour) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if containsString(mock.subs[201].FilterGroups, "老资源最低做种") || len(mock.subs[201].FilterGroups) != 0 {
		t.Fatalf("after 2 empty rounds should relax back to original [], got %v", mock.subs[201].FilterGroups)
	}
	if len(mock.forceSearch) != 1 || mock.forceSearch[0] != 201 {
		t.Fatalf("expected force search after relaxing old min seeders, got %v", mock.forceSearch)
	}
}

func TestDryRunMakesZeroWritesAndRestoreWorks(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.subs[301] = &SubscribeRecord{
		ID:            301,
		Name:          "新美剧",
		Type:          "电视剧",
		Season:        intPtr(1),
		State:         "R",
		MediaCategory: "欧美剧",
		Sites:         []int64{9, 12},
	}
	mock.metas[301] = &MediaMeta{Type: "电视剧", Title: "新美剧", Status: "Returning Series"}

	// 观察模式：完全零写操作
	p := newTestPlugin(mock, t0, true)
	ctx := context.Background()
	stats, err := p.RunTick(ctx, false)
	if err != nil {
		t.Fatalf("DryRun RunTick failed: %v", err)
	}
	if len(mock.updates) != 0 {
		t.Fatalf("DryRun must not write updates, got %d", len(mock.updates))
	}
	if stats.ChangesPlanned != 1 {
		t.Fatalf("DryRun expected 1 planned change, got %d", stats.ChangesPlanned)
	}

	// 切正式模式 → 写入 Tier 1，再一键还原回 [9, 12]
	p.cfg.DryRun = false
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("Live RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[301].Sites, []int64{9}) {
		t.Fatalf("Live mode should set Tier1 [9], got %v", mock.subs[301].Sites)
	}
	restored, err := p.RestoreAllBaselines(ctx)
	if err != nil || restored != 1 {
		t.Fatalf("RestoreAllBaselines expected 1, got %d, err=%v", restored, err)
	}
	if !sameInt64Set(mock.subs[301].Sites, []int64{9, 12}) {
		t.Fatalf("Restored sites expected [9,12], got %v", mock.subs[301].Sites)
	}
}

func TestFastNewSubscribeLockBeforeFirstSearch(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	sub := &SubscribeRecord{
		ID:            401,
		Name:          "新泰剧",
		Type:          "电视剧",
		Season:        intPtr(1),
		State:         "N",
		Date:          t0.Format("2006-01-02 15:04:05"),
		MediaCategory: "日韩剧",
		Sites:         nil,
	}
	mock.subs[401] = sub
	mock.metas[401] = &MediaMeta{Type: "电视剧", Title: "新泰剧", Status: "Returning Series"}

	p := newTestPlugin(mock, t0, false)
	p.HandleNewSubscribeFast(context.Background(), sub)
	if !sameInt64Set(mock.subs[401].Sites, []int64{9}) {
		t.Fatalf("new chasing subscribe should be locked to Tier1 [9] immediately, got %v", mock.subs[401].Sites)
	}
}

func TestTier2OnlyStaysAtTier2AndPubDateGrace(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	// 新建电影订阅（刚创建 5 分钟），而憨憨早在 6 小时前已发种
	mock.subs[501] = &SubscribeRecord{
		ID:            501,
		Name:          "最新科幻电影",
		Year:          "2026",
		Type:          "电影",
		State:         "N",
		Date:          t0.Add(-5 * time.Minute).Format("2006-01-02 15:04:05"),
		MediaCategory: "外语电影",
		Sites:         []int64{9},
	}
	mock.metas[501] = &MediaMeta{
		Type:        "电影",
		Title:       "最新科幻电影",
		ReleaseDate: "2026-11-01",
		Status:      "Released",
	}
	mock.feeds[12] = []TorrentResource{
		{
			SiteID:  12,
			Title:   "最新科幻电影 2026 2160p WEB-DL 中字",
			Seeders: 25,
			PubDate: t0.Add(-6 * time.Hour).Format("2006-01-02 15:04:05"),
		},
	}

	p := newTestPlugin(mock, t0, false)
	p.cfg.UseTorrentPubDate = true
	p.cfg.MinTier1GraceMinutes = 15
	ctx := context.Background()

	// 1. 刚创建 5 分钟，虽 pubdate 已超 4h，但仍在 15 分钟新订阅保护期内 → 保持 Tier 1 先查观众
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[501].Sites, []int64{9}) {
		t.Fatalf("during 15m new-sub grace should remain Tier1 [9], got %v", mock.subs[501].Sites)
	}

	// 2. 过 16 分钟（出保护期）→ 因 pubdate 已超 4h，立即升至 Tier 2（观众+憨憨+彩虹岛+天空）
	p.nowFunc = func() time.Time { return t0.Add(16 * time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[501].Sites, []int64{9, 4, 3, 12}) {
		t.Fatalf("after grace should escalate to Tier2 [9,4,3,12], got %v", mock.subs[501].Sites)
	}

	// 3. 再过 12 小时，因为 Tier 3 一直没出种 → 保持在 Tier 2，不无故扩至全站
	p.nowFunc = func() time.Time { return t0.Add(12 * time.Hour) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if !sameInt64Set(mock.subs[501].Sites, []int64{9, 4, 3, 12}) {
		t.Fatalf("without Tier3 sighting should stay at Tier2, got %v", mock.subs[501].Sites)
	}
}

func TestUISchemaAndActions(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.subs[601] = &SubscribeRecord{
		ID: 601, Name: "测试追新剧", Type: "电视剧", Season: intPtr(1), State: "R", MediaCategory: "国产剧",
	}
	mock.metas[601] = &MediaMeta{Type: "电视剧", Title: "测试追新剧", Status: "Returning Series"}
	p := newTestPlugin(mock, t0, true)
	ctx := context.Background()

	resp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: "POST", Action: "/run"})
	if resp == nil || resp.StatusCode != 200 {
		t.Fatalf("expected 200 on /run, got %+v", resp)
	}
	schema, err := p.UISchema(ctx)
	if err != nil || schema == nil || len(schema.KPIs) < 4 || len(schema.Tabs) < 4 {
		t.Fatalf("unexpected UISchema: err=%v schema=%+v", err, schema)
	}
}

func TestLongRunningDonghuaIgnoresOldPacksAndWideRanges(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 22, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	completed := make([]int, 250)
	for i := range completed {
		completed[i] = i + 1
	}
	mock.subs[701] = &SubscribeRecord{
		ID:                701,
		Name:              "完美世界",
		Type:              "电视剧",
		Season:            intPtr(1),
		TotalEpisode:      99,
		LackEpisode:       99,
		State:             "R",
		MediaCategory:     "国漫",
		Sites:             []int64{9},
		CompletedEpisodes: completed,
	}
	mock.metas[701] = &MediaMeta{
		Type:          "电视剧",
		Title:         "完美世界",
		OriginalTitle: "Perfect World",
		Status:        "Returning Series",
	}
	// 1. E01-E250 已全部入库 + 2023 老合集包（超过 14 天）都不应触发倒计时
	mock.feeds[2] = []TorrentResource{
		{SiteID: 2, Title: "Perfect World S01E01-E250 2021 2160p WEB-DL 中字", Seeders: 30, PubDate: t0.Format("2006-01-02 15:04:05")},
		{SiteID: 2, Title: "Perfect World S01 Complete 2021 2160p WEB-DL 中字", Seeders: 10, PubDate: t0.Add(-60 * 24 * time.Hour).Format("2006-01-02 15:04:05")},
	}

	p := newTestPlugin(mock, t0, false)
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	rec, _ := p.store.GetRoute(context.Background(), 701)
	if len(rec.Watches) != 0 {
		t.Fatalf("completed E01-E250 & old pack must not trigger watch, got %+v", rec.Watches)
	}

	// 2. 新发的第 251 集（今天发布）则必须精准命中 E251 并启动倒计时
	mock.feeds[2] = []TorrentResource{
		{SiteID: 2, Title: "Perfect World S01E251 2021 2160p WEB-DL 中字", Seeders: 15, PubDate: t0.Format("2006-01-02 15:04:05")},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	rec, _ = p.store.GetRoute(context.Background(), 701)
	if _, ok := rec.Watches["E251"]; !ok {
		t.Fatalf("expected E251 watch to be recorded, got %+v", rec.Watches)
	}
}

func TestDryRunAuditDeduplication(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 22, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.subs[801] = &SubscribeRecord{
		ID:            801,
		Name:          "测试观察去重剧",
		Type:          "电视剧",
		Season:        intPtr(1),
		TotalEpisode:  12,
		LackEpisode:   8,
		State:         "R",
		MediaCategory: "日韩剧",
		Sites:         nil, // 与 Tier1 不同，观察模式每轮都会拟议改站
	}
	mock.metas[801] = &MediaMeta{Type: "电视剧", Title: "测试观察去重剧", Status: "Returning Series"}

	p := newTestPlugin(mock, t0, true)
	ctx := context.Background()

	// 1. 首轮：记录 1 条初始拟议
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	if got := len(p.store.ReadAudit(ctx)); got != 1 {
		t.Fatalf("tick1 expected 1 audit entry, got %d", got)
	}

	// 2. 20 分钟后无新线索：必须去重，不能重复刷屏
	p.nowFunc = func() time.Time { return t0.Add(20 * time.Minute) }
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	if got := len(p.store.ReadAudit(ctx)); got != 1 {
		t.Fatalf("tick2 unchanged plan must not add audit entry, got %d", got)
	}

	// 3. 彩虹岛出了合规 E05：线索变化 → 新增 1 条记录（共 2 条）
	tSight := t0.Add(40 * time.Minute)
	p.nowFunc = func() time.Time { return tSight }
	mock.feeds[4] = []TorrentResource{
		{SiteID: 4, Title: "测试观察去重剧 S01E05 1080p WEB-DL 中字", Seeders: 10},
	}
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick3 failed: %v", err)
	}
	if got := len(p.store.ReadAudit(ctx)); got != 2 {
		t.Fatalf("tick3 new sighting expected 2 audit entries, got %d", got)
	}

	// 4. 再过 20 分钟（仅倒计时减少，未升级）：仍保持 2 条不刷屏
	p.nowFunc = func() time.Time { return tSight.Add(20 * time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("tick4 failed: %v", err)
	}
	if got := len(p.store.ReadAudit(ctx)); got != 2 {
		t.Fatalf("tick4 countdown tick must not add audit entry, got %d", got)
	}

	// 5. 满 4 小时拟升 Tier 2：梯队实质变化 → 新增第 3 条记录
	p.nowFunc = func() time.Time { return tSight.Add(4*time.Hour + 5*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("tick5 failed: %v", err)
	}
	if got := len(p.store.ReadAudit(ctx)); got != 3 {
		t.Fatalf("tick5 escalation to Tier2 expected 3 audit entries, got %d", got)
	}
}

func TestRunTickSkipsUnhealthySitesInColdProbe(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 3, 0, 0, 0, time.Local)
	mock := newMockHostAPI()

	// 天空(3)首页超时报错，憨憨(12)首页返回空（如已熔断跳过），其余站点首页返回 1 条无关资源表示健康
	mock.feedErrors[3] = errors.New("context deadline exceeded")
	unrelated := []TorrentResource{{Title: "Unrelated Movie 2026 1080p", Seeders: 10}}
	mock.feeds[4] = unrelated
	mock.feeds[2] = unrelated
	mock.feeds[10] = unrelated
	mock.feeds[8] = unrelated

	// 彩虹岛(4)首页正常，但在首条冷启动探测时突发超时，后续同轮冷启动也必须跳过它
	mock.keywordErrors[4] = errors.New("timeout")

	// 两条待冷启动追新订阅（均无已入库集）
	for _, id := range []int64{901, 902} {
		mock.subs[id] = &SubscribeRecord{
			ID:            id,
			Name:          "冷启动测试剧",
			IMDBID:        "tt9999000",
			Type:          "电视剧",
			Season:        intPtr(1),
			TotalEpisode:  12,
			LackEpisode:   12,
			State:         "R",
			MediaCategory: "欧美剧",
			Sites:         []int64{9},
		}
		mock.metas[id] = &MediaMeta{
			Type:   "电视剧",
			Title:  "冷启动测试剧",
			Status: "Returning Series",
		}
	}

	p := newTestPlugin(mock, t0, true)
	p.cfg.ColdProbeMaxPerRun = 3
	stats, err := p.RunTick(context.Background(), true)
	if err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if stats.ColdProbes != 2 {
		t.Fatalf("expected 2 cold probes, got %d", stats.ColdProbes)
	}
	if got := mock.keywordCalls[3]; got != 0 {
		t.Fatalf("feed-error site HDSky(3) must not be probed in same tick, got %d calls", got)
	}
	if got := mock.keywordCalls[12]; got != 0 {
		t.Fatalf("empty-feed site HanHan(12) must not be probed in same tick, got %d calls", got)
	}
	if got := mock.keywordCalls[4]; got != 1 {
		t.Fatalf("cold-probe-error site CHDBits(4) must be short-circuited after 1 error, got %d calls", got)
	}
	if got := mock.keywordCalls[2]; got != 2 {
		t.Fatalf("healthy site M-Team(2) expected 2 cold probe calls, got %d", got)
	}
}

func TestBuildCronJobsAvoidsTopOfHour(t *testing.T) {
	cases := []struct {
		interval int
		want     string
	}{
		{20, "12,32,52 * * * *"},
		{30, "12,42 * * * *"},
		{15, "12,27,42,57 * * * *"},
		{10, "7,17,27,37,47,57 * * * *"},
		{60, "12 */1 * * *"},
		{120, "12 */2 * * *"},
	}
	for _, tc := range cases {
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.ScanIntervalMinutes = tc.interval
		jobs := cfg.BuildCronJobs()
		if len(jobs) != 1 {
			t.Fatalf("interval=%d expected 1 cron job, got %d", tc.interval, len(jobs))
		}
		if jobs[0].Expr != tc.want {
			t.Fatalf("interval=%d expected expr %q, got %q", tc.interval, tc.want, jobs[0].Expr)
		}
	}
}
