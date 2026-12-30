// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"testing"
)

func TestCommandNeedsAnOperator(t *testing.T) {
	st := newConfiguredStore(t)
	const line = "COMMAND [1700000000] ENABLE_NOTIFICATIONS\n"
	for role, allowed := range map[string]bool{"": false, "viewer": false, "operator": true, "admin": true} {
		var got string
		_, err := ExecuteWithOptions(t.Context(), st, line, ExecuteOptions{Role: role, CommandExecutor: func(_ context.Context, line, _ string) error {
			got = line
			return nil
		}})
		if allowed && (err != nil || got != "[1700000000] ENABLE_NOTIFICATIONS") {
			t.Errorf("%q: executed %q, %v", role, got, err)
		}
		if !allowed && (StatusCode(err) != 403 || got != "") {
			t.Errorf("%q: executed %q, %v; want a refusal", role, got, err)
		}
	}
}
