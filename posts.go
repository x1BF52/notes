package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

var (
	errNotFound     = errors.New("post not found")
	errInvalidSlug  = errors.New("invalid slug")
	errSlugConflict = errors.New("slug already exists")
	slugRegex       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

const (
	maxQueryRunes  = 200
	maxTagRunes    = 50
	maxTagCount    = 20
	maxListOffset  = 10000
	maxSnippetRead = 420
)

type Post struct {
	ID         string   `json:"id"`
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	Summary    string   `json:"summary"`
	Content    string   `json:"content,omitempty"`
	Snippet    string   `json:"snippet,omitempty"`
	Tags       []string `json:"tags"`
	Visibility string   `json:"visibility"`
	Pinned     bool     `json:"pinned"`
	Created    string   `json:"created"`
	Updated    string   `json:"updated"`
}

func (p Post) IsPrivate() bool {
	return p.Visibility != "public"
}

func (p Post) DisplayDate() string {
	return formatLocalDate(p.Updated, p.Created, time.Local)
}

func formatLocalDate(updated, created string, loc *time.Location) string {
	s := strings.TrimSpace(updated)
	if s == "" {
		s = strings.TrimSpace(created)
	}
	if s == "" {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	layouts := []string{
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		time.RFC3339Nano,
		time.RFC3339,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(loc).Format("2006-01-02")
		}
	}
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func (p Post) TagsCSV() string {
	return strings.Join(p.Tags, ", ")
}

// PreviewTags returns the leading tags to display inline without clutter.
// If len(Tags) <= limit+1, all tags are returned to avoid a pointless "+1" collapse.
func (p Post) PreviewTags(limit int) []string {
	if limit <= 0 || len(p.Tags) <= limit+1 {
		return p.Tags
	}
	return p.Tags[:limit]
}

// ExtraTags returns the remaining tags hidden behind the "+N" chip.
func (p Post) ExtraTags(limit int) []string {
	if limit <= 0 || len(p.Tags) <= limit+1 {
		return nil
	}
	return p.Tags[limit:]
}

type TagCount struct {
	Name  string `db:"name" json:"name"`
	Count int    `db:"cnt" json:"count"`
}

type ListOptions struct {
	Query          string
	Tag            string
	Visibility     string // "", "public", "private"
	PinnedOnly     bool
	IncludePrivate bool
	IncludeContent bool
	SkipSnippet    bool // true for compact SSR index when no search query
	Limit          int
	Offset         int
}

type PostStats struct {
	Total   int `db:"total"`
	Public  int `db:"pub"`
	Private int `db:"priv"`
	Pinned  int `db:"pinned"`
}

type ListResult struct {
	Posts   []Post
	HasMore bool
}

type PostInput struct {
	Slug       string
	Title      string
	Summary    string
	Content    string
	Tags       []string
	Visibility string
	Pinned     bool
}

func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func splitSearchTerms(q string) []string {
	q = truncateRunes(strings.TrimSpace(q), maxQueryRunes)
	fields := strings.Fields(q)
	if len(fields) > 5 {
		fields = fields[:5]
	}
	return fields
}

func normalizeTags(tags []string) []string {
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		t := truncateRunes(strings.TrimSpace(raw), maxTagRunes)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
		if len(out) >= maxTagCount {
			break
		}
	}
	return out
}

func parseTagsString(raw string) []string {
	raw = strings.ReplaceAll(raw, "，", ",")
	raw = strings.ReplaceAll(raw, "\n", ",")
	parts := strings.Split(raw, ",")
	return normalizeTags(parts)
}

func normalizeSlug(raw, title string) string {
	cand := sanitizeSlugPart(raw)
	if cand == "" {
		cand = sanitizeSlugPart(title)
	}
	if cand == "" {
		buf := make([]byte, 4)
		_, _ = rand.Read(buf)
		cand = fmt.Sprintf("%s-%s", time.Now().Format("20060102"), hex.EncodeToString(buf))
	}
	if len(cand) > 160 {
		cand = strings.TrimRight(cand[:160], "-")
	}
	return cand
}

func sanitizeSlugPart(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || r == ' ' || r == '/' || r == '.':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func validateSlug(s string) bool {
	return len(s) >= 1 && len(s) <= 160 && slugRegex.MatchString(s)
}

type postListRow struct {
	ID         string `db:"id"`
	Slug       string `db:"slug"`
	Title      string `db:"title"`
	Summary    string `db:"summary"`
	Content    string `db:"content"`
	SnippetSrc string `db:"snippet_src"`
	TagsRaw    string `db:"tags"`
	Visibility string `db:"visibility"`
	Pinned     bool   `db:"pinned"`
	Created    string `db:"created"`
	Updated    string `db:"updated"`
}

func parseTagsJSON(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	return normalizeTags(out)
}

func recordToPost(rec *core.Record, includeContent bool) Post {
	var tags []string
	_ = rec.UnmarshalJSONField("tags", &tags)
	tags = normalizeTags(tags)
	p := Post{
		ID:         rec.Id,
		Slug:       rec.GetString("slug"),
		Title:      rec.GetString("title"),
		Summary:    rec.GetString("summary"),
		Tags:       tags,
		Visibility: rec.GetString("visibility"),
		Pinned:     rec.GetBool("pinned"),
		Created:    rec.GetString("created"),
		Updated:    rec.GetString("updated"),
	}
	if includeContent {
		p.Content = rec.GetString("content")
	}
	return p
}

const tagsJSONExpr = "CASE WHEN json_valid(tags) AND json_type(tags)='array' THEN tags ELSE '[]' END"

func listPosts(app core.App, opt ListOptions) ([]Post, error) {
	res, err := listPostsPage(app, opt)
	if err != nil {
		return nil, err
	}
	return res.Posts, nil
}

func listPostsPage(app core.App, opt ListOptions) (ListResult, error) {
	limit := opt.Limit
	if limit <= 0 {
		limit = 30
	}
	if opt.IncludeContent && limit > 10 {
		limit = 10
	} else if limit > 100 {
		limit = 100
	}
	offset := opt.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > maxListOffset {
		offset = maxListOffset
	}

	var where []string
	params := dbx.Params{
		"limit":  limit + 1, // fetch one extra row to detect HasMore without COUNT(*)
		"offset": offset,
	}

	if !opt.IncludePrivate {
		where = append(where, "visibility = 'public'")
	} else if opt.Visibility == "public" || opt.Visibility == "private" {
		where = append(where, "visibility = {:vis}")
		params["vis"] = opt.Visibility
	}
	if opt.PinnedOnly {
		where = append(where, "pinned = 1")
	}

	if tag := truncateRunes(strings.TrimSpace(opt.Tag), maxTagRunes); tag != "" {
		where = append(where, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM json_each(%s) WHERE lower(value) = lower({:tag}))",
			tagsJSONExpr,
		))
		params["tag"] = tag
	}

	terms := splitSearchTerms(opt.Query)
	for i, term := range terms {
		key := fmt.Sprintf("q%d", i)
		params[key] = strings.ToLower(term)
		where = append(where, fmt.Sprintf(
			"(instr(lower(title), {:%s}) > 0 OR instr(lower(summary), {:%s}) > 0 OR EXISTS (SELECT 1 FROM json_each(%s) WHERE instr(lower(value), {:%s}) > 0) OR instr(lower(content), {:%s}) > 0)",
			key, key, tagsJSONExpr, key, key,
		))
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}

	orderSQL := "ORDER BY pinned DESC, updated DESC, id DESC"
	contentSelect := "'' AS content"
	snippetSelect := fmt.Sprintf("CASE WHEN summary != '' THEN '' ELSE substr(content, 1, %d) END AS snippet_src", maxSnippetRead)
	if opt.SkipSnippet && len(terms) == 0 {
		snippetSelect = "'' AS snippet_src"
	}

	if len(terms) > 0 {
		params["qfull"] = strings.ToLower(truncateRunes(strings.TrimSpace(opt.Query), maxQueryRunes))
		orderSQL = fmt.Sprintf(`ORDER BY
			CASE
				WHEN lower(title) = {:qfull} THEN 0
				WHEN instr(lower(title), {:q0}) > 0 THEN 1
				WHEN instr(lower(summary), {:q0}) > 0 OR EXISTS (SELECT 1 FROM json_each(%s) WHERE instr(lower(value), {:q0}) > 0) THEN 2
				ELSE 3
			END,
			pinned DESC,
			updated DESC,
			id DESC`, tagsJSONExpr)
		snippetSelect = fmt.Sprintf(
			"substr(content, CASE WHEN instr(lower(content), {:q0}) > 100 THEN instr(lower(content), {:q0}) - 100 ELSE 1 END, %d) AS snippet_src",
			maxSnippetRead,
		)
	}
	if opt.IncludeContent {
		contentSelect = "content"
	}

	query := fmt.Sprintf(`
		SELECT id, slug, title, summary, %s, %s, tags, visibility, pinned, created, updated
		FROM posts
		%s
		%s
		LIMIT {:limit} OFFSET {:offset}
	`, contentSelect, snippetSelect, whereSQL, orderSQL)

	var rows []postListRow
	if err := app.DB().NewQuery(query).Bind(params).All(&rows); err != nil {
		return ListResult{}, err
	}

	hasMore := false
	if len(rows) > limit {
		hasMore = true
		rows = rows[:limit]
	}

	posts := make([]Post, 0, len(rows))
	for _, r := range rows {
		p := Post{
			ID:         r.ID,
			Slug:       r.Slug,
			Title:      r.Title,
			Summary:    r.Summary,
			Tags:       parseTagsJSON(r.TagsRaw),
			Visibility: r.Visibility,
			Pinned:     r.Pinned,
			Created:    r.Created,
			Updated:    r.Updated,
		}
		if len(terms) > 0 {
			p.Snippet = makeSnippet(r.SnippetSrc, opt.Query, 150)
		} else if !opt.SkipSnippet {
			if r.Summary != "" {
				p.Snippet = r.Summary
			} else {
				p.Snippet = makeSnippet(r.SnippetSrc, "", 140)
			}
		}
		if opt.IncludeContent {
			p.Content = r.Content
		}
		posts = append(posts, p)
	}
	return ListResult{Posts: posts, HasMore: hasMore}, nil
}

