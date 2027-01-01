// SPDX-License-Identifier: AGPL-3.0-or-later

package queryhandler

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// dial returns the client side of a connection to s.
func dial(t *testing.T, s *Server) (net.Conn, *bufio.Reader) {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); s.ServeConn(t.Context(), server) }()
	t.Cleanup(func() { _ = client.Close(); <-done })
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return client, bufio.NewReader(client)
}

func send(t *testing.T, c io.Writer, text string) {
	t.Helper()
	if _, err := io.WriteString(c, text); err != nil {
		t.Fatal(err)
	}
}

func answer(t *testing.T, in *bufio.Reader) string {
	t.Helper()
	text, err := in.ReadString(0)
	if err != nil {
		t.Fatalf("after %q: %v", text, err)
	}
	return strings.TrimSuffix(text, "\x00")
}

func TestQueries(t *testing.T) {
	s := New(Handler{Name: "core", Description: "about core", Serve: func(_ context.Context, c *Conn, query string) int {
		switch query {
		case "state":
			return c.Reply("fine")
		case "set":
			return OK
		}
		return BadRequest
	}})
	c, in := dial(t, s)
	for _, q := range []struct{ query, want string }{
		{"@core state\n\x00", "fine"},
		{"@core set\x00", "200: OK"},
		{"@help list\x00", "core       about core\necho       The Echo Service - What You Put Is What You Get\nhelp       Help for the query handler\n"},
		{"@help echo\x00", "Query handler that simply echoes back what you send it."},
		{"@help nope\x00", "No handler named 'nope' is registered\n"},
	} {
		send(t, c, q.query)
		if got := answer(t, in); got != q.want {
			t.Errorf("%q: got %q, want %q", q.query, got, q.want)
		}
	}
	send(t, c, "@echo  hello\x00")
	got := make([]byte, 6)
	if _, err := io.ReadFull(in, got); err != nil || string(got) != " hello" {
		t.Errorf("echo: %q, %v", got, err)
	}

	for query, want := range map[string]string{
		"#core state\x00": "fine\x00",
		"@core what\x00":  "400: Bad request\x00",
		"@nope\x00":       "404: nope: No such handler\x00",
		"core state\x00":  "400: Bad request\x00",
		"@echo " + strings.Repeat("x", maxQueryBytes) + "\x00": "413: Query too large\x00",
	} {
		c, in := dial(t, s)
		go func() { _, _ = io.WriteString(c, query) }()
		if got, err := io.ReadAll(in); err != nil || string(got) != want {
			t.Errorf("%.20q: got %q (%v), want %q and the end of the connection", query, got, err, want)
		}
	}
}

// fakeWorker answers as the workers of Nagios do.
func fakeWorker(t *testing.T, s *Server, options string, result func(job map[string]string) string) net.Conn {
	t.Helper()
	c, in := dial(t, s)
	send(t, c, "@wproc register "+options+"\x00")
	if got := answer(t, in); got != "OK" {
		t.Fatalf("register: %q", got)
	}
	go func() {
		var message []byte
		for {
			b, err := in.ReadByte()
			if err != nil {
				return
			}
			if message = append(message, b); !bytes.HasSuffix(message, workerDelim) {
				continue
			}
			job := map[string]string{}
			for pair := range strings.SplitSeq(string(bytes.TrimSuffix(message, workerDelim)), "\x00") {
				key, value, _ := strings.Cut(pair, "=")
				job[key] = value
			}
			message = nil
			out := "job_id=" + job["job_id"] + "\x00type=0\x00" + result(job) + "\x00" + string(workerDelim)
			if _, err := io.WriteString(c, "log=working\x00"+string(workerDelim)+out); err != nil {
				return
			}
		}
	}()
	return c
}

