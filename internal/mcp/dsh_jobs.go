package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

// The registry belongs to the stdio MCP server for a single DSH stage.
// It outlives individual tool calls and Go core restarts.
type dshJobs struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	active int
	closed bool
	wait   sync.WaitGroup
	order  []*dshJob
	notify func(context.Context, protocol.DSHJobNotice)
}

type dshJob struct {
	id, shell, label string
	cancel           context.CancelFunc
	started, done    chan struct{}
	stdout, stderr   dshCommandOutput

	mu                  sync.Mutex
	status, detail      string
	code                int
	err                 error
	waiters             int
	completionCollected bool
}

func newDSHJobs(ctx context.Context) *dshJobs {
	ctx, cancel := context.WithCancel(ctx)
	return &dshJobs{ctx: ctx, cancel: cancel}
}

func (jobs *dshJobs) close() {
	jobs.mu.Lock()
	jobs.closed = true
	jobs.cancel()
	jobs.mu.Unlock()
	jobs.wait.Wait()
}

func (jobs *dshJobs) run(ctx context.Context, scope protocol.DSHCommandScope, input protocol.DSHCommand, program string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	jobs.mu.Lock()
	if jobs.closed || jobs.ctx.Err() != nil {
		jobs.mu.Unlock()
		return "", context.Canceled
	}
	if jobs.active == 10 {
		jobs.mu.Unlock()
		return "", errors.New("this DSH stage already has 10 running jobs")
	}
	jobCtx, cancel := context.WithCancel(jobs.ctx)
	job := &dshJob{id: uuid.NewString(), shell: input.Shell, label: input.Command, cancel: cancel,
		started: make(chan struct{}), done: make(chan struct{}), status: "running"}
	jobs.active++
	jobs.wait.Add(1)
	jobs.mu.Unlock()

	go func() {
		defer jobs.wait.Done()
		defer cancel()
		code, err := executeDSHCommand(jobCtx, scope, input.Shell, program, input.Command, &job.stdout, &job.stderr,
			func() { close(job.started) })
		job.stdout.finish()
		job.stderr.finish()
		jobs.mu.Lock()
		jobs.active--
		jobs.mu.Unlock()
		job.mu.Lock()
		job.code, job.err = code, err
		job.completionCollected = job.waiters != 0 || job.status == "stopping"
		switch {
		case errors.Is(err, context.Canceled):
			job.status = "killed"
		case err != nil:
			job.status, job.detail = "failed", err.Error()
		default:
			job.status, job.detail = "completed", fmt.Sprintf("exit code: %d", code)
		}
		close(job.done)
		job.mu.Unlock()
	}()

	if input.RunInBackground {
		jobs.publish(job)
		return "started background job " + job.id, nil
	}
	timeout := time.Duration(input.TimeoutMS) * time.Millisecond
	if timeout == 0 {
		timeout = time.Minute
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-job.done:
	case <-ctx.Done():
		cancel()
		<-job.done
		return "", ctx.Err()
	case <-timer.C:
		if err := ctx.Err(); err != nil {
			cancel()
			<-job.done
			return "", err
		}
		select {
		case <-job.done:
		default:
			select {
			case <-job.started:
				output := job.take()
				jobs.publish(job)
				return appendDSHStatus(output, fmt.Sprintf("[still running after %dms; moved to background job %s]", timeout.Milliseconds(), job.id)), nil
			default:
				cancel()
				<-job.done
				return "", context.DeadlineExceeded
			}
		}
	}
	if job.err != nil {
		return "", job.err
	}
	return fmt.Sprintf("Exit code %d\n%s", job.code, job.take()), nil
}

func (jobs *dshJobs) publish(job *dshJob) {
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	const retainedJobs = 128
	if len(jobs.order) >= retainedJobs {
		for i, previous := range jobs.order {
			select {
			case <-previous.done:
				copy(jobs.order[i:], jobs.order[i+1:])
				jobs.order[len(jobs.order)-1] = nil
				jobs.order = jobs.order[:len(jobs.order)-1]
			default:
				continue
			}
			break
		}
	}
	jobs.order = append(jobs.order, job)
	if !jobs.closed && jobs.notify != nil {
		jobs.wait.Go(func() {
			<-job.done
			job.mu.Lock()
			if job.completionCollected || jobs.ctx.Err() != nil {
				job.mu.Unlock()
				return
			}
			label, _, _ := strings.Cut(strings.TrimSpace(job.label), "\n")
			notice := protocol.DSHJobNotice{
				ID: job.id, Shell: job.shell, Label: protocol.ClipText(label, 200),
				Status: job.status, Detail: protocol.ClipText(job.detail, 400),
			}
			// Output writers have finished, and job.mu excludes a concurrent job_output read.
			if job.stdout.total+job.stderr.total <= protocol.DSHJobInlineNoticeLimit {
				stdout := strings.ToValidUTF8(string(job.stdout.tail[job.stdout.cursor:]), "�")
				stderr := strings.ToValidUTF8(string(job.stderr.tail[job.stderr.cursor:]), "�")
				if stderr != "" {
					stdout = appendDSHStatus(stdout, "[stderr]\n"+stderr)
				}
				notice.Output = &stdout
				if len(notice.Text()) <= protocol.DSHJobInlineNoticeLimit {
					job.takeOutput(true)
				} else {
					notice.Output = nil
				}
			}
			job.mu.Unlock()
			jobs.notify(jobs.ctx, notice)
		})
	}
}

