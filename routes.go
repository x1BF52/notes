package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
)

type Server struct {
	cfg             *Config
	metaMu          sync.RWMutex
	metaSaveMu      sync.Mutex
	siteCfg         SiteSettings
	assetVer        string
	renderer        *Renderer
	templates       map[string]*template.Template
	staticFS        fs.FS
	loginLim        *loginLimiter
	searchSem       chan struct{}
	exportSem       chan struct{}
	backupSem       chan struct{}
	uploadSem       chan struct{}
	imageAPIBase    string
	imageUploadURL  string
	imageHTTPClient *http.Client
}

func computeAssetVersion(staticFS fs.FS) string {
	h := sha256.New()
	for _, name := range []string{"style.css", "app.js", "theme.js"} {
		if b, err := fs.ReadFile(staticFS, name); err == nil {
			h.Write([]byte(name))
			h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:10]
}

func newServer(cfg *Config, tmplFS, staticFS fs.FS) (*Server, error) {
	pages := []string{"index.html", "article.html", "edit.html", "login.html", "admin.html"}
	funcs := template.FuncMap{
		"highlight": highlightSnippetHTML,
	}
	tmpls := make(map[string]*template.Template, len(pages))
	for _, page := range pages {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(tmplFS, "templates/layout.html", "templates/"+page)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", page, err)
		}
		tmpls[page] = t
	}
	subStatic, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("static sub fs: %w", err)
	}
	return &Server{
		cfg: cfg,
		siteCfg: SiteSettings{
			Title:    cfg.SiteTitle,
			Subtitle: cfg.SiteSubtitle,
			PageSize: defaultHomePageSize,
		},
		assetVer:  computeAssetVersion(subStatic),
		renderer:  newRenderer(),
		templates: tmpls,
		staticFS:  subStatic,
		loginLim:  newLoginLimiter(10, 5*time.Minute),
		searchSem: make(chan struct{}, 2),
		exportSem: make(chan struct{}, 1),
		backupSem: make(chan struct{}, 1),
		uploadSem: make(chan struct{}, 1),
	}, nil
}

func (s *Server) registerRoutes(se *core.ServeEvent) {
	r := se.Router
	skipLog := apis.SkipSuccessActivityLog()

	// Application-level lockdown: block PocketBase built-in Admin UI (/_/*) and native /api/*
	// endpoints except our explicit /api/agent/* API so security does not rely solely on external WAF.
	r.BindFunc(func(e *core.RequestEvent) error {
		p := e.Request.URL.Path
		if p == "/_" || strings.HasPrefix(p, "/_/") ||
			p == "/api" || (strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/api/agent/")) {
			return s.textResp(e, http.StatusNotFound, "404 page not found", true)
		}
		return e.Next()
	})

	// Embedded static assets (CSS + tiny vanilla JS)
	r.GET("/static/{path...}", apis.Static(s.staticFS, false)).Bind(skipLog)
	r.GET("/robots.txt", s.handleRobots).Bind(skipLog)

	// SSR blog + owner view (skip success activity log to keep auxiliary.db small & private queries unlogged)
	r.GET("/{$}", s.handleIndex).Bind(skipLog)
	r.GET("/p/{slug}", s.handleArticle).Bind(skipLog)

	// Owner auth
	r.GET("/login", s.handleLoginPage).Bind(skipLog)
	r.POST("/login", s.handleLoginSubmit)
	r.POST("/logout", s.handleLogout)

	// Owner write / manage actions
	r.GET("/admin", s.handleAdminPage).Bind(skipLog)
	r.POST("/admin/posts/batch", s.handleAdminBatch)
	r.POST("/admin/settings", s.handleAdminSettings)
	r.POST("/admin/password", s.handleAdminPassword)
	r.POST("/admin/images/delete/{id}", s.handleAdminImageDelete)
	r.POST("/admin/backups/create", s.handleAdminBackupCreate)
	r.GET("/admin/backups/download/{name}", s.handleAdminBackupDownload)
	r.POST("/admin/backups/delete/{name}", s.handleAdminBackupDelete)
	r.GET("/new", s.handleNewPage).Bind(skipLog)
	r.POST("/new", s.handleNewSubmit)
	r.GET("/edit/{slug}", s.handleEditPage).Bind(skipLog)
	r.POST("/edit/{slug}", s.handleEditSubmit)
	r.POST("/toggle/{slug}", s.handleToggleVisibility)
	r.POST("/pin/{slug}", s.handleTogglePin)
	r.POST("/delete/{slug}", s.handleDeletePost)
	r.POST("/preview", s.handlePreview).Bind(skipLog)
	r.POST("/upload-image", s.handleUploadImage).Bind(skipLog)
	r.GET("/export.zip", s.handleExportZip)

	// AI / CLI REST API
	r.GET("/api/agent/posts", s.handleAgentList).Bind(skipLog)
	r.POST("/api/agent/posts", s.handleAgentCreate)
	r.GET("/api/agent/posts/{slug}", s.handleAgentGet).Bind(skipLog)
	r.PUT("/api/agent/posts/{slug}", s.handleAgentUpsert)
	r.PATCH("/api/agent/posts/{slug}", s.handleAgentPatch)
	r.DELETE("/api/agent/posts/{slug}", s.handleAgentDelete)
}

