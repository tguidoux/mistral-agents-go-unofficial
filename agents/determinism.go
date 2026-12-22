package agents

import (
	"context"
	"crypto/rand"
	"fmt"
	mathrand "math/rand/v2"
	"time"
)

// The determinism helpers mirror vibe_agents.sdk.authoring.determinism: code in tools and hooks that calls them
// stays deterministic when the agent runs in a durable workflow. Outside one they are the plain clock, UUIDs,
// random numbers and sleep. The runtime installs a workflow's versions in ctx with WithDeterminism.

// Determinism provides the clock, UUIDs, random numbers and sleep of the code that runs.
type Determinism interface {
	Now() time.Time
	UUID4() string
	Random() *mathrand.Rand
	Sleep(ctx context.Context, d time.Duration) error
}

type determinismKey struct{}

// WithDeterminism returns ctx whose determinism helpers use d. For the runtime.
func WithDeterminism(ctx context.Context, d Determinism) context.Context {
	return context.WithValue(ctx, determinismKey{}, d)
}

func determinismOf(ctx context.Context) Determinism {
	if d, ok := ctx.Value(determinismKey{}).(Determinism); ok && d != nil {
		return d
	}
	return nil
}

// Now is the current time in UTC.
func Now(ctx context.Context) time.Time {
	if d := determinismOf(ctx); d != nil {
		return d.Now()
	}
	return time.Now().UTC()
}

// UUID4 is a random UUID, version 4.
func UUID4(ctx context.Context) string {
	if d := determinismOf(ctx); d != nil {
		return d.UUID4()
	}
	return newUUID4()
}

func newUUID4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Random is a source of random numbers. It is not a cryptographic random source.
func Random(ctx context.Context) *mathrand.Rand {
	if d := determinismOf(ctx); d != nil {
		return d.Random()
	}
	var seed [32]byte
	_, _ = rand.Read(seed[:])
	return mathrand.New(mathrand.NewChaCha8(seed))
}

// Sleep waits for d, or until ctx ends. A duration of zero or less returns at once.
func Sleep(ctx context.Context, d time.Duration) error {
	if det := determinismOf(ctx); det != nil {
		return det.Sleep(ctx, d)
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
