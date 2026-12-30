// SPDX-License-Identifier: Apache-2.0

package sqlstore

import "context"

// RawExec runs a statement that the store itself never would.
func (s *Store) RawExec(ctx context.Context, query string) error {
	return s.tx(ctx, func(q querier) error { return q.exec(ctx, query) })
}
