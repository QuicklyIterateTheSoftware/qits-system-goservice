package targets

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// LeaseToUpdateParams lets the external tests write a lease row back as the service does.
var LeaseToUpdateParams = leaseToUpdateParams

// LiveReads is how often the leases were read for the live stream.
func (s *Service) LiveReads() int64 { return s.live.Load().reads.Load() }

// Placing are the locks of what places work on a target: an allocation pass, and a release's admission.
func (s *Service) Placing() map[string]sync.Locker {
	return map[string]sync.Locker{"a pass": &s.allocMu, "an admission": &s.releaseAdmitMu}
}

// CountQueries counts what s asks the database outside a transaction from now on.
func (s *Service) CountQueries() *atomic.Int64 {
	c := &countingDB{Pool: s.pool}
	s.q = store.New(c)
	return &c.asked
}

// Charges answers the last charges by target and the newest by pool, read apart and in one scan.
func (s *Service) Charges(ctx context.Context) (apart, together [2]any, err error) {
	last, err := s.lastChargesInTx(ctx, s.q)
	if err != nil {
		return apart, together, err
	}
	newest, err := s.newestChargesInTx(ctx, s.q)
	if err != nil {
		return apart, together, err
	}
	last1, newest1, err := s.chargesInTx(ctx, s.q)
	return [2]any{last, newest}, [2]any{last1, newest1}, err
}

type countingDB struct {
	*pgxpool.Pool
	asked atomic.Int64
}

func (c *countingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.asked.Add(1)
	return c.Pool.Query(ctx, sql, args...)
}

func (c *countingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.asked.Add(1)
	return c.Pool.QueryRow(ctx, sql, args...)
}
