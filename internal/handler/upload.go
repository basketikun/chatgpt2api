package handler

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type UploadHandler struct {
	service *service.UploadService
}

func NewUploadHandler(service *service.UploadService) *UploadHandler {
	return &UploadHandler{service: service}
}

func (h *UploadHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.POST("/uploads", h.upload)
	router.GET("/uploads/*name", h.get)
}

func (h *UploadHandler) upload(c *gin.Context) {
	header, err := c.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(c, http.StatusRequestEntityTooLarge, service.ErrUploadTooLarge)
			return
		}
		header, err = c.FormFile("image")
		if err != nil {
			if errors.As(err, &maxErr) {
				writeError(c, http.StatusRequestEntityTooLarge, service.ErrUploadTooLarge)
				return
			}
			writeError(c, http.StatusBadRequest, errors.New("请上传图片文件"))
			return
		}
	}
	if header.Size > service.MaxReferenceImageBytes {
		writeError(c, http.StatusRequestEntityTooLarge, service.ErrUploadTooLarge)
		return
	}
	file, err := header.Open()
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, service.MaxReferenceImageBytes+1))
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	item, err := h.service.Save(identity(c).ID, data)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrUploadTooLarge):
			writeError(c, http.StatusRequestEntityTooLarge, err)
		case errors.Is(err, service.ErrEmptyUpload), errors.Is(err, service.ErrInvalidImage):
			writeError(c, http.StatusBadRequest, err)
		case errors.Is(err, service.ErrUnauthorized):
			writeError(c, http.StatusUnauthorized, err)
		default:
			writeError(c, http.StatusInternalServerError, err)
		}
		return
	}
	c.JSON(http.StatusOK, item)
}

func (h *UploadHandler) get(c *gin.Context) {
	name := strings.TrimPrefix(c.Param("name"), "/")
	path, contentType, err := h.service.Path(identity(c).ID, name)
	if err != nil {
		if errors.Is(err, service.ErrUnauthorized) {
			writeError(c, http.StatusUnauthorized, err)
			return
		}
		if errors.Is(err, repository.ErrNotFound) || errors.Is(err, service.ErrInvalidUploadName) {
			writeError(c, http.StatusNotFound, errors.New("图片不存在"))
			return
		}
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(c, http.StatusNotFound, errors.New("图片不存在"))
			return
		}
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		writeError(c, http.StatusNotFound, errors.New("图片不存在"))
		return
	}
	c.Header("Content-Type", contentType)
	c.Header("Cache-Control", "private, max-age=31536000, immutable")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Vary", "Authorization")
	http.ServeContent(c.Writer, c.Request, name, info.ModTime(), file)
}
