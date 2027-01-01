package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

func newTestApp(t *testing.T) *core.BaseApp {
	t.Helper()
	dir := t.TempDir()
	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir: dir,
	})
	if err := app.Bootstrap(); err != nil {
		t.Fatalf("bootstrap test app: %v", err)
	}
	if err := ensureSchema(app); err != nil {
		t.Fatalf("ensureSchema: %v", err)
	}
	t.Cleanup(func() {
		_ = app.ResetBootstrapState()
	})
	return app
}

func TestSchemaLockdownAndSettings(t *testing.T) {
	app := newTestApp(t)

	posts, err := app.FindCollectionByNameOrId(postsCollectionName)
	if err != nil {
		t.Fatalf("posts collection missing: %v", err)
	}
	if posts.ListRule != nil || posts.ViewRule != nil || posts.CreateRule != nil || posts.UpdateRule != nil || posts.DeleteRule != nil {
		t.Fatalf("posts native API rules must all be nil (superuser-only)")
	}

	open := ""
	posts.ListRule = &open
	if err := app.Save(posts); err != nil {
		t.Fatalf("save relaxed posts: %v", err)
	}
	if err := ensureSchema(app); err != nil {
		t.Fatalf("ensureSchema second pass: %v", err)
	}
	posts, _ = app.FindCollectionByNameOrId(postsCollectionName)
	if posts.ListRule != nil {
		t.Fatalf("ensureSchema did not re-lock posts ListRule")
	}

	users, err := app.FindCollectionByNameOrId(usersCollectionName)
	if err != nil || users == nil {
		t.Fatalf("users auth collection must exist: %v", err)
	}
	if users.CreateRule != nil || users.ListRule != nil || users.ViewRule != nil || users.AuthRule != nil {
		t.Fatalf("users native API & auth rules must be locked down")
	}
	if users.PasswordAuth.Enabled || users.OAuth2.Enabled || users.OTP.Enabled {
		t.Fatalf("native PocketBase auth methods on users should be disabled")
	}

	if app.Settings().Logs.MaxDays != 0 || app.Settings().Logs.LogIP {
		t.Fatalf("expected low-RAM log settings (MaxDays=0, LogIP=false), got %+v", app.Settings().Logs)
	}
	if app.Settings().Backups.Cron == "" {
		t.Fatalf("expected in-process auto-backup cron to be configured")
	}
}

func TestSingleOwnerEnforcement(t *testing.T) {
	app := newTestApp(t)
	col, err := app.FindCollectionByNameOrId(usersCollectionName)
	if err != nil {
		t.Fatalf("find users: %v", err)
	}

	owner := core.NewRecord(col)
	owner.Set("email", "owner@example.test")
	owner.Set("password", "OwnerPass123!")
	owner.Set("is_owner", true)
	if err := app.Save(owner); err != nil {
		t.Fatalf("save owner: %v", err)
	}

	other := core.NewRecord(col)
	other.Set("email", "stranger@example.test")
	other.Set("password", "OtherPass123!")
	other.Set("is_owner", false)
	if err := app.Save(other); err != nil {
		t.Fatalf("save non-owner: %v", err)
	}

	if !isOwnerRecord(owner) {
		t.Fatalf("owner record must pass isOwnerRecord")
	}
	if isOwnerRecord(other) {
		t.Fatalf("non-owner user must NOT pass isOwnerRecord")
	}
}

func TestRendererSafetyAndChineseTOC(t *testing.T) {
	r := newRenderer()
	md := "# 香港小鸡邮局排查\n\n## Mox 配置\n\n## Mox 配置\n\n" +
		"<script>alert(1)</script>\n\n" +
		"[bad](javascript:alert(2))\n\n" +
		"[bad2](javascript:alert%283%29)\n\n" +
		"```bash\nsystemctl status mox\n```\n"

	out, toc, err := r.Render(md)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	htmlStr := string(out)
	if strings.Contains(htmlStr, "<script>") {
		t.Fatalf("raw script tag was not stripped: %s", htmlStr)
	}
	if strings.Contains(strings.ToLower(htmlStr), `href="javascript:`) {
		t.Fatalf("javascript: url was not stripped: %s", htmlStr)
	}
	if len(toc) != 3 {
		t.Fatalf("expected 3 TOC items, got %d: %+v", len(toc), toc)
	}
	if toc[0].ID != "香港小鸡邮局排查" {
		t.Fatalf("unexpected Chinese heading ID: %q", toc[0].ID)
	}
	if toc[1].ID == toc[2].ID {
		t.Fatalf("duplicate heading IDs not deduplicated: %q", toc[1].ID)
	}
}

