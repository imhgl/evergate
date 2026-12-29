package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"evergate/internal/retry"
	"evergate/internal/router"
	"evergate/internal/store"
)

// streamNativeMessagesResponse 透传上游 Messages SSE：事件原样转发，
// 首个语义事件前可重试；EOF 早于 message_stop 视为流中断。
func (r *Relay) streamNativeMessagesResponse(c *gin.Context, resp *http.Response, key *store.ChannelKey, cand router.Candidate, firstToken time.Duration, cancel context.CancelFunc, trace *[]store.RetryAttempt, hit *hitRecord, attemptStart time.Time) attemptOutcome {
	return r.runStreamPassthrough(c, resp, key, cand, firstToken, cancel, trace, hit, attemptStart, streamPassthroughSpec{
		label:           "Messages",
		traceStatusOnOK: http.StatusOK,
		readFirst: func(br *sseLineReader) (streamFrame, error) {
			var first sseEvent
			preamble := 0
			for {
				event, readErr := readSSEEvent(br)
				preamble += len(event.raw)
				if readErr == nil && preamble > maxSSEPreambleBytes {
					readErr = errSSEPreambleTooLarge
				}
				first.raw = append(first.raw, event.raw...)
				if readErr != nil {
					return streamFrame{raw: first.raw, ev: first}, readErr
				}
				if strings.TrimSpace(string(event.data)) != "" && !isMessagesPingEvent(event) {
					first.name, first.data = event.name, event.data
					return streamFrame{raw: first.raw, ev: first}, nil
				}
			}
		},
		readNext: func(br *sseLineReader) (streamFrame, error) {
			ev, err := readSSEEvent(br)
			return streamFrame{raw: ev.raw, ev: ev}, err
		},
		classifyError: func(frame streamFrame) (retry.Classification, bool) {
			return parseMessagesSSEErrorEvent(frame.ev)
		},
		newWriter: newSSEWriter,
		onFrameUsage: func(frame streamFrame, hit *hitRecord) {
			parseMessagesEventUsage(frame.ev.data, hit)
		},
		isStopFrame: func(frame streamFrame) bool {
			return isMessagesStopEvent(frame.ev)
		},
		onEOF: func(w *sseWriter, sawStop bool, hit *hitRecord) {
			if !sawStop {
				msg := "upstream stream interrupted: connection closed before message_stop"
				hit.recordStreamError("upstream_stream_error", msg)
				writeMessagesStreamError(w, msg)
			}
		},
		writeInterruptError: writeMessagesStreamError,
	})
}

func parseMessagesSSEErrorEvent(event sseEvent) (retry.Classification, bool) {
	payload := strings.TrimSpace(string(event.data))
	if payload == "" || payload == "[DONE]" {
		return retry.Classification{}, false
	}
	var wire struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(payload), &wire); err != nil {
		return retry.Classification{}, false
	}
	if event.name != "error" && wire.Type != "error" {
		return retry.Classification{}, false
	}
	status := retry.StreamErrorStatus(wire.Error.Type, "")
	return classifyStreamError(status, payload), true
}

func isMessagesPingEvent(event sseEvent) bool {
	if event.name == "ping" {
		return true
	}
	var wire struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(event.data, &wire) == nil && wire.Type == "ping"
}

func isMessagesStopEvent(event sseEvent) bool {
	if event.name == "message_stop" {
		return true
	}
	var wire struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(event.data, &wire) == nil && wire.Type == "message_stop"
}

func parseMessagesEventUsage(data []byte, hit *hitRecord) {
	var event struct {
		Message *struct {
			Usage *usageWire `json:"usage"`
		} `json:"message"`
		Usage *usageWire `json:"usage"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return
	}
	if event.Message != nil && event.Message.Usage != nil {
		mergeAnthropicUsage(*event.Message.Usage, hit)
	}
	if event.Usage != nil {
		mergeAnthropicUsage(*event.Usage, hit)
	}
}

// mergeAnthropicUsage 兼容 message_start 的初始 usage 与 message_delta 的累计 usage，
// 后到的正数覆盖先前值，避免 output_tokens 被 0 冲掉。
func mergeAnthropicUsage(usage usageWire, hit *hitRecord) {
	mergeUsage(usage.normalize(), hit)
}

func writeMessagesStreamError(w *sseWriter, message string) {
	payload, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "api_error", "message": message},
	})
	w.writeFlush([]byte("event: error\ndata: " + string(payload) + "\n\n"))
}
