package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"evergate/internal/store"
)

// CtxTokenID / CtxTokenName 下游令牌信息写入 gin Context 的键。
const (
	CtxTokenID   = "evergate.token_id"
	CtxTokenName = "evergate.token_name"
	CtxToken     = "evergate.token"
)

// TokenCache 进程内轻量下游令牌缓存（按 key_hash 索引，短 TTL + 写操作主动失效），
// 减少热路径高频请求每次同步查 SQLite 的开销。
type TokenCache struct {
	mu      sync.RWMutex
	ttl     time.Duration
	now     func() time.Time
	entries map[string]cachedToken
}

type cachedToken struct {
	token   store.Token
	expires time.Time
}

// NewTokenCache 创建下游令牌缓存；ttl <= 0 默认 2 秒。
func NewTokenCache(ttl time.Duration, now func() time.Time) *TokenCache {
	if ttl <= 0 {
		ttl = 2 * time.Second
	}
	if now == nil {
		now = time.Now
	}
	return &TokenCache{ttl: ttl, now: now, entries: make(map[string]cachedToken)}
}

func (tc *TokenCache) get(hash string) (store.Token, bool) {
	if tc == nil {
		return store.Token{}, false
	}
	tc.mu.RLock()
	entry, ok := tc.entries[hash]
	tc.mu.RUnlock()
	if !ok || tc.now().After(entry.expires) {
		return store.Token{}, false
	}
	return entry.token, true
}

func (tc *TokenCache) set(hash string, token store.Token) {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	tc.entries[hash] = cachedToken{token: token, expires: tc.now().Add(tc.ttl)}
	tc.mu.Unlock()
}

// Invalidate 清空全部缓存条目（管理台写操作后由 InvalidateConfig 调用）。
func (tc *TokenCache) Invalidate() {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	clear(tc.entries)
	tc.mu.Unlock()
}

// InvalidateID 仅清除指定令牌 ID 的缓存（额度扣减后立即生效，不影响其他令牌）。
func (tc *TokenCache) InvalidateID(id int64) {
	if tc == nil || id == 0 {
		return
	}
	tc.mu.Lock()
	for hash, entry := range tc.entries {
		if entry.token.ID == id {
			delete(tc.entries, hash)
		}
	}
	tc.mu.Unlock()
}

// TokenAuth 下游令牌鉴权中间件（无缓存兼容包装，便于测试直接改库即时生效）。
func TokenAuth(db *gorm.DB, logWriter *LogWriter, logUnknownTokens func() bool) gin.HandlerFunc {
	return NewTokenAuth(db, logWriter, logUnknownTokens, nil)
}

// NewTokenAuth 下游令牌鉴权中间件：Bearer <key> → SHA-256 查库/缓存比对（任务书 4.3 tokens）。
// 校验启用状态、过期时间与 IP 白名单；通过后把令牌快照放进 Context 供 relay 治理使用。
// logWriter 可为 nil：治理拒绝也会进入请求日志，但永不记录 token 明文。
// logUnknownTokens 返回 true 时，不存在的令牌也落一条 401 日志（进程内限流），排查客户端配置错误时不必对着空日志猜。
func NewTokenAuth(db *gorm.DB, logWriter *LogWriter, logUnknownTokens func() bool, cache *TokenCache) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := downstreamToken(c)
		if key == "" {
			abortUnauthorized(c, "missing bearer token or x-api-key")
			return
		}
		sum := sha256.Sum256([]byte(key))
		hash := hex.EncodeToString(sum[:])

		token, hit := cache.get(hash)
		if !hit {
			err := db.Where("key_hash = ?", hash).First(&token).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) && logWriter != nil && logUnknownTokens != nil && logUnknownTokens() &&
					unknownTokenLogs.allow(time.Now()) {
					logWriter.Submit(&store.RequestLog{
						StatusCode: http.StatusUnauthorized, ErrorType: "invalid_token", ErrorMessage: "unknown token",
						IP: c.ClientIP(), UserAgent: c.Request.UserAgent(),
					})
				}
				abortUnauthorized(c, "invalid token")
				return
			}
			cache.set(hash, token)
		}
		now := time.Now().UTC()
		if !token.Enabled {
			rejectToken(c, logWriter, token, http.StatusUnauthorized, "token_disabled", "token disabled")
			return
		}
		if token.ExpiredAt != nil && now.After(*token.ExpiredAt) {
			rejectToken(c, logWriter, token, http.StatusUnauthorized, "token_expired", "token expired")
			return
		}
		if !clientIPAllowed(c.ClientIP(), token.AllowedIPs) {
			rejectToken(c, logWriter, token, http.StatusForbidden, "ip_not_allowed", "client ip is not allowed")
			return
		}
		c.Set(CtxToken, token)
		c.Set(CtxTokenID, token.ID)
		c.Set(CtxTokenName, token.Name)
		c.Next()
	}
}

