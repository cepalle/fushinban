// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

const nagiosFilesObjects = `
define command {
	command_name ok
	command_line builtin://check_dummy 0 fine|t=1
}
define command {
	command_name keep
	command_line /bin/mv $USER7$/perf.dat $USER7$/spool/perf.$TIMET$.$ARG1$
}
define contact {
	contact_name admin
}
define host {
	host_name web
	address 10.0.0.1
	check_command ok
	max_check_attempts 1
	check_interval 0.01
	contacts admin
}
define service {
	host_name web
	service_description Load
	active_checks_enabled 0
	check_command ok
	max_check_attempts 1
	contacts admin
}
`

// With only the paths of nagios.cfg, the programs that work next to Nagios find what they need.
func TestNagiosFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	vars := filepath.ToSlash(filepath.Join(dir, "var"))
	for _, d := range []string{"spool", "results"} {
		if err := os.MkdirAll(filepath.Join(vars, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	main := func(status string) string {
		return `cfg_file=objects.cfg
resource_file=resource.cfg
interval_length=60
status_file=` + vars + `/` + status + `
status_update_interval=1
object_cache_file=var/objects.cache
log_file=var/nagios.log
state_retention_file=var/retention.dat
retention_update_interval=0
command_file=var/rw/nagios.cmd
check_result_path=var/results
query_socket=var/rw/nagios.qh
lock_file=var/nagios.lock
host_perfdata_file=var/perf.dat
host_perfdata_file_template=$HOSTNAME$ $HOSTPERFDATA$
host_perfdata_file_processing_interval=1
host_perfdata_file_processing_command=keep!host
`
	}
	write("nagios.cfg", main("status.dat"))
	write("resource.cfg", "$USER7$="+vars+"\n$USER8$=secret\n")
	write("objects.cfg", nagiosFilesObjects)
	if err := os.MkdirAll(filepath.Join(vars, "rw"), 0o750); err != nil {
		t.Fatal(err)
	}

	st := memory.New()
	defer st.Close()
	ctx, cancel := context.WithCancel(t.Context())
	aio, err := NewAllInOne(AllInOneOptions{ConfigDir: dir, Token: "files-token", Store: st, Logger: quietLogger(), NagiosFiles: true, Stop: cancel})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = aio.Run(ctx) }()
	stop := func() { cancel(); <-done }
	defer stop()

	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("not yet: %s", what)
			}
		}
	}
	has := func(name string, texts ...string) func() bool {
		return func() bool {
			raw, err := os.ReadFile(filepath.Join(vars, name))
			for _, text := range texts {
				if err != nil || !strings.Contains(string(raw), text) {
					return false
				}
			}
			return err == nil
		}
	}
	wait("status.dat tells about the host", has("status.dat", "host_name=web", "plugin_output=fine"))
	wait("objects.cache", has("objects.cache", "define host {", "\thost_name\tweb"))
	wait("nagios.log", has("nagios.log", "starting... (PID="))
	wait("the lock file", has("nagios.lock", strconv.Itoa(os.Getpid())))
	wait("the performance data is moved away with its macros", func() bool {
		found, _ := filepath.Glob(filepath.Join(vars, "spool", "perf.*.host"))
		for _, f := range found {
			if raw, err := os.ReadFile(f); err == nil && strings.Contains(string(raw), "web t=1") {
				return true
			}
		}
		return false
	})
	if has("retention.dat")() {
		t.Error("retention_update_interval=0 is for the end only")
	}

	command := filepath.Join(vars, "rw", "nagios.cmd")
	if runtime.GOOS != "windows" {
		wait("the command file", func() bool { _, err := os.Lstat(command); return err == nil })
		wait("the query socket", func() bool { _, err := os.Lstat(filepath.Join(vars, "rw", "nagios.qh")); return err == nil })
	}
	service := func(output string) func() bool {
		return func() bool {
			s, err := st.GetService(ctx, "web", "Load")
			return err == nil && s.State == domain.ServiceCritical && s.Output == output
		}
	}
	send := func(line string) {
		t.Helper()
		f, err := os.OpenFile(command, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprintf(f, "[%d] %s\n", time.Now().Unix(), line)
		if err != nil || f.Close() != nil {
			t.Fatal(err)
		}
	}
	send("PROCESS_SERVICE_CHECK_RESULT;web;Load;2;from the command file")
	wait("the command is carried out", service("from the command file"))
	write("var/results/cabc", "start_time=1.0\nhost_name=web\nservice_description=Load\nreturn_code=2\noutput=from a file\\n\n")
	write("var/results/cabc.ok", "")
	wait("the check result is read", service("from a file"))
	wait("the log follows", has("nagios.log", "PASSIVE SERVICE CHECK: web;Load;2;from the command file", "SERVICE ALERT: web;Load;CRITICAL"))

	write("nagios.cfg", main("other.dat"))
	send("RESTART_PROGRAM")
	wait("the new path is in use", has("other.dat", "host_name=web"))

	send("SHUTDOWN_PROGRAM")
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("SHUTDOWN_PROGRAM did not stop the program")
	}
	if !has("retention.dat", "host_name=web")() {
		t.Error("the retention file is not written at the end")
	}
	if !has("nagios.log", "Successfully shutdown...")() {
		t.Error("the log does not tell the end")
	}
	for _, name := range []string{"nagios.lock", "rw/nagios.qh"} {
		if _, err := os.Lstat(filepath.Join(vars, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", name, err)
		}
	}
}
