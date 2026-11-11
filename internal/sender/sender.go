// Package sender drains the span spool to an Exporter with retry and backoff.
package sender

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/lupguo/agent_monitor/internal/store"
)

// Exporter ships spans to a backend.
type Exporter interface {
	Export(ctx context.Context, spans []*tracepb.Span) error
}

// Sender moves spooled spans to the Exporter.
type Sender struct {
	Store               *store.Store
	Exporter            Exporter
	BatchSize, MaxSpool int
	Interval            time.Duration
	Log                 *slog.Logger

	// Backoff bounds for retryable errors; default 1s and 60s.
	MinBackoff, MaxBackoff time.Duration

	kick     chan struct{}
	kickOnce sync.Once
}

func (s *Sender) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s *Sender) kickCh() chan struct{} {
	s.kickOnce.Do(func() { s.kick = make(chan struct{}, 1) })
	return s.kick
}

// Kick asks Run to drain soon. It never blocks.
func (s *Sender) Kick() {
	select {
	case s.kickCh() <- struct{}{}:
	default:
	}
}

type permanent interface{ Permanent() bool }

// authFailure marks retryable errors caused by bad credentials.
type authFailure interface{ AuthFailure() bool }

// DrainOnce sends one batch. Retryable errors leave items spooled; permanent
// errors drop the batch (logged) and return nil.
func (s *Sender) DrainOnce(ctx context.Context) (int, error) {
	n := s.BatchSize
	if n <= 0 {
		n = 100
	}
	items, err := s.Store.Next(n)
	if err != nil || len(items) == 0 {
		return 0, err
	}
	var spans []*tracepb.Span
	var ids, bad []string
	for _, it := range items {
		sp := &tracepb.Span{}
		if err := proto.Unmarshal(it.Payload, sp); err != nil {
			s.log().Warn("dropping undecodable span payload", "span_id", it.SpanID, "err", err)
			bad = append(bad, it.SpanID)
			continue
		}
		spans = append(spans, sp)
		ids = append(ids, it.SpanID)
	}
	if len(bad) > 0 {
		if err := s.Store.Drop(bad); err != nil {
			return 0, err
		}
	}
	if len(spans) == 0 {
		return 0, nil
	}
	if err := s.Exporter.Export(ctx, spans); err != nil {
		var p permanent
		if errors.As(err, &p) && p.Permanent() {
			s.log().Error("permanent export error, dropping batch", "spans", len(ids), "err", err)
			return 0, s.Store.Drop(ids)
		}
		return 0, err
	}
	if err := s.Store.Ack(ids); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// DrainAll drains until the spool is empty, an error occurs, or ctx is done.
func (s *Sender) DrainAll(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := s.Store.Stats()
		if err != nil {
			return err
		}
		if st.Queued == 0 {
			return nil
		}
		if _, err := s.DrainOnce(ctx); err != nil {
			return err
		}
	}
}

// Run drains on a ticker and on Kick until ctx is cancelled.
func (s *Sender) Run(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	minB, maxB := s.MinBackoff, s.MaxBackoff
	if minB <= 0 {
		minB = time.Second
	}
	if maxB <= 0 {
		maxB = 60 * time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	kick := s.kickCh()
	var backoff time.Duration
	for {
		if s.MaxSpool > 0 {
			if d, err := s.Store.Trim(s.MaxSpool); err != nil {
				s.log().Error("spool trim failed", "err", err)
			} else if d > 0 {
				s.log().Warn("spool over limit, dropped oldest", "dropped", d)
			}
		}
		wait := interval
		for {
			sent, err := s.DrainOnce(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if backoff == 0 {
					backoff = minB
				} else if backoff *= 2; backoff > maxB {
					backoff = maxB
				}
				var a authFailure
				if errors.As(err, &a) && a.AuthFailure() {
					s.log().Error("langfuse rejected the keys; spool kept, check langfuse.public_key/secret_key", "err", err, "backoff", backoff)
				} else {
					s.log().Warn("export failed, backing off", "err", err, "backoff", backoff)
				}
				wait = backoff
				break
			}
			backoff = 0
			if sent == 0 {
				break
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-tick.C:
			// During backoff, ticks and kicks must not shortcut the wait.
			if backoff > 0 {
				select {
				case <-timer.C:
				case <-ctx.Done():
					return
				}
			}
		case <-kick:
			if backoff > 0 {
				select {
				case <-timer.C:
				case <-ctx.Done():
					return
				}
			}
		case <-timer.C:
		}
		timer.Stop()
	}
}
