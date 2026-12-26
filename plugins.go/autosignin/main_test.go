package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestIsLoginRequired(t *testing.T) {
	tests := []struct {
		name     string
		finalURL string
		body     string
		want     bool
	}{
		{
			name:     "audiences logged-in homepage with 未登录 inside script comment",
			finalURL: "https://audiences.me/",
			body: `<html><head><title>Audiences :: 首页 - Powered by NexusPHP</title></head><body>
				<a href="userdetails.php?id=12345">User</a>
				<a href="logout.php">退出</a>
				<script>
				/*
				 * 统一由 PHP 决定初始值 —— 登录用户跨设备一致；未登录 / 无偏好时默认显示。
				 * login.php 也可能在脚本注释里出现
				 */
				console.log("ok");
				</script>
			</body></html>`,
			want: false,
		},
		{
			name:     "logged-in page with visible mention of 未登录 in announcement",
			finalURL: "https://audiences.me/index.php",
			body: `<html><body>
				<a href="usercp.php">控制面板</a>
				<a href="logout.php">退出</a>
				<div class="news">公告：未登录访客无法查看种子列表</div>
			</body></html>`,
			want: false,
		},
		{
			name:     "redirected to login.php with 200 or 403",
			finalURL: "https://audiences.me/login.php?returnto=%2F",
			body:     `<html><body>Just a moment...</body></html>`,
			want:     true,
		},
		{
			name:     "inline login form without redirect",
			finalURL: "https://example.pt/index.php",
			body: `<html><body>
				<form action="takelogin.php" method="post">
					<input type="text" name="username">
					<input type="password" name="password">
				</form>
			</body></html>`,
			want: true,
		},
		{
			name:     "plain text login required error without logged-in markers",
			finalURL: "https://example.pt/attendance.php",
			body:     `<html><body><p>您尚未登录，请先登录</p></body></html>`,
			want:     true,
		},
		{
			name:     "cloudflare 403 block page without login url or form",
			finalURL: "https://audiences.me/",
			body:     `<html><head><title>Just a moment...</title></head><body>Enable JavaScript and cookies to continue</body></html>`,
			want:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isLoginRequired(tc.finalURL, tc.body); got != tc.want {
				t.Fatalf("isLoginRequired(%q) = %v, want %v", tc.finalURL, got, tc.want)
			}
		})
	}
}

func TestVisitSiteAndRedirectHandling(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><script>/* 未登录 */</script></body></html>`))
	})
	mux.HandleFunc("/expired", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login.php?returnto=%2F", http.StatusFound)
	})
	mux.HandleFunc("/login.php", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<html><body>403 Forbidden</body></html>`))
	})
	mux.HandleFunc("/cf403", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<html><body>Cloudflare Challenge</body></html>`))
	})
	mux.HandleFunc("/attendance.php", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><script>/* 未登录默认隐藏 */</script><p>签到成功 这是您的第 350 次签到，已连续签到 69 天，本次签到获得 100 个蝌蚪。</p></body></html>`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli := srv.Client()
	ctx := context.Background()

	if ok, detail := visitSite(ctx, cli, srv.URL+"/ok", "c_secure_uid=1", "UA"); !ok {
		t.Fatalf("expected /ok to succeed, got ok=%v detail=%q", ok, detail)
	}
	if ok, detail := visitSite(ctx, cli, srv.URL+"/expired", "", "UA"); ok || !strings.Contains(detail, "Cookie 已失效") {
		t.Fatalf("expected /expired to fail as expired cookie, got ok=%v detail=%q", ok, detail)
	}
	if ok, detail := visitSite(ctx, cli, srv.URL+"/cf403", "c_secure_uid=1", "UA"); ok || !strings.Contains(detail, "HTTP 403") {
		t.Fatalf("expected /cf403 to report HTTP 403, got ok=%v detail=%q", ok, detail)
	}
	if ok, detail := signSite(ctx, cli, "qingwapt.com", srv.URL, "c_secure_uid=1", "UA"); !ok || detail != "第350次，连签69天，+100蝌蚪" {
		t.Fatalf("expected structured nexus summary, got ok=%v detail=%q", ok, detail)
	}
}