func TestPostsPrivacySearchPaginationAndMerge(t *testing.T) {
	app := newTestApp(t)

	priv, err := savePost(app, nil, PostInput{
		Slug:    "mox-debug-private",
		Title:   "香港小鸡邮局排查记录",
		Summary: "Mox 与隧道排查",
		Content: "排查 `/etc/systemd/system/mox.service` 的 502 Bad Gateway 与 Cloudflared 隧道迁移。",
		Tags:    []string{"mox", "secret-tag"},
	})
	if err != nil {
		t.Fatalf("save private post: %v", err)
	}
	if priv.Visibility != "private" {
		t.Fatalf("expected default visibility=private, got %q", priv.Visibility)
	}

	if _, err := savePost(app, nil, PostInput{
		Slug:  "mox-debug-private",
		Title: "Duplicate",
	}); !errors.Is(err, errSlugConflict) {
		t.Fatalf("expected errSlugConflict, got %v", err)
	}

	zhPost, err := savePost(app, nil, PostInput{
		Slug:  "纯中文路径",
		Title: "纯中文标题",
	})
	if err != nil || !validateSlug(zhPost.Slug) {
		t.Fatalf("non-ASCII slug should fallback cleanly, got slug=%q err=%v", zhPost.Slug, err)
	}

	pub, err := savePost(app, nil, PostInput{
		Slug:       "fetchgate-arch",
		Title:      "Fetchgate 安全反代架构",
		Summary:    "纯泛反代与 SSRF 防护",
		Content:    "Go 单文件实现，包含常时间 Token 比对与 DNS 重绑定防护。",
		Tags:       []string{"go", "security"},
		Visibility: "public",
		Pinned:     true,
	})
	if err != nil {
		t.Fatalf("save public post: %v", err)
	}

	// Verify mergeUpsertInput preserves omitted fields & whitespace title
	newContent := "更新后的正文"
	merged := mergeUpsertInput(pub.Slug, pub, agentCreateReq{
		Title:   "   ",
		Content: &newContent,
	})
	if merged.Title != pub.Title || merged.Summary != pub.Summary || !merged.Pinned || len(merged.Tags) != 2 || merged.Visibility != "public" {
		t.Fatalf("mergeUpsertInput clobbered omitted fields: %+v", merged)
	}

	// Seed 12 extra public posts to test pagination & include_content<=10 cap
	for i := 0; i < 12; i++ {
		if _, err := savePost(app, nil, PostInput{
			Slug:       fmt.Sprintf("page-post-%02d", i),
			Title:      fmt.Sprintf("分页测试文章 %d", i),
			Content:    "正文内容",
			Visibility: "public",
		}); err != nil {
			t.Fatalf("seed page post %d: %v", i, err)
		}
	}

	// Pagination + SkipSnippet
	p1, err := listPostsPage(app, ListOptions{
		IncludePrivate: false,
		SkipSnippet:    true,
		Limit:          5,
		Offset:         0,
	})
	if err != nil || len(p1.Posts) != 5 || !p1.HasMore {
		t.Fatalf("page 1 expected 5 posts + HasMore=true, got len=%d hasMore=%v err=%v", len(p1.Posts), p1.HasMore, err)
	}
	if p1.Posts[0].Snippet != "" {
		t.Fatalf("expected empty snippet when SkipSnippet=true, got %q", p1.Posts[0].Snippet)
	}

	// include_content=true must cap limit at 10
	bulk, err := listPostsPage(app, ListOptions{
		IncludePrivate: true,
		IncludeContent: true,
		Limit:          100,
	})
	if err != nil || len(bulk.Posts) != 10 {
		t.Fatalf("include_content=true must cap at 10, got len=%d err=%v", len(bulk.Posts), err)
	}

	// Privacy isolation
	if _, _, err := getPostBySlug(app, "mox-debug-private", false); !errors.Is(err, errNotFound) {
		t.Fatalf("expected errNotFound for private post when unauth, got %v", err)
	}
	pubTags, err := listTags(app, false)
	if err != nil {
		t.Fatalf("listTags public: %v", err)
	}
	for _, tc := range pubTags {
		if tc.Name == "secret-tag" {
			t.Fatalf("private-only tag leaked to public tag list")
		}
	}

	// Search tests
	cases := []struct {
		query          string
		includePrivate bool
		wantCount      int
		wantSlug       string
	}{
		{"邮局", false, 0, ""},
		{"邮局", true, 1, "mox-debug-private"},
		{"排查", true, 1, "mox-debug-private"},
		{"mox 隧道", true, 1, "mox-debug-private"},
		{"/etc/systemd", true, 1, "mox-debug-private"},
		{"反代", false, 1, "fetchgate-arch"},
		{"SSRF 防护", false, 1, "fetchgate-arch"},
		{`["go"`, false, 0, ""},
	}
	for _, tc := range cases {
		got, err := listPosts(app, ListOptions{
			Query:          tc.query,
			IncludePrivate: tc.includePrivate,
		})
		if err != nil {
			t.Fatalf("search %q failed: %v", tc.query, err)
		}
		if len(got) != tc.wantCount {
			t.Fatalf("search %q (priv=%v): got %d results, want %d", tc.query, tc.includePrivate, len(got), tc.wantCount)
		}
		if tc.wantSlug != "" && got[0].Slug != tc.wantSlug {
			t.Fatalf("search %q: got slug %q, want %q", tc.query, got[0].Slug, tc.wantSlug)
		}
	}

	// Streaming Export ZIP
	var zbuf bytes.Buffer
	if err := exportPostsZip(app, &zbuf); err != nil {
		t.Fatalf("exportPostsZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zbuf.Bytes()), int64(zbuf.Len()))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	if len(zr.File) != 15 {
		t.Fatalf("expected 15 exported markdown files, got %d", len(zr.File))
	}
}

func TestSecurityHelpersAndPlaceholderRejection(t *testing.T) {
	// Placeholder secret rejection
	t.Setenv("NOTES_AGENT_TOKENS", "replace_with_random_64_hex_token_here_min_24_chars")
	if _, err := loadConfig(); err == nil {
		t.Fatalf("placeholder token must be rejected by loadConfig")
	}
	t.Setenv("NOTES_AGENT_TOKENS", "")

	tok := "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"
	cfg := &Config{
		AgentHashes: [][32]byte{sha256.Sum256([]byte(tok))},
		CSRFSecret:  []byte("0123456789abcdef0123456789abcdef"),
	}

	req := httptest.NewRequest(http.MethodGet, "/api/agent/posts", nil)
	if cfg.verifyAgentToken(req) {
		t.Fatalf("empty token should fail")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if !cfg.verifyAgentToken(req) {
		t.Fatalf("valid bearer token should pass")
	}
	req.Header.Set("Authorization", "Bearer wrong-token-0123456789abcdef")
	if cfg.verifyAgentToken(req) {
		t.Fatalf("wrong bearer token should fail")
	}

	cookieVal := "sample-jwt-token"
	csrf := cfg.csrfToken(cookieVal)
	form := url.Values{"_csrf": {csrf}}
	postReq := httptest.NewRequest(http.MethodPost, "http://example.local/new", strings.NewReader(form.Encode()))
	postReq.Host = "example.local"
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Origin", "http://example.local")
	_ = postReq.ParseForm()
	if !cfg.verifyCSRFForm(postReq, cookieVal) {
		t.Fatalf("valid form CSRF should pass")
	}
	postReq.Header.Set("Origin", "https://evil.example")
	if cfg.verifyCSRFForm(postReq, cookieVal) {
		t.Fatalf("cross-origin request must fail CSRF")
	}

	if got := safeRedirectTarget(`/\evil.com`, "demo"); got != "/p/demo" {
		t.Fatalf("backslash open redirect not blocked: %q", got)
	}
	if got := safeRedirectTarget(`//evil.com`, "demo"); got != "/p/demo" {
		t.Fatalf("protocol-relative open redirect not blocked: %q", got)
	}
	if got := safeRedirectTarget(`/p/valid-slug`, "demo"); got != "/p/valid-slug" {
		t.Fatalf("valid post redirect rejected: %q", got)
	}
	if got := safeRedirectTarget(`/`, "demo"); got != "/" {
		t.Fatalf("root redirect rejected: %q", got)
	}
	if got := safeRedirectTarget(`/admin`, "demo"); got != "/admin" {
		t.Fatalf("/admin redirect rejected: %q", got)
	}
	if got := safeRedirectTarget(`/admin?tab=posts&filter=private&q=mox&page=2&evil=1`, "demo"); got != "/admin?filter=private&page=2&q=mox&tab=posts" {
		t.Fatalf("/admin safe query reconstruction failed: %q", got)
	}
	if got := safeRedirectTarget(`/admin?evil=1`, "demo"); got != "/admin" {
		t.Fatalf("/admin unknown param should be stripped to /admin, got: %q", got)
	}
	if got := safeLoginNext(`/admin?tab=backups`); got != "/admin?tab=backups" {
		t.Fatalf("safeLoginNext admin rejected: %q", got)
	}
	if got := safeLoginNext(`//evil.com`); got != "/" {
		t.Fatalf("safeLoginNext open redirect not blocked: %q", got)
	}

	// Highlight snippet XSS safety & Chinese/ASCII matching
	hl := string(highlightSnippetHTML(`排查 <script>alert(1)</script> 的 Mox 邮局配置`, `mox 邮局`))
	if strings.Contains(hl, "<script>") {
		t.Fatalf("highlightSnippetHTML did not escape raw HTML: %s", hl)
	}
	if !strings.Contains(hl, "<mark>Mox</mark>") || !strings.Contains(hl, "<mark>邮局</mark>") {
		t.Fatalf("highlightSnippetHTML missed expected <mark> matches: %s", hl)
	}

	lim := newLoginLimiter(2, time.Minute)
	if !lim.allow("1.2.3.4") || !lim.allow("1.2.3.4") || lim.allow("1.2.3.4") {
		t.Fatalf("login limiter did not enforce maxHits=2")
	}

	srv := &Server{cfg: &Config{MaxBodyBytes: 1 << 20}}
	e := &core.RequestEvent{}
	e.Request = httptest.NewRequest(http.MethodPost, "/api/agent/posts", strings.NewReader(`{"title":"a"}{"title":"b"}`))
	e.Response = httptest.NewRecorder()
	var dst agentCreateReq
	if err := srv.decodeAgentJSON(e, &dst); err == nil {
		t.Fatalf("expected error on trailing JSON tokens")
	}
}

func TestAdminFeaturesAndSafety(t *testing.T) {
	app := newTestApp(t)

	// 1. site_config collection must be locked down
	sc, err := app.FindCollectionByNameOrId(siteConfigCollectionName)
	if err != nil || sc == nil {
		t.Fatalf("site_config collection missing: %v", err)
	}
	if sc.ListRule != nil || sc.ViewRule != nil || sc.CreateRule != nil || sc.UpdateRule != nil || sc.DeleteRule != nil {
		t.Fatalf("site_config native API rules must all be nil")
	}

	// 2. Site meta persistence (including clearing subtitle)
	cfg := &Config{SiteTitle: "EnvTitle", SiteSubtitle: "EnvSub"}
	srv, err := newServer(cfg, templatesFS, staticFS)
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	if err := srv.loadSiteMeta(app); err != nil {
		t.Fatalf("loadSiteMeta initial: %v", err)
	}
	if title, sub := srv.siteMeta(); title != "EnvTitle" || sub != "EnvSub" {
		t.Fatalf("expected env defaults, got (%q, %q)", title, sub)
	}
	if err := srv.saveSiteMeta(app, "", "sub"); err == nil {
		t.Fatalf("empty title must fail")
	}
	if err := srv.saveSiteMeta(app, "MyBlog", ""); err != nil {
		t.Fatalf("saveSiteMeta: %v", err)
	}
	if title, sub := srv.siteMeta(); title != "MyBlog" || sub != "" {
		t.Fatalf("expected updated meta, got (%q, %q)", title, sub)
	}
	// Reload into a fresh server to confirm DB persistence overrides env subtitle with empty string
	srv2, err := newServer(cfg, templatesFS, staticFS)
	if err != nil {
		t.Fatalf("newServer2: %v", err)
	}
	if err := srv2.loadSiteMeta(app); err != nil {
		t.Fatalf("loadSiteMeta reload: %v", err)
	}
	if title, sub := srv2.siteMeta(); title != "MyBlog" || sub != "" {
		t.Fatalf("reloaded meta mismatch: (%q, %q)", title, sub)
	}

	// 3. Stats, PinnedOnly filter, and batch actions
	for _, s := range []string{"a-one", "b-two", "c-three"} {
		if _, err := savePost(app, nil, PostInput{Slug: s, Title: "Title " + s, Visibility: "private"}); err != nil {
			t.Fatalf("save %s: %v", s, err)
		}
	}
	st, err := getPostStats(app)
	if err != nil || st.Total != 3 || st.Private != 3 || st.Public != 0 || st.Pinned != 0 {
		t.Fatalf("unexpected initial stats: %+v err=%v", st, err)
	}

	if n, err := batchUpdatePosts(app, []string{"a-one", "b-two"}, "public"); err != nil || n != 2 {
		t.Fatalf("batch public: n=%d err=%v", n, err)
	}
	if n, err := batchUpdatePosts(app, []string{"a-one"}, "pin"); err != nil || n != 1 {
		t.Fatalf("batch pin: n=%d err=%v", n, err)
	}
	st, _ = getPostStats(app)
	if st.Total != 3 || st.Public != 2 || st.Private != 1 || st.Pinned != 1 {
		t.Fatalf("unexpected stats after batch: %+v", st)
	}
	pinnedList, err := listPosts(app, ListOptions{IncludePrivate: true, PinnedOnly: true})
	if err != nil || len(pinnedList) != 1 || pinnedList[0].Slug != "a-one" {
		t.Fatalf("PinnedOnly filter mismatch: %+v err=%v", pinnedList, err)
	}
	if _, err := batchUpdatePosts(app, []string{"a-one"}, "drop-table"); err == nil {
		t.Fatalf("invalid batch action must fail")
	}
	if n, err := batchUpdatePosts(app, []string{"c-three"}, "delete"); err != nil || n != 1 {
		t.Fatalf("batch delete: n=%d err=%v", n, err)
	}
	st, _ = getPostStats(app)
	if st.Total != 2 {
		t.Fatalf("expected 2 posts after batch delete, got %d", st.Total)
	}

	// 4. Backup path safety (traversal & symlink rejection)
	bdir := backupsDir(app)
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		t.Fatalf("mkdir backups: %v", err)
	}
	good := filepath.Join(bdir, "notes_manual_20261231_000000.zip")
	if err := os.WriteFile(good, []byte("PK\x05\x06"+strings.Repeat("\x00", 18)), 0o600); err != nil {
		t.Fatalf("write good backup: %v", err)
	}
	outside := filepath.Join(app.DataDir(), "secret.zip")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(bdir, "evil_link.zip"))

	if _, _, err := safeBackupPath(app, "../secret.zip"); err == nil {
		t.Fatalf("path traversal must be rejected")
	}
	if _, _, err := safeBackupPath(app, "evil_link.zip"); err == nil {
		t.Fatalf("symlink backup must be rejected")
	}
	if p, _, err := safeBackupPath(app, "notes_manual_20261231_000000.zip"); err != nil || p != good {
		t.Fatalf("valid backup rejected: p=%q err=%v", p, err)
	}
	items, err := listBackups(app)
	if err != nil || len(items) != 1 || items[0].Name != "notes_manual_20261231_000000.zip" {
		t.Fatalf("listBackups should return only regular valid zip, got %+v err=%v", items, err)
	}
}

