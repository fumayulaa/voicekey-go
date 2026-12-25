package platform

import "sync"

// ClipboardLease coordinates overlapping PasteText -> 500ms-delayed-restore transactions
// atomically inside the OS clipboard lock so:
//   1. Back-to-back pastes within 500ms keep the user's true original clipboard (never P1);
//   2. Any user Ctrl+C / Cmd+C occurring right BEFORE the OS clipboard lock is acquired is
//      detected inside the lock (curToken != lastToken) and freshly snapshotted (never lost);
//   3. Post-write ownership tokens are captured BEFORE releasing the OS clipboard lock so
//      an external copy right after unlock is never misclaimed as ours.
type ClipboardLease[S any] struct {
	mu        sync.Mutex
	active    bool
	gen       uint64
	lastToken uint64
	origSnap  S
}

// ExecutePasteLocked runs a clipboard transaction where the decision to reuse origSnap vs
// take a fresh snapshot happens INSIDE the OS clipboard lock via shouldSnapshot(curToken).
func (l *ClipboardLease[S]) ExecutePasteLocked(
	withOSLock func(shouldSnapshot func(curTokenInsideLock uint64) bool) (snap S, ownedPostWriteToken uint64, err error),
) (leaseGen uint64, ownedPostWriteToken uint64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	var tookSnapshot bool
	snap, newTok, err := withOSLock(func(curTok uint64) bool {
		reuseOrig := l.active && l.lastToken != 0 && curTok != 0 && curTok == l.lastToken
		tookSnapshot = !reuseOrig
		return tookSnapshot
	})
	if err != nil {
		return 0, 0, err
	}
	if tookSnapshot {
		l.origSnap = snap
	}
	l.active = newTok != 0
	l.gen++
	l.lastToken = newTok
	return l.gen, newTok, nil
}

// CompleteRestore runs when a paste's restore timer fires. If a newer paste superseded
// leaseGen, CompleteRestore is a no-op so only the final timer restores origSnap.
// Otherwise it calls restoreIfTokenMatchesInsideOSLock(expectedToken, origSnap) under l.mu.
func (l *ClipboardLease[S]) CompleteRestore(
	leaseGen uint64,
	expectedToken uint64,
	restoreIfTokenMatchesInsideOSLock func(expectedToken uint64, orig S) error,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.active || l.gen != leaseGen || expectedToken == 0 {
		return nil
	}
	orig := l.origSnap
	var zero S
	l.origSnap = zero
	l.active = false
	l.lastToken = 0
	return restoreIfTokenMatchesInsideOSLock(expectedToken, orig)
}
