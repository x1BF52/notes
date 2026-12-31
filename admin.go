package main

import (
	"context"
	"database/sql"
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
	siteConfigKeyTitle    = "site_title"
	siteConfigKeySubtitle = "site_subtitle"
)

func (s *Server) siteMeta() (string, string) {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	title := s.siteTitle
	if title == "" {
		title = s.cfg.SiteTitle
	}
	return title, s.siteSubtitle
}

func (s *Server) setSiteMetaInMemory(title, subtitle string) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	s.siteTitle = title
	s.siteSubtitle = subtitle
}

func (s *Server) loadSiteMeta(app core.App) error {
	title := s.cfg.SiteTitle
	subtitle := s.cfg.SiteSubtitle

	if rec, err := app.FindFirstRecordByFilter(siteConfigCollectionName, "key = {:k}", dbx.Params{"k": siteConfigKeyTitle}); err == nil && rec != nil {
		if v := strings.TrimSpace(rec.GetString("value")); v != "" {
			title = v
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if rec, err := app.FindFirstRecordByFilter(siteConfigCollectionName, "key = {:k}", dbx.Params{"k": siteConfigKeySubtitle}); err == nil && rec != nil {
		// Honor explicit empty subtitle saved via /admin.
		subtitle = strings.TrimSpace(rec.GetString("value"))
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	s.setSiteMetaInMemory(title, subtitle)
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
	title = strings.TrimSpace(title)
	subtitle = strings.TrimSpace(subtitle)
	if title == "" {
		return errors.New("站点标题不能为空")
	}
	if len([]rune(title)) > 100 {
		return errors.New("站点标题最多 100 个字符")
	}
	if len([]rune(subtitle)) > 200 {
		return errors.New("副标题最多 200 个字符")
	}

	s.metaSaveMu.Lock()
	defer s.metaSaveMu.Unlock()

	err := app.RunInTransaction(func(txApp core.App) error {
		if err := upsertSiteConfig(txApp, siteConfigKeyTitle, title); err != nil {
			return err
		}
		return upsertSiteConfig(txApp, siteConfigKeySubtitle, subtitle)
	})
	if err != nil {
		return err
	}
	s.setSiteMetaInMemory(title, subtitle)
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
	"batch_public":   "已将所选文章设为公开。",
	"batch_private":  "已将所选文章转为私密。",
	"batch_pin":      "已置顶所选文章。",
	"batch_unpin":    "已取消所选文章置顶。",
	"batch_delete":   "已删除所选文章。",
	"batch_empty":    "未选中任何文章。",
	"settings_saved": "站点标题与副标题已更新并生效。",
	"backup_created": "数据库快照备份已生成。",
	"backup_deleted": "备份文件已删除。",
	"post_deleted":   "文章已删除。",
}

var adminErrorMessages = map[string]string{
	"backup_busy":   "已有备份任务正在进行，请稍候重试。",
	"backup_failed": "创建备份失败，请检查服务器磁盘空间或日志。",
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
	FormTitle       string
	FormSubtitle    string
}

func (s *Server) handleAdminPage(e *core.RequestEvent) error {
	siteTitle, _ := s.siteMeta()
	base, owner, _ := s.baseData(e, "管理后台 · "+siteTitle)
	base.ContainerClass = "container-admin"
	base.ActiveNav = "admin"
	if owner == nil {
		return e.Redirect(http.StatusSeeOther, "/login?next=/admin")
	}

	tab := strings.TrimSpace(e.Request.URL.Query().Get("tab"))
	switch tab {
	case "settings", "backups":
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
		FormTitle:       base.SiteTitle,
		FormSubtitle:    base.SiteSubtitle,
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
	_, rec, err := getPostBySlug(e.App, slug, true)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return s.textResp(e, http.StatusNotFound, "not found", true)
		}
		return s.textResp(e, http.StatusInternalServerError, "failed to load post", true)
	}
	target := strings.ToLower(strings.TrimSpace(e.Request.PostForm.Get("target")))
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
	if err := e.App.Save(rec); err != nil {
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
	siteTitle, _ := s.siteMeta()
	base, owner, cookieVal := s.baseData(e, "管理后台 · "+siteTitle)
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

	title := e.Request.PostForm.Get("site_title")
	subtitle := e.Request.PostForm.Get("site_subtitle")
	if err := s.saveSiteMeta(e.App, title, subtitle); err != nil {
		stats, _ := getPostStats(e.App)
		base.Error = err.Error()
		return s.renderPage(e, http.StatusBadRequest, "admin.html", adminView{
			baseView:        base,
			ActiveTab:       "settings",
			CurrentURL:      "/admin?tab=settings",
			Stats:           stats,
			BackupCron:      e.App.Settings().Backups.Cron,
			BackupMaxKeep:   e.App.Settings().Backups.CronMaxKeep,
			AgentTokenCount: len(s.cfg.AgentHashes),
			FormTitle:       strings.TrimSpace(title),
			FormSubtitle:    strings.TrimSpace(subtitle),
		}, true)
	}
	return e.Redirect(http.StatusSeeOther, "/admin?tab=settings&msg=settings_saved")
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

	name := fmt.Sprintf("notes_manual_%s.zip", time.Now().Format("20060102_150405"))
	ctx, cancel := context.WithTimeout(e.Request.Context(), 2*time.Minute)
	defer cancel()
	if err := e.App.CreateBackup(ctx, name); err != nil {
		if e.App.Store().Has(core.StoreKeyActiveBackup) {
			return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&err=backup_busy")
		}
		return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&err=backup_failed")
	}
	return e.Redirect(http.StatusSeeOther, "/admin?tab=backups&msg=backup_created")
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
