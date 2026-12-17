package main

// KV bucket names aligned 1:1 with upstream SubscribeAssistantEnhanced v0.8.0.
const (
	kvSubscribes      = "subscribes"
	kvTorrents        = "torrents"
	kvBlocks          = "blocks"
	kvReleases        = "releases"
	kvSnapshots       = "snapshots"
	kvDeletes         = "deletes"
	kvVolatility      = "volatility"
	kvSiteEvidence    = "site_evidence"
	kvCleanupHistory  = "subscription_cleanup_histories"
	kvAuditHistory    = "history"
)

var allDomainKVBuckets = []string{
	kvSubscribes,
	kvTorrents,
	kvBlocks,
	kvReleases,
	kvSnapshots,
	kvDeletes,
	kvVolatility,
	kvSiteEvidence,
	kvCleanupHistory,
}

// Pending source constants in priority order.
const (
	PendingSourceJudge    = "pending_judge"
	PendingSourceGuard    = "guard_veto"
	PendingSourceDownload = "download_pending"
)

// Pause reason constants with priority order: pre_air(0) < airing_gap(1) < auto_user/no_download(2) < external(3).
const (
	PauseReasonPreAir     = "pre_air"
	PauseReasonAiringGap  = "airing_gap"
	PauseReasonAutoUser   = "auto_user"
	PauseReasonNoDownload = "no_download"
	PauseReasonExternal   = "external"
)

var pausePriorityOrder = map[string]int{
	PauseReasonPreAir:     0,
	PauseReasonAiringGap:  1,
	PauseReasonAutoUser:   2,
	PauseReasonNoDownload: 2,
	PauseReasonExternal:   3,
}

// Media type constants matching MoviePilot conventions.
const (
	MediaTypeMovie   = "电影"
	MediaTypeTV      = "电视剧"
	MediaTypeUnknown = ""
)

// Confidence levels for CompletionSignal.
const (
	ConfidenceNone   = "none"
	ConfidenceLow    = "low"
	ConfidenceMedium = "medium"
	ConfidenceHigh   = "high"
)

// Observation kinds for CompletionEvidence & CompletionTimeoutManager.
const (
	ObsNone                 = "none"
	ObsHardVeto             = "hard_veto"
	ObsUnstable             = "unstable"
	ObsHighCompletion       = "high_completion"
	ObsMediumTargetComplete = "medium_target_complete"
	ObsIMedium              = "i_medium"
	ObsLowI                 = "low_i"
	ObsLowL                 = "low_l"
)

// Notification type constants (9 types from upstream shared/notification.py).
const (
	NoticePending     = "pending"
	NoticePause       = "pause"
	NoticeNoDownload  = "no_download"
	NoticeBestVersion = "best_version"
	NoticeDownload    = "download"
	NoticeCleanup     = "cleanup"
	NoticePostcheck   = "postcheck"
	NoticeRecognition = "recognition"
	NoticeMaintenance = "maintenance"
)

// SubscribeIdentity uniquely identifies a subscription record across DB auto-increment reuse.
type SubscribeIdentity struct {
	SubscribeID  int64  `json:"subscribe_id"`
	MediaSource  string `json:"media_source"`
	MediaID      string `json:"media_id"`
	Season       *int   `json:"season"`
	EpisodeGroup string `json:"episode_group,omitempty"`
}

func (a SubscribeIdentity) Equals(b SubscribeIdentity) bool {
	if a.SubscribeID != b.SubscribeID || a.MediaSource != b.MediaSource || a.MediaID != b.MediaID || a.EpisodeGroup != b.EpisodeGroup {
		return false
	}
	if a.Season == nil && b.Season == nil {
		return true
	}
	if a.Season == nil || b.Season == nil {
		return false
	}
	return *a.Season == *b.Season
}

func (a SubscribeIdentity) Empty() bool {
	return a.SubscribeID == 0 && a.MediaSource == "" && a.MediaID == ""
}

