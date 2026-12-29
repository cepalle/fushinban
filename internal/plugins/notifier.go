// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const defaultWebhookTimeout = 8 * time.Second

// Notifier dispatches alerts and event-handler remediations on behalf of a Reactionner daemon.
type Notifier interface {
	Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult
}

// SMTPConfig holds default SMTP delivery settings populated once at MultiNotifier construction.
type SMTPConfig struct {
	Host     string
	Port     string
	From     string
	User     string
	Password string
}

func smtpConfigFromEnv() SMTPConfig {
	return SMTPConfig{
		Host:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_HOST")),
		Port:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_PORT")),
		From:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_FROM")),
		User:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_USER")),
		Password: strings.TrimSpace(os.Getenv("SHINKEN_SMTP_PASSWORD")),
	}
}

// NotifierEnv holds dependencies injected into registered notification ChannelFuncs.
type NotifierEnv struct {
	HTTPClient     *http.Client
	Clock          clock.Clock
	SMTPConfig     SMTPConfig
	Logger         *slog.Logger
	Policy         netguard.Policy
	DefaultTimeout time.Duration
}

func (e NotifierEnv) clockOrReal() clock.Clock {
	if e.Clock != nil {
		return e.Clock
	}
	return clock.RealClock{}
}

func (e NotifierEnv) loggerOrDefault() *slog.Logger {
	if e.Logger != nil {
		return e.Logger
	}
	return slog.Default()
}

// ChannelFunc dispatches a notification or event handler for a registered channel name.
type ChannelFunc func(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult

// NotifierOptions configures a MultiNotifier via a single struct.
type NotifierOptions struct {
	AllowExternal           bool
	AllowUnconfinedExternal bool
	AllowedPluginDir        string
	DefaultTimeout          time.Duration
	WebhookTimeout          time.Duration
	NetPolicy               *netguard.Policy
	Clock                   clock.Clock
	SMTPConfig              *SMTPConfig
	AllowPowerShellBypass   bool
	ExtraEnv                []string
}

// NotifierOption configures a MultiNotifier.
type NotifierOption func(*MultiNotifier)

// WithNotifierOptions applies a NotifierOptions struct to a MultiNotifier.
func WithNotifierOptions(opts NotifierOptions) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowExternal = opts.AllowExternal
		n.allowUnconfinedExternal = opts.AllowUnconfinedExternal
		if opts.AllowedPluginDir != "" {
			n.allowedDir = opts.AllowedPluginDir
			n.allowExternal = true
		}
		if opts.DefaultTimeout > 0 {
			n.defaultTimeout = opts.DefaultTimeout
			n.env.DefaultTimeout = opts.DefaultTimeout
		}
		if opts.WebhookTimeout > 0 {
			n.webhookTimeout = opts.WebhookTimeout
		}
		if opts.AllowPowerShellBypass {
			n.allowPowerShellBypass = true
		}
		if len(opts.ExtraEnv) > 0 {
			n.extraEnv = append([]string(nil), opts.ExtraEnv...)
		}
		if opts.Clock != nil {
			n.env.Clock = opts.Clock
		}
		if opts.SMTPConfig != nil {
			n.env.SMTPConfig = mergeSMTPConfig(n.env.SMTPConfig, *opts.SMTPConfig)
		}
		if opts.NetPolicy != nil {
			n.env.Policy = *opts.NetPolicy
			n.env.HTTPClient = netguard.NewHTTPClient(n.env.Policy, n.webhookTimeout, false)
		} else if opts.WebhookTimeout > 0 {
			n.env.HTTPClient = netguard.NewHTTPClient(n.env.Policy, n.webhookTimeout, false)
		}
	}
}

