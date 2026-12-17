package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
		_, _ = w.Write([]byte(`<html><body><a href="logout.php">退出</a><script>/* 未登录默认隐藏 */</script><p>签到成功，已连续签到 10 天</p></body></html>`))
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
	if ok, detail := signSite(ctx, cli, "example.pt", srv.URL, "c_secure_uid=1", "UA"); !ok || !strings.Contains(detail, "签到成功") {
		t.Fatalf("expected signSite to succeed, got ok=%v detail=%q", ok, detail)
	}
}
