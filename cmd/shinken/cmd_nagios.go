// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/fsutil"
	"github.com/cepalle/shinken-go/internal/nagfmt"
	"github.com/cepalle/shinken-go/internal/nagiostats"
)

const defaultNagiosConfig = "/usr/local/nagios/etc/nagios.cfg"

// calledAs returns the arguments to run with when the program is called by the name of one of
// those of Nagios, through a link.
func calledAs(program string, args []string) []string {
	switch name := strings.TrimSuffix(filepath.Base(program), ".exe"); name {
	case "nagios", "nagiostats":
		return append([]string{name}, args...)
	default:
		return args
	}
}

// nagiosOptions are those of the nagios program.
type nagiosOptions struct {
	help, version, verify, scheduling, daemon, precache, usePrecached bool
	mainFile                                                          string
}

// parseNagiosArgs reads the arguments as getopt does: options without a value may be grouped.
func parseNagiosArgs(args []string) (nagiosOptions, error) {
	var o nagiosOptions
	flags := map[string]*bool{
		"h": &o.help, "help": &o.help, "V": &o.version, "version": &o.version, "license": &o.version,
		"v": &o.verify, "verify-config": &o.verify, "s": &o.scheduling, "test-scheduling": &o.scheduling,
		"d": &o.daemon, "daemon": &o.daemon, "p": &o.precache, "precache-objects": &o.precache,
		"u": &o.usePrecached, "use-precached-objects": &o.usePrecached,
		// About the time a start takes, and paths no longer verified.
		"T": new(bool), "enable-timing-point": new(bool), "x": new(bool), "dont-verify-paths": new(bool),
	}
	for i, arg := range args {
		var names []string
		if long, ok := strings.CutPrefix(arg, "--"); ok {
			names = []string{long}
		} else if short, ok := strings.CutPrefix(arg, "-"); ok && short != "" {
			names = strings.Split(short, "")
		} else {
			if len(args) > i+1 {
				return o, newUsageError("nagios: unexpected argument %q", args[i+1])
			}
			o.mainFile = arg
			return o, nil
		}
		for _, name := range names {
			if name == "W" || name == "worker" || strings.HasPrefix(name, "worker=") {
				return o, newUsageError("nagios: --worker is not needed, Pollers run the checks")
			}
			flag, ok := flags[name]
			if !ok {
				return o, newUsageError("nagios: unknown option %q", arg)
			}
			*flag = true
		}
	}
	return o, nil
}

const nagiosUsage = `Usage: shinken nagios [options] <main_config_file>

Takes the arguments of the nagios program. Without -v, -s or -p, runs all the daemons in one
process, with the files that the main file names. The SHINKEN_* variables apply.

Options:
  -v, --verify-config          Verify all configuration data
  -s, --test-scheduling        Show how checks will be scheduled
  -p, --precache-objects       Write the objects to precached_object_file
  -u, --use-precached-objects  Accepted: the files are read again, which takes as little time
  -d, --daemon                 Run in the background
  -V, --version                Print the version`

// runNagios does what the nagios program would with the same arguments.
func runNagios(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	o, err := parseNagiosArgs(args)
	switch {
	case err != nil:
		fmt.Fprintln(stderr, err)
		return err
	case o.version:
		return runVersion(nil, stdout, stderr)
	case o.help || o.mainFile == "":
		fmt.Fprintln(stdout, nagiosUsage)
		if o.help {
			return nil
		}
		return newUsageError("nagios: the main configuration file is missing")
	}
	dir, err := nagiosConfigDir(o.mainFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return err
	}
	switch {
	case o.verify || o.scheduling || o.precache:
		return inspectNagiosConfig(o, dir, stdout, stderr)
	case o.daemon:
		return startNagiosDaemon(o.mainFile, dir, stdout)
	default:
		return runAllInOne([]string{"--config-dir", dir, "--nagios-files"}, logDefaults, stdout, stderr)
	}
}

func nagiosConfigDir(mainFile string) (string, error) {
	path, err := filepath.Abs(mainFile)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	if name := filepath.Base(path); name != "nagios.cfg" && name != "shinken.cfg" {
		return "", newUsageError("nagios: the main configuration file must be named nagios.cfg, not %s", name)
	}
	return filepath.Dir(path), nil
}

