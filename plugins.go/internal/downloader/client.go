package downloader

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config configures a direct qBittorrent or Transmission connection.
type Config struct {
	Type     string `json:"type"` // qbittorrent | transmission
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// Torrent represents a normalized torrent entry.
type Torrent struct {
	Hash       string   `json:"hash"`
	Name       string   `json:"name"`
	SavePath   string   `json:"save_path"`
	Category   string   `json:"category"`
	Tags       []string `json:"tags"`
	Size       int64    `json:"size"`
	Progress   float64  `json:"progress"`
	State      string   `json:"state"`
	Tracker    string   `json:"tracker"`
	Trackers   []string `json:"trackers"`
	AddedOn    int64    `json:"added_on"`
	SeedingSec int64    `json:"seeding_sec"`
}

// AddOptions specifies how to add a torrent to a downloader.
type AddOptions struct {
	TorrentBytes []byte
	FileName     string
	URL          string
	SavePath     string
	Category     string
	Tags         []string
	Paused       bool
	SkipChecking bool
	ForceStart   bool
}

// Client is a unified qBittorrent / Transmission downloader client.
type Client interface {
	ListTorrents(ctx context.Context) ([]Torrent, error)
	AddTorrent(ctx context.Context, opts AddOptions) error
	DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) error
	SetTags(ctx context.Context, hashes []string, tags []string) error
}

// New creates a Downloader Client from Config.
func New(cfg Config) (Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
	if base == "" {
		return nil, errors.New("下载器地址不能为空")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "qb", "qbittorrent":
		jar, _ := cookiejar.New(nil)
		return &QBClient{
			baseURL:  base,
			username: cfg.Username,
			password: cfg.Password,
			http:     &http.Client{Jar: jar, Timeout: 30 * time.Second},
		}, nil
	case "tr", "transmission":
		rpc := base
		if !strings.HasSuffix(rpc, "/transmission/rpc") {
			rpc += "/transmission/rpc"
		}
		return &TRClient{
			rpcURL:   rpc,
			username: cfg.Username,
			password: cfg.Password,
			http:     &http.Client{Timeout: 30 * time.Second},
		}, nil
	default:
		return nil, fmt.Errorf("不支持的下载器类型: %s", cfg.Type)
	}
}

// ---------------- qBittorrent ----------------

type QBClient struct {
	baseURL  string
	username string
	password string
	http     *http.Client
	mu       sync.Mutex
	loggedIn bool
}

