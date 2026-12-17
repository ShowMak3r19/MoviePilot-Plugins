package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ==================== Mock HostAPI for Deterministic Offline Tests ====================

type mockHostAPI struct {
	mu               sync.Mutex
	subs             map[int64]*SubscribeRecord
	nextSubID        int64
	subHistory       []*SubscribeRecord
	mediaInfos       map[int64]*MediaInfo
	tmdbEpisodes     map[string][]TMDBEpisode // key: "tmdbID:season:group"
	mediaExists      map[int64][]int          // existing episodes per subID
	recognizeFn      func(title, subtitle, mt string) (*MediaInfo, error)
	downloaders      map[string][]NormalizedTorrent
	downloaderErrs   map[string]error
	deletedTorrents  []string
	downloadHistory  []DownloadHistoryRow
	transferHistory  []TransferHistoryEntry
	deletedTransfers []struct {
		ID   int64
		Src  bool
		Dest bool
	}
	failDeleteTransferDest bool
	decisions              map[int64]*SubscribeDecisionSummary
	forceSearched          []int64
	recomputed             []int64
	notifies               []pluginsdk.NotifyMessageRequest
	defaultTVBV            bool
	defaultTVBVF           bool
}

func newMockHostAPI() *mockHostAPI {
	return &mockHostAPI{
		subs:           map[int64]*SubscribeRecord{},
		nextSubID:      1000,
		mediaInfos:     map[int64]*MediaInfo{},
		tmdbEpisodes:   map[string][]TMDBEpisode{},
		mediaExists:    map[int64][]int{},
		downloaders:    map[string][]NormalizedTorrent{},
		downloaderErrs: map[string]error{},
		decisions:      map[int64]*SubscribeDecisionSummary{},
	}
}

func (m *mockHostAPI) ListAllSubscribes(_ context.Context) ([]*SubscribeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*SubscribeRecord, 0, len(m.subs))
	for _, s := range m.subs {
		cp := *s
		out = append(out, &cp)
	}
	return out, nil
}

func (m *mockHostAPI) GetSubscribe(_ context.Context, id int64) (*SubscribeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.subs[id]
	if !ok {
		return nil, nil
	}
	cp := *s
	return &cp, nil
}

func (m *mockHostAPI) UpdateSubscribe(_ context.Context, id int64, patch map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.subs[id]
	if !ok {
		return nil
	}
	if v, ok := patch["state"].(string); ok {
		s.State = v
	}
	if v, ok := patch["total_episode"].(int); ok {
		s.TotalEpisode = v
	}
	if v, ok := patch["start_episode"].(int); ok {
		s.StartEpisode = v
	}
	if v, ok := patch["lack_episode"].(int); ok {
		s.LackEpisode = v
	}
	if v, ok := patch["user_note"].(string); ok {
		s.UserNote = v
	}
	if v, ok := patch["manual_total_episode"].(bool); ok {
		if s.Note == nil {
			s.Note = map[string]any{}
		}
		s.Note["manual_total_episode"] = v
	}
	if v, ok := patch["best_version"].(bool); ok {
		s.BestVersion = v
	}
	if v, ok := patch["best_version_full"].(bool); ok {
		s.BestVersionFull = v
	}
	if v, ok := patch["current_priority"].(int); ok {
		s.CurrentPriority = v
	}
	if v, ok := patch["episode_priority"].(map[string]int); ok {
		s.EpisodePriority = v
	}
	if v, ok := patch["completed_episodes"].([]int); ok {
		s.CompletedEpisodes = v
	}
	if v, ok := patch["username"].(string); ok {
		s.Username = v
	}
	return nil
}

func (m *mockHostAPI) CreateSubscribe(_ context.Context, payload map[string]any) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextSubID++
	id := m.nextSubID
	rec := &SubscribeRecord{
		ID:              id,
		Name:            strFromAny(payload["name"]),
		Year:            strFromAny(payload["year"]),
		Type:            strFromAny(payload["type"]),
		TMDBID:          parseFlexInt(payload, "tmdbid", 0),
		State:           nonEmptyOr(strFromAny(payload["state"]), "N"),
		StartEpisode:    parseFlexInt(payload, "start_episode", 0),
		TotalEpisode:    parseFlexInt(payload, "total_episode", 0),
		LackEpisode:     parseFlexInt(payload, "lack_episode", 0),
		BestVersion:     parseFlexBool(payload, "best_version", false),
		BestVersionFull: parseFlexBool(payload, "best_version_full", false),
		CurrentPriority: parseFlexInt(payload, "current_priority", 0),
		Username:        strFromAny(payload["username"]),
		SavePath:        strFromAny(payload["save_path"]),
	}
	if sn, ok := payload["season"]; ok && sn != nil {
		v := parseFlexInt(payload, "season", 0)
		rec.Season = &v
	}
	if eg := strFromAny(payload["episode_group"]); eg != "" {
		rec.EpisodeGroup = &eg
	}
	m.subs[id] = rec
	return id, nil
}

func (m *mockHostAPI) DeleteSubscribe(_ context.Context, id int64) error {
	m.mu.Lock()
	delete(m.subs, id)
	m.mu.Unlock()
	return nil
}

func (m *mockHostAPI) ArchiveSubscribeHistory(_ context.Context, sub *SubscribeRecord) error {
	m.mu.Lock()
	if sub != nil {
		cp := *sub
		m.subHistory = append(m.subHistory, &cp)
	}
	m.mu.Unlock()
	return nil
}

func (m *mockHostAPI) ForceSearchSubscribe(_ context.Context, id int64) error {
	m.mu.Lock()
	m.forceSearched = append(m.forceSearched, id)
	m.mu.Unlock()
	return nil
}

func (m *mockHostAPI) RecomputeSubscribeProgress(_ context.Context, id int64) error {
	m.mu.Lock()
	m.recomputed = append(m.recomputed, id)
	m.mu.Unlock()
	return nil
}

func (m *mockHostAPI) GetSubscribeDecisions(_ context.Context, id int64) (*SubscribeDecisionSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.decisions[id], nil
}

func (m *mockHostAPI) ListSubscribeHistory(_ context.Context, _ string, _ int) ([]*SubscribeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*SubscribeRecord(nil), m.subHistory...), nil
}

