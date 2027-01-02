// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type fieldReader interface {
	field(name string) any
}

// stringFieldReader is optionally implemented by typed row views so string
// comparisons avoid boxing a 16-byte string header into an any interface per row.
type stringFieldReader interface {
	stringField(name string) (string, bool)
}

type mapRow map[string]any

func (m mapRow) field(name string) any { return m[name] }

type filterNode interface {
	match(rec map[string]any) bool
	matchReader(r fieldReader) bool
	label() string
}

type leafFilter struct {
	field           string
	op              string
	value           string
	re              *regexp.Regexp
	wantFloat       float64
	hasFloat        bool
	wantInt         int64
	hasCanonicalInt bool
}

func (f leafFilter) match(rec map[string]any) bool {
	return matchLeafValue(rec[f.field], &f)
}

func (f leafFilter) matchReader(r fieldReader) bool {
	if sr, ok := r.(stringFieldReader); ok && f.op != "<" && f.op != "<=" && f.op != ">" && f.op != ">=" {
		if s, isStr := sr.stringField(f.field); isStr {
			switch f.op {
			case "=", "==", "=~":
				return strings.EqualFold(s, f.value)
			case "!=", "!=~":
				return !strings.EqualFold(s, f.value)
			case "~", "~~":
				return f.re != nil && f.re.MatchString(s)
			case "!~", "!~~":
				return f.re != nil && !f.re.MatchString(s)
			default:
				return false
			}
		}
	}
	return matchLeafValue(r.field(f.field), &f)
}

func (f leafFilter) label() string {
	return fmt.Sprintf("%s %s %s", f.field, f.op, f.value)
}

type compoundFilter struct {
	op    string // "and" | "or"
	nodes []filterNode
}

func (c compoundFilter) match(rec map[string]any) bool {
	return c.matchReader(mapRow(rec))
}

func (c compoundFilter) matchReader(r fieldReader) bool {
	if len(c.nodes) == 0 {
		return true
	}
	if c.op == "or" {
		for _, n := range c.nodes {
			if n.matchReader(r) {
				return true
			}
		}
		return false
	}
	for _, n := range c.nodes {
		if !n.matchReader(r) {
			return false
		}
	}
	return true
}

func (c compoundFilter) label() string {
	parts := make([]string, len(c.nodes))
	for i, n := range c.nodes {
		parts[i] = n.label()
	}
	return "(" + strings.Join(parts, " "+strings.ToUpper(c.op)+" ") + ")"
}

type notFilter struct {
	node filterNode
}

func (n notFilter) match(rec map[string]any) bool {
	return !n.node.match(rec)
}

func (n notFilter) matchReader(r fieldReader) bool {
	return !n.node.matchReader(r)
}

func (n notFilter) label() string {
	return "NOT (" + n.node.label() + ")"
}

func validateFilterFields(table string, schema map[string]bool, nodes []filterNode) error {
	for _, n := range nodes {
		switch v := n.(type) {
		case leafFilter:
			if !schema[v.field] {
				return badQuery("unknown filter column %q for table %q", v.field, table)
			}
		case compoundFilter:
			if err := validateFilterFields(table, schema, v.nodes); err != nil {
				return err
			}
		case notFilter:
			if err := validateFilterFields(table, schema, []filterNode{v.node}); err != nil {
				return err
			}
		}
	}
	return nil
}

func isTruthyFilterValue(v string) bool {
	return v == "1" || strings.EqualFold(v, "true")
}

func isFalsyFilterValue(v string) bool {
	return v == "0" || strings.EqualFold(v, "false")
}

func matchLeafValue(actual any, f *leafFilter) bool {
	if list, ok := actual.([]string); ok {
		return matchStringSlice(list, f.op, f.value, f.re)
	}
	op := f.op
	if op == "<" || op == "<=" || op == ">" || op == ">=" {
		if !f.hasFloat || math.IsNaN(f.wantFloat) {
			return false
		}
		if af, okF := actual.(float64); okF && math.IsNaN(af) {
			return false
		}
		c, ok := compareNumericValues(actual, f.wantFloat)
		if !ok {
			return false
		}
		switch op {
		case "<":
			return c < 0
		case "<=":
			return c <= 0
		case ">":
			return c > 0
		case ">=":
			return c >= 0
		}
	}
	if f.hasCanonicalInt && (op == "=" || op == "==" || op == "=~" || op == "!=" || op == "!=~") {
		switch av := actual.(type) {
		case int:
			eq := int64(av) == f.wantInt
			if op[0] == '!' {
				return !eq
			}
			return eq
		case int64:
			eq := av == f.wantInt
			if op[0] == '!' {
				return !eq
			}
			return eq
		}
	}
	return matchValue(actual, op, f.value, f.re)
}

