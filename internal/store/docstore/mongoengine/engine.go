// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mongoengine runs a docstore on MongoDB. Transactions need a replica set, which may have a
// single member.
package mongoengine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/docstore"
)

const (
	prefix          = "shinken_" // kept since the project changed its name, as is defaultDatabase
	lockCollection  = prefix + "locks"
	defaultDatabase = "shinken"
	keysPerQuery    = 1000
	// finishTimeout is how long MongoDB itself keeps a transaction whose client disappeared.
	finishTimeout = time.Minute
	finishWait    = 500 * time.Millisecond
	// See abandon.
	killInterval = time.Second
	killsNeeded  = 5
)

// Engine is a MongoDB database.
type Engine struct {
	client *mongo.Client
	db     *mongo.Database
	// locks holds, for each lock, a channel with one place. MongoDB does not make a transaction wait for another one,
	// it cancels it: within a process, it is better to take turns.
	locks sync.Map
}

var _ docstore.Engine = (*Engine)(nil)

// document is how a docstore.Doc is written.
type document struct {
	Key   []byte `bson:"_id"`
	Group []byte `bson:"g,omitempty"`
	Body  []byte `bson:"b"`
}

// Open connects to the database of a mongodb:// or mongodb+srv:// URL.
func Open(rawURL string, maxConns int) (*Engine, error) {
	name := defaultDatabase
	// The driver explains better than url.Parse what is wrong in a URL, and accepts several hosts.
	if _, rest, ok := strings.Cut(rawURL, "://"); ok {
		if _, path, ok := strings.Cut(rest, "/"); ok {
			path, _, _ = strings.Cut(path, "?")
			if decoded, err := url.PathUnescape(path); err == nil && decoded != "" {
				name = decoded
			}
		}
	}
	opts := options.Client().ApplyURI(rawURL).
		SetReadPreference(readpref.Primary()).
		SetReadConcern(readconcern.Majority()).
		// An alert is recorded before it is sent: the record must survive the loss of a server.
		SetWriteConcern(&writeconcern.WriteConcern{W: writeconcern.WCMajority, Journal: new(true)})
	if opts.ServerSelectionTimeout == nil {
		opts.SetServerSelectionTimeout(10 * time.Second)
	}
	if opts.MaxPoolSize == nil && maxConns > 0 {
		opts.SetMaxPoolSize(uint64(max(maxConns, 2)))
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("invalid MongoDB URL: %w", err)
	}
	return &Engine{client: client, db: client.Database(name)}, nil
}

// Name implements docstore.Engine.
func (e *Engine) Name() string { return "MongoDB" }

// Shared implements docstore.Engine.
func (e *Engine) Shared() bool { return true }

// MaxWrite implements docstore.Engine. MongoDB keeps a whole transaction in its cache, which has
// 256 MiB on a small server, and refuses those that do not fit.
func (e *Engine) MaxWrite() int { return 8 << 20 }

// Close implements docstore.Engine.
func (e *Engine) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = e.client.Disconnect(ctx) //nolint:errcheck // nothing left to save
}

// Ping implements docstore.Engine.
func (e *Engine) Ping(ctx context.Context) error {
	return wrap(e.client.Ping(ctx, readpref.Primary()))
}

// Prepare implements docstore.Engine.
func (e *Engine) Prepare(ctx context.Context, tables []docstore.Table) error {
	var hello struct {
		SetName string `bson:"setName"`
		Message string `bson:"msg"`
	}
	if err := e.db.RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		return wrap(err)
	}
	if hello.SetName == "" && hello.Message != "isdbgrid" {
		return errors.New("MongoDB must be a replica set, even with a single server, because Fushinban needs transactions: " +
			"start mongod with --replSet and run rs.initiate() once")
	}
	existing, err := e.db.ListCollectionNames(ctx, bson.D{})
	if err != nil {
		return wrap(err)
	}
	known := make(map[string]bool, len(existing))
	for _, name := range existing {
		known[name] = true
	}
	create := func(name string) error {
		if known[name] {
			return nil
		}
		err := e.db.CreateCollection(ctx, name)
		var command mongo.CommandError
		if errors.As(err, &command) && command.Name == "NamespaceExists" {
			return nil
		}
		return wrap(err)
	}
	if err := create(lockCollection); err != nil {
		return err
	}
	for _, t := range tables {
		if err := create(prefix + t.Name); err != nil {
			return err
		}
		if t.Grouped {
			index := mongo.IndexModel{Keys: bson.D{{Key: "g", Value: 1}, {Key: "_id", Value: 1}}}
			if _, err := e.collection(t).Indexes().CreateOne(ctx, index); err != nil {
				return wrap(err)
			}
		}
	}
	return nil
}