func TestImageUploadValidationAndRelay(t *testing.T) {
	// 1. Magic-byte detection must allow PNG/AVIF and reject HTML/SVG/text
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if mime, ok := detectAllowedImageMIME(pngBytes); !ok || mime != "image/png" {
		t.Fatalf("expected valid image/png, got (%q, %v)", mime, ok)
	}
	avifHead := append([]byte{0, 0, 0, 0x1c, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f'}, make([]byte, 16)...)
	if mime, ok := detectAllowedImageMIME(avifHead); !ok || mime != "image/avif" {
		t.Fatalf("expected valid image/avif, got (%q, %v)", mime, ok)
	}
	if _, ok := detectAllowedImageMIME([]byte(`<svg onload="alert(1)"></svg>`)); ok {
		t.Fatalf("SVG must be rejected")
	}
	if _, ok := detectAllowedImageMIME([]byte("hello plain text")); ok {
		t.Fatalf("plain text must be rejected")
	}

	if got := sanitizeUploadFilename(`../../evil"name.png`, "image/webp"); got != "evilname.webp" {
		t.Fatalf("unexpected sanitized filename: %q", got)
	}

	// 2. Mock upstream NodeImage server
	const testKey = "0123456789abcdef0123456789abcdef"
	var gotKey string
	var gotBytes []byte
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-API-Key")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("image")
		if err != nil {
			http.Error(w, "missing image", http.StatusBadRequest)
			return
		}
		defer f.Close()
		gotBytes, _ = io.ReadAll(f)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"success":true,"image_id":"abc123","links":{"direct":"https://cdn.nodeimage.com/i/abc123.png"}}`)
	}))
	defer mock.Close()

	srv := &Server{
		cfg:             &Config{NodeImageAPIKey: testKey},
		imageUploadURL:  mock.URL,
		imageHTTPClient: mock.Client(),
	}
	ev := &core.RequestEvent{}
	ev.Request = httptest.NewRequest(http.MethodPost, "/upload-image", nil)
	direct, id, err := srv.forwardToNodeImage(ev, bytes.NewReader(pngBytes), "shot.png", "image/png")
	if err != nil {
		t.Fatalf("forwardToNodeImage failed: %v", err)
	}
	if gotKey != testKey {
		t.Fatalf("upstream did not receive expected X-API-Key")
	}
	if !bytes.Equal(gotBytes, pngBytes) {
		t.Fatalf("upstream received corrupted bytes (got %d, want %d)", len(gotBytes), len(pngBytes))
	}
	if direct != "https://cdn.nodeimage.com/i/abc123.png" || id != "abc123" {
		t.Fatalf("unexpected relay output: direct=%q id=%q", direct, id)
	}
}

func TestFormatLocalDateTimezone(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	if got := formatLocalDate("2026-12-31 17:15:22.123Z", "", shanghai); got != "2027-01-01" {
		t.Fatalf("UTC->CST rollover failed: got %q, want 2027-01-01", got)
	}
	if got := formatLocalDate("", "2026-12-31T16:00:00Z", shanghai); got != "2027-01-01" {
		t.Fatalf("RFC3339 fallback failed: got %q, want 2027-01-01", got)
	}
	if got := formatLocalDate("2026-12-31 15:59:59.999Z", "", shanghai); got != "2026-12-31" {
		t.Fatalf("same-day conversion failed: got %q, want 2026-12-31", got)
	}

	p4 := Post{Tags: []string{"a", "b", "c", "d"}}
	if len(p4.PreviewTags(3)) != 4 || len(p4.ExtraTags(3)) != 0 {
		t.Fatalf("expected 4 tags not to collapse into +1")
	}
	p7 := Post{Tags: []string{"a", "b", "c", "d", "e", "f", "g"}}
	if len(p7.PreviewTags(3)) != 3 || len(p7.ExtraTags(3)) != 4 {
		t.Fatalf("expected 7 tags to split 3+4, got %d+%d", len(p7.PreviewTags(3)), len(p7.ExtraTags(3)))
	}
}

func TestImageFigureCaptionsAndFiltering(t *testing.T) {
	r := newRenderer()
	md := strings.Join([]string{
		`![主板 BIOS 编程器夹具接线图](https://cdn.example.com/a.webp)`,
		``,
		`![image.png](https://cdn.example.com/b.png)`,
		``,
		`![Screenshot_20270101_190000](https://cdn.example.com/c.png)`,
		``,
		`行内小图 ![小图标说明](https://cdn.example.com/d.png) 不应被包裹。`,
		``,
		`![A < B & C > D 实测对比](https://cdn.example.com/e.png)`,
	}, "\n")

	outHTML, _, err := r.Render(md)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	s := string(outHTML)

	if !strings.Contains(s, `<figure class="md-figure"><img src="https://cdn.example.com/a.webp" alt="主板 BIOS 编程器夹具接线图"><figcaption>主板 BIOS 编程器夹具接线图</figcaption></figure>`) {
		t.Fatalf("expected meaningful standalone image caption, got:\n%s", s)
	}
	if strings.Contains(s, `<figcaption>image.png</figcaption>`) {
		t.Fatalf("bare filename image.png must not become figcaption:\n%s", s)
	}
	if strings.Contains(s, `<figcaption>Screenshot_20270101_190000</figcaption>`) {
		t.Fatalf("auto screenshot filename must not become figcaption:\n%s", s)
	}
	if strings.Contains(s, `<figcaption>小图标说明</figcaption>`) {
		t.Fatalf("inline image must not be wrapped as figure:\n%s", s)
	}
	if !strings.Contains(s, `<figcaption>A &lt; B &amp; C &gt; D 实测对比</figcaption>`) {
		t.Fatalf("expected escaped caption text, got:\n%s", s)
	}
}