func matchValue(actual any, op, want string, re *regexp.Regexp) bool {
	if list, ok := actual.([]string); ok {
		return matchStringSlice(list, op, want, re)
	}
	if op == "<" || op == "<=" || op == ">" || op == ">=" {
		wf, errW := strconv.ParseFloat(want, 64)
		if errW != nil {
			return false
		}
		c, ok := compareNumericValues(actual, wf)
		if !ok {
			return false
		}
		if math.IsNaN(wf) {
			return false
		}
		if af, okF := actual.(float64); okF && math.IsNaN(af) {
			return false
		}
		switch op {
		case "<":
			return c < 0
		case "<=":
			return c <= 0
		case ">":
			return c > 0
		case ">=":
			return c >= 0
		}
	}

	actStr := toStringFast(actual)
	switch op {
	case "=", "==", "=~":
		return strings.EqualFold(actStr, want)
	case "!=", "!=~":
		return !strings.EqualFold(actStr, want)
	case "~", "~~":
		return re != nil && re.MatchString(actStr)
	case "!~", "!~~":
		return re != nil && !re.MatchString(actStr)
	}
	return false
}

func compareFoldASCII(a, b string) int {
	na, nb := len(a), len(b)
	n := min(na, nb)
	for i := range n {
		ca, cb := a[i], b[i]
		if ca >= 0x80 || cb >= 0x80 {
			al := strings.ToLower(a)
			bl := strings.ToLower(b)
			if c := cmp.Compare(al, bl); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			if ca < cb {
				return -1
			}
			return 1
		}
	}
	if na != nb {
		if na < nb {
			return -1
		}
		return 1
	}
	return cmp.Compare(a, b)
}

func sortRecords(records []map[string]any, sorts []sortSpec) {
	slices.SortStableFunc(records, func(a, b map[string]any) int {
		for _, sp := range sorts {
			c := compareSortValues(a[sp.column], b[sp.column])
			if c == 0 {
				continue
			}
			if sp.desc {
				return -c
			}
			return c
		}
		return 0
	})
}

func compareSortValues(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if c, ok := compareNumericValues(a, b); ok {
		return c
	}
	return compareFoldASCII(toStringFast(a), toStringFast(b))
}

type numKind uint8

const (
	numNone numKind = iota
	numInt64
	numUint64
	numFloat64
	numTime
)

type sortNum struct {
	kind numKind
	i64  int64
	u64  uint64
	f64  float64
	t    time.Time
}

func asSortNum(v any) sortNum {
	switch x := v.(type) {
	case int:
		return sortNum{kind: numInt64, i64: int64(x)}
	case int64:
		return sortNum{kind: numInt64, i64: x}
	case uint64:
		return sortNum{kind: numUint64, u64: x}
	case float64:
		return sortNum{kind: numFloat64, f64: x}
	case time.Time:
		if x.IsZero() {
			return sortNum{kind: numInt64, i64: 0}
		}
		return sortNum{kind: numTime, t: x}
	default:
		return sortNum{}
	}
}

// compareNumericValues compares int/int64/uint64/float64/time.Time values
// without losing precision through float64 conversion on 64-bit integers or timestamps.
func compareNumericValues(a, b any) (int, bool) {
	na := asSortNum(a)
	if na.kind == numNone {
		return 0, false
	}
	nb := asSortNum(b)
	if nb.kind == numNone {
		return 0, false
	}
	switch na.kind {
	case numNone:
		return 0, false
	case numInt64:
		switch nb.kind {
		case numNone:
			return 0, false
		case numInt64:
			return cmp.Compare(na.i64, nb.i64), true
		case numUint64:
			if na.i64 < 0 {
				return -1, true
			}
			return cmp.Compare(uint64(na.i64), nb.u64), true
		case numFloat64:
			return compareInt64Float64(na.i64, nb.f64), true
		case numTime:
			return -compareTimeInt64(nb.t, na.i64), true
		}
	case numUint64:
		switch nb.kind {
		case numNone:
			return 0, false
		case numInt64:
			if nb.i64 < 0 {
				return 1, true
			}
			return cmp.Compare(na.u64, uint64(nb.i64)), true
		case numUint64:
			return cmp.Compare(na.u64, nb.u64), true
		case numFloat64:
			return compareUint64Float64(na.u64, nb.f64), true
		case numTime:
			return -compareTimeUint64(nb.t, na.u64), true
		}
	case numFloat64:
		switch nb.kind {
		case numNone:
			return 0, false
		case numInt64:
			return -compareInt64Float64(nb.i64, na.f64), true
		case numUint64:
			return -compareUint64Float64(nb.u64, na.f64), true
		case numFloat64:
			if math.IsNaN(na.f64) || math.IsNaN(nb.f64) {
				return 0, true
			}
			return cmp.Compare(na.f64, nb.f64), true
		case numTime:
			return -compareTimeFloat64(nb.t, na.f64), true
		}
	case numTime:
		switch nb.kind {
		case numNone:
			return 0, false
		case numInt64:
			return compareTimeInt64(na.t, nb.i64), true
		case numUint64:
			return compareTimeUint64(na.t, nb.u64), true
		case numFloat64:
			return compareTimeFloat64(na.t, nb.f64), true
		case numTime:
			return na.t.Compare(nb.t), true
		}
	}
	return 0, false
}

