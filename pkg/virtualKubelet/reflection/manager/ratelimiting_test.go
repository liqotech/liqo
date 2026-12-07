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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("FailureRateLimiter", func() {
	It("limits the aggregate retry burst", func() {
		limiter := NewFailureRateLimiter[string]()
		for i := 0; i < FailureRetryBurst; i++ {
			limiter.When(fmt.Sprintf("item-%d", i))
		}

		// Once the aggregate burst is exhausted, subsequent retries are delayed.
		Expect(limiter.When("overflow-item")).To(BeNumerically(">", 100*time.Millisecond))
	})

	It("preserves exponential retries per item and resets history on Forget", func() {
		limiter := NewFailureRateLimiter[string]()

		Expect(limiter.When("item")).To(Equal(FailureRetryBaseDelay))
		Expect(limiter.When("item")).To(Equal(2 * FailureRetryBaseDelay))
		Expect(limiter.When("other-item")).To(Equal(FailureRetryBaseDelay))
		Expect(limiter.NumRequeues("item")).To(Equal(2))

		limiter.Forget("item")
		Expect(limiter.When("item")).To(Equal(FailureRetryBaseDelay))
		Expect(limiter.NumRequeues("item")).To(Equal(1))
	})
})
