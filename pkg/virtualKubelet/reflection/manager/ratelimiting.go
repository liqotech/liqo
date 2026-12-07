// Copyright 2019-2026 The Liqo Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package manager

import (
	"time"

	"golang.org/x/time/rate"
	"k8s.io/client-go/util/workqueue"
)

const (
	// FailureRetryBaseDelay is the initial delay before retrying a failed item.
	FailureRetryBaseDelay = 5 * time.Millisecond
	// FailureRetryMaxDelay caps the exponential delay between retries of the same item.
	FailureRetryMaxDelay = 1000 * time.Second
	// FailureRetryQPS limits the aggregate retry rate for a reflector.
	FailureRetryQPS = 1
	// FailureRetryBurst is the number of failures allowed to exceed the aggregate retry rate.
	FailureRetryBurst = 20
)

// NewFailureRateLimiter returns the limiter used when reconciliation failures are requeued.
// The token bucket limits the aggregate recovery burst across a reflector during an outage,
// while the per-item limiter preserves exponential retries. Successful reconciliation is unaffected.
func NewFailureRateLimiter[T comparable]() workqueue.TypedRateLimiter[T] {
	return workqueue.NewTypedMaxOfRateLimiter(
		workqueue.NewTypedItemExponentialFailureRateLimiter[T](FailureRetryBaseDelay, FailureRetryMaxDelay),
		&workqueue.TypedBucketRateLimiter[T]{
			Limiter: rate.NewLimiter(rate.Limit(FailureRetryQPS), FailureRetryBurst),
		},
	)
}
