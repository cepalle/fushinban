// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// Notifier dispatches alerts and event-handler remediations on behalf of a Reactionner daemon.
type Notifier interface {
	Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult
}

// NotifierOption configures a MultiNotifier.
type NotifierOption func(*MultiNotifier)

// WithNotifierAllowExternal enables or disables running external OS binaries in MultiNotifier.
func WithNotifierAllowExternal(allow bool) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowExternal = allow
	}
}

// WithNotifierAllowedPluginDir restricts external command execution in MultiNotifier to binaries inside dir.
func WithNotifierAllowedPluginDir(dir string) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowedDir = dir
		if dir != "" {
			n.allowExternal = true
		}
	}
}

// MultiNotifier supports log, webhook, SMTP, event-handler remediation, and confined external commands.
type MultiNotifier struct {
	logger         *slog.Logger
	httpClient     *http.Client
	allowExternal  bool
	allowedDir     string
	defaultTimeout time.Duration
}

// NewMultiNotifier creates a MultiNotifier with optional configuration options.
func NewMultiNotifier(logger *slog.Logger, opts ...NotifierOption) *MultiNotifier {
	if logger == nil {
		logger = slog.Default()
	}
	n := &MultiNotifier{
		logger: logger,
		httpClient: &http.Client{
			Timeout: 8 * time.Second,
		},
		allowExternal:  false,
		defaultTimeout: 10 * time.Second,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(n)
		}
	}
	return n
}

// WithAllowExternal enables or disables executing external OS binaries for notifications/event handlers.
func (n *MultiNotifier) WithAllowExternal(allow bool) *MultiNotifier {
	n.allowExternal = allow
	return n
}

// WithAllowedPluginDir confines external command execution to binaries located inside dir.
func (n *MultiNotifier) WithAllowedPluginDir(dir string) *MultiNotifier {
	n.allowedDir = dir
	if dir != "" {
		n.allowExternal = true
	}
	return n
}