func TestSignCHDBits_BakaTestSuccessAndVerify(t *testing.T) {
	var signed atomic.Bool
	var gotQID, gotChoice, gotWantSkip string

	mux := http.NewServeMux()
	mux.HandleFunc("/bakatest.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if signed.Load() {
				_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><h1>每日签到</h1><p>今天已经签过到了，明天再来吧！</p></body></html>`))
				return
			}
			_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a>
				<h1>每日签到</h1>
				<form action="/bakatest.php" method="post">
					<input type="hidden" name="questionid" value="535" />
					<input type='radio' name='choice[]' value='2' >柴达木盆地<br />
					<input type='radio' name='choice[]' value='8' >吐鲁番盆地<br />
					<input type="submit" name="submit" value="提交" />
					<input type="submit" name="wantskip" value="不会" />
					<p>1:不会用户,获得5魔力值<br />4:不会却回答正确额外获得5魔力值</p>
				</form></body></html>`))
			return
		}
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			gotQID = r.FormValue("questionid")
			gotChoice = r.FormValue("choice[]")
			gotWantSkip = r.FormValue("wantskip")
			signed.Store(true)
			_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><p>签到完成，您获得了 5 点魔力值！</p></body></html>`))
			return
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ok, detail := signSite(context.Background(), srv.Client(), "ptchdbits.co", srv.URL, "c_secure_uid=1", "UA")
	if !ok {
		t.Fatalf("expected CHDBits sign-in to succeed, got ok=%v detail=%q", ok, detail)
	}
	if gotQID != "535" || (gotChoice != "2" && gotChoice != "8") || gotWantSkip != "不会" {
		t.Fatalf("unexpected POST payload: qid=%q choice=%q wantskip=%q", gotQID, gotChoice, gotWantSkip)
	}
	if !strings.Contains(detail, "获得5魔力") {
		t.Fatalf("expected reward in detail, got %q", detail)
	}

	// Second call should see already-signed without POSTing again
	ok2, detail2 := signSite(context.Background(), srv.Client(), "ptchdbits.co", srv.URL, "c_secure_uid=1", "UA")
	if !ok2 || detail2 != "今日已签到" {
		t.Fatalf("expected second CHDBits call to report 今日已签到, got ok=%v detail=%q", ok2, detail2)
	}
}

func TestSignCHDBits_UnconfirmedMustFailNotFakeSuccess(t *testing.T) {
	mux := http.NewServeMux()
	// Even if homepage returns 200, bakatest failure must NOT be masked as success
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a></body></html>`))
	})
	mux.HandleFunc("/bakatest.php", func(w http.ResponseWriter, r *http.Request) {
		// Always returns the unanswered question form (including rules with "5魔力值")
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a>
			<form action="/bakatest.php" method="post">
				<input type="hidden" name="questionid" value="999" />
				<input type="radio" name="choice[]" value="1" />A
				<input type="submit" name="wantskip" value="不会" />
				<p>1:不会用户,获得5魔力值<br />2:已退学用户签到,获得10魔力值<br />4:不会却回答正确额外获得5魔力值</p>
			</form></body></html>`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ok, detail := signSite(context.Background(), srv.Client(), "ptchdbits.co", srv.URL, "c_secure_uid=1", "UA")
	if ok {
		t.Fatalf("expected unconfirmed CHDBits sign-in to fail, got ok=true detail=%q", detail)
	}
	if !strings.Contains(detail, "未确认已签到") {
		t.Fatalf("unexpected detail: %q", detail)
	}

	// Verify executeTargetSite also keeps ok=false even when DoLog=true
	target := &targetSite{Name: "彩虹岛", Domain: "ptchdbits.co", URL: srv.URL, DoSign: true, DoLog: true}
	okExec, mode, detailExec := executeTargetSite(context.Background(), nil, srv.Client(), target, "c_secure_uid=1", Config{UserAgent: "UA"}, nil)
	if okExec || mode != "签到" || !strings.Contains(detailExec, "已保活，但签到未完成") {
		t.Fatalf("expected executeTargetSite to keep failure and annotate keep-alive, got ok=%v mode=%q detail=%q", okExec, mode, detailExec)
	}
}

func TestSignPterClub_StrictAndClean(t *testing.T) {
	var mode atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/attendance-ajax.php", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte(`{"status":"1","data":" (签到已成功130)","message":"<p>这是您的第 <b>328</b> 次签到，已连续签到 <b>69</b> 天。</p><p>本次签到获得 <b>130</b> 克猫粮。</p>"}`))
		case 1:
			_, _ = w.Write([]byte(`{"status":"0","data":"抱歉","message":"您今天已经签到过了，请勿重复刷新。"}`))
		case 2:
			_, _ = w.Write([]byte(`{"status":"0","data":"错误","message":"签到失败，请稍后重试"}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ok, detail := signSite(context.Background(), srv.Client(), "pterclub.net", srv.URL, "c=1", "UA")
	if !ok || detail != "第328次，连签69天，+130猫粮" {
		t.Fatalf("case 0 failed: ok=%v detail=%q", ok, detail)
	}

	mode.Store(1)
	ok, detail = signSite(context.Background(), srv.Client(), "pterclub.net", srv.URL, "c=1", "UA")
	if !ok || detail != "今日已签到" {
		t.Fatalf("case 1 failed: ok=%v detail=%q", ok, detail)
	}

	mode.Store(2)
	ok, detail = signSite(context.Background(), srv.Client(), "pterclub.net", srv.URL, "c=1", "UA")
	if ok || !strings.Contains(detail, "签到失败") {
		t.Fatalf("case 2 should fail on status=0 error message: ok=%v detail=%q", ok, detail)
	}
}

func TestSignGenericNexusPHP_NoFalsePositiveFromRules(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/rules-only/attendance.php", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a>
			<p>首次签到获得10个憨豆。每次连续签到可额外获得5个憨豆。</p>
			<form method="post"><input type="submit" value="立即签到" /></form>
		</body></html>`))
	})
	mux.HandleFunc("/hhan-ok/attendance.php", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a>
			<p>首次签到获得10个憨豆。每次连续签到可额外获得5个憨豆，若某天未签到则会断签。</p>
			<p>这是您的第470次签到，已连续签到69天，本次签到获得350个憨豆。你目前拥有补签卡26张。</p>
		</body></html>`))
	})
	mux.HandleFunc("/empty-200/attendance.php", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><p>系统维护中</p></body></html>`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	if ok, detail := signGenericNexusPHP(context.Background(), srv.Client(), srv.URL+"/rules-only", "c=1", "UA"); ok {
		t.Fatalf("expected rules-only page with pending button to fail, got ok=true detail=%q", detail)
	}
	if ok, detail := signGenericNexusPHP(context.Background(), srv.Client(), srv.URL+"/hhan-ok", "c=1", "UA"); !ok || detail != "第470次，连签69天，+350憨豆" {
		t.Fatalf("expected hhan summary, got ok=%v detail=%q", ok, detail)
	}
	if ok, detail := signGenericNexusPHP(context.Background(), srv.Client(), srv.URL+"/empty-200", "c=1", "UA"); ok {
		t.Fatalf("expected empty 200 without evidence to fail, got ok=true detail=%q", detail)
	}
}

func TestSignHDSky_OCRCaptchaFlowAndFailure(t *testing.T) {
	var ocrOK atomic.Bool
	ocrOK.Store(true)

	ocrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/captcha/base64" {
			http.NotFound(w, r)
			return
		}
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["base64_img"] == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if ocrOK.Load() {
			_, _ = w.Write([]byte(`{"result":"AB12CD"}`))
		} else {
			_, _ = w.Write([]byte(`{"result":""}`))
		}
	}))
	defer ocrSrv.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/index.php", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><a id="showup">签到</a></body></html>`))
	})
	mux.HandleFunc("/image_code_ajax.php", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"code":"hash123456"}`))
	})
	mux.HandleFunc("/image.php", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake-png-bytes"))
	})
	mux.HandleFunc("/showup.php", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("imagehash") == "hash123456" && r.FormValue("imagestring") == "AB12CD" {
			_, _ = w.Write([]byte(`{"success":true,"message":"50"}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":false,"message":"invalid_imagehash"}`))
	})

	siteSrv := httptest.NewServer(mux)
	defer siteSrv.Close()

	ok, detail := signSiteWithOptions(context.Background(), siteSrv.Client(), "hdsky.me", siteSrv.URL, "c=1", "UA", ocrSrv.URL)
	if !ok || detail != "签到成功" {
		t.Fatalf("expected HDSky OCR sign-in to succeed, got ok=%v detail=%q", ok, detail)
	}

	ocrOK.Store(false)
	ok, detail = signSiteWithOptions(context.Background(), siteSrv.Client(), "hdsky.me", siteSrv.URL, "c=1", "UA", ocrSrv.URL)
	if ok {
		t.Fatalf("expected HDSky OCR failure to return ok=false, got ok=true detail=%q", detail)
	}
}

