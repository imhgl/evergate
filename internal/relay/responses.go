package relay

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"evergate/internal/router"

	"github.com/gin-gonic/gin"
)

const responsesProtocol = "responses"
const responsesToolIdentitiesKey = "evergate.responses_tool_identities"
const responsesNativeKey = "evergate.responses_native"
const responsesOriginalBodyKey = "evergate.responses_original_body"
const responsesBridgeBodyKey = "evergate.responses_bridge_body"

// responsesForceBridgeKey 在一次请求内记住「原生 Responses 上游拒绝了 input item」，
// 同渠道后续尝试改用 Chat 桥接。
const responsesForceBridgeKey = "evergate.responses_force_bridge"

type responsesToolIdentity struct {
	Name         string
	Namespace    string
	Custom       bool
	UpstreamName string
	// SourceType 是客户端声明的原始工具类型（local_shell / shell / apply_patch），
	// 响应侧据此还原为对应的 Responses item 类型；空表示 function / custom。
	SourceType string
}

type responsesParsedInput struct {
	Items           []responsesInputItem
	AdditionalTools []responsesTool
	ReasoningEffort string
}

type responsesToolRegistry struct {
	byUpstream         map[string]responsesToolIdentity
	upstreamByOriginal map[string]string
	used               map[string]bool
	// echo 是客户端请求里需要在合成响应中原样回显的字段（官方 Response 对象必填）。
	echo responsesEcho
}

// responsesEcho 是官方 Response 对象要求必填、且应与请求一致的顶层字段。
type responsesEcho struct {
	Instructions      string
	Tools             json.RawMessage
	ToolChoice        json.RawMessage
	ParallelToolCalls *bool
	Metadata          json.RawMessage
	Temperature       *float64
	TopP              *float64
	Reasoning         json.RawMessage
}

type responsesInputItem struct {
	Type      string                     `json:"type"`
	ID        string                     `json:"id"`
	Role      string                     `json:"role"`
	CallID    string                     `json:"call_id"`
	Name      string                     `json:"name"`
	Namespace string                     `json:"namespace"`
	Arguments string                     `json:"arguments"`
	Input     string                     `json:"input"`
	Content   json.RawMessage            `json:"content"`
	Output    json.RawMessage            `json:"output"`
	Tools     []responsesTool            `json:"tools"`
	Reasoning map[string]json.RawMessage `json:"reasoning"`
}

type responsesTextPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Refusal  string          `json:"refusal"`
	ImageURL json.RawMessage `json:"image_url"`
	FileID   string          `json:"file_id"`
	Detail   string          `json:"detail"`
}

type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Strict      *bool           `json:"strict"`
	Parameters  map[string]any  `json:"parameters"`
	Tools       []responsesTool `json:"tools"`
	External    *bool           `json:"external_web_access"`
	Async       *bool           `json:"async"`
	Format      json.RawMessage `json:"format"`
	DeferLoad   *bool           `json:"defer_loading"`
	Callers     []string        `json:"allowed_callers"`
}

type responsesRequest struct {
	Model             string                     `json:"model"`
	Instructions      string                     `json:"instructions"`
	Input             json.RawMessage            `json:"input"`
	Tools             []responsesTool            `json:"tools"`
	ToolChoice        any                        `json:"tool_choice"`
	ParallelToolCalls *bool                      `json:"parallel_tool_calls"`
	MaxOutputTokens   *int                       `json:"max_output_tokens"`
	Temperature       *float64                   `json:"temperature"`
	TopP              *float64                   `json:"top_p"`
	Stream            bool                       `json:"stream"`
	Reasoning         map[string]json.RawMessage `json:"reasoning"`
	Store             *bool                      `json:"store"`
	Include           []string                   `json:"include"`
	PromptCacheKey    string                     `json:"prompt_cache_key"`
	// StreamOptions.include_usage 映射为 Chat Completions 的 stream_options（Codex 默认会发）。
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Text *struct {
		Verbosity string          `json:"verbosity"`
		Format    json.RawMessage `json:"format"`
	} `json:"text"`
	Metadata       map[string]any    `json:"metadata"`
	ClientMetadata map[string]string `json:"client_metadata"`
}

