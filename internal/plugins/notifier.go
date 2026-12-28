// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// Notifier dispatches alerts on behalf of a Reactionner daemon.
type Notifier interface {
	Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult
}

// MultiNotifier supports log, webhook, and safe command-line notification commands.
type MultiNotifier struct {
	logger     *slog.Logger
	httpClient *http.Client
}

func NewMultiNotifier(logger *slog.Logger) *MultiNotifier {
	if logger == nil {
		logger = slog.Default()
	}
	return &MultiNotifier{
		logger: logger,
		httpClient: &http.Client{
			Timeout: 8 * time.Second,
		},
	}
}

func (n *MultiNotifier) Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult {
	now := time.Now().UTC()
	res := domain.NotificationResult{
		RequestID:        req.ID,
		ObjectType:       req.ObjectType,
		HostName:         req.HostName,
		ServiceDesc:      req.ServiceDesc,
		NotificationType: req.NotificationType,
		State:            req.State,
		ContactName:      req.ContactName,
		CommandName:      req.CommandName,
		SentAt:           now,
	}

	tokens, err := macro.SplitCommandLine(req.CommandLine)
	if err != nil || len(tokens) == 0 {
		res.Success = true
		res.Output = "logged alert (no command line)"
		n.logAlert(req)
		return res
	}

	target := strings.ToLower(tokens[0])
	switch {
	case target == "log" || target == "builtin://notify_log" || target == "notify-log":
		n.logAlert(req)
		res.Success = true
		res.Output = fmt.Sprintf("logged %s for %s/%s -> %s", req.NotificationType, req.HostName, req.ServiceDesc, req.ContactName)
		return res

	case target == "builtin://notify_webhook" || strings.HasPrefix(target, "webhook://"):
		webhookURL := ""
		if strings.HasPrefix(tokens[0], "webhook://") {
			webhookURL = "http://" + strings.TrimPrefix(tokens[0], "webhook://")
		} else if len(tokens) > 1 {
			webhookURL = tokens[1]
		}
		if webhookURL == "" {
			res.Success = false
			res.Error = "webhook URL missing"
			res.Output = res.Error
			return res
		}
		return n.sendWebhook(ctx, webhookURL, req, res)

	default:
		n.logAlert(req)
		res.Success = true
		res.Output = fmt.Sprintf("logged alert via %s", req.CommandName)
		return res
	}
}

func (n *MultiNotifier) logAlert(req domain.NotificationRequest) {
	n.logger.Info("notification dispatched",
		"type", req.NotificationType,
		"object", req.ObjectType,
		"host", req.HostName,
		"service", req.ServiceDesc,
		"state", req.State,
		"contact", req.ContactName,
		"output", req.Output,
	)
}

func (n *MultiNotifier) sendWebhook(ctx context.Context, url string, req domain.NotificationRequest, res domain.NotificationResult) domain.NotificationResult {
	body, err := json.Marshal(req)
	if err != nil {
		res.Error = err.Error()
		res.Output = err.Error()
		return res
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		httpReq, errReq := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if errReq != nil {
			res.Error = errReq.Error()
			res.Output = errReq.Error()
			return res
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, doErr := n.httpClient.Do(httpReq)
		if doErr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				res.Success = true
				res.Output = fmt.Sprintf("webhook HTTP %d", resp.StatusCode)
				return res
			}
			lastErr = fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
			if resp.StatusCode < 500 {
				break
			}
		} else {
			lastErr = doErr
		}
		select {
		case <-ctx.Done():
			res.Error = ctx.Err().Error()
			res.Output = res.Error
			return res
		case <-time.After(time.Duration(attempt+1) * 150 * time.Millisecond):
		}
	}
	res.Success = false
	if lastErr != nil {
		res.Error = lastErr.Error()
		res.Output = lastErr.Error()
	}
	return res
}