// SubscribeRecord mirrors MP-Go's /api/v1/subscribe/{id} full payload.
type SubscribeRecord struct {
	ID                  int64                     `json:"id"`
	Name                string                    `json:"name"`
	Year                string                    `json:"year,omitempty"`
	Type                string                    `json:"type"`
	Keyword             string                    `json:"keyword,omitempty"`
	TMDBID              int                       `json:"tmdbid,omitempty"`
	IMDBID              string                    `json:"imdbid,omitempty"`
	DoubanID            string                    `json:"doubanid,omitempty"`
	BangumiID           int                       `json:"bangumiid,omitempty"`
	Season              *int                      `json:"season,omitempty"`
	Poster              string                    `json:"poster,omitempty"`
	Backdrop            string                    `json:"backdrop,omitempty"`
	Description         string                    `json:"description,omitempty"`
	Vote                float64                   `json:"vote,omitempty"`
	CustomWords         string                    `json:"custom_words,omitempty"`
	TotalEpisode        int                       `json:"total_episode,omitempty"`
	StartEpisode        int                       `json:"start_episode,omitempty"`
	LackEpisode         int                       `json:"lack_episode"`
	State               string                    `json:"state"`
	Username            string                    `json:"username,omitempty"`
	Sites               []int64                   `json:"sites,omitempty"`
	Downloader          string                    `json:"downloader,omitempty"`
	SavePath            string                    `json:"save_path,omitempty"`
	Filter              string                    `json:"filter,omitempty"`
	FilterGroups        []string                  `json:"filter_groups,omitempty"`
	Include             string                    `json:"include,omitempty"`
	Exclude             string                    `json:"exclude,omitempty"`
	Quality             string                    `json:"quality,omitempty"`
	Resolution          string                    `json:"resolution,omitempty"`
	Effect              string                    `json:"effect,omitempty"`
	BestVersion         bool                      `json:"best_version"`
	BestVersionFull     bool                      `json:"best_version_full"`
	CurrentPriority     int                       `json:"current_priority,omitempty"`
	EpisodePriority     map[string]int            `json:"episode_priority,omitempty"`
	EpisodeGroup        *string                   `json:"episode_group,omitempty"`
	SearchIMDBID        bool                      `json:"search_imdbid,omitempty"`
	MediaCategory       string                    `json:"media_category,omitempty"`
	MissingEpisodes     map[string][]int          `json:"missing_episodes,omitempty"`
	CompletedEpisodes   []int                     `json:"completed_episodes,omitempty"`
	InFlightEpisodes    []int                     `json:"in_flight_episodes,omitempty"`
	Note                map[string]any            `json:"note,omitempty"`
	UserNote            string                    `json:"user_note,omitempty"`
	DecisionSummary     *SubscribeDecisionSummary `json:"decision_summary,omitempty"`
	Date                string                    `json:"date,omitempty"`
	LastUpdate          string                    `json:"last_update,omitempty"`
}

type SubscribeDecisionSummary struct {
	Rounds []DecisionRound `json:"rounds,omitempty"`
}

type DecisionRound struct {
	RoundID    string                   `json:"round_id,omitempty"`
	Trigger    string                   `json:"trigger,omitempty"`
	Timestamp  string                   `json:"timestamp,omitempty"`
	Candidates []DecisionCandidateBrief `json:"candidates,omitempty"`
}

type DecisionCandidateBrief struct {
	Title           string `json:"title,omitempty"`
	Description     string `json:"description,omitempty"`
	SiteName        string `json:"site_name,omitempty"`
	SiteDomain      string `json:"site_domain,omitempty"`
	Enclosure       string `json:"enclosure,omitempty"`
	PageURL         string `json:"page_url,omitempty"`
	InfoHash        string `json:"info_hash,omitempty"`
	Episodes        []int  `json:"episodes,omitempty"`
	IsSeasonPack    bool   `json:"is_season_pack,omitempty"`
	Outcome         string `json:"outcome,omitempty"`
	EncodedPriority int    `json:"encoded_priority,omitempty"`
}