func inspectNagiosConfig(o nagiosOptions, dir string, stdout, stderr io.Writer) error {
	args := []string{"--config-dir", dir}
	if o.scheduling {
		args = append(args, "-s")
	}
	if err := runCheckConfig(args, stdout, stderr); err != nil {
		return err
	}
	if o.precache {
		if err := writePrecached(dir, stdout); err != nil {
			return err
		}
	}
	fmt.Fprintln(stdout, "\nThings look okay - No serious problems were detected during the pre-flight check")
	return nil
}

func writePrecached(dir string, stdout io.Writer) error {
	raw, err := config.LoadRawDirectory(dir)
	if err != nil {
		return err
	}
	raw.UseMainFiles = true
	compiled, _, err := config.Compile(raw)
	if err != nil {
		return err
	}
	path := compiled.FilesInUse().Precached
	if path == "" {
		return errors.New("precached_object_file is not set in the main configuration file")
	}
	data := nagfmt.Objects(compiledObjects(compiled), "shinken-go-"+version, time.Now())
	if err := fsutil.WriteFileAtomic(path, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Object precache file created: %s\n", path)
	return nil
}

// startNagiosDaemon runs the same program again, detached. What it prints goes next to log_file:
// a start that fails would otherwise leave no trace.
func startNagiosDaemon(mainFile, dir string, stdout io.Writer) error {
	compiled, _, err := config.LoadDirectory(dir)
	if err != nil {
		return err
	}
	logDir := dir
	if path := compiled.GlobalSettings.Files.Log; path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		logDir = filepath.Dir(path)
	}
	out, err := os.OpenFile(filepath.Join(logDir, "shinken-go.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	pid, err := startDetached([]string{"nagios", mainFile}, out)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Running in the background, pid %d, output in %s\n", pid, out.Name())
	return nil
}

// runNagiostats does what the nagiostats program of Nagios does.
func runNagiostats(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("nagiostats", stderr)
	var mainFile, statusFile, variables, delimiter string
	var mrtg, printVersion bool
	for _, name := range []string{"c", "config"} {
		fs.StringVar(&mainFile, name, defaultNagiosConfig, "main configuration file, which names the status file")
	}
	for _, name := range []string{"s", "statsfile"} {
		fs.StringVar(&statusFile, name, "", "status file, instead of the one of the main configuration file")
	}
	for _, name := range []string{"m", "mrtg"} {
		fs.BoolVar(&mrtg, name, false, "print only the variables asked for with -d, for MRTG")
	}
	for _, name := range []string{"d", "data"} {
		fs.StringVar(&variables, name, "", "comma-separated variables, such as NUMSVCOK or AVGACTSVCLAT")
	}
	for _, name := range []string{"D", "delimiter"} {
		fs.StringVar(&delimiter, name, "\n", "what separates the variables")
	}
	for _, name := range []string{"V", "version", "L", "license"} {
		fs.BoolVar(&printVersion, name, false, "print the version")
	}
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	if printVersion {
		return runVersion(nil, stdout, stderr)
	}
	if statusFile == "" {
		dir, err := nagiosConfigDir(mainFile)
		if err != nil {
			return err
		}
		raw, err := config.LoadRawDirectory(dir)
		if err != nil {
			return err
		}
		if statusFile = strings.TrimSpace(raw.GlobalSettings["status_file"]); statusFile == "" {
			return fmt.Errorf("status_file is not set in %s", mainFile)
		}
		if !filepath.IsAbs(statusFile) {
			statusFile = filepath.Join(dir, statusFile)
		}
	}
	file, err := os.Open(statusFile)
	if err != nil {
		return err
	}
	defer file.Close()
	stats, err := nagiostats.Read(file, time.Now())
	if err != nil {
		return fmt.Errorf("read %s: %w", statusFile, err)
	}
	if mrtg {
		names := slices.DeleteFunc(strings.Split(variables, ","), func(s string) bool { return s == "" })
		return stats.MRTG(stdout, names, delimiter)
	}
	fmt.Fprintf(stdout, "\nNagios Stats (shinken-go %s)\n\n", version)
	return stats.Print(stdout, statusFile)
}
