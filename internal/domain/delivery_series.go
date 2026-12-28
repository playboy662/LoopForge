package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// DeliverySeries belongs to the reviewed criterion. The planner supplies only
// gestures and locators, never the list of reads or their expected outcomes.
type DeliverySeries struct {
	CodePath    string          `json:"codePath,omitempty"`
	SuccessCode *int            `json:"successCode,omitempty"`
	IDField     string          `json:"idField"`
	RowsPath    string          `json:"rowsPath"`
	CountPath   string          `json:"countPath"`
	SuccessPath string          `json:"successPath,omitempty"`
	Key         string          `json:"key"`
	Query       string          `json:"query"`
	Empty       string          `json:"empty"`
	Checks      []DeliveryCheck `json:"checks"`
}

type DeliveryCheck struct {
	ConfirmText string            `json:"confirmText,omitempty"`
	BodyKey     bool              `json:"bodyKey,omitempty"`
	Status      int               `json:"status,omitempty"`
	Method      string            `json:"method"`
	Control     string            `json:"control"`
	Read        string            `json:"read"`
	Row         map[string]string `json:"row"`
}

var seriesField = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
var seriesPath = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)
var seriesDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var seriesPlaceholder = regexp.MustCompile(`\{[A-Za-z][A-Za-z0-9_]*\}`)

// Confirmation renders only the reviewed row. The planner cannot choose the
// field order, labels, or literal fragments adjoining an identifier.
func (x DeliveryCheck) Confirmation(key string) string {
	if x.Method != "CANCEL" && x.Method != "DELETE" {
		return ""
	}
	format := x.ConfirmText
	if format == "" && len(x.Row) == 2 && len(strings.Fields(x.Row[key])) == 1 {
		for k, v := range x.Row {
			if k != key {
				return x.Row[key] + " " + v
			}
		}
	}
	if len(format) > 1024 || strings.TrimSpace(format) != format || strings.ContainsAny(format, "\r\n\t") {
		return ""
	}
	const boundary = " :：=,，、;；!?！？。()（）[]【】「」“”\"'"
	seen := map[string]bool{}
	var out strings.Builder
	pos := 0
	for _, m := range seriesPlaceholder.FindAllStringIndex(format, -1) {
		k := format[m[0]+1 : m[1]-1]
		left, right := format[:m[0]], format[m[1]:]
		if seen[k] || x.Row[k] == "" || strings.ContainsAny(format[pos:m[0]], "{}") ||
			left != "" && strings.TrimRight(left, boundary) == left ||
			right != "" && strings.TrimLeft(right, boundary) == right {
			return ""
		}
		seen[k] = true
		out.WriteString(format[pos:m[0]])
		out.WriteString(x.Row[k])
		pos = m[1]
	}
	if len(seen) != len(x.Row) || strings.ContainsAny(format[pos:], "{}") {
		return ""
	}
	out.WriteString(format[pos:])
	return out.String()
}

func (c DeliveryCriterion) validSeries() bool {
	s := c.Series
	if c.Mode != "restart" || c.Response != "" || !seriesField.MatchString(s.Key) || strings.TrimSpace(s.Query) == "" || strings.TrimSpace(s.Empty) == "" || len(s.Checks) < 2 || len(s.Checks) > 12 {
		return false
	}
	if (s.CodePath == "") != (s.SuccessCode == nil) {
		return false
	}
	if !seriesField.MatchString(s.IDField) || (s.RowsPath == "") != (s.CountPath == "") || s.RowsPath != "" && s.RowsPath == s.CountPath {
		return false
	}
	for _, path := range []string{s.RowsPath, s.CountPath, s.SuccessPath, s.CodePath} {
		if path == "" {
			continue
		}
		for _, field := range strings.Split(path, ".") {
			if !seriesField.MatchString(field) {
				return false
			}
		}
	}
	seen := map[string]bool{}
	anchor := false
	lastControl := ""
	for i, x := range s.Checks {
		key := x.Row[s.Key]
		u, err := url.ParseRequestURI(x.Read)
		if err != nil || !seriesPath.MatchString(u.EscapedPath()) || u.IsAbs() || u.Host != "" || len(x.Read) > 1024 || strings.TrimSpace(key) == "" || seen[key] || strings.TrimSpace(x.Control) == "" || len(x.Row) < 2 || len(x.Row) > 12 {
			return false
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil || q.Get(s.Key) != key {
			return false
		}
		for name, vals := range q {
			if len(vals) != 1 || name != s.Key && (name != "page" && name != "pageSize" || strings.Trim(vals[0], "0123456789") != "" || vals[0] == "") {
				return false
			}
		}
		seen[key] = true
		for k, v := range x.Row {
			if !seriesField.MatchString(k) || strings.TrimSpace(v) == "" || len(v) > 512 {
				return false
			}
			if k != s.Key && v == c.Expected && (x.Method == "POST" || x.Method == "PUT" || x.Method == "PATCH") {
				anchor = true
			}
		}
		if i > 0 && !sameFields(x.Row, s.Checks[0].Row) {
			return false
		}
		if x.Method != "GET" {
			lastControl = x.Control
		}
		if x.BodyKey && (x.Method != "PUT" && x.Method != "PATCH" && x.Method != "DELETE" || s.IDField != s.Key) {
			return false
		}
		if x.Method == "CANCEL" || x.Method == "DELETE" {
			if x.Confirmation(s.Key) == "" {
				return false
			}
		} else if x.ConfirmText != "" {
			return false
		}
		switch x.Method {
		case "POST", "PUT", "PATCH", "DELETE":
			if x.Status < 200 || x.Status >= 300 {
				return false
			}
		case "GET":
			if x.Control != s.Query || x.Status != 200 {
				return false
			}
		case "CANCEL":
			if x.Status != 0 {
				return false
			}
		default:
			return false
		}
	}
	return anchor && lastControl == c.Control
}

func sameFields(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if b[k] == "" {
			return false
		}
	}
	return true
}