// MediaInfo holds normalized TMDB / Douban metadata for a subscription.
type MediaInfo struct {
	Type              string          `json:"type"`
	MediaSource       string          `json:"media_source"`
	MediaID           string          `json:"media_id"`
	TMDBID            int             `json:"tmdb_id,omitempty"`
	DoubanID          string          `json:"douban_id,omitempty"`
	BangumiID         int             `json:"bangumi_id,omitempty"`
	IMDBID            string          `json:"imdb_id,omitempty"`
	Title             string          `json:"title,omitempty"`
	OriginalTitle     string          `json:"original_title,omitempty"`
	EnTitle           string          `json:"en_title,omitempty"`
	Names             []string        `json:"names,omitempty"`
	Year              string          `json:"year,omitempty"`
	TitleYear         string          `json:"title_year,omitempty"`
	ReleaseDate       string          `json:"release_date,omitempty"`
	FirstAirDate      string          `json:"first_air_date,omitempty"`
	Status            string          `json:"status,omitempty"` // Ended, Canceled, Returning Series...
	Overview          string          `json:"overview,omitempty"`
	PosterPath        string          `json:"poster_path,omitempty"`
	BackdropPath      string          `json:"backdrop_path,omitempty"`
	VoteAverage       float64         `json:"vote_average,omitempty"`
	Category          string          `json:"category,omitempty"`
	Genres            []string        `json:"genres,omitempty"`
	Networks          []string        `json:"networks,omitempty"`
	NumberOfEpisodes  int             `json:"number_of_episodes,omitempty"`
	Seasons           []TMDBSeason    `json:"seasons,omitempty"`
	NextEpisodeToAir  *TMDBEpisode    `json:"next_episode_to_air,omitempty"`
	LastEpisodeToAir  *TMDBEpisode    `json:"last_episode_to_air,omitempty"`
	ProductionGrpCnt  int             `json:"production_group_count,omitempty"`
	TMDBFound         bool            `json:"tmdb_found,omitempty"`
}

type TMDBSeason struct {
	SeasonNumber int           `json:"season_number"`
	Order        int           `json:"order,omitempty"`
	AirDate      string        `json:"air_date,omitempty"`
	EpisodeCount int           `json:"episode_count,omitempty"`
	Episodes     []TMDBEpisode `json:"episodes,omitempty"`
}

type TMDBEpisode struct {
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	AirDate       string `json:"air_date,omitempty"`
	EpisodeType   string `json:"episode_type,omitempty"` // standard | finale | mid_season
	Name          string `json:"name,omitempty"`
}

// ---- KV Bucket Record Schemas ----

type PendingSourceEntry struct {
	Reason    string  `json:"reason"`
	Since     float64 `json:"since"`
	UpdatedAt float64 `json:"updated_at"`
}

type DownloadPendingEntry struct {
	Hash        string  `json:"hash,omitempty"`
	StartedAt   float64 `json:"started_at"`
	Episodes    []int   `json:"episodes,omitempty"`
	Downloader  string  `json:"downloader,omitempty"`
	Enclosure   string  `json:"enclosure,omitempty"`
	PageURL     string  `json:"page_url,omitempty"`
	Title       string  `json:"title,omitempty"`
	Description string  `json:"description,omitempty"`
}

type TimeoutScopeState struct {
	FailCount       int     `json:"fail_count"`
	WindowStart     float64 `json:"window_start"`
	LastFailTime    float64 `json:"last_fail_time"`
	LastTorrentHash string  `json:"last_torrent_hash"`
	IgnoreUntil     float64 `json:"ignore_until,omitempty"`
}

type PriorityBaseline struct {
	EpisodePriorityBaseline map[string]int `json:"episode_priority_baseline,omitempty"`
	ContributedPriority     int            `json:"contributed_priority"`
	CurrentPriorityBaseline int            `json:"current_priority_baseline"`
}

