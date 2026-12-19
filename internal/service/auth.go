package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

var ErrUnauthorized = errors.New("密钥无效或已失效，请重新登录")

const maxPlanColumnLength = 1024

var planIdentifierPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var defaultPlanOptions = []string{
	"free",
	"plus",
	"team",
	"pro",
	"self_serve_business_prolite",
}

// NormalizePlans 规范化并校验密钥订阅等级列表（去空格、转小写、去重保序），
// 每项须符合合法套餐标识格式，拒绝空串、含逗号、非法字符或超长标识。
func NormalizePlans(plans []string) ([]string, error) {
	if len(plans) == 0 {
		return nil, errors.New("请至少选择一个订阅等级")
	}
	result := make([]string, 0, len(plans))
	seen := make(map[string]bool, len(plans))
	for _, raw := range plans {
		value := strings.ToLower(strings.TrimSpace(raw))
		if !planIdentifierPattern.MatchString(value) {
			return nil, fmt.Errorf("订阅等级格式不正确: %q", raw)
		}
		if seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	if len(result) == 0 {
		return nil, errors.New("请至少选择一个订阅等级")
	}
	if len(strings.Join(result, ",")) > maxPlanColumnLength {
		return nil, errors.New("订阅等级配置过长")
	}
	return result, nil
}

// NormalizeRoutes 规范化并校验线路列表（仅支持 web / codex，去重保序）。
func NormalizeRoutes(routes []string) ([]string, error) {
	if len(routes) == 0 {
		return nil, errors.New("请至少选择一条线路")
	}
	result := make([]string, 0, len(routes))
	seen := make(map[string]bool, len(routes))
	for _, raw := range routes {
		value := strings.ToLower(strings.TrimSpace(raw))
		if value != "web" && value != "codex" {
			return nil, fmt.Errorf("不支持的线路: %q", raw)
		}
		if seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result, nil
}

// SplitPlans 将数据库中逗号分隔的订阅等级字符串解析为去重保序的规范切片。
func SplitPlans(raw string) []string {
	parts := strings.Split(raw, ",")
	result := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		value := strings.ToLower(strings.TrimSpace(part))
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

// SplitRoutes 将数据库中逗号分隔的线路字符串解析为去重保序的规范切片。
func SplitRoutes(raw string) []string {
	parts := strings.Split(raw, ",")
	result := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		value := strings.ToLower(strings.TrimSpace(part))
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

type Identity struct {
	ID    string
	Name  string
	Role  string
	Plans  []string
	Routes []string
}

type AuthService struct {
	repo     *repository.Repository
	adminKey string
	mu       sync.RWMutex
	keys     map[string]cachedKey
}

type cachedKey struct {
	item      repository.APIKey
	expiresAt time.Time
}

func NewAuthService(repo *repository.Repository, adminKey string) *AuthService {
	return &AuthService{repo: repo, adminKey: adminKey, keys: map[string]cachedKey{}}
}

func (s *AuthService) apiKey(ctx context.Context, key string) (repository.APIKey, error) {
	s.mu.RLock()
	cached, ok := s.keys[key]
	s.mu.RUnlock()
	if ok && time.Now().Before(cached.expiresAt) {
		return cached.item, nil
	}
	item, err := s.repo.APIKeyByValue(ctx, key)
	if err != nil {
		return item, err
	}
	s.mu.Lock()
	s.keys[key] = cachedKey{item: item, expiresAt: time.Now().Add(30 * time.Second)}
	s.mu.Unlock()
	return item, nil
}

func (s *AuthService) clearKeys() {
	s.mu.Lock()
	clear(s.keys)
	s.mu.Unlock()
}

func (s *AuthService) Authenticate(ctx context.Context, authorization string, touch bool) (Identity, error) {
	scheme, key, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") || key == "" {
		return Identity{}, ErrUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(key), []byte(s.adminKey)) == 1 {
		return Identity{ID: "admin", Name: "管理员", Role: "admin", Routes: []string{"web"}}, nil
	}
	item, err := s.apiKey(ctx, key)
	if errors.Is(err, repository.ErrNotFound) {
		return Identity{}, ErrUnauthorized
	}
	if err != nil {
		return Identity{}, err
	}
	if touch {
		if err := s.repo.TouchAPIKey(ctx, item.ID, time.Now().UTC()); err != nil {
			return Identity{}, err
		}
	}
	return Identity{ID: item.ID, Name: item.Name, Role: item.Role, Plans: SplitPlans(item.Plan), Routes: SplitRoutes(item.Route)}, nil
}

func (s *AuthService) List(ctx context.Context) ([]repository.APIKey, error) {
	return s.repo.APIKeys(ctx, "user")
}

// AvailablePlans 返回密钥管理页可选订阅等级列表：
// 内置基础顺序（free / plus / team / pro / self_serve_business_prolite）
// + 号池中实际存在的 accounts.type + 已有密钥保存过的 plan，去重保序。
func (s *AuthService) AvailablePlans(ctx context.Context, keys []repository.APIKey) ([]string, error) {
	accountTypes, err := s.repo.AccountTypes(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(defaultPlanOptions)+len(accountTypes))
	seen := make(map[string]bool, len(defaultPlanOptions)+len(accountTypes))
	add := func(raw string) {
		value := strings.ToLower(strings.TrimSpace(raw))
		if !planIdentifierPattern.MatchString(value) || seen[value] {
			return
		}
		seen[value] = true
		result = append(result, value)
	}
	for _, plan := range defaultPlanOptions {
		add(plan)
	}
	for _, accountType := range accountTypes {
		add(accountType)
	}
	for _, item := range keys {
		for _, plan := range SplitPlans(item.Plan) {
			add(plan)
		}
	}
	return result, nil
}

func (s *AuthService) Create(ctx context.Context, name string, key string, plan []string, route []string) (repository.APIKey, error) {
	if key == "" {
		return repository.APIKey{}, errors.New("请输入新的专用密钥")
	}
	if key == s.adminKey {
		return repository.APIKey{}, errors.New("这个密钥和管理员密钥冲突了，请换一个新的密钥")
	}
	normalizedPlans, err := NormalizePlans(plan)
	if err != nil {
		return repository.APIKey{}, err
	}
	normalizedRoutes, err := NormalizeRoutes(route)
	if err != nil {
		return repository.APIKey{}, err
	}
	exists, err := s.repo.APIKeyExists(ctx, key, "")
	if err != nil {
		return repository.APIKey{}, err
	}
	if exists {
		return repository.APIKey{}, errors.New("这个专用密钥已经存在，请换一个新的密钥")
	}
	name, err = s.availableName(ctx, name, "")
	if err != nil {
		return repository.APIKey{}, err
	}
	item := repository.APIKey{ID: strings.ReplaceAll(uuid.NewString(), "-", ""), Name: name, Role: "user", Key: key, Plan: strings.Join(normalizedPlans, ","), Route: strings.Join(normalizedRoutes, ","), Enabled: true, CreatedAt: time.Now().UTC()}
	return item, s.repo.SaveAPIKey(ctx, item)
}

func (s *AuthService) Update(ctx context.Context, id string, name *string, enabled *bool, key *string, plan []string, route []string) (repository.APIKey, error) {
	item, err := s.repo.APIKeyByID(ctx, id)
	if err != nil {
		return repository.APIKey{}, err
	}
	if item.Role != "user" {
		return repository.APIKey{}, repository.ErrNotFound
	}
	if name != nil {
		item.Name, err = s.availableName(ctx, *name, id)
		if err != nil {
			return repository.APIKey{}, err
		}
	}
	if key != nil {
		if *key == "" || *key == s.adminKey {
			return repository.APIKey{}, errors.New("请输入与管理员密钥不同的新密钥")
		}
		exists, err := s.repo.APIKeyExists(ctx, *key, id)
		if err != nil {
			return repository.APIKey{}, err
		}
		if exists {
			return repository.APIKey{}, errors.New("这个专用密钥已经存在，请换一个新的密钥")
		}
		item.Key = *key
	}
	if enabled != nil {
		item.Enabled = *enabled
	}
	if plan != nil {
		normalizedPlans, err := NormalizePlans(plan)
		if err != nil {
			return repository.APIKey{}, err
		}
		item.Plan = strings.Join(normalizedPlans, ",")
	}
	if route != nil {
		normalizedRoutes, err := NormalizeRoutes(route)
		if err != nil {
			return repository.APIKey{}, err
		}
		item.Route = strings.Join(normalizedRoutes, ",")
	}
	err = s.repo.SaveAPIKey(ctx, item)
	s.clearKeys()
	return item, err
}

func (s *AuthService) Delete(ctx context.Context, id string) error {
	item, err := s.repo.APIKeyByID(ctx, id)
	if err != nil {
		return err
	}
	if item.Role != "user" {
		return repository.ErrNotFound
	}
	err = s.repo.DeleteAPIKey(ctx, id)
	s.clearKeys()
	return err
}

func (s *AuthService) availableName(ctx context.Context, name string, excludeID string) (string, error) {
	if name != "" {
		exists, err := s.repo.APIKeyNameExists(ctx, name, "user", excludeID)
		if err != nil {
			return "", err
		}
		if exists {
			return "", errors.New("这个名称已经在使用中了，换一个更容易区分的名称吧")
		}
		return name, nil
	}
	name = "普通用户"
	for suffix := 2; ; suffix++ {
		exists, err := s.repo.APIKeyNameExists(ctx, name, "user", excludeID)
		if err != nil || !exists {
			return name, err
		}
		name = "普通用户 " + strconv.Itoa(suffix)
	}
}
