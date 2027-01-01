package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

const (
	siteConfigKeyTitle      = "site_title"
	siteConfigKeySubtitle   = "site_subtitle"
	siteConfigKeyHomeIntro  = "home_intro"
	siteConfigKeyFooterText = "footer_text"
	siteConfigKeyFaviconURL = "favicon_url"
	siteConfigKeyPageSize   = "page_size"

	defaultHomePageSize = 20
	minHomePageSize     = 5
	maxHomePageSize     = 50
)

type SiteSettings struct {
	Title      string
	Subtitle   string
	HomeIntro  string
	FooterText string
	FaviconURL string
	PageSize   int
}

func normalizeFaviconURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", nil
	}
	if len(u) > 300 || strings.ContainsAny(u, " \t\r\n<>\"'") {
		return "", errors.New("站点图标地址格式无效（最多 300 字符，不能含空白或引号）")
	}
	if strings.HasPrefix(u, "/static/") && !strings.Contains(u, "..") {
		return u, nil
	}
	parsed, err := url.Parse(u)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" {
		return "", errors.New("站点图标地址仅支持 https:// 链接或站内 /static/... 路径")
	}
	return u, nil
}

func (s *Server) siteSettings() SiteSettings {
	s.metaMu.RLock()
	st := s.siteCfg
	s.metaMu.RUnlock()
	if st.Title == "" {
		st.Title = s.cfg.SiteTitle
	}
	if st.PageSize < minHomePageSize || st.PageSize > maxHomePageSize {
		st.PageSize = defaultHomePageSize
	}
	return st
}

func (s *Server) siteMeta() (string, string) {
	st := s.siteSettings()
	return st.Title, st.Subtitle
}

func (s *Server) setSiteSettingsInMemory(st SiteSettings) {
	if st.PageSize < minHomePageSize || st.PageSize > maxHomePageSize {
		st.PageSize = defaultHomePageSize
	}
	s.metaMu.Lock()
	s.siteCfg = st
	s.metaMu.Unlock()
}

func findSiteConfigValue(app core.App, key string) (string, bool, error) {
	rec, err := app.FindFirstRecordByFilter(siteConfigCollectionName, "key = {:k}", dbx.Params{"k": key})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	if rec == nil {
		return "", false, nil
	}
	return strings.TrimSpace(rec.GetString("value")), true, nil
}

func (s *Server) loadSiteMeta(app core.App) error {
	st := SiteSettings{
		Title:    s.cfg.SiteTitle,
		Subtitle: s.cfg.SiteSubtitle,
		PageSize: defaultHomePageSize,
	}

	if v, ok, err := findSiteConfigValue(app, siteConfigKeyTitle); err != nil {
		return err
	} else if ok && v != "" {
		st.Title = v
	}
	if v, ok, err := findSiteConfigValue(app, siteConfigKeySubtitle); err != nil {
		return err
	} else if ok {
		// Honor explicit empty subtitle saved via /admin.
		st.Subtitle = v
	}
	if v, ok, err := findSiteConfigValue(app, siteConfigKeyHomeIntro); err != nil {
		return err
	} else if ok {
		st.HomeIntro = v
	}
	if v, ok, err := findSiteConfigValue(app, siteConfigKeyFooterText); err != nil {
		return err
	} else if ok {
		st.FooterText = v
	}
	if v, ok, err := findSiteConfigValue(app, siteConfigKeyFaviconURL); err != nil {
		return err
	} else if ok {
		if clean, err := normalizeFaviconURL(v); err == nil {
			st.FaviconURL = clean
		}
	}
	if v, ok, err := findSiteConfigValue(app, siteConfigKeyPageSize); err != nil {
		return err
	} else if ok {
		if n, err := strconv.Atoi(v); err == nil && n >= minHomePageSize && n <= maxHomePageSize {
			st.PageSize = n
		}
	}

	s.setSiteSettingsInMemory(st)
	return nil
}

func upsertSiteConfig(app core.App, key, value string) error {
	rec, err := app.FindFirstRecordByFilter(siteConfigCollectionName, "key = {:k}", dbx.Params{"k": key})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		col, err := app.FindCollectionByNameOrId(siteConfigCollectionName)
		if err != nil {
			return err
		}
		rec = core.NewRecord(col)
		rec.Set("key", key)
	}
	rec.Set("value", value)
	return app.Save(rec)
}

func (s *Server) saveSiteMeta(app core.App, title, subtitle string) error {
	cur := s.siteSettings()
	cur.Title = title
	cur.Subtitle = subtitle
	return s.saveSiteSettings(app, cur)
}

