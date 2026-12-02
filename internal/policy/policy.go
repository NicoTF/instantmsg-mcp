// Package policy implements the reloadable send policy: rules, volume limits,
// quiet hours and the read-only kill switch.
package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v3"
)

// Action is the decision applied to a write operation.
type Action string

const (
	// ActionAllow permits the operation.
	ActionAllow Action = "allow"
	// ActionDeny rejects the operation.
	ActionDeny Action = "deny"
	// ActionConfirm requires a human confirmation via MRTR.
	ActionConfirm Action = "confirm"
)

// Decision reasons are stable, machine-readable strings. They are returned to
// the agent in the structured tool error.
const (
	ReasonAllow          = "allow"
	ReasonRuleDeny       = "rule_deny"
	ReasonDefaultDeny    = "default_deny"
	ReasonRuleConfirm    = "rule_confirm"
	ReasonDefaultConfirm = "default_confirm"
	ReasonReadOnly       = "read_only"
	ReasonQuietHours     = "quiet_hours"
	ReasonReadDenied     = "default_read_deny"
)

const maxPolicyBytes = 1 << 20

// Defaults are the actions applied when no rule matches.
type Defaults struct {
	Read Action
	Send Action
}

// Match selects the calls a rule applies to. Empty fields match anything.
type Match struct {
	Account string
	Chat    string
	Kind    string
}

// Rule binds a match to a send action. Rules are evaluated in order and the
// first matching rule wins.
type Rule struct {
	Match Match
	Send  Action
}

// Window is a sliding rate-limit window.
type Window struct {
	Count int
	Every time.Duration
}

// Enabled reports whether the window is active.
func (w Window) Enabled() bool { return w.Count > 0 && w.Every > 0 }

// String renders the window for logs.
func (w Window) String() string {
	if !w.Enabled() {
		return "disabled"
	}
	return fmt.Sprintf("%d/%s", w.Count, w.Every)
}

// Limits configures the volume guardrails.
type Limits struct {
	PerChat Window
	Global  Window
	// NewRecipientsPerDay is nil when unrestricted, otherwise the maximum
	// number of chats that may receive their first message in a 24 hour window.
	NewRecipientsPerDay *int
}

// Enabled reports whether any limit is configured.
func (l Limits) Enabled() bool {
	return l.PerChat.Enabled() || l.Global.Enabled() || l.NewRecipientsPerDay != nil
}

// QuietHours is a local-time window in which sends are denied.
type QuietHours struct {
	start int // minutes since midnight
	end   int
	loc   *time.Location
	raw   string
}

// Active reports whether at is inside the quiet window.
func (q *QuietHours) Active(at time.Time) bool {
	if q == nil {
		return false
	}
	local := at.In(q.loc)
	minutes := local.Hour()*60 + local.Minute()
	if q.start < q.end {
		return minutes >= q.start && minutes < q.end
	}
	return minutes >= q.start || minutes < q.end
}

// String renders the window for logs.
func (q *QuietHours) String() string {
	if q == nil {
		return ""
	}
	return q.raw
}

// Snapshot is one immutable policy revision.
type Snapshot struct {
	Defaults   Defaults
	Rules      []Rule
	Limits     Limits
	QuietHours *QuietHours
	ReadOnly   bool

	source    string
	needsKind bool
}

// Default returns the built-in secure policy: reads allowed, sends denied.
func Default() *Snapshot {
	return &Snapshot{
		Defaults: Defaults{Read: ActionAllow, Send: ActionDeny},
		source:   "default",
	}
}

// Source is "default" or the file path the snapshot was loaded from.
func (s *Snapshot) Source() string {
	if s == nil {
		return "default"
	}
	return s.source
}

// NeedsKind reports whether rule matching depends on the chat kind.
func (s *Snapshot) NeedsKind() bool {
	return s != nil && s.needsKind
}

// HasConfirm reports whether the policy can require human confirmation.
func (s *Snapshot) HasConfirm() bool {
	if s == nil {
		return false
	}
	if s.Defaults.Send == ActionConfirm {
		return true
	}
	for _, rule := range s.Rules {
		if rule.Send == ActionConfirm {
			return true
		}
	}
	return false
}

// SendRequest is the context of a send policy evaluation.
type SendRequest struct {
	AccountID string
	ChatID    string
	Kind      string
	Now       time.Time
}

// Decision is the result of evaluating a policy.
type Decision struct {
	Action Action
	Reason string
	Rule   int
}

// DecideSend evaluates the send policy for req.
func (s *Snapshot) DecideSend(req SendRequest) Decision {
	if s == nil {
		s = Default()
	}
	if s.ReadOnly {
		return Decision{Action: ActionDeny, Reason: ReasonReadOnly, Rule: -1}
	}
	if s.QuietHours.Active(req.Now) {
		return Decision{Action: ActionDeny, Reason: ReasonQuietHours, Rule: -1}
	}
	for index, rule := range s.Rules {
		if rule.Match.matches(req) {
			return Decision{Action: rule.Send, Reason: ruleReason(rule.Send, false), Rule: index}
		}
	}
	return Decision{Action: s.Defaults.Send, Reason: ruleReason(s.Defaults.Send, true), Rule: -1}
}