// The same locators are used for every read, including after the restart.
type DeliveryQuery struct {
	Input  string            `json:"input"`
	Button string            `json:"button"`
	Rows   string            `json:"rows"`
	Cells  map[string]string `json:"cells"`
	Empty  string            `json:"empty"`
}

type DeliveryGesture struct {
	Op       string `json:"op"`
	Selector string `json:"selector"`
	Value    string `json:"value,omitempty"`
}
type DeliveryOperation struct {
	Confirm string            `json:"confirm,omitempty"`
	Key     string            `json:"key"`
	Actions []DeliveryGesture `json:"actions"`
}

func (c DeliveryCriterion) SeriesPlan(raw json.RawMessage, query *DeliveryQuery) ([]DeliveryOperation, bool) {
	var ops []DeliveryOperation
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if c.Series == nil || !c.Valid() || query == nil || !json.Valid(raw) || d.Decode(&ops) != nil || len(ops) != len(c.Series.Checks) || !sameFields(c.Series.Checks[0].Row, query.Cells) {
		return nil, false
	}
	validSelector := func(v string) bool { return strings.TrimSpace(v) != "" && len(v) <= 240 && !strings.Contains(v, ">>") }
	for _, v := range []string{query.Input, query.Button, query.Rows, query.Empty} {
		if !validSelector(v) {
			return nil, false
		}
	}
	for _, v := range query.Cells {
		if !validSelector(v) {
			return nil, false
		}
	}
	var inputs []string
	for i, op := range ops {
		x := c.Series.Checks[i]
		if op.Key != x.Row[c.Series.Key] || op.Actions == nil {
			return nil, false
		}
		if x.Method == "GET" {
			if len(op.Actions) > 0 || op.Confirm != "" {
				return nil, false
			}
			continue
		}
		if len(op.Actions) == 0 || len(op.Actions) > 50 || op.Actions[len(op.Actions)-1].Op != "click" {
			return nil, false
		}
		if (x.Method == "CANCEL" || x.Method == "DELETE") != (op.Confirm != "") || op.Confirm != "" && !validSelector(op.Confirm) {
			return nil, false
		}
		var entered []string
		for _, a := range op.Actions {
			if !validSelector(a.Selector) {
				return nil, false
			}
			switch a.Op {
			case "fill":
				inputs = append(inputs, a.Value)
				entered = append(entered, a.Value)
			case "text", "value":
				if a.Value == "" {
					return nil, false
				}
			case "click":
				if a.Value != "" {
					return nil, false
				}
			default:
				return nil, false
			}
		}
		if x.Method == "POST" || x.Method == "PUT" || x.Method == "PATCH" {
			actual := false
			for name, v := range x.Row {
				if name == c.Series.Key {
					continue
				}
				if slices.Contains(entered, v) {
					actual = true
				} else if v == c.Expected {
					return nil, false
				}
			}
			if !actual {
				return nil, false
			}
		}
	}
	return ops, slices.Equal(inputs, c.Inputs)
}

type DeliveryChange struct {
	Confirmation string `json:"confirmation,omitempty"`
	Key          string `json:"key"`
	Control      string `json:"control"`
	ID           string `json:"id"`
	Before       string `json:"before"`
	After        string `json:"after"`
	Response     string `json:"response"`
}
type DeliveryRead struct {
	Read  string              `json:"read"`
	Page  []map[string]string `json:"page"`
	JSON  []map[string]string `json:"json"`
	Count *int                `json:"count"`
	Empty string              `json:"empty"`
	ID    string              `json:"id"`
}
type DeliveryPhase struct {
	Stage    string         `json:"stage"`
	Instance string         `json:"instance"`
	Binding  string         `json:"binding"`
	Requests []string       `json:"requests"`
	Reads    []DeliveryRead `json:"reads"`
}
type DeliveryTrace struct {
	Operations []DeliveryChange `json:"operations"`
	Requests   []string         `json:"requests"`
	Phases     []DeliveryPhase  `json:"phases"`
}