func listTags(app core.App, includePrivate bool) ([]TagCount, error) {
	visClause := ""
	if !includePrivate {
		visClause = "WHERE p.visibility = 'public'"
	}
	query := fmt.Sprintf(`
		SELECT j.value AS name, COUNT(*) AS cnt
		FROM posts p,
		     json_each(CASE WHEN json_valid(p.tags) AND json_type(p.tags)='array' THEN p.tags ELSE '[]' END) j
		%s
		GROUP BY lower(j.value)
		ORDER BY cnt DESC, lower(j.value) ASC
		LIMIT 60
	`, visClause)

	var out []TagCount
	if err := app.DB().NewQuery(query).All(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func getPostBySlug(app core.App, slug string, includePrivate bool) (*Post, *core.Record, error) {
	if !validateSlug(slug) {
		return nil, nil, errNotFound
	}
	rec, err := app.FindFirstRecordByFilter(postsCollectionName, "slug = {:slug}", dbx.Params{"slug": slug})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, errNotFound
		}
		return nil, nil, err
	}
	if !includePrivate && rec.GetString("visibility") != "public" {
		return nil, nil, errNotFound
	}
	p := recordToPost(rec, true)
	return &p, rec, nil
}

func savePost(app core.App, existing *core.Record, in PostInput) (*Post, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, errors.New("title is required")
	}
	if len([]rune(title)) > 300 {
		return nil, errors.New("title too long (max 300 chars)")
	}
	summary := strings.TrimSpace(in.Summary)
	if len([]rune(summary)) > 1000 {
		return nil, errors.New("summary too long (max 1000 chars)")
	}
	if len(in.Content) > maxContentChars {
		return nil, fmt.Errorf("content too large (max %d bytes)", maxContentChars)
	}

	vis := strings.ToLower(strings.TrimSpace(in.Visibility))
	if vis == "" {
		vis = "private"
	}
	if vis != "public" && vis != "private" {
		return nil, fmt.Errorf("invalid visibility %q (must be public or private)", vis)
	}

	slug := sanitizeSlugPart(in.Slug)
	if slug == "" && existing != nil {
		slug = existing.GetString("slug")
	}
	if slug == "" {
		slug = normalizeSlug("", title)
	}
	if !validateSlug(slug) {
		return nil, errInvalidSlug
	}

	var rec *core.Record
	if existing != nil {
		rec = existing
	} else {
		col, err := app.FindCollectionByNameOrId(postsCollectionName)
		if err != nil {
			return nil, err
		}
		rec = core.NewRecord(col)
	}

	rec.Set("slug", slug)
	rec.Set("title", title)
	rec.Set("summary", summary)
	rec.Set("content", in.Content)
	rec.Set("tags", normalizeTags(in.Tags))
	rec.Set("visibility", vis)
	rec.Set("pinned", in.Pinned)

	if err := app.Save(rec); err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "unique") || strings.Contains(msg, "idx_posts_slug") {
			return nil, errSlugConflict
		}
		return nil, errors.New("failed to save post")
	}
	p := recordToPost(rec, true)
	return &p, nil
}

