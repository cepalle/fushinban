// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"container/list"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
)

// Supported safe declarative trigger actions.
const (
	ActionSetExitCode       = domain.TriggerActionSetExitCode
	ActionSetOutput         = domain.TriggerActionSetOutput
	ActionAddMetric         = domain.TriggerActionAddMetric
	ActionSetBusinessImpact = domain.TriggerActionSetBusinessImpact
)

type triggerCacheKey struct {
	name      string
	condition string
	action    string
	target    string
	value     string
	enabled   bool
}

const maxTriggerCacheSize = 256

type triggerLRUEntry struct {
	key triggerCacheKey
	val *CompiledTrigger
}

type triggerCache struct {
	mu    sync.Mutex
	cap   int
	order *list.List
	items map[triggerCacheKey]*list.Element
}

func newTriggerCache(capacity int) *triggerCache {
	return &triggerCache{
		cap:   capacity,
		order: list.New(),
		items: make(map[triggerCacheKey]*list.Element, capacity),
	}
}

func (c *triggerCache) getOrCompile(t domain.Trigger) *CompiledTrigger {
	key := triggerCacheKey{
		name:      t.Name,
		condition: t.Condition,
		action:    t.Action,
		target:    t.Target,
		value:     t.Value,
		enabled:   t.Enabled,
	}

	c.mu.Lock()
	if elem, ok := c.items[key]; ok {
		c.order.MoveToFront(elem)
		ct := elem.Value.(*triggerLRUEntry).val
		c.mu.Unlock()
		return ct
	}
	c.mu.Unlock()

	ct, err := Compile(t)
	if err != nil {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*triggerLRUEntry).val
	}
	elem := c.order.PushFront(&triggerLRUEntry{key: key, val: ct})
	c.items[key] = elem
	if c.order.Len() > c.cap {
		oldest := c.order.Back()
		if oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*triggerLRUEntry).key)
		}
	}
	return ct
}

func (c *triggerCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

var defaultTriggerCache = newTriggerCache(maxTriggerCacheSize)

// Compile pre-parses a declarative Trigger into a reusable CompiledTrigger.
func Compile(t domain.Trigger) (*CompiledTrigger, error) {
	cond, err := ParseCondition(t.Condition)
	if err != nil {
		return nil, fmt.Errorf("invalid condition %q: %w", t.Condition, err)
	}
	ct := &CompiledTrigger{
		Name:      t.Name,
		Enabled:   t.Enabled,
		Condition: cond,
		Action:    strings.ToLower(strings.TrimSpace(t.Action)),
	}
	switch ct.Action {
	case ActionSetExitCode:
		if code, err := strconv.Atoi(strings.TrimSpace(t.Value)); err == nil && code >= 0 && code <= 3 {
			ct.ExitCode = code
			ct.ExitCodeValid = true
		}
	case ActionSetOutput:
		ct.OutputTemplate = t.Value
		ct.HasOutputVar = strings.Contains(t.Value, "$OUTPUT$")
	case ActionAddMetric:
		if metrics, err := parseTriggerMetrics(t.Target, t.Value); err == nil {
			ct.AddMetrics = metrics
		}
	case ActionSetBusinessImpact:
		if bi, err := strconv.Atoi(strings.TrimSpace(t.Value)); err == nil &&
			bi >= int(domain.ImpactMinimal) && bi <= int(domain.ImpactCritical) {
			ct.BusinessImpact = domain.BusinessImpact(bi)
			ct.BIValid = true
		}
	}
	return ct, nil
}

// ValidAction reports whether action is a recognized safe trigger action.
func ValidAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case ActionSetExitCode, ActionSetOutput, ActionAddMetric, ActionSetBusinessImpact:
		return true
	default:
		return false
	}
}

// ValidateTrigger verifies condition syntax, action name, and action value.
func ValidateTrigger(t domain.Trigger) error {
	if strings.TrimSpace(t.Condition) == "" {
		return fmt.Errorf("missing condition")
	}
	if _, err := ParseCondition(t.Condition); err != nil {
		return fmt.Errorf("invalid condition %q: %w", t.Condition, err)
	}
	action := strings.ToLower(strings.TrimSpace(t.Action))
	switch action {
	case ActionSetExitCode:
		code, err := strconv.Atoi(strings.TrimSpace(t.Value))
		if err != nil || code < 0 || code > 3 {
			return fmt.Errorf("set_exit_code value %q must be an integer between 0 and 3", t.Value)
		}
	case ActionSetOutput:
		if strings.TrimSpace(t.Value) == "" {
			return fmt.Errorf("set_output requires non-empty value")
		}
	case ActionAddMetric:
		if _, err := parseTriggerMetrics(t.Target, t.Value); err != nil {
			return fmt.Errorf("invalid add_metric value %q: %w", t.Value, err)
		}
	case ActionSetBusinessImpact:
		bi, err := strconv.Atoi(strings.TrimSpace(t.Value))
		if err != nil || bi < int(domain.ImpactMinimal) || bi > int(domain.ImpactCritical) {
			return fmt.Errorf("set_business_impact value %q must be an integer between 0 and 5", t.Value)
		}
	default:
		return fmt.Errorf("unsupported action %q (expected set_exit_code, set_output, add_metric, or set_business_impact)", t.Action)
	}
	return nil
}

