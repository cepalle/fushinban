// SPDX-License-Identifier: AGPL-3.0-or-later

package mongoengine_test

import (
	"context"
	"net/url"
	"os"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/docstore/enginetest"
	"github.com/cepalle/shinken-go/internal/store/docstore/mongoengine"
)

func TestMongoDB(t *testing.T) {
	server := os.Getenv("SHINKEN_TEST_MONGODB_URL")
	if server == "" {
		t.Skip("SHINKEN_TEST_MONGODB_URL not set")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	client, err := mongo.Connect(options.Client().ApplyURI(server))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	pool := &enginetest.Pool{
		Create: func(string) error { return nil }, // the first write creates it
		Empty: func(name string) error {
			for _, table := range docstore.Tables() {
				if _, err := client.Database(name).Collection("shinken_"+table.Name).DeleteMany(context.Background(), bson.D{}); err != nil {
					return err
				}
			}
			return nil
		},
		Drop: func(name string) { _ = client.Database(name).Drop(context.Background()) },
	}
	enginetest.Run(t, func(st *testing.T) func() docstore.Engine {
		st.Helper()
		db := *u
		db.Path = "/" + pool.Borrow(st, t)
		return func() docstore.Engine {
			eng, err := mongoengine.Open(db.String(), 8)
			if err != nil {
				t.Fatal(err)
			}
			return eng
		}
	})
}
