package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
	siteStats      []SiteStatistic
	siteStatsErr   error
	subs           map[int64]*SubscribeRecord
	metas          map[int64]*MediaMeta
	feeds          map[int64][]TorrentResource
	feedErrors     map[int64]error
	feedCalls      map[int64]int
	keywordResults map[int64][]TorrentResource
	keywordErrors  map[int64]error
	keywordCalls   map[int64]int
	globalGroups   []string
	profiles       []FilterProfileSummary
	catRules       []SubscribeCategoryRuleSummary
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
		feedCalls:      map[int64]int{},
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

func (m *mockHostAPI) GetSiteStatistics(_ context.Context) ([]SiteStatistic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.siteStatsErr != nil {
		return nil, m.siteStatsErr
	}
	return append([]SiteStatistic(nil), m.siteStats...), nil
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
		if v, ok := patch["resolution"].(string); ok {
			s.Resolution = v
		}
		if v, ok := patch["quality"].(string); ok {
			s.Quality = v
		}
		if v, ok := patch["effect"].(string); ok {
			s.Effect = v
		}
		if v, ok := patch["include"].(string); ok {
			s.Include = v
		}
		if v, ok := patch["exclude"].(string); ok {
			s.Exclude = v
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
	m.feedCalls[siteID]++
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

func (m *mockHostAPI) GetSubscribeCategoryRules(_ context.Context) ([]SubscribeCategoryRuleSummary, error) {
	return append([]SubscribeCategoryRuleSummary(nil), m.catRules...), nil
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
	p.cfg.Tier1WaitHours = 4
	p.cfg.Tier2WaitHours = 6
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
	p.cfg.Tier1WaitHours = 4
	p.cfg.Tier2WaitHours = 6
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

	// 5. 满 2 小时拟升 Tier 2：梯队实质变化 → 新增第 3 条记录
	p.nowFunc = func() time.Time { return tSight.Add(2*time.Hour + 5*time.Minute) }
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

	// 两条新建 24h 内的待冷启动追新订阅（均无已入库集）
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
			Date:          t0.Add(-2 * time.Hour).Format("2006-01-02 15:04:05"),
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

func TestYearOnlyReleaseDateNotMisclassifiedAsOldMovie(t *testing.T) {
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.Local)
	cfg := DefaultConfig() // OldMovieDays = 365

	// 1. 仅 4 位年份 "2026"（豆瓣无精确日期）不得解析为 2026-01-01 误判老电影
	sub2026 := &SubscribeRecord{ID: 1271, Name: "凝脂手", Year: "2026", Type: "电影"}
	meta2026 := &MediaMeta{Type: "电影", Title: "凝脂手", ReleaseDate: "2026"}
	if mode, reason := ClassifySubscribeMode(sub2026, meta2026, cfg, now); mode != ModeChasing {
		t.Fatalf("2026 year-only movie must be chasing, got %s (%s)", mode, reason)
	}

	// 2. 2026 年上半年上映（距今 300 天 < 365 天）院线片仍应保持 chasing，避免蓝光首发被 min_seeders 拦截
	subEarly2026 := &SubscribeRecord{ID: 504, Name: "夜王", Year: "2026", Type: "电影"}
	metaEarly2026 := &MediaMeta{Type: "电影", Title: "夜王", ReleaseDate: "2026-02-14"}
	if mode, reason := ClassifySubscribeMode(subEarly2026, metaEarly2026, cfg, now); mode != ModeChasing {
		t.Fatalf("movie released 309d ago (<365d) must stay chasing, got %s (%s)", mode, reason)
	}

	// 3. 上映超 365 天（2025-10-01）电影才判老电影
	subOld := &SubscribeRecord{ID: 610, Name: "东京出租车", Year: "2025", Type: "电影"}
	metaOld := &MediaMeta{Type: "电影", Title: "东京出租车", ReleaseDate: "2025-10-01"}
	if mode, reason := ClassifySubscribeMode(subOld, metaOld, cfg, now); mode != ModeOld {
		t.Fatalf("movie released >365d ago should be old, got %s (%s)", mode, reason)
	}
}

func TestColdProbeOnlyRunsOnceWithin24hOfCreation(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	unrelated := []TorrentResource{{Title: "Unrelated 2026 1080p", Seeders: 10}}
	for _, sid := range []int64{4, 3, 12, 2, 10, 8} {
		mock.feeds[sid] = unrelated
	}
	// 老待映电影订阅（建订已 5 天）：不得触发冷启动探测
	mock.subs[1047] = &SubscribeRecord{
		ID: 1047, Name: "复仇者联盟5", Type: "电影", State: "R", MediaCategory: "外语电影",
		Date: t0.Add(-5 * 24 * time.Hour).Format("2006-01-02 15:04:05"), Sites: []int64{9},
	}
	mock.metas[1047] = &MediaMeta{Type: "电影", Title: "复仇者联盟5", ReleaseDate: "2026-12-15"}

	// 新建 1 小时内的电影订阅：只应冷探 1 次，之后再跑绝不复探
	mock.subs[1680] = &SubscribeRecord{
		ID: 1680, Name: "今日新片", Type: "电影", State: "R", MediaCategory: "外语电影",
		Date: t0.Add(-1 * time.Hour).Format("2006-01-02 15:04:05"), Sites: []int64{9},
	}
	mock.metas[1680] = &MediaMeta{Type: "电影", Title: "今日新片", ReleaseDate: "2026-12-19"}

	p := newTestPlugin(mock, t0, true)
	ctx := context.Background()

	st1, err := p.RunTick(ctx, true)
	if err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	if st1.ColdProbes != 1 {
		t.Fatalf("expected only new sub (1680) cold probed once, got %d", st1.ColdProbes)
	}

	// 4 小时后再跑：新订已探过一次，老订超 24h，必须 0 冷探
	p.nowFunc = func() time.Time { return t0.Add(4 * time.Hour) }
	st2, err := p.RunTick(ctx, true)
	if err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	if st2.ColdProbes != 0 {
		t.Fatalf("second tick must run 0 cold probes, got %d", st2.ColdProbes)
	}
}

func TestSubscribeCategoryRulesMergedIntoFilter(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.catRules = []SubscribeCategoryRuleSummary{
		{
			Type:       "电视剧",
			Categories: []string{"国产剧"},
			Resolution: "4K|2160p|x2160",
			Exclude:    `(?i)\b(?:HDR|DV|HQ)\b`,
		},
	}
	mock.subs[1625] = &SubscribeRecord{
		ID: 1625, Name: "火场追凶", Type: "电视剧", Season: intPtr(1), TotalEpisode: 99, LackEpisode: 85,
		State: "R", MediaCategory: "国产剧", Sites: []int64{9}, CompletedEpisodes: []int{1, 2, 3, 4},
	}
	mock.metas[1625] = &MediaMeta{Type: "电视剧", Title: "火场追凶", OriginalTitle: "Fire Investigator", Status: "Returning Series"}
	// 1080p 与 2160p HDR 都被 SubscribeCategoryRules 排除，不得启动倒计时
	mock.feeds[3] = []TorrentResource{
		{SiteID: 3, Title: "Fire Investigator S01E15 2026 1080p WEB-DL H264 中字", Seeders: 20},
		{SiteID: 3, Title: "Fire Investigator S01E15 2026 2160p WEB-DL HDR H265 中字", Seeders: 20},
	}

	p := newTestPlugin(mock, t0, false)
	ctx := context.Background()
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	rec, _ := p.store.GetRoute(ctx, 1625)
	if len(rec.Watches) != 0 {
		t.Fatalf("category-rule rejected torrents must not start watch, got %+v", rec.Watches)
	}

	// 出现满足 4K 且非 HDR 的合规种后才启动倒计时
	mock.feeds[3] = append(mock.feeds[3], TorrentResource{
		SiteID: 3, Title: "Fire Investigator S01E15 2026 2160p WEB-DL H265 AAC 中字", Seeders: 15,
	})
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	rec, _ = p.store.GetRoute(ctx, 1625)
	if _, ok := rec.Watches["E15"]; !ok {
		t.Fatalf("valid 4K SDR torrent should start E15 watch, got %+v", rec.Watches)
	}
}

func TestRespectOrigSitePoolAnimeAndVariety(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	// 日番：原站点池 [9(观众), 8(青蛙)]，不含 Tier 2 站点
	mock.subs[1591] = &SubscribeRecord{
		ID: 1591, Name: "药屋少女的呢喃", Type: "电视剧", Season: intPtr(2), TotalEpisode: 24, LackEpisode: 20,
		State: "R", MediaCategory: "日番", Sites: []int64{9, 8}, CompletedEpisodes: []int{1, 2, 3, 4},
	}
	mock.metas[1591] = &MediaMeta{Type: "电视剧", Title: "药屋少女的呢喃", Status: "Returning Series"}
	// 综艺：原站点池 [9(观众), 12(憨憨)]，仅含 Tier 1 + Tier 2(憨憨)
	mock.subs[1642] = &SubscribeRecord{
		ID: 1642, Name: "宇宙闪烁请注意", Type: "电视剧", Season: intPtr(2), TotalEpisode: 12, LackEpisode: 5,
		State: "R", MediaCategory: "综艺", Sites: []int64{9, 12}, CompletedEpisodes: []int{1, 2, 3},
	}
	mock.metas[1642] = &MediaMeta{Type: "电视剧", Title: "宇宙闪烁请注意", Status: "Returning Series"}

	p := newTestPlugin(mock, t0, false) // Default Tier1=2h, Tier2=4h, RespectOrigSitePool=true
	ctx := context.Background()

	// 1. 初始全部先锁 Tier 1 [9]
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	if !sameInt64Set(mock.subs[1591].Sites, []int64{9}) || !sameInt64Set(mock.subs[1642].Sites, []int64{9}) {
		t.Fatalf("both should start at Tier1 [9], got anime=%v variety=%v", mock.subs[1591].Sites, mock.subs[1642].Sites)
	}

	// 2. 馒头(2)发了日番（不在日番原池 [9,8] 内）→ 忽略；青蛙(8)发了日番 E05 → 启动时钟；憨憨(12)发了综艺 E04 → 启动时钟
	mock.feeds[2] = []TorrentResource{{SiteID: 2, Title: "药屋少女的呢喃 S02E06 1080p 中字", Seeders: 20}}
	mock.feeds[8] = []TorrentResource{{SiteID: 8, Title: "药屋少女的呢喃 S02E05 1080p 中字", Seeders: 12}}
	mock.feeds[12] = []TorrentResource{{SiteID: 12, Title: "宇宙闪烁请注意 S02E04 2160p 中字", Seeders: 15}}
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	animeRec, _ := p.store.GetRoute(ctx, 1591)
	if _, hasE06 := animeRec.Watches["E06"]; hasE06 {
		t.Fatalf("M-Team(2) outside orig pool [9,8] must not create E06 watch")
	}
	if _, hasE05 := animeRec.Watches["E05"]; !hasE05 {
		t.Fatalf("Qingwa(8) inside orig pool [9,8] must create E05 watch")
	}

	// 3. 满 2 小时（2h05m）：
	//    - 日番因原池无 Tier2，直接放开回原池 [9, 8]（绝不塞天空/彩虹岛/馒头）
	//    - 综艺放开回原池上限 [9, 12]（绝不塞天空/彩虹岛）
	p.nowFunc = func() time.Time { return t0.Add(2*time.Hour + 5*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("tick3 failed: %v", err)
	}
	if !sameInt64Set(mock.subs[1591].Sites, []int64{9, 8}) {
		t.Fatalf("anime after 2h should open back to orig pool [9,8], got %v", mock.subs[1591].Sites)
	}
	if !sameInt64Set(mock.subs[1642].Sites, []int64{9, 12}) {
		t.Fatalf("variety after 2h should open back to orig pool [9,12], got %v", mock.subs[1642].Sites)
	}
}

func TestTier1OnlyOrigSitesFallsBackToCategoryRulePool(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.catRules = []SubscribeCategoryRuleSummary{
		{Type: "电视剧", Categories: []string{"日番"}, Sites: []int64{9, 8}},
		{Type: "电视剧", Categories: []string{"综艺"}, Sites: []int64{9, 12}},
	}
	// 状态重置或手工仅勾选观众 [9] 的日番，应通过 SubscribeCategoryRules 恢复上限 [9, 8] 而不被永久锁死
	mock.subs[1636] = &SubscribeRecord{
		ID: 1636, Name: "重置恢复测试番", Type: "电视剧", Season: intPtr(1), TotalEpisode: 12, LackEpisode: 10,
		State: "R", MediaCategory: "日番", Sites: []int64{9}, CompletedEpisodes: []int{1, 2},
	}
	mock.metas[1636] = &MediaMeta{Type: "电视剧", Title: "重置恢复测试番", Status: "Returning Series"}
	mock.feeds[8] = []TorrentResource{{SiteID: 8, Title: "重置恢复测试番 S01E03 1080p 中字", Seeders: 10}}

	p := newTestPlugin(mock, t0, false)
	ctx := context.Background()
	if _, err := p.RunTick(ctx, true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	p.nowFunc = func() time.Time { return t0.Add(2*time.Hour + 5*time.Minute) }
	if _, err := p.RunTick(ctx, false); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	if !sameInt64Set(mock.subs[1636].Sites, []int64{9, 8}) {
		t.Fatalf("anime with [9] orig sites should recover catRule pool [9,8] after 2h, got %v", mock.subs[1636].Sites)
	}
}

func TestChasingPKVerificationNotBlockedByOldMinSeedersPreFilter(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	// 模拟 MP-Go ruletest/pk 全局串联「老资源最低做种」(seeders<5 则拒绝)
	mock.pkHandler = func(profileName string, cands []RuleTestCandidate) []RuleTestResult {
		out := make([]RuleTestResult, len(cands))
		for i, c := range cands {
			if c.Seeders < 5 {
				out[i] = RuleTestResult{Index: i, Passed: false, RejectReason: "[老资源最低做种] 当前做种数低于门槛 5"}
			} else {
				out[i] = RuleTestResult{Index: i, Passed: true, TierName: "Tier 1"}
			}
		}
		return out
	}
	mock.subs[1700] = &SubscribeRecord{
		ID: 1700, Name: "刚发新剧", Type: "电视剧", Season: intPtr(1), TotalEpisode: 12, LackEpisode: 10,
		State: "R", MediaCategory: "日韩剧", CompletedEpisodes: []int{1, 2},
	}
	mock.metas[1700] = &MediaMeta{Type: "电视剧", Title: "刚发新剧", Status: "Returning Series"}
	// 刚出种只有 1 个做种的新集
	mock.feeds[12] = []TorrentResource{{SiteID: 12, Title: "刚发新剧 S01E03 2160p WEB-DL 中字", Seeders: 1}}

	p := newTestPlugin(mock, t0, false)
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	rec, _ := p.store.GetRoute(context.Background(), 1700)
	if _, ok := rec.Watches["E03"]; !ok {
		t.Fatalf("brand-new 1-seeder chasing torrent must pass PK verification and start E03 watch, got %+v", rec.Watches)
	}
}

func TestRunTickSkipsCircuitOpenAndNearTrippedSites(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 1, 12, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.siteStats = []SiteStatistic{
		{Domain: "pterclub.net", CircuitOpen: true, ConsecutiveFails: 3, LastError: "HTTP 522"},
		{Domain: "www.hdsky.me", CircuitOpen: false, ConsecutiveFails: 2, LastError: "timeout"},
		{Domain: "ptchdbits.co", CircuitOpen: false, ConsecutiveFails: 1, LastError: "transient"},
	}
	mock.subs[1710] = &SubscribeRecord{
		ID: 1710, Name: "健康退让测试剧", Type: "电视剧", Season: intPtr(1), TotalEpisode: 12, LackEpisode: 12,
		State: "R", Date: t0.Add(-1 * time.Hour).Format("2006-01-02 15:04:05"),
	}
	mock.metas[1710] = &MediaMeta{Type: "电视剧", Title: "健康退让测试剧", Status: "Returning Series"}
	mock.feeds[4] = []TorrentResource{{SiteID: 4, Title: "其他剧集 S01E01 1080p 中字", Seeders: 10}}
	mock.feeds[12] = []TorrentResource{{SiteID: 12, Title: "其他剧集2 S01E01 1080p 中字", Seeders: 10}}
	mock.feeds[2] = []TorrentResource{{SiteID: 2, Title: "其他剧集3 S01E01 1080p 中字", Seeders: 10}}
	mock.feeds[8] = []TorrentResource{{SiteID: 8, Title: "其他剧集4 S01E01 1080p 中字", Seeders: 10}}

	p := newTestPlugin(mock, t0, true)
	stats, err := p.RunTick(context.Background(), true)
	if err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	// 猫站(10, 熔断) 和 天空(3, 连败2次) 必须在首页流扫描和冷启动探测中全部跳过
	if mock.feedCalls[10] != 0 || mock.keywordCalls[10] != 0 {
		t.Fatalf("circuit-open site pterclub(10) must not be hit, feed=%d kw=%d", mock.feedCalls[10], mock.keywordCalls[10])
	}
	if mock.feedCalls[3] != 0 || mock.keywordCalls[3] != 0 {
		t.Fatalf("near-tripped site hdsky(3) must not be hit, feed=%d kw=%d", mock.feedCalls[3], mock.keywordCalls[3])
	}
	// 连败 1 次的彩虹岛(4) 和其他健康站应正常扫描
	if mock.feedCalls[4] != 1 || mock.feedCalls[12] != 1 || mock.feedCalls[2] != 1 || mock.feedCalls[8] != 1 {
		t.Fatalf("healthy/1-fail sites must be scanned once, got feedCalls=%+v", mock.feedCalls)
	}
	if len(stats.SkippedUnhealthySites) != 2 {
		t.Fatalf("expected 2 skipped unhealthy sites, got %+v", stats.SkippedUnhealthySites)
	}
}

func TestRunTickHealthThresholdZeroOnlySkipsCircuitOpen(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 1, 12, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.siteStats = []SiteStatistic{
		{Domain: "pterclub.net", CircuitOpen: true, ConsecutiveFails: 3},
		{Domain: "hdsky.me", CircuitOpen: false, ConsecutiveFails: 2},
	}
	mock.subs[1711] = &SubscribeRecord{
		ID: 1711, Name: "仅跳熔断测试", Type: "电视剧", Season: intPtr(1), TotalEpisode: 12, LackEpisode: 10,
		State: "R", CompletedEpisodes: []int{1, 2},
	}
	mock.metas[1711] = &MediaMeta{Type: "电视剧", Title: "仅跳熔断测试", Status: "Returning Series"}
	mock.feeds[3] = []TorrentResource{{SiteID: 3, Title: "其他 S01E01 中字", Seeders: 5}}

	p := newTestPlugin(mock, t0, true)
	p.cfg.UnhealthyFailThreshold = 0
	stats, err := p.RunTick(context.Background(), true)
	if err != nil {
		t.Fatalf("RunTick failed: %v", err)
	}
	if mock.feedCalls[10] != 0 {
		t.Fatalf("circuit-open site pterclub(10) must still be skipped when threshold=0")
	}
	if mock.feedCalls[3] != 1 {
		t.Fatalf("hdsky(3) with 2 fails should be scanned when threshold=0, got %d", mock.feedCalls[3])
	}
	if len(stats.SkippedUnhealthySites) != 1 {
		t.Fatalf("expected 1 skipped site, got %+v", stats.SkippedUnhealthySites)
	}
}

func TestRunTickDegradesGracefullyWhenSiteStatisticFails(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 1, 12, 0, 0, time.Local)
	mock := newMockHostAPI()
	mock.siteStatsErr = errors.New("statistic endpoint 500")
	mock.subs[1712] = &SubscribeRecord{
		ID: 1712, Name: "降级测试", Type: "电视剧", Season: intPtr(1), TotalEpisode: 12, LackEpisode: 10,
		State: "R", CompletedEpisodes: []int{1, 2},
	}
	mock.metas[1712] = &MediaMeta{Type: "电视剧", Title: "降级测试", Status: "Returning Series"}
	mock.feeds[4] = []TorrentResource{{SiteID: 4, Title: "降级测试 S01E03 1080p 中字", Seeders: 10}}

	p := newTestPlugin(mock, t0, true)
	stats, err := p.RunTick(context.Background(), true)
	if err != nil {
		t.Fatalf("RunTick should degrade gracefully when site/statistic fails, got %v", err)
	}
	if mock.feedCalls[4] != 1 || stats.FeedTorrents != 1 {
		t.Fatalf("expected normal scan when site/statistic fails, feedCalls=%+v torrents=%d", mock.feedCalls, stats.FeedTorrents)
	}
}

func TestUISchemaSiteMultiselectAndHiddenTMDBFields(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	// 增加一个停用站点，验证勾选列表仅展示启用站点
	mock.sites = append(mock.sites, SiteInfo{ID: 99, Name: "停用站", Domain: "disabled.example", IsActive: false, Pri: 99})
	p := newTestPlugin(mock, t0, true)

	schema, err := p.UISchema(context.Background())
	if err != nil {
		t.Fatalf("UISchema failed: %v", err)
	}
	var cfgTab *pluginsdk.UITab
	for i := range schema.Tabs {
		if schema.Tabs[i].ID == "config_tab" {
			cfgTab = &schema.Tabs[i]
			break
		}
	}
	if cfgTab == nil {
		t.Fatalf("config_tab missing")
	}

	fieldMap := map[string]pluginsdk.UIFormField{}
	secIDs := map[string]bool{}
	for _, sec := range cfgTab.Sections {
		secIDs[sec.ID] = true
		for _, f := range sec.Fields {
			fieldMap[f.Key] = f
		}
	}

	for _, key := range []string{"tier1_sites", "tier2_sites"} {
		f, ok := fieldMap[key]
		if !ok {
			t.Fatalf("field %s missing", key)
		}
		if f.Type != "multiselect" {
			t.Fatalf("field %s expected type=multiselect, got %s", key, f.Type)
		}
		if len(f.Options) != 7 {
			t.Fatalf("field %s expected 7 active site options, got %d (%+v)", key, len(f.Options), f.Options)
		}
		if f.Options[0].Value != "audiences.me" || !strings.Contains(f.Options[0].Label, "观众") {
			t.Fatalf("unexpected first site option: %+v", f.Options[0])
		}
	}

	if _, exists := fieldMap["tmdb_api_domain"]; exists {
		t.Fatalf("tmdb_api_domain must not be exposed in UI form")
	}
	if _, exists := fieldMap["tmdb_api_key"]; exists {
		t.Fatalf("tmdb_api_key must not be exposed in UI form")
	}
	if !secIDs["sec_advanced"] {
		t.Fatalf("sec_advanced section missing")
	}

	// 站点列表为空时，应自动降级回 text 输入框避免界面不可用
	mock.sites = nil
	schemaFallback, err := p.UISchema(context.Background())
	if err != nil {
		t.Fatalf("UISchema fallback failed: %v", err)
	}
	for _, tab := range schemaFallback.Tabs {
		if tab.ID != "config_tab" {
			continue
		}
		for _, sec := range tab.Sections {
			for _, f := range sec.Fields {
				if (f.Key == "tier1_sites" || f.Key == "tier2_sites") && f.Type != "text" {
					t.Fatalf("expected fallback type=text when sites empty, got %s for %s", f.Type, f.Key)
				}
			}
		}
	}
}

func TestParseConfigAndUIConfigMapSitesArrayCompat(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)
	mock := newMockHostAPI()
	p := newTestPlugin(mock, t0, true)

	// 1. 历史配置含旧别名 hhanclub.top 或站名/ID 时，uiConfigMap 应自动归一化为标准启用站点域名数组
	p.cfg.Tier1Sites = "观众"
	p.cfg.Tier2Sites = "hhanclub.net,hhanclub.top,ptchdbits.co,3"
	uiCfg := p.uiConfigMap(context.Background())
	t1, ok1 := uiCfg["tier1_sites"].([]string)
	t2, ok2 := uiCfg["tier2_sites"].([]string)
	if !ok1 || len(t1) != 1 || t1[0] != "audiences.me" {
		t.Fatalf("expected tier1_sites=[audiences.me], got %#v", uiCfg["tier1_sites"])
	}
	if !ok2 || strings.Join(t2, ",") != "ptchdbits.co,hdsky.me,hhanclub.net" {
		t.Fatalf("expected normalized tier2_sites=[ptchdbits.co hdsky.me hhanclub.net], got %#v", uiCfg["tier2_sites"])
	}

	// 2. 前端 multiselect 提交 JSON 数组（含清空 Tier2 为 []）应被正确解析保存
	body, _ := json.Marshal(map[string]any{
		"tier1_sites": []string{"audiences.me", "hdsky.me", "AUDIENCES.ME"},
		"tier2_sites": []string{},
	})
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Action: "/config",
		Method: http.MethodPost,
		Body:   body,
	})
	var apiResp pluginsdk.APIResponse
	if err := json.Unmarshal(resp.Body, &apiResp); err != nil || !apiResp.Success {
		t.Fatalf("POST /config failed: status=%d err=%v body=%s", resp.StatusCode, err, string(resp.Body))
	}
	if p.cfg.Tier1Sites != "audiences.me,hdsky.me" {
		t.Fatalf("expected deduped CSV tier1_sites, got %q", p.cfg.Tier1Sites)
	}
	if p.cfg.Tier2Sites != "" {
		t.Fatalf("expected cleared tier2_sites=\"\", got %q", p.cfg.Tier2Sites)
	}
}

