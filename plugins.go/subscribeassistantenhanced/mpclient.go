package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

// DownloadHistoryRow mirrors MP-Go /api/v1/history/download records.
type DownloadHistoryRow struct {
	ID           int64  `json:"id"`
	Path         string `json:"path,omitempty"`
	Type         string `json:"type,omitempty"`
	Title        string `json:"title,omitempty"`
	Year         string `json:"year,omitempty"`
	TMDBID       int    `json:"tmdbid,omitempty"`
	IMDBID       string `json:"imdbid,omitempty"`
	DoubanID     string `json:"doubanid,omitempty"`
	Seasons      string `json:"seasons,omitempty"`
	Episodes     string `json:"episodes,omitempty"`
	Date         string `json:"date,omitempty"`
	Downloader   string `json:"downloader,omitempty"`
	DownloadHash string `json:"download_hash,omitempty"`
	TorrentName  string `json:"torrent_name,omitempty"`
	TorrentDesc  string `json:"torrent_description,omitempty"`
	EpisodeGroup string `json:"episode_group,omitempty"`
	Note         any    `json:"note,omitempty"`
}

// HostAPI abstracts all external host / MP REST / TMDB / Downloader calls so tests can inject mocks.
type HostAPI interface {
	ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error)
	GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error)
	UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error
	CreateSubscribe(ctx context.Context, payload map[string]any) (int64, error)
	DeleteSubscribe(ctx context.Context, id int64) error
	ArchiveSubscribeHistory(ctx context.Context, sub *SubscribeRecord) error
	ForceSearchSubscribe(ctx context.Context, id int64) error
	RecomputeSubscribeProgress(ctx context.Context, id int64) error
	GetSubscribeDecisions(ctx context.Context, id int64) (*SubscribeDecisionSummary, error)
	ListSubscribeHistory(ctx context.Context, mtype string, limit int) ([]*SubscribeRecord, error)
	GetDefaultTVSubscribeMode(ctx context.Context) (bestVersion bool, bestVersionFull bool)

	FetchMediaInfo(ctx context.Context, sub *SubscribeRecord) (*MediaInfo, error)
	FetchTMDBEpisodes(ctx context.Context, tmdbID int, season int, episodeGroup string) ([]TMDBEpisode, error)
	CheckMediaExists(ctx context.Context, sub *SubscribeRecord) (exists bool, existingEps []int, missingEps []int, err error)
	RecognizeTitle(ctx context.Context, title, subtitle, mediaType string) (*MediaInfo, error)

	ListDownloadersSnapshot(ctx context.Context) (map[string][]NormalizedTorrent, map[string]error)
	DeleteTorrent(ctx context.Context, downloader, hash string, deleteFiles bool) (bool, error)
	ListDownloadHistory(ctx context.Context, count int) ([]DownloadHistoryRow, error)
	ListTransferHistory(ctx context.Context, title string, count int) ([]TransferHistoryEntry, error)
	DeleteTransferHistory(ctx context.Context, id int64, deleteSrc, deleteDest bool) error
	ListLastSearchCandidates(ctx context.Context) ([]DecisionCandidateBrief, error)

	SendNotify(ctx context.Context, req pluginsdk.NotifyMessageRequest) error
}

// MPClient is the production HostAPI implementation combining HostClient UDS + local MP REST + TMDB NetFetch.
type MPClient struct {
	host    *pluginsdk.HostClient
	httpCli *http.Client
	getCfg  func() Config

	cacheMu     sync.RWMutex
	tmdbCache   map[string]cachedEntry
	epCache     map[string]cachedEntry
	lastSearchC []DecisionCandidateBrief
	lastSearchT time.Time
}

type cachedEntry struct {
	val    any
	expire time.Time
}

func NewMPClient(host *pluginsdk.HostClient, getCfg func() Config) *MPClient {
	return &MPClient{
		host:      host,
		httpCli:   &http.Client{Timeout: 25 * time.Second},
		getCfg:    getCfg,
		tmdbCache: map[string]cachedEntry{},
		epCache:   map[string]cachedEntry{},
	}
}

func (c *MPClient) SetHost(host *pluginsdk.HostClient) {
	c.cacheMu.Lock()
	c.host = host
	c.cacheMu.Unlock()
}

func (c *MPClient) hostClient() *pluginsdk.HostClient {
	c.cacheMu.RLock()
	h := c.host
	c.cacheMu.RUnlock()
	return h
}

func (c *MPClient) apiBaseAndToken() (string, string) {
	cfg := c.getCfg()
	base := strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/")
	token := strings.TrimSpace(cfg.MPAPIToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("API_TOKEN"))
	}
	if token == "" {
		token = readEnvFileKey("/config/app.env", "API_TOKEN")
	}
	return base, token
}

