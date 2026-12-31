// SPDX-License-Identifier: AGPL-3.0-or-later

package queryhandler

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	defaultMaxJobs = 1024
	// maxWorkerMessage is the size of the buffer that Nagios has for each worker.
	maxWorkerMessage = 1 << 20
	// workerGrace is what a worker gets, after the timeout of a check, to tell about it.
	workerGrace  = 5 * time.Second
	checkJobType = 0
	// timerExpired is ETIME, with which workers tell that a program took too long.
	timerExpired = 62
)

// workerDelim ends each message between Nagios and its workers.
var workerDelim = []byte{1, 0, 0, 0}

var errWorkerGone = errors.New("the worker has left")

// Workers are the programs that registered to run checks, as with "@wproc register" of Nagios.
// The nil Workers has none.
type Workers struct {
	logger *slog.Logger

	mu sync.Mutex
	// byPlugin has the workers that only want the checks of some plugins; those of "" take any.
	byPlugin map[string][]*worker
	all      []*worker
	next     int
}

type worker struct {
	conn    *Conn
	name    string
	pid     int
	maxJobs int
	plugins []string

	// Guarded by Workers.mu.
	jobs    map[int]chan<- map[string]string
	started int
}

// NewWorkers returns an empty Workers.
func NewWorkers(logger *slog.Logger) *Workers {
	return &Workers{logger: logger, byPlugin: make(map[string][]*worker)}
}

// Empty reports whether there is no worker.
func (w *Workers) Empty() bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.all) == 0
}

// Handler returns the "wproc" handler. others describes the workers that did not register.
func (w *Workers) Handler(others func(context.Context) string) Handler {
	return Handler{
		Name: "wproc", Description: "Worker process management and info",
		Serve: func(ctx context.Context, c *Conn, query string) int {
			verb, options, _ := strings.Cut(query, " ")
			switch verb {
			case "", "help":
				return c.Reply("Control worker processes.\n" +
					"Valid commands:\n" +
					"  wpstats              Print general job information\n" +
					"  register <options>   Register a new worker\n" +
					"                       <options> can be name, pid, max_jobs and/or plugin.\n" +
					"                       There can be many plugin args.")
			case "wpstats":
				return c.Reply(others(ctx) + w.stats())
			case "register":
				return w.serve(c, options)
			}
			return BadRequest
		},
	}
}

func (w *Workers) stats() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var out strings.Builder
	for _, wk := range w.all {
		fmt.Fprintf(&out, "name=%s;pid=%d;jobs_running=%d;jobs_started=%d\n", wk.name, wk.pid, len(wk.jobs), wk.started)
	}
	return out.String()
}

// serve gives checks to a worker until it leaves.
func (w *Workers) serve(c *Conn, options string) int {
	wk := &worker{conn: c, maxJobs: defaultMaxJobs, jobs: make(map[int]chan<- map[string]string)}
	for option := range strings.SplitSeq(options, ";") {
		key, value, ok := strings.Cut(option, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "name":
			wk.name = value
		case "pid":
			if n, err := strconv.Atoi(value); err == nil {
				wk.pid = n
			}
		case "max_jobs":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				wk.maxJobs = n
			}
		case "plugin":
			wk.plugins = append(wk.plugins, value)
		}
	}
	if wk.plugins == nil {
		wk.plugins = []string{""}
	}
	w.add(wk)
	defer w.remove(wk)
	w.logger.Info("a worker runs checks", "name", wk.name, "pid", wk.pid, "plugins", wk.plugins)
	err := w.read(wk)
	w.logger.Info("a worker has left", "name", wk.name, "pid", wk.pid, "err", err)
	return TakenOver
}

func (w *Workers) add(wk *worker) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wk.conn.Reply("OK") // before any check
	w.all = append(w.all, wk)
	for _, plugin := range wk.plugins {
		w.byPlugin[plugin] = append(w.byPlugin[plugin], wk)
	}
}

func (w *Workers) remove(wk *worker) {
	w.mu.Lock()
	defer w.mu.Unlock()
	without := func(list []*worker) []*worker {
		out := make([]*worker, 0, len(list))
		for _, other := range list {
			if other != wk {
				out = append(out, other)
			}
		}
		return out
	}
	w.all = without(w.all)
	for _, plugin := range wk.plugins {
		if w.byPlugin[plugin] = without(w.byPlugin[plugin]); len(w.byPlugin[plugin]) == 0 {
			delete(w.byPlugin, plugin)
		}
	}
	for id, answer := range wk.jobs {
		close(answer)
		delete(wk.jobs, id)
	}
}

// read gives the answers of a worker to those who wait for them.
func (w *Workers) read(wk *worker) error {
	in := bufio.NewScanner(wk.conn)
	in.Buffer(make([]byte, 0, 4096), maxWorkerMessage)
	in.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.Index(data, workerDelim); i >= 0 {
			return i + len(workerDelim), data[:i], nil
		}
		if atEOF {
			return len(data), nil, io.EOF
		}
		return 0, nil, nil
	})
	for in.Scan() {
		answer := make(map[string]string)
		for pair := range bytes.SplitSeq(in.Bytes(), []byte{0}) {
			if key, value, ok := bytes.Cut(pair, []byte{'='}); ok {
				answer[string(key)] = string(value)
			}
		}
		if message, ok := answer["log"]; ok {
			w.logger.Info("message of a worker", "name", wk.name, "message", message)
			continue
		}
		id, err := strconv.Atoi(answer["job_id"])
		if err != nil {
			continue
		}
		w.mu.Lock()
		if waiting := wk.jobs[id]; waiting != nil {
			waiting <- answer
			delete(wk.jobs, id)
		}
		w.mu.Unlock()
	}
	return in.Err()
}

