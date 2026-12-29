package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"evergate/internal/store"
)

// T227：只读路由模拟接口按真实别名/降级/原生优先/熔断/令牌白名单给出完整决策链，不修改运行态。
func TestT227_SimulateRouting(t *testing.T) {
	env := newEnv(t)
	cookie := loginReady(t, env)

	chatCh := &store.Channel{
		Name: "chat-p0", Type: "openai-compatible", Protocol: store.ProtocolChat,
		BaseURL: "https://chat.example/v1", Priority: 0, Weight: 1, Models: []string{"m-chat", "m-fallback"}, Enabled: true,
	}
	respCh := &store.Channel{
		Name: "resp-p1", Type: "openai", Protocol: store.ProtocolResponses, SupportsResponses: true,
		BaseURL: "https://resp.example/v1", Priority: 1, Weight: 1, Models: []string{"m-chat"}, Enabled: true,
	}
	if err := env.db.Create(chatCh).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(respCh).Error; err != nil {
		t.Fatal(err)
	}
	cipher, err := store.Encrypt("sk-test", env.master)
	if err != nil {
		t.Fatal(err)
	}
	for _, cid := range []int64{chatCh.ID, respCh.ID} {
		if err := env.db.Create(&store.ChannelKey{ChannelID: cid, KeyCipher: cipher, Enabled: true, Weight: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := env.db.Create(&store.ModelFallback{Model: "m-chat", Fallbacks: []string{"m-fallback"}}).Error; err != nil {
		t.Fatal(err)
	}
	tok := &store.Token{Name: "limited", KeyHash: "h-sim-1", Enabled: true, AllowedModels: []string{"only-other"}}
	if err := env.db.Create(tok).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Responses 协议模拟：原生 Responses 渠道（Priority=1）必须排在 Chat 回退渠道（Priority=0）之前，并包含降级步
	code, body, _ := env.req(t, http.MethodPost, "/admin/api/routing/simulate", cookie.Value,
		`{"protocol":"responses","model":"m-chat"}`)
	if code != http.StatusOK {
		t.Fatalf("simulate failed: %d %s", code, body)
	}
	var res struct {
		OK   bool                `json:"ok"`
		Data routingSimulateResp `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil || !res.OK {
		t.Fatalf("decode simulate: %v %s", err, body)
	}
	if !res.Data.WillRoute || len(res.Data.Steps) != 2 {
		t.Fatalf("unexpected simulate result: %#v", res.Data)
	}
	cands := res.Data.Steps[0].Candidates
	if len(cands) != 2 || cands[0].ChannelName != "resp-p1" || cands[0].Bridged || cands[1].ChannelName != "chat-p0" || !cands[1].Bridged {
		t.Fatalf("native responses should be ordered before bridged chat: %#v", cands)
	}

	// 2. 指定不允许该模型的令牌：应报告 blocked_reason = model_not_allowed 且 will_route = false
	code, body, _ = env.req(t, http.MethodPost, "/admin/api/routing/simulate", cookie.Value,
		`{"protocol":"chat","model":"m-chat","token_id":1}`)
	if code != http.StatusOK || !strings.Contains(body, `"model_not_allowed"`) || !strings.Contains(body, `"will_route":false`) {
		t.Fatalf("blocked token simulate: %d %s", code, body)
	}
}