func (m *mockHostAPI) GetDefaultTVSubscribeMode(_ context.Context) (bool, bool) {
	return m.defaultTVBV, m.defaultTVBVF
}

func (m *mockHostAPI) FetchMediaInfo(_ context.Context, sub *SubscribeRecord) (*MediaInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sub == nil {
		return nil, nil
	}
	if mi, ok := m.mediaInfos[sub.ID]; ok {
		cp := *mi
		return &cp, nil
	}
	return nil, nil
}

func (m *mockHostAPI) FetchTMDBEpisodes(_ context.Context, tmdbID, season int, eg string) ([]TMDBEpisode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.Join([]string{strconvI(tmdbID), strconvI(season), eg}, ":")
	return append([]TMDBEpisode(nil), m.tmdbEpisodes[key]...), nil
}

func (m *mockHostAPI) CheckMediaExists(_ context.Context, sub *SubscribeRecord) (bool, []int, []int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sub == nil {
		return false, nil, nil, nil
	}
	target := targetEpisodeRange(sub)
	exist := m.mediaExists[sub.ID]
	existSet := intSliceToSet(exist)
	var existing, missing []int
	for _, e := range target {
		if existSet[e] {
			existing = append(existing, e)
		} else {
			missing = append(missing, e)
		}
	}
	return len(target) > 0 && len(missing) == 0, existing, missing, nil
}

func (m *mockHostAPI) RecognizeTitle(_ context.Context, title, subtitle, mt string) (*MediaInfo, error) {
	if m.recognizeFn != nil {
		return m.recognizeFn(title, subtitle, mt)
	}
	return nil, nil
}

func (m *mockHostAPI) ListDownloadersSnapshot(_ context.Context) (map[string][]NormalizedTorrent, map[string]error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	res := map[string][]NormalizedTorrent{}
	errs := map[string]error{}
	for k, v := range m.downloaders {
		res[k] = append([]NormalizedTorrent(nil), v...)
	}
	for k, v := range m.downloaderErrs {
		errs[k] = v
	}
	return res, errs
}

func (m *mockHostAPI) DeleteTorrent(_ context.Context, dl, hash string, _ bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedTorrents = append(m.deletedTorrents, dl+":"+hash)
	if list, ok := m.downloaders[dl]; ok {
		var kept []NormalizedTorrent
		for _, t := range list {
			if !strings.EqualFold(t.Hash, hash) {
				kept = append(kept, t)
			}
		}
		m.downloaders[dl] = kept
	}
	return true, nil
}

func (m *mockHostAPI) ListDownloadHistory(_ context.Context, _ int) ([]DownloadHistoryRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]DownloadHistoryRow(nil), m.downloadHistory...), nil
}

func (m *mockHostAPI) ListTransferHistory(_ context.Context, _ string, _ int) ([]TransferHistoryEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]TransferHistoryEntry(nil), m.transferHistory...), nil
}

func (m *mockHostAPI) DeleteTransferHistory(_ context.Context, id int64, src, dest bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dest && m.failDeleteTransferDest {
		return context.DeadlineExceeded
	}
	m.deletedTransfers = append(m.deletedTransfers, struct {
		ID   int64
		Src  bool
		Dest bool
	}{id, src, dest})
	return nil
}

func (m *mockHostAPI) ListLastSearchCandidates(_ context.Context) ([]DecisionCandidateBrief, error) {
	return nil, nil
}

func (m *mockHostAPI) SendNotify(_ context.Context, req pluginsdk.NotifyMessageRequest) error {
	m.mu.Lock()
	m.notifies = append(m.notifies, req)
	m.mu.Unlock()
	return nil
}