func (e *Engine) collection(t docstore.Table) *mongo.Collection {
	return e.db.Collection(prefix + t.Name)
}

// Count implements docstore.Engine.
func (e *Engine) Count(ctx context.Context, t docstore.Table) (int64, error) {
	n, err := e.collection(t).EstimatedDocumentCount(ctx)
	return n, wrap(err)
}

// Update implements docstore.Engine.
func (e *Engine) Update(ctx context.Context, fn func(docstore.Tx) error) error {
	return docstore.Retry(ctx, func() (again bool, err error) {
		session, err := e.client.StartSession()
		if err != nil {
			return false, wrap(err)
		}
		if err := session.StartTransaction(); err != nil {
			session.EndSession(ctx)
			return false, wrap(err)
		}
		tx := &transaction{Engine: e, session: session}
		defer tx.unlock()
		if err := fn(tx); err != nil {
			if requestLost(err) {
				e.abandon(ctx, session)
			} else {
				finish(ctx, session, session.AbortTransaction)
			}
			// The transaction was not committed, so it can always run again.
			return hasLabel(err, "TransientTransactionError"), wrap(err)
		}
		if err = session.CommitTransaction(ctx); err == nil {
			session.EndSession(ctx)
			return false, nil
		}
		// When the first request was lost, this one ends the transaction. It changes nothing otherwise.
		finish(ctx, session, session.CommitTransaction)
		// Without this second label, the servers did not agree on the outcome.
		return hasLabel(err, "TransientTransactionError") && !hasLabel(err, "UnknownTransactionCommitResult"), wrap(err)
	})
}

// finish makes sure that the database does not keep a transaction open, along with its locks, after a
// failure. It only makes the caller wait when the database answers at once: the network may be down.
func finish(ctx context.Context, session *mongo.Session, step func(context.Context) error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
		defer cancel()
		_ = step(ctx) //nolint:errcheck // beyond, the database gives up by itself
		session.EndSession(ctx)
	}()
	select {
	case <-done:
	case <-time.After(finishWait):
	}
}

// requestLost tells whether a request may still be on its way to the database.
func requestLost(err error) bool {
	return mongo.IsNetworkError(err) || mongo.IsTimeout(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// abandon ends a transaction that lost a request. When the network is back, that request can arrive
// after the one that aborts: it then opens the transaction again, and its locks hold back everyone
// until MongoDB gives up, a minute later. So the session is killed several times, and only then may
// it serve again.
func (e *Engine) abandon(ctx context.Context, session *mongo.Session) {
	id := session.ID()
	finish(ctx, session, func(ctx context.Context) error {
		var killing sync.WaitGroup
		defer killing.Wait()
		killing.Go(func() { e.killTransactions(ctx, id) })
		return session.AbortTransaction(ctx)
	})
}

// killTransactions ends what the session does, and what arrives for it in the next seconds.
func (e *Engine) killTransactions(ctx context.Context, sessionID bson.Raw) {
	for killed := 0; killed < killsNeeded; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(killInterval):
		}
		attempt, cancel := context.WithTimeout(ctx, 2*killInterval)
		if e.client.Database("admin").RunCommand(attempt, bson.D{{Key: "killSessions", Value: bson.A{sessionID}}}).Err() == nil {
			killed++
		}
		cancel()
	}
}

func hasLabel(err error, label string) bool {
	var labeled mongo.LabeledError
	return errors.As(err, &labeled) && labeled.HasErrorLabel(label)
}

