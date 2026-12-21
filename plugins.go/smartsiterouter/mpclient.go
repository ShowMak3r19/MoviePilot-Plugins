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
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go/internal/webui"
)

const defaultTMDBAPIKey = "db55323b8d3e4154498498a75642b381"

// HostAPI 抽象所有宿主 UDS / MP 本机 REST / TMDB 调用，便于单元测试完全 Mock。
type HostAPI interface {
	ListSites(ctx context.Context) ([]SiteInfo, error)
	GetSiteStatistics(ctx context.Context) ([]SiteStatistic, error)
	ListSubscribes(ctx context.Context) ([]*SubscribeRecord, error)
	GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error)
	UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error
	ForceSearchSubscribe(ctx context.Context, id int64) error
	GetSubscribeDecisions(ctx context.Context, id int64) (*DecisionSummary, error)
	FetchSiteResources(ctx context.Context, siteID int64, keyword string) ([]TorrentResource, error)
	GetSubscribeFilterRuleGroups(ctx context.Context) ([]string, error)
	GetFilterProfiles(ctx context.Context) ([]FilterProfileSummary, error)
	GetSubscribeCategoryRules(ctx context.Context) ([]SubscribeCategoryRuleSummary, error)
	EvaluateRulePK(ctx context.Context, profileName string, cands []RuleTestCandidate) ([]RuleTestResult, error)
	FetchMediaMeta(ctx context.Context, sub *SubscribeRecord) (*MediaMeta, error)
	SendNotify(ctx context.Context, req pluginsdk.NotifyMessageRequest) error
}

// MPClient 生产实现：组合宿主 UDS 能力桥与 MP 本机 REST API。
type MPClient struct {
	host    *pluginsdk.HostClient
	httpCli *http.Client
	getCfg  func() Config

	mu              sync.RWMutex
	metaCache       map[string]cachedMeta
	lastRESTChecked bool
	lastRESTOK      bool
	lastRESTErr     string
}

type cachedMeta struct {
	val    *MediaMeta
	expire time.Time
}

func NewMPClient(host *pluginsdk.HostClient, getCfg func() Config) *MPClient {
	return &MPClient{
		host:      host,
		httpCli:   &http.Client{Timeout: 30 * time.Second},
		getCfg:    getCfg,
		metaCache: map[string]cachedMeta{},
	}
}

func (c *MPClient) SetHost(host *pluginsdk.HostClient) {
	c.mu.Lock()
	c.host = host
	c.mu.Unlock()
}

func (c *MPClient) hostClient() *pluginsdk.HostClient {
	c.mu.RLock()
	h := c.host
	c.mu.RUnlock()
	return h
}

func (c *MPClient) apiBaseAndTokenInfo() (base, token, source string) {
	cfg := c.getCfg()
	base = strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/")
	if tok := strings.TrimSpace(cfg.MPAPIToken); tok != "" {
		return base, tok, "手动配置"
	}
	if tok := strings.TrimSpace(os.Getenv("API_TOKEN")); tok != "" {
		return base, tok, "容器环境变量"
	}
	if tok := readEnvFileKey("/config/app.env", "API_TOKEN"); tok != "" {
		return base, tok, "/config/app.env"
	}
	return base, "", "未检测到"
}

func (c *MPClient) apiBaseAndToken() (string, string) {
	base, token, _ := c.apiBaseAndTokenInfo()
	return base, token
}

func (c *MPClient) setLastRESTStatus(ok bool, errMsg string) {
	c.mu.Lock()
	c.lastRESTChecked = true
	c.lastRESTOK = ok
	c.lastRESTErr = strings.TrimSpace(errMsg)
	c.mu.Unlock()
}

