package queue

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Stats counts all unfinished jobs in Depth. Active and Expired are subsets.
type Stats struct {
	Depth         int        `json:"depth"`
	Active        int        `json:"active"`
	OldestSeconds int        `json:"oldest_seconds"`
	Expired       int        `json:"expired"`
	Workers       int        `json:"workers"`
	LastSeen      *time.Time `json:"last_seen"`
}

func Status(ctx context.Context, pool *pgxpool.Pool) (Stats, error) {
	var s Stats
	err := pool.QueryRow(ctx, `WITH work AS (
          SELECT count(*) AS depth,
            count(*) FILTER(WHERE worker_id IS NOT NULL AND lease_until>now()) AS active,
            greatest(0,floor(extract(epoch FROM now()-min(created_at))))::bigint AS oldest,
            count(*) FILTER(WHERE worker_id IS NOT NULL AND lease_until<=now()) AS expired
          FROM jobs
        ), live AS (
          SELECT count(*) FILTER(WHERE last_seen>now()-interval '15 seconds') AS workers,
            max(last_seen) AS seen FROM heartbeats WHERE service LIKE 'worker:%'
        )
        SELECT depth,active,oldest,expired,workers,seen FROM work CROSS JOIN live`).
		Scan(&s.Depth, &s.Active, &s.OldestSeconds, &s.Expired, &s.Workers, &s.LastSeen)
	return s, err
}

type executeFunc func(context.Context, Claim) ([]Step, string, error)

// Initial snapshots only support a single terminal End. The worker never
// interprets submitted files or executes user code.
func executeEnd(_ context.Context, c Claim) ([]Step, string, error) {
	var doc struct {
		Entry string                    `json:"entry_id"`
		Nodes map[string]map[string]any `json:"nodes"`
	}
	if c.Version != "initial-v1" || json.Unmarshal(c.Snapshot, &doc) != nil ||
		doc.Entry == "" || len(doc.Nodes) != 1 || len(doc.Nodes[doc.Entry]) != 1 ||
		doc.Nodes[doc.Entry]["kind"] != "End" {
		return nil, "invalid_snapshot", nil
	}
	return []Step{{NodeID: doc.Entry, Kind: "End"}}, "", nil
}

// process renews in a separate goroutine. It joins that goroutine before
// finalizing, so a failed renewal always fences the result.
func process(ctx context.Context, pool *pgxpool.Pool, c Claim, execute executeFunc, interval time.Duration) error {
	jobCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				renewCtx, end := context.WithTimeout(jobCtx, 5*time.Second)
				err := Renew(renewCtx, pool, c)
				end()
				if err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	trace, code, err := execute(jobCtx, c)
	close(stop)
	<-done
	if cause := context.Cause(jobCtx); cause != nil {
		return cause
	}
	finishCtx, end := context.WithTimeout(ctx, 5*time.Second)
	defer end()
	if err != nil {
		return Retry(finishCtx, pool, c, time.Second*time.Duration(c.Attempt))
	}
	return Finish(finishCtx, pool, c, trace, code)
}

func pulse(ctx context.Context, pool *pgxpool.Pool, id string, width int) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		beat, end := context.WithTimeout(ctx, 3*time.Second)
		_, err := pool.Exec(beat, `INSERT INTO heartbeats(service,detail) VALUES($1,jsonb_build_object('width',$2::int))
            ON CONFLICT(service) DO UPDATE SET last_seen=clock_timestamp(),detail=excluded.detail`, "worker:"+id, width)
		if err == nil {
			_, err = pool.Exec(beat, `DELETE FROM heartbeats
                WHERE service LIKE 'worker:%' AND last_seen<now()-interval '1 day'`)
		}
		end()
		if err != nil && ctx.Err() == nil {
			log.Print("worker heartbeat failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func slot(accept, active context.Context, pool *pgxpool.Pool, id string, execute executeFunc) {
	for accept.Err() == nil {
		fetch, cancel := context.WithTimeout(accept, 5*time.Second)
		c, err := Acquire(fetch, pool, id)
		cancel()
		if err == nil && c != nil {
			err = process(active, pool, *c, execute, 10*time.Second)
			if err == nil {
				continue
			}
		}
		delay := 250 * time.Millisecond
		if err != nil && accept.Err() == nil {
			log.Print("worker job unavailable or lease lost")
			delay = time.Second
		}
		select {
		case <-accept.Done():
			return
		case <-time.After(delay):
		}
	}
}

func Run(ctx context.Context, pool *pgxpool.Pool, width int, grace time.Duration) error {
	return run(ctx, pool, width, grace, executeEnd)
}

func run(ctx context.Context, pool *pgxpool.Pool, width int, grace time.Duration, execute executeFunc) error {
	if width < 1 || width > int(pool.Config().MaxConns)-2 || grace < 0 {
		return errors.New("invalid worker settings: reserve two database connections above concurrency")
	}
	id := uuid.NewString()
	active, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { pulse(ctx, pool, id, width) })
	wg.Go(func() { graphLoop(ctx, pool, true) })
	for range width {
		wg.Go(func() { slot(ctx, active, pool, id, execute) })
		wg.Go(func() { graphLoop(ctx, pool, false) })
	}
	<-ctx.Done()
	timer := time.AfterFunc(grace, cancel)
	defer timer.Stop()
	wg.Wait()
	// Best effort only. Abrupt exits are handled by the heartbeat age limit.
	cleanup, end := context.WithTimeout(context.Background(), time.Second)
	defer end()
	_, _ = pool.Exec(cleanup, "DELETE FROM heartbeats WHERE service=$1", "worker:"+id)
	return nil
}
