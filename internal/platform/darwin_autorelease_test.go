//go:build darwin

package platform

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebitengine/purego"
)

func loadPthreadSelf(t *testing.T) func() uintptr {
	t.Helper()
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatalf("dlopen libSystem: %v", err)
	}
	var fn func() uintptr
	purego.RegisterLibFunc(&fn, lib, "pthread_self")
	return fn
}

// TestDarwinAutoreleasePoolRealSubprocessStress isolates a real libobjc
// autorelease pool + NSWorkspace stress loop inside a subprocess so a SIGSEGV
// fails the test cleanly with exit code 2 instead of aborting the parent runner.
func TestDarwinAutoreleasePoolRealSubprocessStress(t *testing.T) {
	if os.Getenv("VOICEKEY_TEST_REAL_POOL") == "1" {
		runtime.GOMAXPROCS(4)
		if err := macSym.load(); err != nil {
			t.Fatalf("macSym.load: %v", err)
		}
		origGetClass := macSym.objcGetClass
		origAXTrusted := macSym.axIsProcessTrusted
		defer func() {
			macSym.objcGetClass = origGetClass
			macSym.axIsProcessTrusted = origAXTrusted
		}()
		macSym.axIsProcessTrusted = func() bool { return false }
		macSym.objcGetClass = func(name string) uintptr {
			for i := 0; i < 12; i++ {
				runtime.Gosched()
			}
			return origGetClass(name)
		}

		bk := &darwinBackend{}
		for i := 0; i < 1000; i++ {
			_ = bk.FrontApplication()
		}
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe,
		"-test.run", "^TestDarwinAutoreleasePoolRealSubprocessStress$",
		"-test.cpu=4",
		"-test.count=1",
	)
	cmd.Env = append(os.Environ(), "VOICEKEY_TEST_REAL_POOL=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real autorelease pool stress subprocess failed: %v\noutput:\n%s", err, string(out))
	}
}

// TestDarwinAutoreleasePoolSameOSThreadAllPaths replaces Push/Pop with
// pthread_self() checks and forces scheduler yields on every path (FrontApplication,
// RestoreFrontApp, PasteText early-return, delayed clipboard restore, nested pools,
// and panic unwinding) to verify push and pop ALWAYS execute on the same OS thread.
func TestDarwinAutoreleasePoolSameOSThreadAllPaths(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(prevProcs)

	if err := macSym.load(); err != nil {
		t.Fatalf("macSym.load: %v", err)
	}
	pthreadSelf := loadPthreadSelf(t)

	origPush := macSym.objcAutoreleasePoolPsh
	origPop := macSym.objcAutoreleasePoolPop
	origGetClass := macSym.objcGetClass
	origSel := macSym.selRegisterName
	defer func() {
		macSym.objcAutoreleasePoolPsh = origPush
		macSym.objcAutoreleasePoolPop = origPop
		macSym.objcGetClass = origGetClass
		macSym.selRegisterName = origSel
	}()

	var (
		pushes     atomic.Int64
		pops       atomic.Int64
		mismatches atomic.Int64
	)
	macSym.objcAutoreleasePoolPsh = func() uintptr {
		pushes.Add(1)
		return pthreadSelf()
	}
	macSym.objcAutoreleasePoolPop = func(pool uintptr) {
		pops.Add(1)
		if cur := pthreadSelf(); cur != pool {
			mismatches.Add(1)
		}
	}
	macSym.objcGetClass = func(name string) uintptr {
		for i := 0; i < 8; i++ {
			runtime.Gosched()
		}
		return 0
	}
	macSym.selRegisterName = func(name string) uintptr { return 0 }

	const workers = 8
	const iters = 200
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bk := &darwinBackend{}
			for i := 0; i < iters; i++ {
				_ = bk.FrontApplication()
				_ = bk.RestoreFrontApp(FrontApp{PID: 42})
				_ = bk.PasteText(context.Background(), "sentinel")

				// Exercise delayed clipboard restore path with an active lease.
				gen, after, err := bk.clipLease.ExecutePasteLocked(
					func(shouldSnapshot func(uint64) bool) ([]macPasteboardItemSnap, uint64, error) {
						_ = shouldSnapshot(1)
						return nil, 2, nil
					},
				)
				if err == nil {
					bk.completeDelayedPasteRestore(gen, after)
				}
			}
		}()
	}
	wg.Wait()

	// Nested pool + panic unwind must still pop on the same OS thread.
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("expected panic inside withMacAutoreleasePool")
			}
		}()
		withMacAutoreleasePool(func() {
			for i := 0; i < 16; i++ {
				runtime.Gosched()
			}
			withMacAutoreleasePool(func() {
				for i := 0; i < 16; i++ {
					runtime.Gosched()
				}
				panic("unwind-check")
			})
		})
	}()

	if got := mismatches.Load(); got != 0 {
		t.Fatalf("cross-thread autorelease pool pop detected: %d mismatches (pushes=%d pops=%d)",
			got, pushes.Load(), pops.Load())
	}
	if pushes.Load() != pops.Load() {
		t.Fatalf("unbalanced autorelease pools: pushes=%d pops=%d", pushes.Load(), pops.Load())
	}
	if pushes.Load() < workers*iters*4+2 {
		t.Fatalf("unexpectedly few pool operations: %d", pushes.Load())
	}
}
