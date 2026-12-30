// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestStatsGroupBy(t *testing.T) {
	st := newConfiguredStore(t)
	const raw = "GET hosts\nStats: sum latency\nStats: min latency\nStats: max latency\nStats: avg latency\nStatsGroupBy: state\nLocaltime: 1700000000\nOutputFormat: wrapped_json\n"
	res, err := ExecuteWithOptions(t.Context(), st, raw, ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[any][]any)
	for _, row := range res.Rows {
		got[row[0]] = row[1:]
	}
	if want := map[any][]any{0: {15.0, 5.0, 10.0, 7.5}, 1: {30.0, 30.0, 30.0, 30.0}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	code, body := formatResponseParts(res, res.OutputFormat)
	var doc struct {
		TotalCount int `json:"total_count"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || code != 200 || doc.TotalCount != 2 {
		t.Errorf("wrapped_json: %d %s, %v", code, body, err)
	}
}
