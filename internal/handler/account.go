package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/gin-gonic/gin"
)

type AccountHandler struct{ service *service.AccountService }

func NewAccountHandler(service *service.AccountService) *AccountHandler {
	return &AccountHandler{service: service}
}

func (h *AccountHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/accounts", h.list)
	router.GET("/accounts/summary", h.summary)
	router.POST("/accounts", h.add)
	router.DELETE("/accounts", h.delete)
	router.POST("/accounts/update", h.update)
	router.POST("/accounts/quota/refresh", h.refreshQuota)
	router.POST("/accounts/cooldown/clear", h.clearCooldown)
	router.POST("/accounts/memory/query", h.queryMemory)
	router.POST("/accounts/memory/update", h.updateMemory)
	router.POST("/accounts/conversations/clear", h.clearConversations)
}

func (h *AccountHandler) list(c *gin.Context) {
	page, pageSize := intQuery(c.Query("page"), 1), intQuery(c.Query("page_size"), 10)
	items, total, types, err := h.service.List(c.Request.Context(), page, pageSize, c.Query("query"), c.Query("type"), c.Query("status"))
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	now := time.Now().UTC()
	dailyLimit := h.service.DailyLimit()
	responses := make([]AccountResponse, 0, len(items))
	for _, item := range items {
		responses = append(responses, toAccountResponse(item, dailyLimit, now))
	}
	c.JSON(http.StatusOK, gin.H{"items": responses, "total": total, "page": page, "page_size": pageSize, "types": types})
}

func (h *AccountHandler) summary(c *gin.Context) {
	result, err := h.service.Summary(c.Request.Context())
	writeResult(c, result, err)
}

func (h *AccountHandler) add(c *gin.Context) {
	var body []AccountRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("账号数据格式不正确"))
		return
	}
	items := make([]repository.Account, 0, len(body))
	for _, item := range body {
		items = append(items, accountFromRequest(item))
	}
	added, skipped, refreshed, failures, err := h.service.Add(c.Request.Context(), items)
	writeResult(c, gin.H{"added": added, "skipped": skipped, "refreshed": refreshed, "errors": failures}, err)
}

func (h *AccountHandler) delete(c *gin.Context) {
	var body DeleteAccountsRequest
	if err := c.ShouldBindJSON(&body); err != nil || len(body.Tokens) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("请选择要删除的账号"))
		return
	}
	removed, err := h.service.Delete(c.Request.Context(), body.Tokens)
	writeResult(c, gin.H{"removed": removed}, err)
}

func (h *AccountHandler) update(c *gin.Context) {
	var body UpdateAccountRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请选择要修改的账号"))
		return
	}
	values := map[string]any{}
	if body.Type != nil {
		values["type"] = *body.Type
	}
	if body.Status != nil {
		if *body.Status == "限流" {
			writeError(c, http.StatusBadRequest, errors.New("限流由上游反馈自动管理，手动状态仅支持 正常 / 异常 / 禁用"))
			return
		}
		values["status"] = *body.Status
	}
	if body.Quota != nil {
		if *body.Quota < 0 {
			writeError(c, http.StatusBadRequest, errors.New("额度不能为负数"))
			return
		}
		values["quota"] = *body.Quota
	}
	if body.Proxy != nil {
		values["proxy"] = *body.Proxy
	}
	if len(values) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("还没有检测到改动，请修改后再保存"))
		return
	}
	item, err := h.service.Update(c.Request.Context(), body.AccessToken, values)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeResult(c, nil, err)
		return
	}
	items, _, _, err := h.service.List(c.Request.Context(), 1, 1000000, "", "", "")
	now := time.Now().UTC()
	dailyLimit := h.service.DailyLimit()
	responses := make([]AccountResponse, 0, len(items))
	for _, account := range items {
		responses = append(responses, toAccountResponse(account, dailyLimit, now))
	}
	writeResult(c, gin.H{"item": toAccountResponse(item, dailyLimit, now), "items": responses}, err)
}

func (h *AccountHandler) refreshQuota(c *gin.Context) {
	var body AccountQuotaRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请选择要查询额度的账号"))
		return
	}
	item, err := h.service.RefreshQuota(c.Request.Context(), body.AccessToken)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeResult(c, nil, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"item": toAccountResponse(item, h.service.DailyLimit(), time.Now().UTC())})
}