func strconvI(n int) string {
	return string([]byte(strings.TrimSpace(jsonNumber(n))))
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func newTestPlugin(now time.Time) (*Plugin, *mockHostAPI) {
	mock := newMockHostAPI()
	p := NewPlugin()
	p.api = mock
	p.store = NewTaskStore(NewMemoryKV())
	p.recGuard = NewRecognitionGuard(mock, 1000)
	p.nowFunc = func() time.Time { return now }
	p.testNoDelay = true
	p.cfg = DefaultConfig()
	p.cfg.Enabled = true
	return p, mock
}

func intPtr(v int) *int { return &v }

// ==================== Tests ====================

func TestConfigParseAndDefaults(t *testing.T) {
	raw := map[string]any{
		"enabled":                           true,
		"recognition_guard_enabled":         true, // retired key
		"delete_exclude_tags":               "",   // must reset to "H&R"
		"recognition_guard_mode":            "invalid_mode_xyz",
		"recognition_guard_notify_interval": 30, // < 60 -> warning
		"best_version_type":                 "tv_episode",
		"verify_enabled":                    true,
	}
	cfg, changed := ParseConfig(DefaultConfig(), raw)
	if !changed {
		t.Fatal("expected changed=true for retired keys & empty baseline")
	}
	if cfg.DeleteExcludeTags != "H&R" {
		t.Fatalf("expected H&R fallback, got %q", cfg.DeleteExcludeTags)
	}
	tags := cfg.ExcludedTagList()
	if len(tags) != 1 || tags[0] != "H&R" {
		t.Fatalf("H&R tag must not be split on '&', got %v", tags)
	}
	if cfg.RecognitionGuardMode != "off" {
		t.Fatalf("invalid mode should fallback to off, got %q", cfg.RecognitionGuardMode)
	}
	if len(cfg.RecognitionConfigWarnings) < 2 {
		t.Fatalf("expected recognition config warnings, got %v", cfg.RecognitionConfigWarnings)
	}
	crons := cfg.BuildCronJobs()
	if len(crons) != 5 {
		t.Fatalf("expected all 5 dynamic cron jobs when enabled+download+best_version+verify, got %d", len(crons))
	}
}

func TestCompletionEngineAndGuardModes(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	sub := &SubscribeRecord{
		ID: 1, Name: "测试剧", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 12, LackEpisode: 0, State: "R",
	}
	mock.subs[1] = sub
	mock.mediaExists[1] = makeRange(1, 12)

	// 1. M:mid_season hard veto
	epsMid := []TMDBEpisode{
		{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-10-01"},
		{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-10-08", EpisodeType: "mid_season"},
	}
	mi := &MediaInfo{Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "100", TMDBID: 100, Status: "Returning Series", TMDBFound: true}
	ev := evaluateCompletionEvidence(ctx, p.store, mock, sub, mi, epsMid, p.cfg, false, now)
	if ev.HardVeto == nil || ev.ObservationKind != ObsHardVeto {
		t.Fatalf("expected M:mid_season hard veto, got %+v", ev)
	}
	gd := evaluateCompletionGuard(ctx, p.store, sub, ev, false, p.cfg, now)
	if gd.Allow {
		t.Fatal("mid_season must veto completion in balanced mode")
	}

	// 2. E:finale high confidence allows in strict mode
	epsFinale := make([]TMDBEpisode, 12)
	for i := 0; i < 12; i++ {
		et := "standard"
		if i == 11 {
			et = "finale"
		}
		epsFinale[i] = TMDBEpisode{
			SeasonNumber: 1, EpisodeNumber: i + 1,
			AirDate:     time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i*7).Format("2006-01-02"),
			EpisodeType: et,
		}
	}
	strictCfg := p.cfg
	strictCfg.CompletionGuardMode = "strict"
	evFin := evaluateCompletionEvidence(ctx, p.store, mock, sub, mi, epsFinale, strictCfg, false, now)
	if evFin.HighCompletion == nil || evFin.ObservationKind != ObsHighCompletion {
		t.Fatalf("expected E:finale high completion, got %+v", evFin)
	}
	if !evaluateCompletionGuard(ctx, p.store, sub, evFin, false, strictCfg, now).Allow {
		t.Fatal("E:finale must allow completion even in strict mode")
	}

	// 3. Cadence calculation (weekly 7d * 2.5 = 17.5 -> floor 17 -> expires at +18d)
	if !checkCadenceExpired(epsFinale, 2.5, 7, 3, now) {
		t.Fatal("expected cadence expired for Sept-Nov weekly episodes by Dec 17")
	}

	// 4. L + I:all_aired -> medium target complete: allows balanced, vetoes strict
	epsAllAired := append([]TMDBEpisode(nil), epsFinale...)
	epsAllAired[11].EpisodeType = "standard"
	evLI := evaluateCompletionEvidence(ctx, p.store, mock, sub, mi, epsAllAired, p.cfg, false, now)
	if evLI.TargetCompleteSignal == nil || evLI.ObservationKind != ObsMediumTargetComplete {
		t.Fatalf("expected L+I medium_target_complete, got %+v", evLI)
	}
	if !evaluateCompletionGuard(ctx, p.store, sub, evLI, false, p.cfg, now).Allow {
		t.Fatal("balanced mode should allow L+I target complete")
	}
	if evaluateCompletionGuard(ctx, p.store, sub, evLI, false, strictCfg, now).Allow {
		t.Fatal("strict mode should veto L+I target complete for observation")
	}

	// 5. Volatility down hard veto
	recordVolatility(ctx, p.store, 16, sub, p.cfg.VolatilityWindowSeconds(), float64(now.Add(-2*time.Hour).Unix()))
	recordVolatility(ctx, p.store, 12, sub, p.cfg.VolatilityWindowSeconds(), float64(now.Add(-1*time.Hour).Unix()))
	evVol := evaluateCompletionEvidence(ctx, p.store, mock, sub, mi, epsAllAired, p.cfg, false, now)
	if evVol.HardVeto == nil || evVol.HardVeto.VolatilityDirection != "down" {
		t.Fatalf("expected F:unstable down hard veto, got %+v", evVol)
	}
}

func TestSiteEvidenceAndLeaseMachine(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.SiteTotalProbeEnabled = true

	sub := &SubscribeRecord{ID: 5, Name: "热播剧", Type: MediaTypeTV, TMDBID: 555, Season: intPtr(1), TotalEpisode: 12, State: "R"}
	mock.subs[5] = sub

	// Single episode E05 (no complete hint) + higher episode E16 should NOT conflict -> site_total_ahead (16)
	cands := []DecisionCandidateBrief{
		{Title: "HotShow.S01E05.1080p.WEB-DL", Episodes: []int{5}},
		{Title: "HotShow.S01E16.1080p.WEB-DL", Episodes: []int{16}},
	}
	snap := classifySiteCandidates(sub, cands, 12, now)
	if snap.Kind != "site_total_ahead" || snap.SiteCandidateTotal != 16 {
		t.Fatalf("expected site_total_ahead(16), got %+v", snap)
	}
	saveSiteEvidenceSnapshot(ctx, p.store, sub, snap)

	// Lease activates -> expands to 16
	newTot, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, 12, p.cfg, now)
	if newTot != 16 {
		t.Fatalf("expected site lease expansion to 16, got %d", newTot)
	}
	// At +3h (< 6h min lease), still held
	if tot2, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, 12, p.cfg, now.Add(3*time.Hour)); tot2 != 16 {
		t.Fatalf("expected lease held within 6h, got %d", tot2)
	}
	// At +25h (>= 24h max lease), suppressed without clearing applied
	if tot3, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, 12, p.cfg, now.Add(25*time.Hour)); tot3 != 0 {
		t.Fatalf("expected lease suppressed after 24h, got %d", tot3)
	}
}

func TestObservationTimeoutAndReleaseToken(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 7, Name: "短季剧", Type: MediaTypeTV, TMDBID: 777, Season: intPtr(1), TotalEpisode: 2, State: "R"}

	lowSig := CompletionSignal{
		Completed: true, Confidence: ConfidenceLow, Stable: true,
		Signals: []string{"L:target_satisfied"}, Reason: "目标满足", ScopeTotal: 2,
	}
	ev := CompletionEvidence{
		ScopeTotal: 2, PrimarySignal: lowSig, LocalSignal: &lowSig,
		CadenceExpired: true, ObservationKind: ObsLowL,
	}
	// Initial check records observation and holds
	dec1 := checkObservation(ctx, p.store, sub, ev, p.cfg, now)
	if dec1.ExitPending {
		t.Fatalf("expected hold on first observation, got %+v", dec1)
	}
	// Cadence acceleration halves 7d -> 3.5d: at +4d should release with one-time token!
	dec2 := checkObservation(ctx, p.store, sub, ev, p.cfg, now.Add(4*24*time.Hour))
	if !dec2.ExitPending || !dec2.WriteReleaseToken {
		t.Fatalf("expected release_with_token after 4d with cadence acceleration, got %+v", dec2)
	}
	// First consume succeeds, second consume fails (strictly one-time)
	if !consumeReleaseToken(ctx, p.store, sub, lowSig, 2) {
		t.Fatal("first release token consume should succeed")
	}
	if consumeReleaseToken(ctx, p.store, sub, lowSig, 2) {
		t.Fatal("second release token consume must fail")
	}
}