// AllowRead evaluates the read policy. Rules only apply to sends.
func (s *Snapshot) AllowRead() Decision {
	if s == nil {
		return Decision{Action: ActionAllow, Reason: ReasonAllow, Rule: -1}
	}
	if s.Defaults.Read == ActionDeny {
		return Decision{Action: ActionDeny, Reason: ReasonReadDenied, Rule: -1}
	}
	return Decision{Action: ActionAllow, Reason: ReasonAllow, Rule: -1}
}

// Describe summarizes the policy for startup logs.
func (s *Snapshot) Describe() string {
	if s == nil {
		return "default"
	}
	return fmt.Sprintf("source=%s read=%s send=%s rules=%d read_only=%t quiet_hours=%q limits(chat=%s global=%s new_recipients=%v)",
		s.source, s.Defaults.Read, s.Defaults.Send, len(s.Rules), s.ReadOnly,
		s.QuietHours.String(), s.Limits.PerChat, s.Limits.Global, s.Limits.NewRecipientsPerDay)
}

func (m Match) matches(req SendRequest) bool {
	if m.Account != "" && m.Account != req.AccountID {
		return false
	}
	if m.Chat != "" && m.Chat != req.ChatID {
		return false
	}
	if m.Kind != "" && !strings.EqualFold(m.Kind, req.Kind) {
		return false
	}
	return true
}

func ruleReason(action Action, isDefault bool) string {
	switch action {
	case ActionDeny:
		if isDefault {
			return ReasonDefaultDeny
		}
		return ReasonRuleDeny
	case ActionConfirm:
		if isDefault {
			return ReasonDefaultConfirm
		}
		return ReasonRuleConfirm
	default:
		return ReasonAllow
	}
}

// rawConfig is the on-disk YAML representation.
type rawConfig struct {
	Defaults rawDefaults `yaml:"defaults"`
	Rules    []rawRule   `yaml:"rules"`
	Limits   rawLimits   `yaml:"limits"`
	Quiet    string      `yaml:"quiet_hours"`
	ReadOnly bool        `yaml:"read_only"`
}

type rawDefaults struct {
	Read string `yaml:"read"`
	Send string `yaml:"send"`
}

type rawRule struct {
	Match rawMatch `yaml:"match"`
	Send  string   `yaml:"send"`
}

type rawMatch struct {
	Account string `yaml:"account"`
	Chat    string `yaml:"chat"`
	Kind    string `yaml:"kind"`
}

type rawLimits struct {
	PerChat             string `yaml:"per_chat"`
	Global              string `yaml:"global"`
	NewRecipientsPerDay *int   `yaml:"new_recipients_per_day"`
}

// Parse decodes and validates a policy document. Unknown keys are rejected so a
// typo cannot silently disable a guardrail.
func Parse(data []byte) (*Snapshot, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var raw rawConfig
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("policy is empty")
		}
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("policy must contain a single YAML document")
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	return build(raw)
}

// LoadFile parses a policy file, bounding its size.
func LoadFile(path string) (*Snapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("policy file %q: %w", path, err)
	}
	if info.Size() > maxPolicyBytes {
		return nil, fmt.Errorf("policy file %q exceeds %d bytes", path, maxPolicyBytes)
	}
	data, err := os.ReadFile(path) //nolint:gosec // operator-supplied policy path
	if err != nil {
		return nil, fmt.Errorf("policy file %q: %w", path, err)
	}
	snapshot, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("policy file %q: %w", path, err)
	}
	snapshot.source = path
	return snapshot, nil
}

func build(raw rawConfig) (*Snapshot, error) {
	snapshot := Default()
	snapshot.source = "config"
	var err error

	readAction := ActionAllow
	if strings.TrimSpace(raw.Defaults.Read) != "" {
		readAction, err = parseAction(raw.Defaults.Read, false)
		if err != nil {
			return nil, fmt.Errorf("defaults.read: %w", err)
		}
	}
	sendAction := ActionDeny
	if strings.TrimSpace(raw.Defaults.Send) != "" {
		sendAction, err = parseAction(raw.Defaults.Send, true)
		if err != nil {
			return nil, fmt.Errorf("defaults.send: %w", err)
		}
	}
	snapshot.Defaults = Defaults{Read: readAction, Send: sendAction}

	for index, rawRule := range raw.Rules {
		match, err := buildMatch(rawRule.Match)
		if err != nil {
			return nil, fmt.Errorf("rules[%d].match: %w", index, err)
		}
		action, err := parseAction(rawRule.Send, true)
		if err != nil || strings.TrimSpace(rawRule.Send) == "" {
			return nil, fmt.Errorf("rules[%d].send: must be allow, deny or confirm", index)
		}
		if match.Kind != "" {
			snapshot.needsKind = true
		}
		snapshot.Rules = append(snapshot.Rules, Rule{Match: match, Send: action})
	}

	perChat, err := parseWindow(raw.Limits.PerChat)
	if err != nil {
		return nil, fmt.Errorf("limits.per_chat: %w", err)
	}
	global, err := parseWindow(raw.Limits.Global)
	if err != nil {
		return nil, fmt.Errorf("limits.global: %w", err)
	}
	if raw.Limits.NewRecipientsPerDay != nil && *raw.Limits.NewRecipientsPerDay < 0 {
		return nil, errors.New("limits.new_recipients_per_day: must be zero or positive")
	}
	snapshot.Limits = Limits{
		PerChat:             perChat,
		Global:              global,
		NewRecipientsPerDay: raw.Limits.NewRecipientsPerDay,
	}

	quiet, err := parseQuietHours(raw.Quiet)
	if err != nil {
		return nil, err
	}
	snapshot.QuietHours = quiet
	snapshot.ReadOnly = raw.ReadOnly
	return snapshot, nil
}