func (s *Server) saveSiteSettings(app core.App, in SiteSettings) error {
	st := SiteSettings{
		Title:      strings.TrimSpace(in.Title),
		Subtitle:   strings.TrimSpace(in.Subtitle),
		HomeIntro:  strings.TrimSpace(strings.ReplaceAll(in.HomeIntro, "\r\n", "\n")),
		FooterText: strings.TrimSpace(strings.ReplaceAll(in.FooterText, "\r\n", " ")),
		PageSize:   in.PageSize,
	}
	if st.Title == "" {
		return errors.New("站点标题不能为空")
	}
	if len([]rune(st.Title)) > 100 {
		return errors.New("站点标题最多 100 个字符")
	}
	if len([]rune(st.Subtitle)) > 200 {
		return errors.New("副标题最多 200 个字符")
	}
	if len([]rune(st.HomeIntro)) > 500 {
		return errors.New("首页简介最多 500 个字符")
	}
	if len([]rune(st.FooterText)) > 200 {
		return errors.New("页脚文案最多 200 个字符")
	}
	fav, err := normalizeFaviconURL(in.FaviconURL)
	if err != nil {
		return err
	}
	st.FaviconURL = fav
	if st.PageSize == 0 {
		st.PageSize = defaultHomePageSize
	}
	if st.PageSize < minHomePageSize || st.PageSize > maxHomePageSize {
		return fmt.Errorf("每页文章条数须在 %d 到 %d 之间", minHomePageSize, maxHomePageSize)
	}

	s.metaSaveMu.Lock()
	defer s.metaSaveMu.Unlock()

	err = app.RunInTransaction(func(txApp core.App) error {
		pairs := [][2]string{
			{siteConfigKeyTitle, st.Title},
			{siteConfigKeySubtitle, st.Subtitle},
			{siteConfigKeyHomeIntro, st.HomeIntro},
			{siteConfigKeyFooterText, st.FooterText},
			{siteConfigKeyFaviconURL, st.FaviconURL},
			{siteConfigKeyPageSize, strconv.Itoa(st.PageSize)},
		}
		for _, kv := range pairs {
			if err := upsertSiteConfig(txApp, kv[0], kv[1]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.setSiteSettingsInMemory(st)
	return nil
}

type backupItem struct {
	Name      string
	Size      int64
	SizeHuman string
	ModTime   string
	modUnix   int64
}

func formatBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*1024*1024))
	}
}

func backupsDir(app core.App) string {
	return filepath.Join(app.DataDir(), "backups")
}

func safeBackupPath(app core.App, name string) (string, os.FileInfo, error) {
	name = strings.TrimSpace(name)
	if !backupNameRegex.MatchString(name) || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return "", nil, errNotFound
	}
	dir := backupsDir(app)
	full := filepath.Join(dir, name)
	if filepath.Dir(full) != filepath.Clean(dir) {
		return "", nil, errNotFound
	}
	fi, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, errNotFound
		}
		return "", nil, err
	}
	if !fi.Mode().IsRegular() {
		return "", nil, errNotFound
	}
	return full, fi, nil
}

