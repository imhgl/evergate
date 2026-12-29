package relay

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func newResponsesToolRegistry() *responsesToolRegistry {
	return &responsesToolRegistry{
		byUpstream:         make(map[string]responsesToolIdentity),
		upstreamByOriginal: make(map[string]string),
		used:               make(map[string]bool),
	}
}

func responsesToolOriginalKey(namespace, name string, custom bool) string {
	return normalizeResponsesNamespace(namespace) + "\x00" + name + "\x00" + strconv.FormatBool(custom)
}

func normalizeResponsesNamespace(namespace string) string {
	if namespace == "functions" {
		return ""
	}
	return namespace
}

func (r *responsesToolRegistry) Register(name, namespace string, custom bool) (string, error) {
	identity := responsesToolIdentity{Name: name, Namespace: normalizeResponsesNamespace(namespace), Custom: custom}
	originalKey := responsesToolOriginalKey(identity.Namespace, name, custom)
	if existing, ok := r.upstreamByOriginal[originalKey]; ok {
		if previous := r.byUpstream[existing]; previous != identity {
			return "", fmt.Errorf("responses tool %q in namespace %q has conflicting declarations", name, identity.Namespace)
		}
		return existing, nil
	}

	candidate := chatToolUpstreamName(identity.Namespace, name, custom)
	if len(candidate) > 64 {
		return "", fmt.Errorf("responses tool %q in namespace %q cannot map to a valid Chat tool name", name, identity.Namespace)
	}
	if r.used[candidate] {
		return "", fmt.Errorf("responses tool %q in namespace %q maps to an already used Chat tool name %q", name, identity.Namespace, candidate)
	}
	identity.UpstreamName = candidate
	r.used[candidate] = true
	r.upstreamByOriginal[originalKey] = candidate
	r.byUpstream[candidate] = identity
	return candidate, nil
}

func (r *responsesToolRegistry) Identity(upstreamName string) responsesToolIdentity {
	if identity, ok := r.byUpstream[upstreamName]; ok {
		return identity
	}
	return responsesToolIdentity{Name: upstreamName, UpstreamName: upstreamName}
}

func (r *responsesToolRegistry) UpstreamName(namespace, name string, custom bool) string {
	normalized := normalizeResponsesNamespace(namespace)
	if upstreamName, ok := r.upstreamByOriginal[responsesToolOriginalKey(normalized, name, custom)]; ok {
		return upstreamName
	}
	return chatToolUpstreamName(normalized, name, custom)
}

func sanitizeChatToolName(value string) string {
	var sb strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			sb.WriteRune(r)
		default:
			sb.WriteByte('_')
		}
	}
	if sb.Len() == 0 {
		return "_"
	}
	return sb.String()
}

func chatToolUpstreamName(namespace, name string, custom bool) string {
	segments := make([]string, 0, 2)
	if namespace != "" {
		segments = append(segments, sanitizeChatToolName(namespace))
	}
	segments = append(segments, sanitizeChatToolName(name))
	base := strings.Join(segments, "__")
	if len(base) <= 64 {
		return base
	}
	suffix := "_" + responseItemID("t", responsesToolOriginalKey(namespace, name, custom))[2:]
	if len(suffix) >= 64 {
		return suffix[:64]
	}
	return base[:64-len(suffix)] + suffix
}

func responsesToolsToChat(tools []responsesTool, namespace string) ([]chatTool, *responsesToolRegistry, error) {
	out := make([]chatTool, 0, len(tools))
	registry := newResponsesToolRegistry()
	if err := appendResponsesToolsToChat(&out, tools, namespace, registry); err != nil {
		return nil, nil, err
	}
	return out, registry, nil
}

