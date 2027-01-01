// SPDX-License-Identifier: AGPL-3.0-or-later

package packs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
)

func TestListAndGet(t *testing.T) {
	list := List()
	wantNames := []string{
		"cloud-aws", "cloud-azure", "cloud-cloudflare", "cloud-gcp", "cloud-ovh", "cloud-scaleway",
		"http", "kubernetes", "linux", "mysql", "postgresql", "redis", "snmp-network", "vmware", "windows",
	}
	if len(list) != len(wantNames) {
		t.Fatalf("expected %d packs, got %d", len(wantNames), len(list))
	}

	for i, want := range wantNames {
		if list[i].Name != want {
			t.Fatalf("List()[%d].Name = %q, want %q", i, list[i].Name, want)
		}
		if list[i].Version == "" || list[i].Description == "" || list[i].Category == "" {
			t.Fatalf("pack %q missing required metadata: %+v", want, list[i])
		}
		if len(list[i].Tags) == 0 || len(list[i].Files) == 0 {
			t.Fatalf("pack %q missing tags or files: %+v", want, list[i])
		}

		got, ok := Get(strings.ToUpper(want))
		if !ok || got.Name != want {
			t.Fatalf("Get(%q) failed: ok=%v got=%+v", want, ok, got)
		}
	}

	if _, ok := Get("does-not-exist"); ok {
		t.Fatal("expected Get(does-not-exist) to return false")
	}

	if _, _, ok := RenderPackFile("does-not-exist"); ok {
		t.Fatal("expected RenderPackFile(does-not-exist) to return false")
	}

	// Ensure returned manifests are deep copies and mutating them does not corrupt registry.
	m, _ := Get("linux")
	m.Tags[0] = "mutated"
	m.Files["commands.cfg"] = "mutated"
	m2, _ := Get("linux")
	if m2.Tags[0] == "mutated" || m2.Files["commands.cfg"] == "mutated" {
		t.Fatal("registry was mutated through returned PackManifest copy")
	}
}

func TestEveryPack_ParseTextAndCompileStandalone(t *testing.T) {
	for _, p := range List() {
		t.Run(p.Name, func(t *testing.T) {
			filename, content, ok := RenderPackFile(p.Name)
			if !ok {
				t.Fatalf("RenderPackFile(%q) returned ok=false", p.Name)
			}
			if filename != fmt.Sprintf("pack-%s.cfg", p.Name) {
				t.Fatalf("unexpected filename %q", filename)
			}
			if !strings.Contains(content, "define command") || !strings.Contains(content, "define discoveryrule") {
				t.Fatalf("rendered pack %q missing expected command/discoveryrule blocks", p.Name)
			}

			raw, err := config.ParseText(filename, content)
			if err != nil {
				t.Fatalf("ParseText(%s) error: %v", filename, err)
			}
			cfg, res, err := config.Compile(raw)
			if err != nil || !res.Valid {
				t.Fatalf("Compile(%s) failed: err=%v errors=%+v", filename, err, res.Errors)
			}
			if len(cfg.Commands) == 0 {
				t.Fatalf("pack %q compiled 0 commands", p.Name)
			}
			if len(cfg.DiscoveryRules) == 0 {
				t.Fatalf("pack %q compiled 0 discovery rules", p.Name)
			}
			if p.Name == "http" && len(cfg.Triggers) == 0 {
				t.Fatal("http pack must define at least one high-latency trigger")
			}
			if p.Name == "snmp-network" && !strings.Contains(content, "builtin://check_snmp") {
				t.Fatal("snmp-network pack must use builtin://check_snmp")
			}
		})
	}
}