func mergeSMTPConfig(base, override SMTPConfig) SMTPConfig {
	out := base
	if strings.TrimSpace(override.Host) != "" {
		out.Host = strings.TrimSpace(override.Host)
	}
	if strings.TrimSpace(override.Port) != "" {
		out.Port = strings.TrimSpace(override.Port)
	}
	if strings.TrimSpace(override.From) != "" {
		out.From = strings.TrimSpace(override.From)
	}
	if strings.TrimSpace(override.User) != "" {
		out.User = strings.TrimSpace(override.User)
	}
	if strings.TrimSpace(override.Password) != "" {
		out.Password = strings.TrimSpace(override.Password)
	}
	return out
}

// WithNotifierAllowExternal enables or disables running external OS binaries in MultiNotifier.
func WithNotifierAllowExternal(allow bool) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowExternal = allow
	}
}

// WithNotifierAllowUnconfinedExternal explicitly permits running external OS binaries in
// MultiNotifier when AllowedPluginDir is empty. By default execution fails closed without AllowedPluginDir.
func WithNotifierAllowUnconfinedExternal(allow bool) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowUnconfinedExternal = allow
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

// WithNotifierNetPolicy configures the netguard.Policy enforced on webhook deliveries.
func WithNotifierNetPolicy(policy netguard.Policy) NotifierOption {
	return func(n *MultiNotifier) {
		n.env.Policy = policy
		n.env.HTTPClient = netguard.NewHTTPClient(policy, n.webhookTimeout, false)
	}
}

// WithNotifierClock injects a clock.Clock into MultiNotifier.
func WithNotifierClock(clk clock.Clock) NotifierOption {
	return func(n *MultiNotifier) {
		if clk == nil {
			clk = clock.RealClock{}
		}
		n.env.Clock = clk
	}
}

// WithNotifierSMTPConfig overrides default SMTP settings on MultiNotifier.
func WithNotifierSMTPConfig(cfg SMTPConfig) NotifierOption {
	return func(n *MultiNotifier) {
		n.env.SMTPConfig = mergeSMTPConfig(n.env.SMTPConfig, cfg)
	}
}

// WithNotifierDefaultTimeout sets the default external/SMTP notification timeout.
func WithNotifierDefaultTimeout(d time.Duration) NotifierOption {
	return func(n *MultiNotifier) {
		if d > 0 {
			n.defaultTimeout = d
			n.env.DefaultTimeout = d
		}
	}
}

// WithNotifierAllowPowerShellBypass opts in to passing -ExecutionPolicy Bypass for Windows .ps1 handlers.
func WithNotifierAllowPowerShellBypass(allow bool) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowPowerShellBypass = allow
	}
}

// WithNotifierExtraEnv adds safe NAGIOS_* environment entries passed to external notification commands.
func WithNotifierExtraEnv(env []string) NotifierOption {
	return func(n *MultiNotifier) {
		n.extraEnv = append([]string(nil), env...)
	}
}

// MultiNotifier supports an extensible channel registry (log, webhook, SMTP, event-handler
// remediation, and custom registered channels) plus confined external commands.
type MultiNotifier struct {
	mu                      sync.RWMutex
	channels                map[string]ChannelFunc
	env                     NotifierEnv
	allowExternal           bool
	allowUnconfinedExternal bool
	allowedDir              string
	allowPowerShellBypass   bool
	extraEnv                []string
	defaultTimeout          time.Duration
	webhookTimeout          time.Duration
}

// NewMultiNotifier creates a MultiNotifier with SSRF-protected webhooks (defaulting to
// netguard.DefaultStrictPolicy()), construction-time SMTPConfig loading, and all built-in
// channels registered.
func NewMultiNotifier(logger *slog.Logger, opts ...NotifierOption) *MultiNotifier {
	if logger == nil {
		logger = slog.Default()
	}
	policy := netguard.DefaultStrictPolicy()
	n := &MultiNotifier{
		channels: make(map[string]ChannelFunc),
		env: NotifierEnv{
			HTTPClient:     netguard.NewHTTPClient(policy, defaultWebhookTimeout, false),
			Clock:          clock.RealClock{},
			SMTPConfig:     smtpConfigFromEnv(),
			Logger:         logger,
			Policy:         policy,
			DefaultTimeout: 10 * time.Second,
		},
		allowExternal:  false,
		defaultTimeout: 10 * time.Second,
		webhookTimeout: defaultWebhookTimeout,
	}
	n.registerBuiltinChannels()
	for _, opt := range opts {
		if opt != nil {
			opt(n)
		}
	}
	return n
}

