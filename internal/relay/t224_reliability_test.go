package relay

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"evergate/internal/pool"
	"evergate/internal/ratelimit"
	"evergate/internal/retry"
	"evergate/internal/store"
)

// T224：熔断 open 或无可用 key 跳过的渠道不得消耗 RetryBudget.Channels。
func TestT224_RetryBudgetSkipsBreakerOpenAndEmptyKeyChannels(t *testing.T) {
	env := newEnv(t)
	env.opt.Defaults.RetryBudget.Channels = 2

	dead := newUpstream(t, func(auth, body string, w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"down"}}`)
	})
	healthy := newUpstream(t, chatOKHandler("reached-healthy"))

	env.addChannel(t, "open-1", dead.server.URL, 0, []string{"m"}, nil, "sk-1")
	env.addChannel(t, "open-2", dead.server.URL, 1, []string{"m"}, nil, "sk-2")
	// 第 3 个渠道无启用 key，应跳过且不消耗预算
	env.addChannel(t, "no-key", dead.server.URL, 2, []string{"m"}, nil)
	env.addChannel(t, "healthy-4", healthy.server.URL, 3, []string{"m"}, nil, "sk-4")

	var ch1, ch2 store.Channel
	if err := env.db.Where("name = ?", "open-1").First(&ch1).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Where("name = ?", "open-2").First(&ch2).Error; err != nil {
		t.Fatal(err)
	}

	// 将前两个渠道打入熔断 open 状态
	for i := 0; i < 3; i++ {
		env.opt.Breaker.ReportFailure(ch1.ID, "m")
		env.opt.Breaker.ReportFailure(ch2.ID, "m")
	}

	_, plain := env.addToken(t, "t224-budget", nil)
	resp, body := authPost(t, env.authGateway(t), "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "reached-healthy") {
		t.Fatalf("healthy fallback channel should not be starved by skipped channels: status=%d body=%s", resp.StatusCode, body)
	}
	if dead.hits.Load() != 0 || healthy.hits.Load() != 1 {
		t.Fatalf("hits dead=%d healthy=%d, want 0 and 1", dead.hits.Load(), healthy.hits.Load())
	}
}

// T224：half_open key 被上游 RPM 限流跳过时必须释放探测名额，防止 key 永久卡死。
func TestT224_HalfOpenProbeReleasedOnKeyRPMLimit(t *testing.T) {
	env := newEnv(t)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	env.opt.Now = clock
	env.opt.Pool = pool.NewManager(3, pool.DefaultCooldownSchedule, clock)
	env.opt.KeyLimiter = ratelimit.New(clock)

	up := newUpstream(t, chatOKHandler("recovered"))
	env.addChannel(t, "rpm-probe", up.server.URL, 0, []string{"m"}, nil, "sk-only")
	var ch store.Channel
	if err := env.db.Where("name = ?", "rpm-probe").First(&ch).Error; err != nil {
		t.Fatal(err)
	}
	var key store.ChannelKey
	if err := env.db.Where("channel_id = ?", ch.ID).First(&key).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Model(&key).Update("rpm_limit", 1).Error; err != nil {
		t.Fatal(err)
	}
	env.InvalidateConfig()

	// 先消费掉当前分钟的 RPM 配额，再把 key 推入冷却并推进时钟到期。
	if _, ok := env.opt.KeyLimiter.AllowRPM(key.ID, 1); !ok {
		t.Fatal("initial RPM allow should succeed")
	}
	env.opt.Pool.ReportFailure(key.ID, retry.Classification{Kind: retry.KindRateLimited, RetryAfter: 10 * time.Second})
	now = now.Add(11 * time.Second)
	// 用带新时钟的 pool/limiter：确认 KeyLimiter 的时钟仍处于同分钟被限流，
	// 发起请求会命中 RPM 限制并应释放 probeInFlight。
	_, plain := env.addToken(t, "t224-probe", nil)
	gateway := env.authGateway(t)
	resp, _ := authPost(t, gateway, "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"first"}]}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("rpm limited probe should fail with 503, got %d", resp.StatusCode)
	}

	// 取消 RPM 限制后再次请求：若 probeInFlight 泄漏则会继续 503，释放成功则应 200 并恢复 active。
	if err := env.db.Model(&key).Update("rpm_limit", 0).Error; err != nil {
		t.Fatal(err)
	}
	env.InvalidateConfig()
	resp, body := authPost(t, gateway, "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"second"}]}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "recovered") {
		t.Fatalf("half_open probe should remain acquirable after RPM skip: status=%d body=%s", resp.StatusCode, body)
	}
	if state := env.opt.Pool.StateMachine().State(key.ID); state != store.KeyStateActive {
		t.Fatalf("key state = %q, want active", state)
	}
}

// T224：流式首帧之后中断（如 Messages 早于 message_stop EOF）必须落库错误类型并清除会话亲和。
func TestT224_StreamMidwayInterruptionRecordedAndClearsAffinity(t *testing.T) {
	env := newEnv(t)
	up := newUpstream(t, func(auth, body string, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 故意不发 message_stop 直接 EOF，模拟上游半路断开
	})
	env.addAnthropicChannel(t, "msg-cut", up.server.URL, 0, []string{"claude-test"}, nil, "sk-1")
	var ch store.Channel
	if err := env.db.Where("name = ?", "msg-cut").First(&ch).Error; err != nil {
		t.Fatal(err)
	}
	tok, plain := env.addToken(t, "t224-stream-cut", nil)
	env.opt.Affinity.Remember(tok.ID, "claude-test", "sess-1", ch.ID, 1)

	resp, body := postWithHeaders(t, env.authGateway(t), "/v1/messages", plain, map[string]string{
		"anthropic-version": "2023-06-01",
		"X-Session-Id":      "sess-1",
	}, `{"model":"claude-test","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "connection closed before message_stop") {
		t.Fatalf("unexpected stream cut response: status=%d body=%s", resp.StatusCode, body)
	}

	if _, ok := env.opt.Affinity.Lookup(tok.ID, "claude-test", "sess-1"); ok {
		t.Fatal("affinity should be cleared after stream interruption")
	}
	logs := logsForToken(t, env, tok.ID)
	if len(logs) != 1 {
		t.Fatalf("logs count = %d, want 1", len(logs))
	}
	if logs[0].StatusCode != http.StatusOK || logs[0].ErrorType != "upstream_stream_error" || logs[0].ErrorMessage == "" {
		t.Fatalf("stream interruption must be recorded on request log: %#v", logs[0])
	}
}