func (h *AccountHandler) clearCooldown(c *gin.Context) {
	var body AccountQuotaRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请选择要解除冷却的账号"))
		return
	}
	item, err := h.service.ClearCooldown(c.Request.Context(), body.AccessToken)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeResult(c, nil, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"item": toAccountResponse(item, h.service.DailyLimit(), time.Now().UTC())})
}

func (h *AccountHandler) queryMemory(c *gin.Context) {
	var body AccountQuotaRequest
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.AccessToken) == "" {
		writeError(c, http.StatusBadRequest, errors.New("请选择要查询记忆状态的账号"))
		return
	}
	settings, item, err := h.service.QueryMemory(c.Request.Context(), strings.TrimSpace(body.AccessToken))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusInternalServerError, accountActionError(err))
		return
	}
	resp := gin.H{
		"memory_enabled": settings.MemoryEnabled,
		"item":           toAccountResponse(item, h.service.DailyLimit(), time.Now().UTC()),
	}
	if settings.MemoryOptedOut != nil {
		resp["memory_opted_out"] = *settings.MemoryOptedOut
	}
	c.JSON(http.StatusOK, resp)
}

func (h *AccountHandler) updateMemory(c *gin.Context) {
	var body AccountMemoryUpdateRequest
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.AccessToken) == "" {
		writeError(c, http.StatusBadRequest, errors.New("请选择要调整记忆开关的账号"))
		return
	}
	if body.Enabled == nil {
		writeError(c, http.StatusBadRequest, errors.New("请指定要设置的记忆开关状态"))
		return
	}
	settings, item, err := h.service.SetMemoryEnabled(c.Request.Context(), strings.TrimSpace(body.AccessToken), *body.Enabled)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusInternalServerError, accountActionError(err))
		return
	}
	resp := gin.H{
		"memory_enabled": settings.MemoryEnabled,
		"item":           toAccountResponse(item, h.service.DailyLimit(), time.Now().UTC()),
	}
	if settings.MemoryOptedOut != nil {
		resp["memory_opted_out"] = *settings.MemoryOptedOut
	}
	c.JSON(http.StatusOK, resp)
}

func (h *AccountHandler) clearConversations(c *gin.Context) {
	var body AccountQuotaRequest
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.AccessToken) == "" {
		writeError(c, http.StatusBadRequest, errors.New("请选择要清空聊天记录的账号"))
		return
	}
	item, err := h.service.ClearConversations(c.Request.Context(), strings.TrimSpace(body.AccessToken))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusInternalServerError, accountActionError(err))
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"cleared": true,
		"item":    toAccountResponse(item, h.service.DailyLimit(), time.Now().UTC()),
	})
}

func accountActionError(err error) error {
	if errors.Is(err, chatgpt.ErrTokenInvalidated) {
		return errors.New("账号令牌已失效，请重新登录或导入凭证")
	}
	return err
}

func accountFromRequest(r AccountRequest) repository.Account {
	return repository.Account{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, IDToken: r.IDToken, Email: r.Email, UserID: r.UserID, AccountID: r.AccountID, Type: r.Type, IsCodex: r.IsCodex, Status: r.Status, Quota: r.Quota, Proxy: r.Proxy, Remaining: r.Remaining, ResetAfter: r.ResetAfter, Success: r.Success, Fail: r.Fail, LastUsedAt: r.LastUsedAt, LastRefreshAt: r.LastRefreshAt, LastError: r.LastError, CreatedAt: r.CreatedAt}
}

func unixToRFC3339Ptr(ts int64, nowUnix int64) *string {
	if ts <= nowUnix || ts <= 1 {
		return nil
	}
	s := time.Unix(ts, 0).UTC().Format(time.RFC3339)
	return &s
}