func TestLifecyclePendingPauseAndToggle(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.PauseEnhancedEnabled = true
	p.cfg.AutoTVPendingEpisodes = 1
	p.cfg.TVAirPauseDays = 14

	// 1. Unindexed 1-episode TV subscribe enters pending protection (MP-Go keeps state=N, locks total=99, adds [待定])
	sub1 := &SubscribeRecord{ID: 10, Name: "新剧未收录", Type: MediaTypeTV, TMDBID: 0, Season: intPtr(1), TotalEpisode: 1, State: "N"}
	mock.subs[10] = sub1
	res := p.handleSubscribeAdded(ctx, p.cfg, sub1, nil, nil)
	if !res.Changed || res.State != "P" {
		t.Fatalf("expected unindexed TV to enter pending, got %+v", res)
	}
	if mock.subs[10].State != "N" || mock.subs[10].TotalEpisode != 99 || !hasPendingNoteTag(mock.subs[10].UserNote) {
		t.Fatalf("MP-Go pending lock mismatch: state=%s total=%d note=%q", mock.subs[10].State, mock.subs[10].TotalEpisode, mock.subs[10].UserNote)
	}

	// 2. Multi-source pending: adding download_pending then clearing pending_judge keeps pending until download_pending clears
	_, _ = p.markPendingActive(ctx, p.cfg, mock.subs[10], PendingSourceDownload, "下载中", 0, "", false)
	restored, _ := p.clearPendingActive(ctx, p.cfg, mock.subs[10], PendingSourceJudge, "剧集完结", 12)
	if restored {
		t.Fatal("must NOT release pending while download_pending is still active")
	}
	restored2, _ := p.clearPendingActive(ctx, p.cfg, mock.subs[10], PendingSourceDownload, "入库完成", 12)
	if !restored2 || mock.subs[10].TotalEpisode != 12 || hasPendingNoteTag(mock.subs[10].UserNote) {
		t.Fatalf("expected full pending release restoring 12 eps, got restored=%v total=%d note=%q", restored2, mock.subs[10].TotalEpisode, mock.subs[10].UserNote)
	}

	// 3. Pause priority & resume guard (48h)
	sub2 := &SubscribeRecord{ID: 11, Name: "未来剧", Type: MediaTypeTV, TMDBID: 200, Season: intPtr(1), State: "R"}
	mock.subs[11] = sub2
	_, _ = p.pauseSubscribe(ctx, p.cfg, sub2, nil, PauseRecord{Reason: PauseReasonAutoUser, Detail: "用户规则"}, false)
	// Lower priority pre_air must NOT overwrite auto_user
	if ok, _ := p.pauseSubscribe(ctx, p.cfg, sub2, nil, PauseRecord{Reason: PauseReasonPreAir, Detail: "未开播"}, false); ok {
		t.Fatal("pre_air (prio 0) must not overwrite auto_user (prio 2)")
	}
	// Download hit resumes and installs 48h resume guard for auto_user
	dlRes := p.handleDownloadAddedResume(ctx, p.cfg, mock.subs[11])
	if !dlRes.Changed || mock.subs[11].State != "R" {
		t.Fatalf("expected download resume to R, got %+v state=%s", dlRes, mock.subs[11].State)
	}
	if ok, _ := p.pauseSubscribe(ctx, p.cfg, mock.subs[11], nil, PauseRecord{Reason: PauseReasonAutoUser, Detail: "再次命中"}, false); ok {
		t.Fatal("48h resume guard should block same-reason re-pause")
	}
	// /subscribe_toggle (external) bypasses resume guard
	toggleMsg := p.executeSubscribeToggleCommand(ctx, p.cfg, "11")
	if !strings.Contains(toggleMsg, "已禁用") || mock.subs[11].State != "S" {
		t.Fatalf("expected toggle to disable sub 11, got %q state=%s", toggleMsg, mock.subs[11].State)
	}

	// 4. Douban fallback pre-air pause
	sub3 := &SubscribeRecord{ID: 12, Name: "豆瓣新剧", Type: MediaTypeTV, DoubanID: "36000001", Season: intPtr(1), State: "R"}
	miDouban := &MediaInfo{Type: MediaTypeTV, MediaSource: "douban", MediaID: "36000001", ReleaseDate: "2027-02-01"}
	preRec := checkPreAirPause(sub3, miDouban, nil, p.cfg, todayDate(now))
	if preRec == nil || preRec.Reason != PauseReasonPreAir {
		t.Fatalf("expected Douban release_date fallback pre_air pause, got %+v", preRec)
	}
}

