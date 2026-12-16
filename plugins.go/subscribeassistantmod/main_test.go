package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestEvaluateTVPendingPure(t *testing.T) {
	now := time.Date(2026, 12, 16, 18, 0, 0, 0, time.Local)
	cfg := Config{
		AutoTVPending:               true,
		AutoTVPendingDays:           14,
		AutoTVPendingEpisodes:       41,
		AutoUpdateTVPendingEpisodes: 99,
	}

	// Case 1: New show with only 1 episode on TMDB, not ended, no air_date -> pending
	ev1 := evaluateTVPendingPure(&tmdbTVDetail{
		ID:     345806,
		Name:   "好女无双",
		Status: "Returning Series",
		Seasons: []tmdbSeasonInfo{
			{SeasonNumber: 1, AirDate: "", EpisodeCount: 1},
		},
	}, []tmdbEpisodeInfo{
		{EpisodeNumber: 1, AirDate: "", EpisodeType: "standard"},
	}, 1, cfg, now)
	if !ev1.TVPending || ev1.Completed {
		t.Fatalf("expected pending=true completed=false for new 1-ep show, got %+v", ev1)
	}

	// Case 2: Ongoing show with 50 episodes (>41) aired 5 days ago (<14d) -> pending by days
	ev2 := evaluateTVPendingPure(&tmdbTVDetail{
		ID:     10002,
		Name:   "新番",
		Status: "Returning Series",
		Seasons: []tmdbSeasonInfo{
			{SeasonNumber: 1, AirDate: "2026-12-11", EpisodeCount: 50},
		},
	}, nil, 1, cfg, now)
	if !ev2.TVPending || ev2.Completed {
		t.Fatalf("expected pending=true by days, got %+v", ev2)
	}

	// Case 3: Show with finale episode marked -> completed, NOT pending
	ev3 := evaluateTVPendingPure(&tmdbTVDetail{
		ID:     10003,
		Name:   "已定集数剧",
		Status: "Returning Series",
		Seasons: []tmdbSeasonInfo{
			{SeasonNumber: 1, AirDate: "2026-12-01", EpisodeCount: 12},
		},
	}, []tmdbEpisodeInfo{
		{EpisodeNumber: 1, AirDate: "2026-12-01", EpisodeType: "standard"},
		{EpisodeNumber: 12, AirDate: "2026-12-20", EpisodeType: "finale"},
	}, 1, cfg, now)
	if ev3.TVPending || !ev3.Completed {
		t.Fatalf("expected completed=true pending=false when finale exists, got %+v", ev3)
	}

	// Case 4: Ended show -> completed, NOT pending
	ev4 := evaluateTVPendingPure(&tmdbTVDetail{
		ID:     10004,
		Name:   "已完结剧",
		Status: "Ended",
		Seasons: []tmdbSeasonInfo{
			{SeasonNumber: 1, AirDate: "2026-12-10", EpisodeCount: 8},
		},
	}, nil, 1, cfg, now)
	if ev4.TVPending || !ev4.Completed {
		t.Fatalf("expected completed=true pending=false for Ended show, got %+v", ev4)
	}

	// Case 5: Long-running anime (200 eps, aired >14d ago, not ended) -> NOT pending
	ev5 := evaluateTVPendingPure(&tmdbTVDetail{
		ID:     10005,
		Name:   "凡人修仙传",
		Status: "Returning Series",
		Seasons: []tmdbSeasonInfo{
			{SeasonNumber: 1, AirDate: "2020-07-25", EpisodeCount: 211},
		},
	}, nil, 1, cfg, now)
	if ev5.TVPending || ev5.Completed {
		t.Fatalf("expected pending=false for 211-ep old show, got %+v", ev5)
	}
}

