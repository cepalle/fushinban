// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Templates of Nagios for the lines of performance data files.
const (
	hostPerfdataTemplate    = "[HOSTPERFDATA]\t$TIMET$\t$HOSTNAME$\t$HOSTEXECUTIONTIME$\t$HOSTOUTPUT$\t$HOSTPERFDATA$"
	servicePerfdataTemplate = "[SERVICEPERFDATA]\t$TIMET$\t$HOSTNAME$\t$SERVICEDESC$\t$SERVICEEXECUTIONTIME$\t$SERVICELATENCY$\t$SERVICEOUTPUT$\t$SERVICEPERFDATA$"
)

// mainFiles returns the files that the main file names.
func mainFiles(settings map[string]string) domain.MainFiles {
	get := func(key string) string { return strings.TrimSpace(settings[key]) }
	return domain.MainFiles{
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
	}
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
