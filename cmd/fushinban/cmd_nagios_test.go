// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCalledByTheNameOfNagios(t *testing.T) {
	for program, want := range map[string]string{
		"/usr/local/nagios/bin/nagios": "nagios -v x", "nagiostats.exe": "nagiostats -v x", "fushinban": "-v x",
	} {
		if got := strings.Join(calledAs(program, []string{"-v", "x"}), " "); got != want {
			t.Errorf("%s: %q, want %q", program, got, want)
		}
	}
}

func TestNagiosArguments(t *testing.T) {
	o, err := parseNagiosArgs([]string{"-vs", "--precache-objects", "-T", "/etc/nagios.cfg"})
	if want := (nagiosOptions{verify: true, scheduling: true, precache: true, mainFile: "/etc/nagios.cfg"}); err != nil || o != want {
		t.Errorf("got %+v %v", o, err)
	}
	for _, args := range [][]string{{"-W", "/tmp/s"}, {"--worker=/tmp/s"}, {"-z"}, {"a.cfg", "b.cfg"}} {
		if _, err := parseNagiosArgs(args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestNagiosProgram(t *testing.T) {
	dir := t.TempDir()
	mainFile := filepath.Join(dir, "nagios.cfg")
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("nagios.cfg", "cfg_file=objects.cfg\nprecached_object_file=objects.precache\nstatus_file=status.dat\n")
	write("objects.cfg", "define command {\n command_name c\n command_line /bin/true\n}\ndefine host {\n host_name h\n address 127.0.0.1\n check_command c\n max_check_attempts 3\n}\n")
	write("status.dat", "hoststatus {\n\tcurrent_state=1\n\t}\n")
	call := func(args ...string) (string, error) {
		var out strings.Builder
		err := run(args, &out, io.Discard)
		return out.String(), err
	}

	out, err := call("nagios", "-v", "-s", mainFile)
	if err != nil || !strings.Contains(out, "Things look okay") || !strings.Contains(out, "Scheduling Info Summary") {
		t.Errorf("-v -s: %v\n%s", err, out)
	}
	if _, err := call("nagios", "-p", mainFile); err != nil {
		t.Errorf("-p: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "objects.precache")); err != nil || !strings.Contains(string(data), "define host {") {
		t.Errorf("precached objects: %v\n%s", err, data)
	}
	if out, err := call("nagiostats", "-c", mainFile, "-m", "-d", "NUMHSTDOWN,NUMHOSTS"); err != nil || !slices.Equal(strings.Fields(out), []string{"1", "1"}) {
		t.Errorf("nagiostats: %v %q", err, out)
	}

	write("objects.cfg", "define host {\n host_name h\n check_command missing\n}\n")
	if out, err := call("nagios", "-v", mainFile); err == nil || strings.Contains(out, "Things look okay") {
		t.Errorf("a wrong configuration was accepted: %s", out)
	}
	if _, err := call("nagios", "-v", filepath.Join(dir, "objects.cfg")); err == nil {
		t.Error("a file of objects was taken for the main file")
	}
}
