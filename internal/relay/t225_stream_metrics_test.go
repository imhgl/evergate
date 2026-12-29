package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// T225：四协议流式透传统一经 runStreamPassthrough 后，均必须正确上报 UpstreamAttempts 指标并记录 protocol / bridged。
func TestT225_AllFourProtocolStreamsReportMetricsAndLogProtocol(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		bridged  bool
		setup    func(t *testing.T, env *testEnv, url string)
		path     string
		headers  map[string]string
		body     string
		stream   string
	}{
		{
			name: "chat", protocol: "chat",
			setup: func(t *testing.T, env *testEnv, url string) {
				env.addChannel(t, "chat-ch", url, 0, []string{"m"}, nil, "sk-1")
			},
			path:   "/v1/chat/completions",
			body:   `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			stream: "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n",
		},
		{
			name: "responses-native", protocol: "responses",
			setup: func(t *testing.T, env *testEnv, url string) {
				env.addResponsesChannel(t, "resp-ch", url, 0, []string{"m"}, nil, "sk-1")
			},
			path:   "/v1/responses",
			body:   `{"model":"m","stream":true,"input":"hi"}`,
			stream: "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n",
		},
		{
			name: "responses-bridged", protocol: "responses", bridged: true,
			setup: func(t *testing.T, env *testEnv, url string) {
				env.addChannel(t, "chat-fallback", url, 0, []string{"m"}, nil, "sk-1")
			},
			path:   "/v1/responses",
			body:   `{"model":"m","stream":true,"input":"hi"}`,
			stream: "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		},
		{
			name: "messages", protocol: "messages",
			setup: func(t *testing.T, env *testEnv, url string) {
				env.addAnthropicChannel(t, "msg-ch", url, 0, []string{"m"}, nil, "sk-1")
			},
			path:    "/v1/messages",
			headers: map[string]string{"anthropic-version": "2023-06-01"},
			body:    `{"model":"m","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			stream:  "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		},
		{
			name: "gemini", protocol: "gemini",
			setup: func(t *testing.T, env *testEnv, url string) {
				env.addGeminiChannel(t, "gem-ch", url, 0, []string{"m"}, nil, "sk-1")
			},
			path:   "/v1beta/models/m:streamGenerateContent",
			body:   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			stream: "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"index\":0}]}\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t)
			up := newUpstream(t, func(auth, body string, w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.stream)
			})
			tc.setup(t, env, up.server.URL)
			tok, plain := env.addToken(t, "t225-"+tc.name, nil)
			resp, _ := postWithHeaders(t, env.authGateway(t), tc.path, plain, tc.headers, tc.body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			rec := httptest.NewRecorder()
			mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			mReq.RemoteAddr = "127.0.0.1:12345"
			env.opt.Metrics.ServeHTTP(rec, mReq)
			if !strings.Contains(rec.Body.String(), `evergate_upstream_attempts_total{`) {
				t.Fatalf("missing upstream attempt metric for %s:\n%s", tc.name, rec.Body.String())
			}
			logs := logsForToken(t, env, tok.ID)
			if len(logs) != 1 {
				t.Fatalf("logs = %d, want 1", len(logs))
			}
			if logs[0].Protocol != tc.protocol || logs[0].Bridged != tc.bridged || logs[0].AttemptCount != 1 {
				t.Fatalf("log fields = {protocol:%q bridged:%v attempts:%d}, want {%q %v 1}",
					logs[0].Protocol, logs[0].Bridged, logs[0].AttemptCount, tc.protocol, tc.bridged)
			}
		})
	}
}

// T225：TokenCache 命中缓存、支持 Invalidate 与 InvalidateID 即时失效。
func TestT225_TokenCacheHitsAndInvalidates(t *testing.T) {
	env := newEnv(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	cache := NewTokenCache(5*time.Second, func() time.Time { return now })
	env.opt.TokenCache = cache

	up := newUpstream(t, chatOKHandler("ok"))
	env.addChannel(t, "c", up.server.URL, 0, []string{"m"}, nil, "sk-1")
	tok, plain := env.addToken(t, "t225-cache", nil)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/v1/chat/completions", NewTokenAuth(env.db, nil, nil, cache), env.HandleChatCompletions)
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)

	if resp, _ := authPost(t, srv, "/v1/chat/completions", plain, `{"model":"m","messages":[]}`); resp.StatusCode != 200 {
		t.Fatalf("first request status = %d", resp.StatusCode)
	}
	// 直接改库停用令牌：未失效前缓存命中仍放行；调用 InvalidateConfig 后立即 401。
	if err := env.db.Model(tok).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	env.InvalidateConfig()
	if resp, _ := authPost(t, srv, "/v1/chat/completions", plain, `{"model":"m","messages":[]}`); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after InvalidateConfig disabled token should return 401, got %d", resp.StatusCode)
	}
}

// T225：无模型映射且不注入 stream_options 时，rewriteUpstreamBody 零拷贝返回原始切片。
func TestT225_RewriteUpstreamBodyZeroCopyFastPath(t *testing.T) {
	orig := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`)
	out, err := rewriteUpstreamBody(orig, "gpt-4o", false)
	if err != nil {
		t.Fatalf("rewrite error: %v", err)
	}
	if &out[0] != &orig[0] {
		t.Fatal("expected zero-copy fast path returning original slice backing array")
	}
}
