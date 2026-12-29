// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"encoding/json"
	"time"
)

// StreamEvent is pushed to SSE subscribers in real time.
type StreamEvent struct {
	Type              string          `json:"type"`
	Source            string          `json:"source"`
	Timestamp         time.Time       `json:"timestamp"`
	Data              json.RawMessage `json:"data"`
	LongOutputSHA256  string          `json:"long_output_sha256,omitempty"`
	LongOutputChanged bool            `json:"long_output_changed,omitempty"`
}