func TestFetchMediaFromMPReusesHostMetadata(t *testing.T) {
	mpCalls := 0
	tmdbCalls := 0
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbCalls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tmdbSrv.Close()

	mpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mpCalls++
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/media/tmdb:550":
			_, _ = w.Write([]byte(`{
				"tmdb_id": 550,
				"imdb_id": "tt0137523",
				"title": "搏击俱乐部",
				"original_title": "Fight Club",
				"en_title": "Fight Club",
				"original_language": "en",
				"year": "1999",
				"release_date": "1999-10-15",
				"extra": {"status": "Released", "names": ["搏击俱乐部", "Fight Club", "鬥陣俱樂部"]}
			}`))
		case "/api/v1/media/tmdb:2001":
			_, _ = w.Write([]byte(`{
				"tmdb_id": 2001,
				"imdb_id": "tt9990001",
				"title": "连载新剧",
				"original_title": "Ongoing Show",
				"year": "2026",
				"release_date": "2026-11-01",
				"extra": {"status": "Returning Series", "names": ["连载新剧", "Ongoing Show"], "seasons_air_dates": {"1": "2026-11-01"}}
			}`))
		case "/api/v1/media/tmdb:1399":
			_, _ = w.Write([]byte(`{
				"tmdb_id": 1399,
				"imdb_id": "tt0944947",
				"title": "权力的游戏",
				"original_title": "Game of Thrones",
				"year": "2011",
				"release_date": "2011-04-17",
				"extra": {"status": "Ended", "names": ["权力的游戏", "Game of Thrones"], "seasons_air_dates": {"8": "2019-04-14"}}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mpSrv.Close()

	cfg := DefaultConfig()
	cfg.MPAPIURL = mpSrv.URL
	cfg.MPAPIToken = "test-token"
	cfg.TMDBAPIDomain = tmdbSrv.URL
	cli := NewMPClient(nil, func() Config { return cfg })

	// 1. 电影：直接复用 MP 媒体接口，零外部 TMDB 调用
	mMovie, err := cli.FetchMediaMeta(context.Background(), &SubscribeRecord{Type: "电影", TMDBID: 550})
	if err != nil || mMovie == nil {
		t.Fatalf("fetch movie failed: %v", err)
	}
	if mMovie.ReleaseDate != "1999-10-15" || mMovie.IMDBID != "tt0137523" || len(mMovie.Aliases) < 3 {
		t.Fatalf("unexpected movie meta: %+v", mMovie)
	}

	// 2. 连载剧：直接复用 MP 媒体接口，零外部 TMDB 调用
	mOngoing, err := cli.FetchMediaMeta(context.Background(), &SubscribeRecord{Type: "电视剧", TMDBID: 2001, Season: intPtr(1)})
	if err != nil || mOngoing == nil {
		t.Fatalf("fetch ongoing tv failed: %v", err)
	}
	if mOngoing.Status != "Returning Series" {
		t.Fatalf("unexpected ongoing tv status: %+v", mOngoing)
	}

	// 3. 历史已完结老剧（超过2年）：直接用 MP seasons_air_dates 兜底 LastAirDate，零外部 TMDB 调用
	mOldTV, err := cli.FetchMediaMeta(context.Background(), &SubscribeRecord{Type: "电视剧", TMDBID: 1399, Season: intPtr(8)})
	if err != nil || mOldTV == nil {
		t.Fatalf("fetch old tv failed: %v", err)
	}
	if mOldTV.Status != "Ended" || mOldTV.LastAirDate != "2019-04-14" {
		t.Fatalf("unexpected old tv meta: %+v", mOldTV)
	}

	if mpCalls != 3 || tmdbCalls != 0 {
		t.Fatalf("expected 3 MP calls and 0 external TMDB calls, got mp=%d tmdb=%d", mpCalls, tmdbCalls)
	}
}

func TestRuleFallbackTwoStageMovie4KSDRThen1080P(t *testing.T) {
	mock := newMockHostAPI()
	mock.subs[897] = &SubscribeRecord{
		ID:            897,
		Name:          "双喜",
		Year:          "2026",
		Type:          "电影",
		MediaCategory: "华语电影",
		State:         "R",
		Sites:         []int64{9},
		Resolution:    "4K|2160p|x2160",
		Include:       "HDR|HDR10|DoVi|Dolby.?Vision|\\bDV\\b",
		Date:          "2026-12-10 10:00:00",
	}
	mock.metas[897] = &MediaMeta{
		Type:        "电影",
		Title:       "双喜",
		Aliases:     []string{"Double Happiness"},
		ReleaseDate: "2026-11-01",
	}
	mock.pkHandler = func(_ string, cands []RuleTestCandidate) []RuleTestResult {
		out := make([]RuleTestResult, len(cands))
		for i := range cands {
			out[i] = RuleTestResult{Index: i, Passed: true}
		}
		return out
	}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	p := newTestPlugin(mock, t0, false)
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = false
	p.cfg.RuleTwoStage = true
	p.cfg.RuleWaitHoursMovie = 72
	p.cfg.RuleSyncFullSites = true

	// 1. T=0 发现 4K SDR（通过 MP 底层规则与 4K，但不含 HDR），开始 Stage 1 倒计时
	mock.feeds[2] = []TorrentResource{
		{Title: "Double Happiness 2026 2160p NF WEB-DL H.265-CHDWEB", Description: "双喜", Seeders: 15},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	if mock.subs[897].Include == "" || mock.subs[897].Resolution == "" {
		t.Fatalf("should stay strict before 72h, got res=%q inc=%q", mock.subs[897].Resolution, mock.subs[897].Include)
	}

	// 2. T+73h 满期：先降级到 Stage 1（清空 Include 放宽 HDR，保留 4K），并同步放开全站 + 触发补搜
	p.nowFunc = func() time.Time { return t0.Add(73 * time.Hour) }
	mock.feeds[2] = nil
	stats2, err := p.RunTick(context.Background(), true)
	if err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	if stats2.RuleDegradesApplied != 1 {
		t.Fatalf("expected 1 rule degrade applied, got %d", stats2.RuleDegradesApplied)
	}
	if mock.subs[897].Include != "" || mock.subs[897].Resolution != "4K|2160p|x2160" {
		t.Fatalf("expected Stage 1 (keep 4K, clear include), got res=%q inc=%q", mock.subs[897].Resolution, mock.subs[897].Include)
	}
	if len(mock.subs[897].Sites) != 0 {
		t.Fatalf("expected full sites synced on degrade, got %v", mock.subs[897].Sites)
	}
	if len(mock.forceSearch) == 0 {
		t.Fatalf("expected force search triggered on rule degrade")
	}

	// 3. 若 Stage 1 下仍未完成，T+74h 发现 1080P，再等 72h (T+147h) 降级至 Stage 2（清空 4K 退回 MP 底层规则）
	p.nowFunc = func() time.Time { return t0.Add(74 * time.Hour) }
	mock.feeds[4] = []TorrentResource{
		{Title: "Double Happiness 2026 1080p BluRay x265-CHD", Description: "双喜", Seeders: 20},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick3 failed: %v", err)
	}
	if mock.subs[897].Resolution == "" {
		t.Fatalf("should remain Stage 1 before Stage 2 wait elapsed")
	}

	p.nowFunc = func() time.Time { return t0.Add(147 * time.Hour) }
	mock.feeds[4] = nil
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick4 failed: %v", err)
	}
	if mock.subs[897].Resolution != "" || mock.subs[897].Include != "" {
		t.Fatalf("expected Stage 2 (both resolution & include cleared), got res=%q inc=%q", mock.subs[897].Resolution, mock.subs[897].Include)
	}
}

func TestRuleFallbackDirectStage2AndKeepExclude(t *testing.T) {
	mock := newMockHostAPI()
	// 场景 A：电影 4K + HDR 压根没有 4K SDR，仅出现 1080P，应满 72h 直降 Stage 2
	mock.subs[851] = &SubscribeRecord{
		ID:            851,
		Name:          "导火线",
		Year:          "2026",
		Type:          "电影",
		MediaCategory: "外语电影",
		State:         "R",
		Sites:         []int64{9},
		Resolution:    "4K|2160p|x2160",
		Include:       "HDR|HDR10",
		Date:          "2026-12-01 00:00:00",
	}
	mock.metas[851] = &MediaMeta{Type: "电影", Title: "导火线", Aliases: []string{"Fuze"}, ReleaseDate: "2026-10-01"}

	// 场景 B：国产剧 4K + Exclude(HDR|60FPS)，默认保留 Exclude；仅 1080P SDR 可触发降级，1080P 60FPS 被 Exclude 拦截不触发
	cnExc := "(?i)(?:HDR|60FPS|高码)"
	mock.subs[901] = &SubscribeRecord{
		ID:            901,
		Name:          "测试国产剧",
		Year:          "2026",
		Type:          "电视剧",
		Season:        intPtr(1),
		MediaCategory: "国产剧",
		State:         "R",
		Sites:         []int64{9},
		Resolution:    "4K|2160p|x2160",
		Exclude:       cnExc,
		LackEpisode:   10,
		Date:          "2026-12-01 00:00:00",
	}
	mock.metas[901] = &MediaMeta{Type: "电视剧", Title: "测试国产剧", Status: "Returning Series"}
	mock.pkHandler = func(_ string, cands []RuleTestCandidate) []RuleTestResult {
		out := make([]RuleTestResult, len(cands))
		for i := range cands {
			out[i] = RuleTestResult{Index: i, Passed: true}
		}
		return out
	}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	p := newTestPlugin(mock, t0, false)
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = false
	p.cfg.RuleTwoStage = true
	p.cfg.RuleWaitHoursMovie = 72
	p.cfg.RuleWaitHoursTV = 24

	// 观众站同时出现：导火线 1080P、国产剧 E01 1080P 60FPS（应被 exclude 拦住）
	mock.feeds[9] = []TorrentResource{
		{Title: "Fuze 2026 1080p BluRay x265-CHD", Description: "导火线 [中字]", Seeders: 12},
		{Title: "测试国产剧 S01E01 1080p 60FPS HDR WEB-DL", Description: "第1集", Seeders: 12},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}

	// T+25h：国产剧因为只有 60FPS（撞 exclude），不应降级
	p.nowFunc = func() time.Time { return t0.Add(25 * time.Hour) }
	mock.feeds[9] = nil
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	if mock.subs[901].Resolution != "4K|2160p|x2160" || mock.subs[901].Exclude != cnExc {
		t.Fatalf("cn tv should not degrade on excluded 60fps torrent: res=%q exc=%q", mock.subs[901].Resolution, mock.subs[901].Exclude)
	}

	// 现在放出正常的 1080P SDR 国产剧，再等 25h；同时 T+73h 导火线应直接降级至 Stage 2
	mock.feeds[9] = []TorrentResource{
		{Title: "测试国产剧 S01E01 1080p WEB-DL H.265-ADWeb", Description: "第1集", Seeders: 20},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick3 failed: %v", err)
	}

	p.nowFunc = func() time.Time { return t0.Add(73 * time.Hour) }
	mock.feeds[9] = nil
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick4 failed: %v", err)
	}
	if mock.subs[851].Resolution != "" || mock.subs[851].Include != "" {
		t.Fatalf("expected movie 851 direct Stage 2, got res=%q inc=%q", mock.subs[851].Resolution, mock.subs[851].Include)
	}
	if mock.subs[901].Resolution != "" || mock.subs[901].Exclude != cnExc {
		t.Fatalf("expected cn tv 901 clear resolution while keeping exclude, got res=%q exc=%q", mock.subs[901].Resolution, mock.subs[901].Exclude)
	}
}

func TestRuleFallbackStrictTorrentBlocksDegrade(t *testing.T) {
	mock := newMockHostAPI()
	mock.subs[1001] = &SubscribeRecord{
		ID:            1001,
		Name:          "凡人修仙传",
		Year:          "2020",
		Type:          "电视剧",
		Season:        intPtr(1),
		MediaCategory: "国漫",
		State:         "R",
		Sites:         []int64{9},
		Resolution:    "4K|2160p|x2160",
		LackEpisode:   5,
		Date:          "2026-01-01 00:00:00",
	}
	mock.metas[1001] = &MediaMeta{Type: "电视剧", Title: "凡人修仙传", Status: "Returning Series"}
	mock.pkHandler = func(_ string, cands []RuleTestCandidate) []RuleTestResult {
		out := make([]RuleTestResult, len(cands))
		for i := range cands {
			out[i] = RuleTestResult{Index: i, Passed: true}
		}
		return out
	}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	p := newTestPlugin(mock, t0, false)
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = false
	p.cfg.RuleWaitHoursTV = 24

	// T=0 先出 1080P，挂起倒计时
	mock.feeds[9] = []TorrentResource{
		{Title: "凡人修仙传 S01E206 1080p WEB-DL-ADWeb", Seeders: 10},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}

	// T+2h 观众站出了 4K 严规资源，必须立刻清掉 E206 降级线索，哪怕之后过了 30h 也绝不误降级
	p.nowFunc = func() time.Time { return t0.Add(2 * time.Hour) }
	mock.feeds[9] = []TorrentResource{
		{Title: "凡人修仙传 S01E206 2160p WEB-DL H.265-ADWeb", Seeders: 15},
	}
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	p.nowFunc = func() time.Time { return t0.Add(30 * time.Hour) }
	mock.feeds[9] = nil
	if _, err := p.RunTick(context.Background(), true); err != nil {
		t.Fatalf("tick3 failed: %v", err)
	}
	if mock.subs[1001].Resolution != "4K|2160p|x2160" {
		t.Fatalf("strict 4K torrent should block downgrade, got res=%q", mock.subs[1001].Resolution)
	}
}

func TestRuleFallbackSmartReclaimAndLockAfterConsecEps(t *testing.T) {
	mock := newMockHostAPI()
	mock.subs[1006] = &SubscribeRecord{
		ID:                1006,
		Name:              "择日飞升",
		Year:              "2026",
		Type:              "电视剧",
		Season:            intPtr(1),
		MediaCategory:     "国漫",
		State:             "R",
		Sites:             []int64{9},
		Resolution:        "4K|2160p|x2160",
		LackEpisode:       10,
		CompletedEpisodes: []int{1, 2, 3},
		Date:              "2026-12-01 00:00:00",
	}
	mock.metas[1006] = &MediaMeta{Type: "电视剧", Title: "择日飞升", Status: "Returning Series"}
	mock.pkHandler = func(_ string, cands []RuleTestCandidate) []RuleTestResult {
		out := make([]RuleTestResult, len(cands))
		for i := range cands {
			out[i] = RuleTestResult{Index: i, Passed: true}
		}
		return out
	}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	p := newTestPlugin(mock, t0, false)
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = false
	p.cfg.RuleWaitHoursTV = 24
	p.cfg.RuleLockAfterConsecEps = 2
	p.cfg.RuleSyncFullSites = true

	// 第 1 次降级：E04 出现 1080P → 25h 后降级 + 全站
	mock.feeds[2] = []TorrentResource{{Title: "择日飞升 S01E04 1080p WEB-DL-UBWEB", Seeders: 10}}
	_, _ = p.RunTick(context.Background(), true)
	p.nowFunc = func() time.Time { return t0.Add(25 * time.Hour) }
	mock.feeds[2] = nil
	_, _ = p.RunTick(context.Background(), true)
	if mock.subs[1006].Resolution != "" || len(mock.subs[1006].Sites) != 0 {
		t.Fatalf("E04 should degrade + open full sites, got res=%q sites=%v", mock.subs[1006].Resolution, mock.subs[1006].Sites)
	}

	// E04 入库 → 必须自动收回 4K 严规 + Tier 1 观众站，ConsecDegradedEps=1
	mock.subs[1006].CompletedEpisodes = []int{1, 2, 3, 4}
	p.nowFunc = func() time.Time { return t0.Add(26 * time.Hour) }
	_, _ = p.RunTick(context.Background(), false)
	if mock.subs[1006].Resolution != "4K|2160p|x2160" || !sameInt64Set(mock.subs[1006].Sites, []int64{9}) {
		t.Fatalf("after E04 completed, should reclaim 4K + Tier 1, got res=%q sites=%v", mock.subs[1006].Resolution, mock.subs[1006].Sites)
	}
	rec, _ := p.store.GetRoute(context.Background(), 1006)
	if rec.ConsecDegradedEps != 1 || rec.RuleLockedStage != RuleTierStrict {
		t.Fatalf("expected consec=1 unlocked, got consec=%d locked=%v", rec.ConsecDegradedEps, rec.RuleLockedStage)
	}

	// E05 在严规下正常入库 → 计数应清零！
	mock.subs[1006].CompletedEpisodes = []int{1, 2, 3, 4, 5}
	p.nowFunc = func() time.Time { return t0.Add(27 * time.Hour) }
	_, _ = p.RunTick(context.Background(), false)
	rec, _ = p.store.GetRoute(context.Background(), 1006)
	if rec.ConsecDegradedEps != 0 {
		t.Fatalf("expected consec reset to 0 after strict E05, got %d", rec.ConsecDegradedEps)
	}

	// 连续两集（E06、E07）均降级入库 → 自动锁定 Stage 2，不再收回严规！
	curT := t0.Add(30 * time.Hour)
	for _, ep := range []int{6, 7} {
		p.nowFunc = func() time.Time { return curT }
		mock.feeds[2] = []TorrentResource{{Title: "择日飞升 S01E0" + string(rune('0'+ep)) + " 1080p WEB-DL-UBWEB", Seeders: 10}}
		_, _ = p.RunTick(context.Background(), true)
		curT = curT.Add(25 * time.Hour)
		p.nowFunc = func() time.Time { return curT }
		mock.feeds[2] = nil
		_, _ = p.RunTick(context.Background(), true)
		mock.subs[1006].CompletedEpisodes = append(mock.subs[1006].CompletedEpisodes, ep)
		curT = curT.Add(1 * time.Hour)
		p.nowFunc = func() time.Time { return curT }
		_, _ = p.RunTick(context.Background(), false)
	}
	rec, _ = p.store.GetRoute(context.Background(), 1006)
	if rec.RuleLockedStage != RuleTierMPBase || rec.ConsecDegradedEps != 2 {
		t.Fatalf("expected locked at Stage 2 after 2 consec degrades, got locked=%v consec=%d", rec.RuleLockedStage, rec.ConsecDegradedEps)
	}
	if mock.subs[1006].Resolution != "" {
		t.Fatalf("locked subscription should stay degraded, got res=%q", mock.subs[1006].Resolution)
	}
}

func TestRuleFallbackOldResourceFastDegradeFromDecisions(t *testing.T) {
	mock := newMockHostAPI()
	mock.subs[2001] = &SubscribeRecord{
		ID:            2001,
		Name:          "经典老电影",
		Year:          "2010",
		Type:          "电影",
		MediaCategory: "外语电影",
		State:         "R",
		Sites:         []int64{},
		Resolution:    "4K|2160p|x2160",
		Date:          "2026-12-01 00:00:00",
	}
	mock.metas[2001] = &MediaMeta{Type: "电影", Title: "经典老电影", Aliases: []string{"Old Classic"}, ReleaseDate: "2010-05-01"}

	// 默认 PK 拦截无中字生肉，仅放行含中字
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	p := newTestPlugin(mock, t0, false)
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = false
	p.cfg.RuleOldWaitHours = 2
	p.cfg.RuleOldMinBlockedRounds = 2
	p.cfg.OldMinSeedersProfile = ""

	// 1. 仅 1 轮拦截（且包含生肉 + 合规中字 1080P，seeders=0 缺省）→ 轮次不足 2 轮，不降级
	mock.decisions[2001] = &DecisionSummary{
		Rounds: []DecisionRound{
			{
				Timestamp: t0.Add(-5 * time.Hour).Format(time.RFC3339),
				Candidates: []DecisionCandidate{
					{Title: "Old Classic 2010 1080p BluRay", Description: "no sub", SiteName: "彩虹岛", SiteDomain: "ptchdbits.co", Outcome: "rejected_l1", Reason: "不满足订阅分辨率条件 (4K|2160p|x2160)"},
					{Title: "Old Classic 2010 1080p BluRay", Description: "经典老电影 [中字]", SiteName: "彩虹岛", SiteDomain: "ptchdbits.co", Outcome: "rejected_l1", Reason: "不满足订阅分辨率条件 (4K|2160p|x2160)"},
				},
			},
		},
	}
	if _, err := p.RunTick(context.Background(), false); err != nil {
		t.Fatalf("tick1 failed: %v", err)
	}
	if mock.subs[2001].Resolution != "4K|2160p|x2160" {
		t.Fatalf("should wait for 2 blocked rounds, got res=%q", mock.subs[2001].Resolution)
	}

	// 2. 第 2 轮拦截出现且最早拦截已超过 2h → 快速降级！
	mock.decisions[2001].Rounds = append(mock.decisions[2001].Rounds, DecisionRound{
		Timestamp: t0.Add(-1 * time.Hour).Format(time.RFC3339),
		Candidates: []DecisionCandidate{
			{Title: "Old Classic 2010 1080p BluRay", Description: "经典老电影 [中字]", SiteName: "天空", SiteDomain: "hdsky.me", Outcome: "rejected_l1", Reason: "不满足订阅分辨率条件 (4K|2160p|x2160)"},
		},
	})
	if _, err := p.RunTick(context.Background(), false); err != nil {
		t.Fatalf("tick2 failed: %v", err)
	}
	if mock.subs[2001].Resolution != "" {
		t.Fatalf("expected old movie fast degraded after 2 rounds + >2h, got res=%q", mock.subs[2001].Resolution)
	}
}

func TestRuleFallbackIndependentDryRunIsolatesLiveSites(t *testing.T) {
	mock := newMockHostAPI()
	mock.subs[3001] = &SubscribeRecord{
		ID:            3001,
		Name:          "测试隔离电影",
		Year:          "2026",
		Type:          "电影",
		MediaCategory: "华语电影",
		State:         "R",
		Sites:         []int64{}, // 初始全站，站点梯队正式模式应将其收紧到 Tier 1 [9]
		Resolution:    "4K|2160p|x2160",
		Date:          "2026-12-01 00:00:00",
	}
	mock.metas[3001] = &MediaMeta{Type: "电影", Title: "测试隔离电影", ReleaseDate: "2026-11-01"}
	mock.pkHandler = func(_ string, cands []RuleTestCandidate) []RuleTestResult {
		out := make([]RuleTestResult, len(cands))
		for i := range cands {
			out[i] = RuleTestResult{Index: i, Passed: true}
		}
		return out
	}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	mock.decisions[3001] = &DecisionSummary{
		Rounds: []DecisionRound{
			{
				Timestamp: t0.Add(-100 * time.Hour).Format(time.RFC3339),
				Candidates: []DecisionCandidate{
					{Title: "测试隔离电影 2026 1080p WEB-DL", SiteName: "馒头", SiteDomain: "m-team.cc", Outcome: "rejected_l1", Reason: "不满足订阅分辨率条件 (4K|2160p|x2160)"},
				},
			},
		},
	}

	p := newTestPlugin(mock, t0, false) // 站点梯队：正式模式
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = true // 规则降级：独立观察模式！
	p.cfg.RuleSyncFullSites = true

	stats, err := p.RunTick(context.Background(), false)
	if err != nil {
		t.Fatalf("tick failed: %v", err)
	}
	// 站点梯队应正常把追新电影锁到 Tier 1 [9]（不被规则观察模式同步放开全站干扰！）
	if !sameInt64Set(mock.subs[3001].Sites, []int64{9}) {
		t.Fatalf("live site router should lock chasing movie to Tier 1 [9], got %v", mock.subs[3001].Sites)
	}
	// 规则降级观察模式绝不能改动 resolution，但应记录拟议数
	if mock.subs[3001].Resolution != "4K|2160p|x2160" {
		t.Fatalf("rule dry run must not mutate resolution, got %q", mock.subs[3001].Resolution)
	}
	if stats.RuleDegradesPlanned != 1 || stats.RuleDegradesApplied != 0 {
		t.Fatalf("expected planned=1 applied=0, got planned=%d applied=%d", stats.RuleDegradesPlanned, stats.RuleDegradesApplied)
	}
}

func TestRuleFallbackLegacyKVUpgradeRestoreAndOverride(t *testing.T) {
	mock := newMockHostAPI()
	mock.subs[4001] = &SubscribeRecord{
		ID:            4001,
		Name:          "升级兼容综艺",
		Year:          "2026",
		Type:          "电视剧",
		Season:        intPtr(1),
		MediaCategory: "综艺",
		State:         "R",
		Sites:         []int64{9},
		Resolution:    "4K|2160p|x2160",
		Include:       "(HHWEB|ADWeb正片)",
		LackEpisode:   5,
	}
	mock.metas[4001] = &MediaMeta{Type: "电视剧", Title: "升级兼容综艺", Status: "Returning Series"}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	p := newTestPlugin(mock, t0, false)
	p.cfg.RuleFallbackEnabled = true
	p.cfg.RuleFallbackDryRun = false
	p.cfg.RuleKeepIncludeCategories = "综艺"

	// 模拟 v1.0.7 遗留 KV：BaselineSaved=true 但无 RuleBaselineSaved
	_ = p.store.UpdateRoutes(context.Background(), func(m map[string]*RouteRecord) bool {
		m["4001"] = &RouteRecord{
			SubscribeID:   4001,
			Title:         "升级兼容综艺",
			Type:          "电视剧",
			BaselineSaved: true,
			OrigSites:     []int64{9, 12},
			AppliedTier:   Tier1,
			AppliedSites:  []int64{9},
			Managed:       true,
		}
		return true
	})

	// 首次巡检应无损采集 4K + Include 基线，绝不能清空原规则
	if _, err := p.RunTick(context.Background(), false); err != nil {
		t.Fatalf("tick failed: %v", err)
	}
	if mock.subs[4001].Resolution != "4K|2160p|x2160" || mock.subs[4001].Include != "(HHWEB|ADWeb正片)" {
		t.Fatalf("legacy upgrade must preserve existing rules, got res=%q inc=%q", mock.subs[4001].Resolution, mock.subs[4001].Include)
	}

	// 手动切到 Stage 2：因为配置了 RuleKeepIncludeCategories="综艺"，应只清空 resolution，保留 include！
	if _, err := p.OverrideSubscribeRule(context.Background(), 4001, 3); err != nil {
		t.Fatalf("override failed: %v", err)
	}
	if mock.subs[4001].Resolution != "" || mock.subs[4001].Include != "(HHWEB|ADWeb正片)" {
		t.Fatalf("variety should keep include when degrading, got res=%q inc=%q", mock.subs[4001].Resolution, mock.subs[4001].Include)
	}
	// 且同步放开站点池受原站点池 [9,12] 约束
	if !sameInt64Set(mock.subs[4001].Sites, []int64{9, 12}) {
		t.Fatalf("expected synced sites capped to orig pool [9,12], got %v", mock.subs[4001].Sites)
	}

	// 仅还原规则降级：恢复 4K，且不影响站点路由记录
	cnt, err := p.RestoreAllRuleBaselines(context.Background())
	if err != nil || cnt != 1 {
		t.Fatalf("restore rules failed: cnt=%d err=%v", cnt, err)
	}
	if mock.subs[4001].Resolution != "4K|2160p|x2160" {
		t.Fatalf("expected resolution restored, got %q", mock.subs[4001].Resolution)
	}
	if _, ok := p.store.GetRoute(context.Background(), 4001); !ok {
		t.Fatalf("restore-rules must keep route record intact")
	}
}

func TestRuleFallbackUISchemaAndConfigParse(t *testing.T) {
	mock := newMockHostAPI()
	p := newTestPlugin(mock, time.Now(), false)

	// 1. UI 应包含 rule_tab 与 rule_relax_fields multiselect
	schema, err := p.UISchema(context.Background())
	if err != nil {
		t.Fatalf("UISchema failed: %v", err)
	}
	foundRuleTab := false
	foundRuleFields := false
	for _, tab := range schema.Tabs {
		if tab.ID == "rule_tab" {
			foundRuleTab = true
		}
		if tab.ID == "config_tab" {
			for _, sec := range tab.Sections {
				if sec.ID == "sec_rule_fallback" {
					for _, f := range sec.Fields {
						if f.Key == "rule_relax_fields" && f.Type == "multiselect" && len(f.Options) == 5 {
							foundRuleFields = true
						}
					}
				}
			}
		}
	}
	if !foundRuleTab || !foundRuleFields {
		t.Fatalf("expected rule_tab=%v and multiselect rule_relax_fields=%v", foundRuleTab, foundRuleFields)
	}

	// 2. POST /config 支持 multiselect 数组并自动过滤非法字段
	body, _ := json.Marshal(map[string]any{
		"rule_fallback_enabled":        true,
		"rule_fallback_dry_run":        false,
		"rule_relax_fields":            []string{"resolution", "include", "invalid_field", "RESOLUTION"},
		"rule_wait_hours_tv":           36,
		"rule_keep_include_categories": "综艺",
	})
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Action: "/config",
		Method: http.MethodPost,
		Body:   body,
	})
	var apiResp pluginsdk.APIResponse
	if err := json.Unmarshal(resp.Body, &apiResp); err != nil || !apiResp.Success {
		t.Fatalf("POST /config failed: %s", string(resp.Body))
	}
	if p.cfg.RuleRelaxFields != "resolution,include" || p.cfg.RuleWaitHoursTV != 36 || p.cfg.RuleKeepIncludeCategories != "综艺" {
		t.Fatalf("unexpected parsed rule config: %+v", p.cfg)
	}
	uiCfg := p.uiConfigMap(context.Background())
	rf, ok := uiCfg["rule_relax_fields"].([]string)
	if !ok || strings.Join(rf, ",") != "resolution,include" {
		t.Fatalf("expected uiConfigMap rule_relax_fields=[resolution include], got %#v", uiCfg["rule_relax_fields"])
	}
}