type baseView struct {
	SiteTitle      string
	SiteSubtitle   string
	HomeIntroHTML  template.HTML
	FooterHTML     template.HTML
	FaviconURL     string
	PageTitle      string
	AssetVer       string
	ContainerClass string
	ActiveNav      string
	HasMobileTOC   bool
	IsOwner        bool
	OwnerEmail     string
	CSRFToken      string
	Error          string
	Notice         string
	Query          string
	LoginNext      string
}

func (s *Server) textResp(e *core.RequestEvent, status int, msg string, private bool) error {
	setSecurityHeaders(e.Response, private)
	return e.String(status, msg)
}

func (s *Server) renderPage(e *core.RequestEvent, status int, page string, data any, private bool) error {
	t, ok := s.templates[page]
	if !ok {
		return s.textResp(e, http.StatusInternalServerError, "template not found", true)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		return s.textResp(e, http.StatusInternalServerError, "render error", true)
	}
	setSecurityHeaders(e.Response, private)
	e.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
	e.Response.WriteHeader(status)
	_, err := e.Response.Write(buf.Bytes())
	return err
}

func (s *Server) baseData(e *core.RequestEvent, pageTitle string) (baseView, *core.Record, string) {
	owner, cookieVal := s.cfg.currentOwner(e)
	st := s.siteSettings()
	v := baseView{
		SiteTitle:     st.Title,
		SiteSubtitle:  st.Subtitle,
		HomeIntroHTML: renderSimpleInlineLinks(st.HomeIntro, true),
		FooterHTML:    renderSimpleInlineLinks(st.FooterText, false),
		FaviconURL:    st.FaviconURL,
		PageTitle:     pageTitle,
		AssetVer:      s.assetVer,
		IsOwner:       owner != nil,
	}
	if owner != nil {
		v.OwnerEmail = owner.GetString("email")
		v.CSRFToken = s.cfg.csrfToken(cookieVal)
	}
	return v, owner, cookieVal
}

func (s *Server) acquireSearchSlot(r *http.Request) (func(), bool) {
	select {
	case s.searchSem <- struct{}{}:
		return func() { <-s.searchSem }, true
	case <-r.Context().Done():
		return nil, false
	case <-time.After(2 * time.Second):
		return nil, false
	}
}

func parseLimitedForm(e *core.RequestEvent, maxBytes int64) (int, error) {
	e.Request.Body = http.MaxBytesReader(e.Response, e.Request.Body, maxBytes)
	if err := e.Request.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return http.StatusRequestEntityTooLarge, errors.New("request body too large")
		}
		return http.StatusBadRequest, errors.New("invalid form submission")
	}
	return http.StatusOK, nil
}

func safeAdminURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "/admin" {
		return "/admin", true
	}
	if !strings.HasPrefix(raw, "/admin?") || strings.ContainsAny(raw, "\\#\r\n") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path != "/admin" {
		return "", false
	}
	in := u.Query()
	out := url.Values{}
	if tab := strings.TrimSpace(in.Get("tab")); tab == "posts" || tab == "settings" || tab == "images" || tab == "backups" {
		out.Set("tab", tab)
	}
	if f := strings.TrimSpace(in.Get("filter")); f == "public" || f == "private" || f == "pinned" {
		out.Set("filter", f)
	}
	if q := truncateRunes(strings.TrimSpace(in.Get("q")), maxQueryRunes); q != "" {
		out.Set("q", q)
	}
	if pStr := strings.TrimSpace(in.Get("page")); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p >= 2 {
			maxPage := maxListOffset/30 + 1
			if p > maxPage {
				p = maxPage
			}
			out.Set("page", strconv.Itoa(p))
		}
	}
	if len(out) == 0 {
		return "/admin", true
	}
	return "/admin?" + out.Encode(), true
}

func appendQueryParam(target, key, val string) string {
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	q := u.Query()
	q.Set(key, val)
	u.RawQuery = q.Encode()
	return u.String()
}

func safeLoginNext(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "/" || raw == "/new" {
		return raw
	}
	if adm, ok := safeAdminURL(raw); ok {
		return adm
	}
	if strings.HasPrefix(raw, "/p/") && !strings.ContainsAny(raw, "\\?#\r\n") {
		cand := strings.TrimPrefix(raw, "/p/")
		if validateSlug(cand) {
			return "/p/" + cand
		}
	}
	if strings.HasPrefix(raw, "/edit/") && !strings.ContainsAny(raw, "\\?#\r\n") {
		cand := strings.TrimPrefix(raw, "/edit/")
		if validateSlug(cand) {
			return "/edit/" + cand
		}
	}
	return "/"
}

