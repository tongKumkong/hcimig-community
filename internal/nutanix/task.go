package nutanix

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// taskRef is the answer of every asynchronous v2.0 call
// (ReturnValueDTO_TaskIdDTO).
type taskRef struct {
	TaskUUID string `json:"task_uuid"`
}

// taskDTO is v2.0 GET /tasks/{uuid} (get.dto.ergon.TaskDTO).
type taskDTO struct {
	UUID          string `json:"uuid"`
	OperationType string `json:"operation_type"`
	Status        string `json:"progress_status"` // QUEUED RUNNING SUCCEEDED ABORTED SUSPENDED FAILED NONE
	Percent       num    `json:"percentage_complete"`
	Message       string `json:"message"`
	MetaResponse  *struct {
		ErrorCode   num    `json:"error_code"`
		ErrorDetail string `json:"error_detail"`
	} `json:"meta_response"`
	EntityList []struct {
		ID   string `json:"entity_id"`
		Name string `json:"entity_name"`
		Type string `json:"entity_type"`
	} `json:"entity_list"`
}

// TaskError is a task that ended in FAILED or ABORTED, or that did not end
// in time.
type TaskError struct {
	What     string // "creating snapshot \"hcimig-...\""
	Task     string // task uuid
	Op       string // operation_type
	Status   string // last progress_status
	Message  string
	TimedOut bool
	After    time.Duration
}

func (e *TaskError) Error() string {
	if e.TimedOut {
		return fmt.Sprintf("%s: task %s (%s) still %s after %s", e.What, e.Task, e.Op, orNone(e.Status), e.After.Round(time.Second))
	}
	s := fmt.Sprintf("%s: task %s (%s) ended %s", e.What, e.Task, e.Op, e.Status)
	if e.Message != "" {
		s += ": " + e.Message
	}
	return trace.Redact(s)
}

func orNone(s string) string {
	if s == "" {
		return "without a status"
	}
	return s
}

// startTask sends an asynchronous call and returns its task uuid.
func (c *Client) startTask(ctx context.Context, method, path string, body interface{}) (string, error) {
	var tr taskRef
	if _, err := c.call(ctx, method, v2Base, path, nil, body, &tr); err != nil {
		return "", err
	}
	if tr.TaskUUID == "" {
		return "", fmt.Errorf("%s v2.0%s answered without a task_uuid", method, path)
	}
	return tr.TaskUUID, nil
}

// waitTask polls GET v2.0 /tasks/{uuid} until the task succeeds, fails or
// timeout passes. It records the task's final state in the trail.
func (c *Client) waitTask(ctx context.Context, id, what string, timeout time.Duration) (*taskDTO, error) {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	start := time.Now()
	deadline := start.Add(timeout)
	delay := c.pollMin
	notFound := 0
	var last taskDTO
	for {
		var t taskDTO
		_, err := c.call(ctx, "GET", v2Base, "/tasks/"+url0(id), nil, nil, &t)
		switch {
		case err == nil:
			notFound = 0
			last = t
			switch strings.ToUpper(t.Status) {
			case "SUCCEEDED":
				c.traceTask(id, what, &t, start, nil)
				return &t, nil
			case "FAILED", "ABORTED":
				msg := t.Message
				if t.MetaResponse != nil {
					if t.MetaResponse.ErrorDetail != "" && !strings.Contains(msg, t.MetaResponse.ErrorDetail) {
						if msg != "" {
							msg += "; "
						}
						msg += t.MetaResponse.ErrorDetail
					}
					if t.MetaResponse.ErrorCode != 0 {
						msg += fmt.Sprintf(" (error code %d)", t.MetaResponse.ErrorCode)
					}
				}
				te := &TaskError{What: what, Task: id, Op: t.OperationType, Status: strings.ToUpper(t.Status), Message: strings.TrimSpace(msg)}
				c.traceTask(id, what, &t, start, te)
				return &t, te
			}
		case IsStatus(err, 404) && notFound < 5:
			// A task can take a moment to become visible.
			notFound++
		default:
			return nil, fmt.Errorf("%s: polling task %s: %w", what, id, err)
		}
		if time.Now().After(deadline) {
			te := &TaskError{What: what, Task: id, Op: last.OperationType, Status: strings.ToUpper(last.Status), TimedOut: true, After: time.Since(start)}
			c.traceTask(id, what, &last, start, te)
			return &last, te
		}
		if !sleepCtx(ctx, delay) {
			err := fmt.Errorf("%s: interrupted while waiting for task %s: %w", what, id, ctxErr(ctx))
			c.traceTask(id, what, &last, start, err)
			return &last, err
		}
		if delay *= 2; delay > c.pollMax {
			delay = c.pollMax
		}
		if rem := time.Until(deadline); rem > 0 && delay > rem {
			delay = rem
		}
	}
}

func ctxErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return context.Canceled
}

func (c *Client) traceTask(id, what string, t *taskDTO, start time.Time, err error) {
	if c.cfg.Trace == nil {
		return
	}
	st := strings.ToUpper(t.Status)
	f := trace.F{"task": id, "op": t.OperationType, "state": st, "dur_ms": time.Since(start).Milliseconds()}
	lvl := trace.Debug
	msg := fmt.Sprintf("Nutanix task %s (%s, %s): %s", id, what, t.OperationType, orNone(st))
	if err != nil {
		lvl = trace.Warn
		f["error"] = trace.Redact(err.Error())
		var te *TaskError
		if errors.As(err, &te) && te.TimedOut {
			msg += " (timed out)"
		} else if t.Message != "" {
			msg += ": " + trace.Redact(t.Message)
		}
	}
	c.cfg.Trace.Event(lvl, "api.nutanix", msg, f)
}

// url0 escapes one path segment (uuids never need it; this guards against
// odd input reaching the URL).
func url0(s string) string { return escapeSegment(s) }

func escapeSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '.' || ch == '_' || ch == '~' {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}