// SubscribeTask is stored in KV bucket "subscribes"[sid].
type SubscribeTask struct {
	// Pending state
	PendingSources map[string]PendingSourceEntry `json:"pending_sources,omitempty"`
	State          string                        `json:"state,omitempty"` // "P" | "R" | "S"
	Source         string                        `json:"source,omitempty"`
	Reason         string                        `json:"reason,omitempty"`
	Since          float64                       `json:"since,omitempty"`
	ExitAt         float64                       `json:"exit_at,omitempty"`
	ExitReason     string                        `json:"exit_reason,omitempty"`

	// MP-Go pending lock tracking (so releasing pending restores exact original/real episode count)
	OrigTotalEpisode int  `json:"orig_total_episode,omitempty"`
	LockedTotal      int  `json:"locked_total,omitempty"`
	UnindexedPending bool `json:"unindexed_pending,omitempty"`
	LastCheckedUnix  int64 `json:"last_checked_unix,omitempty"`
	RetryAfterUnix   int64 `json:"retry_after_unix,omitempty"`
	TMDBKnown        bool `json:"tmdb_known,omitempty"`
	TMDBEpisodes     int  `json:"tmdb_episodes,omitempty"`
	AirDate          string `json:"air_date,omitempty"`
	Name             string `json:"name,omitempty"`
	Season           int  `json:"season,omitempty"`

	// Download pending & timeout tracking
	DownloadPending   map[string]DownloadPendingEntry `json:"download_pending,omitempty"`
	TimeoutStates     map[string]TimeoutScopeState    `json:"timeout_states,omitempty"`
	TorrentTaskHashes []string                        `json:"torrent_task_hashes,omitempty"`

	// Pause record & paused probe & resume guard
	PauseReason                  string  `json:"pause_reason,omitempty"`
	PauseSince                   float64 `json:"pause_since,omitempty"`
	PauseDetail                  string  `json:"pause_detail,omitempty"`
	PausedProbeLastScheduledAt   float64 `json:"paused_probe_last_scheduled_at,omitempty"`
	PausedProbeScheduledRunAt    float64 `json:"paused_probe_scheduled_run_at,omitempty"`
	PausedProbeReason            string  `json:"paused_probe_reason,omitempty"`
	PausedProbeResumeGuardReason string  `json:"paused_probe_resume_guard_reason,omitempty"`
	PausedProbeResumeGuardUntil  float64 `json:"paused_probe_resume_guard_until,omitempty"`

	// Best version tracking
	BestVersionAnchor float64                     `json:"best_version_anchor,omitempty"`
	PriorityBaseline  *PriorityBaseline           `json:"priority_baseline,omitempty"`
	PriorityBaselines map[string]PriorityBaseline `json:"priority_baselines,omitempty"`
}

// TorrentTask is stored in KV bucket "torrents"[hash].
type TorrentTask struct {
	Hash               string   `json:"hash"`
	SubscribeID        int64    `json:"subscribe_id"`
	Episodes           []int    `json:"episodes,omitempty"`
	Downloader         string   `json:"downloader,omitempty"`
	Enclosure          string   `json:"enclosure,omitempty"`
	PageURL            string   `json:"page_url,omitempty"`
	Title              string   `json:"title,omitempty"`
	Description        string   `json:"description,omitempty"`
	BaselineProgress   float64  `json:"baseline_progress"` // 0.0..1.0
	BaselineAt         float64  `json:"baseline_at"`
	QueueGraceSeconds  float64  `json:"queue_grace_seconds"`
	LastTimeoutCheckAt float64  `json:"last_timeout_check_at"`
	Time               float64  `json:"time"`
	Site               string   `json:"site,omitempty"`
	SiteName           string   `json:"site_name,omitempty"`
	ResourceIdentities []string `json:"resource_identities,omitempty"`
	MissingCount       int      `json:"missing_count,omitempty"`
	PostCheckEvaluated bool     `json:"post_check_evaluated,omitempty"`
}

// DeleteRecord is stored in KV bucket "deletes"[hash].
type DeleteRecord struct {
	Hash               string   `json:"hash"`
	SubscribeID        int64    `json:"subscribe_id,omitempty"`
	Site               string   `json:"site,omitempty"`
	SiteName           string   `json:"site_name,omitempty"`
	Enclosure          string   `json:"enclosure,omitempty"`
	PageURL            string   `json:"page_url,omitempty"`
	Title              string   `json:"title,omitempty"`
	Description        string   `json:"description,omitempty"`
	Enclosures         []string `json:"enclosures,omitempty"`
	PageURLs           []string `json:"page_urls,omitempty"`
	ResourceIdentities []string `json:"resource_identities,omitempty"`
	DeleteTime         float64  `json:"delete_time"`
	DeleteType         string   `json:"delete_type"`
}