func safeRedirectTarget(raw, fallbackSlug string) string {
	raw = strings.TrimSpace(raw)
	if raw == "/" {
		return "/"
	}
	if adm, ok := safeAdminURL(raw); ok {
		return adm
	}
	if strings.HasPrefix(raw, "/p/") && !strings.ContainsAny(raw, "\\?#\r\n") {
		cand := strings.TrimPrefix(raw, "/p/")
		if validateSlug(cand) {
			return "/p/" + cand
		}
	}
	if fallbackSlug == "" {
		return "/"
	}
	return "/p/" + fallbackSlug
}

func (s *Server) handleRobots(e *core.RequestEvent) error {
	body := "User-agent: *\nDisallow: /login\nDisallow: /admin\nDisallow: /new\nDisallow: /edit/\nDisallow: /export.zip\nDisallow: /_/\nDisallow: /api/\n"
	return s.textResp(e, http.StatusOK, body, false)
}

func (s *Server) handleIndex(e *core.RequestEvent) error {
	st := s.siteSettings()
	base, owner, _ := s.baseData(e, st.Title)
	base.ActiveNav = "home"
	q := truncateRunes(strings.TrimSpace(e.Request.URL.Query().Get("q")), maxQueryRunes)
	tag := truncateRunes(strings.TrimSpace(e.Request.URL.Query().Get("tag")), maxTagRunes)
	rawVis := strings.TrimSpace(e.Request.URL.Query().Get("vis"))
	queryVis := ""
	activeVis := ""
	if owner == nil {
		queryVis = "public"
	} else if rawVis == "public" || rawVis == "private" {
		queryVis = rawVis
		activeVis = rawVis
	}
	pageSize := st.PageSize
	if pageSize < minHomePageSize || pageSize > maxHomePageSize {
		pageSize = defaultHomePageSize
	}
	maxPage := maxListOffset/pageSize + 1
	page, _ := strconv.Atoi(e.Request.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	} else if page > maxPage {
		page = maxPage
	}
	offset := (page - 1) * pageSize
	base.Query = q

	if q != "" {
		release, ok := s.acquireSearchSlot(e.Request)
		if !ok {
			return s.textResp(e, http.StatusServiceUnavailable, "search busy, please retry", true)
		}
		defer release()
	}

	res, err := listPostsPage(e.App, ListOptions{
		Query:          q,
		Tag:            tag,
		Visibility:     queryVis,
		IncludePrivate: owner != nil,
		SkipSnippet:    q == "",
		Limit:          pageSize,
		Offset:         offset,
	})
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "failed to load posts", owner != nil)
	}

	tags, err := listTags(e.App, owner != nil)
	if err != nil {
		tags = nil
	}

	const topTagLimit = 10
	var topTags, moreTags []TagCount
	if len(tags) > topTagLimit+2 {
		topTags = tags[:topTagLimit]
		moreTags = tags[topTagLimit:]
	} else {
		topTags = tags
	}
	activeInMore := false
	if tag != "" {
		for _, tc := range moreTags {
			if strings.EqualFold(tc.Name, tag) {
				activeInMore = true
				break
			}
		}
	}

	data := struct {
		baseView
		Posts        []Post
		Tags         []TagCount
		TopTags      []TagCount
		MoreTags     []TagCount
		ActiveInMore bool
		ActiveTag    string
		ActiveVis    string
		TotalShown   int
		Page         int
		PrevPage     int
		NextPage     int
		HasPrev      bool
		HasNext      bool
	}{
		baseView:     base,
		Posts:        res.Posts,
		Tags:         tags,
		TopTags:      topTags,
		MoreTags:     moreTags,
		ActiveInMore: activeInMore,
		ActiveTag:    tag,
		ActiveVis:    activeVis,
		TotalShown:   len(res.Posts),
		Page:         page,
		PrevPage:     page - 1,
		NextPage:     page + 1,
		HasPrev:      page > 1,
		HasNext:      res.HasMore && offset+pageSize <= maxListOffset,
	}
	return s.renderPage(e, http.StatusOK, "index.html", data, owner != nil)
}

