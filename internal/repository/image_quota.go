package repository

import (
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ShanghaiZone 固定东八区，避免 scratch 容器缺少 tzdata 文件导致 LoadLocation 失败。
var ShanghaiZone = time.FixedZone("Asia/Shanghai", 8*3600)

func ShanghaiDay(t time.Time) string {
	return t.In(ShanghaiZone).Format("2006-01-02")
}

func NextShanghaiMidnightUnix(t time.Time) int64 {
	local := t.In(ShanghaiZone)
	next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, ShanghaiZone)
	return next.Unix()
}

type ImageSelectFilter struct {
	Routes      []string
	Plans       []string
	NeedUpload  bool
	DailyLimit  int
	NowUnix     int64
	Today       string
	ExcludedIDs []int64
}

func (f ImageSelectFilter) normalized() ImageSelectFilter {
	if f.NowUnix == 0 {
		now := time.Now().UTC()
		f.NowUnix = now.Unix()
		if f.Today == "" {
			f.Today = ShanghaiDay(now)
		}
	} else if f.Today == "" {
		f.Today = ShanghaiDay(time.Unix(f.NowUnix, 0).UTC())
	}
	return f
}

func (f ImageSelectFilter) webRoute() bool {
	return len(f.Routes) == 0 || slices.Contains(f.Routes, "web")
}

func (f ImageSelectFilter) codexRoute() bool {
	return len(f.Routes) == 0 || slices.Contains(f.Routes, "codex")
}

// HasRestriction 判断筛选条件是否对套餐或线路施加了限制（非无限制全池访问）。
func (f ImageSelectFilter) HasRestriction() bool {
	return len(f.Plans) > 0 || !f.webRoute()
}

func (f ImageSelectFilter) accountUsesUpload(isCodex bool) bool {
	return f.NeedUpload && !(isCodex && f.codexRoute())
}

// ImageLease 表示一次原子抢占得到的生图租约及抢占瞬间的冷却快照。
type ImageLease struct {
	AccountID          int64
	Email              string
	AccessToken        string
	AccountIDHeader    string
	Proxy              string
	Type               string
	IsCodex            bool
	UsesUpload         bool
	ImageProbing       bool
	UploadProbing      bool
	SnapImageCooldown  int64
	SnapUploadCooldown int64
	AcquiredAt         int64
}

type ImageOutcomeKind int

const (
	ImageOutcomeReleaseOnly ImageOutcomeKind = iota
	ImageOutcomeSuccess
	ImageOutcomeFail
	ImageOutcomeImageCooldown
	ImageOutcomeUploadCooldown
)

type ImageOutcome struct {
	Kind            ImageOutcomeKind
	CooldownUntil   int64           // UTC unix seconds; 0 表示按 DefaultBackoffs 与 streak 计算
	DefaultBackoffs []time.Duration // CooldownUntil==0 时使用的阶梯退避
	Reason          string
	Now             time.Time
}

// eligibleImageAccounts 是 AcquireImageAccount / ImageAccountAvailable / ImageCapacity 唯一共享的资格条件构造器。
func eligibleImageAccounts(db *gorm.DB, filter ImageSelectFilter) *gorm.DB {
	filter = filter.normalized()
	q := db.Where("status = ? AND image_cooldown_until <= ?", "正常", filter.NowUnix)
	if !filter.webRoute() {
		q = q.Where("is_codex = ?", true)
	}
	if len(filter.Plans) > 0 {
		q = q.Where("type IN ?", filter.Plans)
	}
	if len(filter.ExcludedIDs) > 0 {
		q = q.Where("id NOT IN ?", filter.ExcludedIDs)
	}
	if filter.NeedUpload {
		if filter.codexRoute() {
			q = q.Where("(is_codex = ? OR upload_cooldown_until <= ?)", true, filter.NowUnix)
		} else {
			q = q.Where("upload_cooldown_until <= ?", filter.NowUnix)
		}
	}
	if filter.DailyLimit > 0 {
		q = q.Where("(COALESCE(daily_image_date, '') <> ? OR daily_image_count < ?)", filter.Today, filter.DailyLimit)
	}
	return q
}