func TestWorkers(t *testing.T) {
	workers := NewWorkers(slog.New(slog.DiscardHandler))
	s := New(workers.Handler(func(context.Context) string { return "name=poller\n" }))
	run := func(external bool, args ...string) (domain.CheckResult, bool) {
		return workers.Run(t.Context(), domain.CheckRequest{ID: "7", HostName: "h", Timeout: 2 * time.Second, Env: map[string]string{"NAGIOS_X": "1"}}, args, external)
	}
	if _, ok := run(true, "/bin/check_ping"); ok || !workers.Empty() {
		t.Fatal("a check was taken while there is no worker")
	}
	ping := fakeWorker(t, s, "name=ping;pid=12;max_jobs=4;plugin=check_ping;plugin=/opt/check_icmp", func(job map[string]string) string {
		switch {
		case strings.Contains(job["command"], "slow"):
			return "exited_ok=0\x00error_code=62\x00outstd="
		case strings.Contains(job["command"], "signal"):
			return "exited_ok=1\x00wait_status=9\x00outstd=\x00outerr=killed"
		}
		return "exited_ok=1\x00wait_status=256\x00runtime=0.25\x00outerr=\x00outstd=" + job["command"] + " " + job["timeout"] + " " + job["env"] + "|rta=3ms\nmore"
	})
	res, ok := run(false, "/bin/check_ping", "-H", "a b", "it's")
	if !ok || res.ExitCode != 1 || res.Output != `/bin/check_ping -H 'a b' 'it'\''s' 2 NAGIOS_X=1` || res.RequestID != "7" || res.ExecutionTimeMs != 250 {
		t.Errorf("result: %v %+v", ok, res)
	}
	if res, _ := run(true, "check_ping", "slow"); res.ExitCode != 2 || !res.TimedOut {
		t.Errorf("a check cut short: %+v", res)
	}
	if res, _ := run(true, "/opt/check_icmp", "signal"); res.ExitCode != 3 || res.Output != "(No output on stdout) stderr: killed" {
		t.Errorf("a killed check: %+v", res)
	}
	if _, ok := run(true, "/bin/check_http"); ok {
		t.Error("a worker got the check of a plugin it did not ask for")
	}

	fakeWorker(t, s, "name=any", func(map[string]string) string { return "exited_ok=1\x00wait_status=0\x00outstd=any" })
	if res, ok := run(true, "/bin/check_http"); !ok || res.Output != "any" || res.ExitCode != 0 {
		t.Errorf("a worker for everything: %v %+v", ok, res)
	}
	if _, ok := run(false, "check_http"); ok {
		t.Error("a built-in check was given to a worker that did not ask for it")
	}
	c, in := dial(t, s)
	send(t, c, "@wproc wpstats\x00")
	want := "name=poller\nname=ping;pid=12;jobs_running=0;jobs_started=3\nname=any;pid=0;jobs_running=0;jobs_started=1\n"
	if got := answer(t, in); got != want {
		t.Errorf("wpstats: %q", got)
	}

	_ = ping.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if res, _ := run(true, "check_ping"); res.Output == "any" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a worker that left still gets checks")
		}
	}
}

func TestAWorkerThatLeavesFailsItsChecks(t *testing.T) {
	workers := NewWorkers(slog.New(slog.DiscardHandler))
	s := New(workers.Handler(nil))
	c, in := dial(t, s)
	send(t, c, "@wproc register name=w\x00")
	answer(t, in)
	go func() {
		_, _ = in.ReadString(1)
		_ = c.Close()
	}()
	for workers.Empty() {
		time.Sleep(time.Millisecond)
	}
	res, ok := workers.Run(t.Context(), domain.CheckRequest{Timeout: time.Minute}, []string{"check"}, true)
	if !ok || res.ExitCode != 3 || res.Output != "UNKNOWN - worker w: the worker has left" {
		t.Errorf("result: %v %+v", ok, res)
	}
}

func TestIdleNonStreamingClosesAndStreamingBounded(t *testing.T) {
	s := New(Handler{
		Name:        "nerd",
		Description: "test nerd",
		Serve: func(_ context.Context, c *Conn, query string) int {
			if strings.HasPrefix(query, "subscribe ") {
				return Answered
			}
			return BadRequest
		},
	})
	s.idleTimeout = 40 * time.Millisecond
	s.streamSlots = make(chan struct{}, 1)

	// 1. A non-streaming client that sends one query and goes idle must be disconnected
	//    after idleTimeout instead of holding a connection slot forever.
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); s.ServeConn(t.Context(), server) }()
	send(t, client, "@echo hi\x00")
	buf := make([]byte, 2)
	if _, err := io.ReadFull(client, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("echo read: %q %v", buf, err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = client.Close()
		t.Fatal("idle non-streaming connection did not close after idleTimeout")
	}
	_ = client.Close()

	// 2. A streaming @nerd subscribe connection stays open past idleTimeout, and a second
	//    streaming subscriber past streamSlots cap is rejected with 503.
	sub1Client, sub1Server := net.Pipe()
	sub1Done := make(chan struct{})
	go func() { defer close(sub1Done); s.ServeConn(t.Context(), sub1Server) }()
	send(t, sub1Client, "@nerd subscribe hostchecks\x00")
	time.Sleep(100 * time.Millisecond)
	select {
	case <-sub1Done:
		t.Fatal("streaming @nerd subscriber was prematurely closed by idle timeout")
	default:
	}

	sub2Client, sub2Server := net.Pipe()
	sub2Done := make(chan struct{})
	go func() { defer close(sub2Done); s.ServeConn(t.Context(), sub2Server) }()
	send(t, sub2Client, "@nerd subscribe hostchecks\x00")
	got, err := bufio.NewReader(sub2Client).ReadString(0)
	if err != nil || !strings.Contains(got, "503:") {
		t.Fatalf("expected 503 when streaming cap reached, got %q (%v)", got, err)
	}
	<-sub2Done
	_ = sub2Client.Close()

	_ = sub1Client.Close()
	<-sub1Done
}
