package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

func convertChatCompletionToResponses(body []byte, model string, now time.Time, registry *responsesToolRegistry) ([]byte, error) {
	var src struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
		Choices []struct {
			Message struct {
				Role      string          `json:"role"`
				Content   json.RawMessage `json:"content"`
				Refusal   json.RawMessage `json:"refusal"`
				ToolCalls []chatToolCall  `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage *usageWire `json:"usage"`
	}
	if err := json.Unmarshal(body, &src); err != nil {
		return nil, err
	}
	if len(src.Choices) > 1 {
		return nil, fmt.Errorf("upstream returned %d choices; EverGate bridges only the first choice", len(src.Choices))
	}
	output := make([]map[string]any, 0, 2)
	if len(src.Choices) > 0 {
		msg := src.Choices[0].Message
		content, err := chatMessageText(msg.Content)
		if err != nil {
			return nil, err
		}
		refusal := responsesRefusalText(msg.Refusal)
		if content == "" && refusal != "" {
			content = refusal
		}
		if content != "" {
			output = append(output, map[string]any{
				"id": responseItemID("msg", src.ID), "type": "message", "role": "assistant", "status": "completed",
				"content": []map[string]any{responsesOutputTextPart(content, refusal != "")},
			})
		}
		for i, call := range msg.ToolCalls {
			identity := toolIdentity(registry, call.Function.Name)
			callID := call.ID
			if callID == "" {
				callID = fmt.Sprintf("call_eg_%d", i+1)
			}
			responseItem := map[string]any{
				"call_id": callID, "name": identity.Name, "status": "completed",
			}
			if identity.Namespace != "" {
				responseItem["namespace"] = identity.Namespace
			}
			itemType, idPrefix := responsesCallItemType(identity)
			switch itemType {
			case "custom_tool_call":
				input := customToolInput(call.Function.Arguments)
				responseItem["id"] = responseItemID("ctc", callID)
				responseItem["type"] = itemType
				responseItem["input"] = input
			case "local_shell_call", "shell_call":
				responseItem["id"] = responseItemID(idPrefix, callID)
				responseItem["type"] = itemType
				responseItem["action"] = responsesCallAction(call.Function.Arguments)
			case "apply_patch_call":
				responseItem["id"] = responseItemID(idPrefix, callID)
				responseItem["type"] = itemType
				responseItem["operation"] = responsesCallOperation(call.Function.Arguments)
			default:
				responseItem["id"] = responseItemID("fc", callID)
				responseItem["type"] = itemType
				responseItem["arguments"] = call.Function.Arguments
			}
			output = append(output, responseItem)
		}
	}
	usage := responsesUsageMap(usageWire{}.normalize())
	if src.Usage != nil {
		usage = responsesUsageMap(src.Usage.normalize())
	}
	createdAt := src.Created
	responseID := responseItemID("resp", src.ID)
	if src.ID == "" {
		responseID = responseItemID("resp", fmt.Sprintf("%d", now.UnixNano()))
	}
	return json.Marshal(responsesEnvelope(responseID, createdAt, "completed", model, output, usage, nil, registry, now))
}

// responsesCallItemType 按工具注册时的原始声明还原 Responses item 类型：
// custom → custom_tool_call；local_shell / shell / apply_patch → 对应 *_call；其余 → function_call。
func responsesCallItemType(identity responsesToolIdentity) (itemType, idPrefix string) {
	switch identity.SourceType {
	case "custom", "":
		if identity.Custom {
			return "custom_tool_call", "ctc"
		}
		return "function_call", "fc"
	case "local_shell":
		return "local_shell_call", "lsc"
	case "shell":
		return "shell_call", "shc"
	case "apply_patch":
		return "apply_patch_call", "apc"
	default:
		return "function_call", "fc"
	}
}

// responsesCallAction 从 Chat arguments 里取 action 对象；模型按 schema 输出 {"action":{...}}，
// 也兼容直接把 action 对象当 arguments 的情况。
func responsesCallAction(arguments string) any {
	var wire map[string]any
	if json.Unmarshal([]byte(arguments), &wire) != nil {
		return map[string]any{}
	}
	if action, ok := wire["action"]; ok {
		if obj, ok := action.(map[string]any); ok {
			return obj
		}
	}
	return wire
}

// responsesCallOperation 从 Chat arguments 里取 apply_patch 的 operation 字符串。
func responsesCallOperation(arguments string) string {
	var wire struct {
		Operation string `json:"operation"`
	}
	if json.Unmarshal([]byte(arguments), &wire) == nil && wire.Operation != "" {
		return wire.Operation
	}
	return arguments
}

// responsesRefusalText 读取 Chat message.refusal（字符串或 null）。
func responsesRefusalText(raw json.RawMessage) string {
	if len(raw) == 0 || isJSONNull(raw) {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return ""
}

// responsesOutputTextPart 生成 output_text part；refusal 为 true 时同时带 refusal 字段，
// 让 Responses 客户端能按官方 OutputContent 识别拒答。
func responsesOutputTextPart(text string, refusal bool) map[string]any {
	part := map[string]any{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": []any{}}
	if refusal {
		part["refusal"] = text
	}
	return part
}

// responsesUsageMap 把归一化 usage 写成官方 Response.usage 形态（含 cached / reasoning 明细）。
func responsesUsageMap(n normalizedUsage) map[string]any {
	out := map[string]any{
		"input_tokens": n.Prompt, "output_tokens": n.Completion, "total_tokens": n.Total,
		"input_tokens_details":  map[string]any{"cached_tokens": n.CacheRead},
		"output_tokens_details": map[string]any{"reasoning_tokens": n.Reasoning},
	}
	if n.CacheWrite > 0 {
		out["cache_write_tokens"] = n.CacheWrite
		out["cache_write_tokens_details"] = map[string]any{}
	}
	return out
}

// responsesEnvelope 是官方 Response 对象的完整合成：14 个必填字段齐全，请求里声明过的字段原样回显。
func responsesEnvelope(id string, createdAt int64, status string, model string, output []map[string]any,
	usage map[string]any, errObj map[string]any, registry *responsesToolRegistry, now time.Time) map[string]any {
	if createdAt <= 0 {
		createdAt = now.Unix()
	}
	if usage == nil {
		usage = responsesUsageMap(usageWire{}.normalize())
	}
	echo := responsesEcho{}
	if registry != nil {
		echo = registry.echo
	}
	envelope := map[string]any{
		"id": id, "object": "response", "created_at": createdAt, "status": status, "model": model,
		"output": output, "error": errObj, "usage": usage, "store": false,
		"instructions": echo.Instructions, "parallel_tool_calls": echo.parallelToolCallsOrDefault(),
		"temperature": echo.Temperature, "top_p": echo.TopP, "metadata": echo.metadataOrDefault(),
		"tools": echo.Tools, "tool_choice": echo.toolChoiceOrDefault(),
		"access_programs": nil, "incomplete_details": nil, "reasoning": echo.Reasoning,
		"max_output_tokens": nil, "previous_response_id": nil, "prompt": nil, "truncation": "disabled",
	}
	if status == "completed" {
		envelope["completed_at"] = now.Unix()
	}
	return envelope
}

func responseItemID(prefix, source string) string {
	sum := sha256.Sum256([]byte(source))
	return prefix + "_" + hex.EncodeToString(sum[:12])
}