// AcquireImageAccount 在事务外筛选候选号，再以单条带完整条件与 CAS 冷却快照的原子 UPDATE 抢占槽位，
// 避免 SQLite DEFERRED 读升级写锁触发 SQLITE_BUSY，同时严格保证过期探活仅允许单并发进入。
func (r *Repository) AcquireImageAccount(ctx context.Context, filter ImageSelectFilter, concurrency int) (ImageLease, bool, error) {
	filter = filter.normalized()
	concurrency = max(1, concurrency)

	var candidates []struct {
		ID                  int64
		IsCodex             bool
		ImageCooldownUntil  int64
		UploadCooldownUntil int64
	}
	db := eligibleImageAccounts(r.db.WithContext(ctx).Model(&Account{}), filter)
	if err := db.Select("id", "is_codex", "image_cooldown_until", "upload_cooldown_until").
		Order("image_inflight ASC, COALESCE(last_used_at, '') ASC, id ASC").
		Limit(100).
		Find(&candidates).Error; err != nil {
		return ImageLease{}, false, err
	}

	nowStr := time.Unix(filter.NowUnix, 0).UTC().Format(time.RFC3339)
	for _, c := range candidates {
		usesUpload := filter.accountUsesUpload(c.IsCodex)
		imgProbing := c.ImageCooldownUntil > 0
		upProbing := usesUpload && c.UploadCooldownUntil > 0

		claim := eligibleImageAccounts(r.db.WithContext(ctx).Model(&Account{}), filter).
			Where("id = ? AND image_cooldown_until = ? AND upload_cooldown_until = ?", c.ID, c.ImageCooldownUntil, c.UploadCooldownUntil)

		if imgProbing {
			claim = claim.Where("image_inflight = 0")
		} else {
			claim = claim.Where("image_inflight < ?", concurrency)
		}
		if upProbing {
			claim = claim.Where("upload_inflight = 0")
		}
		if filter.DailyLimit > 0 {
			claim = claim.Where("(COALESCE(daily_image_date, '') <> ? OR daily_image_count + image_inflight < ?)", filter.Today, filter.DailyLimit)
		}

		updates := map[string]any{
			"image_inflight": gorm.Expr("image_inflight + 1"),
			"last_used_at":   nowStr,
		}
		if usesUpload {
			updates["upload_inflight"] = gorm.Expr("upload_inflight + 1")
		}

		result := claim.Updates(updates)
		if result.Error != nil {
			return ImageLease{}, false, result.Error
		}
		if result.RowsAffected == 0 {
			continue
		}

		item, err := r.AccountByID(ctx, c.ID)
		if err != nil {
			_, _ = r.FinishImageLease(context.WithoutCancel(ctx), ImageLease{
				AccountID:  c.ID,
				UsesUpload: usesUpload,
			}, ImageOutcome{Kind: ImageOutcomeReleaseOnly})
			return ImageLease{}, false, err
		}
		email := ""
		if item.Email != nil {
			email = *item.Email
		}
		return ImageLease{
			AccountID:          item.ID,
			Email:              email,
			AccessToken:        item.AccessToken,
			AccountIDHeader:    item.AccountID,
			Proxy:              item.Proxy,
			Type:               item.Type,
			IsCodex:            item.IsCodex,
			UsesUpload:         usesUpload,
			ImageProbing:       imgProbing,
			UploadProbing:      upProbing,
			SnapImageCooldown:  c.ImageCooldownUntil,
			SnapUploadCooldown: c.UploadCooldownUntil,
			AcquiredAt:         filter.NowUnix,
		}, true, nil
	}
	return ImageLease{}, false, nil
}

