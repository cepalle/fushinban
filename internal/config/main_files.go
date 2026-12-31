// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// Templates of Nagios for the lines of performance data files.
const (
	hostPerfdataTemplate    = "[HOSTPERFDATA]\t$TIMET$\t$HOSTNAME$\t$HOSTEXECUTIONTIME$\t$HOSTOUTPUT$\t$HOSTPERFDATA$"
	servicePerfdataTemplate = "[SERVICEPERFDATA]\t$TIMET$\t$HOSTNAME$\t$SERVICEDESC$\t$SERVICEEXECUTIONTIME$\t$SERVICELATENCY$\t$SERVICEOUTPUT$\t$SERVICEPERFDATA$"
)

// defaultRetentionMinutes is the retention_update_interval of Nagios.
const defaultRetentionMinutes = 60

// mainFiles returns the files that the main file names.
func mainFiles(settings map[string]string, onErr func(msg string)) domain.MainFiles {
	get := func(key string) string { return strings.TrimSpace(settings[key]) }
	out := domain.MainFiles{
		Resource:       get("resource_file"),
		ObjectCache:    get("object_cache_file"),
		Precached:      get("precached_object_file"),
		Status:         get("status_file"),
		Retention:      get("state_retention_file"),
		Log:            get("log_file"),
		LogArchiveDir:  get("log_archive_path"),
		Command:        get("command_file"),
		CheckResultDir: get("check_result_path"),
		Temp:           get("temp_file"),
		TempDir:        get("temp_path"),
		QuerySocket:    get("query_socket"),
		Lock:           get("lock_file"),
		StatusInterval: parseGlobalTimeout(settings, "status_update_interval", onErr),
	}
	if on := parseGlobalBool(settings, "use_syslog", onErr); on != nil {
		out.Syslog = *on
	}
	if keep := parseGlobalBool(settings, "retain_state_information", onErr); keep != nil && !*keep {
		out.NoRetention = true
	}
	if out.Retention == "" {
		return out
	}
	minutes := defaultRetentionMinutes // whatever interval_length is
	if n := parseGlobalInt(settings, "retention_update_interval", onErr); n != nil {
		minutes = max(*n, 0)
	}
	out.RetentionInterval = time.Duration(minutes) * time.Minute
	return out
}

// FilesInUse returns the files of the main file that the Broker and the Receiver use, nil when
// they are to be left alone.
func (c *CompiledConfig) FilesInUse() *domain.FilesInUse {
	gs := &c.GlobalSettings
	if !gs.Files.InUse {
		return nil
	}
	out := &domain.FilesInUse{MainFiles: gs.Files, UserMacros: map[string]string{}}
	base := filepath.Dir(gs.Files.MainConfig)
	locate := func(path string) string {
		if path == "" || filepath.IsAbs(path) || gs.Files.MainConfig == "" {
			return path
		}
		return filepath.Join(base, path)
	}
	for _, path := range []*string{
		&out.ObjectCache, &out.Precached, &out.Status, &out.Retention, &out.Log, &out.LogArchiveDir,
		&out.Command, &out.CheckResultDir, &out.QuerySocket, &out.Lock,
	} {
		*path = locate(*path)
	}
	out.HostPerfdata = c.perfdataFile(gs.HostPerfdata, locate, out.UserMacros)
	out.ServicePerfdata = c.perfdataFile(gs.ServicePerfdata, locate, out.UserMacros)
	return out
}

// perfdataFile adds to macros the $USERn$ macros that the processing command needs, and no other:
// they often are passwords.
func (c *CompiledConfig) perfdataFile(export domain.PerfdataExport, locate func(string) string, macros map[string]string) domain.PerfdataFile {
	out := domain.PerfdataFile{Path: locate(export.File), Mode: export.Mode}
	if out.Path == "" || export.ProcessingCommand == "" || export.ProcessingInterval <= 0 {
		return out
	}
	name, args := macro.SplitCommandCall(export.ProcessingCommand)
	for i := range c.Commands {
		if c.Commands[i].Name != name {
			continue
		}
		out.CommandLine, out.Args = c.Commands[i].CommandLine, args
		out.Interval, out.Timeout = export.ProcessingInterval, c.GlobalSettings.PerfdataTimeout
		used := strings.ToUpper(out.CommandLine + " " + strings.Join(args, " "))
		for key, value := range c.UserMacros {
			if strings.Contains(used, "$"+strings.Trim(strings.ToUpper(key), "$")+"$") {
				macros[key] = value
			}
		}
	}
	return out
}

// parsePerfdataExport reads the *_perfdata_* directives of kind, "host" or "service".
func parsePerfdataExport(settings map[string]string, kind string, onErr func(msg string)) domain.PerfdataExport {
	get := func(name string) string { return strings.TrimSpace(settings[kind+"_perfdata_"+name]) }
	out := domain.PerfdataExport{
		Command:            get("command"),
		File:               get("file"),
		ProcessingCommand:  get("file_processing_command"),
		ProcessingInterval: parseGlobalTimeout(settings, kind+"_perfdata_file_processing_interval", onErr),
	}
	if keep := parseGlobalBool(settings, kind+"_perfdata_process_empty_results", onErr); keep != nil {
		out.SkipEmpty = !*keep
	}
	if out.File == "" {
		return out
	}
	template := hostPerfdataTemplate
	if kind == "service" {
		template = servicePerfdataTemplate
	}
	out.Template = strings.NewReplacer(`\t`, "\t", `\r`, "\r", `\n`, "\n").Replace(cmp.Or(get("file_template"), template))
	switch mode := cmp.Or(get("file_mode"), "a"); mode {
	case "a", "w", "p":
		out.Mode = mode
	default:
		out.Mode = "a"
		onErr(fmt.Sprintf("invalid %s_perfdata_file_mode %q (expected a, w or p)", kind, mode))
	}
	return out
}
