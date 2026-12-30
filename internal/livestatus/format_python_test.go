// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"strings"
	"testing"
)

func TestPythonOutput(t *testing.T) {
	st := newConfiguredStore(t)
	res, err := ExecuteWithOptions(t.Context(), st,
		"GET hosts\nColumns: name state output\nFilter: name = web-01\nOutputFormat: python3\nColumnHeaders: on\n", ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	const want = `[['name', 'state', 'output'], ['web-01', 0, 'OK - alive\'n\'well\nline2']]`
	if got := string(FormatResponse(res, res.OutputFormat, false)); strings.TrimSpace(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