// unknownTokenLogBudget 每分钟最多记录的未知令牌条数：被扫描时日志不能被刷爆。
const unknownTokenLogBudget = 30

var unknownTokenLogs fixedWindowCounter

// fixedWindowCounter 按分钟桶计数的进程内限流器；只为日志量设防，不参与鉴权决策。
type fixedWindowCounter struct {
	mu     sync.Mutex
	minute int64
	count  int
}

func (c *fixedWindowCounter) allow(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	minute := now.Unix() / 60
	if minute != c.minute {
		c.minute, c.count = minute, 0
	}
	c.count++
	return c.count <= unknownTokenLogBudget
}

// downstreamToken 同时接受 OpenAI 的 Authorization: Bearer、Anthropic 的 x-api-key
// 与 Gemini 的 x-goog-api-key；Claude Code 会按凭证类型发送前两种头。
func downstreamToken(c *gin.Context) string {
	if raw := c.GetHeader("Authorization"); strings.HasPrefix(raw, "Bearer ") {
		if key := strings.TrimSpace(strings.TrimPrefix(raw, "Bearer ")); key != "" {
			return key
		}
	}
	if key := strings.TrimSpace(c.GetHeader("x-api-key")); key != "" {
		return key
	}
	return strings.TrimSpace(c.GetHeader("x-goog-api-key"))
}

func rejectToken(c *gin.Context, writer *LogWriter, token store.Token, status int, code, message string) {
	if writer != nil {
		writer.Submit(&store.RequestLog{
			TokenID: token.ID, TokenName: token.Name, StatusCode: status,
			ErrorType: code, ErrorMessage: message, IP: c.ClientIP(),
			UserAgent: c.Request.UserAgent(),
		})
	}
	c.AbortWithStatusJSON(status, gin.H{
		"error": gin.H{"message": message, "type": "invalid_request_error", "code": code},
	})
}

func clientIPAllowed(clientIP string, rules []string) bool {
	if len(rules) == 0 {
		return true
	}
	ip := net.ParseIP(strings.TrimSpace(clientIP))
	if ip == nil {
		return false
	}
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(rule); err == nil {
			if network.Contains(ip) {
				return true
			}
			continue
		}
		if allowed := net.ParseIP(rule); allowed != nil && allowed.Equal(ip) {
			return true
		}
	}
	return false
}

func abortUnauthorized(c *gin.Context, msg string) {
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
		"error": gin.H{"message": msg, "type": "invalid_request_error", "code": "invalid_token"},
	})
}

// tokenFromContext 取出令牌身份（未鉴权时为零值）。
func tokenFromContext(c *gin.Context) (int64, string) {
	id, _ := c.Get(CtxTokenID)
	name, _ := c.Get(CtxTokenName)
	idv, _ := id.(int64)
	namev, _ := name.(string)
	return idv, namev
}

func tokenSnapshotFromContext(c *gin.Context) *store.Token {
	value, _ := c.Get(CtxToken)
	token, _ := value.(store.Token)
	if token.ID == 0 {
		return nil
	}
	return &token
}