func TestExtendedSiteSettingsAndInlineLinks(t *testing.T) {
	app := newTestApp(t)

	cfg := &Config{SiteTitle: "Init", SiteSubtitle: "Sub"}
	srv, err := newServer(cfg, templatesFS, staticFS)
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	if err := srv.loadSiteMeta(app); err != nil {
		t.Fatalf("loadSiteMeta: %v", err)
	}

	// Reject unsafe favicon schemes and out-of-range page size
	if err := srv.saveSiteSettings(app, SiteSettings{Title: "Blog", FaviconURL: "javascript:alert(1)", PageSize: 20}); err == nil {
		t.Fatalf("expected javascript: favicon to be rejected")
	}
	if err := srv.saveSiteSettings(app, SiteSettings{Title: "Blog", FaviconURL: "http://insecure.example/a.ico", PageSize: 20}); err == nil {
		t.Fatalf("expected http:// favicon to be rejected")
	}
	if err := srv.saveSiteSettings(app, SiteSettings{Title: "Blog", PageSize: 3}); err == nil {
		t.Fatalf("expected page size < 5 to be rejected")
	}
	if err := srv.saveSiteSettings(app, SiteSettings{Title: "Blog", PageSize: 99}); err == nil {
		t.Fatalf("expected page size > 50 to be rejected")
	}

	// Valid settings roundtrip across restart
	want := SiteSettings{
		Title:      "MyTech",
		Subtitle:   "Notes",
		HomeIntro:  "折腾硬件与逆向。\n查看 [GitHub](https://github.com/example)",
		FooterText: "© 2027 MyTech · [联系](mailto:i@example.com)",
		FaviconURL: "https://cdn.example.com/fav.png",
		PageSize:   15,
	}
	if err := srv.saveSiteSettings(app, want); err != nil {
		t.Fatalf("saveSiteSettings failed: %v", err)
	}
	srv2, _ := newServer(cfg, templatesFS, staticFS)
	if err := srv2.loadSiteMeta(app); err != nil {
		t.Fatalf("reload loadSiteMeta: %v", err)
	}
	got := srv2.siteSettings()
	if got != want {
		t.Fatalf("reloaded settings mismatch: got %+v, want %+v", got, want)
	}

	// Inline links renderer: safe links allowed, javascript: and raw HTML neutralized
	out := string(renderSimpleInlineLinks("Hi <b>x</b> [GH](https://github.com/a) [Bad](javascript:alert(1)) [Mail](mailto:a@b.c)\nLine2", true))
	if strings.Contains(out, "<b>x</b>") || strings.Contains(out, "javascript:alert") && strings.Contains(out, `href="javascript:`) {
		t.Fatalf("unsafe HTML/JS leaked in inline link render: %s", out)
	}
	if !strings.Contains(out, `<a href="https://github.com/a" target="_blank" rel="noopener noreferrer">GH</a>`) {
		t.Fatalf("expected external https link: %s", out)
	}
	if !strings.Contains(out, `<a href="mailto:a@b.c">Mail</a>`) {
		t.Fatalf("expected mailto link: %s", out)
	}
	if !strings.Contains(out, "<br>Line2") {
		t.Fatalf("expected newline converted to <br>: %s", out)
	}
}

