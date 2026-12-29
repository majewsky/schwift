// SPDX-FileCopyrightText: 2026 Stefan Majewsky <majewsky@gmx.net>
// SPDX-License-Identifier: Apache-2.0

package schwift

import (
	. "go.xyrillian.de/gg/option"
	"go.xyrillian.de/gg/syncext"
)

// getOrGenerate operates a mutex-guarded cache held by [Account] or [Container].
func getOrGenerate[T any](m *syncext.Mutexed[Option[T]], generate func() (T, error)) (result T, err error) {
	err = m.TryModify(func(option *Option[T]) error {
		if value, ok := option.Unpack(); ok {
			result = value
			return nil
		}
		var err error
		result, err = generate()
		if err == nil {
			*option = Some(result)
		}
		return err
	})
	return
}
