// SPDX-License-Identifier: AGPL-3.0-or-later

package mongoengine

import (
	"context"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// The first request of a transaction can reach the database after the one that aborts it, when the
// network comes back. It must not keep its locks.
func TestKillTransactions_LateRequest(t *testing.T) {
	t.Parallel()
	url := os.Getenv("FUSHINBAN_TEST_MONGODB_URL")
	if url == "" {
		t.Skip("FUSHINBAN_TEST_MONGODB_URL is not set")
	}
	e, err := Open(url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	db := e.client.Database("fushinban_abandon")
	defer func() { _ = db.Drop(context.WithoutCancel(t.Context())) }() //nolint:errcheck // cleaning
	if err := db.Drop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("c").InsertOne(t.Context(), bson.D{{Key: "_id", Value: 1}}); err != nil {
		t.Fatal(err)
	}
	session, err := e.client.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.StartTransaction(); err != nil {
		t.Fatal(err)
	}
	defer session.EndSession(context.WithoutCancel(t.Context()))
	set := func(ctx context.Context, value int) error {
		_, err := db.Collection("c").UpdateByID(ctx, 1, bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: value}}}})
		return err
	}
	go e.killTransactions(t.Context(), session.ID())
	time.Sleep(killInterval + killInterval/2)
	if err := set(mongo.NewSessionContext(t.Context(), session), 1); err != nil {
		t.Fatalf("late request: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*killInterval)
	defer cancel()
	if err := set(ctx, 2); err != nil {
		t.Errorf("the late request still holds back everyone: %v", err)
	}
}