func TestDownloadTimeoutQueueGraceManualDeleteAndDeletesStore(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.DownloadTimeoutMinutes = 60
	p.cfg.DownloadQueueGraceMultiplier = 2
	p.cfg.DownloadRetryLimit = 2

	sub := &SubscribeRecord{ID: 20, Name: "下载剧", Type: MediaTypeTV, TMDBID: 2020, Season: intPtr(1), TotalEpisode: 10, State: "R"}
	mock.subs[20] = sub

	hash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	p.registerDownloadAdded(ctx, p.cfg, sub, hash, "qb", "Show.S01E01.1080p", "desc", "https://pt.site/download.php?id=9988&passkey=abc", "https://pt.site/details.php?id=9988", "ptsite", []int{1})

	// 1. Queued torrent accumulates queue grace and does NOT timeout at +90m
	p.nowFunc = func() time.Time { return now.Add(90 * time.Minute) }
	infoQueued := NormalizedTorrent{Downloader: "qb", Hash: hash, Title: "Show.S01E01.1080p", Progress: 0.01, QueueWaiting: true, State: "queuedDL"}
	act, _ := p.evaluateTorrentState(ctx, p.cfg, infoQueued, sub)
	if act != "ok" {
		t.Fatalf("queued torrent should be protected by queue grace, got %q", act)
	}

	// 2. Excluded tag "H&R" is ignored even if tracker response matches
	infoHR := NormalizedTorrent{Downloader: "qb", Hash: hash, Progress: 0.01, Tags: []string{"H&R"}, TrackerResponses: []string{"torrent banned"}}
	if actHR, _ := p.evaluateTorrentState(ctx, p.cfg, infoHR, sub); actHR != "ignored" {
		t.Fatalf("H&R tagged torrent must be ignored, got %q", actHR)
	}

	// 3. Tracker keyword triggers delete_tracker
	infoBadTracker := NormalizedTorrent{Downloader: "qb", Hash: hash, Progress: 0.01, TrackerResponses: []string{"Torrent not registered with this tracker"}}
	if actTr, _ := p.evaluateTorrentState(ctx, p.cfg, infoBadTracker, sub); actTr != "delete_tracker" {
		t.Fatalf("expected delete_tracker, got %q", actTr)
	}

	// 4. First real timeout -> "timeout" (failCount=1 < limit=2); second timeout on replacement hash -> "manual_review"
	p.nowFunc = func() time.Time { return now.Add(200 * time.Minute) }
	infoStall := NormalizedTorrent{Downloader: "qb", Hash: hash, Progress: 0.02, State: "stalledDL"}
	if act1, _ := p.evaluateTorrentState(ctx, p.cfg, infoStall, sub); act1 != "timeout" {
		t.Fatalf("expected first timeout deletion, got %q", act1)
	}
	p.handleTorrentDeleted(ctx, p.cfg, sub, hash, "timeout", "stalled", "qb", true, false)

	// Verify 3-layer DeletesStore matches both hash AND canonical site ID across different passkey URL
	if hit, _ := matchDeleteFingerprint(ctx, p.store, []string{hash}, "", "", "", "", true); !hit {
		t.Fatal("expected Layer 1 hash match in DeletesStore")
	}
	if hit, _ := matchDeleteFingerprint(ctx, p.store, nil, "ptsite", "ptsite", "https://pt.site/rss.php?id=9988&passkey=other", "", true); !hit {
		t.Fatal("expected Layer 2 canonical resource identity match in DeletesStore")
	}

	// Replacement torrent for same episode hits retry limit (2/2) -> manual_review
	hash2 := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	p.registerDownloadAdded(ctx, p.cfg, sub, hash2, "qb", "Show.S01E01.v2", "", "", "", "ptsite", []int{1})
	p.nowFunc = func() time.Time { return now.Add(280 * time.Minute) }
	if act2, _ := p.evaluateTorrentState(ctx, p.cfg, NormalizedTorrent{Downloader: "qb", Hash: hash2, Progress: 0.01, State: "stalledDL"}, sub); act2 != "manual_review" {
		t.Fatalf("expected manual_review on 2nd consecutive scope failure, got %q", act2)
	}

	// 5. Manual delete debounce: 1st absent -> no delete; 2nd absent -> manual delete
	mock.downloaders["qb"] = []NormalizedTorrent{} // reachable, empty
	_, del1, _ := p.runDownloadTimeoutCheck(ctx, p.cfg)
	if del1 != 0 {
		t.Fatalf("1st absent poll must debounce, got deleted=%d", del1)
	}
	_, del2, _ := p.runDownloadTimeoutCheck(ctx, p.cfg)
	if del2 != 1 {
		t.Fatalf("2nd consecutive absent poll must trigger manual delete, got deleted=%d", del2)
	}
}

