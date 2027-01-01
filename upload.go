package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

const (
	defaultNodeImageAPIBase   = "https://api.nodeimage.com"
	defaultNodeImageUploadURL = defaultNodeImageAPIBase + "/api/upload"
	maxImageUploadBytes       = 10 << 20 // 10 MiB hard cap to protect low-RAM VPS
)

var nodeImageIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,80}$`)

var allowedImageMIMEs = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
	"image/avif": ".avif",
}

func isAVIFHeader(head []byte) bool {
	// ISO BMFF: bytes 4..7 == "ftyp", major brand or compatible brands include "avif"/"avis".
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return false
	}
	limit := len(head)
	if limit > 64 {
		limit = 64
	}
	chunk := head[8:limit]
	return bytes.Contains(chunk, []byte("avif")) || bytes.Contains(chunk, []byte("avis"))
}

func detectAllowedImageMIME(head []byte) (string, bool) {
	if len(head) == 0 {
		return "", false
	}
	if isAVIFHeader(head) {
		return "image/avif", true
	}
	mime := http.DetectContentType(head)
	if _, ok := allowedImageMIMEs[mime]; ok {
		return mime, true
	}
	return mime, false
}

func sanitizeUploadFilename(orig, mime string) string {
	ext := allowedImageMIMEs[mime]
	if ext == "" {
		ext = ".png"
	}
	base := filepath.Base(strings.TrimSpace(orig))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	var b strings.Builder
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		}
		if b.Len() >= 40 {
			break
		}
	}
	name := b.String()
	if name == "" {
		name = "image"
	}
	return name + ext
}

type nodeImageResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Error   string `json:"error"`
	ImageID string `json:"image_id"`
	Links   struct {
		Direct string `json:"direct"`
	} `json:"links"`
}

func (s *Server) uploadEndpoint() string {
	if s.imageUploadURL != "" {
		return s.imageUploadURL
	}
	if s.imageAPIBase != "" {
		return strings.TrimRight(s.imageAPIBase, "/") + "/api/upload"
	}
	return defaultNodeImageUploadURL
}

func (s *Server) imageBaseURL() string {
	if s.imageAPIBase != "" {
		return strings.TrimRight(s.imageAPIBase, "/")
	}
	return defaultNodeImageAPIBase
}

type nodeImageListItem struct {
	ImageID    string `json:"image_id"`
	Size       int64  `json:"size"`
	SizeHuman  string `json:"-"`
	UploadTime string `json:"upload_time"`
	DisplayAt  string `json:"-"`
	DirectURL  string `json:"-"`
	Markdown   string `json:"-"`
	Links      struct {
		Direct string `json:"direct"`
	} `json:"links"`
}

func (s *Server) listNodeImages(ctx context.Context) ([]nodeImageListItem, error) {
	if s.cfg.NodeImageAPIKey == "" {
		return nil, errors.New("未配置 NodeImage 图床密钥")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.imageBaseURL()+"/api/v1/list", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", s.cfg.NodeImageAPIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := s.uploadClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接图床列表接口失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, errors.New("读取图床列表响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("图床列表接口返回 HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Success *bool               `json:"success"`
		Message string              `json:"message"`
		Error   string              `json:"error"`
		Images  []nodeImageListItem `json:"images"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, errors.New("解析图床列表 JSON 失败")
	}
	if parsed.Success != nil && !*parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Message)
		}
		if msg == "" {
			msg = "图床接口返回失败状态"
		}
		return nil, errors.New(msg)
	}

	out := make([]nodeImageListItem, 0, len(parsed.Images))
	for _, it := range parsed.Images {
		id := strings.TrimSpace(it.ImageID)
		direct := strings.TrimSpace(it.Links.Direct)
		if !nodeImageIDRe.MatchString(id) {
			continue
		}
		u, err := url.Parse(direct)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || strings.ContainsAny(direct, " \t\r\n()") {
			continue
		}
		it.ImageID = id
		it.DirectURL = direct
		it.Markdown = "![](" + direct + ")"
		it.SizeHuman = formatBytes(it.Size)
		it.DisplayAt = formatLocalDate(it.UploadTime, "", time.Local)
		out = append(out, it)
	}
	return out, nil
}

