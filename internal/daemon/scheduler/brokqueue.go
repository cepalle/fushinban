// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"sort"

	"github.com/cepalle/shinken-go/internal/domain"
)

const brokBlock = 1024

// brokQueue holds events in the order of their numbers. They are stored in blocks: it can grow to
// millions of events without copying them, and gives the memory back as they leave.
type brokQueue struct {
	blocks [][]domain.Brok // of brokBlock events each
	head   int             // position of the oldest event in the first block
	n      int
}

func (q *brokQueue) at(i int) *domain.Brok {
	i += q.head
	return &q.blocks[i/brokBlock][i%brokBlock]
}

func (q *brokQueue) push(b domain.Brok) {
	if q.head+q.n == len(q.blocks)*brokBlock {
		q.blocks = append(q.blocks, make([]domain.Brok, brokBlock))
	}
	q.n++
	*q.at(q.n - 1) = b
}

// pop removes the oldest event. The queue must not be empty.
func (q *brokQueue) pop() domain.Brok {
	oldest := q.at(0)
	b := *oldest
	*oldest = domain.Brok{} // let go of its payload
	q.n--
	if q.head++; q.head == brokBlock {
		q.blocks[0] = nil
		q.blocks, q.head = q.blocks[1:], 0
	}
	return b
}

// after returns the position of the first event numbered above seq.
func (q *brokQueue) after(seq uint64) int {
	return sort.Search(q.n, func(i int) bool { return q.at(i).Seq > seq })
}