// T224：单次请求消耗超出剩余额度时应原子封顶 used_quota 至 quota，阻止后续继续绕过。
func TestT224_QuotaOvershootClampsToLimit(t *testing.T) {
	env := newEnv(t)
	up := newUpstream(t, func(auth, body string, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":10,"total_tokens":25}}`)
	})
	env.addChannel(t, "clamp", up.server.URL, 0, []string{"m"}, nil, "sk-1")
	tok, plain := env.addToken(t, "t224-clamp", func(token *store.Token) {
		token.Quota = 100
		token.UsedQuota = 90
	})
	gateway := env.authGateway(t)

	// 剩余 10，本次消耗 25：应放行本次响应并把 used_quota 原子封顶为 100。
	resp, body := authPost(t, gateway, "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"1"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first request failed: %d %s", resp.StatusCode, body)
	}
	if row := tokenRow(t, env, tok.ID); row.UsedQuota != 100 {
		t.Fatalf("used_quota = %d, want clamped 100", row.UsedQuota)
	}

	// 第二次请求必须被预检拦截，不能继续绕过。
	resp, body = authPost(t, gateway, "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"2"}]}`)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, `"code":"quota_exceeded"`) {
		t.Fatalf("second request should be blocked by quota_exceeded: status=%d body=%s", resp.StatusCode, body)
	}
	if up.hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", up.hits.Load())
	}
}

// T224：非流式响应头超时应触发切渠道；而持续传输超过 firstToken 但未超 overall 的长响应不应被误杀。
func TestT224_NonStreamHeaderTimeoutAndSustainedBodyTransfer(t *testing.T) {
	t.Run("header_stall_switches_channel", func(t *testing.T) {
		env := newEnv(t)
		env.opt.Defaults.FirstTokenTimeout.Duration = 120 * time.Millisecond
		env.opt.Defaults.OverallTimeout.Duration = 3 * time.Second

		slowHeader := newUpstream(t, func(auth, body string, w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		})
		fast := newUpstream(t, chatOKHandler("fast-fallback"))
		env.addChannel(t, "slow-header", slowHeader.server.URL, 0, []string{"m"}, nil, "sk-1")
		env.addChannel(t, "fast-backup", fast.server.URL, 1, []string{"m"}, nil, "sk-2")
		_, plain := env.addToken(t, "t224-header-to", nil)

		resp, body := authPost(t, env.authGateway(t), "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "fast-fallback") {
			t.Fatalf("header timeout should fail over to backup: status=%d body=%s", resp.StatusCode, body)
		}
	})

	t.Run("sustained_non_stream_body_not_killed_by_first_token_timeout", func(t *testing.T) {
		env := newEnv(t)
		env.opt.Defaults.FirstTokenTimeout.Duration = 120 * time.Millisecond
		env.opt.Defaults.OverallTimeout.Duration = 2 * time.Second

		trickle := newUpstream(t, func(auth, body string, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"id":"slow-ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"`,
				`part1-`,
				`part2-`,
				`part3-`,
				`done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":4,"total_tokens":5}}`,
			}
			for i, chunk := range chunks {
				if i > 0 {
					time.Sleep(50 * time.Millisecond) // 4 * 50ms = 200ms > 120ms firstToken，但每次间隔 < 120ms
				}
				_, _ = fmt.Fprint(w, chunk)
				if flusher != nil {
					flusher.Flush()
				}
			}
		})
		env.addChannel(t, "trickle", trickle.server.URL, 0, []string{"m"}, nil, "sk-1")
		_, plain := env.addToken(t, "t224-trickle", nil)

		resp, body := authPost(t, env.authGateway(t), "/v1/chat/completions", plain, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "part1-part2-part3-done") {
			t.Fatalf("sustained non-stream body transfer should succeed: status=%d body=%s", resp.StatusCode, body)
		}
	})
}
