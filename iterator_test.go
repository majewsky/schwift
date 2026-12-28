// SPDX-FileCopyrightText: 2026 Stefan Majewsky <majewsky@gmx.net>
// SPDX-License-Identifier: Apache-2.0

package schwift

import (
	"sync"
	"testing"
	"time"
)

func TestIteratorHeaderCacheInvalidation(t *testing.T) {
	// Run with -race. A listing writes the same cache that Invalidate clears.
	account := new(Account)
	container := account.Container("test")
	var wg sync.WaitGroup
	wg.Go(account.Invalidate)
	wg.Go(container.Invalidate)
	must(t, account.Containers().putHeader(nil))
	must(t, container.Objects().putHeader(nil))
	wg.Wait()
}

func TestParseSwiftLastModified(t *testing.T) {
	want := time.Date(2026, time.November, 10, 15, 37, 37, 707_000_000, time.UTC)
	for _, input := range []string{
		"2026-11-10T15:37:37.707",       // Swift's timezone-less format
		"2026-11-10T15:37:37.707Z",      // UTC timezone
		"2026-11-10T16:37:37.707+01:00", // Explicit offset
	} {
		t.Run(input, func(t *testing.T) {
			got, err := parseSwiftLastModified(input)
			if err != nil {
				t.Fatalf("parseSwiftLastModified(%q) returned an error: %v", input, err)
			}
			if !got.Equal(want) {
				t.Errorf("parseSwiftLastModified(%q) = %s, want %s", input, got, want)
			}
		})
	}
}
