// SPDX-License-Identifier: AGPL-3.0-or-later

// Package enginetest checks that a database does what docstore expects of it.
package enginetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/storetest"
)

// Run runs every check. database makes an empty database, and returns a function that opens it, as
// many times as it is called.
func Run(t *testing.T, database func(*testing.T) func() docstore.Engine) {
	t.Helper()
	t.Run("Engine", func(t *testing.T) {
		t.Parallel()
		testEngine(t, database(t))
	})
	t.Run("Contract", func(t *testing.T) {
		t.Parallel()

		storetest.RunContractSuite(t, func(t *testing.T) storetest.FullStore {
			t.Helper()
			return Open(t, database(t)())
		})
	})
	t.Run("OutputMutualization", func(t *testing.T) {
		t.Parallel()

		storetest.TestOutputMutualizationContract(t, func() (store.Store, func()) {
			return Open(t, database(t)()), func() {}
		})
	})
	t.Run("SeveralProcesses", func(t *testing.T) {
		t.Parallel()
		testSeveralProcesses(t, database(t))
	})
}

// Pool lends databases to tests, and takes them back empty: to create one may be slow.
type Pool struct {
	// Create makes a database of that name, and Empty deletes all its documents.
	Create, Empty func(name string) error
	Drop          func(name string)

	mu      sync.Mutex
	free    []string
	created int
}

// Borrow returns the name of an empty database, for the time of a test. The databases are dropped
// at the end of owner.
func (p *Pool) Borrow(t, owner *testing.T) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	var name string
	if n := len(p.free); n > 0 {
		name, p.free = p.free[n-1], p.free[:n-1]
	} else {
		p.created++
		name = fmt.Sprintf("shinken_test_%d_%d", time.Now().UnixNano(), p.created)
		if err := p.Create(name); err != nil {
			t.Fatal(err)
		}
		owner.Cleanup(func() { p.Drop(name) })
	}
	t.Cleanup(func() {
		if err := p.Empty(name); err != nil {
			t.Error(err)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.free = append(p.free, name)
	})
	return name
}