func TestEveryPack_InstallIntoDemoConfigCompilesCleanly(t *testing.T) {
	demoDir := filepath.Join("..", "..", "configs", "demo")
	if _, err := os.Stat(demoDir); err != nil {
		t.Fatalf("configs/demo not found at %s: %v", demoDir, err)
	}

	// Test installing each pack individually into configs/demo.
	for _, p := range List() {
		t.Run("single_"+p.Name, func(t *testing.T) {
			tmpDir := t.TempDir()
			copyDemoConfig(t, demoDir, tmpDir)

			filename, content, ok := RenderPackFile(p.Name)
			if !ok {
				t.Fatalf("RenderPackFile(%q) failed", p.Name)
			}
			installPackIntoDir(t, tmpDir, filename, content)

			cfg, res, err := config.LoadDirectory(tmpDir)
			if err != nil || !res.Valid {
				t.Fatalf("LoadDirectory after installing %q failed: err=%v errors=%+v", p.Name, err, res.Errors)
			}
			if len(cfg.Hosts) == 0 {
				t.Fatalf("expected demo hosts after installing %q", p.Name)
			}
		})
	}

	// Test installing ALL the packs simultaneously into configs/demo + instantiating hosts/services from every pack template!
	t.Run("all_packs_together_with_concrete_objects", func(t *testing.T) {
		tmpDir := t.TempDir()
		copyDemoConfig(t, demoDir, tmpDir)

		for _, p := range List() {
			filename, content, ok := RenderPackFile(p.Name)
			if !ok {
				t.Fatalf("RenderPackFile(%q) failed", p.Name)
			}
			installPackIntoDir(t, tmpDir, filename, content)
		}

		// Instantiate concrete hosts & services using templates from all 6 packs.
		usageCfg := `
define host {
	use       pack-linux-host
	host_name pack-test-linux
	address   10.99.0.1
}
define service {
	use                 pack-linux-cpu-service
	host_name           pack-test-linux
	service_description Pack Linux CPU
}
define host {
	use       pack-http-host
	host_name pack-test-http
	address   10.99.0.2
}
define service {
	use                 pack-http-service
	host_name           pack-test-http
	service_description Pack HTTP
}
define service {
	use                 pack-http-tls-service
	host_name           pack-test-http
	service_description Pack TLS
}
define host {
	use       pack-postgresql-host
	host_name pack-test-pg
	address   10.99.0.3
}
define service {
	use                 pack-postgresql-conn-service
	host_name           pack-test-pg
	service_description Pack PG Conns
}
define host {
	use       pack-redis-host
	host_name pack-test-redis
	address   10.99.0.4
}
define service {
	use                 pack-redis-mem-service
	host_name           pack-test-redis
	service_description Pack Redis Mem
}
define service {
	use                 pack-redis-persistence-service
	host_name           pack-test-redis
	service_description Pack Redis Persistence
}
define service {
	use                 pack-postgresql-lag-service
	host_name           pack-test-pg
	service_description Pack PG Lag
}
define host {
	use       pack-kubernetes-host
	host_name pack-test-k8s
	address   10.99.0.5
}
define service {
	use                 pack-kubernetes-readyz-service
	host_name           pack-test-k8s
	service_description Pack K8s Readyz
}
define host {
	use       pack-snmp-router
	host_name pack-test-router
	address   10.99.0.6
}
define service {
	use                 pack-snmp-ifoper-service
	host_name           pack-test-router
	service_description Pack SNMP IfOper
}
define host {
	use       pack-mysql-host
	host_name pack-test-mysql
	address   10.99.0.7
}
define service {
	use                 pack-mysql-ping-service
	host_name           pack-test-mysql
	service_description Pack mysql ping
}
define service {
	use                 pack-mysql-lag-service
	host_name           pack-test-mysql
	service_description Pack mysql lag
}
define service {
	use                 pack-mysql-running-service
	host_name           pack-test-mysql
	service_description Pack mysql running
}
define service {
	use                 pack-mysql-galera-service
	host_name           pack-test-mysql
	service_description Pack mysql galera
}
define host {
	use       pack-vmware-host
	host_name pack-test-vmware
	address   10.99.0.8
}
define service {
	use                 pack-vmware-hosts-service
	host_name           pack-test-vmware
	service_description Pack vmware hosts
}
define service {
	use                 pack-vmware-datastores-service
	host_name           pack-test-vmware
	service_description Pack vmware datastores
}
define service {
	use                 pack-vmware-snapshots-service
	host_name           pack-test-vmware
	service_description Pack vmware snapshots
}
define service {
	use                 pack-vmware-alarms-service
	host_name           pack-test-vmware
	service_description Pack vmware alarms
}
define host {
	use       pack-windows-host
	host_name pack-test-windows
	address   10.99.0.9
}
define service {
	use                 pack-windows-cpu-service
	host_name           pack-test-windows
	service_description Pack windows cpu
}
define service {
	use                 pack-windows-disk-service
	host_name           pack-test-windows
	service_description Pack windows disk
}
define service {
	use                 pack-windows-services-service
	host_name           pack-test-windows
	service_description Pack windows services
}
define service {
	use                 pack-windows-uptime-service
	host_name           pack-test-windows
	service_description Pack windows uptime
}
define service {
	use                 pack-windows-nrpe-cpu-service
	host_name           pack-test-windows
	service_description Pack windows nrpe-cpu
}
define host {
	use       pack-cloud-aws-host
	host_name pack-test-aws
	address   sts.us-east-1.amazonaws.com
}
define service {
	use                 pack-cloud-aws-ec2-service
	host_name           pack-test-aws
	service_description Pack AWS EC2
}
define service {
	use                 pack-cloud-aws-ec2-cpu-service
	host_name           pack-test-aws
	service_description Pack AWS EC2 CPU
}
define host {
	use       pack-cloud-gcp-host
	host_name pack-test-gcp
	address   status.cloud.google.com
}
define service {
	use                 pack-cloud-gcp-gce-service
	host_name           pack-test-gcp
	service_description Pack GCP GCE
}
define host {
	use       pack-cloud-ovh-host
	host_name pack-test-ovh
	address   eu.api.ovh.com
}
define service {
	use                 pack-cloud-ovh-instance-service
	host_name           pack-test-ovh
	service_description Pack OVH Instance
}
define host {
	use       pack-cloud-azure-host
	host_name pack-test-azure
	address   management.azure.com
}
define service {
	use                 pack-cloud-azure-vm-service
	host_name           pack-test-azure
	service_description Pack Azure VM
}
define host {
	use       pack-cloud-scaleway-host
	host_name pack-test-scw
	address   api.scaleway.com
}
define service {
	use                 pack-cloud-scaleway-instance-service
	host_name           pack-test-scw
	service_description Pack SCW Instance
}
define host {
	use       pack-cloud-cloudflare-host
	host_name pack-test-cf
	address   api.cloudflare.com
}
define service {
	use                 pack-cloud-cloudflare-zone-service
	host_name           pack-test-cf
	service_description Pack CF Zone
}
`
		installPackIntoDir(t, tmpDir, "pack-test-usage.cfg", usageCfg)

		cfg, res, err := config.LoadDirectory(tmpDir)
		if err != nil || !res.Valid {
			t.Fatalf("LoadDirectory with all packs + concrete objects failed: err=%v errors=%+v", err, res.Errors)
		}
		if len(cfg.Triggers) < 2 {
			t.Fatalf("expected http pack triggers compiled, got %d", len(cfg.Triggers))
		}
		if len(cfg.DiscoveryRules) < 18 {
			t.Fatalf("expected demo + 15 pack discovery rules, got %d", len(cfg.DiscoveryRules))
		}
	})
}