func (n *MultiNotifier) Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult {
	now := time.Now().UTC()
	res := domain.NotificationResult{
		RequestID:        req.ID,
		Kind:             req.Kind,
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
	if err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("invalid command line: %v", err)
		res.Output = res.Error
		return res
	}
	if len(tokens) == 0 {
		res.Success = true
		res.Output = "logged alert (no command line)"
		n.logAlert(req)
		return res
	}

	target := strings.ToLower(tokens[0])
	switch {
	case target == "log" || target == "builtin://notify_log" || target == "notify-log" || target == "notify_log":
		n.logAlert(req)
		res.Success = true
		res.Output = fmt.Sprintf("logged %s for %s/%s -> %s", req.NotificationType, req.HostName, req.ServiceDesc, req.ContactName)
		return res

	case target == "builtin://notify_webhook" || strings.HasPrefix(target, "webhook://"):
		webhookURL := ""
		if strings.HasPrefix(target, "webhook://") {
			webhookURL = "http://" + tokens[0][len("webhook://"):]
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

	case target == "builtin://notify_smtp" || target == "notify_smtp" || target == "notify-smtp":
		return n.sendSMTP(ctx, tokens[1:], req, res)

	case target == "builtin://remediate_log" || target == "remediate_log" || target == "remediate-log":
		return n.remediateLog(tokens[1:], req, res)

	case target == "builtin://remediate_webhook" || target == "remediate_webhook" || target == "remediate-webhook":
		if len(tokens) < 2 || strings.TrimSpace(tokens[1]) == "" {
			res.Success = false
			res.Error = "remediation webhook URL missing"
			res.Output = res.Error
			return res
		}
		return n.sendWebhook(ctx, tokens[1], req, res)

	case strings.HasPrefix(target, "builtin://"):
		res.Success = false
		res.Error = fmt.Sprintf("unknown builtin notifier %q", tokens[0])
		res.Output = res.Error
		return res

	default:
		return n.execExternal(ctx, tokens[0], tokens[1:], req, res)
	}
}

func (n *MultiNotifier) logAlert(req domain.NotificationRequest) {
	n.logger.Info("notification dispatched",
		"kind", req.Kind,
		"type", req.NotificationType,
		"object", req.ObjectType,
		"host", req.HostName,
		"service", req.ServiceDesc,
		"state", req.State,
		"contact", req.ContactName,
		"output", req.Output,
	)
}

func (n *MultiNotifier) remediateLog(args []string, req domain.NotificationRequest, res domain.NotificationResult) domain.NotificationResult {
	detail := strings.TrimSpace(strings.Join(args, " "))
	n.logger.Info("event handler remediation executed",
		"kind", req.Kind,
		"type", req.NotificationType,
		"object", req.ObjectType,
		"host", req.HostName,
		"service", req.ServiceDesc,
		"state", req.State,
		"command", req.CommandName,
		"detail", detail,
		"output", req.Output,
	)
	targetLabel := req.HostName
	if req.ServiceDesc != "" {
		targetLabel = req.HostName + "/" + req.ServiceDesc
	}
	res.Success = true
	if detail != "" {
		res.Output = fmt.Sprintf("remediated %s (%s): %s", targetLabel, req.State, detail)
	} else {
		res.Output = fmt.Sprintf("remediated %s (%s)", targetLabel, req.State)
	}
	return res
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

func (n *MultiNotifier) sendSMTP(ctx context.Context, args []string, req domain.NotificationRequest, res domain.NotificationResult) domain.NotificationResult {
	fs := flag.NewFlagSet("notify_smtp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hostFlag := fs.String("H", "", "SMTP server host")
	portFlag := fs.String("p", "", "SMTP server port")
	fromFlag := fs.String("f", "", "sender email address")
	toFlag := fs.String("t", "", "recipient email address(es), comma-separated")
	subjFlag := fs.String("s", "", "email subject")
	userFlag := fs.String("u", "", "SMTP username")
	passFlag := fs.String("P", "", "SMTP password")
	if err := fs.Parse(args); err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("notify_smtp args: %v", err)
		res.Output = res.Error
		return res
	}

	host := firstNonEmpty(*hostFlag, os.Getenv("SHINKEN_SMTP_HOST"))
	portStr := firstNonEmpty(*portFlag, os.Getenv("SHINKEN_SMTP_PORT"), "25")
	from := sanitizeHeader(firstNonEmpty(*fromFlag, os.Getenv("SHINKEN_SMTP_FROM"), "shinken@localhost"))
	toRaw := firstNonEmpty(*toFlag, req.ContactEmail)
	user := firstNonEmpty(*userFlag, os.Getenv("SHINKEN_SMTP_USER"))
	pass := firstNonEmpty(*passFlag, os.Getenv("SHINKEN_SMTP_PASSWORD"))

	if host == "" {
		res.Success = false
		res.Error = "SMTP host missing (provide -H or SHINKEN_SMTP_HOST)"
		res.Output = res.Error
		return res
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		res.Success = false
		res.Error = fmt.Sprintf("invalid SMTP port %q", portStr)
		res.Output = res.Error
		return res
	}
	var recipients []string
	for _, r := range strings.Split(toRaw, ",") {
		r = sanitizeHeader(strings.TrimSpace(r))
		if r != "" {
			recipients = append(recipients, r)
		}
	}
	if len(recipients) == 0 {
		res.Success = false
		res.Error = "SMTP recipient missing (provide -t or contact email)"
		res.Output = res.Error
		return res
	}

	targetLabel := req.HostName
	if req.ServiceDesc != "" {
		targetLabel = req.HostName + "/" + req.ServiceDesc
	}
	subject := sanitizeHeader(*subjFlag)
	if subject == "" {
		notifType := req.NotificationType
		if notifType == "" {
			notifType = "ALERT"
		}
		subject = fmt.Sprintf("[Shinken %s] %s is %s", notifType, targetLabel, req.State)
	}

	var msg bytes.Buffer
	fmt.Fprintf(&msg, "From: %s\r\n", from)
	fmt.Fprintf(&msg, "To: %s\r\n", strings.Join(recipients, ", "))
	fmt.Fprintf(&msg, "Subject: %s\r\n", mime.QEncoding.Encode("UTF-8", textenc.SanitizeUTF8(subject)))
	fmt.Fprintf(&msg, "Date: %s\r\n", time.Now().UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&msg, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&msg, "Content-Type: text/plain; charset=UTF-8\r\n")
	fmt.Fprintf(&msg, "\r\n")
	fmt.Fprintf(&msg, "Notification Type: %s\r\n", req.NotificationType)
	fmt.Fprintf(&msg, "Host: %s\r\n", req.HostName)
	if req.ServiceDesc != "" {
		fmt.Fprintf(&msg, "Service: %s\r\n", req.ServiceDesc)
	}
	fmt.Fprintf(&msg, "State: %s\r\n", req.State)
	fmt.Fprintf(&msg, "Output: %s\r\n", req.Output)
	if req.Author != "" {
		fmt.Fprintf(&msg, "Author: %s\r\n", req.Author)
	}
	if req.Comment != "" {
		fmt.Fprintf(&msg, "Comment: %s\r\n", req.Comment)
	}
	if extra := strings.TrimSpace(strings.Join(fs.Args(), " ")); extra != "" {
		fmt.Fprintf(&msg, "\r\n%s\r\n", extra)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = n.defaultTimeout
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{}
	conn, err := dialer.DialContext(sendCtx, "tcp", addr)
	if err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("SMTP dial %s failed: %v", addr, err)
		res.Output = res.Error
		return res
	}
	if dl, ok := sendCtx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		res.Success = false
		res.Error = fmt.Sprintf("SMTP handshake failed: %v", err)
		res.Output = res.Error
		return res
	}
	defer func() {
		_ = client.Close()
	}()

	if ok, _ := client.Extension("STARTTLS"); ok {
		tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
		if err := client.StartTLS(tlsCfg); err != nil {
			res.Success = false
			res.Error = fmt.Sprintf("SMTP STARTTLS failed: %v", err)
			res.Output = res.Error
			return res
		}
	}

	if user != "" {
		if ok, _ := client.Extension("AUTH"); ok {
			auth := smtp.PlainAuth("", user, pass, host)
			if err := client.Auth(auth); err != nil {
				res.Success = false
				res.Error = fmt.Sprintf("SMTP auth failed: %v", err)
				res.Output = res.Error
				return res
			}
		}
	}

	if err := client.Mail(from); err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("SMTP MAIL FROM failed: %v", err)
		res.Output = res.Error
		return res
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			res.Success = false
			res.Error = fmt.Sprintf("SMTP RCPT TO %q failed: %v", rcpt, err)
			res.Output = res.Error
			return res
		}
	}
	w, err := client.Data()
	if err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("SMTP DATA failed: %v", err)
		res.Output = res.Error
		return res
	}
	if _, err := w.Write(msg.Bytes()); err != nil {
		_ = w.Close()
		res.Success = false
		res.Error = fmt.Sprintf("SMTP write body failed: %v", err)
		res.Output = res.Error
		return res
	}
	if err := w.Close(); err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("SMTP finish DATA failed: %v", err)
		res.Output = res.Error
		return res
	}
	_ = client.Quit()

	res.Success = true
	res.Output = fmt.Sprintf("SMTP sent to %s via %s", strings.Join(recipients, ","), addr)
	return res
}