func (job *dshJob) take() string {
	select {
	case <-job.done:
		return job.takeOutput(true)
	default:
		return job.takeOutput(false)
	}
}

func (job *dshJob) takeOutput(finished bool) string {
	stdout, stderr := job.stdout.take(finished), job.stderr.take(finished)
	if stderr == "" {
		return stdout
	}
	return appendDSHStatus(stdout, "[stderr]\n"+stderr)
}

func (job *dshJob) statusLine() string {
	if job.detail == "" {
		return "[status: " + job.status + "]"
	}
	return "[status: " + job.status + ", " + job.detail + "]"
}

func appendDSHStatus(output, status string) string {
	if output != "" && !strings.HasSuffix(output, "\n") {
		output += "\n"
	}
	return output + status
}

func registerDSHJobTools(server *sdk.Server, options BuiltinOptions, jobs *dshJobs) {
	text := map[string]string{"type": "string"}
	server.AddTool(&sdk.Tool{
		Name: "job_list", Description: "List your background jobs with their IDs and statuses.",
		InputSchema: toolSchema(map[string]any{}),
	}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		var lines []string
		for _, job := range jobs.order {
			job.mu.Lock()
			lines = append(lines, fmt.Sprintf("%s [%s] %s — %s", job.id, job.shell, job.status, protocol.ClipText(job.label, 200)))
			job.mu.Unlock()
		}
		if len(lines) == 0 {
			return toolText("(no background jobs)", false), nil
		}
		return toolText(strings.Join(lines, "\n"), false), nil
	})
	server.AddTool(&sdk.Tool{
		Name: "job_output", Description: "Read new output from a background job. Optionally wait for it to finish.",
		InputSchema: toolSchema(map[string]any{
			"job_id": text, "wait": map[string]string{"type": "boolean"},
			"timeout_ms": map[string]any{"type": "integer", "minimum": 1, "maximum": 600000},
		}, "job_id"),
	}, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct {
			ID        string `json:"job_id"`
			Wait      bool   `json:"wait"`
			TimeoutMS int    `json:"timeout_ms"`
		}
		if json.Unmarshal(request.Params.Arguments, &input) != nil || input.TimeoutMS < 0 || input.TimeoutMS > 600000 {
			return toolText("Invalid job output request.", true), nil
		}
		job := jobs.find(input.ID)
		if job == nil {
			return toolText("Unknown background job.", true), nil
		}
		if input.Wait {
			timeout := time.Duration(input.TimeoutMS) * time.Millisecond
			if timeout == 0 {
				timeout = 30 * time.Second
			}
			if err := job.wait(ctx, timeout); err != nil {
				return nil, err
			}
		}
		job.mu.Lock()
		defer job.mu.Unlock()
		output := job.take()
		if output == "" {
			output = "(no new output)"
		}
		return toolText(appendDSHStatus(output, job.statusLine()), false), nil
	})
	server.AddTool(&sdk.Tool{
		Name: "job_kill", Description: "Request cancellation of a running background job.",
		InputSchema: toolSchema(map[string]any{"job_id": text, "reason": text}, "job_id"),
	}, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct {
			ID     string `json:"job_id"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(request.Params.Arguments, &input) != nil || len(input.Reason) > 2000 {
			return toolText("Invalid job cancellation request.", true), nil
		}
		var allowed bool
		if err := callDSHCore(ctx, options, "dshTools.jobControl", struct{}{}, &allowed); err != nil {
			return dshInteractionError(ctx, err)
		}
		if !allowed {
			return toolText("The job cancellation was declined.", true), nil
		}
		job := jobs.find(input.ID)
		if job == nil {
			return toolText("Unknown background job.", true), nil
		}
		job.mu.Lock()
		defer job.mu.Unlock()
		select {
		case <-job.done:
			return toolText("job "+job.id+" had already finished "+job.statusLine(), false), nil
		default:
		}
		job.status, job.detail = "stopping", input.Reason
		job.cancel()
		return toolText("requested cancellation of job "+job.id, false), nil
	})
}

func (job *dshJob) wait(ctx context.Context, timeout time.Duration) error {
	job.mu.Lock()
	job.waiters++
	job.mu.Unlock()
	defer func() {
		job.mu.Lock()
		job.waiters--
		job.mu.Unlock()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-job.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (jobs *dshJobs) find(id string) *dshJob {
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	for _, job := range jobs.order {
		if job.id == id {
			return job
		}
	}
	return nil
}
