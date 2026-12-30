// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestStateHistStartsWithTheStateOfThen(t *testing.T) {
	st, from := memory.New(), time.Unix(1_700_000_000, 0).UTC()
	must(t, st.UpsertServiceStatus(t.Context(), domain.ServiceStatus{HostName: "web", Description: "HTTP"}))
	for _, c := range []struct {
		state string
		at    time.Duration
	}{{"WARNING", -2 * time.Hour}, {"OK", -time.Hour}, {"CRITICAL", 60 * time.Second}, {"OK", time.Hour}} {
		must(t, st.AppendStateHistory(t.Context(), domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "web", ServiceDesc: "HTTP", State: c.state,
			StateType: domain.StateHard, Output: "HTTP " + c.state, OccurredAt: from.Add(c.at),
		}))
	}
	const columns = "GET statehist\nColumns: state state_type duration duration_part log_output from until\n"
	t0 := from.Unix()
	want := [][]any{
		{0, 1, int64(60), 0.6, "HTTP OK", t0, t0 + 60},
		{2, 1, int64(40), 0.4, "HTTP CRITICAL", t0 + 60, t0 + 100},
	}
	for _, period := range []string{
		fmt.Sprintf("Filter: time >= %d\nFilter: time <= %d\n", t0, t0+100),
		fmt.Sprintf("Filter: time > %d\nFilter: time < %d\n", t0-1, t0+100),
		fmt.Sprintf("Filter: from >= %d\nFilter: until <= %d\n", t0, t0+100),
		fmt.Sprintf("Filter: host_name = WEB\nFilter: time >= %d\nFilter: time <= %d\nAnd: 2\n", t0, t0+100),
	} {
		if got := query(t, st, columns+period); !reflect.DeepEqual(got, want) {
			t.Errorf("%q\n got %v\nwant %v", period, got, want)
		}
	}
	// Without a period, the history begins with the first change.
	if got := query(t, st, columns+"Filter: host_name = web\n"); len(got) != 4 || got[0][0] != 1 {
		t.Errorf("the whole history is %v", got)
	}
}

func TestStateHistReadsTheWholeHistory(t *testing.T) {
	const changes = 1200
	st, from := seedHistory(t, changes)
	end := from.Add(changes * time.Minute)
	rows := query(t, st, fmt.Sprintf(
		"GET statehist\nStats: sum duration\nStatsGroupBy: host_name state\nFilter: time >= %d\nFilter: time <= %d\n", from.Unix(), end.Unix()))
	got := make(map[string]any)
	for _, r := range rows {
		got[fmt.Sprint(r[0], " ", r[1])] = r[2]
	}
	half := (changes / 2 * time.Minute).Seconds()
	if want := map[string]any{"busy 0": half, "busy 1": half, "quiet 1": 2 * half}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
