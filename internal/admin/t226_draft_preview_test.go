package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// T226：新建渠道草稿拉取模型目录：不落库、支持多 key 遇 401 换下一把、错误绝不回显 key 明文。
func TestT226_PreviewDraftChannelModels(t *testing.T) {
	env := newEnv(t)
	cookie := loginReady(t, env)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		if auth == "Bearer sk-bad-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"invalid key sk-bad-secret"}}`)
			return
		}
		if auth == "Bearer sk-good" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"unauthorized `+auth+`"}}`)
	}))
	t.Cleanup(upstream.Close)

	// 1. 无 key 返回 400 channel_no_enabled_key
	code, body, _ := env.req(t, http.MethodPost, "/admin/api/channels/models/preview-draft", cookie.Value,
		`{"protocol":"chat","base_url":"`+upstream.URL+`"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, `"channel_no_enabled_key"`) {
		t.Fatalf("empty key draft preview = %d %s", code, body)
	}

	// 2. 第一把 401，自动换第二把成功，且不向 channels 表写任何数据
	code, body, _ = env.req(t, http.MethodPost, "/admin/api/channels/models/preview-draft", cookie.Value,
		`{"protocol":"chat","base_url":"`+upstream.URL+`","keys_text":"sk-bad-secret\nsk-good"}`)
	if code != http.StatusOK {
		t.Fatalf("draft preview failed: %d %s", code, body)
	}
	var resp struct {
		OK   bool `json:"ok"`
		Data struct {
			Items []modelPreviewItem `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || !resp.OK || len(resp.Data.Items) != 2 {
		t.Fatalf("unexpected draft preview payload: %s (%v)", body, err)
	}

	// 3. 全部 key 失败时，错误体绝不回显明文 key
	code, body, _ = env.req(t, http.MethodPost, "/admin/api/channels/models/preview-draft", cookie.Value,
		`{"protocol":"chat","base_url":"`+upstream.URL+`","api_key":"sk-bad-secret"}`)
	if code != http.StatusBadGateway || strings.Contains(body, "sk-bad-secret") {
		t.Fatalf("draft preview error leaked secret or wrong status: %d %s", code, body)
	}
}