func (s *Server) handleArticle(e *core.RequestEvent) error {
	base, owner, _ := s.baseData(e, "")
	slug := e.Request.PathValue("slug")

	post, _, err := getPostBySlug(e.App, slug, owner != nil)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "404 page not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to load post", true)
	}

	htmlBody, toc, err := s.renderer.Render(post.Content)
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "failed to render markdown", true)
	}

	siteTitle, _ := s.siteMeta()
	base.PageTitle = post.Title + " · " + siteTitle
	base.ContainerClass = "container-article"
	hasTOC := len(toc) >= 2
	base.HasMobileTOC = hasTOC
	isPrivateResp := owner != nil || post.IsPrivate()
	if post.IsPrivate() {
		e.Response.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}

	data := struct {
		baseView
		Post     Post
		HTMLBody template.HTML
		TOC      []TOCItem
		HasTOC   bool
	}{
		baseView: base,
		Post:     *post,
		HTMLBody: htmlBody,
		TOC:      toc,
		HasTOC:   hasTOC,
	}
	return s.renderPage(e, http.StatusOK, "article.html", data, isPrivateResp)
}

func (s *Server) handleLoginPage(e *core.RequestEvent) error {
	siteTitle, _ := s.siteMeta()
	base, owner, _ := s.baseData(e, "登录 · "+siteTitle)
	base.ActiveNav = "login"
	next := safeLoginNext(e.Request.URL.Query().Get("next"))
	if owner != nil {
		if next == "" {
			next = "/"
		}
		return e.Redirect(http.StatusSeeOther, next)
	}
	base.LoginNext = next
	return s.renderPage(e, http.StatusOK, "login.html", base, true)
}

func (s *Server) handleLoginSubmit(e *core.RequestEvent) error {
	if !verifySameOrigin(e.Request) {
		return s.textResp(e, http.StatusForbidden, "forbidden origin", true)
	}
	siteTitle, _ := s.siteMeta()
	if code, err := parseLimitedForm(e, 16<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}

	email := strings.TrimSpace(e.Request.PostForm.Get("email"))
	password := e.Request.PostForm.Get("password")
	next := safeLoginNext(e.Request.PostForm.Get("next"))
	if next == "" {
		next = safeLoginNext(e.Request.URL.Query().Get("next"))
	}

	if !s.loginLim.allow(e.RealIP()) {
		base, _, _ := s.baseData(e, "登录 · "+siteTitle)
		base.ActiveNav = "login"
		base.LoginNext = next
		base.Error = "尝试次数过多，请稍后再试"
		return s.renderPage(e, http.StatusTooManyRequests, "login.html", base, true)
	}

	base, _, _ := s.baseData(e, "登录 · "+siteTitle)
	base.ActiveNav = "login"
	base.LoginNext = next
	if email == "" || password == "" {
		base.Error = "请输入邮箱和密码"
		return s.renderPage(e, http.StatusBadRequest, "login.html", base, true)
	}

	rec, err := e.App.FindAuthRecordByEmail(usersCollectionName, email)
	if err != nil || !isOwnerRecord(rec) || !rec.ValidatePassword(password) {
		base.Error = "邮箱或密码错误"
		return s.renderPage(e, http.StatusUnauthorized, "login.html", base, true)
	}

	tok, err := rec.NewAuthToken()
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "auth token error", true)
	}
	s.cfg.setOwnerCookie(e, tok)
	if next == "" {
		next = "/"
	}
	return e.Redirect(http.StatusSeeOther, next)
}

func (s *Server) handleLogout(e *core.RequestEvent) error {
	owner, cookieVal := s.cfg.currentOwner(e)
	if owner == nil {
		s.cfg.clearOwnerCookie(e)
		return e.Redirect(http.StatusSeeOther, "/")
	}
	if code, err := parseLimitedForm(e, 16<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}
	// Rotate PocketBase tokenKey inside a transaction on the freshest owner record
	// so a concurrent password change can never be overwritten with an older password hash.
	err := e.App.RunInTransaction(func(txApp core.App) error {
		fresh, err := txApp.FindAuthRecordByToken(cookieVal, core.TokenTypeAuth)
		if err != nil || !isOwnerRecord(fresh) || fresh.Id != owner.Id {
			// Already invalidated by another logout or password change; nothing to write.
			return nil
		}
		fresh.RefreshTokenKey()
		return txApp.Save(fresh)
	})
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "logout failed", true)
	}
	s.cfg.clearOwnerCookie(e)
	return e.Redirect(http.StatusSeeOther, "/")
}

type editView struct {
	baseView
	IsNew          bool
	OrigSlug       string
	OrigUpdated    string
	ServerUpdated  string
	Conflict       bool
	Dirty          bool
	SavedNotice    bool
	HasImageUpload bool
	Post           Post
}

func (s *Server) handleNewPage(e *core.RequestEvent) error {
	siteTitle, _ := s.siteMeta()
	base, owner, _ := s.baseData(e, "新建文章 · "+siteTitle)
	base.ContainerClass = "container-editor"
	base.ActiveNav = "new"
	if owner == nil {
		return e.Redirect(http.StatusSeeOther, "/login?next=/new")
	}
	return s.renderPage(e, http.StatusOK, "edit.html", editView{
		baseView:       base,
		IsNew:          true,
		HasImageUpload: s.cfg.NodeImageAPIKey != "",
		Post:           Post{Visibility: "private"},
	}, true)
}

