// SPDX-License-Identifier: AGPL-3.0-or-later

package mongoengine_test

import (
	"testing"

	"github.com/cepalle/fushinban/internal/store/database/databasetest"
)

func TestMongoDB(t *testing.T) { databasetest.MongoDB.Run(t) }