// ImageAccountAvailable 判断是否还有未排除且满足冷却/线路/套餐/日上限资格的账号（含当前满并发但可等待的账号）。
func (r *Repository) ImageAccountAvailable(ctx context.Context, filter ImageSelectFilter) (bool, error) {
	filter = filter.normalized()
	var count int64
	if err := eligibleImageAccounts(r.db.WithContext(ctx).Model(&Account{}), filter).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// HasAuthorizedImageAccount 判断号池中是否存在至少一个满足指定线路与套餐条件的正常账号
//（不考虑冷却、日上限与单次已排除列表），用于区分「无匹配授权账号」与「匹配账号均在冷却/达日上限」。
func (r *Repository) HasAuthorizedImageAccount(ctx context.Context, filter ImageSelectFilter) (bool, error) {
	q := r.db.WithContext(ctx).Model(&Account{}).Where("status = ?", "正常")
	if !filter.webRoute() {
		q = q.Where("is_codex = ?", true)
	}
	if len(filter.Plans) > 0 {
		q = q.Where("type IN ?", filter.Plans)
	}
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// ImageCapacity 计算当前可立即承接生图的总并发容量（健康账号按 per 计算，过期探活账号按 1 计算）。
// 数据库异常时显式返回 error，绝不伪装成 0 容量。
func (r *Repository) ImageCapacity(ctx context.Context, filter ImageSelectFilter, per int) (int, error) {
	filter = filter.normalized()
	per = max(1, per)
	var rows []struct {
		IsCodex             bool
		ImageCooldownUntil  int64
		UploadCooldownUntil int64
		DailyImageDate      string
		DailyImageCount     int
	}
	if err := eligibleImageAccounts(r.db.WithContext(ctx).Model(&Account{}), filter).
		Select("is_codex", "image_cooldown_until", "upload_cooldown_until", "daily_image_date", "daily_image_count").
		Find(&rows).Error; err != nil {
		return 0, err
	}
	total := 0
	for _, row := range rows {
		usesUpload := filter.accountUsesUpload(row.IsCodex)
		isProbing := row.ImageCooldownUntil > 0 || (usesUpload && row.UploadCooldownUntil > 0)
		capPerAccount := per
		if isProbing {
			capPerAccount = 1
		}
		if filter.DailyLimit > 0 {
			used := 0
			if row.DailyImageDate == filter.Today {
				used = row.DailyImageCount
			}
			rem := filter.DailyLimit - used
			if rem < capPerAccount {
				capPerAccount = rem
			}
		}
		if capPerAccount > 0 {
			total += capPerAccount
		}
	}
	return total, nil
}

// EarliestImageRecovery 计算所有匹配线路与套餐的正常账号中，最早可恢复生图的剩余秒数：
// 单账号恢复时刻 = MAX(生图冷却截止, 适用上传冷却截止, 适用每日上限重置时刻)；
// 全池恢复时刻   = MIN(各账号恢复时刻)。
func (r *Repository) EarliestImageRecovery(ctx context.Context, filter ImageSelectFilter) (int64, error) {
	filter = filter.normalized()
	q := r.db.WithContext(ctx).Model(&Account{}).Where("status = ?", "正常")
	if !filter.webRoute() {
		q = q.Where("is_codex = ?", true)
	}
	if len(filter.Plans) > 0 {
		q = q.Where("type IN ?", filter.Plans)
	}
	var rows []struct {
		IsCodex             bool
		ImageCooldownUntil  int64
		UploadCooldownUntil int64
		DailyImageDate      string
		DailyImageCount     int
	}
	if err := q.Select("is_codex", "image_cooldown_until", "upload_cooldown_until", "daily_image_date", "daily_image_count").Find(&rows).Error; err != nil {
		return 0, err
	}
	var earliest int64
	midnight := NextShanghaiMidnightUnix(time.Unix(filter.NowUnix, 0).UTC())
	for _, row := range rows {
		readyAt := filter.NowUnix
		if row.ImageCooldownUntil > readyAt {
			readyAt = row.ImageCooldownUntil
		}
		if filter.accountUsesUpload(row.IsCodex) && row.UploadCooldownUntil > readyAt {
			readyAt = row.UploadCooldownUntil
		}
		if filter.DailyLimit > 0 && row.DailyImageDate == filter.Today && row.DailyImageCount >= filter.DailyLimit {
			if midnight > readyAt {
				readyAt = midnight
			}
		}
		if readyAt > filter.NowUnix {
			if earliest == 0 || readyAt < earliest {
				earliest = readyAt
			}
		}
	}
	if earliest <= filter.NowUnix {
		return 0, nil
	}
	return max(int64(1), earliest-filter.NowUnix), nil
}

// FinishImageLease 原子释放租约并按抢占快照结算结果（先写后读避免 SQLite DEFERRED 锁升级）：
// - 普通在途成功绝不清除并发兄弟刚写入的新冷却；
// - 仅当本次是对应维度的探活请求且 DB 冷却时间戳仍等于抢占快照时，才清零该维度冷却与连败。
func (r *Repository) FinishImageLease(ctx context.Context, lease ImageLease, outcome ImageOutcome) (Account, error) {
	if outcome.Now.IsZero() {
		outcome.Now = time.Now().UTC()
	}
	nowUnix := outcome.Now.Unix()
	nowStr := outcome.Now.UTC().Format(time.RFC3339)

	var a Account
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		dec := map[string]any{
			"image_inflight": gorm.Expr("CASE WHEN image_inflight > 0 THEN image_inflight - 1 ELSE 0 END"),
		}
		if lease.UsesUpload {
			dec["upload_inflight"] = gorm.Expr("CASE WHEN upload_inflight > 0 THEN upload_inflight - 1 ELSE 0 END")
		}
		res := tx.Model(&Account{}).Where("id = ? AND image_inflight > 0", lease.AccountID).Updates(dec)
		if res.Error != nil {
			return res.Error
		}
		if err := tx.Where("id = ?", lease.AccountID).First(&a).Error; err != nil {
			return err
		}
		if res.RowsAffected == 0 {
			return nil
		}

		switch outcome.Kind {
		case ImageOutcomeReleaseOnly:
			return nil

		case ImageOutcomeSuccess:
			a.Success++
			a.LastUsedAt = &nowStr
			today := ShanghaiDay(outcome.Now)
			if a.DailyImageDate == today {
				a.DailyImageCount++
			} else {
				a.DailyImageDate = today
				a.DailyImageCount = 1
			}
			// 仅当本次是探活且冷却快照未被覆盖时清零冷却；在途并发成功绝不冲掉兄弟刚写入的新冷却。
			if lease.ImageProbing && a.ImageCooldownUntil == lease.SnapImageCooldown {
				a.ImageCooldownUntil = 0
				a.ImageCooldownStreak = 0
			} else if a.ImageCooldownUntil == 0 {
				a.ImageCooldownStreak = 0
			}
			if lease.UsesUpload {
				if lease.UploadProbing && a.UploadCooldownUntil == lease.SnapUploadCooldown {
					a.UploadCooldownUntil = 0
					a.UploadCooldownStreak = 0
				} else if a.UploadCooldownUntil == 0 {
					a.UploadCooldownStreak = 0
				}
			}
			if a.ImageCooldownUntil == 0 && a.UploadCooldownUntil == 0 {
				a.CooldownReason = nil
			}

		case ImageOutcomeImageCooldown:
			a.Fail++
			a.LastUsedAt = &nowStr
			// 按冷却窗口去重连败次数，避免同一批在途并发请求同时撞 429 瞬间把退避顶满。
			if a.ImageCooldownUntil == 0 || a.ImageCooldownUntil <= lease.AcquiredAt {
				a.ImageCooldownStreak++
			}
			until := outcome.CooldownUntil
			if until <= nowUnix {
				until = nowUnix + int64(pickBackoff(outcome.DefaultBackoffs, a.ImageCooldownStreak, 5*time.Minute).Seconds())
			}
			if until > a.ImageCooldownUntil {
				a.ImageCooldownUntil = until
			}
			if reason := truncateReason(outcome.Reason); reason != "" {
				a.CooldownReason = &reason
			}

		case ImageOutcomeUploadCooldown:
			a.Fail++
			a.LastUsedAt = &nowStr
			if a.UploadCooldownUntil == 0 || a.UploadCooldownUntil <= lease.AcquiredAt {
				a.UploadCooldownStreak++
			}
			until := outcome.CooldownUntil
			if until <= nowUnix {
				until = nowUnix + int64(pickBackoff(outcome.DefaultBackoffs, a.UploadCooldownStreak, 5*time.Minute).Seconds())
			}
			if until > a.UploadCooldownUntil {
				a.UploadCooldownUntil = until
			}
			if reason := truncateReason(outcome.Reason); reason != "" {
				a.CooldownReason = &reason
			}

		case ImageOutcomeFail:
			a.Fail++
			a.LastUsedAt = &nowStr
			// 探活期若遇普通网络/上游瞬时失败，增加 15 秒探活抖动防止紧循环空转，同时保留待探活语义。
			const probeJitterSecs = 15
			if lease.ImageProbing && a.ImageCooldownUntil == lease.SnapImageCooldown {
				a.ImageCooldownUntil = nowUnix + probeJitterSecs
			}
			if lease.UploadProbing && a.UploadCooldownUntil == lease.SnapUploadCooldown {
				a.UploadCooldownUntil = nowUnix + probeJitterSecs
			}
		}

		return tx.Model(&a).Select(
			"success", "fail", "last_used_at",
			"daily_image_date", "daily_image_count",
			"image_cooldown_until", "upload_cooldown_until",
			"cooldown_reason", "image_cooldown_streak", "upload_cooldown_streak",
		).Updates(&a).Error
	})
	return a, err
}

