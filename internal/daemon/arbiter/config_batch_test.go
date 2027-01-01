// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestSaveConfigFiles_AllOrNothing(t *testing.T) {
	b, dir := newSyncBench(t)
	ctx := context.Background()
	usesTemplate := "define host {\n  use tpl\n  host_name a\n  address 127.0.0.1\n}\n"
	template := "define host {\n  name tpl\n  register 0\n  check_command chk\n}\n"
	change := func(path, content string) rpc.ConfigFileChange {
		return rpc.ConfigFileChange{Path: path, Content: content}
	}
	apply := func(arb *Daemon, changes ...rpc.ConfigFileChange) error {
		_, err := arb.SaveConfigFiles(ctx, rpc.SaveConfigFilesRequest{Changes: changes, Author: "me"})
		return err
	}
	before := map[string]string{"hosts/a.cfg": hostCfg("a"), "hosts/b.cfg": hostCfg("b"), "hosts/tpl.cfg": ""}

	b.run("arb-1", dir, func(arb *Daemon) {
		// The second file is invalid: the first one is not written either.
		if err := apply(arb, change("hosts/a.cfg", hostCfg("a2")), change("hosts/b.cfg", "define host {\n  host_name")); !errors.Is(err, ErrValidation) {
			t.Errorf("invalid second file: %v", err)
		}
		// The third one cannot be written: the others are put back, on the disk and in the database.
		writes := 0
		arb.writeFileFn = func(root *os.Root, cleaned string, data []byte) error {
			if writes++; writes == 3 {
				return errors.New("disk full")
			}
			return writeFileAtomicInRoot(root, cleaned, data)
		}
		if err := apply(arb, change("hosts/a.cfg", hostCfg("a2")), change("hosts/tpl.cfg", template), change("hosts/b.cfg", hostCfg("b2"))); err == nil {
			t.Error("the disk is full and no error is given")
		}
		arb.writeFileFn = nil
		stale := change("hosts/b.cfg", hostCfg("b2"))
		stale.ExpectedSHA256 = sha256Hex([]byte("older"))
		exists := change("hosts/b.cfg", hostCfg("b2"))
		exists.ExpectedSHA256 = rpc.NoFileSHA256
		for name, ch := range map[string]rpc.ConfigFileChange{"changed since": stale, "created since": exists} {
			if err := apply(arb, change("hosts/a.cfg", hostCfg("a2")), ch); !errors.Is(err, ErrConflict) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := apply(arb, change("hosts/a.cfg", hostCfg("a2")), change("hosts/a.cfg", hostCfg("a3"))); err == nil {
			t.Error("the same file was changed twice")
		}
	})
	b.want(dir, before)

	// Neither file is valid without the other one.
	b.run("arb-1", dir, func(arb *Daemon) {
		if err := apply(arb, change("hosts/a.cfg", usesTemplate), change("hosts/tpl.cfg", template), rpc.ConfigFileChange{Path: "hosts/b.cfg", Delete: true}); err != nil {
			t.Error(err)
		}
	})
	b.want(dir, map[string]string{"hosts/a.cfg": usesTemplate, "hosts/tpl.cfg": template, "hosts/b.cfg": ""})
}