// wrap marks the errors that a new attempt may solve.
func wrap(err error) error {
	if err == nil || errors.Is(err, store.ErrTransient) {
		return err
	}
	var selection interface{ Timeout() bool }
	if hasLabel(err, "TransientTransactionError") || hasLabel(err, "UnknownTransactionCommitResult") || hasLabel(err, "RetryableWriteError") ||
		mongo.IsNetworkError(err) || mongo.IsTimeout(err) || errors.As(err, &selection) && selection.Timeout() || unavailable(err) {
		return fmt.Errorf("%w: MongoDB: %w", store.ErrTransient, err)
	}
	return err
}

// unavailable tells whether a server answered that it is not, or no longer, the primary.
func unavailable(err error) bool {
	var server mongo.ServerError
	if !errors.As(err, &server) {
		return false
	}
	for _, code := range []int{91, 189, 10107, 11600, 11602, 13435, 13436} {
		if server.HasErrorCode(code) {
			return true
		}
	}
	return false
}

// Get implements docstore.Reader.
func (e *Engine) Get(ctx context.Context, t docstore.Table, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	for len(keys) > 0 {
		n := min(len(keys), keysPerQuery)
		docs, err := e.find(ctx, t, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: binary(keys[:n])}}}}, options.Find())
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			out[d.Key] = d.Body
		}
		keys = keys[n:]
	}
	return out, nil
}

func binary(keys []string) [][]byte {
	out := make([][]byte, len(keys))
	for i, k := range keys {
		out[i] = []byte(k)
	}
	return out
}

func filter(r docstore.Range) bson.D {
	var out, bounds bson.D
	if r.Group != "" {
		out = append(out, bson.E{Key: "g", Value: []byte(r.Group)})
	}
	if r.From != "" {
		operator := "$gte"
		if r.After {
			operator = "$gt"
		}
		bounds = append(bounds, bson.E{Key: operator, Value: []byte(r.From)})
	}
	if r.To != "" {
		bounds = append(bounds, bson.E{Key: "$lt", Value: []byte(r.To)})
	}
	if len(bounds) > 0 {
		out = append(out, bson.E{Key: "_id", Value: bounds})
	}
	if out == nil {
		out = bson.D{}
	}
	return out
}

func order(r docstore.Range) bson.D {
	if r.Reverse {
		return bson.D{{Key: "_id", Value: -1}}
	}
	return bson.D{{Key: "_id", Value: 1}}
}

// Scan implements docstore.Reader.
func (e *Engine) Scan(ctx context.Context, t docstore.Table, r docstore.Range) ([]docstore.Doc, error) {
	return e.find(ctx, t, filter(r), options.Find().SetSort(order(r)).SetLimit(int64(r.Limit)))
}

func (e *Engine) find(ctx context.Context, t docstore.Table, filter bson.D, opts *options.FindOptionsBuilder) ([]docstore.Doc, error) {
	cursor, err := e.collection(t).Find(ctx, filter, opts)
	if err != nil {
		return nil, wrap(err)
	}
	var found []document
	if err := cursor.All(ctx, &found); err != nil {
		return nil, wrap(err)
	}
	out := make([]docstore.Doc, len(found))
	for i, d := range found {
		out[i] = docstore.Doc{Key: string(d.Key), Group: string(d.Group), Body: d.Body}
	}
	return out, nil
}

// FirstGroup implements docstore.Reader.
func (e *Engine) FirstGroup(ctx context.Context, t docstore.Table, from string) (string, error) {
	var first document
	err := e.collection(t).FindOne(ctx, bson.D{{Key: "g", Value: bson.D{{Key: "$gte", Value: []byte(from)}}}},
		options.FindOne().SetSort(bson.D{{Key: "g", Value: 1}}).SetProjection(bson.D{{Key: "g", Value: 1}})).Decode(&first)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	return string(first.Group), wrap(err)
}

type transaction struct {
	*Engine
	session *mongo.Session
	held    []chan struct{}
}

func (t *transaction) unlock() {
	for _, place := range t.held {
		<-place
	}
}