type chatRequest struct {
	Model             string             `json:"model"`
	Messages          []chatMessage      `json:"messages"`
	Tools             []chatTool         `json:"tools,omitempty"`
	ToolChoice        any                `json:"tool_choice,omitempty"`
	ParallelToolCalls *bool              `json:"parallel_tool_calls,omitempty"`
	MaxTokens         *int               `json:"max_tokens,omitempty"`
	Temperature       *float64           `json:"temperature,omitempty"`
	TopP              *float64           `json:"top_p,omitempty"`
	ResponseFormat    json.RawMessage    `json:"response_format,omitempty"`
	Stream            bool               `json:"stream"`
	StreamOptions     *chatStreamOptions `json:"stream_options,omitempty"`
	ReasoningEffort   string             `json:"reasoning_effort,omitempty"`
	Verbosity         string             `json:"verbosity,omitempty"`
}

type chatStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content,omitempty"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	// ToolName 仅用于工具配对修复，不进入上游请求体。
	ToolName string `json:"-"`
}

// chatContentPart 是 Chat Completions 的多模态 content 数组元素；三条入站桥接共用，
// 中间格式只认 OpenAI 形态：文本与 image_url（data URL / http(s) / file_id: 前缀）。
type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}

type chatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func textPart(text string) chatContentPart {
	return chatContentPart{Type: "text", Text: text}
}

// joinParts 全文本时退回 string（与改前输出形态字节级一致），否则给 content 数组。
func joinParts(parts []chatContentPart) any {
	for i := range parts {
		if parts[i].Type != "text" {
			return parts
		}
	}
	var sb strings.Builder
	for _, part := range parts {
		sb.WriteString(part.Text)
	}
	return sb.String()
}

