// SPDX-License-Identifier: AGPL-3.0-or-later

package memory_test

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/storetest"
)

func TestMemoryStore_ContractSuite(t *testing.T) {
	storetest.RunContractSuite(t, func(t *testing.T) storetest.FullStore {
		t.Helper()
		st := memory.New()
		t.Cleanup(st.Close)
		return st
	})
}