func listBackups(app core.App) ([]backupItem, error) {
	dir := backupsDir(app)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]backupItem, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !backupNameRegex.MatchString(name) || strings.Contains(name, "..") {
			continue
		}
		_, fi, err := safeBackupPath(app, name)
		if err != nil {
			continue
		}
		out = append(out, backupItem{
			Name:      name,
			Size:      fi.Size(),
			SizeHuman: formatBytes(fi.Size()),
			ModTime:   fi.ModTime().Format("2006-01-02 15:04:05"),
			modUnix:   fi.ModTime().Unix(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].modUnix != out[j].modUnix {
			return out[i].modUnix > out[j].modUnix
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

var adminNoticeMessages = map[string]string{
	"batch_public":    "已将所选文章设为公开。",
	"batch_private":   "已将所选文章转为私密。",
	"batch_pin":       "已置顶所选文章。",
	"batch_unpin":     "已取消所选文章置顶。",
	"batch_delete":    "已删除所选文章。",
	"batch_empty":     "未选中任何文章。",
	"settings_saved":  "站点设置已保存并立即生效。",
	"password_saved":  "站长密码已更新，其余设备旧会话已自动失效。",
	"image_deleted":   "已从 NodeImage 公开图床删除该图片。",
	"backup_created":  "数据库快照备份已生成。",
	"backup_deleted":  "备份文件已删除。",
	"post_deleted":    "文章已删除。",
}

var adminErrorMessages = map[string]string{
	"backup_busy":         "已有备份任务正在进行，请稍候重试。",
	"backup_failed":       "创建备份失败，请检查服务器磁盘空间或日志。",
	"image_delete_failed": "删除图床图片失败，请稍后重试。",
}

type adminView struct {
	baseView
	ActiveTab       string
	CurrentURL      string
	Stats           PostStats
	Posts           []Post
	Filter          string // "", "public", "private", "pinned"
	Page            int
	PrevPage        int
	NextPage        int
	HasPrev         bool
	HasNext         bool
	Backups         []backupItem
	LatestBackup    string
	BackupCron      string
	BackupMaxKeep   int
	AgentTokenCount int
	ImageUploadOn   bool
	Images          []nodeImageListItem
	ImagesLoadErr   bool
	FormTitle       string
	FormSubtitle    string
	FormHomeIntro   string
	FormFooterText  string
	FormFaviconURL  string
	FormPageSize    int
}

func (s *Server) handleAdminPage(e *core.RequestEvent) error {
	st := s.siteSettings()
	base, owner, _ := s.baseData(e, "管理后台 · "+st.Title)
	base.ContainerClass = "container-admin"
	base.ActiveNav = "admin"
	if owner == nil {
		return e.Redirect(http.StatusSeeOther, "/login?next=/admin")
	}

	tab := strings.TrimSpace(e.Request.URL.Query().Get("tab"))
	switch tab {
	case "settings", "images", "backups":
	default:
		tab = "posts"
	}

	if msgCode := strings.TrimSpace(e.Request.URL.Query().Get("msg")); msgCode != "" {
		if txt, ok := adminNoticeMessages[msgCode]; ok {
			base.Notice = txt
		}
	}
	if errCode := strings.TrimSpace(e.Request.URL.Query().Get("err")); errCode != "" {
		if txt, ok := adminErrorMessages[errCode]; ok {
			base.Error = txt
		}
	}

	stats, err := getPostStats(e.App)
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "failed to load stats", true)
	}

	view := adminView{
		baseView:        base,
		ActiveTab:       tab,
		CurrentURL:      "/admin?tab=" + tab,
		Stats:           stats,
		BackupCron:      e.App.Settings().Backups.Cron,
		BackupMaxKeep:   e.App.Settings().Backups.CronMaxKeep,
		AgentTokenCount: len(s.cfg.AgentHashes),
		ImageUploadOn:   s.cfg.NodeImageAPIKey != "",
		FormTitle:       st.Title,
		FormSubtitle:    st.Subtitle,
		FormHomeIntro:   st.HomeIntro,
		FormFooterText:  st.FooterText,
		FormFaviconURL:  st.FaviconURL,
		FormPageSize:    st.PageSize,
	}

	switch tab {
	case "posts":
		q := truncateRunes(strings.TrimSpace(e.Request.URL.Query().Get("q")), maxQueryRunes)
		filter := strings.TrimSpace(e.Request.URL.Query().Get("filter"))
		vis := ""
		pinnedOnly := false
		switch filter {
		case "public", "private":
			vis = filter
		case "pinned":
			pinnedOnly = true
		default:
			filter = ""
		}

		const pageSize = 30
		maxPage := maxListOffset/pageSize + 1
		page, _ := strconv.Atoi(e.Request.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		} else if page > maxPage {
			page = maxPage
		}
		offset := (page - 1) * pageSize

		if q != "" {
			release, ok := s.acquireSearchSlot(e.Request)
			if !ok {
				return s.textResp(e, http.StatusServiceUnavailable, "search busy, please retry", true)
			}
			defer release()
		}

		res, err := listPostsPage(e.App, ListOptions{
			Query:          q,
			Visibility:     vis,
			PinnedOnly:     pinnedOnly,
			IncludePrivate: true,
			SkipSnippet:    true,
			Limit:          pageSize,
			Offset:         offset,
		})
		if err != nil {
			return s.textResp(e, http.StatusInternalServerError, "failed to load posts", true)
		}

		// If deleting the last item on page N>1 emptied the page, gracefully step back to page 1.
		if len(res.Posts) == 0 && page > 1 {
			qs := url.Values{"tab": {"posts"}}
			if filter != "" {
				qs.Set("filter", filter)
			}
			if q != "" {
				qs.Set("q", q)
			}
			if msgCode := strings.TrimSpace(e.Request.URL.Query().Get("msg")); msgCode != "" {
				if _, ok := adminNoticeMessages[msgCode]; ok {
					qs.Set("msg", msgCode)
				}
			}
			if errCode := strings.TrimSpace(e.Request.URL.Query().Get("err")); errCode != "" {
				if _, ok := adminErrorMessages[errCode]; ok {
					qs.Set("err", errCode)
				}
			}
			return e.Redirect(http.StatusSeeOther, "/admin?"+qs.Encode())
		}

		curQS := url.Values{"tab": {"posts"}}
		if filter != "" {
			curQS.Set("filter", filter)
		}
		if q != "" {
			curQS.Set("q", q)
		}
		if page > 1 {
			curQS.Set("page", strconv.Itoa(page))
		}
		view.CurrentURL = "/admin?" + curQS.Encode()
		view.Query = q
		view.Filter = filter
		view.Posts = res.Posts
		view.Page = page
		view.PrevPage = page - 1
		view.NextPage = page + 1
		view.HasPrev = page > 1
		view.HasNext = res.HasMore && offset+pageSize <= maxListOffset

	case "images":
		if s.cfg.NodeImageAPIKey != "" {
			imgs, err := s.listNodeImages(e.Request.Context())
			if err != nil {
				view.ImagesLoadErr = true
				view.Error = "获取公开图床列表失败：" + err.Error()
			} else {
				view.Images = imgs
			}
		}

	case "backups":
		backups, err := listBackups(e.App)
		if err != nil {
			view.Error = "读取备份目录失败"
		} else {
			view.Backups = backups
			if len(backups) > 0 {
				view.LatestBackup = backups[0].ModTime
			}
		}
	}

	return s.renderPage(e, http.StatusOK, "admin.html", view, true)
}

func (s *Server) handleTogglePin(e *core.RequestEvent) error {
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
		var next bool
		switch target {
		case "pin":
			next = true
		case "unpin":
			next = false
		default:
			next = !rec.GetBool("pinned")
		}
		rec.Set("pinned", next)
		return txApp.Save(rec)
	})
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to update pinned state", true)
	}
	back := safeRedirectTarget(e.Request.PostForm.Get("next"), slug)
	return e.Redirect(http.StatusSeeOther, back)
}