func deletePostBySlug(app core.App, slug string) error {
	_, rec, err := getPostBySlug(app, slug, true)
	if err != nil {
		return err
	}
	return app.Delete(rec)
}

func getPostStats(app core.App) (PostStats, error) {
	var st PostStats
	err := app.DB().NewQuery(`
		SELECT
			COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN visibility = 'public' THEN 1 ELSE 0 END), 0) AS pub,
			COALESCE(SUM(CASE WHEN visibility != 'public' THEN 1 ELSE 0 END), 0) AS priv,
			COALESCE(SUM(CASE WHEN pinned = 1 THEN 1 ELSE 0 END), 0) AS pinned
		FROM posts
	`).One(&st)
	return st, err
}

func batchUpdatePosts(app core.App, slugs []string, action string) (int, error) {
	switch action {
	case "public", "private", "pin", "unpin", "delete":
	default:
		return 0, fmt.Errorf("invalid batch action %q", action)
	}
	if len(slugs) == 0 {
		return 0, nil
	}
	if len(slugs) > 100 {
		return 0, errors.New("too many items selected (max 100)")
	}

	seen := make(map[string]struct{}, len(slugs))
	validSlugs := make([]string, 0, len(slugs))
	for _, raw := range slugs {
		s := strings.TrimSpace(raw)
		if !validateSlug(s) {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		validSlugs = append(validSlugs, s)
	}
	if len(validSlugs) == 0 {
		return 0, nil
	}

	affected := 0
	err := app.RunInTransaction(func(txApp core.App) error {
		for _, slug := range validSlugs {
			_, rec, err := getPostBySlug(txApp, slug, true)
			if err != nil {
				if errors.Is(err, errNotFound) {
					continue
				}
				return err
			}
			switch action {
			case "public":
				if rec.GetString("visibility") != "public" {
					rec.Set("visibility", "public")
					if err := txApp.Save(rec); err != nil {
						return err
					}
					affected++
				}
			case "private":
				if rec.GetString("visibility") != "private" {
					rec.Set("visibility", "private")
					if err := txApp.Save(rec); err != nil {
						return err
					}
					affected++
				}
			case "pin":
				if !rec.GetBool("pinned") {
					rec.Set("pinned", true)
					if err := txApp.Save(rec); err != nil {
						return err
					}
					affected++
				}
			case "unpin":
				if rec.GetBool("pinned") {
					rec.Set("pinned", false)
					if err := txApp.Save(rec); err != nil {
						return err
					}
					affected++
				}
			case "delete":
				if err := txApp.Delete(rec); err != nil {
					return err
				}
				affected++
			}
		}
		return nil
	})
	return affected, err
}

// exportPostsZip streams all posts row-by-row directly into w as a ZIP archive
// of Markdown files with JSON-safe YAML frontmatter, keeping peak memory constant.
func exportPostsZip(app core.App, w io.Writer) error {
	return exportPostsZipContext(context.Background(), app, w, nil)
}

func exportPostsZipContext(ctx context.Context, app core.App, w io.Writer, onReady func()) error {
	rows, err := app.DB().NewQuery(`
		SELECT slug, title, summary, content, tags, visibility, pinned, created, updated
		FROM posts
		ORDER BY created ASC
	`).WithContext(ctx).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	if onReady != nil {
		onReady()
	}

	zw := zip.NewWriter(w)
	usedNames := make(map[string]bool)
	for rows.Next() {
		var slug, title, summary, content, tagsRaw, visibility, created, updated string
		var pinned bool
		if err := rows.Scan(&slug, &title, &summary, &content, &tagsRaw, &visibility, &pinned, &created, &updated); err != nil {
			return err
		}
		safeSlug := sanitizeSlugPart(slug)
		if !validateSlug(safeSlug) {
			safeSlug = "post"
		}
		entryName := safeSlug
		for n := 1; usedNames[entryName]; n++ {
			entryName = fmt.Sprintf("%s-%d", safeSlug, n)
		}
		usedNames[entryName] = true
		fw, err := zw.Create("posts/" + entryName + ".md")
		if err != nil {
			return err
		}
		tags := parseTagsJSON(tagsRaw)
		tagsJSON, _ := json.Marshal(tags)
		titleJSON, _ := json.Marshal(title)
		slugJSON, _ := json.Marshal(slug)
		visJSON, _ := json.Marshal(visibility)
		summaryJSON, _ := json.Marshal(summary)
		createdJSON, _ := json.Marshal(created)
		updatedJSON, _ := json.Marshal(updated)

		var header strings.Builder
		header.WriteString("---\n")
		fmt.Fprintf(&header, "title: %s\n", titleJSON)
		fmt.Fprintf(&header, "slug: %s\n", slugJSON)
		fmt.Fprintf(&header, "visibility: %s\n", visJSON)
		fmt.Fprintf(&header, "pinned: %t\n", pinned)
		fmt.Fprintf(&header, "tags: %s\n", tagsJSON)
		if summary != "" {
			fmt.Fprintf(&header, "summary: %s\n", summaryJSON)
		}
		fmt.Fprintf(&header, "created: %s\n", createdJSON)
		fmt.Fprintf(&header, "updated: %s\n", updatedJSON)
		header.WriteString("---\n\n")

		if _, err := io.WriteString(fw, header.String()); err != nil {
			return err
		}
		if _, err := io.WriteString(fw, content); err != nil {
			return err
		}
		if !strings.HasSuffix(content, "\n") {
			if _, err := io.WriteString(fw, "\n"); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return zw.Close()
}
