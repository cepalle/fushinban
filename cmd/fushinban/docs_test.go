// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/extcmd"
)

// These tests compare the documentation with the code. The French pages have the same codes as the
// English ones, and the references of the skills are copies of them: site/scripts/build.mjs checks it.

var (
	reVariable     = regexp.MustCompile(`\bFUSHINBAN_[A-Z0-9_]*[A-Z0-9]\b[_*]?`)
	reCodeSpan     = regexp.MustCompile("(?s)```.*?```|`[^`\n]+`")
	reDocFlag      = regexp.MustCompile(`(?:^|[\s` + "`" + `])--([a-z][a-z0-9-]*)`)
	reFlagSet      = regexp.MustCompile(`flag\.NewFlagSet\("?(\w+)`)
	reFlag         = regexp.MustCompile(`(?:fs|flags)\.(?:String|Bool|Int|Int64|Uint|Float64|Duration|Func|BoolFunc|Var|\w+Var)\((?:&?[\w.]+, *)?"([\w-]+)"`)
	reSubcommand   = regexp.MustCompile(`(?m)^\s*case ("[a-z-]+"(?:, *"[a-z-]+")*):`)
	reBuiltin      = regexp.MustCompile(`builtin://(\w+)`)
	reFushinbanCmd = regexp.MustCompile("(?m)(?:^|`)fushinban ([a-z][a-z-]+)")
)