func (s *Server) handleAdminBatch(e *core.RequestEvent) error {
	owner, cookieVal := s.cfg.currentOwner(e)
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if code, err := parseLimitedForm(e, 64<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}

	action := strings.ToLower(strings.TrimSpace(e.Request.PostForm.Get("action")))
	slugs := e.Request.PostForm["slugs"]
	back := "/admin?tab=posts"
	if adm, ok := safeAdminURL(e.Request.PostForm.Get("next")); ok {
		back = adm
	}
	if len(slugs) == 0 {
		return e.Redirect(http.StatusSeeOther, appendQueryParam(back, "msg", "batch_empty"))
	}
	if _, err := batchUpdatePosts(e.App, slugs, action); err != nil {
		return s.textResp(e, http.StatusBadRequest, err.Error(), true)
	}
	return e.Redirect(http.StatusSeeOther, appendQueryParam(back, "msg", "batch_"+action))
}

func (s *Server) handleAdminSettings(e *core.RequestEvent) error {
	st := s.siteSettings()
	base, owner, cookieVal := s.baseData(e, "管理后台 · "+st.Title)
	base.ContainerClass = "container-admin"
	base.ActiveNav = "admin"
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if code, err := parseLimitedForm(e, 32<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}

	pageSize, psErr := strconv.Atoi(strings.TrimSpace(e.Request.PostForm.Get("page_size")))
	if strings.TrimSpace(e.Request.PostForm.Get("page_size")) == "" {
		pageSize = st.PageSize
		psErr = nil
	}
	in := SiteSettings{
		Title:      e.Request.PostForm.Get("site_title"),
		Subtitle:   e.Request.PostForm.Get("site_subtitle"),
		HomeIntro:  e.Request.PostForm.Get("home_intro"),
		FooterText: e.Request.PostForm.Get("footer_text"),
		FaviconURL: e.Request.PostForm.Get("favicon_url"),
		PageSize:   pageSize,
	}

	var saveErr error
	if psErr != nil {
		saveErr = fmt.Errorf("每页文章条数须为 %d 到 %d 之间的整数", minHomePageSize, maxHomePageSize)
	} else {
		saveErr = s.saveSiteSettings(e.App, in)
	}
	if saveErr != nil {
		stats, _ := getPostStats(e.App)
		base.Error = saveErr.Error()
		formPS := in.PageSize
		if formPS <= 0 {
			formPS = st.PageSize
		}
		return s.renderPage(e, http.StatusBadRequest, "admin.html", adminView{
			baseView:        base,
			ActiveTab:       "settings",
			CurrentURL:      "/admin?tab=settings",
			Stats:           stats,
			BackupCron:      e.App.Settings().Backups.Cron,
			BackupMaxKeep:   e.App.Settings().Backups.CronMaxKeep,
			AgentTokenCount: len(s.cfg.AgentHashes),
			ImageUploadOn:   s.cfg.NodeImageAPIKey != "",
			FormTitle:       strings.TrimSpace(in.Title),
			FormSubtitle:    strings.TrimSpace(in.Subtitle),
			FormHomeIntro:   strings.TrimSpace(in.HomeIntro),
			FormFooterText:  strings.TrimSpace(in.FooterText),
			FormFaviconURL:  strings.TrimSpace(in.FaviconURL),
			FormPageSize:    formPS,
		}, true)
	}
	return e.Redirect(http.StatusSeeOther, "/admin?tab=settings&msg=settings_saved")
}