func compareInt64Float64(i int64, f float64) int {
	if math.IsNaN(f) {
		return 0
	}
	const maxExact = float64(1 << 63) // 2^63 is exact in IEEE-754 float64
	if f < -maxExact {
		return 1
	}
	if f >= maxExact {
		return -1
	}
	trunc := math.Trunc(f)
	ti := int64(trunc)
	if i < ti {
		return -1
	}
	if i > ti {
		return 1
	}
	if frac := f - trunc; frac > 0 {
		return -1
	} else if frac < 0 {
		return 1
	}
	return 0
}

func compareUint64Float64(u uint64, f float64) int {
	if math.IsNaN(f) {
		return 0
	}
	if f < 0 {
		return 1
	}
	const maxExact = float64(1 << 64) // 2^64 is exact in IEEE-754 float64
	if f >= maxExact {
		return -1
	}
	trunc := math.Trunc(f)
	tu := uint64(trunc)
	if u < tu {
		return -1
	}
	if u > tu {
		return 1
	}
	if f-trunc > 0 {
		return -1
	}
	return 0
}

func compareTimeInt64(t time.Time, unixSec int64) int {
	return cmp.Compare(t.Unix(), unixSec)
}

func compareTimeUint64(t time.Time, unixSec uint64) int {
	tSec := t.Unix()
	if tSec < 0 {
		return -1
	}
	return cmp.Compare(uint64(tSec), unixSec)
}

func compareTimeFloat64(t time.Time, unixSec float64) int {
	return compareInt64Float64(t.Unix(), unixSec)
}

func toStringFast(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case time.Time:
		if x.IsZero() {
			return ""
		}
		return strconv.FormatInt(x.Unix(), 10)
	case []string:
		return strings.Join(x, ",")
	case map[string]string:
		return formatCustomVarsSorted(x, ",")
	default:
		return fmt.Sprintf("%v", v)
	}
}

func matchStringSlice(list []string, op, want string, re *regexp.Regexp) bool {
	containsFold := func() bool {
		if want == "" {
			return len(list) == 0
		}
		for _, item := range list {
			if strings.EqualFold(item, want) {
				return true
			}
		}
		return false
	}
	switch op {
	case "=", "==", "=~", ">=":
		return containsFold()
	case "!=", "!=~":
		return !containsFold()
	case "~", "~~":
		if re == nil {
			return false
		}
		if slices.ContainsFunc(list, re.MatchString) {
			return true
		}
		return re.MatchString(strings.Join(list, ","))
	case "!~", "!~~":
		if re == nil {
			return false
		}
		if slices.ContainsFunc(list, re.MatchString) {
			return false
		}
		return !re.MatchString(strings.Join(list, ","))
	default:
		return false
	}
}

func formatCustomVarsSorted(m map[string]string, sep string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	return strings.Join(parts, sep)
}

func formatCSVCell(v any) string {
	return formatCSVCellWithSep(v, ";")
}

func formatCSVCellWithSep(v any, listSep string) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint64:
		return strconv.FormatUint(val, 10)
	case float64:
		return strconv.FormatFloat(val, 'g', -1, 64)
	case []string:
		return strings.Join(val, listSep)
	case map[string]string:
		return formatCustomVarsSorted(val, listSep)
	case time.Time:
		if val.IsZero() {
			return ""
		}
		return val.UTC().Format(time.RFC3339)
	case *time.Time:
		if val == nil || val.IsZero() {
			return ""
		}
		return val.UTC().Format(time.RFC3339)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func formatCSVCellWithCustomSeps(v any, datasetSep, fieldSep, listSep byte) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case []string:
		parts := make([]string, len(val))
		for i, item := range val {
			parts[i] = sanitizeSepText(item, datasetSep, fieldSep, listSep)
		}
		return strings.Join(parts, string(listSep))
	case map[string]string:
		if len(val) == 0 {
			return ""
		}
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			sk := sanitizeSepText(k, datasetSep, fieldSep, listSep)
			sv := sanitizeSepText(val[k], datasetSep, fieldSep, listSep)
			parts[i] = sk + "=" + sv
		}
		return strings.Join(parts, string(listSep))
	default:
		return sanitizeSepText(formatCSVCellWithSep(v, string(listSep)), datasetSep, fieldSep)
	}
}

// sanitizeSepText prevents delimiter/row injection in custom-separator CSV wire
// responses by replacing active separator bytes with a safe non-separator byte.
func sanitizeSepText(s string, seps ...byte) string {
	needsReplace := false
	for i := 0; i < len(s); i++ {
		if slices.Contains(seps, s[i]) {
			needsReplace = true
		}
		if needsReplace {
			break
		}
	}
	if !needsReplace {
		return s
	}
	repl := byte(' ')
	if slices.Contains(seps, ' ') {
		repl = '_'
	}
	b := []byte(s)
	for i := range b {
		if slices.Contains(seps, b[i]) {
			b[i] = repl
		}
	}
	return string(b)
}
