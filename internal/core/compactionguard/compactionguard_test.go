package compactionguard_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compactionguard"
)

func TestANilScopeIsNeverSuppressed(t *testing.T) {
	var scope *compactionguard.Scope
	if scope.Suppressed() {
		t.Fatal("nil scope reported suppressed")
	}
	ran := false
	scope.Suppressing(func() { ran = true })
	if !ran {
		t.Fatal("Suppressing did not run the function on a nil scope")
	}
}

func TestSuppressingSetsAndClearsTheFlag(t *testing.T) {
	scope := &compactionguard.Scope{}
	if scope.Suppressed() {
		t.Fatal("fresh scope reported suppressed")
	}
	inside := false
	scope.Suppressing(func() {
		inside = scope.Suppressed()
	})
	if !inside {
		t.Fatal("flag not set inside the block")
	}
	if scope.Suppressed() {
		t.Fatal("flag not cleared after the block")
	}
}

func TestTheFlagIsOneWayInsideTheBlock(t *testing.T) {
	scope := &compactionguard.Scope{}
	scope.Suppressing(func() {
		// Nothing inside can re-enable compaction for this turn.
		scope.Suppressing(func() {
			if !scope.Suppressed() {
				t.Fatal("nested block cleared the flag early")
			}
		})
		if !scope.Suppressed() {
			t.Fatal("nested block restored the flag to false while still inside")
		}
	})
	if scope.Suppressed() {
		t.Fatal("flag survived the outer block")
	}
}

func TestAPanicStillClearsTheFlag(t *testing.T) {
	scope := &compactionguard.Scope{}
	func() {
		defer func() { _ = recover() }()
		scope.Suppressing(func() { panic("summariser exploded") })
	}()
	if scope.Suppressed() {
		t.Fatal("flag survived a panic")
	}
}

// Two scopes (two concurrent requests) do not see each other's flag.
func TestTwoScopesAreIndependent(t *testing.T) {
	first := &compactionguard.Scope{}
	second := &compactionguard.Scope{}
	first.Suppressing(func() {
		if second.Suppressed() {
			t.Fatal("second scope saw the first's flag")
		}
	})
	if first.Suppressed() || second.Suppressed() {
		t.Fatal("flags leaked between scopes")
	}
}
