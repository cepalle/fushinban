// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"fmt"

	"github.com/cepalle/shinken-go/internal/unixsocket"
)

// ListenAndServeUnix serves MK-Livestatus on a Unix domain socket until ctx is canceled.
func (s *TCPServer) ListenAndServeUnix(ctx context.Context, path string) error {
	ln, err := unixsocket.Listen(ctx, path)
	if err != nil {
		return fmt.Errorf("livestatus: %w", err)
	}
	return s.Serve(ctx, ln)
}
