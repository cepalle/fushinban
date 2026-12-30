// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	TLSMode  string // "", "opportunistic", "require", or "implicit"
}

func smtpConfigFromEnv() SMTPConfig {
	return SMTPConfig{
		Host:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_HOST")),
		Port:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_PORT")),
		From:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_FROM")),
		User:     strings.TrimSpace(os.Getenv("SHINKEN_SMTP_USER")),
		Password: strings.TrimSpace(os.Getenv("SHINKEN_SMTP_PASSWORD")),
		TLSMode:  strings.ToLower(strings.TrimSpace(os.Getenv("SHINKEN_SMTP_TLS_MODE"))),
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
		if !n.allowExternalSet {
			n.allowExternal = opts.AllowExternal
		}
		n.allowUnconfinedExternal = opts.AllowUnconfinedExternal
		if opts.AllowedPluginDir != "" {
			n.allowedDir = opts.AllowedPluginDir
			if !n.allowExternalSet {
				n.allowExternal = true
			}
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
			n.rebuildCachedEnvLocked()
		}
		if opts.Clock != nil {
			n.env.Clock = opts.Clock
		}
		if opts.SMTPConfig != nil {
			n.env.SMTPConfig = mergeSMTPConfig(n.env.SMTPConfig, *opts.SMTPConfig)
		}
		if opts.NetPolicy != nil {
			if n.env.HTTPClient != nil {
				n.env.HTTPClient.CloseIdleConnections()
			}
			n.env.Policy = *opts.NetPolicy
			n.env.HTTPClient = netguard.NewHTTPClient(n.env.Policy, n.webhookTimeout, false)
		} else if opts.WebhookTimeout > 0 {
			if n.env.HTTPClient != nil {
				n.env.HTTPClient.CloseIdleConnections()
			}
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
	if strings.TrimSpace(override.TLSMode) != "" {
		out.TLSMode = strings.ToLower(strings.TrimSpace(override.TLSMode))
	}
	return out
}

// WithNotifierAllowExternal enables or disables running external OS binaries in MultiNotifier.
func WithNotifierAllowExternal(allow bool) NotifierOption {
	return func(n *MultiNotifier) {
		n.allowExternal = allow
		n.allowExternalSet = true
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
		if !n.allowExternalSet {
			n.allowExternal = dir != ""
		}
	}
}

// WithNotifierNetPolicy configures the netguard.Policy enforced on webhook deliveries.
func WithNotifierNetPolicy(policy netguard.Policy) NotifierOption {
	return func(n *MultiNotifier) {
		if n.env.HTTPClient != nil {
			n.env.HTTPClient.CloseIdleConnections()
		}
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
		n.rebuildCachedEnvLocked()
	}
}

// MultiNotifier supports an extensible channel registry (log, webhook, SMTP, event-handler
// remediation, and custom registered channels) plus confined external commands.
type MultiNotifier struct {
	mu                      sync.RWMutex
	channels                map[string]ChannelFunc
	env                     NotifierEnv
	allowExternal           bool
	allowExternalSet        bool
	allowUnconfinedExternal bool
	allowedDir              string
	allowPowerShellBypass   bool
	extraEnv                []string
	cachedEnv               []string
	defaultTimeout          time.Duration
	webhookTimeout          time.Duration
}

func (n *MultiNotifier) rebuildCachedEnvLocked() {
	n.cachedEnv = sanitizedEnv(n.extraEnv...)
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
	if n.cachedEnv == nil {
		n.rebuildCachedEnvLocked()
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
	n.allowExternalSet = true
	return n
}

// WithAllowedPluginDir confines external command execution to binaries located inside dir.
func (n *MultiNotifier) WithAllowedPluginDir(dir string) *MultiNotifier {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.allowedDir = dir
	if !n.allowExternalSet {
		n.allowExternal = dir != ""
	}
	return n
}

// Send dispatches req.CommandArgs directly when provided, otherwise tokenizes
// req.CommandLine and dispatches the notification or event handler.
func (n *MultiNotifier) Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult {
	return n.SendWithEnv(ctx, req, nil)
}

// SendWithEnv dispatches req like Send while injecting safe per-call
// NAGIOS_* / SHINKEN_MACRO_* environment variables for external commands.
func (n *MultiNotifier) SendWithEnv(ctx context.Context, req domain.NotificationRequest, dynamicEnv []string) domain.NotificationResult {
	if len(req.CommandArgs) > 0 {
		return n.SendArgsWithEnv(ctx, req.CommandArgs, req, dynamicEnv)
	}
	tokens, err := macro.SplitCommandLine(req.CommandLine)
	if err != nil {
		now := n.Env().clockOrReal().Now()
		res := initNotificationResult(req, now)
		res.NotSent = true
		res.Error = fmt.Sprintf("invalid command line: %v", err)
		res.Output = res.Error
		return res
	}
	return n.SendArgsWithEnv(ctx, tokens, req, dynamicEnv)
}

// SendArgs dispatches a pre-tokenized notification or event-handler argv directly
// without re-splitting req.CommandLine.
func (n *MultiNotifier) SendArgs(ctx context.Context, argv []string, req domain.NotificationRequest) domain.NotificationResult {
	return n.SendArgsWithEnv(ctx, argv, req, nil)
}

// SendArgsWithEnv dispatches a pre-tokenized notification argv with safe per-call
// NAGIOS_* / SHINKEN_MACRO_* environment variables injected into external commands.
func (n *MultiNotifier) SendArgsWithEnv(ctx context.Context, argv []string, req domain.NotificationRequest, dynamicEnv []string) domain.NotificationResult {
	n.mu.RLock()
	env := n.env
	execCfg := externalExecConfig{
		AllowExternal:           n.allowExternal,
		AllowUnconfinedExternal: n.allowUnconfinedExternal,
		AllowedDir:              n.allowedDir,
		AllowPowerShellBypass:   n.allowPowerShellBypass,
		ExtraEnv:                append([]string(nil), n.extraEnv...),
		DynamicEnv:              dynamicEnv,
		CachedEnv:               n.cachedEnv,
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
		res.NotSent = true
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

func sanitizeLogField(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			changed = true
			continue
		}
		b.WriteRune(r)
	}
	if !changed {
		return s
	}
	return b.String()
}

func logAlertWith(logger *slog.Logger, req domain.NotificationRequest) {
	logger.Info("notification dispatched",
		"kind", sanitizeLogField(req.Kind),
		"type", sanitizeLogField(req.NotificationType),
		"object", sanitizeLogField(string(req.ObjectType)),
		"host", sanitizeLogField(req.HostName),
		"service", sanitizeLogField(req.ServiceDesc),
		"state", sanitizeLogField(req.State),
		"contact", sanitizeLogField(req.ContactName),
		"output", sanitizeLogField(req.Output),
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
		"kind", sanitizeLogField(req.Kind),
		"type", sanitizeLogField(req.NotificationType),
		"object", sanitizeLogField(string(req.ObjectType)),
		"host", sanitizeLogField(req.HostName),
		"service", sanitizeLogField(req.ServiceDesc),
		"state", sanitizeLogField(req.State),
		"command", sanitizeLogField(req.CommandName),
		"detail", sanitizeLogField(detail),
		"output", sanitizeLogField(req.Output),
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

type webhookOptions struct {
	headers map[string]string
	secret  string
}

func parseWebhookChannelArgs(name string, args []string) (rawURL string, opts webhookOptions, err error) {
	if len(args) == 0 {
		return "", opts, fmt.Errorf("%s URL missing", name)
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var hdrs multiStringFlag
	fs.Var(&hdrs, "header", "extra HTTP header 'Key: Value' (repeatable)")
	secret := fs.String("secret", "", "HMAC-SHA256 signing secret (sets X-Shinken-Signature-256)")
	urlFlag := fs.String("url", "", "webhook target URL")

	parseArgs := args
	if !strings.HasPrefix(args[0], "-") {
		rawURL = strings.TrimSpace(args[0])
		parseArgs = args[1:]
	}
	if err := fs.Parse(parseArgs); err != nil {
		return "", opts, fmt.Errorf("%s args: %v", name, err)
	}
	if rawURL == "" {
		rawURL = strings.TrimSpace(*urlFlag)
	}
	if rawURL == "" && fs.NArg() > 0 {
		rawURL = strings.TrimSpace(fs.Arg(0))
	}
	if rawURL == "" {
		return "", opts, fmt.Errorf("%s URL missing", name)
	}
	if len(hdrs) > 0 {
		opts.headers = make(map[string]string, len(hdrs))
		for _, h := range hdrs {
			k, v, ok := strings.Cut(h, ":")
			if !ok || strings.TrimSpace(k) == "" {
				return "", opts, fmt.Errorf("%s invalid --header format (expected Key: Value)", name)
			}
			opts.headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	opts.secret = strings.TrimSpace(*secret)
	return rawURL, opts, nil
}

func channelWebhook(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	rawURL, opts, err := parseWebhookChannelArgs("notify_webhook", args)
	if err != nil {
		msg := strings.Replace(err.Error(), "notify_webhook URL missing", "webhook URL missing", 1)
		return domain.NotificationResult{
			NotSent: true,
			Error:   msg,
			Output:  msg,
		}
	}
	return sendWebhookWithOptions(ctx, env, rawURL, req, opts)
}

func channelRemediateWebhook(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	rawURL, opts, err := parseWebhookChannelArgs("remediate_webhook", args)
	if err != nil {
		msg := strings.Replace(err.Error(), "remediate_webhook URL missing", "remediation webhook URL missing", 1)
		return domain.NotificationResult{
			NotSent: true,
			Error:   msg,
			Output:  msg,
		}
	}
	return sendWebhookWithOptions(ctx, env, rawURL, req, opts)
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

const webhookAttempts = 3

func sendWebhook(ctx context.Context, env NotifierEnv, rawURL string, req domain.NotificationRequest) domain.NotificationResult {
	return sendWebhookWithOptions(ctx, env, rawURL, req, webhookOptions{})
}

func sendWebhookWithOptions(ctx context.Context, env NotifierEnv, rawURL string, req domain.NotificationRequest, opts webhookOptions) domain.NotificationResult {
	res := domain.NotificationResult{NotSent: true}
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
		defer client.CloseIdleConnections()
	}

	for attempt := 1; ; attempt++ {
		status, notSent, err := postWebhookWithOptions(ctx, client, rawURL, body, opts)
		if err == nil {
			res.Success = true
			res.NotSent = false
			res.Output = fmt.Sprintf("webhook HTTP %d", status)
			return res
		}
		res.NotSent = notSent
		res.Error = sanitizeHTTPError(err)
		res.Output = res.Error
		transient := status == 0 || status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
		if !notSent || !transient || attempt == webhookAttempts || errors.Is(err, netguard.ErrBlockedAddress) {
			return res
		}
		select {
		case <-ctx.Done():
			return res
		case <-clk.After(time.Duration(attempt) * 150 * time.Millisecond):
		}
	}
}

// postWebhook sends body once. On failure, notSent tells whether the receiver is known not to
// have processed the request: no connection was made, or it answered that it refused it.
// Other 5xx answers and broken connections are ambiguous, the message may have gone through.
func postWebhook(ctx context.Context, client *http.Client, rawURL string, body []byte) (status int, notSent bool, err error) {
	return postWebhookWithOptions(ctx, client, rawURL, body, webhookOptions{})
}

func postWebhookWithOptions(ctx context.Context, client *http.Client, rawURL string, body []byte, opts webhookOptions) (status int, notSent bool, err error) {
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, rawURL, bytes.NewReader(body)) // #nosec G704 -- the URL comes from the configuration, and the dialer of client enforces the network policy
	if err != nil {
		return 0, true, err
	}
	// Do not add an Idempotency-Key header: net/http would then resend the request by itself
	// when the connection breaks, whether or not the receiver honors the key.
	req.Header.Set("Content-Type", "application/json")
	for k, v := range opts.headers {
		req.Header.Set(k, v)
	}
	if opts.secret != "" {
		mac := hmac.New(sha256.New, []byte(opts.secret))
		mac.Write(body)
		req.Header.Set("X-Shinken-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := client.Do(req) // #nosec G704 -- same as above
	if err != nil {
		return 0, !connected.Load(), err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, false, nil
	}
	refused := resp.StatusCode < 500 || resp.StatusCode == http.StatusServiceUnavailable
	return resp.StatusCode, refused, fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
}

func channelSMTP(ctx context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
	// Until the final dot is sent, the server must not deliver anything (RFC 5321 section 4.1.1.4).
	res := domain.NotificationResult{NotSent: true}
	fs := flag.NewFlagSet("notify_smtp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hostFlag := fs.String("H", "", "SMTP server host")
	portFlag := fs.String("p", "", "SMTP server port")
	fromFlag := fs.String("f", "", "sender email address")
	toFlag := fs.String("t", "", "recipient email address(es), comma-separated")
	subjFlag := fs.String("s", "", "email subject")
	userFlag := fs.String("u", "", "SMTP username")
	passFlag := fs.String("P", "", "SMTP password")
	authFlag := fs.String("A", "", "SMTP AUTH mechanism: PLAIN or LOGIN (default PLAIN)")
	htmlFlag := fs.Bool("html", false, "send multipart/alternative email with HTML body")
	tlsModeFlag := fs.String("tls-mode", "", "SMTP TLS mode: opportunistic, require, or implicit")
	if err := fs.Parse(args); err != nil {
		res.Error = fmt.Sprintf("notify_smtp args: %v", err)
		res.Output = res.Error
		return res
	}
	authMech := strings.ToUpper(strings.TrimSpace(*authFlag))
	if authMech != "" && authMech != "PLAIN" && authMech != "LOGIN" {
		res.Error = fmt.Sprintf("invalid SMTP auth mechanism %q (must be PLAIN or LOGIN)", *authFlag)
		res.Output = res.Error
		return res
	}

	host := firstNonEmpty(*hostFlag, env.SMTPConfig.Host)
	portStr := firstNonEmpty(*portFlag, env.SMTPConfig.Port, "25")
	from := sanitizeHeader(firstNonEmpty(*fromFlag, env.SMTPConfig.From, "shinken@localhost"))
	toRaw := firstNonEmpty(*toFlag, req.ContactEmail)
	user := firstNonEmpty(*userFlag, env.SMTPConfig.User)
	pass := firstNonEmpty(*passFlag, env.SMTPConfig.Password)
	tlsMode := strings.ToLower(firstNonEmpty(*tlsModeFlag, env.SMTPConfig.TLSMode))
	switch tlsMode {
	case "", "opportunistic", "require", "implicit":
	default:
		res.Error = fmt.Sprintf("invalid SMTP TLS mode %q (must be opportunistic, require, or implicit)", tlsMode)
		res.Output = res.Error
		return res
	}

	if host == "" {
		res.Error = "SMTP host missing (provide -H or SHINKEN_SMTP_HOST)"
		res.Output = res.Error
		return res
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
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
	var plainBuf bytes.Buffer
	fmt.Fprintf(&plainBuf, "Notification Type: %s\r\n", req.NotificationType)
	fmt.Fprintf(&plainBuf, "Host: %s\r\n", req.HostName)
	if req.ServiceDesc != "" {
		fmt.Fprintf(&plainBuf, "Service: %s\r\n", req.ServiceDesc)
	}
	fmt.Fprintf(&plainBuf, "State: %s\r\n", req.State)
	fmt.Fprintf(&plainBuf, "Output: %s\r\n", req.Output)
	if req.Author != "" {
		fmt.Fprintf(&plainBuf, "Author: %s\r\n", req.Author)
	}
	if req.Comment != "" {
		fmt.Fprintf(&plainBuf, "Comment: %s\r\n", req.Comment)
	}
	extraBody := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if extraBody != "" {
		fmt.Fprintf(&plainBuf, "\r\n%s\r\n", extraBody)
	}

	useHTML := *htmlFlag || strings.Contains(strings.ToLower(extraBody), "<html")
	var msg bytes.Buffer
	fmt.Fprintf(&msg, "From: %s\r\n", from)
	fmt.Fprintf(&msg, "To: %s\r\n", strings.Join(recipients, ", "))
	fmt.Fprintf(&msg, "Subject: %s\r\n", mime.QEncoding.Encode("UTF-8", textenc.SanitizeUTF8(subject)))
	fmt.Fprintf(&msg, "Date: %s\r\n", clk.Now().UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&msg, "MIME-Version: 1.0\r\n")
	if !useHTML {
		fmt.Fprintf(&msg, "Content-Type: text/plain; charset=UTF-8\r\n")
		fmt.Fprintf(&msg, "\r\n")
		msg.Write(plainBuf.Bytes())
	} else {
		var altBuf bytes.Buffer
		mw := multipart.NewWriter(&altBuf)
		fmt.Fprintf(&msg, "Content-Type: multipart/alternative; boundary=%q\r\n", mw.Boundary())
		fmt.Fprintf(&msg, "\r\n")
		if pPart, pErr := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=UTF-8"}}); pErr == nil {
			_, _ = pPart.Write(plainBuf.Bytes())
		}
		htmlBody := extraBody
		if !strings.Contains(strings.ToLower(extraBody), "<html") {
			var hb strings.Builder
			hb.WriteString("<!DOCTYPE html><html><body>")
			fmt.Fprintf(&hb, "<h3>%s</h3><ul>", html.EscapeString(subject))
			fmt.Fprintf(&hb, "<li><strong>Type:</strong> %s</li>", html.EscapeString(string(req.NotificationType)))
			fmt.Fprintf(&hb, "<li><strong>Host:</strong> %s</li>", html.EscapeString(req.HostName))
			if req.ServiceDesc != "" {
				fmt.Fprintf(&hb, "<li><strong>Service:</strong> %s</li>", html.EscapeString(req.ServiceDesc))
			}
			fmt.Fprintf(&hb, "<li><strong>State:</strong> %s</li>", html.EscapeString(req.State))
			fmt.Fprintf(&hb, "<li><strong>Output:</strong> %s</li>", html.EscapeString(req.Output))
			if req.Author != "" {
				fmt.Fprintf(&hb, "<li><strong>Author:</strong> %s</li>", html.EscapeString(req.Author))
			}
			if req.Comment != "" {
				fmt.Fprintf(&hb, "<li><strong>Comment:</strong> %s</li>", html.EscapeString(req.Comment))
			}
			hb.WriteString("</ul>")
			if extraBody != "" {
				fmt.Fprintf(&hb, "<pre>%s</pre>", html.EscapeString(extraBody))
			}
			hb.WriteString("</body></html>")
			htmlBody = hb.String()
		}
		if hPart, hErr := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/html; charset=UTF-8"}}); hErr == nil {
			_, _ = io.WriteString(hPart, htmlBody)
		}
		_ = mw.Close()
		msg.Write(altBuf.Bytes())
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
		res.Error = fmt.Sprintf("SMTP dial %s failed: %v", addr, err)
		res.Output = res.Error
		return res
	}
	if dl, ok := sendCtx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	if tlsMode == "" {
		if port == 465 {
			tlsMode = "implicit"
		} else if user != "" && !isLoopbackHost(host) {
			tlsMode = "require"
		} else {
			tlsMode = "opportunistic"
		}
	}
	implicitTLS := tlsMode == "implicit"
	requireTLS := tlsMode == "require"
	if implicitTLS {
		tlsConn, tlsErr := wrapImplicitSMTPTLS(sendCtx, conn, host, nil)
		if tlsErr != nil {
			_ = conn.Close()
			res.Error = fmt.Sprintf("SMTP TLS handshake failed: %v", tlsErr)
			res.Output = res.Error
			return res
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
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
				res.Error = fmt.Sprintf("SMTP STARTTLS failed: %v", err)
				res.Output = res.Error
				return res
			}
		} else if requireTLS {
			res.Error = fmt.Sprintf("SMTP server %s does not advertise STARTTLS (required by TLS policy)", addr)
			res.Output = res.Error
			return res
		}
	}

	if user != "" {
		if ok, _ := client.Extension("AUTH"); ok {
			var auth smtp.Auth
			if authMech == "LOGIN" {
				auth = smtpLoginAuth{username: user, password: pass}
			} else {
				auth = smtp.PlainAuth("", user, pass, host)
			}
			if err := client.Auth(auth); err != nil {
				res.Error = fmt.Sprintf("SMTP auth failed: %v", err)
				res.Output = res.Error
				return res
			}
		}
	}

	if err := client.Mail(from); err != nil {
		res.Error = fmt.Sprintf("SMTP MAIL FROM failed: %v", err)
		res.Output = res.Error
		return res
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			res.Error = fmt.Sprintf("SMTP RCPT TO %q failed: %v", rcpt, err)
			res.Output = res.Error
			return res
		}
	}
	w, err := client.Data()
	if err != nil {
		res.Error = fmt.Sprintf("SMTP DATA failed: %v", err)
		res.Output = res.Error
		return res
	}
	if _, err := w.Write(msg.Bytes()); err != nil {
		// Closing w would send the final dot and deliver a truncated message.
		res.Error = fmt.Sprintf("SMTP write body failed: %v", err)
		res.Output = res.Error
		return res
	}
	if err := w.Close(); err != nil {
		// A reply means the server refused the message. No reply means nobody knows.
		var reply *textproto.Error
		res.NotSent = errors.As(err, &reply)
		res.Error = fmt.Sprintf("SMTP finish DATA failed: %v", err)
		res.Output = res.Error
		return res
	}
	_ = client.Quit() //nolint:errcheck // best-effort SMTP QUIT after DATA already succeeded; defer closes connection

	res.Success = true
	res.NotSent = false
	res.Output = fmt.Sprintf("SMTP sent to %s via %s", strings.Join(recipients, ","), addr)
	return res
}

// exitTempFail is EX_TEMPFAIL from sysexits.h: the only exit code by which an external command
// says that nothing was sent and that it is worth trying again.
const exitTempFail = 75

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
		res.NotSent = !execRes.Started || execRes.ExitCode == exitTempFail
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

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.Unmap().IsLoopback()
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

type smtpLoginAuth struct {
	username string
	password string
}

func (a smtpLoginAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (a smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "username"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "password"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected SMTP LOGIN prompt %q", string(fromServer))
	}
}