func (n *MultiNotifier) registerBuiltinChannels() {
	n.Register("log", channelLog)
	n.Register("notify_log", channelLog)
	n.Register("notify-log", channelLog)
	n.Register("notify_webhook", channelWebhook)
	n.Register("notify_smtp", channelSMTP)
	n.Register("notify-smtp", channelSMTP)
	n.Register("remediate_log", channelRemediateLog)
	n.Register("remediate-log", channelRemediateLog)
	n.Register("remediate_webhook", channelRemediateWebhook)
	n.Register("remediate-webhook", channelRemediateWebhook)
}

// Register registers or overrides a named notification channel (matched case-insensitively,
// with or without a "builtin://" prefix).
func (n *MultiNotifier) Register(name string, fn ChannelFunc) {
	key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "builtin://")
	if key == "" || fn == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.channels[key] = fn
}

// SetNetPolicy updates the netguard.Policy used for webhooks and rebuilds the HTTP client.
func (n *MultiNotifier) SetNetPolicy(policy netguard.Policy) *MultiNotifier {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.env.HTTPClient != nil {
		n.env.HTTPClient.CloseIdleConnections()
	}
	n.env.Policy = policy
	n.env.HTTPClient = netguard.NewHTTPClient(policy, n.webhookTimeout, false)
	return n
}

// SetClock updates the injected clock.Clock on MultiNotifier.
func (n *MultiNotifier) SetClock(clk clock.Clock) *MultiNotifier {
	n.mu.Lock()
	defer n.mu.Unlock()
	if clk == nil {
		clk = clock.RealClock{}
	}
	n.env.Clock = clk
	return n
}

// Env returns a snapshot of the notifier's current NotifierEnv.
func (n *MultiNotifier) Env() NotifierEnv {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.env
}

// Close releases idle webhook HTTP connections.
func (n *MultiNotifier) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.env.HTTPClient != nil {
		n.env.HTTPClient.CloseIdleConnections()
	}
}

// WithAllowExternal enables or disables executing external OS binaries for notifications/event handlers.
func (n *MultiNotifier) WithAllowExternal(allow bool) *MultiNotifier {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.allowExternal = allow
	return n
}

// WithAllowedPluginDir confines external command execution to binaries located inside dir.
func (n *MultiNotifier) WithAllowedPluginDir(dir string) *MultiNotifier {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.allowedDir = dir
	if dir != "" {
		n.allowExternal = true
	}
	return n
}

// Send dispatches req.CommandArgs directly when provided, otherwise tokenizes
// req.CommandLine and dispatches the notification or event handler.
func (n *MultiNotifier) Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult {
	if len(req.CommandArgs) > 0 {
		return n.SendArgs(ctx, req.CommandArgs, req)
	}
	tokens, err := macro.SplitCommandLine(req.CommandLine)
	if err != nil {
		now := n.Env().clockOrReal().Now()
		res := initNotificationResult(req, now)
		res.Success = false
		res.Error = fmt.Sprintf("invalid command line: %v", err)
		res.Output = res.Error
		return res
	}
	return n.SendArgs(ctx, tokens, req)
}