func parseAction(raw string, allowConfirm bool) (Action, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch Action(value) {
	case ActionAllow, ActionDeny:
		return Action(value), nil
	case ActionConfirm:
		if allowConfirm {
			return ActionConfirm, nil
		}
		return "", errors.New("confirm is not allowed here")
	case "":
		return "", errors.New("action is required")
	default:
		return "", fmt.Errorf("unknown action %q (want allow, deny or confirm)", raw)
	}
}

func buildMatch(raw rawMatch) (Match, error) {
	match := Match{
		Account: strings.TrimSpace(raw.Account),
		Chat:    strings.TrimSpace(raw.Chat),
		Kind:    strings.ToLower(strings.TrimSpace(raw.Kind)),
	}
	if match.Account == "" && match.Chat == "" && match.Kind == "" {
		return Match{}, errors.New("at least one of account, chat or kind is required")
	}
	if match.Account != "" {
		parts := strings.SplitN(match.Account, ":", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return Match{}, fmt.Errorf("account %q must be <connector>:<account>", match.Account)
		}
	}
	if match.Chat != "" {
		parts := strings.SplitN(match.Chat, ":", 3)
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return Match{}, fmt.Errorf("chat %q must be <connector>:<account>:<native id>", match.Chat)
		}
	}
	switch match.Kind {
	case "", "direct", "group", "channel":
	default:
		return Match{}, fmt.Errorf("kind %q must be direct, group or channel", raw.Kind)
	}
	return match, nil
}

var windowPattern = regexp.MustCompile(`(?i)^\s*([0-9]+)\s*/\s*(s|sec|second|seconds|m|min|minute|minutes|h|hour|hours|d|day|days)\s*$`)

func parseWindow(raw string) (Window, error) {
	if strings.TrimSpace(raw) == "" {
		return Window{}, nil
	}
	matches := windowPattern.FindStringSubmatch(raw)
	if matches == nil {
		return Window{}, fmt.Errorf("invalid window %q (want e.g. 10/min or 60/hour)", raw)
	}
	count, err := strconv.Atoi(matches[1])
	if err != nil || count < 1 {
		return Window{}, fmt.Errorf("invalid count in %q", raw)
	}
	unit := strings.ToLower(matches[2])
	var every time.Duration
	switch unit {
	case "s", "sec", "second", "seconds":
		every = time.Second
	case "m", "min", "minute", "minutes":
		every = time.Minute
	case "h", "hour", "hours":
		every = time.Hour
	case "d", "day", "days":
		every = 24 * time.Hour
	}
	return Window{Count: count, Every: every}, nil
}

var quietPattern = regexp.MustCompile(`^([0-9]{1,2}):([0-9]{2})-([0-9]{1,2}):([0-9]{2})(?:\s+(\S+))?$`)

func parseQuietHours(raw string) (*QuietHours, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	matches := quietPattern.FindStringSubmatch(raw)
	if matches == nil {
		return nil, fmt.Errorf("quiet_hours: invalid window %q (want e.g. \"23:00-07:00 Europe/Rome\")", raw)
	}
	start, err := parseClock(matches[1], matches[2])
	if err != nil {
		return nil, fmt.Errorf("quiet_hours: %w", err)
	}
	end, err := parseClock(matches[3], matches[4])
	if err != nil {
		return nil, fmt.Errorf("quiet_hours: %w", err)
	}
	if start == end {
		return nil, errors.New("quiet_hours: start and end must differ")
	}
	location := time.UTC
	if zone := matches[5]; zone != "" {
		loaded, err := time.LoadLocation(zone)
		if err != nil {
			return nil, fmt.Errorf("quiet_hours: unknown time zone %q", zone)
		}
		location = loaded
	}
	return &QuietHours{start: start, end: end, loc: location, raw: raw}, nil
}

func parseClock(hours, minutes string) (int, error) {
	hour, err := strconv.Atoi(hours)
	if err != nil || hour < 0 || hour > 23 {
		return 0, fmt.Errorf("invalid hour %q", hours)
	}
	minute, err := strconv.Atoi(minutes)
	if err != nil || minute < 0 || minute > 59 {
		return 0, fmt.Errorf("invalid minute %q", minutes)
	}
	return hour*60 + minute, nil
}