func appendResponsesToolsToChat(out *[]chatTool, tools []responsesTool, namespace string, registry *responsesToolRegistry) error {
	for _, tool := range tools {
		switch tool.Type {
		case "function", "local_shell", "shell", "apply_patch":
			// local_shell / shell / apply_patch 是客户端侧执行的工具：模型只负责发起调用（与 function 同形），
			// 执行方在客户端，语义可以等价桥接；响应侧按 SourceType 还原为原始 item 类型。
			sourceType := ""
			toolName := tool.Name
			if tool.Type != "function" {
				sourceType = tool.Type
				if toolName == "" {
					toolName = sourceType
				}
			}
			upstreamName, err := registry.Register(toolName, namespace, false)
			if err != nil {
				return err
			}
			identity := registry.byUpstream[upstreamName]
			identity.SourceType = sourceType
			registry.byUpstream[upstreamName] = identity
			description := tool.Description
			if description == "" && sourceType != "" {
				description = "Client-side " + sourceType + " tool. The client executes the call; emit a JSON object matching the parameters."
			}
			parameters := tool.Parameters
			if parameters == nil && sourceType != "" {
				parameters = clientSideToolParameters(sourceType)
			}
			if !containsChatTool(*out, upstreamName) {
				*out = append(*out, chatTool{Type: "function", Function: chatFunction{
					Name: upstreamName, Description: description, Strict: tool.Strict, Parameters: parameters,
				}})
			}
		case "namespace":
			nestedNamespace := tool.Name
			if nestedNamespace == "functions" {
				nestedNamespace = ""
			}
			if err := appendResponsesToolsToChat(out, tool.Tools, nestedNamespace, registry); err != nil {
				return err
			}
		case "web_search", "tool_search":
			// OpenAI 内置工具：Chat Completions 没有对应形态。web_search 的 external 变体会让模型
			// 真的去抓网页，静默丢弃会改变语义，必须显式拒绝；其余只是让模型「搜索 / 联网」的元工具，
			// 丢弃后 function 工具仍逐个传给上游，模型直接调用即可，属于可接受的降级。
			if tool.External != nil && *tool.External {
				return fmt.Errorf("responses web_search tool is not supported by Chat Completions upstreams")
			}
		case "custom":
			function, err := customToolChatFunction(tool)
			if err != nil {
				return err
			}
			upstreamName, err := registry.Register(tool.Name, namespace, true)
			if err != nil {
				return err
			}
			function.Name = upstreamName
			if !containsChatTool(*out, upstreamName) {
				*out = append(*out, chatTool{Type: "function", Function: function})
			}
		default:
			return fmt.Errorf("responses tool type %q cannot be bridged to Chat Completions; route this model to a channel with native Responses support", tool.Type)
		}
	}
	return nil
}

// clientSideToolParameters 为无 parameters 的客户端侧工具给出最小可用 schema：
// local_shell / shell 的调用参数是 action 对象，apply_patch 是 operation 字符串。
func clientSideToolParameters(sourceType string) map[string]any {
	if sourceType == "apply_patch" {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"operation": map[string]any{"type": "string", "description": "The apply_patch operation payload."},
			},
			"required":             []string{"operation"},
			"additionalProperties": false,
		}
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "object",
				"description": "The shell action to execute on the client (command, cwd, env, timeout_ms).",
			},
		},
		"required":             []string{"action"},
		"additionalProperties": false,
	}
}

func containsChatTool(tools []chatTool, name string) bool {
	for _, tool := range tools {
		if tool.Function.Name == name {
			return true
		}
	}
	return false
}

func customToolChatFunction(tool responsesTool) (chatFunction, error) {
	if tool.Async != nil && *tool.Async {
		return chatFunction{}, fmt.Errorf("responses async custom tool %q is not supported", tool.Name)
	}
	if tool.DeferLoad != nil && *tool.DeferLoad {
		return chatFunction{}, fmt.Errorf("responses deferred custom tool %q is not supported", tool.Name)
	}
	for _, caller := range tool.Callers {
		if caller != "direct" {
			return chatFunction{}, fmt.Errorf("responses custom tool %q caller %q is not supported", tool.Name, caller)
		}
	}
	inputDescription := "Raw input for this custom tool, passed as a plain string."
	if len(tool.Format) > 0 && string(tool.Format) != "null" {
		var format struct {
			Type       string `json:"type"`
			Syntax     string `json:"syntax"`
			Definition string `json:"definition"`
		}
		if err := json.Unmarshal(tool.Format, &format); err != nil {
			return chatFunction{}, fmt.Errorf("invalid Responses custom tool %q format: %w", tool.Name, err)
		}
		switch format.Type {
		case "", "text":
			if format.Syntax != "" || format.Definition != "" {
				return chatFunction{}, fmt.Errorf("responses custom tool %q text format cannot carry grammar fields", tool.Name)
			}
		case "grammar":
			if format.Syntax != "lark" && format.Syntax != "regex" {
				return chatFunction{}, fmt.Errorf("responses custom tool %q grammar syntax %q is not supported", tool.Name, format.Syntax)
			}
			if strings.TrimSpace(format.Definition) == "" {
				return chatFunction{}, fmt.Errorf("responses custom tool %q grammar definition cannot be empty", tool.Name)
			}
			inputDescription += " It must match grammar syntax: " + format.Syntax + ".\ngrammar definition:\n" + format.Definition
		default:
			return chatFunction{}, fmt.Errorf("responses custom tool %q format %q is not supported", tool.Name, format.Type)
		}
	}
	strict := false
	return chatFunction{
		Name:        tool.Name,
		Description: tool.Description,
		Strict:      &strict,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"input": map[string]any{
					"type":        "string",
					"description": inputDescription,
				},
			},
			"required":             []string{"input"},
			"additionalProperties": false,
		},
	}, nil
}

func responsesToolChoiceToChat(choice any, registry *responsesToolRegistry) any {
	choiceMap, ok := choice.(map[string]any)
	if !ok {
		return choice
	}
	name, _ := choiceMap["name"].(string)
	if name == "" {
		return choice
	}
	namespace, _ := choiceMap["namespace"].(string)
	if choiceMap["type"] == "custom" {
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": registry.UpstreamName(namespace, name, true)},
		}
	}
	if choiceMap["type"] == "function" {
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": registry.UpstreamName(namespace, name, false)},
		}
	}
	return choice
}
