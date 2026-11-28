package main

import (
	"fmt"
	"os"
	"time"
)

// deleteUnusedScrams snapshots the queue's accumulator, removes each
// path, drops only successfully removed paths from the accumulator,
// and returns the paths that could not be removed. Errors per file are
// not surfaced; the caller decides how to message a partial failure.
func deleteUnusedScrams(q *queueModel) []string {
	snap := q.snapshotUnusedScrams()
	deleted := make(map[string]bool, len(snap))
	var failed []string
	for _, u := range snap {
		if err := os.Remove(u.Path); err != nil {
			failed = append(failed, u.Path)
		} else {
			deleted[u.Path] = true
		}
	}
	q.mu.Lock()
	kept := q.unusedScrams[:0]
	for _, u := range q.unusedScrams {
		if !deleted[u.Path] {
			kept = append(kept, u)
		}
	}
	q.unusedScrams = kept
	q.mu.Unlock()
	return failed
}

func handleDeleteUnusedScrams(q *queueModel, now time.Time) *toastState {
	snap := q.snapshotUnusedScrams()
	if len(snap) == 0 {
		return nil
	}
	failed := deleteUnusedScrams(q)
	deleted := len(snap) - len(failed)
	if len(failed) > 0 {
		msg := fmt.Sprintf("could not delete %d .scram file(s) — check permissions or remove manually", len(failed))
		if deleted > 0 {
			msg = fmt.Sprintf("Deleted %d; could not delete %d", deleted, len(failed))
		}
		return &toastState{
			Status:    "fail",
			FailMsg:   msg,
			ExpiresAt: now.Add(8 * time.Second),
		}
	}
	var total int64
	for _, u := range snap {
		total += u.Size
	}
	noun := "audio .scram"
	if deleted != 1 {
		noun = "audio .scrams"
	}
	return &toastState{
		Message:   fmt.Sprintf("Deleted %d %s (%s)", deleted, noun, humanBytes(total)),
		ExpiresAt: now.Add(8 * time.Second),
	}
}
