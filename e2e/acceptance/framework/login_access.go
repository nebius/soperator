package framework

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type loginCoordinatorKey struct{}
type loginAccessKey struct{}

type loginAccess struct {
	mu        sync.Mutex
	gate      *sync.RWMutex
	release   func()
	exclusive bool
}

// WithLoginCoordination shares access to product login Pods across a runner's suites.
func WithLoginCoordination(ctx context.Context) context.Context {
	return context.WithValue(ctx, loginCoordinatorKey{}, &sync.RWMutex{})
}

// WithScenarioLoginAccess retains any acquired login access through scenario cleanup.
func WithScenarioLoginAccess(ctx context.Context) context.Context {
	gate, _ := ctx.Value(loginCoordinatorKey{}).(*sync.RWMutex)
	return context.WithValue(ctx, loginAccessKey{}, &loginAccess{gate: gate})
}

// AcquireLoginRead protects a product login observation until FinishLoginAccess.
func AcquireLoginRead(ctx context.Context) error { return acquireLogin(ctx, false) }

// AcquireLoginMutation excludes product login readers and other mutations through cleanup.
// Call it before recording any login baseline; read access cannot be upgraded.
func AcquireLoginMutation(ctx context.Context) error { return acquireLogin(ctx, true) }

func acquireLogin(ctx context.Context, exclusive bool) error {
	access, _ := ctx.Value(loginAccessKey{}).(*loginAccess)
	if access == nil || access.gate == nil {
		return nil
	}
	access.mu.Lock()
	defer access.mu.Unlock()
	if access.release != nil {
		if exclusive && !access.exclusive {
			return fmt.Errorf("acquire login mutation: acquire exclusive access before the login baseline")
		}
		return nil
	}
	// TryLock keeps cancellation bounded without leaving a blocked lock goroutine.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if exclusive {
			if access.gate.TryLock() {
				access.release, access.exclusive = access.gate.Unlock, true
				return nil
			}
		} else if access.gate.TryRLock() {
			access.release = access.gate.RUnlock
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// FinishLoginAccess runs after scenario restoration, including after cancellation.
func FinishLoginAccess(ctx context.Context) {
	access, _ := ctx.Value(loginAccessKey{}).(*loginAccess)
	if access == nil {
		return
	}
	access.mu.Lock()
	defer access.mu.Unlock()
	if access.release != nil {
		access.release()
		access.release = nil
	}
}

// GuardLoginCommands protects foreground commands that may use a product login.
// Unlike product observations, ordinary commands need access only while running;
// artifact setup must not acquire a scenario-long read lock before a mutation.
func GuardLoginCommands(scope CommandScope) CommandScope {
	return NewCommandScope(func(ctx context.Context, command string) (string, error) {
		access, _ := ctx.Value(loginAccessKey{}).(*loginAccess)
		if access == nil {
			return scope.Run(ctx, command)
		}
		access.mu.Lock()
		held := access.release != nil
		access.mu.Unlock()
		if held {
			return scope.Run(ctx, command)
		}
		commandCtx := WithScenarioLoginAccess(ctx)
		if err := AcquireLoginRead(commandCtx); err != nil {
			return "", err
		}
		defer FinishLoginAccess(commandCtx)
		return scope.Run(commandCtx, command)
	})
}

// Login executes a product probe on a real login Pod, independently of Jail's
// stable command endpoint. Custom runtimes may expose Login without changing Runtime.
func Login(runtime Runtime) CommandScope {
	scope := runtime.Jail()
	if exec, ok := runtime.(interface{ Login() CommandScope }); ok {
		scope = exec.Login()
	}
	return NewCommandScope(func(ctx context.Context, command string) (string, error) {
		if err := AcquireLoginRead(ctx); err != nil {
			return "", err
		}
		return scope.Run(ctx, command)
	})
}
