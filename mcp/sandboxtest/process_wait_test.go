// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestZeroWaitRemainsUnboundedUntilProcessFinishes(t *testing.T) {
	// Given: the HTTP listener stays outside the virtual-time bubble.
	d := New(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		id := d.PutProcess(Process{})
		done := make(chan ExitResult, 1)
		go func() {
			result, err := d.awaitProcess(ctx, id, 0)
			if err != nil {
				t.Error(err)
			}
			done <- result
		}()
		synctest.Wait()
		// When: even twenty virtual minutes do not expire a zero wait.
		timer := time.NewTimer(20 * time.Minute)
		defer timer.Stop()
		<-timer.C
		synctest.Wait()
		select {
		case result := <-done:
			t.Fatalf("zero wait ended before process completion: %+v", result)
		default:
		}
		d.FinishProcess(id, ExitResult{Reason: "exited"})
		synctest.Wait()
		// Then
		require.Equal(t, "exited", (<-done).Reason)
	})
}

func TestZeroWaitCancelsWithoutStoppingProcess(t *testing.T) {
	// Given
	d := New(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		id := d.PutProcess(Process{})
		done := make(chan struct{})
		go func() {
			if _, err := d.awaitProcess(ctx, id, 0); err != nil {
				t.Error(err)
			}
			close(done)
		}()
		synctest.Wait()
		// When
		cancel()
		synctest.Wait()
		// Then
		<-done
		process, found := d.Process(id)
		require.True(t, found)
		require.Equal(t, "running", process.State)
	})
}
