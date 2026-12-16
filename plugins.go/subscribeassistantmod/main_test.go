package main

import (
	"strings"
	"testing"
	"time"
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