const maxEditorFormBytes int64 = 2 << 20 // 2 MiB: accommodates URL-encoded 512 KiB CJK Markdown body

func (s *Server) handleNewSubmit(e *core.RequestEvent) error {
	siteTitle, _ := s.siteMeta()
	base, owner, cookieVal := s.baseData(e, "新建文章 · "+siteTitle)
	base.ContainerClass = "container-editor"
	base.ActiveNav = "new"
	if owner == nil {
		return e.Redirect(http.StatusSeeOther, "/login?next=/new")
	}
	if code, err := parseLimitedForm(e, maxEditorFormBytes); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}

	in := PostInput{
		Slug:       e.Request.PostForm.Get("slug"),
		Title:      e.Request.PostForm.Get("title"),
		Summary:    e.Request.PostForm.Get("summary"),
		Content:    e.Request.PostForm.Get("content"),
		Tags:       parseTagsString(e.Request.PostForm.Get("tags")),
		Visibility: e.Request.PostForm.Get("visibility"),
		Pinned:     e.Request.PostForm.Get("pinned") == "on",
	}

	post, err := savePost(e.App, nil, in)
	if err != nil {
		base.Error = friendlySaveError(err)
		return s.renderPage(e, http.StatusBadRequest, "edit.html", editView{
			baseView:       base,
			IsNew:          true,
			Dirty:          true,
			HasImageUpload: s.cfg.NodeImageAPIKey != "",
			Post: Post{
				Slug:       in.Slug,
				Title:      in.Title,
				Summary:    in.Summary,
				Content:    in.Content,
				Tags:       in.Tags,
				Visibility: in.Visibility,
				Pinned:     in.Pinned,
			},
		}, true)
	}
	if strings.TrimSpace(e.Request.PostForm.Get("intent")) == "save" {
		return e.Redirect(http.StatusSeeOther, "/edit/"+post.Slug+"?saved=1")
	}
	return e.Redirect(http.StatusSeeOther, "/p/"+post.Slug+"?saved=1")
}

func (s *Server) handleEditPage(e *core.RequestEvent) error {
	siteTitle, _ := s.siteMeta()
	base, owner, _ := s.baseData(e, "编辑文章 · "+siteTitle)
	base.ContainerClass = "container-editor"
	slug := e.Request.PathValue("slug")
	if owner == nil {
		next := "/login"
		if validateSlug(slug) {
			next = "/login?next=" + url.QueryEscape("/edit/"+slug)
		}
		return e.Redirect(http.StatusSeeOther, next)
	}
	post, _, err := getPostBySlug(e.App, slug, true)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "404 page not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to load post", true)
	}
	base.PageTitle = "编辑：" + post.Title + " · " + siteTitle
	saved := e.Request.URL.Query().Get("saved") == "1"
	if saved {
		base.Notice = "已保存当前修改。"
	}
	return s.renderPage(e, http.StatusOK, "edit.html", editView{
		baseView:       base,
		IsNew:          false,
		OrigSlug:       post.Slug,
		OrigUpdated:    post.Updated,
		SavedNotice:    saved,
		HasImageUpload: s.cfg.NodeImageAPIKey != "",
		Post:           *post,
	}, true)
}

