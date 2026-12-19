// Package quota shares a logical allocation limit across the interpreter and its broker.
package quota

import (
	"context"
	"sync/atomic"
)

type key struct{}
type Memory struct{ remaining atomic.Int64 }

func New(bytes int) *Memory {
	q := new(Memory)
	q.remaining.Store(int64(bytes))
	return q
}

func (q *Memory) Bind(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, q) }
func For(ctx context.Context, limit int) *Memory {
	if q, ok := ctx.Value(key{}).(*Memory); ok && q.Left() <= limit {
		return q
	}
	return New(limit)
}
func (q *Memory) Left() int         { return int(q.remaining.Load()) }
func (q *Memory) Charge(n int) bool { return n >= 0 && q.remaining.Add(-int64(n)) >= 0 }
