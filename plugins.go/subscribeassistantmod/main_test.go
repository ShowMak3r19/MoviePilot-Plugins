package main

import (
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