func TestPendingHelpers(t *testing.T) {
	if got := computeLockedTotal(99, 1, 1, 1); got != 99 {
		t.Fatalf("expected 99, got %d", got)
	}
	if got := computeLockedTotal(99, 211, 211, 1); got != 211 {
		t.Fatalf("must not shrink long show, got %d", got)
	}
	if got := addPendingNoteTag(""); got != "[待定]" {
		t.Fatalf("expected [待定], got %q", got)
	}
	if got := addPendingNoteTag("追剧备注"); got != "[待定] 追剧备注" {
		t.Fatalf("expected '[待定] 追剧备注', got %q", got)
	}
	if got := addPendingNoteTag("[待定] 追剧备注"); got != "[待定] 追剧备注" {
		t.Fatalf("must be idempotent, got %q", got)
	}
	if got := removePendingNoteTag("[待定] 追剧备注"); got != "追剧备注" {
		t.Fatalf("expected '追剧备注', got %q", got)
	}
	if got := removePendingNoteTag("[待定]"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got := targetStateForPending("P", true); got != "R" {
		t.Fatalf("expected R for legacy P, got %q", got)
	}
	if got := targetStateForPending("N", true); got != "N" {
		t.Fatalf("must keep N as N for initial search, got %q", got)
	}
}

func TestBuildChangeNotifyRequestSingleCard(t *testing.T) {
	now := time.Date(2026, 12, 16, 21, 15, 0, 0, time.Local)
	cfg := Config{
		AutoTVPendingDays:           14,
		AutoTVPendingEpisodes:       41,
		AutoUpdateTVPendingEpisodes: 99,
	}

	// Single show with backdrop, poster, and multi-line overview -> card format (no Markdown tables)
	req := buildChangeNotifyRequest([]pendingChangeItem{
		{
			Name:          "好女无双",
			Year:          "2026",
			Season:        1,
			TMDBID:        345806,
			Icon:          "🛡️",
			Action:        "进入待定保护",
			TableAction:   "🛡️ 进入待定保护",
			EpisodeChange: "1 → 99",
			TableEpisode:  "1 → **99**",
			Reason:        "TMDB 未完结且集数 1 ≤ 41",
			Overview:      "第一行剧情简介。\n第二行剧情简介，讲述女主逆袭的故事。",
			Backdrop:      "/backdrop_abc.jpg",
			Poster:        "/poster_xyz.jpg",
		},
	}, 1, 0, 0, 54, cfg, now)

	if req.MType != "订阅" {
		t.Fatalf("unexpected MType: %q", req.MType)
	}
	if req.Title != "🛡️ 好女无双 (2026) S01 · 进入待定保护" {
		t.Fatalf("unexpected Title: %q", req.Title)
	}
	if req.Image != "https://image.tmdb.org/t/p/w500/backdrop_abc.jpg" {
		t.Fatalf("expected backdrop preferred, got %q", req.Image)
	}
	if req.Link != "https://www.themoviedb.org/tv/345806" {
		t.Fatalf("unexpected Link: %q", req.Link)
	}
	if strings.Contains(req.Text, "| --- |") {
		t.Fatalf("single-show notification must not use Markdown table: %s", req.Text)
	}
	for _, want := range []string{
		"📡 状态：进入待定保护",
		"🔢 集数：1 → 99",
		"🔗 链接：[TMDB 详情](https://www.themoviedb.org/tv/345806)",
		"📋 原因：TMDB 未完结且集数 1 ≤ 41",
		"📝 简介：第一行剧情简介。 第二行剧情简介，讲述女主逆袭的故事。",
		"⏰ 时间：2026-12-16 21:15:00",
	} {
		if !strings.Contains(req.Text, want) {
			t.Fatalf("missing %q in single card text:\n%s", want, req.Text)
		}
	}

	// Single show without backdrop -> falls back to poster; omits overview when empty
	req2 := buildChangeNotifyRequest([]pendingChangeItem{
		{
			Name:          "请再好好活一次",
			Year:          "2026-11-01",
			Season:        1,
			TMDBID:        99999,
			Icon:          "✅",
			Action:        "解除待定恢复",
			TableAction:   "✅ 解除待定",
			EpisodeChange: "99 → 30",
			TableEpisode:  "99 → **30**",
			Reason:        "TMDB 第 30 集已标记 finale 大结局（共 30 集）",
			Backdrop:      "",
			Poster:        "https://image.tmdb.org/t/p/w500/poster_only.jpg",
		},
	}, 0, 0, 1, 52, cfg, now)

	if req2.Image != "https://image.tmdb.org/t/p/w500/poster_only.jpg" {
		t.Fatalf("expected poster fallback, got %q", req2.Image)
	}
	if req2.Title != "✅ 请再好好活一次 (2026) S01 · 解除待定恢复" {
		t.Fatalf("unexpected release Title: %q", req2.Title)
	}
	if strings.Contains(req2.Text, "📝 简介：") {
		t.Fatalf("empty overview should be omitted:\n%s", req2.Text)
	}
}

func TestBuildChangeNotifyRequestMultiTable(t *testing.T) {
	now := time.Date(2026, 12, 16, 21, 15, 0, 0, time.Local)
	cfg := Config{
		AutoTVPendingDays:           14,
		AutoTVPendingEpisodes:       41,
		AutoUpdateTVPendingEpisodes: 99,
	}

	req := buildChangeNotifyRequest([]pendingChangeItem{
		{
			Name:         "剧集A",
			Season:       1,
			TMDBID:       1001,
			Icon:         "🛡️",
			Action:       "进入待定保护",
			TableAction:  "🛡️ 进入待定保护",
			TableEpisode: "1 → **99**",
			Reason:       "TMDB 未完结且集数 1 ≤ 41",
		},
		{
			Name:         "剧集B",
			Season:       2,
			TMDBID:       1002,
			Icon:         "✅",
			Action:       "解除待定恢复",
			TableAction:  "✅ 解除待定",
			TableEpisode: "99 → **24**",
			Reason:       "TMDB 剧集状态为 Ended（已完结，共 24 集）",
		},
	}, 1, 0, 1, 53, cfg, now)

	if req.Title != "🛡️ 订阅助手：待定状态变更（共 2 项）" {
		t.Fatalf("unexpected multi Title: %q", req.Title)
	}
	if req.Image != "" || req.Link != "" {
		t.Fatalf("multi table notify should not set single Image/Link, got image=%q link=%q", req.Image, req.Link)
	}
	if !strings.Contains(req.Text, "| 🛡️ 新增待定 | 🔄 旧P修复 | ✅ 解除待定 | 📌 当前待定 |") {
		t.Fatalf("missing summary table header:\n%s", req.Text)
	}
	if !strings.Contains(req.Text, "| 剧集 | 状态变更 | 总集数 | 原因 |") {
		t.Fatalf("missing detail table header:\n%s", req.Text)
	}
	if !strings.Contains(req.Text, "[剧集A S01](https://www.themoviedb.org/tv/1001)") ||
		!strings.Contains(req.Text, "[剧集B S02](https://www.themoviedb.org/tv/1002)") {
		t.Fatalf("missing show links in multi table:\n%s", req.Text)
	}
}

func intPtr(v int) *int { return &v }

func TestNewSubWatchIntervalConfigClamping(t *testing.T) {
	p := NewPlugin()
	if p.cfg.NewSubWatchInterval != 10 {
		t.Fatalf("expected default 10s, got %d", p.cfg.NewSubWatchInterval)
	}
	// Legacy config without key preserves default 10s
	p.applyConfigMap(map[string]any{"enabled": true})
	if p.cfg.NewSubWatchInterval != 10 {
		t.Fatalf("expected legacy config to keep default 10s, got %d", p.cfg.NewSubWatchInterval)
	}
	// Clamp below minimum 5s
	p.applyConfigMap(map[string]any{"new_sub_watch_interval": 2})
	if p.cfg.NewSubWatchInterval != 5 {
		t.Fatalf("expected clamped to 5s, got %d", p.cfg.NewSubWatchInterval)
	}
	// Clamp above maximum 60s
	p.applyConfigMap(map[string]any{"new_sub_watch_interval": 180})
	if p.cfg.NewSubWatchInterval != 60 {
		t.Fatalf("expected clamped to 60s, got %d", p.cfg.NewSubWatchInterval)
	}
	// Explicit 0 disables watcher
	p.applyConfigMap(map[string]any{"new_sub_watch_interval": 0})
	if p.cfg.NewSubWatchInterval != 0 {
		t.Fatalf("expected 0 to disable watcher, got %d", p.cfg.NewSubWatchInterval)
	}
}

func TestShouldProtectUnindexedTV(t *testing.T) {
	cfg := Config{
		AutoTVPending:         true,
		AutoTVPendingDays:     14,
		AutoTVPendingEpisodes: 41,
	}
	// TotalEpisode == 0 (unindexed new show) -> protect
	if !shouldProtectUnindexedTV(&mpSubscribeDetail{TotalEpisode: 0}, tvPendingEval{TMDBFound: false}, cfg) {
		t.Fatalf("expected 0-ep unindexed TV to be protected")
	}
	// TotalEpisode == 1 (unindexed / TMDB blip) -> protect
	if !shouldProtectUnindexedTV(&mpSubscribeDetail{TotalEpisode: 1}, tvPendingEval{TMDBFound: false}, cfg) {
		t.Fatalf("expected 1-ep unindexed TV to be protected")
	}
	// TotalEpisode == 2 -> do not blindly lock
	if shouldProtectUnindexedTV(&mpSubscribeDetail{TotalEpisode: 2}, tvPendingEval{TMDBFound: false}, cfg) {
		t.Fatalf("expected 2-ep unindexed TV not to be blindly locked")
	}
	// TMDBFound == true -> handled by normal TMDB evaluation
	if shouldProtectUnindexedTV(&mpSubscribeDetail{TotalEpisode: 1}, tvPendingEval{TMDBFound: true}, cfg) {
		t.Fatalf("expected TMDBFound=true to skip unindexed fallback")
	}
}

func TestFindNewWatchCandidateIDs(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 5, 0, 0, time.Local)
	p := NewPlugin()
	cfg := p.cfg
	p.pendingTasks = map[string]*PendingTask{
		// Already evaluated and protected -> skip
		"100": {
			SubscribeID:     100,
			TVPending:       true,
			TMDBFound:       true,
			LastCheckedUnix: now.Add(-1 * time.Minute).Unix(),
		},
		// Already evaluated Ended show (legacy KV without TMDBFound flag) -> skip
		"101": {
			SubscribeID:     101,
			TVPending:       false,
			TMDBStatus:      "Ended",
			TMDBEpisodes:    24,
			LastCheckedUnix: now.Add(-1 * time.Minute).Unix(),
		},
		// Download-added stub without TMDB check yet -> must evaluate
		"102": {
			SubscribeID:     102,
			DownloadPending: true,
			LastCheckedUnix: 0,
		},
		// Legacy KV unindexed 0-ep show (like #1657) -> must evaluate & protect
		"103": {
			SubscribeID:     103,
			TVPending:       false,
			TMDBEpisodes:    0,
			TMDBStatus:      "",
			LastCheckedUnix: now.Add(-5 * time.Minute).Unix(),
		},
		// TMDB failure with retry backoff NOT elapsed (12-ep show) -> skip
		"104": {
			SubscribeID:     104,
			TVPending:       false,
			TMDBFound:       false,
			LastCheckedUnix: now.Add(-2 * time.Minute).Unix(),
			RetryAfterUnix:  now.Add(8 * time.Minute).Unix(),
		},
		// TMDB failure with retry backoff ELAPSED -> must retry
		"105": {
			SubscribeID:     105,
			TVPending:       false,
			TMDBFound:       false,
			LastCheckedUnix: now.Add(-12 * time.Minute).Unix(),
			RetryAfterUnix:  now.Add(-2 * time.Minute).Unix(),
		},
		// Already unindexed-protected -> skip (do not hammer TMDB every 10s)
		"106": {
			SubscribeID:      106,
			TVPending:        true,
			UnindexedPending: true,
			TMDBFound:        false,
			LastCheckedUnix:  now.Add(-1 * time.Minute).Unix(),
		},
	}

	subs := []pluginsdk.SubscribeItem{
		{ID: 100, Name: "已保护剧", Type: "电视剧", State: "R", TotalEpisode: intPtr(99)},
		{ID: 101, Name: "已完结老剧", Type: "电视剧", State: "R", TotalEpisode: intPtr(24)},
		{ID: 102, Name: "下载建壳剧", Type: "电视剧", State: "R", TotalEpisode: intPtr(1)},
		{ID: 103, Name: "反常的世界", Type: "电视剧", State: "R", TotalEpisode: nil},
		{ID: 104, Name: "退避中12集剧", Type: "电视剧", State: "R", TotalEpisode: intPtr(12)},
		{ID: 105, Name: "退避到期12集剧", Type: "电视剧", State: "R", TotalEpisode: intPtr(12)},
		{ID: 106, Name: "已未收录保护剧", Type: "电视剧", State: "R", TotalEpisode: intPtr(99), UserNote: "[待定]"},
		{ID: 201, Name: "刚加的1集新剧", Type: "电视剧", State: "N", TotalEpisode: intPtr(1)},
		{ID: 202, Name: "刚加的电影", Type: "电影", State: "N"},
		{ID: 203, Name: "洗版剧", Type: "电视剧", State: "N", BestVersion: true},
		{ID: 204, Name: "暂停剧", Type: "电视剧", State: "S", TotalEpisode: intPtr(1)},
	}

	got := p.findNewWatchCandidateIDs(subs, cfg, now)
	want := map[int64]bool{102: true, 103: true, 105: true, 201: true}
	if len(got) != len(want) {
		t.Fatalf("unexpected candidates: got=%v want=%v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("missing candidate %d in %v", id, got)
		}
	}
}

func TestWatchNewSubscribesEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 1, 10, 0, time.Local)

	var mu sync.Mutex
	subStore := map[int64]*mpSubscribeDetail{
		1656: {
			ID:           1656,
			Name:         "隐瞒之事",
			Year:         "2026",
			Type:         "电视剧",
			TMDBID:       254364,
			Season:       1,
			State:        "N",
			TotalEpisode: 1,
			LackEpisode:  1,
		},
		1657: {
			ID:           1657,
			Name:         "反常的世界",
			Year:         "2026",
			Type:         "电视剧",
			TMDBID:       0,
			Season:       1,
			State:        "N",
			TotalEpisode: 0,
			LackEpisode:  0,
		},
	}
	var putPatches []map[string]any
	var sentNotifies []pluginsdk.NotifyMessageRequest
	tmdbIndexed1657 := false
	netFetchCalls := 0

	// Mock MP REST API server
	mpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/subscribe":
			mu.Lock()
			var list []*mpSubscribeDetail
			for _, d := range subStore {
				cp := *d
				list = append(list, &cp)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/subscribe/"):
			var id int64
			if strings.HasSuffix(r.URL.Path, "/1656") {
				id = 1656
			} else if strings.HasSuffix(r.URL.Path, "/1657") {
				id = 1657
			}
			mu.Lock()
			d := subStore[id]
			var cp mpSubscribeDetail
			if d != nil {
				cp = *d
			}
			mu.Unlock()
			if d == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(cp)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/subscribe":
			var patch map[string]any
			_ = json.NewDecoder(r.Body).Decode(&patch)
			id := toInt64(patch["id"])
			mu.Lock()
			putPatches = append(putPatches, patch)
			if d := subStore[id]; d != nil {
				if v, ok := patch["state"].(string); ok {
					d.State = v
				}
				if v, ok := patch["total_episode"]; ok {
					d.TotalEpisode = int(toInt64(v))
					d.LackEpisode = d.TotalEpisode
				}
				if v, ok := patch["user_note"].(string); ok {
					d.UserNote = v
				}
				if v, ok := patch["manual_total_episode"].(bool); ok {
					if d.Note == nil {
						d.Note = map[string]any{}
					}
					d.Note["manual_total_episode"] = v
				}
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mpSrv.Close()

	// Mock Unix Socket Host Bridge
	sockPath := filepath.Join(t.TempDir(), "host.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	hostMux := http.NewServeMux()
	hostMux.HandleFunc("/host/v1/subscribes", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		items := make([]pluginsdk.SubscribeItem, 0, len(subStore))
		for _, d := range subStore {
			tot := d.TotalEpisode
			sn := d.Season
			var totPtr *int
			if tot > 0 {
				tCopy := tot
				totPtr = &tCopy
			}
			items = append(items, pluginsdk.SubscribeItem{
				ID:           d.ID,
				Name:         d.Name,
				Year:         d.Year,
				Type:         d.Type,
				TMDBID:       d.TMDBID,
				Season:       &sn,
				State:        d.State,
				TotalEpisode: totPtr,
				UserNote:     d.UserNote,
			})
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	})
	hostMux.HandleFunc("/host/v1/downloaders", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []pluginsdk.DownloaderSnapshot{}})
	})
	hostMux.HandleFunc("/host/v1/kv/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(pluginsdk.KVEntry{Found: false})
			return
		}
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	hostMux.HandleFunc("/host/v1/metadata/tmdb/match", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		indexed := tmdbIndexed1657
		mu.Unlock()
		if indexed {
			_ = json.NewEncoder(w).Encode(pluginsdk.TMDBMetadataResponse{TMDBID: 9991657, Title: "反常的世界", MediaType: "tv"})
			return
		}
		_ = json.NewEncoder(w).Encode(pluginsdk.TMDBMetadataResponse{})
	})
	hostMux.HandleFunc("/host/v1/net/fetch", func(w http.ResponseWriter, r *http.Request) {
		var req pluginsdk.NetFetchRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		netFetchCalls++
		mu.Unlock()
		switch {
		case strings.Contains(req.URL, "/tv/254364/season/1"):
			_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
				StatusCode: 200,
				Body:       `{"episodes":[{"episode_number":1,"air_date":"2026-12-16","episode_type":"standard"}]}`,
			})
		case strings.Contains(req.URL, "/tv/254364"):
			_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
				StatusCode: 200,
				Body:       `{"id":254364,"name":"隐瞒之事","status":"Returning Series","first_air_date":"2026-12-16","seasons":[{"season_number":1,"air_date":"2026-12-16","episode_count":1}]}`,
			})
		case strings.Contains(req.URL, "/tv/9991657"):
			_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
				StatusCode: 200,
				Body:       `{"id":9991657,"name":"反常的世界","status":"Ended","first_air_date":"2026-12-16","seasons":[{"season_number":1,"air_date":"2026-12-16","episode_count":24}]}`,
			})
		default:
			_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{StatusCode: 404, Body: `{}`})
		}
	})
	hostMux.HandleFunc("/host/v1/notify/send", func(w http.ResponseWriter, r *http.Request) {
		var req pluginsdk.NotifyMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		sentNotifies = append(sentNotifies, req)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(pluginsdk.NotifySendResponse{Success: true})
	})
	hostSrv := &http.Server{Handler: hostMux}
	go func() { _ = hostSrv.Serve(ln) }()
	defer hostSrv.Close()

	p := NewPlugin()
	p.nowFunc = func() time.Time { return now }
	p.host = pluginsdk.NewHostClient(sockPath, "test-token")
	p.cfg.Enabled = true
	p.cfg.MPAPIURL = mpSrv.URL
	p.cfg.MPAPIToken = "mock-token"

	ctx := context.Background()

	// Step 1: First watch tick immediately locks BOTH 1-ep TMDB show (#1656) and 0-ep unindexed show (#1657)
	// while keeping state="N" so MP-Go's initial search still runs normally.
	p.watchNewSubscribes(ctx)

	mu.Lock()
	s1656 := *subStore[1656]
	s1657 := *subStore[1657]
	callsAfterFirst := netFetchCalls
	patchCountAfterFirst := len(putPatches)
	notifyCountAfterFirst := len(sentNotifies)
	mu.Unlock()

	if s1656.TotalEpisode != 99 || s1656.State != "N" || s1656.UserNote != "[待定]" || !isManualTotalEpisode(s1656.Note) {
		t.Fatalf("expected #1656 locked to 99 with state=N, got %+v", s1656)
	}
	if s1657.TotalEpisode != 99 || s1657.State != "N" || s1657.UserNote != "[待定]" || !isManualTotalEpisode(s1657.Note) {
		t.Fatalf("expected unindexed #1657 locked to 99 with state=N, got %+v", s1657)
	}
	if patchCountAfterFirst != 2 {
		t.Fatalf("expected 2 PUT patches, got %d", patchCountAfterFirst)
	}
	if notifyCountAfterFirst != 1 {
		t.Fatalf("expected 1 batched notification for 2 new shows, got %d", notifyCountAfterFirst)
	}
	if !p.pendingTasks["1657"].UnindexedPending {
		t.Fatalf("expected #1657 task marked UnindexedPending=true, got %+v", p.pendingTasks["1657"])
	}

	// Step 2: Second watch tick 10s later should do ZERO TMDB fetches and ZERO PUT patches.
	p.nowFunc = func() time.Time { return now.Add(10 * time.Second) }
	p.watchNewSubscribes(ctx)

	mu.Lock()
	if netFetchCalls != callsAfterFirst || len(putPatches) != patchCountAfterFirst {
		t.Fatalf("steady-state watch tick must not hit TMDB/PUT: netFetch %d->%d, puts %d->%d",
			callsAfterFirst, netFetchCalls, patchCountAfterFirst, len(putPatches))
	}
	mu.Unlock()

	// Step 3: Later, TMDB indexes #1657 as Ended with 24 episodes -> full meta check auto-releases it to 24 eps.
	mu.Lock()
	tmdbIndexed1657 = true
	subStore[1657].State = "R"
	mu.Unlock()
	p.nowFunc = func() time.Time { return now.Add(4 * time.Hour) }

	if _, err := p.runCheck(ctx, true, 0); err != nil {
		t.Fatalf("full check failed: %v", err)
	}

	mu.Lock()
	s1657After := *subStore[1657]
	mu.Unlock()
	if s1657After.TotalEpisode != 24 || s1657After.UserNote != "" || isManualTotalEpisode(s1657After.Note) {
		t.Fatalf("expected #1657 auto-released to 24 eps after TMDB Ended, got %+v", s1657After)
	}

	// Step 4: DownloadAdded with subscribe_id=0 (real MP-Go host payload) must signal fastCheckWake instead of dropping.
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type:    pluginsdk.EventDownloadAdded,
		Payload: map[string]any{"subscribe_id": 0},
	}); err != nil {
		t.Fatalf("OnEvent failed: %v", err)
	}
	select {
	case <-p.fastCheckWake:
	default:
		t.Fatalf("expected EventDownloadAdded with subscribe_id=0 to trigger fastCheckWake")
	}
}