func (s *Server) deleteNodeImage(ctx context.Context, imageID string) error {
	if s.cfg.NodeImageAPIKey == "" {
		return errors.New("未配置 NodeImage 图床密钥")
	}
	id := strings.TrimSpace(imageID)
	if !nodeImageIDRe.MatchString(id) {
		return errors.New("无效的图片 ID")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.imageBaseURL()+"/api/v1/delete/"+id, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", s.cfg.NodeImageAPIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := s.uploadClient().Do(req)
	if err != nil {
		return fmt.Errorf("删除图床图片请求失败: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var parsed struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || (parsed.Success != nil && !*parsed.Success) {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Message)
		}
		if msg == "" {
			msg = fmt.Sprintf("图床返回 HTTP %d", resp.StatusCode)
		}
		return errors.New(msg)
	}
	return nil
}

var defaultImageHTTPClient = &http.Client{
	Timeout: 35 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (s *Server) uploadClient() *http.Client {
	if s.imageHTTPClient != nil {
		return s.imageHTTPClient
	}
	return defaultImageHTTPClient
}

func (s *Server) forwardToNodeImage(ctx *core.RequestEvent, src io.Reader, filename, contentType string) (string, string, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	go func() {
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image"; filename="%s"`, filename))
		hdr.Set("Content-Type", contentType)
		part, err := mw.CreatePart(hdr)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, src); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	req, err := http.NewRequestWithContext(ctx.Request.Context(), http.MethodPost, s.uploadEndpoint(), pr)
	if err != nil {
		_ = pr.Close()
		return "", "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-API-Key", s.cfg.NodeImageAPIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := s.uploadClient().Do(req)
	if err != nil {
		_ = pr.Close()
		return "", "", fmt.Errorf("上游图床请求失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", "", errors.New("读取图床响应失败")
	}

	var parsed nodeImageResp
	_ = json.Unmarshal(body, &parsed)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Message)
		}
		if msg == "" {
			msg = fmt.Sprintf("图床返回 HTTP %d", resp.StatusCode)
		}
		return "", "", errors.New(msg)
	}

	direct := strings.TrimSpace(parsed.Links.Direct)
	u, err := url.Parse(direct)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || strings.ContainsAny(direct, " \t\r\n()") {
		return "", "", errors.New("图床返回了无效的图片地址")
	}
	return direct, strings.TrimSpace(parsed.ImageID), nil
}

func (s *Server) handleUploadImage(e *core.RequestEvent) error {
	setSecurityHeaders(e.Response, true)
	owner, cookieVal := s.cfg.currentOwner(e)
	if owner == nil {
		return e.JSON(http.StatusUnauthorized, map[string]string{"error": "请先登录"})
	}
	if !s.cfg.verifyCSRFHeader(e.Request, cookieVal) {
		return e.JSON(http.StatusForbidden, map[string]string{"error": "CSRF 校验失败"})
	}
	if s.cfg.NodeImageAPIKey == "" {
		return e.JSON(http.StatusNotFound, map[string]string{"error": "未启用图床上传"})
	}

	select {
	case s.uploadSem <- struct{}{}:
		defer func() { <-s.uploadSem }()
	default:
		return e.JSON(http.StatusTooManyRequests, map[string]string{"error": "已有图片正在上传，请稍候"})
	}

	// Cap total multipart body slightly above maxImageUploadBytes to allow headers/boundaries.
	e.Request.Body = http.MaxBytesReader(e.Response, e.Request.Body, maxImageUploadBytes+(128<<10))
	if err := e.Request.ParseMultipartForm(2 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return e.JSON(http.StatusRequestEntityTooLarge, map[string]string{"error": "图片过大（最大支持 10 MB）"})
		}
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "无效的上传请求"})
	}
	if e.Request.MultipartForm != nil {
		defer e.Request.MultipartForm.RemoveAll()
	}

	file, header, err := e.Request.FormFile("image")
	if err != nil {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "未找到图片文件"})
	}
	defer file.Close()

	if header.Size > maxImageUploadBytes {
		return e.JSON(http.StatusRequestEntityTooLarge, map[string]string{"error": "图片过大（最大支持 10 MB）"})
	}

	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "读取图片失败"})
	}
	head = head[:n]
	mime, ok := detectAllowedImageMIME(head)
	if !ok {
		return e.JSON(http.StatusBadRequest, map[string]string{"error": "仅支持 PNG / JPG / GIF / WebP / AVIF 图片"})
	}

	combined := io.LimitReader(io.MultiReader(bytes.NewReader(head), file), maxImageUploadBytes)
	safeName := sanitizeUploadFilename(header.Filename, mime)

	directURL, imageID, err := s.forwardToNodeImage(e, combined, safeName, mime)
	if err != nil {
		return e.JSON(http.StatusBadGateway, map[string]string{"error": err.Error()})
	}

	return e.JSON(http.StatusOK, map[string]string{
		"url":      directURL,
		"image_id": imageID,
	})
}