func TestShouldRetryFailure(t *testing.T) {
	re := regexp.MustCompile("(?i)错误|失败")
	if shouldRetryFailure("Cookie 已失效（页面要求登录）", re) {
		t.Fatal("must not retry expired cookie")
	}
	if shouldRetryFailure("宿主拒绝访问：插件未声明所需权限", re) {
		t.Fatal("must not retry host permission denied")
	}
	if !shouldRetryFailure("彩虹岛签到失败：提交后回读未确认已签到", re) {
		t.Fatal("should retry failure matching retry_keyword")
	}
	if !shouldRetryFailure("context deadline exceeded (Client.Timeout)", nil) {
		t.Fatal("should retry timeout")
	}
}

func startMockUDSHost(t *testing.T, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "mp-host.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return pluginsdk.NewHostClient(sock, "test-token")
}

func TestExecuteTargetSite_PrefersHostSiteFetch_CHDBitsAndHDSky(t *testing.T) {
	var chdSigned atomic.Bool
	var sawPostWantSkip atomic.Bool

	host := startMockUDSHost(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/host/v1/sites/fetch" {
			http.NotFound(w, r)
			return
		}
		var req pluginsdk.SiteFetchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.SiteID {
		case 4: // CHDBits
			if req.URL != "/bakatest.php" {
				t.Errorf("unexpected CHDBits path: %q", req.URL)
			}
			if req.Method == http.MethodGet {
				body := `<html><body><a href="logout.php">退出</a><form action="/bakatest.php" method="post"><input type="hidden" name="questionid" value="562" /><input type="checkbox" name="choice[]" value="4" /><input type="submit" name="wantskip" value="不会" /></form></body></html>`
				if chdSigned.Load() {
					body = `<html><body><a href="logout.php">退出</a><p>今天已经签过到了，明天再来吧！</p></body></html>`
				}
				_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
					StatusCode: 200,
					FinalURL:   "https://ptchdbits.co/bakatest.php",
					Body:       body,
				})
				return
			}
			if req.Method == http.MethodPost {
				vals, _ := url.ParseQuery(req.Body)
				if vals.Get("questionid") == "562" && vals.Get("wantskip") == "不会" {
					sawPostWantSkip.Store(true)
					chdSigned.Store(true)
				}
				_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
					StatusCode: 200,
					FinalURL:   "https://ptchdbits.co/bakatest.php",
					Body:       `<html><body><a href="logout.php">退出</a><p>您获得了 5 点魔力值</p></body></html>`,
				})
				return
			}
		case 3: // HDSky
			_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
				StatusCode: 200,
				FinalURL:   "https://hdsky.me/index.php",
				Body:       `<html><body><a href="logout.php">退出</a><span>[已签到]</span></body></html>`,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	ctx := context.Background()
	chdTarget := &targetSite{SiteID: 4, HasHostCookie: true, Name: "彩虹岛", Domain: "ptchdbits.co", URL: "https://ptchdbits.co", DoSign: true, DoLog: true}
	ok, mode, detail := executeTargetSite(ctx, host, http.DefaultClient, chdTarget, "", Config{UserAgent: "UA"}, nil)
	if !ok || mode != "签到" || !sawPostWantSkip.Load() || !strings.Contains(detail, "获得5魔力") {
		t.Fatalf("expected CHDBits via SiteFetch with empty local cookie to succeed, got ok=%v mode=%q detail=%q", ok, mode, detail)
	}

	hdTarget := &targetSite{SiteID: 3, HasHostCookie: true, Name: "天空", Domain: "hdsky.me", URL: "https://hdsky.me", DoSign: true, DoLog: true}
	ok2, mode2, detail2 := executeTargetSite(ctx, host, http.DefaultClient, hdTarget, "", Config{UserAgent: "UA"}, nil)
	if !ok2 || mode2 != "签到" || detail2 != "今日已签到" {
		t.Fatalf("expected HDSky via SiteFetch with empty local cookie to succeed, got ok=%v mode=%q detail=%q", ok2, mode2, detail2)
	}
}