func (s *Server) handleEditSubmit(e *core.RequestEvent) error {
	siteTitle, _ := s.siteMeta()
	base, owner, cookieVal := s.baseData(e, "编辑文章 · "+siteTitle)
	base.ContainerClass = "container-editor"
	if owner == nil {
		return e.Redirect(http.StatusSeeOther, "/login")
	}
	if code, err := parseLimitedForm(e, maxEditorFormBytes); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}
	origSlug := e.Request.PathValue("slug")
	in := PostInput{
		Slug:       e.Request.PostForm.Get("slug"),
		Title:      e.Request.PostForm.Get("title"),
		Summary:    e.Request.PostForm.Get("summary"),
		Content:    e.Request.PostForm.Get("content"),
		Tags:       parseTagsString(e.Request.PostForm.Get("tags")),
		Visibility: e.Request.PostForm.Get("visibility"),
		Pinned:     e.Request.PostForm.Get("pinned") == "on",
	}

	// Guard against stale browser tab overwriting concurrent Agent/other-device updates.
	// Read, conflict check, and save execute atomically inside a single DB transaction.
	origUpdated := strings.TrimSpace(e.Request.PostForm.Get("orig_updated"))
	forceOverwrite := e.Request.PostForm.Get("force_overwrite") == "1"
	serverUpdatedAck := strings.TrimSpace(e.Request.PostForm.Get("server_updated"))

	var (
		post          *Post
		conflict      bool
		serverUpdated string
		notFound      bool
	)
	txErr := e.App.RunInTransaction(func(txApp core.App) error {
		_, existing, err := getPostBySlug(txApp, origSlug, true)
		if err != nil {
			if errors.Is(err, errNotFound) {
				notFound = true
				return nil
			}
			return err
		}
		curUpdated := existing.GetString("updated")
		hasConflict := curUpdated != "" && origUpdated != curUpdated
		if hasConflict && !(forceOverwrite && serverUpdatedAck == curUpdated) {
			conflict = true
			serverUpdated = curUpdated
			return nil
		}
		p, err := savePost(txApp, existing, in)
		if err != nil {
			return err
		}
		post = p
		return nil
	})
	if notFound {
		return s.textResp(e, http.StatusNotFound, "404 page not found", true)
	}
	if conflict {
		return s.renderPage(e, http.StatusConflict, "edit.html", editView{
			baseView:       base,
			IsNew:          false,
			OrigSlug:       origSlug,
			OrigUpdated:    origUpdated,
			ServerUpdated:  serverUpdated,
			Conflict:       true,
			Dirty:          true,
			HasImageUpload: s.cfg.NodeImageAPIKey != "",
			Post: Post{
				Slug:       in.Slug,
				Title:      in.Title,
				Summary:    in.Summary,
				Content:    in.Content,
				Tags:       in.Tags,
				Visibility: in.Visibility,
				Pinned:     in.Pinned,
			},
		}, true)
	}
	if txErr != nil {
		base.Error = friendlySaveError(txErr)
		return s.renderPage(e, http.StatusBadRequest, "edit.html", editView{
			baseView:       base,
			IsNew:          false,
			OrigSlug:       origSlug,
			OrigUpdated:    origUpdated,
			Dirty:          true,
			HasImageUpload: s.cfg.NodeImageAPIKey != "",
			Post: Post{
				Slug:       in.Slug,
				Title:      in.Title,
				Summary:    in.Summary,
				Content:    in.Content,
				Tags:       in.Tags,
				Visibility: in.Visibility,
				Pinned:     in.Pinned,
			},
		}, true)
	}
	if strings.TrimSpace(e.Request.PostForm.Get("intent")) == "save" || forceOverwrite {
		return e.Redirect(http.StatusSeeOther, "/edit/"+post.Slug+"?saved=1")
	}
	return e.Redirect(http.StatusSeeOther, "/p/"+post.Slug+"?saved=1")
}

func friendlySaveError(err error) string {
	switch {
	case errors.Is(err, errSlugConflict):
		return "路径 Slug 已存在，请换一个"
	case errors.Is(err, errInvalidSlug):
		return "路径 Slug 格式无效（仅支持小写字母、数字和连字符）"
	case strings.Contains(err.Error(), "title is required"):
		return "请填写文章标题"
	case strings.Contains(err.Error(), "title too long"):
		return "标题过长（最多 300 个字符）"
	case strings.Contains(err.Error(), "summary too long"):
		return "摘要过长（最多 1000 个字符）"
	case strings.Contains(err.Error(), "content too large"):
		return "正文过大（最大支持 512 KiB）"
	default:
		return err.Error()
	}
}

func (s *Server) handleToggleVisibility(e *core.RequestEvent) error {
	owner, cookieVal := s.cfg.currentOwner(e)
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if code, err := parseLimitedForm(e, 16<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}
	slug := e.Request.PathValue("slug")
	target := strings.ToLower(strings.TrimSpace(e.Request.PostForm.Get("target")))
	err := e.App.RunInTransaction(func(txApp core.App) error {
		_, rec, err := getPostBySlug(txApp, slug, true)
		if err != nil {
			return err
		}
		var next string
		if target == "public" || target == "private" {
			next = target
		} else {
			next = "public"
			if rec.GetString("visibility") == "public" {
				next = "private"
			}
		}
		rec.Set("visibility", next)
		return txApp.Save(rec)
	})
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to update visibility", true)
	}
	back := safeRedirectTarget(e.Request.PostForm.Get("next"), slug)
	return e.Redirect(http.StatusSeeOther, back)
}

func (s *Server) handleDeletePost(e *core.RequestEvent) error {
	owner, cookieVal := s.cfg.currentOwner(e)
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if code, err := parseLimitedForm(e, 16<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}
	slug := e.Request.PathValue("slug")
	if err := deletePostBySlug(e.App, slug); err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to delete post", true)
	}
	if adm, ok := safeAdminURL(e.Request.PostForm.Get("next")); ok {
		return e.Redirect(http.StatusSeeOther, appendQueryParam(adm, "msg", "post_deleted"))
	}
	return e.Redirect(http.StatusSeeOther, "/")
}

