// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"testing"
)

func TestCheckRepeat(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		code   int
		output string
	}{
		{[]string{"UP", "WARNING", "alive", "slow"}, 1, "slow"},
		{[]string{"DOWN", "$SERVICESTATE$", "gone", "$SERVICEOUTPUT$"}, 2, "gone"},
		{[]string{"UP", "UNKNOWN", "alive", "what"}, 3, "what"},
		{[]string{"PENDING", "", "", ""}, 0, "No result yet"},
		{nil, 0, "No result yet"},
	} {
		if code, output := checkRepeat(context.Background(), PluginEnv{}, tc.args); code != tc.code || output != tc.output {
			t.Errorf("%q: %d %q, want %d %q", tc.args, code, output, tc.code, tc.output)
		}
	}
}
