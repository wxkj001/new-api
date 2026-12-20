// Artcraft compatibility API.
//
// The Artcraft desktop client talks to its own backend contract
// (/v1/media_files, /v1/jobs, /v1/generate, /v1/session). These handlers
// implement that contract on top of New API: authentication is the normal
// dashboard credential (and, for generation, also a token/sk- key), media and
// jobs are stored in the artcraft_* tables, and generation is delegated to the
// configured task plugin for the requested model.
package controller

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	artcraftMaxMediaUploadBytes = 64 << 20 // 64 MiB, matching the client's upload cap
	artcraftListPageSize        = 100
)

// ── Helpers ──────────────────────────────────────────────────────────────────

func artcraftSuccess(c *gin.Context, fields gin.H) {
	body := gin.H{"success": true}
	for k, v := range fields {
		body[k] = v
	}
	c.JSON(http.StatusOK, body)
}

func artcraftNotFound(c *gin.Context, message string) {
	c.JSON(http.StatusNotFound, gin.H{
		"success": false,
		"error": gin.H{
			"message": message,
			"type":    "invalid_request_error",
		},
	})
}

func artcraftBadRequest(c *gin.Context, message string) {
	c.JSON(http.StatusBadRequest, gin.H{
		"success": false,
		"error": gin.H{
			"message": message,
			"type":    "invalid_request_error",
		},
	})
}

// ArtcraftUserAuth accepts a dashboard access token or an API key (sk-), and
// then requires the same credential for subsequent calls.
func ArtcraftUserAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, ok := artcraftAuthorizationToken(c.GetHeader("Authorization"))
		if !ok {
			c.JSON(http.StatusUnauthorized, gin.H{
				"success": false,
				"error":   gin.H{"message": "Authentication required", "type": "authentication_error"},
			})
			c.Abort()
			return
		}
		if strings.HasPrefix(raw, "sk-") || !looksLikeSessionToken(raw) {
			// Token path: authenticate with the ordinary relay key middleware.
			TokenAuth()(c)
			if c.IsAborted() {
				return
			}
		} else {
			// Dashboard access token path (new-api JWT).
			UserAuth()(c)
			if c.IsAborted() {
				return
			}
		}
		c.Next()
	}
}

// ArtcraftOrRelayAuth guards routes shared by the Artcraft desktop client and
// ordinary API clients: dashboard access tokens authenticate through UserAuth,
// everything else (sk- keys, x-api-key, ?key=) through the relay TokenAuth.
func ArtcraftOrRelayAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, ok := artcraftAuthorizationToken(c.GetHeader("Authorization"))
		if !ok || strings.HasPrefix(raw, "sk-") || !looksLikeSessionToken(raw) {
			TokenAuth()(c)
			return
		}
		// Set the marker before UserAuth: it calls c.Next() itself, so the route
		// handler would otherwise run before this middleware flags the request.
		c.Set(artcraftSessionRequestKey, true)
		UserAuth()(c)
	}
}

// IsArtcraftSessionRequest reports whether ArtcraftOrRelayAuth admitted the
// request with a dashboard access token on a path shared with relay keys.
func IsArtcraftSessionRequest(c *gin.Context) bool {
	admitted, _ := c.Get(artcraftSessionRequestKey)
	return admitted == true
}

func artcraftAuthorizationToken(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", false
	}
	parts := strings.Fields(header)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		header = parts[1]
	} else if len(parts) == 2 {
		header = parts[1] // Token <x>, x-api-key style schemes
	}
	return header, header != ""
}

// TokenAuth and UserAuth defer to new-api's own middlewares.
var (
	TokenAuth = middleware.TokenAuth
	UserAuth  = middleware.UserAuth

	artcraftTaskDispatcher gin.HandlerFunc

	artcraftSessionRequestKey = "artcraft_session_request"
)

// SetArtcraftTaskDispatcher installs the handler that runs the ordinary task
// relay without a routing group, so the built-in task adaptor submits the
// request. The router package calls this at startup.
func SetArtcraftTaskDispatcher(handler gin.HandlerFunc) {
	artcraftTaskDispatcher = handler
}

// Session token detection mirrors the shape the dashboard issues; anything
// else (including sk- keys) goes through TokenAuth.
func looksLikeSessionToken(raw string) bool {
	if strings.HasPrefix(raw, "sk-") {
		return false
	}
	parts := strings.Count(raw, ".")
	return parts == 2
}

func artcraftMediaTime(ts int64) string {
	if ts <= 0 {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	return time.Unix(ts, 0).UTC().Format(time.RFC3339Nano)
}

func artcraftMediaClassFromType(contentType string, filename string) string {
	ct := strings.ToLower(contentType)
	switch {
	case strings.HasPrefix(ct, "video/"):
		return "video"
	case strings.HasPrefix(ct, "audio/"):
		return "audio"
	case strings.HasPrefix(ct, "image/"), strings.HasPrefix(ct, "model/"):
	default:
		ext := strings.ToLower(path.Ext(filename))
		switch ext {
		case ".mp4", ".mov", ".webm", ".mkv":
			return "video"
		case ".mp3", ".wav", ".ogg", ".m4a":
			return "audio"
		case ".glb", ".gltf":
			return "mesh"
		case ".spz", ".ply":
			return "splat"
		}
	}
	return "image"
}

func artcraftSanitizeFilename(name string) string {
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, "\\", "/")))
	if name == "" || name == "." || name == "/" {
		return "upload"
	}
	var b strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || r == '"' || r == '\'' || r == '`' || r == '\x00' {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "upload"
	}
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

func artcraftMediaFileJSON(file *model.ArtcraftMediaFile) gin.H {
	links := gin.H{
		"cdn_url": artcraftContentURL(file),
	}
	if file.ThumbnailUrl != "" {
		links["maybe_thumbnail_template"] = file.ThumbnailUrl
	} else {
		links["maybe_thumbnail_template"] = nil
	}
	links["maybe_video_previews"] = nil
	return gin.H{
		"token":                  file.Token,
		"media_class":            file.MediaClass,
		"media_type":             file.MediaType,
		"origin_category":        file.OriginCategory,
		"is_user_upload":         file.IsUserUpload,
		"maybe_batch_token":      nilIfEmpty(file.BatchToken),
		"maybe_prompt_token":     nilIfEmpty(file.PromptToken),
		"maybe_title":            nilIfEmpty(strings.TrimSuffix(file.Filename, path.Ext(file.Filename))),
		"media_links":            links,
		"maybe_duration_millis":  file.DurationMs,
		"created_at":             artcraftMediaTime(file.CreatedAt),
		"user":                   gin.H{"username": ""},
		"maybe_engine_category":  nil,
		"maybe_animation_type":   nil,
		"maybe_creator_user":     gin.H{"username": ""},
		"creator_set_visibility": "private",
		"cover_image":            artcraftDefaultCover(),
	}
}