func (n *MultiNotifier) execExternal(ctx context.Context, cmdName string, args []string, req domain.NotificationRequest, res domain.NotificationResult) domain.NotificationResult {
	if !n.allowExternal {
		res.Success = false
		res.Error = fmt.Sprintf("external command %q disabled (allowExternal=false)", cmdName)
		res.Output = res.Error
		return res
	}

	execPath := cmdName
	if n.allowedDir != "" {
		confined, err := confineToDir(n.allowedDir, cmdName)
		if err != nil {
			res.Success = false
			res.Error = err.Error()
			res.Output = err.Error()
			return res
		}
		execPath = confined
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = n.defaultTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := buildExternalCommand(execCtx, execPath, args)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	if execCtx.Err() == context.DeadlineExceeded {
		res.Success = false
		res.Error = fmt.Sprintf("external command timed out after %s", timeout)
		res.Output = res.Error
		return res
	}

	out := strings.TrimSpace(textenc.DecodeBytes(stdout.Bytes()))
	errOut := strings.TrimSpace(textenc.DecodeBytes(stderr.Bytes()))
	if out == "" {
		out = errOut
	} else if errOut != "" && runErr != nil {
		out = out + ": " + errOut
	}

	if runErr != nil {
		res.Success = false
		res.Error = runErr.Error()
		if out != "" {
			res.Output = out
		} else {
			res.Output = runErr.Error()
		}
		return res
	}

	res.Success = true
	if out == "" {
		out = fmt.Sprintf("executed %s", filepath.Base(execPath))
	}
	res.Output = out
	return res
}

func confineToDir(allowedDir, cmdName string) (string, error) {
	absDir, err := filepath.Abs(allowedDir)
	if err != nil {
		return "", fmt.Errorf("invalid allowed plugin dir: %v", err)
	}
	candidate := cmdName
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absDir, candidate)
	}
	absCand, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid command path %q: %v", cmdName, err)
	}
	if !isWithinDir(absDir, absCand) {
		return "", fmt.Errorf("command path %q escapes allowed directory", cmdName)
	}
	// Resolve symlinks if present to prevent symlink-based directory escape.
	evalDir := absDir
	if resolved, errEval := filepath.EvalSymlinks(absDir); errEval == nil {
		evalDir = resolved
	}
	if evalCand, errEval := filepath.EvalSymlinks(absCand); errEval == nil {
		if !isWithinDir(evalDir, evalCand) {
			return "", fmt.Errorf("command path %q escapes allowed directory via symlink", cmdName)
		}
		return evalCand, nil
	}
	return absCand, nil
}

func isWithinDir(baseDir, targetPath string) bool {
	b := filepath.Clean(baseDir)
	t := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		b = strings.ToLower(b)
		t = strings.ToLower(t)
	}
	rel, err := filepath.Rel(b, t)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

var headerSanitizer = strings.NewReplacer("\r", "", "\n", "")

func sanitizeHeader(s string) string {
	return strings.TrimSpace(headerSanitizer.Replace(s))
}