// Every host macro used by a pack must have a default value in the pack, otherwise its name is sent
// to the check as is. A cloud host must not depend on the status page of the provider: an incident
// would mark the host DOWN and hide the alerts of its services.
func TestPackMacrosAndCloudHostChecks(t *testing.T) {
	macroRe := regexp.MustCompile(`\$_HOST([A-Z0-9_]+)\$`)
	for _, p := range List() {
		_, content, ok := RenderPackFile(p.Name)
		if !ok {
			t.Fatalf("pack %s cannot be rendered", p.Name)
		}
		for _, m := range macroRe.FindAllStringSubmatch(content, -1) {
			if !regexp.MustCompile(`(?m)^\s+_` + m[1] + `(\s|$)`).MatchString(content) {
				t.Errorf("pack %s: macro %s has no default value", p.Name, m[0])
			}
		}
		if strings.HasPrefix(p.Name, "cloud-") {
			host := regexp.MustCompile(`(?s)define host \{.*?check_command\s+(\S+)`).FindStringSubmatch(content)
			if host == nil || (!strings.HasSuffix(host[1], "_api") && !strings.HasSuffix(host[1], "_sts")) {
				t.Errorf("pack %s: unexpected host check %v", p.Name, host)
			}
		}
	}
}

func TestEmbeddedPacksMirrorConfigsPacksDirectory(t *testing.T) {
	diskRoot := filepath.Join("..", "..", "configs", "packs")
	err := fs.WalkDir(embeddedFS, "data", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel := strings.TrimPrefix(p, "data/")
		embBytes, err := embeddedFS.ReadFile(p)
		if err != nil {
			return err
		}
		diskPath := filepath.Join(diskRoot, filepath.FromSlash(rel))
		diskBytes, err := os.ReadFile(diskPath)
		if err != nil {
			t.Errorf("mirrored file missing at %s: %v", diskPath, err)
			return nil
		}
		embNorm := strings.ReplaceAll(string(embBytes), "\r\n", "\n")
		diskNorm := strings.ReplaceAll(string(diskBytes), "\r\n", "\n")
		if embNorm != diskNorm {
			t.Errorf("embedded file %s differs from mirrored file %s", p, diskPath)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir embedded packs failed: %v", err)
	}
}

func copyDemoConfig(t *testing.T, srcDir, dstDir string) {
	t.Helper()
	err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		dst := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
	if err != nil {
		t.Fatalf("copyDemoConfig %s -> %s: %v", srcDir, dstDir, err)
	}
}

func installPackIntoDir(t *testing.T, dir, filename, content string) {
	t.Helper()
	packsDir := filepath.Join(dir, "packs")
	if info, err := os.Stat(packsDir); err == nil && info.IsDir() {
		if err := os.WriteFile(filepath.Join(packsDir, filename), []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile packs/%s: %v", filename, err)
		}
		return
	}
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile %s: %v", filename, err)
	}
	mainPath := filepath.Join(dir, "shinken.cfg")
	mainBytes, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatalf("ReadFile shinken.cfg: %v", err)
	}
	updated := strings.TrimRight(string(mainBytes), "\r\n") + "\ncfg_file=" + filename + "\n"
	if err := os.WriteFile(mainPath, []byte(updated), 0o600); err != nil {
		t.Fatalf("WriteFile shinken.cfg: %v", err)
	}
}

