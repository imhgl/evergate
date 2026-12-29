package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"evergate/internal/retry"
	"evergate/internal/router"
	"evergate/internal/store"
)

type sseEvent struct {
	raw  []byte
	name string
	data []byte
}

func (r *Relay) streamNativeResponsesResponse(c *gin.Context, resp *http.Response, key *store.ChannelKey, cand router.Candidate, firstToken time.Duration, cancel context.CancelFunc, trace *[]store.RetryAttempt, hit *hitRecord, attemptStart time.Time) attemptOutcome {
	return r.runStreamPassthrough(c, resp, key, cand, firstToken, cancel, trace, hit, attemptStart, streamPassthroughSpec{
		label:           "Responses",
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
				if strings.TrimSpace(string(event.data)) != "" {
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
			return parseResponsesSSEErrorEvent(frame.ev)
		},
		newWriter: newSSEWriter,
		onFrameUsage: func(frame streamFrame, hit *hitRecord) {
			parseResponsesEventUsage(frame.ev.data, hit)
		},
		writeInterruptError: func(w *sseWriter, msg string) {
			payload, _ := json.Marshal(map[string]any{
				"type": "response.failed",
				"response": map[string]any{
					"error": map[string]any{
						"code": "upstream_stream_error", "message": msg,
					},
				},
			})
			w.writeFlush([]byte("event: response.failed\ndata: " + string(payload) + "\n\n"))
		},
	})
}

// readSSEEvent 读到下一个空行为止；单个事件累计超过 maxSSEEventBytes 直接报错，
// 防止不发空行的上游让 raw 无限增长。
func readSSEEvent(br *sseLineReader) (sseEvent, error) {
	var event sseEvent
	for {
		line, err := br.readLine()
		if len(event.raw)+len(line) > maxSSEEventBytes {
			return event, errSSEEventTooLarge
		}
		if len(line) > 0 {
			event.raw = append(event.raw, line...)
			trimmed := trimRightNewline(line)
			if len(trimmed) == 0 {
				return event, nil
			}
			if after, ok := bytes.CutPrefix(trimmed, []byte("event:")); ok {
				event.name = strings.TrimSpace(string(after))
			} else if after, ok := bytes.CutPrefix(trimmed, []byte("data:")); ok {
				value := bytes.TrimSpace(after)
				if len(event.data) > 0 {
					event.data = append(event.data, '\n')
				}
				event.data = append(event.data, value...)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(event.raw) > 0 {
				return event, nil
			}
			return event, err
		}
	}
}

func trimRightNewline(line []byte) []byte {
	end := len(line)
	for end > 0 && (line[end-1] == '\r' || line[end-1] == '\n') {
		end--
	}
	return line[:end]
}

func parseResponsesSSEErrorEvent(event sseEvent) (retry.Classification, bool) {
	payload := strings.TrimSpace(string(event.data))
	if payload == "" || payload == "[DONE]" {
		return retry.Classification{}, false
	}
	if event.name != "response.failed" && !strings.Contains(payload, `"response.failed"`) {
		return retry.Classification{}, false
	}
	var wire struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
		Response struct {
			Error struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"error"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(payload), &wire); err != nil {
		return retry.Classification{Kind: retry.KindTransient}, true
	}
	errType, code := wire.Response.Error.Type, wire.Response.Error.Code
	if errType == "" && code == "" {
		errType, code = wire.Error.Type, wire.Error.Code
	}
	if errType == "" {
		errType = wire.Type
	}
	status := retry.StreamErrorStatus(errType, code)
	return classifyStreamError(status, payload), true
}