// VolatilityEntry is stored in KV bucket "volatility"[sid].
type VolatilitySample struct {
	Total int     `json:"total"`
	TS    float64 `json:"ts"`
}

type VolatilityEntry struct {
	Identity                 *SubscribeIdentity `json:"identity,omitempty"`
	Records                  []VolatilitySample `json:"records,omitempty"`
	LastTotal                int                `json:"last_total,omitempty"`
	LastTotalChangedAt       float64            `json:"last_total_changed_at,omitempty"`
	UnstableUntil            float64            `json:"unstable_until,omitempty"`
	LastTotalBeforeChange    int                `json:"last_total_before_change,omitempty"`
	LastTotalAfterChange     int                `json:"last_total_after_change,omitempty"`
	LastTotalChangeDirection string             `json:"last_total_change_direction,omitempty"`
}

// ObservationRecord is stored in KV bucket "blocks"[sid].
type ObservationRecord struct {
	BlockedAt       float64            `json:"blocked_at"`
	Reason          string             `json:"reason,omitempty"`
	ObservationKind string             `json:"observation_kind,omitempty"`
	Signals         []string           `json:"signals,omitempty"`
	Confidence      string             `json:"confidence,omitempty"`
	TotalEpisode    int                `json:"total_episode,omitempty"`
	Identity        *SubscribeIdentity `json:"identity,omitempty"`
}

// ReleaseTokenRecord is stored in KV bucket "releases"[sid].
type ReleaseTokenRecord struct {
	Signals      []string           `json:"signals,omitempty"`
	Confidence   string             `json:"confidence,omitempty"`
	TotalEpisode int                `json:"total_episode,omitempty"`
	ReleasedAt   float64            `json:"released_at"`
	Identity     *SubscribeIdentity `json:"identity,omitempty"`
}

// CompletionSnapshot is stored in KV bucket "snapshots" -> {"list": [...]}.
type CompletionSnapshot struct {
	MediaSource       string         `json:"media_source"`
	MediaID           string         `json:"media_id"`
	Season            *int           `json:"season"`
	EpisodeGroupID    string         `json:"episode_group_id,omitempty"`
	ScopeSource       string         `json:"scope_source"`
	TotalAtCompletion int            `json:"total_at_completion"`
	CompletedAt       float64        `json:"completed_at"`
	SubscribeImage    string         `json:"subscribe_image,omitempty"`
	SubscribeConfig   map[string]any `json:"subscribe_config,omitempty"`
}

// SiteEvidenceRow is stored in KV bucket "site_evidence"[sid].
type SiteEvidenceSnapshot struct {
	Kind               string   `json:"kind"` // no_evidence | site_conflict | site_total_ahead | site_complete_total | site_complete_pack
	Confidence         string   `json:"confidence"`
	MatchLevel         string   `json:"match_level"`
	SiteTotal          int      `json:"site_total,omitempty"`
	MaxEpisode         int      `json:"max_episode,omitempty"`
	SiteCandidateTotal int      `json:"site_candidate_total,omitempty"`
	CompleteHint       bool     `json:"complete_hint,omitempty"`
	SampleTitles       []string `json:"sample_titles,omitempty"`
	Reason             string   `json:"reason,omitempty"`
	ObservedAt         string   `json:"observed_at,omitempty"`
	ExpiresAt          string   `json:"expires_at,omitempty"`
}

type SiteEvidenceApplied struct {
	AppliedTotal     int    `json:"applied_total"`
	AppliedBaseTotal int    `json:"applied_base_total"`
	AppliedReason    string `json:"applied_reason,omitempty"`
	AppliedAt        string `json:"applied_at,omitempty"`
}

type SiteEvidenceIdentity struct {
	MediaSource  string `json:"media_source"`
	MediaID      string `json:"media_id"`
	Season       *int   `json:"season"`
	EpisodeGroup string `json:"episode_group,omitempty"`
	Type         string `json:"type"`
}

type SiteEvidenceRow struct {
	Identity *SiteEvidenceIdentity `json:"identity,omitempty"`
	Snapshot *SiteEvidenceSnapshot `json:"snapshot,omitempty"`
	Applied  *SiteEvidenceApplied  `json:"applied,omitempty"`
}