func TestRegistry_ComposableLoadDirAndInstall(t *testing.T) {
	reg, err := NewEmbeddedRegistry()
	if err != nil {
		t.Fatalf("NewEmbeddedRegistry: %v", err)
	}
	if len(reg.List()) != 15 {
		t.Fatalf("expected 15 embedded packs, got %d", len(reg.List()))
	}

	// Load custom pack directory on top of embedded registry.
	customRoot := t.TempDir()
	customPackDir := filepath.Join(customRoot, "custom-app")
	if err := os.MkdirAll(customPackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customPackDir, "pack.json"), []byte(`{
		"name": "custom-app",
		"version": "1.2.3",
		"description": "Custom application pack",
		"category": "Application",
		"tags": ["custom", "app"]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customPackDir, "commands.cfg"), []byte(`
define command {
	command_name pack_custom_app_check
	command_line builtin://check_dummy 0 OK
}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := reg.LoadDir(customRoot); err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(reg.List()) != 16 {
		t.Fatalf("expected 16 packs after LoadDir, got %d", len(reg.List()))
	}
	got, ok := reg.Get("custom-app")
	if !ok || got.Version != "1.2.3" {
		t.Fatalf("unexpected custom-app manifest: ok=%v got=%+v", ok, got)
	}

	// Install custom pack into destination directory.
	destDir := filepath.Join(t.TempDir(), "packs")
	writtenPath, err := reg.Install("custom-app", destDir)
	if err != nil {
		t.Fatalf("Registry.Install: %v", err)
	}
	if filepath.Base(writtenPath) != "pack-custom-app.cfg" {
		t.Fatalf("unexpected installed path: %s", writtenPath)
	}
	data, err := os.ReadFile(writtenPath)
	if err != nil || !strings.Contains(string(data), "pack_custom_app_check") {
		t.Fatalf("installed pack missing content: err=%v content=%q", err, string(data))
	}

	// Package-level Install wrapper works for embedded packs.
	embPath, err := Install("linux", destDir)
	if err != nil {
		t.Fatalf("Install(linux): %v", err)
	}
	if filepath.Base(embPath) != "pack-linux.cfg" {
		t.Fatalf("unexpected embedded install path: %s", embPath)
	}

	// Unknown pack returns ErrNotFound.
	if _, err := reg.Install("does-not-exist", destDir); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown pack, got %v", err)
	}

	// Invalid pack name with path traversal in pack.json must be rejected by LoadDir.
	badRoot := t.TempDir()
	badDir := filepath.Join(badRoot, "evil")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "pack.json"), []byte(`{"name":"../escape","version":"1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewRegistry().LoadDir(badRoot); err == nil {
		t.Fatal("expected LoadDir to reject traversal pack name")
	}

	// Oversized pack file (> 1 MiB) must be rejected.
	bigRoot := t.TempDir()
	bigDir := filepath.Join(bigRoot, "oversized")
	if err := os.MkdirAll(bigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigDir, "pack.json"), []byte(`{"name":"oversized","version":"1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigDir, "commands.cfg"), make([]byte, maxPackFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewRegistry().LoadDir(bigRoot); err == nil {
		t.Fatal("expected LoadDir to reject file exceeding 1 MiB")
	}

	// Symlink escaping packs directory must be rejected by os.OpenRoot.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.cfg")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	symRoot := t.TempDir()
	symPack := filepath.Join(symRoot, "sympack")
	if err := os.MkdirAll(symPack, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symPack, "pack.json"), []byte(`{"name":"sympack","version":"1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(symPack, "escape.cfg")); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}
	if err := NewRegistry().LoadDir(symRoot); err == nil {
		t.Fatal("expected LoadDir to reject symlink escaping root directory")
	}
}

func TestRegistry_SubdirsPackCollisionsAndInstallCollisions(t *testing.T) {
	// 1. Subdirectories (nested pack category + nested .cfg subdir inside pack).
	subRoot := t.TempDir()
	nestedPack := filepath.Join(subRoot, "category", "nested-app")
	nestedCfgDir := filepath.Join(nestedPack, "services")
	if err := os.MkdirAll(nestedCfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedPack, "pack.json"), []byte(`{"name":"nested-app","version":"1.0","description":"nested","category":"app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedCfgDir, "web.cfg"), []byte(`
define command {
	command_name pack_nested_cmd
	command_line builtin://check_dummy 0 OK
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := reg.LoadDir(subRoot); err != nil {
		t.Fatalf("LoadDir with nested subdirectories failed: %v", err)
	}
	_, rendered, ok := reg.RenderPackFile("nested-app")
	if !ok || !strings.Contains(rendered, "pack_nested_cmd") {
		t.Fatalf("expected nested .cfg rendered, ok=%v content=%q", ok, rendered)
	}

	// 2. Pack name collision in LoadDir must fail.
	if err := reg.LoadDir(subRoot); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate pack name in LoadDir, got %v", err)
	}

	// 2b. Colliding with an embedded built-in pack gives a clear built-in hint and deterministic error.
	embReg, err := NewEmbeddedRegistry()
	if err != nil {
		t.Fatalf("NewEmbeddedRegistry: %v", err)
	}
	dupBuiltin := t.TempDir()
	for _, n := range []string{"linux", "http"} {
		pdir := filepath.Join(dupBuiltin, n)
		if err := os.MkdirAll(pdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, "pack.json"), []byte(`{"name":"`+n+`","version":"1.0.0"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := embReg.LoadDir(dupBuiltin); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), `"http"`) || !strings.Contains(err.Error(), "built-in pack") {
		t.Fatalf("expected deterministic built-in collision error for http, got %v", err)
	}

	// 3. Object/command collision in Install against an existing file in destDir must fail.
	destDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(destDir, "existing.cfg"), []byte(`
define command {
	command_name pack_nested_cmd
	command_line builtin://check_dummy 0 OK
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install("nested-app", destDir); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on Install command collision, got %v", err)
	}

	// 4. Re-installing into a clean directory (idempotent overwrite of pack-<name>.cfg) succeeds.
	cleanDest := t.TempDir()
	if _, err := reg.Install("nested-app", cleanDest); err != nil {
		t.Fatalf("first Install failed: %v", err)
	}
	if _, err := reg.Install("nested-app", cleanDest); err != nil {
		t.Fatalf("idempotent re-Install failed: %v", err)
	}

	// 5. Case-insensitive target filename collision skip & unparseable existing .cfg tolerance.
	caseDest := t.TempDir()
	if err := os.WriteFile(filepath.Join(caseDest, "PACK-NESTED-APP.cfg"), []byte(`
define command {
	command_name pack_nested_cmd
	command_line builtin://check_dummy 0 OK
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(caseDest, "corrupt.cfg"), []byte("define host { unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install("nested-app", caseDest); err != nil {
		t.Fatalf("expected case-insensitive self-skip + corrupt.cfg warning skip, got %v", err)
	}
}

func TestSNMPNetworkPack_IfOperUsesRange1to1(t *testing.T) {
	_, content, ok := RenderPackFile("snmp-network")
	if !ok {
		t.Fatal("RenderPackFile(snmp-network) failed")
	}
	if !strings.Contains(content, "-o 1.3.6.1.2.1.2.2.1.8.$ARG1$ -c 1:1 -l if_oper_status") {
		t.Fatalf("expected pack_check_snmp_ifoper to use -c 1:1, got:\n%s", content)
	}
}

func TestRegistry_InstallFullCfgDirCollisionAndShinkenCfgCheck(t *testing.T) {
	// Build a minimal custom pack for deterministic collision & shinken.cfg checks.
	customRoot := t.TempDir()
	packDir := filepath.Join(customRoot, "my-pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "pack.json"), []byte(`{"name":"my-pack","version":"1.0","description":"test","category":"app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "commands.cfg"), []byte(`
define command {
	command_name pack_mypack_cmd
	command_line builtin://check_dummy 0 OK
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := reg.LoadDir(customRoot); err != nil {
		t.Fatalf("LoadDir: %v", err)
	}

	// 1. Collision in <cfgDir>/commands.cfg (outside packs/) must be rejected with ErrConflict.
	cfgDir1 := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir1, "commands.cfg"), []byte(`
define command {
	command_name pack_mypack_cmd
	command_line builtin://check_dummy 0 Existing
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install("my-pack", filepath.Join(cfgDir1, "packs")); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict against <cfgDir>/commands.cfg, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cfgDir1, "packs", "pack-my-pack.cfg")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("pack file must not be written on collision: statErr=%v", statErr)
	}

	// 2. .fushinban/ backup metadata directory must be ignored during collision check.
	cfgDir2 := t.TempDir()
	fushinbanBackup := filepath.Join(cfgDir2, ".fushinban", "backup")
	if err := os.MkdirAll(fushinbanBackup, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fushinbanBackup, "commands.cfg"), []byte(`
define command {
	command_name pack_mypack_cmd
	command_line builtin://check_dummy 0 Backup
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install("my-pack", filepath.Join(cfgDir2, "packs")); err != nil {
		t.Fatalf("expected .fushinban/ dir ignored during collision check, got %v", err)
	}

	// 3. shinken.cfg present WITHOUT cfg_dir=packs must fail clearly with ErrInvalidConfig and write nothing.
	cfgDir3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir3, "shinken.cfg"), []byte("cfg_file=hosts.cfg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install("my-pack", filepath.Join(cfgDir3, "packs")); !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig when shinken.cfg omits cfg_dir=packs, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cfgDir3, "packs", "pack-my-pack.cfg")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("pack file must not be written when shinken.cfg lacks cfg_dir=packs: statErr=%v", statErr)
	}

	// 4. shinken.cfg WITH cfg_dir=packs succeeds; also supports ./packs and nested cfg_file includes.
	for name, fushinbanCfg := range map[string]string{
		"direct":   "cfg_file=hosts.cfg\ncfg_dir=packs\n",
		"dot-path": "cfg_dir=./packs/ ; trailing comment\n",
		"nested":   "cfg_file=includes.cfg\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte(fushinbanCfg), 0o600); err != nil {
				t.Fatal(err)
			}
			if name == "nested" {
				if err := os.WriteFile(filepath.Join(dir, "includes.cfg"), []byte("cfg_dir=packs\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			written, err := reg.Install("my-pack", filepath.Join(dir, "packs"))
			if err != nil {
				t.Fatalf("expected Install to succeed for %s shinken.cfg, got %v", name, err)
			}
			if _, statErr := os.Stat(written); statErr != nil {
				t.Fatalf("expected written pack file at %s: %v", written, statErr)
			}
		})
	}
}