// RecordAccountHealthCheck 供手动刷新/导入检查调用：更新认证健康状态与订阅类型，
// 绝不因上游失真的 120 计数覆盖正在生效的运行时冷却或锁死账号。
func (r *Repository) RecordAccountHealthCheck(ctx context.Context, id int64, planType string, accountID string, upstreamRemaining int, resetAfter string) (Account, error) {
	var a Account
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Account{}).Where("id = ?", id).Update("last_error", nil).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", id).First(&a).Error; err != nil {
			return err
		}
		updates := map[string]any{"last_error": nil}
		if a.Status == "异常" || a.Status == "限流" {
			updates["status"] = "正常"
		}
		if planType != "" {
			updates["type"] = strings.ToLower(strings.TrimSpace(planType))
		}
		if accountID != "" && a.AccountID == "" {
			updates["account_id"] = strings.TrimSpace(accountID)
		}
		if upstreamRemaining > 0 {
			updates["quota"] = upstreamRemaining
			updates["remaining"] = upstreamRemaining
		}
		if resetAfter != "" {
			updates["reset_after"] = resetAfter
		}
		if err := tx.Model(&a).Updates(updates).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).First(&a).Error
	})
	return a, err
}

func pickBackoff(steps []time.Duration, streak int, fallback time.Duration) time.Duration {
	if len(steps) == 0 {
		return fallback
	}
	idx := streak - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	return steps[idx]
}

func truncateReason(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 240 {
		return s
	}
	runes := []rune(s)
	if len(runes) > 120 {
		return string(runes[:120])
	}
	return s[:240]
}