// CleanupSnapshot is stored in KV bucket "subscription_cleanup_histories"[taskKey].
type TransferHistoryEntry struct {
	ID           int64  `json:"id"`
	Src          string `json:"src,omitempty"`
	Dest         string `json:"dest,omitempty"`
	Type         string `json:"type,omitempty"`
	Title        string `json:"title,omitempty"`
	Year         string `json:"year,omitempty"`
	TMDBID       int    `json:"tmdbid,omitempty"`
	Seasons      string `json:"seasons,omitempty"`
	Episodes     string `json:"episodes,omitempty"`
	DownloadHash string `json:"download_hash,omitempty"`
	Status       bool   `json:"status,omitempty"`
}

type CleanupSnapshot struct {
	SubscribeID    int64                  `json:"subscribe_id"`
	SubscribeDesc  string                 `json:"subscribe_desc,omitempty"`
	SubscribeImage string                 `json:"subscribe_image,omitempty"`
	Username       string                 `json:"username,omitempty"`
	MediaSource    string                 `json:"media_source"`
	MediaID        string                 `json:"media_id"`
	Type           string                 `json:"type"`
	Season         string                 `json:"season,omitempty"`
	Scene          string                 `json:"scene"`
	TargetEpisodes []int                  `json:"target_episodes,omitempty"`
	ModeLabel      string                 `json:"mode_label,omitempty"`
	Histories      []TransferHistoryEntry `json:"histories,omitempty"`
	Time           float64                `json:"time"`
}

// AuditHistoryItem is displayed in the plugin UI's "运行记录" tab.
type AuditHistoryItem struct {
	Time   string `json:"time"`
	Domain string `json:"domain"`
	Title  string `json:"title"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// ---- Runtime Engine & Lifecycle Value Types ----

type SeasonScope struct {
	TMDBID         int
	Season         *int
	EpisodeGroupID string
	Episodes       []TMDBEpisode
	Total          int
	Source         string // main_season | episode_group | tmdb_unavailable
	HighRisk       bool
}

type CompletionSignal struct {
	Completed           bool
	Confidence          string
	Stable              bool
	CadenceExpired      bool
	Signals             []string
	Reason              string
	ScopeTotal          int
	ScopeHighRisk       bool
	VolatilityDirection string
	VolatilityDetail    string
}

type CompletionEvidence struct {
	ScopeTotal           int
	ScopeHighRisk        bool
	PrimarySignal        CompletionSignal
	HardVeto             *CompletionSignal
	UnstableSignal       *CompletionSignal
	HighCompletion       *CompletionSignal
	ISignal              *CompletionSignal
	ILowSignal           *CompletionSignal
	LocalSignal          *CompletionSignal
	SiteSignal           *CompletionSignal
	SiteConflict         *CompletionSignal
	SiteTotalAheadVeto   *CompletionSignal
	TargetCompleteSignal *CompletionSignal
	CadenceExpired       bool
	ObservationKind      string
	LocalBlockedReason   string
}

type CompletionObservationDecision struct {
	Action            string // hold | release_guard | release_with_token | allow_complete
	Reason            string
	ExitPending       bool
	WriteReleaseToken bool
}

type PauseRecord struct {
	Reason string
	Since  float64
	Detail string
}

type LifecycleResult struct {
	Changed bool
	Stopped bool
	State   string
	Reason  string
	Message string
}

type NoDownloadDecision struct {
	Action   string // pause | complete | delete
	Reason   string
	AirDate  string
	Deadline string
	Days     int
}

// NormalizedTorrent represents a downloader torrent snapshot normalized across qBittorrent & Transmission.
type NormalizedTorrent struct {
	Downloader       string
	DownloaderType   string
	Hash             string
	Title            string
	State            string
	Progress         float64 // 0.0..1.0
	TotalSize        int64
	TargetSize       int64
	Downloaded       int64
	Ratio            float64
	AddOn            int64
	CompletionOn     int64
	SeedingTime      int64
	Tags             []string
	Tracker          string
	TrackerResponses []string
	Completed        bool
	QueueWaiting     bool
	SavePath         string
	ContentPath      string
}