func (s *Server) handlePreview(e *core.RequestEvent) error {
	owner, cookieVal := s.cfg.currentOwner(e)
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if !s.cfg.verifyCSRFHeader(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}
	e.Request.Body = http.MaxBytesReader(e.Response, e.Request.Body, s.cfg.MaxBodyBytes)
	raw, err := io.ReadAll(e.Request.Body)
	if err != nil {
		return s.textResp(e, http.StatusRequestEntityTooLarge, "content too large", true)
	}
	htmlBody, _, err := s.renderer.Render(string(raw))
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "render error", true)
	}
	setSecurityHeaders(e.Response, true)
	e.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
	e.Response.WriteHeader(http.StatusOK)
	_, err = io.WriteString(e.Response, string(htmlBody))
	return err
}

func (s *Server) handleExportZip(e *core.RequestEvent) error {
	owner, _ := s.cfg.currentOwner(e)
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	select {
	case s.exportSem <- struct{}{}:
		defer func() { <-s.exportSem }()
	default:
		return s.textResp(e, http.StatusTooManyRequests, "another export is already in progress", true)
	}
	filename := fmt.Sprintf("notes-export-%s.zip", time.Now().Format("20060102-150405"))
	headersSent := false
	err := exportPostsZipContext(e.Request.Context(), e.App, e.Response, func() {
		setSecurityHeaders(e.Response, true)
		e.Response.Header().Set("Content-Type", "application/zip")
		e.Response.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		e.Response.WriteHeader(http.StatusOK)
		headersSent = true
	})
	if err != nil && !headersSent {
		return s.textResp(e, http.StatusInternalServerError, "export failed", true)
	}
	return err
}

// --- AI / CLI REST API ---

func (s *Server) requireAgent(e *core.RequestEvent) bool {
	setSecurityHeaders(e.Response, true)
	if !s.cfg.verifyAgentToken(e.Request) {
		_ = e.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

func (s *Server) decodeAgentJSON(e *core.RequestEvent, dst any) error {
	e.Request.Body = http.MaxBytesReader(e.Response, e.Request.Body, s.cfg.MaxBodyBytes)
	dec := json.NewDecoder(e.Request.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

type agentCreateReq struct {
	Slug       string    `json:"slug"`
	Title      string    `json:"title"`
	Summary    *string   `json:"summary"`
	Content    *string   `json:"content"`
	Tags       *[]string `json:"tags"`
	Visibility *string   `json:"visibility"`
	Pinned     *bool     `json:"pinned"`
	Upsert     bool      `json:"upsert"`
}

type agentPatchReq struct {
	Title      *string   `json:"title"`
	Summary    *string   `json:"summary"`
	Content    *string   `json:"content"`
	Tags       *[]string `json:"tags"`
	Visibility *string   `json:"visibility"`
	Pinned     *bool     `json:"pinned"`
}

func mergeUpsertInput(slug string, existing *Post, req agentCreateReq) PostInput {
	in := PostInput{
		Slug:       slug,
		Title:      strings.TrimSpace(req.Title),
		Visibility: "private",
	}
	if existing != nil {
		if in.Title == "" {
			in.Title = existing.Title
		}
		in.Summary = existing.Summary
		in.Content = existing.Content
		in.Tags = existing.Tags
		in.Visibility = existing.Visibility
		in.Pinned = existing.Pinned
	}
	if req.Summary != nil {
		in.Summary = *req.Summary
	}
	if req.Content != nil {
		in.Content = *req.Content
	}
	if req.Tags != nil {
		in.Tags = *req.Tags
	}
	if req.Visibility != nil && strings.TrimSpace(*req.Visibility) != "" {
		in.Visibility = *req.Visibility
	}
	if req.Pinned != nil {
		in.Pinned = *req.Pinned
	}
	return in
}

func (s *Server) handleAgentList(e *core.RequestEvent) error {
	if !s.requireAgent(e) {
		return nil
	}
	q := e.Request.URL.Query()
	queryStr := truncateRunes(strings.TrimSpace(q.Get("q")), maxQueryRunes)
	if queryStr != "" {
		release, ok := s.acquireSearchSlot(e.Request)
		if !ok {
			return e.JSON(http.StatusServiceUnavailable, map[string]string{"error": "search busy"})
		}
		defer release()
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	posts, err := listPosts(e.App, ListOptions{
		Query:          queryStr,
		Tag:            truncateRunes(strings.TrimSpace(q.Get("tag")), maxTagRunes),
		Visibility:     q.Get("visibility"),
		IncludePrivate: true,
		IncludeContent: q.Get("include_content") == "true",
		Limit:          limit,
		Offset:         offset,
	})
	if err != nil {
		return e.JSON(http.StatusInternalServerError, map[string]string{"error": "failed to list posts"})
	}
	return e.JSON(http.StatusOK, map[string]any{
		"count": len(posts),
		"posts": posts,
	})
}

func (s *Server) handleAgentGet(e *core.RequestEvent) error {
	if !s.requireAgent(e) {
		return nil
	}
	slug := e.Request.PathValue("slug")
	post, _, err := getPostBySlug(e.App, slug, true)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return e.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
		}
		return e.JSON(http.StatusInternalServerError, map[string]string{"error": "failed to load post"})
	}
	return e.JSON(http.StatusOK, post)
}

func (s *Server) handleAgentCreate(e *core.RequestEvent) error {
	if !s.requireAgent(e) {
		return nil
	}
	var req agentCreateReq
	if err := s.decodeAgentJSON(e, &req); err != nil {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
	}

	var (
		post    *Post
		existed bool
	)
	err := e.App.RunInTransaction(func(txApp core.App) error {
		var existingRec *core.Record
		var existingPost *Post
		if req.Upsert && strings.TrimSpace(req.Slug) != "" {
			clean := sanitizeSlugPart(req.Slug)
			p, rec, err := getPostBySlug(txApp, clean, true)
			if err != nil && !errors.Is(err, errNotFound) {
				return err
			}
			existingPost = p
			existingRec = rec
		}
		existed = existingRec != nil
		in := mergeUpsertInput(req.Slug, existingPost, req)
		p, err := savePost(txApp, existingRec, in)
		if err != nil {
			return err
		}
		post = p
		return nil
	})
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errSlugConflict) {
			code = http.StatusConflict
		}
		return e.JSON(code, map[string]string{"error": err.Error()})
	}
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	return e.JSON(status, post)
}

func (s *Server) handleAgentUpsert(e *core.RequestEvent) error {
	if !s.requireAgent(e) {
		return nil
	}
	slug := sanitizeSlugPart(e.Request.PathValue("slug"))
	if !validateSlug(slug) {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "invalid slug"})
	}
	var req agentCreateReq
	if err := s.decodeAgentJSON(e, &req); err != nil {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
	}

	var (
		post    *Post
		existed bool
	)
	err := e.App.RunInTransaction(func(txApp core.App) error {
		existingPost, existingRec, err := getPostBySlug(txApp, slug, true)
		if err != nil && !errors.Is(err, errNotFound) {
			return err
		}
		existed = existingRec != nil
		in := mergeUpsertInput(slug, existingPost, req)
		p, err := savePost(txApp, existingRec, in)
		if err != nil {
			return err
		}
		post = p
		return nil
	})
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errSlugConflict) {
			code = http.StatusConflict
		}
		return e.JSON(code, map[string]string{"error": err.Error()})
	}
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	return e.JSON(status, post)
}

