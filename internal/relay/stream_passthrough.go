package relay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"evergate/internal/retry"
	"evergate/internal/router"
	"evergate/internal/store"
)

// streamFrame 表示从上游读取的一帧流式数据（按行或按 SSE 事件）。
type streamFrame struct {
	raw  []byte
	line []byte // Chat 路径的首行 data
	ev   sseEvent
}

// streamPassthroughSpec 描述各原生协议流式透传的协议差异，公共流程（首帧超时、
// 首帧前可重试窗口、指标上报、零缓冲 flush、keepalive、首帧后断流记录）由
// runStreamPassthrough 统一执行，避免四条路径各自维护产生指标与行为漂移。
type streamPassthroughSpec struct {
	label               string
	readFirst           func(br *sseLineReader) (streamFrame, error)
	readNext            func(br *sseLineReader) (streamFrame, error)
	classifyError       func(frame streamFrame) (retry.Classification, bool)
	newWriter           func(w gin.ResponseWriter) *sseWriter
	onFrameUsage        func(frame streamFrame, hit *hitRecord)
	onEOF               func(w *sseWriter, sawStop bool, hit *hitRecord)
	isStopFrame         func(frame streamFrame) bool
	writeInterruptError func(w *sseWriter, msg string)
	traceStatusOnOK     int
}

func (r *Relay) runStreamPassthrough(
	c *gin.Context,
	resp *http.Response,
	key *store.ChannelKey,
	cand router.Candidate,
	firstToken time.Duration,
	cancel context.CancelFunc,
	trace *[]store.RetryAttempt,
	hit *hitRecord,
	attemptStart time.Time,
	spec streamPassthroughSpec,
) attemptOutcome {
	appendTrace := func(status int, errType, errMsg string) {
		*trace = append(*trace, store.RetryAttempt{
			ChannelID: cand.Channel.ID, ChannelName: cand.Channel.Name, KeyID: key.ID,
			Attempt: len(*trace) + 1, StatusCode: status, ErrorType: errType, ErrorMessage: errMsg,
			ElapsedMS: r.opt.Now().Sub(attemptStart).Milliseconds(),
		})
		r.metricAttempt(cand.Channel.ID, cand.UpstreamModel, errType)
	}

	br := newSSELineReader(resp.Body)

	// === 可重试窗口：读取首个语义帧 ===
	var ftFired atomic.Bool
	timer := time.AfterFunc(firstToken, func() { ftFired.Store(true); cancel() })
	first, err := spec.readFirst(br)
	timer.Stop()
	if err != nil {
		if ftFired.Load() {
			err = retry.ErrFirstTokenTimeout
		}
		cls := retry.Classify(retry.Result{Err: err})
		r.reportAttemptFailure(cand, key.ID, cls, err.Error())
		appendTrace(0, string(cls.Kind), err.Error())
		return outcomeNextChannel
	}

	if cls, isErr := spec.classifyError(first); isErr {
		errMsg := "upstream " + spec.label + " stream error event"
		if spec.label == "" {
			errMsg = "upstream stream error event"
		}
		appendTrace(0, string(cls.Kind), errMsg)
		r.reportAttemptFailure(cand, key.ID, cls, errMsg)
		if cls.Kind == retry.KindRateLimited || cls.Kind == retry.KindAuth {
			return outcomeNextKey
		}
		return outcomeNextChannel
	}

	// === 红线：首帧写给客户端后永不重试 ===
	r.reportAttemptSuccess(cand, key.ID)
	appendTrace(spec.traceStatusOnOK, "", "")
	r.recordHit(c, hit, cand.Channel, key, cand.UpstreamModel, r.opt.Now().Sub(attemptStart))
	if spec.onFrameUsage != nil {
		spec.onFrameUsage(first, hit)
	}

	w := spec.newWriter(c.Writer)
	w.header()
	w.writeFlush(first.raw)
	stopKeepalive := w.startKeepalive()
	defer stopKeepalive()

	sawStop := spec.isStopFrame != nil && spec.isStopFrame(first)
	for {
		frame, rerr := spec.readNext(br)
		if len(frame.raw) > 0 {
			if spec.onFrameUsage != nil {
				spec.onFrameUsage(frame, hit)
			}
			if spec.isStopFrame != nil && spec.isStopFrame(frame) {
				sawStop = true
			}
			if cls, isErr := spec.classifyError(frame); isErr {
				r.opt.Logger.Error("upstream stream error event",
					"protocol", spec.label,
					"kind", string(cls.Kind),
					"channel", cand.Channel.Name,
				)
				errMsg := "upstream stream error event (" + string(cls.Kind) + ")"
				if spec.label != "" {
					errMsg = "upstream " + spec.label + " stream error event (" + string(cls.Kind) + ")"
				}
				hit.recordStreamError("upstream_stream_error", errMsg)
			}
			w.writeFlush(frame.raw)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if spec.onEOF != nil {
					spec.onEOF(w, sawStop, hit)
				}
				return outcomeDone
			}
			r.opt.Logger.Error("upstream stream interrupted",
				"protocol", spec.label,
				"error", rerr.Error(),
				"channel", cand.Channel.Name,
			)
			msg := "upstream stream interrupted: " + rerr.Error()
			hit.recordStreamError("upstream_stream_error", msg)
			spec.writeInterruptError(w, msg)
			return outcomeDone
		}
	}
}
