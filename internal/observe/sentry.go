package observe

import (
	"container/list"
	"context"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
)

// ErrInvalidDSN is returned when the DSN setting does not parse. Its text
// names the setting and never the value.
var ErrInvalidDSN = errors.New("sentry: the DSN setting is not a valid Sentry DSN")

// SentryOptions configures error reporting.
type SentryOptions struct {
	// DSN turns reporting on. Empty creates no client and sends nothing, even
	// when SENTRY_DSN is set in the environment.
	DSN         string
	Environment string
	Release     string
	// Redact lists literal values that must not appear in any event text, such
	// as the token file path, the upstream base URL and the Access settings.
	Redact []string
	// TracesSampleRate is the fraction of requests sent as transactions with
	// their stages as child spans. Zero turns tracing off.
	TracesSampleRate float64
	// Transport carries the events. Nil means the SDK's HTTP transport. Tests
	// inject a fake here.
	Transport sentry.Transport
}

// Errors reports errors to Sentry. A nil *Errors is valid and reports nothing,
// which is the state when no DSN is configured.
type Errors struct {
	client *sentry.Client
	redact []string
	traces bool
	issues *issueLimiter

	// healthzMu guards healthzRun: the 5xx answers in a row on /healthz in
	// this process. Any answer below 500 sets it back to 0.
	healthzMu  sync.Mutex
	healthzRun int
}

// Issue bound: one issue key sends at most issueBound error events in any
// issueWindow, and at most maxIssues keys are tracked at once. The first
// failure of a key is always sent. Errors held back are counted, and the next
// event sent for that key carries the count in the suppressed_since_last tag.
const (
	issueBound  = 5
	issueWindow = time.Hour
	maxIssues   = 256
)

// issueLimiter applies the issue bound. Each tracked key keeps the send times
// that fall inside the window, so any issueWindow holds at most issueBound
// sends. Past maxIssues the least recently seen key is evicted.
type issueLimiter struct {
	mu    sync.Mutex
	now   func() time.Time
	order *list.List // front: most recently seen; values are *issue
	byKey map[string]*list.Element
}

type issue struct {
	key        string
	sent       []time.Time // send times inside the window, oldest first
	suppressed int         // errors held back since the last send
}

func newIssueLimiter(now func() time.Time) *issueLimiter {
	return &issueLimiter{now: now, order: list.New(), byKey: make(map[string]*list.Element)}
}

// admit reports whether an error with this key is sent now. When it is, it
// also returns how many errors with the key were held back since the last
// send.
func (l *issueLimiter) admit(key string) (send bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	el, ok := l.byKey[key]
	if ok {
		l.order.MoveToFront(el)
	} else {
		if l.order.Len() >= maxIssues {
			oldest := l.order.Back()
			l.order.Remove(oldest)
			delete(l.byKey, oldest.Value.(*issue).key)
		}
		el = l.order.PushFront(&issue{key: key})
		l.byKey[key] = el
	}
	is := el.Value.(*issue)
	inWindow := is.sent[:0]
	for _, t := range is.sent {
		if now.Sub(t) < issueWindow {
			inWindow = append(inWindow, t)
		}
	}
	is.sent = inWindow
	if len(is.sent) >= issueBound {
		is.suppressed++
		return false, 0
	}
	is.sent = append(is.sent, now)
	suppressed = is.suppressed
	is.suppressed = 0
	return true, suppressed
}

// NewErrors returns nil and no error when opts.DSN is empty. Otherwise it
// returns a reporter whose events are scrubbed before they leave the process:
// no request headers that carry credentials, no cookies, no query strings, no
// user identity, no breadcrumbs, and no token, JWT, email or configured
// literal in any text. Transactions get the same scrub, and their span names
// are fixed stage names, route templates and integer counts.
func NewErrors(opts SentryOptions) (*Errors, error) {
	return newErrors(opts, time.Now)
}

func newErrors(opts SentryOptions, now func() time.Time) (*Errors, error) {
	if opts.DSN == "" {
		return nil, nil
	}
	redact := nonEmpty(opts.Redact)
	rate := opts.TracesSampleRate
	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn:              opts.DSN,
		Environment:      opts.Environment,
		Release:          opts.Release,
		AttachStacktrace: true,
		SendDefaultPII:   false,
		EnableTracing:    rate > 0,
		TracesSampleRate: rate,
		Transport:        opts.Transport,
		BeforeSend: func(ev *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			return scrubEvent(ev, redact)
		},
		BeforeSendTransaction: func(ev *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			return scrubTransaction(ev, redact)
		},
		BeforeBreadcrumb: func(*sentry.Breadcrumb, *sentry.BreadcrumbHint) *sentry.Breadcrumb {
			return nil
		},
	})
	if err != nil {
		return nil, ErrInvalidDSN
	}
	return &Errors{client: client, redact: redact, traces: rate > 0, issues: newIssueLimiter(now)}, nil
}

// tracing reports whether requests are sent as transactions. A nil *Errors
// reports nothing, so it is false.
func (e *Errors) tracing() bool { return e != nil && e.traces }

// startTransaction opens the transaction of one request on a hub of its own,
// so it never touches the process-wide hub. The returned context carries the
// transaction for the request's stages.
func (e *Errors) startTransaction(ctx context.Context, name string) (context.Context, *sentry.Span) {
	hub := sentry.NewHub(e.client, sentry.NewScope())
	ctx = sentry.SetHubOnContext(ctx, hub)
	tx := sentry.StartTransaction(ctx, name,
		sentry.WithOpName("http.server"),
		sentry.WithTransactionSource(sentry.SourceRoute))
	return tx.Context(), tx
}