func TestBestVersionAndPostcheckVerifier(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.BestVersionType = "all"
	p.cfg.BestVersionEpisodeToFull = true
	p.cfg.VerifyEnabled = true

	// 1. Movie top priority >= 100 skips best version
	mvTop := &SubscribeRecord{ID: 30, Name: "顶档电影", Type: MediaTypeMovie, TMDBID: 300, CurrentPriority: 100}
	p.startBestVersionOnComplete(ctx, p.cfg, mvTop, nil)
	if len(mock.subs) != 0 {
		t.Fatal("movie with priority >= 100 must skip best-version creation")
	}

	// 2. Movie normal priority creates best-version inheriting priority
	mvLow := &SubscribeRecord{ID: 31, Name: "普通电影", Type: MediaTypeMovie, TMDBID: 301, CurrentPriority: 40, SavePath: "/media/movies"}
	p.startBestVersionOnComplete(ctx, p.cfg, mvLow, nil)
	if len(mock.subs) != 1 {
		t.Fatalf("expected 1 best-version movie created, got %d", len(mock.subs))
	}
	for _, created := range mock.subs {
		if !created.BestVersion || created.CurrentPriority != 40 || created.SavePath != "/media/movies" {
			t.Fatalf("unexpected created best-version movie: %+v", created)
		}
	}

	// 3. Episode best-version -> full best-version in-place conversion preserving ID & episode_priority
	tvEp := &SubscribeRecord{
		ID: 40, Name: "分集洗版剧", Type: MediaTypeTV, TMDBID: 400, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 12, BestVersion: true, BestVersionFull: false,
		CurrentPriority: 50, EpisodePriority: map[string]int{"1": 80, "12": 80},
		CompletedEpisodes: makeRange(1, 12), State: "R", Date: "2026-10-01 00:00:00",
	}
	mock.subs[40] = tvEp
	mock.mediaExists[40] = makeRange(1, 12)
	mock.downloadHistory = []DownloadHistoryRow{
		{TMDBID: 400, Type: MediaTypeTV, Seasons: "S01", Date: "2026-11-01 00:00:00", TorrentName: "Show.S01E01.1080p"},
		{TMDBID: 400, Type: MediaTypeTV, Seasons: "S01", Date: "2026-11-08 00:00:00", TorrentName: "Show.S01E02.1080p"},
	}
	if !p.convertEpisodeBestVersionToFullIfReady(ctx, p.cfg, tvEp, "test") {
		t.Fatal("expected episode->full best version conversion to succeed")
	}
	if !mock.subs[40].BestVersionFull || mock.subs[40].CurrentPriority != 0 || mock.subs[40].State != "N" {
		t.Fatalf("unexpected converted sub: %+v", mock.subs[40])
	}
	if len(mock.subHistory) != 1 {
		t.Fatalf("expected original sub archived to history, got %d", len(mock.subHistory))
	}

	// 4. CompletionVerifier detects TMDB episode growth (12 -> 16), deletes full best-version, and rebuilds S01 E13-E16!
	eps16 := make([]TMDBEpisode, 16)
	for i := 0; i < 16; i++ {
		eps16[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-12-01"}
	}
	mock.tmdbEpisodes["400:1:"] = eps16
	_, rebuilt := p.runCompletionVerifyAll(ctx, p.cfg)
	if rebuilt != 1 {
		t.Fatalf("expected 1 rebuilt subscription for 12->16 growth, got %d", rebuilt)
	}
	if _, stillFull := mock.subs[40]; stillFull {
		t.Fatal("old full best-version #40 should have been removed to unblock added episodes")
	}
	foundRebuilt := false
	for _, s := range mock.subs {
		if s.TMDBID == 400 && s.StartEpisode == 13 && s.TotalEpisode == 16 && !s.BestVersionFull {
			foundRebuilt = true
		}
	}
	if !foundRebuilt {
		t.Fatalf("expected rebuilt subscription covering E13-E16, got %+v", mock.subs)
	}
}

func TestRecognitionGuardPipelineAndRedaction(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.RecognitionGuardMode = "balanced"
	p.cfg.RecognitionGuardCustomConfig = "actions:\n  missing_year: soft_block\nkeywords:\n  allow:\n    - 官方合集\n  hard_block:\n    - 绝对误判词\n"

	sub := &SubscribeRecord{ID: 50, Name: "某番剧", Type: MediaTypeTV, TMDBID: 500, Season: intPtr(1), StartEpisode: 1, TotalEpisode: 12}
	mi := &MediaInfo{Type: MediaTypeTV, TMDBID: 500, Genres: []string{"动画"}}
	mock.recognizeFn = func(title, subtitle, mt string) (*MediaInfo, error) {
		return &MediaInfo{Type: MediaTypeTV, TMDBID: 500}, nil
	}

	// 1. Animation vs Live-Action hard veto (even with allow keyword)
	d1 := p.recGuard.EvaluateSingle(ctx, p.cfg, sub, mi, nil, RecognitionCandidate{Title: "某番剧 真人版 官方合集 S01E01 2026"})
	if d1.FinalAction != "block" || d1.Code != "animation_live_action_conflict" {
		t.Fatalf("expected animation_live_action_conflict hard block, got %+v", d1)
	}

	// 2. Audit mode rewrites block -> observe
	auditCfg := p.cfg
	auditCfg.RecognitionGuardMode = "audit"
	dAudit := p.recGuard.EvaluateSingle(ctx, auditCfg, sub, mi, nil, RecognitionCandidate{Title: "某番剧 真人版 S01E01 2026"})
	if dAudit.FinalAction != "observe" || dAudit.WouldAction != "block" {
		t.Fatalf("audit mode must rewrite block -> observe, got %+v", dAudit)
	}

	// 3. Empty-pool recovery recovers soft_block missing_year
	retained, decs, fb := p.recGuard.FilterBatch(ctx, p.cfg, sub, mi, nil, []RecognitionCandidate{
		{Title: "某番剧 S01E01 1080p"},
	})
	if !fb || len(retained) != 1 || decs[0].FinalAction != "observe" {
		t.Fatalf("expected empty-pool recovery for soft_block, got fb=%v retained=%d dec=%+v", fb, len(retained), decs)
	}

	// 4. Redaction regexes (RE2 safe)
	rawLog := "cookie sid=secret123 url=https://pt.me/dl?passkey=xyz path=/volume2/media/movie.mkv"
	redacted := RedactAuditText(rawLog)
	if strings.Contains(redacted, "secret123") || strings.Contains(redacted, "passkey=xyz") || strings.Contains(redacted, "/volume2/media") {
		t.Fatalf("sensitive values leaked in redaction: %q", redacted)
	}
}

func TestTwoStageSubscriptionCleanupAndNotificationsAndUI(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.SubscriptionCleanupHistoryType = "tv"
	p.cfg.SubscriptionCleanupHistoryScenes = []string{"best_version_episode"}

	sub := &SubscribeRecord{
		ID: 60, Name: "清理剧", Type: MediaTypeTV, TMDBID: 600, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 12, BestVersion: true, BestVersionFull: false,
		Backdrop: "/backdrop600.jpg", Username: "admin",
	}
	mock.transferHistory = []TransferHistoryEntry{
		{ID: 901, TMDBID: 600, Type: MediaTypeTV, Seasons: "S01", Episodes: "E01", Src: "/dl/ep1.mkv", Dest: "/lib/ep1.mkv"},
		{ID: 902, TMDBID: 600, Type: MediaTypeTV, Seasons: "S01", Episodes: "E02", Src: "/dl/ep2.mkv", Dest: "/lib/ep2.mkv"},
	}

	// Stage 1: Download E01 -> deletes src for #901 only, creates Stage-2 snapshot
	p.handleDownloadStageHistoryCleanup(ctx, p.cfg, sub, "Show.S01E01.2160p", []int{1})
	if len(mock.deletedTransfers) != 1 || mock.deletedTransfers[0].ID != 901 || !mock.deletedTransfers[0].Src || mock.deletedTransfers[0].Dest {
		t.Fatalf("Stage 1 must delete only src for E01 (#901), got %+v", mock.deletedTransfers)
	}

	// Stage 2: TransferComplete E01 -> deletes dest for #901
	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 600, MediaTypeTV, intPtr(1), intPtr(1), "/lib/Show.S01E01.2160p.mkv")
	if len(mock.deletedTransfers) != 2 || !mock.deletedTransfers[1].Dest {
		t.Fatalf("Stage 2 must delete dest for E01, got %+v", mock.deletedTransfers)
	}

	// Verify image vs text-only notification footer rule
	reqWithImg := p.buildStructuredNotifyRequest(notifyPayload{NoticeType: NoticePending, Title: "T", Sub: sub, Reason: "R"})
	if reqWithImg.Image == "" || strings.Contains(reqWithImg.Text, "来源：") {
		t.Fatalf("image card must carry image and omit footer, got img=%q text=%q", reqWithImg.Image, reqWithImg.Text)
	}
	reqNoImg := p.buildStructuredNotifyRequest(notifyPayload{NoticeType: NoticeMaintenance, Title: "T", ForceNoImage: true})
	if reqNoImg.Image != "" || !strings.Contains(reqNoImg.Text, "来源："+pluginName) {
		t.Fatalf("text-only notice must include plugin footer, got img=%q text=%q", reqNoImg.Image, reqNoImg.Text)
	}

	// Verify UISchema, /summary and /config incremental save
	schema, err := p.UISchema(ctx)
	if err != nil || schema == nil || len(schema.Tabs) < 6 {
		t.Fatalf("expected rich multi-tab UISchema, got err=%v tabs=%d", err, len(schema.Tabs))
	}
	resp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/summary"})
	if resp.StatusCode != 200 || !strings.Contains(string(resp.Body), "pending_count") {
		t.Fatalf("unexpected /summary response: %d %s", resp.StatusCode, string(resp.Body))
	}
}