// SendArgs dispatches a pre-tokenized notification or event-handler argv directly
// without re-splitting req.CommandLine.
func (n *MultiNotifier) SendArgs(ctx context.Context, argv []string, req domain.NotificationRequest) domain.NotificationResult {
	n.mu.RLock()
	env := n.env
	execCfg := externalExecConfig{
		AllowExternal:           n.allowExternal,
		AllowUnconfinedExternal: n.allowUnconfinedExternal,
		AllowedDir:              n.allowedDir,
		AllowPowerShellBypass:   n.allowPowerShellBypass,
		ExtraEnv:                append([]string(nil), n.extraEnv...),
	}
	defaultTimeout := n.defaultTimeout
	var (
		channelFn     ChannelFunc
		hasChannel    bool
		chanArgs      []string
		isBuiltin     bool
		plaintextHook string
	)
	if len(argv) > 0 {
		rawTarget := argv[0]
		lower := strings.ToLower(strings.TrimSpace(rawTarget))
		if strings.HasPrefix(lower, "webhook://") {
			channelFn, hasChannel = n.channels["notify_webhook"]
			targetURL := "http://" + rawTarget[len("webhook://"):]
			chanArgs = append([]string{targetURL}, argv[1:]...)
			plaintextHook = sanitizeTargetURL(targetURL)
		} else {
			isBuiltin = strings.HasPrefix(lower, "builtin://")
			key := strings.TrimPrefix(lower, "builtin://")
			channelFn, hasChannel = n.channels[key]
			chanArgs = argv[1:]
		}
	}
	n.mu.RUnlock()

	if plaintextHook != "" {
		env.loggerOrDefault().Warn("webhook:// uses plaintext HTTP; prefer https:// with builtin://notify_webhook", "target", plaintextHook)
	}

	now := env.clockOrReal().Now()
	res := initNotificationResult(req, now)

	if len(argv) == 0 {
		res.Success = true
		res.Output = "logged alert (no command line)"
		logAlertWith(env.loggerOrDefault(), req)
		return res
	}

	if hasChannel {
		out := channelFn(ctx, env, chanArgs, req)
		return mergeNotificationDefaults(out, res)
	}

	if isBuiltin {
		res.Success = false
		res.Error = fmt.Sprintf("unknown builtin notifier %q", argv[0])
		res.Output = res.Error
		return res
	}

	return execExternalNotification(ctx, execCfg, defaultTimeout, argv[0], argv[1:], req, res)
}