// ConnectionSummary 返回当前本机 MP REST 接口探测与凭据来源摘要。
func (c *MPClient) ConnectionSummary() (base, tokenSource string, checked, ok bool, errMsg string) {
	base, _, tokenSource = c.apiBaseAndTokenInfo()
	c.mu.RLock()
	checked = c.lastRESTChecked
	ok = c.lastRESTOK
	errMsg = c.lastRESTErr
	c.mu.RUnlock()
	return base, tokenSource, checked, ok, errMsg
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

func (c *MPClient) ListSites(ctx context.Context) ([]SiteInfo, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/site", nil)
	if err == nil && code == http.StatusOK {
		var list []SiteInfo
		if json.Unmarshal(raw, &list) == nil && list != nil {
			c.setLastRESTStatus(true, "")
			return list, nil
		}
		var env struct {
			Data []SiteInfo `json:"data"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Data != nil {
			c.setLastRESTStatus(true, "")
			return env.Data, nil
		}
	}
	if err != nil {
		c.setLastRESTStatus(false, err.Error())
	} else {
		c.setLastRESTStatus(false, fmt.Sprintf("HTTP %d", code))
	}
	if h := c.hostClient(); h != nil {
		items, herr := h.ListSites(ctx)
		if herr == nil {
			out := make([]SiteInfo, 0, len(items))
			for _, it := range items {
				out = append(out, SiteInfo{
					ID:       it.ID,
					Name:     it.Name,
					Domain:   it.Domain,
					IsActive: it.Enabled,
				})
			}
			return out, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("GET /api/v1/site 返回 HTTP %d", code)
}

func (c *MPClient) GetSiteStatistics(ctx context.Context) ([]SiteStatistic, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/site/statistic", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v1/site/statistic 返回 HTTP %d", code)
	}
	var list []SiteStatistic
	if json.Unmarshal(raw, &list) == nil && list != nil {
		return list, nil
	}
	var env struct {
		Data []SiteStatistic `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Data != nil {
		return env.Data, nil
	}
	return nil, nil
}

func (c *MPClient) ListSubscribes(ctx context.Context) ([]*SubscribeRecord, error) {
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
	if h := c.hostClient(); h != nil {
		items, herr := h.ListSubscribes(ctx, "")
		if herr == nil {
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
					BestVersion:     it.BestVersion,
					BestVersionFull: it.BestVersionFull,
					UserNote:        it.UserNote,
					Date:            it.Date,
					LastUpdate:      it.LastUpdate,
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
				if strings.TrimSpace(it.EpisodeGroup) != "" {
					eg := strings.TrimSpace(it.EpisodeGroup)
					rec.EpisodeGroup = &eg
				}
				out = append(out, rec)
			}
			return out, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("GET /api/v1/subscribe 返回 HTTP %d", code)
}

func (c *MPClient) GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/%d", id), nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v1/subscribe/%d 返回 HTTP %d", id, code)
	}
	var rec SubscribeRecord
	if err := json.Unmarshal(raw, &rec); err == nil && rec.ID > 0 {
		return &rec, nil
	}
	var env struct {
		Data *SubscribeRecord `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Data != nil {
		return env.Data, nil
	}
	return nil, fmt.Errorf("解析订阅 #%d 失败", id)
}

func (c *MPClient) UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error {
	payload := map[string]any{"id": id}
	for k, v := range patch {
		payload[k] = v
	}
	raw, code, err := c.doMP(ctx, http.MethodPut, "/api/v1/subscribe/", payload)
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("PUT /api/v1/subscribe/ (#%d) 返回 HTTP %d: %s", id, code, truncateStr(string(raw), 240))
	}
	var resp struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &resp) == nil && resp.Success != nil && !*resp.Success {
		return fmt.Errorf("更新订阅 #%d 失败: %s", id, nonEmptyOr(resp.Message, string(raw)))
	}
	return nil
}

func (c *MPClient) ForceSearchSubscribe(ctx context.Context, id int64) error {
	raw, code, err := c.doMP(ctx, http.MethodPost, fmt.Sprintf("/api/v1/subscribe/%d/force-search", id), map[string]any{})
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("POST /api/v1/subscribe/%d/force-search 返回 HTTP %d: %s", id, code, truncateStr(string(raw), 240))
	}
	return nil
}

func (c *MPClient) GetSubscribeDecisions(ctx context.Context, id int64) (*DecisionSummary, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/%d/decisions", id), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var env struct {
		Data *DecisionSummary `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Data != nil {
		return env.Data, nil
	}
	var direct DecisionSummary
	if json.Unmarshal(raw, &direct) == nil {
		return &direct, nil
	}
	return nil, nil
}

func (c *MPClient) FetchSiteResources(ctx context.Context, siteID int64, keyword string) ([]TorrentResource, error) {
	path := fmt.Sprintf("/api/v1/site/resource/%d", siteID)
	if kw := strings.TrimSpace(keyword); kw != "" {
		path += "?keyword=" + url.QueryEscape(kw)
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("GET %s 返回 HTTP %d: %s", path, code, truncateStr(string(raw), 180))
	}
	var list []TorrentResource
	if json.Unmarshal(raw, &list) == nil && list != nil {
		return list, nil
	}
	var env struct {
		Data []TorrentResource `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Data != nil {
		return env.Data, nil
	}
	return nil, nil
}

func (c *MPClient) GetSubscribeFilterRuleGroups(ctx context.Context) ([]string, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/system/setting/SubscribeFilterRuleGroups", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("读取 SubscribeFilterRuleGroups 返回 HTTP %d", code)
	}
	val, err := unwrapSettingRaw(raw)
	if err != nil || len(val) == 0 {
		return nil, err
	}
	var out []string
	if err := json.Unmarshal(val, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *MPClient) GetFilterProfiles(ctx context.Context) ([]FilterProfileSummary, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/system/setting/StructuredFilterProfiles", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("读取 StructuredFilterProfiles 返回 HTTP %d", code)
	}
	val, err := unwrapSettingRaw(raw)
	if err != nil || len(val) == 0 {
		return nil, err
	}
	var out []FilterProfileSummary
	if err := json.Unmarshal(val, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *MPClient) GetSubscribeCategoryRules(ctx context.Context) ([]SubscribeCategoryRuleSummary, error) {
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/system/setting/SubscribeCategoryRules", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("读取 SubscribeCategoryRules 返回 HTTP %d", code)
	}
	val, err := unwrapSettingRaw(raw)
	if err != nil || len(val) == 0 {
		return nil, err
	}
	var out []SubscribeCategoryRuleSummary
	if err := json.Unmarshal(val, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *MPClient) EvaluateRulePK(ctx context.Context, profileName string, cands []RuleTestCandidate) ([]RuleTestResult, error) {
	if len(cands) == 0 {
		return nil, nil
	}
	body := map[string]any{
		"profile_name": nonEmptyOr(strings.TrimSpace(profileName), "default"),
		"candidates":   cands,
	}
	raw, code, err := c.doMP(ctx, http.MethodPost, "/api/v1/system/ruletest/pk", body)
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("POST /api/v1/system/ruletest/pk 返回 HTTP %d: %s", code, truncateStr(string(raw), 200))
	}
	var env struct {
		Success bool `json:"success"`
		Data    struct {
			Results []struct {
				Index    int `json:"index"`
				Decision struct {
					Passed       bool   `json:"passed"`
					RejectReason string `json:"reject_reason"`
					TierName     string `json:"tier_name"`
					L3Score      int    `json:"l3_score"`
				} `json:"decision"`
			} `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	out := make([]RuleTestResult, 0, len(env.Data.Results))
	for _, r := range env.Data.Results {
		out = append(out, RuleTestResult{
			Index:        r.Index,
			Passed:       r.Decision.Passed,
			RejectReason: r.Decision.RejectReason,
			TierName:     r.Decision.TierName,
			L3Score:      r.Decision.L3Score,
		})
	}
	return out, nil
}

func (c *MPClient) FetchMediaMeta(ctx context.Context, sub *SubscribeRecord) (*MediaMeta, error) {
	if sub == nil {
		return nil, nil
	}
	seasonNum := 0
	if sub.Season != nil {
		seasonNum = *sub.Season
	}
	mt := normalizeMediaType(sub.Type)
	cacheKey := fmt.Sprintf("%s:%d:%s:%d", mt, sub.TMDBID, strings.TrimSpace(sub.DoubanID), seasonNum)
	c.mu.RLock()
	if ent, ok := c.metaCache[cacheKey]; ok && time.Now().Before(ent.expire) && ent.val != nil {
		cp := *ent.val
		c.mu.RUnlock()
		return &cp, nil
	}
	c.mu.RUnlock()

	var meta *MediaMeta
	var err error
	if sub.TMDBID > 0 {
		// 优先复用 MP 本机媒体详情接口（共享宿主 TMDB Key、反代域名、代理与缓存）
		if mpMeta, mperr := c.fetchMediaFromMP(ctx, sub.TMDBID, mt, seasonNum); mperr == nil && mpMeta != nil {
			meta = mpMeta
			// 已完结剧集需精确末集日期判定是否超阈值，静默尝试补齐季/末集播出日
			if mt == "电视剧" && isEndedMediaStatus(meta.Status) && meta.SeasonLastAirDate == "" && meta.LastAirDate == "" {
				c.enrichEndedTVAirDates(ctx, meta, sub.TMDBID, seasonNum)
			}
		}
		if meta == nil {
			if mt == "电视剧" {
				meta, err = c.fetchTMDBTV(ctx, sub.TMDBID, seasonNum)
			} else {
				meta, err = c.fetchTMDBMovie(ctx, sub.TMDBID)
			}
		}
		if (err != nil || meta == nil) && c.hostClient() != nil {
			apiType := "movie"
			if mt == "电视剧" {
				apiType = "tv"
			}
			if hm, herr := c.hostClient().GetTMDBMetadata(ctx, apiType, sub.TMDBID, "zh-CN"); herr == nil && hm != nil && hm.TMDBID > 0 {
				meta = metaFromHostTMDB(hm, mt)
				err = nil
			}
		}
	}
	if meta == nil && strings.TrimSpace(sub.DoubanID) != "" && c.hostClient() != nil {
		if dm, derr := c.hostClient().GetDoubanMetadata(ctx, sub.DoubanID, mt); derr == nil && dm != nil {
			meta = &MediaMeta{
				Type:        mt,
				Title:       nonEmptyOr(dm.Title, sub.Name),
				Year:        nonEmptyOr(dm.Year, sub.Year),
				ReleaseDate: dm.Year,
				FetchedAt:   time.Now().Unix(),
			}
			err = nil
		}
	}
	if meta != nil {
		if meta.IMDBID == "" && strings.TrimSpace(sub.IMDBID) != "" {
			meta.IMDBID = strings.TrimSpace(sub.IMDBID)
		}
		c.mu.Lock()
		c.metaCache[cacheKey] = cachedMeta{val: meta, expire: time.Now().Add(6 * time.Hour)}
		c.mu.Unlock()
		cp := *meta
		return &cp, nil
	}
	return nil, err
}

func isEndedMediaStatus(status string) bool {
	st := strings.ToLower(strings.TrimSpace(status))
	return st == "ended" || st == "canceled" || st == "cancelled"
}

func (c *MPClient) fetchMediaFromMP(ctx context.Context, tmdbID int, mt string, seasonNum int) (*MediaMeta, error) {
	path := fmt.Sprintf("/api/v1/media/tmdb:%d?type_name=%s", tmdbID, url.QueryEscape(mt))
	raw, code, err := c.doMP(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET %s 返回 HTTP %d", path, code)
	}
	var payload struct {
		TMDBID           int            `json:"tmdb_id"`
		IMDBID           string         `json:"imdb_id"`
		Title            string         `json:"title"`
		EnTitle          string         `json:"en_title"`
		OriginalTitle    string         `json:"original_title"`
		OriginalLanguage string         `json:"original_language"`
		Year             string         `json:"year"`
		ReleaseDate      string         `json:"release_date"`
		Extra            map[string]any `json:"extra"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if payload.TMDBID <= 0 && strings.TrimSpace(payload.Title) == "" {
		return nil, fmt.Errorf("MP 媒体详情为空 (tmdb:%d)", tmdbID)
	}

	var aliases []string
	if s := strings.TrimSpace(payload.EnTitle); s != "" {
		aliases = append(aliases, s)
	}
	var status string
	var seasonAirDateFallback string
	if payload.Extra != nil {
		status = strings.TrimSpace(webui.AsString(payload.Extra, "status", ""))
		if rawNames, ok := payload.Extra["names"]; ok {
			if list, ok2 := rawNames.([]any); ok2 {
				for _, item := range list {
					if s := strings.TrimSpace(fmt.Sprint(item)); s != "" && s != "<nil>" {
						aliases = append(aliases, s)
					}
				}
			}
		}
		if rawDates, ok := payload.Extra["seasons_air_dates"]; ok {
			if dm, ok2 := rawDates.(map[string]any); ok2 {
				if seasonNum > 0 {
					if v, exists := dm[fmt.Sprintf("%d", seasonNum)]; exists {
						seasonAirDateFallback = strings.TrimSpace(fmt.Sprint(v))
					}
				}
				if seasonAirDateFallback == "" {
					for k, v := range dm {
						if k == "0" {
							continue
						}
						d := strings.TrimSpace(fmt.Sprint(v))
						if d != "" && d != "<nil>" && d > seasonAirDateFallback {
							seasonAirDateFallback = d
						}
					}
				}
			}
		}
	}

	meta := &MediaMeta{
		Type:             mt,
		TMDBID:           payload.TMDBID,
		IMDBID:           strings.TrimSpace(payload.IMDBID),
		Title:            strings.TrimSpace(payload.Title),
		OriginalTitle:    strings.TrimSpace(payload.OriginalTitle),
		OriginalLanguage: strings.TrimSpace(payload.OriginalLanguage),
		Aliases:          dedupeStrings(aliases),
		Year:             nonEmptyOr(strings.TrimSpace(payload.Year), extractYearStr(payload.ReleaseDate)),
		Status:           status,
		FetchedAt:        time.Now().Unix(),
	}
	if meta.TMDBID == 0 {
		meta.TMDBID = tmdbID
	}
	rel := strings.TrimSpace(payload.ReleaseDate)
	if mt == "电视剧" {
		meta.FirstAirDate = rel
		// 若为已完结剧集且该季首播日已超过 2 年，可直接作为兜底末播参考日，无需再额外直连 TMDB
		if isEndedMediaStatus(status) && seasonAirDateFallback != "" {
			if dt, ok := parseFlexDate(seasonAirDateFallback); ok && time.Since(dt) > 730*24*time.Hour {
				meta.LastAirDate = seasonAirDateFallback
			}
		}
	} else {
		meta.ReleaseDate = rel
	}
	return meta, nil
}

// enrichEndedTVAirDates 仅对已完结且缺少精确末集日期的剧集静默补充 TMDB 末播日期，失败不影响主流程。
func (c *MPClient) enrichEndedTVAirDates(ctx context.Context, meta *MediaMeta, tmdbID, seasonNum int) {
	if meta == nil || tmdbID <= 0 {
		return
	}
	subCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	detail, err := c.fetchTMDBTV(subCtx, tmdbID, seasonNum)
	if err != nil || detail == nil {
		return
	}
	if detail.LastAirDate != "" {
		meta.LastAirDate = detail.LastAirDate
	}
	if detail.NextAirDate != "" {
		meta.NextAirDate = detail.NextAirDate
	}
	if detail.SeasonLastAirDate != "" {
		meta.SeasonLastAirDate = detail.SeasonLastAirDate
	}
	if detail.SeasonAiredCount > 0 {
		meta.SeasonAiredCount = detail.SeasonAiredCount
	}
}

func (c *MPClient) fetchTMDBMovie(ctx context.Context, tmdbID int) (*MediaMeta, error) {
	var raw struct {
		ID                int    `json:"id"`
		IMDBID            string `json:"imdb_id"`
		Title             string `json:"title"`
		OriginalTitle     string `json:"original_title"`
		OriginalLanguage  string `json:"original_language"`
		Status            string `json:"status"`
		ReleaseDate       string `json:"release_date"`
		AlternativeTitles struct {
			Titles []struct {
				Title string `json:"title"`
			} `json:"titles"`
		} `json:"alternative_titles"`
	}
	path := fmt.Sprintf("/movie/%d?language=zh-CN&append_to_response=alternative_titles", tmdbID)
	if err := c.tmdbGetJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	aliases := make([]string, 0, len(raw.AlternativeTitles.Titles))
	for _, t := range raw.AlternativeTitles.Titles {
		if s := strings.TrimSpace(t.Title); s != "" {
			aliases = append(aliases, s)
		}
	}
	return &MediaMeta{
		Type:             "电影",
		TMDBID:           raw.ID,
		IMDBID:           strings.TrimSpace(raw.IMDBID),
		Title:            strings.TrimSpace(raw.Title),
		OriginalTitle:    strings.TrimSpace(raw.OriginalTitle),
		OriginalLanguage: strings.TrimSpace(raw.OriginalLanguage),
		Aliases:          dedupeStrings(aliases),
		Year:             extractYearStr(raw.ReleaseDate),
		Status:           strings.TrimSpace(raw.Status),
		ReleaseDate:      strings.TrimSpace(raw.ReleaseDate),
		FetchedAt:        time.Now().Unix(),
	}, nil
}

func (c *MPClient) fetchTMDBTV(ctx context.Context, tmdbID int, seasonNum int) (*MediaMeta, error) {
	var raw struct {
		ID               int    `json:"id"`
		Name             string `json:"name"`
		OriginalName     string `json:"original_name"`
		OriginalLanguage string `json:"original_language"`
		Status           string `json:"status"`
		FirstAirDate     string `json:"first_air_date"`
		LastAirDate      string `json:"last_air_date"`
		ExternalIDs      struct {
			IMDBID string `json:"imdb_id"`
		} `json:"external_ids"`
		LastEpisodeToAir *struct {
			AirDate       string `json:"air_date"`
			SeasonNumber  int    `json:"season_number"`
			EpisodeNumber int    `json:"episode_number"`
		} `json:"last_episode_to_air"`
		NextEpisodeToAir *struct {
			AirDate       string `json:"air_date"`
			SeasonNumber  int    `json:"season_number"`
			EpisodeNumber int    `json:"episode_number"`
		} `json:"next_episode_to_air"`
		AlternativeTitles struct {
			Results []struct {
				Title string `json:"title"`
			} `json:"results"`
		} `json:"alternative_titles"`
	}
	path := fmt.Sprintf("/tv/%d?language=zh-CN&append_to_response=external_ids,alternative_titles", tmdbID)
	if err := c.tmdbGetJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	aliases := make([]string, 0, len(raw.AlternativeTitles.Results))
	for _, t := range raw.AlternativeTitles.Results {
		if s := strings.TrimSpace(t.Title); s != "" {
			aliases = append(aliases, s)
		}
	}
	meta := &MediaMeta{
		Type:             "电视剧",
		TMDBID:           raw.ID,
		IMDBID:           strings.TrimSpace(raw.ExternalIDs.IMDBID),
		Title:            strings.TrimSpace(raw.Name),
		OriginalTitle:    strings.TrimSpace(raw.OriginalName),
		OriginalLanguage: strings.TrimSpace(raw.OriginalLanguage),
		Aliases:          dedupeStrings(aliases),
		Year:             extractYearStr(raw.FirstAirDate),
		Status:           strings.TrimSpace(raw.Status),
		FirstAirDate:     strings.TrimSpace(raw.FirstAirDate),
		LastAirDate:      strings.TrimSpace(raw.LastAirDate),
		FetchedAt:        time.Now().Unix(),
	}
	if raw.LastEpisodeToAir != nil && strings.TrimSpace(raw.LastEpisodeToAir.AirDate) != "" {
		meta.LastAirDate = strings.TrimSpace(raw.LastEpisodeToAir.AirDate)
	}
	if raw.NextEpisodeToAir != nil && strings.TrimSpace(raw.NextEpisodeToAir.AirDate) != "" {
		meta.NextAirDate = strings.TrimSpace(raw.NextEpisodeToAir.AirDate)
	}
	if seasonNum > 0 {
		var seasonRaw struct {
			Episodes []struct {
				EpisodeNumber int    `json:"episode_number"`
				AirDate       string `json:"air_date"`
			} `json:"episodes"`
		}
		spath := fmt.Sprintf("/tv/%d/season/%d?language=zh-CN", tmdbID, seasonNum)
		if c.tmdbGetJSON(ctx, spath, &seasonRaw) == nil && len(seasonRaw.Episodes) > 0 {
			today := time.Now().Format("2006-01-02")
			aired := 0
			lastSeasonDate := ""
			for _, ep := range seasonRaw.Episodes {
				ad := strings.TrimSpace(ep.AirDate)
				if ad != "" {
					if ad > lastSeasonDate {
						lastSeasonDate = ad
					}
					if ad <= today {
						aired++
					}
				}
			}
			meta.SeasonLastAirDate = lastSeasonDate
			meta.SeasonAiredCount = aired
		}
	}
	return meta, nil
}

func (c *MPClient) tmdbGetJSON(ctx context.Context, apiPath string, dst any) error {
	cfg := c.getCfg()
	base := normalizeTMDBBase(cfg.TMDBAPIDomain)
	key := resolveTMDBAPIKey(cfg)
	fullURL := base + apiPath
	headers := map[string]string{"Accept": "application/json"}
	if len(key) > 40 {
		headers["Authorization"] = "Bearer " + key
	} else {
		sep := "?"
		if strings.Contains(fullURL, "?") {
			sep = "&"
		}
		fullURL += sep + "api_key=" + url.QueryEscape(key)
	}
	if h := c.hostClient(); h != nil {
		resp, err := h.NetFetch(ctx, pluginsdk.NetFetchRequest{
			URL:            fullURL,
			Method:         http.MethodGet,
			Headers:        headers,
			UseProxy:       true,
			TimeoutSeconds: 15,
		})
		if err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return json.Unmarshal([]byte(resp.Body), dst)
		}
		if err != nil {
			return err
		}
		if resp != nil {
			return fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(dst)
}

func (c *MPClient) SendNotify(ctx context.Context, req pluginsdk.NotifyMessageRequest) error {
	if h := c.hostClient(); h != nil {
		_, err := h.SendMessage(ctx, req)
		return err
	}
	return nil
}

func metaFromHostTMDB(hm *pluginsdk.TMDBMetadataResponse, mt string) *MediaMeta {
	m := &MediaMeta{
		Type:          mt,
		TMDBID:        hm.TMDBID,
		IMDBID:        strings.TrimSpace(hm.IMDBID),
		Title:         strings.TrimSpace(hm.Title),
		OriginalTitle: strings.TrimSpace(hm.OriginalTitle),
		Year:          strings.TrimSpace(hm.Year),
		FetchedAt:     time.Now().Unix(),
	}
	if hm.Raw != nil {
		m.Status = webui.AsString(hm.Raw, "status", "")
		m.OriginalLanguage = webui.AsString(hm.Raw, "original_language", "")
		m.ReleaseDate = webui.AsString(hm.Raw, "release_date", "")
		m.FirstAirDate = webui.AsString(hm.Raw, "first_air_date", "")
		m.LastAirDate = webui.AsString(hm.Raw, "last_air_date", "")
	}
	return m
}

func unwrapSettingRaw(raw []byte) (json.RawMessage, error) {
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && len(env.Data) > 0 && string(env.Data) != "null" {
		var inner struct {
			Value json.RawMessage `json:"value"`
		}
		if json.Unmarshal(env.Data, &inner) == nil && len(inner.Value) > 0 && string(inner.Value) != "null" {
			return inner.Value, nil
		}
		return env.Data, nil
	}
	return raw, nil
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
		d = strings.TrimSpace(os.Getenv("TMDB_API_DOMAIN"))
	}
	if d == "" {
		d = readEnvFileKey("/config/app.env", "TMDB_API_DOMAIN")
	}
	if d == "" {
		return defaultTMDBBase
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
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, prefix)), `"'`)
		}
	}
	return ""
}