func TestNodeImageListAndDeleteClient(t *testing.T) {
	const testKey = "ni_test_key_0123456789abcdef0123456789"
	var deletedPath string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"images":[
				{"image_id":"good1234","size":2048,"upload_time":"2027-01-01T10:00:00Z","links":{"direct":"https://cdn.nodeimage.com/i/good1234.webp"}},
				{"image_id":"../evil","size":100,"upload_time":"2027-01-01T10:00:00Z","links":{"direct":"https://cdn.nodeimage.com/i/evil.webp"}},
				{"image_id":"badurl99","size":100,"upload_time":"2027-01-01T10:00:00Z","links":{"direct":"javascript:alert(1)"}}
			]}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/delete/"):
			deletedPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	srv := &Server{
		cfg:             &Config{NodeImageAPIKey: testKey},
		imageAPIBase:    mock.URL,
		imageHTTPClient: mock.Client(),
	}
	imgs, err := srv.listNodeImages(httptest.NewRequest(http.MethodGet, "/", nil).Context())
	if err != nil {
		t.Fatalf("listNodeImages failed: %v", err)
	}
	if len(imgs) != 1 || imgs[0].ImageID != "good1234" || imgs[0].Markdown != "![](https://cdn.nodeimage.com/i/good1234.webp)" {
		t.Fatalf("unexpected filtered image list: %+v", imgs)
	}
	if err := srv.deleteNodeImage(httptest.NewRequest(http.MethodDelete, "/", nil).Context(), "../evil"); err == nil {
		t.Fatalf("expected invalid image ID to be rejected")
	}
	if err := srv.deleteNodeImage(httptest.NewRequest(http.MethodDelete, "/", nil).Context(), "good1234"); err != nil {
		t.Fatalf("deleteNodeImage failed: %v", err)
	}
	if deletedPath != "/api/v1/delete/good1234" {
		t.Fatalf("unexpected delete path: %q", deletedPath)
	}
}