func readTree(t *testing.T, keep func(path string) bool, roots ...string) string {
	t.Helper()
	var all strings.Builder
	for _, root := range roots {
		err := filepath.WalkDir(filepath.FromSlash("../../"+root), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !keep(filepath.ToSlash(path)) {
				return err
			}
			data, err := os.ReadFile(path)
			all.Write(data)
			all.WriteByte('\n')
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return all.String()
}

func readSiteI18n(t *testing.T, lang string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash("../../site/src/i18n/" + lang + ".json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("site/src/i18n/%s.json: %v", lang, err)
	}
	return out
}

func goSource(path string) bool {
	return strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
}

func markdown(path string) bool { return strings.HasSuffix(path, ".md") }

func doc(t *testing.T, name string) string {
	return readTree(t, markdown, "docs/en/"+name)
}

func variables(text string) map[string]bool {
	found := map[string]bool{}
	for _, name := range reVariable.FindAllString(text, -1) {
		if !strings.HasSuffix(name, "_") && !strings.HasSuffix(name, "*") {
			found[name] = true
		}
	}
	return found
}

func TestDocumentedVariables(t *testing.T) {
	// Names that are not settings: a macro prefix, the host name given to plugins, and test switches.
	notSettings := regexp.MustCompile(`^FUSHINBAN_(MACRO|HOSTNAME|CHAOS_SEEDS|TEST_\w+|OIDC)$`)
	code := variables(readTree(t, goSource, "cmd", "internal"))
	reference := variables(doc(t, "reference.md"))
	for name := range code {
		if !reference[name] && !notSettings.MatchString(name) {
			t.Errorf("docs/en/reference.md lacks %s", name)
		}
	}
	deploy := variables(readTree(t, func(string) bool { return true }, "docker-compose.yml", "deploy", ".agents/plugins/fushinban/skills/fushinban-migrate-legacy/scripts"))
	for name := range variables(readTree(t, markdown, "docs", ".agents", "README.md")) {
		if !code[name] && !deploy[name] {
			t.Errorf("the documentation names %s, which does not exist", name)
		}
	}
}

func TestDocumentedCommandsAndFlags(t *testing.T) {
	source := readTree(t, goSource, "cmd/fushinban")
	commands := map[string]bool{}
	for _, match := range reSubcommand.FindAllStringSubmatch(source, -1) {
		for name := range strings.SplitSeq(match[1], ",") {
			commands[strings.Trim(name, ` "`)] = true
		}
	}
	flags := map[string]bool{"help": true}
	for _, match := range reFlag.FindAllStringSubmatch(source+readTree(t, goSource, "internal/plugins"), -1) {
		flags[match[1]] = true
	}
	// Options of the other programs that the documentation uses.
	for _, name := range []string{
		"build", "profile", "bundle", "certificate-identity-regexp", "certificate-oidc-issuer", "ignore-missing",
		"namespace", "create-namespace", "set", "now", "strict", "install", "prefix",
		"remove-orphans", "reset-then-reuse-values", "network", "rm", "no-buffer",
	} {
		flags[name] = true
	}
	docs := readTree(t, markdown, "docs", ".agents", "README.md")
	for _, span := range reCodeSpan.FindAllString(docs, -1) {
		for _, match := range reDocFlag.FindAllStringSubmatch(span, -1) {
			if !flags[match[1]] {
				t.Errorf("the documentation names --%s, which does not exist: %.80q", match[1], span)
			}
		}
		for _, match := range reFushinbanCmd.FindAllStringSubmatch(span, -1) {
			if !commands[match[1]] {
				t.Errorf("the documentation names the command %q, which does not exist", match[1])
			}
		}
	}
}

func TestDocumentedChecks(t *testing.T) {
	checks := doc(t, "checks.md")
	source := readTree(t, goSource, "internal/plugins")
	known := map[string]bool{}
	// Addresses that only the tests replace.
	notForUsers := map[string]bool{"endpoint": true, "token-url": true, "auth-endpoint": true}
	// Each option belongs to the flag set declared above it.
	sets := reFlagSet.FindAllStringSubmatchIndex(source, -1)
	for i, set := range sets {
		name, end := source[set[2]:set[3]], len(source)
		if i+1 < len(sets) {
			end = sets[i+1][0]
		}
		if !strings.HasPrefix(name, "check_") {
			continue // a notification, or options shared by several checks
		}
		known[name] = true
		if !strings.Contains(checks, name) {
			t.Errorf("docs/en/checks.md lacks %s", name)
			continue
		}
		for _, match := range reFlag.FindAllStringSubmatch(source[set[1]:end], -1) {
			if notForUsers[match[1]] {
				continue
			}
			option := regexp.MustCompile(`(^|[^\w-])--?` + regexp.QuoteMeta(match[1]) + `($|[^\w-])`)
			if !option.MatchString(checks) {
				t.Errorf("docs/en/checks.md lacks the option -%s of %s", match[1], name)
			}
		}
	}
	for _, match := range reBuiltin.FindAllStringSubmatch(readTree(t, markdown, "docs", ".agents"), -1) {
		if !known[match[1]] && !strings.Contains(source, `"`+match[1]+`"`) {
			t.Errorf("the documentation names builtin://%s, which does not exist", match[1])
		}
	}
}

func TestDocumentedPacks(t *testing.T) {
	entries, err := os.ReadDir(filepath.FromSlash("../../internal/packs/data"))
	if err != nil {
		t.Fatal(err)
	}
	extend := doc(t, "extend.md")
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
		if !strings.Contains(extend, "| `"+entry.Name()+"` |") {
			t.Errorf("docs/en/extend.md lacks the pack %s", entry.Name())
		}
	}
	slices.Sort(names)
	packCount := len(names)
	if want := fmt.Sprintf("%d monitoring packs", packCount); !strings.Contains(readTree(t, markdown, "README.md"), want) {
		t.Errorf("README.md must announce %q", want)
	}
	for _, lang := range []string{"en", "fr"} {
		texts := readSiteI18n(t, lang)
		if !strings.Contains(texts["packs_title"], fmt.Sprintf("%d", packCount)) {
			t.Errorf("site/src/i18n/%s.json packs_title %q must announce %d packs", lang, texts["packs_title"], packCount)
		}
		summary := strings.ToLower(texts["packs_servers_p"] + " " + texts["packs_apps_p"] + " " + texts["packs_cloud_p"])
		for _, required := range []string{"windows", "vmware", "mysql"} {
			if !strings.Contains(summary, required) {
				t.Errorf("site/src/i18n/%s.json packs summary omits %q", lang, required)
			}
		}
	}
}

func TestDocumentedExternalCommandCount(t *testing.T) {
	count := len(extcmd.Names())
	enWant := fmt.Sprintf("%d external commands", count)
	frWant := fmt.Sprintf("%d commandes externes", count)

	for _, file := range []string{"README.md", "docs/en/compatibility.md", "docs/en/integrations.md"} {
		if !strings.Contains(readTree(t, markdown, file), enWant) {
			t.Errorf("%s must announce %q", file, enWant)
		}
	}
	if en := readSiteI18n(t, "en"); !strings.Contains(en["compat_tools_p"], enWant) {
		t.Errorf("site/src/i18n/en.json compat_tools_p %q must announce %q", en["compat_tools_p"], enWant)
	}
	if fr := readSiteI18n(t, "fr"); !strings.Contains(fr["compat_tools_p"], frWant) {
		t.Errorf("site/src/i18n/fr.json compat_tools_p %q must announce %q", fr["compat_tools_p"], frWant)
	}
}
