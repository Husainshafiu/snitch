package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync/atomic"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/history"
	"github.com/Husainshafiu/vm-watcher/internal/metrics"
)

// recorder keeps the newest sample in memory, so a full or damaged disk does
// not hide it from the server.
type recorder struct {
	path   string
	store  *history.Store // Nil while the history database cannot be opened.
	latest atomic.Pointer[history.Record]
	// The last reported history problem, so a lasting one is logged once.
	problem string
}

func (r *recorder) Latest(context.Context) (history.Record, error) {
	if latest := r.latest.Load(); latest != nil {
		return *latest, nil
	}
	return history.Record{}, errors.New("no sample has been taken yet")
}

// record always updates the newest sample. The error says why it was not also
// saved to the history database.
func (r *recorder) record(ctx context.Context, at time.Time, sample metrics.Snapshot) error {
	raw, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	var last int64
	if latest := r.latest.Load(); latest != nil {
		last = latest.Seq
	}
	seq, saveErr := r.save(ctx, last, at, raw)
	if saveErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		seq = last + 1
		sample.Warnings = append(slices.Clone(sample.Warnings), history.UnsavedWarning)
		if raw, err = json.Marshal(sample); err != nil {
			return err
		}
	}
	r.latest.Store(&history.Record{Seq: seq, At: at, Data: raw})
	return saveErr
}

func (r *recorder) save(ctx context.Context, last int64, at time.Time, raw []byte) (int64, error) {
	if r.store == nil {
		store, err := history.Open(r.path)
		if err != nil {
			return 0, err
		}
		r.store = store
	}
	seq, err := r.store.AppendAfter(ctx, last, at, raw)
	if history.Damaged(err) {
		// Opening it again next time sets the damaged file aside.
		err = errors.Join(err, r.Close(), history.SetAside(r.path))
	}
	return seq, err
}

func (r *recorder) logProblem(err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text == r.problem {
		return
	}
	r.problem = text
	if err != nil {
		log.Printf("history not saved: %v", err)
	} else {
		log.Print("history is being saved again")
	}
}

func (r *recorder) Close() error {
	if r.store == nil {
		return nil
	}
	store := r.store
	r.store = nil
	return store.Close()
}
