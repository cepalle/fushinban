// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import "github.com/cepalle/shinken-go/internal/domain"

// internalCommands are the commands that Shinken runs itself and that no configuration defines.
var internalCommands = map[string]string{
	"_internal_host_up": `builtin://check_dummy 0 "Host assumed to be UP"`,
	"_echo":             `builtin://check_repeat "$HOSTSTATE$" "$SERVICESTATE$" "$HOSTOUTPUT$" "$SERVICEOUTPUT$"`,
}

// addInternalCommands defines the commands of Shinken that objects use.
func (b *objectBuilder) addInternalCommands() {
	use := func(command string) {
		name := commandNameOf(command)
		line, ok := internalCommands[name]
		if _, defined := b.cfg.Commands[name]; ok && !defined {
			b.cfg.Commands[name] = domain.Command{Name: name, CommandLine: line}
		}
	}
	for _, h := range b.cfg.Hosts {
		use(h.CheckCommand)
	}
	for _, s := range b.cfg.Services {
		use(s.CheckCommand)
	}
}