func initNotificationResult(req domain.NotificationRequest, now time.Time) domain.NotificationResult {
	return domain.NotificationResult{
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
}

func mergeNotificationDefaults(out, base domain.NotificationResult) domain.NotificationResult {
	if out.RequestID == "" {
		out.RequestID = base.RequestID
	}
	if out.Kind == "" {
		out.Kind = base.Kind
	}
	if out.ObjectType == "" {
		out.ObjectType = base.ObjectType
	}
	if out.HostName == "" {
		out.HostName = base.HostName
	}
	if out.ServiceDesc == "" {
		out.ServiceDesc = base.ServiceDesc
	}
	if out.NotificationType == "" {
		out.NotificationType = base.NotificationType
	}
	if out.State == "" {
		out.State = base.State
	}
	if out.ContactName == "" {
		out.ContactName = base.ContactName
	}
	if out.CommandName == "" {
		out.CommandName = base.CommandName
	}
	if out.SentAt.IsZero() {
		out.SentAt = base.SentAt
	}
	return out
}

func logAlertWith(logger *slog.Logger, req domain.NotificationRequest) {
	logger.Info("notification dispatched",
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

func channelLog(_ context.Context, env NotifierEnv, _ []string, req domain.NotificationRequest) domain.NotificationResult {
	logAlertWith(env.loggerOrDefault(), req)
	return domain.NotificationResult{
		Success: true,
		Output:  fmt.Sprintf("logged %s for %s/%s -> %s", req.NotificationType, req.HostName, req.ServiceDesc, req.ContactName),
	}
}

func channelRemediateLog(_ context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	detail := strings.TrimSpace(strings.Join(args, " "))
	env.loggerOrDefault().Info("event handler remediation executed",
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
	out := fmt.Sprintf("remediated %s (%s)", targetLabel, req.State)
	if detail != "" {
		out = fmt.Sprintf("remediated %s (%s): %s", targetLabel, req.State, detail)
	}
	return domain.NotificationResult{
		Success: true,
		Output:  out,
	}
}

func channelWebhook(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return domain.NotificationResult{
			Success: false,
			Error:   "webhook URL missing",
			Output:  "webhook URL missing",
		}
	}
	return sendWebhook(ctx, env, args[0], req)
}

func channelRemediateWebhook(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return domain.NotificationResult{
			Success: false,
			Error:   "remediation webhook URL missing",
			Output:  "remediation webhook URL missing",
		}
	}
	return sendWebhook(ctx, env, args[0], req)
}

// webhookPayload is the allowlisted DTO serialized for outbound webhook requests.
// Sensitive/internal fields such as CommandLine, CommandArgs, and ContactEmail are strictly excluded.
type webhookPayload struct {
	RequestID        string                  `json:"request_id"`
	Kind             domain.NotificationKind `json:"kind,omitempty"`
	ObjectType       domain.ObjectType       `json:"object_type"`
	HostName         string                  `json:"host_name"`
	ServiceDesc      string                  `json:"service_desc,omitempty"`
	NotificationType domain.NotificationType `json:"notification_type"`
	State            string                  `json:"state"`
	Output           string                  `json:"output"`
	Author           string                  `json:"author,omitempty"`
	Comment          string                  `json:"comment,omitempty"`
	ContactName      string                  `json:"contact_name"`
	CommandName      string                  `json:"command_name"`
	SentAt           time.Time               `json:"sent_at"`
}

func sendWebhook(ctx context.Context, env NotifierEnv, rawURL string, req domain.NotificationRequest) domain.NotificationResult {
	var res domain.NotificationResult
	if _, err := env.Policy.ValidateURL(rawURL); err != nil {
		res.Error = sanitizeHTTPError(err)
		res.Output = res.Error
		return res
	}

	clk := env.clockOrReal()
	payload := webhookPayload{
		RequestID:        req.ID,
		Kind:             req.Kind,
		ObjectType:       req.ObjectType,
		HostName:         req.HostName,
		ServiceDesc:      req.ServiceDesc,
		NotificationType: req.NotificationType,
		State:            req.State,
		Output:           req.Output,
		Author:           req.Author,
		Comment:          req.Comment,
		ContactName:      req.ContactName,
		CommandName:      req.CommandName,
		SentAt:           clk.Now(),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		res.Error = err.Error()
		res.Output = err.Error()
		return res
	}

	client := env.HTTPClient
	if client == nil {
		client = netguard.NewHTTPClient(env.Policy, defaultWebhookTimeout, false)
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		httpReq, errReq := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
		if errReq != nil {
			res.Error = sanitizeHTTPError(errReq)
			res.Output = res.Error
			return res
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, doErr := client.Do(httpReq)
		if doErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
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
			lastErr = errors.New(sanitizeHTTPError(doErr))
			if errors.Is(doErr, netguard.ErrBlockedAddress) {
				break
			}
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				res.Error = ctx.Err().Error()
				res.Output = res.Error
				return res
			case <-clk.After(time.Duration(attempt+1) * 150 * time.Millisecond):
			}
		}
	}
	res.Success = false
	if lastErr != nil {
		res.Error = lastErr.Error()
		res.Output = lastErr.Error()
	}
	return res
}

func channelSMTP(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	var res domain.NotificationResult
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

	host := firstNonEmpty(*hostFlag, env.SMTPConfig.Host)
	portStr := firstNonEmpty(*portFlag, env.SMTPConfig.Port, "25")
	from := sanitizeHeader(firstNonEmpty(*fromFlag, env.SMTPConfig.From, "shinken@localhost"))
	toRaw := firstNonEmpty(*toFlag, req.ContactEmail)
	user := firstNonEmpty(*userFlag, env.SMTPConfig.User)
	pass := firstNonEmpty(*passFlag, env.SMTPConfig.Password)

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

	clk := env.clockOrReal()
	var msg bytes.Buffer
	fmt.Fprintf(&msg, "From: %s\r\n", from)
	fmt.Fprintf(&msg, "To: %s\r\n", strings.Join(recipients, ", "))
	fmt.Fprintf(&msg, "Subject: %s\r\n", mime.QEncoding.Encode("UTF-8", textenc.SanitizeUTF8(subject)))
	fmt.Fprintf(&msg, "Date: %s\r\n", clk.Now().UTC().Format(time.RFC1123Z))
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
		timeout = env.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Enforce the notifier's configured netguard.Policy on SMTP connections.
	smtpPolicy := env.Policy
	smtpPolicy.DialTimeout = timeout
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := netguard.NewSafeDialer(smtpPolicy).DialContext(sendCtx, "tcp", addr)
	if err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("SMTP dial %s failed: %v", addr, err)
		res.Output = res.Error
		return res
	}
	if dl, ok := sendCtx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	implicitTLS := port == 465
	if implicitTLS {
		tlsConn, tlsErr := wrapImplicitSMTPTLS(sendCtx, conn, host, nil)
		if tlsErr != nil {
			_ = conn.Close()
			res.Success = false
			res.Error = fmt.Sprintf("SMTP TLS handshake failed: %v", tlsErr)
			res.Output = res.Error
			return res
		}
		conn = tlsConn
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

	if !implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
			if err := client.StartTLS(tlsCfg); err != nil {
				res.Success = false
				res.Error = fmt.Sprintf("SMTP STARTTLS failed: %v", err)
				res.Output = res.Error
				return res
			}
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
	_ = client.Quit() //nolint:errcheck // best-effort SMTP QUIT after DATA already succeeded; defer closes connection

	res.Success = true
	res.Output = fmt.Sprintf("SMTP sent to %s via %s", strings.Join(recipients, ","), addr)
	return res
}

func execExternalNotification(
	ctx context.Context,
	cfg externalExecConfig,
	defaultTimeout time.Duration,
	cmdName string,
	args []string,
	req domain.NotificationRequest,
	res domain.NotificationResult,
) domain.NotificationResult {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	execRes := executeExternal(execCtx, cfg, cmdName, args)

	if execRes.TimedOut {
		res.Success = false
		res.Error = fmt.Sprintf("external command timed out after %s", timeout)
		res.Output = res.Error
		return res
	}

	out := strings.TrimSpace(textenc.DecodeBytes(execRes.Stdout))
	errOut := strings.TrimSpace(textenc.DecodeBytes(execRes.Stderr))
	if out == "" {
		out = errOut
	} else if errOut != "" && execRes.Err != nil {
		out = out + ": " + errOut
	}

	if execRes.Err != nil {
		res.Success = false
		res.Error = execRes.Err.Error()
		if out != "" {
			res.Output = out
		} else {
			res.Output = execRes.Err.Error()
		}
		return res
	}

	res.Success = true
	if out == "" {
		out = fmt.Sprintf("executed %s", filepath.Base(execRes.ExecPath))
	}
	res.Output = out
	return res
}

func wrapImplicitSMTPTLS(ctx context.Context, conn net.Conn, host string, baseCfg *tls.Config) (*tls.Conn, error) {
	var tlsCfg *tls.Config
	if baseCfg != nil {
		tlsCfg = baseCfg.Clone()
	} else {
		tlsCfg = &tls.Config{}
	}
	if tlsCfg.ServerName == "" {
		tlsCfg.ServerName = host
	}
	if tlsCfg.MinVersion < tls.VersionTLS12 {
		tlsCfg.MinVersion = tls.VersionTLS12
	}
	tlsConn := tls.Client(conn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return tlsConn, nil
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
