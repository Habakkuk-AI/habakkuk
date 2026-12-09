package jobs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Handler runs one job. Returning nil completes it; returning an error fails
// it (retried if the error is not Permanent and attempts remain). The context
// is canceled if the lease is lost, so handlers must stop writing promptly.
type Handler func(ctx context.Context, j *Job, owner string) (result string, err error)

// Permanent wraps an error that retrying cannot fix. An error that has a
// Permanent() bool method returning true (such as a refused spending limit)
// is treated the same way, wherever it is wrapped.
type Permanent struct{ Err error }

func (p Permanent) Error() string { return p.Err.Error() }
func (p Permanent) Unwrap() error { return p.Err }

type Pool struct {
	Queue       *Queue
	Handlers    map[string]Handler
	Concurrency int
	Lease       time.Duration
	Poll        time.Duration
	// Check is how often a running job is checked against the queue between
	// heartbeats, so a job canceled or handed back from elsewhere (/stop, a
	// hold set by another process) stops within that time rather than at
	// the next heartbeat. Default 1s; never more than Lease/3.
	Check time.Duration
	Log   *slog.Logger

	wake chan struct{}
	once sync.Once
}

// Wake tells idle workers to poll now instead of waiting for the next tick.
func (p *Pool) Wake() {
	p.init()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Pool) init() {
	p.once.Do(func() {
		p.wake = make(chan struct{}, 1)
		if p.Concurrency <= 0 {
			p.Concurrency = 4
		}
		if p.Lease <= 0 {
			p.Lease = 45 * time.Second
		}
		if p.Poll <= 0 {
			p.Poll = time.Second
		}
		if p.Check <= 0 {
			p.Check = time.Second
		}
		p.Check = min(p.Check, p.Lease/3)
		if p.Log == nil {
			p.Log = slog.Default()
		}
	})
}

// Run starts the workers and blocks until ctx is canceled and all in-flight
// jobs have stopped.
func (p *Pool) Run(ctx context.Context) {
	p.init()
	if n, err := p.Queue.ReleaseDead(ctx); err != nil {
		p.Log.Warn("release dead leases failed", "err", err)
	} else if n > 0 {
		p.Log.Info("resuming jobs from a crashed process", "count", n)
	}
	kinds := make([]string, 0, len(p.Handlers))
	for k := range p.Handlers {
		kinds = append(kinds, k)
	}
	var wg sync.WaitGroup
	for i := 0; i < p.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner := OwnerID()
			for ctx.Err() == nil {
				j, err := p.Queue.Claim(ctx, owner, p.Lease, kinds...)
				if err != nil && ctx.Err() == nil {
					p.Log.Error("claim failed", "err", err)
				}
				if j == nil {
					select {
					case <-ctx.Done():
					case <-p.wake:
					case <-time.After(p.Poll):
					}
					continue
				}
				p.run(ctx, j, owner)
				p.Wake() // a finished job may unblock its serial key for another worker
			}
		}()
	}
	wg.Wait()
}

func (p *Pool) run(parent context.Context, j *Job, owner string) {
	log := p.Log.With("job", j.ID, "kind", j.Kind, "attempt", j.Attempts)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	// The lease is renewed every Lease/3 and checked every Check in
	// between: a job that is no longer this worker's (canceled, handed back
	// by a hold, taken over) has its context canceled at once.
	var lost atomic.Bool
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		t := time.NewTicker(p.Check)
		defer t.Stop()
		beat := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			bg := context.WithoutCancel(ctx)
			if time.Since(beat)+p.Check/2 >= p.Lease/3 { // half a tick early, so timer jitter never skips a beat
				beat = time.Now()
				if err := p.Queue.Heartbeat(bg, j.ID, owner, p.Lease); err != nil {
					log.Warn("heartbeat failed; stopping job", "err", err)
					lost.Store(errors.Is(err, ErrLeaseLost))
					cancel()
					return
				}
				continue
			}
			if err := p.Queue.Owns(bg, j.ID, owner); errors.Is(err, ErrLeaseLost) {
				log.Info("job stopped from elsewhere (canceled, held or taken over); stopping it here")
				lost.Store(true)
				cancel()
				return
			}
		}
	}()

	result, err := p.safeRun(ctx, j, owner)
	cancel()
	<-hbDone

	// Shutting down: hand the job back, so it resumes as soon as a worker
	// starts and this run does not count against its attempts. A job that
	// was canceled or taken over meanwhile is no longer ours to release.
	bg := context.Background()
	if parent.Err() != nil {
		switch rerr := p.Queue.Release(bg, j.ID, owner); {
		case rerr == nil:
			log.Info("shutdown mid-job; released to resume on the next start")
		case errors.Is(rerr, ErrLeaseLost):
			log.Debug("shutdown mid-job; the job was already stopped or taken over")
		default:
			log.Warn("shutdown mid-job; release failed, will resume after lease expiry", "err", rerr)
		}
		return
	}
	if lost.Load() {
		return // no longer ours to complete or fail
	}
	if err == nil {
		if err := p.Queue.Complete(bg, j.ID, owner, result); err != nil {
			log.Warn("complete failed", "err", err)
		}
		return
	}
	if errors.Is(err, ErrLeaseLost) {
		log.Warn("lease lost")
		return
	}
	retry := !IsPermanent(err)
	backoff := time.Duration(1<<min(j.Attempts, 6)) * time.Second
	log.Error("job failed", "err", err, "retry", retry)
	if ferr := p.Queue.Fail(bg, j.ID, owner, err, retry, backoff); ferr != nil {
		log.Warn("fail record failed", "err", ferr)
	}
}

// IsPermanent reports whether retrying err cannot help.
func IsPermanent(err error) bool {
	if errors.As(err, new(Permanent)) {
		return true
	}
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
}

func (p *Pool) safeRun(ctx context.Context, j *Job, owner string) (result string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = Permanent{Err: errors.New("handler panic")}
			p.Log.Error("handler panic", "job", j.ID, "panic", r)
		}
	}()
	h, ok := p.Handlers[j.Kind]
	if !ok {
		return "", Permanent{Err: errors.New("no handler for kind " + j.Kind)}
	}
	return h(ctx, j, owner)
}