func (q *QBClient) loginLocked(ctx context.Context) error {
	if q.loggedIn {
		return nil
	}
	if q.username == "" && q.password == "" {
		q.loggedIn = true
		return nil
	}
	form := url.Values{"username": {q.username}, "password": {q.password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.baseURL+"/")
	resp, err := q.http.Do(req)
	if err != nil {
		return fmt.Errorf("qBittorrent 登录请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 400 || (!strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(body))), "ok") && resp.StatusCode != 204 && len(body) > 0) {
		return fmt.Errorf("qBittorrent 登录失败 (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	q.loggedIn = true
	return nil
}

func (q *QBClient) do(ctx context.Context, method, path, ct string, body []byte) ([]byte, int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if err := q.loginLocked(ctx); err != nil {
			return nil, 0, err
		}
		var rdr io.Reader
		if len(body) > 0 {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, q.baseURL+path, rdr)
		if err != nil {
			return nil, 0, err
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Referer", q.baseURL+"/")
		resp, err := q.http.Do(req)
		if err != nil {
			return nil, 0, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if rerr != nil {
			return nil, resp.StatusCode, rerr
		}
		if resp.StatusCode == http.StatusForbidden && attempt == 0 {
			q.loggedIn = false
			continue
		}
		return raw, resp.StatusCode, nil
	}
	return nil, http.StatusForbidden, errors.New("qBittorrent 认证失败")
}

func (q *QBClient) ListTorrents(ctx context.Context) ([]Torrent, error) {
	raw, code, err := q.do(ctx, http.MethodGet, "/api/v2/torrents/info", "", nil)
	if err != nil {
		return nil, err
	}
	if code >= 400 {
		return nil, fmt.Errorf("qBittorrent 获取种子列表失败 (%d): %s", code, strings.TrimSpace(string(raw)))
	}
	var rows []struct {
		Hash        string  `json:"hash"`
		Name        string  `json:"name"`
		SavePath    string  `json:"save_path"`
		Category    string  `json:"category"`
		Tags        string  `json:"tags"`
		Size        int64   `json:"size"`
		Progress    float64 `json:"progress"`
		State       string  `json:"state"`
		Tracker     string  `json:"tracker"`
		AddedOn     int64   `json:"added_on"`
		SeedingTime int64   `json:"seeding_time"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	out := make([]Torrent, 0, len(rows))
	for _, r := range rows {
		var tags []string
		for _, t := range strings.Split(r.Tags, ",") {
			if st := strings.TrimSpace(t); st != "" {
				tags = append(tags, st)
			}
		}
		out = append(out, Torrent{
			Hash:       strings.ToLower(strings.TrimSpace(r.Hash)),
			Name:       r.Name,
			SavePath:   r.SavePath,
			Category:   r.Category,
			Tags:       tags,
			Size:       r.Size,
			Progress:   r.Progress,
			State:      r.State,
			Tracker:    r.Tracker,
			AddedOn:    r.AddedOn,
			SeedingSec: r.SeedingTime,
		})
	}
	return out, nil
}

func (q *QBClient) AddTorrent(ctx context.Context, opts AddOptions) error {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if len(opts.TorrentBytes) > 0 {
		fn := opts.FileName
		if fn == "" {
			fn = "upload.torrent"
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="torrents"; filename=%q`, fn))
		h.Set("Content-Type", "application/x-bittorrent")
		part, err := mw.CreatePart(h)
		if err != nil {
			return err
		}
		if _, err := part.Write(opts.TorrentBytes); err != nil {
			return err
		}
	} else if opts.URL != "" {
		_ = mw.WriteField("urls", opts.URL)
	} else {
		return errors.New("缺少种子内容或 URL")
	}
	if opts.SavePath != "" {
		_ = mw.WriteField("savepath", opts.SavePath)
		_ = mw.WriteField("autoTMM", "false")
	}
	if opts.Category != "" {
		_ = mw.WriteField("category", opts.Category)
	}
	if len(opts.Tags) > 0 {
		_ = mw.WriteField("tags", strings.Join(opts.Tags, ","))
	}
	pausedStr := strconv.FormatBool(opts.Paused)
	_ = mw.WriteField("paused", pausedStr)
	_ = mw.WriteField("stopped", pausedStr)
	if opts.SkipChecking {
		_ = mw.WriteField("skip_checking", "true")
	}
	if opts.ForceStart && !opts.Paused {
		_ = mw.WriteField("forced", "true")
	}
	_ = mw.Close()

	raw, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/add", mw.FormDataContentType(), buf.Bytes())
	if err != nil {
		return err
	}
	if code == http.StatusConflict {
		return nil // already exists
	}
	if code >= 400 || strings.EqualFold(strings.TrimSpace(string(raw)), "Fails.") {
		return fmt.Errorf("qBittorrent 添加种子失败 (%d): %s", code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (q *QBClient) DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{
		"hashes":      {strings.Join(hashes, "|")},
		"deleteFiles": {strconv.FormatBool(deleteFiles)},
	}
	raw, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/delete", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return err
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 删除种子失败 (%d): %s", code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (q *QBClient) SetTags(ctx context.Context, hashes []string, tags []string) error {
	if len(hashes) == 0 || len(tags) == 0 {
		return nil
	}
	form := url.Values{
		"hashes": {strings.Join(hashes, "|")},
		"tags":   {strings.Join(tags, ",")},
	}
	_, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/addTags", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return err
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 添加标签失败 (%d)", code)
	}
	return nil
}

// ---------------- Transmission ----------------

type TRClient struct {
	rpcURL    string
	username  string
	password  string
	http      *http.Client
	mu        sync.Mutex
	sessionID string
}

func (t *TRClient) rpc(ctx context.Context, method string, args map[string]any, out any) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	payload, _ := json.Marshal(map[string]any{
		"method":    method,
		"arguments": args,
	})
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.rpcURL, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if t.sessionID != "" {
			req.Header.Set("X-Transmission-Session-Id", t.sessionID)
		}
		if t.username != "" || t.password != "" {
			req.SetBasicAuth(t.username, t.password)
		}
		resp, err := t.http.Do(req)
		if err != nil {
			return fmt.Errorf("Transmission RPC 请求失败: %w", err)
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		sid := resp.Header.Get("X-Transmission-Session-Id")
		resp.Body.Close()
		if rerr != nil {
			return rerr
		}
		if resp.StatusCode == http.StatusConflict && sid != "" && attempt == 0 {
			t.sessionID = sid
			continue
		}
		if resp.StatusCode >= 400 {
			return fmt.Errorf("Transmission RPC HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var env struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return err
		}
		if env.Result != "success" {
			return fmt.Errorf("Transmission RPC 错误: %s", env.Result)
		}
		if out != nil && len(env.Arguments) > 0 {
			return json.Unmarshal(env.Arguments, out)
		}
		return nil
	}
	return errors.New("Transmission Session 握手失败")
}

func (t *TRClient) ListTorrents(ctx context.Context) ([]Torrent, error) {
	var res struct {
		Torrents []struct {
			ID          int64    `json:"id"`
			HashString  string   `json:"hashString"`
			Name        string   `json:"name"`
			DownloadDir string   `json:"downloadDir"`
			Labels      []string `json:"labels"`
			TotalSize   int64    `json:"totalSize"`
			PercentDone float64  `json:"percentDone"`
			Status      int      `json:"status"`
			AddedDate   int64    `json:"addedDate"`
			SecondsSeed int64    `json:"secondsSeeding"`
			Trackers    []struct {
				Announce string `json:"announce"`
			} `json:"trackers"`
		} `json:"torrents"`
	}
	err := t.rpc(ctx, "torrent-get", map[string]any{
		"fields": []string{"id", "hashString", "name", "downloadDir", "labels", "totalSize", "percentDone", "status", "addedDate", "secondsSeeding", "trackers"},
	}, &res)
	if err != nil {
		return nil, err
	}
	out := make([]Torrent, 0, len(res.Torrents))
	for _, r := range res.Torrents {
		var trs []string
		for _, tr := range r.Trackers {
			if tr.Announce != "" {
				trs = append(trs, tr.Announce)
			}
		}
		firstTr := ""
		if len(trs) > 0 {
			firstTr = trs[0]
		}
		state := "stopped"
		switch r.Status {
		case 1, 2:
			state = "checking"
		case 3, 4:
			state = "downloading"
		case 5, 6:
			state = "seeding"
		}
		out = append(out, Torrent{
			Hash:       strings.ToLower(strings.TrimSpace(r.HashString)),
			Name:       r.Name,
			SavePath:   r.DownloadDir,
			Tags:       r.Labels,
			Size:       r.TotalSize,
			Progress:   r.PercentDone,
			State:      state,
			Tracker:    firstTr,
			Trackers:   trs,
			AddedOn:    r.AddedDate,
			SeedingSec: r.SecondsSeed,
		})
	}
	return out, nil
}

func (t *TRClient) AddTorrent(ctx context.Context, opts AddOptions) error {
	args := map[string]any{
		"paused": opts.Paused,
	}
	if len(opts.TorrentBytes) > 0 {
		args["metainfo"] = base64.StdEncoding.EncodeToString(opts.TorrentBytes)
	} else if opts.URL != "" {
		args["filename"] = opts.URL
	} else {
		return errors.New("缺少种子内容或 URL")
	}
	if opts.SavePath != "" {
		args["download-dir"] = opts.SavePath
	}
	if len(opts.Tags) > 0 {
		args["labels"] = opts.Tags
	}
	var addRes struct {
		TorrentAdded     *struct{ ID int64 `json:"id"` } `json:"torrent-added"`
		TorrentDuplicate *struct{ ID int64 `json:"id"` } `json:"torrent-duplicate"`
	}
	if err := t.rpc(ctx, "torrent-add", args, &addRes); err != nil {
		return err
	}
	if addRes.TorrentAdded != nil && len(opts.Tags) > 0 {
		_ = t.rpc(ctx, "torrent-set", map[string]any{
			"ids":    []int64{addRes.TorrentAdded.ID},
			"labels": opts.Tags,
		}, nil)
	}
	return nil
}

func (t *TRClient) DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) error {
	if len(hashes) == 0 {
		return nil
	}
	return t.rpc(ctx, "torrent-remove", map[string]any{
		"ids":               hashes,
		"delete-local-data": deleteFiles,
	}, nil)
}

func (t *TRClient) SetTags(ctx context.Context, hashes []string, tags []string) error {
	if len(hashes) == 0 || len(tags) == 0 {
		return nil
	}
	return t.rpc(ctx, "torrent-set", map[string]any{
		"ids":    hashes,
		"labels": tags,
	}, nil)
}
