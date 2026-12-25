package platform

import "sync"

// ClipboardLease coordinates overlapping PasteText -> 500ms-delayed-restore transactions
// so back-to-back pastes within the restore window preserve the user's true original
// clipboard (never restoring an intermediate temporary paste P1) and never clobber
// a user's interleaved Ctrl+C / Cmd+C copy.
type ClipboardLease[S any] struct {
	mu        sync.Mutex
	active    bool
	gen       uint64
	lastToken uint64
	origSnap  S
}

// ExecutePaste runs a clipboard write under the lease mutex.
//   - readToken returns the OS clipboard sequence/changeCount before writing.
//   - snapshotAndWrite receives needSnapshot=true only when no lease is active OR when
//     readToken() differs from lastToken (meaning the user copied new content since our
//     previous paste). It must return the captured snapshot (when needSnapshot is true),
//     the post-write clipboard sequence/changeCount token, and any error.
func (l *ClipboardLease[S]) ExecutePaste(
	readToken func() uint64,
	snapshotAndWrite func(needSnapshot bool) (snap S, postWriteToken uint64, err error),
) (leaseGen uint64, postWriteToken uint64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	curTok := readToken()
	reuseOrig := l.active && curTok == l.lastToken
	snap, newTok, err := snapshotAndWrite(!reuseOrig)
	if err != nil {
		return 0, 0, err
	}
	if !reuseOrig {
		l.origSnap = snap
	}
	l.active = true
	l.gen++
	l.lastToken = newTok
	return l.gen, newTok, nil
}

// CompleteRestore runs when a paste's restore timer fires. If a newer paste superseded
// leaseGen, CompleteRestore is a no-op so only the final timer restores origSnap.
// Otherwise it invokes restoreIfUnchanged(expectedToken, origSnap) under the lease mutex
// (which must re-verify the OS clipboard sequence/changeCount inside the OS clipboard lock)
// and clears the active lease.
func (l *ClipboardLease[S]) CompleteRestore(
	leaseGen uint64,
	expectedToken uint64,
	restoreIfUnchanged func(expectedToken uint64, orig S) error,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.active || l.gen != leaseGen {
		return nil
	}
	orig := l.origSnap
	var zero S
	l.origSnap = zero
	l.active = false
	l.lastToken = 0
	return restoreIfUnchanged(expectedToken, orig)
}