type chatTool struct {
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Strict      *bool          `json:"strict,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type chatToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function chatCallFunc `json:"function"`
}

type chatCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// HandleResponses 处理 OpenAI Responses API：Responses 能力渠道原生透传，
// 其余渠道在 dispatch 阶段回落到 Chat Completions 桥接。
func (r *Relay) HandleResponses(c *gin.Context) {
	start := r.opt.Now()
	hit := &hitRecord{}
	req := r.beginRequest(c, "responses")
	defer req.end()
	c.Set("evergate.protocol", responsesProtocol)
	body, err := readRelayRequestBody(c)
	if err != nil {
		status, errType, message := requestBodyReadError(err)
		r.recordRequestMetrics(c, status, errType)
		writeOpenAIError(c, status, errType, errType, message)
		req.setResult(nil, status, errType, message)
		return
	}
	if _, _, ok := parseChatRequest(body); !ok {
		r.recordRequestMetrics(c, http.StatusBadRequest, "invalid_request_error")
		const msg = "request body must be a JSON object with a model field"
		writeOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid_request_error", msg)
		req.setResult(nil, http.StatusBadRequest, "invalid_request_error", msg)
		return
	}
	_ = c.Request.Body.Close()
	c.Request.Body = io.NopCloser(strings.NewReader(string(body)))
	setResponsesOriginalBody(c, body)

	trace, status, errType, errMsg := r.dispatch(c, hit)
	r.finishRequest(c, start, hit, trace, status, errType, errMsg)
	req.setResult(trace, status, errType, errMsg)
}

func responsesToChat(body []byte) ([]byte, *responsesToolRegistry, error) {
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, nil, fmt.Errorf("request body must be valid JSON: %w", err)
	}
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, nil, fmt.Errorf("request body must be valid JSON: %w", err)
	}
	if req.Model == "" {
		return nil, nil, fmt.Errorf("model must not be empty")
	}
	out := chatRequest{
		Model:             req.Model,
		ParallelToolCalls: req.ParallelToolCalls, MaxTokens: req.MaxOutputTokens,
		Temperature: req.Temperature, TopP: req.TopP, Stream: req.Stream,
	}
	// text.format 是结构化输出声明：不映射等于静默丢语义。text 变体没有约束，跳过。
	if req.Text != nil && len(req.Text.Format) > 0 && !isJSONNull(req.Text.Format) {
		format, err := responsesTextFormatToChat(req.Text.Format)
		if err != nil {
			return nil, nil, err
		}
		if format != nil {
			out.ResponseFormat = format
		}
	}
	if req.StreamOptions != nil && req.Stream {
		out.StreamOptions = &chatStreamOptions{IncludeUsage: req.StreamOptions.IncludeUsage}
	}
	if req.Instructions != "" {
		out.Messages = append(out.Messages, chatMessage{Role: "system", Content: req.Instructions})
	}
	parsedInput, err := parseResponsesInput(req.Input)
	if err != nil {
		return nil, nil, err
	}
	allTools := make([]responsesTool, 0, len(req.Tools)+len(parsedInput.AdditionalTools))
	allTools = append(allTools, req.Tools...)
	allTools = append(allTools, parsedInput.AdditionalTools...)
	tools, toolRegistry, err := responsesToolsToChat(allTools, "")
	if err != nil {
		return nil, nil, err
	}
	out.Tools = tools
	toolRegistry.echo = responsesEcho{
		Instructions: req.Instructions, ParallelToolCalls: req.ParallelToolCalls,
		Temperature: req.Temperature, TopP: req.TopP, Reasoning: req.Reasoning["effort"],
	}
	toolRegistry.echo.Tools = rawOrDefault(wire, "tools")
	toolRegistry.echo.ToolChoice = rawOrDefault(wire, "tool_choice")
	toolRegistry.echo.Metadata = rawOrDefault(wire, "metadata")
	inputMessages, merr := responsesItemsToMessages(parsedInput.Items, toolRegistry)
	if merr != nil {
		return nil, nil, merr
	}
	out.Messages = append(out.Messages, inputMessages...)
	out.Messages = normalizeChatToolMessages(out.Messages)
	out.ToolChoice = responsesToolChoiceToChat(req.ToolChoice, toolRegistry)
	if raw, ok := req.Reasoning["effort"]; ok {
		var effort string
		if json.Unmarshal(raw, &effort) == nil && effort != "" {
			out.ReasoningEffort = effort
		}
	}
	if parsedInput.ReasoningEffort != "" {
		out.ReasoningEffort = parsedInput.ReasoningEffort
	}
	if req.Text != nil && req.Text.Verbosity != "" {
		out.Verbosity = req.Text.Verbosity
	}
	converted, err := json.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	return converted, toolRegistry, nil
}

// responsesTextFormatToChat 把 Responses 的 text.format 映射为 Chat 的 response_format。
// json_schema → {"type":"json_schema","json_schema":{name,strict,schema}}；json_object / text 同名。
func responsesTextFormatToChat(raw json.RawMessage) (json.RawMessage, error) {
	var format struct {
		Type   string          `json:"type"`
		Name   string          `json:"name"`
		Strict *bool           `json:"strict"`
		Schema json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(raw, &format); err != nil {
		return nil, fmt.Errorf("text.format must be an object: %w", err)
	}
	switch format.Type {
	case "", "text":
		return nil, nil
	case "json_object":
		return json.Marshal(map[string]any{"type": "json_object"})
	case "json_schema":
		if len(format.Schema) == 0 || isJSONNull(format.Schema) {
			return nil, fmt.Errorf("text.format of type json_schema requires a schema")
		}
		var schema any
		if err := json.Unmarshal(format.Schema, &schema); err != nil {
			return nil, fmt.Errorf("text.format.schema must be a JSON object: %w", err)
		}
		strict := false
		if format.Strict != nil {
			strict = *format.Strict
		}
		name := format.Name
		if name == "" {
			name = "response"
		}
		return json.Marshal(map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": name, "strict": strict, "schema": schema},
		})
	default:
		return nil, fmt.Errorf("unsupported text.format.type %q", format.Type)
	}
}

// rawOrDefault 返回请求里的原始字段；缺失时用给定默认值占位（官方 Response 必填字段允许 null）。
func rawOrDefault(wire map[string]json.RawMessage, key string) json.RawMessage {
	if raw, ok := wire[key]; ok && len(raw) > 0 {
		return raw
	}
	switch key {
	case "tools":
		return json.RawMessage("[]")
	default:
		return json.RawMessage("null")
	}
}

// parallelToolCallsOrDefault：官方缺省 true。请求省略时 OpenAI 回显 true 而不是 null。
func (e responsesEcho) parallelToolCallsOrDefault() *bool {
	if e.ParallelToolCalls != nil {
		return e.ParallelToolCalls
	}
	value := true
	return &value
}

// toolChoiceOrDefault：官方缺省 "auto"。省略与显式 null 都回显缺省值。
func (e responsesEcho) toolChoiceOrDefault() json.RawMessage {
	if len(e.ToolChoice) == 0 || isJSONNull(e.ToolChoice) {
		return json.RawMessage(`"auto"`)
	}
	return e.ToolChoice
}

// metadataOrDefault：官方是对象。省略与显式 null 都回 {}——数组 / null 会让 SDK 的 map[string]string 反序列化失败。
func (e responsesEcho) metadataOrDefault() json.RawMessage {
	if len(e.Metadata) == 0 || isJSONNull(e.Metadata) {
		return json.RawMessage("{}")
	}
	return e.Metadata
}

func parseResponsesInput(raw json.RawMessage) (responsesParsedInput, error) {
	if len(raw) == 0 {
		return responsesParsedInput{}, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		content, err := json.Marshal(text)
		if err != nil {
			return responsesParsedInput{}, err
		}
		return responsesParsedInput{Items: []responsesInputItem{{Type: "message", Role: "user", Content: content}}}, nil
	}
	var items []responsesInputItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return responsesParsedInput{}, fmt.Errorf("input must be a string or an array of items: %w", err)
	}
	result := responsesParsedInput{Items: items}
	for _, item := range items {
		switch item.Type {
		case "additional_tools":
			result.AdditionalTools = append(result.AdditionalTools, item.Tools...)
		case "configuration_update":
			if raw, ok := item.Reasoning["effort"]; ok {
				var effort string
				if json.Unmarshal(raw, &effort) == nil && effort != "" {
					result.ReasoningEffort = effort
				}
			}
		}
	}
	return result, nil
}

func responsesItemsToMessages(items []responsesInputItem, registry *responsesToolRegistry) ([]chatMessage, error) {
	messages := make([]chatMessage, 0, len(items))
	assistantWithTools := -1
	for _, item := range items {
		switch item.Type {
		case "", "message":
			role := item.Role
			if role == "developer" {
				role = "system"
			}
			if role == "assistant" {
				// 官方 OutputContent 里的 refusal / summary_text 是合法历史；refusal 作为文本保留语义，
				// summary 是推理摘要，Chat 无等价物，跳过。
				if text, ok, err := responsesAssistantHistoryText(item.Content); err != nil {
					return nil, err
				} else if ok {
					if text != "" {
						messages = append(messages, chatMessage{Role: "assistant", Content: text})
					}
					assistantWithTools = -1
					continue
				}
			}
			content, cerr := contentText(item.Content)
			if cerr != nil {
				return nil, cerr
			}
			msg := chatMessage{Role: role, Content: content}
			messages = append(messages, msg)
			assistantWithTools = -1
		case "additional_tools", "configuration_update":
			// 已在 parseResponsesInput / tools registry 阶段处理。
		case "function_call":
			name := registry.UpstreamName(item.Namespace, item.Name, false)
			appendToolCall(&messages, &assistantWithTools, item.CallID, name, item.Arguments)
		case "custom_tool_call":
			arguments, err := json.Marshal(map[string]string{"input": item.Input})
			if err != nil {
				return nil, err
			}
			name := registry.UpstreamName(item.Namespace, item.Name, true)
			appendToolCall(&messages, &assistantWithTools, item.CallID, name, string(arguments))
		case "function_call_output":
			output, oerr := outputText(item.Output)
			if oerr != nil {
				return nil, oerr
			}
			messages = append(messages, chatMessage{Role: "tool", ToolCallID: item.CallID, ToolName: item.Name, Content: output})
			assistantWithTools = -1
		case "custom_tool_call_output":
			output, oerr := outputText(item.Output)
			if oerr != nil {
				return nil, oerr
			}
			messages = append(messages, chatMessage{Role: "tool", ToolCallID: item.CallID, ToolName: item.Name, Content: output})
			assistantWithTools = -1
		case "local_shell_call", "shell_call", "apply_patch_call":
			// Codex 执行本地命令后的调用记录：Chat 中间格式没有对应 item，但上游需要看到「工具被调用过」
			// 才能理解随后的 output。把整个 item 原样序列化为 arguments（字段名随 Codex 版本变，不重新解释），
			// 工具名取 item 类型去 _call 后缀（与声明侧 local_shell / shell / apply_patch 工具同名）；
			// 随后的 *_output 由下一个分支按 call_id 配对。
			arguments, aerr := json.Marshal(item)
			if aerr != nil {
				return nil, aerr
			}
			appendToolCall(&messages, &assistantWithTools, item.CallID, shellCallToolName(item.Type), string(arguments))
		case "local_shell_call_output", "shell_call_output", "apply_patch_call_output":
			output, oerr := outputText(item.Output)
			if oerr != nil {
				return nil, oerr
			}
			messages = append(messages, chatMessage{
				Role: "tool", ToolCallID: item.CallID,
				ToolName: shellCallToolName(strings.TrimSuffix(item.Type, "_output")),
				Content:  output,
			})
			assistantWithTools = -1
		case "reasoning", "mcp_approval_response", "mcp_list_tools", "mcp_call":
			// reasoning 是推理记录（EverGate 不桥接 encrypted reasoning）；MCP 列表 / 调用 / 审批回复是
			// Codex 与 MCP 服务端之间的协议项，不是给模型看的对话内容：全部跳过。
		case "ghost_snapshot", "ghost_apply_patch", "item_reference", "mcp_approval_request",
			"apply_patch_approval_request", "exec_approval_request", "request_permissions_tool",
			"computer_call", "computer_call_output", "file_search_call", "code_interpreter_call",
			"image_generation_call", "tool_search_call", "tool_search_output", "web_search_call":
			// Codex 内部审批 / 引用类 item 与 OpenAI 服务端内置工具的历史记录：Chat 中间格式没有等价形态，
			// 且不是对话内容，桥接时跳过——function 工具自身的调用与结果仍由下面的分支按 call_id 配对。
		default:
			return nil, fmt.Errorf("responses input item type %q cannot be bridged to Chat Completions; route this model to a channel with native Responses support", item.Type)
		}
	}
	return messages, nil
}

// shellCallToolName 把 Codex 本地命令 item 类型映射为合法的 Chat 函数名（只保留字母数字与下划线）。
func shellCallToolName(itemType string) string {
	name := strings.TrimSuffix(itemType, "_call")
	return strings.ReplaceAll(strings.ReplaceAll(name, "-", "_"), " ", "_")
}

// appendToolCall 把工具调用并入一条 assistant 消息；只带 tool_calls 的 assistant 消息 content 显式给空串：
// OpenAI 接受缺省，但严格校验的上游（如 command-code-goat 的 Zod 校验）要求 content 为字符串（T208）。
func appendToolCall(msgs *[]chatMessage, assistantWithTools *int, callID, name, arguments string) {
	if *assistantWithTools < 0 {
		*msgs = append(*msgs, chatMessage{Role: "assistant", Content: ""})
		*assistantWithTools = len(*msgs) - 1
	}
	(*msgs)[*assistantWithTools].ToolCalls = append((*msgs)[*assistantWithTools].ToolCalls, chatToolCall{
		ID: callID, Type: "function",
		Function: chatCallFunc{Name: name, Arguments: arguments},
	})
}

func contentText(raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	var parts []responsesTextPart
	if json.Unmarshal(raw, &parts) == nil {
		out := make([]chatContentPart, 0, len(parts))
		for _, part := range parts {
			switch part.Type {
			case "", "input_text", "output_text":
				out = append(out, textPart(part.Text))
			case "input_image":
				url, err := responsesImageURL(part)
				if err != nil {
					return nil, err
				}
				out = append(out, chatContentPart{Type: "image_url", ImageURL: &chatImageURL{URL: url, Detail: part.Detail}})
			default:
				return nil, fmt.Errorf("unsupported Responses content part type %q", part.Type)
			}
		}
		return joinParts(out), nil
	}
	return nil, fmt.Errorf("unsupported Responses content format")
}

// responsesAssistantHistoryText 处理 assistant 历史里的 OutputContent：只含 output_text / refusal /
// summary_text 时返回拼接文本（refusal 原样保留，summary_text 跳过）；含 input_image 等非输出 part
// 时返回 ok=false 交回通用 contentText 报错。
func responsesAssistantHistoryText(raw json.RawMessage) (string, bool, error) {
	if len(raw) == 0 {
		return "", false, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return "", false, nil
	}
	var parts []responsesTextPart
	if json.Unmarshal(raw, &parts) != nil {
		return "", false, nil
	}
	var sb strings.Builder
	for _, part := range parts {
		switch part.Type {
		case "", "output_text", "input_text":
			sb.WriteString(part.Text)
		case "refusal":
			sb.WriteString(part.Refusal)
		case "summary_text":
			// 推理摘要：不是对话内容。
		default:
			return "", false, nil
		}
	}
	return sb.String(), true, nil
}

// responsesImageURL 把 input_image 的 image_url（字符串）或 file_id 转为 Chat 的 image_url.url。
func responsesImageURL(part responsesTextPart) (string, error) {
	if len(part.ImageURL) > 0 && !isJSONNull(part.ImageURL) {
		var url string
		if err := json.Unmarshal(part.ImageURL, &url); err != nil || url == "" {
			return "", fmt.Errorf("input_image.image_url must be a non-empty string")
		}
		return url, nil
	}
	if part.FileID != "" {
		return "file_id:" + part.FileID, nil
	}
	return "", fmt.Errorf("input_image requires image_url or file_id")
}

func outputText(raw json.RawMessage) (any, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	return contentText(raw)
}

func isResponsesRequest(c *gin.Context) bool {
	v, _ := c.Get("evergate.protocol")
	s, _ := v.(string)
	return s == responsesProtocol
}

func isResponsesNative(c *gin.Context) bool {
	value, _ := c.Get(responsesNativeKey)
	native, _ := value.(bool)
	return native
}

func setResponsesOriginalBody(c *gin.Context, body []byte) {
	c.Set(responsesOriginalBodyKey, append([]byte(nil), body...))
}

func responsesOriginalBody(c *gin.Context) []byte {
	value, _ := c.Get(responsesOriginalBodyKey)
	body, _ := value.([]byte)
	return body
}

func setResponsesBridgeBody(c *gin.Context, body []byte) {
	c.Set(responsesBridgeBodyKey, append([]byte(nil), body...))
}

func responsesBridgeBody(c *gin.Context) ([]byte, bool) {
	value, exists := c.Get(responsesBridgeBodyKey)
	if !exists {
		return nil, false
	}
	body, _ := value.([]byte)
	if body == nil {
		return nil, false
	}
	return body, true
}

func clearResponsesBridgeBody(c *gin.Context) {
	c.Set(responsesBridgeBodyKey, []byte(nil))
}

func anyResponsesNative(candidates []router.Candidate) bool {
	for _, candidate := range candidates {
		if candidate.Channel.SupportsResponses {
			return true
		}
	}
	return false
}

func preferResponsesNative(candidates []router.Candidate) []router.Candidate {
	out := append([]router.Candidate(nil), candidates...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			leftNative, rightNative := out[j-1].Channel.SupportsResponses, out[j].Channel.SupportsResponses
			if !leftNative && rightNative {
				out[j-1], out[j] = out[j], out[j-1]
			}
		}
	}
	return out
}

func responsesNeedsNativeBridge(body []byte) bool {
	var wire struct {
		PreviousResponseID string `json:"previous_response_id"`
		Background         *bool  `json:"background"`
		Store              *bool  `json:"store"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return true
	}
	return wire.PreviousResponseID != "" ||
		(wire.Background != nil && *wire.Background) ||
		(wire.Store != nil && *wire.Store)
}

// isUnsupportedResponsesInput 判断原生 Responses 上游是否明确表示「不支持该 input item」。
// 这类 400 不是客户端请求错误，而是上游 Responses 实现不完整；网关应回退到 Chat 桥接。
func isUnsupportedResponsesInput(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "unsupported_input_item") ||
		strings.Contains(lower, "item references need stored responses")
}

func responsesToolIdentities(c *gin.Context) *responsesToolRegistry {
	value, _ := c.Get(responsesToolIdentitiesKey)
	registry, _ := value.(*responsesToolRegistry)
	if registry == nil {
		return newResponsesToolRegistry()
	}
	return registry
}

func toolIdentity(registry *responsesToolRegistry, name string) responsesToolIdentity {
	return registry.Identity(name)
}

func customToolInput(arguments string) string {
	var wire struct {
		Input *string `json:"input"`
	}
	if err := json.Unmarshal([]byte(arguments), &wire); err == nil && wire.Input != nil {
		return *wire.Input
	}
	return arguments
}