func (c *MPClient) doMP(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	base, token := c.apiBaseAndToken()
	if token == "" {
		return nil, 0, fmt.Errorf("未配置 MP API Token（请检查配置或 /config/app.env）")
	}
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-API-KEY", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	rawResp, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if rerr != nil {
		return nil, resp.StatusCode, rerr
	}
	return rawResp, resp.StatusCode, nil
}

func (c *MPClient) ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/subscribe", nil)
	if err == nil && code == http.StatusOK {
		var list []*SubscribeRecord
		if json.Unmarshal(raw, &list) == nil && list != nil {
			return list, nil
		}
		var env struct {
			Data []*SubscribeRecord `json:"data"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Data != nil {
			return env.Data, nil
		}
	}
	// Fallback to host UDS ListSubscribes
	h := c.hostClient()
	if h == nil {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("获取订阅列表失败 (HTTP %d)", code)
	}
	items, herr := h.ListSubscribes(ctx, "")
	if herr != nil {
		return nil, herr
	}
	out := make([]*SubscribeRecord, 0, len(items))
	for _, it := range items {
		rec := &SubscribeRecord{
			ID:              it.ID,
			Name:            it.Name,
			Year:            it.Year,
			Type:            it.Type,
			TMDBID:          it.TMDBID,
			DoubanID:        it.DoubanID,
			BangumiID:       it.BangumiID,
			State:           it.State,
			Username:        it.Username,
			BestVersion:     it.BestVersion,
			BestVersionFull: it.BestVersionFull,
			UserNote:        it.UserNote,
			Poster:          it.Poster,
			Date:            it.Date,
			LastUpdate:      it.LastUpdate,
		}
		if strings.TrimSpace(it.EpisodeGroup) != "" {
			eg := strings.TrimSpace(it.EpisodeGroup)
			rec.EpisodeGroup = &eg
		}
		if it.Season != nil {
			v := *it.Season
			rec.Season = &v
		}
		if it.TotalEpisode != nil {
			rec.TotalEpisode = *it.TotalEpisode
		}
		if it.LackEpisode != nil {
			rec.LackEpisode = *it.LackEpisode
		}
		out = append(out, rec)
	}
	return out, nil
}

func (c *MPClient) GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/%d", id), nil)
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return nil, nil
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("GET /api/v1/subscribe/%d 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	var rec SubscribeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if rec.ID == 0 {
		return nil, nil
	}
	return &rec, nil
}

func (c *MPClient) UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}
	payload := make(map[string]any, len(patch)+1)
	for k, v := range patch {
		payload[k] = v
	}
	payload["id"] = id
	raw, code, err := c.doMP(ctx, http.MethodPut, fmt.Sprintf("/api/v1/subscribe/%d", id), payload)
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("PUT /api/v1/subscribe/%d 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *MPClient) CreateSubscribe(ctx context.Context, payload map[string]any) (int64, error) {
	raw, code, err := c.doMP(ctx, http.MethodPost, "/api/v1/subscribe", payload)
	if err != nil {
		return 0, err
	}
	if code < 200 || code >= 300 {
		return 0, fmt.Errorf("POST /api/v1/subscribe 返回 HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var resp struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
		ID int64 `json:"id"`
	}
	if json.Unmarshal(raw, &resp) == nil {
		if resp.Data.ID > 0 {
			return resp.Data.ID, nil
		}
		if resp.ID > 0 {
			return resp.ID, nil
		}
		if !resp.Success && resp.Message != "" {
			return 0, fmt.Errorf("%s", resp.Message)
		}
	}
	return 0, nil
}

func (c *MPClient) DeleteSubscribe(ctx context.Context, id int64) error {
	raw, code, err := c.doMP(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/subscribe/%d", id), nil)
	if err != nil {
		return err
	}
	if code == http.StatusNotFound {
		return nil
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("DELETE /api/v1/subscribe/%d 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *MPClient) ArchiveSubscribeHistory(ctx context.Context, sub *SubscribeRecord) error {
	h := c.hostClient()
	if h == nil || sub == nil {
		return nil
	}
	req := pluginsdk.AddSubscribeRequest{
		Title:    sub.Name,
		Year:     sub.Year,
		Type:     sub.Type,
		DoubanID: sub.DoubanID,
		Username: sub.Username,
		Poster:   sub.Poster,
		Backdrop: sub.Backdrop,
	}
	if sub.TMDBID > 0 {
		tid := sub.TMDBID
		req.TMDBID = &tid
	}
	if sub.Season != nil {
		v := *sub.Season
		req.Season = &v
	}
	if sub.TotalEpisode > 0 {
		v := sub.TotalEpisode
		req.TotalEpisode = &v
	}
	return h.AddSubscribeHistory(ctx, req)
}

func (c *MPClient) ForceSearchSubscribe(ctx context.Context, id int64) error {
	raw, code, err := c.doMP(ctx, http.MethodPost, fmt.Sprintf("/api/v1/subscribe/%d/force-search", id), map[string]any{})
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("POST /api/v1/subscribe/%d/force-search 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *MPClient) RecomputeSubscribeProgress(ctx context.Context, id int64) error {
	raw, code, err := c.doMP(ctx, http.MethodPost, fmt.Sprintf("/api/v1/subscribe/%d/recompute-progress", id), map[string]any{})
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("POST /api/v1/subscribe/%d/recompute-progress 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *MPClient) GetSubscribeDecisions(ctx context.Context, id int64) (*SubscribeDecisionSummary, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/%d/decisions", id), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var env struct {
		Success bool                      `json:"success"`
		Data    *SubscribeDecisionSummary `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Data != nil {
		return env.Data, nil
	}
	var direct SubscribeDecisionSummary
	if err := json.Unmarshal(raw, &direct); err == nil && len(direct.Rounds) > 0 {
		return &direct, nil
	}
	return nil, nil
}

func (c *MPClient) ListSubscribeHistory(ctx context.Context, mtype string, limit int) ([]*SubscribeRecord, error) {
	seg := "tv"
	if normalizeMediaType(mtype) == MediaTypeMovie {
		seg = "movie"
	}
	if limit <= 0 {
		limit = 100
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/history/%s?page=1&count=%d", seg, limit), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var list []*SubscribeRecord
	if json.Unmarshal(raw, &list) == nil {
		return list, nil
	}
	return nil, nil
}

func (c *MPClient) GetDefaultTVSubscribeMode(ctx context.Context) (bool, bool) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/system/setting/DefaultTvSubscribeConfig", nil)
	if err != nil || code != http.StatusOK {
		return false, false
	}
	var env struct {
		Data struct {
			Value map[string]any `json:"value"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Data.Value != nil {
		bv := parseFlexBool(env.Data.Value, "best_version", false)
		bvf := bv && parseFlexBool(env.Data.Value, "best_version_full", false)
		return bv, bvf
	}
	return false, false
}

// ---- TMDB / Douban Metadata ----

func (c *MPClient) tmdbGetJSON(ctx context.Context, path string, out any) (int, error) {
	cfg := c.getCfg()
	domain := resolveTMDBDomain(cfg)
	apiKey := resolveTMDBAPIKey(cfg)
	base := normalizeTMDBBase(domain)
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	fullURL := base + path
	headers := map[string]string{"Accept": "application/json"}
	if isTMDBBearerToken(apiKey) {
		headers["Authorization"] = "Bearer " + apiKey
	} else {
		fullURL += sep + "api_key=" + url.QueryEscape(apiKey)
	}

	h := c.hostClient()
	if h != nil {
		resp, err := h.NetFetch(ctx, pluginsdk.NetFetchRequest{
			URL:            fullURL,
			Method:         http.MethodGet,
			Headers:        headers,
			UseProxy:       true,
			TimeoutSeconds: 20,
		})
		if err == nil && resp != nil {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				if err := json.Unmarshal([]byte(resp.Body), out); err != nil {
					return resp.StatusCode, err
				}
				return resp.StatusCode, nil
			}
			return resp.StatusCode, fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
		}
	}

	// Fallback direct HTTP (for local unit tests / direct environments)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rerr != nil {
		return resp.StatusCode, rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, json.Unmarshal(body, out)
}

func (c *MPClient) FetchMediaInfo(ctx context.Context, sub *SubscribeRecord) (*MediaInfo, error) {
	if sub == nil {
		return nil, nil
	}
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeUnknown {
		return nil, nil
	}
	tmdbID := sub.TMDBID
	h := c.hostClient()

	// Fallback resolve TMDB ID when subscription has tmdbid=0
	if tmdbID <= 0 && h != nil && strings.TrimSpace(sub.Name) != "" {
		req := pluginsdk.TMDBMatchRequest{
			Name:      sub.Name,
			Year:      extractYearStr(sub.Year),
			MediaType: "movie",
		}
		if mt == MediaTypeTV {
			req.MediaType = "tv"
			sn := subscribeSeasonInt(sub)
			if sn > 0 {
				req.Season = &sn
			}
		}
		if matched, err := h.MatchTMDBMetadata(ctx, req); err == nil && matched != nil && matched.TMDBID > 0 {
			tmdbID = matched.TMDBID
		}
	}

	if tmdbID > 0 {
		cacheKey := fmt.Sprintf("tmdb:%s:%d", mt, tmdbID)
		c.cacheMu.RLock()
		if ce, ok := c.tmdbCache[cacheKey]; ok && time.Now().Before(ce.expire) {
			if mi, ok2 := ce.val.(*MediaInfo); ok2 {
				c.cacheMu.RUnlock()
				cp := *mi
				return &cp, nil
			}
		}
		c.cacheMu.RUnlock()

		var mi *MediaInfo
		var err error
		if mt == MediaTypeTV {
			mi, err = c.fetchTMDBTV(ctx, tmdbID)
		} else {
			mi, err = c.fetchTMDBMovie(ctx, tmdbID)
		}
		if err == nil && mi != nil {
			if sub.DoubanID != "" && mi.DoubanID == "" {
				mi.DoubanID = sub.DoubanID
			}
			c.cacheMu.Lock()
			c.tmdbCache[cacheKey] = cachedEntry{val: mi, expire: time.Now().Add(15 * time.Minute)}
			c.cacheMu.Unlock()
			cp := *mi
			return &cp, nil
		}
		// Fallback to host cached TMDB metadata
		if h != nil {
			apiType := "movie"
			if mt == MediaTypeTV {
				apiType = "tv"
			}
			if hm, herr := h.GetTMDBMetadata(ctx, apiType, tmdbID, "zh-CN"); herr == nil && hm != nil && hm.TMDBID > 0 {
				mi = mediaInfoFromHostTMDB(hm, mt)
				return mi, nil
			}
		}
		return nil, err
	}

	// Douban fallback for release_date / basic info
	if strings.TrimSpace(sub.DoubanID) != "" && h != nil {
		if dm, err := h.GetDoubanMetadata(ctx, sub.DoubanID, mt); err == nil && dm != nil {
			return &MediaInfo{
				Type:         mt,
				MediaSource:  "douban",
				MediaID:      sub.DoubanID,
				DoubanID:     sub.DoubanID,
				Title:        nonEmptyOr(dm.Title, sub.Name),
				Year:         nonEmptyOr(dm.Year, sub.Year),
				TitleYear:    formatTitleYearSimple(nonEmptyOr(dm.Title, sub.Name), nonEmptyOr(dm.Year, sub.Year)),
				ReleaseDate:  dm.Year,
				PosterPath:   dm.PosterPath,
				VoteAverage:  dm.VoteAverage,
				Overview:     dm.Overview,
			}, nil
		}
	}
	return nil, nil
}

func (c *MPClient) fetchTMDBTV(ctx context.Context, tmdbID int) (*MediaInfo, error) {
	var raw struct {
		ID               int    `json:"id"`
		Name             string `json:"name"`
		OriginalName     string `json:"original_name"`
		Status           string `json:"status"`
		FirstAirDate     string `json:"first_air_date"`
		Overview         string `json:"overview"`
		PosterPath       string `json:"poster_path"`
		BackdropPath     string `json:"backdrop_path"`
		VoteAverage      float64 `json:"vote_average"`
		NumberOfEpisodes int    `json:"number_of_episodes"`
		Genres           []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Networks []struct {
			Name string `json:"name"`
		} `json:"networks"`
		Seasons []struct {
			SeasonNumber int    `json:"season_number"`
			AirDate      string `json:"air_date"`
			EpisodeCount int    `json:"episode_count"`
		} `json:"seasons"`
		NextEpisodeToAir *TMDBEpisode `json:"next_episode_to_air"`
		LastEpisodeToAir *TMDBEpisode `json:"last_episode_to_air"`
		EpisodeGroups    struct {
			Results []struct {
				ID   string `json:"id"`
				Type int    `json:"type"`
			} `json:"results"`
		} `json:"episode_groups"`
		AlternativeTitles struct {
			Results []struct {
				Title string `json:"title"`
			} `json:"results"`
		} `json:"alternative_titles"`
	}
	path := fmt.Sprintf("/tv/%d?language=zh-CN&append_to_response=episode_groups,alternative_titles", tmdbID)
	if _, err := c.tmdbGetJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	mi := &MediaInfo{
		Type:             MediaTypeTV,
		MediaSource:      "themoviedb",
		MediaID:          strconv.Itoa(raw.ID),
		TMDBID:           raw.ID,
		Title:            raw.Name,
		OriginalTitle:    raw.OriginalName,
		Year:             extractYearStr(raw.FirstAirDate),
		TitleYear:        formatTitleYearSimple(raw.Name, extractYearStr(raw.FirstAirDate)),
		FirstAirDate:     raw.FirstAirDate,
		Status:           raw.Status,
		Overview:         raw.Overview,
		PosterPath:       raw.PosterPath,
		BackdropPath:     raw.BackdropPath,
		VoteAverage:      raw.VoteAverage,
		NumberOfEpisodes: raw.NumberOfEpisodes,
		NextEpisodeToAir: raw.NextEpisodeToAir,
		LastEpisodeToAir: raw.LastEpisodeToAir,
		TMDBFound:        true,
	}
	for _, g := range raw.Genres {
		if strings.TrimSpace(g.Name) != "" {
			mi.Genres = append(mi.Genres, g.Name)
		}
	}
	for _, n := range raw.Networks {
		if strings.TrimSpace(n.Name) != "" {
			mi.Networks = append(mi.Networks, n.Name)
		}
	}
	for _, s := range raw.Seasons {
		mi.Seasons = append(mi.Seasons, TMDBSeason{
			SeasonNumber: s.SeasonNumber,
			AirDate:      s.AirDate,
			EpisodeCount: s.EpisodeCount,
		})
	}
	for _, eg := range raw.EpisodeGroups.Results {
		if eg.Type == 7 {
			mi.ProductionGrpCnt++
		}
	}
	for _, alt := range raw.AlternativeTitles.Results {
		if t := strings.TrimSpace(alt.Title); t != "" {
			mi.Names = appendUnique(mi.Names, t)
		}
	}
	return mi, nil
}

func (c *MPClient) fetchTMDBMovie(ctx context.Context, tmdbID int) (*MediaInfo, error) {
	var raw struct {
		ID            int     `json:"id"`
		Title         string  `json:"title"`
		OriginalTitle string  `json:"original_title"`
		ReleaseDate   string  `json:"release_date"`
		Status        string  `json:"status"`
		Overview      string  `json:"overview"`
		PosterPath    string  `json:"poster_path"`
		BackdropPath  string  `json:"backdrop_path"`
		VoteAverage   float64 `json:"vote_average"`
		IMDBID        string  `json:"imdb_id"`
		Genres        []struct {
			Name string `json:"name"`
		} `json:"genres"`
		AlternativeTitles struct {
			Titles []struct {
				Title string `json:"title"`
			} `json:"titles"`
		} `json:"alternative_titles"`
	}
	path := fmt.Sprintf("/movie/%d?language=zh-CN&append_to_response=alternative_titles", tmdbID)
	if _, err := c.tmdbGetJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	mi := &MediaInfo{
		Type:          MediaTypeMovie,
		MediaSource:   "themoviedb",
		MediaID:       strconv.Itoa(raw.ID),
		TMDBID:        raw.ID,
		IMDBID:        raw.IMDBID,
		Title:         raw.Title,
		OriginalTitle: raw.OriginalTitle,
		Year:          extractYearStr(raw.ReleaseDate),
		TitleYear:     formatTitleYearSimple(raw.Title, extractYearStr(raw.ReleaseDate)),
		ReleaseDate:   raw.ReleaseDate,
		Status:        raw.Status,
		Overview:      raw.Overview,
		PosterPath:    raw.PosterPath,
		BackdropPath:  raw.BackdropPath,
		VoteAverage:   raw.VoteAverage,
		TMDBFound:     true,
	}
	for _, g := range raw.Genres {
		if strings.TrimSpace(g.Name) != "" {
			mi.Genres = append(mi.Genres, g.Name)
		}
	}
	for _, alt := range raw.AlternativeTitles.Titles {
		if t := strings.TrimSpace(alt.Title); t != "" {
			mi.Names = appendUnique(mi.Names, t)
		}
	}
	return mi, nil
}

func (c *MPClient) FetchTMDBEpisodes(ctx context.Context, tmdbID int, season int, episodeGroup string) ([]TMDBEpisode, error) {
	if tmdbID <= 0 || season < 0 {
		return nil, nil
	}
	epGroup := strings.TrimSpace(episodeGroup)
	cacheKey := fmt.Sprintf("ep:%d:%d:%s", tmdbID, season, epGroup)
	c.cacheMu.RLock()
	if ce, ok := c.epCache[cacheKey]; ok && time.Now().Before(ce.expire) {
		if eps, ok2 := ce.val.([]TMDBEpisode); ok2 {
			c.cacheMu.RUnlock()
			return append([]TMDBEpisode(nil), eps...), nil
		}
	}
	c.cacheMu.RUnlock()

	var eps []TMDBEpisode
	if epGroup != "" {
		var grp struct {
			Groups []struct {
				Order    int `json:"order"`
				Episodes []struct {
					SeasonNumber  int    `json:"season_number"`
					EpisodeNumber int    `json:"episode_number"`
					Order         int    `json:"order"`
					AirDate       string `json:"air_date"`
					EpisodeType   string `json:"episode_type"`
					Name          string `json:"name"`
				} `json:"episodes"`
			} `json:"groups"`
		}
		if _, err := c.tmdbGetJSON(ctx, fmt.Sprintf("/tv/episode_group/%s?language=zh-CN", url.PathEscape(epGroup)), &grp); err != nil {
			return nil, err
		}
		for _, g := range grp.Groups {
			if g.Order == season {
				for idx, e := range g.Episodes {
					epNum := e.Order + 1
					if epNum <= 0 {
						epNum = idx + 1
					}
					eps = append(eps, TMDBEpisode{
						SeasonNumber:  season,
						EpisodeNumber: epNum,
						AirDate:       e.AirDate,
						EpisodeType:   e.EpisodeType,
						Name:          e.Name,
					})
				}
				break
			}
		}
	} else {
		var sResp struct {
			Episodes []TMDBEpisode `json:"episodes"`
		}
		if _, err := c.tmdbGetJSON(ctx, fmt.Sprintf("/tv/%d/season/%d?language=zh-CN", tmdbID, season), &sResp); err != nil {
			return nil, err
		}
		eps = sResp.Episodes
	}

	c.cacheMu.Lock()
	c.epCache[cacheKey] = cachedEntry{val: eps, expire: time.Now().Add(15 * time.Minute)}
	c.cacheMu.Unlock()
	return append([]TMDBEpisode(nil), eps...), nil
}

func (c *MPClient) CheckMediaExists(ctx context.Context, sub *SubscribeRecord) (bool, []int, []int, error) {
	if sub == nil {
		return false, nil, nil, nil
	}
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeMovie {
		h := c.hostClient()
		if h == nil {
			return false, nil, nil, nil
		}
		resp, err := h.CheckMediaExists(ctx, pluginsdk.MediaExistsRequest{
			Title:  sub.Name,
			Year:   extractYearStr(sub.Year),
			Type:   "电影",
			TMDBID: sub.TMDBID,
		})
		if err != nil || resp == nil {
			return false, nil, nil, err
		}
		return resp.MovieExists, nil, nil, nil
	}

	target := targetEpisodeRange(sub)
	if len(target) == 0 {
		return false, nil, nil, nil
	}
	existingSet := map[int]bool{}
	h := c.hostClient()
	season := subscribeSeasonInt(sub)
	if h != nil {
		sn := season
		if resp, err := h.CheckMediaLibraryExists(ctx, pluginsdk.MediaLibraryExistsRequest{
			Title:        sub.Name,
			Year:         extractYearStr(sub.Year),
			Type:         "电视剧",
			TMDBID:       sub.TMDBID,
			Season:       &sn,
			TotalEpisode: sub.TotalEpisode,
		}); err == nil && resp != nil {
			if resp.Complete && len(resp.ExistingEpisodes) == 0 {
				for _, e := range target {
					existingSet[e] = true
				}
			}
			for _, e := range resp.ExistingEpisodes {
				if e > 0 {
					existingSet[e] = true
				}
			}
		}
	}
	// Also union subscription's own completed_episodes
	for _, e := range sub.CompletedEpisodes {
		if e > 0 {
			existingSet[e] = true
		}
	}
	var existing, missing []int
	for _, e := range target {
		if existingSet[e] {
			existing = append(existing, e)
		} else {
			missing = append(missing, e)
		}
	}
	return len(missing) == 0 && len(target) > 0, existing, missing, nil
}

func (c *MPClient) RecognizeTitle(ctx context.Context, title, subtitle, mediaType string) (*MediaInfo, error) {
	h := c.hostClient()
	if h == nil {
		return nil, nil
	}
	resp, err := h.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{
		Title:    title,
		Subtitle: subtitle,
	})
	if err != nil || resp == nil {
		return nil, err
	}
	if resp.TMDBID <= 0 && resp.Title == "" {
		return nil, nil
	}
	mi := &MediaInfo{
		Type:      normalizeMediaType(firstNonEmpty(resp.Type, mediaType)),
		TMDBID:    resp.TMDBID,
		DoubanID:  resp.DoubanID,
		Title:     resp.Title,
		Year:      resp.Year,
		TitleYear: formatTitleYearSimple(resp.Title, resp.Year),
		TMDBFound: resp.TMDBID > 0,
	}
	if mi.TMDBID > 0 {
		mi.MediaSource = "themoviedb"
		mi.MediaID = strconv.Itoa(mi.TMDBID)
	} else if mi.DoubanID != "" {
		mi.MediaSource = "douban"
		mi.MediaID = mi.DoubanID
	}
	return mi, nil
}

func (c *MPClient) ListDownloadersSnapshot(ctx context.Context) (map[string][]NormalizedTorrent, map[string]error) {
	res := map[string][]NormalizedTorrent{}
	errs := map[string]error{}
	h := c.hostClient()
	if h == nil {
		return res, errs
	}
	snaps, err := h.ListDownloaders(ctx)
	if err != nil {
		errs["*"] = err
		return res, errs
	}
	for _, d := range snaps {
		if strings.TrimSpace(d.Error) != "" {
			errs[d.Name] = fmt.Errorf("%s", d.Error)
			continue
		}
		list := make([]NormalizedTorrent, 0, len(d.Torrents))
		for _, raw := range d.Torrents {
			list = append(list, normalizeHostTorrent(d.Name, d.Type, raw))
		}
		res[d.Name] = list
	}
	return res, errs
}

func (c *MPClient) DeleteTorrent(ctx context.Context, downloader, hash string, deleteFiles bool) (bool, error) {
	h := c.hostClient()
	if h != nil {
		ok, msg, err := h.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{
			Downloader:  downloader,
			Hash:        hash,
			DeleteFiles: deleteFiles,
		})
		if err == nil {
			return ok, nil
		}
		// Fallback to REST API if host bridge fails
		if msg != "" {
			_ = msg
		}
	}
	q := url.Values{}
	if downloader != "" {
		q.Set("name", downloader)
	}
	if deleteFiles {
		q.Set("delete_files", "true")
	}
	raw, code, err := c.doMP(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/download/%s?%s", url.PathEscape(hash), q.Encode()), nil)
	if err != nil {
		return false, err
	}
	if code < 200 || code >= 300 {
		return false, fmt.Errorf("DELETE /api/v1/download/%s HTTP %d: %s", hash, code, strings.TrimSpace(string(raw)))
	}
	return true, nil
}

func (c *MPClient) ListDownloadHistory(ctx context.Context, count int) ([]DownloadHistoryRow, error) {
	if count <= 0 {
		count = 200
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/history/download?page=1&count=%d", count), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var list []DownloadHistoryRow
	if json.Unmarshal(raw, &list) == nil {
		return list, nil
	}
	return nil, nil
}

func (c *MPClient) ListTransferHistory(ctx context.Context, title string, count int) ([]TransferHistoryEntry, error) {
	if count <= 0 {
		count = 100
	}
	q := url.Values{"page": {"1"}, "count": {strconv.Itoa(count)}}
	if strings.TrimSpace(title) != "" {
		q.Set("title", strings.TrimSpace(title))
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/history/transfer?"+q.Encode(), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var env struct {
		Success bool `json:"success"`
		Data    struct {
			List []TransferHistoryEntry `json:"list"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil {
		return env.Data.List, nil
	}
	return nil, nil
}

func (c *MPClient) DeleteTransferHistory(ctx context.Context, id int64, deleteSrc, deleteDest bool) error {
	q := url.Values{
		"id":         {strconv.FormatInt(id, 10)},
		"deletesrc":  {strconv.FormatBool(deleteSrc)},
		"deletedest": {strconv.FormatBool(deleteDest)},
	}
	raw, code, err := c.doMP(ctx, http.MethodDelete, "/api/v1/history/transfer?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("DELETE /api/v1/history/transfer HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *MPClient) ListLastSearchCandidates(ctx context.Context) ([]DecisionCandidateBrief, error) {
	c.cacheMu.RLock()
	if time.Since(c.lastSearchT) < 2*time.Minute && c.lastSearchC != nil {
		out := append([]DecisionCandidateBrief(nil), c.lastSearchC...)
		c.cacheMu.RUnlock()
		return out, nil
	}
	c.cacheMu.RUnlock()

	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/search/last", nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var items []struct {
		TorrentInfo struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			SiteName    string `json:"site_name"`
			Enclosure   string `json:"enclosure"`
			PageURL     string `json:"page_url"`
		} `json:"torrent_info"`
		MetaInfo struct {
			EpisodeList []int `json:"episode_list"`
		} `json:"meta_info"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil, nil
	}
	out := make([]DecisionCandidateBrief, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.TorrentInfo.Title) == "" {
			continue
		}
		out = append(out, DecisionCandidateBrief{
			Title:       it.TorrentInfo.Title,
			Description: it.TorrentInfo.Description,
			SiteName:    it.TorrentInfo.SiteName,
			Enclosure:   it.TorrentInfo.Enclosure,
			PageURL:     it.TorrentInfo.PageURL,
			Episodes:    it.MetaInfo.EpisodeList,
		})
	}
	c.cacheMu.Lock()
	c.lastSearchC = out
	c.lastSearchT = time.Now()
	c.cacheMu.Unlock()
	return out, nil
}

func (c *MPClient) SendNotify(ctx context.Context, req pluginsdk.NotifyMessageRequest) error {
	h := c.hostClient()
	if h == nil {
		return nil
	}
	_, err := h.SendMessage(ctx, req)
	return err
}

// ---- Normalization Helpers ----

func normalizeHostTorrent(dlName, dlType string, raw map[string]any) NormalizedTorrent {
	hash := strings.ToLower(strings.TrimSpace(webui.AsString(raw, "hash", "")))
	state := strings.TrimSpace(webui.AsString(raw, "state", ""))
	lowState := strings.ToLower(state)
	rawProgress := webui.AsFloat(raw, "progress", 0)
	// MP-Go DownloaderSnapshot reports progress in 0..100; normalize cleanly to 0.0..1.0.
	progress := rawProgress
	if progress > 1.0 {
		progress = progress / 100.0
	}
	if progress < 0 {
		progress = 0
	}
	if progress > 1.0 {
		progress = 1.0
	}
	size := int64(webui.AsFloat(raw, "size", 0))
	compOn := int64(webui.AsFloat(raw, "completion_on", 0))
	seedingSec := int64(webui.AsFloat(raw, "seeding_time", 0))
	if compOn > 0 && seedingSec <= 0 {
		seedingSec = max(0, time.Now().Unix()-compOn)
	}

	var tags []string
	switch tv := raw["tags"].(type) {
	case []any:
		for _, item := range tv {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" && s != "<nil>" {
				tags = append(tags, s)
			}
		}
	case []string:
		for _, s := range tv {
			if st := strings.TrimSpace(s); st != "" {
				tags = append(tags, st)
			}
		}
	case string:
		for _, s := range strings.Split(tv, ",") {
			if st := strings.TrimSpace(s); st != "" {
				tags = append(tags, st)
			}
		}
	}

	var trackerResponses []string
	if msg := strings.TrimSpace(webui.AsString(raw, "tracker_msg", "")); msg != "" {
		trackerResponses = append(trackerResponses, msg)
	}
	if errStr := strings.TrimSpace(webui.AsString(raw, "error_string", "")); errStr != "" && !containsStrFold(trackerResponses, errStr) {
		trackerResponses = append(trackerResponses, errStr)
	}

	// 3-tier completion detection aligned with download/torrent.py
	completed := false
	switch lowState {
	case "uploading", "stalledup", "checkingup", "pausedup", "stoppedup", "queuedup", "forcedup", "seeding", "seed_pending", "seed pending":
		completed = true
	}
	if !completed && (compOn > 0 || seedingSec > 0) {
		completed = true
	}
	if !completed && size > 0 && progress >= 0.9999 {
		completed = true
	}

	// Exact queue waiting states aligned with TorrentInfo.queue_waiting
	queueWaiting := lowState == "queueddl" || lowState == "download pending" || lowState == "download_pending" || lowState == "queued"

	return NormalizedTorrent{
		Downloader:       dlName,
		DownloaderType:   dlType,
		Hash:             hash,
		Title:            webui.AsString(raw, "name", ""),
		State:            state,
		Progress:         progress,
		TotalSize:        size,
		TargetSize:       size,
		Downloaded:       int64(float64(size) * progress),
		Ratio:            webui.AsFloat(raw, "ratio", 0),
		AddOn:            int64(webui.AsFloat(raw, "added_on", 0)),
		CompletionOn:     compOn,
		SeedingTime:      seedingSec,
		Tags:             tags,
		Tracker:          webui.AsString(raw, "tracker", ""),
		TrackerResponses: trackerResponses,
		Completed:        completed,
		QueueWaiting:     queueWaiting,
		SavePath:         webui.AsString(raw, "save_path", ""),
		ContentPath:      webui.AsString(raw, "content_path", ""),
	}
}

func mediaInfoFromHostTMDB(hm *pluginsdk.TMDBMetadataResponse, mt string) *MediaInfo {
	mi := &MediaInfo{
		Type:         mt,
		MediaSource:  "themoviedb",
		MediaID:      strconv.Itoa(hm.TMDBID),
		TMDBID:       hm.TMDBID,
		IMDBID:       hm.IMDBID,
		Title:        hm.Title,
		OriginalTitle: hm.OriginalTitle,
		Year:         hm.Year,
		TitleYear:    formatTitleYearSimple(hm.Title, hm.Year),
		Overview:     hm.Overview,
		PosterPath:   hm.PosterPath,
		BackdropPath: hm.BackdropPath,
		VoteAverage:  hm.VoteAverage,
		TMDBFound:    true,
	}
	if hm.Raw != nil {
		mi.Status = webui.AsString(hm.Raw, "status", "")
		mi.FirstAirDate = webui.AsString(hm.Raw, "first_air_date", "")
		mi.ReleaseDate = webui.AsString(hm.Raw, "release_date", "")
		mi.NumberOfEpisodes = webui.AsInt(hm.Raw, "number_of_episodes", 0)
	}
	return mi
}

func formatTitleYearSimple(name, year string) string {
	n := strings.TrimSpace(name)
	y := extractYearStr(year)
	if n == "" {
		return ""
	}
	if y != "" && !strings.Contains(n, "("+y+")") && !strings.Contains(n, "（"+y+"）") {
		return fmt.Sprintf("%s (%s)", n, y)
	}
	return n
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