func (s *Server) handleAgentPatch(e *core.RequestEvent) error {
	if !s.requireAgent(e) {
		return nil
	}
	slug := e.Request.PathValue("slug")
	var req agentPatchReq
	if err := s.decodeAgentJSON(e, &req); err != nil {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
	}
	if req.Visibility != nil {
		v := strings.ToLower(strings.TrimSpace(*req.Visibility))
		if v != "public" && v != "private" {
			return e.JSON(http.StatusBadRequest, map[string]string{"error": "visibility must be public or private"})
		}
		*req.Visibility = v
	}

	var post *Post
	err := e.App.RunInTransaction(func(txApp core.App) error {
		cur, existing, err := getPostBySlug(txApp, slug, true)
		if err != nil {
			return err
		}
		in := PostInput{
			Slug:       cur.Slug,
			Title:      cur.Title,
			Summary:    cur.Summary,
			Content:    cur.Content,
			Tags:       cur.Tags,
			Visibility: cur.Visibility,
			Pinned:     cur.Pinned,
		}
		if req.Title != nil {
			in.Title = *req.Title
		}
		if req.Summary != nil {
			in.Summary = *req.Summary
		}
		if req.Content != nil {
			in.Content = *req.Content
		}
		if req.Tags != nil {
			in.Tags = *req.Tags
		}
		if req.Visibility != nil {
			in.Visibility = *req.Visibility
		}
		if req.Pinned != nil {
			in.Pinned = *req.Pinned
		}
		p, err := savePost(txApp, existing, in)
		if err != nil {
			return err
		}
		post = p
		return nil
	})
	if err != nil {
		if errors.Is(err, errNotFound) {
			return e.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
		}
		code := http.StatusBadRequest
		if errors.Is(err, errSlugConflict) {
			code = http.StatusConflict
		}
		return e.JSON(code, map[string]string{"error": err.Error()})
	}
	return e.JSON(http.StatusOK, post)
}

func (s *Server) handleAgentDelete(e *core.RequestEvent) error {
	if !s.requireAgent(e) {
		return nil
	}
	slug := e.Request.PathValue("slug")
	if err := deletePostBySlug(e.App, slug); err != nil {
		if errors.Is(err, errNotFound) {
			return e.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
		}
		return e.JSON(http.StatusInternalServerError, map[string]string{"error": "failed to delete post"})
	}
	return e.JSON(http.StatusOK, map[string]string{"deleted": slug})
}