// artcraftDefaultCover is required by the session media list shape; only 3D
// files use a user-provided cover image, so the default is always reported.
func artcraftDefaultCover() gin.H {
	return gin.H{
		"maybe_links":   nil,
		"default_cover": gin.H{"image_index": 0, "color_index": 0},
	}
}

// artcraftContentURL prefers an absolute URL. Inline `data:` URLs are served
// through /v1/media_files/content/:token because the desktop client parses
// media_links.cdn_url as a real Url.
func artcraftContentURL(file *model.ArtcraftMediaFile) string {
	if strings.HasPrefix(file.CDNUrl, "http://") || strings.HasPrefix(file.CDNUrl, "https://") {
		return file.CDNUrl
	}
	return "/v1/media_files/content/" + file.Token
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func artcraftPagination(page, pageSize int, hasMore bool) gin.H {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = artcraftListPageSize
	}
	out := gin.H{
		"page_index": page,
		"page_size":  pageSize,
	}
	if hasMore {
		out["maybe_next"] = strconv.Itoa(page + 1)
	} else {
		out["maybe_next"] = nil
	}
	return out
}

// ── Media upload (Artcraft media API) ────────────────────────────────────────

// ArtcraftMediaUploadUploadURL accepts the JSON envelope the desktop client
// sends for images and splats: {"filename","content_type",
// "maybe_base64":"<base64>","maybe_url":"<http url>"}.
func ArtcraftMediaUploadUploadURL(c *gin.Context) {
	var req struct {
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		MaybeBase64 string `json:"maybe_base64"`
		MaybeURL    string `json:"maybe_url"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		artcraftBadRequest(c, "Invalid upload parameters")
		return
	}
	filename := artcraftSanitizeFilename(req.Filename)
	var data []byte
	if req.MaybeBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(stripDataURLPrefix(req.MaybeBase64))
		if err != nil {
			artcraftBadRequest(c, "Invalid base64 payload")
			return
		}
		data = decoded
	} else if req.MaybeURL != "" {
		body, err := fetchRemoteMedia(c, req.MaybeURL)
		if err != nil {
			artcraftBadRequest(c, "Unable to fetch the media URL")
			return
		}
		data = body
	} else {
		artcraftBadRequest(c, "Either maybe_base64 or maybe_url is required")
		return
	}
	artcraftStoreMedia(c, filename, req.ContentType, data, true)
}

func stripDataURLPrefix(value string) string {
	if idx := strings.Index(value, ","); idx >= 0 && strings.HasPrefix(value, "data:") {
		return value[idx+1:]
	}
	return value
}

func fetchRemoteMedia(c *gin.Context, url string) ([]byte, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, errors.New("unsupported scheme")
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New("unexpected status fetching media")
	}
	return io.ReadAll(io.LimitReader(resp.Body, artcraftMaxMediaUploadBytes))
}

// ArtcraftMediaUploadMultipart handles the desktop video uploads, which are
// multipart/form-data with a single "file" part.
func ArtcraftMediaUploadMultipart(c *gin.Context) {
	maxBytes := int64(artcraftMaxMediaUploadBytes)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
	fileHeader, err := c.FormFile("file")
	if err != nil {
		artcraftBadRequest(c, "A file part is required")
		return
	}
	file, err := fileHeader.Open()
	if err != nil {
		artcraftBadRequest(c, "Unable to read the uploaded file")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes))
	if err != nil {
		artcraftBadRequest(c, "Unable to read the uploaded file")
		return
	}
	contentType := fileHeader.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	artcraftStoreMedia(c, artcraftSanitizeFilename(fileHeader.Filename), contentType, data, true)
}

// ArtcraftMediaUploadImage accepts the JSON `{filename, maybe_content_type,
// maybe_base64, maybe_url}` body the Rust client sends for image uploads.
func ArtcraftMediaUploadImage(c *gin.Context) {
	var req struct {
		Filename         string `json:"filename"`
		MaybeContentType string `json:"maybe_content_type"`
		ContentType      string `json:"content_type"`
		MaybeBase64      string `json:"maybe_base64"`
		MaybeURL         string `json:"maybe_url"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		artcraftBadRequest(c, "Invalid upload parameters")
		return
	}
	contentType := req.MaybeContentType
	if contentType == "" {
		contentType = req.ContentType
	}
	artcraftStoreMediaFromJSON(c, req.Filename, contentType, req.MaybeBase64, req.MaybeURL)
}

// ArtcraftMediaUploadVideo accepts multipart form data for video uploads.
func ArtcraftMediaUploadVideo(c *gin.Context) {
	ArtcraftMediaUploadMultipart(c)
}

// ArtcraftMediaUploadProject accepts JSON or multipart bodies for project
// documents (mood boards, 3D scenes, timelines) and stores them as media.
func ArtcraftMediaUploadProject(c *gin.Context) {
	contentType := c.GetHeader("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		ArtcraftMediaUploadMultipart(c)
		return
	}
	var req struct {
		Filename         string `json:"filename"`
		MaybeContentType string `json:"maybe_content_type"`
		MaybeBase64      string `json:"maybe_base64"`
		MaybeURL         string `json:"maybe_url"`
		MaybeProjectJSON any    `json:"maybe_project_json"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		artcraftBadRequest(c, "Invalid project upload parameters")
		return
	}
	if req.MaybeBase64 == "" && req.MaybeURL == "" && req.MaybeProjectJSON != nil {
		payload, err := common.Marshal(req.MaybeProjectJSON)
		if err != nil {
			artcraftBadRequest(c, "Invalid project payload")
			return
		}
		req.MaybeBase64 = base64.StdEncoding.EncodeToString(payload)
		if req.MaybeContentType == "" {
			req.MaybeContentType = "application/json"
		}
	}
	if req.Filename == "" {
		req.Filename = path.Base(c.Param("path"))
	}
	artcraftStoreMediaFromJSON(c, req.Filename, req.MaybeContentType, req.MaybeBase64, req.MaybeURL)
}

func artcraftStoreMediaFromJSON(c *gin.Context, filename, contentType, maybeBase64, maybeURL string) {
	filename = artcraftSanitizeFilename(filename)
	var data []byte
	if maybeBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(stripDataURLPrefix(maybeBase64))
		if err != nil {
			artcraftBadRequest(c, "Invalid base64 payload")
			return
		}
		data = decoded
	} else if maybeURL != "" {
		body, err := fetchRemoteMedia(c, maybeURL)
		if err != nil {
			artcraftBadRequest(c, "Unable to fetch the media URL")
			return
		}
		data = body
	} else {
		artcraftBadRequest(c, "Either maybe_base64 or maybe_url is required")
		return
	}
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	artcraftStoreMedia(c, filename, contentType, data, true)
}

func artcraftStoreMedia(c *gin.Context, filename, contentType string, data []byte, userUpload bool) {
	if len(data) == 0 {
		artcraftBadRequest(c, "The uploaded file is empty")
		return
	}
	userId := c.GetInt("id")
	token := model.NewArtcraftToken("mf_")
	category := "upload"
	if !userUpload {
		category = "generation"
	}
	cdnURL := "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data)
	file := &model.ArtcraftMediaFile{
		Token:          token,
		UserId:         userId,
		Filename:       filename,
		MediaClass:     artcraftMediaClassFromType(contentType, filename),
		MediaType:      artcraftMediaTypeForClass(artcraftMediaClassFromType(contentType, filename), filename),
		OriginCategory: category,
		IsUserUpload:   userUpload,
		CDNUrl:         cdnURL,
	}
	if err := model.CreateArtcraftMediaFile(file); err != nil {
		common.ApiError(c, err)
		return
	}
	artcraftSuccess(c, gin.H{
		"media_file_token": token,
		"media_links": gin.H{
			"cdn_url":                  artcraftContentURL(file),
			"maybe_thumbnail_template": nil,
			"maybe_video_previews":     nil,
		},
	})
}

// ── Media read (Artcraft media API) ──────────────────────────────────────────

func ArtcraftMediaFileGet(c *gin.Context) {
	file, err := model.GetArtcraftMediaFileByToken(c.Param("token"))
	if err != nil {
		artcraftNotFound(c, "Media file not found")
		return
	}
	artcraftSuccess(c, gin.H{"media_file": artcraftMediaFileJSON(file)})
}

func ArtcraftMediaFileBatch(c *gin.Context) {
	tokens := []string{}
	if value := c.Query("media_file_tokens"); value != "" {
		for _, tok := range strings.Split(value, ",") {
			if tok = strings.TrimSpace(tok); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	files, err := model.GetArtcraftMediaFilesByTokens(tokens)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	out := make([]gin.H, 0, len(files))
	for i := range files {
		out = append(out, artcraftMediaFileJSON(&files[i]))
	}
	artcraftSuccess(c, gin.H{"media_files": out})
}

func ArtcraftMediaFileServe(c *gin.Context) {
	file, err := model.GetArtcraftMediaFileByToken(c.Param("token"))
	if err != nil {
		artcraftNotFound(c, "Media file not found")
		return
	}
	raw, _, ok := strings.Cut(file.CDNUrl, ",")
	if !ok || !strings.HasPrefix(raw, "data:") {
		c.Redirect(http.StatusFound, file.CDNUrl)
		return
	}
	data, err := base64.StdEncoding.DecodeString(file.CDNUrl[strings.Index(file.CDNUrl, ",")+1:])
	if err != nil {
		artcraftNotFound(c, "Media file content unavailable")
		return
	}
	contentType := strings.TrimSuffix(strings.TrimPrefix(raw, "data:"), ";base64")
	c.Data(http.StatusOK, contentType, data)
}

func ArtcraftMediaListUser(c *gin.Context) {
	username := c.Param("username")
	userId := c.GetInt("id")
	user, err := model.GetUserCache(userId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if username != "" && username != user.Username {
		artcraftNotFound(c, "User media not found")
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page_index", "1"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(artcraftListPageSize)))
	if pageSize <= 0 || pageSize > artcraftListPageSize {
		pageSize = artcraftListPageSize
	}
	artcraftListMedia(c, userId, page, pageSize)
}

func ArtcraftMediaList(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page_index", "1"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(artcraftListPageSize)))
	if pageSize <= 0 || pageSize > artcraftListPageSize {
		pageSize = artcraftListPageSize
	}
	artcraftListMedia(c, c.GetInt("id"), page, pageSize)
}

func ArtcraftMediaSearchSession(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page_index", "1"))
	artcraftListMedia(c, c.GetInt("id"), max(page, 1), artcraftListPageSize)
}

// ArtcraftMediaListByClass serves `/v1/media_files/mesh/list` and
// `/v1/media_files/splat/list`.
func ArtcraftMediaListByClass(mediaClass string) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, _ := strconv.Atoi(c.DefaultQuery("page_index", "1"))
		if page < 1 {
			page = 1
		}
		pageSize := artcraftListPageSize
		query := model.DB.Where("user_id = ? AND media_class = ?", c.GetInt("id"), mediaClass)
		var files []model.ArtcraftMediaFile
		if err := query.Order("created_at desc").Offset((page - 1) * pageSize).Limit(pageSize + 1).Find(&files).Error; err != nil {
			common.ApiError(c, err)
			return
		}
		hasMore := len(files) > pageSize
		if hasMore {
			files = files[:pageSize]
		}
		out := make([]gin.H, 0, len(files))
		for i := range files {
			out = append(out, artcraftMediaFileJSON(&files[i]))
		}
		artcraftSuccess(c, gin.H{
			"results":    out,
			"pagination": artcraftPagination(page, pageSize, hasMore),
		})
	}
}

// ArtcraftMediaListByJob returns the media files produced by one job.
func ArtcraftMediaListByJob(c *gin.Context) {
	job, err := model.GetArtcraftJobByToken(c.Param("token"))
	if err != nil || job.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Job not found")
		return
	}
	if job.PrimaryMediaToken == "" {
		artcraftSuccess(c, gin.H{"media_files": []gin.H{}})
		return
	}
	file, err := model.GetArtcraftMediaFileByToken(job.PrimaryMediaToken)
	if err != nil {
		artcraftSuccess(c, gin.H{"media_files": []gin.H{}})
		return
	}
	artcraftSuccess(c, gin.H{"media_files": []gin.H{artcraftMediaFileJSON(file)}})
}

func artcraftListMedia(c *gin.Context, userId, page, pageSize int) {
	query := model.DB.Where("user_id = ?", userId)
	if classes := strings.TrimSpace(c.Query("filter_media_classes")); classes != "" {
		query = query.Where("media_class IN ?", splitCSV(classes))
	}
	if c.Query("user_uploads_only") == "true" {
		query = query.Where("is_user_upload = ?", true)
	}
	var files []model.ArtcraftMediaFile
	offset := (page - 1) * pageSize
	if err := query.Order("created_at desc").Offset(offset).Limit(pageSize + 1).Find(&files).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	hasMore := len(files) > pageSize
	if hasMore {
		files = files[:pageSize]
	}
	out := make([]gin.H, 0, len(files))
	for i := range files {
		out = append(out, artcraftMediaFileJSON(&files[i]))
	}
	artcraftSuccess(c, gin.H{
		"results":    out,
		"pagination": artcraftPagination(page, pageSize, hasMore),
	})
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ── Media mutations ──────────────────────────────────────────────────────────

func ArtcraftMediaDelete(c *gin.Context) {
	file, err := model.GetArtcraftMediaFileByToken(c.Param("token"))
	if err != nil || file.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Media file not found")
		return
	}
	if err := model.DB.Delete(file).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if file.OriginCategory == "generation" {
		model.DB.Model(&model.ArtcraftJob{}).
			Where("primary_media_token = ?", file.Token).
			Update("primary_media_token", "")
	}
	artcraftSuccess(c, gin.H{})
}

func ArtcraftMediaRename(c *gin.Context) {
	var req struct {
		MaybeTitle    *string `json:"maybe_title"`
		MaybeFilename *string `json:"maybe_filename"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		artcraftBadRequest(c, "Invalid rename parameters")
		return
	}
	file, err := model.GetArtcraftMediaFileByToken(c.Param("token"))
	if err != nil || file.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Media file not found")
		return
	}
	if req.MaybeFilename != nil {
		file.Filename = artcraftSanitizeFilename(*req.MaybeFilename)
	} else if req.MaybeTitle != nil {
		file.Filename = artcraftSanitizeFilename(*req.MaybeTitle) + path.Ext(file.Filename)
	}
	if err := model.DB.Model(file).Update("filename", file.Filename).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	artcraftSuccess(c, gin.H{"media_file": artcraftMediaFileJSON(file)})
}

func ArtcraftMediaVisibility(c *gin.Context) {
	var req struct {
		IsPublic *bool `json:"is_public"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil || req.IsPublic == nil {
		artcraftBadRequest(c, "Invalid visibility parameters")
		return
	}
	file, err := model.GetArtcraftMediaFileByToken(c.Param("token"))
	if err != nil || file.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Media file not found")
		return
	}
	artcraftSuccess(c, gin.H{"media_file": artcraftMediaFileJSON(file)})
}

func ArtcraftMediaCoverImage(c *gin.Context) {
	var req struct {
		MediaFileToken string `json:"media_file_token"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		artcraftBadRequest(c, "Invalid cover parameters")
		return
	}
	file, err := model.GetArtcraftMediaFileByToken(c.Param("token"))
	if err != nil || file.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Media file not found")
		return
	}
	cover, err := model.GetArtcraftMediaFileByToken(req.MediaFileToken)
	if err == nil {
		file.ThumbnailUrl = cover.CDNUrl
		_ = model.DB.Model(file).Update("thumbnail_url", cover.CDNUrl).Error
	}
	artcraftSuccess(c, gin.H{"media_file": artcraftMediaFileJSON(file)})
}

// ── Session ──────────────────────────────────────────────────────────────────

// ArtcraftSession returns the dashboard identity in the Artcraft session shape.
func ArtcraftSession(c *gin.Context) {
	username := c.GetString("username")
	user, err := model.GetUserCache(c.GetInt("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if username == "" {
		username = user.Username
	}
	displayName := username
	if full, err := model.GetUserById(user.Id, false); err == nil && strings.TrimSpace(full.DisplayName) != "" {
		displayName = full.DisplayName
	}
	artcraftSuccess(c, gin.H{
		"logged_in": true,
		"user": gin.H{
			"user_token":          strconv.Itoa(user.Id),
			"username":            username,
			"display_name":        displayName,
			"email_gravatar_hash": "",
			"can_access_studio":   true,
			"maybe_feature_flags": []string{},
			"core_info": gin.H{
				"user_token":     strconv.Itoa(user.Id),
				"username":       username,
				"display_name":   displayName,
				"gravatar_hash":  "",
				"default_avatar": gin.H{"color_index": 0, "image_index": 0},
			},
		},
	})
}

// ArtcraftTopUpInfo mirrors the payment discovery new-api exposes at
// /api/user/topup/info, but without the payment-compliance gate that hides all
// methods until the administrator confirms the terms. The Artcraft pricing
// modal needs the gateway toggles even before that confirmation.
func ArtcraftTopUpInfo(c *gin.Context) {
	complianceConfirmed := operation_setting.IsPaymentComplianceConfirmed()
	general := operation_setting.GetGeneralSetting()
	common.ApiSuccess(c, gin.H{
		"enable_online_topup":              isEpayTopUpEnabled(),
		"enable_stripe_topup":              isStripeTopUpEnabled(),
		"enable_creem_topup":               isCreemTopUpEnabled(),
		"enable_waffo_pancake_topup":       isWaffoPancakeTopUpEnabled(),
		"enable_xunhupay_topup":            isXunhupayTopUpEnabled(),
		"payment_compliance_confirmed":     complianceConfirmed,
		"payment_compliance_terms_version": operation_setting.CurrentComplianceTermsVersion,
		"pay_methods":                      artcraftEpayMethods(complianceConfirmed),
		"min_topup":                        operation_setting.MinTopUp,
		"amount_options":                   operation_setting.GetPaymentSetting().AmountOptions,
		"discount":                         operation_setting.GetPaymentSetting().AmountDiscount,
		"quota_per_unit":                   common.QuotaPerUnit,
		"quota_display_type":               operation_setting.GetQuotaDisplayType(),
		"custom_currency_symbol":           general.CustomCurrencySymbol,
		"custom_currency_exchange_rate":    general.CustomCurrencyExchangeRate,
		"usd_exchange_rate":                operation_setting.USDExchangeRate,
	})
}

func artcraftEpayMethods(complianceConfirmed bool) []map[string]string {
	if !complianceConfirmed || !isEpayTopUpEnabled() {
		return []map[string]string{}
	}
	out := make([]map[string]string, 0, len(operation_setting.PayMethods))
	for _, method := range operation_setting.PayMethods {
		switch method["type"] {
		case "stripe", "creem", "waffo", "waffo_pancake", "xunhupay", "xunhupay_alipay", "xunhupay_wxpay":
			continue
		}
		out = append(out, method)
	}
	return out
}

// ── Models ───────────────────────────────────────────────────────────────────

// ArtcraftModels lists the models this site serves to the current credential's
// group. It reads the relay ability table (what Settings → Model pricing and
// channel model lists produce), not the task plugins' declared models.
func ArtcraftModels(c *gin.Context) {
	id := c.GetInt("id")
	group := c.GetString("group")
	if group == "" {
		if userGroup, err := model.GetUserGroup(id, false); err == nil {
			group = userGroup
		}
	}
	models := make([]string, 0)
	if group != "" {
		models = service.GetGroupsEnabledModels([]string{group})
	}
	sort.Strings(models)
	artcraftSuccess(c, gin.H{
		"models": models,
		"data":   models,
	})
}

// artcraftSiteServesModel reports whether the current credential's group has
// this model enabled on the site, i.e. whether relay channel selection can
// serve it.
func artcraftSiteServesModel(c *gin.Context, modelName string) bool {
	group := c.GetString("group")
	if group == "" {
		if userGroup, err := model.GetUserGroup(c.GetInt("id"), false); err == nil {
			group = userGroup
		}
	}
	if group == "" {
		return false
	}
	return slices.Contains(service.GetGroupsEnabledModels([]string{group}), modelName)
}

// ── Jobs ─────────────────────────────────────────────────────────────────────

func artcraftJobJSON(job *model.ArtcraftJob) gin.H {
	var maybeResult any
	if job.PrimaryMediaToken != "" {
		entityType := job.PrimaryMediaClass
		if entityType == "" {
			entityType = "image"
		}
		cdnURL := "/v1/media_files/content/" + job.PrimaryMediaToken
		if file, err := model.GetArtcraftMediaFileByToken(job.PrimaryMediaToken); err == nil && file != nil {
			cdnURL = artcraftContentURL(file)
		}
		maybeResult = gin.H{
			"entity_type":       entityType,
			"entity_token":      job.PrimaryMediaToken,
			"maybe_batch_token": nilIfEmpty(job.BatchToken),
			"media_links": gin.H{
				"cdn_url":                  cdnURL,
				"maybe_thumbnail_template": nil,
				"maybe_video_previews":     nil,
			},
			"maybe_successfully_completed_at": nilIfInt(job.CompletedAt),
		}
	}
	status := job.Status
	progress := 0
	if status == model.ArtcraftJobStatusSucceeded {
		progress = 100
	} else if status == model.ArtcraftJobStatusStarted {
		progress = 50
	}
	return gin.H{
		"job_token": job.JobToken,
		"request": gin.H{
			"inference_category":          artcraftInferenceCategory(job.InferencePath),
			"maybe_prompt_token":          nil,
			"maybe_model_type":            nilIfEmpty(job.Model),
			"maybe_model_token":           nil,
			"maybe_model_title":           nilIfEmpty(job.Model),
			"maybe_raw_inference_text":    nilIfEmpty(job.Prompt),
			"maybe_style_name":            nil,
			"maybe_live_portrait_details": nil,
			"maybe_lipsync_details":       nil,
		},
		"status": gin.H{
			"status":                                   status,
			"maybe_extra_status_description":           nil,
			"maybe_assigned_worker":                    nil,
			"maybe_assigned_cluster":                   nil,
			"maybe_first_started_at":                   nilIfInt(job.CreatedAt),
			"maybe_current_execution_duration_seconds": 0,
			"attempt_count":                            1,
			"requires_keepalive":                       false,
			"maybe_failure_category":                   nil,
			"maybe_failure_category_updated":           nil,
			"maybe_failure_message":                    nilIfEmpty(job.FailReason),
			"progress_percentage":                      progress,
		},
		"maybe_result": maybeResult,
		"created_at":   artcraftMediaTime(job.CreatedAt),
		"updated_at":   artcraftMediaTime(job.UpdatedAt),
	}
}

// artcraftInferenceCategory maps an Artcraft generate path onto the
// InferenceCategory enum the desktop client deserializes.
func artcraftInferenceCategory(inferencePath string) string {
	p := strings.ToLower(inferencePath)
	switch {
	case strings.Contains(p, "video"):
		return "video_generation"
	case strings.Contains(p, "audio"), strings.Contains(p, "tts"), strings.Contains(p, "music"):
		return "audio_generation"
	case strings.Contains(p, "splat"), strings.Contains(p, "3d_world"), strings.Contains(p, "marble"):
		return "splat_generation"
	case strings.Contains(p, "object"), strings.Contains(p, "mesh"), strings.Contains(p, "/3d"):
		return "object_generation"
	case strings.Contains(p, "background_removal"), strings.Contains(p, "remove_background"), strings.Contains(p, "birefnet"):
		return "background_removal"
	case strings.Contains(p, "character"):
		return "character_generation"
	case strings.Contains(p, "workflow"), strings.Contains(p, "comfy"):
		return "workflow"
	}
	return "image_generation"
}

func nilIfInt(v int64) any {
	if v <= 0 {
		return nil
	}
	return artcraftMediaTime(v)
}

// syncArtcraftJob mirrors the native new-api task behind an Artcraft job into
// the job row (status, failure reason, and the primary media file on success).
// Callers poll this before listing or reading jobs.
func syncArtcraftJob(job *model.ArtcraftJob) (*model.ArtcraftMediaFile, bool) {
	if job.UpstreamTaskId == "" {
		return nil, false
	}
	if job.Status == model.ArtcraftJobStatusSucceeded || job.Status == model.ArtcraftJobStatusFailed {
		return nil, false
	}
	task, exist, err := model.GetUniqueByOnlyTaskId(job.UpstreamTaskId)
	if err != nil || !exist || task == nil || task.UserId != job.UserId {
		return nil, false
	}
	now := time.Now().Unix()
	job.LastPolledAt = now
	switch task.Status {
	case model.TaskStatusSuccess:
		file, fileErr := artcraftResultMediaFile(job, task)
		if fileErr == nil && file != nil {
			job.PrimaryMediaToken = file.Token
			job.PrimaryMediaClass = file.MediaClass
			job.Status = model.ArtcraftJobStatusSucceeded
			job.CompletedAt = now
			_ = model.SaveArtcraftJob(job)
			return file, true
		}
		job.Status = model.ArtcraftJobStatusFailed
		job.FailReason = "The generated result could not be stored"
		job.CompletedAt = now
	case model.TaskStatusFailure:
		job.Status = model.ArtcraftJobStatusFailed
		job.FailReason = queueFailReason(task.FailReason)
		job.CompletedAt = now
	default:
		job.UpdatedAt = now
	}
	_ = model.SaveArtcraftJob(job)
	return nil, false
}

// artcraftResultMediaFile stores a successful task's result URL as an Artcraft
// media file and returns it.
func artcraftResultMediaFile(job *model.ArtcraftJob, task *model.Task) (*model.ArtcraftMediaFile, error) {
	resultURL := task.GetResultURL()
	if resultURL == "" {
		return nil, errors.New("empty result")
	}
	if existing, err := model.GetArtcraftMediaFileByToken(job.PrimaryMediaToken); err == nil && existing != nil {
		return existing, nil
	}
	category := artcraftInferenceCategory(job.InferencePath)
	mediaClass := artcraftMediaClassFromResult(category, resultURL)
	mediaType := artcraftMediaTypeForClass(mediaClass, resultURL)
	file := &model.ArtcraftMediaFile{
		Token:          model.NewArtcraftToken("mf_"),
		UserId:         job.UserId,
		BatchToken:     job.BatchToken,
		Filename:       artcraftSanitizeFilename(artcraftResultFilename(mediaClass)),
		MediaClass:     mediaClass,
		MediaType:      mediaType,
		OriginCategory: "generation",
		CDNUrl:         resultURL,
		Model:          job.Model,
	}
	if err := model.CreateArtcraftMediaFile(file); err != nil {
		return nil, err
	}
	return file, nil
}

func artcraftResultFilename(mediaClass string) string {
	switch mediaClass {
	case "video":
		return "output.mp4"
	case "audio":
		return "output.mp3"
	case "mesh":
		return "output.glb"
	case "splat":
		return "output.spz"
	}
	return "output.png"
}

func artcraftMediaClassFromResult(category string, resultURL string) string {
	lower := artcraftURLPath(resultURL)
	ext := path.Ext(lower)
	switch ext {
	case ".mp4", ".mov", ".webm", ".mkv":
		return "video"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac":
		return "audio"
	case ".glb", ".gltf":
		return "mesh"
	case ".spz", ".ply", ".splat":
		return "splat"
	}
	switch category {
	case "video_generation":
		return "video"
	case "audio_generation":
		return "audio"
	case "object_generation":
		return "mesh"
	case "splat_generation":
		return "splat"
	}
	if strings.HasPrefix(strings.ToLower(resultURL), "data:video/") {
		return "video"
	}
	if strings.HasPrefix(strings.ToLower(resultURL), "data:audio/") {
		return "audio"
	}
	return "image"
}

func artcraftMediaTypeForClass(mediaClass string, resultURL string) string {
	switch mediaClass {
	case "video":
		return "mp4"
	case "audio":
		return "mp3"
	case "mesh":
		return "glb"
	case "splat":
		return "spz"
	}
	lower := artcraftURLPath(resultURL)
	if strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") {
		return "jpg"
	}
	if strings.HasSuffix(lower, ".webp") {
		return "webp"
	}
	if strings.HasSuffix(lower, ".gif") {
		return "gif"
	}
	return "png"
}

// artcraftURLPath reduces a result URL or data URL to its lowercased path so
// extension checks do not trip over query strings or base64 payloads.
func artcraftURLPath(raw string) string {
	if idx := strings.IndexByte(raw, '#'); idx >= 0 {
		raw = raw[:idx]
	}
	if idx := strings.IndexByte(raw, '?'); idx >= 0 {
		raw = raw[:idx]
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:") {
		return lower
	}
	if u, err := url.Parse(lower); err == nil && u.Path != "" {
		return u.Path
	}
	return lower
}

func queueFailReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return "Generation failed"
	}
	if strings.HasPrefix(trimmed, "{") {
		if msg := artcraftErrorMessage([]byte(trimmed), http.StatusOK); msg != "" && !strings.HasPrefix(msg, "task submission failed") {
			return msg
		}
	}
	return trimmed
}

func syncArtcraftJobs(jobs []model.ArtcraftJob) {
	for i := range jobs {
		syncArtcraftJob(&jobs[i])
	}
}

// ArtcraftJobsListSession returns jobs for the current user, newest first.
func ArtcraftJobsListSession(c *gin.Context) {
	userId := c.GetInt("id")
	if pending, err := model.ListArtcraftJobsNeedingSync(userId, artcraftListPageSize); err == nil {
		syncArtcraftJobs(pending)
	}
	include := splitCSV(c.Query("include_states"))
	jobs, err := model.ListArtcraftJobs(userId, artcraftListPageSize, include)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	out := make([]gin.H, 0, len(jobs))
	for i := range jobs {
		out = append(out, artcraftJobJSON(&jobs[i]))
	}
	artcraftSuccess(c, gin.H{"jobs": out})
}

func ArtcraftJobsBatch(c *gin.Context) {
	userId := c.GetInt("id")
	if pending, err := model.ListArtcraftJobsNeedingSync(userId, artcraftListPageSize); err == nil {
		syncArtcraftJobs(pending)
	}
	include := splitCSV(c.Query("include_states"))
	jobs, err := model.ListArtcraftJobs(userId, artcraftListPageSize, include)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	out := make([]gin.H, 0, len(jobs))
	for i := range jobs {
		j := artcraftJobJSON(&jobs[i])
		out = append(out, gin.H{"job_token": j["job_token"], "state": j})
	}
	artcraftSuccess(c, gin.H{"job_states": out})
}

func ArtcraftJobGet(c *gin.Context) {
	job, err := model.GetArtcraftJobByToken(c.Param("token"))
	if err != nil || job.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Job not found")
		return
	}
	syncArtcraftJob(job)
	artcraftSuccess(c, gin.H{"state": artcraftJobJSON(job)})
}

func ArtcraftJobDelete(c *gin.Context) {
	job, err := model.GetArtcraftJobByToken(c.Param("token"))
	if err != nil || job.UserId != c.GetInt("id") {
		artcraftNotFound(c, "Job not found")
		return
	}
	if err := model.DB.Delete(job).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	artcraftSuccess(c, gin.H{})
}

// ── Generate ─────────────────────────────────────────────────────────────────

// ArtcraftGenerate accepts the Artcraft /v1/generate/* contract, stores a job,
// and submits the requested model through this site's normal relay selection,
// using the configured route mapping to pick the compatible submit protocol.
func ArtcraftGenerate(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 8<<20))
	if err != nil {
		artcraftBadRequest(c, "Unable to read the request body")
		return
	}
	modelName := extractModelName(body)
	if modelName == "" {
		modelName = c.Query("model")
	}
	if modelName == "" {
		artcraftBadRequest(c, "A model is required")
		return
	}
	if !artcraftSiteServesModel(c, modelName) {
		artcraftBadRequest(c, "Model \""+modelName+"\" is not configured on this site")
		return
	}
	userId := c.GetInt("id")
	jobToken := model.NewArtcraftToken("job_")
	job := &model.ArtcraftJob{
		JobToken:      jobToken,
		UserId:        userId,
		InferencePath: c.Request.URL.Path,
		Model:         modelName,
		Prompt:        extractPrompt(body),
		Status:        model.ArtcraftJobStatusStarted,
	}
	if err := model.CreateArtcraftJob(job); err != nil {
		common.ApiError(c, err)
		return
	}

	credential, err := artcraftUserCredential(c)
	if err != nil {
		job.Status = model.ArtcraftJobStatusFailed
		job.FailReason = err.Error()
		_ = model.SaveArtcraftJob(job)
		artcraftBadRequest(c, err.Error())
		return
	}
	taskResp, taskErr := submitArtcraftTask(c, credential, body)
	if taskErr != nil {
		job.Status = model.ArtcraftJobStatusFailed
		job.FailReason = taskErr.Error()
		_ = model.SaveArtcraftJob(job)
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   gin.H{"message": taskErr.Error(), "type": "generation_error"},
		})
		return
	}
	if taskResp == nil {
		job.Status = model.ArtcraftJobStatusFailed
		job.FailReason = "The task upstream returned an unexpected response"
		_ = model.SaveArtcraftJob(job)
		c.JSON(http.StatusBadGateway, gin.H{
			"success": false,
			"error":   gin.H{"message": job.FailReason, "type": "generation_error"},
		})
		return
	}
	if taskResp != nil && taskResp.TaskID != "" {
		job.UpstreamTaskId = taskResp.TaskID
		if taskResp.Status == "FAILURE" {
			job.Status = model.ArtcraftJobStatusFailed
			job.FailReason = taskResp.Reason
		}
		_ = model.SaveArtcraftJob(job)
	}
	artcraftSuccess(c, gin.H{
		"job_token":              jobToken,
		"job_status":             job.Status,
		"maybe_media_file_token": nil,
	})
}

func extractModelName(body []byte) string {
	var doc map[string]any
	if common.Unmarshal(body, &doc) != nil {
		return ""
	}
	if v, ok := doc["model"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func extractPrompt(body []byte) string {
	var doc map[string]any
	if common.Unmarshal(body, &doc) != nil {
		return ""
	}
	for _, key := range []string{"prompt", "text", "input"} {
		if v, ok := doc[key].(string); ok {
			return v
		}
	}
	return ""
}

// artcraftSeenVideoURLs remembers video cover/frame URLs returned along with a
// successful task, so the media can report a still preview.
var artcraftSeenVideoURLs sync.Map

// artcraftUserCredential returns a valid sk- token for the current user. Task
// routes authenticate with an API key, while Artcraft signs in with the
// dashboard access token, so a token is minted once per user.
func artcraftUserCredential(c *gin.Context) (string, error) {
	userId := c.GetInt("id")
	if userId <= 0 {
		return "", errors.New("Authentication required")
	}
	var existing model.Token
	if err := model.DB.Where("user_id = ? AND status = ?", userId, common.TokenStatusEnabled).
		Order("id").First(&existing).Error; err == nil && existing.Key != "" {
		return "sk-" + existing.Key, nil
	}
	key, err := common.GenerateRandomCharsKey(48)
	if err != nil {
		return "", err
	}
	quota, err := model.GetUserQuota(userId, true)
	if err != nil {
		return "", err
	}
	token := &model.Token{
		UserId:         userId,
		Key:            key,
		Status:         common.TokenStatusEnabled,
		Name:           "artcraft",
		CreatedTime:    time.Now().Unix(),
		AccessedTime:   time.Now().Unix(),
		ExpiredTime:    -1,
		RemainQuota:    quota,
		UnlimitedQuota: true,
	}
	if err := model.DB.Create(token).Error; err != nil {
		return "", err
	}
	return "sk-" + token.Key, nil
}

// submitArtcraftTask submits the Artcraft body through this site's ordinary
// relay router for the requested model. The route mapping only supplies the
// plugin route (submit path and params) whose protocol the body follows, so
// channel selection, billing and persistence work exactly like native tasks.
func submitArtcraftTask(c *gin.Context, credential string, body []byte) (*relaycommon.TaskInfo, error) {
	mapping, mapped := matchArtcraftRouteMapping(c.Request.URL.Path)
	if !mapped {
		return nil, errors.New("This inference path has no task plugin route. Map it in Settings → Artcraft route mappings.")
	}
	modelName := extractModelName(body)
	if modelName == "" {
		return nil, errors.New("A model is required")
	}
	if !artcraftSiteServesModel(c, modelName) {
		return nil, errors.New("Model \"" + modelName + "\" is not configured on this site")
	}
	pinned, params, err := resolveArtcraftPinnedRoute(mapping, c.Request.URL.Path)
	if err != nil {
		return nil, err
	}
	forwardBody := body

	req, err := http.NewRequestWithContext(
		c.Request.Context(),
		http.MethodPost,
		"/v1/videos",
		bytes.NewReader(forwardBody),
	)
	if err != nil {
		return nil, err
	}
	req.RequestURI = "/v1/videos"
	req.Header = c.Request.Header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Length", strconv.Itoa(len(forwardBody)))
	req.Header.Set("Authorization", "Bearer "+credential)
	req.Host = c.Request.Host
	req.Proto = "HTTP/1.1"

	counted := &artcraftCaptureWriter{header: http.Header{}}
	child := gin.CreateTestContextOnly(counted, gin.New())
	child.Request = req
	// The route params let the task plugin read the submit route it is being
	// asked for; the native model stays the one the client requested so the
	// relay selects the channel this site configured for that model.
	child.Params = append(child.Params, artcraftRouteParamList(mapping, params)...)
	child.Params = append(child.Params, gin.Param{Key: "model", Value: modelName})
	child.Set(jsplugin.ContextKeyPinnedRoute, pinned)
	if artcraftTaskDispatcher == nil {
		return nil, errors.New("The task router is not initialized")
	}
	artcraftTaskDispatcher(child)

	if counted.code == 0 {
		return nil, errors.New("The task router did not produce a response")
	}
	if counted.code >= 400 {
		return nil, errors.New(artcraftErrorMessage(counted.body.Bytes(), counted.code))
	}
	var info relaycommon.TaskInfo
	if err := common.Unmarshal(counted.body.Bytes(), &info); err != nil {
		return nil, errors.New("The task router returned an unexpected response")
	}
	return &info, nil
}

// resolveArtcraftPinnedRoute finds the plugin and native route a mapping names
// in the current plugin generation, so the request can skip path matching.
func resolveArtcraftPinnedRoute(mapping setting.ArtcraftRouteMapping, inferencePath string) (jsplugin.PinnedRoute, map[string]string, error) {
	generation := jsplugin.DefaultRegistry.Generation()
	if generation == nil {
		return jsplugin.PinnedRoute{}, nil, errors.New("The task plugin router is not ready")
	}
	plugin, ok := generation.Get(mapping.PluginKey)
	if !ok || plugin == nil {
		return jsplugin.PinnedRoute{}, nil, errors.New("The mapped task plugin \"" + mapping.PluginKey + "\" is not installed or enabled")
	}
	params := artcraftRouteParams(mapping, inferencePath)
	pluginModels := plugin.Meta.Models
	models, params := artcraftNormalizePluginModels(pluginModels, params)
	for _, binding := range jsplugin.PluginRouteBindings(plugin) {
		route := binding.Route
		if strings.ToUpper(route.Method) != http.MethodPost || route.Type != jsplugin.RouteTypeSubmit {
			continue
		}
		if len(route.Models) > 0 && !artcraftRouteAcceptsModel(route, models) {
			continue
		}
		if route.Path == mapping.RoutePath {
			return jsplugin.PinnedRoute{
				Generation: generation,
				Plugin:     plugin,
				Route:      route,
				Candidates: []jsplugin.RouteBinding{binding},
			}, params, nil
		}
	}
	return jsplugin.PinnedRoute{}, nil, errors.New("The mapped plugin \"" + mapping.PluginKey + "\" declares no submit route \"" + mapping.RoutePath + "\"")
}

// artcraftNormalizePluginModels fixes up the {model} route parameter when the
// Artcraft path names a model the plugin declares under a different separator
// (Artcraft uses nano_banana for the plugin's nano-banana).
func artcraftNormalizePluginModels(pluginModels []string, params map[string]string) ([]string, map[string]string) {
	name := params["model"]
	if name == "" {
		return pluginModels, params
	}
	for _, model := range pluginModels {
		if strings.EqualFold(model, name) {
			params["model"] = model
			return pluginModels, params
		}
	}
	underscored := strings.ReplaceAll(name, "-", "_")
	for _, model := range pluginModels {
		if strings.EqualFold(strings.ReplaceAll(model, "-", "_"), underscored) {
			params["model"] = model
			return pluginModels, params
		}
	}
	return pluginModels, params
}

func artcraftRouteAcceptsModel(route jsplugin.Route, models []string) bool {
	context := make(map[string]struct{}, len(models))
	for _, model := range models {
		context[model] = struct{}{}
	}
	for _, model := range route.Models {
		if _, ok := context[model]; ok {
			return true
		}
	}
	return false
}

// matchArtcraftRouteMapping returns the admin-configured mapping for an
// Artcraft inference path. Exact paths win; a trailing "*" matches a subtree.
func matchArtcraftRouteMapping(inferencePath string) (setting.ArtcraftRouteMapping, bool) {
	inferencePath = strings.TrimSuffix(inferencePath, "/")
	for _, mapping := range setting.GetArtcraftRouteMappings() {
		if mapping.Method != "" && mapping.Method != http.MethodPost {
			continue
		}
		if mapping.InferencePath == inferencePath {
			return mapping, true
		}
		if strings.HasSuffix(mapping.InferencePath, "*") {
			prefix := strings.TrimSuffix(mapping.InferencePath, "*")
			if strings.HasPrefix(inferencePath, prefix) {
				return mapping, true
			}
		}
	}
	return setting.ArtcraftRouteMapping{}, false
}

// artcraftRouteParams fills a plugin route's {param} / :param / *rest segments
// from the Artcraft inference path: the model is the last segment, and a
// trailing wildcard keeps the whole path.
func artcraftRouteParams(mapping setting.ArtcraftRouteMapping, inferencePath string) map[string]string {
	params := make(map[string]string)
	segments := strings.Split(strings.TrimPrefix(inferencePath, "/"), "/")
	modelName := mappedRouteModel(inferencePath)
	query := ""
	if strings.Contains(mapping.RoutePath, "?") {
		query = mapping.RoutePath[strings.Index(mapping.RoutePath, "?"):]
	}
	routePath := strings.TrimSuffix(mapping.RoutePath, query)
	for _, segment := range strings.Split(strings.TrimPrefix(routePath, "/"), "/") {
		if strings.HasPrefix(segment, "*") {
			params[segment[1:]] = strings.Join(segments, "/")
			continue
		}
		trimmed := strings.TrimPrefix(segment, ":")
		if trimmed == segment || trimmed == "" {
			continue
		}
		if trimmed == "model" && modelName != "" {
			params[trimmed] = modelName
		} else {
			params[trimmed] = mapping.PluginKey
		}
	}
	return params
}

func mappedRouteModel(inferencePath string) string {
	trimmed := strings.TrimSuffix(inferencePath, "/")
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func rewriteArtcraftBodyModel(body []byte, modelName string) []byte {
	var doc map[string]any
	if common.Unmarshal(body, &doc) != nil || doc == nil {
		return nil
	}
	doc["model"] = modelName
	if prompt := extractPrompt(body); prompt != "" {
		if _, exists := doc["prompt"]; !exists {
			doc["prompt"] = prompt
		}
	}
	rewritten, err := common.Marshal(doc)
	if err != nil {
		return nil
	}
	return rewritten
}

func artcraftRouteParamList(mapping setting.ArtcraftRouteMapping, params map[string]string) gin.Params {
	out := make(gin.Params, 0, len(params))
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, gin.Param{Key: name, Value: params[name]})
	}
	return out
}

func artcraftErrorMessage(body []byte, status int) string {
	var doc map[string]any
	if common.Unmarshal(body, &doc) == nil {
		if e, ok := doc["error"].(map[string]any); ok {
			if msg, ok := e["message"].(string); ok && msg != "" {
				return msg
			}
		}
		if msg, ok := doc["message"].(string); ok && msg != "" {
			return msg
		}
	}
	return "task submission failed with status " + strconv.Itoa(status)
}

type artcraftCaptureWriter struct {
	gin.ResponseWriter
	header http.Header
	body   bytes.Buffer
	code   int
}

func (w *artcraftCaptureWriter) Header() http.Header { return w.header }

func (w *artcraftCaptureWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

func (w *artcraftCaptureWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(p)
}

func (w *artcraftCaptureWriter) WriteHeaderNow()                   {}
func (w *artcraftCaptureWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *artcraftCaptureWriter) Status() int                       { return w.code }
func (w *artcraftCaptureWriter) Size() int                         { return w.body.Len() }
func (w *artcraftCaptureWriter) Written() bool                     { return w.code != 0 }
func (w *artcraftCaptureWriter) Flush()                            {}

var _ = gorm.ErrRecordNotFound
var _ = constant.ChannelTypeTaskPlugin
var _ = time.Now