// issueKey names the issue an error belongs to: its tags and its message as
// they would be sent. Failures with the same route, class and text share a key
// whatever request caused them.
func (e *Errors) issueKey(err error, tags map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(tags[k])
		b.WriteByte(0)
	}
	b.WriteString(scrubText(err.Error(), e.redact))
	return b.String()
}

// CaptureError reports err with fixed tags, subject to the issue bound. r, when
// non-nil, adds the request shape, which scrubEvent then cleans. Nothing is sent
// when e is nil.
func (e *Errors) CaptureError(r *http.Request, err error, tags map[string]string) {
	if e == nil || err == nil {
		return
	}
	send, suppressed := e.issues.admit(e.issueKey(err, tags))
	if !send {
		return
	}
	scope := sentry.NewScope()
	for k, v := range tags {
		scope.SetTag(k, v)
	}
	if suppressed > 0 {
		scope.SetTag("suppressed_since_last", strconv.Itoa(suppressed))
	}
	if r != nil {
		scope.SetRequest(r)
	}
	e.client.CaptureException(err, &sentry.EventHint{}, scope)
}

// Flush waits up to timeout for queued events to be sent.
func (e *Errors) Flush(timeout time.Duration) {
	if e == nil {
		return
	}
	e.client.Flush(timeout)
}

var (
	jwtRE   = regexp.MustCompile(`eyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]*\.[A-Za-z0-9_-]*`)
	emailRE = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

const redacted = "[redacted]"

// knownMediaTypes are the Content-Type values the service answers with or
// accepts. Content-Type is client-controlled, and a pattern cannot tell a
// media type from a credential (application/<secret> matches any pattern), so
// the only accepted values are these.
var knownMediaTypes = map[string]bool{
	"application/json":  true,
	"text/event-stream": true,
}

// keptHeaders are the only request headers that may leave the process, and
// each has a check its value must pass. The list fails closed: a header not
// named here is dropped, and a named header whose value fails its check is
// dropped too. The checks are narrow on purpose. The request body is capped at
// 1 MiB, so Content-Length needs at most 7 digits; the protocol version is a
// date, too low in entropy to be a credential.
var (
	contentLengthRE   = regexp.MustCompile(`^[0-9]{1,7}$`)
	protocolVersionRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	keptHeaders       = map[string]func(string) bool{
		"content-length":       contentLengthRE.MatchString,
		"content-type":         func(v string) bool { return knownMediaTypes[v] },
		"mcp-protocol-version": protocolVersionRE.MatchString,
	}
)

// scrubEvent removes what must not leave the process and returns the event.
func scrubEvent(ev *sentry.Event, literals []string) *sentry.Event {
	ev.User = sentry.User{}
	ev.ServerName = ""
	ev.Breadcrumbs = nil
	ev.Extra = nil
	ev.Message = scrubText(ev.Message, literals)
	for i := range ev.Exception {
		ev.Exception[i].Value = scrubText(ev.Exception[i].Value, literals)
	}
	for k, v := range ev.Tags {
		ev.Tags[k] = scrubText(v, literals)
	}
	if req := ev.Request; req != nil {
		// Sentry copies request headers when SendDefaultPII is off. Only the
		// allowlisted ones are kept, and their keys and values still pass the
		// text rule.
		headers := make(map[string]string, len(req.Headers))
		for name, value := range req.Headers {
			check, ok := keptHeaders[strings.ToLower(name)]
			if !ok || !check(value) {
				continue
			}
			headers[name] = value
		}
		req.Headers = headers
		// Env (REMOTE_ADDR and similar) is client identity, not needed here.
		req.Env = nil
		// The URL is dropped, not trimmed: a path can carry anything a caller
		// sends, and the route is already a fixed tag on the event.
		req.URL = ""
		req.Cookies = ""
		req.QueryString = ""
		req.Data = ""
	}
	return ev
}

// scrubTransaction applies scrubEvent to a transaction and to each of its
// spans' names, tags and string data, which carry the same text rules.
func scrubTransaction(ev *sentry.Event, literals []string) *sentry.Event {
	extra := ev.Extra
	ev.Transaction = scrubText(ev.Transaction, literals)
	for _, span := range ev.Spans {
		span.Description = scrubText(span.Description, literals)
		for k, v := range span.Tags {
			span.Tags[k] = scrubText(v, literals)
		}
		for k, v := range span.Data {
			if s, ok := v.(string); ok {
				span.Data[k] = scrubText(s, literals)
			}
		}
	}
	ev = scrubEvent(ev, literals)
	ev.Extra = requestCounts(extra)
	return ev
}

// requestCountKeys are the transaction's own data keys: integers the request
// wrote, so they cannot carry a credential.
var requestCountKeys = map[string]bool{
	"http.response.status_code": true,
	"http.response.body.size":   true,
}

// requestCounts keeps the transaction's integer counts and drops every other
// key.
func requestCounts(extra map[string]any) map[string]any {
	out := make(map[string]any, len(requestCountKeys))
	for k, v := range extra {
		if _, ok := v.(int); ok && requestCountKeys[k] {
			out[k] = v
		}
	}
	return out
}

// scrubText replaces each configured literal, every JWT and every email
// address with a fixed marker.
func scrubText(s string, literals []string) string {
	for _, lit := range literals {
		s = strings.ReplaceAll(s, lit, redacted)
	}
	s = jwtRE.ReplaceAllString(s, redacted)
	return emailRE.ReplaceAllString(s, redacted)
}

func nonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