func TestPostDownloadInterceptionAndLegacyTakeoverAndNoDownloadReset(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	// 1. Post-download interception: skip_deletion deletes re-added torrent matching fingerprint
	sub := &SubscribeRecord{ID: 70, Name: "某番剧", Type: MediaTypeTV, TMDBID: 700, Season: intPtr(1), StartEpisode: 1, TotalEpisode: 12, State: "R"}
	mock.subs[70] = sub
	mock.mediaInfos[70] = &MediaInfo{Type: MediaTypeTV, TMDBID: 700, Genres: []string{"动画"}, TMDBFound: true}
	oldHash := "cccccccccccccccccccccccccccccccccccccccc"
	saveDeleteFingerprint(ctx, p.store, TorrentTask{Hash: oldHash, SubscribeID: 70, Title: "BadSeed", Enclosure: "https://pt.me/dl?id=777&passkey=1"}, "timeout", now)

	reAdded := TorrentTask{Hash: oldHash, SubscribeID: 70, Downloader: "qb", Title: "BadSeed", Enclosure: "https://pt.me/dl?id=777&passkey=2"}
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool { m[oldHash] = reAdded; return true })
	if !p.postCheckNewDownload(ctx, p.cfg, sub, reAdded) {
		t.Fatal("expected postCheckNewDownload to intercept recently deleted fingerprint")
	}
	if len(mock.deletedTorrents) != 1 {
		t.Fatalf("expected 1 deleted torrent via skip_deletion, got %v", mock.deletedTorrents)
	}

	// 2. Post-download interception: recognition_guard audit mode observes only; balanced mode deletes
	badHash := "dddddddddddddddddddddddddddddddddddddddd"
	badTask := TorrentTask{Hash: badHash, SubscribeID: 70, Downloader: "qb", Title: "某番剧 真人版 S01E01 2026"}
	p.cfg.RecognitionGuardMode = "audit"
	p.cfg.RecognitionGuardNotify = "all"
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool { m[badHash] = badTask; return true })
	if p.postCheckNewDownload(ctx, p.cfg, sub, badTask) {
		t.Fatal("audit mode must NOT delete torrent")
	}
	badHash2 := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	badTask2 := TorrentTask{Hash: badHash2, SubscribeID: 70, Downloader: "qb", Title: "某番剧 真人版 S01E02 2026"}
	p.cfg.RecognitionGuardMode = "balanced"
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool { m[badHash2] = badTask2; return true })
	if !p.postCheckNewDownload(ctx, p.cfg, sub, badTask2) {
		t.Fatal("balanced mode must delete animation_live_action_conflict torrent")
	}

	// 3. Legacy SubscribeAssistantMod [待定] 99-ep seamless takeover & ended release preserving user note
	legacyEnded := &SubscribeRecord{
		ID: 71, Name: "已完结旧待定剧", Type: MediaTypeTV, TMDBID: 701, Season: intPtr(1),
		TotalEpisode: 99, State: "R", UserNote: "[待定] 保留原备注",
		Note: map[string]any{"manual_total_episode": true},
	}
	mock.subs[71] = legacyEnded
	mock.mediaInfos[71] = &MediaInfo{Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "701", TMDBID: 701, Status: "Ended", TMDBFound: true}
	eps24 := make([]TMDBEpisode, 24)
	for i := 0; i < 24; i++ {
		eps24[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-08-01"}
	}
	mock.tmdbEpisodes["701:1:"] = eps24
	p.handleMetaCheckSubscription(ctx, p.cfg, legacyEnded)
	if mock.subs[71].TotalEpisode != 24 || mock.subs[71].UserNote != "保留原备注" || isManualTotalEpisode(mock.subs[71]) {
		t.Fatalf("legacy ended sub should release cleanly to 24 eps & keep note, got total=%d note=%q manual=%v",
			mock.subs[71].TotalEpisode, mock.subs[71].UserNote, isManualTotalEpisode(mock.subs[71]))
	}

	// 4. Reset task restores pre_air pause & pending, but preserves external/auto_user pauses
	subPre := &SubscribeRecord{ID: 72, Name: "未开播", Type: MediaTypeTV, Season: intPtr(1), State: "R"}
	subExt := &SubscribeRecord{ID: 73, Name: "手动停", Type: MediaTypeTV, Season: intPtr(1), State: "R"}
	mock.subs[72] = subPre
	mock.subs[73] = subExt
	_, _ = p.pauseSubscribe(ctx, p.cfg, subPre, nil, PauseRecord{Reason: PauseReasonPreAir, Detail: "未开播"}, false)
	_, _ = p.pauseSubscribe(ctx, p.cfg, subExt, nil, PauseRecord{Reason: PauseReasonExternal, Detail: "手动"}, false)
	p.executeResetTasks(ctx, p.cfg)
	if mock.subs[72].State != "R" {
		t.Fatalf("reset should restore pre_air pause to R, got %s", mock.subs[72].State)
	}
	if mock.subs[73].State != "S" {
		t.Fatalf("reset must NOT restore external pause, got %s", mock.subs[73].State)
	}
}