// pick chooses the worker of a command, and books a job there. It returns nil when none wants it.
func (w *Workers) pick(command string, external bool) (*worker, int, <-chan map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.all) == 0 {
		return nil, 0, nil
	}
	list := w.byPlugin[command]
	if list == nil {
		list = w.byPlugin[path.Base(command)]
	}
	if list == nil && external {
		list = w.byPlugin[""]
	}
	for range list {
		w.next++
		if wk := list[w.next%len(list)]; len(wk.jobs) < wk.maxJobs {
			answer := make(chan map[string]string, 1)
			wk.started++
			wk.jobs[wk.started] = answer
			return wk, wk.started, answer
		}
	}
	return nil, 0, nil
}

// Run has a worker run a check, and reports false when no worker wants it. external tells that the
// check starts a program: the workers that did not name plugins only take these.
func (w *Workers) Run(ctx context.Context, req domain.CheckRequest, args []string, external bool) (domain.CheckResult, bool) {
	if w == nil || len(args) == 0 {
		return domain.CheckResult{}, false
	}
	wk, id, waiting := w.pick(args[0], external)
	if wk == nil {
		return domain.CheckResult{}, false
	}
	start := time.Now()
	res := domain.CheckResult{
		RequestID: req.ID, ObjectType: req.ObjectType, HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		CheckTime: start, ExitCode: 3,
	}
	if !req.ScheduledAt.IsZero() && start.After(req.ScheduledAt) {
		res.LatencyMs = milliseconds(start.Sub(req.ScheduledAt))
	}
	seconds := int(math.Ceil(req.Timeout.Seconds()))
	message := []string{
		"job_id=" + strconv.Itoa(id), "type=" + strconv.Itoa(checkJobType),
		"command=" + shellCommand(args), "timeout=" + strconv.Itoa(seconds),
	}
	if len(req.Env) > 0 {
		var env strings.Builder
		for key, value := range req.Env {
			env.WriteString(key + "=" + strings.ReplaceAll(value, "\n", " ") + "\n")
		}
		message = append(message, "env="+env.String())
	}
	err := wk.conn.Send(append([]byte(strings.Join(message, "\x00")), append([]byte{0}, workerDelim...)...))
	var answer map[string]string
	if err == nil {
		limit := time.NewTimer(req.Timeout + workerGrace)
		defer limit.Stop()
		select {
		case a, ok := <-waiting:
			if answer = a; !ok {
				err = errWorkerGone
			}
		case <-limit.C:
			err = errors.New("no answer from the worker")
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err != nil {
		w.mu.Lock()
		delete(wk.jobs, id)
		w.mu.Unlock()
	}
	res.ExecutionTimeMs = milliseconds(time.Since(start))
	if err != nil {
		res.Output = "UNKNOWN - worker " + wk.name + ": " + err.Error()
		res.Error = err.Error()
		return res, true
	}
	readAnswer(&res, answer, req.Timeout)
	return res, true
}

func readAnswer(res *domain.CheckResult, answer map[string]string, timeout time.Duration) {
	if seconds, err := strconv.ParseFloat(answer["runtime"], 64); err == nil && seconds >= 0 {
		res.ExecutionTimeMs = seconds * 1000
	}
	if code, err := strconv.Atoi(answer["error_code"]); err == nil && code == timerExpired {
		res.ExitCode, res.TimedOut = 2, true
		res.Output, res.Error = fmt.Sprintf("CRITICAL - plugin timed out after %s", timeout), "timeout"
		return
	}
	if msg := answer["error_msg"]; msg != "" {
		res.Output, res.Error = "UNKNOWN - "+msg, msg
		return
	}
	// The status is the one of waitpid: the exit code is in the second byte, a signal in the first.
	if status, err := strconv.Atoi(answer["wait_status"]); err == nil && status&0x7f == 0 {
		res.ExitCode = status >> 8 & 0xff
	}
	output := answer["outstd"]
	if strings.TrimSpace(output) == "" && answer["outerr"] != "" {
		output = "(No output on stdout) stderr: " + answer["outerr"]
	}
	res.Output, res.LongOutput, res.PerfdataRaw, res.Perfdata = perfdata.SplitOutput(textenc.DecodeBytes([]byte(output)))
}

func milliseconds(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// shellCommand writes arguments so that a shell reads them as they are.
func shellCommand(args []string) string {
	var out strings.Builder
	for i, arg := range args {
		if i > 0 {
			out.WriteByte(' ')
		}
		plain := arg != "" && strings.IndexFunc(arg, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("_-./:=,@%+", r)
		}) < 0
		if plain {
			out.WriteString(arg)
			continue
		}
		out.WriteString("'" + strings.ReplaceAll(arg, "'", `'\''`) + "'")
	}
	return out.String()
}