func TestExecuteTargetSite_HostSiteFetchExpiredOrForbiddenFallsBackToLocalCookie(t *testing.T) {
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/attendance.php" {
			_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><p>这是您的第 10 次签到，已连续签到 5 天，本次签到获得 50 个蝌蚪。</p></body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer directSrv.Close()

	var mode atomic.Int32
	host := startMockUDSHost(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 0 {
			// Host cookie expired -> redirects to login.php
			_ = json.NewEncoder(w).Encode(pluginsdk.SiteFetchResponse{
				StatusCode: 200,
				FinalURL:   "https://www.qingwapt.com/login.php",
				Body:       `<html><body><form action="takelogin.php"><input type="password" name="password"></form></body></html>`,
			})
			return
		}
		// Host forbids site:fetch
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"missing permission site:fetch"}`))
	}))

	ctx := context.Background()
	target := &targetSite{SiteID: 8, HasHostCookie: true, Name: "青蛙", Domain: "qingwapt.com", URL: directSrv.URL, DoSign: true}

	ok, _, detail := executeTargetSite(ctx, host, directSrv.Client(), target, "c_secure_uid=1", Config{UserAgent: "UA"}, nil)
	if !ok || detail != "第10次，连签5天，+50蝌蚪" {
		t.Fatalf("expected expired host cookie to fallback to local cookie, got ok=%v detail=%q", ok, detail)
	}

	mode.Store(1)
	ok2, _, detail2 := executeTargetSite(ctx, host, directSrv.Client(), target, "c_secure_uid=1", Config{UserAgent: "UA"}, nil)
	if !ok2 || detail2 != "第10次，连签5天，+50蝌蚪" {
		t.Fatalf("expected 403 host bridge to fallback to local cookie, got ok=%v detail=%q", ok2, detail2)
	}
}
