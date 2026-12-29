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

// streamNativeGeminiResponse 透传 Gemini SSE（data-only 帧、无 [DONE]、EOF 终止）。
func (r *Relay) streamNativeGeminiResponse(c *gin.Context, resp *http.Response, key *store.ChannelKey, cand router.Candidate, firstToken time.Duration, cancel context.CancelFunc, trace *[]store.RetryAttempt, hit *hitRecord, attemptStart time.Time) attemptOutcome {
	return r.runStreamPassthrough(c, resp, key, cand, firstToken, cancel, trace, hit, attemptStart, streamPassthroughSpec{
		label:           "Gemini",
		traceStatusOnOK: http.StatusOK,
		readFirst: func(br *sseLineReader) (streamFrame, error) {
			var first sseEvent
			preamble := 0
			for {
				ev, err := readSSEEvent(br)
				preamble += len(ev.raw)
				if err == nil && preamble > maxSSEPreambleBytes {
					err = errSSEPreambleTooLarge
				}
				first = ev
				if err != nil || strings.TrimSpace(string(ev.data)) != "" {
					return streamFrame{raw: first.raw, ev: first}, err
				}
			}
		},
		readNext: func(br *sseLineReader) (streamFrame, error) {
			ev, err := readSSEEvent(br)
			return streamFrame{raw: ev.raw, ev: ev}, err
		},
		classifyError: func(frame streamFrame) (retry.Classification, bool) {
			return parseGeminiSSEErrorEvent(frame.ev)
		},
		newWriter: newSSEWriter,
		onFrameUsage: func(frame streamFrame, hit *hitRecord) {
			parseGeminiUsage(frame.ev.data, hit)
		},
		writeInterruptError: func(w *sseWriter, msg string) {
			w.writeFlush(geminiErrorFrame(msg))
		},
	})
}

func parseGeminiSSEErrorEvent(event sseEvent) (retry.Classification, bool) {
	payload := strings.TrimSpace(string(event.data))
	if payload == "" || payload == "[DONE]" {
		return retry.Classification{}, false
	}
	var wire struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(payload), &wire); err != nil {
		return retry.Classification{}, false
	}
	if wire.Error.Code == 0 && wire.Error.Status == "" {
		return retry.Classification{}, false
	}
	status := wire.Error.Code
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	return classifyStreamError(status, payload), true
}
