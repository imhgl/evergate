package admin

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"evergate/internal/breaker"
	"evergate/internal/health"
	"evergate/internal/router"
	"evergate/internal/store"
)

type routingSimulateReq struct {
	Protocol string `json:"protocol"`
	Model    string `json:"model" binding:"required"`
	TokenID  int64  `json:"token_id"`
}

type simulatedCandidate struct {
	ChannelID     int64  `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	Protocol      string `json:"protocol"`
	UpstreamModel string `json:"upstream_model"`
	Bridged       bool   `json:"bridged"`
	Priority      int    `json:"priority"`
	Weight        int    `json:"weight"`
	BreakerState  string `json:"breaker_state"`
	AvailableKeys int    `json:"available_keys"`
	TotalKeys     int    `json:"total_keys"`
	Routable      bool   `json:"routable"`
}

type simulatedStep struct {
	Model      string               `json:"model"`
	Reason     string               `json:"reason"` // primary / budget_threshold / channel_exhausted
	Source     string               `json:"source"` // alias / channel / none
	Allowed    bool                 `json:"allowed"`
	Candidates []simulatedCandidate `json:"candidates"`
}

type routingSimulateResp struct {
	Protocol      string          `json:"protocol"`
	Model         string          `json:"model"`
	TokenName     string          `json:"token_name,omitempty"`
	BlockedReason string          `json:"blocked_reason,omitempty"`
	WillRoute     bool            `json:"will_route"`
	PrimaryTarget string          `json:"primary_target,omitempty"`
	Steps         []simulatedStep `json:"steps"`
}

// simulateRouting 只读模拟指定协议 + 模型 (+ 可选令牌) 的真实路由决策链：
// 不向任何上游发起请求，不改变熔断器或 key 池状态。
func (a *API) simulateRouting(c *gin.Context) {
	var req routingSimulateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_param", "参数错误："+err.Error())
		return
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		fail(c, http.StatusBadRequest, "invalid_param", "model 不能为空")
		return
	}
	protocol := strings.TrimSpace(req.Protocol)
	if protocol == "" {
		protocol = store.ProtocolChat
	}
	if !store.ValidProtocol(protocol) {
		fail(c, http.StatusBadRequest, "invalid_param", "protocol 必须是 chat / responses / anthropic / gemini 之一")
		return
	}

	resp := routingSimulateResp{Protocol: protocol, Model: model, Steps: []simulatedStep{}}

	var token *store.Token
	if req.TokenID > 0 {
		var t store.Token
		if err := a.opt.DB.First(&t, req.TokenID).Error; err != nil {
			fail(c, http.StatusNotFound, "token_not_found", "令牌不存在")
			return
		}
		token = &t
		resp.TokenName = t.Name
		now := a.now()
		switch {
		case !t.Enabled:
			resp.BlockedReason = "token_disabled"
		case t.ExpiredAt != nil && now.After(*t.ExpiredAt):
			resp.BlockedReason = "token_expired"
		case t.Quota > 0 && t.UsedQuota >= t.Quota:
			resp.BlockedReason = "quota_exceeded"
		case len(t.AllowedModels) > 0 && !containsString(t.AllowedModels, model):
			resp.BlockedReason = "model_not_allowed"
		}
	}

	var channels []*store.Channel
	if err := a.opt.DB.Where("enabled = ?", true).Order("priority asc, id asc").Find(&channels).Error; err != nil {
		fail(c, http.StatusInternalServerError, "query_failed", "查询渠道失败")
		return
	}
	byID := make(map[int64]*store.Channel, len(channels))
	for _, ch := range channels {
		byID[ch.ID] = ch
	}

	keyTotals, enabledKeys, err := a.channelKeySummary()
	if err != nil {
		fail(c, http.StatusInternalServerError, "query_failed", "查询密钥失败")
		return
	}
	keysByChannel := groupKeysByChannel(enabledKeys)

	var aliases []*store.ModelAlias
	if err := a.opt.DB.Where("enabled = ?", true).Find(&aliases).Error; err != nil {
		fail(c, http.StatusInternalServerError, "query_failed", "查询模型别名失败")
		return
	}
	var bindings []*store.ModelAliasBinding
	if err := a.opt.DB.Order("priority asc, id asc").Find(&bindings).Error; err != nil {
		fail(c, http.StatusInternalServerError, "query_failed", "查询别名绑定失败")
		return
	}
	aliasByName := make(map[string][]router.AliasBinding, len(aliases))
	aliasIDToName := make(map[int64]string, len(aliases))
	for _, al := range aliases {
		aliasIDToName[al.ID] = al.Name
	}
	for _, b := range bindings {
		if name, ok := aliasIDToName[b.AliasID]; ok {
			aliasByName[name] = append(aliasByName[name], router.AliasBinding{
				ChannelID: b.ChannelID, UpstreamModel: b.UpstreamModel, Priority: b.Priority, Weight: b.Weight,
			})
		}
	}

	// 计算模型尝试序列（与 relay.modelSequence 口径一致）
	type modelEntry struct {
		name   string
		reason string
	}
	seq := []modelEntry{{name: model, reason: "primary"}}
	var fb store.ModelFallback
	if (token == nil || !token.DisableFallback) && a.opt.DB.Where("model = ?", model).First(&fb).Error == nil {
		budgetTrigger := token != nil && fb.BudgetThreshold > 0 && token.Quota > 0 && (token.Quota-token.UsedQuota) < fb.BudgetThreshold
		if budgetTrigger {
			seq = seq[:0]
		}
		for _, target := range fb.Fallbacks {
			reason := "channel_exhausted"
			if budgetTrigger && len(seq) == 0 {
				reason = "budget_threshold"
			}
			seq = append(seq, modelEntry{name: target, reason: reason})
		}
		if len(seq) == 0 {
			seq = []modelEntry{{name: model, reason: "primary"}}
		}
	}

	protocols := simulateCandidateProtocols(protocol)
	deterministicRouter := router.New(1)

	for _, entry := range seq {
		allowed := token == nil || len(token.AllowedModels) == 0 || containsString(token.AllowedModels, entry.name)
		step := simulatedStep{
			Model: entry.name, Reason: entry.reason, Source: "none",
			Allowed: allowed, Candidates: []simulatedCandidate{},
		}
		var cands []router.Candidate
		if ab, ok := aliasByName[entry.name]; ok && len(ab) > 0 {
			step.Source = "alias"
			cands = deterministicRouter.RouteAlias(ab, byID, protocols...)
		} else {
			cands = deterministicRouter.Route(entry.name, channels, protocols...)
			if len(cands) > 0 {
				step.Source = "channel"
			}
		}
		if protocol == store.ProtocolResponses {
			cands = orderNativeResponsesFirst(cands)
		}
		for _, cand := range cands {
			ch := cand.Channel
			chProto := ch.Protocol
			if chProto == "" {
				chProto = inferLegacyProtocol(ch)
			}
			bridged := protocol == store.ProtocolResponses && !router.SupportsProtocol(ch, store.ProtocolResponses)
			bState := breaker.StateActive
			if a.opt.Breaker != nil {
				bState = a.opt.Breaker.State(ch.ID, cand.UpstreamModel).State
			}
			availKeys := 0
			if a.opt.Pool != nil {
				availKeys = health.AvailableKeyCount(keysByChannel[ch.ID], a.opt.Pool.StateMachine().State)
			} else {
				availKeys = len(keysByChannel[ch.ID])
			}
			routable := allowed && resp.BlockedReason == "" && bState != breaker.StateOpen && availKeys > 0
			if routable && !resp.WillRoute {
				resp.WillRoute = true
				resp.PrimaryTarget = ch.Name + " / " + cand.UpstreamModel
			}
			step.Candidates = append(step.Candidates, simulatedCandidate{
				ChannelID:     ch.ID,
				ChannelName:   ch.Name,
				Protocol:      chProto,
				UpstreamModel: cand.UpstreamModel,
				Bridged:       bridged,
				Priority:      cand.Priority,
				Weight:        cand.Weight,
				BreakerState:  bState,
				AvailableKeys: availKeys,
				TotalKeys:     int(keyTotals[ch.ID]),
				Routable:      routable,
			})
		}
		resp.Steps = append(resp.Steps, step)
	}

	ok(c, resp)
}

func simulateCandidateProtocols(protocol string) []string {
	if protocol == store.ProtocolResponses {
		return []string{store.ProtocolResponses, store.ProtocolChat}
	}
	return []string{protocol}
}

func orderNativeResponsesFirst(cands []router.Candidate) []router.Candidate {
	native := make([]router.Candidate, 0, len(cands))
	fallback := make([]router.Candidate, 0, len(cands))
	for _, c := range cands {
		if router.SupportsProtocol(c.Channel, store.ProtocolResponses) {
			native = append(native, c)
		} else {
			fallback = append(fallback, c)
		}
	}
	return append(native, fallback...)
}

func inferLegacyProtocol(ch *store.Channel) string {
	switch {
	case ch.SupportsGemini:
		return store.ProtocolGemini
	case ch.SupportsAnthropic:
		return store.ProtocolAnthropic
	case ch.SupportsResponses:
		return store.ProtocolResponses
	default:
		return store.ProtocolChat
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}