func (s *Server) handleAdminPassword(e *core.RequestEvent) error {
	st := s.siteSettings()
	base, owner, cookieVal := s.baseData(e, "管理后台 · "+st.Title)
	base.ContainerClass = "container-admin"
	base.ActiveNav = "admin"
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if code, err := parseLimitedForm(e, 16<<10); err != nil {
		return s.textResp(e, code, err.Error(), true)
	}
	if !s.cfg.verifyCSRFForm(e.Request, cookieVal) {
		return s.textResp(e, http.StatusForbidden, "invalid csrf token", true)
	}

	curPass := e.Request.PostForm.Get("current_password")
	newPass := e.Request.PostForm.Get("new_password")
	confirmPass := e.Request.PostForm.Get("confirm_password")

	renderErr := func(status int, msg string) error {
		stats, _ := getPostStats(e.App)
		base.Error = msg
		return s.renderPage(e, status, "admin.html", adminView{
			baseView:        base,
			ActiveTab:       "settings",
			CurrentURL:      "/admin?tab=settings",
			Stats:           stats,
			BackupCron:      e.App.Settings().Backups.Cron,
			BackupMaxKeep:   e.App.Settings().Backups.CronMaxKeep,
			AgentTokenCount: len(s.cfg.AgentHashes),
			ImageUploadOn:   s.cfg.NodeImageAPIKey != "",
			FormTitle:       st.Title,
			FormSubtitle:    st.Subtitle,
			FormHomeIntro:   st.HomeIntro,
			FormFooterText:  st.FooterText,
			FormFaviconURL:  st.FaviconURL,
			FormPageSize:    st.PageSize,
		}, true)
	}

	if !s.loginLim.allow("pw:" + e.RealIP()) {
		return renderErr(http.StatusTooManyRequests, "尝试次数过多，请 5 分钟后再试。")
	}
	if curPass == "" || !owner.ValidatePassword(curPass) {
		return renderErr(http.StatusBadRequest, "当前密码不正确。")
	}
	if len(newPass) < 8 || len([]byte(newPass)) > 72 {
		return renderErr(http.StatusBadRequest, "新密码长度须为 8 到 72 字节（bcrypt 限制）。")
	}
	if newPass != confirmPass {
		return renderErr(http.StatusBadRequest, "两次输入的新密码不一致。")
	}
	if newPass == curPass {
		return renderErr(http.StatusBadRequest, "新密码不能与当前密码相同。")
	}

	var freshToken string
	var invalidPass bool
	txErr := e.App.RunInTransaction(func(txApp core.App) error {
		fresh, err := txApp.FindAuthRecordByToken(cookieVal, core.TokenTypeAuth)
		if err != nil || !isOwnerRecord(fresh) || fresh.Id != owner.Id {
			return errNotFound
		}
		if !fresh.ValidatePassword(curPass) {
			invalidPass = true
			return nil
		}
		fresh.Set("password", newPass)
		fresh.RefreshTokenKey()
		if err := txApp.Save(fresh); err != nil {
			return err
		}
		tok, err := fresh.NewAuthToken()
		if err != nil {
			return err
		}
		freshToken = tok
		return nil
	})
	if invalidPass {
		return renderErr(http.StatusBadRequest, "当前密码不正确。")
	}
	if errors.Is(txErr, errNotFound) {
		s.cfg.clearOwnerCookie(e)
		return e.Redirect(http.StatusSeeOther, "/login?next=/admin")
	}
	if txErr != nil {
		return renderErr(http.StatusInternalServerError, "保存新密码失败，请稍后重试。")
	}
	s.cfg.setOwnerCookie(e, freshToken)
	return e.Redirect(http.StatusSeeOther, "/admin?tab=settings&msg=password_saved")
}

