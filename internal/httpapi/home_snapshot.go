package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/publicquery"
)

// Each API replica serves one chain. Share only the writer read in progress.
// The request's version floor and response metadata belong to the caller.
type homeReads struct {
	reader publicquery.HomeSnapshotReader
	events *events.Broker
	group  singleflight.Group
}

var errHomeReadInterrupted = errors.New("initiating home request ended")

func (s *homeReads) read(ctx context.Context, minimum uint64) (publicquery.HomeSnapshotState, error) {
	if s.reader == nil || s.events == nil {
		return publicquery.HomeSnapshotState{}, errors.New("home reader unavailable")
	}
	var observed uint64
	for {
		pending := s.group.DoChan("home", func() (any, error) {
			state, err := s.reader.HomeSnapshot(ctx)
			if err != nil && ctx.Err() != nil {
				return nil, errHomeReadInterrupted
			}
			return state, err
		})
		select {
		case <-ctx.Done():
			return publicquery.HomeSnapshotState{}, ctx.Err()
		case result := <-pending:
			if ctx.Err() != nil {
				return publicquery.HomeSnapshotState{}, ctx.Err()
			}
			// Retry for a disconnected caller, but propagate writer timeouts.
			if result.Err == errHomeReadInterrupted {
				continue
			}
			if result.Err != nil {
				return publicquery.HomeSnapshotState{}, result.Err
			}
			state := result.Val.(publicquery.HomeSnapshotState)
			if state.EventID >= minimum {
				return state, nil
			}
		}
		// A newer hint may already have arrived during the shared read.
		// Future floors wait on the relay without polling the database.
		var err error
		observed, err = s.events.WaitAfter(ctx, max(observed, minimum-1))
		if err != nil {
			return publicquery.HomeSnapshotState{}, err
		}
	}
}

const (
	homeSnapshotItemLimit = 6
	maxHomeSnapshotBytes  = 2 << 20
)

func (h *Handler) eventNumber(value string) (uint64, bool) {
	if value == "0" {
		return 0, true
	}
	raw, ok := strings.CutPrefix(value, h.cursorPrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(raw, 10, 63)
	return n, err == nil && strconv.FormatUint(n, 10) == raw
}

func (h *Handler) homeSnapshot(w http.ResponseWriter, r *http.Request) {
	var minimum uint64
	if values, present := r.URL.Query()["min_event_id"]; present {
		var ok bool
		if len(values) == 1 {
			minimum, ok = h.eventNumber(values[0])
		}
		if !ok {
			writeError(w, r, http.StatusBadRequest, "invalid_event_id", "minimum event ID is invalid or belongs to another dataset", nil)
			return
		}
	}
	waitContext, cancelWait := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancelWait()

	state, err := h.homeSnapshots.read(waitContext, minimum)
	if r.Context().Err() != nil {
		return
	}
	if err != nil || len(state.Blocks) > homeSnapshotItemLimit || len(state.Transactions) > homeSnapshotItemLimit {
		w.Header().Set("Retry-After", "1")
		writeError(w, r, http.StatusServiceUnavailable, "home_snapshot_unavailable", "home snapshot is temporarily unavailable", nil)
		return
	}
	status := statusModel(h.cfg.Chain.ID, state.Status)
	if observed := status.Consensus; observed != nil && !observed.Stale && observed.StaleAt != nil && h.now().After(*observed.StaleAt) {
		refreshed := *observed
		refreshed.Stale = true
		status.Consensus = &refreshed
	}
	meta := h.meta(r)
	start, end := quantity(state.Status.CoverageStart), quantity(state.Status.CoverageEnd)
	meta.CoverageStart, meta.CoverageEnd = &start, &end
	encoded, err := json.Marshal(gen.HomeSnapshotResponse{
		EventId: h.cursorPrefix + strconv.FormatUint(state.EventID, 10), Meta: meta,
		Data: gen.HomeSnapshot{Status: status, Blocks: nonNilBlocks(state.Blocks), Transactions: nonNilTransactions(state.Transactions)},
	})
	if err != nil || len(encoded) > maxHomeSnapshotBytes {
		writeError(w, r, http.StatusInternalServerError, "home_snapshot_encoding_failed", "home snapshot encoding failed", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

func nonNilBlocks(items []gen.Block) []gen.Block {
	if items == nil {
		return []gen.Block{}
	}
	return items
}

func nonNilTransactions(items []gen.Transaction) []gen.Transaction {
	if items == nil {
		return []gen.Transaction{}
	}
	return items
}

func statusModel(chainID uint64, snapshot StatusSnapshot) gen.Status {
	data := gen.Status{
		NativeBalance: snapshot.NativeBalance,
		Consensus:     snapshot.Consensus,
		ChainId:       quantity(chainID),
		CoreReady:     snapshot.CoreReady, ObservedAt: snapshot.ObservedAt,
		LatestBlock:      quantity(snapshot.LatestBlock),
		IndexedBlock:     quantity(snapshot.IndexedBlock),
		BackfillComplete: snapshot.BackfillComplete,
		Lag:              quantity(saturatingSub(snapshot.LatestBlock, snapshot.IndexedBlock)),
		Completeness:     snapshot.Completeness,
	}
	if snapshot.HighestCoveredKnown {
		value := quantity(snapshot.HighestCoveredBlock)
		data.HighestCoveredBlock = &value
		start := quantity(snapshot.CoverageStart)
		data.CoverageStart = &start
	}
	if snapshot.SafeBlock != nil {
		value := quantity(*snapshot.SafeBlock)
		data.SafeBlock = &value
	}
	if snapshot.FinalizedBlock != nil {
		value := quantity(*snapshot.FinalizedBlock)
		data.FinalizedBlock = &value
	}
	return data
}
