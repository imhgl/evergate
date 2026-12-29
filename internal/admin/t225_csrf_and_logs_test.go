package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"evergate/internal/store"
)

func loginReady(t *testing.T, env *testEnv) *http.Cookie {
	t.Helper()
	if err := env.db.Model(&store.Admin{}).Where("1 = 1").Update("must_change_password", false).Error; err != nil {
		t.Fatal(err)
	}
	val, _ := login(t, env, store.DefaultAdminUsername, "admin123")
	return &http.Cookie{Name: CookieName, Value: val}
}

// T225：管理台写接口必须拒绝跨站 Origin / Sec-Fetch-Site，同源与 GET 正常放行。
func TestT225_AdminCSRFOriginProtection(t *testing.T) {
	env := newEnv(t)
	cookie := loginReady(t, env)

	// 1. 跨站 Origin 写请求被拒
	req := httptest.NewRequest(http.MethodPost, "/admin/api/tokens", strings.NewReader(`{"name":"evil"}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"csrf_rejected"`) {
		t.Fatalf("cross-origin write should be rejected: %d %s", w.Code, w.Body.String())
	}

	// 2. Sec-Fetch-Site: cross-site 被拒
	req2 := httptest.NewRequest(http.MethodPost, "/admin/api/tokens", strings.NewReader(`{"name":"evil2"}`))
	req2.RemoteAddr = "127.0.0.1:12345"
	req2.Host = "127.0.0.1:8787"
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Sec-Fetch-Site", "cross-site")
	req2.AddCookie(cookie)
	w2 := httptest.NewRecorder()
	env.engine.ServeHTTP(w2, req2)
	if w2.Code != http.StatusForbidden || !strings.Contains(w2.Body.String(), `"csrf_rejected"`) {
		t.Fatalf("cross-site fetch metadata write should be rejected: %d %s", w2.Code, w2.Body.String())
	}

	// 3. 同源 Origin 写请求放行
	req3 := httptest.NewRequest(http.MethodPost, "/admin/api/tokens", strings.NewReader(`{"name":"ok-tok"}`))
	req3.RemoteAddr = "127.0.0.1:12345"
	req3.Host = "127.0.0.1:8787"
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Origin", "http://127.0.0.1:8787")
	req3.Header.Set("Sec-Fetch-Site", "same-origin")
	req3.AddCookie(cookie)
	w3 := httptest.NewRecorder()
	env.engine.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("same-origin write should succeed: %d %s", w3.Code, w3.Body.String())
	}
}

// T225：日志接口支持按 protocol 筛选与非法 protocol 拒绝。
func TestT225_LogsProtocolFilter(t *testing.T) {
	env := newEnv(t)
	cookie := loginReady(t, env)
	logs := []store.RequestLog{
		{Model: "m1", Protocol: "chat", StatusCode: 200},
		{Model: "m2", Protocol: "responses", Bridged: true, StatusCode: 200, AttemptCount: 2},
		{Model: "m3", Protocol: "messages", StatusCode: 200},
	}
	if err := env.db.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/api/logs?protocol=responses", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"m2"`) || strings.Contains(w.Body.String(), `"m1"`) {
		t.Fatalf("protocol filter response: %d %s", w.Code, w.Body.String())
	}

	bad := httptest.NewRequest(http.MethodGet, "/admin/api/logs?protocol=unknown", nil)
	bad.RemoteAddr = "127.0.0.1:12345"
	bad.AddCookie(cookie)
	wb := httptest.NewRecorder()
	env.engine.ServeHTTP(wb, bad)
	if wb.Code != http.StatusBadRequest {
		t.Fatalf("invalid protocol should return 400, got %d %s", wb.Code, wb.Body.String())
	}
}