func (s *Server) handleAdminImageDelete(e *core.RequestEvent) error {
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
	if s.cfg.NodeImageAPIKey == "" {
		return s.textResp(e, http.StatusNotFound, "image hosting not configured", true)
	}
	imgID := strings.TrimSpace(e.Request.PathValue("id"))
	if !nodeImageIDRe.MatchString(imgID) {
		return s.textResp(e, http.StatusBadRequest, "invalid image id", true)
	}
	if err := s.deleteNodeImage(e.Request.Context(), imgID); err != nil {
		return e.Redirect(http.StatusSeeOther, "/admin?tab=images&err=image_delete_failed")
	}
	return e.Redirect(http.StatusSeeOther, "/admin?tab=images&msg=image_deleted")
}

func (s *Server) handleAdminBackupCreate(e *core.RequestEvent) error {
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

	if e.App.Store().Has(core.StoreKeyActiveBackup) {
		return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&err=backup_busy")
	}

	select {
	case s.backupSem <- struct{}{}:
		defer func() { <-s.backupSem }()
	default:
		return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&err=backup_busy")
	}

	var suf [2]byte
	_, _ = rand.Read(suf[:])
	name := fmt.Sprintf("notes_manual_%s_%s.zip", time.Now().Format("20060102_150405"), hex.EncodeToString(suf[:]))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := e.App.CreateBackup(ctx, name); err != nil {
		if e.App.Store().Has(core.StoreKeyActiveBackup) {
			return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&err=backup_busy")
		}
		return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&err=backup_failed")
	}
	pruneManualBackups(e.App)
	return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&msg=backup_created")
}

func pruneManualBackups(app core.App) {
	keep := app.Settings().Backups.CronMaxKeep
	if keep < 1 {
		keep = 5
	}
	items, err := listBackups(app)
	if err != nil {
		return
	}
	var manuals []backupItem
	for _, it := range items {
		if strings.HasPrefix(it.Name, "notes_manual_") && strings.HasSuffix(it.Name, ".zip") {
			manuals = append(manuals, it)
		}
	}
	if len(manuals) <= keep {
		return
	}
	fsys, err := app.NewBackupsFilesystem()
	if err != nil {
		return
	}
	defer fsys.Close()
	for _, old := range manuals[keep:] {
		_ = fsys.Delete(old.Name)
	}
}

func (s *Server) handleAdminBackupDownload(e *core.RequestEvent) error {
	owner, _ := s.cfg.currentOwner(e)
	if owner == nil {
		return s.textResp(e, http.StatusUnauthorized, "unauthorized", true)
	}
	if !verifySameOrigin(e.Request) {
		return s.textResp(e, http.StatusForbidden, "forbidden origin", true)
	}
	name := strings.TrimSpace(e.Request.PathValue("name"))
	full, _, err := safeBackupPath(e.App, name)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "backup not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to open backup", true)
	}
	f, err := os.Open(full)
	if err != nil {
		return s.textResp(e, http.StatusInternalServerError, "failed to open backup", true)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return s.textResp(e, http.StatusNotFound, "backup not found", true)
	}
	cleanName := filepath.Base(full)
	setSecurityHeaders(e.Response, true)
	e.Response.Header().Set("Content-Type", "application/zip")
	e.Response.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, cleanName))
	http.ServeContent(e.Response, e.Request, cleanName, fi.ModTime(), f)
	return nil
}

func (s *Server) handleAdminBackupDelete(e *core.RequestEvent) error {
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
	name := strings.TrimSpace(e.Request.PathValue("name"))
	full, _, err := safeBackupPath(e.App, name)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "backup not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to delete backup", true)
	}
	cleanName := filepath.Base(full)
	if fsys, err := e.App.NewBackupsFilesystem(); err == nil {
		defer fsys.Close()
		if err := fsys.Delete(cleanName); err != nil {
			return s.textResp(e, http.StatusInternalServerError, "failed to delete backup", true)
		}
	} else if err := os.Remove(full); err != nil {
		return s.textResp(e, http.StatusInternalServerError, "failed to delete backup", true)
	}
	return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&msg=backup_deleted")
}