func TestAstraAuditRegressions(t *testing.T) {
	// 1. PocketBase @auto_pb_backup_ files must be recognized by backupNameRegex
	if !backupNameRegex.MatchString("@auto_pb_backup_20270101030000.zip") {
		t.Fatalf("backupNameRegex must accept PocketBase @auto_pb_backup_ prefix")
	}
	if manualBackupNameRegex.MatchString("@auto_pb_backup_20270101030000.zip") {
		t.Fatalf("manualBackupNameRegex should keep rejecting @ prefix")
	}

	// 2. GFM table alignment must emit CSP-safe class instead of inline style
	r := newRenderer()
	tblMD := "| 左 | 中 | 右 |\n|:---|:---:|---:|\n| a | b | c |"
	tblHTML, _, err := r.Render(tblMD)
	if err != nil {
		t.Fatalf("render table: %v", err)
	}
	ts := string(tblHTML)
	if strings.Contains(ts, `style="text-align:`) {
		t.Fatalf("inline table alignment style violates strict CSP: %s", ts)
	}
	if !strings.Contains(ts, `class="ta-center"`) || !strings.Contains(ts, `class="ta-right"`) {
		t.Fatalf("expected CSP-safe alignment classes, got: %s", ts)
	}

	// 3. Caption filter should not suppress real words like photography / abcdef
	if !isMeaningfulCaption("photography") || !isMeaningfulCaption("abcdef") {
		t.Fatalf("caption filter falsely suppressed legitimate captions")
	}
	if isMeaningfulCaption("IMG_20270101.jpg") || isMeaningfulCaption("photo_01") || isMeaningfulCaption("98981948b40d482b") {
		t.Fatalf("caption filter failed to reject auto-generated filename/hash")
	}

	// 4. Inline link validator must reject backslash and control chars
	if safe, _ := isSafeInlineLinkURL(`/\evil.com`); safe != "" {
		t.Fatalf("backslash path should be rejected, got %q", safe)
	}
	if safe, _ := isSafeInlineLinkURL("/ok\x00path"); safe != "" {
		t.Fatalf("control char path should be rejected, got %q", safe)
	}

	// 5. Anonymous homepage must render HomeIntroHTML (ActiveVis must be empty for guests)
	app := newTestApp(t)
	cfg := &Config{SiteTitle: "Notes", SiteSubtitle: "Sub"}
	srv, err := newServer(cfg, templatesFS, staticFS)
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	if err := srv.saveSiteSettings(app, SiteSettings{
		Title:     "Notes",
		HomeIntro: "欢迎来到我的技术博客。",
		PageSize:  20,
	}); err != nil {
		t.Fatalf("saveSiteSettings: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ev := &core.RequestEvent{}
	ev.App = app
	ev.Request = req
	ev.Response = rec
	if err := srv.handleIndex(ev); err != nil {
		t.Fatalf("handleIndex: %v", err)
	}
	if !strings.Contains(rec.Body.String(), "欢迎来到我的技术博客。") {
		t.Fatalf("anonymous homepage did not render HomeIntroHTML:\n%s", rec.Body.String())
	}
}

func TestMultiModelAuditRegressions(t *testing.T) {
	// 1. Reserved heading IDs must prevent collisions with interactive page IDs
	r := newRenderer()
	_, toc, err := r.Render("## Theme Toggle\n\n## Mobile Toc Btn\n\n## Preview Pane\n")
	if err != nil {
		t.Fatalf("render reserved headings: %v", err)
	}
	if len(toc) != 3 {
		t.Fatalf("expected 3 TOC items, got %d", len(toc))
	}
	for _, item := range toc {
		if item.ID == "theme-toggle" || item.ID == "mobile-toc-btn" || item.ID == "preview-pane" {
			t.Fatalf("heading collided with reserved DOM ID: %q", item.ID)
		}
	}

	// 2. renderSimpleInlineLinks must NOT convert Markdown image syntax ![alt](url) into !<a>
	imgText := string(renderSimpleInlineLinks("看图 ![logo](https://example.com/a.png) 和 [文档](https://example.com/doc)", false))
	if strings.Contains(imgText, `href="https://example.com/a.png"`) {
		t.Fatalf("image syntax should not be turned into anchor: %s", imgText)
	}
	if !strings.Contains(imgText, `href="https://example.com/doc"`) {
		t.Fatalf("regular inline link should still render: %s", imgText)
	}

	// 3. Login 429 rate-limit branch must preserve LoginNext
	app := newTestApp(t)
	const testAgentToken = "agent-secret-token-for-test-123456"
	cfg := &Config{
		SiteTitle:    "Notes",
		SiteSubtitle: "Sub",
		AgentHashes:  [][32]byte{sha256.Sum256([]byte(testAgentToken))},
		MaxBodyBytes: 1 << 20,
	}
	srv, err := newServer(cfg, templatesFS, staticFS)
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	srv.loginLim = newLoginLimiter(0, time.Minute) // immediately rate-limited
	form := url.Values{}
	form.Set("email", "i@example.com")
	form.Set("password", "wrongpass")
	form.Set("next", "/edit/my-post")
	req := httptest.NewRequest(http.MethodPost, "http://example.test/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.test")
	req.Host = "example.test"
	rec := httptest.NewRecorder()
	ev := &core.RequestEvent{}
	ev.App = app
	ev.Request = req
	ev.Response = rec
	if err := srv.handleLoginSubmit(ev); err != nil {
		t.Fatalf("handleLoginSubmit: %v", err)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `value="/edit/my-post"`) {
		t.Fatalf("429 login page lost LoginNext hidden input:\n%s", rec.Body.String())
	}

	// 4. Transactional Agent POST upsert must preserve unspecified fields on update
	createBody := `{"slug":"tx-post","title":"Initial","content":"Hello","visibility":"public","tags":["go"],"upsert":true}`
	req1 := httptest.NewRequest(http.MethodPost, "http://example.test/api/agent/posts", strings.NewReader(createBody))
	req1.Header.Set("Authorization", "Bearer "+testAgentToken)
	rec1 := httptest.NewRecorder()
	ev1 := &core.RequestEvent{}
	ev1.App = app
	ev1.Request = req1
	ev1.Response = rec1
	if err := srv.handleAgentCreate(ev1); err != nil || rec1.Code != http.StatusCreated {
		t.Fatalf("first POST upsert failed: code=%d err=%v body=%s", rec1.Code, err, rec1.Body.String())
	}

	updateBody := `{"slug":"tx-post","title":"Updated","upsert":true}`
	req2 := httptest.NewRequest(http.MethodPost, "http://example.test/api/agent/posts", strings.NewReader(updateBody))
	req2.Header.Set("Authorization", "Bearer "+testAgentToken)
	rec2 := httptest.NewRecorder()
	ev2 := &core.RequestEvent{}
	ev2.App = app
	ev2.Request = req2
	ev2.Response = rec2
	if err := srv.handleAgentCreate(ev2); err != nil || rec2.Code != http.StatusOK {
		t.Fatalf("second POST upsert failed: code=%d err=%v body=%s", rec2.Code, err, rec2.Body.String())
	}
	p, _, err := getPostBySlug(app, "tx-post", true)
	if err != nil {
		t.Fatalf("reload tx-post: %v", err)
	}
	if p.Title != "Updated" || p.Content != "Hello" || p.Visibility != "public" {
		t.Fatalf("POST upsert clobbered existing fields: %+v", p)
	}

	// 5. forwardToNodeImage must not leak pipe writer goroutine when upstream returns 413 without reading body
	early413 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"success":false,"error":"too large"}`))
	}))
	defer early413.Close()
	srv.cfg.NodeImageAPIKey = "test-key"
	srv.imageAPIBase = early413.URL
	srv.imageHTTPClient = early413.Client()
	evUp := &core.RequestEvent{}
	evUp.Request = httptest.NewRequest(http.MethodPost, "/upload-image", nil)
	bigPayload := bytes.NewReader(bytes.Repeat([]byte("A"), 256<<10))
	if _, _, err := srv.forwardToNodeImage(evUp, bigPayload, "a.png", "image/png"); err == nil {
		t.Fatalf("expected error on upstream 413")
	}
}