func seriesHash(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func (p DeliveryPhase) Fingerprint() string { return seriesHash(p.Reads) }
func (p DeliveryPhase) Bind(v DeliveryVerification, task, id string, actions json.RawMessage, operations []DeliveryChange, image []byte) string {
	p.Binding = ""
	return seriesHash([]any{v, task, id, actions, operations, sha256.Sum256(image), p})
}

func (r DeliveryEvidence) validateSeries(c DeliveryCaseEvidence, criterion DeliveryCriterion) bool {
	t, s := c.Trace, criterion.Series
	if s == nil {
		return t == nil
	}
	if t == nil || len(t.Phases) != 2 || len(t.Operations) != len(s.Checks) || t.Phases[0].Instance == t.Phases[1].Instance {
		return false
	}
	var plan struct {
		ID      string
		Actions json.RawMessage
		Restart struct{ Query *DeliveryQuery }
	}
	d := json.NewDecoder(bytes.NewReader(c.Actions))
	d.DisallowUnknownFields()
	if !json.Valid(c.Actions) || d.Decode(&plan) != nil || plan.ID != c.ID {
		return false
	}
	if _, ok := criterion.SeriesPlan(plan.Actions, plan.Restart.Query); !ok {
		return false
	}
	requests := slices.Clone(t.Requests)
	var writes, expected []string
	ids := map[string]bool{}
	for _, line := range requests {
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.HasPrefix(fields[2], "2") {
			return false
		}
		switch fields[0] {
		case "GET", "HEAD", "OPTIONS":
		default:
			writes = append(writes, line)
		}
	}
	for i, x := range s.Checks {
		op := t.Operations[i]
		if op.Key != x.Row[s.Key] || op.Control != x.Control || !seriesDigest.MatchString(op.Before) || !seriesDigest.MatchString(op.After) || !seriesPath.MatchString("/"+op.ID) || strings.Contains(op.ID, "/") {
			return false
		}
		if ids[op.ID] || op.Confirmation != x.Confirmation(s.Key) {
			return false
		}
		ids[op.ID] = true
		expected = append(expected, "READ "+x.Read+" 200")
		if x.Method == "GET" || x.Method == "CANCEL" {
			if op.Response != "" || op.Before != op.After {
				return false
			}
		} else {
			path := strings.SplitN(x.Read, "?", 2)[0]
			if x.Method != "POST" && !x.BodyKey {
				path += "/" + op.ID
			}
			prefix := x.Method + " " + path + " "
			if op.Response != fmt.Sprint(prefix, x.Status) || op.Before == op.After {
				return false
			}
			expected = append(expected, op.Response)
		}
		expected = append(expected, "READ "+x.Read+" 200")
	}
	if !slices.Equal(writes, expected) {
		return false
	}
	var assertions []string
	for i, p := range t.Phases {
		if p.Stage != []string{"refresh", "restart"}[i] || !seriesDigest.MatchString(p.Instance) || p.Binding != p.Bind(r.Verification, r.Task, c.ID, c.Actions, t.Operations, [][]byte{r.BeforeScreenshot, c.Screenshot}[i]) || len(p.Reads) != len(s.Checks) || p.Fingerprint() != r.Before || len(p.Requests) == 0 || p.Requests[0] != "GET / 200" {
			return false
		}
		var queries []string
		var pageGets []string
		for _, line := range p.Requests {
			f := strings.Fields(line)
			if len(f) != 3 || !strings.HasPrefix(f[2], "2") {
				return false
			}
			switch f[0] {
			case "READ":
				queries = append(queries, line)
			case "GET":
				if strings.Contains(f[1], "?") {
					pageGets = append(pageGets, line)
				}
			case "HEAD", "OPTIONS":
			default:
				return false
			}
		}
		if len(queries) != len(s.Checks) || len(pageGets) != len(s.Checks) {
			return false
		}
		for j, x := range s.Checks {
			a := p.Reads[j]
			if pageGets[j] != "GET "+x.Read+" 200" || a.Read != x.Read || queries[j] != "READ "+x.Read+" 200" || a.Page == nil || a.JSON == nil || a.Count == nil || *a.Count != len(a.JSON) || len(a.Page) != *a.Count {
				return false
			}
			assertions = append(assertions, fmt.Sprint(p.Stage, " ", x.Read, " ", *a.Count))
			if x.Method == "DELETE" {
				if *a.Count != 0 || a.Empty != s.Empty || a.ID != "" {
					return false
				}
			} else if *a.Count != 1 || a.Empty != "" || a.ID != t.Operations[j].ID || !maps.Equal(a.Page[0], x.Row) || !maps.Equal(a.JSON[0], x.Row) {
				return false
			}
		}
		requests = append(requests, p.Requests...)
	}
	return slices.Equal(c.Requests, requests) && slices.Equal(c.Assertions, assertions)
}