func (t *transaction) within(ctx context.Context) context.Context {
	return mongo.NewSessionContext(ctx, t.session)
}

// Get implements docstore.Reader.
func (t *transaction) Get(ctx context.Context, table docstore.Table, keys []string) (map[string][]byte, error) {
	return t.Engine.Get(t.within(ctx), table, keys)
}

// Scan implements docstore.Reader.
func (t *transaction) Scan(ctx context.Context, table docstore.Table, r docstore.Range) ([]docstore.Doc, error) {
	return t.Engine.Scan(t.within(ctx), table, r)
}

// FirstGroup implements docstore.Reader.
func (t *transaction) FirstGroup(ctx context.Context, table docstore.Table, from string) (string, error) {
	return t.Engine.FirstGroup(t.within(ctx), table, from)
}

// Lock implements docstore.Tx. Every holder writes the same document. MongoDB cancels a transaction
// that writes a document changed since it started, so two of them never both succeed.
func (t *transaction) Lock(ctx context.Context, name string) error {
	place, _ := t.locks.LoadOrStore(name, make(chan struct{}, 1))
	select {
	case place.(chan struct{}) <- struct{}{}: //nolint:forcetypeassert // the only type stored
		t.held = append(t.held, place.(chan struct{})) //nolint:forcetypeassert // the only type stored
	case <-ctx.Done():
		return ctx.Err()
	}
	_, err := t.db.Collection(lockCollection).UpdateOne(t.within(ctx), bson.D{{Key: "_id", Value: name}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: "n", Value: int64(1)}}}}, options.UpdateOne().SetUpsert(true))
	return wrap(err)
}

// Now implements docstore.Tx.
func (t *transaction) Now(ctx context.Context) (time.Time, error) {
	var hello struct {
		LocalTime time.Time `bson:"localTime"`
	}
	err := t.db.RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello)
	return hello.LocalTime.UTC(), wrap(err)
}

// Put implements docstore.Tx. To delete then insert takes MongoDB much less time than to replace one
// by one.
func (t *transaction) Put(ctx context.Context, table docstore.Table, docs []docstore.Doc) error {
	keys := make([]string, len(docs))
	for i, d := range docs {
		keys[i] = d.Key
	}
	if _, err := t.delete(ctx, table, keys); err != nil {
		return err
	}
	for len(docs) > 0 {
		n := min(len(docs), keysPerQuery)
		batch := make([]document, n)
		for i, d := range docs[:n] {
			batch[i] = document{Key: []byte(d.Key), Body: d.Body}
			if d.Body == nil {
				batch[i].Body = []byte{}
			}
			if d.Group != "" {
				batch[i].Group = []byte(d.Group)
			}
		}
		if _, err := t.collection(table).InsertMany(t.within(ctx), batch, options.InsertMany().SetOrdered(false)); err != nil {
			return wrap(err)
		}
		docs = docs[n:]
	}
	return nil
}

// Delete implements docstore.Tx.
func (t *transaction) Delete(ctx context.Context, table docstore.Table, keys []string) error {
	_, err := t.delete(ctx, table, keys)
	return err
}

func (t *transaction) delete(ctx context.Context, table docstore.Table, keys []string) (deleted int64, err error) {
	for len(keys) > 0 {
		n := min(len(keys), keysPerQuery)
		res, err := t.collection(table).DeleteMany(t.within(ctx), bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: binary(keys[:n])}}}})
		if err != nil {
			return deleted, wrap(err)
		}
		deleted += res.DeletedCount
		keys = keys[n:]
	}
	return deleted, nil
}

// DeleteRange implements docstore.Tx.
func (t *transaction) DeleteRange(ctx context.Context, table docstore.Table, r docstore.Range) (int64, error) {
	docs, err := t.find(t.within(ctx), table, filter(r),
		options.Find().SetSort(order(r)).SetLimit(int64(r.Limit)).SetProjection(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return 0, err
	}
	keys := make([]string, len(docs))
	for i, d := range docs {
		keys[i] = d.Key
	}
	return t.delete(ctx, table, keys)
}