// Open makes a store of an engine, for the time of a test.
func Open(t *testing.T, eng docstore.Engine) *docstore.Store {
	t.Helper()
	st, err := docstore.Open(context.Background(), eng, docstore.Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

var (
	plain   = docstore.Table{Name: "test_plain"}
	grouped = docstore.Table{Name: "test_grouped", Grouped: true, Small: true}
)

func keysOf(docs []docstore.Doc) string {
	out := ""
	for _, d := range docs {
		out += d.Key[len(d.Key)-1:]
	}
	return out
}

func testEngine(t *testing.T, open func() docstore.Engine) {
	ctx := t.Context()
	eng := open()
	defer eng.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // creating what exists changes nothing
		must(eng.Prepare(ctx, append(docstore.Tables(), plain, grouped)))
	}
	// Keys and groups are bytes, that no database may read as text.
	key := func(c string) string { return "\x00\xff'\\\"%_\x80" + c }
	var docs []docstore.Doc
	for i, c := range []string{"a", "b", "c", "A", "\xe9"} {
		docs = append(docs, docstore.Doc{Key: key(c), Group: []string{"\x01g", "\x02g"}[i%2], Body: []byte("body \x00" + c)})
	}
	docs = append(docs, docstore.Doc{Key: key("z")}) // without group, nor body
	must(eng.Update(ctx, func(tx docstore.Tx) error { return tx.Put(ctx, grouped, docs) }))

	got, err := eng.Get(ctx, grouped, []string{key("a"), key("z"), key("nothing")})
	must(err)
	if len(got) != 2 || string(got[key("a")]) != "body \x00a" || got[key("z")] == nil && len(got[key("z")]) != 0 {
		t.Fatalf("Get returned %q", got)
	}
	for _, tc := range []struct {
		r    docstore.Range
		want string
	}{
		{docstore.Range{Limit: 10}, "Aabcz\xe9"},
		{docstore.Range{Limit: 2, Reverse: true}, "\xe9z"},
		{docstore.Range{Limit: 10, From: key("a"), To: key("c")}, "ab"},
		{docstore.Range{Limit: 10, From: key("a"), After: true}, "bcz\xe9"},
		{docstore.Range{Limit: 10, Group: "\x01g"}, "ac\xe9"},
		{docstore.Range{Limit: 1, Group: "\x01g", From: key("a"), After: true}, "c"},
		{docstore.Range{Limit: 10, Group: "\x01g", To: key("c"), Reverse: true}, "a"},
		{docstore.Range{Limit: 10, Group: "\x03g"}, ""},
	} {
		found, err := eng.Scan(ctx, grouped, tc.r)
		must(err)
		if keysOf(found) != tc.want {
			t.Errorf("Scan(%+v) returned %q, want %q", tc.r, keysOf(found), tc.want)
		}
		for _, d := range found {
			if tc.r.Group != "" && d.Group != tc.r.Group {
				t.Errorf("Scan(%+v) returned the group %q", tc.r, d.Group)
			}
		}
	}
	for from, want := range map[string]string{"": "\x01g", "\x01g": "\x01g", "\x01h": "\x02g", "\x03g": ""} {
		if group, err := eng.FirstGroup(ctx, grouped, from); err != nil || group != want {
			t.Errorf("FirstGroup(%q) returned %q, %v, want %q", from, group, err, want)
		}
	}

	// A transaction reads its own writes, and leaves nothing when it fails.
	failure := errors.New("failure")
	err = eng.Update(ctx, func(tx docstore.Tx) error {
		must(tx.Put(ctx, grouped, []docstore.Doc{{Key: key("a"), Group: "\x05g", Body: []byte("changed")}}))
		must(tx.Delete(ctx, grouped, []string{key("b"), key("nothing")}))
		if in, err := tx.Get(ctx, grouped, []string{key("a"), key("b")}); err != nil || len(in) != 1 || string(in[key("a")]) != "changed" {
			t.Errorf("Get in the transaction returned %q, %v", in, err)
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("Update returned %v", err)
	}
	if found, err := eng.Scan(ctx, grouped, docstore.Range{Limit: 10, Group: "\x05g"}); err != nil || len(found) != 0 {
		t.Fatalf("a failed transaction left %q, %v", found, err)
	}
	if n, err := eng.Count(ctx, grouped); err != nil || n != 6 {
		t.Fatalf("Count returned %d, %v", n, err)
	}
	must(eng.Update(ctx, func(tx docstore.Tx) error {
		if n, err := tx.DeleteRange(ctx, grouped, docstore.Range{Limit: 2, Group: "\x01g"}); err != nil || n != 2 {
			t.Errorf("DeleteRange returned %d, %v", n, err)
		}
		return nil
	}))
	left, err := eng.Scan(ctx, grouped, docstore.Range{Limit: 10})
	must(err)
	if keysOf(left) != "Abz\xe9" {
		t.Fatalf("after DeleteRange: %q", keysOf(left))
	}

	testLargeWrites(t, eng)
	testClock(t, eng)
	testLock(t, open)
}

func testLargeWrites(t *testing.T, eng docstore.Engine) {
	ctx := t.Context()
	docs := make([]docstore.Doc, 2500)
	keys := make([]string, len(docs))
	for i := range docs {
		keys[i] = fmt.Sprintf("key-%05d", i)
		docs[i] = docstore.Doc{Key: keys[i], Body: make([]byte, 4096)}
	}
	docs[7].Body = make([]byte, 6<<20)
	for range 2 { // the second time replaces them
		if err := eng.Update(ctx, func(tx docstore.Tx) error { return tx.Put(ctx, plain, docs) }); err != nil {
			t.Fatal(err)
		}
	}
	got, err := eng.Get(ctx, plain, keys)
	if err != nil || len(got) != len(docs) || len(got[keys[7]]) != 6<<20 {
		t.Fatalf("Get returned %d documents, %v", len(got), err)
	}
}

func testClock(t *testing.T, eng docstore.Engine) {
	ctx := t.Context()
	var first, second time.Time
	err := eng.Update(ctx, func(tx docstore.Tx) (err error) {
		if first, err = tx.Now(ctx); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
		second, err = tx.Now(ctx)
		return err
	})
	if err != nil || second.Sub(first) < 15*time.Millisecond || time.Since(second).Abs() > time.Minute {
		t.Fatalf("Now returned %v then %v, %v", first, second, err)
	}
}

// testLock counts in two processes at once. Without the lock, some of the counts would be lost.
func testLock(t *testing.T, open func() docstore.Engine) {
	ctx := t.Context()
	const processes, workers, rounds = 2, 4, 15
	var wg sync.WaitGroup
	for range processes {
		eng := open()
		defer eng.Close()
		for range workers {
			wg.Go(func() {
				for range rounds {
					err := eng.Update(ctx, func(tx docstore.Tx) error {
						if err := tx.Lock(ctx, "counter"); err != nil {
							return err
						}
						held, err := tx.Get(ctx, plain, []string{"counter"})
						if err != nil {
							return err
						}
						count := append([]byte{}, held["counter"]...)
						return tx.Put(ctx, plain, []docstore.Doc{{Key: "counter", Body: append(count, 'x')}})
					})
					if err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
	}
	wg.Wait()
	eng := open()
	defer eng.Close()
	got, err := eng.Get(ctx, plain, []string{"counter"})
	if err != nil || len(got["counter"]) != processes*workers*rounds {
		t.Fatalf("counted %d, %v, want %d", len(got["counter"]), err, processes*workers*rounds)
	}
}
