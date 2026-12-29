package relay

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"evergate/internal/affinity"
	"evergate/internal/store"
)

const openCodeSessionHeader = "x-opencode-session"
const ctxOpenCodeSession = "evergate.opencode_session"

const commandCodeSessionHeader = "CommandCode-Session-Id"
const ctxCommandCodeSession = "evergate.commandcode_session"
const maxCommandCodeSessionLen = 256
const commandCodeZDRHeader = "x-cmd-zdr"

// Command Code checks its own header first, then the session headers used by
// common coding agents. Keep this order aligned with the provider documentation.
var commandCodeSessionSources = []string{
	commandCodeSessionHeader,
	"X-Claude-Code-Session-Id",
	"session-id",
	"session_id",
	"x-session-affinity",
	"x-deepseek-harness-session-id",
	"agent-session-id",
	"x-session-id",
}

// providerHeaderPolicy 用声明式规则描述渠道级上游请求头（会话头与受控透传头），
// 避免在转发热路径堆砌零散厂商分支。
type providerHeaderPolicy struct {
	match          func(*store.Channel) bool
	sessionHeader  string
	contextKey     string
	sessionSources []string
	normalize      func(string) string
	exactForward   map[string]string // incoming header -> required exact value to forward
}

var providerHeaderPolicies = []providerHeaderPolicy{
	{
		match:          func(ch *store.Channel) bool { return ch != nil && isOpenCodeGoBaseURL(ch.BaseURL) },
		sessionHeader:  openCodeSessionHeader,
		contextKey:     ctxOpenCodeSession,
		sessionSources: []string{openCodeSessionHeader, "X-Session-Id"},
		normalize:      affinity.NormalizeSession,
	},
	{
		match:          isCommandCodePreset,
		sessionHeader:  commandCodeSessionHeader,
		contextKey:     ctxCommandCodeSession,
		sessionSources: commandCodeSessionSources,
		normalize:      normalizeCommandCodeSession,
		exactForward:   map[string]string{commandCodeZDRHeader: "1"},
	},
}

func providerSessionForRequest(incoming http.Header, sources []string, normalize func(string) string) string {
	for _, name := range sources {
		if session := normalize(incoming.Get(name)); session != "" {
			return session
		}
	}
	return randomProviderSession()
}

// providerSessionForAttempt keeps a generated fallback stable across key and
// channel retries within one downstream request.
func providerSessionForAttempt(c *gin.Context, applicable bool, contextKey string, sources []string, normalize func(string) string) string {
	if !applicable || c == nil || c.Request == nil {
		return ""
	}
	if value, ok := c.Get(contextKey); ok {
		if session, ok := value.(string); ok && session != "" {
			return session
		}
	}
	session := providerSessionForRequest(c.Request.Header, sources, normalize)
	c.Set(contextKey, session)
	return session
}

// openCodeSessionForRequest returns the routing session required by OpenCode Go.
// It preserves an existing conversation identifier and creates an opaque fallback
// for clients that do not send one.
func openCodeSessionForRequest(baseURL string, incoming http.Header) string {
	if !isOpenCodeGoBaseURL(baseURL) {
		return ""
	}
	return providerSessionForRequest(incoming, []string{openCodeSessionHeader, "X-Session-Id"}, affinity.NormalizeSession)
}

func openCodeSessionForAttempt(c *gin.Context, baseURL string) string {
	return providerSessionForAttempt(c, isOpenCodeGoBaseURL(baseURL), ctxOpenCodeSession,
		[]string{openCodeSessionHeader, "X-Session-Id"}, affinity.NormalizeSession)
}

func commandCodeSessionForAttempt(c *gin.Context, ch *store.Channel) string {
	return providerSessionForAttempt(c, isCommandCodePreset(ch), ctxCommandCodeSession,
		commandCodeSessionSources, normalizeCommandCodeSession)
}

func applyProviderRequestHeaders(req *http.Request, c *gin.Context, ch *store.Channel) {
	if ch == nil || c == nil || c.Request == nil {
		return
	}
	for _, policy := range providerHeaderPolicies {
		if !policy.match(ch) {
			continue
		}
		if policy.sessionHeader != "" {
			if session := providerSessionForAttempt(c, true, policy.contextKey, policy.sessionSources, policy.normalize); session != "" {
				req.Header.Set(policy.sessionHeader, session)
			}
		}
		for header, want := range policy.exactForward {
			if strings.TrimSpace(c.GetHeader(header)) == want {
				req.Header.Set(header, want)
			}
		}
	}
}

func isOpenCodeGoBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(u.Path), "/inference/go/")
}

func isCommandCodePreset(ch *store.Channel) bool {
	if ch == nil {
		return false
	}
	switch ch.PresetID {
	case "command-code-goat", "command-code-goat-responses", "command-code-goat-anthropic":
		return true
	}
	return false
}

func normalizeCommandCodeSession(raw string) string {
	session := strings.TrimSpace(raw)
	if session == "" || len(session) > maxCommandCodeSessionLen {
		return ""
	}
	for i := 0; i < len(session); i++ {
		if session[i] < 0x20 || session[i] > 0x7e {
			return ""
		}
	}
	return session
}

func randomProviderSession() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err == nil {
		return "evergate-" + hex.EncodeToString(value[:])
	}
	return fmt.Sprintf("evergate-%d", time.Now().UnixNano())
}