func TestConcurrentMetaCheckAndSilentTakeover(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.Notify = true
	p.cfg.PauseEnhancedEnabled = false
	p.cfg.AutoTVPendingEpisodes = 41
	p.cfg.AutoTVPendingDays = 14
	p.cfg.PendingLockEpisodes = 99

	// Track which subscription IDs hit FetchMediaInfo
	fetchedIDs := map[int64]int{}
	var fetchMu sync.Mutex
	origAPI := mock
	spy := &spyFetchHostAPI{
		mockHostAPI: origAPI,
		onFetch: func(id int64) {
			fetchMu.Lock()
			fetchedIDs[id]++
			fetchMu.Unlock()
		},
	}
	p.api = spy

	// 1. Active movies & full-BV TV should be fast-skipped (zero FetchMediaInfo calls)
	mock.subs[101] = &SubscribeRecord{ID: 101, Name: "电影A", Type: MediaTypeMovie, TMDBID: 1001, State: "R"}
	mock.subs[102] = &SubscribeRecord{ID: 102, Name: "全集洗版剧", Type: MediaTypeTV, TMDBID: 1002, Season: intPtr(1), BestVersion: true, BestVersionFull: true, State: "R"}
	// 2. Externally paused movie should still be adopted without calling TMDB
	mock.subs[103] = &SubscribeRecord{ID: 103, Name: "手动暂停电影", Type: MediaTypeMovie, TMDBID: 1003, State: "S"}

	// 3. Already-tagged [待定] ongoing TV shows -> silent takeover (0 notifications)
	for i := int64(201); i <= 206; i++ {
		mock.subs[i] = &SubscribeRecord{
			ID: i, Name: "存量待定剧" + strconvI(int(i)), Type: MediaTypeTV, TMDBID: int(2000 + i),
			Season: intPtr(1), TotalEpisode: 99, State: "R", UserNote: "[待定] 旧备注",
			Note: map[string]any{"manual_total_episode": true},
		}
		mock.mediaInfos[i] = &MediaInfo{
			Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: strconvI(int(2000 + i)),
			TMDBID: int(2000 + i), Status: "Returning Series", TMDBFound: true,
		}
		mock.tmdbEpisodes[strconvI(int(2000+i))+":1:"] = []TMDBEpisode{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-10"},
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-24"},
		}
	}

	// 4. Brand-new untagged ongoing TV show -> enters pending AND sends 1 notification
	mock.subs[301] = &SubscribeRecord{
		ID: 301, Name: "新开播热剧", Type: MediaTypeTV, TMDBID: 3001,
		Season: intPtr(1), TotalEpisode: 12, State: "R",
	}
	mock.mediaInfos[301] = &MediaInfo{
		Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "3001",
		TMDBID: 3001, Status: "Returning Series", TMDBFound: true,
	}
	mock.tmdbEpisodes["3001:1:"] = []TMDBEpisode{
		{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-10"},
		{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-24"},
	}

	summary, err := p.runMetaCheck(ctx)
	if err != nil {
		t.Fatalf("runMetaCheck failed: %v", err)
	}
	if !strings.Contains(summary, "元数据巡检") {
		t.Fatalf("unexpected summary: %s", summary)
	}

	// Verify movies & full-BV never called TMDB
	for _, skippedID := range []int64{101, 102, 103} {
		if fetchedIDs[skippedID] != 0 {
			t.Fatalf("sub %d should NOT call FetchMediaInfo when pause_enhanced_enabled=false, got %d calls", skippedID, fetchedIDs[skippedID])
		}
	}
	// Verify paused movie was still adopted as external pause
	if rec := p.getPauseRecord(ctx, 103); rec == nil || rec.Reason != PauseReasonExternal {
		t.Fatalf("expected paused movie #103 to be adopted as external pause, got %+v", rec)
	}
	// Verify ONLY the brand-new untagged show (#301) sent a notification; the 6 legacy [待定] shows were silent
	if len(mock.notifies) != 1 {
		t.Fatalf("expected exactly 1 pending notify (for #301 only), got %d: %+v", len(mock.notifies), mock.notifies)
	}
	if !strings.Contains(mock.notifies[0].Title, "新开播热剧") {
		t.Fatalf("expected notify title for 新开播热剧, got %q", mock.notifies[0].Title)
	}
	if !strings.Contains(mock.notifies[0].Text, "共 2 集") || strings.Contains(mock.notifies[0].Text, "共 99 集") {
		t.Fatalf("expected pending notify to show real TMDB count (2) not lock (99), got %q", mock.notifies[0].Text)
	}
	// Verify all 6 legacy shows + 1 new show are tracked as pending
	for _, id := range []int64{201, 202, 203, 204, 205, 206, 301} {
		if !p.hasActivePendingSources(ctx, id) {
			t.Fatalf("expected sub %d to have active pending source", id)
		}
	}

	// Run common-check concurrently with empty NoDownloadActions -> must NOT call FetchMediaInfo for active movies #101/#102
	commonMsg, err := p.runCommonCheck(ctx)
	if err != nil || !strings.Contains(commonMsg, "通用巡检") {
		t.Fatalf("runCommonCheck failed: err=%v msg=%q", err, commonMsg)
	}
	if fetchedIDs[101] != 0 || fetchedIDs[102] != 0 {
		t.Fatalf("runCommonCheck must skip TMDB for movies when NoDownloadActions is empty, got 101=%d 102=%d", fetchedIDs[101], fetchedIDs[102])
	}
}

type spyFetchHostAPI struct {
	*mockHostAPI
	onFetch func(id int64)
}

func (s *spyFetchHostAPI) FetchMediaInfo(ctx context.Context, sub *SubscribeRecord) (*MediaInfo, error) {
	if sub != nil && s.onFetch != nil {
		s.onFetch(sub.ID)
	}
	return s.mockHostAPI.FetchMediaInfo(ctx, sub)
}