func toAccountResponse(item repository.Account, dailyLimit int, now time.Time) AccountResponse {
	effectiveStatus, cooldownKind := item.EffectiveStatus(dailyLimit, now)
	nowUnix := now.Unix()
	todayCount := item.TodayImageCount(now)
	todayDate := repository.ShanghaiDay(now)
	return AccountResponse{
		AccountRequest: AccountRequest{
			AccessToken:   item.AccessToken,
			RefreshToken:  item.RefreshToken,
			IDToken:       item.IDToken,
			Email:         item.Email,
			UserID:        item.UserID,
			AccountID:     item.AccountID,
			Type:          item.Type,
			IsCodex:       item.IsCodex,
			Status:        item.Status,
			Quota:         item.Quota,
			Proxy:         item.Proxy,
			Remaining:     item.Remaining,
			ResetAfter:    item.ResetAfter,
			Success:       item.Success,
			Fail:          item.Fail,
			LastUsedAt:    item.LastUsedAt,
			LastRefreshAt: item.LastRefreshAt,
			LastError:     item.LastError,
			CreatedAt:     item.CreatedAt,
		},
		ImageInflight:       item.ImageInflight,
		UploadInflight:      item.UploadInflight,
		EffectiveStatus:     effectiveStatus,
		CooldownKind:        cooldownKind,
		ImageCooldownUntil:  unixToRFC3339Ptr(item.ImageCooldownUntil, nowUnix),
		UploadCooldownUntil: unixToRFC3339Ptr(item.UploadCooldownUntil, nowUnix),
		CooldownReason:      item.CooldownReason,
		DailyImageCount:     todayCount,
		DailyImageDate:      todayDate,
		DailyImageLimit:     dailyLimit,
	}
}

func intQuery(value string, fallback int) int {
	if value == "" {
		return fallback
	}
	result, err := strconv.Atoi(value)
	if err != nil || result < 1 {
		return fallback
	}
	return result
}

// AccountRequest is the payload used to import or create an account.
type AccountRequest struct {
	AccessToken   string  `json:"access_token" binding:"required"`
	RefreshToken  string  `json:"refresh_token"`
	IDToken       string  `json:"id_token"`
	Email         *string `json:"email"`
	UserID        *string `json:"user_id"`
	AccountID     string  `json:"account_id"`
	Type          string  `json:"type"`
	IsCodex       bool    `json:"is_codex"`
	Status        string  `json:"status"`
	Quota         int     `json:"quota"`
	Proxy         string  `json:"proxy"`
	Remaining     int     `json:"remaining"`
	ResetAfter    *string `json:"reset_after"`
	Success       int     `json:"success"`
	Fail          int     `json:"fail"`
	LastUsedAt    *string `json:"last_used_at"`
	LastRefreshAt *string `json:"last_refresh_at"`
	LastError     *string `json:"last_error"`
	CreatedAt     string  `json:"created_at"`
}

// AccountResponse is the account representation returned by the API.
type AccountResponse struct {
	AccountRequest
	ImageInflight       int     `json:"image_inflight"`
	UploadInflight      int     `json:"upload_inflight"`
	EffectiveStatus     string  `json:"effective_status"`
	CooldownKind        string  `json:"cooldown_kind"`
	ImageCooldownUntil  *string `json:"image_cooldown_until"`
	UploadCooldownUntil *string `json:"upload_cooldown_until"`
	CooldownReason      *string `json:"cooldown_reason"`
	DailyImageCount     int     `json:"daily_image_count"`
	DailyImageDate      string  `json:"daily_image_date"`
	DailyImageLimit     int     `json:"daily_image_limit"`
}

// DeleteAccountsRequest contains the access tokens of accounts to remove.
type DeleteAccountsRequest struct {
	Tokens []string `json:"tokens" binding:"required"`
}

type AccountQuotaRequest struct {
	AccessToken string `json:"access_token" binding:"required"`
}

// AccountMemoryUpdateRequest contains target account and desired memory switch state.
type AccountMemoryUpdateRequest struct {
	AccessToken string `json:"access_token" binding:"required"`
	Enabled     *bool  `json:"enabled"`
}

// UpdateAccountRequest contains editable account fields.
type UpdateAccountRequest struct {
	AccessToken string  `json:"access_token" binding:"required"`
	Type        *string `json:"type"`
	Status      *string `json:"status"`
	Quota       *int    `json:"quota"`
	Proxy       *string `json:"proxy"`
}