// Evaluate runs all enabled triggers in order against input by resolving
// compiled triggers through a bounded LRU cache and delegating directly to
// EvaluateCompiled. Callers on hot paths should prefer Compile + EvaluateCompiled.
func Evaluate(triggers []domain.Trigger, input EvalInput) EvalOutput {
	if len(triggers) == 0 {
		return EvaluateCompiled(nil, input)
	}
	var stackBuf [8]*CompiledTrigger
	compiled := stackBuf[:0]
	if len(triggers) > len(stackBuf) {
		compiled = make([]*CompiledTrigger, 0, len(triggers))
	}
	for _, t := range triggers {
		if !t.Enabled {
			continue
		}
		if ct := defaultTriggerCache.getOrCompile(t); ct != nil {
			compiled = append(compiled, ct)
		}
	}
	return EvaluateCompiled(compiled, input)
}

// EvaluateCompiled evaluates precompiled triggers directly without cache lookups.
func EvaluateCompiled(triggers []*CompiledTrigger, input EvalInput) EvalOutput {
	cur := input
	upperState := strings.ToUpper(strings.TrimSpace(cur.State))
	isHost := cur.ObjectType == domain.ObjectHost ||
		upperState == "UP" || upperState == "DOWN" || upperState == "UNREACHABLE"
	if upperState == "" {
		cur.State = deriveStateName(isHost, cur.ExitCode)
	} else {
		cur.State = upperState
	}

	out := EvalOutput{
		ExitCode:       cur.ExitCode,
		Output:         cur.Output,
		Perfdata:       input.Perfdata,
		BusinessImpact: cur.BusinessImpact,
	}
	perfCloned := false

	for _, ct := range triggers {
		if ct == nil || !ct.Enabled || ct.Condition == nil {
			continue
		}
		if !ct.Condition.Eval(cur) {
			continue
		}
		out.MatchedTriggers = append(out.MatchedTriggers, ct.Name)
		switch ct.Action {
		case ActionSetExitCode:
			if ct.ExitCodeValid {
				out.ExitCode = ct.ExitCode
				cur.ExitCode = ct.ExitCode
				cur.State = deriveStateName(isHost, ct.ExitCode)
			}
		case ActionSetOutput:
			replaced := ct.OutputTemplate
			if ct.HasOutputVar {
				replaced = strings.ReplaceAll(ct.OutputTemplate, "$OUTPUT$", out.Output)
			}
			out.Output = replaced
			cur.Output = replaced
		case ActionAddMetric:
			if len(ct.AddMetrics) > 0 {
				if !perfCloned {
					out.Perfdata = clonePerfMetrics(input.Perfdata)
					perfCloned = true
				}
				out.Perfdata = append(out.Perfdata, clonePerfMetrics(ct.AddMetrics)...)
				cur.Perfdata = out.Perfdata
			}
		case ActionSetBusinessImpact:
			if ct.BIValid {
				out.BusinessImpact = ct.BusinessImpact
				cur.BusinessImpact = ct.BusinessImpact
			}
		}
	}
	return out
}

func deriveStateName(isHost bool, exitCode int) string {
	if isHost {
		return domain.HostStateFromExitCode(exitCode).String()
	}
	return domain.ServiceStateFromExitCode(exitCode).String()
}

func clonePerfMetrics(in []domain.PerfMetric) []domain.PerfMetric {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.PerfMetric, len(in))
	for i, m := range in {
		cp := m
		if m.Warn != nil {
			v := *m.Warn
			cp.Warn = &v
		}
		if m.Crit != nil {
			v := *m.Crit
			cp.Crit = &v
		}
		if m.Min != nil {
			v := *m.Min
			cp.Min = &v
		}
		if m.Max != nil {
			v := *m.Max
			cp.Max = &v
		}
		out[i] = cp
	}
	return out
}

func parseTriggerMetrics(target, value string) ([]domain.PerfMetric, error) {
	val := strings.TrimSpace(value)
	if val == "" {
		return nil, fmt.Errorf("add_metric requires non-empty value")
	}
	raw := val
	if !strings.Contains(val, "=") && strings.TrimSpace(target) != "" {
		label := strings.TrimSpace(target)
		if strings.ContainsAny(label, " \t") && !strings.HasPrefix(label, "'") {
			label = "'" + strings.ReplaceAll(label, "'", "''") + "'"
		}
		raw = label + "=" + val
	}
	metrics, err := perfdata.Parse(raw)
	if err != nil {
		return nil, err
	}
	if len(metrics) == 0 {
		return nil, fmt.Errorf("no perfdata metrics parsed from %q", raw)
	}
	return metrics, nil
}
